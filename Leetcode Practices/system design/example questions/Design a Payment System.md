# 设计支付系统（Payment System）

**完成度**：✅ Staff 部分完成（样板题，结构见 [_TEMPLATE-Staff.md](./_TEMPLATE-Staff.md)）
**最近复习**：2026-12-18

---

## 0. 一句话问题定义
> **支付系统（Payment System）**：通过转移货币价值来结算金融交易的系统，广义上包括让交易成为可能的机构、工具、人员、规则、程序、标准和技术。本文只设计其中支持公司主营业务的一小块。

为一个电商 / 市场（Marketplace）平台设计**支付集成子系统**：代买家收款（Pay-in），记账，再向卖家付款（Pay-out）。

**Non-goals（主动收敛）**：
- 不自建 PSP / 支付网关 / 卡组织接入，因为 PCI-DSS Level 1 和收单资质是另一个量级的问题。
- 卡号不落我方系统，由 PSP 的托管支付页或 iframe 字段收集卡数据并返回 Token，把 PCI 范围压到最小（SAQ A，见 6.5）。
- 风控与合规检查（反欺诈、AML/CFT 等）只作为外部依赖调用，不展开设计。

> 面试开场要先讲清 Non-goals。Staff 面试官很在意候选人能否先把问题**缩小到可以讲深**的范围。

**资金流**：买家的钱先进入平台的账户（Pay-in），平台扣除佣金后再付给卖家（Pay-out）。
![Pay-in 与 Pay-out 资金流](../payment-system-0.webp)

**角色与名词**：
| 名词 | 含义 | 本文是否负责 |
|---|---|---|
| Payment Service | 接收支付事件，协调整个支付流程（风险检查、状态机、记账） | ✅ |
| Payment Executor | 通过 PSP 执行单个支付订单；一次支付事件可能包含多个支付订单（如购物车里有多个卖家） | ✅ |
| Ledger / Wallet | 账本记录每一笔资金变动；钱包是账户余额，由账本推导得出 | ✅ |
| PSP（Payment Service Provider） | 第三方支付平台，如 Stripe、Adyen、PayPal，负责对接卡组织和银行 | ❌ 外部 |
| 卡组织（Card Schemes） | Visa、Mastercard 等，制定规则（费率、拒付、3DS）并在发卡行和收单行之间转发授权与清算 | ❌ 外部，经由 PSP 间接对接 |
| AML / CFT | 反洗钱（Anti-Money Laundering）/ 反恐怖融资（Combating the Financing of Terrorism）法规要求的检查，识别洗钱、资助恐怖主义等犯罪活动。**只有通过检查的支付才会继续处理**。这类检查复杂且高度专业化，所以通常由第三方服务提供 | ❌ 外部，由 Risk Service 封装 |

---

## 1. 需求

### 功能需求
- **核心**：创建支付、查询支付状态、接收 PSP 异步结果（Webhook）、复式记账（Double-entry Ledger）、日终对账（Reconciliation）
- **扩展**：退款（Refund）、向卖家打款（Pay-out）、多 PSP 路由、多币种

### 非功能需求
| 维度 | 目标 | 理由 |
|---|---|---|
| 正确性 Correctness | **不重复扣款、不丢账**，每一分钱可追溯 | 错一笔就是资损加客诉，严重时还有监管风险；正确性优先于延迟和可用性 |
| 一致性 Consistency | 账本强一致；对下游（订单、通知）最终一致 | 账本是事实来源（Source of Truth），下游可以晚到，但不能错 |
| 可用性 Availability | 支付 API 99.95%；记账 99.99% | 支付不可用直接损失 GMV，但**宁可失败也不能错**（偏 CP） |
| 延迟 Latency | 创建支付 P99 < 2s（含 PSP 往返） | 主要耗时在 PSP，我方开销应 < 100ms |
| 持久性 Durability | 零丢失（RPO = 0） | 财务数据，同步复制 |
| 合规 Compliance | PCI-DSS（最小范围）、审计日志、数据保留 7 年 | 各地法规要求 |

---

