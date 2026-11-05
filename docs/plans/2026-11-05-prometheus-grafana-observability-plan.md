# Sub2API 完整监控体系方案：Prometheus + Grafana

**日期：** 2026-11-05  
**状态：** 待实施方案，本次只新增本文档。  
**代码基线：** feature/erkai，HEAD 02ecaaba5；工作区还包含尚未提交的订阅余额支付改动。  
**Goal：** 建立能解释请求体验、上游质量、资源瓶颈和计费可靠性的监控体系，并用告警指导处理。  
**Architecture：** Go 服务直接暴露进程内 Prometheus 指标；基础设施通过 exporter 采集；Prometheus 存储并计算规则，Grafana 展示，Alertmanager 发送通知。现有 Ops 保留业务明细能力。  
**Tech Stack：** Go/Gin、database/sql/Ent、go-redis、Prometheus client_golang、Prometheus、Grafana、Alertmanager、PostgreSQL/Redis/node exporters；日志和追踪分阶段加入。

## 1. 推荐结论与边界

建议采用“业务埋点 + 基础设施 exporter + 统一看板告警”的架构。

只装 Prometheus、Grafana 和 exporter，可以看到 CPU、内存、数据库和 Redis，却看不到真实首字、流中断、渠道重试及扣费失败；因此需要给现有后端增加观测接口。监控本身不改变选路、费率、支付或扣费结果，也不依赖调度插件才能工作。

第一阶段就覆盖 APIKEY 主路径、SSE、WebSocket、订阅/余额计费、PostgreSQL 和 Redis。日志检索与分布式追踪属于完整方案的一部分，按第二、第三阶段落地，避免在单台机器同时堆叠过多组件。

沿用你之前提供的 **12C / 32GB / 1TB NVMe** 作为容量讨论的假设；这不是对目前服务器配置的实时核验，也不重写现有数据库、Redis 参数。

- 6 万 RPM ≈ 1,000 RPS；1 万同时在途请求与平均 10 秒请求时长对应的是稳态近似关系，短时峰值仍需单独压测。
- 指标用于判断能否承载目标流量，不能凭安装监控保证达到该容量。
- 生产推荐把 Prometheus/Grafana 放在另一台监控机；同机部署可先试运行，但需要独立磁盘预算和资源上限。
- 监控主机与业务主机一起宕机时，同机 Alertmanager 也无法通知。因此生产验收必须包含一个位于故障域之外的存活检查。
- 本方案依据当前工作区，不假定其他分支的智能调度插件已经合入。

## 2. 当前代码已有的能力

| 能力 | 当前源码 | 已有内容 | 接入方式与缺口 |
|---|---|---|---|
| 基础健康检查 | backend/internal/server/routes/common.go | /health 固定返回 200 | 保留存活含义，新增独立就绪检查，不把它当成 DB/Redis 正常的证据 |
| HTTP 路由与中间件 | backend/internal/server/router.go；routes/gateway.go | 请求日志、协议路由、鉴权、入口拒绝记录 | 新增归一化 HTTP 指标及语义请求生命周期 |
| Ops 系统采集 | backend/internal/service/ops_metrics_collector.go | CPU、内存、连接池、DB/Redis 健康、SQL 统计、任务心跳 | 最低约 60 秒，带集群 leader 锁并写 DB；不能代替每个应用副本的 Prometheus 指标 |
| Ops 聚合/告警/日志 | ops_aggregation_service.go、ops_alert_evaluator_service.go、ops_system_log_sink.go | 聚合表、邮件告警、日志批量落库 | 保留历史明细，避免相同告警双重通知；运行队列与丢弃计数可以复用 |
| 渠道监控 | channel_monitor_service.go、channel_monitor_v2_aggregator.go | V1 主动探测、V2 被动聚合、历史查询 | Prometheus 不在抓取时重复历史回填；探测流量与用户流量分开 |
| 调度器 | openai_account_scheduler.go | 选号次数、粘性命中、切换次数、总耗时与均值快照 | 复用计数；分位数必须新增 Histogram，不能由平均值反推 |
| WebSocket | openai_ws_pool.go、openai_ws_client.go、openai_ws_v2/metrics.go | 连接复用、新建、排队、重试等原子快照 | 复用计数，补连接数、每轮请求结果、连接年龄和故障分类 |
| 用量记录队列 | usage_record_worker_pool.go | 队列、worker、提交/完成/丢弃/同步回退计数 | 复用 Stats；任务是无 error 返回的函数，池里的“成功”不等于业务扣费成功 |
| 计费结算 | gateway_usage_billing.go、openai_gateway_usage.go、repository/usage_billing_repo.go | 余额/订阅/混合结算、幂等和提交结果 | 在真实提交结果处记录；不能按入队次数或使用日志行数冒充扣费次数 |
| 数据访问 | repository/db_pool.go、http_upstream.go；service/billing_cache_service.go | database/sql 池、Redis 池、缓存、上游客户端 | 池快照直接采集；调用延迟在有界操作名上补埋点 |
| 鉴权失效 | auth_cache_invalidation_outbox.go、api_key_auth_cache_impl.go | outbox 积压、失效订阅连接健康 | 后台刷新快照，不能直接在 Collect() 中调用会读 DB 的 Health() |
| 幂等/安全审计 | idempotency_observability.go；securityaudit/prompt_metrics.go | 进程内计数快照 | 直接适配，禁止把审计的用户、请求哈希等作为标签 |
| 支付 | payment_order.go、payment_fulfillment.go；工作区 payment_wallet_subscription.go | 外部支付、开通重试、余额购买事务 | 支付成功与订阅交付分别计数；余额转套餐不重复计为现金收入 |
| 部署 | deploy/docker-compose.yml、config.example.yaml | 应用、PostgreSQL 18、Redis 8 示例 | 增加独立监控 Compose 文件，复用业务网络，不替换现有业务 Compose |

当前未发现标准 /metrics 路由或直接使用 prometheus/client_golang 的业务埋点。go.mod 中存在间接 OpenTelemetry 依赖，这不代表已经具备完整遥测。

## 3. 总体架构

~~~mermaid
flowchart LR
    A[应用副本 A /metrics] --> P[Prometheus]
    B[应用副本 B /metrics] --> P
    N[node_exporter / cAdvisor] --> P
    D[postgres_exporter] --> P
    R[redis_exporter] --> P
    H[Blackbox 外部探测] --> P
    P --> G[Grafana 看板]
    P --> M[Alertmanager]
    M --> U[邮件 / Webhook 通知]
    L[脱敏结构化日志] --> C[Grafana Alloy]
    C --> K[Loki 可选]
    K --> G
    T[OpenTelemetry 采样追踪] --> C
    C --> V[Tempo 可选]
    V --> G
~~~

数据分为三个层次：

1. **每实例运行指标**：请求、重试、队列、连接池、GC、goroutine。每个实例单独抓取，查询时按需要 sum、max 或加权计算。
2. **集群共享状态**：账号可用数、待交付订单数、对账差异等。由一个后台采样 owner 读取，输出 Gauge 与采样时间；不能让每个副本重复导出后再求和。
3. **事件明细**：request_id、具体账号、原始错误、订单等留在受控的 Ops/日志中，通过看板跳转查看；不会全部铺成 Prometheus 标签。

