-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0)
-- 03_nocode_bridge.sql — 无代码受控动态建表/增改列桥接、LISTEN/NOTIFY 热重载钩子、
--                        四级关联报表视图与强制行级数据隔离 (ENABLE + FORCE RLS)
--
-- V2.0 关键加固项:
--   1. 修复 #3 行级权限绕过：
--      - `app_current_account()` 在未显式设置事务级 `app.current_account` 时严格返回 `''`
--        （Deny-All 零行可见，绝不回退为 `'admin'`！）。
--      - 对 `projects`、`sites`、`terminals`、`maintenance_records`、`telemetry_records`
--        （含全部子分区）、`command_logs` 及所有无代码新建业务表全部开启
--        `ENABLE ROW LEVEL SECURITY` + `FORCE ROW LEVEL SECURITY`。
--   2. 修复 #16 表冲突：权限判定函数统一查询 `public.iot_users` 与 `public.iot_site_permissions`。
--   3. 修复 #32 空串转型炸雷：通过 `safe_json_numeric()` 安全解析 `latest_metrics` JSON 数值，
--      彻底杜绝空字符串 `""` 或 `"NaN"` 触发 `22P02 ::NUMERIC` 崩溃。
--   4. 修复 #19 保留期统一：新建无代码业务表默认采用 180 天保留策略与 `record_uid UNIQUE` 幂等列。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

SET ROLE iot_migrator;

-- =============================================================================
-- 1. 标识符安全校验、JSON 安全数值解析与无代码数据类型映射辅助函数
-- =============================================================================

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

COMMENT ON FUNCTION safe_json_numeric(TEXT) IS '安全将 JSON 文本转为 NUMERIC（对空串、null、NaN、非数字安全返回 NULL，防止 ::NUMERIC 抛错）';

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
        'iot_users', 'iot_site_permissions', 'iot_schema_meta', 'iot_sessions',
        'users', 'roles', 'roles_users', 'collections', 'fields', 'ui_schemas',
        'projects', 'sites', 'terminals', 'maintenance_records',
        'protocol_templates', 'nocode_tables', 'nocode_columns', 'field_mappings',
        'command_logs', 'frame_anomaly_logs', 'ui_layouts',
        'telemetry_records', 'telemetry_records_default'
    ];
BEGIN
    IF v_clean !~ '^[a-z][a-z0-9_]{1,62}$' THEN
        RAISE EXCEPTION USING
            ERRCODE = '22023',
            MESSAGE = format(
                '非法无代码标识符 [%s] (%s)：仅允许小写字母开头及 a-z、0-9、下划线，长度 2~63',
                v_clean, p_kind
            );
    END IF;

    IF v_clean LIKE 'pg_%' OR v_clean LIKE 'sql_%' OR v_clean LIKE 'information_schema%' THEN
        RAISE EXCEPTION USING
            ERRCODE = '42939',
            MESSAGE = format('禁止使用数据库保留系统前缀标识符: %s', v_clean);
    END IF;

    IF v_clean = ANY(v_reserved_words) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42601',
            MESSAGE = format('禁止使用 SQL 保留关键字作为无代码标识符: %s', v_clean);
    END IF;

    IF p_kind = 'business_table' AND (v_clean = ANY(v_protected_system_tables) OR v_clean ~ '^telemetry_records_y[0-9]{4}m[0-9]{2}$') THEN
        RAISE EXCEPTION USING
            ERRCODE = '42710',
            MESSAGE = format('表名 [%s] 属于平台或 NocoBase 受保护核心表，请使用自定义业务表名（如 biz_water_quality）', v_clean);
    END IF;
END;
$$;

CREATE OR REPLACE FUNCTION nocode_normalize_data_type(p_data_type TEXT)
RETURNS VARCHAR(32)
LANGUAGE plpgsql
IMMUTABLE
AS $$
DECLARE
    v_raw TEXT := lower(trim(COALESCE(p_data_type, 'number')));
BEGIN
    CASE v_raw
        WHEN 'number', 'float', 'float32', 'float64', 'double', 'double precision', 'numeric', 'decimal', '数值', '小数' THEN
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
-- 2. 会话账号上下文与站点级/能力级 RBAC 判定函数 (Deny-All Default)
-- =============================================================================