## 2. 规模估算
```text
日支付笔数:        10M / day
平均 TPS:          10M / 10^5 ≈ 100 TPS
峰值 TPS:          × 10（大促）≈ 1,000 TPS
每笔账本分录:       ~4 条（PSP 应收 / 卖家应付 / 平台佣金 / PSP 手续费）
日增分录:          40M 行 × ~200B ≈ 8 GB/day
年增存储:          8 GB × 365 ≈ 3 TB，× 2（索引）× 3（副本）≈ 18 TB/year
保留期:            7 年（冷数据归档到对象存储）
```

**估算结论**（Staff 要点：数字要能推导出设计决策）：
1. **吞吐不是瓶颈**：1k TPS 写入，单个 PostgreSQL 主库加同步副本就能扛住。**不需要一开始分片**，分片带来的跨分片事务对账本是灾难。
2. **真正的增长压力是存储**：按时间分区（Partitioning by month），老分区归档，不按 TPS 分片。
3. **难点在正确性，不在规模**：设计精力应该放在幂等、状态机、对账上。

---

## 3. API 设计
```http
POST /v1/payments
Idempotency-Key: 7f3c...-uuid          # 客户端生成，24h 内有效
Content-Type: application/json

{ "order_id": "ord_123", "amount": 12999, "currency": "USD",
  "payment_method_token": "pm_tok_xxx" }

→ 202 Accepted
{ "payment_id": "pay_456", "status": "PROCESSING" }
```
```http
GET  /v1/payments/{payment_id}               # 客户端轮询或刷新
POST /v1/webhooks/psp/{psp_name}             # PSP 回调，验签后处理
POST /v1/payments/{payment_id}/refunds       # 同样要求 Idempotency-Key
```

**设计要点**：
- **金额用整数最小货币单位**（`12999` 表示 129.99 USD），绝不用浮点数。注意不同币种的小数位不同，JPY 是 0 位。
- **返回 202，不承诺同步结果**：PSP 可能超时或需要 3DS 验证，状态由状态机驱动。有些支付还会被 PSP 转入人工审核，几小时后才有结果，这期间保持 PROCESSING，前端提示"处理中"，结果由 Webhook 或主动查询带回。

**幂等键（Idempotency Key）与"恰好一次"（Exactly-once）**：
- **为什么需要**：客户端没收到响应时，无法区分"请求没到"和"响应丢了"，只能重试；没有幂等，重试就可能重复扣款。
- **恰好一次 = 至少一次 + 至多一次**：**重试**保证请求至少被处理一次，**幂等**保证重复的请求至多生效一次，合起来就是**效果上的恰好一次**，幂等是其中的关键。
- **幂等键是什么**：由**客户端生成**的唯一值，通常用 UUID，通过 HTTP 标头传递，一段时间后过期（本文为 24 小时）。Stripe（`Idempotency-Key`）和 PayPal（`PayPal-Request-Id`）都采用这种做法。
- **重试时复用同一个 key**：服务端见过这个 key，就直接返回上一次的结果，不再执行扣款。用户发起一次新的支付时才生成新 key。
- **同一个 key 配上不同的请求体，返回 422**：把请求体哈希和 key 一起存下来，防止客户端 bug 误用 key。
- 同样的思路也用在另外两处：调用 PSP 时用 `psp_idempotency_key`（见 6.1），消费消息和 Webhook 时按事件 ID 去重（见 6.2、6.5）。

![幂等键：首次请求与重试](../payment-system-4.webp)

---

## 4. 数据模型
存储选型：**PostgreSQL**（或 MySQL InnoDB；传统金融机构也常用 Oracle、DB2、SQL Server）。核心支付数据必须放在支持 ACID 事务的关系型数据库里。理由是需要 ACID、唯一约束、行锁，数据量在单集群能力内，而且团队熟悉。暂不选 Spanner / CockroachDB：在单 Region 阶段，它们的跨区域一致性收益抵不上成本和运维复杂度（见第 8 节的演进）。

**副本同步与读写路由**（账本要求强一致，不能读到旧余额或旧状态）：
| 方案 | 优点 | 代价 |
|---|---|---|
| A. 读写都走主库，副本只用于容灾 | 简单，没有复制延迟带来的旧读 | 读能力受限于单个主库，副本资源平时闲置 |
| B. 用共识算法（Paxos / Raft）同步副本，如 CockroachDB、YugabyteDB、Spanner | 自动故障转移，可跨 Region，可水平扩展 | 每次写入都要等多数派确认，延迟更高；运维和成本更高 |

