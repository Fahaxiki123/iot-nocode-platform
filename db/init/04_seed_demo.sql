-- =============================================================================
-- 分散终端远程监控与无代码配置平台 (V2.0)
-- 04_seed_demo.sql — 黄金 V2.0 协议字节契约、PBKDF2 真实认证种子、无 GPS 空坐标终端与初始化哨兵
--
-- V2.0 关键加固项:
--   1. 修复 #2 & #16：在 `public.iot_users` / `public.iot_site_permissions` 中写入真实
--      PBKDF2-HMAC-SHA256 (120,000 次迭代) 密码哈希 (`Admin@2026!` / `SiteA@2026!` / `SiteB@2026!`)。
--   2. 修复 #4, #7, #10, #11：严格对齐 V2.0 黄金协议字节契约：
--      - `tpl-14n-default`: `0x0001` (8槽46B上报), `0x0101` (2槽22B下发: pump_switch + target_pressure±0.02),
--        `0x8101` (2槽22B回执: exec_code=1成功 + applied_pressure)，标记 `pending_board_lock`。
--      - `tpl-10n-legacy`: `0x0002` (4槽26B无告警无GPS上报), `0x0003` (1槽14B状态上报),
--        `0x0102` (1槽14B仅启停控制 capabilities=["pump_switch"]，严禁伪造设压)。
--   3. 修复 #6：移除预置 `#42 已生效` 演示假指令日志，确保 `command_logs` 与 `frame_anomaly_logs`
--      初始零假数据，所有回执均源自真实指令交互。
--   4. 修复 #8：修复 PG16 `ROUND((...)::NUMERIC, 2)` 双精度提升报错，并将 `iot_schema_meta.init_complete = TRUE`
--      置于本文件最末尾，作为 `00..04` 全量执行成功的唯一健康判据。
--   5. 修复 #17：包含 2 台 `lon = NULL, lat = NULL` 的无 GPS 终端 (`0x0203`, `0x0302`)，
--      用于验证“位置未知 (N 台)”诚实展示，绝不回退默认坐标。
-- =============================================================================

SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;

SET ROLE iot_migrator;

-- =============================================================================
-- 1. 预置三类真实 PBKDF2-SHA256 认证账号与站点分组权限
--    初始口令:
--      admin           -> Admin@2026!
--      operator_site_a -> SiteA@2026!
--      operator_site_b -> SiteB@2026!
-- =============================================================================

INSERT INTO iot_users (id, account, display_name, role, password_hash, is_active)
VALUES
    (1, 'admin',           '全局系统管理员',   'global_admin',
     'pbkdf2_sha256$120000$73616c745f696f745f61646d696e5f31$d9b2ac48d7a3af1abadb326a22af9fdec54d0bd1e755d3192a04af8adda49ce9', TRUE),
    (2, 'operator_site_a', '一区站点运维专员', 'site_a_operator',
     'pbkdf2_sha256$120000$73616c745f696f745f73697465615f32$c3a37213d050cd27c5c470656dc6897b67831ea0c86f90e81aacfcb07e28cd1b', TRUE),
    (3, 'operator_site_b', '二区站点运维专员', 'site_b_operator',
     'pbkdf2_sha256$120000$73616c745f696f745f73697465625f33$86c43461ea06d81242aeca3bd0776ff927c805bea0feffb02465736434909bd6', TRUE)
ON CONFLICT (account) DO UPDATE
    SET display_name  = EXCLUDED.display_name,
        role          = EXCLUDED.role,
        password_hash = EXCLUDED.password_hash,
        is_active     = EXCLUDED.is_active;

INSERT INTO iot_site_permissions (account, role, allowed_site_group, can_control, can_edit_nocode)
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
     '覆盖太湖南岸取水加压与杭嘉湖平原管网调蓄节点，主用新版 14+4N 协议并兼顾存量无 GPS 终端'),
    (2, 'PRJ-WN-PUMP-02',  '皖南山区泵站群',   '安徽省宣城/黄山山区', '皖南引水工程运维管理处',
     '山区多级高扬程提水泵站群，混合接入新版 14+4N 测控终端与存量 10+4N 老终端')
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
-- 3. 预置 V2.0 黄金契约双协议模板 (tpl-14n-default 与 tpl-10n-legacy)
--    统一标记 spec_status = 'pending_board_lock' (待与真机板端最终锁定)
-- =============================================================================

