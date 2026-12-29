# 实际指标契约

本页列出本次实现的 catalog，名称以 `backend/internal/observability/catalog_*.go` 为准。C=Counter，G=Gauge，H=classic Histogram。时长秒、容量字节、金额USD；Histogram输出 `_bucket/_sum/_count`。job/instance来自Prometheus目标，cluster由file_sd设置，不把用户输入塞进标签。

## 统一语义

- 用户最终请求、上游HTTP attempt、计费settlement分别计数，不能相加。重试后成功是一次最终success和多次attempt。
- `http_success`只描述HTTP传输/状态完成，不证明模型语义成功；HTTP200/WS101不直接计入语义成功。
- SLO只统计文本messages/responses/chat_completions/generate_content；排除business_reject和client_cancel，upstream_error/internal_error/capacity_reject/unclassified为bad。unclassified不能当success。
- TTFT只在成功向客户端写出有效语义内容后Observe；服务器无法测用户屏幕到达时间。纯SSE心跳/响应头不算首字。首字失败另看no_first_output，不让失败样本消失改善p95。stream gap按完成请求记录最大有效输出间隔；stall表示60秒无语义进展。
- WS连接/HTTP生命周期、WS每轮语义结果和连接获取池快照分别解释；具体覆盖以真实钩子与测试为准。未接入路径终态unclassified，不能根据已存在family推断全面覆盖。
- 计费committed/replayed/failed/legacy_unverified分开；charged只在可证实commit后增，replay不重复；worker completed不等于结算成功。钱包余额购买不重复计外部现金收入。
- Prometheus counter在进程内，抓取前崩溃/重启会丢观测，不是持久账本或严格对账。金额是趋势，实际财务以业务数据库为准。

## 标签与预算

platform/endpoint/outcome/transport/result/reason为catalog固定枚举；HTTP route为固定网关协议族与api_admin/api_auth/api_user/api_other/health/frontend/unmatched。model_class当前text/other。账号/渠道精细attempt只有ID allowlist中值，否则other，不叠加高维Histogram。禁止API Key、用户、IP、订单/请求/session ID、原始错误、任意模型/URL/SQL/key。每family组合有MaxSeries限制，超过拒绝更新并累加`sub2api_metrics_label_overflow_total{metric,reason=value|series}`；这不等于全Registry总series硬上限，直方图要另计bucket预算。

## Gateway catalog

| 名称 | 类型 | 语义 |
|---|---|---|

## catalog_business

