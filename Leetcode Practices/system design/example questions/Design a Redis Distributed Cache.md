# 设计分布式缓存（Distributed Cache, Redis）

**完成度**：✅ Staff 部分完成（结构见 [_TEMPLATE-Staff.md](./_TEMPLATE-Staff.md)）
**最近复习**：2026-12-18

---

## 0. 一句话问题定义
"设计分布式缓存"有两种理解，面试开场要先确认是哪一种：
- A. **从零实现一个 Redis**：单机数据结构、事件循环、持久化。偏底层，适合 Infra 岗位。
- B. **为公司设计缓存平台（Caching as a Service）**：几十个业务服务共用，关注集群拓扑、一致性、热点、多租户、运维。

本文选 **B**，单机内部实现（如 Hash Table 渐进式 rehash、跳表）只在需要时点到为止，详见 [Redis 笔记](../../../Computer%20System%20Layer/数据库/Redis/README.md)。

**和"设计分布式 KV 数据库"的关系**：分片、复制、故障转移这些基础基本相同，可以参考 [分布式 KV 数据库](./Design%20a%20Distributed%20KV%20Store.md)。区别在于缓存允许丢数据，所以重点转到淘汰策略（见第 5 节）、与数据库的一致性（6.2），以及击穿、雪崩、穿透（6.3）。

**Non-goals**：
- **不做持久化存储**。核心契约是"缓存可以丢"：任何租户都必须在缓存数据全部丢失时仍然**功能正确**，只允许变慢。
- 不做跨 Region 的缓存复制（理由见第 6.4 节）。

> 这条契约是整个设计的基石。很多事故都来自把缓存当数据库用，例如 session、计数器、分布式锁只存在 Redis 里。Staff 要在平台层面把这条契约定义清楚，并持续执行。

---

## 1. 需求

### 功能需求
- **核心**：`GET / SET（带 TTL）/ DEL / MGET`，淘汰策略（Eviction），水平扩展，自动故障转移（Failover）
- **平台能力**：标准客户端库（含防击穿）、缓存失效（Invalidation）方案、热点探测、多租户隔离与配额
- **扩展**：集合类型（Hash / ZSet）、Pub/Sub

### 非功能需求
| 维度 | 目标 | 理由 |
|---|---|---|
| 延迟 Latency | 服务端 P99 < 1ms，客户端 P99 < 3ms | 缓存的价值就在于快，慢了还不如直接查数据库 |
| 可用性 Availability | 99.95%（单分片故障 < 30s 恢复） | 缓存挂掉会把流量压到数据库，引发连锁故障 |
| 一致性 Consistency | 最终一致，**陈旧时间有上界**（例如 ≤ TTL，通常 ≤ 数秒） | 强一致缓存的成本极高，大部分场景不需要；但陈旧时间必须**有上界** |
| 持久性 Durability | 不保证（Best effort） | 见第 0 节的契约 |
| 命中率 Hit Ratio | 各业务自定目标，平台提供观测 | 命中率直接决定数据库容量需求 |

---

## 2. 规模估算
```text
租户:              ~50 个服务
峰值读 QPS:        5M，峰值写 QPS 500k
平均 value 大小:    1 KB
热数据集（Working Set）: 2 TB

内存需求:  2 TB × 1.5（Redis 元数据、内存碎片）≈ 3 TB
单节点可用: 32 GB 实例，只用 ~60%（留出 fork 写时复制 COW 和碎片余量）≈ 19 GB
按内存算:  3 TB / 19 GB ≈ 160 个主分片
按吞吐算:  5.5M / 100k（单分片保守值）≈ 55 个主分片
副本:      每主 1 副本 → ~320 个节点
带宽:      5M × 1 KB ≈ 5 GB/s ≈ 40 Gbps 总量；单分片 ~35k ops ≈ 35 MB/s，余量充足
```

