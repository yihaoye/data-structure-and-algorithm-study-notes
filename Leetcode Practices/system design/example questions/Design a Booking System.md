# 设计预订系统（Booking System）

**完成度**：✅ Staff 部分完成（结构见 [_TEMPLATE-Staff.md](./_TEMPLATE-Staff.md)）
**最近复习**：2027-01-01

---

## 0. 一句话问题定义
> **预订系统（Booking System）**：让用户搜索某段时间内可用的资源（房间、座位、场地），占住它，付款后确认。同一份资源在同一时间不能卖给两个人。

本文以**酒店预订平台**（如 Booking.com）为主线，其他变体见 6.5。

**面试时先确认是哪一种 booking**，因为库存模型完全不同：
| 变体 | 卖的是什么 | 库存怎么表示 |
|---|---|---|
| **酒店（本文主线）** | 某房型在某几晚的**任意一间** | 每个房型、每晚一个数量 |
| 民宿（Airbnb） | **指定的一套**房子的某几晚 | 每套、每晚一行 |
| 演出、电影、机票选座 | **指定座位**，单个场次 | 每场、每座一行 |
| 会议室、医生、餐桌 | 指定资源的**任意时间段** | 时间区间，禁止重叠 |

**和 [秒杀](./Design%20a%20Flash%20Sale%20System.md) 的区别**：两题都要不超卖，但秒杀难在瞬时流量全打在一个数字上；预订的写入量很小，难在**一次要占多晚、占住之后要等用户付款、不付款要释放，以及同一间房还在别的渠道卖**。

