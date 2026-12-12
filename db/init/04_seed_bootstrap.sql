-- Common finalizer for clean installs and in-place upgrades. No demo credentials.
-- The gateway provisions the first administrator once, after the schema is ready.
SET ROLE iot_migrator;
SELECT set_config('app.in_nocode_fn', '1', false);

ALTER TABLE public.command_logs
    ADD COLUMN IF NOT EXISTS state_version BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS detail TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS duplicate_receipts INT NOT NULL DEFAULT 0;
ALTER TABLE public.frame_anomaly_logs ADD COLUMN IF NOT EXISTS detail TEXT NOT NULL DEFAULT '';
ALTER TABLE public.terminals
    ADD COLUMN IF NOT EXISTS last_regular_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS last_collected_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS metric_collected_at JSONB NOT NULL DEFAULT '{}',
    ADD COLUMN IF NOT EXISTS metric_commands JSONB NOT NULL DEFAULT '{}';
ALTER TABLE public.iot_site_permissions
    ADD COLUMN IF NOT EXISTS can_manage_assets BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS can_ack_alarm BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE public.protocol_templates ADD COLUMN IF NOT EXISTS revision INT NOT NULL DEFAULT 1;

CREATE OR REPLACE FUNCTION public.iot_template_revision()
RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,public,pg_temp AS $$
BEGIN
    NEW.revision := OLD.revision + 1;
    RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS trg_template_revision ON public.protocol_templates;
CREATE TRIGGER trg_template_revision BEFORE UPDATE ON public.protocol_templates
    FOR EACH ROW EXECUTE FUNCTION public.iot_template_revision();

