# 分散终端远程监控与无代码配置平台（V2.0.1 生产加固版）

面向分散现场终端（4G 通讯模块 + LAN 口）的远程数据集中存取、无代码数据库、100% 模板驱动动态控制、浅色企业级双模式工作台与离线 GIS 地图监控平台。

---

## 一、核心架构与四容器职责分工

| 模块 / 容器 | 技术组件与开源协议 | 默认监听（默认仅绑定 `127.0.0.1`） | 核心职责与 V2.0.1 安全边界 |
| :--- | :--- | :--- | :--- |
| **协议网关服务** (`iot-gateway`) | Go 1.23 标准库单服务 | TCP & UDP `127.0.0.1:9100` / HTTP `127.0.0.1:8090` | 双协议多候选解析（`14+4N` 与 `10+4N`，完整解决 `0x002E=46B` 地址/帧长碰撞）、500ms 半帧超时滑动恢复、**100% 模板驱动动态控制校验（零隐式槽位补全）**、单调终态回执锁与容差核对、Cookie/Bearer-Only WebSocket（禁用 `?token=` 并支持登出/停用即时踢线）、`/api/v1/auth/verify-admin` 管理员门禁、逐帧精确入库记账 (`ingestStats`) 与 `record_uid` 幂等 WAL |
| **统一关系与时序主库** (`postgres-db`) | PostgreSQL 16 (`postgres:16-alpine`) | `127.0.0.1:5432`（本地原生开发默认 `:15432`） | `.env` 环境变量统一注入最小权限角色口令（生产模式禁止弱口令）：`iot_migrator`（表所有者/受控无代码 DDL）、`iot_ingestor`（遥测入库）、`iot_app`（严格 `FORCE ROW LEVEL SECURITY` 行级站点隔离）、`nocobase_user`（已显式收回 `iot_users` / `iot_site_permissions` / `command_logs` / `frame_anomaly_logs` 权限）；原生按月分区 + `v1.2 → v2.0.1` 幂等原地升级迁移脚本 |
| **无代码数据底座** (`nocobase-app`) | NocoBase `1.6.15` 社区版 (**AGPL-3.0**) | 容器内 `:80`（经 `/nocobase/` 管理员门禁代理） | 直连同一 PostgreSQL 16 主库（无需外部数据源商业插件），仅允许已认证的 `global_admin` 通过反向代理访问 |
| **统一企业工作台** (`web-portal` + `web-proxy`) | Vue 3 浅色企业工作台 + Nginx `1.27` / Caddy | `http://127.0.0.1:8080` + **`https://127.0.0.1:8443`** | 统一单入口分发 `/`（零硬编码按钮的动态模板控制工作台）、`/api/v1/`（剥离 `X-User-Account`）、`/ws/realtime`（不记录 URL 查询参数防日志泄密）、`/nocobase/`（`auth_request /api/v1/auth/verify-admin` 强制管理员鉴权）及 `/tiles/` 离线地图瓦片 |

---

## 二、预置登录账号（PBKDF2-SHA256 服务端会话与 WS 即时吊销）

平台启用真实服务端密码登录（`POST /api/v1/auth/login`，签发 `HttpOnly; SameSite=Lax` 会话 Cookie `iot_session` 与 Bearer Token），**完全不信任任何客户端伪造的 `X-User-Account` 或 URL 账号参数**；WebSocket `/ws/realtime` **禁用 `?token=` URL 传参**（仅认 Cookie / Bearer），并在用户登出、停用或变更权限后即时主动踢线。生产模式（`APP_ENV=production`）下若未将 `ALLOW_DEMO_CREDENTIALS=false` 或未替换初始角色口令，启动将强制 fail-fast 报错。

| 账号 (`account`) | 初始密码（上线前请修改） | 站点数据权限范围 | 远程控制权限 | 无代码改表/改协议权限 |
| :--- | :--- | :--- | :--- | :--- |
| `admin` | `Admin@2026!` | 全部站点 (`SITE_GROUP_A` + `SITE_GROUP_B`) | 允许 | 允许（含账号权限管理） |
| `operator_site_a` | `SiteA@2026!` | 仅一区站点 (`SITE_GROUP_A`) | 允许（仅一区） | 只读（写操作返回 `403`） |
| `operator_site_b` | `SiteB@2026!` | 仅二区站点 (`SITE_GROUP_B`) | 允许（仅二区） | 只读（写操作返回 `403`） |

