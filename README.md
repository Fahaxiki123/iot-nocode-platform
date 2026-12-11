# 分散终端远程监控与无代码配置平台（V1.2）

遵循 V1.2「先整体、再分五个局部、分三阶段稳步填实」架构方案构建的分散终端（4G 模块 + LAN 口）远程数据集中存取、无代码数据库、双模式无代码 UI 与离线 GIS 大屏一体化平台。

---

## 一、五个局部与统一四容器架构（V1.2 Section 1 & 6.1）

| 局部 / 容器 | 核心组件 | 端口 / 统一路径 | 职责边界 |
| :--- | :--- | :--- | :--- |
| **局部 1 · 通讯与协议接入** (`iot-gateway`) | Go 1.22 轻量双协议网关 | TCP & UDP `:9100` / 内部 `:8090` | 并列兼容旧版 `10+4N` 与新版 `14+4N`、可视化模板与 Hex 预览、1 字节滑动坏帧恢复、请求号 `SeqID` 幂等回执、1 秒内存快照 WebSocket、HTTP `409` 离线防盲控、本地 WAL 断库缓冲补写 |
| **局部 2 · 无代码数据库与台账** (`postgres-db` + `nocobase-app`) | PostgreSQL 16 + NocoBase `1.6.15` (Apache-2.0) | 内部 `:5432` / 统一入口 `/nocobase/` | **共用同一 PostgreSQL 16 主库**（零外部数据源商业插件费）；原生按月时间分区承载高频运行表，无代码建表/改列零丢包联动、15s 定时+变化+告警落库策略、四级关联台账、多账号站点隔离、同口径导出 Excel CSV |
| **局部 3 · 双模式无代码 UI** (`web-portal`) | Vue 3 响应式统一门户 (PC / 手机共用) | 统一入口 `/` | **模式 A 网格积木拼装**（PC 多列拖拽、手机单列自动重排）+ **模式 B 工业组态自由画布**（上传工艺底图任意坐标摆控件、1 秒刷新、严谨回执角标） |
| **局部 4 · 离线 GIS 地图大屏** (`web-portal` + `deploy/tiles`) | 本地 XYZ 离线瓦片 + 矢量兜底图层 | 统一入口 `/` & `/tiles/{z}/{x}/{y}.png` | 零第三方外网地图依赖，读取终端自动上报 WGS-84 经纬度实时打点（在线/离线/告警着色），点击弹窗标注真实最后采集时刻、离线自动置灰禁控、一键下钻曲线/画布/台账 |
| **局部 5 · 容器编排与安全上云** (`web-proxy` + `deploy/` + `simulator/`) | Nginx 1.27 / Caddy + 运维安全脚本 + 200 台模拟器 | 统一入口 `:8080` (`:8443` HTTPS) | 本地 Windows Docker Desktop 与阿里云/腾讯云 Linux 一套配置通用；受控网络 `ALLOWED_CIDRS` 防火墙白名单、异机备份恢复脚本、容量实算器及零依赖 Node.js 全闭环测试套件 |

---

## 二、快速启动指南

### 方式 A：零 Docker 原生本地一键启动与全闭环验证（Windows / Linux / macOS 即开即用）

无需安装 Docker 或 Go，仅需 Node.js（v20+ / v26+，完全零外部依赖）即可拉起包含 **200 台实时分散终端模拟、真实 TCP/UDP `:9100` 双协议监听、1 秒 WebSocket 快照、离线地图瓦片与完整 `/api/v1/*` 接口**的一体化验证环境（仓库已预置构建好的 `web-portal/dist/` 与 354 张 `deploy/tiles/` 离线 PNG 瓦片，克隆即跑）：

```bash
# 1. 克隆仓库并进入项目根目录
git clone https://github.com/Fahaxiki123/iot-nocode-platform.git
cd iot-nocode-platform

# 2. 直接启动零 Docker 一体化全栈网关与 200 台实时终端模拟器（开箱即用）
node simulator/local_all_in_one_dev.mjs
```

> **可选重构建说明**：若修改了前端源码或离线底图范围，可执行以下命令重新构建：
> ```bash
> # 重新生成本地离线 PNG 地图瓦片 (Zoom 0..10 + fallback.png)
> node deploy/tiles/generate_offline_tiles.mjs
>
> # 重新构建 Vue 3 前端生产门户 (Windows PowerShell 请使用 npm.cmd)
> cd web-portal
> npm install
> npm run build
> cd ..
> ```

