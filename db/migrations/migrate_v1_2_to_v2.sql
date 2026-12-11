-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0.1)
-- db/migrations/migrate_v1_2_to_v2.sql — v1.2 存量 PostgreSQL 16 数据卷原位无损升级脚本
--
-- 设计原则:
--   1. 100% 幂等 (可重复执行) 且零业务数据丢失：保留全部现有 projects / sites / terminals /
--      maintenance_records / telemetry_records / command_logs / frame_anomaly_logs / ui_layouts
--      及用户自定义无代码表 (biz_*)。
--   2. 自动完成以下结构与安全演进:
--      - 创建/收敛 4 个非超管 NOBYPASSRLS 角色 (支持 -v 环境变量驱动口令)
--      - 将 v1.2 public.users / site_permissions 无损迁移至 public.iot_users / iot_site_permissions
--        （并释放 public.users 给 NocoBase，旧表改名留档为 legacy_v1_2_*_backup）
--      - 将 telemetry_records.alarm_code 等可选字段改为可空 NULL，补齐 record_uid 幂等唯一键
--      - 补齐 command_logs.site_id / session_id 与完整 V2.0.1 回执状态校验
--      - 全量移交表/分区/序列/函数归属至 iot_migrator，收回 nocobase_user 对敏感认证/审计表权限
--      - 对 projects/sites/terminals/maintenance_records/telemetry_records(含子分区)/command_logs/
--        自定义业务表统一开启 ENABLE + FORCE ROW LEVEL SECURITY，app_current_account() 默认 '' 拒绝
--      - 升级协议模板控制槽位元数据 (controlWidget/min/max/enumLabels)
--      - 最后置 iot_schema_meta(schema_version='2.0.1', init_complete=TRUE)
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

\if :{?iot_migrator_pwd}
SELECT set_config('iot.explicit_migrator_pwd', '1', false);
SELECT set_config('iot.init_migrator_pwd', :'iot_migrator_pwd', false);
\else
SELECT set_config('iot.explicit_migrator_pwd', '0', false);
SELECT set_config('iot.init_migrator_pwd', 'iot_migrator_2026', false);
\endif

\if :{?iot_ingestor_pwd}
SELECT set_config('iot.explicit_ingestor_pwd', '1', false);
SELECT set_config('iot.init_ingestor_pwd', :'iot_ingestor_pwd', false);
\else
SELECT set_config('iot.explicit_ingestor_pwd', '0', false);
SELECT set_config('iot.init_ingestor_pwd', 'iot_ingestor_2026', false);
\endif

\if :{?iot_app_pwd}
SELECT set_config('iot.explicit_app_pwd', '1', false);
SELECT set_config('iot.init_app_pwd', :'iot_app_pwd', false);
\else
SELECT set_config('iot.explicit_app_pwd', '0', false);
SELECT set_config('iot.init_app_pwd', 'iot_app_2026', false);
\endif

\if :{?nocobase_pwd}
SELECT set_config('iot.explicit_nocobase_pwd', '1', false);
SELECT set_config('iot.init_nocobase_pwd', :'nocobase_pwd', false);
\else
SELECT set_config('iot.explicit_nocobase_pwd', '0', false);
SELECT set_config('iot.init_nocobase_pwd', 'nocobase_2026', false);
\endif

-- =============================================================================
-- 1. 创建或收敛四类最小权限角色 (NOSUPERUSER NOBYPASSRLS)
-- =============================================================================

DO $$
DECLARE
    v_role     TEXT;
    v_pwd      TEXT;
    v_explicit TEXT;
BEGIN
    FOREACH v_role IN ARRAY ARRAY['iot_migrator', 'iot_ingestor', 'iot_app', 'nocobase_user'] LOOP
        v_pwd := CASE v_role
            WHEN 'iot_migrator'  THEN current_setting('iot.init_migrator_pwd')
            WHEN 'iot_ingestor'  THEN current_setting('iot.init_ingestor_pwd')
            WHEN 'iot_app'       THEN current_setting('iot.init_app_pwd')
            WHEN 'nocobase_user' THEN current_setting('iot.init_nocobase_pwd')
        END;
        v_explicit := CASE v_role
            WHEN 'iot_migrator'  THEN current_setting('iot.explicit_migrator_pwd')
            WHEN 'iot_ingestor'  THEN current_setting('iot.explicit_ingestor_pwd')
            WHEN 'iot_app'       THEN current_setting('iot.explicit_app_pwd')
            WHEN 'nocobase_user' THEN current_setting('iot.explicit_nocobase_pwd')
        END;

        IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = v_role) THEN
            EXECUTE format(
                'CREATE ROLE %I WITH LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role, v_pwd
            );
        ELSIF v_explicit = '1' THEN
            EXECUTE format(
                'ALTER ROLE %I WITH LOGIN PASSWORD %L NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role, v_pwd
            );
        ELSE
            EXECUTE format(
                'ALTER ROLE %I WITH LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS',
                v_role
            );
        END IF;
    END LOOP;

    EXECUTE format(
        'GRANT CONNECT, TEMPORARY ON DATABASE %I TO iot_migrator, iot_ingestor, iot_app, nocobase_user',
        current_database()
    );
END;
$$;

REVOKE CREATE ON SCHEMA public FROM PUBLIC;
GRANT USAGE, CREATE ON SCHEMA public TO iot_migrator, nocobase_user;
GRANT USAGE ON SCHEMA public TO iot_ingestor, iot_app;

ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO iot_app, iot_ingestor, nocobase_user;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT USAGE, SELECT, UPDATE ON SEQUENCES TO iot_app, iot_ingestor, nocobase_user;
ALTER DEFAULT PRIVILEGES FOR ROLE iot_migrator IN SCHEMA public
    GRANT EXECUTE ON FUNCTIONS TO iot_app, iot_ingestor, nocobase_user;

-- =============================================================================
-- 2. 创建哨兵表 iot_schema_meta（升级期间标记 init_complete = FALSE）
-- =============================================================================

CREATE TABLE IF NOT EXISTS public.iot_schema_meta (
    id              INT         PRIMARY KEY CHECK (id = 1),
    schema_version  VARCHAR(16) NOT NULL DEFAULT '2.0.1',
    init_complete   BOOLEAN     NOT NULL DEFAULT FALSE,
    completed_at    TIMESTAMPTZ
);

INSERT INTO public.iot_schema_meta (id, schema_version, init_complete, completed_at)
VALUES (1, '2.0.1', FALSE, NULL)
ON CONFLICT (id) DO UPDATE
    SET schema_version = '2.0.1',
        init_complete  = FALSE,
        completed_at   = NULL;

GRANT SELECT ON TABLE public.iot_schema_meta TO PUBLIC;

-- =============================================================================
-- 3. 迁移 v1.2 public.users / site_permissions -> public.iot_users / iot_site_permissions
-- =============================================================================