INSERT INTO protocol_templates (
    id, name, version_type, header_hex, tail_hex, endianness, checksum_algo, commands, is_active, spec_status
)
VALUES
(
    'tpl-14n-default',
    '新版 14+4N 标准测控与严格同号回执协议（待与真机板端最终锁定）',
    '14+4N',
    'AA55',
    '55AA',
    'little',
    'CRC16-MODBUS',
    '[
      {
        "cmdHex": "0x0001",
        "name": "综合遥测含经纬度上报 (8槽/46B)",
        "direction": "up",
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 8,
        "slotCount": 8,
        "expectedN": 8,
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
        "expectedSlots": 2,
        "slotCount": 2,
        "expectedN": 2,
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
        "expectedSlots": 2,
        "slotCount": 2,
        "expectedN": 2,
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
    TRUE,
    'pending_board_lock'
),
(
    'tpl-10n-legacy',
    '旧版 10+4N 存量泵站兼容协议（仅启停能力·待与真机板端最终锁定）',
    '10+4N',
    'AA55',
    '55AA',
    'little',
    'CRC16-MODBUS',
    '[
      {
        "cmdHex": "0x0002",
        "name": "存量设备常规遥测上报 (4槽/26B·无告警无GPS)",
        "direction": "up",
        "specStatus": "pending_board_lock",
        "specStatusLabel": "待与真机板端最终锁定",
        "expectedSlots": 4,
        "slotCount": 4,
        "expectedN": 4,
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
        "expectedSlots": 1,
        "slotCount": 1,
        "expectedN": 1,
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
        "expectedSlots": 1,
        "slotCount": 1,
        "expectedN": 1,
        "slots": [
          {"slotIndex": 0, "fieldKey": "pump_switch", "key": "pump_switch", "label": "水泵启停状态", "name": "水泵启停状态", "dataType": "uint32", "scale": 1.0, "offset": 0.0, "unit": "", "controlWidget": "switch", "controlKind": "switch", "min": 0, "max": 1, "enumLabels": {"0": "停机", "1": "启动"}}
        ],
        "fields": [
          {"slotIndex": 0, "fieldKey": "pump_switch", "key": "pump_switch", "label": "水泵启停状态", "name": "水泵启停状态", "dataType": "uint32", "scale": 1.0, "offset": 0.0, "unit": "", "controlWidget": "switch", "controlKind": "switch", "min": 0, "max": 1, "enumLabels": {"0": "停机", "1": "启动"}}
        ]
      }
    ]'::jsonb,
    TRUE,
    'pending_board_lock'
)
ON CONFLICT (id) DO UPDATE
    SET name          = EXCLUDED.name,
        version_type  = EXCLUDED.version_type,
        header_hex    = EXCLUDED.header_hex,
        tail_hex      = EXCLUDED.tail_hex,
        endianness    = EXCLUDED.endianness,
        checksum_algo = EXCLUDED.checksum_algo,
        commands      = EXCLUDED.commands,
        is_active     = EXCLUDED.is_active,
        spec_status   = EXCLUDED.spec_status;

-- =============================================================================
-- 4. 无代码表结构注册、组合入库策略 (15s定时 + 变化超阈值补存 + 告警即存 + 180天保留) 与字段映射
-- =============================================================================

SELECT set_config('app.in_nocode_fn', '1', false);

