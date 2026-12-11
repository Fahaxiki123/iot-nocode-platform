# 阶段一两项前置短测验证手册 (`SHORT_TEST_RUNBOOK.md`)

> **适用版本**：《分散终端远程监控与无代码配置平台 总体与分局部规划方案 V1.2》第 3 节、第 4.2 节、第 6.1 节  
> **核心目标**：在进入大规模页面搭建前，用最短路径闭环验证 **① NocoBase 社区版统一主库动态改字段与网关实时入库零丢包联动** 与 **② 双账号（`operator_site_a` / `operator_site_b`）按站点分组数据隔离**。

---

## 一、统一主库联动架构（零商业外部数据源插件）

本平台将 `postgres:16-alpine`（库名 `iot_platform`，`public` Schema）同时作为 **`nocobase-app`（固定版本 `nocobase/nocobase:1.6.15`，Apache-2.0 社区版）的主数据源（`main`）** 与 **`iot-gateway` 的业务主库**：

```mermaid
flowchart LR
    T["200台分散终端 (10+4N / 14+4N)"] -->|"TCP/UDP :9100"| GW["iot-gateway (Go 1.22)"]
    NB["nocobase-app (1.6.15 社区版 /nocobase/)"] -->|"DB_DIALECT=postgres 直连主库"| PG[("postgres-db (PG16: iot_platform)")]
    WEB["web-portal (Vue3 统一门户 /)"] -->|"/api/v1/* + X-User-Account"| GW
    GW -->|"15s定时 / 变化 / 告警批量入库"| PG
    PG -->|"pg_notify('nocode_schema_changed')"| GW
```

- **为什么不需要 NocoBase 商业版外部数据源插件？**  
  因为 `projects`、`sites`、`terminals`、`maintenance_records`、`telemetry_records`、`nocode_columns` 直接建在 NocoBase 自身连接的 `iot_platform` 主库中，社区版原生主数据源（`main`）开箱即可读写管理。
- **为什么增改字段不会导致网关丢包？**  
  `db/init/03_nocode_bridge.sql` 同时部署了三层无损桥接：
  1. 安全函数 `nocode_add_or_update_column(...)`：执行严格正则白名单（`^[a-z][a-z0-9_]{1,62}$`）校验后，在 PG16 上执行元数据级瞬时 `ALTER TABLE ... ADD COLUMN IF NOT EXISTS`（无需重写分区表，不阻塞毫秒级写入）；
  2. 元数据触发器 `trg_nocode_columns_direct_sync`：当用户在 NocoBase 界面向 `nocode_columns` 新增或修改字段时，自动补齐物理列并发送 `pg_notify('nocode_schema_changed', ...)`；
  3. 原生 DDL 事件触发器 `trg_ev_nocobase_native_alter`：当管理员在 NocoBase 数据表配置器直接点击“添加字段”执行原生 `ALTER TABLE` 时，自动反向补录 `nocode_columns` 并发送 `pg_notify('nocode_schema_changed', ...)`，驱动 `iot-gateway` 热刷新内存列缓存。

---

## 二、环境启动与元数据导入

### 方式 A：标准四容器 Docker Compose 环境（Linux 云主机 / Docker Desktop）

```powershell
cd d:\Project\工具\iot-platform; docker compose up -d
```

1. 等待 `postgres-db` 自动按序执行 `db/init/01_schema.sql` ~ `04_seed_demo.sql`。
2. 浏览器访问统一入口 `http://127.0.0.1:8080/nocobase/`，进入 **数据源管理 -> 主数据源 (Main)**，导入或核对 `nocobase/collections_bootstrap.json` 中的集合定义，并在 **用户与权限 -> 角色权限** 应用 `nocobase/rbac_site_isolation.json`。

### 方式 B：Windows 本地零 Docker 一键闭环环境（Node.js v26 原生内置双协议与模拟器）

> 注意：Windows PowerShell 5.1 中请使用 `;` 分隔命令（禁止使用 `&&`）。

```powershell
cd d:\Project\工具\iot-platform; node simulator/local_all_in_one_dev.mjs
```

---

## 三、短测 ①：NocoBase / 无代码主库动态增改字段与网关实时入库零丢包验证

### 1. 测试步骤