**估算结论**：
1. **内存是约束，吞吐不是**：分片数由内存决定（160 > 55）。所以压缩 value、控制 TTL、清理无用 key 等**内存优化**直接等于省钱（见第 10 节）。
2. 吞吐整体有约 3 倍余量，但**热点 key 会让单分片吞吐打满**，平均值掩盖了风险。所以热点是 deep dive 的重点。
3. 单节点只用 60% 内存：RDB 快照和 AOF 重写会 fork 子进程，写多的时候写时复制可能让内存翻倍。

---

## 3. API 设计
对外协议直接沿用 **Redis 协议（RESP）**，不发明新协议，这样生态和工具都能复用。平台真正要设计的 API 是**标准客户端库**：

```java
public interface CacheClient {
    // 推荐入口：读缓存 → 未命中则加载 → 回填；内置 singleflight 合并请求和 TTL 抖动
    <T> T getOrLoad(String key, Duration ttl, Supplier<T> loader, Codec<T> codec);

    // 写路径：业务只负责失效，不负责回填（见 6.2）
    void invalidate(String key);

    Map<String, byte[]> mget(Collection<String> keys);  // 跨分片时客户端自动拆分并聚合
}
```

**设计要点**：
- **把正确用法做成默认用法**：大部分缓存事故（击穿、雪崩、陈旧数据）都是因为每个团队各自实现缓存旁路模式（Cache-aside）。平台把它封装进 `getOrLoad`，比写文档有效得多。
- 客户端库内置指标：命中率、加载延迟、value 大小分布，按 key 前缀打标签。

---

## 4. 数据模型
```text
Key 命名规范:  {tenant}:{entity}:{id}:v{schemaVersion}
示例:          order-svc:order:123456:v3
```
- **租户前缀**用于 ACL 隔离、按租户统计用量和配额。
- **schema 版本号写进 key**：value 结构变化时直接升级版本号，新旧代码可以并存，不需要清空缓存。
- **大 key 限制**：value > 10 KB 或集合元素 > 5k 时，客户端拒绝写入并告警。大 key 会阻塞单线程，也会让分片迁移变慢。
- **序列化**：Protobuf 或 JSON。value > 1 KB 时客户端用 LZ4 压缩（用 CPU 换内存，而内存是主要成本）。
- **多 key 原子操作**用 Hash Tag，如 `order-svc:{user:42}:cart`，保证这些 key 落在同一个 slot，但要警惕制造热点分片。

---

## 5. 高层架构
```mermaid
flowchart LR
  subgraph App[业务服务]
    L1[进程内 L1 缓存<br/>Caffeine，可选] --> CL[标准 CacheClient<br/>slot 路由 / singleflight]
  end
  CL --> RC
  subgraph RC[Redis Cluster：16384 slots]
    P1[(Primary 1)] --- R1[(Replica 1)]
    P2[(Primary 2)] --- R2[(Replica 2)]
    PN[(Primary N)] --- RN[(Replica N)]
  end
  App -->|miss| DB[(Database)]
  DB -->|binlog / WAL| CDC[CDC：Debezium] --> MQ[[Kafka]] --> INV[Invalidator] --> RC
  RC -. metrics .-> OBS[监控 / 热点探测]
```

**拓扑选型**：
| 方案 | 优点 | 缺点 |
|---|---|---|
| 客户端分片（Smart Client） | 少一跳，延迟最低 | 每种语言都要维护客户端，升级和迁移受客户端版本牵制 |
| 代理（Twemproxy / Envoy / mcrouter） | 客户端无感知，集中控制路由、灰度、镜像流量 | 多一跳（约 0.1–0.3ms），代理本身需要扩容、需要高可用 |
| **Redis Cluster 原生** | 官方方案，slot 迁移、故障转移内置 | 跨 slot 的多 key 操作受限，依赖支持 MOVED / ASK 重定向的客户端 |

**选择**：**Redis Cluster 原生 + 平台维护的标准客户端**（覆盖 Java / Go / Python 等主力语言）。少数语言没有成熟的 Cluster 客户端，就给它们接 Envoy Redis 代理。
**何时改选**：语言很杂、客户端版本难以统一，或者需要大量流量镜像和灰度能力时，全量走代理（Meta 的 mcrouter 就是这个思路）。

