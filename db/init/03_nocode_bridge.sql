-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V1.2)
-- 03_nocode_bridge.sql — 无代码安全动态建表/增改列桥接、LISTEN/NOTIFY 热重载钩子、
--                        四级关联报表视图与站点级数据隔离 (View + PostgreSQL RLS)
--
-- 核心能力 (V1.2 第 3.1 / 4.2 节 & 阶段一两项前置短测):
--   1. 严格正则白名单标识符校验 + 动态 DDL (`nocode_create_business_table` /
--      `nocode_add_or_update_column`)，彻底阻断 SQL 注入。
--   2. Web 无代码配置台或 NocoBase 主库增改字段后自动触发 `ALTER TABLE ... ADD COLUMN IF NOT EXISTS`
--      并发送 `pg_notify('nocode_schema_changed', ...)`，令 `iot-gateway` 热刷新内存映射，
--      实时 TCP/UDP 报文采集零中断、零丢包。
--   3. 提供 `v_terminal_full_ledger`、`v_site_kpi_summary` 等多表关联汇总视图，
--      以及基于会话账号 (`app.current_account`) 的站点分组 (`site_group`) 行级/视图级隔离。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

-- =============================================================================
-- 1. 标识符安全校验与无代码数据类型映射辅助函数
-- =============================================================================

CREATE OR REPLACE FUNCTION nocode_assert_valid_ident(
    p_ident TEXT,
    p_kind  TEXT DEFAULT 'identifier'
)
RETURNS VOID
LANGUAGE plpgsql
IMMUTABLE
AS $$
DECLARE
    v_clean TEXT := COALESCE(p_ident, '');
    v_reserved_words TEXT[] := ARRAY[
        'select', 'insert', 'update', 'delete', 'drop', 'alter', 'create', 'truncate',
        'table', 'column', 'index', 'view', 'trigger', 'function', 'procedure',
        'from', 'where', 'join', 'group', 'order', 'having', 'limit', 'offset',
        'union', 'intersect', 'except', 'user', 'role', 'grant', 'revoke', 'execute',
        'primary', 'foreign', 'references', 'constraint', 'default', 'null', 'true', 'false'
    ];
    v_protected_system_tables TEXT[] := ARRAY[
        'users', 'site_permissions', 'projects', 'sites', 'terminals',
        'maintenance_records', 'protocol_templates', 'nocode_tables',
        'nocode_columns', 'field_mappings', 'command_logs',
        'frame_anomaly_logs', 'ui_layouts', 'telemetry_records',
        'telemetry_records_default'
    ];
BEGIN
    -- 1) 严格正则白名单：必须以小写字母开头，仅含 a-z / 0-9 / _，总长度 2~63 字符
    IF v_clean !~ '^[a-z][a-z0-9_]{1,62}$' THEN
        RAISE EXCEPTION USING
            ERRCODE = '22023',
            MESSAGE = format(
                '非法无代码标识符 [%s] (%s)：仅允许小写字母开头及 a-z、0-9、下划线，长度 2~63',
                v_clean, p_kind
            );
    END IF;

    -- 2) 禁止触碰 PostgreSQL 系统目录前缀
    IF v_clean LIKE 'pg_%' OR v_clean LIKE 'sql_%' OR v_clean LIKE 'information_schema%' THEN
        RAISE EXCEPTION USING
            ERRCODE = '42939',
            MESSAGE = format('禁止使用数据库保留系统前缀标识符: %s', v_clean);
    END IF;

    -- 3) 禁止使用 SQL 保留关键字
    IF v_clean = ANY(v_reserved_words) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42601',
            MESSAGE = format('禁止使用 SQL 保留关键字作为无代码标识符: %s', v_clean);
    END IF;

    -- 4) 新建自定义业务表时，保护平台核心系统表不被覆盖
    IF p_kind = 'business_table' AND v_clean = ANY(v_protected_system_tables) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42710',
            MESSAGE = format('表名 [%s] 属于平台受保护核心表，请更换自定义业务表名（如 biz_water_quality）', v_clean);
    END IF;
END;
$$;

COMMENT ON FUNCTION nocode_assert_valid_ident(TEXT, TEXT) IS '无代码动态 DDL 严格正则白名单与系统表保护校验函数';