启动后浏览器直接访问统一入口：**`http://127.0.0.1:8080`**
- 顶部账号切换器可一键切换 `admin`（全部站点）、`operator_site_a`（仅一区 `SITE_GROUP_A`）、`operator_site_b`（仅二区 `SITE_GROUP_B`），直观验证站点数据与控制隔离。
- 真实终端或调试助手可直接向本机 `127.0.0.1:9100`（TCP 或 UDP）发送 `10+4N` / `14+4N` 十六进制报文。

#### 运行 V1.2 附页必测四场景 + 无代码闭环 E2E 测试与 200 台并发压测

```powershell
# 自动执行：1.半帧分片 / 2.粘包与载荷撞帧尾(0x55 0xAA) / 3.坏长度(10/900)与错CRC的1字节滑动恢复 /
#          4.旧请求号迟到丢弃与同号重试幂等 / 5.在线改字段0丢包 + 站点隔离 + 同口径UTF-8 BOM CSV导出 + 409防盲控 + WAL断库补写
node simulator/test_4_scenarios.mjs

# 执行 200 台终端 × 1 秒并发接入、1s WebSocket 快照延迟与 15s 降频落库磁盘容量核算压测
node simulator/bench_200_terminals.mjs
```

---

### 方式 B：标准四容器 Docker Compose 一键编排（本地调试与阿里云 / 腾讯云同构部署）

```bash
git clone https://github.com/Fahaxiki123/iot-nocode-platform.git
cd iot-nocode-platform

# 1. 复制环境变量配置（上云前请修改 POSTGRES_PASSWORD、NOCOBASE_APP_KEY 与 ALLOWED_CIDRS 物联网卡专网白名单）
#    Linux / macOS: cp .env.example .env
#    Windows PowerShell: Copy-Item .env.example .env
cp .env.example .env

# 2. 一键构建并拉起 4 个容器 (postgres-db, nocobase-app, iot-gateway, web-proxy)
docker compose up -d --build

# 3. 查看四容器健康状态
docker compose ps
```

统一单入口访问路径（由 `web-proxy` Nginx `:8080` 合并分发）：
- `http://127.0.0.1:8080/` — 统一监控门户（协议配置台 / 无代码库表 / 模式A网格 / 模式B自由画布 / 离线GIS大屏）
- `http://127.0.0.1:8080/api/v1/health` — Go 协议网关 REST API
- `ws://127.0.0.1:8080/ws/realtime?account=admin` — 1 秒内存快照实时推送通道
- `http://127.0.0.1:8080/nocobase/` — NocoBase `1.6.15` 社区版无代码管理后台（直连同一 PostgreSQL 16 主库）
- `http://127.0.0.1:8080/tiles/{z}/{x}/{y}.png` — 本地磁盘静态离线地图瓦片（越界自动回退 `fallback.png`）

---

## 三、双协议字节级规范与 V1.2 标准 `14+4N` 十六进制联调样例

可直接运行 `node simulator/protocol_codec.mjs` 重新打印并自检以下全部字节级样例。

### 1. CRC16 与字节序锁定规范（附页对准参数）
- **帧头 / 帧尾**：固定帧头 `AA 55`（2B），固定帧尾 `55 AA`（2B）。
- **字节序**：默认统一采用 **小端序 (`little-endian`)** — `FrameLen` (`uint16_le`)、`DeviceAddr` (`uint16_le`)、`Cmd` (`uint16_le`)、`SeqID` (`uint16_le`)、数据槽位 `N×4B` (`float32_le` / `uint32_le` / `int32_le`) 及 `CRC16` (`uint16_le`)；网页协议模板亦支持切换 `big-endian`。
- **整帧长度合法性（新版 `14+4N`）**：`FrameLen` 为包含帧头至帧尾的整帧总字节数，必须满足 `14 <= FrameLen <= 512` 且 `(FrameLen - 14) % 4 == 0`（即 `0 <= N <= 124`）。不满足或帧尾/CRC 失败时，网关记录 `/api/v1/anomalies` 并**向右滑动 1 字节重同步**，绝不阻塞后续正常帧。
- **CRC16-MODBUS 算法参数**：多项式 `0xA001`（正向 `0x8005` 反射）、初值 `0xFFFF`、输入输出反转、异或输出 `0x0000`；**校验覆盖范围**为 `帧头第 0 字节` 至 `数据区最后 1 字节`（即 ` frame[0 .. FrameLen-5]`），计算结果按 2 字节小端存放于帧尾前（`frame[FrameLen-4 .. FrameLen-3]`）。

### 2. 三条标准新版 `14+4N` 十六进制样例（+ 旧版 `10+4N` 对照样例）

