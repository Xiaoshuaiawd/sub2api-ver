# OpenAI 调度保护插件

部署包含 `openai.scheduler.guard.v1` 能力的 Sub2API 版本，再在「插件管理」上传并启用签名包。使用现有发布者时沿用已配置的公钥。新增发布者时，将生成的 `plugins.trusted_publishers` 条目合并到服务器配置并重启服务。

真实首字超过 15 秒时，账号冷却 10 分钟，当前请求继续执行。冷却到期后，账号重新参与选号，由 Redis 保证每次只有一个恢复请求通过。OpenAI OAuth 账号遇到瞬时 429 时，各网关实例按上游 Retry-After 或系统配置的 429 冷却时间暂避该账号。过载换号复用网关的重放条件和次数上限。流式连接使用 SSE 保活，真实首字耗时按模型输出计算。

从这个目录构建签名包。

```bash
go run . -key /path/to/ed25519-private.pem -key-id account-iq-local-v1 -output /tmp/openai-scheduler-guard-0.1.0.s2plugin
```

发布者私钥使用 PKCS#8 PEM 格式，保存在本机的受限路径。构建输出仅包含发布者公钥配置。