---

## 三、快速启动指南

### 方式 A：原生 Go 1.23 网关 + PostgreSQL 16 生产级本地运行

```powershell
git clone https://github.com/Fahaxiki123/iot-nocode-platform.git
cd iot-nocode-platform

# 1. 初始化 PostgreSQL 16 主库（按序执行角色分离、表结构、按月分区、无代码桥接与种子数据）
psql -h 127.0.0.1 -p 15432 -U postgres -d iot_platform -v ON_ERROR_STOP=1 -f db/init/00_roles.sql
psql -h 127.0.0.1 -p 15432 -U postgres -d iot_platform -v ON_ERROR_STOP=1 -f db/init/01_schema.sql
psql -h 127.0.0.1 -p 15432 -U postgres -d iot_platform -v ON_ERROR_STOP=1 -f db/init/02_partitions.sql
psql -h 127.0.0.1 -p 15432 -U postgres -d iot_platform -v ON_ERROR_STOP=1 -f db/init/03_nocode_bridge.sql
psql -h 127.0.0.1 -p 15432 -U postgres -d iot_platform -v ON_ERROR_STOP=1 -f db/init/04_seed_demo.sql

# 2. 编译并运行 Go 协议网关（同时托管 web-portal/dist 与离线瓦片）
cd iot-gateway
go test -race ./...
go build -o iot-gateway.exe ./cmd/gateway
$env:HTTP_ADDR = ":8080"
$env:INGRESS_ADDR = "127.0.0.1:9100"
$env:PUBLIC_DIR = "../web-portal/dist"
$env:TILES_DIR = "../deploy/tiles"
$env:DATABASE_URL = "postgres://iot_app:iot_app_2026@127.0.0.1:15432/iot_platform?sslmode=disable"
$env:INGEST_DATABASE_URL = "postgres://iot_ingestor:iot_ingestor_2026@127.0.0.1:15432/iot_platform?sslmode=disable"
$env:DDL_DATABASE_URL = "postgres://iot_migrator:iot_migrator_2026@127.0.0.1:15432/iot_platform?sslmode=disable"
.\iot-gateway.exe
```

### 方式 B：零依赖 Node.js 一体化沙箱启动与自动化闭环回归测试

仓库已预置构建好的 `web-portal/dist/` 与 `deploy/tiles/` 离线示意网格瓦片，无需安装 Docker 即可一键回归验证：

```bash
git clone https://github.com/Fahaxiki123/iot-nocode-platform.git
cd iot-nocode-platform

# 启动零依赖一体化网关与 200 台终端模拟器（访问 http://127.0.0.1:8080）
node simulator/local_all_in_one_dev.mjs

# 运行 V2.0 全套协议四场景 + 502B残帧超时 + 0.48/0.15容差拦截 + 会话隔离 + 分页全量导出 E2E 验收
node simulator/test_4_scenarios.mjs

# 运行 V2.0.1 三类设备模板驱动控制 + 0x002E共存 + WS即时吊销 + 映射别名实时投影 + 改列类型拦截验收
node simulator/test_v201_acceptance.mjs

# 运行 200 条真实独立 TCP 长连接 + >=200 终端 WS 快照 + 880 帧逐帧会计对账压测
node simulator/bench_200_terminals.mjs
```

### 方式 C：统一四容器 Docker Compose 部署（本地 Docker Desktop / 阿里云 / 腾讯云 Linux）

```bash
cp .env.example .env
# 上云前务必修改 .env 中的单源数据库角色强口令 (IOT_*_DB_PASSWORD)、SESSION_SECRET、NOCOBASE_APP_KEY 与 ALLOWED_CIDRS 专网白名单
# 可将正式证书挂载至 deploy/nginx/certs/{fullchain,privkey}.pem；未挂载时 web-proxy 自动生成自签回退证书启用 :8443 HTTPS
docker compose up -d --build
docker compose ps
```

### 方式 D：存量 `v1.2 → v2.0.1` 幂等原地升级（保留全部历史数据、自定义表与模板）

```powershell
# Windows 原生 PG16（可重复执行，完全幂等，自动归档旧 public.users 至 legacy_v1_2_users_backup）
powershell -ExecutionPolicy Bypass -File db\migrations\apply_upgrade.ps1 -PgHost 127.0.0.1 -PgPort 15432 -DbName iot_platform
```