- **选择**：A，并配一个**同步复制**的备库来满足 RPO = 0。峰值只有 1k TPS，单个主库撑得住读写。报表、对账这类能容忍延迟的读取，可以走异步只读副本，这样副本也不完全闲置。
- **何时改选**：需要跨 Region 写入，或者单个主库撑不住时，改用 B（见第 8 节 v3）。

```sql
-- 支付意图：业务层面的"一次支付"
CREATE TABLE payment_intents (
  id               BIGINT PRIMARY KEY,
  merchant_id      BIGINT       NOT NULL,
  order_id         VARCHAR(64)  NOT NULL,
  idempotency_key  VARCHAR(64)  NOT NULL,
  request_hash     CHAR(64)     NOT NULL,          -- 检测 key 被复用
  amount_minor     BIGINT       NOT NULL CHECK (amount_minor > 0),
  currency         CHAR(3)      NOT NULL,
  status           VARCHAR(16)  NOT NULL,          -- 见状态机
  version          INT          NOT NULL DEFAULT 0, -- 乐观锁
  created_at       TIMESTAMPTZ  NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ  NOT NULL DEFAULT now(),
  UNIQUE (merchant_id, idempotency_key),
  UNIQUE (merchant_id, order_id)                   -- 一个订单只有一个有效支付意图
);

-- 支付尝试：对 PSP 的每一次调用（一个 intent 可能换卡重试，或切换 PSP）
CREATE TABLE payment_attempts (
  id                   BIGINT PRIMARY KEY,
  intent_id            BIGINT       NOT NULL REFERENCES payment_intents(id),
  psp                  VARCHAR(32)  NOT NULL,
  psp_idempotency_key  VARCHAR(64)  NOT NULL UNIQUE, -- 发给 PSP 的幂等键，重试时不变
  psp_reference        VARCHAR(128),                 -- PSP 返回的交易号
  status               VARCHAR(16)  NOT NULL,
  error_code           VARCHAR(64),
  created_at           TIMESTAMPTZ  NOT NULL DEFAULT now()
);

-- 复式记账：只追加（Append-only），永不 UPDATE / DELETE，更正通过反向分录完成
CREATE TABLE ledger_entries (
  id            BIGINT PRIMARY KEY,
  txn_id        BIGINT       NOT NULL,             -- 同一 txn 下借贷之和必须为 0
  account_id    BIGINT       NOT NULL,
  direction     CHAR(1)      NOT NULL CHECK (direction IN ('D','C')),
  amount_minor  BIGINT       NOT NULL CHECK (amount_minor > 0),
  currency      CHAR(3)      NOT NULL,
  created_at    TIMESTAMPTZ  NOT NULL DEFAULT now()
) PARTITION BY RANGE (created_at);

-- 事务性发件箱（Transactional Outbox）：与业务数据同一事务写入，异步投递到 MQ
CREATE TABLE outbox (
  id            BIGSERIAL PRIMARY KEY,
  aggregate_id  BIGINT       NOT NULL,
  event_type    VARCHAR(64)  NOT NULL,
  payload       JSONB        NOT NULL,
  created_at    TIMESTAMPTZ  NOT NULL DEFAULT now(),
  published_at  TIMESTAMPTZ
);
```

**复式记账（Double-entry Bookkeeping）**：
- **原则**：每一笔交易都至少记两条分录，分别记入**同一账本里的不同账户**，一方记借方（Debit），另一方记贷方（Credit），并且**借方总额 = 贷方总额**。
- **借和贷不等于加和减**：资产、费用类账户借方增加；负债、收入类账户贷方增加。
- **例子**：买家支付 129.99 USD，平台佣金 10%，PSP 手续费 2.9% + 0.30 USD。同一个 `txn_id` 下记 4 条分录：

| 账户 | 类型 | 借方 D | 贷方 C |
|---|---|---|---|
| PSP 应收款（PSP 之后会结算给我方的钱） | 资产 | 125.92 | |
| PSP 手续费 | 费用 | 4.07 | |
| 应付卖家 | 负债 | | 116.99 |
| 平台佣金收入 | 收入 | | 13.00 |
| **合计** | | **129.99** | **129.99** |