1. **保持 200 台终端 1 秒级实时报文持续接入**（TCP/UDP `:9100` 正在高频收发 `14+4N` 与 `10+4N` 报文）。
2. **在不停止网关、不中断终端连接的前提下，为 `telemetry_records` 动态新增扩展监测列 `dissolved_oxygen`（溶解氧，单位 `mg/L`）**：
   - **路径 1（通过 NocoBase `/nocobase/` 界面操作）**：
     打开 `无代码动态列配置桥接表 (nocode_columns)` -> 点击 **新增** -> 填入：
     - `table_name`: `telemetry_records`
     - `col_key`: `dissolved_oxygen`
     - `display_name`: `水体溶解氧`
     - `data_type`: `number`
     - `unit`: `mg/L`
     - 点击保存（或直接在 NocoBase 主数据源 `telemetry_records` 表配置中新增 `dissolved_oxygen` 浮点字段）。
   - **路径 2（通过 PostgreSQL 桥接函数直接验证）**：
     ```sql
     SELECT nocode_add_or_update_column(
         'telemetry_records',
         'dissolved_oxygen',
         '水体溶解氧',
         'number',
         'mg/L',
         90
     );
     ```
   - **路径 3（通过统一门户无代码 API 验证）**：
     ```powershell
     Invoke-RestMethod -Method Post `
       -Uri "http://127.0.0.1:8080/api/v1/nocode/tables/telemetry_records/columns" `
       -Headers @{ "X-User-Account" = "admin"; "Content-Type" = "application/json" } `
       -Body '{"colKey":"dissolved_oxygen","displayName":"水体溶解氧","dataType":"number","unit":"mg/L","sortOrder":90}'
     ```
3. **补充字段映射并观察新报文入库**：
   将协议字段（或扩展槽位）映射到 `telemetry_records.dissolved_oxygen`，随后修改该列显示名为 `出厂水溶解氧浓度`，观察查询列表与导出 CSV 表头是否即时同步更新。
4. **恶意标识符注入拦截反测**：
   尝试提交非法字段名 `"bad_col; DROP TABLE terminals;--"`，验证正则白名单立即返回 `SQLSTATE 22023` / HTTP `400` 拒绝执行。

### 2. 数据库核验 SQL

```sql
-- 1) 核验父分区表及所有月度子分区是否已自动拥有物理列 dissolved_oxygen
SELECT table_name, column_name, data_type
FROM information_schema.columns
WHERE table_schema = 'public'
  AND table_name LIKE 'telemetry_records%'
  AND column_name = 'dissolved_oxygen'
ORDER BY table_name;

-- 2) 核验无代码列元数据注册与单位同步
SELECT table_name, col_key, display_name, data_type, unit, updated_at
FROM nocode_columns
WHERE table_name = 'telemetry_records' AND col_key = 'dissolved_oxygen';
```

### 3. 短测 ① 判定标准（Pass Criteria）

| 检查项 | 合格指标 |
| :--- | :--- |
| 物理列同步 | `telemetry_records` 父表及各月度子分区全部自动生成 `dissolved_oxygen (double precision)` 列 |
| 网关热重载 | `pg_notify('nocode_schema_changed', ...)` 触发后网关自动刷新映射，**无需重启任何容器** |
| 实时采集零丢包 | 增改字段全过程中 TCP/UDP 实时解析帧丢包数 `= 0`，1s WebSocket 快照连续无断流 |
| SQL 注入防护 | 含空格、分号、大写、SQL 保留字或系统表名的标识符 100% 被拦截拒绝 |

---

## 四、短测 ②：双账号（`operator_site_a` vs `operator_site_b`）站点数据隔离验证

### 1. 预置测试基线数据（来自 `db/init/04_seed_demo.sql`）

| 账号 | 角色 | 允许站点组 (`allowed_site_group`) | 应可见站点 | 应可见预置终端数 | 严禁越权可见数据 |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `admin` | `global_admin` | `ALL` | 全部 3 个站点（太湖南岸、杭嘉湖平原、皖南青弋江） | **10 台** (`0101`~`0104`, `0201`~`0203`, `0301`~`0303`) | 无限制 |
| `operator_site_a` | `site_a_operator` | `SITE_GROUP_A` | 仅 **2 个站点**（`SITE-ZB-A01`、`SITE-ZB-A02`） | **7 台** (`0101`~`0104`, `0201`~`0203`) | **0 条** `SITE_GROUP_B`（皖南 `0301`~`0303`）数据 |
| `operator_site_b` | `site_b_operator` | `SITE_GROUP_B` | 仅 **1 个站点**（`SITE-WN-B01`） | **3 台** (`0301`~`0303`) | **0 条** `SITE_GROUP_A`（浙北 `0101`~`0203`）数据 |

### 2. 四层同口径隔离逐项验证命令

#### (1) PostgreSQL 数据库层（会话级视图与 RLS 隔离验证）

```sql
-- 切换为一区专员 operator_site_a：仅返回 SITE_GROUP_A 的 7 台终端与 2 个站点 KPI
BEGIN;
SELECT app_set_current_account('operator_site_a');
SELECT site_code, site_group, COUNT(*) AS terminal_cnt
FROM v_terminal_full_ledger
GROUP BY site_code, site_group;
SELECT site_code, site_group, total_terminals, online_rate_pct FROM v_site_kpi_summary;
COMMIT;

