-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V1.2)
-- 02_partitions.sql — PostgreSQL 16 原生按月时间范围分区遥测历史表与分区维护函数
--
-- 设计依据 (V1.2 第 3.2 节):
--   1. 默认采用 PostgreSQL 16 原生 PARTITION BY RANGE (recorded_at) 按月分区，
--      零外部扩展依赖即可支撑 200 台终端 × 15s 周期 + 变化/告警即时落盘与长周期查询。
--   2. PostgreSQL 分区表约束规范：主键 PRIMARY KEY (id, recorded_at) 必须包含分区键
--      recorded_at，确保各月子分区唯一索引与分区裁剪合法高效。
--   3. 预建复合索引 (device_addr, recorded_at DESC) 与 (site_id, recorded_at DESC)，
--      加速单终端趋势回放与按站点分组聚合导出。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

-- 1. 遥测历史主分区表 (telemetry_records)
CREATE TABLE IF NOT EXISTS telemetry_records (
    id              BIGSERIAL,
    recorded_at     TIMESTAMPTZ      NOT NULL DEFAULT NOW(),
    device_addr     VARCHAR(16)      NOT NULL,
    terminal_id     BIGINT           REFERENCES terminals(id) ON DELETE SET NULL,
    site_id         BIGINT           REFERENCES sites(id) ON DELETE SET NULL,
    cmd_hex         VARCHAR(16)      NOT NULL DEFAULT '0101',
    seq_id          INT              NOT NULL DEFAULT 0,
    temperature     DOUBLE PRECISION,
    pressure        DOUBLE PRECISION,
    flow_rate       DOUBLE PRECISION,
    voltage         DOUBLE PRECISION,
    pump_running    BOOLEAN,
    alarm_code      INT              NOT NULL DEFAULT 0,
    lon             DOUBLE PRECISION,
    lat             DOUBLE PRECISION,
    metrics         JSONB            NOT NULL DEFAULT '{}'::jsonb,
    trigger_reason  VARCHAR(24)      NOT NULL DEFAULT 'periodic',
    CONSTRAINT pk_telemetry_records PRIMARY KEY (id, recorded_at)
) PARTITION BY RANGE (recorded_at);

COMMENT ON TABLE  telemetry_records IS '分散终端遥测历史主分区表（PG16 原生按月 RANGE 分区，支撑定时15s/变化阈值/告警触发/断网WAL补传）';
COMMENT ON COLUMN telemetry_records.trigger_reason IS '落盘触发原因：periodic / on_change / on_alarm / high_freq / wal_backfill / manual';
COMMENT ON COLUMN telemetry_records.metrics IS '扩展无代码动态指标 JSONB 载荷（与无代码新增物理列双写互补）';

-- 2. 面向 200 台终端长周期趋势、站点筛选与告警检索的分区级复合索引
--    PG16 在父分区表上创建索引后，所有存量及后续新建子分区将自动继承构建对应本地索引
CREATE INDEX IF NOT EXISTS idx_telemetry_device_recorded
    ON telemetry_records (device_addr, recorded_at DESC);

CREATE INDEX IF NOT EXISTS idx_telemetry_site_recorded
    ON telemetry_records (site_id, recorded_at DESC);

CREATE INDEX IF NOT EXISTS idx_telemetry_terminal_recorded
    ON telemetry_records (terminal_id, recorded_at DESC);

CREATE INDEX IF NOT EXISTS idx_telemetry_alarm_recorded
    ON telemetry_records (alarm_code, recorded_at DESC)
    WHERE alarm_code > 0;

CREATE INDEX IF NOT EXISTS idx_telemetry_metrics_gin
    ON telemetry_records USING GIN (metrics);