- **为什么是准确记账的基础**：
  - **钱不会凭空出现或消失**：每一分钱都有来源和去向，可以端到端追溯。
  - **错误能被发现**：漏记一条或金额写错，借贷就不相等，立刻暴露；单式记账只改一个余额，错了也看不出来。
- **它的局限**：借贷相等只说明账本**自身**没有矛盾，不能说明账本和现实一致。例如整笔交易漏记，或者两边写错了同样的金额，账仍然是平的。所以还需要和外部对账（见 6.3）。

**落地要点**：
- **账户余额（Wallet / Balance）是账本的投影（Projection）**，不是事实来源。可以由一张 `account_balances` 表在同一事务里更新，以便快速读取，但对账时以 `ledger_entries` 为准。
- 借贷平衡校验：在应用层写入同一 `txn_id` 的分录时校验 `SUM(D) = SUM(C)`，再加一个每日离线校验作为兜底。

---

## 5. 高层架构
```mermaid
flowchart LR
  C[Client / Checkout] -->|Idempotency-Key| GW
  subgraph INT[内部系统 Internal：我方负责]
    GW[API Gateway] --> PS[Payment Service]
    PS --> RISK[Risk Service]
    PS --> EX[Payment Executor]
    WH[Webhook Handler] --> PS
    subgraph DB[Payments DB：同一个库，一个本地事务]
      PAY[(支付数据<br/>intents / attempts / outbox)]
      LED[(账本 Ledger<br/>ledger_entries)]
      WAL[(余额 Wallet<br/>account_balances)]
    end
    PS --> DB
    DB -->|Outbox Relay / CDC| MQ[[Kafka]]
    MQ --> ORD[Order Service]
    MQ --> NOTI[Notification]
    RECON[Reconciliation Job] --> DB
  end
  subgraph EXT[外部系统 External：第三方]
    AML[风控 / AML 服务商]
    PSP1[PSP A]
    PSP2[PSP B]
    CS[Card Schemes<br/>Visa / Mastercard]
    PSPFILE[(PSP 结算文件)]
  end
  RISK --> AML
  EX -->|psp_idempotency_key| PSP1
  EX --> PSP2
  PSP1 --> CS
  PSP2 --> CS
  PSP1 -. webhook .-> WH
  PSP1 -. 每日生成 .-> PSPFILE
  PSPFILE --> RECON
```

**读图要点**：
- **内外分界**：跨过边界的调用都可能超时、重复或乱序，不能和内部调用放进同一个事务，只能靠幂等键、状态机和对账来保证正确。
- **账本和余额不是独立服务**：初期它们与支付数据在同一个库里，由一个本地事务同时更新。等 v2 把 Ledger 拆成独立服务后，才各自拥有数据库（见 6.2 和第 8 节）。

**状态机**（所有状态迁移都用 `UPDATE ... WHERE status = :expected AND version = :v`，保证迁移原子且单向）：
```mermaid
stateDiagram-v2
  [*] --> CREATED
  CREATED --> PROCESSING: 发送到 PSP
  PROCESSING --> SUCCEEDED: PSP 成功
  PROCESSING --> FAILED: PSP 明确拒绝
  PROCESSING --> UNKNOWN: 超时 / 网络错误
  UNKNOWN --> SUCCEEDED: 主动查询 / Webhook / 对账
  UNKNOWN --> FAILED: 主动查询 / Webhook / 对账
  SUCCEEDED --> [*]
  FAILED --> [*]
```

**Happy path**：
1. 在一个事务里插入 `payment_intent`（status = CREATED）。如果唯一约束冲突，说明是重复请求，直接返回已有结果。
2. 风险检查（反欺诈、AML/CFT）通过后，生成 `payment_attempt` 和 `psp_idempotency_key`，状态迁移为 PROCESSING。
3. 调用 PSP 并得到成功结果。在**一个本地事务**里完成：状态改为 SUCCEEDED、写入账本分录、写入 outbox 事件 `PaymentSucceeded`。
4. Outbox Relay 把事件投递到 Kafka，订单服务消费后把订单标记为已支付（消费端也要幂等）。

---

## 6. Deep Dive

