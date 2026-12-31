# System Design Fundamentals

https://www.algoexpert.io/systems/fundamentals  
[相关代码链接](https://github.com/yihaoye/stem-notes/tree/master/e-software-architecture/Systems-Design)  
* Client—Server Model
* Network Protocols
  * IP, TCP, HTTP/S
* Storage
  * Disk
  * Memory
* Latency And Throughput
  * ![](./Latency%20And%20Throughput.png)
* Availability
  * SLA/SLO, SLA is agreement about `How many Nines` availability guarantee between system provider (e.g. Cloud Provider AWS) and customer (e.g. Cloud User), SLO is component of SLA.
  * How many Nines? Availability = 99.999% is High Availability / HA System. Which part of system require High Availability?
  * Redundancy, avoid single point of failure.
  * ![](./High%20Availability.png)
* Caching
  * Can be each level of the system (e.g. client, server, db etc)
  * Write through caching / write back caching
  * Be careful with stale data in cache
  * LRU
* Proxies
  * Reverse Proxy - Agent represent/hide Server，对所代理的服务器负责。（例子：网关、静态资源缓存、负载均衡、限流器、防火墙等等）
  * (Forward) Proxy - Agent represent/hide Client，对客户端负责。（例子：[VPN](./VPN.gif) 等等）
  * ![](./forward-proxy-vs-reverse-proxy.jpeg)
* Load Balancers
* Hashing
* Relational Databases
* Key-Value Stores
* Specialized Storage Paradigms
* Replication And Sharding
* Leader Election
  * [共识机制/算法（Consensus Algorithm）](https://draveness.me/consensus/)如 Paxos、Raft。
  * 难点在于多个计算节点同时达成共识/一致性（如拜占庭问题、非拜占庭问题），因为分布式系统有各种非常复杂的情况：如节点失效或网络通信收到干扰甚至阻断以及运行速度的差异
  * CAP 理论 - 不能同时保证强一致性、高可用性和分区容错性，每一个系统只能在这三种特性中选择两种
  * 第三方实现、自定义共识机制/算法的工具：Zookeeper、Etcd（KV 数据库，保证强一致性、高可用性）。[基于 Etcd 的 Leader Election 简易实现代码示例](./example%20questions/Leader%20Election.md)
* Peer-To-Peer Networks
  * 几种 P2P 核心算法及其优缺点（[带中心化 Tracker 服务器的 BitTorrent 协议](https://paaatrick.com/2019-07-07-network-protocol-p2p/)、[DHT 的 Kademlia 协议](https://zhuanlan.zhihu.com/p/40286711)、[Gossip 协议 - 又称流行病协议](https://zhuanlan.zhihu.com/p/41228196)）
  * ![](./Peer-To-Peer%20Networks.png)
* Polling And Streaming
  * Polling - 客户端定时请求服务端（缺点在于用户多且需要实时获取事件更新的场景下，服务端可能承担过多无效负载）
  * Streaming / Pushing - [Server-Sent Events (SSE)](https://stackoverflow.com/questions/5195452/websockets-vs-server-sent-events-eventsource)、websocket、long lived connection, i.e. 无间断地监听 socket 是否有其他机器（如服务器主动发送数据）传输过来的数据 (可供两个机器互相通讯，socket 原理上是计算机里的一个可读写文件)，场景如 Polling 的缺点场景、IM 等
* [Configuration](./Configuration.md)
  * 配置即系统或应用需用到的存放在某个独立文件中（而不是代码程序逻辑里）的参数（parameters）或常量（constants）的集合
  * 格式通常是 JSON 或 YAML
  * 根据实际情况权衡使用静态配置或动态配置
    * 静态配置（与项目本地源代码放一起，通常只适合不敏感、低风险的数据，比如版本号、前端依赖）
    * 动态配置（完全与源代码分离的，比如是另外一个服务，有时可以通过 UI 界面供工程师动态地更新配置，更安全，比如存放重要的密钥，缺点是不容易测试或及时检测到变更需更复杂的设计）
* Rate Limiting
  * Attacks Protect
    * DoS - 海量请求导致 Server cannot handle real request any more。
    * DDoS - 和 DoS 不同的是第一个 D 是分布式（Distributed）的意思 - 即无法鉴别为某个组织或用户的 DoS 攻击
  * Function/Feature
    * VIP - identify by user, some may have higher request threshold
  * IP, Region etc
  * 可以通过 Redis 来实现分布式系统的 Rate Limiting（某个微服务有多个实例，单个实例通过自己的内存实现 Rate Limiting 无法保证，因为下一相同来源请求可能被负载均衡分配到另一个实例，而该实例的内存此时未记录该请求的 header、ID 和相关次数、时间，所以不会 Rate Limiting）
  * Rate Limiting 可以根据需要设计得非常复杂，比如 指定时间里可以接指定数量请求、With Tiers 等等
* Logging And Monitoring
  * Logging
    * 记录系统的真实经历事件（系统操作或用户操作），比如需要 debug 一些生产上的不好重现的事故
    * 日志系统，会收集所有日志信息（比如 fmt.print() 或 log.info()、log.error() 这类编程语言打印的日志或报错）到一个数据库，可供工程师稍后进行回顾
    * 日志的两种主要格式
      * Syslog
      * JSON
    * 辅助日志平台如 Google Stackdriver（现更名为 Google Cloud Operations）、AWS CloudWatch 等等
  * Monitoring
    * 可视化地（比如 Metric）监控系统（整体或某个服务）健康、性能、状态
    * 按不同的时间范围展示可视化
    * 设置阀值、频率报警以及通知系统（比如 Slack）
    * 使用数据库（比如 Time-series 数据库）
    * 可视化工具如 Grafana
    * 保留时间
* Publish/Subscribe Pattern
* MapReduce
  * 代码诠释
    * Python 诠释
      * `map(f, [x1, x2, x3, x4]) = [f(x1), f(x2), f(x3), f(x4)]`
      * `reduce(f, [x1, x2, x3, x4]) = f(f(f(x1, x2), x3), x4)`
    * [Node.js 代码示例 MapReduce 编程模型](https://github.com/yihaoye/stem-notes/tree/master/e-software-architecture/Systems-Design/map_reduce)，其中的 `run.sh` 脚本扮演着`中央控制器`的角色。
  * 大规模数据集的运算处理场景 - 此时需要 horizontally scale system，即引入大量机器、服务器并行进行运算处理分割的子任务/子数据然后归并结果以降低总处理时间，这非常困难，因为分布式（文件）系统的服务器有的可能会遭遇机器宕机或网络卡顿等等一系列问题，所以设计系统时还要考虑该分布式系统的容错性。[MapReduce](./mapreduce-osdi04.pdf) 就是为了解决这个问题的。MapReduce 是一种编程模型，是一种编程方法，抽象理论。
  * 可以使用 MapReduce 处理的大数据需满足 2 个条件：数据处理任务可以通过 Map 步骤和 Reduce 步骤进行分割和归并（归约、重组）。MapReduce 的主要思想，都是从函数式编程语言借鉴的，还有从矢量编程语言借来的特性。其实现是指定一个 Map（映射）函数，用来把一组键值对映射成一组新的键值对，指定并发的 Reduce（归约）函数，用来保证所有映射的键值对中的每一个共享相同的键组。 
  * 有一个中央控制器通讯、监控整个系统里所有的 Map 和 Reduce 及其他工作机器，知道哪部分分割子数据/子任务在哪个机器，以及输出的终点。
  * 因为数据集太大，所以一般不迁移数据，而是把每块分割的子数据留在相应的机器中，并把 Map 程序迁移到那些机器进行本地运算并生成 MapReduce 模型的中间键值对。MapReduce 模型的中间键值对非常重要，因为归并过程仰赖于它们。MapReduce 的思想就是 “分而治之”：
    * Mapper 负责“分”，即把复杂的任务分解为若干个“简单的任务”来处理。“简单的任务”包含三层含义：一是数据或计算的规模相对原任务要大大缩小；二是就近计算原则，即任务会分配到存放着所需数据的节点上进行计算；三是这些小任务可以并行计算，彼此间几乎没有依赖关系。
    * Reducer 负责对 Map 阶段的结果进行汇总。至于需要多少个 Reducer，用户可以根据具体问题，比如 Hadoop 通过在 mapred-site.xml 配置文件里设置参数 mapred.reduce.tasks 的值，缺省值为 1。
    * 一个比较形象的语言解释 MapReduce：两个人要数图书馆中的所有书。一个数 1 号书架，一个数 2 号书架。这就是 Map。如果人越多，数书就更快。完成后人们回到一起，把所有人的统计数加在一起。这就是 Reduce。
  * 可靠且容错 - 当一个 Map 或 Reduce 操作失败时，只需要重新将其执行一次（中央控制器会去监控执行），但是要注意一个 Map 或 Reduce 操作应保证幂等。
  * 整个 MapReduce 实际使用中最重要最需要关心的是要执行的 Map、Reduce 程序以及它们的输入输出，因为其他具体的分布式系统的问题由 MapReduce 框架（比如 Hadoop）或库去解决。
  * 以下是应用 MapReduce 统计各字母出现次数的简单示例： ![](./MapReduce%20Example.png)
* Security And HTTPS


## API Design
* 与系统设计并肩而非其子集（通常企业面试系统设计或 API 设计）
* 与系统设计共享许多共性
* 网站系统、产品功能都是通过 API 构建的，有的公司提供的 API 本身就是产品（比如 Stripe），所以 API 很重要
* API 任意细节的设计都要谨慎（比如参数的顺序），因为依赖该 API 的用户增长后，更改和删除 API 将变得困难、麻烦，所以一些大企业（如 Google）对 API 设计会做许多 review、检查
* 背景知识：HTTP、JSON、YAML、ACL（Access-Control List）
* 关键知识：
  * [Pagination](https://www.youtube.com/watch?v=poqTHxtDXwU&list=PLl-K7zZEsYLluG5MCVEzXAQ7ACZBCuZgZ&index=8) ![](./api-pagination.jpeg)
  * CRUD Operations
    * Field Mask - 客户端显式列出要改或要读的字段，如 `update_mask=name,address.city`（路径相对于资源本身），常见于 gRPC / Protobuf（[`google.protobuf.FieldMask`](https://github.com/protocolbuffers/protobuf/blob/main/src/google/protobuf/field_mask.proto)）
      * 何时引入：
        * 需要：资源字段多，且多个客户端各改一部分或版本不一（字段还会持续增加）；gRPC / Protobuf 的更新接口需要明确清空字段；读取时部分字段很大或计算昂贵，且各调用方要的字段不同
        * 不需要：字段少且只有一个自家客户端，PUT 或普通 PATCH 即可；JSON API 能区分“没传”和 null，且不需要把 null 当作值保存时，JSON Merge Patch 通常就够
        * 不适用：有业务含义的状态变更（如取消订单、退款）应设计成专门的操作（如 `POST /orders/{id}:cancel`），而不是让客户端直接改状态字段
      * 更新（配合 PATCH）：解决部分更新的歧义，让服务端能区分“没传”和“要清空”（proto3 普通标量字段不加 `optional` 时，分不清“没传”和默认值）
        * 在 mask 里且有值：更新
        * 在 mask 里但没值：清空
        * 不在 mask 里：不动
      * 读取：只返回需要的字段，减少传输，也可跳过昂贵的查询。思路类似 GraphQL 但更轻量。如果只有少数几种固定组合，Google [AIP-157](https://google.aip.dev/157) 更推荐用 view 枚举（如 `BASIC` / `FULL`）
      * 对比：PUT 整体替换，旧客户端可能抹掉它不认识的新字段；JSON Merge Patch（[RFC 7396](https://www.rfc-editor.org/rfc/rfc7396)）用 null 表示删除，因此无法把字段的值设为 null
      * 注意：
        * 校验路径，更新时遇到未知字段应报错；只读字段不可改（Google [AIP-161](https://google.aip.dev/161) 的规范是忽略而不是报错，这样读写可用同一个 mask）；按字段检查权限
        * 不能防止并发覆盖同一字段，仍需 etag / 版本号
        * 约定不传 mask 时的行为（Google [AIP-134](https://google.aip.dev/134) 的规范是只更新有值的字段，`*` 才是整体替换）
        * 数组只能整体指定，不能用下标改单个元素；要写明是替换还是追加（Protobuf 的默认定义是追加，实现可以改成替换）
  * 幂等性 - 会被重试、且重复执行有实际损失的操作才需要幂等键，见[何时需要、何时不需要幂等键](./幂等实现.md#何时需要何时不需要幂等键)
  * Error / Exception
    * 返回报错时，最佳实践是都包含状态码，另外如果包含错误信息的话，最好不要直接返回错误栈的原信息（因为会泄漏内部服务信息，有安全隐患），而是给定和业务逻辑相关的描述信息
  * 权限控制
* 其他知识：
  * 防抖 debounce - 客户端（常规途径）通过[延迟函数](../algorithms/medium/2627%20Debounce.ts)实现，服务端如果是异步则通过 delay job 且以最后一个请求为准（本质和客户端一样）、同步则通过分布式 KV + TTL 实现（单个实例的话可以通过内存 KV TTL 实现）并以第一个请求为准（但是因为经典的 debounce 语义定义为 last event wins，而服务端同步很难实现 last event wins，所以这种情况下可能称之为 deduplicate / singleflight 更准确）。注意 debounce 与幂等性不是同一概念
* 考核过程
  * 询问关于系统的哪个功能、部分，询问系统规模，询问 API 消费细节
  * 列出每个 API 概要 / outline（列出 API 所依赖的 entity、资源，比如 Twitter API 依赖 tweet 资源或 entity，又比如 Stripe 依赖支付、客户等资源或 entity。entity 的细节要包括需要哪些属性、字段及其数据类型），列出 API 的 endpoint、请求参数（必要或可选）、返回响应，但是不需要实现逻辑细节（或者只需要写出一些关键逻辑）
  * 或者写下 API in swagger format（前提是询问面试官可接受的格式与写法），[代码示例](https://github.com/yihaoye/stem-notes/tree/master/e-software-architecture/Systems-Design/api_design/example)
  * 讲出 API 设计方案、决定的原因（没有对错，重在沟通）
  * API 版本、路径等设计的最佳实践
* 练习方式
  * 看大公司的 API 文件，学习如何设计（比如 [Stripe](https://stripe.com/docs/api)、[Google](https://cloud.google.com/apis)、[Twitter](https://developer.twitter.com/en/docs/twitter-api)）
  * 尝试写常见公司（Google、Stripe、Twitter、Uber、Youtube 等等）的 API，然后对照实际的 API 询问自己的设计是否更好或决策想法
* ![](./REST%20API%20Design.jpeg)
* ![](./effective-safe-api-design.jpeg)
* ![](./secure-api.jpeg)
* ![](./api-security.gif)
* ![](./API%20Architectural%20Styles%20Comparison.jpeg)
* ![](./api-protocols.jpeg)
  * 新一代的 RPC 框架 gRPC 支持流，其中一个调用不仅包括一个请求和一个响应，还可以是随时间的一系列请求和响应。
    * ![](./gRPC.jpeg)
  * 使用二进制编码格式的自定义 RPC 协议可以实现比通用的 JSON over REST 更好的性能。但是，RESTful API 还有其他一些显著的优点：方便实验和调试（只需使用 Web 浏览器或命令行工具 curl，无需任何代码生成或软件安装即可向其请求），能被所有主流的编程语言和平台所支持，还有大量可用的工具（服务器，缓存，负载平衡器，代理，防火墙，监控，调试工具，测试工具等）的生态系统。由于这些原因，REST 似乎是公共 API 的主要风格。 RPC 框架的主要重点在于同一组织拥有的服务之间的请求，通常在同一数据中心内。
  * GraphQL，主要解决了一些传统 API 的问题，包括过度获取数据、多个端点、版本控制和文档理解等。在实现上，GraphQL 服务端需要定义 Schema、实现解析器、处理查询请求等步骤，以提供客户端所需的数据查询和操作功能。简而言之其通过优化客户端与服务端之间的数据传输冗余（也适用于两个服务端之间的调用），提高了网络 IO 的效率和性能。
* ![](./api-performance-improve.jpeg)
  
  
## 补充
[其他人的笔记参考](https://github.com/Gaitz/Note/blob/master/raw-note/items/SystemDesign_1.md)  
