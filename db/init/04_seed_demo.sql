-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V1.2)
-- 04_seed_demo.sql — 贴合华东水务/山区泵站真实业务场景的演示种子数据
--
-- 包含内容:
--   1. 3 个站点级隔离账号: admin (全局), operator_site_a (SITE_GROUP_A), operator_site_b (SITE_GROUP_B)
--   2. 2 个重点项目: "浙北智慧水务一期"、"皖南山区泵站群"
--   3. 3 个示范站点: 跨 SITE_GROUP_A (太湖南岸/杭嘉湖平原) 与 SITE_GROUP_B (皖南青弋江)
--   4. 2 套预置协议模板: tpl-14n-default (14+4N 含经纬度+SeqID) 与 tpl-10n-legacy (10+4N 含经纬度)
--   5. 无代码表注册、15s 定时+变化+告警入库策略、字段映射及自定义业务扩展表示例
--   6. 10 台带真实 WGS-84 坐标的代表性终端（涵盖在线、告警、离线禁控、人工坐标锁定、新老协议）
--   7. 历史遥测分区样本数据、检修运维记录、指令回执审计样本、坏帧滑动恢复样本及双模式 UI 布局
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

-- =============================================================================
-- 1. 预置三类 RBAC 用户与站点分组权限 (admin / operator_site_a / operator_site_b)
-- =============================================================================

INSERT INTO users (id, account, display_name, role, password_hash, is_active)
VALUES
    (1, 'admin',           '全局系统管理员（全部站点）',       'global_admin',    '$2a$10$iotPlatformDemoAdminHashPlaceholder000000000000000', TRUE),
    (2, 'operator_site_a', '一区站点运维专员（仅浙北片区 A）', 'site_a_operator', '$2a$10$iotPlatformDemoSiteAHashPlaceholder000000000000000', TRUE),
    (3, 'operator_site_b', '二区站点运维专员（仅皖南片区 B）', 'site_b_operator', '$2a$10$iotPlatformDemoSiteBHashPlaceholder000000000000000', TRUE)
ON CONFLICT (account) DO UPDATE
    SET display_name = EXCLUDED.display_name,
        role         = EXCLUDED.role,
        is_active    = EXCLUDED.is_active;

INSERT INTO site_permissions (account, role, allowed_site_group, can_control, can_edit_nocode)
VALUES
    ('admin',           'global_admin',    'ALL',          TRUE, TRUE),
    ('operator_site_a', 'site_a_operator', 'SITE_GROUP_A', TRUE, FALSE),
    ('operator_site_b', 'site_b_operator', 'SITE_GROUP_B', TRUE, FALSE)
ON CONFLICT (account, allowed_site_group) DO UPDATE
    SET role            = EXCLUDED.role,
        can_control     = EXCLUDED.can_control,
        can_edit_nocode = EXCLUDED.can_edit_nocode;

-- =============================================================================
-- 2. 预置项目台账 (2 个项目) 与站点台账 (3 个站点，跨 SITE_GROUP_A / SITE_GROUP_B)
-- =============================================================================

INSERT INTO projects (id, code, name, region, owner_org, remark)
VALUES
    (1, 'PRJ-ZB-WATER-01', '浙北智慧水务一期', '浙江省湖州/嘉兴片区', '浙北水务集团调度中心',
     '覆盖太湖南岸取水加压与杭嘉湖平原管网调蓄节点，主用新版 14+4N 协议并验证秒级大屏与离线瓦片'),
    (2, 'PRJ-WN-PUMP-02',  '皖南山区泵站群',   '安徽省宣城/黄山山区', '皖南引水工程运维管理处',
     '山区多级高扬程提水泵站群，混合接入新版 14+4N 测控终端与存量 10+4N 改造终端')
ON CONFLICT (code) DO UPDATE
    SET name      = EXCLUDED.name,
        region    = EXCLUDED.region,
        owner_org = EXCLUDED.owner_org,
        remark    = EXCLUDED.remark;

