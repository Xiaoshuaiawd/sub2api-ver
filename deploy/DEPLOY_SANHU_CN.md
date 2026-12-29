# Sub2API `feature/sanhu` Docker Compose 部署手册

适用于包含混合计费、跨分组共享订阅、站内余额购买和续订、网关信息保护、计费及支付修复，以及三张 Grafana 看板的 `feature/sanhu`。以下步骤以同机 Linux Docker Engine、BuildKit、Docker Compose v2 和 Bash 为例。监控可在业务启动后单独接入。

## 1. 获取代码并构建镜像

在目标服务器上检出准备上线的 `feature/sanhu` 提交。若服务器已有授权的仓库副本，直接进入对应目录并检出该提交。首次拉取时使用有仓库权限的 Git 账号。

```bash
git clone --branch feature/sanhu --single-branch https://github.com/Xiaoshuaiawd/sub2api-ver.git sub2api-sanhu
cd sub2api-sanhu
```

在仓库根目录运行。后续代码块使用同一个 Bash 会话。

```bash
set -o pipefail
SANHU_ROOT="$(pwd -P)"
SANHU_COMMIT="$(git rev-parse HEAD)"
SANHU_IMAGE="sub2api:sanhu-${SANHU_COMMIT}"
docker compose version
git archive "$SANHU_COMMIT" | docker build --build-arg "COMMIT=$SANHU_COMMIT" -t "$SANHU_IMAGE" -
docker image inspect "$SANHU_IMAGE" --format '{{.Id}}'
```