-- 归一化前端/NocoBase 字段类型标识
CREATE OR REPLACE FUNCTION nocode_normalize_data_type(p_data_type TEXT)
RETURNS VARCHAR(32)
LANGUAGE plpgsql
IMMUTABLE
AS $$
DECLARE
    v_raw TEXT := lower(trim(COALESCE(p_data_type, 'number')));
BEGIN
    CASE v_raw
        WHEN 'number', 'float', 'float32', 'float64', 'double', 'double precision', 'numeric', 'decimal', '数值' THEN
            RETURN 'number';
        WHEN 'integer', 'int', 'int32', 'int64', 'bigint', 'smallint', '整数' THEN
            RETURN 'integer';
        WHEN 'text', 'string', 'varchar', 'character varying', '文本' THEN
            RETURN 'text';
        WHEN 'boolean', 'bool', 'switch', '开关' THEN
            RETURN 'boolean';
        WHEN 'timestamp', 'timestamptz', 'timestamp with time zone', 'datetime', 'date', '时间' THEN
            RETURN 'timestamp';
        WHEN 'gps', 'coord', 'coordinate', 'lonlat', '经纬度' THEN
            RETURN 'gps';
        WHEN 'json', 'jsonb' THEN
            RETURN 'jsonb';
        ELSE
            RAISE EXCEPTION USING
                ERRCODE = '22023',
                MESSAGE = format('不支持的无代码字段数据类型 [%s]，允许值：number/integer/text/boolean/timestamp/gps/jsonb', p_data_type);
    END CASE;
END;
$$;

-- 将无代码类型映射为精确的 PostgreSQL 16 物理列类型
CREATE OR REPLACE FUNCTION nocode_resolve_pg_type(p_data_type TEXT)
RETURNS TEXT
LANGUAGE plpgsql
IMMUTABLE
AS $$
DECLARE
    v_norm VARCHAR(32) := nocode_normalize_data_type(p_data_type);
BEGIN
    CASE v_norm
        WHEN 'number'    THEN RETURN 'DOUBLE PRECISION';
        WHEN 'integer'   THEN RETURN 'BIGINT';
        WHEN 'text'      THEN RETURN 'TEXT';
        WHEN 'boolean'   THEN RETURN 'BOOLEAN';
        WHEN 'timestamp' THEN RETURN 'TIMESTAMPTZ';
        WHEN 'gps'       THEN RETURN 'DOUBLE PRECISION';
        WHEN 'jsonb'     THEN RETURN 'JSONB';
    END CASE;
END;
$$;

-- =============================================================================
-- 2. 无代码动态建表与动态增改字段核心桥接函数
-- =============================================================================

CREATE OR REPLACE FUNCTION nocode_create_business_table(
    p_table_name     TEXT,
    p_display_name   TEXT,
    p_storage_policy JSONB DEFAULT NULL
)
RETURNS JSONB
LANGUAGE plpgsql
AS $$
DECLARE
    v_tbl_name     TEXT := lower(trim(COALESCE(p_table_name, '')));
    v_disp_name    TEXT := COALESCE(NULLIF(trim(p_display_name), ''), v_tbl_name);
    v_default_pol  JSONB := '{
        "mode": "periodic",
        "interval_sec": 15,
        "delta_threshold": 0.5,
        "on_alarm": true,
        "retention_days": 90,
        "wal_backfill": true
    }'::jsonb;
    v_merged_pol   JSONB;
    v_existed      BOOLEAN;
    v_payload      JSONB;
