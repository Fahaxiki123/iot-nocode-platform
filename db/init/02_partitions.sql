-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0)
-- 02_partitions.sql — PostgreSQL 16 原生按月 UTC 时间范围分区遥测表与 WAL 安全分区维护
--
-- V2.0 关键加固项:
--   1. 修复 #9 双重雷区：`alarm_code`、`pump_running`、`temperature`、`pressure`、`flow_rate`、
--      `voltage`、`lon`、`lat` 全部设为可空 (NULLABLE)，确保旧协议 10+4N 无告警码/无GPS报文
--      写入 SQL NULL 时绝不触发 23502 NOT NULL 拒写与 WAL 死锁。
--   2. 修复 #12 WAL 幂等回放：新增 `record_uid VARCHAR(64)` 与分区级唯一约束
--      `UNIQUE (record_uid, recorded_at)`，支撑崩溃重启后 `ON CONFLICT (record_uid, recorded_at) DO NOTHING`。
--   3. 修复 #13 稳定分页与排序：补充 `(recorded_at DESC, id DESC)` 确定性联合索引。
--   4. 修复 #19 & #32 分区边界与 WAL 保护：统一使用显式 UTC 月份边界 (`AT TIME ZONE 'UTC'`)；
--      迁移 `telemetry_records_default` 重叠行前加 `LOCK TABLE ... IN ACCESS EXCLUSIVE MODE`；
--      `prune_expired_telemetry_partitions(p_retention_days INT DEFAULT 180, p_min_unreplayed_ts TIMESTAMPTZ DEFAULT NULL)`
--      自动保护尚未回放完毕的 WAL 最早时间戳所在分区不被误删。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

SET ROLE iot_migrator;

-- 1. 遥测历史主分区表 (telemetry_records)
CREATE TABLE IF NOT EXISTS telemetry_records (
    id              BIGSERIAL,
    record_uid      VARCHAR(64),
    recorded_at     TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    device_addr     VARCHAR(16)      NOT NULL,
    terminal_id     BIGINT           REFERENCES terminals(id) ON DELETE SET NULL,
    site_id         BIGINT           REFERENCES sites(id) ON DELETE SET NULL,
    cmd_hex         VARCHAR(16)      NOT NULL DEFAULT '0x0001',
    seq_id          INT              NOT NULL DEFAULT 0,
    temperature     DOUBLE PRECISION,
    pressure        DOUBLE PRECISION,
    flow_rate       DOUBLE PRECISION,
    voltage         DOUBLE PRECISION,
    pump_running    BOOLEAN,
    alarm_code      INT,
    lon             DOUBLE PRECISION,
    lat             DOUBLE PRECISION,
    metrics         JSONB            NOT NULL DEFAULT '{}'::jsonb,
    trigger_reason  VARCHAR(24)      NOT NULL DEFAULT 'periodic',
    CONSTRAINT pk_telemetry_records   PRIMARY KEY (id, recorded_at),
    CONSTRAINT uq_telemetry_record_uid UNIQUE (record_uid, recorded_at)
) PARTITION BY RANGE (recorded_at);

COMMENT ON TABLE  telemetry_records IS '分散终端遥测历史主分区表（PG16 原生按月 UTC RANGE 分区，支持 record_uid 幂等补传与可空字段精确落盘）';
COMMENT ON COLUMN telemetry_records.record_uid IS '网关生成的确定性幂等标识，支撑 WAL 重放去重 ON CONFLICT (record_uid, recorded_at) DO NOTHING';
COMMENT ON COLUMN telemetry_records.alarm_code IS '可空告警状态码：14+4N 正常为 0 / 告警 >0；10+4N 无告警槽位时精确存为 NULL';
COMMENT ON COLUMN telemetry_records.trigger_reason IS '落盘触发原因：periodic / on_change / on_alarm / alarm_recovery / high_freq / wal_backfill';

