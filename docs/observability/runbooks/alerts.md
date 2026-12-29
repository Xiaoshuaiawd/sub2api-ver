# 告警处理手册

默认 receiver 不外发；需生产通知接收方配置与演练。所有 silence 设置到期时间、原因与负责人员。恢复以真实依赖/业务结果为准，不能仅静默。

## Sub2APITargetDown

应用抓取失败；检查进程、网络和 listener。表达式持续 2m 后触发，级别 critical。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查 DNS、网络成员、防火墙、listener、凭证和进程日志；抓取失败不是业务数据库正常的证据。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## Sub2APITargetMissing

应用 target 清单为空或未加载。表达式持续 2m 后触发，级别 critical。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查 DNS、网络成员、防火墙、listener、凭证和进程日志；抓取失败不是业务数据库正常的证据。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## GatewayMetricMissing

抓取成功但缺少应用 build 指标。表达式持续 5m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 对照 HTTP 与最终语义结果，区分上游、容量、取消与 unclassified；检查发布、重试和请求入口。低流量比例告警受门限保护。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## GatewayHighErrorRate

五分钟至少100个有效请求且错误率超过5%。表达式持续 5m 后触发，级别 critical。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 对照 HTTP 与最终语义结果，区分上游、容量、取消与 unclassified；检查发布、重试和请求入口。低流量比例告警受门限保护。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## GatewayNoTraffic

无流量；核对预期时段和入口，不代表服务健康。表达式持续 15m 后触发，级别 info。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 对照 HTTP 与最终语义结果，区分上游、容量、取消与 unclassified；检查发布、重试和请求入口。低流量比例告警受门限保护。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## PostgresUnavailable

PostgreSQL exporter 无法连接数据库。表达式持续 2m 后触发，级别 critical。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查专用监控账号/pg_hba、连接池、服务端连接与磁盘；不要重启所有应用掩盖 DB 故障。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## RedisUnavailable

Redis exporter 无法连接 Redis。表达式持续 2m 后触发，级别 critical。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查 exporter ACL、服务端 INFO、maxmemory 与淘汰；先保留协调数据，不执行 FLUSHALL。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## ExporterDown

基础设施 exporter 抓取失败。表达式持续 3m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查 DNS、网络成员、防火墙、listener、凭证和进程日志；抓取失败不是业务数据库正常的证据。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## ReadinessProbeFailed

就绪探测失败；检查依赖和 draining 状态。表达式持续 2m 后触发，级别 critical。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查最近配置/发布、组件日志与资源预算；监控自故障时使用独立故障域探针交叉核对。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## RedisEvictions

Redis 正在淘汰 key，检查内存与协调 key。表达式持续 0m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查 exporter ACL、服务端 INFO、maxmemory 与淘汰；先保留协调数据，不执行 FLUSHALL。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## RedisMemoryPressure

Redis 有限内存使用超过90%。表达式持续 5m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查 exporter ACL、服务端 INFO、maxmemory 与淘汰；先保留协调数据，不执行 FLUSHALL。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## HostDiskSpaceLow

主机文件系统可用空间不足10%。表达式持续 10m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 确认真实挂载盘、WAL/TSDB增长；先扩容或缩短保留，不删除业务数据目录。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## PrometheusRuleFailures

Prometheus 规则执行失败。表达式持续 0m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查最近配置/发布、组件日志与资源预算；监控自故障时使用独立故障域探针交叉核对。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## PrometheusSeriesBudget

活跃序列超过审查线。表达式持续 15m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查最近配置/发布、组件日志与资源预算；监控自故障时使用独立故障域探针交叉核对。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## PrometheusScrapeBudget

应用序列超过目标预算。表达式持续 10m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查最近配置/发布、组件日志与资源预算；监控自故障时使用独立故障域探针交叉核对。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## AlertmanagerNotificationFailures

通知发送失败；默认 null receiver 不会发送。表达式持续 0m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查最近配置/发布、组件日志与资源预算；监控自故障时使用独立故障域探针交叉核对。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## MetricsLabelOverflow

指标序列预算耗尽，更新被丢弃（仅reason=series；合法值归一化不报警）。表达式持续 0m 后触发，级别 warning。