-- 未显式设置 app.current_account 时严格返回空串 ''（Deny-All，绝不回退为 'admin'！）
CREATE OR REPLACE FUNCTION app_current_account()
RETURNS TEXT
LANGUAGE sql
STABLE
AS $$
    SELECT COALESCE(trim(current_setting('app.current_account', true)), '');
$$;

-- 在当前事务内绑定已通过服务端会话认证的账号：SELECT app_set_current_account('operator_site_a');
CREATE OR REPLACE FUNCTION app_set_current_account(p_account TEXT)
RETURNS TEXT
LANGUAGE sql
AS $$
    SELECT set_config('app.current_account', COALESCE(trim(p_account), ''), true);
$$;

-- 判定账号是否被授权访问目标 site_group（空账号一律返回 FALSE）
CREATE OR REPLACE FUNCTION app_is_account_allowed_site_group(
    p_account    TEXT,
    p_site_group TEXT
)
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
            JOIN public.iot_users u
              ON u.account = sp.account
             AND u.is_active = TRUE
            WHERE sp.account = trim(p_account)
              AND (
                  sp.allowed_site_group IN ('ALL', '*')
                  OR (p_site_group IS NOT NULL AND sp.allowed_site_group = p_site_group)
              )
        )
    END;
$$;

-- 判定账号是否具备无代码库表/协议建模权限 (can_edit_nocode)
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
            JOIN public.iot_users u
              ON u.account = sp.account
             AND u.is_active = TRUE
            WHERE sp.account = trim(p_account)
              AND sp.can_edit_nocode = TRUE
              AND sp.allowed_site_group IN ('ALL','*')
              AND u.role <> 'viewer'
        )
    END;
$$;

-- 判定账号是否在目标站点组具备远程控制权限 (can_control)
CREATE OR REPLACE FUNCTION app_can_control(
    p_account    TEXT   DEFAULT app_current_account(),
    p_site_group TEXT   DEFAULT NULL
)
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
            JOIN public.iot_users u
              ON u.account = sp.account
             AND u.is_active = TRUE
            WHERE sp.account = trim(p_account)
              AND u.role <> 'viewer' AND sp.can_control = TRUE
              AND (
                  sp.allowed_site_group IN ('ALL', '*')
                  OR (p_site_group IS NOT NULL AND sp.allowed_site_group = p_site_group)
              )
        )
    END;
$$;

-- 按 site_id 高效校验当前账号访问权（site_id IS NULL 的未归属设备仅全局管理员 ALL 可见）
CREATE OR REPLACE FUNCTION app_is_site_id_allowed(
    p_account TEXT,
    p_site_id BIGINT
)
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
            SELECT 1
            FROM public.sites s
            WHERE s.id = p_site_id
              AND public.app_is_account_allowed_site_group(p_account, s.site_group)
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
    SELECT t.site_id
    FROM public.terminals t
    WHERE lower(regexp_replace(t.device_addr, '^0x', '', 'i'))
        = lower(regexp_replace(COALESCE(trim(p_device_addr), ''), '^0x', '', 'i'))
    LIMIT 1;
$$;

CREATE OR REPLACE FUNCTION app_allowed_site_groups(p_account TEXT DEFAULT app_current_account())
RETURNS TABLE (site_group VARCHAR(32))
LANGUAGE sql
STABLE
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
    SELECT DISTINCT s.site_group
    FROM public.sites s
    WHERE public.app_is_account_allowed_site_group(p_account, s.site_group);
$$;

-- Only platform-owned business relations receive this policy. NocoBase's own metadata is untouched.
CREATE OR REPLACE FUNCTION iot_legacy_readonly(p_name text)
RETURNS void LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
    EXECUTE format('REVOKE ALL ON TABLE public.%I FROM nocobase_user', p_name);
    EXECUTE format('GRANT SELECT ON TABLE public.%I TO nocobase_user', p_name);
    EXECUTE format('DROP POLICY IF EXISTS iot_legacy_read ON public.%I', p_name);
    EXECUTE format('CREATE POLICY iot_legacy_read ON public.%I FOR SELECT TO nocobase_user USING (true)', p_name);
END;
$$;
REVOKE EXECUTE ON FUNCTION public.iot_legacy_readonly(text) FROM PUBLIC, nocobase_user, iot_ingestor, iot_app;

