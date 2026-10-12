# 智能 APIKEY 调度插件

这个插件只接收账号 ID、上游倍率、成功率、首字 p95 和负载等聚合数据。API Key、Base URL、请求正文和用户内容不会发送给插件。宿主先完成模型、分组、权限、利润和并发检查，插件仅对同一人工优先级内的健康 APIKEY 账号排序。

## 构建

在仓库根目录运行：

```bash
OUTPUT=/tmp/intelligent-apikey.s2plugin backend/examples/apikey-scheduler-plugin/build.sh
```

跨平台构建时指定 `GOOS`、`GOARCH`，例如 `GOOS=linux GOARCH=amd64`。生产包需要 Ed25519 PKCS#8 PEM 私钥与发布者 ID：

```bash
openssl genpkey -algorithm Ed25519 -out /安全目录/publisher.pem
GOOS=linux GOARCH=amd64 SIGNING_KEY=/安全目录/publisher.pem KEY_ID=my-apikey-policy OUTPUT=/tmp/intelligent-apikey-linux-amd64.s2plugin backend/examples/apikey-scheduler-plugin/build.sh
```

构建命令会打印发布者公钥 Base64。管理员将该值写入服务端 `plugins.trusted_publishers.my-apikey-policy`。私钥不能进入插件包或服务器配置。开发环境可临时允许未签名包；生产环境保持 `plugins.allow_unsigned: false`。

## 启用

1. 在服务端配置中设置 `gateway.openai_scheduler.intelligent_apikey_enabled: true` 并重启应用。此时只采集指标，原有选路不变。
2. 在「插件管理」上传 `.s2plugin` 包并启用 `openai.apikey.routing_policy.v1`。该插件和现有 OAuth 出站插件是两种独立能力，可以同时启用。
3. 观察历史成本与首字数据后，在「通用设置」开启现有的 **OpenAI 高级调度器**，并把 `intelligent_apikey_rollout_percent` 从 `0` 逐步调整为 `1`、`5`、`25`、`100`（配置文件改动需要重启）。纯 APIKEY 池按该比例应用内置智能排序；OAuth/混合池只受原高级调度设置影响。插件配置初始为 `shadow`，不进一步改动内置排序；确认后可切换为 `active`。
4. 出现异常时，停用插件会立即回退核心智能策略；关闭「高级调度器」可立即回退原选路；关闭 `intelligent_apikey_enabled` 并重启可停止附加指标采集。

该功能只优化 OpenAI 平台、纯 APIKEY 候选池的文本请求。混合 OAuth 池、图片、`compact` 与需要严格粘性的请求不应用这套成本排序，仍由现有调度规则处理。Redis 指标异步聚合；Redis 或插件不可用时，请求仍走宿主内置选择链路。

安全阈值的默认值为：同模型至少 20 个样本后判断长期健康；五分钟错误率超过 3%，或最近 30 秒至少 3 次错误且错误占比达到 50%，即降级。首字 p95 参考同候选的中位水平，默认上限 15 秒；可在 `intelligent_apikey_ttft_limits_ms` 中按实际上游模型覆盖。健康但样本不足的账号获得约 1% 探索机会；故障渠道在短窗冷却后只接受少量单并发恢复探测。阈值和探索比例可在服务端配置中调整。未配置 `intelligent_apikey_rollout_percent` 时默认 0，只采集指标。

上游成本优先取新鲜的倍率探测值，否则取账号倍率；若账号映射到不同上游模型，使用其基础输入／输出单价按 3:1 的归一化 token 比例估算，价格缺失不会被视为零成本。这些是调度估算，不等于上游账单；上线后仍须对比实际结算与首字 p95。插件页面可调整近价阈值和排序快照有效期，停用插件会自动回退内置排序。

## 验证

```bash
cd backend
go test ./cmd/apikey-scheduler-plugin ./cmd/apikey-scheduler-pack ./pkg/pluginapi/v1 -count=1
SUB2API_TEST_POLICY_PACKAGE=/tmp/intelligent-apikey.s2plugin go test -tags unit ./internal/service -run '^TestSchedulingPolicyRuntimeIntegration$' -count=1
node --check examples/apikey-scheduler-plugin/ui/app.js
```