1. 查看 Prometheus 原始序列、target last error 和 Grafana 对应看板，确认 instance/cluster 与真实部署对应。
2. 检查最近配置/发布、组件日志与资源预算；监控自故障时使用独立故障域探针交叉核对。
3. 修复后验证原序列恢复、告警 RESOLVED，记录影响窗口；重复告警须调整根因，阈值需结合7天基线。

## BillingTasksDropped

用量计费任务被丢弃；排查队列和停机顺序。

核对原始指标与快照新鲜度，查看结算错误、worker panic、数据库和共享 lease 日志；按幂等记录在受控后台确认影响范围。不要以 worker completed 推断扣费成功，不要手工重复扣款。修复后确认积压下降、freshness恢复及告警解除；需要补偿时使用现有业务补偿流程。

## BillingSettlementFailures

真实结算提交失败；检查数据库与幂等键。

核对原始指标与快照新鲜度，查看结算错误、worker panic、数据库和共享 lease 日志；按幂等记录在受控后台确认影响范围。不要以 worker completed 推断扣费成功，不要手工重复扣款。修复后确认积压下降、freshness恢复及告警解除；需要补偿时使用现有业务补偿流程。

## BillingQueuePressure

用量队列超过80%容量。

核对原始指标与快照新鲜度，查看结算错误、worker panic、数据库和共享 lease 日志；按幂等记录在受控后台确认影响范围。不要以 worker completed 推断扣费成功，不要手工重复扣款。修复后确认积压下降、freshness恢复及告警解除；需要补偿时使用现有业务补偿流程。

## BillingUnfulfilledPayments

已付款订单超过120秒未交付。

核对原始指标与快照新鲜度，查看结算错误、worker panic、数据库和共享 lease 日志；按幂等记录在受控后台确认影响范围。不要以 worker completed 推断扣费成功，不要手工重复扣款。修复后确认积压下降、freshness恢复及告警解除；需要补偿时使用现有业务补偿流程。

## ClusterSnapshotStale

共享快照超过120秒未成功更新。

核对原始指标与快照新鲜度，查看结算错误、worker panic、数据库和共享 lease 日志；按幂等记录在受控后台确认影响范围。不要以 worker completed 推断扣费成功，不要手工重复扣款。修复后确认积压下降、freshness恢复及告警解除；需要补偿时使用现有业务补偿流程。

## ClusterSnapshotOwnerMissing

共享采样没有 owner；确认是否已启用采样。

核对原始指标与快照新鲜度，查看结算错误、worker panic、数据库和共享 lease 日志；按幂等记录在受控后台确认影响范围。不要以 worker completed 推断扣费成功，不要手工重复扣款。修复后确认积压下降、freshness恢复及告警解除；需要补偿时使用现有业务补偿流程。

## AuthInvalidationLag

鉴权失效事件传播积压超过60秒。

核对原始指标与快照新鲜度，查看结算错误、worker panic、数据库和共享 lease 日志；按幂等记录在受控后台确认影响范围。不要以 worker completed 推断扣费成功，不要手工重复扣款。修复后确认积压下降、freshness恢复及告警解除；需要补偿时使用现有业务补偿流程。

## ClusterSnapshotMissing

owner已运行但组件从未成功采样。检查component标签、SQL表是否存在、账号权限和sampler日志；这与库存0不同。失败快照不能用0代替。恢复后确认对应last_success_timestamp出现且新鲜，再解除告警。

## GatewaySLOBurnFast

99.9%是待7天基线确认的候选SLO，不是实测承诺。短窗5m与长窗1h同时超过14.4倍错误预算燃烧才触发，且短窗≥100、长窗≥1000有效请求。检查最终语义错误（含unclassified）、上游forward结果、容量拒绝和发布；不能用HTTP200掩盖SSE/WS失败。先恢复用户体验并验证双窗口回落，记录影响与预算消耗。

## GatewaySLOBurnSlow

99.9%是待7天基线确认的候选SLO，不是实测承诺。短窗30m与长窗6h同时超过6倍错误预算燃烧才触发，且短窗≥100、长窗≥1000有效请求。检查最终语义错误（含unclassified）、上游forward结果、容量拒绝和发布；不能用HTTP200掩盖SSE/WS失败。先恢复用户体验并验证双窗口回落，记录影响与预算消耗。