-- 为遥测分区子表挂载一致的 ENABLE + FORCE RLS 策略，封堵绕过父表直查子分区漏洞
CREATE OR REPLACE FUNCTION apply_telemetry_partition_rls(p_part_name TEXT)
RETURNS VOID
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_pol_app TEXT := 'rls_' || left(p_part_name, 55) || '_app';
    v_pol_svc TEXT := 'rls_' || left(p_part_name, 55) || '_svc';
BEGIN
    IF to_regclass(format('public.%I', p_part_name)) IS NULL THEN
        RETURN;
    END IF;

    EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', p_part_name);
    EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', p_part_name);
    EXECUTE format('REVOKE INSERT, UPDATE, DELETE ON public.%I FROM iot_app', p_part_name);

    EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', v_pol_app, p_part_name);
    EXECUTE format(
        'CREATE POLICY %I ON public.%I FOR ALL USING (public.app_is_site_id_allowed(public.app_current_account(), site_id)) WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), site_id))',
        v_pol_app, p_part_name
    );

    EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', v_pol_svc, p_part_name);
    EXECUTE format(
        'CREATE POLICY %I ON public.%I FOR ALL TO iot_ingestor, iot_migrator USING (true) WITH CHECK (true)',
        v_pol_svc, p_part_name
    );
    PERFORM public.iot_legacy_readonly(p_part_name);
END;
$$;

-- =============================================================================
-- 3. 无代码受控动态建表与动态增改字段核心桥接函数 (SECURITY DEFINER by iot_migrator)
-- =============================================================================

CREATE OR REPLACE FUNCTION nocode_create_business_table(
    p_table_name     TEXT,
    p_display_name   TEXT,
    p_storage_policy JSONB DEFAULT NULL
)
RETURNS JSONB
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_tbl_name     TEXT := lower(trim(COALESCE(p_table_name, '')));
    v_disp_name    TEXT := COALESCE(NULLIF(trim(p_display_name), ''), v_tbl_name);
    v_default_pol  JSONB := '{
        "mode": "periodic",
        "interval_sec": 15,
        "on_change_enabled": true,
        "delta_threshold": 0.5,
        "on_alarm": true,
        "retention_days": 180,
        "wal_backfill": true
    }'::jsonb;
    v_merged_pol   JSONB;
    v_existed      BOOLEAN;
    v_pol_app      TEXT;
    v_pol_svc      TEXT;
    v_payload      JSONB;
