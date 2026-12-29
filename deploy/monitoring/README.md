# Sub2API 监控部署

监控以独立 Compose project 运行，业务数据卷继续由原业务 project 管理。应用镜像需包含 9091 指标监听器。先按 [业务部署手册](../DEPLOY_SANHU_CN.md) 构建并启动 `feature/sanhu`，再接入监控。若现网已运行这套监控，直接看[更新已有监控](#更新已有监控)。

## 1. 准备与版本

支持 Linux Docker Engine + Compose v2；生产建议独立监控主机。`images.lock.json` 和 Compose 同时固定发行 tag 与 registry 返回的 manifest digest（2026-11-05 核验），不是浮动 latest：Prometheus 3.5.0、Grafana 12.1.1、Alertmanager 0.28.1、PG exporter 0.20.1、Redis exporter 1.74.0、node exporter 1.9.1、blackbox 0.26.0、cAdvisor 0.56.2（2026-11-06 实机验证后更新）。使用 classic histogram、Prometheus HTTP API 和 Grafana provisioning v1；版本升级前先做漏洞评估、指标 diff、规则与 provision 验证。digest 固定不等于永久安全。

官方依据：[Prometheus 3.5.0](https://github.com/prometheus/prometheus/releases/tag/v3.5.0)、[Grafana 12.1.1](https://grafana.com/grafana/download/12.1.1)、[PG exporter](https://github.com/prometheus-community/postgres_exporter/tree/v0.20.1)、[Redis exporter](https://github.com/oliver006/redis_exporter/tree/v1.74.0)、[Grafana provisioning](https://grafana.com/docs/grafana/latest/administration/provisioning/)。锁定老版本为可复现基线，不声称是最新版本。

本节沿用业务部署手册中的 Bash 会话和 `SANHU_ROOT`。先确定监控项目名、新老服务使用的共享网络和独立配置路径。

```bash
MON_DIR="$SANHU_ROOT/deploy/monitoring"
MON_PROJECT=sub2api-monitoring
export MONITORING_NETWORK=sub2api-monitoring
if [ ! -e "$MON_DIR/.env" ]; then
  (umask 077; cp "$MON_DIR/.env.example" "$MON_DIR/.env")
fi
(
  cd "$MON_DIR" || exit
  umask 077
  mkdir -p secrets
  chmod 700 secrets
  if [ ! -e secrets/grafana_password ]; then
    openssl rand -base64 36 > secrets/grafana_password
  fi
)
if ! docker network inspect "$MONITORING_NETWORK" >/dev/null 2>&1; then
  docker network create "$MONITORING_NETWORK"
fi
```

按 [exporter 最小权限说明](exporters/README.md) 创建监控账号。若业务使用仓库自带的 PostgreSQL 服务，可以用下面的命令进入 `psql`，再执行文档中的角色授权和 `\password`。

```bash
app exec postgres sh -c 'exec psql -U "$POSTGRES_USER" -d "$POSTGRES_DB"'
```

在监控目录编辑 `.env`，确认 `PG_EXPORTER_USER`、`PG_EXPORTER_URI` 的数据库名与角色匹配，`REDIS_ADDR` 和 `REDIS_USER` 与真实 Redis 配置匹配。再填写两个 secret 文件。

```bash
(
  cd "$MON_DIR" || exit
  umask 077
  "${EDITOR:-vi}" .env
  "${EDITOR:-vi}" secrets/postgres_password
  "${EDITOR:-vi}" secrets/redis_password
  # Docker Compose 本地 secret 是 bind mount；让镜像非 root 用户可读。
  # 0700 父目录限制其他宿主用户通过该路径读取。
  chmod 444 secrets/grafana_password secrets/postgres_password secrets/redis_password
)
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

## 2. 接入业务实例

以下命令沿用业务手册定义的 `app` 函数。业务主文件先于镜像覆盖文件和监控接入文件，原 project 名与数据挂载继续沿用。第一次接入时，Compose 可能重建应用、PostgreSQL 和 Redis 容器以应用新的网络配置，请在维护窗口执行。已在 `APP_FILES` 引用接入文件时，保留一处引用即可。

```bash
APP_MONITOR_FILES=(-f "$MON_DIR/docker-compose.attach.yml")
app config --quiet
app config --images
app up -d --wait --wait-timeout 900 sub2api postgres redis

mon() {
  docker compose -p "$MON_PROJECT" --env-file "$MON_DIR/.env" \
    -f "$MON_DIR/docker-compose.yml" "$@"
}
mon config --quiet
mon up -d
mon ps
```

接入文件适用于包含 `sub2api`、`postgres`、`redis` 三个服务的业务 Compose。应用在共享网络监听 `0.0.0.0:9091`，宿主机无需映射 9091。若使用外部数据库或自定义服务名，按实际网络和目标调整接入文件与对应 exporter 地址。自定义网络名应在业务和监控 Compose 中一致。

多副本在 `prometheus/targets/app.yml` 中列出每个独立副本，不能填写随机负载均衡地址。跨主机使用固定私网 target，并配置 metrics bearer token secret/TLS；Prometheus scrape 支持 `authorization.credentials_file`。同网络默认不启用 bearer，必须保证该网络成员受控。

Grafana 默认仅监听宿主 `127.0.0.1:3000`，通过 SSH 隧道或已有带访问控制的 HTTPS 管理入口访问。密码读取 secret 文件；更改文件不会重置已经初始化的 Grafana admin 密码，需使用受控管理流程。Prometheus、Alertmanager、exporters 没有宿主端口映射。不要在公网映射这些端口。Grafana 不挂 Docker socket，也不持有业务数据库凭证。

使用默认 Grafana 端口时，在本机开隧道，然后浏览 [http://127.0.0.1:3000](http://127.0.0.1:3000)。

```sh
ssh -N -L 127.0.0.1:3000:127.0.0.1:3000 your-user@your-server
```

### 更新已有监控

用同一个监控 project、`.env`、secret 文件和持久卷加载新版配置。更新到目标提交时，确保挂载目录 `grafana/dashboards/` 中只保留新版的三个供应文件。若配置从 Git 检出，切换提交会移除已退役的文件。使用复制部署时，请同步移除目标中已退役的文件。

在新版监控目录执行，`MON_PROJECT` 使用现网值，`MON_DIR` 指向新版目录。现网使用 `host` profile 时保留该启动参数。

```sh
MON_DIR="$(pwd -P)"
MON_PROJECT=sub2api-monitoring
mon() {
  docker compose -p "$MON_PROJECT" --env-file "$MON_DIR/.env" \
    -f "$MON_DIR/docker-compose.yml" "$@"
}
mon config --quiet
mon up -d
mon restart grafana prometheus alertmanager
mon ps
```

如果应用已经提供指标，只更新看板和监控配置时无需重启业务容器。Grafana 将读取新版 provisioning 文件并清理退役看板。后续运维继续使用原监控项目名，业务如果已经接入监控网络也应继续带上接入文件。

## 3. 主机、容器与探针

Linux 可选启用 `docker compose --profile host up -d`，并取消 `prometheus/targets/host.yml` 与 `containers.yml` 中 target 的注释。node exporter 读取宿主 rootfs；cAdvisor 的 privileged、/var/run 与宿主挂载权限较高，必须明确接受后才开启。禁用 profile 时保持 target 清单为空，避免虚假 down。Docker Desktop 的值是 VM，不是 macOS/物理服务器。Docker 29 的 containerd image store 需要新版 cAdvisor；本配置固定到官方 GHCR 0.56.2，包含 [containerd-snapshotter 支持](https://github.com/google/cadvisor/releases/tag/v0.54.0) 与 [GraphDriver 空值修复](https://github.com/google/cadvisor/releases/tag/v0.56.2)。验收需确认带 `name` 的容器 CPU/内存序列存在，仅 target UP 不足以证明容器采集成功。

默认 blackbox 仅检查内部 `/readyz`，不会调用收费模型。公网可达性、DNS/TLS、业务主机断联必须另在故障域外部署探针；同机 stack 无法对整机宕机可靠通知。外部 HTTPS 探针可另加 blackbox module，并检查证书有效期；不要把内部探测当公网验收。

## 4. Grafana 看板

| 看板 | 默认显示 | 展开查看 |
|---|---|---|
| 业务级 | 结算结果、已付款未交付订单、实扣金额、上游估算成本 | 计费与支付、渠道与成本、用量队列 |
| 应用级 | 文本 SLO 错误率、首字延迟、排队等待、WebSocket 连接获取 | 请求体验与 SLO、调度与长连接、上游调用诊断、后台任务与鉴权 |
| 系统级 | PostgreSQL 和 Redis 依赖健康、抓取健康、进程 CPU、进程内存 | PostgreSQL、Redis、Go 运行时与主机资源、监控自身 |

三张看板默认显示最近一小时。通过看板顶部的链接切换时会带上时间范围和当前筛选。
从旧版升级时，Grafana 保留原「计费与支付」「总览与 SLO」「主机与 Go 运行时」的 UID，移除已退役的六张文件供应看板。
自建看板和 Prometheus 历史数据不受此调整影响。

## 5. 验证与告警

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

启动后等待一个采集周期，打开 Grafana 的 `Sub2API` 文件夹检查三张看板。用 Prometheus 容器查抓取状态与依赖健康。

```sh
mon exec -T prometheus promtool query instant http://127.0.0.1:9090 'up'
mon exec -T prometheus promtool query instant http://127.0.0.1:9090 'pg_up or redis_up or probe_success'
```

确认已启用的 target 都有序列且值为 1，第二条查询至少包含 `pg_up`、`redis_up`、`probe_success` 三项且均为 1。也可从私网运行 `scripts/smoke.py --metrics http://sub2api:9091 --prometheus http://prometheus:9090`（需要 Python）。从服务器外部确认各监控服务端口的访问控制符合预期。

默认 Alertmanager receiver 为 `local-null`，**不发送邮件/Webhook**。按组织通知渠道配置 receiver 和只读 secret 文件，再隔离路由测试、恢复测试；本仓库不会代发消息。告警手册见 [runbooks](../../docs/observability/runbooks/alerts.md)。无流量、缺失、低流量和 counter reset 的规则语义通过单测；低于五分钟100个有效请求不触发5分钟比例告警。99.9%候选SLO的多窗口burn另设5m/1h同时>14.4和30m/6h同时>6，短窗至少100、长窗至少1000有效样本；目标需基线确认，不是服务承诺。无流量不当成100%成功；没有产生任何事件的 lazy counter 可能尚不存在，无流量规则只对已存在序列生效，target/build 缺失另告警。

## 6. 资源、保留与回滚

初始资源预算为 Prometheus 4GiB/2CPU、Grafana 1GiB、Alertmanager 256MiB、exporter 各 128MiB、可选 cAdvisor 512MiB。Prometheus 保留 15 天或 30GB 持久块，先到者为准。另为 WAL、head 和 compaction 留出空间，建议至少 60GiB 独立可用空间。调整前测量真实 active series、磁盘增长和查询延迟。 [容量验收](../../docs/observability/capacity-and-cardinality.md)

修改 Prometheus 或 Alertmanager 配置后重启对应容器，Prometheus lifecycle HTTP reload 默认关闭。停止监控可用 `mon down`，保留独立监控卷。需要关闭应用指标时，在业务 Compose 最后一个覆盖文件中设 `METRICS_ENABLED: "false"`，再用 `app up -d --no-deps sub2api` 重建应用。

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