### 6.1 PSP 超时：最危险的"未知状态"
- **问题**：调用 PSP 超时，钱可能已经扣了，也可能没扣。如果当作失败处理，用户重试就会**重复扣款**；如果当作成功处理，就会**发货不收钱**。
- **方案对比**：
  - A. 超时即失败，让用户重试 → 重复扣款，❌
  - B. 超时后用**同一个 `psp_idempotency_key`** 重试 → 依赖 PSP 支持幂等（Stripe、Adyen 都支持），✅ 但重试也可能再次超时
  - C. 引入 **UNKNOWN 状态**，后台主动查询 PSP、等待 Webhook，最终靠对账兜底 → ✅ 最稳妥
- **选择**：B + C 组合。原则是**未知状态绝不能被猜成已知状态**。
- **何时改选**：如果某个 PSP 不支持幂等键也不支持查询接口，就不能自动重试，只能进入人工队列。接入这类 PSP 之前，应把"是否支持幂等和查询"作为准入条件，这也是 Staff 应该推动的跨团队标准。

```java
PaymentResult execute(PaymentAttempt attempt) {
    try {
        PspResponse resp = pspClient.charge(attempt.toRequest(),
                                            attempt.getPspIdempotencyKey()); // 重试时 key 不变
        return resp.isSuccess() ? markSucceeded(attempt, resp) : markFailed(attempt, resp);
    } catch (TimeoutException | IOException e) {
        markUnknown(attempt);                       // 不要猜结果
        statusPoller.schedule(attempt.getId(), backoff(1, MINUTES)); // 主动查询，指数退避
        return PaymentResult.pending(attempt.getIntentId());
    }
}
```

### 6.2 支付、账本、订单之间的一致性
> 总体思路：**内部服务之间**靠本地事务和"至少一次投递 + 幂等消费"达到一致；**与外部 PSP 之间**无法共享事务，靠幂等重试加对账。

- **问题**：支付成功后要同时更新状态、记账、通知订单服务。跨服务没法用本地事务。
- **方案对比**：
  - A. 2PC / XA → 无法覆盖外部 PSP；跨服务 XA 会长时间持锁，可用性差，❌
  - B. 先写 DB，再直接发 MQ → 两步之间崩溃会**丢事件**（双写问题），❌
  - C. **Transactional Outbox**：状态、账本、事件放在同一个本地事务里，再由 Relay 或 CDC（如 Debezium）投递，至少一次送达；消费端用 `event_id` 去重 → ✅
- **选择**：C。Payment 和 Ledger 在初期**放在同一个数据库**，这样一个本地事务就能保证"状态和账本"一致，这是刻意的边界选择。
- **何时改选**：当 Ledger 需要独立成平台（服务多条业务线、由财务团队负责），就拆成独立服务。Payment 和 Ledger 之间改为 Saga（Orchestration）：Payment 发 `RecordPayment` 命令，Ledger 按 `txn_id` 幂等处理，失败时发补偿分录，不回滚。参见 [编排与协同](../编排与协同.md)、[分布式事务](../分布式事务.md)。

### 6.3 对账（Reconciliation）：最后一道防线
- **问题**：支付链路大量使用异步通信，我方这样做是为了性能，PSP 和银行也偏好异步。异步通信**不能保证消息一定送达，也不能保证一定有响应**，那么怎么确认各方的数据是对的？
- **答案是对账**：定期比较相关系统之间的状态，验证它们是否一致。幂等和重试负责减少出错，对账负责发现漏网的错误，所以它是最后一道防线。
- **依据是结算文件（Settlement File）**：PSP 或银行通常每天晚上发给客户，内容包括账户余额，以及当天该账户上发生的所有交易。对账系统解析文件，再和账本逐笔比较。
- **三层对账**：
  1. **内部一致性**：每日校验账本借贷平衡；钱包余额（投影）和按账本重算的结果一致，两者可能因 bug 或漏更新而出现偏差。
  2. **内部 vs PSP**：解析 PSP 的日结算文件，按 `psp_reference` 和我方 `payment_attempts` 逐笔比对金额、状态、手续费。
  3. **PSP vs 银行**：比对资金实际到账（通常由财务系统负责）。
- **差异分类处理**：
  - 我方 UNKNOWN、PSP 成功 → 自动修复为 SUCCEEDED 并补记账（这一步通过状态机迁移完成，不直接改数据）
  - 我方 SUCCEEDED、PSP 无记录 → **高危**，冻结相关资金并人工处理
  - 金额或手续费不一致 → 进入财务人工队列，用反向分录调整