**为什么不用 Sentinel**：Sentinel 只给一主多从提供自动故障转移，不做分片。本文的热数据有 2 TB，单个主节点放不下，所以选 Cluster（故障转移已内置，不需要再部署哨兵）。如果数据和写入单个主节点就能承受，自建时用 Sentinel 就够了，流程和取舍见 [哨兵机制](../../../Computer%20System%20Layer/数据库/Redis/README.md#哨兵机制)。

**部署模式**（缓存进程放在哪里）：
| 模式 | 优点 | 缺点 |
|---|---|---|
| **独立集群（Dedicated Cache Cluster）** | 与业务服务资源隔离；内存和分片数可以独立扩容、独立选机型；多个服务可以共用 | 多一次网络往返；需要额外的机器和运维 |
| **同机部署（Co-located Cache）**，如 Sidecar 或同一台主机 | 没有额外硬件支出；走本机通信，延迟更低；随业务实例一起扩缩容 | 与业务争抢 CPU 和内存；缓存容量被实例规格限制；业务发布或缩容时缓存一起丢失；每台各存一份时，数据重复且彼此不一致 |

**选择**：**独立集群**。热数据集有 2 TB，而且约 50 个服务共用，单机内存放不下，也需要隔离故障。
**何时改选**：数据量小（单机放得下）、只有一个服务使用、可以接受实例之间短暂不一致，就用同机部署，或者直接用进程内缓存。本文的 L1 缓存就是同机思路的极简版，两种模式可以叠加：L1 挡热点，独立集群存全量热数据。

**淘汰策略（Eviction Policy）**：默认用 `allkeys-lfu`，按访问频率淘汰，不容易被一次性的批量扫描冲掉热数据，也满足 6.1 节 `--hotkeys` 的前提。访问热点随时间快速变化（如新闻）时，改用 `allkeys-lru`。Redis 的 LRU 和 LFU 都是**采样近似**实现，不是严格排序。

**Redis Cluster 要点**：
- `slot = CRC16(key) mod 16384`。每个主节点负责一段 slot，节点之间通过 Gossip（Cluster Bus）交换状态。
- 客户端缓存 slot 映射表。遇到 `MOVED` 就更新映射表；遇到 `ASK`（slot 迁移中）只临时重定向一次。
- 故障转移：多数主节点判定某个主节点 FAIL 后，由它的副本发起选举并提升为主。**复制是异步的，切换时可能丢失已确认的写入**。对缓存来说可以接受，这正是第 0 节契约存在的原因。
- 与一致性哈希的对比：slot 相当于"固定数量的虚拟节点"，迁移粒度可控、可以显式运维。参见 [一致性哈希](../一致性哈希.md)。

---

## 6. Deep Dive

### 6.1 热点 Key（Hot Key）
- **问题**：比如爆款商品或明星微博，单个 key 每秒几十万次读取，全部落到一个分片，单线程被打满。整个分片上其他 key 也跟着变慢（"一颗老鼠屎"）。
- **探测**：客户端按 key 采样上报加流处理统计 Top-K（实时、准确）；服务端可用 `redis-cli --hotkeys`（要求淘汰策略是 LFU 类）作为辅助。
- **方案对比**：
  - A. **进程内 L1 缓存**（TTL 1–5s）：热点读几乎都在本地命中。代价是多了一层短暂的不一致。
  - B. **Key 复制**：`key#0..key#N-1` 写 N 份，读时随机选一份。代价是写放大、失效时要删 N 份。
  - C. 读副本分流：Redis Cluster 默认副本不承担读，开启 `READONLY` 后可以读，但副本数有限，而且读到的可能是旧数据。
- **选择**：**A 作为默认**，由客户端库根据热点探测结果自动为热 key 开启 L1。**B 用于极端情况**，比如秒杀这类可以提前预知的热点。
- **何时改选**：业务不能接受 L1 带来的秒级陈旧（例如库存展示要求精确），就用 B 加更短的 TTL，或者把读压力引到专门的读模型。

### 6.2 缓存与数据库的一致性
- **经典竞态**（Cache-aside 的"先更新数据库，再删缓存"也存在这个问题）：
  1. 读请求 R 缓存未命中，从数据库读到**旧值 v1**
  2. 写请求 W 更新数据库为 v2，删除缓存
  3. R 把 **v1 回填进缓存** → 陈旧数据一直存在，直到 TTL 过期
- **方案对比**：
  - A. 只依赖 TTL → 简单，陈旧窗口 = TTL
  - B. 延迟双删 → 依赖"延迟多久"这个拍脑袋的数字，不推荐
  - C. **CDC 失效 + 版本号**：数据库行带 `version`；Invalidator 从 binlog 拿到变更，写入一个**带版本的墓碑（Tombstone）**；回填时用 Lua 比较版本，**旧版本不能覆盖新版本**（思路接近 Facebook Memcache 论文里的 lease）
  - D. 写穿透（Write-through）：同步更新缓存 → 写路径变长，失败处理复杂
- **选择**：**C 作为平台推荐方案，A 作为兜底**。所有 key 必须设置 TTL，不能有永久 key。在业务代码里由业务自己删缓存，容易漏掉（批量 SQL、后台脚本、手工修数据）；CDC 能捕获**所有**变更来源。

```lua
-- 带版本回填：KEYS[1]=key, ARGV[1]=version, ARGV[2]=value, ARGV[3]=ttl_seconds
local cur = redis.call('HGET', KEYS[1], 'ver')
if cur and tonumber(cur) >= tonumber(ARGV[1]) then
  return 0                      -- 已有更新的版本（或墓碑），放弃回填
end
redis.call('HSET', KEYS[1], 'ver', ARGV[1], 'val', ARGV[2])
redis.call('EXPIRE', KEYS[1], ARGV[3])
return 1
```
- **何时改选**：如果业务需要"写后立即读到自己的写入"（Read-your-writes），就在写请求后让该用户短时间绕过缓存，或者使用写穿透。**不要为个别场景把整个平台做成强一致**。

### 6.3 击穿、雪崩、穿透（Stampede / Avalanche / Penetration）
| 问题 | 场景 | 平台层方案（内置进客户端库） |
|---|---|---|
| 击穿 Stampede | 热 key 过期瞬间，大量请求同时回源 | **Singleflight**（同进程合并请求）+ 分布式 lease（同一时刻只放一个请求回源）；概率性提前刷新（XFetch） |
| 雪崩 Avalanche | 大量 key 同时过期，或者分片宕机 | **TTL 加随机抖动**（±10%）；分片故障时副本接管；数据库侧限流和降级 |
| 穿透 Penetration | 查询不存在的 key（恶意或 bug） | 缓存空值（短 TTL）；对 ID 空间做 Bloom Filter |

详见 [缓存三大故障](../../../Computer%20System%20Layer/数据库/Redis/README.md#缓存三大故障)。

### 6.4 多 Region
- **问题**：要不要在多个 Region 之间同步缓存？
- **选择**：**不同步**。每个 Region 有独立的缓存集群，只缓存本 Region 读到的数据；失效事件通过各 Region 自己的 CDC 或复制后的 Kafka 消息**广播**到各个 Region。
- **理由**：同步缓存数据等于再造一个跨 Region 数据库，成本高，一致性也更难保证；广播失效事件很便宜，而且是幂等的。

---

## 7. 失败模式与恢复
| 故障场景 | 影响 | 检测 | 止损 | 修复 |
|---|---|---|---|---|
| 单个主分片宕机 | 该分片约 1/N 的 key 不可用 10–30s | 节点探活、客户端错误率 | 副本自动提升；客户端快速失败（短超时）后回源 | 补充新副本 |
| **整个集群不可用 / 冷启动** | 全部流量压到数据库，**连锁故障** | 命中率骤降、数据库 QPS 飙升 | 客户端熔断，**数据库侧限流（Load Shedding）**，优先保核心业务 | 按租户、按流量比例逐步放量预热 |
| 热 key 打满单分片 | 该分片上所有租户延迟升高 | 分片 CPU、单 key QPS Top-K | 自动开启 L1；临时做 key 复制 | 和业务方复盘，把热点改为可预知 |
| 大 key / 慢命令（`KEYS`、大 `HGETALL`） | 阻塞单线程，P99 飙升 | slowlog、命令耗时分布 | 通过 ACL 禁用危险命令；客户端拒绝写大 key | 用 `UNLINK` 异步删除大 key，再拆分 |
| fork 造成延迟毛刺 / OOM | RDB 或 AOF 重写期间延迟升高，甚至 OOM | `latest_fork_usec`、内存水位 | 内存水位控制在 60%；纯缓存可**关闭持久化** | — |
| 网络分区 / 脑裂 | 旧主短时间继续接受写，恢复后写入丢失 | Cluster 状态告警 | `min-replicas-to-write` 限制少数派写入 | 缓存可以接受丢失（第 0 节契约） |
| CDC 延迟 / 中断 | 陈旧窗口变长（最长到 TTL） | Invalidator 消费延迟 | TTL 兜底；告警 | 从 binlog 位点重放 |
| 业务把缓存当存储用 | 故障转移后数据丢失，造成业务事故 | 准入评审、无 TTL key 的占比 | 平台强制要求设置 TTL | 迁移到 MemoryDB、数据库或 DynamoDB |

---

## 8. 演进路径
- **v0（单服务）**：进程内缓存（Caffeine）加一个托管 Redis 主从（ElastiCache / Memorystore）。大多数服务停在这里就够了。
- **v1（多服务各自为政）**：每个团队各自开 Redis Cluster。
  - 痛点：客户端用法五花八门、事故重复发生、资源利用率低、没有全局视图。
- **v2（平台化，本文主体）**：共享集群加专属集群分层、标准客户端、CDC 失效、热点探测、配额与计费。
  - 触发信号：缓存相关事故反复出现，缓存成本成为基础设施的主要成本之一，团队数量超过 10 个左右。
- **v3（规模化）**：多 Region、内存分层（冷数据放 SSD，如 Redis on Flash），按租户做成本优化。

**迁移难点：从单机 Redis 迁到 Cluster**：
1. **兼容性审计**：扫描代码里的跨 slot 多 key 命令、Lua 脚本、`KEYS`、`SELECT db`。这些在 Cluster 上都会失败，需要改为 Hash Tag 或重写。
2. **不能冷切**：新集群是空的，直接切换就是第 7 节的"冷启动"事故。做法是**双读**（读新集群，未命中再读旧集群并回填），或者按百分比**逐步切流量**，同时盯住数据库 QPS。
3. 回滚：切回旧集群（旧集群在迁移期间保持在线，并持续接收失效事件）。

---

## 9. 可运维性
- **SLI / SLO**：
  - 客户端视角 P99 延迟、错误率（按租户）
  - **命中率（按租户、按 key 前缀）**：下跌往往是上游事故的前兆，比如有人改了 key 格式，或者发布导致 schema 版本升级
  - 内存水位、每秒淘汰数（evicted_keys，持续非零说明容量不足）
  - 复制延迟、CDC 失效延迟
- **告警分级**：分片宕机或集群状态 FAIL 时 page；命中率下降、淘汰数上升发 ticket；数据库 QPS 因命中率下跌而升高时 page。
- **Runbook（P99 延迟飙升）**：① 看 slowlog 是否有大 key 或慢命令；② 查热 key Top-K；③ 查 `latest_fork_usec`，判断是否在 fork；④ 查网络和连接数（连接风暴）。
- **压测与演练**：定期做"故意杀掉一个主分片"的混沌演练，验证 30s 恢复和数据库的承受能力。

---

## 10. 成本
```text
~320 节点 × 32 GB（内存优化型实例）≈ 每月数万美元量级（视云厂商和预留折扣）
```
- **内存是大头**，所以优化手段都是围绕内存：
  - value 压缩（LZ4），通常省 30–60%
  - 小集合用紧凑编码（listpack）；能用 Hash 聚合就不要用大量小 String key
  - 清理没人读的 key：按 key 前缀统计"写入后从未被读取"的比例
- **命中率的边际收益递减**：命中率从 95% 到 97%，可能需要加倍的内存。Staff 要拿"多投入的缓存成本"和"减少的数据库成本和延迟收益"做比较，**不是命中率越高越好**。
- **许可证与供应商**：Redis 7.4 起改为 RSALv2 / SSPLv1，Redis 8 又增加了 AGPLv3 选项；社区分叉出了 Valkey（Linux Foundation，BSD 许可）。自建平台时，许可证合规和托管服务的选择，都是需要和法务、采购一起做的决策。

---

## 11. 组织与边界
- **缓存平台团队**负责：集群生命周期、标准客户端库、CDC Invalidator、热点探测、观测与容量规划。
- **业务团队**负责：key 设计、TTL 选择、"缓存全部丢失时功能依然正确"、自身数据库能承受多大比例的未命中。
- **SLA 契约**（写进平台文档和准入评审）：
  - 缓存**不保证持久**，不能作为事实来源
  - 必须设置 TTL；禁止大 key 和危险命令
  - Tier-0 业务使用专属集群（避免互相干扰）；其他业务使用共享集群并有配额
- **成本分摊**：按租户的内存和 QPS 计费或展示（Showback），让业务方对自己的缓存用量负责。

---

## 12. 反向论证：何时不该这么设计
- **单服务、< 100k QPS、数据 < 20 GB** → 一个托管 Redis 主从就够了，不需要 Cluster，更不需要平台。
- **数据小、读多写少** → 进程内缓存（Caffeine）就够了，零网络开销。
- **需要持久化**（session、计数器、限流状态）→ 用 MemoryDB、DynamoDB 这类持久化 KV，或者数据库本身，**不要假装 Redis 是数据库**。
- **可能被挑战："分布式锁能放 Redis 上吗？"** → 异步复制加故障转移会让同一把锁被两个客户端同时持有（参见 Kleppmann 对 Redlock 的批评）。效率型的锁（重复执行也无妨）可以用；正确性型的锁要用 fencing token，或者用 etcd / ZooKeeper。参见 [分布式锁](../分布式锁.md)。
- **可能被挑战："为什么不用一致性哈希自己做分片？"** → Redis Cluster 的固定 slot 提供了相同的效果，而且迁移、故障转移和工具都现成，自研的收益抵不上维护成本。

---

## 13. 参考
- [Scaling Memcache at Facebook（NSDI '13）](https://www.usenix.org/system/files/conference/nsdi13/nsdi13-final170_update.pdf)：lease、gutter pool、mcrouter
- [Redis Cluster Specification](https://redis.io/docs/latest/operate/oss_and_stack/reference/cluster-spec/)
- [Optimal Probabilistic Cache Stampede Prevention（XFetch，VLDB 2015）](https://cseweb.ucsd.edu/~avattani/papers/cache_stampede.pdf)
- [How to do distributed locking — Martin Kleppmann](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html)
- [Redis Key Eviction](https://redis.io/docs/latest/develop/reference/eviction/)
- [System Design Interview - Distributed Cache](https://www.youtube.com/watch?v=iuqZvajTOyA)
- 本仓库：[设计分布式 KV 数据库](./Design%20a%20Distributed%20KV%20Store.md)、[Caching](../Caching.md)、[一致性哈希](../一致性哈希.md)、[分布式锁](../分布式锁.md)、[Redis 笔记](../../../Computer%20System%20Layer/数据库/Redis/README.md)
