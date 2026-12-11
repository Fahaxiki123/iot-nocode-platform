# 阶段一两项前置短测与 V2.0.1 安全架构验证手册 (`SHORT_TEST_RUNBOOK.md`)

> **适用版本**：《分散终端远程监控与无代码配置平台 V2.0.1》（覆盖 V1.2 阶段一两项前置短测 + 全量安全/协议/行级隔离/原位升级加固）  
> **核心目标**：用最短路径实测验证 **① 统一 PostgreSQL 16 主库无代码增改字段与网关实时入库零丢包联动**，以及 **② 真实 PBKDF2 登录会话 + 非超管 `iot_app` 数据库 `ENABLE + FORCE ROW LEVEL SECURITY` 双账号（`operator_site_a` / `operator_site_b`）按站点分组强制隔离**。

---

## 一、统一主库与四角色最小权限架构（零商业外部数据源插件 · 零表冲突）

```mermaid
flowchart LR
    T["200台分散终端 (10+4N / 14+4N)"] -->|"受控网络 TCP/UDP :9100"| GW["iot-gateway (Go 1.23)"]
    NB["nocobase-app (1.6.15 AGPL-3.0 社区版)"] -->|"nocobase_user (NOSUPERUSER)"| PG[("postgres-db (PG16: iot_platform)")]
    WEB["web-portal (Vue3 浅色企业工作台)"] -->|"HttpOnly Cookie / Bearer 会话"| GW
    GW -->|"业务查询池: iot_app (FORCE RLS)"| PG
    GW -->|"采集/WAL回放连接: iot_ingestor"| PG
    PG -->|"pg_notify('nocode_schema_changed')"| GW
```

### V2.0 关键合规与安全设计
1. **零商业插件 & 开源许可边界清晰 (`#16`)**：
   - `nocobase/nocobase:1.6.15` 社区版采用 **AGPL-3.0** 协议（内部自建运维无需商业授权；若修改 NocoBase 本身源码对外提供 SaaS 服务须遵循 AGPL-3.0 开源义务）。
   - 平台网关认证表独立命名为 `public.iot_users` 与 `public.iot_site_permissions`，**绝不创建 `public.users`**，与 NocoBase 自身管理的 `public.users` 系统表共库零冲突。
2. **四角色最小权限、环境变量口令统一驱动与 `FORCE ROW LEVEL SECURITY` (`#3`)**：
   - `db/init/00_roles.sh` 与参数化 `db/init/00_roles.sql` 直接从 `.env` (`IOT_MIGRATOR_DB_PASSWORD` / `IOT_INGESTOR_DB_PASSWORD` / `IOT_APP_DB_PASSWORD` / `NOCOBASE_DB_PASSWORD`) 注入角色口令，生产模式 (`APP_ENV=production`) 拒绝弱默认值；
   - `iot_migrator` (`NOSUPERUSER NOBYPASSRLS`)：拥有全部业务表、序列及受控 `SECURITY DEFINER` 桥接函数；
   - `iot_app` (`NOSUPERUSER NOBYPASSRLS`)：处理全部 HTTP/WS 请求，未显式执行事务级 `set_config('app.current_account', acct, true)` 时默认返回空串 `''`（**Deny-All 零行可见**，绝不回退为 `'admin'`）；
   - `iot_ingestor` (`NOSUPERUSER NOBYPASSRLS`)：负责后台 TCP/UDP 批量入库、WAL 幂等重放与 `LISTEN` 热通知；
   - `nocobase_user` (`NOSUPERUSER NOBYPASSRLS`)：已被显式 `REVOKE ALL` 禁止访问 `iot_users`、`iot_site_permissions`、`command_logs`、`frame_anomaly_logs`，且 `/nocobase/` 入口受 Nginx `auth_request` (`GET /api/v1/auth/verify-admin`) 保护，**在完成容器级多角色 RBAC 联调前仅限管理员访问**。