- **自动修复的边界**：原因明确、处理方式固定的差异才自动修复；原因不明或涉及金额调整的，由**财务团队人工处理**，处理结果同样以反向分录入账。人工处理中反复出现的类型，再逐步做成自动规则。
- 对账结果要**量化**：差异笔数、差异金额、自动修复率。这几项是给财务和管理层的核心指标。

### 6.4 失败支付的处理：重试队列与死信队列
- **问题**：失败的原因各不相同，全部重试会浪费调用甚至触发发卡行风控，全部不重试又会损失本可以成功的支付。
- **先分类，再处理**：

| 类型 | 例子 | 处理 |
|---|---|---|
| 可重试 | 被限流（429）、连接未建立、PSP 明确表示未受理 | 进入**重试队列（Retry Queue）**，指数退避加随机抖动，并限制最大次数 |
| 不可重试 | 卡被盗、卡号无效、余额不足 | 直接标记 FAILED 并落库，提示用户换卡 |
| 结果未知 | 请求已发出但超时，或 PSP 返回 5xx（可能已经扣款） | **不属于失败**，进入 UNKNOWN（见 6.1） |

- 重试超过上限，或者重试中变为不可重试的错误，进入**死信队列（Dead Letter Queue, DLQ）**，由人工或专门任务排查。DLQ 深度要有告警（见第 9 节）。
- 重试时始终使用同一个 `psp_idempotency_key`。用户换卡属于新的 `payment_attempt`，要用新的 key。

![重试队列与死信队列](../payment-system-3.webp)

### 6.5 支付安全（Payment Security）
- **问题**：支付系统的攻击面不只是卡号泄露，还包括伪造回调、篡改金额、盗卡测试和内部人员作恶。
- **卡数据收集方式对比**：

| 方案 | 卡数据是否经过我方 | PCI 自评范围 | 代价 |
|---|---|---|---|
| A. PSP 托管支付页（跳转）或 PSP 提供的 iframe 字段 | 否 | SAQ A（最小） | 页面定制受限 |
| B. 我方页面自己收集卡号，由浏览器直接提交给 PSP（Direct Post） | 不经过服务端，但经过我方页面 | SAQ A-EP（明显更大） | 我方页面被注入脚本就会泄露卡号 |
| C. 卡号经过我方服务端 | 是 | SAQ D 或 Level 1 审计 | 合规成本最高，换来的是完全控制 |

- **选择**：A。注意 iframe 方案**不等于前端不用管安全**：外层页面被注入脚本，仍然可能用假表单骗走卡号，所以要用 CSP 限制脚本来源，并监控页面脚本变化。
- **何时改选**：多 PSP 路由要求 Token 不绑定单一 PSP 时，优先用独立的第三方卡库（Vault）或 Network Token，最后才考虑 C。

托管支付页流程（第 9 步的 Webhook 才是可信结果，第 7、8 步的浏览器跳转可以被伪造或中断）：
![PSP 托管支付页流程](../payment-system-2.webp)

- **其他威胁与对策**：

| 威胁 | 对策 |
|---|---|
| 伪造或重放 Webhook | 用**原始请求体**验证签名（HMAC），校验时间戳（例如只接受 5 分钟内），再按事件 ID 去重 |
| 客户端篡改金额 | 金额以服务端的订单为准，不信任客户端传入的 `amount`，不一致就拒绝 |
| 越权查询或退款 | 每个接口校验资源归属；退款单独授权，大额退款需要双人审批（Maker-Checker） |
| 盗卡测试（Card Testing） | 按用户、IP、设备、卡指纹限流，配合风控和验证码；高风险交易触发 3DS |
| 密钥泄露 | PSP 密钥放在 KMS 或 Secrets Manager，按环境隔离，定期轮换，禁止写入代码和日志 |
| 内部人员改账 | 账本库账号只授予 INSERT 和 SELECT；人工调账走反向分录加审批，全程留审计日志 |
| 敏感数据泄露 | 传输用 TLS，存储加密；日志脱敏，只保留卡号后四位和 Token |

---

