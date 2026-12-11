-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V1.2)
-- 01_schema.sql — PostgreSQL 16 统一主库核心关系台账、协议/无代码元数据与审计权限表
--
-- 架构要点 (V1.2 第 3.1 / 4.2 / 6.1 节):
--   1. iot-gateway 与 nocobase-app (Apache-2.0 社区版 1.6.15) 共用同一 PostgreSQL 16
--      主库 (iot_platform, public schema)，无需依赖任何 NocoBase 商业外部数据源插件。
--   2. 覆盖四级关联人工台账 (项目 -> 站点 -> 终端 -> 检修记录)、双协议模板 (10+4N / 14+4N)、
--      无代码动态表/列/映射元数据、指令回执与异常帧滑动恢复审计、双模式页面布局及站点级权限。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SET check_function_bodies = false;

-- 统一 updated_at 自动刷新触发器函数（兼容 Web Portal API 与 NocoBase 直接写库）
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

COMMENT ON TABLE  sites IS '站点台账表（按 site_group 实施多账号站点级数据隔离）';
COMMENT ON COLUMN sites.site_group IS '站点权限隔离分组标识，如 SITE_GROUP_A / SITE_GROUP_B';

DROP TRIGGER IF EXISTS trg_sites_updated_at ON sites;
CREATE TRIGGER trg_sites_updated_at
BEFORE UPDATE ON sites
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- =============================================================================
-- 2. 协议引擎与无代码元数据表 (Protocol Engine & No-Code Metadata Tables)
--    注：protocol_templates 置于 terminals 之前，以满足 terminals.template_id 外键约束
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
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE  protocol_templates IS '双版本协议模板表（支持 10+4N 老协议与 14+4N 带帧长/请求号新协议可视化配置）';
COMMENT ON COLUMN protocol_templates.commands IS '命令字及 N×4B 字段槽位 JSONB 数组（含类型、缩放、偏移、单位、GPS 经纬度解析规则）';

DROP TRIGGER IF EXISTS trg_protocol_templates_updated_at ON protocol_templates;
CREATE TRIGGER trg_protocol_templates_updated_at
BEFORE UPDATE ON protocol_templates
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 1.3 终端设备台账表 (terminals)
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
    firmware_ver           VARCHAR(32)      NOT NULL DEFAULT 'v1.0.0',
    remark                 TEXT             NOT NULL DEFAULT '',
    created_at             TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    updated_at             TIMESTAMPTZ      NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_terminals_project_id    ON terminals(project_id);
CREATE INDEX IF NOT EXISTS idx_terminals_site_id       ON terminals(site_id);
CREATE INDEX IF NOT EXISTS idx_terminals_online_status ON terminals(online_status);
CREATE INDEX IF NOT EXISTS idx_terminals_template_id   ON terminals(template_id);

COMMENT ON TABLE  terminals IS '分散终端设备台账表（含自动上报 WGS-84 经纬度、人工校准锁定及最新秒级快照指标）';
COMMENT ON COLUMN terminals.device_addr IS '2字节设备地址十六进制标识，如 0101';
COMMENT ON COLUMN terminals.manual_coord_override IS '为 TRUE 时锁定人工校准坐标，网关收到上报经纬度不覆盖台账坐标';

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

COMMENT ON TABLE maintenance_records IS '终端现场检修、巡检与标定人工台账记录表';

-- 2.2 无代码业务表注册元数据 (nocode_tables)
CREATE TABLE IF NOT EXISTS nocode_tables (
    table_name      VARCHAR(64)  PRIMARY KEY
                    CHECK (table_name ~ '^[a-z][a-z0-9_]{1,62}$'),
    display_name    VARCHAR(128) NOT NULL,
    is_system       BOOLEAN      NOT NULL DEFAULT FALSE,
    storage_policy  JSONB        NOT NULL DEFAULT '{
        "mode": "periodic",
        "interval_sec": 15,
        "delta_threshold": 0.5,
        "on_alarm": true,
        "retention_days": 90,
        "wal_backfill": true
    }'::jsonb,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE  nocode_tables IS '无代码动态数据表注册中心与解耦入库策略表';
COMMENT ON COLUMN nocode_tables.storage_policy IS '入库策略 JSONB：支持 periodic(默认15s)/on_change/on_alarm/high_freq、保留天数与断网 WAL 补传';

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

COMMENT ON TABLE nocode_columns IS '无代码字段元数据表（增改字段时与 PostgreSQL 物理列及网关内存映射实时联动）';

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

COMMENT ON TABLE  field_mappings IS '协议字段到无代码业务表物理列映射表';
COMMENT ON COLUMN field_mappings.sync_to_ledger_gps IS '为 TRUE 时同步刷新 terminals 台账的 lon/lat 与 location_updated_at（受 manual_coord_override 保护）';

DROP TRIGGER IF EXISTS trg_field_mappings_updated_at ON field_mappings;
CREATE TRIGGER trg_field_mappings_updated_at
BEFORE UPDATE ON field_mappings
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- =============================================================================
-- 3. 控制指令审计、异常报文滑动恢复日志、无代码 UI 布局与 RBAC 站点隔离表
-- =============================================================================

