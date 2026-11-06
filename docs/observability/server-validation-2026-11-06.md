# 2026-11-06 Linux 服务器部署验证

## 环境与边界

经用户授权，在指定服务器部署独立验证环境。Ubuntu 22.04.5、x86_64、80 个逻辑 CPU、125 GiB 可用总内存、约 880 GB 根分区，Docker 29.8.2 / Compose 5.6.0。本次不是先前讨论的 12C/32GB 容量验收。

- 服务器目录：`/opt/sub2api-monitoring-validation`。
- 应用源码 commit：`1009d4d28`；在服务器完整构建前端和 Go embed 镜像 `sub2api:monitoring-1009d4d28`。
- 应用构建 manifest digest：`sha256:31d465711d0a80165d8138b989beb52e6feaeccb7371fc2fce9f8fad5c7f74ba`。
- 业务项目：`sub2api-observability-validation`；监控项目：`sub2api-monitoring-validation`；网络：`sub2api-monitoring-validation-net`。
- 创建全新业务及监控卷；原有 `deploy_*` 卷与后来出现的另一套监控部署均未修改。
- PostgreSQL 18 / Redis 8 使用独立监控账号；数据库监控角色只读，Redis ACL 不开放写入、SCAN 或脚本执行。
- 模拟上游仅在验证网络可达，使用独立测试 CA 的 HTTPS；证书 30 天有效，仅用于此次测试。没有配置真实模型服务商、真实支付渠道或外发通知接收人。
- 测试账号中的余额为隔离数据库内的合成数据，不能作为实际财务数据使用。

## 实机发现并修复的问题

1. Prometheus 3.5.0 不接受 `--web.enable-lifecycle=false`，进程反复退出；移除该参数，保留默认关闭，并查询运行时 flags 确认。
2. cAdvisor 0.52.1 无法识别 Docker 29 的 containerd image store，target UP 但缺少容器数据；升级至官方 GHCR 0.56.2 并固定 registry manifest digest，确认带容器名称的内存序列存在。
3. Redis exporter 指定 ACL 用户时，密码 JSON 映射键必须包含用户名；原无用户名示例导致 `NOAUTH`。修正文档和验证环境文件，`redis_up` 恢复为 1。
4. 增强 `scripts/smoke.py`：除 target UP 外，还检查 PG/Redis 实际连接、blackbox 成功、主机 CPU 和具名容器内存数据，防止 exporter 假健康。

## 已通过的检查

- Docker Compose 实际启动；基础、host profile 和 attach 合并模型校验均通过。
- 8 个 Prometheus targets UP；`pg_up=1`、`redis_up=1`、`probe_success=1`。
- node exporter 采集 80 个逻辑 CPU；cAdvisor 采集具名容器 CPU/内存数据。
- 应用 `/livez`、`/readyz`、`/metrics` 正常；指标端口独立于业务 HTTP。
- Grafana API 验证 9 张 provisioned 看板；Prometheus datasource health 为 OK；默认首页设为“01 Sub2API 总览与 SLO”，时区为 Asia/Shanghai。
- 96 条看板表达式在真实 Prometheus 上解析并执行成功。没有发生的业务事件仍可能返回空向量，不能视为所有业务路径已经覆盖；未声称进行过浏览器视觉验收。
- Prometheus 配置、21 条 recording rules、30 条 alerts 及规则场景单测通过；Alertmanager `amtool check-config` 通过。
- 普通 JSON 与 SSE 各一次成功，`response.failed` 流终态一次失败，缺少 model 一次 400；最终计数分别为成功 2、上游失败 1、业务拒绝 1，inflight 回到 0，成功计费提交 2 次。
- WebSocket 客户端实际完成 `response.created → response.output_text.delta → response.completed`，逻辑请求成功与计费提交各计 1 次。
- 双上游重试：12 个普通客户端请求全部成功，上游 HTTP 尝试记录 12 次成功、2 次失败；失败没有重复算作客户端逻辑失败。完成后故障账号已禁用。
- Grafana / 应用 / Prometheus / 指标 / Alertmanager 映射仅监听 `127.0.0.1` 的 13000 / 18080 / 19090 / 19091 / 19093。开发机对这些端口及 exporter 端口的 HTTP 请求均超时；裸 TCP connect 在当前网络代理环境不能可靠证明端口开放或关闭。

## Redis 实际故障与恢复演练

仅停止独立验证项目的 Redis，未停止宿主上的另一套 Redis。故障时 `/readyz=503`，`/livez=200`、`/metrics=200`，Prometheus 仍能采集应用。持续超过规则等待窗口后，`RedisUnavailable` 与 `ReadinessProbeFailed` 达到 firing；脚本在 `finally` 中恢复 Redis。最终 readyz 回到 200，Redis 告警消失，完整 smoke 再次通过。外发通知仍关闭，此验证覆盖规则评估和恢复，不代表邮件/Webhook 送达。

最终 96 条看板表达式全部执行成功，其中 15 条为空（对应未发生的业务指标或不足时间窗口），其余已有实机样本。

## 访问与运维

服务器 `runtime/access.txt` 为 root 0600，保存 SSH 隧道命令、Grafana 与测试应用的登录信息；`runtime/credentials.json` 为 root 0600，包含部署专用凭证，不提交到 Git。测试指标快照位于 `runtime/*-metrics.prom`，故障记录位于 `fault.log` 和 `runtime/fault-result.json`。

业务管理命令在 `runtime` 执行：

```sh
docker compose -f business-compose.json ps
```

监控管理命令在 `source/deploy/monitoring` 执行：

```sh
docker compose -p sub2api-monitoring-validation \
  -f docker-compose.yml -f validation.override.json --profile host ps
python3 scripts/smoke.py --metrics http://127.0.0.1:19091 --prometheus http://127.0.0.1:19090
```

Alertmanager 使用 `local-null` 接收器，告警可在 Prometheus / Grafana 中查看，未发送邮件或 Webhook。未进行 1000 RPS、10000 并发、长期磁盘增长、监控开关性能对照、整机故障域或真实模型供应商验证。本记录不能作为生产容量承诺。

## 后续变更：按用户要求开放公网页面

用户在验收后要求直接通过公网 IP 访问。仅在该验证服务器将 Grafana 13000 和测试应用 18080 的宿主监听改为 `0.0.0.0`，新增对应 UFW 放行规则，并为 Grafana 配置实际公网 root URL。业务及监控配置已保存 `.loopback.bak` 备份。仓库通用 Compose 仍默认仅本机监听，不改变其他部署的默认行为。

外部开发机实际请求：Grafana `/login`、`/api/health` 和应用 `/login`、`/health` 均返回 200；未登录请求 Grafana `/api/search` 返回 401。登录信息保持不变，服务器 `runtime/access.txt` 已更新为公网入口。Prometheus 19090、指标 19091、Alertmanager 19093 仍仅监听本机，数据库和 exporter 没有公网端口映射。变更后完整 smoke 再次通过。

当前入口为 HTTP 测试入口，尚未配置域名和 HTTPS。
