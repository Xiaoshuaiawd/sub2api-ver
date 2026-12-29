# Exporter 最小权限准备

PostgreSQL 用管理员经受控终端创建专用账号（密码由 secret manager 注入，勿写 Git）：

```sql
CREATE ROLE sub2api_monitor LOGIN CONNECTION LIMIT 3;
GRANT pg_monitor TO sub2api_monitor;
GRANT CONNECT ON DATABASE sub2api TO sub2api_monitor;
ALTER ROLE sub2api_monitor SET statement_timeout = '3s';
ALTER ROLE sub2api_monitor SET lock_timeout = '1s';
ALTER ROLE sub2api_monitor SET default_transaction_read_only = on;
```

用 `\password sub2api_monitor` 交互设密码。pg_hba 仅允许 exporter 网络/地址；pg_monitor 包含较广统计读取权限，按真实部署审查。未自动启用 pg_stat_statements、任意 SQL/逐表扫描。锁定 exporter 的 DATA_SOURCE_PASS_FILE 是纯密码文件，URI/用户名单独配置；启动日志和 `pg_up` 必须在真实 PG18 上验收，不因为 registry 镜像存在就宣称版本集成通过。

Redis 使用单独 ACL 用户，按锁定 [官方 README](https://github.com/oliver006/redis_exporter/tree/v1.74.0#redis-authentication) 的命令集合起步，根据实际 collector 收紧。默认仅 INFO/基础统计，不配置 check-keys/check-streams/脚本。`REDIS_PASSWORD_FILE` 是 JSON 地址到密码的映射；设置 `REDIS_USER=sub2api_monitor` 后，映射键须为 `redis://sub2api_monitor@redis:6379`（exporter 会先合并 ACL 用户名再查找），而非 `redis://redis:6379`；连接超时3秒小于5秒 scrape timeout。ACL 设置后观察 exporter 错误逐项授权，不授予 `+@all`。Redis8 ACL 与持久化/集群场景须在实际环境检查。

node/cAdvisor 仅 Linux `host` profile 开启。cAdvisor 可以读到容器元数据并需要高宿主权限，不能视为普通无权限 sidecar；不适合的环境改用已有受控宿主 exporter。exporter 无宿主端口。Prometheus job `up` 只证明抓取成功，`pg_up`/`redis_up` 才证明 exporter 的数据库连接结果。