| 名称 | 类型 | 语义 |
|---|---|---|
| `sub2api_billing_settlements_total` | Counter | Settlement observations, not a durable financial ledger. |
| `sub2api_billing_settlement_duration_seconds` | Histogram | Time spent applying usage settlement. |
| `sub2api_billing_charged_usd_total` | Counter | Observed committed USD charges; replay excluded. Not a durable ledger. |
| `sub2api_billing_hybrid_fallbacks_total` | Counter | Committed quota-to-wallet fallbacks. |
| `sub2api_usage_tasks_total` | Counter | Worker execution outcomes, not settlement outcomes. |
| `sub2api_usage_tasks_dropped_total` | Counter | Tasks not executed by this pool; stopped tasks may be recovered by caller. |
| `sub2api_usage_sync_fallback_total` | Counter | Pool overflow tasks run synchronously. |
| `sub2api_usage_queue_wait_seconds` | Histogram | Time from submission to worker execution. |
| `sub2api_dependency_up` | Gauge | Last bounded dependency probe result. |
| `sub2api_dependency_check_duration_seconds` | Histogram | Background dependency probe latency. |
| `sub2api_dependency_last_check_timestamp_seconds` | Gauge | Last completed dependency probe timestamp. |
| `sub2api_db_connections` | Gauge | Application database/sql pool connections. |
| `sub2api_db_waits_total` | Counter | database/sql cumulative connection waits. |
| `sub2api_db_wait_duration_seconds_total` | Counter | database/sql cumulative connection wait time. |
| `sub2api_redis_connections` | Gauge | Application Redis pool connections. |
| `sub2api_redis_pool_timeouts_total` | Counter | Redis pool wait timeouts. |
| `sub2api_redis_pool_requests_total` | Counter | Redis client pool acquisition hits and misses. |
| `sub2api_cluster_sampler_owner` | Gauge | Whether this instance holds the shared state sampling lease. |
| `sub2api_cluster_snapshot_last_success_timestamp_seconds` | Gauge | Last successful shared state snapshot. |
| `sub2api_cluster_snapshot_errors_total` | Counter | Shared state sampler failures. |
| `sub2api_accounts_state` | Gauge | Shared account inventory; aggregate with max, not sum. |
| `sub2api_payment_unfulfilled_orders` | Gauge | Shared paid/processing/paid-failed orders not delivered. |
| `sub2api_payment_oldest_unfulfilled_seconds` | Gauge | Age of oldest paid unfulfilled order. |
| `sub2api_job_last_success_timestamp_seconds` | Gauge | Shared durable job heartbeat; absence is unknown. |
| `sub2api_auth_invalidation_pending` | Gauge | Shared pending auth invalidation outbox entries. |
| `sub2api_auth_invalidation_oldest_age_seconds` | Gauge | Shared oldest pending auth invalidation age. |
| `sub2api_auth_subscriber_connected` | Gauge | Local auth invalidation subscriber connection. |
| `sub2api_ops_log_queue_depth` | Gauge | Local Ops log queue depth. |
| `sub2api_ops_log_dropped_total` | Counter | Local Ops log events dropped. |
| `sub2api_ops_log_write_failures_total` | Counter | Local Ops log persistence failures. |
| `sub2api_ops_ingress_dropped_total` | Counter | Ingress rejection observations dropped by existing aggregator. |
| `sub2api_idempotency_operations_total` | Counter | Existing process-local idempotency counters. |
| `sub2api_scheduler_selections_observed_total` | Counter | Existing scheduler selection cumulative snapshot. |
| `sub2api_scheduler_switches_observed_total` | Counter | Existing scheduler account switch cumulative snapshot. |
| `sub2api_scheduler_sticky_hits_total` | Counter | Existing scheduler sticky hits. |
| `sub2api_ws_pool_acquires_total` | Counter | Existing WS connection acquisition counters. |
| `sub2api_payment_orders_total` | Counter | Order creation results; wallet transfer is separate from cash. |
| `sub2api_payment_fulfillments_total` | Counter | Fulfillment attempts and committed completion. |
| `sub2api_wallet_purchases_total` | Counter | Wallet purchase outcomes with commit/replay distinction. |
| `sub2api_usage_queue_depth/capacity/workers` | Gauge | 当前队列等待数/容量/worker数，来自本地Stats |
| `sub2api_http_requests_total` | Counter | HTTP completions by normalized route; upgrades are not semantic successes. |
| `sub2api_http_request_duration_seconds` | Histogram | HTTP handler lifetime; websocket duration includes connection lifetime. |
| `sub2api_gateway_requests_started_total` | Counter | Logical gateway requests or websocket turns started. |
| `sub2api_gateway_requests_total` | Counter | Final semantic outcomes, exactly once per logical request or websocket turn. |
| `sub2api_gateway_inflight` | Gauge | Logical gateway requests or websocket turns currently executing. |
| `sub2api_gateway_request_duration_seconds` | Histogram | Logical request entry to final completion including retries. |
| `sub2api_gateway_ttft_seconds` | Histogram | Entry to first verified semantic output successfully written by server. |
| `sub2api_gateway_stream_max_gap_seconds` | Histogram | Maximum gap between verified semantic outputs per completed request. |
| `sub2api_gateway_no_first_output_total` | Counter | Text requests ending unsuccessfully without verified output. |
| `sub2api_gateway_slo_requests_total` | Counter | Text inference availability; unclassified is bad, business rejects and clear cancellations excluded. |
| `sub2api_gateway_waiting_first_output` | Gauge | Active text requests without verified semantic output, sampled in memory. |
| `sub2api_gateway_oldest_active_seconds` | Gauge | Age of oldest active logical request, sampled in memory. |
| `sub2api_gateway_stalled_requests` | Gauge | Active text requests with no verified output progress for at least 60 seconds. |
| `sub2api_gateway_tokens_total` | Counter | Final observed protocol usage including partial final results, not charged ledger tokens. |
| `sub2api_upstream_account_attempts_total` | Counter | Actual HTTP attempts by allowlisted upstream credential account ID. |
| `sub2api_upstream_channel_attempts_total` | Counter | Actual HTTP attempts by allowlisted channel management ID. |
| `sub2api_upstream_attempts_total` | Counter | Actual HTTP transport attempts. http_success describes status only, not semantic inference success. |
| `sub2api_upstream_ttfb_seconds` | Histogram | Actual HTTP attempt start to response headers. |
| `sub2api_upstream_attempt_duration_seconds` | Histogram | Actual HTTP attempt start through body close or transport error. |