## 7. 失败模式与恢复
| 故障场景 | 影响 | 检测 | 止损 | 修复 |
|---|---|---|---|---|
| PSP 超时 / 部分故障 | 支付成功率下降，UNKNOWN 堆积 | 按 PSP 统计成功率、P99、UNKNOWN 数量及最老时长 | 熔断该 PSP，**新支付**路由到备用 PSP（已发出的支付不能切换） | 状态轮询、Webhook、对账 |
| Webhook 重复 / 乱序 / 丢失 | 状态迁移错误 | Webhook 验签失败率、处理延迟 | 状态机只允许单向迁移，忽略过期事件 | 主动查询加对账兜底 |
| 用户狂点"支付" | 重复扣款 | 同一 order_id 的重复请求数 | `UNIQUE(merchant_id, order_id)` + Idempotency-Key | — |
| Outbox Relay 停止 | 订单长时间"未支付"，客诉 | Outbox lag（最老未发布事件的年龄） | 告警，订单页提示"支付处理中" | Relay 恢复后补发（至少一次） |
| 下游消费重复 | 重复发货或重复通知 | 消费端去重命中率 | 消费端按 event_id 幂等 | — |
| 主库故障 | 支付不可写 | DB 健康检查 | 同步副本自动 Failover（RPO = 0） | 切换期间的请求由客户端带同一 key 重试 |
| 错误发布导致记账错误 | 资损 | 对账差异突增、借贷不平告警 | 回滚发布，暂停 Pay-out | 写反向分录更正，**绝不 UPDATE 账本** |
| 整个 Region 故障 | 全站无法支付 | 多区域探活 | 见第 8 节 v3（主动-被动切换） | — |

---

## 8. 演进路径
- **v0（初创期，GMV 很小）**：直接用 Stripe Checkout 或 Payment Links，我方只存 `payment_intent` 引用和 Webhook 结果。**不自建账本**，以 Stripe Dashboard 为准。2 周可上线。
- **v1（业务成型）**：自建 Payment Service、Ledger、Outbox 和对账，接单一 PSP，也就是本文主体方案。
  - 触发信号：需要 Marketplace 分账或卖家打款，财务需要自有账本出报表，或者 Stripe 的数据已无法满足审计要求。
- **v2（规模化、多市场）**：多 PSP 智能路由（按成本、成功率、地区）、本地支付方式、Pay-out。Ledger 独立成平台服务。
  - 触发信号：PSP 费率谈判空间（见第 10 节）、新市场需要本地收单、单一 PSP 故障造成过重大损失。
- **v3（多 Region）**：账本按账户归属 Region 单点写入（Home Region），跨 Region 采用主动-被动模式；或者评估 Spanner / CockroachDB。
  - 触发信号：数据驻留（Data Residency）法规，或 Region 级 SLO 要求。

**v0 → v1 迁移（核心难点）**：
1. **影子账本**：v1 账本与 Stripe 并行运行 N 周，只记账、不作为事实来源。
2. **历史回填**：从 Stripe Balance Transactions API 回填历史分录。
3. **每日对账**：比对影子账本与 Stripe，差异连续 2 周为零才切换。
4. **按商户灰度**切换事实来源；回滚预案是切回 Stripe 数据，影子账本继续运行。

---

## 9. 可运维性
- **SLI / SLO**：
  - **支付授权成功率**（按 PSP、卡组织、国家分维度）。这是**最重要的业务 SLI**，跌幅超过基线 2% 就应该 page。技术指标全绿时，它也可能在下跌，比如某个发卡行批量拒付。
  - API 可用性 99.95%，P99 延迟
  - UNKNOWN 状态数量和最老时长（超过 30 分钟则 page）
  - 对账差异金额（大于 0 发 ticket，超过阈值则 page）
  - Outbox lag、DLQ 深度
- **Runbook（PSP 成功率骤降）**：① 看 PSP 状态页，判断是否只影响单一 PSP；② 开启熔断，把新流量切到备用 PSP；③ 盘点 UNKNOWN 积压，确认轮询正常；④ 通知客服和财务。
- **压测**：大促前用 PSP 沙箱加 Mock 压测到 3 倍峰值。注意 PSP 本身也有速率限制（Rate Limit），要提前申请提额。

---