```bash
# Linux / Docker Compose
bash db/migrations/apply_upgrade.sh
```

---

## 四、V2.0 黄金双协议字节规范与标准十六进制样例

> **协议锁定状态**：`specStatus: "pending_board_lock"`（**待与真机板端最终锁定**）。当前 Go 网关、PostgreSQL 种子、Node 模拟器、前端联调台与本文档已 100% 统一为以下字节布局；可通过 `node simulator/protocol_codec.mjs` 自检打印。

### 1. 基础成帧、校验与安全恢复规则
- **帧头 / 帧尾 / 字节序**：固定帧头 `AA 55`（2B），固定帧尾 `55 AA`（2B），默认全字段小端序（`uint16_le` / `uint32_le` / `float32_le`）。
- **CRC16-MODBUS**：多项式 `0xA001`、初值 `0xFFFF`，覆盖 `Header` 至 `Data` 末尾（`frame[0 .. FrameLen-5]`），小端 2 字节存放。
- **100% 模板驱动控制与零隐式补全（`V2.0.1`）**：
  - **纯监测只读传感器**（模板未声明任何 `downlink` 命令）：前端零控制按钮、显示只读提示；API 强发返回 `HTTP 400` 且 **0 字节**触网。
  - **单槽独立设定/开关设备**（如 1 槽温度设定 `0x0103` `[-40..80°C]` 或 1 槽开关 `0x0102`）：严格校验数据类型、`[min, max]` 与 `enumLabels`，仅编码并发送该 1 个槽位（`14+4×1=18B` 或 `10+4×1=14B`），越界返回 `HTTP 400` 且 0 字节触网。
  - **多槽组合控制板**（如 `0x0101` `[pump_switch, target_pressure]`）：前端组合表单强制明确选择开关状态与填写全部数值，网关拒绝任何缺失槽位的请求（`HTTP 400` + 0 字节），绝不隐式默认填 `pump_switch=1` 误启停机设备。
- **严谨回执核对与单调终态锁（`#4, #5, #7`）**：
  - 新版 `14+4N`（下发 → 配对回执，如 `0x0101 → 0x8101` / `0x0103 → 0x8103`）：**仅当同一连接会话 `sessionID` + 相同 `SeqID` + 配对回执命令 + `exec_code == 1` + 设定值容差全部满足时**，才标定为 **`已生效` (`applied_confirmed`)**；已进入终态的指令受单调锁保护，永不因并发回调或日志同步回退为 `pending`；断线重连后立即中止旧会话重试（`session_disconnected`）。
  - 旧版 `10+4N`（`0x0102` 下发）：**仅支持开关启停 (`pump_switch`)，不支持远程设压**（请求设压返回 HTTP `400 CAPABILITY_UNSUPPORTED`）；仅在下发时刻之后收到匹配开关状态的新上报帧时标 **`当前值已核对` (`verified_readback`)**。
- **多候选拆帧、1 字节滑动与 500ms 半帧超时解锁（`#10` + `0x002E` 共存）**：当存量 `10+4N` 设备地址恰好等于 `14+4N` 合法帧长（如 `0x002E == 46B`）时，TCP/UDP 双候选评估引擎同时校验两条路径，确保两者共存零误切；非法帧长、帧尾失配、CRC 失败、`NaN/±Inf` 畸形浮点或超过 `500ms` 的残帧（`incomplete_frame_timeout`），均立即记录 `/api/v1/anomalies` 并向右滑动 1 字节重同步。

### 2. 标准十六进制联调样例

#### ① 新版 `14+4N` 综合遥测含经纬度上报（`Cmd=0x0001`，**8 槽位 = 32B 数据，总长 `46` 字节**）
- **槽位定义**：`[0]` 温度 `24.6°C`、`[1]` 压力 `0.42 MPa`、`[2]` 流量 `128.5 m³/h`、`[3]` 电压 `380.2 V`、`[4]` 主泵运行 `1` (`uint32`)、`[5]` 告警码 `0` (`uint32`)、`[6]` 经度 `120.1551°E` (WGS-84)、`[7]` 纬度 `30.2741°N` (WGS-84)，`SeqID=0x0000`，`CRC16-MODBUS=0x5D07`（小端 `07 5D`）。
```text
AA 55 2E 00 01 01 01 00 00 00 CD CC C4 41 3D 0A D7 3E 00 80 00 43 9A 19 BE 43 01 00 00 00 00 00 00 00 69 4F F0 42 5B 31 F2 41 07 5D 55 AA
```