CREATE TABLE IF NOT EXISTS public.iot_sessions (
    token_hash TEXT PRIMARY KEY,
    account VARCHAR(64) NOT NULL REFERENCES public.iot_users(account) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_iot_sessions_account ON public.iot_sessions(account);
-- Revocations survive gateway restarts, including external directory changes.
CREATE OR REPLACE FUNCTION public.iot_revoke_sessions()
RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog,public,pg_temp AS $$
BEGIN
    IF TG_OP <> 'INSERT' THEN DELETE FROM public.iot_sessions WHERE account=OLD.account; END IF;
    IF TG_OP <> 'DELETE' THEN DELETE FROM public.iot_sessions WHERE account=NEW.account; END IF;
    RETURN NULL;
END $$;
DROP TRIGGER IF EXISTS trg_iot_revoke_sessions ON public.iot_site_permissions;
CREATE TRIGGER trg_iot_revoke_sessions AFTER INSERT OR UPDATE OR DELETE ON public.iot_site_permissions
    FOR EACH ROW EXECUTE FUNCTION public.iot_revoke_sessions();
DROP TRIGGER IF EXISTS trg_iot_user_sessions ON public.iot_users;
CREATE TRIGGER trg_iot_user_sessions AFTER UPDATE OF role, is_active, password_hash ON public.iot_users
    FOR EACH ROW WHEN (OLD.role IS DISTINCT FROM NEW.role OR OLD.is_active IS DISTINCT FROM NEW.is_active OR OLD.password_hash IS DISTINCT FROM NEW.password_hash)
    EXECUTE FUNCTION public.iot_revoke_sessions();
CREATE INDEX IF NOT EXISTS idx_iot_sessions_expiry ON public.iot_sessions(expires_at);

ALTER TABLE public.terminals
    ADD COLUMN IF NOT EXISTS claim_status TEXT NOT NULL DEFAULT 'claimed'
        CHECK (claim_status IN ('claimed','pending_claim')),
    ADD COLUMN IF NOT EXISTS comm_mode TEXT NOT NULL DEFAULT 'always_online',
    ADD COLUMN IF NOT EXISTS report_interval_sec INT NOT NULL DEFAULT 0 CHECK (report_interval_sec >= 0),
    ADD COLUMN IF NOT EXISTS max_missed_reports INT NOT NULL DEFAULT 2 CHECK (max_missed_reports >= 0),
    ADD COLUMN IF NOT EXISTS grace_sec INT NOT NULL DEFAULT 180 CHECK (grace_sec >= 0);
UPDATE public.terminals SET claim_status='pending_claim' WHERE site_id IS NULL AND claim_status <> 'pending_claim';

ALTER TABLE public.frame_anomaly_logs
    ADD COLUMN IF NOT EXISTS device_addr VARCHAR(64),
    ADD COLUMN IF NOT EXISTS site_id BIGINT REFERENCES public.sites(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_anomaly_site_time ON public.frame_anomaly_logs(site_id, occurred_at DESC);

-- Legacy layouts without a known owner are visible only to an administrator until shared.
ALTER TABLE public.ui_layouts
    ADD COLUMN IF NOT EXISTS site_group TEXT NOT NULL DEFAULT 'ALL',
    ADD COLUMN IF NOT EXISTS owner_account TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS is_global BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE public.ui_layouts DROP CONSTRAINT IF EXISTS ui_layouts_layout_key_key;
CREATE UNIQUE INDEX IF NOT EXISTS uq_layout_group_key ON public.ui_layouts(site_group, layout_key);

INSERT INTO public.nocode_tables(table_name, display_name, is_system)
VALUES ('telemetry_records','终端遥测历史',TRUE), ('terminals','终端台账',TRUE)
ON CONFLICT (table_name) DO NOTHING;

-- Auth and session writes use the gateway's dedicated management connection.
REVOKE ALL ON TABLE public.iot_users, public.iot_site_permissions, public.iot_sessions
    FROM iot_app, iot_ingestor, nocobase_user, PUBLIC;
REVOKE ALL ON TABLE public.command_logs, public.frame_anomaly_logs, public.ui_layouts
    FROM nocobase_user, PUBLIC;
REVOKE INSERT, UPDATE, DELETE ON public.command_logs, public.frame_anomaly_logs,
    public.telemetry_records, public.protocol_templates, public.nocode_tables,
    public.nocode_columns, public.field_mappings, public.iot_schema_meta FROM iot_app;
GRANT SELECT ON public.command_logs, public.frame_anomaly_logs TO iot_app;

-- A global reader is not an administrator. Asset changes are a separate capability
-- from visible sites, remote commands and schema editing.
CREATE OR REPLACE FUNCTION public.app_is_global_admin(p_account TEXT DEFAULT public.app_current_account())
RETURNS BOOLEAN LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT EXISTS (SELECT 1 FROM public.iot_users u
        JOIN public.iot_site_permissions sp USING (account)
        WHERE u.account=p_account AND u.is_active AND u.role='global_admin'
          AND sp.allowed_site_group IN ('ALL','*'));
$$;

CREATE OR REPLACE FUNCTION public.app_is_site_id_allowed(p_account TEXT, p_site_id BIGINT)
RETURNS BOOLEAN LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT CASE WHEN p_site_id IS NULL THEN public.app_is_global_admin(p_account)
        ELSE EXISTS (SELECT 1 FROM public.sites s WHERE s.id=p_site_id
            AND public.app_is_account_allowed_site_group(p_account,s.site_group)) END;
$$;

CREATE OR REPLACE FUNCTION public.app_can_manage_group(p_group TEXT, p_layout BOOLEAN DEFAULT FALSE)
RETURNS BOOLEAN LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT public.app_is_global_admin() OR (p_group NOT IN ('ALL','*') AND EXISTS (
        SELECT 1 FROM public.iot_users u JOIN public.iot_site_permissions sp USING (account)
        WHERE u.account=public.app_current_account() AND u.is_active AND u.role <> 'viewer'
          AND sp.allowed_site_group IN (p_group,'ALL','*')
          AND CASE WHEN p_layout THEN sp.can_edit_nocode ELSE sp.can_manage_assets END
    ));
$$;

CREATE OR REPLACE FUNCTION public.app_can_manage_site(p_site BIGINT)
RETURNS BOOLEAN LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
    SELECT public.app_is_global_admin() OR EXISTS (
        SELECT 1 FROM public.sites s WHERE s.id=p_site AND public.app_can_manage_group(s.site_group)
    );
$$;

-- Restrictive policies are ANDed with scope visibility, for writes only.
DO $$
DECLARE
    rel TEXT;
    guard TEXT;
    pol TEXT;
BEGIN
    FOREACH rel IN ARRAY ARRAY['projects','sites','terminals','maintenance_records'] LOOP
        PERFORM public.iot_legacy_readonly(rel);
        guard := CASE rel
            WHEN 'projects' THEN 'public.app_is_global_admin()'
            WHEN 'sites' THEN 'public.app_can_manage_group(site_group)'
            WHEN 'terminals' THEN 'public.app_can_manage_site(site_id)'
            ELSE 'public.app_can_manage_site(COALESCE(site_id, public.app_terminal_site_id(terminal_id))) AND public.app_can_manage_site(public.app_terminal_site_id(terminal_id))'
        END;
        FOREACH pol IN ARRAY ARRAY['iot_scope_insert','iot_scope_update','iot_scope_delete'] LOOP
            EXECUTE format('DROP POLICY IF EXISTS %I ON public.%I',pol,rel);
        END LOOP;
        EXECUTE format('CREATE POLICY iot_scope_insert ON public.%I AS RESTRICTIVE FOR INSERT TO iot_app WITH CHECK (%s)',rel,guard);
        EXECUTE format('CREATE POLICY iot_scope_update ON public.%I AS RESTRICTIVE FOR UPDATE TO iot_app USING (%s) WITH CHECK (%s)',rel,guard,guard);
        EXECUTE format('CREATE POLICY iot_scope_delete ON public.%I AS RESTRICTIVE FOR DELETE TO iot_app USING (%s)',rel,guard);
    END LOOP;
    PERFORM public.iot_legacy_readonly('telemetry_records');
END $$;

DROP POLICY IF EXISTS iot_pending_claim_guard ON public.terminals;
CREATE POLICY iot_pending_claim_guard ON public.terminals AS RESTRICTIVE FOR ALL TO iot_app
    USING (claim_status='claimed' OR public.app_is_global_admin())
    WITH CHECK (claim_status='claimed' OR public.app_is_global_admin());

-- Preserve historical scope across reassignments of a terminal address.
DROP POLICY IF EXISTS rls_command_logs_app_isolation ON public.command_logs;
CREATE POLICY rls_command_logs_app_isolation ON public.command_logs FOR SELECT TO iot_app
    USING (public.app_is_site_id_allowed(public.app_current_account(),site_id));

ALTER TABLE public.frame_anomaly_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.frame_anomaly_logs FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS iot_anomaly_app ON public.frame_anomaly_logs;
CREATE POLICY iot_anomaly_app ON public.frame_anomaly_logs FOR SELECT TO iot_app
    USING (public.app_is_site_id_allowed(public.app_current_account(), site_id));
DROP POLICY IF EXISTS iot_anomaly_svc ON public.frame_anomaly_logs;
CREATE POLICY iot_anomaly_svc ON public.frame_anomaly_logs FOR ALL TO iot_ingestor, iot_migrator
    USING (TRUE) WITH CHECK (TRUE);

ALTER TABLE public.ui_layouts ENABLE ROW LEVEL SECURITY;
ALTER TABLE public.ui_layouts FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS iot_layout_read ON public.ui_layouts;
CREATE POLICY iot_layout_read ON public.ui_layouts FOR SELECT TO iot_app USING (
    public.app_is_global_admin() OR
    (site_group <> 'ALL' AND public.app_is_account_allowed_site_group(public.app_current_account(),site_group)) OR
    (is_global AND site_group='ALL' AND EXISTS (SELECT 1 FROM public.app_allowed_site_groups()))
);
DROP POLICY IF EXISTS iot_layout_write ON public.ui_layouts;
CREATE POLICY iot_layout_write ON public.ui_layouts FOR ALL TO iot_app
    USING (public.app_can_manage_group(site_group,TRUE))
    WITH CHECK (public.app_can_manage_group(site_group,TRUE) AND (NOT is_global OR public.app_is_global_admin()));
DROP POLICY IF EXISTS iot_layout_svc ON public.ui_layouts;
CREATE POLICY iot_layout_svc ON public.ui_layouts FOR ALL TO iot_ingestor, iot_migrator
    USING (TRUE) WITH CHECK (TRUE);

-- Repair legacy business tables even when a previous upgrade already set the
-- version marker. Retain all user columns, records, storage settings and mappings.
DO $$
DECLARE
    b RECORD;
    rel regclass;
BEGIN
    FOR b IN SELECT table_name FROM public.nocode_tables WHERE NOT is_system LOOP
        PERFORM public.nocode_assert_valid_ident(b.table_name, 'business_table');
        rel := to_regclass(format('public.%I',b.table_name));
        IF rel IS NULL THEN
            RAISE EXCEPTION 'Registered business table % does not exist', b.table_name;
        END IF;
        EXECUTE format('ALTER TABLE %s ADD COLUMN IF NOT EXISTS record_uid VARCHAR(64)',rel);
        IF NOT EXISTS (SELECT 1 FROM pg_constraint c JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attname='record_uid'
            WHERE c.conrelid=rel AND c.contype='u' AND c.conkey=ARRAY[a.attnum]) THEN
            EXECUTE format('ALTER TABLE %s ADD UNIQUE (record_uid)', rel);
        END IF;
        PERFORM public.apply_telemetry_partition_rls(b.table_name);
        EXECUTE format('GRANT SELECT ON %s TO iot_app',rel);
        EXECUTE format('GRANT SELECT, INSERT, UPDATE ON %s TO iot_ingestor',rel);
        EXECUTE format('REVOKE INSERT, UPDATE, DELETE ON %s FROM iot_app',rel);
    END LOOP;
END $$;

-- Exclude credentials, audit, layouts and all write operations from the legacy
-- service. Only touch platform-owned relations. Leave its own schema intact.
ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL ON TABLES FROM nocobase_user;
ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL ON SEQUENCES FROM nocobase_user;
ALTER DEFAULT PRIVILEGES IN SCHEMA public REVOKE ALL ON FUNCTIONS FROM nocobase_user;
DO $$
DECLARE
    r RECORD;
BEGIN
    FOR r IN SELECT c.oid::regclass AS obj, c.relkind
        FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
        WHERE n.nspname='public' AND c.relowner='iot_migrator'::regrole AND c.relkind IN ('r','p','S','v')
    LOOP
        IF r.relkind='S' THEN
            EXECUTE format('REVOKE ALL ON SEQUENCE %s FROM nocobase_user',r.obj);
        ELSE
            EXECUTE format('REVOKE INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER ON TABLE %s FROM nocobase_user',r.obj);
        END IF;
    END LOOP;
END $$;
GRANT SELECT ON public.protocol_templates, public.nocode_tables, public.nocode_columns, public.field_mappings TO nocobase_user;
REVOKE EXECUTE ON FUNCTION public.ensure_telemetry_partitions(INT),
    public.prune_expired_telemetry_partitions(INT,TIMESTAMPTZ), public.apply_telemetry_partition_rls(TEXT),
    public.iot_legacy_readonly(TEXT) FROM PUBLIC, nocobase_user, iot_ingestor, iot_app;
REVOKE EXECUTE ON FUNCTION public.nocode_create_business_table(TEXT,TEXT,JSONB),
    public.nocode_add_or_update_column(TEXT,TEXT,TEXT,TEXT,TEXT,INT)
    FROM PUBLIC, nocobase_user, iot_ingestor;
GRANT EXECUTE ON FUNCTION public.nocode_create_business_table(TEXT,TEXT,JSONB),
    public.nocode_add_or_update_column(TEXT,TEXT,TEXT,TEXT,TEXT,INT) TO iot_app;
SELECT set_config('app.in_nocode_fn','0',false);
UPDATE public.iot_schema_meta SET schema_version='2.0.2', init_complete=TRUE, completed_at=NOW() WHERE id=1;
RESET ROLE;