BEGIN
    PERFORM nocode_assert_valid_ident(v_tbl_name, 'business_table');
    v_merged_pol := v_default_pol || COALESCE(p_storage_policy, '{}'::jsonb);
    v_existed    := (to_regclass(format('public.%I', v_tbl_name)) IS NOT NULL);

    -- 设置事务内标记，避免元数据触发器重复发送 pg_notify
    PERFORM set_config('app.in_nocode_fn', '1', true);

    -- 1) 创建带标准终端/站点外键与时间索引的物理业务表
    EXECUTE format($ddl$
        CREATE TABLE IF NOT EXISTS public.%I (
            id              BIGSERIAL PRIMARY KEY,
            recorded_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
            device_addr     VARCHAR(16) NOT NULL DEFAULT '',
            terminal_id     BIGINT      REFERENCES public.terminals(id) ON DELETE SET NULL,
            site_id         BIGINT      REFERENCES public.sites(id) ON DELETE SET NULL,
            metrics         JSONB       NOT NULL DEFAULT '{}'::jsonb,
            trigger_reason  VARCHAR(24) NOT NULL DEFAULT 'periodic',
            created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
            updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
        )
    $ddl$, v_tbl_name);

    EXECUTE format('COMMENT ON TABLE public.%I IS %L', v_tbl_name, v_disp_name);

    EXECUTE format(
        'CREATE INDEX IF NOT EXISTS %I ON public.%I (device_addr, recorded_at DESC)',
        left('idx_' || v_tbl_name || '_dev_time', 63),
        v_tbl_name
    );

    EXECUTE format(
        'CREATE INDEX IF NOT EXISTS %I ON public.%I (site_id, recorded_at DESC)',
        left('idx_' || v_tbl_name || '_site_time', 63),
        v_tbl_name
    );

    EXECUTE format('DROP TRIGGER IF EXISTS %I ON public.%I', left('trg_' || v_tbl_name || '_updated_at', 63), v_tbl_name);
    EXECUTE format(
        'CREATE TRIGGER %I BEFORE UPDATE ON public.%I FOR EACH ROW EXECUTE FUNCTION public.tg_set_updated_at()',
        left('trg_' || v_tbl_name || '_updated_at', 63),
        v_tbl_name
    );

    -- 2) 登记或更新 nocode_tables 元数据
    INSERT INTO public.nocode_tables (table_name, display_name, is_system, storage_policy, updated_at)
    VALUES (v_tbl_name, v_disp_name, FALSE, v_merged_pol, NOW())
    ON CONFLICT (table_name) DO UPDATE
        SET display_name   = EXCLUDED.display_name,
            storage_policy = EXCLUDED.storage_policy,
            updated_at     = NOW();

    -- 3) 发送 LISTEN/NOTIFY 通知，驱动 iot-gateway 热加载表结构与入库策略
    v_payload := jsonb_build_object(
        'event',          CASE WHEN v_existed THEN 'table_updated' ELSE 'table_created' END,
        'table_name',     v_tbl_name,
        'display_name',   v_disp_name,
        'storage_policy', v_merged_pol,
        'changed_at',     NOW()
    );
    PERFORM pg_notify('nocode_schema_changed', v_payload::text);
    PERFORM set_config('app.in_nocode_fn', '0', true);

    RETURN v_payload;
END;
$$;

COMMENT ON FUNCTION nocode_create_business_table(TEXT, TEXT, JSONB) IS '无代码安全动态创建业务数据表，自动建索引并推送 pg_notify 热更新通知';

CREATE OR REPLACE FUNCTION nocode_add_or_update_column(
    p_table_name   TEXT,
    p_col_key      TEXT,
    p_display_name TEXT,
    p_data_type    TEXT DEFAULT 'number',
    p_unit         TEXT DEFAULT '',
    p_sort_order   INT  DEFAULT 100
)
RETURNS JSONB
LANGUAGE plpgsql
AS $$
DECLARE
    v_tbl_name     TEXT := lower(trim(COALESCE(p_table_name, '')));
    v_col_key      TEXT := lower(trim(COALESCE(p_col_key, '')));
    v_disp_name    TEXT := COALESCE(NULLIF(trim(p_display_name), ''), v_col_key);
    v_norm_type    VARCHAR(32);
    v_pg_type      TEXT;
    v_unit         VARCHAR(32) := left(trim(COALESCE(p_unit, '')), 32);
    v_col_existed  BOOLEAN;
    v_payload      JSONB;