-- 3. 自动按月预建分区辅助函数 ensure_telemetry_partitions(months_ahead INT)
--    覆盖过去 3 个月（兼容断网 WAL 历史补传与跨月回放）、当月及未来 months_ahead 个月，
--    并安全维护兜底 DEFAULT 分区（即使 DEFAULT 分区已有落入新月份的数据也能自动迁移挂载）
CREATE OR REPLACE FUNCTION ensure_telemetry_partitions(months_ahead INT DEFAULT 3)
RETURNS TABLE (
    partition_name TEXT,
    range_start    TIMESTAMPTZ,
    range_end      TIMESTAMPTZ,
    created_new    BOOLEAN
)
LANGUAGE plpgsql
AS $$
DECLARE
    v_safe_ahead   INT := LEAST(GREATEST(COALESCE(months_ahead, 3), 1), 60);
    v_base_month   TIMESTAMPTZ := date_trunc('month', NOW());
    v_offset       INT;
    v_start        TIMESTAMPTZ;
    v_end          TIMESTAMPTZ;
    v_part_name    TEXT;
    v_has_overlap  BOOLEAN;
BEGIN
    FOR v_offset IN -3 .. v_safe_ahead LOOP
        v_start     := v_base_month + make_interval(months => v_offset);
        v_end       := v_start + INTERVAL '1 month';
        v_part_name := format(
            'telemetry_records_y%sm%s',
            to_char(v_start, 'YYYY'),
            to_char(v_start, 'MM')
        );

        IF to_regclass(format('public.%I', v_part_name)) IS NULL THEN
            -- 若兜底默认分区已存在且含有落入 [v_start, v_end) 的补传记录，先暂存移出再挂载新分区
            v_has_overlap := FALSE;
            IF to_regclass('public.telemetry_records_default') IS NOT NULL THEN
                EXECUTE format(
                    'SELECT EXISTS (SELECT 1 FROM public.telemetry_records_default WHERE recorded_at >= %L AND recorded_at < %L)',
                    v_start, v_end
                ) INTO v_has_overlap;
            END IF;

            IF v_has_overlap THEN
                CREATE TEMP TABLE _tmp_telemetry_part_move (LIKE telemetry_records) ON COMMIT DROP;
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

    -- 确保兜底 DEFAULT 分区始终存在，彻底杜绝极端跨年补传报文因缺分区而报错丢包
    IF to_regclass('public.telemetry_records_default') IS NULL THEN
        CREATE TABLE IF NOT EXISTS public.telemetry_records_default
            PARTITION OF public.telemetry_records DEFAULT;
    END IF;
END;
$$;

COMMENT ON FUNCTION ensure_telemetry_partitions(INT) IS '预建当月及未来 N 个月 telemetry_records 分区（含过去 3 个月补传窗口与 DEFAULT 安全兜底分区）';

-- 4. 过期历史分区按保留天数清理辅助函数（配合 storage_policy.retention_days 零膨胀回收磁盘）
CREATE OR REPLACE FUNCTION prune_expired_telemetry_partitions(retention_days INT DEFAULT 90)
RETURNS INT
LANGUAGE plpgsql
AS $$
DECLARE
    v_cutoff_month TIMESTAMPTZ := date_trunc('month', NOW() - make_interval(days => GREATEST(COALESCE(retention_days, 90), 7)));
    v_rec          RECORD;
    v_part_end     TIMESTAMPTZ;
    v_dropped      INT := 0;
BEGIN
    FOR v_rec IN
        SELECT c.relname AS part_name
        FROM pg_inherits i
        JOIN pg_class c ON c.oid = i.inhrelid
        JOIN pg_class p ON p.oid = i.inhparent
        WHERE p.relname = 'telemetry_records'
          AND c.relname ~ '^telemetry_records_y[0-9]{4}m[0-9]{2}$'
    LOOP
        v_part_end := to_timestamp(
            substring(v_rec.part_name FROM 'y([0-9]{4}m[0-9]{2})$'),
            'YYYY"m"MM'
        ) + INTERVAL '1 month';

        IF v_part_end <= v_cutoff_month THEN
            EXECUTE format('DROP TABLE IF EXISTS public.%I', v_rec.part_name);
            v_dropped := v_dropped + 1;
        END IF;
    END LOOP;

    RETURN v_dropped;
END;
$$;

COMMENT ON FUNCTION prune_expired_telemetry_partitions(INT) IS '按保留天数整表清理已过期的遥测历史月度分区，避免大规模 DELETE 造成表膨胀';

-- 5. 容器首次初始化时立即预建过去 3 个月 + 当月 + 未来 6 个月分区
SELECT * FROM ensure_telemetry_partitions(6);
