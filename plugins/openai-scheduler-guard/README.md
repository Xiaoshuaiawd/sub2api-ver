# OpenAI 调度保护插件

部署包含 `openai.scheduler.guard.v1` 能力的 Sub2API 版本，再在「插件管理」上传并启用签名包。使用现有发布者时沿用已配置的公钥。新增发布者时，将生成的 `plugins.trusted_publishers` 条目合并到服务器配置并重启服务。

真实首字耗时达到 20 秒时，账号冷却 10 分钟。收到真实输出的请求继续执行。冷却到期后，账号重新参与选号，由 Redis 保证每次只有一个恢复请求通过。

正式输出前收到 429 或上游容量过载错误时，网关按近期成功率和调度评分选择空闲账号重试。没有合格的空闲账号时，返回上游错误。过载账号暂停接收新请求至少 30 秒。上游提供更长的 Retry-After 时，暂停时间最多为 10 分钟。普通瞬时 429 按上游 Retry-After 或系统配置处理。临时换号保留原会话绑定。真实首字耗时按模型输出计算。

从这个目录构建签名包。

```bash
go run . -key /path/to/ed25519-private.pem -key-id account-iq-local-v1 -output /tmp/openai-scheduler-guard-0.1.0.s2plugin
```

发布者私钥使用 PKCS#8 PEM 格式，保存在本机的受限路径。构建输出仅包含发布者公钥配置。