BEGIN
    PERFORM nocode_assert_valid_ident(v_tbl_name, 'table');
    PERFORM nocode_assert_valid_ident(v_col_key, 'column');

    -- 确认目标表已在无代码注册表中且物理表已存在
    IF NOT EXISTS (SELECT 1 FROM public.nocode_tables WHERE table_name = v_tbl_name) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42P01',
            MESSAGE = format('目标表 [%s] 未在 nocode_tables 注册，请先创建或注册该表', v_tbl_name);
    END IF;

    IF to_regclass(format('public.%I', v_tbl_name)) IS NULL THEN
        RAISE EXCEPTION USING
            ERRCODE = '42P01',
            MESSAGE = format('目标物理表 [public.%s] 不存在', v_tbl_name);
    END IF;

    v_norm_type := nocode_normalize_data_type(p_data_type);
    v_pg_type   := nocode_resolve_pg_type(p_data_type);

    SELECT EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_schema = 'public'
          AND table_name   = v_tbl_name
          AND column_name  = v_col_key
    ) INTO v_col_existed;

    PERFORM set_config('app.in_nocode_fn', '1', true);

    -- 1) 若物理列尚未存在，执行 PG16 瞬时元数据级 ALTER TABLE ... ADD COLUMN IF NOT EXISTS
    --    （即使在 telemetry_records 分区父表上亦无需重写表数据，不会中断网关毫秒级并发写入）
    IF NOT v_col_existed THEN
        EXECUTE format(
            'ALTER TABLE public.%I ADD COLUMN IF NOT EXISTS %I %s',
            v_tbl_name, v_col_key, v_pg_type
        );
    END IF;

    EXECUTE format(
        'COMMENT ON COLUMN public.%I.%I IS %L',
        v_tbl_name,
        v_col_key,
        CASE WHEN v_unit <> '' THEN format('%s (%s)', v_disp_name, v_unit) ELSE v_disp_name END
    );

    -- 2) 同步登记或更新 nocode_columns 元数据（支持改显示名称、单位、排序）
    INSERT INTO public.nocode_columns (
        table_name, col_key, display_name, data_type, unit, sort_order, updated_at
    )
    VALUES (
        v_tbl_name, v_col_key, v_disp_name, v_norm_type, v_unit, COALESCE(p_sort_order, 100), NOW()
    )
    ON CONFLICT (table_name, col_key) DO UPDATE
        SET display_name = EXCLUDED.display_name,
            data_type    = CASE WHEN v_col_existed THEN public.nocode_columns.data_type ELSE EXCLUDED.data_type END,
            unit         = EXCLUDED.unit,
            sort_order   = EXCLUDED.sort_order,
            updated_at   = NOW();

    -- 3) 发送 pg_notify，通知 iot-gateway 无缝刷新动态列缓存（零丢包）
    v_payload := jsonb_build_object(
        'event',        CASE WHEN v_col_existed THEN 'column_updated' ELSE 'column_added' END,
        'table_name',   v_tbl_name,
        'col_key',      v_col_key,
        'display_name', v_disp_name,
        'data_type',    v_norm_type,
        'pg_type',      v_pg_type,
        'unit',         v_unit,
        'sort_order',   COALESCE(p_sort_order, 100),
        'changed_at',   NOW()
    );
    PERFORM pg_notify('nocode_schema_changed', v_payload::text);
    PERFORM set_config('app.in_nocode_fn', '0', true);

    RETURN v_payload;
END;
$$;

COMMENT ON FUNCTION nocode_add_or_update_column(TEXT, TEXT, TEXT, TEXT, TEXT, INT) IS '无代码动态新增物理列或修改字段显示名/单位，并通过 pg_notify 通知网关零丢包热重载';

-- =============================================================================
-- 3. NocoBase 主库直连联动触发器 (Direct NocoBase UI Edit -> Physical DDL + NOTIFY)
-- =============================================================================

-- 3.1 当用户在 NocoBase 界面直接向 nocode_columns 插入/修改记录时，自动补齐物理列并通知网关
CREATE OR REPLACE FUNCTION tg_nocode_columns_direct_sync()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    v_pg_type     TEXT;
    v_col_existed BOOLEAN;