CREATE TABLE IF NOT EXISTS public.iot_users (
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

CREATE TABLE IF NOT EXISTS public.iot_site_permissions (
    id                  BIGSERIAL PRIMARY KEY,
    account             VARCHAR(64) NOT NULL REFERENCES public.iot_users(account) ON DELETE CASCADE,
    role                VARCHAR(32) NOT NULL,
    allowed_site_group  VARCHAR(32) NOT NULL,
    can_control         BOOLEAN     NOT NULL DEFAULT TRUE,
    can_edit_nocode     BOOLEAN     NOT NULL DEFAULT FALSE,
    created_at          TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT uq_iot_site_permissions_acc_group UNIQUE (account, allowed_site_group)
);

CREATE INDEX IF NOT EXISTS idx_iot_site_permissions_account ON public.iot_site_permissions(account);

DO $$
DECLARE
    v_has_legacy_users BOOLEAN;
    v_has_legacy_perms BOOLEAN;
BEGIN
    -- 仅当 public.users 含有 v1.2 平台列 account 时识别为旧版 IoT 用户表（绝不误动 NocoBase 自有 users 表）
    SELECT EXISTS (
        SELECT 1 FROM information_schema.columns
        WHERE table_schema = 'public' AND table_name = 'users' AND column_name = 'account'
    ) INTO v_has_legacy_users;

    IF v_has_legacy_users THEN
        INSERT INTO public.iot_users (account, display_name, role, password_hash, is_active, created_at, updated_at)
        SELECT
            u.account,
            CASE u.account
                WHEN 'admin'           THEN '全局系统管理员'
                WHEN 'operator_site_a' THEN '一区站点运维专员'
                WHEN 'operator_site_b' THEN '二区站点运维专员'
                ELSE u.display_name
            END,
            u.role,
            CASE
                WHEN u.password_hash LIKE 'pbkdf2_sha256$%' THEN u.password_hash
                WHEN u.account = 'admin'           THEN 'pbkdf2_sha256$120000$73616c745f696f745f61646d696e5f31$d9b2ac48d7a3af1abadb326a22af9fdec54d0bd1e755d3192a04af8adda49ce9'
                WHEN u.account = 'operator_site_a' THEN 'pbkdf2_sha256$120000$73616c745f696f745f73697465615f32$c3a37213d050cd27c5c470656dc6897b67831ea0c86f90e81aacfcb07e28cd1b'
                WHEN u.account = 'operator_site_b' THEN 'pbkdf2_sha256$120000$73616c745f696f745f73697465625f33$86c43461ea06d81242aeca3bd0776ff927c805bea0feffb02465736434909bd6'
                ELSE 'pbkdf2_sha256$120000$73616c745f696f745f61646d696e5f31$d9b2ac48d7a3af1abadb326a22af9fdec54d0bd1e755d3192a04af8adda49ce9'
            END,
            u.is_active,
            COALESCE(u.created_at, NOW()),
            COALESCE(u.updated_at, NOW())
        FROM public.users u
        WHERE u.account ~ '^[a-z][a-z0-9_]{2,62}$'
        ON CONFLICT (account) DO UPDATE
            SET display_name  = EXCLUDED.display_name,
                role          = EXCLUDED.role,
                password_hash = CASE
                    WHEN public.iot_users.password_hash LIKE 'pbkdf2_sha256$%' THEN public.iot_users.password_hash
                    ELSE EXCLUDED.password_hash
                END,
                is_active     = EXCLUDED.is_active;
    END IF;

    SELECT EXISTS (
        SELECT 1 FROM information_schema.tables
        WHERE table_schema = 'public' AND table_name = 'site_permissions' AND table_type = 'BASE TABLE'
    ) INTO v_has_legacy_perms;

    IF v_has_legacy_perms THEN
        INSERT INTO public.iot_site_permissions (account, role, allowed_site_group, can_control, can_edit_nocode, created_at)
        SELECT sp.account, sp.role, sp.allowed_site_group, sp.can_control, sp.can_edit_nocode, COALESCE(sp.created_at, NOW())
        FROM public.site_permissions sp
        JOIN public.iot_users iu ON iu.account = sp.account
        ON CONFLICT (account, allowed_site_group) DO UPDATE
            SET role            = EXCLUDED.role,
                can_control     = EXCLUDED.can_control,
                can_edit_nocode = EXCLUDED.can_edit_nocode;

        IF to_regclass('public.legacy_v1_2_site_permissions_backup') IS NULL THEN
            ALTER TABLE public.site_permissions RENAME TO legacy_v1_2_site_permissions_backup;
        END IF;
    END IF;

    -- 迁移完成后重命名旧版 public.users，彻底消除与 NocoBase public.users 冲突
    IF v_has_legacy_users AND to_regclass('public.legacy_v1_2_users_backup') IS NULL THEN
        ALTER TABLE public.users RENAME TO legacy_v1_2_users_backup;
    END IF;
END;
$$;

-- 确保至少存在三类基准账号（若从极简库升级时自动补齐）
INSERT INTO public.iot_users (account, display_name, role, password_hash, is_active)
VALUES
    ('admin',           '全局系统管理员',   'global_admin',    'pbkdf2_sha256$120000$73616c745f696f745f61646d696e5f31$d9b2ac48d7a3af1abadb326a22af9fdec54d0bd1e755d3192a04af8adda49ce9', TRUE),
    ('operator_site_a', '一区站点运维专员', 'site_a_operator', 'pbkdf2_sha256$120000$73616c745f696f745f73697465615f32$c3a37213d050cd27c5c470656dc6897b67831ea0c86f90e81aacfcb07e28cd1b', TRUE),
    ('operator_site_b', '二区站点运维专员', 'site_b_operator', 'pbkdf2_sha256$120000$73616c745f696f745f73697465625f33$86c43461ea06d81242aeca3bd0776ff927c805bea0feffb02465736434909bd6', TRUE)
ON CONFLICT (account) DO NOTHING;

INSERT INTO public.iot_site_permissions (account, role, allowed_site_group, can_control, can_edit_nocode)
VALUES
    ('admin',           'global_admin',    'ALL',          TRUE, TRUE),
    ('operator_site_a', 'site_a_operator', 'SITE_GROUP_A', TRUE, FALSE),
    ('operator_site_b', 'site_b_operator', 'SITE_GROUP_B', TRUE, FALSE)
ON CONFLICT (account, allowed_site_group) DO NOTHING;

-- =============================================================================
-- 4. 原位升级核心表列定义、可空性、幂等 record_uid 与 0xXXXX 规范地址
-- =============================================================================

ALTER TABLE public.protocol_templates
    ADD COLUMN IF NOT EXISTS spec_status VARCHAR(64) NOT NULL DEFAULT 'pending_board_lock';

-- 4.1 telemetry_records: 解除 alarm_code NOT NULL 陷阱 (#9)，补齐 record_uid 幂等键 (#12) 与分页索引 (#13)
ALTER TABLE public.telemetry_records
    ALTER COLUMN alarm_code   DROP NOT NULL,
    ALTER COLUMN alarm_code   DROP DEFAULT,
    ALTER COLUMN pump_running DROP NOT NULL,
    ALTER COLUMN temperature  DROP NOT NULL,
    ALTER COLUMN pressure     DROP NOT NULL,
    ALTER COLUMN flow_rate    DROP NOT NULL,
    ALTER COLUMN voltage      DROP NOT NULL,
    ALTER COLUMN lon          DROP NOT NULL,
    ALTER COLUMN lat          DROP NOT NULL,
    ADD COLUMN IF NOT EXISTS record_uid VARCHAR(64);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.telemetry_records'::regclass
          AND conname = 'uq_telemetry_record_uid'
    ) THEN
        ALTER TABLE public.telemetry_records
            ADD CONSTRAINT uq_telemetry_record_uid UNIQUE (record_uid, recorded_at);
    END IF;
END;
$$;

CREATE INDEX IF NOT EXISTS idx_telemetry_recorded_id_desc
    ON public.telemetry_records (recorded_at DESC, id DESC);

-- 4.2 frame_anomaly_logs: 补齐 record_uid 幂等唯一键 (#12)
ALTER TABLE public.frame_anomaly_logs
    ADD COLUMN IF NOT EXISTS record_uid VARCHAR(64);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_constraint
        WHERE conrelid = 'public.frame_anomaly_logs'::regclass
          AND conname = 'uq_frame_anomaly_record_uid'
    ) THEN
        ALTER TABLE public.frame_anomaly_logs
            ADD CONSTRAINT uq_frame_anomaly_record_uid UNIQUE (record_uid);
    END IF;
END;
$$;

-- 4.3 command_logs: 补齐 site_id / session_id 与完整 V2.0.1 回执状态集 (#3, #4, #5)
ALTER TABLE public.command_logs
    ADD COLUMN IF NOT EXISTS site_id    BIGINT      REFERENCES public.sites(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS session_id VARCHAR(64) NOT NULL DEFAULT '';

DO $$
DECLARE
    v_con RECORD;
BEGIN
    FOR v_con IN
        SELECT conname
        FROM pg_constraint
        WHERE conrelid = 'public.command_logs'::regclass
          AND contype = 'c'
          AND pg_get_constraintdef(oid) ILIKE '%receipt_status%'
    LOOP
        EXECUTE format('ALTER TABLE public.command_logs DROP CONSTRAINT %I', v_con.conname);
    END LOOP;

    ALTER TABLE public.command_logs
        ADD CONSTRAINT command_logs_receipt_status_check
        CHECK (receipt_status ~ '^[a-z][a-z0-9_]{1,31}$');
END;
$$;

CREATE INDEX IF NOT EXISTS idx_command_logs_site_issued
    ON public.command_logs(site_id, issued_at DESC, id DESC);

-- 规范化存量 4 位裸十六进制设备地址 ('0101' -> '0x0101')，避免与 V2.0.1 网关报文重复建设备
UPDATE public.terminals t
SET device_addr = '0x' || upper(lpad(t.device_addr, 4, '0'))
WHERE t.device_addr ~ '^[0-9a-fA-F]{1,4}$'
  AND NOT EXISTS (
      SELECT 1 FROM public.terminals t2
      WHERE t2.device_addr = '0x' || upper(lpad(t.device_addr, 4, '0'))
  );

UPDATE public.telemetry_records
SET device_addr = '0x' || upper(lpad(device_addr, 4, '0'))
WHERE device_addr ~ '^[0-9a-fA-F]{1,4}$';

UPDATE public.command_logs
SET device_addr = '0x' || upper(lpad(device_addr, 4, '0'))
WHERE device_addr ~ '^[0-9a-fA-F]{1,4}$';

-- 回填存量 command_logs.site_id
UPDATE public.command_logs cl
SET site_id = t.site_id
FROM public.terminals t
WHERE cl.site_id IS NULL
  AND lower(regexp_replace(t.device_addr, '^0x', '', 'i'))
    = lower(regexp_replace(cl.device_addr, '^0x', '', 'i'));

-- 4.4 升级所有自定义无代码业务表补齐 record_uid 幂等列与 180 天组合策略
DO $$
DECLARE
    v_tbl RECORD;
BEGIN
    UPDATE public.nocode_tables
    SET storage_policy = jsonb_set(
        jsonb_set(storage_policy, '{retention_days}', '180'::jsonb, true),
        '{on_change_enabled}', 'true'::jsonb, true
    )
    WHERE table_name = 'telemetry_records'
      AND COALESCE((storage_policy->>'retention_days')::INT, 0) < 180;

    FOR v_tbl IN
        SELECT table_name FROM public.nocode_tables WHERE is_system = FALSE
    LOOP
        IF to_regclass(format('public.%I', v_tbl.table_name)) IS NOT NULL THEN
            EXECUTE format('ALTER TABLE public.%I ADD COLUMN IF NOT EXISTS record_uid VARCHAR(64)', v_tbl.table_name);
            IF NOT EXISTS (
                SELECT 1 FROM pg_constraint
                WHERE conrelid = format('public.%I', v_tbl.table_name)::regclass
                  AND contype = 'u'
                  AND conname = left('uq_' || v_tbl.table_name || '_record_uid', 63)
            ) THEN
                EXECUTE format(
                    'ALTER TABLE public.%I ADD CONSTRAINT %I UNIQUE (record_uid)',
                    v_tbl.table_name,
                    left('uq_' || v_tbl.table_name || '_record_uid', 63)
                );
            END IF;
        END IF;
    END LOOP;
END;
$$;

-- 4.5 将 v1.2 旧版默认模板升级至 V2.0.1 黄金槽位定义（完整保留用户新建自定义模板）
UPDATE public.protocol_templates
SET commands = '[
      {
        "cmdHex": "0x0001",
        "name": "综合遥测含经纬度上报 (8槽/46B)",
        "direction": "up",
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 8, "slotCount": 8, "expectedN": 8,
        "slots": [
          {"slotIndex": 0, "fieldKey": "temperature",  "key": "temperature",  "label": "温度",         "name": "温度",         "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°C",   "gpsRole": "none"},
          {"slotIndex": 1, "fieldKey": "pressure",     "key": "pressure",     "label": "出水压力",     "name": "出水压力",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa",  "gpsRole": "none"},
          {"slotIndex": 2, "fieldKey": "flow_rate",    "key": "flow_rate",    "label": "瞬时流量",     "name": "瞬时流量",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "m³/h", "gpsRole": "none"},
          {"slotIndex": 3, "fieldKey": "voltage",      "key": "voltage",      "label": "供电电压",     "name": "供电电压",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "V",    "gpsRole": "none"},
          {"slotIndex": 4, "fieldKey": "pump_running", "key": "pump_running", "label": "水泵运行状态", "name": "水泵运行状态", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",     "gpsRole": "none"},
          {"slotIndex": 5, "fieldKey": "alarm_code",   "key": "alarm_code",   "label": "告警状态码",   "name": "告警状态码",   "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",     "gpsRole": "none"},
          {"slotIndex": 6, "fieldKey": "lon",          "key": "lon",          "label": "WGS84经度",    "name": "WGS84经度",    "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°E",   "gpsRole": "lon", "gpsFormat": "float_deg", "coordSystem": "WGS84"},
          {"slotIndex": 7, "fieldKey": "lat",          "key": "lat",          "label": "WGS84纬度",    "name": "WGS84纬度",    "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°N",   "gpsRole": "lat", "gpsFormat": "float_deg", "coordSystem": "WGS84"}
        ],
        "fields": [
          {"slotIndex": 0, "fieldKey": "temperature",  "key": "temperature",  "label": "温度",         "name": "温度",         "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°C",   "gpsRole": "none"},
          {"slotIndex": 1, "fieldKey": "pressure",     "key": "pressure",     "label": "出水压力",     "name": "出水压力",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa",  "gpsRole": "none"},
          {"slotIndex": 2, "fieldKey": "flow_rate",    "key": "flow_rate",    "label": "瞬时流量",     "name": "瞬时流量",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "m³/h", "gpsRole": "none"},
          {"slotIndex": 3, "fieldKey": "voltage",      "key": "voltage",      "label": "供电电压",     "name": "供电电压",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "V",    "gpsRole": "none"},
          {"slotIndex": 4, "fieldKey": "pump_running", "key": "pump_running", "label": "水泵运行状态", "name": "水泵运行状态", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",     "gpsRole": "none"},
          {"slotIndex": 5, "fieldKey": "alarm_code",   "key": "alarm_code",   "label": "告警状态码",   "name": "告警状态码",   "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",     "gpsRole": "none"},
          {"slotIndex": 6, "fieldKey": "lon",          "key": "lon",          "label": "WGS84经度",    "name": "WGS84经度",    "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°E",   "gpsRole": "lon", "gpsFormat": "float_deg", "coordSystem": "WGS84"},
          {"slotIndex": 7, "fieldKey": "lat",          "key": "lat",          "label": "WGS84纬度",    "name": "WGS84纬度",    "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°N",   "gpsRole": "lat", "gpsFormat": "float_deg", "coordSystem": "WGS84"}
        ]
      },
      {
        "cmdHex": "0x0101",
        "name": "远程启停与目标压力组合控制下发 (2槽/22B)",
        "direction": "down",
        "pairedAckCmdHex": "0x8101",
        "capabilities": ["pump_switch", "set_pressure"],
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 2, "slotCount": 2, "expectedN": 2,
        "slots": [
          {"slotIndex": 0, "fieldKey": "pump_switch",     "key": "pump_switch",     "label": "水泵启停状态", "name": "水泵启停状态", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",    "controlWidget": "switch", "controlKind": "switch", "min": 0,    "max": 1,   "enumLabels": {"0": "停机", "1": "启动"}},
          {"slotIndex": 1, "fieldKey": "target_pressure", "key": "target_pressure", "label": "目标压力设定", "name": "目标压力设定", "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa", "controlWidget": "number", "controlKind": "number", "min": 0.05, "max": 2.5, "tolerance": 0.02}
        ],
        "fields": [
          {"slotIndex": 0, "fieldKey": "pump_switch",     "key": "pump_switch",     "label": "水泵启停状态", "name": "水泵启停状态", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",    "controlWidget": "switch", "controlKind": "switch", "min": 0,    "max": 1,   "enumLabels": {"0": "停机", "1": "启动"}},
          {"slotIndex": 1, "fieldKey": "target_pressure", "key": "target_pressure", "label": "目标压力设定", "name": "目标压力设定", "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa", "controlWidget": "number", "controlKind": "number", "min": 0.05, "max": 2.5, "tolerance": 0.02}
        ]
      },
      {
        "cmdHex": "0x8101",
        "name": "同会话同SeqID执行回执帧 (2槽/22B)",
        "direction": "ack",
        "pairedDownCmdHex": "0x0101",
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 2, "slotCount": 2, "expectedN": 2,
        "slots": [
          {"slotIndex": 0, "fieldKey": "exec_code",        "key": "exec_code",        "label": "执行结果码(1=成功)", "name": "执行结果码(1=成功)", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",    "successValue": 1},
          {"slotIndex": 1, "fieldKey": "applied_pressure", "key": "applied_pressure", "label": "实际回读压力",       "name": "实际回读压力",       "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa", "tolerance": 0.02}
        ],
        "fields": [
          {"slotIndex": 0, "fieldKey": "exec_code",        "key": "exec_code",        "label": "执行结果码(1=成功)", "name": "执行结果码(1=成功)", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",    "successValue": 1},
          {"slotIndex": 1, "fieldKey": "applied_pressure", "key": "applied_pressure", "label": "实际回读压力",       "name": "实际回读压力",       "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa", "tolerance": 0.02}
        ]
      }
    ]'::jsonb,
    spec_status = 'pending_board_lock'
WHERE id = 'tpl-14n-default';

UPDATE public.protocol_templates
SET commands = '[
      {
        "cmdHex": "0x0002",
        "name": "存量设备常规遥测上报 (4槽/26B·无告警无GPS)",
        "direction": "up",
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 4, "slotCount": 4, "expectedN": 4,
        "slots": [
          {"slotIndex": 0, "fieldKey": "temperature",  "key": "temperature",  "label": "机柜温度",     "name": "机柜温度",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°C",  "gpsRole": "none"},
          {"slotIndex": 1, "fieldKey": "pressure",     "key": "pressure",     "label": "管网压力",     "name": "管网压力",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa", "gpsRole": "none"},
          {"slotIndex": 2, "fieldKey": "voltage",      "key": "voltage",      "label": "供电电压",     "name": "供电电压",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "V",   "gpsRole": "none"},
          {"slotIndex": 3, "fieldKey": "pump_running", "key": "pump_running", "label": "水泵运行状态", "name": "水泵运行状态", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",    "gpsRole": "none"}
        ],
        "fields": [
          {"slotIndex": 0, "fieldKey": "temperature",  "key": "temperature",  "label": "机柜温度",     "name": "机柜温度",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°C",  "gpsRole": "none"},
          {"slotIndex": 1, "fieldKey": "pressure",     "key": "pressure",     "label": "管网压力",     "name": "管网压力",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa", "gpsRole": "none"},
          {"slotIndex": 2, "fieldKey": "voltage",      "key": "voltage",      "label": "供电电压",     "name": "供电电压",     "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "V",   "gpsRole": "none"},
          {"slotIndex": 3, "fieldKey": "pump_running", "key": "pump_running", "label": "水泵运行状态", "name": "水泵运行状态", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",    "gpsRole": "none"}
        ]
      },
      {
        "cmdHex": "0x0003",
        "name": "存量设备单状态快速上报 (1槽/14B)",
        "direction": "up",
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 1, "slotCount": 1, "expectedN": 1,
        "slots": [
          {"slotIndex": 0, "fieldKey": "pump_running", "key": "pump_running", "label": "水泵运行状态", "name": "水泵运行状态", "dataType": "uint32", "scale": 1.0, "offset": 0.0, "unit": "", "gpsRole": "none"}
        ],
        "fields": [
          {"slotIndex": 0, "fieldKey": "pump_running", "key": "pump_running", "label": "水泵运行状态", "name": "水泵运行状态", "dataType": "uint32", "scale": 1.0, "offset": 0.0, "unit": "", "gpsRole": "none"}
        ]
      },
      {
        "cmdHex": "0x0102",
        "name": "存量设备继电器启停控制 (1槽/14B·不支持设压)",
        "direction": "down",
        "capabilities": ["pump_switch"],
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 1, "slotCount": 1, "expectedN": 1,
        "slots": [
          {"slotIndex": 0, "fieldKey": "pump_switch", "key": "pump_switch", "label": "水泵启停状态", "name": "水泵启停状态", "dataType": "uint32", "scale": 1.0, "offset": 0.0, "unit": "", "controlWidget": "switch", "controlKind": "switch", "min": 0, "max": 1, "enumLabels": {"0": "停机", "1": "启动"}}
        ],
        "fields": [
          {"slotIndex": 0, "fieldKey": "pump_switch", "key": "pump_switch", "label": "水泵启停状态", "name": "水泵启停状态", "dataType": "uint32", "scale": 1.0, "offset": 0.0, "unit": "", "controlWidget": "switch", "controlKind": "switch", "min": 0, "max": 1, "enumLabels": {"0": "停机", "1": "启动"}}
        ]
      }
    ]'::jsonb,
    spec_status = 'pending_board_lock'
WHERE id = 'tpl-10n-legacy';

-- =============================================================================
-- 5. 清理 v1.2 旧视图与 1 参函数重载，全量移交表/分区/序列归属至 iot_migrator
-- =============================================================================

DROP VIEW IF EXISTS
    public.v_terminal_full_ledger,
    public.v_site_kpi_summary,
    public.v_scoped_sites,
    public.v_scoped_terminals,
    public.v_scoped_maintenance_records,
    public.v_scoped_telemetry_records
CASCADE;

DROP FUNCTION IF EXISTS public.prune_expired_telemetry_partitions(INT);

-- 清理 v1.2 旧策略名，避免残留旧版宽松策略
DROP POLICY IF EXISTS rls_sites_isolation       ON public.sites;
DROP POLICY IF EXISTS rls_terminals_isolation   ON public.terminals;
DROP POLICY IF EXISTS rls_maintenance_isolation ON public.maintenance_records;
DROP POLICY IF EXISTS rls_telemetry_isolation   ON public.telemetry_records;

DO $$
DECLARE
    v_tbl TEXT;
    v_rec RECORD;
BEGIN
    FOREACH v_tbl IN ARRAY ARRAY[
        'iot_schema_meta', 'projects', 'sites', 'protocol_templates', 'terminals',
        'maintenance_records', 'nocode_tables', 'nocode_columns', 'field_mappings',
        'command_logs', 'frame_anomaly_logs', 'ui_layouts',
        'iot_users', 'iot_site_permissions', 'telemetry_records'
    ] LOOP
        IF to_regclass(format('public.%I', v_tbl)) IS NOT NULL THEN
            EXECUTE format('ALTER TABLE public.%I OWNER TO iot_migrator', v_tbl);
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor, nocobase_user', v_tbl);
        END IF;
    END LOOP;

    -- 移交全部 telemetry_records 子分区归属与授权
    FOR v_rec IN
        SELECT c.relname AS part_name
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        JOIN pg_class p ON p.oid = i.inhparent
        WHERE p.relname = 'telemetry_records'
    LOOP
        EXECUTE format('ALTER TABLE public.%I OWNER TO iot_migrator', v_rec.part_name);
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor, nocobase_user', v_rec.part_name);
    END LOOP;

    -- 移交全部自定义无代码业务表归属与授权
    FOR v_rec IN
        SELECT table_name FROM public.nocode_tables WHERE is_system = FALSE
    LOOP
        IF to_regclass(format('public.%I', v_rec.table_name)) IS NOT NULL THEN
            EXECUTE format('ALTER TABLE public.%I OWNER TO iot_migrator', v_rec.table_name);
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor, nocobase_user', v_rec.table_name);
        END IF;
    END LOOP;

    -- 仅对已归属 iot_migrator 的平台序列执行授权（表 OWNER 变更已自动级联移交其关联 BIGSERIAL 序列，
    -- 且绝不触碰 legacy_v1_2_*_backup 或 NocoBase 自有序列）
    FOR v_rec IN
        SELECT sequencename
        FROM pg_sequences
        WHERE schemaname = 'public'
          AND sequenceowner = 'iot_migrator'
    LOOP
        EXECUTE format('GRANT USAGE, SELECT, UPDATE ON SEQUENCE public.%I TO iot_app, iot_ingestor, nocobase_user', v_rec.sequencename);
    END LOOP;

    -- 若存在迁移留档的旧用户表，禁止 nocobase_user 访问旧表
    IF to_regclass('public.legacy_v1_2_users_backup') IS NOT NULL THEN
        REVOKE ALL ON TABLE public.legacy_v1_2_users_backup FROM nocobase_user, iot_app;
    END IF;
    IF to_regclass('public.legacy_v1_2_site_permissions_backup') IS NOT NULL THEN
        REVOKE ALL ON TABLE public.legacy_v1_2_site_permissions_backup FROM nocobase_user, iot_app;
    END IF;

    -- 移交已有桥接/分区函数归属至 iot_migrator，确保 SET ROLE iot_migrator 下可 CREATE OR REPLACE
    FOR v_rec IN
        SELECT p.oid::regprocedure AS fn_sig
        FROM pg_proc p
        JOIN pg_namespace n ON n.oid = p.pronamespace
        WHERE n.nspname = 'public'
          AND p.proname IN (
              'tg_set_updated_at', 'tg_command_logs_fill_site_id',
              'ensure_telemetry_partitions', 'prune_expired_telemetry_partitions',
              'safe_json_numeric', 'nocode_assert_valid_ident',
              'nocode_normalize_data_type', 'nocode_resolve_pg_type',
              'app_current_account', 'app_set_current_account',
              'app_is_account_allowed_site_group', 'app_can_edit_nocode',
              'app_can_control', 'app_is_site_id_allowed',
              'app_terminal_site_id', 'app_device_addr_site_id',
              'app_allowed_site_groups', 'apply_telemetry_partition_rls',
              'nocode_create_business_table', 'nocode_add_or_update_column',
              'tg_nocode_columns_direct_sync', 'tg_nocode_metadata_notify'
          )
    LOOP
        EXECUTE format('ALTER FUNCTION %s OWNER TO iot_migrator', v_rec.fn_sig);
    END LOOP;
END;
$$;

-- 收回 nocobase_user 对敏感认证/权限/底层审计表的全部权限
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

GRANT SELECT ON TABLE public.iot_schema_meta TO PUBLIC;

-- =============================================================================
-- 6. 以 iot_migrator 安装 V2.0.1 分区维护、桥接函数、FORCE RLS 策略与视图
-- =============================================================================

SET ROLE iot_migrator;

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

DROP TRIGGER IF EXISTS trg_command_logs_fill_site_id ON public.command_logs;
CREATE TRIGGER trg_command_logs_fill_site_id
BEFORE INSERT OR UPDATE OF device_addr, site_id ON public.command_logs
FOR EACH ROW EXECUTE FUNCTION public.tg_command_logs_fill_site_id();

DROP TRIGGER IF EXISTS trg_iot_users_updated_at ON public.iot_users;
CREATE TRIGGER trg_iot_users_updated_at
BEFORE UPDATE ON public.iot_users
FOR EACH ROW EXECUTE FUNCTION public.tg_set_updated_at();

CREATE OR REPLACE FUNCTION safe_json_numeric(p_text TEXT)
RETURNS NUMERIC
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT CASE
        WHEN p_text IS NULL THEN NULL
        WHEN NULLIF(trim(p_text), '') ~ '^[-+]?([0-9]+(\.[0-9]+)?|\.[0-9]+)([eE][-+]?[0-9]+)?$'
            THEN trim(p_text)::NUMERIC
        ELSE NULL
    END;
$$;

CREATE OR REPLACE FUNCTION app_current_account()
RETURNS TEXT
LANGUAGE sql
STABLE
AS $$
    SELECT COALESCE(trim(current_setting('app.current_account', true)), '');
$$;

CREATE OR REPLACE FUNCTION app_set_current_account(p_account TEXT)
RETURNS TEXT
LANGUAGE sql
AS $$
    SELECT set_config('app.current_account', COALESCE(trim(p_account), ''), true);
$$;

CREATE OR REPLACE FUNCTION app_is_account_allowed_site_group(p_account TEXT, p_site_group TEXT)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT CASE
        WHEN COALESCE(trim(p_account), '') = '' THEN FALSE
        ELSE EXISTS (
            SELECT 1
            FROM public.iot_site_permissions sp
            JOIN public.iot_users u ON u.account = sp.account AND u.is_active = TRUE
            WHERE sp.account = trim(p_account)
              AND (sp.allowed_site_group IN ('ALL', '*') OR (p_site_group IS NOT NULL AND sp.allowed_site_group = p_site_group))
        )
    END;
$$;

CREATE OR REPLACE FUNCTION app_can_edit_nocode(p_account TEXT DEFAULT app_current_account())
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT CASE
        WHEN COALESCE(trim(p_account), '') = '' THEN FALSE
        ELSE EXISTS (
            SELECT 1
            FROM public.iot_site_permissions sp
            JOIN public.iot_users u ON u.account = sp.account AND u.is_active = TRUE
            WHERE sp.account = trim(p_account) AND sp.can_edit_nocode = TRUE
        )
    END;
$$;

CREATE OR REPLACE FUNCTION app_can_control(p_account TEXT DEFAULT app_current_account(), p_site_group TEXT DEFAULT NULL)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT CASE
        WHEN COALESCE(trim(p_account), '') = '' THEN FALSE
        ELSE EXISTS (
            SELECT 1
            FROM public.iot_site_permissions sp
            JOIN public.iot_users u ON u.account = sp.account AND u.is_active = TRUE
            WHERE sp.account = trim(p_account)
              AND sp.can_control = TRUE
              AND (sp.allowed_site_group IN ('ALL', '*') OR (p_site_group IS NOT NULL AND sp.allowed_site_group = p_site_group))
        )
    END;
$$;

CREATE OR REPLACE FUNCTION app_is_site_id_allowed(p_account TEXT, p_site_id BIGINT)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT CASE
        WHEN COALESCE(trim(p_account), '') = '' THEN FALSE
        WHEN public.app_is_account_allowed_site_group(p_account, 'ALL') THEN TRUE
        WHEN p_site_id IS NULL THEN FALSE
        ELSE EXISTS (
            SELECT 1 FROM public.sites s
            WHERE s.id = p_site_id AND public.app_is_account_allowed_site_group(p_account, s.site_group)
        )
    END;
$$;

CREATE OR REPLACE FUNCTION app_terminal_site_id(p_terminal_id BIGINT)
RETURNS BIGINT
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT t.site_id FROM public.terminals t WHERE t.id = p_terminal_id LIMIT 1;
$$;

CREATE OR REPLACE FUNCTION app_device_addr_site_id(p_device_addr TEXT)
RETURNS BIGINT
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT t.site_id FROM public.terminals t
    WHERE lower(regexp_replace(t.device_addr, '^0x', '', 'i'))
        = lower(regexp_replace(COALESCE(trim(p_device_addr), ''), '^0x', '', 'i'))
    LIMIT 1;
$$;

CREATE OR REPLACE FUNCTION apply_telemetry_partition_rls(p_part_name TEXT)
RETURNS VOID
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_pol_app TEXT := left('rls_' || p_part_name || '_app', 63);
    v_pol_svc TEXT := left('rls_' || p_part_name || '_svc', 63);
BEGIN
    IF to_regclass(format('public.%I', p_part_name)) IS NULL THEN
        RETURN;
    END IF;
    EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', p_part_name);
    EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', p_part_name);
    EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', v_pol_app, p_part_name);
    EXECUTE format(
        'CREATE POLICY %I ON public.%I FOR ALL USING (public.app_is_site_id_allowed(public.app_current_account(), site_id)) WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), site_id))',
        v_pol_app, p_part_name
    );
    EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', v_pol_svc, p_part_name);
    EXECUTE format(
        'CREATE POLICY %I ON public.%I FOR ALL TO iot_ingestor, nocobase_user, iot_migrator USING (true) WITH CHECK (true)',
        v_pol_svc, p_part_name
    );
END;
$$;

CREATE OR REPLACE FUNCTION ensure_telemetry_partitions(months_ahead INT DEFAULT 6)
RETURNS TABLE (partition_name TEXT, range_start TIMESTAMPTZ, range_end TIMESTAMPTZ, created_new BOOLEAN)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_safe_ahead     INT       := LEAST(GREATEST(COALESCE(months_ahead, 6), 1), 60);
    v_base_month_utc TIMESTAMP := date_trunc('month', NOW() AT TIME ZONE 'UTC');
    v_month_utc      TIMESTAMP;
    v_offset         INT;
    v_start          TIMESTAMPTZ;
    v_end            TIMESTAMPTZ;
    v_part_name      TEXT;
    v_has_overlap    BOOLEAN;
BEGIN
    FOR v_offset IN -3 .. v_safe_ahead LOOP
        v_month_utc := v_base_month_utc + make_interval(months => v_offset);
        v_start     := v_month_utc AT TIME ZONE 'UTC';
        v_end       := (v_month_utc + INTERVAL '1 month') AT TIME ZONE 'UTC';
        v_part_name := format('telemetry_records_y%sm%s', to_char(v_month_utc, 'YYYY'), to_char(v_month_utc, 'MM'));

        IF to_regclass(format('public.%I', v_part_name)) IS NULL THEN
            v_has_overlap := FALSE;
            IF to_regclass('public.telemetry_records_default') IS NOT NULL THEN
                EXECUTE 'LOCK TABLE public.telemetry_records_default IN ACCESS EXCLUSIVE MODE';
                EXECUTE format('SELECT EXISTS (SELECT 1 FROM public.telemetry_records_default WHERE recorded_at >= %L AND recorded_at < %L)', v_start, v_end) INTO v_has_overlap;
            END IF;

            IF v_has_overlap THEN
                CREATE TEMP TABLE _tmp_telemetry_part_move (LIKE public.telemetry_records) ON COMMIT DROP;
                INSERT INTO _tmp_telemetry_part_move SELECT * FROM public.telemetry_records_default WHERE recorded_at >= v_start AND recorded_at < v_end;
                DELETE FROM public.telemetry_records_default WHERE recorded_at >= v_start AND recorded_at < v_end;
                EXECUTE format('CREATE TABLE IF NOT EXISTS public.%I PARTITION OF public.telemetry_records FOR VALUES FROM (%L) TO (%L)', v_part_name, v_start, v_end);
                INSERT INTO public.telemetry_records SELECT * FROM _tmp_telemetry_part_move;
                DROP TABLE _tmp_telemetry_part_move;
            ELSE
                EXECUTE format('CREATE TABLE IF NOT EXISTS public.%I PARTITION OF public.telemetry_records FOR VALUES FROM (%L) TO (%L)', v_part_name, v_start, v_end);
            END IF;

            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor, nocobase_user', v_part_name);
            PERFORM public.apply_telemetry_partition_rls(v_part_name);
            partition_name := v_part_name; range_start := v_start; range_end := v_end; created_new := TRUE;
            RETURN NEXT;
        ELSE
            partition_name := v_part_name; range_start := v_start; range_end := v_end; created_new := FALSE;
            RETURN NEXT;
        END IF;
    END LOOP;

    IF to_regclass('public.telemetry_records_default') IS NULL THEN
        CREATE TABLE IF NOT EXISTS public.telemetry_records_default PARTITION OF public.telemetry_records DEFAULT;
        GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.telemetry_records_default TO iot_app, iot_ingestor, nocobase_user;
        PERFORM public.apply_telemetry_partition_rls('telemetry_records_default');
    END IF;
END;
$$;

CREATE OR REPLACE FUNCTION prune_expired_telemetry_partitions(
    p_retention_days    INT         DEFAULT 180,
    p_min_unreplayed_ts TIMESTAMPTZ DEFAULT NULL
)
RETURNS INT
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_safe_days        INT         := GREATEST(COALESCE(p_retention_days, 180), 7);
    v_retention_cutoff TIMESTAMPTZ := date_trunc('month', (NOW() - make_interval(days => v_safe_days)) AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
    v_wal_cutoff       TIMESTAMPTZ;
    v_effective_cutoff TIMESTAMPTZ := v_retention_cutoff;
    v_rec              RECORD;
    v_ym               TEXT;
    v_part_start_utc   TIMESTAMP;
    v_part_end         TIMESTAMPTZ;
    v_dropped          INT := 0;
BEGIN
    IF p_min_unreplayed_ts IS NOT NULL THEN
        v_wal_cutoff       := date_trunc('month', p_min_unreplayed_ts AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
        v_effective_cutoff := LEAST(v_retention_cutoff, v_wal_cutoff);
    END IF;

    FOR v_rec IN
        SELECT c.relname AS part_name
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        JOIN pg_class p ON p.oid = i.inhparent
        WHERE p.relname = 'telemetry_records'
          AND c.relname ~ '^telemetry_records_y[0-9]{4}m[0-9]{2}$'
    LOOP
        v_ym             := substring(v_rec.part_name FROM '^telemetry_records_y([0-9]{4}m[0-9]{2})$');
        v_part_start_utc := to_date(v_ym, 'YYYY"m"MM')::TIMESTAMP;
        v_part_end       := (v_part_start_utc + INTERVAL '1 month') AT TIME ZONE 'UTC';
        IF v_part_end <= v_effective_cutoff THEN
            EXECUTE format('DROP TABLE IF EXISTS public.%I', v_rec.part_name);
            v_dropped := v_dropped + 1;
        END IF;
    END LOOP;

    RETURN v_dropped;
END;
$$;

-- 开启全量作用域表 ENABLE + FORCE ROW LEVEL SECURITY
ALTER TABLE public.projects            ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.projects            FORCE  ROW LEVEL SECURITY;
ALTER TABLE public.sites               ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.sites               FORCE  ROW LEVEL SECURITY;
ALTER TABLE public.terminals           ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.terminals           FORCE  ROW LEVEL SECURITY;
ALTER TABLE public.maintenance_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.maintenance_records FORCE  ROW LEVEL SECURITY;
ALTER TABLE public.telemetry_records   ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.telemetry_records   FORCE  ROW LEVEL SECURITY;
ALTER TABLE public.command_logs        ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.command_logs        FORCE  ROW LEVEL SECURITY;

DROP POLICY IF EXISTS rls_projects_app_isolation ON public.projects;
CREATE POLICY rls_projects_app_isolation ON public.projects FOR ALL
    USING (
        public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL')
        OR EXISTS (SELECT 1 FROM public.sites s WHERE s.project_id = projects.id AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group))
    )
    WITH CHECK (public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL'));
DROP POLICY IF EXISTS rls_projects_service_access ON public.projects;
CREATE POLICY rls_projects_service_access ON public.projects FOR ALL TO iot_ingestor, nocobase_user, iot_migrator USING (true) WITH CHECK (true);

DROP POLICY IF EXISTS rls_sites_app_isolation ON public.sites;
CREATE POLICY rls_sites_app_isolation ON public.sites FOR ALL
    USING (public.app_is_account_allowed_site_group(public.app_current_account(), site_group))
    WITH CHECK (public.app_is_account_allowed_site_group(public.app_current_account(), site_group));
DROP POLICY IF EXISTS rls_sites_service_access ON public.sites;
CREATE POLICY rls_sites_service_access ON public.sites FOR ALL TO iot_ingestor, nocobase_user, iot_migrator USING (true) WITH CHECK (true);

DROP POLICY IF EXISTS rls_terminals_app_isolation ON public.terminals;
CREATE POLICY rls_terminals_app_isolation ON public.terminals FOR ALL
    USING (public.app_is_site_id_allowed(public.app_current_account(), site_id))
    WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), site_id));
DROP POLICY IF EXISTS rls_terminals_service_access ON public.terminals;
CREATE POLICY rls_terminals_service_access ON public.terminals FOR ALL TO iot_ingestor, nocobase_user, iot_migrator USING (true) WITH CHECK (true);

DROP POLICY IF EXISTS rls_maintenance_app_isolation ON public.maintenance_records;
CREATE POLICY rls_maintenance_app_isolation ON public.maintenance_records FOR ALL
    USING (public.app_is_site_id_allowed(public.app_current_account(), COALESCE(site_id, public.app_terminal_site_id(terminal_id))))
    WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), COALESCE(site_id, public.app_terminal_site_id(terminal_id))));
DROP POLICY IF EXISTS rls_maintenance_service_access ON public.maintenance_records;
CREATE POLICY rls_maintenance_service_access ON public.maintenance_records FOR ALL TO iot_ingestor, nocobase_user, iot_migrator USING (true) WITH CHECK (true);

DROP POLICY IF EXISTS rls_telemetry_app_isolation ON public.telemetry_records;
CREATE POLICY rls_telemetry_app_isolation ON public.telemetry_records FOR ALL
    USING (public.app_is_site_id_allowed(public.app_current_account(), site_id))
    WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), site_id));
DROP POLICY IF EXISTS rls_telemetry_service_access ON public.telemetry_records;
CREATE POLICY rls_telemetry_service_access ON public.telemetry_records FOR ALL TO iot_ingestor, nocobase_user, iot_migrator USING (true) WITH CHECK (true);

DROP POLICY IF EXISTS rls_command_logs_app_isolation ON public.command_logs;
CREATE POLICY rls_command_logs_app_isolation ON public.command_logs FOR ALL
    USING (public.app_is_site_id_allowed(public.app_current_account(), COALESCE(site_id, public.app_device_addr_site_id(device_addr))))
    WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), COALESCE(site_id, public.app_device_addr_site_id(device_addr))));
DROP POLICY IF EXISTS rls_command_logs_service_access ON public.command_logs;
CREATE POLICY rls_command_logs_service_access ON public.command_logs FOR ALL TO iot_ingestor, iot_migrator USING (true) WITH CHECK (true);

-- 对现有全部分区子表及自定义业务表补齐 FORCE RLS
DO $$
DECLARE
    v_rec RECORD;
BEGIN
    FOR v_rec IN
        SELECT c.relname AS part_name
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        JOIN pg_class p ON p.oid = i.inhparent
        WHERE p.relname = 'telemetry_records'
    LOOP
        PERFORM public.apply_telemetry_partition_rls(v_rec.part_name);
    END LOOP;

    FOR v_rec IN
        SELECT table_name FROM public.nocode_tables WHERE is_system = FALSE
    LOOP
        IF to_regclass(format('public.%I', v_rec.table_name)) IS NOT NULL THEN
            PERFORM public.apply_telemetry_partition_rls(v_rec.table_name);
        END IF;
    END LOOP;
END;
$$;

-- 重建 PG16 security_invoker = true 关联视图
CREATE OR REPLACE VIEW v_scoped_sites WITH (security_invoker = true) AS
SELECT s.* FROM public.sites s
WHERE public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group);

CREATE OR REPLACE VIEW v_scoped_terminals WITH (security_invoker = true) AS
SELECT t.* FROM public.terminals t
WHERE public.app_is_site_id_allowed(public.app_current_account(), t.site_id);

CREATE OR REPLACE VIEW v_scoped_maintenance_records WITH (security_invoker = true) AS
SELECT mr.* FROM public.maintenance_records mr
WHERE public.app_is_site_id_allowed(public.app_current_account(), COALESCE(mr.site_id, public.app_terminal_site_id(mr.terminal_id)));

CREATE OR REPLACE VIEW v_scoped_telemetry_records WITH (security_invoker = true) AS
SELECT tr.* FROM public.telemetry_records tr
WHERE public.app_is_site_id_allowed(public.app_current_account(), tr.site_id);

CREATE OR REPLACE VIEW v_terminal_full_ledger WITH (security_invoker = true) AS
SELECT
    t.id AS terminal_id, t.device_addr, t.name AS terminal_name,
    t.protocol_version, t.template_id, pt.name AS template_name,
    p.id AS project_id, p.code AS project_code, p.name AS project_name, p.region AS project_region, p.owner_org,
    s.id AS site_id, s.code AS site_code, s.name AS site_name, s.site_group, s.address AS site_address, s.contact_person,
    t.lon, t.lat, t.coord_system, t.manual_coord_override,
    CASE
        WHEN t.lon IS NULL OR t.lat IS NULL THEN 'unknown'
        WHEN t.manual_coord_override THEN 'manual_locked'
        ELSE 'gps_auto'
    END AS location_source,
    t.location_updated_at, t.online_status, t.last_seen_at, t.latest_metrics, t.firmware_ver, t.remark,
    COALESCE(ms.maint_count, 0) AS maintenance_count, ms.last_handled_at AS last_maintained_at,
    t.created_at, t.updated_at
FROM public.terminals t
LEFT JOIN public.sites s ON s.id = t.site_id
LEFT JOIN public.projects p ON p.id = COALESCE(t.project_id, s.project_id)
LEFT JOIN public.protocol_templates pt ON pt.id = t.template_id
LEFT JOIN LATERAL (
    SELECT COUNT(*)::INT AS maint_count, MAX(m.handled_at) AS last_handled_at
    FROM public.maintenance_records m WHERE m.terminal_id = t.id
) ms ON TRUE
WHERE public.app_is_site_id_allowed(public.app_current_account(), t.site_id);

CREATE OR REPLACE VIEW v_site_kpi_summary WITH (security_invoker = true) AS
SELECT
    s.id AS site_id, s.code AS site_code, s.name AS site_name, s.site_group,
    p.id AS project_id, p.code AS project_code, p.name AS project_name, p.region,
    COUNT(t.id)::INT AS total_terminals,
    COUNT(t.id) FILTER (WHERE t.online_status IN ('online', 'alarm'))::INT AS online_terminals,
    COUNT(t.id) FILTER (WHERE t.online_status = 'offline')::INT AS offline_terminals,
    COUNT(t.id) FILTER (WHERE t.online_status = 'alarm')::INT AS alarm_terminals,
    COUNT(t.id) FILTER (WHERE t.lon IS NULL OR t.lat IS NULL)::INT AS unknown_location_terminals,
    CASE WHEN COUNT(t.id) = 0 THEN 0.00
         ELSE ROUND((COUNT(t.id) FILTER (WHERE t.online_status IN ('online', 'alarm'))::NUMERIC * 100.0) / COUNT(t.id)::NUMERIC, 2)
    END AS online_rate_pct,
    MAX(t.last_seen_at) AS last_telemetry_at,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'temperature')), 2) AS avg_temperature,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'pressure')), 3)    AS avg_pressure,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'flow_rate')), 2)   AS avg_flow_rate,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'voltage')), 2)     AS avg_voltage
FROM public.sites s
JOIN public.projects p ON p.id = s.project_id
LEFT JOIN public.terminals t ON t.site_id = s.id
WHERE public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group)
GROUP BY s.id, s.code, s.name, s.site_group, p.id, p.code, p.name, p.region;

-- 校准迁移后的 iot_users / iot_site_permissions 序列
SELECT setval(pg_get_serial_sequence('iot_users', 'id'), COALESCE((SELECT MAX(id) FROM public.iot_users), 1), true);
SELECT setval(pg_get_serial_sequence('iot_site_permissions', 'id'), COALESCE((SELECT MAX(id) FROM public.iot_site_permissions), 1), true);

-- 确保未来 6 个月 UTC 分区就绪
SELECT * FROM public.ensure_telemetry_partitions(6);

-- 置升级完成原子哨兵为 2.0.1 / TRUE（必须位于最末句！）
INSERT INTO public.iot_schema_meta (id, schema_version, init_complete, completed_at)
VALUES (1, '2.0.1', TRUE, NOW())
ON CONFLICT (id) DO UPDATE
    SET schema_version = '2.0.1',
        init_complete  = TRUE,
        completed_at   = NOW();

RESET ROLE;