-- 2. 面向确定性分页 (ORDER BY recorded_at DESC, id DESC)、单设备/站点长区间查询与 JSONB 检索的分区索引
CREATE INDEX IF NOT EXISTS idx_telemetry_recorded_id_desc
    ON telemetry_records (recorded_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_telemetry_device_recorded
    ON telemetry_records (device_addr, recorded_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_telemetry_site_recorded
    ON telemetry_records (site_id, recorded_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_telemetry_terminal_recorded
    ON telemetry_records (terminal_id, recorded_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_telemetry_alarm_recorded
    ON telemetry_records (alarm_code, recorded_at DESC)
    WHERE alarm_code > 0;

CREATE INDEX IF NOT EXISTS idx_telemetry_metrics_gin
    ON telemetry_records USING GIN (metrics);

-- 3. 自动按 UTC 月份预建分区辅助函数 ensure_telemetry_partitions(months_ahead INT)
CREATE OR REPLACE FUNCTION ensure_telemetry_partitions(months_ahead INT DEFAULT 6)
RETURNS TABLE (
    partition_name TEXT,
    range_start    TIMESTAMPTZ,
    range_end      TIMESTAMPTZ,
    created_new    BOOLEAN
)
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public, pg_temp
AS $$
DECLARE
    v_safe_ahead      INT       := LEAST(GREATEST(COALESCE(months_ahead, 6), 1), 60);
    v_base_month_utc  TIMESTAMP := date_trunc('month', NOW() AT TIME ZONE 'UTC');
    v_month_utc       TIMESTAMP;
    v_offset          INT;
    v_start           TIMESTAMPTZ;
    v_end             TIMESTAMPTZ;
    v_part_name       TEXT;
    v_has_overlap     BOOLEAN;
BEGIN
    FOR v_offset IN -3 .. v_safe_ahead LOOP
        v_month_utc := v_base_month_utc + make_interval(months => v_offset);
        v_start     := v_month_utc AT TIME ZONE 'UTC';
        v_end       := (v_month_utc + INTERVAL '1 month') AT TIME ZONE 'UTC';
        v_part_name := format(
            'telemetry_records_y%sm%s',
            to_char(v_month_utc, 'YYYY'),
            to_char(v_month_utc, 'MM')
        );

        IF to_regclass(format('public.%I', v_part_name)) IS NULL THEN
            v_has_overlap := FALSE;

            IF to_regclass('public.telemetry_records_default') IS NOT NULL THEN
                -- 加排他表锁，确保检查重叠行、迁出与挂载新子分区全过程原子串行，无并发漏网写入
                EXECUTE 'LOCK TABLE public.telemetry_records_default IN ACCESS EXCLUSIVE MODE';
                EXECUTE format(
                    'SELECT EXISTS (SELECT 1 FROM public.telemetry_records_default WHERE recorded_at >= %L AND recorded_at < %L)',
                    v_start, v_end
                ) INTO v_has_overlap;
            END IF;

            IF v_has_overlap THEN
                CREATE TEMP TABLE _tmp_telemetry_part_move (LIKE public.telemetry_records) ON COMMIT DROP;
                INSERT INTO _tmp_telemetry_part_move
                SELECT * FROM public.telemetry_records_default
                WHERE recorded_at >= v_start AND recorded_at < v_end;

                DELETE FROM public.telemetry_records_default
                WHERE recorded_at >= v_start AND recorded_at < v_end;

                EXECUTE format(
                    'CREATE TABLE IF NOT EXISTS public.%I PARTITION OF public.telemetry_records FOR VALUES FROM (%L) TO (%L)',
                    v_part_name, v_start, v_end
                );

                INSERT INTO public.telemetry_records
                SELECT * FROM _tmp_telemetry_part_move;
                DROP TABLE _tmp_telemetry_part_move;
            ELSE
                EXECUTE format(
                    'CREATE TABLE IF NOT EXISTS public.%I PARTITION OF public.telemetry_records FOR VALUES FROM (%L) TO (%L)',
                    v_part_name, v_start, v_end
                );
            END IF;

            EXECUTE format(
                'GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.%I TO iot_app, iot_ingestor',
                v_part_name
            );

            EXECUTE format('GRANT SELECT ON TABLE public.%I TO nocobase_user', v_part_name);
            IF to_regprocedure('public.apply_telemetry_partition_rls(text)') IS NOT NULL THEN
                PERFORM public.apply_telemetry_partition_rls(v_part_name);
            END IF;

            partition_name := v_part_name;
            range_start    := v_start;
            range_end      := v_end;
            created_new    := TRUE;
            RETURN NEXT;
        ELSE
            partition_name := v_part_name;
            range_start    := v_start;
            range_end      := v_end;
            created_new    := FALSE;
            RETURN NEXT;
        END IF;
    END LOOP;

    -- 确保兜底 DEFAULT 分区始终存在并完成最小角色授权
    IF to_regclass('public.telemetry_records_default') IS NULL THEN
        CREATE TABLE IF NOT EXISTS public.telemetry_records_default
            PARTITION OF public.telemetry_records DEFAULT;
        GRANT SELECT, INSERT, UPDATE, DELETE ON TABLE public.telemetry_records_default
            TO iot_app, iot_ingestor;
        GRANT SELECT ON TABLE public.telemetry_records_default TO nocobase_user;
        IF to_regprocedure('public.apply_telemetry_partition_rls(text)') IS NOT NULL THEN
            PERFORM public.apply_telemetry_partition_rls('telemetry_records_default');
        END IF;
    END IF;
END;
$$;

COMMENT ON FUNCTION ensure_telemetry_partitions(INT) IS '按显式 UTC 月份边界预建过去3个月+当月+未来N个月分区（含排他锁安全迁移 DEFAULT 分区重叠行）';

-- 4. 感知未回放 WAL 最早时间戳的过期分区安全清理函数 (#19)
CREATE OR REPLACE FUNCTION prune_expired_telemetry_partitions(
    p_retention_days     INT         DEFAULT 180,
    p_min_unreplayed_ts  TIMESTAMPTZ DEFAULT NULL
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
    -- 若本地 WAL 仍积压有未回放历史记录，绝不删除早于或包含 p_min_unreplayed_ts 所在月份的分区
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

COMMENT ON FUNCTION prune_expired_telemetry_partitions(INT, TIMESTAMPTZ) IS '按默认 180 天保留策略并结合未回放 WAL 最早时间戳保护，安全整表清理已过期遥测分区';

-- 5. 初始化时立即预建过去 3 个月 + 当月 + 未来 6 个月 UTC 分区
SELECT * FROM ensure_telemetry_partitions(6);

RESET ROLE;