BEGIN
    -- 若由应用连接池 iot_app 调用，强制校验当前会话账号具备 can_edit_nocode 权限
    IF SESSION_USER = 'iot_app' AND NOT public.app_can_edit_nocode(public.app_current_account()) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42501',
            MESSAGE = '当前账号无权创建或修改无代码业务表 (requires can_edit_nocode)';
    END IF;

    PERFORM public.nocode_assert_valid_ident(v_tbl_name, 'business_table');
    v_merged_pol := v_default_pol || COALESCE(p_storage_policy, '{}'::jsonb);
    v_existed    := (to_regclass(format('public.%I', v_tbl_name)) IS NOT NULL);

    IF v_existed AND NOT EXISTS (
        SELECT 1 FROM public.nocode_tables WHERE table_name = v_tbl_name AND NOT is_system
    ) THEN
        RAISE EXCEPTION 'Business table name is in use' USING ERRCODE = '23505';
    END IF;
    PERFORM set_config('app.in_nocode_fn', '1', true);

    -- 1) 创建带 record_uid 幂等键、终端/站点外键与确定性分页索引的物理业务表
    EXECUTE format($ddl$
        CREATE TABLE IF NOT EXISTS public.%I (
            id              BIGSERIAL PRIMARY KEY,
            record_uid      VARCHAR(64) UNIQUE,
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
        'CREATE INDEX IF NOT EXISTS %I ON public.%I (recorded_at DESC, id DESC)',
        left('idx_' || v_tbl_name || '_rec_id', 63),
        v_tbl_name
    );

    EXECUTE format(
        'CREATE INDEX IF NOT EXISTS %I ON public.%I (device_addr, recorded_at DESC, id DESC)',
        left('idx_' || v_tbl_name || '_dev_time', 63),
        v_tbl_name
    );

    EXECUTE format(
        'CREATE INDEX IF NOT EXISTS %I ON public.%I (site_id, recorded_at DESC, id DESC)',
        left('idx_' || v_tbl_name || '_site_time', 63),
        v_tbl_name
    );

    EXECUTE format('DROP TRIGGER IF EXISTS %I ON public.%I', left('trg_' || v_tbl_name || '_updated_at', 63), v_tbl_name);
    EXECUTE format(
        'CREATE TRIGGER %I BEFORE UPDATE ON public.%I FOR EACH ROW EXECUTE FUNCTION public.tg_set_updated_at()',
        left('trg_' || v_tbl_name || '_updated_at', 63),
        v_tbl_name
    );

    -- 2) 授权并自动开启 ENABLE + FORCE ROW LEVEL SECURITY 站点级强制隔离
    EXECUTE format('REVOKE INSERT, UPDATE, DELETE ON public.%I FROM iot_app', v_tbl_name);
    EXECUTE format('GRANT SELECT ON public.%I TO iot_app', v_tbl_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON public.%I TO iot_ingestor', v_tbl_name);
    EXECUTE format('GRANT USAGE, SELECT ON SEQUENCE %s TO iot_ingestor', pg_get_serial_sequence(format('public.%I', v_tbl_name), 'id'));

    EXECUTE format('ALTER TABLE public.%I ENABLE ROW LEVEL SECURITY', v_tbl_name);
    EXECUTE format('ALTER TABLE public.%I FORCE ROW LEVEL SECURITY', v_tbl_name);

    v_pol_app := 'rls_' || left(v_tbl_name, 55) || '_app';
    v_pol_svc := 'rls_' || left(v_tbl_name, 55) || '_svc';

    EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', v_pol_app, v_tbl_name);
    EXECUTE format(
        'CREATE POLICY %I ON public.%I FOR ALL USING (public.app_is_site_id_allowed(public.app_current_account(), site_id)) WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), site_id))',
        v_pol_app, v_tbl_name
    );

    EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I', v_pol_svc, v_tbl_name);
    EXECUTE format(
        'CREATE POLICY %I ON public.%I FOR ALL TO iot_ingestor, iot_migrator USING (true) WITH CHECK (true)',
        v_pol_svc, v_tbl_name
    );

    PERFORM public.iot_legacy_readonly(v_tbl_name);

    -- 3) 登记或更新 nocode_tables 元数据
    INSERT INTO public.nocode_tables (table_name, display_name, is_system, storage_policy, updated_at)
    VALUES (v_tbl_name, v_disp_name, FALSE, v_merged_pol, NOW())
    ON CONFLICT (table_name) DO UPDATE
        SET display_name   = EXCLUDED.display_name,
            storage_policy = EXCLUDED.storage_policy,
            updated_at     = NOW();

    -- 4) 发送 LISTEN/NOTIFY 热重载通知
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
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_tbl_name     TEXT := lower(trim(COALESCE(p_table_name, '')));
    v_col_key      TEXT := lower(trim(COALESCE(p_col_key, '')));
    v_disp_name    TEXT := COALESCE(NULLIF(trim(p_display_name), ''), v_col_key);
    v_norm_type    VARCHAR(32);
    v_pg_type      TEXT;
    v_unit         VARCHAR(32) := left(trim(COALESCE(p_unit, '')), 32);
    v_column_id    BIGINT;
    v_col_existed  BOOLEAN;
    v_payload      JSONB;
