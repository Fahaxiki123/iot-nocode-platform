-- Run using psql -X -f, as a cluster role able to transfer the v1.2 objects.
-- Fresh 2.0.1 and the older 1.2 -> 2.0.1 intermediate share the same fixup.
-- Failed preflight or any SQL error rolls back the entire upgrade.
\set ON_ERROR_STOP on
BEGIN;
SELECT pg_advisory_xact_lock(hashtext('iot-platform-schema-upgrade'));
DO $$
BEGIN
    IF to_regclass('public.iot_schema_meta') IS NOT NULL THEN
        IF NOT EXISTS (SELECT 1 FROM public.iot_schema_meta WHERE id=1 AND init_complete
                       AND schema_version IN ('2.0.0','2.0.1','2.0.2')) THEN
            RAISE EXCEPTION 'Unrecognized or incomplete schema. Restore a consistent snapshot before upgrading.';
        END IF;
    ELSIF to_regclass('public.projects') IS NULL OR to_regclass('public.nocode_tables') IS NULL THEN
        RAISE EXCEPTION 'Expected an initialized v1.2 or v2 database';
    END IF;
END $$;
\if :{?iot_migrator_pwd}
\else
\getenv iot_migrator_pwd IOT_MIGRATOR_DB_PASSWORD
\endif
\if :{?iot_ingestor_pwd}
\else
\getenv iot_ingestor_pwd IOT_INGESTOR_DB_PASSWORD
\endif
\if :{?iot_app_pwd}
\else
\getenv iot_app_pwd IOT_APP_DB_PASSWORD
\endif
\if :{?nocobase_pwd}
\else
\getenv nocobase_pwd NOCOBASE_DB_PASSWORD
\endif
\ir ../init/00_roles.sql
SELECT to_regclass('public.iot_schema_meta') IS NULL AS upgrade_v12 \gset
SELECT set_config('app.in_nocode_fn','1',true);
\if :upgrade_v12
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
                WHEN u.password_hash ~ '^pbkdf2_sha256\$[0-9]+\$[0-9a-fA-F]+\$[0-9a-fA-F]{64}$' THEN u.password_hash
                ELSE 'LOCKED_REQUIRE_RESET'
            END,
            u.is_active AND u.password_hash ~ '^pbkdf2_sha256\$[0-9]+\$[0-9a-fA-F]+\$[0-9a-fA-F]{64}$',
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
    public.v_scoped_telemetry_records;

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
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor', v_tbl);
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
        EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor', v_rec.part_name);
    END LOOP;

    -- 移交全部自定义无代码业务表归属与授权
    FOR v_rec IN
        SELECT table_name FROM public.nocode_tables WHERE is_system = FALSE
    LOOP
        IF to_regclass(format('public.%I', v_rec.table_name)) IS NOT NULL THEN
            EXECUTE format('ALTER TABLE public.%I OWNER TO iot_migrator', v_rec.table_name);
            EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor', v_rec.table_name);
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
        EXECUTE format('GRANT USAGE, SELECT, UPDATE ON SEQUENCE public.%I TO iot_app, iot_ingestor', v_rec.sequencename);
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

\endif
-- The intermediate v2.0.1 upgrade left the v1 invoker-rights constructor in
-- place. A table created afterwards may still be owned by the invoking role.
DO $$
DECLARE b RECORD;
BEGIN
    FOR b IN SELECT n.table_name, c.oid::regclass AS rel
               FROM public.nocode_tables n JOIN pg_class c ON c.relname=n.table_name
              WHERE NOT n.is_system AND c.relnamespace='public'::regnamespace
                AND c.relkind='r' AND c.relowner <> 'iot_migrator'::regrole
    LOOP
        IF (SELECT count(*) FROM pg_attribute WHERE attrelid=b.rel AND NOT attisdropped
              AND attname IN ('id','recorded_at','terminal_id','site_id','device_addr','metrics','trigger_reason')) <> 7 THEN
            RAISE EXCEPTION 'Unexpected legacy business table structure: %',b.table_name;
        END IF;
        EXECUTE format('ALTER TABLE %s OWNER TO iot_migrator',b.rel);
        EXECUTE format('GRANT USAGE,SELECT ON SEQUENCE %s TO iot_ingestor',pg_get_serial_sequence(b.rel::text,'id'));
    END LOOP;
END $$;
-- A short-lived intermediate release converted arbitrary legacy passwords into
-- the same demo hash. Do not reactivate these users or overwrite newer rotations.
DO $$
BEGIN
    IF to_regclass('public.legacy_v1_2_users_backup') IS NOT NULL THEN
        UPDATE public.iot_users iu
        SET password_hash='LOCKED_REQUIRE_RESET', is_active=FALSE
        FROM public.legacy_v1_2_users_backup lu
        WHERE iu.account=lu.account
          AND lu.password_hash NOT LIKE 'pbkdf2_sha256$%'
          AND iu.password_hash IN (
            'pbkdf2_sha256$120000$73616c745f696f745f61646d696e5f31$d9b2ac48d7a3af1abadb326a22af9fdec54d0bd1e755d3192a04af8adda49ce9',
            'pbkdf2_sha256$120000$73616c745f696f745f73697465615f32$c3a37213d050cd27c5c470656dc6897b67831ea0c86f90e81aacfcb07e28cd1b',
            'pbkdf2_sha256$120000$73616c745f696f745f73697465625f33$86c43461ea06d81242aeca3bd0776ff927c805bea0feffb02465736434909bd6'
          );
    END IF;
    UPDATE public.iot_users SET is_active=FALSE, password_hash='LOCKED_REQUIRE_RESET'
    WHERE password_hash !~ '^pbkdf2_sha256\$[0-9]+\$[0-9a-fA-F]+\$[0-9a-fA-F]{64}$'
      AND (is_active OR password_hash <> 'LOCKED_REQUIRE_RESET');
END $$;

-- Share the actual schema functions with clean installs. Never replay business
-- data, legacy sample passwords or unconditional template changes on v2 databases.
\ir ../init/01_schema.sql
\ir ../init/02_partitions.sql
\ir ../init/03_nocode_bridge.sql
\ir ../init/04_seed_bootstrap.sql
COMMIT;
