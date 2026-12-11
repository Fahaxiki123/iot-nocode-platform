-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0)
-- db/optional/enable_timescaledb.sql — 可选 TimescaleDB 超表与列式压缩演进脚本（默认不启用）
--
-- 说明 (V1.2 / V2.0 第 3.2 节):
--   默认交付使用 PostgreSQL 16 原生按月 UTC 分区 (`db/init/02_partitions.sql`) + 180 天保留策略。
--   仅当真实压测后终端规模扩容至 1,000~5,000+ 台全量秒级持久化时，按需切换 TimescaleDB PG16 镜像启用。
-- =============================================================================

/*
CREATE EXTENSION IF NOT EXISTS timescaledb;

CREATE TABLE IF NOT EXISTS telemetry_records_hypertable (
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
    PRIMARY KEY (id, recorded_at),
    UNIQUE (record_uid, recorded_at)
);

SELECT create_hypertable(
    'telemetry_records_hypertable',
    by_range('recorded_at', INTERVAL '7 days'),
    if_not_exists => TRUE
);

ALTER TABLE telemetry_records_hypertable SET (
    timescaledb.compress,
    timescaledb.compress_segmentby = 'device_addr, site_id',
    timescaledb.compress_orderby   = 'recorded_at DESC, id DESC'
);

SELECT add_compression_policy('telemetry_records_hypertable', INTERVAL '7 days', if_not_exists => TRUE);
SELECT add_retention_policy('telemetry_records_hypertable',   INTERVAL '180 days', if_not_exists => TRUE);
*/

SELECT 'TimescaleDB optional script in dry-run/commented mode (native PG16 UTC range partitioning with 180-day retention is active by default).' AS status;