BEGIN
    IF current_setting('app.in_nocode_fn', true) = '1' THEN
        RETURN NEW;
    END IF;

    PERFORM nocode_assert_valid_ident(NEW.table_name, 'table');
    PERFORM nocode_assert_valid_ident(NEW.col_key, 'column');
    v_pg_type := nocode_resolve_pg_type(NEW.data_type);

    IF to_regclass(format('public.%I', NEW.table_name)) IS NOT NULL THEN
        SELECT EXISTS (
            SELECT 1
            FROM information_schema.columns
            WHERE table_schema = 'public'
              AND table_name   = NEW.table_name
              AND column_name  = NEW.col_key
        ) INTO v_col_existed;

        IF NOT v_col_existed THEN
            EXECUTE format(
                'ALTER TABLE public.%I ADD COLUMN IF NOT EXISTS %I %s',
                NEW.table_name, NEW.col_key, v_pg_type
            );
        END IF;
    END IF;

    PERFORM pg_notify(
        'nocode_schema_changed',
        jsonb_build_object(
            'event',        lower(TG_OP) || '_nocode_column',
            'table_name',   NEW.table_name,
            'col_key',      NEW.col_key,
            'display_name', NEW.display_name,
            'data_type',    NEW.data_type,
            'pg_type',      v_pg_type,
            'unit',         NEW.unit,
            'changed_at',   NOW()
        )::text
    );

    RETURN NEW;
END;
$$;

DROP TRIGGER IF EXISTS trg_nocode_columns_direct_sync ON nocode_columns;
CREATE TRIGGER trg_nocode_columns_direct_sync
AFTER INSERT OR UPDATE ON nocode_columns
FOR EACH ROW EXECUTE FUNCTION tg_nocode_columns_direct_sync();

-- 3.2 当协议模板、字段映射或表入库策略在 NocoBase 或 SQL 中被修改时，自动推送热重载通知
CREATE OR REPLACE FUNCTION tg_nocode_metadata_notify()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
BEGIN
    IF current_setting('app.in_nocode_fn', true) = '1' THEN
        RETURN COALESCE(NEW, OLD);
    END IF;

    PERFORM pg_notify(
        'nocode_schema_changed',
        jsonb_build_object(
            'event',        lower(TG_OP),
            'source_table', TG_TABLE_NAME,
            'changed_at',   NOW()
        )::text
    );

    RETURN COALESCE(NEW, OLD);
END;
$$;

DROP TRIGGER IF EXISTS trg_nocode_tables_notify ON nocode_tables;
CREATE TRIGGER trg_nocode_tables_notify
AFTER INSERT OR UPDATE OR DELETE ON nocode_tables
FOR EACH ROW EXECUTE FUNCTION tg_nocode_metadata_notify();

DROP TRIGGER IF EXISTS trg_field_mappings_notify ON field_mappings;
CREATE TRIGGER trg_field_mappings_notify
AFTER INSERT OR UPDATE OR DELETE ON field_mappings
FOR EACH ROW EXECUTE FUNCTION tg_nocode_metadata_notify();

DROP TRIGGER IF EXISTS trg_protocol_templates_notify ON protocol_templates;
CREATE TRIGGER trg_protocol_templates_notify
AFTER INSERT OR UPDATE OR DELETE ON protocol_templates
FOR EACH ROW EXECUTE FUNCTION tg_nocode_metadata_notify();

-- 3.3 NocoBase 数据表管理器原生 ALTER TABLE 自动反向同步事件触发器
--     （当用户在 NocoBase Collection Manager 直接给已注册的业务表点“添加字段”执行原生 DDL 时，
--      自动将新增物理列补录进 nocode_columns 并触发 pg_notify；在云托管 RDS 非超管环境下自动降级跳过）
CREATE OR REPLACE FUNCTION evtg_sync_nocobase_native_alter()
RETURNS event_trigger
LANGUAGE plpgsql
AS $$
DECLARE
    v_cmd       RECORD;
    v_col       RECORD;
    v_tbl_name  TEXT;
    v_norm_type VARCHAR(32);