#### ② 新版 `14+4N` 远程控制下发（`Cmd=0x0101`，**2 槽位 = 8B 数据，总长 `22` 字节**，`SeqID=42 / 0x002A`）
- **槽位定义**：`[0]` 主泵启停 `1` (`uint32`)、`[1]` 目标稳压 `0.48 MPa` (`float32`, 容差 `±0.02`)，`CRC16-MODBUS=0x6387`（小端 `87 63`）。
```text
AA 55 16 00 01 01 01 01 2A 00 01 00 00 00 8F C2 F5 3E 87 63 55 AA
```

#### ③ 新版 `14+4N` 配对同号执行回执（`Cmd=0x8101`，**2 槽位 = 8B 数据，总长 `22` 字节**，`SeqID=42 / 0x002A`）
- **槽位定义**：`[0]` `exec_code = 1`（`1=成功`, `0=拒绝`, `>=2=硬件错误`）、`[1]` `applied_pressure = 0.48 MPa`（满足 `|0.48 - 0.48| <= 0.02` → 判定「已生效」），`CRC16-MODBUS=0xA12E`（小端 `2E A1`）。
```text
AA 55 16 00 01 01 01 81 2A 00 01 00 00 00 8F C2 F5 3E 2E A1 55 AA
```

#### ④ 旧版 `10+4N` 存量设备四遥上报（`Addr=0x0203`，`Cmd=0x0002`，**4 槽位 = 16B 数据，总长 `26` 字节**，无告警码 / 无 GPS）
- **槽位定义**：`[0]` 温度 `27.8°C`、`[1]` 压力 `0.36 MPa`、`[2]` 电压 `24.2 V`、`[3]` 水泵状态 `1` (`uint32`)，`CRC16-MODBUS=0xBD85`（小端 `85 BD`）。未携带列在历史表中严格存为 SQL `NULL`，无 GPS 终端在地图页归入「位置未知」列表，绝不伪造默认坐标。（另内置 `0x0003` 单状态上报 14B 与 `0x0102` 开关控制 14B）。
```text
AA 55 03 02 02 00 66 66 DE 41 EC 51 B8 3E 9A 99 C1 41 01 00 00 00 85 BD 55 AA
```

---

## 五、离线底图、受控网络防火墙与备份恢复演练

- **离线地图瓦片说明**：`deploy/tiles/` 随库附带由 `generate_offline_tiles.mjs` 生成的**离线示意网格底图**（供内网断网验证缩放与打点闭环）；三期正式投产前按目标区域替换为合规授权离线瓦片包即可。
- **云端 `DOCKER-USER` 双栈防火墙加固**（插入在默认 `RETURN` 之前，同时防护 DNAT 端口与 IPv6）：
  ```bash
  sudo ALLOWED_CIDRS="10.64.0.0/16,127.0.0.0/8" bash deploy/security/cloud_firewall_allowlist.sh
  ```
- **零明文备份与隔离预演库原子恢复（`V2.0.1`）**：
  - 备份快照在独立子目录 `backup_<timestamp>_<rand>` 生成（失败仅清理本次新建子目录，绝不误删父目录）；**严禁打包明文 `.env`**，默认输出脱敏 `.env.redacted`，设置 `BACKUP_PASSPHRASE` 时额外生成 OpenSSL AES-256-CBC PBKDF2 加密 `.env.enc`；支持 `-Compress` 生成 `.sql.gz` 并统一写入无 BOM `MANIFEST_SHA256.txt`。
  - 恢复脚本支持目录 / `.tar` / `.tar.gz` 与 `.sql` / `.sql.gz`，先校验 `MANIFEST_SHA256.txt`，再于**隔离临时库 `<DbName>_restore_staging`** 内完整恢复并校验 `iot_schema_meta.init_complete = true` 与表数量；**若预演失败则自动回滚临时库，原主库与 WAL 零损伤**；仅预演 100% 通过后才停网关执行原子 `ALTER DATABASE RENAME` 切换并替换 WAL 与存储卷：
  ```powershell
  powershell -ExecutionPolicy Bypass -File deploy\ops\backup.ps1 -Compress
  powershell -ExecutionPolicy Bypass -File deploy\ops\restore.ps1 -SnapshotDir <snapshot_path>
  ```