### 3.1 应用指标端口

建议新增独立监控 listener，容器内 9091：

- /metrics：独立 Prometheus Registry，不经过 JWT、计费、业务数据库鉴权和 API 限流。
- /livez：进程可响应，不依赖 PostgreSQL/Redis。
- /readyz：启动迁移完成、关键初始化完成、未进入 draining；必要依赖的检查结果来自有时限的后台缓存。
- 就绪依赖检查初始每 5 秒一次、单项超时 1 秒、结果超过 10 秒视为未知；每实例复用一个检查循环，不在每次探针请求中重新访问依赖。
- 原有业务端口 /health 保持兼容，不直接改为依赖检查，以免已有重启策略在 DB 故障时把所有应用反复重启。
- Redis 是否导致整体 not-ready，按实际配置的硬依赖来定；有合法降级路径时展示 degraded 指标，不能一刀切。
- Docker 模式监听容器 0.0.0.0:9091，但不发布宿主机公网端口；裸机默认 127.0.0.1:9091。
- 跨机器抓取使用私网/VPN、防火墙和 TLS/mTLS 或独立抓取凭证。凭证从 secret 文件读取，不放 Git。
- 端点输出只读内存快照。DB 断开、Redis 超时、插件卡死时，/metrics 仍应在预算内返回。
- 可选监控配置错误不得让业务服务启动失败；应打出明确启动日志并由目标缺失告警发现。业务自身配置错误仍按原逻辑处理。

### 3.2 多实例与共享采样

- Prometheus 直接抓取每个副本地址，禁止通过随机负载均衡入口抓 /metrics。
- instance 来自 scrape target；不要在每条业务指标中再添加随机 instance UUID。
- 新增 ClusterStateSampler，后台固定间隔查询有界共享状态。单实例部署默认只有一个 owner；多实例启用独立租约与故障切换。
- 仅 owner 发布共享 Gauge，owner 丢失租约后停止发布；保留 owner 状态与 snapshot_last_success_timestamp_seconds。
- Grafana 共享状态按 cluster + 业务维度取有效新鲜快照，切换重叠时取 max，不对不同副本的同一共享状态求和。
- 快照过期必须显示“数据过期”，不能继续把旧值当实时值，不能把采样失败变成 0。
- 从共享状态采样得到的是 Gauge，不伪装成每副本递增 Counter；逐事件 Counter 只由真正执行该事件的实例记录。

## 4. 指标口径：先统一含义，再画图

### 4.1 用户请求、上游尝试、计费事件是三回事

例：用户发起 1 次请求，渠道 A 发生 502，重试渠道 B 成功，最后扣订阅配额。

| 指标层 | 正确结果 |
|---|---|
| 用户请求 | 1 次，最终成功 |
| 上游尝试 | 2 次，其中 1 次失败 |
| 调度切换 | 1 次 |
| 结算 | 1 次，资金来源 subscription |
| 再次提交同一计费记录 | replay 增加，不增加新扣费金额 |

这些层次不能相加。业务可用性以用户最终结果为准；渠道质量以上游每次尝试为准。

### 4.2 HTTP 状态与业务结果分别记录

HTTP 200 不代表流式请求成功，WebSocket 101 也不代表一轮对话成功。

统一最终 outcome：

- success：协议明确正常结束；
- upstream_error：上游超时、5xx、上游认证/配额配置错误、流中断等；
- internal_error：本服务错误或 panic；
- capacity_reject：无可用账号、系统并发容量耗尽等；
- business_reject：正常鉴权/参数/套餐/用户配额拒绝；
- client_cancel：已识别的客户端主动取消；
- unclassified：尚未实现语义判定，绝不能默认归 success。

上游自己的 429 归上游质量失败；用户触发本站合理限流归 business_reject；本站资源耗尽产生的拒绝归 capacity_reject。通过固定原因枚举区分，不从 HTTP 状态码直接猜。

请求在入口创建一个观测对象，所有结束路径共用 FinishOnce。中间件兜底记录 panic、未分类提前返回；协议 handler 负责明确结果，避免重复计数。

### 4.3 延迟与卡死

| 名称 | 测量区间 | 注意事项 |
|---|---|---|
| E2E duration | 入口到本次 HTTP/语义请求结束 | 包含排队、重试、上游与下游写入 |
| Queue wait | 进入并发队列到获得名额/失败 | 分用户并发队列、账号队列、WS 池队列 |
| Selection latency | 一次调度选择的起止 | 必须保留重试次数 |
| Upstream TTFB | 每次实际上游调用开始到响应头 | 使用 httptrace 区分连接等待、DNS、连接、TLS |
| Gateway TTFT | 入口到首个有效语义输出成功写向客户端 | 排除 SSE 心跳、注释、响应元数据和单纯 HTTP 头 |
| Attempt TTFT | 当前上游尝试开始到有效输出 | 用来比较上游质量，不混入前一次重试时间 |
| Stream gap | 相邻有效语义输出间隔 | 单次请求记录最大 gap；不要每个 token 更新 Histogram |
| Active age/stall | 当前请求年龄、无进展时间、等待首字数量 | 用于发现还没结束的卡死请求，不能只看已完成请求 Histogram |

有效输出按协议适配：文本/推理或工具调用增量可属于进展，纯心跳不属于进展；工具等待与推理模型应有独立 workload_class/SLO 阈值。图片/视频任务用完成时间，不冒充首字时间。

现有 FirstTokenMs 的计时起点和成功写出语义需要逐适配器核对。不能直接把所有现有字段改名为“用户端 TTFT”；服务端也无法测出字节真正到达用户屏幕的时间。

WebSocket 分为“长连接生命周期”和“连接内一轮请求”两套指标。一个 30 分钟连接可以包含多轮业务请求；101 和连接建立次数不进入请求成功率分母。

TTFT 只在实际出现首字时 Observe，同时单独统计首字未出现就失败/取消/超时的数量。看板必须同时展示未首字比例，否则 p95 会因慢请求失败而虚假变好。

### 4.4 模型与渠道身份

- platform：固定平台枚举；未知平台归 other。
- endpoint：固定协议族，如 responses、chat_completions、messages、embeddings、images、videos、count_tokens；禁止将动态 URL 直接作为标签。
- model_class：管理员维护的有限映射，默认按协议/模型系列归类；原始请求模型和真实上游模型可不同。
- group_id 是销售/权限分组；channel_id 是渠道管理中的 ID；account_id 才是具体上游凭证账号。三者不能混用。
- 默认看板按分组和渠道管理 ID 聚合；具体 APIKEY 上游账号可按 allowlist 开启低维计数。
- 精确模型映射、账号名称、上游 Base URL 和真实模型名通过受控管理页查询，不下放到普通用户看板。

## 5. 指标清单

以下 sub2api_* 名称为拟新增契约；exporter 原生指标以最终锁定版本的实际输出为准，不保证第三方看板 ID 可直接套用。

类型约定：C=Counter，G=Gauge，H=Histogram。所有时长统一秒，容量统一字节，累计量带 _total。job、instance、cluster 为抓取目标标签。