INSERT INTO nocode_tables (table_name, display_name, is_system, storage_policy)
VALUES
(
    'telemetry_records',
    '核心终端遥测分区主表',
    TRUE,
    '{
      "mode": "periodic",
      "interval_sec": 15,
      "on_change_enabled": true,
      "delta_threshold": 0.5,
      "delta_thresholds": {"pressure": 0.03, "temperature": 1.5, "flow_rate": 15.0, "voltage": 8.0},
      "on_alarm": true,
      "retention_days": 180,
      "wal_backfill": true
    }'::jsonb
),
(
    'terminals',
    '终端设备实时台账主表',
    TRUE,
    '{
      "mode": "on_change",
      "interval_sec": 15,
      "on_change_enabled": true,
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
    ('telemetry_records', 'lon',          'WGS84经度',     'gps',     '°E',   70),
    ('telemetry_records', 'lat',          'WGS84纬度',     'gps',     '°N',   80)
ON CONFLICT (table_name, col_key) DO UPDATE
    SET display_name = EXCLUDED.display_name,
        data_type    = EXCLUDED.data_type,
        unit         = EXCLUDED.unit,
        sort_order   = EXCLUDED.sort_order;

SELECT set_config('app.in_nocode_fn', '0', false);

-- 调用无代码桥接函数实测创建业务扩展表 (biz_water_quality) 及动态列
SELECT nocode_create_business_table(
    'biz_water_quality',
    '原水与出厂水水质无代码扩展监测表',
    '{"mode": "periodic", "interval_sec": 15, "on_change_enabled": true, "delta_threshold": 0.05, "on_alarm": true, "retention_days": 180, "wal_backfill": true}'::jsonb
);
SELECT nocode_add_or_update_column('biz_water_quality', 'ph_value',          '酸碱度 pH',    'number', 'pH',   10);
SELECT nocode_add_or_update_column('biz_water_quality', 'turbidity_ntu',     '浑浊度',       'number', 'NTU',  20);
SELECT nocode_add_or_update_column('biz_water_quality', 'residual_chlorine', '游离余氯浓度', 'number', 'mg/L', 30);

-- 预置 V2.0 黄金协议命令字到 telemetry_records 物理列及台账经纬度的自动同步映射
INSERT INTO field_mappings (template_id, cmd_hex, field_key, target_table, target_column, sync_to_ledger_gps)
VALUES
    -- 新版 14+4N 0x0001 (8槽完整遥测+GPS)
    ('tpl-14n-default', '0x0001', 'temperature',  'telemetry_records', 'temperature',  FALSE),
    ('tpl-14n-default', '0x0001', 'pressure',     'telemetry_records', 'pressure',     FALSE),
    ('tpl-14n-default', '0x0001', 'flow_rate',    'telemetry_records', 'flow_rate',    FALSE),
    ('tpl-14n-default', '0x0001', 'voltage',      'telemetry_records', 'voltage',      FALSE),
    ('tpl-14n-default', '0x0001', 'pump_running', 'telemetry_records', 'pump_running', FALSE),
    ('tpl-14n-default', '0x0001', 'alarm_code',   'telemetry_records', 'alarm_code',   FALSE),
    ('tpl-14n-default', '0x0001', 'lon',          'telemetry_records', 'lon',          TRUE),
    ('tpl-14n-default', '0x0001', 'lat',          'telemetry_records', 'lat',          TRUE),
    -- 旧版 10+4N 0x0002 (4槽常规遥测，无 flow_rate / alarm_code / GPS)
    ('tpl-10n-legacy',  '0x0002', 'temperature',  'telemetry_records', 'temperature',  FALSE),
    ('tpl-10n-legacy',  '0x0002', 'pressure',     'telemetry_records', 'pressure',     FALSE),
    ('tpl-10n-legacy',  '0x0002', 'voltage',      'telemetry_records', 'voltage',      FALSE),
    ('tpl-10n-legacy',  '0x0002', 'pump_running', 'telemetry_records', 'pump_running', FALSE),
    -- 旧版 10+4N 0x0003 (1槽状态上报)
    ('tpl-10n-legacy',  '0x0003', 'pump_running', 'telemetry_records', 'pump_running', FALSE)
ON CONFLICT (template_id, cmd_hex, field_key, target_table, target_column) DO UPDATE
    SET sync_to_ledger_gps = EXCLUDED.sync_to_ledger_gps;

-- =============================================================================
-- 5. 预置 10 台代表性分散终端台账 (统一 0xXXXX 地址，含 2 台 NULL 无 GPS 位置未知终端 #17)
-- =============================================================================

INSERT INTO terminals (
    id, device_addr, name, project_id, site_id, protocol_version, template_id,
    lon, lat, coord_system, manual_coord_override, location_updated_at,
    online_status, last_seen_at, latest_metrics, firmware_ver, remark
)
VALUES
    -- 站点 1: 太湖南岸一号加压站 (SITE_GROUP_A, 湖州太湖南岸 WGS-84)
    (1,  '0x0101', '太湖取水口1#变频主泵终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1086, 30.8924, 'WGS84', FALSE, NOW() - INTERVAL '3 seconds',
     'online', NOW() - INTERVAL '1 second',
     '{"temperature": 22.4, "pressure": 0.42, "flow_rate": 385.6, "voltage": 381.2, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '主供水变频泵组，GPS自动定位，1s上报+15s组合策略落盘'),

    (2,  '0x0102', '太湖取水口2#恒压备泵终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1125, 30.8941, 'WGS84', FALSE, NOW() - INTERVAL '4 seconds',
     'online', NOW() - INTERVAL '2 seconds',
     '{"temperature": 21.8, "pressure": 0.41, "flow_rate": 362.0, "voltage": 380.5, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '双泵并联运行备泵，GPS自动定位'),

    (3,  '0x0103', '南岸出厂主干管超压监测终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1168, 30.8895, 'WGS84', FALSE, NOW() - INTERVAL '2 seconds',
     'alarm', NOW() - INTERVAL '1 second',
     '{"temperature": 26.9, "pressure": 0.78, "flow_rate": 412.3, "voltage": 379.0, "pump_running": true, "alarm_code": 2}'::jsonb,
     'v2.4.1', '当前触发管网高压告警(alarm_code=2)，验证告警即时入库'),

    (4,  '0x0104', '滨湖大道1#地下阀门井终端', 1, 1, '14+4N', 'tpl-14n-default',
     120.1210, 30.8862, 'WGS84', TRUE, NOW() - INTERVAL '1 day',
     'online', NOW() - INTERVAL '2 seconds',
     '{"temperature": 19.5, "pressure": 0.39, "flow_rate": 210.4, "voltage": 24.2, "pump_running": false, "alarm_code": 0}'::jsonb,
     'v2.3.8', '地下深井无卫星信号，已开启 manual_coord_override 锁定人工测绘 WGS-84 坐标'),

    -- 站点 2: 杭嘉湖平原二号调蓄站 (SITE_GROUP_A, 嘉兴秀洲 WGS-84)
    (5,  '0x0201', '秀洲调蓄池进水总管测控终端', 1, 2, '14+4N', 'tpl-14n-default',
     120.7352, 30.7685, 'WGS84', FALSE, NOW() - INTERVAL '5 seconds',
     'online', NOW() - INTERVAL '1 second',
     '{"temperature": 20.6, "pressure": 0.35, "flow_rate": 295.8, "voltage": 380.1, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '平原调蓄进水主力监测点，GPS自动定位'),

    (6,  '0x0202', '运河支线末端离线检修终端', 1, 2, '14+4N', 'tpl-14n-default',
     120.7420, 30.7630, 'WGS84', FALSE, NOW() - INTERVAL '4 hours',
     'offline', NOW() - INTERVAL '4 hours',
     '{"temperature": 18.2, "pressure": 0.00, "flow_rate": 0.0, "voltage": 0.0, "pump_running": false, "alarm_code": 0}'::jsonb,
     'v2.4.0', '离线终端样本：用于验证 HTTP 409 离线禁止盲控保护与历史采集时间如实展示'),

    (7,  '0x0203', '调蓄站存量10+4N排污泵终端（无GPS模块）', 1, 2, '10+4N', 'tpl-10n-legacy',
     NULL, NULL, 'WGS84', FALSE, NULL,
     'online', NOW() - INTERVAL '3 seconds',
     '{"temperature": 23.1, "pressure": 0.28, "voltage": 380.0, "pump_running": true}'::jsonb,
     'v1.1.2-legacy', '老协议 10+4N 无 GPS 终端 (#17 样本1)：lon/lat 为 NULL，地图诚实归入“位置未知”，仅支持启停不可设压'),

    -- 站点 3: 皖南青弋江三级高位泵站 (SITE_GROUP_B, 安徽宣城泾县 WGS-84)
    (8,  '0x0301', '青弋江一级高扬程提水主泵终端', 2, 3, '14+4N', 'tpl-14n-default',
     118.4265, 30.6954, 'WGS84', FALSE, NOW() - INTERVAL '2 seconds',
     'online', NOW() - INTERVAL '1 second',
     '{"temperature": 24.7, "pressure": 0.64, "flow_rate": 340.2, "voltage": 382.4, "pump_running": true, "alarm_code": 0}'::jsonb,
     'v2.4.1', '二区 SITE_GROUP_B 核心泵站，验证 operator_site_b 专属可见性'),

    (9,  '0x0302', '皖南高位清水池存量10+4N终端（无GPS模块）', 2, 3, '10+4N', 'tpl-10n-legacy',
     NULL, NULL, 'WGS84', FALSE, NULL,
     'online', NOW() - INTERVAL '2 seconds',
     '{"temperature": 19.8, "pressure": 0.51, "voltage": 379.5, "pump_running": true}'::jsonb,
     'v1.0.9-legacy', '老协议 10+4N 无 GPS 终端 (#17 样本2)：lon/lat 为 NULL，待人工现场测绘录入'),

    (10, '0x0303', '山区远端减压阀室离线10+4N终端', 2, 3, '10+4N', 'tpl-10n-legacy',
     118.4392, 30.7035, 'WGS84', TRUE, NOW() - INTERVAL '2 days',
     'offline', NOW() - INTERVAL '6 hours',
     '{"temperature": 16.4, "pressure": 0.12, "voltage": 0.0, "pump_running": false}'::jsonb,
     'v1.0.8-legacy', '山区存量 10+4N 离线终端，已由人工测绘锁定坐标')
ON CONFLICT (device_addr) DO UPDATE
    SET name                  = EXCLUDED.name,
        project_id            = EXCLUDED.project_id,
        site_id               = EXCLUDED.site_id,
        protocol_version      = EXCLUDED.protocol_version,
        template_id           = EXCLUDED.template_id,
        lon                   = EXCLUDED.lon,
        lat                   = EXCLUDED.lat,
        manual_coord_override = EXCLUDED.manual_coord_override,
        location_updated_at   = EXCLUDED.location_updated_at,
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
    (1, 1, 1, '张工', 'routine',     '季度例行巡检：核对电磁流量计零点与 14+4N 固件 CRC16 校验正常',         NOW() - INTERVAL '7 days'),
    (2, 4, 1, '张工', 'calibration', '地下阀门井 RTK 人工测绘校准经纬度 (120.1210, 30.8862) 并开启坐标锁定', NOW() - INTERVAL '1 day'),
    (3, 6, 2, '李工', 'repair',      '运河支线供电抢修停机挂牌，现场确认终端离线期间严禁远控合闸',          NOW() - INTERVAL '3 hours'),
    (4, 8, 3, '王工', 'routine',     '皖南三级泵站高扬程止回阀与压力变送器标定完成',                        NOW() - INTERVAL '2 days')
ON CONFLICT (id) DO NOTHING;

-- =============================================================================
-- 7. 预置分区表遥测历史样本 (telemetry_records)
--    修复 #8: 显式将浮点表达式整体强转为 ::NUMERIC 再调用 ROUND(..., 2)
--    修复 #9 & #17: 10+4N 终端严格写入 flow_rate=NULL, alarm_code=NULL, lon=NULL, lat=NULL
-- =============================================================================

INSERT INTO telemetry_records (
    record_uid, recorded_at, device_addr, terminal_id, site_id, cmd_hex, seq_id,
    temperature, pressure, flow_rate, voltage, pump_running, alarm_code,
    lon, lat, metrics, trigger_reason
)
SELECT
    format('seed-v2-%s-%s', t.device_addr, step_idx),
    NOW() - make_interval(secs => step_idx * 15),
    t.device_addr,
    t.id,
    t.site_id,
    CASE WHEN t.protocol_version = '10+4N' THEN '0x0002' ELSE '0x0001' END,
    CASE WHEN t.protocol_version = '10+4N' THEN 0 ELSE 100 + step_idx END,
    ROUND(
        (COALESCE(public.safe_json_numeric(t.latest_metrics->>'temperature'), 20.0)::DOUBLE PRECISION + sin(step_idx) * 0.4)::NUMERIC,
        2
    )::DOUBLE PRECISION,
    ROUND(
        (COALESCE(public.safe_json_numeric(t.latest_metrics->>'pressure'), 0.30)::DOUBLE PRECISION + cos(step_idx) * 0.015)::NUMERIC,
        3
    )::DOUBLE PRECISION,
    CASE
        WHEN t.protocol_version = '10+4N' THEN NULL
        ELSE ROUND(
            (COALESCE(public.safe_json_numeric(t.latest_metrics->>'flow_rate'), 250.0)::DOUBLE PRECISION + sin(step_idx) * 4.5)::NUMERIC,
            2
        )::DOUBLE PRECISION
    END,
    COALESCE(public.safe_json_numeric(t.latest_metrics->>'voltage')::DOUBLE PRECISION, 380.0),
    COALESCE((t.latest_metrics->>'pump_running')::BOOLEAN, TRUE),
    CASE
        WHEN t.protocol_version = '10+4N' THEN NULL
        WHEN t.device_addr = '0x0103' AND step_idx <= 2 THEN 2
        ELSE 0
    END,
    CASE WHEN t.protocol_version = '10+4N' THEN NULL ELSE t.lon END,
    CASE WHEN t.protocol_version = '10+4N' THEN NULL ELSE t.lat END,
    t.latest_metrics,
    CASE WHEN t.device_addr = '0x0103' AND step_idx <= 2 THEN 'on_alarm' ELSE 'periodic' END
FROM terminals t
CROSS JOIN generate_series(0, 11) AS step_idx
WHERE t.online_status IN ('online', 'alarm')
  AND NOT EXISTS (SELECT 1 FROM telemetry_records LIMIT 1);

-- =============================================================================
-- 8. 预置双模式无代码页面默认布局 (全部显式绑定 0xXXXX 设备地址 — 修复 #1 & Extra #7)
--    注：command_logs 与 frame_anomaly_logs 保持初始空表，杜绝预置 #42 假“已生效”误导 (#6)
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
        {"id": "w-kpi-pressure", "type": "stat_card",      "title": "太湖1#主泵出水压力",   "colSpan": 1, "deviceAddr": "0x0101", "metricKey": "pressure",    "unit": "MPa"},
        {"id": "w-kpi-flow",     "type": "radial_gauge",   "title": "太湖1#主泵瞬时流量",   "colSpan": 1, "deviceAddr": "0x0101", "metricKey": "flow_rate",   "unit": "m³/h", "min": 0, "max": 600},
        {"id": "w-kpi-wn-press", "type": "stat_card",      "title": "皖南一级泵站压力",     "colSpan": 1, "deviceAddr": "0x0301", "metricKey": "pressure",    "unit": "MPa"},
        {"id": "w-ctrl-pump1",   "type": "remote_control", "title": "太湖1#主泵受控启停",   "colSpan": 1, "deviceAddr": "0x0101", "cmdHex": "0x0101"},
        {"id": "w-trend-main",   "type": "trend_chart",    "title": "主干管压力与流量趋势", "colSpan": 2, "deviceAddr": "0x0101", "metricKey": "pressure",    "fields": ["pressure", "flow_rate"]},
        {"id": "w-table-alarms", "type": "detail_table",   "title": "站点终端运行明细",     "colSpan": 2, "deviceAddr": "0x0101", "filterStatus": "all"}
      ]
    }'::jsonb
),
(
    'default_pump_scada',
    'scada',
    '太湖南岸加压泵房工艺自由画布组态（模式B：显式绑定设备防误控）',
    '{
      "canvasWidth": 1200,
      "canvasHeight": 680,
      "backgroundType": "builtin_pump_svg",
      "nodes": [
        {"id": "sc-lamp-0101",  "type": "tri_state_lamp", "label": "1#变频主泵状态",          "x": 6,  "y": 13, "deviceAddr": "0x0101"},
        {"id": "sc-val-press",  "type": "live_readout",   "label": "出水总管压力",            "x": 30, "y": 11, "deviceAddr": "0x0101", "metricKey": "pressure",  "unit": "MPa"},
        {"id": "sc-val-flow",   "type": "live_readout",   "label": "出厂瞬时流量",            "x": 53, "y": 11, "deviceAddr": "0x0101", "metricKey": "flow_rate", "unit": "m³/h"},
        {"id": "sc-alarm-0103", "type": "alarm_tag",      "label": "干管超压告警点",          "x": 75, "y": 12, "deviceAddr": "0x0103"},
        {"id": "sc-ctrl-0101",  "type": "scada_control",  "label": "1#主泵远控(14+4N)",      "x": 3,  "y": 65, "deviceAddr": "0x0101", "cmdHex": "0x0101"},
        {"id": "sc-ctrl-0203",  "type": "scada_control",  "label": "排污泵远控(10+4N仅启停)", "x": 38, "y": 65, "deviceAddr": "0x0203", "cmdHex": "0x0102"},
        {"id": "sc-ctrl-0202",  "type": "scada_control",  "label": "离线支线阀(离线禁控)",    "x": 68, "y": 61, "deviceAddr": "0x0202", "cmdHex": "0x0101"}
      ]
    }'::jsonb
)
ON CONFLICT (layout_key) DO UPDATE
    SET mode        = EXCLUDED.mode,
        title       = EXCLUDED.title,
        config_json = EXCLUDED.config_json;

-- =============================================================================
-- 9. 校准所有 BIGSERIAL 自增序列
-- =============================================================================

SELECT setval(pg_get_serial_sequence('iot_users',            'id'), COALESCE((SELECT MAX(id) FROM iot_users),            1), true);
SELECT setval(pg_get_serial_sequence('iot_site_permissions', 'id'), COALESCE((SELECT MAX(id) FROM iot_site_permissions), 1), true);
SELECT setval(pg_get_serial_sequence('projects',             'id'), COALESCE((SELECT MAX(id) FROM projects),             1), true);
SELECT setval(pg_get_serial_sequence('sites',                'id'), COALESCE((SELECT MAX(id) FROM sites),                1), true);
SELECT setval(pg_get_serial_sequence('terminals',            'id'), COALESCE((SELECT MAX(id) FROM terminals),            1), true);
SELECT setval(pg_get_serial_sequence('maintenance_records',  'id'), COALESCE((SELECT MAX(id) FROM maintenance_records),  1), true);
SELECT setval(pg_get_serial_sequence('nocode_columns',       'id'), COALESCE((SELECT MAX(id) FROM nocode_columns),       1), true);
SELECT setval(pg_get_serial_sequence('field_mappings',       'id'), COALESCE((SELECT MAX(id) FROM field_mappings),       1), true);
SELECT setval(pg_get_serial_sequence('command_logs',         'id'), COALESCE((SELECT MAX(id) FROM command_logs),         1), true);
SELECT setval(pg_get_serial_sequence('frame_anomaly_logs',   'id'), COALESCE((SELECT MAX(id) FROM frame_anomaly_logs),   1), true);
SELECT setval(pg_get_serial_sequence('ui_layouts',           'id'), COALESCE((SELECT MAX(id) FROM ui_layouts),           1), true);
SELECT setval(pg_get_serial_sequence('telemetry_records',    'id'), COALESCE((SELECT MAX(id) FROM telemetry_records),    1), true);

-- =============================================================================
-- 10. 全链路初始化完成原子哨兵（必须保持为整个 00..04 初始化序列的最后一条写入语句！）
-- =============================================================================

INSERT INTO iot_schema_meta (id, schema_version, init_complete, completed_at)
VALUES (1, '2.0.1', TRUE, NOW())
ON CONFLICT (id) DO UPDATE
    SET schema_version = '2.0.1',
        init_complete  = TRUE,
        completed_at   = NOW();

RESET ROLE;