BEGIN
    IF current_setting('app.in_nocode_fn', true) = '1' THEN
        RETURN;
    END IF;

    FOR v_cmd IN
        SELECT objid, object_identity
        FROM pg_event_trigger_ddl_commands()
        WHERE command_tag = 'ALTER TABLE'
          AND schema_name = 'public'
    LOOP
        SELECT c.relname INTO v_tbl_name
        FROM pg_class c
        WHERE c.oid = v_cmd.objid;

        IF v_tbl_name IS NOT NULL AND EXISTS (
            SELECT 1 FROM public.nocode_tables WHERE table_name = v_tbl_name
        ) THEN
            FOR v_col IN
                SELECT ic.column_name, ic.data_type
                FROM information_schema.columns ic
                WHERE ic.table_schema = 'public'
                  AND ic.table_name   = v_tbl_name
                  AND ic.column_name  ~ '^[a-z][a-z0-9_]{1,62}$'
                  AND ic.column_name NOT IN ('id', 'recorded_at', 'device_addr', 'terminal_id', 'site_id', 'cmd_hex', 'seq_id', 'metrics', 'trigger_reason', 'created_at', 'updated_at')
                  AND NOT EXISTS (
                      SELECT 1
                      FROM public.nocode_columns nc
                      WHERE nc.table_name = v_tbl_name
                        AND nc.col_key    = ic.column_name
                  )
            LOOP
                v_norm_type := CASE
                    WHEN v_col.data_type IN ('double precision', 'real', 'numeric') THEN 'number'
                    WHEN v_col.data_type IN ('integer', 'bigint', 'smallint') THEN 'integer'
                    WHEN v_col.data_type = 'boolean' THEN 'boolean'
                    WHEN v_col.data_type LIKE 'timestamp%' OR v_col.data_type = 'date' THEN 'timestamp'
                    WHEN v_col.data_type IN ('json', 'jsonb') THEN 'jsonb'
                    ELSE 'text'
                END;

                PERFORM set_config('app.in_nocode_fn', '1', true);
                INSERT INTO public.nocode_columns (
                    table_name, col_key, display_name, data_type, unit, sort_order, updated_at
                )
                VALUES (
                    v_tbl_name, v_col.column_name, v_col.column_name, v_norm_type, '', 200, NOW()
                )
                ON CONFLICT (table_name, col_key) DO NOTHING;
                PERFORM set_config('app.in_nocode_fn', '0', true);

                PERFORM pg_notify(
                    'nocode_schema_changed',
                    jsonb_build_object(
                        'event',      'nocobase_native_column_added',
                        'table_name', v_tbl_name,
                        'col_key',    v_col.column_name,
                        'data_type',  v_norm_type,
                        'changed_at', NOW()
                    )::text
                );
            END LOOP;
        END IF;
    END LOOP;
END;
$$;

DO $$
BEGIN
    DROP EVENT TRIGGER IF EXISTS trg_ev_nocobase_native_alter;
    CREATE EVENT TRIGGER trg_ev_nocobase_native_alter
        ON ddl_command_end
        WHEN TAG IN ('ALTER TABLE')
        EXECUTE FUNCTION evtg_sync_nocobase_native_alter();
EXCEPTION
    WHEN insufficient_privilege THEN
        RAISE NOTICE 'Managed RDS non-superuser detected: skipping optional DDL event trigger (nocode_columns trigger & nocode_add_or_update_column remain active).';
END;
$$;

-- =============================================================================
-- 4. PostgreSQL 行级与视图级站点分组数据隔离 (Site-Group RBAC & RLS Helper)
-- =============================================================================

-- 获取当前数据库会话绑定的业务账号（未显式设置时默认回退为全局管理员 admin，不影响后台采集入库）
CREATE OR REPLACE FUNCTION app_current_account()
RETURNS TEXT
LANGUAGE sql
STABLE
AS $$
    SELECT COALESCE(NULLIF(trim(current_setting('app.current_account', true)), ''), 'admin');
$$;

-- 供网关或查询连接池在事务内切换当前操作账号：SELECT app_set_current_account('operator_site_a');
CREATE OR REPLACE FUNCTION app_set_current_account(p_account TEXT)
RETURNS TEXT
LANGUAGE sql
AS $$
    SELECT set_config('app.current_account', COALESCE(NULLIF(trim(p_account), ''), 'admin'), true);
$$;