-- 切换为二区专员 operator_site_b：仅返回 SITE_GROUP_B 的 3 台终端与 1 个站点 KPI
BEGIN;
SELECT app_set_current_account('operator_site_b');
SELECT site_code, site_group, COUNT(*) AS terminal_cnt
FROM v_terminal_full_ledger
GROUP BY site_code, site_group;
SELECT site_code, site_group, total_terminals, online_rate_pct FROM v_site_kpi_summary;
COMMIT;
```

#### (2) 统一 Web 门户 REST API 与同口径 CSV 导出隔离验证

```powershell
# 一区账号查询终端台账（预期仅返回 SITE_GROUP_A 终端，绝不含 0301/0302/0303）
Invoke-RestMethod -Uri "http://127.0.0.1:8080/api/v1/ledgers/terminals" `
  -Headers @{ "X-User-Account" = "operator_site_a" }

# 二区账号查询终端台账（预期仅返回 SITE_GROUP_B 终端 0301/0302/0303）
Invoke-RestMethod -Uri "http://127.0.0.1:8080/api/v1/ledgers/terminals" `
  -Headers @{ "X-User-Account" = "operator_site_b" }
```

#### (3) 1 秒级 WebSocket 实时快照流隔离验证
- 在门户顶部账号切换器从 `admin` 切至 `operator_site_a`，前端自动重连 `ws://127.0.0.1:8080/ws/realtime?account=operator_site_a`：离线 GIS 地图大屏、网格积木与组态画布仅推送 `SITE_GROUP_A` 终端快照。
- 切至 `operator_site_b`（`?account=operator_site_b`）：仅推送皖南山区 `SITE_GROUP_B` 终端快照。

#### (4) NocoBase 底座管理界面 (`/nocobase/`) ACL 隔离验证
- 使用 `operator_site_a` 登录 `/nocobase/`：
  - 查看 `sites`、`terminals`、`maintenance_records`、`telemetry_records`，由于 `rbac_site_isolation.json` 中绑定了 `{"site.site_group": {"$eq": "SITE_GROUP_A"}}` 数据范围，界面列表与导出 Excel 均仅出现一区数据，且右上角无 UI 配置器按钮（`!ui.*`）。
- 使用 `operator_site_b` 登录 `/nocobase/`：
  - 仅出现二区皖南青弋江泵站数据，尝试通过 URL 参数拼接一区终端 `id=1` 访问详情接口返回空结果或 `403 Forbidden`。

#### (5) 一键自动化回归验证脚本

```powershell
cd d:\Project\工具\iot-platform; node simulator/test_4_scenarios.mjs
```

### 3. 短测 ② 判定标准（Pass Criteria）

| 检查平面 | `operator_site_a` 结果 | `operator_site_b` 结果 | 跨区泄漏容忍度 |
| :--- | :--- | :--- | :--- |
| PostgreSQL `v_terminal_full_ledger` / `RLS` | 仅 `SITE_GROUP_A` | 仅 `SITE_GROUP_B` | **0 条泄漏** |
| `/api/v1/ledgers/*` & `/api/v1/query/export` | 仅 `SITE_GROUP_A` | 仅 `SITE_GROUP_B` | **0 条泄漏** |
| `/ws/realtime?account=...` 秒级推送 | 仅 `SITE_GROUP_A` | 仅 `SITE_GROUP_B` | **0 条泄漏** |
| NocoBase `/nocobase/` 列表、详情与导出 | 仅 `SITE_GROUP_A`（且禁改表结构） | 仅 `SITE_GROUP_B`（且禁改表结构） | **0 条泄漏** |