## 10. 成本
```text
GMV:          10M 笔/天 × 平均 $30 ≈ $300M/天
PSP 手续费:    ~2.9% + $0.30/笔 ≈ $8.7M + $3M ≈ $11.7M/天
基础设施:      DB 集群 + 服务 + Kafka ≈ 每月数万美元量级
```
**结论**：基础设施成本相对 PSP 手续费**可以忽略**（相差 3～4 个数量级）。所以：
- 优化 0.1% 的费率（多 PSP 路由、本地收单、Network Token 等），收益远超任何基础设施优化。
- **授权成功率提升 1%，相当于直接增加 1% 的 GMV**，这是多 PSP 路由真正的商业理由。
- Staff 的价值在于把技术方案和这些数字挂钩，比如"多 PSP 的复杂度换来每年 $X 的收益"，以此推动决策。

---

## 11. 组织与边界
- **Payments Platform 团队**：负责 Payment Service、PSP 集成和路由，对外提供 API 和事件。
- **Ledger 团队**（v2 后独立）：和**财务团队**共同负责，账务规则（科目表 Chart of Accounts）由财务定义，工程团队负责实现。
- **Risk 团队**：作为独立服务。接口约定为同步调用加超时降级策略，需要明确风控不可用时是放行还是拒绝，这是业务决策，不是技术决策。
- **业务方**（Checkout、订单）：只通过 API 和事件集成，**禁止直接读支付库**。
- **跨职能**：安全团队负责 PCI 合规；法务和合规团队负责数据保留与驻留；客服需要一个支付状态查询工具。

---

## 12. 反向论证：何时不该这么设计
- **日支付量在几千笔以下、没有分账需求** → 直接用 Stripe 或 Stripe Connect。自建账本加对账至少需要 2～3 名工程师长期维护，对这个阶段是净负收益。
- **可能被挑战："为什么不用事件溯源（Event Sourcing）加 Kafka 做账本？"** → 账本写入量很小（1k TPS），关系型数据库的 ACID 和唯一约束更简单、更好审计。复式账本本身已经是 Append-only 的"事件日志"，不需要再加一层。
- **可能被挑战："为什么不一开始就用 Spanner 或分片？"** → 估算显示单个主库足够。过早分片会让同一笔交易的分录跨分片，破坏本地事务。等 Data Residency 或 Region 级 SLO 成为硬需求时再演进（见第 8 节 v3）。
- **可能被挑战："Exactly-once 怎么保证？"** → 分布式系统里没有真正的恰好一次投递。我们的做法是**至少一次投递 + 幂等处理 = 效果上的恰好一次**，在 PSP、消息、Webhook 三层都这样做（原理见第 3 节）。

---

## 13. 参考
- [Designing a Payment System — The Pragmatic Engineer](https://newsletter.pragmaticengineer.com/p/designing-a-payment-system)
- 幂等键文档：[Stripe Idempotent requests](https://docs.stripe.com/api/idempotent_requests)、[PayPal Idempotency](https://developer.paypal.com/api/rest/reference/idempotency/)
- [Stripe: Designing robust and predictable APIs with idempotency](https://stripe.com/blog/idempotency)
- [PCI SSC FAQ：为什么 Direct Post 用 SAQ A-EP，而 iframe 或跳转用 SAQ A](https://pcisecuritystandards.org/faq/articles/Frequently_Asked_Question/Why-is-SAQ-A-EP-used-for-Direct-Post-while-SAQ-A-is-used-for-iFrame-or-URL-redirect)
- [OWASP Webhook Security Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Webhook_Security_Cheat_Sheet.html)
- 视频：[支付系统设计 1](https://www.youtube.com/watch?v=9bjwfntoRGU&list=PLdQDWw95rTMduhc9_KvM6nsm2x-7zsYvK&index=1)、[ByteByteGo 支付系统](https://www.youtube.com/watch?v=olfaBgJrUBI)、[PCI-DSS](https://www.youtube.com/watch?v=dlK7jec2rXo)
- 本仓库：[幂等实现](../幂等实现.md)、[分布式事务](../分布式事务.md)、[编排与协同](../编排与协同.md)

**延伸：SWIFT 跨境支付**。SWIFT 传递的是银行之间的**付款报文**，本身不搬运资金，资金结算靠银行之间的代理行账户完成。向海外卖家打款（Pay-out）时会间接用到它，所以到账慢，而且中间行可能扣费，对账时要允许这类差异。
![SWIFT 跨境支付](../swift.png)
