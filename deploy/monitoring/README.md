# Sub2API 监控部署

此目录是独立 Compose project。它只创建监控数据卷，不定义、更换或删除业务 PostgreSQL/Redis 卷。需要含本次 observability 代码的应用镜像，旧镜像没有 9091 listener。先完成下述准备，再启动；不自动连接真实数据库、不自动发模型请求、不发送外部通知。

## 1. 准备与版本

支持 Linux Docker Engine + Compose v2；生产建议独立监控主机。`images.lock.json` 和 Compose 同时固定发行 tag 与 registry 返回的 manifest digest（2026-11-05 核验），不是浮动 latest：Prometheus 3.5.0、Grafana 12.1.1、Alertmanager 0.28.1、PG exporter 0.20.1、Redis exporter 1.74.0、node exporter 1.9.1、blackbox 0.26.0、cAdvisor 0.56.2（2026-11-06 实机验证后更新）。使用 classic histogram、Prometheus HTTP API 和 Grafana provisioning v1；版本升级前先做漏洞评估、指标 diff、规则与 provision 验证。digest 固定不等于永久安全。

官方依据：[Prometheus 3.5.0](https://github.com/prometheus/prometheus/releases/tag/v3.5.0)、[Grafana 12.1.1](https://grafana.com/grafana/download/12.1.1)、[PG exporter](https://github.com/prometheus-community/postgres_exporter/tree/v0.20.1)、[Redis exporter](https://github.com/oliver006/redis_exporter/tree/v1.74.0)、[Grafana provisioning](https://grafana.com/docs/grafana/latest/administration/provisioning/)。锁定老版本为可复现基线，不声称是最新版本。

从仓库根执行：

```sh
cd deploy/monitoring
cp .env.example .env
mkdir -p secrets
chmod 700 secrets
openssl rand -base64 36 > secrets/grafana_password
# 用本机受控编辑器写下方两个文件，避免凭证进入 shell history。
$EDITOR secrets/postgres_password
$EDITOR secrets/redis_password
# Docker Compose 本地 secret 是 bind mount；让镜像非 root 用户可读。
# 父目录 0700 阻止其他宿主用户读取；生产可使用外部 secret manager。
chmod 444 secrets/grafana_password secrets/postgres_password secrets/redis_password
docker network create sub2api-monitoring
```

`postgres_password` 为专用监控用户的单行纯密码（不含 URL）。`.env` 中 PG_EXPORTER_URI 不含用户名/密码，示例：

```text
postgres:5432/sub2api?sslmode=disable&connect_timeout=3&options=-c%20statement_timeout%3D3000
```

只在同机受控 Docker 网络使用 sslmode=disable。跨主机请改为 TLS verify-full、私网/VPN 和真实 DNS。监控账号创建见 [exporters/README.md](exporters/README.md)，绝不复用应用写账号。

`redis_password` **不是纯密码文本**，是 exporter 官方 JSON 地址映射；未设置 ACL 用户时，键与 `.env` 的 `REDIS_ADDR` 匹配：

```json
{"redis://redis:6379":"REPLACE_WITH_SECRET"}
```

无密码的 Redis 也须显式写 `{"redis://redis:6379":""}`。使用 ACL 用户时，exporter 会将 `REDIS_USER` 合并到地址后查找密码。比如 `REDIS_USER=sub2api_monitor`、`REDIS_ADDR=redis://redis:6379` 对应：

```json
{"redis://sub2api_monitor@redis:6379":"REPLACE_WITH_SECRET"}
```

不能仍用不带用户名的 JSON 键，否则 exporter 不会找到密码，会出现 `NOAUTH`。默认不开启 key scan。

## 2. 接入已有业务实例

服务器取得本分支源码后，可在仓库根目录构建应用镜像：

~~~sh
docker build -t sub2api:monitoring .
~~~

随后把原业务 Compose 的 sub2api 服务 image 改为这个镜像（或你发布的固定镜像 tag），再执行下述合并启动步骤。只启动监控组件不会让旧版应用产生指标。仓库配置不会自动推送或部署；2026-11-06 经用户授权的独立服务器验证见 [实机记录](../../docs/observability/server-validation-2026-11-06.md)。

保留原来的业务 Compose project 名、`.env` 路径和镜像构建方式；不要把下面的 PROJECT 替换成新名字，否则会创建新业务卷。先 `docker compose ls` / `docker inspect` 确认生产 project。先构建/发布包含本次代码的应用镜像并在原业务配置引用其固定 tag/digest；监控不会替换旧应用镜像。

下面是仓库根目录执行的模板，需将 PROJECT 和 env 路径换成原部署值：

```sh
docker compose -p PROJECT --env-file /absolute/path/to/original.env \
  -f deploy/docker-compose.yml -f deploy/monitoring/docker-compose.attach.yml config --quiet
# 审阅合并后的 config，确认 postgres_data/redis_data 的 project/卷名与当前一致。
docker compose -p PROJECT --env-file /absolute/path/to/original.env \
  -f deploy/docker-compose.yml -f deploy/monitoring/docker-compose.attach.yml up -d
cd deploy/monitoring
docker compose --env-file .env config --quiet
docker compose --env-file .env up -d
```

override 仅增加网络和 `METRICS_ENABLED=true`、`METRICS_LISTEN_ADDRESS=0.0.0.0:9091`，不发布 9091。若部署不是仓库示例 Compose，请手动将应用和 exporter 所需 DB/Redis 加入该外部网络，设置 aliases；核对现有网络策略。修改环境变量需要重建应用容器，安排维护窗口。已有 config.yaml 可使用 `metrics.enabled`、`metrics.listen_address`；以应用最终配置优先级为准。

多副本在 `prometheus/targets/app.yml` 中列出每个独立副本，不能填写随机负载均衡地址。跨主机使用固定私网 target，并配置 metrics bearer token secret/TLS；Prometheus scrape 支持 `authorization.credentials_file`。同网络默认不启用 bearer，必须保证该网络成员受控。

Grafana 默认仅监听宿主 `127.0.0.1:3000`，通过 SSH 隧道或已有带访问控制的 HTTPS 管理入口访问。密码读取 secret 文件；更改文件不会重置已经初始化的 Grafana admin 密码，需使用受控管理流程。Prometheus、Alertmanager、exporters 没有宿主端口映射。不要在公网映射这些端口。Grafana 不挂 Docker socket，也不持有业务数据库凭证。

## 3. 主机、容器与探针

Linux 可选启用 `docker compose --profile host up -d`，并取消 `prometheus/targets/host.yml` 与 `containers.yml` 中 target 的注释。node exporter 读取宿主 rootfs；cAdvisor 的 privileged、/var/run 与宿主挂载权限较高，必须明确接受后才开启。禁用 profile 时保持 target 清单为空，避免虚假 down。Docker Desktop 的值是 VM，不是 macOS/物理服务器。Docker 29 的 containerd image store 需要新版 cAdvisor；本配置固定到官方 GHCR 0.56.2，包含 [containerd-snapshotter 支持](https://github.com/google/cadvisor/releases/tag/v0.54.0) 与 [GraphDriver 空值修复](https://github.com/google/cadvisor/releases/tag/v0.56.2)。验收需确认带 `name` 的容器 CPU/内存序列存在，仅 target UP 不足以证明容器采集成功。

默认 blackbox 仅检查内部 `/readyz`，不会调用收费模型。公网可达性、DNS/TLS、业务主机断联必须另在故障域外部署探针；同机 stack 无法对整机宕机可靠通知。外部 HTTPS 探针可另加 blackbox module，并检查证书有效期；不要把内部探测当公网验收。

## 4. 验证与告警

```sh
# 仓库根；Python 依赖建议装到独立 venv
python3 -m venv /tmp/sub2api-monitor-venv
/tmp/sub2api-monitor-venv/bin/pip install PyYAML
PROMTOOL=/absolute/path/to/promtool /tmp/sub2api-monitor-venv/bin/python deploy/monitoring/scripts/validate.py
# 仅解析 Compose 模型，不启动容器；默认使用 docker compose。
python3 deploy/monitoring/scripts/check-compose.py
# 也可设置 DOCKER_COMPOSE=/absolute/path/to/standalone-compose 使用独立二进制。
# 或容器内运行锁定版本工具
cd deploy/monitoring
docker compose exec prometheus promtool check config /etc/prometheus/prometheus.yml
docker compose exec prometheus promtool test rules /etc/prometheus/tests/alerts.test.yml
docker compose exec alertmanager amtool check-config /etc/alertmanager/alertmanager.yml
```

本次已用官方standalone Compose v5.7.0离线执行基础、host profile与业务override合并的 `config` 校验，确认原project卷名和原网络保留；不需要Docker daemon，仍未启动容器。上述为早期静态检查记录，后续实机结果见前述记录。JSON/YAML/promtool 静态验证不能证明 Grafana 已 provision、exporter 已成功授权。启动后检查 Grafana 的 9 张看板、Prometheus targets 全部为 UP、PG/Redis `*_up=1`，并从容器/私网运行 `scripts/smoke.py --metrics http://sub2api:9091 --prometheus http://prometheus:9090`（需要 Python）。公网分别确认 9090/9091/9093/9100/9115/9121/9187 不可达；这必须在实际服务器外部验证。

默认 Alertmanager receiver 为 `local-null`，**不发送邮件/Webhook**。按组织通知渠道配置 receiver 和只读 secret 文件，再隔离路由测试、恢复测试；本仓库不会代发消息。告警手册见 [runbooks](../../docs/observability/runbooks/alerts.md)。无流量、缺失、低流量和 counter reset 的规则语义通过单测；低于五分钟100个有效请求不触发5分钟比例告警。99.9%候选SLO的多窗口burn另设5m/1h同时>14.4和30m/6h同时>6，短窗至少100、长窗至少1000有效样本；目标需基线确认，不是服务承诺。无流量不当成100%成功；没有产生任何事件的 lazy counter 可能尚不存在，无流量规则只对已存在序列生效，target/build 缺失另告警。

## 5. 资源、保留与回滚

初始限制：Prometheus 4GiB/2CPU、Grafana 1GiB、Alertmanager 256MiB、exporter 128MiB 各、可选 cAdvisor 512MiB；是资源预算，不是实测容量承诺。Prometheus 保留15天或30GB持久块先到者，另预留 WAL/head/compaction，建议至少60GiB独立可用空间。调整前测真实 active series、磁盘增长、查询延迟；不要照搬预算挤占 DB/Redis。见 [容量验收](../../docs/observability/capacity-and-cardinality.md)。

配置热更新用重启对应监控容器；Prometheus lifecycle HTTP reload 默认关闭。回滚先关精细维度/共享采样，再设 `METRICS_ENABLED=false` 重建应用。停止监控用本目录 `docker compose down`，**不要加 -v**，不要对业务 project 执行 down。数据保留在独立监控卷中。恢复只启动本目录 stack；业务数据库备份恢复由原流程负责。

Loki/Alloy/Tempo 本次不自动部署：先确定日志脱敏、宿主挂载权限、独立磁盘和保留策略再接入，避免采集凭证/请求正文。本次指标与告警不依赖日志栈。

## 可选 bearer secret（跨主机）

同机私有网络默认无bearer。跨主机时用额外受控override挂载同一token文件，不把宿主路径仅填到环境变量：

```yaml
# 合并到原业务Compose
services:
  sub2api:
    environment:
      METRICS_BEARER_TOKEN_FILE: /run/secrets/metrics_token
    secrets: [metrics_token]
secrets:
  metrics_token:
    file: /absolute/private/path/metrics_token
```

Prometheus所在监控主机另用override给prometheus服务挂载同名secret，并在sub2api scrape job添加：

```yaml
authorization:
  type: Bearer
  credentials_file: /run/secrets/metrics_token
```

两端安全分发同一文件，镜像运行用户只读可读；不将token写入Git或target URL。listener本身不提供TLS，跨机必须另配TLS/mTLS反向代理或VPN与防火墙，不能用明文公网HTTP传bearer。blackbox只访问readyz，无需该token。变更secret后重启应用与Prometheus加载。
