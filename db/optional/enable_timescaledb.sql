-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V1.2)
-- db/optional/enable_timescaledb.sql — 可选 TimescaleDB 超表与列式压缩演进脚本（默认不启用）
--
-- 架构策略说明 (V1.2 第 3.2 节):
--   1. 第一阶段及 200 台终端标准交付默认使用 `postgres:16-alpine` 原生按月 RANGE 分区
--      (`db/init/02_partitions.sql`)，配合“1秒内存快照 + 15秒定时/变化/告警解耦落盘”，
--      单机性能与容量已绰绰有余，无需引入额外扩展运维复杂度。
--   2. 仅当经过压测 (`node simulator/bench_200_terminals.mjs`) 验证后，面临以下场景时，
--      方可按需切换至 `timescale/timescaledb:latest-pg16` 镜像并人工审阅执行本可选脚本：
--        a) 终端规模扩容至 1,000 ~ 5,000+ 台且要求全量 1 秒级高频持久化；
--        b) 历史遥测保留期延长至 1~3 年且需要 85%+ 历史冷数据列式压缩比。
--
-- 启用前置条件:
--   1. 将 docker-compose.yml 中 postgres-db 镜像替换为 `timescale/timescaledb:2.17.2-pg16`
--   2. 确保 postgresql.conf 中已包含 `shared_preload_libraries = 'timescaledb'`
--   3. 取消下方 SQL 注释后，由 DBA 在维护窗口执行。
-- =============================================================================

/*
-- 步骤 1: 加载 TimescaleDB 扩展
CREATE EXTENSION IF NOT EXISTS timescaledb;

-- 步骤 2: 创建面向超大规模高频写入的 TimescaleDB 超表 (telemetry_records_hypertable)
--         （若需平滑替换原生分区表，可在停写窗口将原表重命名为 telemetry_records_native_bak 后回灌）
CREATE TABLE IF NOT EXISTS telemetry_records_hypertable (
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
    PRIMARY KEY (id, recorded_at)
);

-- 按 7 天一个 Chunk 切分时间超表
SELECT create_hypertable(
    'telemetry_records_hypertable',
    by_range('recorded_at', INTERVAL '7 days'),
    if_not_exists => TRUE
);

CREATE INDEX IF NOT EXISTS idx_ts_telemetry_device_time
    ON telemetry_records_hypertable (device_addr, recorded_at DESC);

CREATE INDEX IF NOT EXISTS idx_ts_telemetry_site_time
    ON telemetry_records_hypertable (site_id, recorded_at DESC);

-- 步骤 3: 开启列式压缩（按 device_addr, site_id 分段，7 天前历史 Chunk 自动压缩）
ALTER TABLE telemetry_records_hypertable SET (
    timescaledb.compress,
    timescaledb.compress_segmentby = 'device_addr, site_id',
    timescaledb.compress_orderby   = 'recorded_at DESC, id DESC'
);

SELECT add_compression_policy(
    'telemetry_records_hypertable',
    compress_after => INTERVAL '7 days',
    if_not_exists  => TRUE
);

-- 步骤 4: 配置 180 天自动冷数据淘汰策略
SELECT add_retention_policy(
    'telemetry_records_hypertable',
    drop_after    => INTERVAL '180 days',
    if_not_exists => TRUE
);
*/

SELECT 'TimescaleDB optional script loaded in dry-run/commented mode (native PG16 partitioning is active by default per V1.2 Section 3.2).' AS status;