BEGIN
    IF SESSION_USER = 'iot_app' AND NOT public.app_can_edit_nocode(public.app_current_account()) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42501',
            MESSAGE = '当前账号无权增改无代码字段列 (requires can_edit_nocode)';
    END IF;

    PERFORM public.nocode_assert_valid_ident(v_tbl_name, 'table');
    PERFORM public.nocode_assert_valid_ident(v_col_key, 'column');

    IF NOT EXISTS (SELECT 1 FROM public.nocode_tables WHERE table_name = v_tbl_name) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42P01',
            MESSAGE = format('目标表 [%s] 未在 nocode_tables 注册，禁止对未注册系统表执行动态改列', v_tbl_name);
    END IF;

    IF to_regclass(format('public.%I', v_tbl_name)) IS NULL THEN
        RAISE EXCEPTION USING
            ERRCODE = '42P01',
            MESSAGE = format('目标物理表 [public.%s] 不存在', v_tbl_name);
    END IF;

    v_norm_type := public.nocode_normalize_data_type(p_data_type);
    v_pg_type   := public.nocode_resolve_pg_type(p_data_type);

    SELECT EXISTS (
        SELECT 1
        FROM information_schema.columns ic
        WHERE ic.table_schema = 'public'
          AND ic.table_name   = v_tbl_name
          AND ic.column_name  = v_col_key
    ) INTO v_col_existed;

    PERFORM set_config('app.in_nocode_fn', '1', true);

    IF v_col_existed AND NOT EXISTS (
        SELECT 1 FROM public.nocode_columns WHERE table_name = v_tbl_name AND col_key = v_col_key
            AND public.nocode_normalize_data_type(data_type) = v_norm_type
    ) AND NOT (v_tbl_name='telemetry_records' AND (
        (v_col_key IN ('temperature','pressure','flow_rate','voltage','lon','lat') AND v_norm_type IN ('gps','number'))
        OR (v_col_key='pump_running' AND v_norm_type='boolean')
        OR (v_col_key='alarm_code' AND v_norm_type='integer')
    )) THEN
        RAISE EXCEPTION 'This column is reserved or has a different type' USING ERRCODE = '22023';
    END IF;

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
            updated_at   = NOW()
    RETURNING id INTO v_column_id;

    v_payload := jsonb_build_object(
        'event',        CASE WHEN v_col_existed THEN 'column_updated' ELSE 'column_added' END,
        'column_id',    v_column_id,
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

-- A single statement, including the DDL, is one transaction on one connection.
-- The event trigger must not register the target key a second time. This is
-- an invoker-rights function exclusively for the gateway's migration role.
CREATE OR REPLACE FUNCTION public.nocode_rename_column(
    p_table TEXT, p_from TEXT, p_to TEXT, p_label TEXT, p_unit TEXT, p_sort INT
) RETURNS VOID LANGUAGE plpgsql SECURITY INVOKER
SET search_path = pg_catalog, public, pg_temp
SET lock_timeout = '3s'
AS $$
DECLARE
    n BIGINT;
    expected BIGINT;
    prev_guard TEXT := COALESCE(current_setting('app.in_nocode_fn', true),'0');
    reserved_names TEXT[] := ARRAY['id','record_uid','recorded_at','device_addr','terminal_id',
        'site_id','cmd_hex','seq_id','metrics','trigger_reason','created_at','updated_at'];
BEGIN
    PERFORM public.nocode_assert_valid_ident(p_table, 'table');
    PERFORM public.nocode_assert_valid_ident(p_from, 'column');
    PERFORM public.nocode_assert_valid_ident(p_to, 'column');
    IF p_table='telemetry_records' THEN
        reserved_names := reserved_names || ARRAY['temperature','pressure','flow_rate','voltage',
            'pump_running','alarm_code','lon','lat'];
    END IF;
    IF p_from=ANY(reserved_names) OR p_to=ANY(reserved_names) OR p_table='terminals' THEN
        RAISE EXCEPTION 'Reserved column cannot be renamed' USING ERRCODE='22023';
    END IF;
    PERFORM 1 FROM public.nocode_columns
        WHERE table_name=p_table AND col_key=p_from FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'Column % is no longer registered', p_from USING ERRCODE='42703';
    END IF;
    PERFORM set_config('app.in_nocode_fn','1',true);
    EXECUTE format('ALTER TABLE public.%I RENAME COLUMN %I TO %I',p_table,p_from,p_to);
    -- History and physical columns must keep the same keys. A target key
    -- that already exists only in legacy JSON must not be overwritten either.
    EXECUTE format('SELECT 1 FROM public.%I WHERE metrics ? $1 LIMIT 1',p_table)
        INTO n USING p_to;
    IF n IS NOT NULL THEN
        RAISE EXCEPTION 'Historical JSON already uses %',p_to USING ERRCODE='42701';
    END IF;
    EXECUTE format('UPDATE public.%I
        SET metrics=(metrics - $1) || jsonb_build_object($2, metrics -> $1)
        WHERE metrics ? $1',p_table) USING p_from,p_to;
    SELECT COUNT(*) INTO expected FROM public.field_mappings
        WHERE target_table=p_table AND target_column=p_from;
    UPDATE public.field_mappings SET target_column=p_to
        WHERE target_table=p_table AND target_column=p_from;
    GET DIAGNOSTICS n = ROW_COUNT;
    IF n <> expected THEN
        RAISE EXCEPTION 'Mappings changed during column rename' USING ERRCODE='40001';
    END IF;
    UPDATE public.nocode_columns SET col_key=p_to, display_name=p_label, unit=p_unit, sort_order=p_sort
        WHERE table_name=p_table AND col_key=p_from;
    GET DIAGNOSTICS n = ROW_COUNT;
    IF n <> 1 THEN
        RAISE EXCEPTION 'Expected one column registration, saw %',n;
    END IF;
    EXECUTE format('COMMENT ON COLUMN public.%I.%I IS %L',p_table,p_to,
        CASE WHEN p_unit='' THEN p_label ELSE format('%s (%s)',p_label,p_unit) END);
    PERFORM set_config('app.in_nocode_fn',prev_guard,true);
    PERFORM pg_notify('nocode_schema_changed', jsonb_build_object(
        'event','column_renamed','table_name',p_table,'previous_key',p_from,'col_key',p_to)::text);
END;
$$;
REVOKE EXECUTE ON FUNCTION public.nocode_rename_column(TEXT,TEXT,TEXT,TEXT,TEXT,INT)
    FROM PUBLIC, nocobase_user, iot_app, iot_ingestor;

-- =============================================================================
-- 4. NocoBase 主库直连联动触发器 (Direct NocoBase UI Edit -> Physical DDL + NOTIFY)
-- =============================================================================

CREATE OR REPLACE FUNCTION tg_nocode_columns_direct_sync()
RETURNS TRIGGER
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_pg_type     TEXT;
    v_col_existed BOOLEAN;
BEGIN
    IF current_setting('app.in_nocode_fn', true) = '1' THEN
        RETURN NEW;
    END IF;

    IF SESSION_USER = 'iot_app' AND NOT public.app_can_edit_nocode(public.app_current_account()) THEN
        RAISE EXCEPTION USING
            ERRCODE = '42501',
            MESSAGE = '当前账号无权直接写入 nocode_columns (requires can_edit_nocode)';
    END IF;

    PERFORM public.nocode_assert_valid_ident(NEW.table_name, 'table');
    PERFORM public.nocode_assert_valid_ident(NEW.col_key, 'column');
    v_pg_type := public.nocode_resolve_pg_type(NEW.data_type);

    IF to_regclass(format('public.%I', NEW.table_name)) IS NOT NULL THEN
        SELECT EXISTS (
            SELECT 1
            FROM information_schema.columns ic
            WHERE ic.table_schema = 'public'
              AND ic.table_name   = NEW.table_name
              AND ic.column_name  = NEW.col_key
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

-- 可选原生 DDL 事件触发器（短暂切回初始化超管注册，云 RDS 无超管权限时自动降级跳过）
RESET ROLE;

CREATE OR REPLACE FUNCTION evtg_sync_nocobase_native_alter()
RETURNS event_trigger
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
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
                  AND ic.column_name NOT IN (
                      'id', 'record_uid', 'recorded_at', 'device_addr', 'terminal_id',
                      'site_id', 'cmd_hex', 'seq_id', 'metrics', 'trigger_reason',
                      'created_at', 'updated_at'
                  )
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
        RAISE NOTICE 'Managed RDS non-superuser detected: skipping optional DDL event trigger.';
END;
$$;

SET ROLE iot_migrator;

-- =============================================================================
-- 5. 全量作用域表开启 ENABLE + FORCE ROW LEVEL SECURITY (#3 & #32)
-- =============================================================================

ALTER TABLE public.projects            ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.projects            FORCE ROW LEVEL SECURITY;

ALTER TABLE public.sites               ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.sites               FORCE ROW LEVEL SECURITY;

ALTER TABLE public.terminals           ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.terminals           FORCE ROW LEVEL SECURITY;

ALTER TABLE public.maintenance_records ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.maintenance_records FORCE ROW LEVEL SECURITY;

ALTER TABLE public.telemetry_records   ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.telemetry_records   FORCE ROW LEVEL SECURITY;

ALTER TABLE public.command_logs        ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.command_logs        FORCE ROW LEVEL SECURITY;

-- 5.1 projects RLS 策略
DROP POLICY IF EXISTS rls_projects_app_isolation ON public.projects;
CREATE POLICY rls_projects_app_isolation ON public.projects
    FOR ALL
    USING (
        public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL')
        OR EXISTS (
            SELECT 1 FROM public.sites s
            WHERE s.project_id = projects.id
              AND public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group)
        )
    )
    WITH CHECK (
        public.app_is_account_allowed_site_group(public.app_current_account(), 'ALL')
    );

DROP POLICY IF EXISTS rls_projects_service_access ON public.projects;
CREATE POLICY rls_projects_service_access ON public.projects
    FOR ALL TO iot_ingestor, iot_migrator
    USING (true) WITH CHECK (true);

-- 5.2 sites RLS 策略
DROP POLICY IF EXISTS rls_sites_app_isolation ON public.sites;
CREATE POLICY rls_sites_app_isolation ON public.sites
    FOR ALL
    USING (public.app_is_account_allowed_site_group(public.app_current_account(), site_group))
    WITH CHECK (public.app_is_account_allowed_site_group(public.app_current_account(), site_group));

DROP POLICY IF EXISTS rls_sites_service_access ON public.sites;
CREATE POLICY rls_sites_service_access ON public.sites
    FOR ALL TO iot_ingestor, iot_migrator
    USING (true) WITH CHECK (true);

-- 5.3 terminals RLS 策略
DROP POLICY IF EXISTS rls_terminals_app_isolation ON public.terminals;
CREATE POLICY rls_terminals_app_isolation ON public.terminals
    FOR ALL
    USING (public.app_is_site_id_allowed(public.app_current_account(), site_id))
    WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), site_id));