### 5.1 网关与客户体验

| 指标 | 类型 | 业务标签 | 用途 |
|---|---|---|---|
| sub2api_http_requests_total | C | route, method, status_class | 面板与 API HTTP 状态 |
| sub2api_http_request_duration_seconds | H | route, method | 常规 HTTP 耗时；WS 握手单独记录 |
| sub2api_gateway_requests_started_total | C | platform, endpoint, transport | 入口接收量 |
| sub2api_gateway_requests_total | C | platform, endpoint, transport, outcome | 最终语义结果，每个请求一次 |
| sub2api_gateway_slo_requests_total | C | platform, result=good/bad | 经过明确排除规则后的 SLO 分母/分子 |
| sub2api_gateway_inflight | G | platform, endpoint, transport | 当前在途请求，不等于 TCP 连接数 |
| sub2api_gateway_request_duration_seconds | H | platform, endpoint, transport | E2E p50/p95/p99 |
| sub2api_gateway_ttft_seconds | H | platform, endpoint, model_class | 用户视角首字 |
| sub2api_gateway_no_first_output_total | C | platform, endpoint, reason | 没等到首字的失败 |
| sub2api_gateway_stalled_requests | G | platform, phase | 当前首字等待/流停滞数量 |
| sub2api_gateway_oldest_inflight_seconds | G | platform, phase | 最老未完成请求 |
| sub2api_gateway_client_cancellations_total | C | platform, phase | 主动取消趋势 |
| sub2api_gateway_ingress_rejections_total | C | route_family, reason | 未进入 handler 的拒绝 |
| sub2api_gateway_tokens_total | C | platform, token_type | 已知 input/output/cache 等用量 |
| sub2api_gateway_usage_unknown_total | C | platform, reason | 上游未返回用量，避免把未知当免费 |

可增加独立低维 family：sub2api_group_requests_total{group_id,outcome}。不要将 group_id 再叠加到所有上述 Histogram。

### 5.2 上游渠道与调度

| 指标 | 类型 | 标签 | 用途 |
|---|---|---|---|
| sub2api_upstream_attempts_total | C | platform, endpoint, result | 每次实际上游尝试 |
| sub2api_upstream_failures_total | C | platform, reason | timeout、rate_limit、auth、connect、tls、5xx、stream_truncated 等 |
| sub2api_channel_attempts_total | C | channel_id, result | 渠道管理维度质量 |
| sub2api_channel_ttft_seconds | H | channel_id, model_class | 仅有限渠道集合，超过预算降为汇总 |
| sub2api_upstream_connection_wait_seconds | H | platform | 连接池排队 |
| sub2api_upstream_connect_duration_seconds | H | platform, phase | DNS/TCP/TLS 分段 |
| sub2api_upstream_body_read_errors_total | C | platform, reason | 收到响应头后发生的读取错误 |
| sub2api_scheduler_selections_total | C | platform, result, mode | 选择成功、无候选、失败 |
| sub2api_scheduler_selection_duration_seconds | H | platform | 调度尾延迟 |
| sub2api_scheduler_switches_total | C | platform, reason | 切换/重试放大 |
| sub2api_scheduler_sticky_hits_total | C | layer | previous_response/session 等 |
| sub2api_scheduler_queue_wait_seconds | H | resource | 用户/账号名额等待 |
| sub2api_scheduler_queue_depth | G | resource | 排队压力 |
| sub2api_scheduler_snapshot_age_seconds | G | platform | 调度快照陈旧程度 |
| sub2api_scheduler_outbox_lag_seconds | G | queue | 变更传播滞后 |
| sub2api_accounts_state | G | platform, state | 共享快照：可用、限流、熔断、过期等 |
| sub2api_upstream_rate_multiplier | G | account_id | 可选、受限账号集合的上游倍率 |
| sub2api_upstream_rate_sample_age_seconds | G | account_id | 与倍率配对，过期数据不能当实时成本 |

具体账号诊断默认关闭精细 Histogram；受控账号集合可提供 attempts/failures/TTFT 样本数与总耗时。Top-K 展示不等于低基数：全量采集后再 topk 仍然已经产生全部时间序列。不要每分钟更换 Top-K 标签造成持续 churn。

上游 HTTP 埋点必须等 response body EOF、Close、读失败时再结束生命周期；只在 RoundTrip 返回时结束会漏掉长流和流中断。所有响应体关闭路径都要测试。插件转发或专用 WS 客户端必须经过等价观测接口，不能因为绕开 http_upstream.go 而缺数据。

### 5.3 SSE、WebSocket与异步任务

| 指标 | 类型 | 说明 |
|---|---|---|
| sub2api_stream_max_gap_seconds | H | 每个请求结束记录一次最大语义 gap |
| sub2api_stream_terminations_total{reason} | C | complete、client_cancel、read_error、idle_timeout |
| sub2api_ws_connections{state} | G | active/idle，实例本地连接 |
| sub2api_ws_turns_total{result} | C | 一轮请求结果 |
| sub2api_ws_pool_acquires_total{result} | C | reuse/create/wait/fail |
| sub2api_ws_pool_wait_seconds | H | 等待连接 |
| sub2api_ws_reconnects_total{reason} | C | WS 重建与 fallback |
| sub2api_async_jobs{kind,state} | G | 图片/视频等待处理、处理中任务数 |
| sub2api_async_job_duration_seconds{kind,result} | H | 任务端到端耗时 |
| sub2api_async_oldest_job_age_seconds{kind,state} | G | 卡住的任务 |
| sub2api_async_lease_recovery_total{kind} | C | 超时 lease 回收 |

暂不引入每个请求一个新监控 goroutine。流状态使用已有生命周期回调及有界、分片状态表，由单一轻量 watchdog 扫描。终态及时删除；watchdog 仅观测，不擅自取消业务。

### 5.4 计费、余额、订阅与支付

| 指标 | 类型 | 说明 |
|---|---|---|
| sub2api_usage_queue_depth / capacity | G | 用量待处理数与上限 |
| sub2api_usage_queue_wait_seconds | H | 入队到开始执行 |
| sub2api_usage_tasks_total{result} | C | 完成、取消、panic、失败 |
| sub2api_usage_tasks_dropped_total{reason} | C | queue_full、pool_stopped 等实际丢弃 |
| sub2api_usage_sync_fallback_total | C | 队列溢出后同步回退 |
| sub2api_billing_settlements_total{funding_source,result} | C | committed/replayed/failed，资金来源 balance/subscription |
| sub2api_billing_settlement_duration_seconds | H | 真实结算耗时 |
| sub2api_billing_hybrid_fallbacks_total{reason} | C | 配额不足转余额 |
| sub2api_billing_charged_usd_total{funding_source} | C | 已提交的收费趋势；重放不增加 |
| sub2api_billing_upstream_estimated_cost_usd_total{platform} | C | 上游估算成本，明确不是结算账单 |
| sub2api_billing_cost_unknown_total{reason} | C | 价格未知、倍率过期等 |
| sub2api_billing_reconciliation_mismatches{kind} | G | 后台对账发现差异 |
| sub2api_billing_reconciliation_last_success_timestamp_seconds | G | 对账新鲜度 |
| sub2api_payment_orders_total{order_type,payment_type,result} | C | 下单/支付事件 |
| sub2api_payment_fulfillments_total{order_type,result} | C | 开通/充值到账结果 |
| sub2api_payment_webhooks_total{provider,result} | C | 验签、金额不符、重复、处理失败 |
| sub2api_payment_unfulfilled_orders | G | 已支付未交付的订单 |
| sub2api_payment_oldest_unfulfilled_seconds | G | 交付延迟 |
| sub2api_wallet_purchases_total{result} | C | 余额购买、余额不足、重放、回滚 |