## 本地、共享与新鲜度

`go_*`、`process_*`由标准collector读取本地进程；`sub2api_build_info{version,commit}=1`证明Registry存在。`sub2api_dependency_up{dependency=db|redis}`与last_check_timestamp来自后台探测，非scrape同步访问。DB/Redis池和队列/调度/WS/Ops累计量是本地Stats快照；SetCounter只加差值并处理对象reset，不会每次scrape重复Add旧累计值。DB WaitCount是累计等连接次数，不是正在等待人数。Redis stale是客户端版本原生PoolStats含义。

`cluster_sampler_owner`由Redis独立lease控制，非owner删除共享Gauge；accounts/payments/jobs/auth快照成功才推进`cluster_snapshot_last_success_timestamp_seconds{component}`，失败保留旧值且时间不推进。共享值必须按cluster+业务维度max，禁止多副本sum。面板用同一instance/component时间戳小于120秒筛选，过期/从未成功为N/A。owner不存在或所有副本关闭共享采样时不可假造库存0。

accounts_state是库存状态，不保证账号当下可调度或有配额；payments统计已付未交付且包含paid失败待补偿；job_last_success只覆盖持久心跳有证据的任务，缺失未知，不伪造最近成功。DB无账号/无积压可输出已知0；查询失败不能变0。auth subscriber是本地连接状态，与共享outbox积压分开。

## 冷启动、缺失和查询

Counter按实际事件lazy创建；cold start无series和存在但为0不同。所有rate/increase先处理每实例reset再聚合。无流量/分母0的成功率和放大比不补零、不当100%健康；低于五分钟100个有效请求不触发错误率告警。Target缺失、down、build缺失、依赖连接失败单独告警；lazy counter缺失不能独自作为服务故障证据。

依赖/共享快照后台访问DB/Redis有预算；`/metrics`不查询数据库、Redis或插件RPC。`/livez`只证明进程响应；`/readyz`要求启动完成、未draining、依赖缓存新鲜且满足硬依赖策略。旧`/health`保持原行为，不能证明DB正常。

## 仍需单独验证/未覆盖

Exporter原生family需在锁定镜像与真实PG18/Redis8实例做输出diff；无数据面板保留N/A。未自动采集pg_stat_statements/SQL正文、全量逐账号Histogram、上游成本账单、严格持久化请求到结算对账。可选日志与trace未部署。看板按业务级、应用级、系统级组织，指标覆盖以实际采集结果为准。

## 后台/插件/缓存新增catalog

| 名称 | 类型 | 语义 |
|---|---|---|
| `sub2api_background_jobs_total` | Counter | Actual job execution outcomes, not scheduling ticks. |
| `sub2api_background_job_duration_seconds` | Histogram | Job execution duration. |
| `sub2api_background_job_last_success_timestamp_seconds` | Gauge | Local successful execution timestamp; missing is unknown. |
| `sub2api_plugin_rpc_total` | Counter | Transport plugin response-header RPC outcomes; body errors are separate. |
| `sub2api_plugin_rpc_duration_seconds` | Histogram | Plugin forward invocation through response headers. |
| `sub2api_cache_write_rejections_total` | Counter | Billing cache queue rejections, caller may fall back synchronously. |
| `sub2api_quota_flush_batches_total` | Counter | Platform quota flush results. |
| `sub2api_payment_webhooks_total` | Counter | Success notification handling attempts including duplicate replay; not unique payments. |