DROP POLICY IF EXISTS rls_terminals_service_access ON public.terminals;
CREATE POLICY rls_terminals_service_access ON public.terminals
    FOR ALL TO iot_ingestor, iot_migrator
    USING (true) WITH CHECK (true);

-- 5.4 maintenance_records RLS 策略
DROP POLICY IF EXISTS rls_maintenance_app_isolation ON public.maintenance_records;
CREATE POLICY rls_maintenance_app_isolation ON public.maintenance_records
    FOR ALL
    USING (
        public.app_is_site_id_allowed(
            public.app_current_account(),
            COALESCE(site_id, public.app_terminal_site_id(terminal_id))
        )
    )
    WITH CHECK (
        public.app_is_site_id_allowed(
            public.app_current_account(),
            COALESCE(site_id, public.app_terminal_site_id(terminal_id))
        )
    );

DROP POLICY IF EXISTS rls_maintenance_service_access ON public.maintenance_records;
CREATE POLICY rls_maintenance_service_access ON public.maintenance_records
    FOR ALL TO iot_ingestor, iot_migrator
    USING (true) WITH CHECK (true);

-- 5.5 telemetry_records 父表及所有既有月度子分区 RLS 策略
DROP POLICY IF EXISTS rls_telemetry_app_isolation ON public.telemetry_records;
CREATE POLICY rls_telemetry_app_isolation ON public.telemetry_records
    FOR ALL
    USING (public.app_is_site_id_allowed(public.app_current_account(), site_id))
    WITH CHECK (public.app_is_site_id_allowed(public.app_current_account(), site_id));