**Non-goals（主动收敛）**：
- 支付细节见 [支付系统](./Design%20a%20Payment%20System.md)。
- 推荐排序、评价、动态定价算法不展开。
- 附近搜索的地理索引见 [README 的 Yelp 一节](../README.md#设计-yelp)。

**开场值得问的问题**：
- 用户订的是房型还是具体某一间？
- 我们是唯一的销售渠道，还是酒店同时在别的平台卖？（见 6.4，容易漏，却是现实中超卖的主要来源）
- 先付款，还是到店付款？
- 允许有意超售（Overbooking）吗？

---

## 1. 需求

### 功能需求
- **核心**：按地点、日期、人数、价格搜索酒店；查看房型、价格和剩余；预订若干晚；付款确认；取消；查看历史订单
- **酒店侧**：维护房型、每日可售数量和价格
- **扩展**：修改日期、候补、到店付款、有意超售

### 非功能需求
| 维度 | 目标 | 理由 |
|---|---|---|
| 一致性 Consistency | **预订强一致，不重复售卖**；搜索结果可以延迟几秒到一分钟 | 订重了，客人会到店没房住；搜索显示不准，只是下单时提示已满 |
| 可用性 Availability | 搜索 99.99%，预订 99.95% | 搜索是流量入口；预订宁可失败也不能错 |
| 延迟 Latency | 搜索 P99 < 500 ms；占房 P99 < 500 ms（不含支付） | 搜索慢直接影响转化 |
| 持久性 Durability | 已确认的预订零丢失（RPO = 0） | 客人可能几个月后才入住，丢了很难发现 |
| 合规 Compliance | 个人信息最小化，酒店只看到履约所需的信息 | 含证件、联系方式、行程，泄露后果严重 |

---

## 2. 规模估算
```text
酒店:        100 万家 × 5 种房型 × 未来 365 天 ≈ 18 亿行库存 × 100 B ≈ 180 GB
预订:        100 万单/天 ≈ 12 TPS，峰值 × 5 ≈ 60 TPS；平均 3 晚 → 每秒约 180 次行更新
搜索:        按每 500 次搜索成交 1 单 → 5 亿次/天 ≈ 6000 QPS，峰值约 3 万 QPS
搜索的扇出:  每次筛 200 家 × 5 房型 × 3 晚 = 3000 行 → 峰值每秒近 1 亿行
```

**估算结论**：
1. **预订写入很小，单个主库就够**，可以放心用事务保证正确，不需要 Redis 锁或消息队列来扛写入。
2. **主要负载是搜索**：它要放到只读副本和缓存上，不能拖慢负责预订的主库（见 6.6）。
3. **冲突也很分散**：平时同一家酒店同一晚很少有人同时订。例外是演唱会当天的热门城市，可在前面加 [Waiting Room](./Design%20a%20Flash%20Sale%20System.md#62-怎样挡住-98-的流量)。

---

## 3. API 设计
```http
GET  /v1/hotels/search?city=tokyo&check_in=2027-02-01&check_out=2027-02-04&guests=2&cursor=...
GET  /v1/hotels/{hotel_id}/offers?check_in=...&check_out=...      # 房型、总价、quote_id

POST /v1/bookings                          # 占房
Idempotency-Key: <uuid>
{ "quote_id": "q_123", "quantity": 1, "guest": { ... } }
→ 201 { "booking_id": "b_456", "status": "HELD", "expires_at": "..." }
→ 409 { "code": "NO_AVAILABILITY" }
→ 409 { "code": "PRICE_CHANGED", "new_quote": { ... } }

POST /v1/bookings/{id}/payment             # 付款，202，状态变为 PAYING
POST /v1/bookings/{id}/cancel
GET  /v1/bookings/{id}
GET  /v1/me/bookings?cursor=...
```

**设计要点**：
- **日期用左闭右开区间**：`[check_in, check_out)`。2 月 1 日入住、4 日离店，占用 1、2、3 日三晚；另一位客人 4 日入住不冲突。
- **日期是酒店当地的日期**，用 `DATE`，不要用带时区的时间戳，否则换算后可能差一天。
- **报价单（Quote）锁定价格**：搜索到下单之间价格可能变化。`quote_id` 包含价格、币种、取消政策和过期时间（如 15 分钟），由服务端签名或保存，不信任客户端传来的价格。**它只锁价格，不锁库存。**
- **占房需要幂等键**：用户可以合法地订两次同样的房间，所以不能靠"同一用户同一日期"去重，见 [幂等实现](../幂等实现.md#何时需要何时不需要幂等键)。

---

## 4. 数据模型
存储选 PostgreSQL 或 MySQL，理由是占多晚必须**要么全成功、要么全失败**，关系型数据库的事务最直接。

```sql
-- 每个房型每晚一行，这是防重复售卖的关键
CREATE TABLE room_type_inventory (
  hotel_id      BIGINT NOT NULL,
  room_type_id  BIGINT NOT NULL,
  stay_date     DATE   NOT NULL,
  sellable      INT    NOT NULL,                        -- 可售数量，可含有意超售
  reserved      INT    NOT NULL DEFAULT 0 CHECK (reserved >= 0),  -- 已占住 + 已确认
  price_minor   INT    NOT NULL,                        -- 当晚价格，最小货币单位
  PRIMARY KEY (hotel_id, room_type_id, stay_date)
);

CREATE TABLE bookings (
  id               BIGINT PRIMARY KEY,
  user_id          BIGINT       NOT NULL,
  idempotency_key  VARCHAR(64)  NOT NULL,
  hotel_id         BIGINT       NOT NULL,
  room_type_id     BIGINT       NOT NULL,
  check_in         DATE         NOT NULL,
  check_out        DATE         NOT NULL,
  quantity         INT          NOT NULL CHECK (quantity > 0),
  status           VARCHAR(16)  NOT NULL,               -- 见状态机
  expires_at       TIMESTAMPTZ,                         -- 只在 HELD 时有意义
  price_snapshot   JSONB        NOT NULL,               -- 下单时的价格和取消政策
  room_number      VARCHAR(16),                         -- 入住时才分配，见 6.1
  CHECK (check_in < check_out),
  UNIQUE (user_id, idempotency_key)
);
CREATE INDEX idx_bookings_expiry ON bookings (expires_at) WHERE status = 'HELD';
```

**设计要点**：
- **`reserved <= sellable` 不写成 CHECK**：酒店因维修临时减少可售数量时，可能低于已预订数，这是合法的业务情况。条件放在占房的 SQL 里，只阻止新的预订。
- **保存下单时的价格和取消政策**，酒店之后修改不影响已有订单。
- **分片键用 `hotel_id`**（以后需要时）：一次预订只涉及一家酒店，库存和订单在同一个分片，仍是本地事务。用户的订单列表按 `user_id` 另建一份异步更新的视图。
- 离店很久的订单归档到便宜的存储，主库只保留近期和未来的数据。

---

## 5. 高层架构
```mermaid
flowchart LR
  U[用户] --> GW[API Gateway]
  H[酒店后台 / PMS] --> GW
  U -.图片.-> CDN[CDN]
  GW --> SS[搜索服务]
  GW --> BS[预订服务]
  GW --> HS[酒店服务]
  SS --> RC[(Redis<br/>热门搜索结果)]
  SS --> RO[(PG 只读副本<br/>PostGIS)]
  BS -->|一个事务| DB[(PG 主库<br/>hotels / inventory<br/>bookings / outbox)]
  HS -->|酒店信息、价格、可售数量| DB
  DB -->|流复制| RO
  BS --> PAY[支付系统]
  SW[过期释放任务] --> DB
  DB -->|CDC / Outbox| MQ[[Kafka]]
  MQ --> NOTI[通知]
  MQ --> CH[渠道同步] <--> EXT[酒店 PMS / 其他 OTA]
```

**读图要点**：读写分开。搜索走只读副本和缓存，可以稍旧；**能不能订，只由预订库的事务说了算**。

**状态机**：
```mermaid
stateDiagram-v2
  [*] --> HELD: 占房成功
  HELD --> PAYING: 开始付款且未过期
  HELD --> EXPIRED: 超时，释放库存
  HELD --> CANCELLED: 用户放弃，释放库存
  PAYING --> CONFIRMED: 付款成功
  PAYING --> HELD: 明确失败且未过期，可换卡
  PAYING --> EXPIRED: 明确失败且已过期，释放库存
  CONFIRMED --> CANCELLED: 取消，释放库存并按政策退款
  CONFIRMED --> COMPLETED: 离店
  CONFIRMED --> NO_SHOW: 未到店
```
所有迁移都用 `UPDATE ... WHERE id = ? AND status = :expected`，**释放库存和状态迁移在同一个事务里**，所以只会释放一次。

**Happy path**：搜索 → 查看报价 → 占房（HELD，10 分钟）→ 付款（PAYING）→ 确认（CONFIRMED）→ 事件通知用户和酒店。

---

## 6. Deep Dive

### 6.1 库存模型与防止重复售卖
**方案对比**：
| 方案 | 做法 | 问题 |
|---|---|---|
| A. 每间房每天一行，标记是否可用 | 直接查状态 | 房间信息按日期重复；订房型时要挑出具体一间，多人会抢同一间 |
| B. 下单时定下具体房间，靠订单的日期是否重叠来判断 | 房间表每间只有一行 | **早定房号会产生碎片：每晚都有空房，却没有一间能连住**，这是酒店不选它的主要原因；另外还要先挑一间，多人会挑中同一间。适合卖指定某一间的场景，写法和并发陷阱见 6.5 |
| **C. 每个房型每晚一个数量** | 条件更新 `reserved` | 不能指定房间 |

**选择 C，主要原因是避免碎片**：只记每晚订了几间，房号到入住时再分配（见下文"房号什么时候分配"）。客人订的是"一间大床房"，本来也不关心是哪一间。
**何时改选**：卖的是指定的某一套或某个座位，用方案 B 或每个单元一行，见 6.5。

#### 占房
在一个事务里完成：
```sql
BEGIN;
-- 1. 插入订单；(user_id, idempotency_key) 冲突说明是重试，返回已有订单
INSERT INTO bookings (...) VALUES (..., 'HELD', now() + interval '10 minutes', ...);

-- 2. 按日期顺序加锁，所有事务顺序一致，避免死锁
SELECT stay_date FROM room_type_inventory
WHERE hotel_id = :h AND room_type_id = :r
  AND stay_date >= :check_in AND stay_date < :check_out
ORDER BY stay_date FOR UPDATE;

-- 3. 每一晚都够才占
UPDATE room_type_inventory SET reserved = reserved + :q
WHERE hotel_id = :h AND room_type_id = :r
  AND stay_date >= :check_in AND stay_date < :check_out
  AND reserved + :q <= sellable;
-- 影响行数必须等于晚数；少一行说明有一晚不够或没开放，整体 ROLLBACK
COMMIT;
```
- **为什么要检查影响行数**：订 3 晚只有 2 晚有房时，UPDATE 会成功更新 2 行而不报错，不检查就会占到残缺的行程。
- 和秒杀一样，核心是**条件更新**，各种锁的对比见 [秒杀 6.1](./Design%20a%20Flash%20Sale%20System.md#61-怎样保证不超卖)，不同场景怎么选见 [并发控制选型](../并发控制选型.md)。这里冲突少，不需要 Redis。
- 本地用 20 个并发连接各跑 200 次随机日期验证过（PostgreSQL 16），没有死锁，也没有任何一晚超过可售数量。

#### 房号什么时候分配
**入住时才分配**。
- **提前分配会产生碎片，导致有房也卖不出去**：两间房，101 只在 1 日空着，102 只在 2 日空着。**每晚都有 1 间空房，却没有一间能连住两晚**，客人要么中途换房，要么订不了。
- 推迟分配就没有这个问题：只要**每晚的预订数都不超过房间数**，就一定存在一种不用换房的排法（区间图着色的性质，按入住日期依次安排即可）。
- 例外是已经入住或指定了房号的客人，他们的房间不能再调整，要单独扣掉。

#### 库存行要不要提前生成
| 方案 | 做法 | 代价 |
|---|---|---|
| **提前生成，滚动窗口** | 开放未来 365 天；每天补上最远的一天，归档或删除过去的一天 | 空着的日期也占一行，但总行数固定，不会越积越多 |
| 用到时再生成 | 平时只存 `room_types.total_rooms`，某一晚第一次被订时才建行 | 省空间；读取时要把"没有行"当成默认数量，每个读取方都要记得 |

- **选择**：提前生成。18 亿行含主键索引约 180 GB（本地 PostgreSQL 16 实测约 100 B/行），存储很便宜。而且酒店本来就要按天设置可售数量和价格，这些行大多不是空的。
- **开放多久由业务决定**，一年是合理的起点：Booking.com 的[接口](https://developers.booking.com/connectivity/docs/b_xml-availability)建议酒店至少提供未来 12 个月的可售数量，最多支持 5 年；[ByteByteGo 的酒店题解](https://bytebytego.com/courses/system-design-interview/hotel-reservation-system)预填 2 年，用每日任务滚动补充。
- **怎么填**：
  - **新酒店或新房型上线**：一次填满整个窗口。
  - **每日任务**：把窗口补满，而不是"只加最后一天"。这样某天任务没跑，下次会自动补上；重复执行也没有影响，已有的行（酒店可能改过数量）不会被覆盖。
  - **酒店修改**：酒店通常按日期范围提交（如"7 月每晚 5 间"），系统展开成每晚一行再更新。
  - **过去的日期**：表按月分区，归档后直接删除整个分区，比逐行删除快得多。
```sql
-- 每日任务，按 hotel_id 分批，每批一个短事务
INSERT INTO room_type_inventory (hotel_id, room_type_id, stay_date, sellable, price_minor)
SELECT t.hotel_id, t.room_type_id, d::date, t.total_rooms, t.base_price_minor
FROM room_types t
CROSS JOIN generate_series(current_date, current_date + 364, interval '1 day') AS d
WHERE t.hotel_id BETWEEN :from AND :to
ON CONFLICT DO NOTHING;
```
  - "没有行"就是"还没开放预订"，占房时行数不够会自动失败。所以任务停了不会超卖，只会让最远的日期订不了；监控每家酒店最远的开放日期即可。`current_date` 按酒店当地时区计算，或多填一天。
- **何时改选**：酒店很多、入住率低、很少按天调整时，用第二种。建行用 `INSERT ... SELECT ... ON CONFLICT DO NOTHING`，再走上面相同的加锁和更新；两人同时建行时，主键保证只有一行。

#### 数据库没有跨行事务怎么办
| 做法 | 适合 | 代价 |
|---|---|---|
| 把一个房型一个月的库存放进**同一条记录**，带版本号整体更新 | 不支持多记录事务的 KV | 跨月要更新两条记录；同一房型的写入互相冲突，需要重试 |
| 逐晚条件更新，每晚都记下 `booking_id`；中途失败就逐晚释放 | 同上，且一条记录放不下 | 短时间内会占住用不上的晚数；每一步都要幂等，崩溃后要有任务继续清理 |
| 使用数据库自带的多记录事务 | DynamoDB `TransactWriteItems`，[单次最多 100 个操作](https://docs.aws.amazon.com/amazondynamodb/latest/APIReference/API_TransactWriteItems.html)，限同一区域 | 有数量上限，冲突时整体失败，需要重试 |

### 6.2 占位与超时释放
**问题**：用户填信息、付款要几分钟。不占住，付完款可能已经没房；占住不放，别人又订不到。

**方案对比**：
| 方案 | 优点 | 代价 |
|---|---|---|
| A. 开着数据库事务等用户付款 | 简单 | 长时间占用连接和行锁，几百个用户就能拖垮数据库，❌ |
| B. Redis `SET NX EX` 占位，到期自动消失 | 释放不用写代码，能挡掉大量读写 | 主从切换可能丢失占位，数据库仍要再检查一次；占位和订单在两个系统里，会不一致 |
| **C. 数据库里的状态加过期时间** | 占位和订单在同一个事务里，崩溃后状态仍完整 | 要自己处理释放 |

**选择 C**。选座这种读写密集的场景，可以在 C 前面加 B 做快速筛选，但**不能只有 B**。

**怎么释放**：过期时间到了，数据库不会自动改状态，需要有人触发。
```sql
-- 一条语句完成：状态从 HELD 变为 EXPIRED，才归还库存
WITH expired AS (
  UPDATE bookings SET status = 'EXPIRED'
  WHERE id = :id AND status = 'HELD' AND expires_at < now()
  RETURNING hotel_id, room_type_id, check_in, check_out, quantity
)
UPDATE room_type_inventory i SET reserved = i.reserved - e.quantity
FROM expired e
WHERE i.hotel_id = e.hotel_id AND i.room_type_id = e.room_type_id
  AND i.stay_date >= e.check_in AND i.stay_date < e.check_out;
```
- 多个任务同时释放同一单，只有一个能让状态从 `HELD` 变走，其余影响 0 行，不会重复归还。
- 这是 PostgreSQL 写法。MySQL 不支持在 CTE 里 UPDATE，改为同一事务里先更新状态，影响行数为 1 时再归还。
- 多晚的归还同样会锁多行，实际应先按日期顺序加锁，和占房保持一致。

**谁来触发**：
| 方式 | 优点 | 代价 |
|---|---|---|
| **定时扫描** | 可靠，任务挂了重启后继续 | 有几秒到一分钟延迟。多个任务并行时用 `FOR UPDATE SKIP LOCKED` 分配 |
| 延迟消息 | 更及时 | 有上限：SQS 单条消息最长延迟 15 分钟，RocketMQ 默认 24 小时；消息可能晚到，**只能当触发器，仍要检查状态** |
| **用到时顺便释放** | 占房时发现不够，先释放这几晚已过期的占位，再试一次 | 只覆盖有人来订的日期 |

**选择**：扫描保证最终释放，再加"用到时顺便释放"，这样扫描任务慢一点也不会让用户看到假的满房。

**占位多久**：酒店 10～15 分钟，热门演出 5～8 分钟，由业务按付款转化率调整。服务端返回 `expires_at`，前端显示倒计时，但以服务端为准。

**防恶意占位**：竞争对手或黄牛反复占位不付款，能让酒店看起来满房。限制每个用户、设备和支付方式**同时持有的占位数**，同一用户过期次数多就降低上限或要求先验证支付方式。

### 6.3 支付和占位过期同时发生
**问题**：用户在第 9 分 59 秒付款，支付结果在第 10 分 03 秒才回来。这时占位可能已释放，房间可能已卖给别人。钱收了，房没了。

**方案对比**：
| 方案 | 结果 |
|---|---|
| A. 付款成功但已过期，直接退款 | 正确但体验差，用户以为订到了 |
| B. 占位时间比付款页时间长几分钟 | 减少发生，不能消除，支付渠道可能几小时后才给结果 |
| **C. 开始付款后进入 PAYING，不再按时间释放** | 付款期间房间不会被卖掉，释放只由支付结果决定 |

**选择 C，并且先授权、后扣款**：
1. 条件更新 `HELD → PAYING`，要求 `expires_at > now()`。已过期就拒绝，此时还没碰到钱。
2. 向支付渠道请求**授权（Authorize）**，只冻结额度，不扣款。
3. 授权成功：在一个事务里把 `PAYING → CONFIRMED`，并写入 outbox 事件"请扣款"。
4. 消费事件，执行**扣款（Capture）**，用固定的幂等键重试直到成功。

| 崩溃或异常的时刻 | 结果 | 怎么恢复 |
|---|---|---|
| 第 1 步后、请求授权前崩溃 | 停在 PAYING | 恢复任务按 `booking_id` 向支付渠道查询。查不到时，先让这次支付作废或过了渠道的有效期，再按失败处理 |
| 授权超时 | **不知道**成功没有 | 不释放、不重新收款，按 [支付系统 6.1](./Design%20a%20Payment%20System.md#61-psp-超时最危险的未知状态) 的未知状态处理 |
| 授权成功后、确认前崩溃 | 额度冻结，订单仍是 PAYING | 恢复任务查到授权成功，继续第 3 步 |
| 确认后、扣款前崩溃 | 订单已确认，钱没扣 | outbox 重新投递，用同一个幂等键扣款 |
| PAYING 超过 30 分钟没有结果 | 房间一直被占着 | 告警，人工判断。取消时要同时撤销授权 |
| 订单取消后，授权成功的消息才到 | 额度被冻结 | 状态已不是 PAYING，条件更新影响 0 行，撤销授权 |

**两个现实限制**：
- **授权有期限**：Stripe 上线上信用卡授权[通常约 7 天](https://docs.stripe.com/payments/place-a-hold-on-a-payment-method)，过期后资金自动解冻。所以几个月后入住、可免费取消的订单不能一直冻结，要先保存并验证支付方式，到截止日再扣款；扣款失败则通知用户换卡，限期未处理就取消。
- **有些支付方式不支持先授权后扣款**，例如 iDEAL、ACH。这时第 2 步直接扣款，其余流程不变；万一结果到达时订单已取消，就先尝试重新占房，不行再自动退款。

### 6.4 多平台同时销售
**问题**：自己数据库里的事务再严格，也管不住别的平台和酒店前台。各平台是不同公司的系统，没有共同的事务或锁，所以**只能缩短不一致的时间，不能完全防止**。

**业界做法**：酒店自己的管理系统（PMS）保存中心库存，渠道管理系统（Channel Manager，[如 SiteMinder](https://www.siteminder.com/r/channel-manager-hotel/)）把它和各平台连起来。一个平台卖出一间，就更新其他平台的可售数量。
```mermaid
flowchart LR
  A[我们的平台] <-->|订单 / 可售数量| CM[渠道管理系统<br/>Channel Manager]
  B[其他平台 OTA] <-->|订单 / 可售数量| CM
  W[酒店官网] <--> CM
  CM <-->|双向同步| PMS[(酒店 PMS<br/>中心库存)]
  F[前台、电话] --> PMS
```

再按剩余数量叠加其他手段：

| 手段 | 做法 | 代价 |
|---|---|---|
| **快速同步**（默认） | 卖出后立刻推送，再加定时全量比对补漏 | 仍有几秒到几分钟延迟 |
| 留缓冲（快满房时） | 真实剩 2 间，对外只报 0 或 1 间 | 可能少卖 |
| 实时确认（快满房时） | 先在本地占住，再同步调用对方，成功才确认 | 依赖对方的速度和稳定性 |
| 配额（重要节假日） | 酒店固定划几间给某个平台，到期没卖完退回 | 卖不完就浪费 |
| **超卖后安置**（兜底） | 换到附近同级酒店并补差价 | 赔偿和口碑损失 |

**别处卖出，我们怎么更新**：对方发来的是**最终剩余数量**（"剩 3 间"），不是订单，也不是"减 1"（参考 [Booking.com 接口](https://developers.booking.com/connectivity/docs/b_xml-availability)）。所以不用管是谁卖的，重复收到也没关系。注意三点：
- **不能拒绝**：事实已经发生，直接写入，不做"够不够"的判断。
- **要防乱序**：带版本号，丢弃旧消息。
- **要减去对方还不知道的我方订单**：可卖数 = 对方给的剩余 − 我方还没被对方确认的订单数。例如原来剩 5 间，我们和别家各卖 1 间，对方只知道别家那单，发来"剩 4 间"，实际只能再卖 3 间。

**我们卖出，怎么通知对方**：先写自己的库，再用 outbox 异步通知。**不要先调用对方、等 Webhook 回来才写库**：对方成功而 Webhook 没到时，我方没有任何记录。需要实时确认时，也是先在本地占住，再带幂等键调用；超时就查询结果，不当成失败。

**有意超售（Overbooking）**：总有人取消或不到店，酒店可能故意多卖几间，把 `sellable` 设得大于实际房间数即可。卖多少由收益团队根据取消率决定，工程提供上限和安置流程。

### 6.5 其他变体：座位、民宿、会议室
状态机、占位、支付和释放都不变，**只换"怎么占住库存"这一步**。

#### 民宿、选座：每个单元一行
选座要求多个座位同时占到：
```sql
WITH target AS (
  SELECT seat_id FROM seats
  WHERE event_id = :e AND seat_id = ANY(:seats)
  ORDER BY seat_id FOR UPDATE                     -- 固定顺序，避免死锁
)
UPDATE seats s
SET status = 'HELD', booking_id = :b, hold_expires_at = now() + interval '8 minutes'
FROM target t
WHERE s.event_id = :e AND s.seat_id = t.seat_id
  AND (s.status = 'AVAILABLE'
       OR (s.status = 'HELD' AND s.hold_expires_at < now()));   -- 过期的占位直接接管
-- 影响行数 ≠ 座位数：ROLLBACK，提示哪些座位已被占
```
- **过期占位可以直接接管**，正确性不依赖释放任务是否及时，这比数量型库存更简单。对应地，开始付款时必须检查 `booking_id` 还是自己，再把座位改为 `PAYING`；接管条件里没有 `PAYING`，所以付款中的座位不会被抢走。
- 座位图的读取量很大，用缓存加 WebSocket 或短轮询推送变化，允许稍旧，点选时再检查。
- 热门演出开票就是秒杀，在前面加 [Waiting Room](./Design%20a%20Flash%20Sale%20System.md#62-怎样挡住-98-的流量)。
- 产品规则：不允许留下孤立的单个空座；也可以让系统自动分配连座，减少大家抢同一个好位置。

#### 会议室、医生：任意时间段
让数据库直接禁止重叠：
```sql
CREATE EXTENSION btree_gist;
CREATE TABLE unit_bookings (
  id       BIGSERIAL PRIMARY KEY,
  unit_id  BIGINT    NOT NULL,
  period   TSTZRANGE NOT NULL,                    -- 左闭右开 [start, end)
  status   VARCHAR(16) NOT NULL,
  EXCLUDE USING gist (unit_id WITH =, period WITH &&)
    WHERE (status IN ('HELD', 'PAYING', 'CONFIRMED'))
);
```
- 这是 PostgreSQL 的**排他约束（Exclusion Constraint）**，冲突时插入直接报错，没有写偏差。插入前要先把重叠的过期占位改为 `EXPIRED`，否则会被它们挡住。
- PostgreSQL 18 新增了更简短的 [`WITHOUT OVERLAPS`](https://neon.com/postgresql/18/temporal-constraints)，但唯一约束不能带 `WHERE`，无法忽略已取消的行，所以这里仍用排他约束。
- **MySQL 没有这种约束**：把时间切成固定的格子（如 15 分钟），每格一行，用主键 `(unit_id, slot_start)` 防冲突；或者用下面的行锁写法。

**不用约束，自己查重叠**。先查出这段时间空着的单元，这也是列出可选房间时用的查询：
```sql
SELECT r.room_id, r.room_number, r.room_type
FROM rooms AS r
LEFT JOIN orders AS o ON r.room_id = o.room_id
  AND :check_in_date < o.end_date          -- 两个区间重叠的条件，必须放在 ON 里
  AND :check_out_date > o.start_date
  AND o.status IN ('HELD', 'PAYING', 'CONFIRMED')   -- 已取消、已过期的不算占用
WHERE r.hotel_id = :hotel_id
  AND r.room_type = :room_type
  AND o.order_id IS NULL;                  -- 只留下没有重叠订单的房间
```
- **不能查完就插入**：两个事务都查到"没有重叠订单"，各自插入，结果重叠。这叫**写偏差（Write Skew）**，默认隔离级别（PostgreSQL 的 Read Committed、MySQL 的 Repeatable Read）都防不住。给 `orders` 加 `FOR UPDATE` 也不可靠，因为冲突的那一行**还不存在**，没有行可锁。
- **正确写法是先锁住 `rooms` 里一定存在的那一行，再用另一条语句查重叠**：
```sql
BEGIN;
SELECT room_id FROM rooms WHERE room_id = :room_id FOR UPDATE;   -- 1. 锁住一定存在的行
SELECT 1 FROM orders                                             -- 2. 拿到锁之后再查重叠
WHERE room_id = :room_id AND status IN ('HELD', 'PAYING', 'CONFIRMED')
  AND start_date < :check_out_date AND end_date > :check_in_date;
INSERT INTO orders (...) VALUES (...);                           -- 3. 第 2 步没有结果才插入
COMMIT;
```
  如果合成一条（查空房的同时 `FOR UPDATE`），PostgreSQL 默认隔离级别下仍会订重：等锁之前就已经取好了快照，看不到对方刚插入的订单（已在 PostgreSQL 16 上复现）。MySQL 的 Repeatable Read 下，第 1 步之前也不能有普通 SELECT，否则第 2 步会读到旧快照；或者给第 2 步也加上 `FOR UPDATE`。

### 6.6 搜索
**问题**：按位置、日期、剩余房间、价格和评分筛选，峰值 3 万 QPS，而且不能拖慢预订。

#### 查询方案
**选择：PostgreSQL 只读副本 + [PostGIS](../空间索引.md#r-树的实际使用postgis)（支持按距离查询的扩展），再用 Redis 缓存热门搜索**。这些条件都是结构化的，一条 SQL 就能完成筛选和排序：
```sql
SELECT h.id, i.room_type_id, SUM(i.price_minor) AS total
FROM hotels h JOIN room_type_inventory i ON i.hotel_id = h.id
WHERE ST_DWithin(h.location, :point, 3000) AND h.rating >= 4     -- 3 公里内
  AND i.stay_date >= :check_in AND i.stay_date < :check_out
  AND i.reserved < i.sellable
GROUP BY h.id, i.room_type_id
HAVING COUNT(*) = :nights                                        -- 每一晚都有房
   AND SUM(i.price_minor) BETWEEN :min AND :max
ORDER BY total LIMIT 20;
```

- **性能**：本地 PostgreSQL 16（4 核，100 万家酒店，搜索点 3 公里内约 400 家，数据都在内存）平均约 4 ms，每核约 270 次/秒。不算缓存，3 万 QPS 约需 110 核，即几台只读副本。
- **缓存**：热门城市加日期的结果缓存 30～60 秒，进一步减少副本数量。

#### 结果不是最新的怎么办
副本和缓存都会稍旧。占房时会再检查一次，所以不影响正确性，只会偶尔"显示有房却订不到"，监控这个比例即可。

#### 规模更大时
把每晚是否有房和价格**预先算好，放进内存**，由独立的搜索服务查询。[Booking.com 2016 年的分享](https://www.slideshare.net/slideshow/bringing-code-to-the-data-from-mysql-to-rocksdb-for-high-volume-searches-61203272/61203272)就是这条路径：直接查规范化的 MySQL 时大城市会搜不动，于是先改为预先计算，再演进到自研的内存搜索服务加 RocksDB。

#### 要不要用 Elasticsearch
**默认不用**。ES 查询不慢，但**更新代价高**：改一个字段要重写整份文档，写入后默认约 1 秒才能搜到，也没有跨文档事务。库存和价格一直在变，正好是它的弱项。[Instacart](https://company.instacart.com/tech-innovation/how-instacart-built-a-modern-search-infrastructure-on-postgres) 就因为价格和库存更新太频繁，从 ES 迁到了 PostgreSQL，写入量降到约十分之一。

**需要这些功能时才加**：按酒店名或描述做多语言、容错的全文搜索；几十种设施任意组合并统计每项数量；复杂的相关性排序。

**加了之后分两步查**：ES 只存名称、设施、位置、评分等稳定字段，返回候选酒店 ID；再用这些 ID 去 PG 或 Redis 查剩余房间和价格。由此带来两个问题：
- **凑不够一页**：ES 返回 20 家，可能只有 3 家有房。多取一些再筛，不够再取下一批；有位置条件时，可以把附近几百家全部取出。
- **按价格排序不准**：最便宜的可能不在候选里。要么取出范围内的全部酒店再排，要么在 ES 里放一个每天更新的大致最低价做粗排，再用实际价格校正。

---

## 7. 失败模式与恢复
| 故障场景 | 影响 | 检测 | 止损 | 修复 |
|---|---|---|---|---|
| 预订主库故障 | 不能预订 | 健康检查、写入错误率 | 同步副本切换（RPO = 0）；搜索继续可用 | 客户端带同一幂等键重试 |
| 释放任务停止 | 假满房，少卖 | 最老的过期 HELD 有多久 | 占房时顺便释放 | 重启后继续扫描 |
| 支付渠道故障 | PAYING 堆积，房间被占住 | PAYING 数量和最老时长 | 切换渠道；新订单改为到店付款 | 查询结果后逐单恢复 |
| 只读副本延迟过大 | 搜索结果过时 | 复制延迟、`NO_AVAILABILITY` 比例 | 摘除落后的副本 | 追上后恢复，必要时重建副本 |
| 渠道同步中断 | 跨平台超卖 | 每家酒店最后同步时间 | 超过阈值就停售最后几间 | 全量比对后恢复 |
| `reserved` 和订单对不上 | 超卖或少卖 | 每日对账：按订单重新统计每晚占用 | 不一致的日期暂停出售 | 以订单为准修正，并查原因 |
| 酒店误把可售数量改错 | 大量错误预订 | 数量突变告警 | 大幅修改需二次确认 | 联系酒店，人工安置客人 |

---

## 8. 演进路径
- **v0（几十家酒店）**：单体应用加一个 PostgreSQL。搜索直接查库，占房用条件更新，到店付款。没有缓存和队列。
- **v1（几千家，在线付款）**：加占位、状态机、支付和 outbox；搜索走只读副本。
  - 触发信号：到店付款的不到店率太高。
- **v2（本文主体）**：多个只读副本、热门搜索缓存、渠道同步。
  - 触发信号：单个副本撑不住搜索，或同时在多个平台销售的酒店增多。
- **v3（全球）**：按酒店所在地区分片，库存和订单在当地写入；搜索改为独立服务，预先算好可用性并放进内存，各地区就近读取。
  - 触发信号：数据驻留法规，或跨洲预订延迟影响转化。

**迁移难点：从"每间房一行"改为"每房型每晚一个数量"**：
1. 先按现有订单算出每晚的 `reserved`，写入新表。
2. 双写：占房和取消时在**同一个事务**里同时更新新旧两种模型，仍以旧模型为准，每天对账。
3. 差异连续两周为零后，按酒店灰度切换到新模型；旧模型继续双写一段时间，以便退回。

---

## 9. 可运维性
- **SLI / SLO**：
  - 重复售卖数，必须为 0（渠道导致的单独统计）
  - 占房成功率：下跌往往说明搜索数据过时
  - HELD → CONFIRMED 转化率：突然下跌通常是支付问题
  - 最老的过期 HELD < 2 分钟；PAYING 超过 30 分钟的数量
  - 只读副本延迟 P99 < 5 秒；每家酒店最后一次渠道同步时间
- **告警分级**：出现重复售卖、PAYING 大量堆积、预订写入失败时 page；缓存延迟和对账差异发 ticket。
- **Runbook（大量用户反馈"显示有房却订不到"）**：① 看副本延迟和缓存时间；② 看过期 HELD 是否没释放；③ 是否集中在某个渠道或酒店；④ 某个副本延迟过大就先摘除。

---

## 10. 成本
- **搜索是计算成本的大头**：流量约是预订的 500 倍。缓存命中率每提高一点，就能少几台只读副本。
- **数据库很小**：180 GB 库存加订单，一主两副本即可。
- **一次超卖的成本**：换酒店的差价、客服时间和流失的用户，通常远高于订单佣金。所以在最后几间房上多花一次实时确认是值得的。
- **少卖也是成本**：过于保守的阈值会让房间空着，这部分看不见，需要主动度量。

---

## 11. 组织与边界
- **预订团队**：库存、订单状态机，是"能不能订"的唯一裁决者。其他团队不能直接改库存表。
- **搜索团队**：只读副本上的查询、缓存和排序，不写库存。双方要约定表结构变更流程和延迟目标。
- **渠道团队**：对接酒店系统。各家接口质量差别很大，应有**准入标准**：是否支持幂等、查询和推送。
- **支付、收益管理**：超售上限和取消政策由收益团队负责，系统提供配置和审计。
- **安全与隐私**：
  - 每个接口都校验订单归属，防止改 `booking_id` 看到别人的行程。
  - 酒店只看到履约所需的信息，证件号、电话默认脱敏，查看完整信息要留审计记录。
  - 卡号不进入我方系统，由支付渠道保存。

---

## 12. 反向论证与常见追问
**何时不该这么设计**：单个酒店或诊所的预约 → 一个数据库加唯一约束就够，或直接买现成软件。

| 追问 | 回答要点 |
|---|---|
| "两个人同时订最后一间怎么办？" | 条件更新让后到的影响行数不足，整体回滚并返回 409。不需要分布式锁 |
| "为什么不用 Redis 锁？" | 写入只有几十 TPS，数据库完全够。锁会过期或在主从切换时丢失，最后还是要靠数据库检查 |
| "用消息队列串行处理来防超卖行不行？" | 可以，但不划算。同一房型进同一分区、逐条处理，确实没有并发；代价是用户要异步等结果、一条慢消息会堵住后面的，而消息重复和消费者切换时仍要靠数据库的幂等和条件检查。队列的强项是削峰，这里只有几十 TPS，没有峰可削。适合放在确认之后：通知、同步渠道 |
| "不用队列，还有什么方案？" | 先答数据库条件更新（首选），再答行锁和分布式锁。分布式锁能同步返回结果，但只用来减少冲突，锁过期后仍可能有两个请求同时写，所以写库时照样要带条件 |
| "为什么不用可串行化隔离级别？" | 可以，正确性也有保证，代价是冲突时事务失败要重试。条件更新更简单，默认隔离级别就够 |
| "用户付了钱但房没了？" | 开始付款后不按时间释放；先授权、确认后再扣款 |
| "其他平台同时卖同一家酒店怎么办？" | 跨公司没有共同的事务，只能缩短不一致的时间：以酒店 PMS 为准，经渠道管理系统同步；最后几间留缓冲或实时确认；仍然撞上就换酒店补差价 |
| "修改日期怎么做？" | 一个事务里先占新增的晚数，再释放不要的晚数；新日期不够就保留原订单。先取消再重订可能两头落空 |
| "热门城市某天特别火怎么办？" | 冲突分散在各酒店，单行通常撑得住；单个场馆开票才需要排队放行 |
| "搜索为什么不用 ES？" | 条件都是结构化的，PG 加 PostGIS 一条 SQL 就够；库存和价格变化频繁，不适合 ES。出现全文搜索需求再加，而且只放稳定字段 |
| "搜索为什么不要求强一致？" | 搜完到下单本来就隔了几分钟，再准也会过时，所以只在占房时保证正确 |

---

## 13. 参考
- [Booking.com：渠道超卖的原因与排查](https://developers.booking.com/connectivity/docs/con-faq-reservations-troubleshooting-overbookings)
- [Stripe：先授权后扣款及有效期](https://docs.stripe.com/payments/place-a-hold-on-a-payment-method)
- PostgreSQL：[排他约束](https://www.postgresql.org/docs/current/ddl-constraints.html#DDL-CONSTRAINTS-EXCLUSION)、[FOR UPDATE 与 SKIP LOCKED](https://www.postgresql.org/docs/current/sql-select.html)、[PostgreSQL 18 WITHOUT OVERLAPS](https://neon.com/postgresql/18/temporal-constraints)
- 延迟消息上限：[SQS](https://docs.aws.amazon.com/AWSSimpleQueueService/latest/SQSDeveloperGuide/sqs-message-timers.html)、[RocketMQ](https://rocketmq.apache.org/docs/featureBehavior/02delaymessage)
- 其他人的设计：[酒店预订架构](https://medium.com/nerd-for-tech/system-design-architecture-for-hotel-booking-apps-like-airbnb-oyo-6efb4f4dddd7)、[Airbnb](https://interviewnoodle.com/hotel-booking-system-design-airbnb-1283bbef71ac)、[视频讲解](https://www.youtube.com/watch?v=YyOXt2MEkv4)
- OOD 版本：[Hotel Management System](../../object%20oriented%20design/grok%20object%20oriented%20design%20interview/4.%20Source%20Codes/Hotel%20Management%20System/)
- 本仓库：[秒杀系统](./Design%20a%20Flash%20Sale%20System.md)、[支付系统](./Design%20a%20Payment%20System.md)、[分布式事务](../分布式事务.md)、[幂等实现](../幂等实现.md)

---

## 14. 原笔记：酒店预订系统
原来 README 里的笔记，文字保持原样。

<details>
<summary>展开原笔记</summary>

Example: Booking.com, Airbnb  
参考材料：  
* https://medium.com/nerd-for-tech/system-design-architecture-for-hotel-booking-apps-like-airbnb-oyo-6efb4f4dddd7
* https://www.youtube.com/watch?v=YyOXt2MEkv4
* https://interviewnoodle.com/hotel-booking-system-design-airbnb-1283bbef71ac
  
（原白板图已按你的要求删除，新架构图见第 5 节）  

上面的设计应该优化：不需要根据不同的可用日期重复每个相同的房间（room 表可以去掉 time 和 status 且 room_id 唯一），只需要在 order 表看看该房间是否已有冲突时间即可，查询可用房间的 SQL 如下：
```sql
-- 声明要搜索的时间段和条件
-- SET @check_in_date = '2024-12-20';
-- SET @check_out_date = '2024-12-27';
-- SET @hotel_id = 123;
-- SET @room_type = 'double_bed';
-- 
SELECT r.room_id, r.room_number, r.room_type
FROM rooms AS r
LEFT JOIN orders AS o ON r.room_id = o.room_id
  AND :check_in_date < o.end_date   -- 关键：把时间重叠条件放在 ON 子句里
  AND :check_out_date > o.start_date
WHERE
  r.hotel_id = :hotel_id
  AND r.room_type = :room_type
  AND o.order_id IS NULL; -- 关键：只选择没有找到重叠订单的房间
```

Other's Design  
![](../Hotel%20Booking%20System%20Design%202.png)  

OOD 还可以参考 [Hotel Management System](../../object%20oriented%20design/grok%20object%20oriented%20design%20interview/4.%20Source%20Codes/Hotel%20Management%20System/)  

</details>

**补充**（整合时新加）：上面的 SQL 没有过滤订单状态，已取消的订单也会占房；先查再订还有并发漏洞。修正后的写法见 [6.5](#65-其他变体座位民宿会议室)。