3. **存量 `v1.2 -> v2.0.1` 原位无损升级**：
   - 已有 `v1.2` PostgreSQL 数据卷可直接执行 `db/migrations/apply_upgrade.ps1`（Windows）或 `db/migrations/apply_upgrade.sh`（Linux/Docker），自动迁移 `users -> iot_users`、解除 `alarm_code NOT NULL`、补齐 `record_uid` 与 `FORCE RLS`，零数据丢失。

---

## 二、数据库初始化与完整性核验

### 1. 本地原生 PostgreSQL 16 (`127.0.0.1:15432`) 全量初始化

> 注意：Windows PowerShell 5.1 中使用 `;` 分隔命令，严禁使用 `&&`。

```powershell
$psql = "D:\Tools\pgsql16\bin\psql.exe"
& $psql -h 127.0.0.1 -p 15432 -U postgres -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS iot_platform;"
& $psql -h 127.0.0.1 -p 15432 -U postgres -v ON_ERROR_STOP=1 -c "CREATE DATABASE iot_platform ENCODING 'UTF8';"
foreach ($f in @("00_roles.sql","01_schema.sql","02_partitions.sql","03_nocode_bridge.sql","04_seed_demo.sql")) {
  & $psql -h 127.0.0.1 -p 15432 -U postgres -d iot_platform -v ON_ERROR_STOP=1 -f "d:\Project\工具\iot-platform\db\init\$f"
  if ($LASTEXITCODE -ne 0) { throw "Failed on $f" }
}
```

核验初始化完成哨兵表（`#8` 防半初始化假健康机制）：
```sql
SELECT id, schema_version, init_complete, completed_at
FROM public.iot_schema_meta
WHERE id = 1 AND init_complete = true;
```

---

## 三、短测 ①：无代码 / NocoBase 主库动态增改字段与网关实时入库零丢包验证

### 1. 测试步骤

1. **管理员真实口令登录获取服务端会话 Token**（初始账号 `admin` / `Admin@2026!`，**服务端严禁信任任何 `X-User-Account` 请求头**）：
   ```powershell
   $login = Invoke-RestMethod -Method Post `
     -Uri "http://127.0.0.1:8080/api/v1/auth/login" `
     -ContentType "application/json" `
     -Body '{"account":"admin","password":"Admin@2026!"}'
   $adminHeaders = @{ Authorization = "Bearer $($login.token)"; "Content-Type" = "application/json" }
   ```
2. **在 200 台终端持续通过 TCP/UDP `:9100` 上报报文期间，动态为 `telemetry_records` 新增 `dissolved_oxygen`（水体溶解氧，`mg/L`）**：
   - **路径 A（Web 门户无代码 API）**：
     ```powershell
     Invoke-RestMethod -Method Post `
       -Uri "http://127.0.0.1:8080/api/v1/nocode/tables/telemetry_records/columns" `
       -Headers $adminHeaders `
       -Body '{"colKey":"dissolved_oxygen","displayName":"水体溶解氧","dataType":"number","unit":"mg/L","sortOrder":90}'
     ```
   - **路径 B（PostgreSQL 受控桥接函数）**：
     ```sql
     SELECT nocode_add_or_update_column('telemetry_records', 'dissolved_oxygen', '水体溶解氧', 'number', 'mg/L', 90);
     ```
   - **路径 C（NocoBase `/nocobase/` 主数据源直接向 `nocode_columns` 新增记录或使用表配置添加字段）**。
3. **验证越权与 SQL 注入拦截**：
   - 使用一区操作员 `operator_site_a`（`can_edit_nocode = false`）调用建表/改列接口 -> 服务端与数据库双重拦截返回 `403 Forbidden` / `SQLSTATE 42501`。
   - 提交非法列名 `"bad_col; DROP TABLE terminals;--"` -> 正则白名单拦截返回 `400` / `SQLSTATE 22023`。

### 2. 短测 ① 判定标准

| 检查项 | 合格指标 |
| :--- | :--- |
| 物理列与子分区同步 | `telemetry_records` 父表及所有 UTC 月度子分区瞬时自动生成 `dissolved_oxygen (double precision)` 列 |
| 网关与面板热刷新 | `pg_notify('nocode_schema_changed', ...)` 驱动网关零重启刷新映射，前端趋势/积木指标下拉自动出现新字段 |
| 实时采集零丢包 | 增改字段期间 TCP/UDP 报文丢包数 `= 0`，WAL 无积压报错 |
| 越权与注入防护 | 非 `can_edit_nocode` 账号 100% 返回 `403`/`42501`；非法标识符 100% 返回 `400`/`22023` |

