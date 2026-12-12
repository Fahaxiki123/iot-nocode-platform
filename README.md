# 分散终端远程监控与无代码配置平台 · v2.0.2 试用候选版

用浏览器为分散在不同站点的终端定义报文、绑定测点、配置页面，并按站点组查看历史数据和导出 CSV。网关支持现有的 `10+4N` 和 `14+4N` 二进制协议。

**v2.0.2 适用于本机体验和隔离环境联调。** 现场控制、设备端认证和真实 SIM 计费尚未验收。

[版本变化与升级注意事项](CHANGELOG.md) · [部署和恢复](deploy/ops/README.md) · [旧门户兼容测试](nocobase/SHORT_TEST_RUNBOOK.md) · [自动化检查](.github/workflows/phase1.yml)

## 这一版可以试什么

- 在「系统接入设置」选择已有协议，展开「保存影响预览」，查看关联设备、字段映射和页面组件。点「复制为草稿」可复用协议定义，新副本默认停用，原设备保持原有绑定。
- 在「数据与台账」修改扩展列名，再用相同条件查询并导出 CSV。名称冲突时，原列、历史值和映射一起保留。
- 为同一账号分配不同站点的权限。可在甲组开放操作、乙组只读，丙组不授权。重新登录检查可见设备、页面和导出范围。

## 先选运行方式