#### ① 新版 `14+4N` 定时上报样例（含 WGS-84 经纬度，总长 `38` 字节 = `14 + 4×6`）
- **字段含义**：`Addr=0x0101`，`Cmd=0x0001`，主动上报 `SeqID=0x0000`，6 个 4B 槽位依次为：温度 `24.6℃` (`float32_le`)、压力 `0.42 MPa` (`float32_le`)、流量 `128.5 m³/h` (`float32_le`)、主泵运行 `1` (`uint32_le`)、经度 `120.1551°E` (`float32_le`)、纬度 `30.2741°N` (`float32_le`)，`CRC16-MODBUS=0x52EB`（小端 `EB 52`）。
```text
AA 55 26 00 01 01 01 00 00 00 CD CC C4 41 3D 0A D7 3E 00 80 00 43 01 00 00 00 69 4F F0 42 5B 31 F2 41 EB 52 55 AA
```

#### ② 新版 `14+4N` 远程控制下发样例（带非零递增请求号 `SeqID=42 / 0x002A`，总长 `22` 字节 = `14 + 4×2`）
- **字段含义**：`Addr=0x0101`，`Cmd=0x0101`，请求号 `SeqID=0x002A (42)`，槽位 0 启泵开关 `1` (`uint32_le`)，槽位 1 目标稳压设定 `0.48 MPa` (`float32_le`)，`CRC16-MODBUS=0x6387`（小端 `87 63`）。
```text
AA 55 16 00 01 01 01 01 2A 00 01 00 00 00 8F C2 F5 3E 87 63 55 AA
```

#### ③ 新版 `14+4N` 同号执行回执样例（原样回显 `SeqID=42 / 0x002A` → 严格标定「已生效」，总长 `22` 字节）
- **字段含义**：`Addr=0x0101`，回执命令 `Cmd=0x8101`，原样带回 `SeqID=0x002A (42)`，槽位 0 执行结果码 `1` (`uint32_le`)，槽位 1 实际生效稳压值 `0.48 MPa` (`float32_le`)，`CRC16-MODBUS=0xA12E`（小端 `2E A1`）。板端收到同号重发时直接返回该缓存回执、不重复执行物理动作。
```text
AA 55 16 00 01 01 01 81 2A 00 01 00 00 00 8F C2 F5 3E 2E A1 55 AA
```

#### ④ 对照：旧版 `10+4N` 存量终端四遥上报样例（无帧长 / 无请求号，总长 `26` 字节 = `10 + 4×4`）
- **字段含义**：`Addr=0x0201`，`Cmd=0x0002`，温度 `27.8℃`、压力 `0.36 MPa`、电压 `24.2 V`、主泵状态 `1`，`CRC16-MODBUS=0x5FFC`（小端 `FC 5F`）。控制仅按回读一致标「当前值已核对」，超时或不一致标「本次执行未知 / 超时」。
```text
AA 55 01 02 02 00 66 66 DE 41 EC 51 B8 3E 9A 99 C1 41 01 00 00 00 FC 5F 55 AA
```

---

## 四、云端安全策略、容量实算与异机备份恢复工具集

1. **受控网络安全加固（严禁公网裸露无鉴权明文控制端口 `9100`）**：
   - 上线核查清单：`deploy/security/SECURITY_CHECKLIST.md`
   - Linux 云主机 `DOCKER-USER` 白名单防火墙脚本：`sudo ALLOWED_CIDRS="10.64.0.0/16,127.0.0.0/8" bash deploy/security/cloud_firewall_allowlist.sh`
   - 自动 HTTPS 反向代理：配置 `.env` 中 `CLOUD_DOMAIN` 后可使用 `deploy/caddy/Caddyfile` 自动签发 TLS 证书，或在 `deploy/nginx/nginx.conf` 中启用 `:8443` TLS 模板。
2. **云服务器磁盘与带宽容量实算器（V1.2 Section 6.3）**：
   ```powershell
   node deploy/ops/capacity_calculator.mjs --terminals=200 --interval=15 --days=180 --tiles-mb=500
   ```
3. **跨机迁移与灾备恢复演练（PostgreSQL 16 + NocoBase 配置 + 网关 WAL 缓冲 + SHA-256 校验）**：
   - Windows PowerShell：`powershell -ExecutionPolicy Bypass -File deploy\ops\backup.ps1` / `restore.ps1 -SnapshotDir <path>`
   - Linux Bash：`bash deploy/ops/backup.sh` / `bash deploy/ops/restore.sh <snapshot.tar.gz>`
