# 验证与压测记录

2026-11-06 后续已完成 Linux 服务器隔离部署验证，见 [实机记录](server-validation-2026-11-06.md)。下文“未部署”等描述保留为早期开发机阶段记录；实际最新覆盖范围以实机记录为准。

## 2026-11-06 开发机微基准

Apple M4 / darwin-arm64 / Go 1.27.2；每组 benchtime=500ms、单次运行，完整输出保存在本次开发执行记录。以下测量仅针对观测代码，不能换算成网关生产承载能力：

| 场景 | 每次耗时 | 分配 |
|---|---:|---:|
| GatewayObservation 关闭 | 3.566ns | 0B / 0次 |
| GatewayObservation 开启，一次生命周期 | 1.323μs | 840B / 21次 |
| 读取 10,000 个活跃观测对象的快照 | 0.623ms | 约110KB / 726次 |
| 样例有限维度 Registry HTTP scrape | 1.732ms | 约3.12MB / 16,006次 |

最后一项包含 httptest 响应缓冲区分配，并非最大3万样本或生产网络抓取。Active map 上限32,768，溢出仍记录请求终态但不再扩容卡死跟踪表。默认所有有限标签的最大组合展开（包含Histogram和1000条运行时/保护预留）计算为18,165条，低于默认单次抓取3万样本硬限制；实际实例目标仍为1.5万以内。

复现：

~~~sh
cd backend
go test ./internal/observability -run '^$' -bench 'Benchmark(GatewayLifecycle|GatewaySnapshot10000|MetricsScrape)$' -benchmem -benchtime=500ms -count=1
go test ./internal/observability -run TestDefaultMetricSeriesBudget -v -count=1
~~~

独立审查已修复并回归：WS跨账号重试重复终态、默认ID归并误报警、disabled下多余逐帧解析、Gemini EOF/独立终止帧误判、本地参数错误SLO归类、后台HTTP污染用户重试统计、Gemini SLO规则遗漏。文本放大率已改为语义Forward分子，避免原生WS与HTTP transport口径混用。

## 后端验证边界

- 观测包完整测试与 race 通过；新配置默认值/环境变量可达性、独立端口隔离/鉴权/就绪、依赖故障时抓取可用、Redis 探测时限、共享 lease 失效删除、计费重放/回滚、真实 WS 跨账号重试和 Gemini 逐帧终态回归均通过。
- 最终服务和 handler 的 TestMonitoring / TestGateway / Gemini 聚合终态 / 真实 WS failover 定向 race 均通过（service 12.554s、handler 8.269s），该验证覆盖最终接线版本。
- server/middleware/routes、handler、repository、config、cmd/server 包测试与服务端构建通过，server 包复核明确跳过旧 TestAPIContracts。
- service 包使用 -parallel 1 完整运行通过（195.919s），明确跳过已知的 TestForwardResponsesClampsOllamaCloudMaxOutputTokens/openai_platform_force_responses_is_clamped 子用例。
- TestAPIContracts 的订阅样例缺少现有 group_ids 字段；在未接入监控的原工作区单独重现失败。未为本功能修改其 golden。Ollama 子用例是先前开发已确认的既有失败，也未由监控代码修复。
- 第一遍全包并行运行还出现一次全局 HeapAlloc 阈值用例波动（约8.62MB对8MiB阈值）；该用例独立连续3次通过，最终 service -parallel 1 全包通过。保留这一结果，不能把第一轮写成全部成功。
- 本轮只做代码、本地规则与测试验证；未连接生产数据库、未改变服务器部署、未发送告警通知。生产故障演练与容量验证仍按下方清单执行。

初始静态验证日期：2026-11-05；最新复核：2026-11-06。运行环境：开发机 macOS arm64；不是生产12C/32GB服务器。

已验证：固定镜像tag的registry manifest digest可解析；Prometheus3.5.0 promtool检查配置、recording/alert规则和场景单测；实际本地Prometheus HTTP API成功解析/执行96条Grafana面板表达式（无业务数据不证明可用性）；Python静态检查所有YAML、9张Grafana JSON、私有端口与镜像digest策略。规则场景包含高流量错误、低流量抑制、无流量、缺失target、cold start、短抖动、恢复和counter reset。

已额外验证：官方standalone Docker Compose v5.7.0无需daemon的config检查通过：基础6服务/3监控卷，host profile8服务/3监控卷，业务attach3服务/原3业务卷；原project数据库卷名与原业务网络保留。Linux宿主挂载在macOS不具备运行条件，仅验证Compose语法/模型。

未验证：Docker Compose实际启动、PG18/Redis8专用账号权限、Grafana UI/provisioning和数据源连通、外部端口隔离、通知链路/恢复、故障域外整机断联、真实SSE/WS/1000RPS/10000并发、监控开关对照CPU/RSS/p99。开发机无Docker Engine，不能把静态配置通过写成部署验收通过。无已测容量数字。

生产验收记录至少包含：应用commit/image digest、主机规格、OS/Docker版本、负载模型与持续时间、requests/attempts/settlements实际计数、每档CPU/RSS/alloc/GC/p99、scrape p95/series/TSDB日增量、DB额外QPS、故障注入结果、恢复/通知接收证据及未覆盖路径。

补充最终检查：21条recording rules、30条alerts、9张看板共96条面板表达式验证通过。规则单测包含双窗口fast/slow burn、低样本抑制、只有success且bad family尚不存在时比例为0、无target/无流量仍N/A；渠道失败率同样只对已有有效流量补零。99.9%仅为待基线确认的候选SLO。

最终扩展已加入实际scheduler/queue/httptrace/group/estimatedcost面板；SLO覆盖Gemini generate_content，新增Gemini失败与合法reason=value不告警测试。费用为估算而非发票；HTTP阶段不可相加。