| 用途 | 入口 | 数据与设备 |
| --- | --- | --- |
| 本机看界面 | [从源码构建 Windows 预览](#本机预览) | 仅监听本机 HTTP，内置 10 台示例设备和模拟读数。没有设备接入端口，修改随预览进程结束而重置 |
| 全功能联调 | [部署与恢复说明](deploy/ops/README.md) | Go 网关、PostgreSQL 16 和 Web 门户反代。首次启动为空业务库 |
| 兼容旧管理端 | `docker compose --profile legacy-nocobase up -d --wait` | 保留原卷。管理员可在探活成功后访问。平台业务表只读，旧管理端可维护自己的元数据 |

### 本机预览

Windows 用户只需准备 Git、Go 1.26.12 和 PowerShell。仓库自带构建好的前端与离线示意底图，预览无需 Docker、PostgreSQL 或现场设备。

```powershell
git clone https://github.com/Fahaxiki123/iot-nocode-platform.git
Set-Location iot-nocode-platform
```

已经有仓库时，直接从仓库根目录执行下列命令。首次构建请使用空的输出目录。只有修改了前端源码时，才需要先在 `web-portal` 中执行 `npm ci` 和 `npm run build`。

```powershell
New-Item -ItemType Directory -Force -Path .\data\preview\public, .\data\preview\tiles | Out-Null
Copy-Item -Recurse -Force .\web-portal\dist\* .\data\preview\public
Copy-Item -Recurse -Force .\deploy\tiles\* .\data\preview\tiles
Push-Location .\iot-gateway
go build -trimpath -o ..\data\preview\IoT-Preview.exe ./cmd/preview
Pop-Location
.\data\preview\IoT-Preview.exe
```

在浏览器打开窗口里显示的地址，默认是 [本机预览](http://127.0.0.1:18090/)。仅此演示使用 `admin` 和 `Admin@2026!`。请勿输入真实资料或口令。关闭程序或按 Ctrl+C 结束体验。

### 新装与升级

新装使用 Node.js 22.9 以上、Docker Engine 和 Compose v2。先在根目录执行 `node deploy/ops/init-env.mjs` 生成随机密钥，保管好生成的 .env。执行 `docker compose build` 和 `docker compose up -d --wait`，打开 [本机工作台](https://localhost:8443/)。首次登录使用 `admin` 和本机配置里的 `BOOTSTRAP_ADMIN_PASSWORD`。正式环境使用可信证书和 HTTPS。账号锁定后由维护人员在服务器本地执行 `-reset-admin`，从标准输入读取新口令并撤销旧会话。

已有部署先保存可回退的备份、角色口令、密钥和原始卷。网关不会自动运行迁移。先在副本上用 [Windows 升级助手](db/migrations/apply_upgrade.ps1) 或 [Linux 升级助手](db/migrations/apply_upgrade.sh) 运行升级。核对 `iot_schema_meta` 为 `2.0.2` 且初始化完成。Windows 支持 `-PgHost`、`-PgPort`、`-PsqlPath` 和 `-UseDocker`。旧版弱口令账号需要单独恢复。未明确配置的资产管理授权默认关闭，请按组复核。

原生部署使用 `db/init` 中 00 至 04 的 SQL，使用 psql 并开启 `ON_ERROR_STOP`。请为 00_roles.sql 提供四个角色的独立随机口令，参照 [角色初始化脚本](db/init/00_roles.sh)。在 `iot-gateway` 目录执行 `go build ./cmd/gateway` 构建网关。原生进程不会自行读 .env，变量映射参考 [Compose 网关配置](docker-compose.yml)。本机试验请显式设置 `HTTP_ADDR` 和 `INGRESS_ADDR` 为回环地址。未配置 PostgreSQL 时网关的开发模式会使用内存示例，禁止将其用于真实业务。

### 从空白库开始

1. 在「数据与台账」创建项目和站点，给站点指定独立分组。
2. 在「系统接入设置」配置与实际报文一致的模板并测试样例。无默认业务模板。已知模板的设备可先上报，再由管理员核对待认领记录。旧板可先登记地址、站点和精确模板。共享端口上的同址设备需要在接入前解决编号冲突。
3. 建表、加列并绑定模板、命令与来源字段。修改扩展列内部名时，物理列、历史 JSON 和映射在同一事务更新。冲突返回 409。已有大表改名涉及历史更新和数据库锁，应先在相近数据量的副本评估耗时。
4. 单独分配各组的查看、控制、布局编辑和资产管理权限。全局共享模板和表结构需要全部站点范围的配置权。模板副本默认停用。保存影响预览仅统计当前已加载且可见的依赖。
5. 固定按钮需要设备、模板编号、修订号和命令精确匹配。失效后需重新绑定。请求号对应一次操作，结果未知时先核对设备状态。HTTP 不接受自动重发。已有板型没有持久去重或过期执行保证。

## 当前协议能力

| 能力 | 10+4N | 14+4N | 后续紧凑协议 |
| --- | --- | --- | --- |
| 地址和槽位 | 16 位地址，4 字节槽位 | 16 位地址，4 字节槽位 | 扩展地址及大整数待实现 |
| 回读 | 仅匹配的后续上报 | 同会话、同序号、配对执行回执，逐项核对声明的字段 | 待实现 |
| 定时上报与失联 | 平台按约定周期判断 | 平台按约定周期判断 | 设备端改频确认待实现 |
| 设备端改频、批传确认、报文认证、帧级到期拒绝 | 无 | 无 | 待实现 |
| 设备重启后对同一动作可靠去重 | 未确认 | 未确认 | 待验 |

周期 15 分钟、宽限 3 分钟，从最近一次常规签到起，允许漏报一次时第 33 分钟到截止点，允许两次时第 48 分钟到截止点。超过截止点后由状态巡检判定。短连接正常关闭立即撤销下行，非定期事件和回执不顺延签到。测点时间独立记录。旧版 WAL 能回放历史，缺失的采样时间无法追补。

## 回归与验证

下列集成测试自行创建临时集群，不需要连接已有数据库。将 Go、PG16 的 bin 和支持 Go 竞态检测的编译器加入本进程 PATH。升级测试需要 Git 中的 `a046aa5` 和 `f7401a9` 版本。建议在独立 PowerShell 窗口执行。

```powershell
.\db\tests\Test-DatabaseUpgrade.ps1 -WithGatewayTests
Push-Location .\iot-gateway
Remove-Item Env:IOT_TEST_PG_URL -ErrorAction SilentlyContinue
$env:IOT_TEST_GATEWAY_PG16='1'
$env:IOT_TEST_WAL_PG16='1'
go vet ./...
go test -race -count=1 -timeout=160s -v ./...
go test -run '^$' -bench . -benchmem ./internal/protocol
Pop-Location
Push-Location web-portal
npm test
npm run build
Pop-Location
node --test deploy/ops/snapshot.test.mjs simulator/test_target.test.mjs
```

真实 Vue 表单与空库的联动脚本是 `web-portal/tests/live-vue.mjs`。仅用于新建的回环测试网关，用 `IOT_UI_TEST_URL` 和 `IOT_UI_TEST_ADMIN_PASSWORD` 指向该测试实例。脚本将写入测试配置。

`simulator/test_4_scenarios.mjs`、`simulator/test_v201_acceptance.mjs` 和 `simulator/bench_200_terminals.mjs` 各自需要独立的测试库和网关。每套在全新的开发测试库中先执行初始化 SQL，再于首次启动网关之前导入 [演示数据](db/seeds/demo_water_legacy.sql)。已有用户或终端时，脚本会拒绝导入。这些脚本写入测试数据，勿用于现有业务库。默认使用真实 Go 网关，HTTP_PORT 默认 8090，TCP 和 UDP 端口取自健康检查。连接失败时退出。显式 `--standalone` 只验证 Node 模拟服务。

## 现有演示模板的报文示例

以下样例仅供隔离联调。默认小端，支持使用模板选择大端。组合板 0x8101 的执行码和实际压力只能证明对应回执和压力核对结果，未提供开关实测值。

### 标准十六进制联调样例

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