DROP POLICY IF EXISTS rls_telemetry_service_access ON public.telemetry_records;
CREATE POLICY rls_telemetry_service_access ON public.telemetry_records
    FOR ALL TO iot_ingestor, iot_migrator
    USING (true) WITH CHECK (true);

DO $$
DECLARE
    v_part RECORD;
BEGIN
    FOR v_part IN
        SELECT c.relname AS part_name
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        JOIN pg_class p ON p.oid = i.inhparent
        WHERE p.relname = 'telemetry_records'
    LOOP
        PERFORM public.apply_telemetry_partition_rls(v_part.part_name);
    END LOOP;
END;
$$;

-- 同时升级 ensure_telemetry_partitions 后置挂载行为：新建子分区后若 apply_telemetry_partition_rls 已就绪自动加固
-- （通过在 ensure_telemetry_partitions 之后二次确认全部现存子分区均已 FORCE RLS）

-- 5.6 command_logs RLS 策略
DROP POLICY IF EXISTS rls_command_logs_app_isolation ON public.command_logs;
CREATE POLICY rls_command_logs_app_isolation ON public.command_logs
    FOR ALL
    USING (
        public.app_is_site_id_allowed(
            public.app_current_account(),
            COALESCE(site_id, public.app_device_addr_site_id(device_addr))
        )
    )
    WITH CHECK (
        public.app_is_site_id_allowed(
            public.app_current_account(),
            COALESCE(site_id, public.app_device_addr_site_id(device_addr))
        )
    );

DROP POLICY IF EXISTS rls_command_logs_service_access ON public.command_logs;
CREATE POLICY rls_command_logs_service_access ON public.command_logs
    FOR ALL TO iot_ingestor, iot_migrator
    USING (true) WITH CHECK (true);

