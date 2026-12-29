# 容量与基数验收

目标每实例 ≤15,000 series，scrape sample_limit=30,000；全站 50,000 起步预算、100,000 审查线。label guard 把越界值归并/拒绝；禁止用户、邮箱/IP、API Key、请求/订单 ID、任意 URL/错误/SQL/Redis key。直方图组合数乘以 bucket+sum+count 计入预算。

本次部署与静态测试不证明 1,000 RPS/10,000 并发；尚未在12C/32GB服务器进行关闭/开启对照压测。配置是起点，不是容量承诺。

验收步骤：

1. 同一构建、同一数据与 mock upstream，比较 metrics disabled/enabled；100→500→1000 RPS，每档稳态至少15分钟，分开测短请求、SSE和WS；不向真实上游发收费请求。
2. 长流并发1000→5000→10000，各阶段监视 CPU/RSS/alloc/GC/FD、E2E p99、完成/开始/在途、TTFB/有效首字覆盖、队列和结算延迟。未实现的有效首字与WS轮次不能用 HTTP 指标替代验收。
3. 记录 active series、scrape_samples_scraped、scrape p95（目标<200ms）、Prometheus样本写入速率/TSDB增长、查询p95、数据库额外QPS。评估目标：CPU增量≤2%、网关p99增量<1ms，未测不得宣称满足。
4. 重启测试counter reset，多实例实际计数与mock输入对齐；关闭DB/Redis时仍可抓 `/metrics`，ready状态按真实硬依赖变化，外部探针能检测整机失联。
5. 单实例灰度24小时，再全量；7天基线后修正阈值，记录series增长与查询慢面板。

轻量工具 `deploy/monitoring/scripts/load.py` 仅支持 localhost mock/read-only URL，给出请求数、错误、RPS与p50/p95/p99；不是开放环压测器，不可凭其线程数推断真实并发或外部用户体验。生产容量验收需固定速率压测工具和独立负载机。

Prometheus15天/30GB为持久块限制，WAL/head/合并仍需余量；至少预留60GiB起步。远程监控与独立故障域能避免业务主机宕机时一起失明。每月检查无用序列、churn、磁盘与告警噪声，每季度恢复/通知演练。
