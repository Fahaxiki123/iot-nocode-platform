# NocoBase 兼容模式检查 · v2.0.2

旧门户按需启用。它可以维护自己的元数据，平台业务表仅供查阅。建表、改列和维护字段映射请使用统一工作台。v2.0.1 的步骤保留在[历史版本](https://github.com/Fahaxiki123/iot-nocode-platform/blob/v2.0.1/nocobase/SHORT_TEST_RUNBOOK.md)。

## 准备独立测试环境

按[部署说明](../deploy/ops/README.md)新建独立实例，保留默认的本机端口映射。下列自动检查用于新建测试环境，登录时读取本机 .env 中的首个管理员口令。已有环境先备份，使用数据库副本验证。不要清空正在使用的数据库或卷。

## 逐步核对

从仓库根目录执行以下命令。每步应等待健康检查结束。

```sh
docker compose up -d --wait
node deploy/ops/check-compose.mjs

docker compose --profile legacy-nocobase up -d --wait
node deploy/ops/check-compose.mjs --legacy

docker compose --profile legacy-nocobase stop nocobase-app
node deploy/ops/check-compose.mjs
```

| 状态 | 预期结果 |
| --- | --- |
| 默认模式 | 三个核心服务可用。管理员登录正常，工作台隐藏旧门户入口。 |
| 启用兼容模式 | 旧服务探活成功后，管理员可经 `/nocobase/` 访问。未登录请求和普通账号均不能进入。 |
| 关闭兼容模式 | 旧入口停止提供服务，核心工作台仍可登录。旧管理端的附件卷保留。 |

[检查脚本](../deploy/ops/check-compose.mjs)会验证 HTTPS、管理员登录、代理路由和部分数据库授权。它不代替使用旧门户自身账号登录并核对已有业务数据。

容器与网关都请求 `/nocobase/api/__health_check`，仅在 HTTP 200 且响应正文为 `ok` 时认为应用就绪。检查依据见 [NocoBase v1.6.15 服务端](https://github.com/nocobase/nocobase/blob/v1.6.15/packages/core/server/src/gateway/index.ts#L239-L265)。网关每 10 秒更新状态，若刚启停旧服务，请等一次轮询再刷新门户。

## 数据与权限

- 用管理员在统一工作台新建业务表、增加测点列并保存映射。在旧门户核对允许查看的内容。当前版本不支持由旧门户直接改动平台业务结构。
- 用同一测试账号分别设置甲组可操作、乙组只读、丙组无权限，核对台账、背景、实时快照、历史查询和 CSV。撤权后应要求重新登录。
- 运行 [数据库升级回归](../db/tests/Test-DatabaseUpgrade.ps1) 检查存量表、新表、默认分区和新增月份分区的授权。运行 [空库表单测试](../web-portal/tests/live-vue.mjs) 前请先阅读[测试前提](../README.md#回归与验证)，它会在测试库中创建配置。