后台job_name为backup/oauth_refresh/payment_maintenance/quota_flush；result为success/failed。plugin RPC只到响应头，不表示body成功。cache rejection不必然丢账，调用方可能同步回退；payment webhook统计处理尝试含重放，不是独立支付数。

## 最终网关新增指标

| 名称 | 类型 | 语义 |
|---|---|---|
| `sub2api_upstream_forward_results_total` | Counter | Semantic outer protocol forwards (scheduler attempts), nested compatibility forwards deduplicated. |
| `sub2api_upstream_account_forward_results_total` | Counter | Semantic forwards by allowlisted credential account ID. |
| `sub2api_upstream_channel_forward_results_total` | Counter | Semantic forwards by allowlisted channel management ID. |

协议forward_results用于语义转发质量，含WS轮次；兼容嵌套转发去重。HTTP attempts只表示实际HTTP调用和传输/状态结果，不能互相当成同一分母。tokens为观察到的input/output/cache_read/cache_creation，不证明实际结算。

- `sub2api_gateway_active_tracking_overflow_total` (Counter): Active request detail tracking skipped after 32768 concurrent tracked requests; request counters remain exact.

Gateway endpoint现含固定generate_content用于Gemini内容生成；active detail tracking上限32768，overflow单独计数，生命周期总计不受详情跟踪上限影响。SLO使用99.9%候选目标，多窗口burn阈值14.4（5m/1h）与6（30m/6h），需100短窗/1000长窗样本。bad尚未出现时仅以存在的eligible构造0；eligible缺失或0仍为N/A，渠道失败率采用相同规则。

## 最终调度、分组和成本扩展

| 名称 | 类型 | 语义 |
|---|---|---|
| `sub2api_scheduler_selection_duration_seconds` | Histogram | One OpenAI scheduler selection including retry/probe work, seconds. |
| `sub2api_concurrency_acquire_duration_seconds` | Histogram | One user/account concurrency acquire operation, including no-limit bypass, not queue residence. |
| `sub2api_gateway_queue_wait_seconds` | Histogram | Actual concurrency wait loop residence until acquisition, timeout, cancellation or error. |
| `sub2api_gateway_queue_results_total` | Counter | Completed concurrency wait loops by final outcome. |
| `sub2api_upstream_http_phase_duration_seconds` | Histogram | Actual HTTP trace phases; connection_wait includes dialing and is not additive with DNS/TCP/TLS. Reused connections may have no DNS/TCP/TLS samples. |
| `sub2api_group_requests_total` | Counter | Logical gateway final outcomes by allowlisted sales/permission group ID, not channel or upstream account. |
| `sub2api_billing_estimated_upstream_usd_total` | Counter | Existing account-cost estimate for committed usage; excludes unseen retry costs and is not an upstream invoice. |
| `sub2api_billing_cost_unknown_total` | Counter | Committed usage whose upstream estimate was unavailable or invalid. |

HTTP connection_wait包含DNS/TCP/TLS，阶段不可相加，复用连接不产生拨号阶段。queue_wait是实际等待循环，concurrency_acquire是单次名额操作（含无限制绕过），scheduler选择含重试/探测工作。group_id是销售/权限分组，采用同一ID allowlist，未知归other，不加到Histogram。上游费用仅在Applied commit后由AccountStatsCost或totalCost*accountRateMultiplier估算，不乘客户分组倍率，不外部RPC，排除未见重试成本，不是上游发票或精确利润。后台请求不进入gateway attempts；主力SSE/WS与协议适配器、embeddings/images按真实终态钩子观测，未覆盖/无法验证仍unclassified。合法reason=value归一化只展示，不触发标签溢出告警；仅reason=series预算拒绝报警。

文本尝试放大率使用语义 Forward 计数与同范围有效请求，包含 WS，排除业务拒绝和取消。HTTP transport attempt另图展示，不能用它除以包含原生WS的总请求数。
