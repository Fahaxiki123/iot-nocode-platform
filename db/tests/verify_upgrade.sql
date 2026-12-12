-- Disposable fixture only. Test both pre- and post-upgrade tables and future partitions.
DO $$
BEGIN
    IF NOT EXISTS (SELECT FROM public.iot_schema_meta WHERE id=1 AND init_complete AND schema_version='2.0.2') THEN
        RAISE EXCEPTION 'schema not ready';
    END IF;
    IF (SELECT height FROM public.biz_before LIMIT 1) IS DISTINCT FROM 3.25::float8 THEN
        RAISE EXCEPTION 'the pre-upgrade value was lost';
    END IF;
    IF to_regclass('public.legacy_v1_2_users_backup') IS NOT NULL
       AND NOT EXISTS (SELECT FROM public.iot_users WHERE account='legacy_extra' AND NOT is_active AND password_hash='LOCKED_REQUIRE_RESET') THEN
        RAISE EXCEPTION 'a legacy password was mapped to an active demo account';
    END IF;
END $$;

SET ROLE iot_migrator;
SELECT nocode_create_business_table('biz_after','after');
SELECT nocode_add_or_update_column('biz_after','height','height','number','m',10);
SELECT COUNT(*) FROM ensure_telemetry_partitions(8);
INSERT INTO public.iot_users(account,display_name,role,password_hash) VALUES ('test_reader','Reader','viewer','locked');
INSERT INTO public.iot_site_permissions(account,role,allowed_site_group,can_control)
VALUES ('test_reader','viewer','SITE_GROUP_A',FALSE);

SET ROLE iot_ingestor;
INSERT INTO biz_before(record_uid,site_id,height) VALUES('before-1',1,4.75), ('before-3',3,77);
INSERT INTO biz_after(record_uid,site_id,height) VALUES('after-1',1,4.75), ('after-3',3,77);
INSERT INTO biz_after(record_uid,site_id,height) VALUES('after-1',1,1.25) ON CONFLICT(record_uid) DO NOTHING;

SET ROLE iot_app;
BEGIN;
SELECT app_set_current_account('test_reader');
DO $$
BEGIN
    IF (SELECT COUNT(*) FROM biz_before) <> 2 OR (SELECT AVG(height) FROM biz_before) <> 4
        OR (SELECT COUNT(*) FROM biz_after) <> 1 OR EXISTS(SELECT 1 FROM biz_after WHERE site_id<>1) THEN
        RAISE EXCEPTION 'scoped reader observed a missing or cross-group row';
    END IF;
END $$;
COMMIT;

SET ROLE nocobase_user;
DO $$
BEGIN
    IF (SELECT COUNT(*) FROM biz_after) <> 2 OR (SELECT COUNT(*) FROM biz_before) <> 3 THEN
        RAISE EXCEPTION 'legacy read failed';
    END IF;
    BEGIN
        UPDATE public.biz_after SET height=0;
        RAISE EXCEPTION 'legacy business update was allowed';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
    BEGIN
        PERFORM public.nocode_add_or_update_column('biz_before','unexpected','Unexpected','number','',10);
        RAISE EXCEPTION 'legacy business DDL was allowed';
    EXCEPTION WHEN insufficient_privilege THEN NULL;
    END;
END $$;
RESET ROLE;
DO $$
DECLARE
    n INT := 0;
    t RECORD;
BEGIN
    FOR t IN SELECT c.oid,c.relname,c.relrowsecurity,c.relforcerowsecurity FROM pg_class c
        WHERE c.relnamespace='public'::regnamespace AND c.relkind IN ('p','r')
        AND (c.relname IN ('biz_before','biz_after','telemetry_records_default') OR c.relname ~ '^telemetry_records_y[0-9]{4}m[0-9]{2}$')
    LOOP
        n:=n+1;
        IF NOT t.relrowsecurity OR NOT t.relforcerowsecurity OR NOT EXISTS (
            SELECT FROM pg_attribute WHERE attrelid=t.oid AND attname='record_uid' AND NOT attisdropped
        ) OR has_table_privilege('nocobase_user',t.oid,'INSERT,UPDATE,DELETE,TRUNCATE') THEN
            RAISE EXCEPTION 'missing UID/RLS or unexpected legacy write access on %', t.relname;
        END IF;
    END LOOP;
    IF n < 15 THEN RAISE EXCEPTION 'missing future or default partitions: % relations checked',n; END IF;
END $$;
SELECT c.relname, EXISTS(SELECT FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attname='record_uid' AND NOT a.attisdropped) AS uid,
    c.relrowsecurity AS rls, c.relforcerowsecurity AS force_rls, has_table_privilege('nocobase_user',c.oid,'UPDATE') AS legacy_can_write
FROM pg_class c WHERE c.relnamespace='public'::regnamespace AND c.relname IN
('biz_before','biz_after','telemetry_records_default','telemetry_records_y'||to_char(NOW() AT TIME ZONE 'UTC','YYYY"m"MM'))
ORDER BY 1;