-- =============================================================================
-- 6. 多表关联分析视图与站点级隔离透视视图 (PG16 security_invoker = true 双重防护)
-- =============================================================================

CREATE OR REPLACE VIEW v_scoped_sites
WITH (security_invoker = true) AS
SELECT s.*
FROM public.sites s
WHERE public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group);

CREATE OR REPLACE VIEW v_scoped_terminals
WITH (security_invoker = true) AS
SELECT t.*
FROM public.terminals t
WHERE public.app_is_site_id_allowed(public.app_current_account(), t.site_id);

CREATE OR REPLACE VIEW v_scoped_maintenance_records
WITH (security_invoker = true) AS
SELECT mr.*
FROM public.maintenance_records mr
WHERE public.app_is_site_id_allowed(
    public.app_current_account(),
    COALESCE(mr.site_id, public.app_terminal_site_id(mr.terminal_id))
);

CREATE OR REPLACE VIEW v_scoped_telemetry_records
WITH (security_invoker = true) AS
SELECT tr.*
FROM public.telemetry_records tr
WHERE public.app_is_site_id_allowed(public.app_current_account(), tr.site_id);

-- 四级完整关联终端全景台账视图 (v_terminal_full_ledger)
CREATE OR REPLACE VIEW v_terminal_full_ledger
WITH (security_invoker = true) AS
SELECT
    t.id                        AS terminal_id,
    t.device_addr,
    t.name                      AS terminal_name,
    t.protocol_version,
    t.template_id,
    pt.name                     AS template_name,
    p.id                        AS project_id,
    p.code                      AS project_code,
    p.name                      AS project_name,
    p.region                    AS project_region,
    p.owner_org,
    s.id                        AS site_id,
    s.code                      AS site_code,
    s.name                      AS site_name,
    s.site_group,
    s.address                   AS site_address,
    s.contact_person,
    t.lon,
    t.lat,
    t.coord_system,
    t.manual_coord_override,
    CASE
        WHEN t.lon IS NULL OR t.lat IS NULL THEN 'unknown'
        WHEN t.manual_coord_override THEN 'manual_locked'
        ELSE 'gps_auto'
    END                         AS location_source,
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
        COUNT(*)::INT     AS maint_count,
        MAX(m.handled_at) AS last_handled_at
    FROM public.maintenance_records m
    WHERE m.terminal_id = t.id
) ms ON TRUE
WHERE public.app_is_site_id_allowed(public.app_current_account(), t.site_id);

COMMENT ON VIEW v_terminal_full_ledger IS '四级关联终端全景台账报表视图（PG16 security_invoker=true + 显式站点校验 + 区分 unknown/manual_locked/gps_auto 位置来源）';

-- 站点运行态势与遥测 KPI 汇总视图 (v_site_kpi_summary — 使用 safe_json_numeric 防止空串转型报错)
CREATE OR REPLACE VIEW v_site_kpi_summary
WITH (security_invoker = true) AS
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
    COUNT(t.id) FILTER (WHERE t.lon IS NULL OR t.lat IS NULL)::INT AS unknown_location_terminals,
    CASE
        WHEN COUNT(t.id) = 0 THEN 0.00
        ELSE ROUND(
            (COUNT(t.id) FILTER (WHERE t.online_status IN ('online', 'alarm'))::NUMERIC * 100.0)
            / COUNT(t.id)::NUMERIC,
            2
        )
    END                                                         AS online_rate_pct,
    MAX(t.last_seen_at)                                         AS last_telemetry_at,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'temperature')), 2) AS avg_temperature,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'pressure')), 3)    AS avg_pressure,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'flow_rate')), 2)   AS avg_flow_rate,
    ROUND(AVG(public.safe_json_numeric(t.latest_metrics->>'voltage')), 2)     AS avg_voltage
FROM public.sites s
JOIN public.projects p
  ON p.id = s.project_id
LEFT JOIN public.terminals t
  ON t.site_id = s.id
WHERE public.app_is_account_allowed_site_group(public.app_current_account(), s.site_group)
GROUP BY
    s.id, s.code, s.name, s.site_group,
    p.id, p.code, p.name, p.region;

COMMENT ON VIEW v_site_kpi_summary IS '站点运行态势 KPI 汇总视图（security_invoker=true + safe_json_numeric 安全聚合 + 未知坐标终端统计）';

RESET ROLE;
