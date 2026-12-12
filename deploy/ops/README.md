# v2.0.2 部署与灾备

## 首次启动

已配好数据库的实例保留原有角色密码、应用密钥及存储卷，先使用原版本的工具保存回退快照，再运行 `db/migrations/apply_upgrade.ps1` 或 `apply_upgrade.sh`。Docker 部署可先仅启动 `postgres-db`，在旧库升级前其健康检查会继续等待 2.0.2 哨兵。Windows 升级用 `-UseDocker`，Linux 用 `USE_DOCKER=1`。不要删除旧卷。

新环境执行以下命令。需要 Node.js 22.9+、Docker Engine 和 Compose v2。

```sh
node deploy/ops/init-env.mjs
docker compose build
docker compose up -d --wait
```

* `init-env.mjs` 只创建新文件，分别生成 32 字节随机值。保存好 .env，首用户 `admin` 的密码在 `BOOTSTRAP_ADMIN_PASSWORD`。首次登录并另存密码后可清空引导变量。管理员锁定时，维护人员可把新密码通过标准输入交给 `docker compose run --rm -T iot-gateway -reset-admin`，输入一行后回车。不要把密码写进命令行或日志。
* 默认三个服务。访问 [本机门户](https://localhost:8443/)。本地开发证书由镜像中的 OpenSSL 生成。生产应把正式证书 `fullchain.pem` 和 `privkey.pem` 装入 `iot_platform_web_tls_certs`，核对受信任域名，设置 `APP_ENV=production`。生产仅从 HTTPS 入口访问，HTTP、数据库、调试和终端端口默认限本机。若配置跨域访问，请设置精确的 `CORS_ALLOWED_ORIGINS`。Go 原生连接远程数据库时可另设 `DB_SSLMODE=verify-full`、`DB_SSLROOTCERT=/path/to/ca.pem`。
* 需要旧门户时执行 `docker compose --profile legacy-nocobase up -d --wait`。服务探活成功后管理员可见入口。NocoBase 可维护自身元数据，平台业务表仅供查阅。关闭时执行 `docker compose --profile legacy-nocobase stop nocobase-app`。保留旧附件卷即可再次启用。
* 断网环境应事先在相同架构机器上构建并保存 `iot-platform/iot-gateway:2.0.2`、`iot-platform/web-proxy:2.0.2`、`postgres:16-alpine` 以及可选旧门户镜像。带入镜像、源码及匹配的前端 dist 后，使用 `docker compose up -d --no-build --pull never --wait`。镜像构建需要依赖源，启动时不会安装证书工具。

## 一致性备份与恢复

两个入口共用 `snapshot.mjs`，使用原生 PostgreSQL 16 客户端或 Docker 容器。Windows 用系统 tar，Linux 用 GNU tar。先关闭写入端，确保数据库、附件和 WAL 同属一个停写窗口。Docker 模式先执行 `docker compose --profile legacy-nocobase stop web-proxy iot-gateway nocobase-app`，保持数据库运行。原生模式请停止目标实例的网关及其他客户端。脚本不会强制结束其他进程。生产需提供独立且至少 16 字符的 `BACKUP_PASSPHRASE` 进程环境变量。密钥与快照分开保管。

```powershell
.\deploy\ops\backup.ps1 -Mode Docker -OutputDir C:\backups -Compress
.\deploy\ops\restore.ps1 -Mode Docker -SnapshotDir C:\backups\backup_xxx -VerifyOnly
.\deploy\ops\restore.ps1 -Mode Docker -SnapshotDir C:\backups\backup_xxx
```

```sh
export BACKUP_MODE=Native PGHOST=127.0.0.1 PGPORT=15432
deploy/ops/backup.sh /srv/backups
deploy/ops/restore.sh /srv/backups/backup_xxx.tar.gz --verify-only
deploy/ops/restore.sh /srv/backups/backup_xxx.tar.gz
```

备份路径以命令输出的 `SNAPSHOT_DIR` 或 `ARCHIVE_PATH` 为准。Windows 原生模式使用 `-Mode Native -PgHost 127.0.0.1 -PgPort 15432`，端口按部署调整。原生实例可另设 `PGPASSWORD` 指定目标超级用户密码。恢复前核实目标库名、连接和 .env 中的四个业务角色密码。新集群只创建缺失的角色，保留目标已有角色及口令。若为全新目录，可使用 `-RecoverEnv` 或 `--recover-env` 从认证加密的配置恢复 .env，拒绝覆盖已有文件。若新机使用独立数据库密码，预先建立目标 .env 并保留源设备加密密钥和旧门户 APP_KEY。

* 快照包含 PostgreSQL 全库（包括布局中的背景）、`data/gateway`、`data/attachments`、`data/backgrounds`、`deploy/tiles`，以及存在的 `data/nocobase_storage` 或附件卷。只支持普通文件和目录。还未实现的设备端密钥逻辑需在对应版本再次实测。
* 仅 .env 由 scrypt 和 AES-256-GCM 保护。SQL、WAL、附件与地图仍含敏感数据，快照应存于加密介质。只恢复来自受信任来源的快照，SHA-256 清单用于检错。当前库恢复要求 v2.0.2，旧格式配置解密兼容仅供迁移，旧库按原版本恢复并升级。非标准目录、由进程临时注入的密钥和正式 TLS 证书需另行保管。
* `VerifyOnly` 验证文件与临时数据库，不切换服务。正式恢复在暂存库清空旧会话并将 pending 指令标为结果未知，操作员应重新登录、核实实际状态。恢复的 WAL 仅用于历史记录补写。先检查结果再启动服务。Docker 用 `docker compose up -d --force-recreate --wait` 重新挂载目录。旧门户附件恢复到新卷并更新 .env，确保没有进程级的旧 `NOCOBASE_VOLUME` 覆盖它。
* SQL 验证失败保留旧库。切换时数据库改名共用一个事务，文件切换异常时按相反顺序恢复。数据库与文件系统没有跨介质事务。断电后或需要人工回退时，保持停写，核对原库、`_stage_` 临时库、`PREVIOUS_DATABASE`、原文件与 `.previous_编号`、`.staged_编号` 目录。先单独保留当前版本，再将同一编号的旧库和目录改回原名，必要时恢复 .env 的旧卷名。复查旧会话及在途记录后启动。在回退验收前不要清除旧副本。