---

## 四、短测 ②：真实登录会话 + 非超管 `iot_app` 数据库 `FORCE RLS` 站点隔离验证

### 1. 预置测试基线数据（`db/init/04_seed_demo.sql`）

| 账号 / 初始密码 | 允许站点组 | 应可见项目 | 应可见站点 | 应可见终端（含无 GPS 位置未知样本） | 严禁越权可见数据 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `admin` / `Admin@2026!` | `ALL` | 2 个 | 全部 **3 个站点** | **10 台** (`0x0101`~`0x0303`，其中 `0x0203`、`0x0302` 为 `NULL` 坐标) | 无限制 |
| `operator_site_a` / `SiteA@2026!` | `SITE_GROUP_A` | 仅 1 个 (`浙北智慧水务一期`) | 仅 **2 个站点** (`SITE-ZB-A01`, `SITE-ZB-A02`) | **7 台** (`0x0101`~`0x0104`, `0x0201`~`0x0203`) | **0 条** `SITE_GROUP_B` 数据 |
| `operator_site_b` / `SiteB@2026!` | `SITE_GROUP_B` | 仅 1 个 (`皖南山区泵站群`) | 仅 **1 个站点** (`SITE-WN-B01`) | **3 台** (`0x0301`~`0x0303`) | **0 条** `SITE_GROUP_A` 数据 |

### 2. PostgreSQL 16 非超管角色 `iot_app` 引擎级 `FORCE RLS` 硬核证明

直接以应用连接池非超管账号 **`-U iot_app`** 登录 PostgreSQL 16 执行：

```sql
-- ① 未设置 app.current_account 时：Deny-All，所有作用域表必须返回 0 行！
SELECT COUNT(*) AS unscoped_sites     FROM sites;
SELECT COUNT(*) AS unscoped_terminals FROM terminals;
SELECT COUNT(*) AS unscoped_telemetry FROM telemetry_records;

-- ② 事务内切换为 operator_site_a：仅可见 SITE_GROUP_A (2 个站点, 7 台终端)，尝试改写 SITE_GROUP_B 影响 0 行
BEGIN;
SELECT app_set_current_account('operator_site_a');
SELECT site_code, site_group, COUNT(*) AS terminal_cnt FROM v_terminal_full_ledger GROUP BY site_code, site_group;
UPDATE terminals SET remark = 'cross-site-tamper' WHERE device_addr = '0x0301'; -- 必须 UPDATE 0
COMMIT;

-- ③ 事务内切换为 operator_site_b：仅可见 SITE_GROUP_B (1 个站点, 3 台终端)
BEGIN;
SELECT app_set_current_account('operator_site_b');
SELECT site_code, site_group, COUNT(*) AS terminal_cnt FROM v_terminal_full_ledger GROUP BY site_code, site_group;
COMMIT;
```

### 3. Web API、CSV 导出、WebSocket 与 NocoBase 四平面一致性核验
- **匿名未登录访问**：不带有效会话 Cookie/Bearer 请求 `/api/v1/ledgers/terminals`、`/api/v1/query/export` 或 `/ws/realtime`（即使伪造 `X-User-Account: admin` 头）-> **100% 返回 `401 Unauthorized`**。
- **`operator_site_a` 会话**：登录 `SiteA@2026!` 后查询台账、执行长区间分页查询、全量流式导出 CSV 及订阅 `/ws/realtime` -> 仅返回 `SITE_GROUP_A` 数据；向二区终端 `0x0301` 发送控制指令 -> **返回 `403 Forbidden`**。
- **`operator_site_b` 会话**：登录 `SiteB@2026!` 后仅返回 `SITE_GROUP_B` 数据；向一区终端 `0x0101` 发送控制指令 -> **返回 `403 Forbidden`**。