构建使用所选提交里的前后端代码。保存 commit、镜像标签和镜像 ID 以便追溯。上线时使用下面的镜像覆盖文件，仓库基础 Compose 默认引用 `weishaw/sub2api:latest`。后续升级同样按目标提交构建并更换镜像覆盖文件。 [Docker 构建上下文](https://docs.docker.com/build/concepts/context/)

## 2. 选定业务 Compose 和配置

### 新装

以下示例使用目录挂载版。应用数据、PostgreSQL 和 Redis 持久化目录分别为 `deploy/data/`、`deploy/postgres_data/` 和 `deploy/redis_data/`。基础 Compose 使用 PostgreSQL 18 和 Redis 8。

```bash
APP_PROJECT=sub2api
APP_ENV="$SANHU_ROOT/deploy/.env"
APP_FILES=(-f "$SANHU_ROOT/deploy/docker-compose.local.yml")
if [ ! -e "$APP_ENV" ]; then
  (umask 077; cp "$SANHU_ROOT/deploy/.env.example" "$APP_ENV")
fi
"${EDITOR:-vi}" "$APP_ENV"
```

在 `.env` 中替换下表列出的配置项。

| 配置 | 新装填写方式 |
| --- | --- |
| `POSTGRES_PASSWORD`、`REDIS_PASSWORD` | 各用一次 `openssl rand -hex 32` 生成独立密码，替换模板值 |
| `JWT_SECRET`、`TOTP_ENCRYPTION_KEY` | 各用一次 `openssl rand -hex 32` 生成固定密钥，随业务配置安全备份 |
| `ADMIN_EMAIL`、`ADMIN_PASSWORD` | 填写首位管理员邮箱和密码。密码需为 8 至 72 字节 |
| `RUN_MODE`、`TZ` | 用 `standard` 启用完整计费能力。设定业务时区，例如 `Asia/Shanghai` |
| `BIND_HOST`、`SERVER_PORT` | 同机 HTTPS 反向代理示例使用 `127.0.0.1` 和 `8080`，分别为宿主机监听地址和端口 |

### 原地升级

先用 `docker compose ls` 确认项目名，记录当前应用镜像和数据库、Redis 容器的镜像与挂载。下面路径和项目名用生产原值替换。原来有多个 `-f` 时，在 `APP_FILES` 按原顺序逐个列出。原命令如果指定了 `--project-directory`，两个业务函数也要带相同的参数。

```bash
APP_PROJECT=your-existing-project
APP_ENV=/absolute/path/to/original.env
APP_FILES=(-f /absolute/path/to/original-compose.yml)
```

原有项目名、数据挂载、`.env`、`config.yaml`、数据库密码、JWT 和 TOTP 密钥继续沿用。更换 PostgreSQL 或 Redis 大版本属于单独的升级操作。尤其是目录版或命名卷版，继续采用现网的原文件和目录。

### 两种部署方式都执行

把镜像覆盖保存在部署用户的配置目录。文件名带 commit，可保留上一版做回滚准备。

```bash
APP_OVERRIDE_DIR="$HOME/.config/sub2api/$APP_PROJECT"
mkdir -p "$APP_OVERRIDE_DIR"
APP_IMAGE_OVERRIDE="$APP_OVERRIDE_DIR/image-$SANHU_COMMIT.yml"
cat > "$APP_IMAGE_OVERRIDE" <<EOF
services:
  sub2api:
    image: "$SANHU_IMAGE"
    pull_policy: never
EOF

business() {
  docker compose -p "$APP_PROJECT" --env-file "$APP_ENV" "${APP_FILES[@]}" "$@"
}
APP_MONITOR_FILES=()
app() {
  business -f "$APP_IMAGE_OVERRIDE" "${APP_MONITOR_FILES[@]}" "$@"
}

app config --quiet
app config --images
```

确认应用镜像是 `sub2api:sanhu-<commit>`。若使用已发布的私有镜像，先在目标主机拉取已确认的 tag 或 digest，再在同一覆盖文件中引用。Compose 的相对挂载路径以第一份 Compose 文件为基准。 [Compose 合并规则](https://docs.docker.com/compose/how-tos/multiple-compose-files/merge/)

## 3. 启动或升级业务

**新装**直接启动依赖和应用。

```bash
app up -d --wait --wait-timeout 900
```

**原地升级**先准备可恢复的 PostgreSQL、应用数据与配置、Redis 备份，并保留旧镜像及实际启动配置。安排维护窗口，暂停新的网关请求与下单，处理在途请求、任务和支付订单，停止所有旧应用写入实例后取最终备份。下面以现网已有 `postgres` 服务为例，导出数据库并检查备份目录表。

```bash
business stop sub2api
(
  set -e
  umask 077
  BACKUP_DIR="$(mktemp -d "$HOME/sub2api-backup.XXXXXXXX")"
  business exec -T postgres sh -c 'exec pg_dump -Fc -U "$POSTGRES_USER" -d "$POSTGRES_DB"' > "$BACKUP_DIR/postgres.dump"
  business exec -T postgres pg_restore -l < "$BACKUP_DIR/postgres.dump" > "$BACKUP_DIR/postgres.contents"
  printf '%s\n' "$BACKUP_DIR"
)
```

外部数据库使用现网备份流程。数据库恢复所需的角色和授权也应随生产数据库备份。确认备份完成后，只更新应用容器。

```bash
app up -d --no-deps --wait --wait-timeout 900 sub2api
```

**数据库迁移由应用启动时自动执行。** 已执行的文件记录在 `schema_migrations`，后续启动会跳过。首次升级到包含这些修复的提交会补齐适用迁移，其中 `262_payment_daily_limit_release.sql` 记录支付限额放行时间，`263_usage_billing_shortfall_settlement.sql` 记录补结算结果并同步延迟写入的用量日志。正常升级无需手工执行 SQL。

## 4. 验收后开放流量

```bash
app ps
app logs --tail=150 sub2api
curl -fsS http://127.0.0.1:8080/health
app exec -T postgres sh -c 'exec psql -X -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"' <<'SQL'
SELECT filename, applied_at
FROM schema_migrations
WHERE filename IN (
  '262_payment_daily_limit_release.sql',
  '263_usage_billing_shortfall_settlement.sql'
)
ORDER BY filename;
SQL
```

健康检查端口使用实际的 `SERVER_PORT`。查询应返回两行。检查日志中是否有迁移校验和错误、SQL 错误或依赖连接失败。公开服务使用现有 HTTPS 入口，核对流式响应、WebSocket 和真实客户端 IP 转发。 [入口配置](EDGE_SECURITY.md)

用隔离测试账号核对余额、订单、订阅和用量日志，涉及实际付费的步骤只在测试环境或已安排的小额验收中操作。

| 项目 | 验收点 |
| --- | --- |
| API 调用扣费 | 同一分组、同一把 Key 在订阅配额充足时扣订阅。配额不足且余额足够时整笔扣余额。分别核对倍率和实扣金额 |
| 共享订阅 | 套餐覆盖的分组共享日、周、月额度。从原订单发起的退款对应订单关联的订阅 |
| 余额购买和续订 | 实扣余额、订单和订阅状态一致。相同幂等请求重复提交时只产生一笔扣款 |
| 充值与退款 | 核对回调后订单、到账余额和退款结果。重复通知不重复入账 |
| 网关信息保护 | 返回客户端的模型名保持为请求名，账号接口与上游错误中受保护的信息按当前规则隐藏 |

支付宝官方支付用配置的 HTTPS 回调域名，回调路径为 `/api/v1/payment/webhook/alipay`。需要移动端当面付唤起时，商户应用应具备相应能力，再开启后台开关并验证跳转、二维码备用页与回调入账。 [支付配置与回调验收](../docs/PAYMENT_CN.md)

## 5. 接入监控

按[监控部署说明](monitoring/README.md)准备专用 PostgreSQL 监控账号、Redis exporter 凭证、Grafana 初始密码与外部 Docker 网络。启动后在 Grafana 的 `Sub2API` 文件夹查看三张看板。

| 看板 | 查看内容 |
| --- | --- |
| 业务级 | 计费与支付、渠道与成本、用量队列 |
| 应用级 | 请求体验、SLO、调度与长连接、上游和后台任务 |
| 系统级 | PostgreSQL、Redis、Go 运行时、主机与监控自身 |

首次绑定监控网络应安排维护窗口。已有监控从九张看板更新到三张时，沿用监控 project 和数据卷，按监控说明更新 provisioning 与看板文件。Grafana 默认通过 SSH 隧道访问，内置探针只访问内部 `/readyz`。

## 6. 出现问题时

- **应用未就绪**。先看 `app ps` 和 `app logs --tail=150 sub2api`。数据库尚在恢复时应用会重试。出现凭证错误、迁移错误或校验和不匹配时，保留数据与日志，核对镜像、连接目标和原配置后再重试。
- **业务回滚**。先关闭写入，保留升级后的数据库备份。确认旧应用与当前 schema 兼容后再恢复旧镜像。需要恢复升级前备份时，先核对维护窗口后的调用扣费、订单、回调和退款，确定如何补账与补单，再切换到已验证的恢复实例。
- **监控回滚**。只回退监控配置或停止独立监控 project。监控和业务卷都应保留，尤其避免 `down -v`。