-- 判定指定账号是否被授权访问目标 site_group
CREATE OR REPLACE FUNCTION app_is_account_allowed_site_group(
    p_account    TEXT,
    p_site_group TEXT
)
RETURNS BOOLEAN
LANGUAGE sql
STABLE
AS $$
    SELECT EXISTS (
        SELECT 1
        FROM public.site_permissions sp
        JOIN public.users u
          ON u.account = sp.account
         AND u.is_active = TRUE
        WHERE sp.account = COALESCE(NULLIF(trim(p_account), ''), 'admin')
          AND (
              sp.allowed_site_group IN ('ALL', '*')
              OR (p_site_group IS NOT NULL AND sp.allowed_site_group = p_site_group)
          )
    );
$$;

-- 列出当前或指定账号可见的所有 site_group
CREATE OR REPLACE FUNCTION app_allowed_site_groups(p_account TEXT DEFAULT app_current_account())
RETURNS TABLE (site_group VARCHAR(32))
LANGUAGE sql
STABLE
AS $$
    SELECT DISTINCT s.site_group
    FROM public.sites s
    WHERE public.app_is_account_allowed_site_group(p_account, s.site_group);
$$;

-- 启用原生 PostgreSQL Row-Level Security (RLS) 策略（表主后台写入零损耗，受限角色连接自动行级隔离）
ALTER TABLE public.sites               ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.terminals           ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.maintenance_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.telemetry_records   ENABLE ROW LEVEL SECURITY;

DROP POLICY IF EXISTS rls_sites_isolation ON public.sites;
CREATE POLICY rls_sites_isolation ON public.sites
    FOR ALL
    USING (public.app_is_account_allowed_site_group(public.app_current_account(), site_group))
    WITH CHECK (public.app_is_account_allowed_site_group(public.app_current_account(), site_group));

DROP POLICY IF EXISTS rls_terminals_isolation ON public.terminals;
CREATE POLICY rls_terminals_isolation ON public.terminals
    FOR ALL
    USING (
        (site_id IS NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL'))
        OR EXISTS (
            SELECT 1 FROM public.sites s
            WHERE s.id = terminals.site_id
              AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group)
        )
    );

DROP POLICY IF EXISTS rls_maintenance_isolation ON public.maintenance_records;
CREATE POLICY rls_maintenance_isolation ON public.maintenance_records
    FOR ALL
    USING (
        EXISTS (
            SELECT 1 FROM public.sites s
            WHERE s.id = COALESCE(
                maintenance_records.site_id,
                (SELECT t.site_id FROM public.terminals t WHERE t.id = maintenance_records.terminal_id)
            )
            AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group)
        )
    );

DROP POLICY IF EXISTS rls_telemetry_isolation ON public.telemetry_records;
CREATE POLICY rls_telemetry_isolation ON public.telemetry_records
    FOR ALL
    USING (
        (site_id IS NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL'))
        OR EXISTS (
            SELECT 1 FROM public.sites s
            WHERE s.id = telemetry_records.site_id
              AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group)
        )
    );

-- =============================================================================
-- 5. 多表关联分析视图与站点级隔离透视视图
--    注：视图显式调用 app_is_account_allowed_site_group(app_current_account(), ...)
--        因此即使网关以表主/超级用户连接，只要执行 SET LOCAL app.current_account = 'operator_site_a'，
--        查询视图即可获得 100% 严格的站点级行数据隔离！
-- =============================================================================

-- 5.1 站点隔离基础透视视图
CREATE OR REPLACE VIEW v_scoped_sites AS
SELECT s.*
FROM public.sites s
WHERE public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group);

