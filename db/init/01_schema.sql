-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0)
-- 01_schema.sql — PostgreSQL 16 统一主库核心关系台账、协议/无代码元数据、幂等审计与认证表
--
-- V2.0 关键加固项:
--   1. 全程以非超管角色 `SET ROLE iot_migrator` 创建所有表与序列，配合 FORCE RLS 根除超管绕过 (#3)。
--   2. 平台认证与权限表独立命名为 `public.iot_users` 与 `public.iot_site_permissions`，
--      严禁创建 `public.users`，彻底避免与共库 NocoBase 系统 `users` 表冲突 (#2, #16)。
--   3. 新增 `public.iot_schema_meta` 初始化完成哨兵表，仅在 04_seed_bootstrap.sql 末尾置为 TRUE，
--      防止容器异常重启时把半初始化残库误判为 healthy (#8)。
--   4. `frame_anomaly_logs` 增加 `record_uid UNIQUE` 以支撑 WAL 崩溃恢复幂等去重 (#12)；
--      `command_logs` 增加 `site_id` / `session_id` 及完整 V2.0 回执状态集 (#3, #4, #5)；
--      `terminals.lon/lat` 保持严格可空 NULL，绝不塞入假默认坐标 (#17)；
--      `nocode_tables.storage_policy` 统一默认 180 天保留期与 `on_change_enabled: true` (#14, #19)。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SET check_function_bodies = false;

-- 切换至非超级用户表主角色建表
SET ROLE iot_migrator;

-- =============================================================================
-- 0. 数据库初始化完整性哨兵表 (iot_schema_meta — 修复 #8 半初始化假健康陷阱)
-- =============================================================================

CREATE TABLE IF NOT EXISTS iot_schema_meta (
    id              INT         PRIMARY KEY CHECK (id = 1),
    schema_version  VARCHAR(16) NOT NULL DEFAULT '2.0.2',
    init_complete   BOOLEAN     NOT NULL DEFAULT FALSE,
    completed_at    TIMESTAMPTZ
);

INSERT INTO iot_schema_meta (id, schema_version, init_complete, completed_at)
VALUES (1, '2.0.2', FALSE, NULL)
ON CONFLICT (id) DO UPDATE
    SET schema_version = '2.0.2',
        init_complete  = FALSE,
        completed_at   = NULL;

GRANT SELECT ON TABLE iot_schema_meta TO PUBLIC;

COMMENT ON TABLE iot_schema_meta IS '00..04 初始化全链路完成哨兵表（仅当 04_seed_bootstrap.sql 最后一句执行成功后 init_complete 才为 TRUE）';

-- 统一 updated_at 自动刷新触发器函数
CREATE OR REPLACE FUNCTION tg_set_updated_at()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.updated_at := NOW();
    RETURN NEW;
END;
$$;

-- =============================================================================
-- 1. 核心关系台账表 (Core Relational Ledger Tables)
-- =============================================================================

-- 1.1 项目表 (projects)
CREATE TABLE IF NOT EXISTS projects (
    id          BIGSERIAL PRIMARY KEY,
    code        VARCHAR(64)  NOT NULL UNIQUE,
    name        VARCHAR(128) NOT NULL,
    region      VARCHAR(128) NOT NULL DEFAULT '',
    owner_org   VARCHAR(128) NOT NULL DEFAULT '',
    remark      TEXT         NOT NULL DEFAULT '',
    created_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE  projects IS '项目主台账表（四级关联顶层：项目 -> 站点 -> 终端 -> 检修记录）';
COMMENT ON COLUMN projects.code IS '项目唯一业务编码，如 PRJ-ZB-WATER-01';
COMMENT ON COLUMN projects.owner_org IS '业主/运维主管单位';

DROP TRIGGER IF EXISTS trg_projects_updated_at ON projects;
CREATE TRIGGER trg_projects_updated_at
BEFORE UPDATE ON projects
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 1.2 站点表 (sites)
CREATE TABLE IF NOT EXISTS sites (
    id              BIGSERIAL PRIMARY KEY,
    project_id      BIGINT       NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    code            VARCHAR(64)  NOT NULL UNIQUE,
    name            VARCHAR(128) NOT NULL,
    address         VARCHAR(255) NOT NULL DEFAULT '',
    site_group      VARCHAR(32)  NOT NULL DEFAULT 'SITE_GROUP_A'
                    CHECK (site_group ~ '^[A-Z0-9_]{2,32}$'),
    contact_person  VARCHAR(64)  NOT NULL DEFAULT '',
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_sites_project_id ON sites(project_id);
CREATE INDEX IF NOT EXISTS idx_sites_site_group ON sites(site_group);

COMMENT ON TABLE  sites IS '站点台账表（按 site_group 实施多账号服务端会话 + 数据库 FORCE RLS 强制隔离）';
COMMENT ON COLUMN sites.site_group IS '站点权限隔离分组标识，如 SITE_GROUP_A / SITE_GROUP_B';

DROP TRIGGER IF EXISTS trg_sites_updated_at ON sites;
CREATE TRIGGER trg_sites_updated_at
BEFORE UPDATE ON sites
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- =============================================================================
-- 2. 协议引擎与无代码元数据表 (Protocol Engine & No-Code Metadata Tables)
-- =============================================================================

-- 2.1 双协议模板配置表 (protocol_templates: 旧版 10+4N 与 新版 14+4N)
CREATE TABLE IF NOT EXISTS protocol_templates (
    id             VARCHAR(64)  PRIMARY KEY,
    name           VARCHAR(128) NOT NULL,
    version_type   VARCHAR(16)  NOT NULL
                   CHECK (version_type IN ('10+4N', '14+4N')),
    header_hex     VARCHAR(8)   NOT NULL DEFAULT 'AA55',
    tail_hex       VARCHAR(8)   NOT NULL DEFAULT '55AA',
    endianness     VARCHAR(16)  NOT NULL DEFAULT 'little'
                   CHECK (endianness IN ('little', 'big')),
    checksum_algo  VARCHAR(32)  NOT NULL DEFAULT 'CRC16-MODBUS'
                   CHECK (checksum_algo IN ('CRC16-MODBUS', 'CRC16-CCITT', 'SUM16', 'XOR16')),
    commands       JSONB        NOT NULL DEFAULT '[]'::jsonb,
    is_active      BOOLEAN      NOT NULL DEFAULT TRUE,
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    spec_status    VARCHAR(64)  NOT NULL DEFAULT 'pending_board_lock'
);

COMMENT ON TABLE  protocol_templates IS '双版本协议模板表（V2.0 统一字节契约，默认标记 spec_status=pending_board_lock 待与真机板端最终锁定）';
COMMENT ON COLUMN protocol_templates.commands IS '命令字、方向、capabilities、配对回执码及 N×4B 槽位 JSONB 数组';

DROP TRIGGER IF EXISTS trg_protocol_templates_updated_at ON protocol_templates;
CREATE TRIGGER trg_protocol_templates_updated_at
BEFORE UPDATE ON protocol_templates
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 1.3 终端设备台账表 (terminals — lon/lat 严格可空 NULL，无 GPS 时标为“位置未知”)
CREATE TABLE IF NOT EXISTS terminals (
    id                     BIGSERIAL PRIMARY KEY,
    device_addr            VARCHAR(16)      NOT NULL UNIQUE,
    name                   VARCHAR(128)     NOT NULL DEFAULT '',
    project_id             BIGINT           REFERENCES projects(id) ON DELETE SET NULL,
    site_id                BIGINT           REFERENCES sites(id) ON DELETE SET NULL,
    protocol_version       VARCHAR(16)      NOT NULL DEFAULT '14+4N'
                           CHECK (protocol_version IN ('10+4N', '14+4N')),
    template_id            VARCHAR(64)      REFERENCES protocol_templates(id) ON DELETE SET NULL,
    lon                    DOUBLE PRECISION,
    lat                    DOUBLE PRECISION,
    coord_system           VARCHAR(16)      NOT NULL DEFAULT 'WGS84'
                           CHECK (coord_system IN ('WGS84', 'GCJ02', 'BD09')),
    manual_coord_override  BOOLEAN          NOT NULL DEFAULT FALSE,
    location_updated_at    TIMESTAMPTZ,
    online_status          VARCHAR(16)      NOT NULL DEFAULT 'offline'
                           CHECK (online_status IN ('online', 'offline', 'alarm', 'maintenance', 'unknown')),
    last_seen_at           TIMESTAMPTZ,
    latest_metrics         JSONB            NOT NULL DEFAULT '{}'::jsonb,
    firmware_ver           VARCHAR(32)      NOT NULL DEFAULT 'v2.0.0',
    remark                 TEXT             NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ      NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_terminals_project_id    ON terminals(project_id);
CREATE INDEX IF NOT EXISTS idx_terminals_site_id       ON terminals(site_id);
CREATE INDEX IF NOT EXISTS idx_terminals_online_status ON terminals(online_status);
CREATE INDEX IF NOT EXISTS idx_terminals_template_id   ON terminals(template_id);

COMMENT ON TABLE  terminals IS '分散终端设备台账表（lon/lat 为 NULL 时代表无 GPS/位置未知，严禁回退假坐标）';
COMMENT ON COLUMN terminals.device_addr IS '标准 2 字节设备地址十六进制标识，如 0x0101';
COMMENT ON COLUMN terminals.manual_coord_override IS '为 TRUE 时代表人工测绘锁定坐标，自动上报 GPS 不覆盖';

DROP TRIGGER IF EXISTS trg_terminals_updated_at ON terminals;
CREATE TRIGGER trg_terminals_updated_at
BEFORE UPDATE ON terminals
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 1.4 检修运维记录表 (maintenance_records)
CREATE TABLE IF NOT EXISTS maintenance_records (
    id           BIGSERIAL PRIMARY KEY,
    terminal_id  BIGINT       NOT NULL REFERENCES terminals(id) ON DELETE CASCADE,
    site_id      BIGINT       REFERENCES sites(id) ON DELETE SET NULL,
    maintainer   VARCHAR(64)  NOT NULL,
    record_type  VARCHAR(32)  NOT NULL DEFAULT 'routine',
    summary      TEXT         NOT NULL DEFAULT '',
    handled_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    created_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_maint_terminal_handled ON maintenance_records(terminal_id, handled_at DESC);
CREATE INDEX IF NOT EXISTS idx_maint_site_handled     ON maintenance_records(site_id, handled_at DESC);

COMMENT ON TABLE maintenance_records IS '终端现场检修、巡检与坐标标定人工台账记录表';

-- 2.2 无代码业务表注册元数据 (nocode_tables — 统一 180 天默认保留期与组合触发策略)
CREATE TABLE IF NOT EXISTS nocode_tables (
    table_name      VARCHAR(64)  PRIMARY KEY
                    CHECK (table_name ~ '^[a-z][a-z0-9_]{1,62}$'),
    display_name    VARCHAR(128) NOT NULL,
    is_system       BOOLEAN      NOT NULL DEFAULT FALSE,
    storage_policy  JSONB        NOT NULL DEFAULT '{
        "mode": "periodic",
        "interval_sec": 15,
        "on_change_enabled": true,
        "delta_threshold": 0.5,
        "on_alarm": true,
        "retention_days": 180,
        "wal_backfill": true
    }'::jsonb,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE  nocode_tables IS '无代码动态数据表注册中心与解耦组合入库策略表';
COMMENT ON COLUMN nocode_tables.storage_policy IS '组合入库策略 JSONB：15s 定时 + 变化超阈值补存(on_change_enabled) + 告警/恢复即存 + 180天保留 + WAL补传';

DROP TRIGGER IF EXISTS trg_nocode_tables_updated_at ON nocode_tables;
CREATE TRIGGER trg_nocode_tables_updated_at
BEFORE UPDATE ON nocode_tables
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 2.3 无代码字段列元数据 (nocode_columns)
CREATE TABLE IF NOT EXISTS nocode_columns (
    id            BIGSERIAL PRIMARY KEY,
    table_name    VARCHAR(64)  NOT NULL REFERENCES nocode_tables(table_name) ON DELETE CASCADE,
    col_key       VARCHAR(64)  NOT NULL
                  CHECK (col_key ~ '^[a-z][a-z0-9_]{1,62}$'),
    display_name  VARCHAR(128) NOT NULL,
    data_type     VARCHAR(32)  NOT NULL DEFAULT 'number',
    unit          VARCHAR(32)  NOT NULL DEFAULT '',
    sort_order    INT          NOT NULL DEFAULT 0,
    updated_at    TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_nocode_columns_table_col UNIQUE (table_name, col_key)
);

CREATE INDEX IF NOT EXISTS idx_nocode_columns_table_sort ON nocode_columns(table_name, sort_order, id);

COMMENT ON TABLE nocode_columns IS '无代码字段元数据表（增改字段实时同步物理列并通过 pg_notify 驱动网关与前端动态指标选择器刷新）';

DROP TRIGGER IF EXISTS trg_nocode_columns_updated_at ON nocode_columns;
CREATE TRIGGER trg_nocode_columns_updated_at
BEFORE UPDATE ON nocode_columns
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 2.4 协议解析字段与库表列映射表 (field_mappings)
CREATE TABLE IF NOT EXISTS field_mappings (
    id                  BIGSERIAL PRIMARY KEY,
    template_id         VARCHAR(64) NOT NULL REFERENCES protocol_templates(id) ON DELETE CASCADE,
    cmd_hex             VARCHAR(16) NOT NULL,
    field_key           VARCHAR(64) NOT NULL,
    target_table        VARCHAR(64) NOT NULL REFERENCES nocode_tables(table_name) ON DELETE CASCADE,
    target_column       VARCHAR(64) NOT NULL,
    sync_to_ledger_gps  BOOLEAN     NOT NULL DEFAULT FALSE,
    updated_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_field_mapping_target UNIQUE (template_id, cmd_hex, field_key, target_table, target_column)
);

CREATE INDEX IF NOT EXISTS idx_field_mappings_tpl_cmd ON field_mappings(template_id, cmd_hex);

COMMENT ON TABLE field_mappings IS '任意协议模板+命令字槽位到无代码业务表物理列的通用映射表';

DROP TRIGGER IF EXISTS trg_field_mappings_updated_at ON field_mappings;
CREATE TRIGGER trg_field_mappings_updated_at
BEFORE UPDATE ON field_mappings
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- =============================================================================
-- 3. 控制指令审计、异常报文幂等日志、无代码 UI 布局与独立认证权限表 (iot_users)
-- =============================================================================

-- 3.1 远程控制指令与严格回执状态机审计表 (command_logs)
CREATE TABLE IF NOT EXISTS command_logs (
    id                BIGSERIAL PRIMARY KEY,
    command_uid       VARCHAR(64)  NOT NULL UNIQUE,
    device_addr       VARCHAR(16)  NOT NULL,
    protocol_version  VARCHAR(16)  NOT NULL DEFAULT '14+4N'
                      CHECK (protocol_version IN ('10+4N', '14+4N')),
    cmd_hex           VARCHAR(16)  NOT NULL,
    seq_id            INT          NOT NULL DEFAULT 0
                      CHECK (seq_id >= 0 AND seq_id <= 65535),
    action_label      VARCHAR(128) NOT NULL DEFAULT '',
    payload_json      JSONB        NOT NULL DEFAULT '{}'::jsonb,
    raw_hex           TEXT         NOT NULL DEFAULT '',
    receipt_status    VARCHAR(32)  NOT NULL DEFAULT 'pending'
                      CHECK (receipt_status ~ '^[a-z][a-z0-9_]{1,31}$'),
    receipt_label     VARCHAR(64)  NOT NULL DEFAULT '待确认',
    retry_count       INT          NOT NULL DEFAULT 0,
    issued_by         VARCHAR(64)  NOT NULL,
    issued_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    confirmed_at      TIMESTAMPTZ,
    site_id           BIGINT       REFERENCES sites(id) ON DELETE SET NULL,
    session_id        VARCHAR(64)  NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_command_logs_device_issued ON command_logs(device_addr, issued_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_command_logs_site_issued   ON command_logs(site_id, issued_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_command_logs_device_seq    ON command_logs(device_addr, seq_id);
CREATE INDEX IF NOT EXISTS idx_command_logs_status        ON command_logs(receipt_status, issued_at DESC);

COMMENT ON TABLE  command_logs IS '远程下发指令与严格回执审计表（涵盖 applied_confirmed/verified_readback/readback_mismatch/exec_failed/invalid_receipt/session_disconnected/rejected_offline/unknown_or_timeout）';
COMMENT ON COLUMN command_logs.issued_by IS '严格取自服务端已认证会话账号，禁止信任客户端传入 JSON';
COMMENT ON COLUMN command_logs.session_id IS '终端连接会话代数标识，断线重连后立即终止旧会话自动重试并拒收跨会话迟到回执';

-- 自动按 device_addr 补齐 command_logs.site_id，支撑高性能站点级 FORCE RLS 隔离
CREATE OR REPLACE FUNCTION tg_command_logs_fill_site_id()
RETURNS TRIGGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_norm_addr TEXT;
BEGIN
    IF NEW.site_id IS NULL AND COALESCE(trim(NEW.device_addr), '') <> '' THEN
        v_norm_addr := lower(regexp_replace(trim(NEW.device_addr), '^0x', '', 'i'));
        SELECT t.site_id INTO NEW.site_id
        FROM public.terminals t
        WHERE lower(regexp_replace(t.device_addr, '^0x', '', 'i')) = v_norm_addr
        LIMIT 1;
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS trg_command_logs_fill_site_id ON command_logs;
CREATE TRIGGER trg_command_logs_fill_site_id
BEFORE INSERT OR UPDATE OF device_addr, site_id ON command_logs
FOR EACH ROW EXECUTE FUNCTION tg_command_logs_fill_site_id();

-- 3.2 坏帧/超时半帧/错CRC 1 字节滑动恢复幂等日志表 (frame_anomaly_logs — 含 record_uid UNIQUE)
CREATE TABLE IF NOT EXISTS frame_anomaly_logs (
    id           BIGSERIAL PRIMARY KEY,
    record_uid   VARCHAR(64),
    occurred_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    source_addr  VARCHAR(64) NOT NULL DEFAULT '',
    transport    VARCHAR(16) NOT NULL DEFAULT 'tcp'
                 CHECK (transport IN ('tcp', 'udp')),
    reason       VARCHAR(64) NOT NULL,
    raw_hex      TEXT        NOT NULL DEFAULT '',
    CONSTRAINT uq_frame_anomaly_record_uid UNIQUE (record_uid)
);

CREATE INDEX IF NOT EXISTS idx_frame_anomaly_occurred ON frame_anomaly_logs(occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_frame_anomaly_reason   ON frame_anomaly_logs(reason, occurred_at DESC);

COMMENT ON TABLE  frame_anomaly_logs IS '异常报文滑动恢复日志表（含 incomplete_frame_timeout / bad_length / crc_mismatch / tail_mismatch / nan_inf_payload 等，支持 record_uid WAL 幂等回放）';
COMMENT ON COLUMN frame_anomaly_logs.record_uid IS '网关生成的确定性幂等记录标识，支撑 WAL 崩溃重启回放 ON CONFLICT (record_uid) DO NOTHING';

-- 3.3 双模式无代码界面布局存储表 (ui_layouts)
CREATE TABLE IF NOT EXISTS ui_layouts (
    id           BIGSERIAL PRIMARY KEY,
    layout_key   VARCHAR(64)  NOT NULL UNIQUE,
    mode         VARCHAR(32)  NOT NULL DEFAULT 'grid'
                 CHECK (mode IN ('grid', 'scada', 'canvas', 'gis')),
    title        VARCHAR(128) NOT NULL,
    config_json  JSONB        NOT NULL DEFAULT '{}'::jsonb,
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

DROP TRIGGER IF EXISTS trg_ui_layouts_updated_at ON ui_layouts;
CREATE TRIGGER trg_ui_layouts_updated_at
BEFORE UPDATE ON ui_layouts
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 3.4 平台独立认证用户表 (iot_users — 修复 #2 真实 PBKDF2 认证 & #16 避免与 NocoBase public.users 冲突)
CREATE TABLE IF NOT EXISTS iot_users (
    id             BIGSERIAL PRIMARY KEY,
    account        VARCHAR(64)  NOT NULL UNIQUE
                   CHECK (account ~ '^[a-z][a-z0-9_]{2,62}$'),
    display_name   VARCHAR(128) NOT NULL,
    role           VARCHAR(32)  NOT NULL,
    password_hash  VARCHAR(255) NOT NULL,
    is_active      BOOLEAN      NOT NULL DEFAULT TRUE,
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE  iot_users IS 'IoT 平台独立登录账号表（使用 pbkdf2_sha256$120000$<salt_hex>$<dk_hex> 口令哈希，与 NocoBase 自有 users 表彻底解耦无冲突）';
COMMENT ON COLUMN iot_users.password_hash IS 'PBKDF2-HMAC-SHA256 (120,000 次迭代, 32字节派生密钥) 哈希串';

DROP TRIGGER IF EXISTS trg_iot_users_updated_at ON iot_users;
CREATE TRIGGER trg_iot_users_updated_at
BEFORE UPDATE ON iot_users
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 3.5 账号站点分组与操作能力授权表 (iot_site_permissions)
CREATE TABLE IF NOT EXISTS iot_site_permissions (
    id                  BIGSERIAL PRIMARY KEY,
    account             VARCHAR(64) NOT NULL REFERENCES iot_users(account) ON DELETE CASCADE,
    role                VARCHAR(32) NOT NULL,
    allowed_site_group  VARCHAR(32) NOT NULL,
    can_control         BOOLEAN     NOT NULL DEFAULT TRUE,
    can_edit_nocode     BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_iot_site_permissions_acc_group UNIQUE (account, allowed_site_group)
);

CREATE INDEX IF NOT EXISTS idx_iot_site_permissions_account ON iot_site_permissions(account);

COMMENT ON TABLE iot_site_permissions IS '站点分组级 RBAC 与细粒度操作能力授权表（ALL 代表全局站点；can_control 控制远程指令下发；can_edit_nocode 控制协议/无代码库表变更）';

-- V2.0.2 最小可见面收敛：禁止 nocobase_user 访问平台认证口令表、站点权限表与底层指令/异常帧审计表
REVOKE ALL ON TABLE
    public.iot_users,
    public.iot_site_permissions,
    public.command_logs,
    public.frame_anomaly_logs
FROM nocobase_user;

REVOKE ALL ON SEQUENCE
    public.iot_users_id_seq,
    public.iot_site_permissions_id_seq,
    public.command_logs_id_seq,
    public.frame_anomaly_logs_id_seq
FROM nocobase_user;

RESET ROLE;