INSERT INTO sites (id, project_id, code, name, address, site_group, contact_person)
VALUES
    (1, 1, 'SITE-ZB-A01', '太湖南岸一号加压站',     '浙江省湖州市吴兴区滨湖大道 108 号', 'SITE_GROUP_A', '张工 (13805720101)'),
    (2, 1, 'SITE-ZB-A02', '杭嘉湖平原二号调蓄站',   '浙江省嘉兴市秀洲区运河西路 66 号',  'SITE_GROUP_A', '李工 (13805730202)'),
    (3, 2, 'SITE-WN-B01', '皖南青弋江三级高位泵站', '安徽省宣城市泾县青弋江东路 19 号',  'SITE_GROUP_B', '王工 (13905630301)')
ON CONFLICT (code) DO UPDATE
    SET project_id     = EXCLUDED.project_id,
        name           = EXCLUDED.name,
        address        = EXCLUDED.address,
        site_group     = EXCLUDED.site_group,
        contact_person = EXCLUDED.contact_person;

-- =============================================================================
-- 3. 预置双版本协议模板 (tpl-14n-default 与 tpl-10n-legacy，均含 GPS lon/lat 槽位)
-- =============================================================================

INSERT INTO protocol_templates (
    id, name, version_type, header_hex, tail_hex, endianness, checksum_algo, commands, is_active
)
VALUES
(
    'tpl-14n-default',
    '新版 14+4N 标准测控与同号回执协议模板',
    '14+4N',
    'AA55',
    '55AA',
    'little',
    'CRC16-MODBUS',
    '[
      {
        "cmdHex": "0101",
        "name": "综合遥测含经纬度周期上报",
        "direction": "uplink",
        "slotCount": 8,
        "expectedN": 8,
        "fields": [
          {"slotIndex": 0, "key": "temperature",  "fieldKey": "temperature",  "name": "水温/机温",   "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°C",   "gpsRole": ""},
          {"slotIndex": 1, "key": "pressure",     "fieldKey": "pressure",     "name": "出水压力",    "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa",  "gpsRole": ""},
          {"slotIndex": 2, "key": "flow_rate",    "fieldKey": "flow_rate",    "name": "瞬时流量",    "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "m³/h", "gpsRole": ""},
          {"slotIndex": 3, "key": "voltage",      "fieldKey": "voltage",      "name": "供电电压",    "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "V",    "gpsRole": ""},
          {"slotIndex": 4, "key": "pump_running", "fieldKey": "pump_running", "name": "水泵运行状态", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",     "gpsRole": ""},
          {"slotIndex": 5, "key": "alarm_code",   "fieldKey": "alarm_code",   "name": "告警状态码",  "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": "",     "gpsRole": ""},
          {"slotIndex": 6, "key": "lon",          "fieldKey": "lon",          "name": "终端WGS84经度","dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°",    "gpsRole": "lon", "gpsFormat": "float_deg", "coordSystem": "WGS84"},
          {"slotIndex": 7, "key": "lat",          "fieldKey": "lat",          "name": "终端WGS84纬度","dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "°",    "gpsRole": "lat", "gpsFormat": "float_deg", "coordSystem": "WGS84"}
        ]
      },
      {
        "cmdHex": "0201",
        "name": "远程启停与目标压力控制下发",
        "direction": "downlink",
        "slotCount": 2,
        "expectedN": 2,
        "fields": [
          {"slotIndex": 0, "key": "target_pump_state",        "fieldKey": "target_pump_state",        "name": "水泵启停控制字", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": ""},
          {"slotIndex": 1, "key": "target_pressure_setpoint", "fieldKey": "target_pressure_setpoint", "name": "目标压力设定值", "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": "MPa"}
        ]
      },
      {
        "cmdHex": "8201",
        "name": "同请求号控制执行回执帧",
        "direction": "receipt",
        "slotCount": 2,
        "expectedN": 2,
        "fields": [
          {"slotIndex": 0, "key": "exec_result_code", "fieldKey": "exec_result_code", "name": "执行结果码(1=已生效)", "dataType": "uint32",  "scale": 1.0, "offset": 0.0, "unit": ""},
          {"slotIndex": 1, "key": "applied_value",    "fieldKey": "applied_value",    "name": "实际生效回读值",       "dataType": "float32", "scale": 1.0, "offset": 0.0, "unit": ""}
        ]
      }
    ]'::jsonb,
    TRUE
),
(
    'tpl-10n-legacy',
    '旧版 10+4N 存量泵站兼容协议模板',
    '10+4N',
    'AA55',
    '55AA',
    'little',
    'CRC16-MODBUS',
    '[
      {
        "cmdHex": "0101",
        "name": "存量设备遥测含GPS上报(无帧长无SeqID)",
        "direction": "uplink",
        "slotCount": 6,
        "expectedN": 6,
        "fields": [
          {"slotIndex": 0, "key": "temperature",  "fieldKey": "temperature",  "name": "机柜温度(×0.1)", "dataType": "int32",   "scale": 0.1,  "offset": 0.0, "unit": "°C",   "gpsRole": ""},
          {"slotIndex": 1, "key": "pressure",     "fieldKey": "pressure",     "name": "出水压力(×0.01)","dataType": "int32",   "scale": 0.01, "offset": 0.0, "unit": "MPa",  "gpsRole": ""},
          {"slotIndex": 2, "key": "flow_rate",    "fieldKey": "flow_rate",    "name": "瞬时流量(×0.1)", "dataType": "int32",   "scale": 0.1,  "offset": 0.0, "unit": "m³/h", "gpsRole": ""},
          {"slotIndex": 3, "key": "pump_running", "fieldKey": "pump_running", "name": "水泵运行状态",   "dataType": "uint32",  "scale": 1.0,  "offset": 0.0, "unit": "",     "gpsRole": ""},
          {"slotIndex": 4, "key": "lon",          "fieldKey": "lon",          "name": "终端经度",       "dataType": "float32", "scale": 1.0,  "offset": 0.0, "unit": "°",    "gpsRole": "lon", "gpsFormat": "float_deg", "coordSystem": "WGS84"},
          {"slotIndex": 5, "key": "lat",          "fieldKey": "lat",          "name": "终端纬度",       "dataType": "float32", "scale": 1.0,  "offset": 0.0, "unit": "°",    "gpsRole": "lat", "gpsFormat": "float_deg", "coordSystem": "WGS84"}
        ]
      },
      {
        "cmdHex": "0201",
        "name": "存量设备继电器启停控制(依赖回读核对)",
        "direction": "downlink",
        "slotCount": 1,
        "expectedN": 1,
        "fields": [
          {"slotIndex": 0, "key": "target_pump_state", "fieldKey": "target_pump_state", "name": "水泵启停控制字", "dataType": "uint32", "scale": 1.0, "offset": 0.0, "unit": ""}
        ]
      }
    ]'::jsonb,
    TRUE
)
ON CONFLICT (id) DO UPDATE
    SET name          = EXCLUDED.name,
        version_type  = EXCLUDED.version_type,
        header_hex    = EXCLUDED.header_hex,
        tail_hex      = EXCLUDED.tail_hex,
        endianness    = EXCLUDED.endianness,
        checksum_algo = EXCLUDED.checksum_algo,
        commands      = EXCLUDED.commands,
        is_active     = EXCLUDED.is_active;

-- =============================================================================
-- 4. 无代码表结构注册、15s 定时+变化+告警入库策略与字段映射
-- =============================================================================

-- 顶层 SQL 使用 SELECT set_config(...) 临时静音初始化通知，避免种子装载时无谓触发通知
SELECT set_config('app.in_nocode_fn', '1', false);

INSERT INTO nocode_tables (table_name, display_name, is_system, storage_policy)
VALUES
(
    'telemetry_records',
    '终端综合遥测历史主表',
    TRUE,
    '{
      "mode": "periodic",
      "interval_sec": 15,
      "delta_threshold": 0.5,
      "on_alarm": true,
      "retention_days": 90,
      "wal_backfill": true
    }'::jsonb
),
(
    'terminals',
    '终端设备实时台账表',
    TRUE,
    '{
      "mode": "on_change",
      "interval_sec": 15,
      "delta_threshold": 0.0001,
      "on_alarm": true,
      "retention_days": 365,
      "wal_backfill": true
    }'::jsonb
)
ON CONFLICT (table_name) DO UPDATE
    SET display_name   = EXCLUDED.display_name,
        storage_policy = EXCLUDED.storage_policy;

INSERT INTO nocode_columns (table_name, col_key, display_name, data_type, unit, sort_order)
VALUES
    ('telemetry_records', 'temperature',  '水温/机柜温度', 'number',  '°C',   10),
    ('telemetry_records', 'pressure',     '管网出水压力',  'number',  'MPa',  20),
    ('telemetry_records', 'flow_rate',    '瞬时供水流量',  'number',  'm³/h', 30),
    ('telemetry_records', 'voltage',      '终端供电电压',  'number',  'V',    40),
    ('telemetry_records', 'pump_running', '水泵运行状态',  'boolean', '',     50),
    ('telemetry_records', 'alarm_code',   '告警状态码',    'integer', '',     60),
    ('telemetry_records', 'lon',          'WGS84经度',     'gps',     '°',    70),
    ('telemetry_records', 'lat',          'WGS84纬度',     'gps',     '°',    80)
ON CONFLICT (table_name, col_key) DO UPDATE
    SET display_name = EXCLUDED.display_name,
        data_type    = EXCLUDED.data_type,
        unit         = EXCLUDED.unit,
        sort_order   = EXCLUDED.sort_order;

SELECT set_config('app.in_nocode_fn', '0', false);

-- 调用无代码桥接函数实测创建一张业务扩展表 (biz_water_quality) 及动态列
SELECT nocode_create_business_table(
    'biz_water_quality',
    '原水与出厂水水质无代码扩展监测表',
    '{"mode": "periodic", "interval_sec": 15, "delta_threshold": 0.05, "on_alarm": true, "retention_days": 180, "wal_backfill": true}'::jsonb
);
SELECT nocode_add_or_update_column('biz_water_quality', 'ph_value',          '酸碱度 pH',   'number', 'pH',   10);
SELECT nocode_add_or_update_column('biz_water_quality', 'turbidity_ntu',     '浑浊度',      'number', 'NTU',  20);
SELECT nocode_add_or_update_column('biz_water_quality', 'residual_chlorine', '游离余氯浓度', 'number', 'mg/L', 30);

-- 预置协议字段到 telemetry_records 物理列及台账经纬度的自动同步映射
INSERT INTO field_mappings (template_id, cmd_hex, field_key, target_table, target_column, sync_to_ledger_gps)
VALUES
    -- 新版 14+4N 映射
    ('tpl-14n-default', '0101', 'temperature',  'telemetry_records', 'temperature',  FALSE),
    ('tpl-14n-default', '0101', 'pressure',     'telemetry_records', 'pressure',     FALSE),
    ('tpl-14n-default', '0101', 'flow_rate',    'telemetry_records', 'flow_rate',    FALSE),
    ('tpl-14n-default', '0101', 'voltage',      'telemetry_records', 'voltage',      FALSE),
    ('tpl-14n-default', '0101', 'pump_running', 'telemetry_records', 'pump_running', FALSE),
    ('tpl-14n-default', '0101', 'alarm_code',   'telemetry_records', 'alarm_code',   FALSE),
    ('tpl-14n-default', '0101', 'lon',          'telemetry_records', 'lon',          TRUE),
    ('tpl-14n-default', '0101', 'lat',          'telemetry_records', 'lat',          TRUE),
    -- 旧版 10+4N 映射
    ('tpl-10n-legacy',  '0101', 'temperature',  'telemetry_records', 'temperature',  FALSE),
    ('tpl-10n-legacy',  '0101', 'pressure',     'telemetry_records', 'pressure',     FALSE),
    ('tpl-10n-legacy',  '0101', 'flow_rate',    'telemetry_records', 'flow_rate',    FALSE),
    ('tpl-10n-legacy',  '0101', 'pump_running', 'telemetry_records', 'pump_running', FALSE),
    ('tpl-10n-legacy',  '0101', 'lon',          'telemetry_records', 'lon',          TRUE),
    ('tpl-10n-legacy',  '0101', 'lat',          'telemetry_records', 'lat',          TRUE)
ON CONFLICT (template_id, cmd_hex, field_key, target_table, target_column) DO UPDATE
    SET sync_to_ledger_gps = EXCLUDED.sync_to_ledger_gps;

-- =============================================================================
-- 5. 预置 10 台代表性分散终端台账 (含 WGS-84 坐标、在线/告警/离线禁控与新老协议混合)
-- =============================================================================

INSERT INTO terminals (
    id, device_addr, name, project_id, site_id, protocol_version, template_id,
    lon, lat, coord_system, manual_coord_override, location_updated_at,
    online_status, last_seen_at, latest_metrics, firmware_ver, remark
)
VALUES
    -- 站点 1: 太湖南岸一号加压站 (SITE_GROUP_A, 湖州太湖南岸 WGS-84)
    (1,  '0101', '太湖取水口1#变频主泵终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1086, 30.8924, 'WGS84', FALSE, NOW() - INTERVAL '3 seconds',
     'online', NOW() - INTERVAL '1 second',
     '{"temperature": 22.4, "pressure": 0.42, "flow_rate": 385.6, "voltage": 381.2, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '主供水变频泵组，1s上报+15s落盘'),

    (2,  '0102', '太湖取水口2#恒压备泵终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1125, 30.8941, 'WGS84', FALSE, NOW() - INTERVAL '4 seconds',
     'online', NOW() - INTERVAL '2 seconds',
     '{"temperature": 21.8, "pressure": 0.41, "flow_rate": 362.0, "voltage": 380.5, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '双泵并联运行备泵'),

    (3,  '0103', '南岸出厂主干管超压监测终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1168, 30.8895, 'WGS84', FALSE, NOW() - INTERVAL '2 seconds',
     'alarm', NOW() - INTERVAL '1 second',
     '{"temperature": 26.9, "pressure": 0.78, "flow_rate": 412.3, "voltage": 379.0, "pump_running": true, "alarm_code": 2}'::jsonb,
     'v2.4.1', '当前触发管网高压告警(alarm_code=2)，验证告警即时入库与地图闪烁高亮'),

    (4,  '0104', '滨湖大道1#地下阀门井终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1210, 30.8862, 'WGS84', TRUE, NOW() - INTERVAL '1 day',
     'online', NOW() - INTERVAL '2 seconds',
     '{"temperature": 19.5, "pressure": 0.39, "flow_rate": 210.4, "voltage": 24.2, "pump_running": false, "alarm_code": 0}'::jsonb,
     'v2.3.8', '地下深井 GPS 弱信号，已开启 manual_coord_override 锁定人工测绘 WGS-84 坐标'),

    -- 站点 2: 杭嘉湖平原二号调蓄站 (SITE_GROUP_A, 嘉兴秀洲 WGS-84)
    (5,  '0201', '秀洲调蓄池进水总管测控终端', 1, 2, '14+4N', 'tpl-14n-default',
     120.7352, 30.7685, 'WGS84', FALSE, NOW() - INTERVAL '5 seconds',
     'online', NOW() - INTERVAL '1 second',
     '{"temperature": 20.6, "pressure": 0.35, "flow_rate": 295.8, "voltage": 380.1, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '平原调蓄进水主力监测点'),

    (6,  '0202', '运河支线末端离线检修终端', 1, 2, '14+4N', 'tpl-14n-default',
     120.7420, 30.7630, 'WGS84', FALSE, NOW() - INTERVAL '4 hours',
     'offline', NOW() - INTERVAL '4 hours',
     '{"temperature": 18.2, "pressure": 0.00, "flow_rate": 0.0, "voltage": 0.0, "pump_running": false, "alarm_code": 0}'::jsonb,
     'v2.4.0', '离线终端样本：用于验证 HTTP 409 离线禁止盲控保护与最后采集时间如实展示'),

    (7,  '0203', '调蓄站存量10+4N排污泵终端', 1, 2, '10+4N', 'tpl-10n-legacy',
     120.7388, 30.7712, 'WGS84', FALSE, NOW() - INTERVAL '6 seconds',
     'online', NOW() - INTERVAL '3 seconds',
     '{"temperature": 23.1, "pressure": 0.28, "flow_rate": 118.5, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v1.1.2-legacy', '老协议 10+4N 在线终端：控制回执采用状态回读核对(当前值已核对)'),

    -- 站点 3: 皖南青弋江三级高位泵站 (SITE_GROUP_B, 安徽宣城泾县 WGS-84)
    (8,  '0301', '青弋江一级高扬程提水主泵终端', 2, 3, '14+4N', 'tpl-14n-default',
     118.4265, 30.6954, 'WGS84', FALSE, NOW() - INTERVAL '2 seconds',
     'online', NOW() - INTERVAL '1 second',
     '{"temperature": 24.7, "pressure": 0.64, "flow_rate": 340.2, "voltage": 382.4, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '二区 SITE_GROUP_B 核心泵站，验证 operator_site_b 专属可见性'),

    (9,  '0302', '皖南高位清水池存量10+4N终端', 2, 3, '10+4N', 'tpl-10n-legacy',
     118.4318, 30.6989, 'WGS84', FALSE, NOW() - INTERVAL '5 seconds',
     'online', NOW() - INTERVAL '2 seconds',
     '{"temperature": 19.8, "pressure": 0.51, "flow_rate": 164.0, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v1.0.9-legacy', '皖南山区一期遗留 10+4N 终端'),

    (10, '0303', '山区远端减压阀室离线10+4N终端', 2, 3, '10+4N', 'tpl-10n-legacy',
     118.4392, 30.7035, 'WGS84', TRUE, NOW() - INTERVAL '2 days',
     'offline', NOW() - INTERVAL '6 hours',
     '{"temperature": 16.4, "pressure": 0.12, "flow_rate": 0.0, "pump_running": false, "alarm_code": 0}'::jsonb,
     'v1.0.8-legacy', '山区 4G 弱覆盖离线终端，验证 SITE_GROUP_B 离线禁控')
ON CONFLICT (device_addr) DO UPDATE
    SET name                  = EXCLUDED.name,
        project_id            = EXCLUDED.project_id,
        site_id               = EXCLUDED.site_id,
        protocol_version      = EXCLUDED.protocol_version,
        template_id           = EXCLUDED.template_id,
        lon                   = EXCLUDED.lon,
        lat                   = EXCLUDED.lat,
        manual_coord_override = EXCLUDED.manual_coord_override,
        online_status         = EXCLUDED.online_status,
        last_seen_at          = EXCLUDED.last_seen_at,
        latest_metrics        = EXCLUDED.latest_metrics,
        firmware_ver          = EXCLUDED.firmware_ver,
        remark                = EXCLUDED.remark;

-- =============================================================================
-- 6. 预置现场检修运维人工台账记录 (maintenance_records)
-- =============================================================================

INSERT INTO maintenance_records (id, terminal_id, site_id, maintainer, record_type, summary, handled_at)
VALUES
    (1, 1, 1, '张工', 'routine',     '季度例行巡检：核对电磁流量计零点与14+4N固件CRC16校验正常',          NOW() - INTERVAL '7 days'),
    (2, 4, 1, '张工', 'calibration', '地下阀门井RTK人工测绘校准经纬度(120.1210, 30.8862)并开启坐标锁定', NOW() - INTERVAL '1 day'),
    (3, 6, 2, '李工', 'repair',      '运河支线供电抢修停机挂牌，现场确认终端离线期间严禁远控合闸',       NOW() - INTERVAL '3 hours'),
    (4, 8, 3, '王工', 'routine',     '皖南三级泵站高扬程止回阀与压力变送器标定完成',                     NOW() - INTERVAL '2 days')
ON CONFLICT (id) DO NOTHING;

-- =============================================================================
-- 7. 预置分区表遥测历史样本 (telemetry_records) — 验证跨站点趋势查询与同口径导出
-- =============================================================================

INSERT INTO telemetry_records (
    recorded_at, device_addr, terminal_id, site_id, cmd_hex, seq_id,
    temperature, pressure, flow_rate, voltage, pump_running, alarm_code,
    lon, lat, metrics, trigger_reason
)
SELECT
    NOW() - make_interval(secs => step_idx * 15),
    t.device_addr,
    t.id,
    t.site_id,
    '0101',
    100 + step_idx,
    ROUND(((t.latest_metrics->>'temperature')::NUMERIC + sin(step_idx) * 0.4), 2)::DOUBLE PRECISION,
    ROUND(((t.latest_metrics->>'pressure')::NUMERIC    + cos(step_idx) * 0.015), 3)::DOUBLE PRECISION,
    ROUND(((t.latest_metrics->>'flow_rate')::NUMERIC   + sin(step_idx) * 4.5), 2)::DOUBLE PRECISION,
    COALESCE((t.latest_metrics->>'voltage')::DOUBLE PRECISION, 24.0),
    COALESCE((t.latest_metrics->>'pump_running')::BOOLEAN, TRUE),
    CASE WHEN t.device_addr = '0103' AND step_idx <= 2 THEN 2 ELSE 0 END,
    t.lon,
    t.lat,
    t.latest_metrics,
    CASE WHEN t.device_addr = '0103' AND step_idx <= 2 THEN 'on_alarm' ELSE 'periodic' END
FROM terminals t
CROSS JOIN generate_series(0, 11) AS step_idx
WHERE t.online_status IN ('online', 'alarm')
  AND NOT EXISTS (SELECT 1 FROM telemetry_records LIMIT 1);

-- =============================================================================
-- 8. 预置指令回执审计样本 (command_logs) 与 异常报文滑动恢复样本 (frame_anomaly_logs)
-- =============================================================================

INSERT INTO command_logs (
    command_uid, device_addr, protocol_version, cmd_hex, seq_id, action_label,
    payload_json, raw_hex, receipt_status, receipt_label, retry_count, issued_by, issued_at, confirmed_at
)
VALUES
    ('cmd-demo-14n-ok-001', '0101', '14+4N', '0201', 42, '启动1#主泵并设压 0.42MPa',
     '{"target_pump_state": 1, "target_pressure_setpoint": 0.42}'::jsonb,
     'AA551600010101022A00010000008FC2D53EC56A55AA',
     'applied_confirmed', '已生效', 0, 'admin',
     NOW() - INTERVAL '25 minutes', NOW() - INTERVAL '25 minutes' + INTERVAL '180 milliseconds'),

    ('cmd-demo-10n-rb-002', '0203', '10+4N', '0201', 0, '存量排污泵合闸控制',
     '{"target_pump_state": 1}'::jsonb,
     'AA5503020102010000009D4455AA',
     'verified_readback', '当前值已核对', 0, 'operator_site_a',
     NOW() - INTERVAL '18 minutes', NOW() - INTERVAL '18 minutes' + INTERVAL '1200 milliseconds'),

    ('cmd-demo-offline-409', '0202', '14+4N', '0201', 0, '离线终端尝试启动拦截',
     '{"target_pump_state": 1}'::jsonb,
     '',
     'rejected_offline', '终端离线 · 禁止盲控', 0, 'operator_site_a',
     NOW() - INTERVAL '10 minutes', NULL),

    ('cmd-demo-timeout-004', '0301', '14+4N', '0201', 43, '山区弱网压力微调 0.65MPa',
     '{"target_pump_state": 1, "target_pressure_setpoint": 0.65}'::jsonb,
     'AA551600010301022B00010000006666263F18A955AA',
     'unknown_or_timeout', '本次执行未知 / 超时', 1, 'operator_site_b',
     NOW() - INTERVAL '6 minutes', NULL)
ON CONFLICT (command_uid) DO NOTHING;

INSERT INTO frame_anomaly_logs (id, occurred_at, source_addr, transport, reason, raw_hex)
VALUES
    (1, NOW() - INTERVAL '15 minutes', '10.64.12.18:51320', 'tcp', 'bad_length',
     'AA550A0001010101000055AA'),
    (2, NOW() - INTERVAL '12 minutes', '10.64.12.18:51320', 'tcp', 'bad_length',
     'AA55840301010101010055AA'),
    (3, NOW() - INTERVAL '8 minutes',  '10.64.19.45:49200', 'tcp', 'crc_mismatch',
     'AA55120001030101050000002041FFFF55AA')
ON CONFLICT (id) DO NOTHING;

-- =============================================================================
-- 9. 预置双模式无代码页面默认布局 (模式A响应式网格积木 & 模式B工业组态自由画布)
-- =============================================================================

INSERT INTO ui_layouts (layout_key, mode, title, config_json)
VALUES
(
    'default_grid_overview',
    'grid',
    '水务泵站群响应式网格监控页（模式A：PC四列/手机自动单列）',
    '{
      "columns": 4,
      "mobileBreakpoint": 768,
      "widgets": [
        {"id": "w-kpi-pressure", "type": "metric_card",  "title": "太湖1#主泵出水压力", "span": 1, "deviceAddr": "0101", "field": "pressure",    "unit": "MPa"},
        {"id": "w-kpi-flow",     "type": "gauge_ring",   "title": "太湖1#主泵瞬时流量", "span": 1, "deviceAddr": "0101", "field": "flow_rate",   "unit": "m³/h", "min": 0, "max": 600},
        {"id": "w-kpi-wn-press", "type": "metric_card",  "title": "皖南一级泵站压力",   "span": 1, "deviceAddr": "0301", "field": "pressure",    "unit": "MPa"},
        {"id": "w-ctrl-pump1",   "type": "control_card", "title": "1#主泵受控启停",     "span": 1, "deviceAddr": "0101", "cmdHex": "0201"},
        {"id": "w-trend-main",   "type": "trend_chart",  "title": "主干管压力与流量趋势", "span": 2, "deviceAddr": "0101", "fields": ["pressure", "flow_rate"]},
        {"id": "w-table-alarms", "type": "detail_table", "title": "在线与告警终端明细", "span": 2, "filterStatus": "all"}
      ]
    }'::jsonb
),
(
    'default_pump_scada',
    'scada',
    '太湖南岸加压泵房工艺自由画布组态（模式B：底图坐标拖拽）',
    '{
      "canvasWidth": 1200,
      "canvasHeight": 680,
      "backgroundType": "builtin_pump_svg",
      "nodes": [
        {"id": "sc-lamp-0101",  "type": "status_lamp",   "label": "1#变频主泵",   "x": 240, "y": 290, "deviceAddr": "0101"},
        {"id": "sc-val-press",  "type": "live_value",    "label": "出水总管压力", "x": 540, "y": 185, "deviceAddr": "0101", "field": "pressure",  "unit": "MPa"},
        {"id": "sc-val-flow",   "type": "live_value",    "label": "出厂瞬时流量", "x": 760, "y": 185, "deviceAddr": "0101", "field": "flow_rate", "unit": "m³/h"},
        {"id": "sc-alarm-0103", "type": "alarm_badge",   "label": "干管超压监测", "x": 880, "y": 310, "deviceAddr": "0103"},
        {"id": "sc-ctrl-0101",  "type": "scada_control", "label": "1#主泵远控",   "x": 240, "y": 430, "deviceAddr": "0101", "cmdHex": "0201"},
        {"id": "sc-ctrl-0202",  "type": "scada_control", "label": "离线支线阀(禁控演示)", "x": 540, "y": 430, "deviceAddr": "0202", "cmdHex": "0201"}
      ]
    }'::jsonb
)
ON CONFLICT (layout_key) DO UPDATE
    SET mode        = EXCLUDED.mode,
        title       = EXCLUDED.title,
        config_json = EXCLUDED.config_json;

-- =============================================================================
-- 10. 校准所有显式插入过 ID 的 BIGSERIAL 自增序列，防止后续 API / NocoBase 新增报主键冲突
-- =============================================================================

SELECT setval(pg_get_serial_sequence('users',               'id'), COALESCE((SELECT MAX(id) FROM users),               1), true);
SELECT setval(pg_get_serial_sequence('site_permissions',    'id'), COALESCE((SELECT MAX(id) FROM site_permissions),    1), true);
SELECT setval(pg_get_serial_sequence('projects',            'id'), COALESCE((SELECT MAX(id) FROM projects),            1), true);
SELECT setval(pg_get_serial_sequence('sites',               'id'), COALESCE((SELECT MAX(id) FROM sites),               1), true);
SELECT setval(pg_get_serial_sequence('terminals',           'id'), COALESCE((SELECT MAX(id) FROM terminals),           1), true);
SELECT setval(pg_get_serial_sequence('maintenance_records', 'id'), COALESCE((SELECT MAX(id) FROM maintenance_records), 1), true);
SELECT setval(pg_get_serial_sequence('nocode_columns',      'id'), COALESCE((SELECT MAX(id) FROM nocode_columns),      1), true);
SELECT setval(pg_get_serial_sequence('field_mappings',      'id'), COALESCE((SELECT MAX(id) FROM field_mappings),      1), true);
SELECT setval(pg_get_serial_sequence('command_logs',        'id'), COALESCE((SELECT MAX(id) FROM command_logs),        1), true);
SELECT setval(pg_get_serial_sequence('frame_anomaly_logs',  'id'), COALESCE((SELECT MAX(id) FROM frame_anomaly_logs),  1), true);
SELECT setval(pg_get_serial_sequence('ui_layouts',          'id'), COALESCE((SELECT MAX(id) FROM ui_layouts),          1), true);
SELECT setval(pg_get_serial_sequence('telemetry_records',   'id'), COALESCE((SELECT MAX(id) FROM telemetry_records),   1), true);