-- 3.1 远程控制指令与回执状态机审计表 (command_logs)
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
                      CHECK (receipt_status IN (
                          'pending',
                          'applied_confirmed',
                          'verified_readback',
                          'unknown_or_timeout',
                          'rejected_offline',
                          'stale_discarded'
                      )),
    receipt_label     VARCHAR(64)  NOT NULL DEFAULT '待确认',
    retry_count       INT          NOT NULL DEFAULT 0,
    issued_by         VARCHAR(64)  NOT NULL DEFAULT 'admin',
    issued_at         TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    confirmed_at      TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_command_logs_device_issued ON command_logs(device_addr, issued_at DESC);
CREATE INDEX IF NOT EXISTS idx_command_logs_device_seq    ON command_logs(device_addr, seq_id);
CREATE INDEX IF NOT EXISTS idx_command_logs_status        ON command_logs(receipt_status, issued_at DESC);

COMMENT ON TABLE  command_logs IS '远程下发指令与回执闭环审计表（区分 14+4N 同号已生效、10+4N 回读已核对、离线禁控与超时未知）';
COMMENT ON COLUMN command_logs.seq_id IS '14+4N 递增非零请求号(1..65535)，重试复用同号；10+4N 固定为 0';

-- 3.2 坏帧/错CRC/越界帧长 1 字节滑动恢复审计日志表 (frame_anomaly_logs)
CREATE TABLE IF NOT EXISTS frame_anomaly_logs (
    id           BIGSERIAL PRIMARY KEY,
    occurred_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    source_addr  VARCHAR(64) NOT NULL DEFAULT '',
    transport    VARCHAR(16) NOT NULL DEFAULT 'tcp'
                 CHECK (transport IN ('tcp', 'udp')),
    reason       VARCHAR(64) NOT NULL,
    raw_hex      TEXT        NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS idx_frame_anomaly_occurred ON frame_anomaly_logs(occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_frame_anomaly_reason   ON frame_anomaly_logs(reason, occurred_at DESC);

COMMENT ON TABLE frame_anomaly_logs IS '异常报文滑动重同步日志表（记录 bad_length / crc_mismatch / tail_mismatch / duplicate_udp / stale_seq_receipt 等）';

-- 3.3 双模式无代码界面布局存储表 (ui_layouts: 模式A网格积木 & 模式B自由画布组态)
CREATE TABLE IF NOT EXISTS ui_layouts (
    id           BIGSERIAL PRIMARY KEY,
    layout_key   VARCHAR(64)  NOT NULL UNIQUE,
    mode         VARCHAR(32)  NOT NULL DEFAULT 'grid'
                 CHECK (mode IN ('grid', 'scada', 'canvas', 'gis')),
    title        VARCHAR(128) NOT NULL,
    config_json  JSONB        NOT NULL DEFAULT '{}'::jsonb,
    updated_at   TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE ui_layouts IS '局部3双模式无代码页面配置表（grid=响应式网格积木，scada/canvas=工业组态自由画布）';

DROP TRIGGER IF EXISTS trg_ui_layouts_updated_at ON ui_layouts;
CREATE TRIGGER trg_ui_layouts_updated_at
BEFORE UPDATE ON ui_layouts
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 3.4 平台用户账号表 (users)
CREATE TABLE IF NOT EXISTS users (
    id             BIGSERIAL PRIMARY KEY,
    account        VARCHAR(64)  NOT NULL UNIQUE,
    display_name   VARCHAR(128) NOT NULL,
    role           VARCHAR(32)  NOT NULL,
    password_hash  VARCHAR(255) NOT NULL DEFAULT '',
    is_active      BOOLEAN      NOT NULL DEFAULT TRUE,
    created_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE users IS '平台操作账号表（预置 admin / operator_site_a / operator_site_b）';

DROP TRIGGER IF EXISTS trg_users_updated_at ON users;
CREATE TRIGGER trg_users_updated_at
BEFORE UPDATE ON users
FOR EACH ROW EXECUTE FUNCTION tg_set_updated_at();

-- 3.5 账号站点分组数据权限映射表 (site_permissions)
CREATE TABLE IF NOT EXISTS site_permissions (
    id                  BIGSERIAL PRIMARY KEY,
    account             VARCHAR(64) NOT NULL REFERENCES users(account) ON DELETE CASCADE,
    role                VARCHAR(32) NOT NULL,
    allowed_site_group  VARCHAR(32) NOT NULL,
    can_control         BOOLEAN     NOT NULL DEFAULT TRUE,
    can_edit_nocode     BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_site_permissions_acc_group UNIQUE (account, allowed_site_group)
);

CREATE INDEX IF NOT EXISTS idx_site_permissions_account ON site_permissions(account);

COMMENT ON TABLE  site_permissions IS '站点分组级 RBAC 数据隔离授权表（ALL/* 代表全局站点，SITE_GROUP_A / SITE_GROUP_B 代表对应片区）';
COMMENT ON COLUMN site_permissions.allowed_site_group IS '允许访问的站点组标识：ALL 或具体 site_group（如 SITE_GROUP_A、SITE_GROUP_B）';