必须遵守：

- 捕获 UsageBillingApplyResult 的真实提交状态；两套 RecordUsage 入口都要覆盖。单纯 worker 完成、日志成功、上游成功均不能代替结算成功。
- 钱包购买与外部充值是不同资金事件；充值 + 余额购套餐不能累计为两笔现金收入，返利也不能重复。
- 金额精度和财务明细仍以 PostgreSQL 为准。Prometheus Counter 不具备事务持久性，提交后进程崩溃或抓取间隔内重启可能漏掉观测值；不用它开账单。
- 对账任务按游标/封账水位分段，等待异步入账宽限期后比较。简单模式、不计费任务、幂等重放和合法取消按明确规则排除。
- 当前哪些业务表足以证明“响应成功但没有计费”需验证：如果缺少独立的持久化请求事件，只能告警队列丢失/已知待处理，不能宣称可以完整重建所有漏账。
- 如后续需要严格可恢复的计费 outbox，应另立业务可靠性变更，不以“监控埋点”的名义偷偷改变扣费流程。
- 不把用户余额、订单号、API Key ID 放入标签。

### 5.5 运行时、连接池、缓存与后台工作

直接注册 Go/process collector，补充：

- sql.DB.Stats：open/in_use/idle/max_open；WaitCount、WaitDuration 和连接关闭原因累计量。WaitCount 是累计等待次数，不是正在等待的人数。
- Redis PoolStats：total/idle/stale/timeouts/hits/misses 等，先按锁定 go-redis 版本核对字段语义；采集本地对象，不额外 PING 每条指标。
- sub2api_dependency_operations_total、sub2api_dependency_operation_duration_seconds：dependency=db/redis，operation 用固定业务名或命令类别；不带 SQL 文本/Redis key。
- sub2api_cache_requests_total{cache,result}：auth、pricing、group_rate、billing、scheduler；local/redis 命中层级有限枚举。
- sub2api_auth_invalidation_pending、oldest_age_seconds、subscriber_connected；反映管理员禁用 Key 后的传播健康。
- sub2api_jobs_total{job_name,result}、sub2api_job_duration_seconds{job_name}、sub2api_job_last_success_timestamp_seconds{job_name}；覆盖 OAuth 刷新、订阅过期、支付补偿、订单过期、备份、清理、聚合、账号倍率探测和平台额度刷盘。job 标签保留给 Prometheus scrape job。
- sub2api_plugin_rpc_total、duration_seconds、process_up：只使用固定插件能力/受限插件 ID，不传凭证和请求正文。
- sub2api_telemetry_dropped_total{component,reason}、snapshot_age_seconds、label_overflow_total：监控自身丢数也要可见。

已有进程累计快照由自定义 Collector 用 CounterValue 直接暴露，不能每次抓取把旧累计值再 Add 一次。可重建对象的计数器归属必须统一到进程 Registry，或明确记录重建导致的 reset。

## 6. PostgreSQL、Redis、主机的完整监控

### PostgreSQL

采用 prometheus-community/postgres_exporter，使用独立监控账号与受限权限。按锁定版本官方文档授权，通常以 pg_monitor 为基础，不使用应用写账号或超级用户。

关注连接总数与上限、active/idle in transaction、长事务、锁等待、deadlock、事务吞吐、数据库大小、表膨胀趋势、autovacuum、WAL/checkpoint、磁盘 I/O 和复制状态（只有启用复制才告警）。

- 应用连接池是否等连接，与 PostgreSQL 服务端是否忙，必须在同一看板并列。
- pg_stat_statements 可选启用；重启/扩展安装单独安排。默认不向 Prometheus 暴露 SQL 正文和任意 queryid 的无限集合；慢 SQL明细留在数据库诊断工具中。
- pg_stat_io 等视图按真实 PostgreSQL 版本启用；本仓库示例是 PostgreSQL 18，不代表每个部署都已升级。
- 轻量采集 15–30 秒，重查询/表级膨胀 5–15 分钟。设置 statement_timeout 与连接数限制，监控查询不抢占业务连接池。
- 复制槽保留 WAL、数据库盘空间、备份新鲜度和最近一次恢复演练都需要告警。

### Redis

采用 redis_exporter，并区分服务端指标与应用 Redis 客户端池指标。

关注 used_memory、maxmemory、RSS/碎片、blocked_clients、connected_clients、rejected_connections、evicted_keys、expired_keys、hit/miss、网络、命令耗时、持久化状态、fork 耗时与复制滞后。

- maxmemory=0 表示未设上限，不能直接做 used/maxmemory 除法。
- 本系统 Redis 承担并发名额、缓存和协调等多种作用，发生 eviction 即应调查，不能把它仅视为可随意淘汰的普通缓存。
- AOF/RDB/复制相关规则只在相应功能配置为开启时触发。
- 禁止为监控使用 KEYS *，默认不开启 key 扫描、逐账号 key 查找和逐请求 Redis 写入。
- 账号密码走只读 secret；按实际 exporter 命令集合配置 ACL。观察 MONITOR 流量不在生产常驻采集方案中。

### 主机/容器/入口

- node_exporter：CPU、load、内存、swap、磁盘空间/inode、磁盘等待、网卡、TCP 重传与文件描述符。
- cAdvisor：容器 working set、CPU throttling、OOM/重启迹象、网络和容器文件系统；抑制无用容器标签与镜像 digest churn。
- Linux 宿主机采集使用实际宿主 /proc、/sys、cgroup 挂载；在 macOS Docker Desktop 看到的是虚拟机指标，不能用来替代服务器验收。
- Caddy/Nginx 入口指标按实际入口选一种；HTTP 合成探测、TLS 证书剩余寿命、DNS 与公网可达性由 Blackbox/外部探针补足。
- 模型合成请求带独立 source=synthetic，低频、短输出、有费用上限，并与真实用户 SLO/计费趋势分离；不自动对全部上游发收费请求。

