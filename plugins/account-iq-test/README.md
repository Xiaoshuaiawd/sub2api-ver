# 账号智商测试插件

部署包含 `account.iq_test.v1` 支持的 Sub2API 宿主。现有 OpenAI OAuth 传输插件可与本插件同时启用。

1. 将发布者公钥添加到宿主配置的 `plugins.trusted_publishers`，重启宿主使配置生效。
2. 在「插件管理」上传签名的 `.s2plugin` 文件并启用。
3. 打开「账号管理」，从 OpenAI 或 Anthropic 文本账号的操作菜单选择「智商测试」。使用 OAuth 或 API Key 账号。
4. 选题、选择模型和思考强度，点击「开始测试」。用量计入选中账号的上游额度。

插件包含糖果计数、鹈鹕 SVG、电阻推理、连通性短测和三题 ModelTrace 指纹。数字题按预设答案判断，图形题显示可下载的源码，指纹给出内置库中的候选模型。连通性短测发出一条短文本请求。指纹最多发出三条独立请求。每条请求限时 75 秒，指纹模式部署时需允许该接口等待最长 225 秒。浏览器关闭测试弹窗会取消请求。管理员可在插件管理停用插件，刷新账号页后入口即隐藏。

在本目录执行 `go test ./...` 测试打包器。首次签名时在源码目录之外生成 Ed25519 密钥。

```sh
go run . -generate-key -key /安全目录/account-iq.pem -key-id account-iq-local-v1 -output account-iq-test-0.1.0.s2plugin
```

复用签名密钥时省略 `-generate-key`。命令打印可添加到 `plugins.trusted_publishers` 的公钥条目。