CREATE OR REPLACE VIEW v_scoped_terminals AS
SELECT t.*
FROM public.terminals t
LEFT JOIN public.sites s ON s.id = t.site_id
WHERE (s.id IS NOT NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group))
   OR (s.id IS NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL'));

CREATE OR REPLACE VIEW v_scoped_maintenance_records AS
SELECT mr.*
FROM public.maintenance_records mr
LEFT JOIN public.terminals t ON t.id = mr.terminal_id
LEFT JOIN public.sites s ON s.id = COALESCE(mr.site_id, t.site_id)
WHERE (s.id IS NOT NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group))
   OR (s.id IS NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL'));

CREATE OR REPLACE VIEW v_scoped_telemetry_records AS
SELECT tr.*
FROM public.telemetry_records tr
LEFT JOIN public.sites s ON s.id = tr.site_id
WHERE (s.id IS NOT NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group))
   OR (s.id IS NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL'));

-- 5.2 四级完整关联终端全景台账视图 (v_terminal_full_ledger)
CREATE OR REPLACE VIEW v_terminal_full_ledger AS
SELECT
    t.id                     AS terminal_id,
    t.device_addr,
    t.name                   AS terminal_name,
    t.protocol_version,
    t.template_id,
    pt.name                  AS template_name,
    p.id                     AS project_id,
    p.code                   AS project_code,
    p.name                   AS project_name,
    p.region                 AS project_region,
    p.owner_org,
    s.id                     AS site_id,
    s.code                   AS site_code,
    s.name                   AS site_name,
    s.site_group,
    s.address                AS site_address,
    s.contact_person,
    t.lon,
    t.lat,
    t.coord_system,
    t.manual_coord_override,
    t.location_updated_at,
    t.online_status,
    t.last_seen_at,
    t.latest_metrics,
    t.firmware_ver,
    t.remark,
    COALESCE(ms.maint_count, 0) AS maintenance_count,
    ms.last_handled_at          AS last_maintained_at,
    t.created_at,
    t.updated_at
FROM public.terminals t
LEFT JOIN public.sites s
       ON s.id = t.site_id
LEFT JOIN public.projects p
       ON p.id = COALESCE(t.project_id, s.project_id)
LEFT JOIN public.protocol_templates pt
       ON pt.id = t.template_id
LEFT JOIN LATERAL (
    SELECT
        COUNT(*)::INT    AS maint_count,
        MAX(m.handled_at) AS last_handled_at
    FROM public.maintenance_records m
    WHERE m.terminal_id = t.id
) ms ON TRUE
WHERE (s.id IS NOT NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group))
   OR (s.id IS NULL AND public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL'));

COMMENT ON VIEW v_terminal_full_ledger IS '四级关联终端全景台账报表视图（自动关联项目/站点/协议模板/检修统计，并感知当前会话账号站点隔离）';

-- 5.3 站点运行态势与遥测 KPI 汇总视图 (v_site_kpi_summary)
CREATE OR REPLACE VIEW v_site_kpi_summary AS
SELECT
    s.id                                                        AS site_id,
    s.code                                                      AS site_code,
    s.name                                                      AS site_name,
    s.site_group,
    p.id                                                        AS project_id,
    p.code                                                      AS project_code,
    p.name                                                      AS project_name,
    p.region,
    COUNT(t.id)::INT                                            AS total_terminals,
    COUNT(t.id) FILTER (WHERE t.online_status IN ('online', 'alarm'))::INT AS online_terminals,
    COUNT(t.id) FILTER (WHERE t.online_status = 'offline')::INT AS offline_terminals,
    COUNT(t.id) FILTER (WHERE t.online_status = 'alarm')::INT   AS alarm_terminals,
    CASE
        WHEN COUNT(t.id) = 0 THEN 0.00
        ELSE ROUND(
            (COUNT(t.id) FILTER (WHERE t.online_status IN ('online', 'alarm'))::NUMERIC * 100.0)
            / COUNT(t.id)::NUMERIC,
            2
        )
    END                                                         AS online_rate_pct,
    MAX(t.last_seen_at)                                         AS last_telemetry_at,
    ROUND(AVG((t.latest_metrics->>'temperature')::NUMERIC), 2)  AS avg_temperature,
    ROUND(AVG((t.latest_metrics->>'pressure')::NUMERIC), 3)     AS avg_pressure,
    ROUND(AVG((t.latest_metrics->>'flow_rate')::NUMERIC), 2)    AS avg_flow_rate,
    ROUND(AVG((t.latest_metrics->>'voltage')::NUMERIC), 2)      AS avg_voltage
FROM public.sites s
JOIN public.projects p
  ON p.id = s.project_id
LEFT JOIN public.terminals t
  ON t.site_id = s.id
WHERE public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group)
GROUP BY
    s.id, s.code, s.name, s.site_group,
    p.id, p.code, p.name, p.region;

COMMENT ON VIEW v_site_kpi_summary IS '站点运行态势 KPI 汇总视图（在线率、告警数、最新指标均值，自动遵循站点分组数据隔离）';