官方 exporter 的参数和支持范围以选定发行版本验证：[PostgreSQL exporter](https://raw.githubusercontent.com/prometheus-community/postgres_exporter/master/README.md)、[Redis exporter](https://github.com/oliver006/redis_exporter)、[node exporter](https://prometheus.io/docs/guides/node-exporter/)、[cAdvisor](https://prometheus.io/docs/guides/cadvisor/)。

## 7. 标签、Histogram 与资源预算

标签不是越多越好。每一种标签组合都是独立时间序列；大量账号 × 模型 × 分组 × 错误 × bucket 会迅速放大内存。[Prometheus 标签规范](https://prometheus.io/docs/practices/instrumentation/)

### 必须禁止的标签

API Key、Base URL、URL query、用户/邮箱/IP、session_id、request_id、order_id、原始 SQL、Redis key、原始错误文本、提示词、任意用户输入的模型名。

### 默认控制策略

| 维度/预算 | 初始建议 |
|---|---|
| endpoint/route | 固定注册路由模板；404 统一 unmatched |
| platform | 代码枚举，未知 other |
| model_class | 最多 16 个配置分类，超出 other |
| group_id | 最多 128 个明确配置 ID，只用于少数低维 family |
| channel_id | 最多 128 个明确配置 ID；同一 family 不再叠账号/分组 |
| account_id | 默认不采精细 Histogram；需要时按稳定 allowlist 启用 |
| reason/outcome | 固定枚举；不接受原始错误字符串 |
| 单应用实例 | 目标 ≤15,000 series，抓取保护上限 30,000 samples |
| 全站第一阶段 | 目标 ≤50,000 active series，100,000 为扩容/降维审查线 |

上限是设计起点，实施时用实际配置和生成的 exposition 计算最坏情况。应用 label guard 将超额维度归 other，并增加 label_overflow_total；不能仅依赖 Prometheus sample_limit，因为超限可能导致整次抓取失败。

例如 3,000 个账号 × 20 个模型 × 8 类结果 × 15 个直方图序列，已是 720 万条序列，单机预算不可接受。精细账号诊断应使用有界计数、临时受控采集或 Ops 明细。

第一阶段优先使用 classic Histogram 兼容现有工具链。客户端与 Prometheus/Grafana 版本锁定后可评估 native Histogram，禁止同时长期保留两套等价高维指标。Summary 端计算的分位数不能跨实例平均。[Histogram 官方说明](https://prometheus.io/docs/practices/histograms/)

建议有限桶：

- 调度/池等待秒：0.001、0.005、0.01、0.025、0.05、0.1、0.25、0.5、1、2、5。
- TTFT 秒：0.1、0.25、0.5、1、2、3、5、10、15、20、30、60、120。
- 文本请求总耗时秒：0.25、1、2、5、10、20、30、60、120、300、600、1800。
- 异步图片/视频独立桶，不把分钟级任务混入普通文本延迟。

实际 bucket 数要计入预算：每组 classic Histogram 包含 buckets（含 +Inf）、sum、count。

## 8. Grafana 看板规划

所有看板用 JSON + provisioning 入库，固定 UID，数据源固定 UID 为 sub2api-prometheus。支持 cluster、instance、platform 和受限分组/渠道变量。变量不全表列举用户、请求或原始模型；刷新默认 30 秒。[Grafana provisioning](https://grafana.com/docs/grafana/latest/administration/provisioning/)

| 看板 | 主要面板 | 排障入口 |
|---|---|---|
| 01 总览与 SLO | RPM、最终成功率、在途、首字 p95、无首字失败、错误预算、DB/Redis 健康、计费丢弃 | 5 分钟内判断用户体验和瓶颈 |
| 02 请求体验 | HTTP 与语义结果对照、TTFT/总时长热力图、取消率、stall、协议与模型分类 | 点选平台进入渠道 |
| 03 渠道与成本 | 上游成功率、429/5xx/超时、重试放大、首字、可用账号、有效倍率及新鲜度 | 跳到 Ops 管理页；不把估算利润当财务利润 |
| 04 调度与长连接 | 选号 p95、粘性命中、队列深度、等待、无候选、WS 复用/重连/每轮失败 | 区分调度慢与上游慢 |
| 05 计费与支付 | 入队/提交/重放/失败、结算队列、余额/配额来源、混合回退、已付未交付、对账新鲜度 | 订单详情只在管理员界面查 |
| 06 PostgreSQL | 应用池等待、服务端连接、长事务/锁、vacuum、WAL、磁盘、备份 | 定位 DB 是连接受限还是查询/磁盘受限 |
| 07 Redis | 应用池超时、命令延迟、内存/淘汰、阻塞、持久化、复制 | 定位协调/缓存故障 |
| 08 主机与 Go 运行时 | CPU/限流、RSS/堆/GC、goroutine、FD、磁盘、网络、重启 | 容量与泄漏趋势 |
| 09 后台任务与监控自身 | job heartbeat、outbox lag、备份、缓存失效、插件健康、scrape/rule/通知失败 | 防止监控“看起来全绿但没数据” |

Grafana 对缺失/过期数据显式显示 N/A 或“过期”，不一律补零。对有意义的已知 Counter，可初始化零序列；对未知共享库存则不可假造零。

### PromQL 示例

下面的表达式依赖本方案中拟定义的指标，实施时纳入 promtool 单测。

~~~promql
# 完成请求 RPM
60 * sum by (cluster) (rate(sub2api_gateway_requests_total[1m]))

# 在途请求数（Gauge，直接求和）
sum by (cluster) (sub2api_gateway_inflight)

# 各平台首字 p95：先汇总 bucket 再求分位数
histogram_quantile(
  0.95,
  sum by (cluster, platform, le) (rate(sub2api_gateway_ttft_seconds_bucket[5m]))
)

# 每完成一次用户请求对应多少上游尝试
sum by (cluster) (rate(sub2api_upstream_attempts_total[5m]))
/
clamp_min(sum by (cluster) (rate(sub2api_gateway_requests_total[5m])), 0.000001)

# 真正的计费任务丢弃
sum by (cluster, reason) (increase(sub2api_usage_tasks_dropped_total[5m]))

# 只看新鲜度，不把历史任务成功当成持续健康
time() - sub2api_job_last_success_timestamp_seconds{job_name="backup"}
~~~

重试放大比在大量在途/启动窗口会受“开始次数与完成次数不对齐”影响，应与在途变化一起看；需要严格比率时增加“每个最终请求的 attempt_count Histogram”，不要据一个瞬时比率判断重复请求。

## 9. SLO、告警和处理手册

### 9.1 SLO 起点

先采 7 天基线，再确认正式目标：

- 文本请求最终可用性：建议 30 天 99.9% 起步；这是拟定目标，不是当前实测承诺。
- 普通编程请求 TTFT：建议先观察“≤5 秒比例”；推理/工具请求使用独立阈值，例如 20 秒，不能统一用 5 秒。
- 计费完整性：应执行的任务不丢失，结算失败可发现；监控指标有丢失时不能声称财务零丢失。
- 已支付订单交付：通常 60 秒内完成，超过 120 秒调查。

可用性分母排除正常参数/鉴权/用户配额拒绝与明确客户端主动取消，但把容量拒绝、系统错误、上游最终失败、流中断和未分类结果计 bad。取消率仍独立告警，防止“用户等太久主动断开”被 SLO 掩盖。

### 9.2 初始告警表

以下阈值是起始配置，需要按负载和基线修订。

| 等级 | 触发条件 | 持续/过滤 | 首要动作 |
|---|---|---|---|
| P0 | 对账确认重复扣款/余额与订单矛盾 | 非瞬态、越过入账宽限水位 | 暂停受影响支付方式，查事务/幂等记录 |
| P1 | 网关最终结果多窗口快速消耗错误预算 | 见下方 burn-rate | 查容量、依赖及最近发布 |
| P1 | 应用全部 scrape target 不可用/外部探测持续失败 | 1 分钟；outside-host 探针独立 | 检查主机、入口与进程 |
| P1 | 使用记录任务出现丢弃/结算持续失败 | 丢弃事件首次告警；失败次数带流量门槛 | 查 worker 队列、DB、日志；评估漏账 |
| P1 | DB 不可达、磁盘可用 <10%、关键业务 Redis eviction | 1–5 分钟 | 保证磁盘/连接/持久化，查看依赖 |
| P1 | 已支付未交付订单最老年龄 >120 秒 | 排除主动暂停，持续 2 分钟 | 重试交付并查审计，不重复收款 |
| P1 | pending auth invalidation >0 且最老 >60 秒 | 2 分钟 | 检查 outbox worker 与 Redis 订阅 |
| P2 | 某平台首字 p95 >配置阈值/无首字错误升高 | 5 分钟且足够样本 | 比较排队时间与上游 attempt TTFT |
| P2 | 活跃请求持续无进展超过 workload 阈值 | 至少 3 个且持续 2 分钟 | 查上游 stream/连接资源 |
| P2 | 渠道故障比例 >10% | 5 分钟且 ≥100 次 attempt | 查 429、上游余额、超时和线路 |
| P2 | 应用 DB 池使用 >85% 且等待速率持续上升 | 5 分钟 | 查慢事务，不能直接盲增连接数 |
| P2 | Redis 池 timeout 增长、内存 >80% maxmemory | 5 分钟；maxmemory=0 走主机内存规则 | 查热点/命令延迟/池压力 |
| P2 | 计费队列使用 >70% / 最老任务超预算 | 3 分钟 | 查任务时延与 DB；禁止只扩队列 |
| P2 | goroutine/RSS/FD 持续增长，或容器 throttling >10% | 10 分钟，结合流量 | 查泄漏、容量与 CPU limit |
| P2 | 应运行的后台 job 心跳超 2–3 个周期 | 区分 disabled、follower、owner | 查任务 leader、超时及依赖 |
| P2 | 监控快照陈旧、series 超预算、采样失败 | 2–5 分钟 | 修复监控链路，不能把缺数据当正常 |
| P2 | 备份超过预期周期、证书剩余 <14 天 | 按备份计划/证书 | 恢复备份任务/续证 |

不对每个 APIKEY 账号默认发独立告警；先聚合为平台/渠道问题，减少报警风暴。

### 9.3 多窗口错误预算

使用 Prometheus recording rules 预计算 5m、30m、1h、6h 的 bad/total。对 99.9% 目标，预算为 0.001：

~~~yaml
# 其余窗口使用同一口径生成，并纳入规则单测。
groups:
  - name: sub2api-slo
    interval: 30s
    rules:
      - record: sub2api:slo_error_ratio:rate5m
        expr: |
          sum by (cluster, platform) (
            rate(sub2api_gateway_slo_requests_total{result="bad"}[5m])
          )
          /
          clamp_min(
            sum by (cluster, platform) (
              rate(sub2api_gateway_slo_requests_total[5m])
            ),
            0.000001
          )
~~~

good/bad 为已经注册的 Counter 初始化零值。上述除零保护仅用于已知序列的无请求窗口，不能将不存在的 target 补成健康。

~~~promql
# 快速燃烧：1h 与 5m 同时超 14.4 倍预算，且有最小流量
(
  sub2api:slo_error_ratio:rate1h > 14.4 * 0.001
  and on(cluster, platform)
  sub2api:slo_error_ratio:rate5m > 14.4 * 0.001
)
and on(cluster, platform)
sum by (cluster, platform) (increase(sub2api_gateway_slo_requests_total[1h])) >= 500
and on(cluster, platform)
sum by (cluster, platform) (increase(sub2api_gateway_slo_requests_total[5m])) >= 50
~~~

慢速燃烧可用 6h+30m、6 倍预算；低流量业务用绝对失败次数与外部探测补充。不要把刚启动时缺少 6h 数据误判为健康。[Google SRE 多窗口告警方法](https://sre.google/workbook/alerting-on-slos/)

### 9.4 告警发送与降噪

Prometheus 管理规则，Alertmanager 统一去重、分组、静默与抑制；Grafana 用于查看。避免 Grafana、Prometheus 和现有 Ops 三套规则重复发送同一故障。[Alertmanager 官方说明](https://prometheus.io/docs/alerting/latest/alertmanager/)

- 分组键建议 cluster、alertname、platform；P0 即时，P1 group_wait 30s/group_interval 5m/repeat_interval 1h，P2 repeat_interval 4h 作为初值。
- 告警自身恢复要通知；发布维护窗口通过有过期时间的 silence 处理。
- DB/整机不可达可抑制已知派生的普通查询告警，但不抑制计费数据不一致。
- 接收方式预留邮件和一个 Webhook 集成；实际接收人、渠道、值班规则在部署阶段配置，本方案不向任何人发送消息。
- 每条规则必须附 dashboard_url、runbook_url、影响、查询条件、排查顺序及恢复判据。
- 监控 Prometheus 自己的 scrape 失败、rule evaluation 失败、TSDB series、磁盘与 Alertmanager 发送失败；Deadman 必须有外部接收检查。

## 10. 日志与追踪

### 日志：第二阶段

复用现有结构化日志，用 Grafana Alloy 采集到 Loki。只建立 cluster、service、level、component 等少量标签；request_id/account_id 是日志字段或 structured metadata，不能成为 Loki 高基数标签。

- 保留 request_id 贯通入口、上游尝试与计费任务；字段只描述阶段与结果，不复制请求正文。
- 不采 API Key、Authorization、Cookie、Base URL 的凭证/query、提示词、模型输出、支付签名；上游错误先按现有遮蔽规则脱敏。
- 正常高频访问日志按比例采样，错误保留但有采集速率保护；计费审计记录不通过随机采样丢弃，其权威记录仍在数据库。
- 1,000 RPS × 每条 300 字节约为每天 25.9GB 原始日志，不能默认全量保留 30 天。
- Loki 留存初始 3–7 天，具体按实际入库量调整。
- 不新增一套相同明细持续写 PostgreSQL；Ops 原有记录是否降采样另行按需求评估。

[Grafana Alloy](https://grafana.com/docs/alloy/latest/) 可统一采集日志和后续 OTLP；第一阶段 Prometheus 直接抓指标，不同时让 Alloy 再抓同一目标重复写入。

### 追踪：第三阶段

可选接 OpenTelemetry + Tempo：入口、鉴权、排队、调度、上游 attempt、结算为 span。成功请求初始采样 1%，错误/超慢通过有界尾采样保留；采样策略与内存上限压测后决定。

不为每个 token 建 span；长时间 WS 按轮次追踪，不建立无限大的连接 trace。trace_id 不作 Prometheus 标签，可在链路支持时用 exemplar 关联。

只有服务分布到多机器、单靠指标和日志难以定位时才启用，避免现阶段把维护成本推高。

## 11. 部署与容量

### 11.1 两种部署规格

| 项目 | 同机起步 | 推荐独立监控机起步 |
|---|---|---|
| Prometheus | 2–4GB 内存预算，约 1 CPU 起步 | 4C/8GB/100GB SSD 作为整个监控机的初始规格 |
| Grafana | 0.5–1GB 内存预算 | 同监控机；大查询另评估 |
| Alertmanager + exporters | 合计约 0.3–0.8GB 初始预算 | exporters 靠近业务资源，中心组件在监控机 |
| Loki/Tempo | 首期关闭 | 需要时另分磁盘与内存，不能直接塞进原预算 |
| 保留时长 | Prometheus 15 天起步 | 15–30 天，经实际测量后增加 |
| 故障域 | 与业务同故障域 | 能在业务主机失联时保留告警能力 |

这些是初始预算，不是保证值。监控与业务共用 32GB 时，应先确认原应用、PG、Redis 的实际峰值，给操作系统和监控留下空间；不能直接从业务资源配额硬挤出监控预算。

粗算：50,000 条活跃序列、15 秒抓取，约 3,333 samples/s。15 天按 1–2 字节/sample 估算，压缩样本约 4.3–8.6GB，另有 WAL、索引、head、compaction 与 churn。建议先单独保留 50–60GiB 空间，持久块保留上限约 30GiB，运行后据实调整。

时间和容量保留条件同时设置，以先触发者为准；容量保留不是磁盘占用的绝对硬上限，需要为 WAL 和合并腾出余量。[Prometheus 存储说明](https://prometheus.io/docs/prometheus/latest/storage/)

具体 retention 配置写法以锁定的 Prometheus 版本为准；当前文档已经存在将部分旧 CLI 保留参数迁移到配置字段的变化，实施时用对应版本 promtool 验证，不直接复制 latest 的参数。

### 11.2 Compose 交付方式

新增 deploy/monitoring/docker-compose.yml，使用独立 Compose project 和 monitoring 网络。给现有 sub2api 仅增加监控网络连接/端口配置；不重新创建 PostgreSQL/Redis 数据卷。

第一阶段组件：

- prometheus
- grafana
- alertmanager
- postgres-exporter
- redis-exporter
- node-exporter
- cadvisor（按宿主部署权限可选）
- blackbox-exporter（本机探针）+ 外部独立存活检查

版本镜像固定 tag 与 digest，记录 Prometheus/Grafana/client_golang/exporter 兼容矩阵。禁止生产依赖浮动 latest。

端口规则：Grafana 经现有 HTTPS 入口或管理网访问；Prometheus、Alertmanager、9091 与 exporter 端口只在监控网络开放。Grafana 不持有业务 DB 写账号，不挂载 Docker socket。

~~~yaml
# 示例 scrape 片段；未来文件中的 targets 应由实际部署清单生成。
global:
  scrape_interval: 15s
  evaluation_interval: 30s

scrape_configs:
  - job_name: sub2api
    scrape_timeout: 5s
    sample_limit: 30000
    static_configs:
      - targets: ["sub2api:9091"]
        labels:
          cluster: production
  - job_name: postgres
    scrape_interval: 30s
    scrape_timeout: 5s
    static_configs:
      - targets: ["postgres-exporter:9187"]
        labels:
          cluster: production
  - job_name: redis
    static_configs:
      - targets: ["redis-exporter:9121"]
        labels:
          cluster: production
~~~

扩容时为每个应用副本添加独立 target/file_sd 记录；不得抓业务负载均衡域名。PG/Redis exporter 超时与查询超时必须短于 scrape_timeout。

## 12. 代码落点与交付文件

### 新增

~~~text
backend/internal/observability/
  registry.go                 指标注册、标准 Go/process collector
  labels.go                   有界标签与枚举、溢出统计
  gateway.go                  请求/上游观测对象、FinishOnce
  billing.go                  计费/支付事件指标
  collectors.go               已有原子快照适配
  cluster_sampler.go          后台共享状态快照
  health.go                   live/ready 缓存
  *_test.go                   契约、并发、失败与标签预算测试

backend/internal/server/
  monitoring_server.go        独立只读 listener 与退出生命周期

backend/internal/server/middleware/
  metrics.go                  路由模板 HTTP 指标

deploy/monitoring/
  docker-compose.yml
  .env.example
  prometheus/prometheus.yml
  prometheus/targets/
  prometheus/rules/recording.yml
  prometheus/rules/alerts.yml
  prometheus/tests/alerts.test.yml
  alertmanager/alertmanager.yml
  grafana/provisioning/datasources/prometheus.yml
  grafana/provisioning/dashboards/default.yml
  grafana/dashboards/01-overview.json ... 09-observability.json
  exporters/README.md
  README.md

docs/observability/
  metrics-contract.md
  runbooks/
  capacity-and-cardinality.md
  load-test-results.md
~~~

### 修改

| 文件/模块 | 修改目的 |
|---|---|
| backend/go.mod、go.sum | 引入锁定版本的 client_golang |
| backend/internal/config/config.go、deploy/config.example.yaml、deploy/.env.example | 加观测开关、监听地址、维度预算与后台采样间隔，验证 env 可达 |
| backend/cmd/server/wire.go、对应 provider 与生成文件 | 注入单一 Registry、监控服务器、sampler，注册关闭顺序；wire_gen.go 由生成器产生 |
| backend/internal/server/router.go、routes/gateway.go | 最外层 HTTP 与协议观测入口，避免遗漏鉴权前拒绝 |
| 各 gateway handler/service 与 repository/http_upstream.go | 语义最终结果、尝试级错误、TTFT、body 生命周期 |
| concurrency_service.go、openai_account_scheduler.go、WS pool/client | 队列、调度及连接指标 |
| usage_record_worker_pool.go、gateway_usage_billing.go、openai_gateway_usage.go | 真正业务失败、丢弃与结算提交结果 |
| billing_cache_service.go、repository DB/Redis 装配处 | 池统计和有界依赖调用计时 |
| payment_order/fulfillment/refund/wallet、后台 job、plugin_manager | 生命周期结果、持久业务快照与监控遗漏补齐 |

包依赖保持单向：observability 的基础接口与 DTO 不 import service；由启动装配层注入 Snapshot 回调或适配器，避免 service ↔ observability 循环依赖。

不复写现有 SQL schema 以“存每请求监控”。监控账号权限与可选扩展属于部署准备，首期应用指标本身不需要新增业务表。

## 13. 实施顺序与验收关口

### 阶段 A：指标契约与基础链路

1. 固定版本矩阵、路由/错误分类/标签上限和 SLO 分母。
2. 先写 Registry 隔离、非法标签、Metrics listener 不依赖 DB 的失败测试。
3. 实现独立 Registry、/metrics、/livez、/readyz，接入 Go/process 与连接池本地快照。
4. 启动 Prometheus/Grafana/Alertmanager 和基础 exporters，交付基础看板。
5. 验收：关闭 DB/Redis 后仍能抓 /metrics；公网不可访问监控端口；全部实例能区分。

### 阶段 B：真实请求与上游质量

1. 用 mock upstream 写场景：非流、SSE 正常、首字前超时、200 后流中断、用户取消、重试后成功、无可用账号、WS 多轮。
2. 实现 GatewayObservation 与 AttemptObservation，逐协议接入；先覆盖 APIKEY 主力路径。
3. 适配已有调度/WS 计数并补 Histogram；加入卡死/首字未出现指标。
4. 验收：1 次用户请求 + 3 次上游尝试恰好记录 1 个最终结果、3 个 attempt；WS 不以 101 计成功。

### 阶段 C：计费、支付与共享快照

1. 先写提交失败、幂等重放、混合资金来源切换、worker panic/丢弃、余额购套餐的指标测试。
2. 在最终提交结果处埋点；实现 owner 后台快照、采样时间、受控对账。
3. 补 OAuth refresh、auth invalidation、平台额度刷盘、备份/清理/插件生命周期。
4. 验收：事务回滚不增加 charged 金额，重放不重复计账，钱包转套餐不增加现金收入。

### 阶段 D：看板、告警和演练

1. 完成 9 张看板、recording rules 和告警 runbook。
2. 用 promtool 测试高错误率、低流量、无流量、指标缺失、counter reset、短抖动和恢复。
3. 演练应用 down、PG 连接耗尽、Redis 延迟、队列满、上游首字慢/流断、支付交付失败。
4. 验收：告警准确触发与恢复，集群故障不产生每账号通知风暴。

### 阶段 E：容量验证与逐步启用

1. 压测观测关闭/开启两个版本，比较 CPU、RSS、allocs、网关 p99、scrape 耗时。
2. 使用 mock upstream 进行 100 → 500 → 1,000 RPS；连接规模 1,000 → 5,000 → 10,000，分别测长流与短请求，不用真实上游制造费用。
3. 记录实际峰值 active series、samples/s、TSDB 增长、监控查询延迟和业务 DB 额外 QPS。
4. 先单实例观察 24 小时，再扩展到全实例；阈值以 7 天基线修正。
5. 核心指标先开启；账号精细维度/日志/trace 使用单独开关，超过预算立即降维。

### 阶段 F：日志/追踪扩展

按排障需要接入 Alloy/Loki，先完成脱敏与保留策略；多机链路需要时再接 OTel/Tempo。第一阶段已有指标和告警不依赖这些服务存活。

工作量初估：核心指标、基础设施、9 张看板、告警及演练约 8–12 个开发日；日志/追踪另约 3–5 日。实际由现有协议适配器测试覆盖程度和部署环境决定。

## 14. 验证命令与完成标准

实施后应具备以下检查，命令中的新目录是未来交付目标：

~~~bash
cd backend
go test ./internal/observability -count=1
go test -race ./internal/observability -count=1
go test -tags unit ./internal/service ./internal/handler ./internal/server/... -count=1
go build ./cmd/server

cd ..
promtool check config deploy/monitoring/prometheus/prometheus.yml
promtool check rules deploy/monitoring/prometheus/rules/recording.yml
promtool check rules deploy/monitoring/prometheus/rules/alerts.yml
promtool test rules deploy/monitoring/prometheus/tests/alerts.test.yml
docker compose -f deploy/monitoring/docker-compose.yml config --quiet
~~~

命令块以仓库根目录为起点；未来的 CI 还要启动测试 Grafana，确认 provisioning、数据源连通性和所有面板查询有效。promtool 只能验证 Prometheus 配置/规则，不能验证 Grafana JSON 面板是否可用。

完成标准：

- 业务入口覆盖率有列表；未覆盖路径明确输出 unclassified，不假装成功。
- Histogram 单位、边界、一次性结束和重试记数都有测试。
- 每个 Gauge 的瞬时/共享/近似语义及 freshness 有文档。
- 多实例聚合结果与实际发出的 mock 请求对齐；进程重启后 PromQL 正确处理 reset。
- 计费对账没有把异步延迟、简单模式、重放当成漏账；发现无法完整对账时明确报告数据缺口。
- 目标负载下监控增加的 CPU 建议 ≤2%、网关 p99 增量建议 <1ms；这是验收目标，未压测不得宣称满足。
- 指标端点在约定 series 预算内建议 p95 <200ms，且不执行 SQL/Redis/插件 RPC。
- Prometheus 目标、看板、告警和通知链路全部实际验证；外部故障域探针验证一次业务主机断连。
- Grafana 默认显示统计语义和采样时间；财务指标标注“监控趋势/估算”，不冒充账本。
- 当前基线存在已知 Ollama Cloud 输出上限测试失败时，先在基线复核并单独列示，不能把完整套件写成全绿。

## 15. 回滚与运维维护

- 应用 metrics.enabled 开关独立于 ops.enabled；关闭后不改变请求、调度和计费逻辑。
- 先关闭昂贵精细维度、共享快照/trace，再考虑停用采集；Prometheus/Grafana 故障不阻塞业务。
- 监控 Compose 停止时不操作业务 Compose、DB/Redis 数据卷。
- 仪表盘、告警、runbook 和指标契约进入 Git；升级 exporter 前先做指标名称 diff 与规则测试。
- 每月审查 series 数、无用面板、告警噪声、磁盘增长与采样质量；每季度做一次恢复/通知演练。
- 紧急静默必须有到期时间与原因，不能把“无数据”永久静默成健康。

## 16. 推荐首个交付版本

首个可上线版本包含：独立指标端点、全部实例池/运行时、APIKEY 请求与重试质量、SSE/WS 语义结果、计费队列/结算、PostgreSQL/Redis/主机 exporters、9 张看板的核心面板、约 15 条高价值规则和逐条 runbook。

可选日志与 trace、全量逐账号逐模型细粒度分析随后再上。对你当前以 APIKEY 为主、重视首字和成本的平台，优先回答的三个问题是：

1. 用户现在慢在哪里，失败是否已被重试掩盖？
2. 是上游渠道、调度并发、PostgreSQL、Redis，还是本机资源造成？
3. 请求虽然成功，费用和订阅是否真的完成了结算？

## 参考资料

- [Prometheus instrumentation](https://prometheus.io/docs/practices/instrumentation/)
- [Prometheus histograms](https://prometheus.io/docs/practices/histograms/)
- [Prometheus storage](https://prometheus.io/docs/prometheus/latest/storage/)
- [Prometheus configuration](https://prometheus.io/docs/prometheus/latest/configuration/configuration/)
- [Promtool rule tests](https://prometheus.io/docs/prometheus/latest/configuration/unit_testing_rules/)
- [Grafana provisioning](https://grafana.com/docs/grafana/latest/administration/provisioning/)
- [Alertmanager](https://prometheus.io/docs/alerting/latest/alertmanager/)
- [Google SRE：Alerting on SLOs](https://sre.google/workbook/alerting-on-slos/)
- [PostgreSQL exporter](https://raw.githubusercontent.com/prometheus-community/postgres_exporter/master/README.md)
- [Redis exporter](https://github.com/oliver006/redis_exporter)
- [Grafana Alloy](https://grafana.com/docs/alloy/latest/)
