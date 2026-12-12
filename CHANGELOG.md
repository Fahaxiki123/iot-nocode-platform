# 版本记录

## v2.0.2 试用候选版 · 2026-12-12

适合本机演示和独立测试库联调。初次使用可从 [Windows 预览](README.md#本机预览) 开始。已有 v2.0.1 实例请先查看下方升级事项。

### 使用变化

- **模板编辑**　保存前可查看当前账号已加载的设备、字段映射和页面组件。复制模板时只复制协议定义，副本默认停用。已绑定的命令失效后，页面保留原按钮并提示重新绑定。
- **权限分组**　同一账号可以在不同站点组拥有不同权限。实时快照、布局与背景、历史查询、CSV 和审计记录按授权范围显示。撤权后旧会话失效。
- **低频终端**　短连接关闭后立即禁止下发，按约定的签到时间判断是否失联。周期 15 分钟、宽限 3 分钟、允许漏报两次时，从上次成功签到算起第 48 分钟为截止点。突发事件和回执不会延长签到窗口。各测点分别显示数据时效。
- **数据维护**　改列时同步修改物理列、历史 JSON、字段映射和元数据。名称冲突返回 409 并回滚。保存映射时先检查数据类型，避免写入后才发现扩展列缺值。
- **异常恢复**　启用 PostgreSQL 后，网关在发送前登记唯一请求号和参数指纹。未收到回执就中断时，重启后重复提交同一请求不会再次发送。新格式 WAL 可恢复最新读数和测点时间。旧格式仍支持历史数据补写。

### 从 v2.0.1 升级

1. 停止写入并按旧版本的方式备份数据库、配置、附件、底图和 WAL。保留原卷及角色口令。在副本中按 [部署与恢复说明](deploy/ops/README.md) 演练升级和回退。
2. 网关不自动执行升级。运行 [Windows](db/migrations/apply_upgrade.ps1) 或 [Linux](db/migrations/apply_upgrade.sh) 迁移助手后，检查数据库版本为 `2.0.2` 且 `init_complete` 为真。
3. 设置独立的 `SESSION_SECRET`，复核用户的站点权限、资产管理权限及旧页面所属组。已锁定的管理员使用本地 `-reset-admin` 恢复。首次引导口令只在用户目录为空时生效。
4. 一起更新网关和门户。旧页面上的固定按钮缺少完整绑定信息时需要重新绑定。先核对未完成指令的实际结果，再决定下一步操作。
5. 默认启动 PostgreSQL、Go 网关和 Web 反代三个服务。需要旧管理端时再启用 [NocoBase 兼容模式](nocobase/SHORT_TEST_RUNBOOK.md)，平台业务表仅供查阅。全新安装不导入示例账号或水务数据。

### 接口兼容性

| 调用方 | 需要注意的变化 |
| --- | --- |
| 模板编辑器 | 更新时带上读取到的 `revision`。收到 `409 TEMPLATE_STALE` 后重新加载和核对修改。 |
| 设备控制页面 | 使用设备精确绑定的 `templateId`、`templateRevision` 和 `cmdHex`。启用数据库后，新请求还需提供唯一的 `commandUid`。显式 0 有效，缺省和 null 不可代替 0。 |
| 重试与回执 | 同一请求号更改参数会收到 `409 IDEMPOTENCY_KEY_CONFLICT`。结果未知时请核对原始日志和设备状态。现有协议的 HTTP 接口拒绝自动重发。 |
| 第三方客户端 | 多组权限从 `scopes` 按组读取。待认领设备与普通设备分开显示。检查 `downlinkSessionAvailable` 判断当前下行通道。 |

### 验证范围

下表记录 Windows x64 上的隔离测试结果。复测入口见 [回归与验证](README.md#回归与验证)。每次推送的结果以 [GitHub Actions](https://github.com/Fahaxiki123/iot-nocode-platform/actions/workflows/phase1.yml) 为准。

| 项目 | 本次观察 | 可复现入口 |
| --- | --- | --- |
| Go 与数据库 | 68 个不同顶层用例通过，含分开执行的临时库多角色测试 | [进程重启](iot-gateway/cmd/gateway/process_test.go) · [多角色测试](iot-gateway/internal/storage/pg_live_test.go) |
| 同请求并发 | 16 个独立引擎竞争同一请求号，只有一次登记和一次模拟发送 | [指令回归](iot-gateway/internal/storage/command_audit_test.go) |
| 断库回放 | 4 条 WAL 补写后两表各 3 行，重复回放未增加行数，冷启动最新值为 21.75 | [停库测试](iot-gateway/internal/storage/wal_outage_test.go) |
| 旧库升级 | 原生 v2.0.1、经旧版脚本升级的 v1.2、直接从 v1.2 升级三条路径通过 | [升级测试](db/tests/Test-DatabaseUpgrade.ps1) |
| 门户 | 19 项组件测试通过，另用 Vue 表单连接真实网关完成空库配置与分组复核 | [组件测试](web-portal/tests/stage1.test.mjs) · [空库联调](web-portal/tests/live-vue.mjs) |
| 模拟终端短测 | 200 条独立 TCP 连接，880 帧中 201 帧入库、679 帧按策略节流，失败 0 帧 | [模拟器](simulator/bench_200_terminals.mjs) |

本机仅验证了两种 Compose 配置的解析和同机独立数据库集群间的恢复。容器实际启动与兼容模式见对应的自动化运行结果。独立物理主机恢复、长时间稳定性、真实设备控制及运营商计费仍需分别验收。
