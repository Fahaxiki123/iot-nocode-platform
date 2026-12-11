# 云端上线与受控网络安全核查清单（V1.2 Section 2.1 & 6.2）

> **核心底线**：旧版 `10+4N` 与新版 `14+4N` 报文内的 2 字节 `DeviceAddr` 仅作设备业务编号，**不构成密码学身份认证**。上云部署时，严禁将无鉴权明文接入与远程启停端口（TCP/UDP `9100`）直接向全公网 `0.0.0.0/0` 裸露。

---

## 一、终端接入通道安全（局部 1 / 局部 5）

- [ ] **1. 禁止全公网开放 `9100`**：阿里云 / 腾讯云安全组（Security Group）中，严禁出现 `0.0.0.0/0 -> TCP/UDP 9100` 放行规则。
- [ ] **2. 受控网络三选一接入**：
  - **方式 A（推荐 · 4G 物联网卡专网 APN）**：向运营商申请物联网专网 APN 或固定出口 NAT 网段，将该网段写入安全组与 `.env` 的 `ALLOWED_CIDRS`。
  - **方式 B（站点级网关 / WireGuard / IPsec 隧道）**：在现场路由器或 4G DTU 侧建立加密隧道接入云主机私网段（如 `10.66.0.0/16`），`iot-gateway` 仅监听隧道网卡 IP。
  - **方式 C（固定宽带公网 IP 白名单）**：LAN 口有线站点拥有固定公网出口 IP 时，按站点出口 `/32` 逐条录入白名单。
- [ ] **3. 主机级 `DOCKER-USER` 防火墙二次兜底**：执行 `sudo bash deploy/security/cloud_firewall_allowlist.sh`，防止 Docker 端口映射绕过宿主机 `INPUT` 防火墙链。
- [ ] **4. 应用层 `ALLOWED_CIDRS` 双重校验**：确认 `.env` 中 `ALLOWED_CIDRS` 已移除测试网段以外的任何宽泛公网地址，`iot-gateway` 在应用层对非白名单源 IP 直接拒收并记录异常审计日志。
- [ ] **5. 断网本地逻辑自治核实**：上线前与板端/PLC 确认，当 4G 信号中断或平台失联时，现场设备具备本地安全联锁自治能力（如高液位停泵、超压泄压），不依赖云端指令维持基础安全。

---

## 二、Web 统一门户、数据库与权限隔离（局部 2 / 局部 3）

- [ ] **6. 统一单入口 HTTPS 加密**：生产环境通过 `deploy/caddy/Caddyfile` 或 `deploy/nginx/nginx.conf`（`:8443`/`:443`）启用 TLS 1.2/1.3，禁止明文传输管理员登录凭据与控制指令。
- [ ] **7. 数据库与内部微服务不对外暴露**：
  - `postgres-db` (`5432`) 仅绑定 `127.0.0.1` 或仅在 `iot_internal` 容器内网可达；
  - `iot-gateway` (`8090`) 与 `nocobase-app` (`13000`) 均经 `web-proxy` 统一反向代理，不向公网直通。
- [ ] **8. 替换默认生产密钥与初始账号口令**：
  - 上线前修改 `.env` 中的 `POSTGRES_SUPERUSER_PASSWORD`、`IOT_MIGRATOR_PASSWORD`、`IOT_INGESTOR_PASSWORD`、`IOT_APP_PASSWORD`、`NOCOBASE_DB_PASSWORD`、`SESSION_SECRET` 与 `NOCOBASE_APP_KEY`（≥ 32 位高熵随机字符串）；
  - 登录系统修改 `admin` / `operator_site_a` / `operator_site_b` 预置演示密码（密码以 `PBKDF2-SHA256` 120,000 次迭代哈希存储于 `public.iot_users`）；
  - 注意 NocoBase `1.6.15` 社区版采用 `AGPL-3.0` 开源许可，且以独立非超级用户 `nocobase_user` 连接主库，业务查询池以 `iot_app` (`NOSUPERUSER NOBYPASSRLS`) 强制执行 `FORCE ROW LEVEL SECURITY`。
- [ ] **9. 站点级数据权限隔离复核**：
  - 使用 `operator_site_a` 登录核实仅可见 `SITE_GROUP_A` 的站点、终端、实时 WebSocket 快照、查询记录与导出 CSV；
  - 使用 `operator_site_b` 登录核实仅可见 `SITE_GROUP_B`，跨区操作与控制下发均被服务端拒绝。

---

## 三、远程控制防盲控与异机灾备（局部 4 / 局部 5）

- [ ] **10. 离线终端严禁盲控**：拔掉测试终端网线或等待超过 `OFFLINE_TIMEOUT_SEC`（默认 30 秒）后，确认 Web 画布与离线 GIS 大屏自动置灰控制按钮并提示「终端离线 · 禁止盲控」，且直接调用 `POST /api/v1/commands/send` 返回 HTTP `409` (`TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN`)。
- [ ] **11. 指令回执审计留痕**：确认所有远程启停与设参操作均写入 `command_logs`（含操作账号 `issued_by`、`SeqID`、原始报文、回执状态与确认时间戳）。
- [ ] **12. 异机备份与恢复演练**：上线前执行一次 `deploy/ops/backup.sh` 并在独立测试容器/异机执行 `deploy/ops/restore.sh`，验证 PostgreSQL 台账、时间分区历史表、无代码字段配置与 WAL 缓冲文件可 100% 完整恢复。
