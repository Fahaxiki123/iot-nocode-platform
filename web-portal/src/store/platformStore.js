import { reactive, computed } from 'vue';
import {
  createDefaultProtocolTemplates,
  decodeHexPreviewLocal
} from '../utils/protocolCodec.js';

export const ACCOUNT_OPTIONS = [
  {
    account: 'admin',
    label: 'admin · 全局管理员 (全部站点)',
    shortLabel: '全局管理员 (全部站点)',
    roleBadge: '全局视野 · ALL',
    allowedGroups: ['SITE_GROUP_A', 'SITE_GROUP_B']
  },
  {
    account: 'operator_site_a',
    label: 'operator_site_a · 一区站点专员 (仅 SITE_GROUP_A)',
    shortLabel: '一区专员 · SITE_GROUP_A',
    roleBadge: '数据隔离 · 仅一区(A)',
    allowedGroups: ['SITE_GROUP_A']
  },
  {
    account: 'operator_site_b',
    label: 'operator_site_b · 二区站点专员 (仅 SITE_GROUP_B)',
    shortLabel: '二区专员 · SITE_GROUP_B',
    roleBadge: '数据隔离 · 仅二区(B)',
    allowedGroups: ['SITE_GROUP_B']
  }
];

export const RECEIPT_META = {
  applied_confirmed: {
    label: '已生效',
    badgeClass: 'badge-online',
    desc: '14+4N 收到同 SeqID 执行回执确认'
  },
  verified_readback: {
    label: '当前值已核对',
    badgeClass: 'badge-info',
    desc: '10+4N 无请求号，通过后续上报值回读比对一致'
  },
  unknown_or_timeout: {
    label: '本次执行未知 / 超时',
    badgeClass: 'badge-warn',
    desc: '规定时间内未收到同号回执或回读值未吻合'
  },
  rejected_offline: {
    label: '离线禁控拒绝',
    badgeClass: 'badge-alarm',
    desc: '终端处于离线状态，网关 HTTP 409 拒绝盲控'
  },
  pending: {
    label: '等待回执...',
    badgeClass: 'badge-purple',
    desc: '指令已发出，正在等待终端同号回执或回读'
  }
};

/* ---------- Seed Demo Data for Graceful Standalone Fallback ---------- */
function createSeedDemoData() {
  const now = Date.now();
  const projects = [
    {
      id: 1,
      code: 'PRJ-ZB-01',
      name: '浙北智慧水务一期',
      region: '浙江省湖州/嘉兴片区',
      ownerOrg: '浙北水务集团调度中心',
      remark: '平原河网取水与梯级增压泵站群 (SITE_GROUP_A)'
    },
    {
      id: 2,
      code: 'PRJ-WN-02',
      name: '皖南山区泵站群',
      region: '安徽省宣城/黄山片区',
      ownerOrg: '皖南山地供水运营公司',
      remark: '高扬程山地加压与调蓄站点群 (SITE_GROUP_B)'
    }
  ];

  const sites = [
    {
      id: 101,
      projectId: 1,
      code: 'SITE-A01',
      name: '湖州太湖取水一泵站',
      address: '湖州市吴兴区滨湖大道 18 号',
      siteGroup: 'SITE_GROUP_A',
      contactPerson: '沈工 (13805720101)'
    },
    {
      id: 102,
      projectId: 1,
      code: 'SITE-A02',
      name: '嘉兴南湖平原增压二站',
      address: '嘉兴市秀洲区运河东路 66 号',
      siteGroup: 'SITE_GROUP_A',
      contactPerson: '周工 (13805730202)'
    },
    {
      id: 201,
      projectId: 2,
      code: 'SITE-B01',
      name: '宣城敬亭山高位泵站',
      address: '宣城市宣州区水阳江北大道 89 号',
      siteGroup: 'SITE_GROUP_B',
      contactPerson: '许工 (13905630101)'
    },
    {
      id: 202,
      projectId: 2,
      code: 'SITE-B02',
      name: '黄山徽州调蓄加压站',
      address: '黄山市徽州区丰乐河路 12 号',
      siteGroup: 'SITE_GROUP_B',
      contactPerson: '程工 (13905590202)'
    }
  ];

  const terminals = [];
  const baseCoords = [
    { siteId: 101, projectId: 1, siteGroup: 'SITE_GROUP_A', baseLon: 120.115, baseLat: 30.892, prefix: '太湖取水' },
    { siteId: 102, projectId: 1, siteGroup: 'SITE_GROUP_A', baseLon: 120.755, baseLat: 30.762, prefix: '嘉兴增压' },
    { siteId: 201, projectId: 2, siteGroup: 'SITE_GROUP_B', baseLon: 118.758, baseLat: 30.952, prefix: '敬亭高位' },
    { siteId: 202, projectId: 2, siteGroup: 'SITE_GROUP_B', baseLon: 118.336, baseLat: 29.826, prefix: '徽州调蓄' }
  ];

  let idx = 1;
  for (let s = 0; s < baseCoords.length; s++) {
    const sc = baseCoords[s];
    for (let k = 1; k <= 8; k++) {
      const isLegacy = k % 4 === 0;
      const isOffline = k === 7;
      const isAlarm = k === 3;
      const addrHex = `0x${(s + 1).toString(16).padStart(2, '0')}${k.toString(16).padStart(2, '0')}`.toUpperCase();
      const lon = Number((sc.baseLon + (k - 4) * 0.048 + (s % 2) * 0.015).toFixed(6));
      const lat = Number((sc.baseLat + ((k % 3) - 1) * 0.042).toFixed(6));
      const seenTs = isOffline
        ? new Date(now - (18 + k * 4) * 60 * 1000).toISOString()
        : new Date(now - k * 200).toISOString();

      terminals.push({
        id: idx,
        deviceAddr: addrHex,
        name: `${sc.prefix}#${k}号终端`,
        projectId: sc.projectId,
        siteId: sc.siteId,
        siteGroup: sc.siteGroup,
        protocolVersion: isLegacy ? '10+4N' : '14+4N',
        templateId: isLegacy ? 'tpl-10n-legacy' : 'tpl-14n-default',
        lon,
        lat,
        coordSystem: 'WGS84',
        manualCoordOverride: false,
        locationUpdatedAt: seenTs,
        onlineStatus: isOffline ? 'offline' : 'online',
        alarmActive: !isOffline && isAlarm,
        alarmCode: !isOffline && isAlarm ? 102 : 0,
        alarmMessage: !isOffline && isAlarm ? '出口管网超压告警 (>0.72MPa)' : '',
        lastSeenAt: seenTs,
        firmwareVer: isLegacy ? 'v1.0.8-legacy' : 'v2.4.1-seq',
        remark: isOffline ? '4G APN 信号盲区待巡检' : isLegacy ? '存量 10+4N 终端' : '标准 14+4N 自动定位终端',
        latestMetrics: {
          temperature: Number((22.5 + (idx % 7) * 1.4).toFixed(2)),
          pressure: isAlarm ? 0.76 : Number((0.36 + (idx % 5) * 0.05).toFixed(3)),
          flow_rate: isOffline ? 0 : Number((95 + (idx % 9) * 14.5).toFixed(1)),
          voltage: Number((23.8 + (idx % 4) * 0.25).toFixed(2)),
          pump_running: isOffline ? 0 : 1,
          alarm_code: !isOffline && isAlarm ? 102 : 0
        }
      });
      idx++;
    }
  }

  const maintenanceRecords = [
    {
      id: 501,
      terminalId: 3,
      deviceAddr: '0x0103',
      siteId: 101,
      siteGroup: 'SITE_GROUP_A',
      maintainer: '沈工',
      recordType: '告警复核',
      summary: '核查出水压力变送器零点漂移，清理引压管滤网',
      handledAt: new Date(now - 3600 * 1000 * 5).toISOString()
    },
    {
      id: 502,
      terminalId: 7,
      deviceAddr: '0x0107',
      siteId: 101,
      siteGroup: 'SITE_GROUP_A',
      maintainer: '周工',
      recordType: '通信巡检',
      summary: '太湖取水#7号终端天线馈线进水导致离线，已排期更换定向天线',
      handledAt: new Date(now - 3600 * 1000 * 2).toISOString()
    },
    {
      id: 503,
      terminalId: 19,
      deviceAddr: '0x0303',
      siteId: 201,
      siteGroup: 'SITE_GROUP_B',
      maintainer: '许工',
      recordType: '定检校准',
      summary: '皖南敬亭高位#3号终端 WGS-84 现场 RTK 坐标复测一致',
      handledAt: new Date(now - 3600 * 1000 * 8).toISOString()
    }
  ];

  const nocodeTables = [
    {
      tableName: 'telemetry_records',
      displayName: '核心终端遥测分区主表 (PG16 按月分区)',
      isSystem: true,
      storagePolicy: {
        mode: 'periodic',
        periodicIntervalSec: 15,
        onChangeEnabled: true,
        deltaThreshold: 0.05,
        onAlarmImmediate: true,
        retentionDays: 365,
        offlineWalBackfill: true
      },
      columns: [
        { colKey: 'temperature', displayName: '出水温度', dataType: '数值', unit: '℃', sortOrder: 1 },
        { colKey: 'pressure', displayName: '管网压力', dataType: '数值', unit: 'MPa', sortOrder: 2 },
        { colKey: 'flow_rate', displayName: '瞬时流量', dataType: '数值', unit: 'm³/h', sortOrder: 3 },
        { colKey: 'voltage', displayName: '供电电压', dataType: '数值', unit: 'V', sortOrder: 4 },
        { colKey: 'pump_running', displayName: '主泵运行开关', dataType: '开关', unit: '', sortOrder: 5 },
        { colKey: 'lon', displayName: '终端经度(WGS84)', dataType: '经纬度', unit: '°E', sortOrder: 6 },
        { colKey: 'lat', displayName: '终端纬度(WGS84)', dataType: '经纬度', unit: '°N', sortOrder: 7 }
      ]
    },
    {
      tableName: 'pump_energy_daily',
      displayName: '泵站能耗与水质扩展表 (无代码自建)',
      isSystem: false,
      storagePolicy: {
        mode: 'periodic',
        periodicIntervalSec: 15,
        onChangeEnabled: false,
        deltaThreshold: 0.1,
        onAlarmImmediate: true,
        retentionDays: 180,
        offlineWalBackfill: true
      },
      columns: [
        { colKey: 'turbidity', displayName: '原水浊度', dataType: '数值', unit: 'NTU', sortOrder: 1 },
        { colKey: 'residual_chlorine', displayName: '余氯浓度', dataType: '数值', unit: 'mg/L', sortOrder: 2 },
        { colKey: 'valve_open_flag', displayName: '电动蝶阀到位', dataType: '开关', unit: '', sortOrder: 3 }
      ]
    }
  ];

  const mappings = [
    { id: 1, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'temperature', targetTable: 'telemetry_records', targetColumn: 'temperature', syncToLedgerGps: false },
    { id: 2, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'pressure', targetTable: 'telemetry_records', targetColumn: 'pressure', syncToLedgerGps: false },
    { id: 3, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'flow_rate', targetTable: 'telemetry_records', targetColumn: 'flow_rate', syncToLedgerGps: false },
    { id: 4, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'pump_running', targetTable: 'telemetry_records', targetColumn: 'pump_running', syncToLedgerGps: false },
    { id: 5, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'lon', targetTable: 'telemetry_records', targetColumn: 'lon', syncToLedgerGps: true },
    { id: 6, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'lat', targetTable: 'telemetry_records', targetColumn: 'lat', syncToLedgerGps: true },
    { id: 7, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'temperature', targetTable: 'telemetry_records', targetColumn: 'temperature', syncToLedgerGps: false },
    { id: 8, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'pressure', targetTable: 'telemetry_records', targetColumn: 'pressure', syncToLedgerGps: false }
  ];

  const commandLogs = [
    {
      id: 901,
      commandUid: 'CMD-14N-0042',
      deviceAddr: '0x0101',
      protocolVersion: '14+4N',
      cmdHex: '0x0101',
      seqId: 42,
      actionLabel: '远程启泵 + 稳压设定 0.48 MPa',
      receiptStatus: 'applied_confirmed',
      receiptLabel: '已生效',
      retryCount: 0,
      issuedBy: 'admin',
      issuedAt: new Date(now - 180000).toISOString(),
      confirmedAt: new Date(now - 179650).toISOString()
    },
    {
      id: 902,
      commandUid: 'CMD-10N-0019',
      deviceAddr: '0x0104',
      protocolVersion: '10+4N',
      cmdHex: '0x0102',
      seqId: 0,
      actionLabel: '存量终端启泵开关 (无序号回读)',
      receiptStatus: 'verified_readback',
      receiptLabel: '当前值已核对',
      retryCount: 0,
      issuedBy: 'operator_site_a',
      issuedAt: new Date(now - 120000).toISOString(),
      confirmedAt: new Date(now - 117800).toISOString()
    },
    {
      id: 903,
      commandUid: 'CMD-OFF-0007',
      deviceAddr: '0x0107',
      protocolVersion: '14+4N',
      cmdHex: '0x0101',
      seqId: 0,
      actionLabel: '离线终端尝试远程启泵 (防盲控拦截)',
      receiptStatus: 'rejected_offline',
      receiptLabel: '离线禁控拒绝',
      retryCount: 0,
      issuedBy: 'admin',
      issuedAt: new Date(now - 65000).toISOString(),
      confirmedAt: null
    }
  ];

  const anomalyLogs = [
    {
      id: 701,
      occurredAt: new Date(now - 95000).toISOString(),
      sourceAddr: '10.64.12.18:49210',
      transport: 'TCP',
      reason: 'crc_mismatch',
      recoveryAction: '滑动 1 字节重同步成功，后续帧 0 丢失',
      rawHex: 'AA 55 16 00 01 01 01 81 2A 00 01 00 00 00 F6 28 F5 3E DE AD 55 AA'
    },
    {
      id: 702,
      occurredAt: new Date(now - 240000).toISOString(),
      sourceAddr: '10.64.12.31:51004',
      transport: 'TCP',
      reason: 'bad_length',
      recoveryAction: '非法帧长 FrameLen=900 (>512)，滑动 1B 恢复同步',
      rawHex: 'AA 55 84 03 01 02 01 00 11 00 00 00 55 AA'
    }
  ];

  return {
    projects,
    sites,
    terminals,
    maintenanceRecords,
    nocodeTables,
    mappings,
    commandLogs,
    anomalyLogs
  };
}

/* ---------- Normalization Helpers ---------- */
function extractList(payload, candidateKeys = ['data', 'items', 'rows', 'list', 'terminals', 'snapshots', 'tables', 'protocols', 'mappings', 'logs', 'anomalies']) {
  if (Array.isArray(payload)) return payload;
  if (!payload || typeof payload !== 'object') return [];
  for (const k of candidateKeys) {
    if (Array.isArray(payload[k])) return payload[k];
  }
  return [];
}

export function normalizeAddr(addr) {
  if (addr === undefined || addr === null || String(addr).trim() === '') return '0x0101';
  if (typeof addr === 'number') {
    return '0x' + (addr & 0xffff).toString(16).toUpperCase().padStart(4, '0');
  }
  const s = String(addr).trim();
  if (/^0x[0-9a-fA-F]{1,4}$/i.test(s)) {
    return '0x' + s.slice(2).toUpperCase().padStart(4, '0');
  }
  if (/^[0-9a-fA-F]{1,4}$/.test(s)) {
    return '0x' + s.toUpperCase().padStart(4, '0');
  }
  return s.toUpperCase();
}

function normalizeTerminal(raw, siteMapById = {}) {
  const siteId = raw.siteId ?? raw.site_id ?? 101;
  const siteObj = siteMapById[siteId];
  const rawMetrics = raw.latestMetrics || raw.latest_metrics || raw.metrics || {};
  const metrics = {
    temperature: Number(rawMetrics.temperature ?? raw.temperature ?? 24.0),
    pressure: Number(rawMetrics.pressure ?? raw.pressure ?? 0.42),
    flow_rate: Number(rawMetrics.flow_rate ?? rawMetrics.flowRate ?? raw.flow_rate ?? raw.flowRate ?? 110.0),
    voltage: Number(rawMetrics.voltage ?? raw.voltage ?? 24.0),
    pump_running: Number(
      rawMetrics.pump_running !== undefined
        ? (rawMetrics.pump_running ? 1 : 0)
        : rawMetrics.pumpRunning !== undefined
          ? (rawMetrics.pumpRunning ? 1 : 0)
          : raw.pump_running !== undefined
            ? (raw.pump_running ? 1 : 0)
            : 1
    ),
    alarm_code: Number(rawMetrics.alarm_code ?? rawMetrics.alarmCode ?? raw.alarm_code ?? raw.alarmCode ?? 0),
    ...rawMetrics
  };

  const rawStatus = String(
    raw.onlineStatus ??
    raw.online_status ??
    (typeof raw.online === 'boolean' ? (raw.online ? 'online' : 'offline') : 'online')
  ).toLowerCase();
  let onlineStatus = rawStatus;
  if (onlineStatus !== 'online' && onlineStatus !== 'offline') {
    onlineStatus = onlineStatus === 'alarm' ? 'online' : 'offline';
  }

  const alarmCode = Number(raw.alarmCode ?? raw.alarm_code ?? metrics.alarm_code ?? 0);
  const alarmActive = Boolean(
    onlineStatus === 'online' &&
      (rawStatus === 'alarm' || raw.alarmActive || raw.alarm_active || raw.hasAlarm || alarmCode > 0 || metrics.pressure > 0.72 || metrics.temperature > 65)
  );

  return {
    id: raw.id ?? raw.terminalId ?? raw.terminal_id ?? normalizeAddr(raw.deviceAddr ?? raw.device_addr),
    deviceAddr: normalizeAddr(raw.deviceAddr ?? raw.device_addr ?? raw.addr),
    name: raw.name || raw.terminalName || raw.terminal_name || `终端 ${normalizeAddr(raw.deviceAddr ?? raw.device_addr)}`,
    projectId: raw.projectId ?? raw.project_id ?? siteObj?.projectId ?? 1,
    siteId,
    siteGroup: raw.siteGroup || raw.site_group || siteObj?.siteGroup || 'SITE_GROUP_A',
    siteName: raw.siteName || raw.site_name || siteObj?.name || `站点 #${siteId}`,
    protocolVersion: raw.protocolVersion || raw.protocol_version || '14+4N',
    templateId: raw.templateId || raw.template_id || ((raw.protocolVersion || raw.protocol_version) === '10+4N' ? 'tpl-10n-legacy' : 'tpl-14n-default'),
    lon: Number(raw.lon ?? raw.longitude ?? rawMetrics.lon ?? 120.1551),
    lat: Number(raw.lat ?? raw.latitude ?? rawMetrics.lat ?? 30.2741),
    coordSystem: raw.coordSystem || raw.coord_system || 'WGS84',
    manualCoordOverride: Boolean(raw.manualCoordOverride ?? raw.manual_coord_override ?? false),
    locationUpdatedAt: raw.locationUpdatedAt || raw.location_updated_at || raw.lastSeenAt || raw.last_seen_at || null,
    onlineStatus,
    alarmActive,
    alarmCode,
    alarmMessage: raw.alarmMessage || raw.alarm_message || (alarmActive ? `遥测越限告警 (Code:${alarmCode || 102})` : ''),
    lastSeenAt: raw.lastSeenAt || raw.last_seen_at || raw.recordedAt || raw.recorded_at || raw.timestamp || null,
    firmwareVer: raw.firmwareVer || raw.firmware_ver || 'v2.4.0',
    remark: raw.remark || '',
    latestMetrics: metrics
  };
}

function normalizeDataTypeLabel(dt) {
  const s = String(dt || '').toLowerCase();
  if (['数值', 'number', 'float', 'float32', 'float64', 'float8', 'double', 'double precision', 'int', 'int32', 'numeric'].includes(s)) return '数值';
  if (['开关', 'boolean', 'bool', 'switch'].includes(s)) return '开关';
  if (['时间', 'time', 'timestamp', 'timestamptz', 'datetime'].includes(s)) return '时间';
  if (['经纬度', 'gps', 'coord', 'coordinate'].includes(s)) return '经纬度';
  if (['文本', 'text', 'string', 'varchar'].includes(s)) return '文本';
  return dt || '数值';
}

export function businessTypeToBackendType(label) {
  switch (label) {
    case '数值': return 'number';
    case '文本': return 'text';
    case '开关': return 'boolean';
    case '时间': return 'timestamptz';
    case '经纬度': return 'gps';
    default: return 'number';
  }
}

/* ---------- Reactive Store Singleton ---------- */
const seed = createSeedDemoData();

export const store = reactive({
  currentAccount: 'admin',
  activeTab: 'gis', // Start on or switch cleanly across: 'protocol' | 'nocode' | 'grid' | 'canvas' | 'gis'
  selectedTerminalAddr: '0x0101',
  nocodeSubTab: 'schema', // 'schema' | 'mapping' | 'ledger' | 'query'
  ledgerEntityTab: 'terminals', // 'projects' | 'sites' | 'terminals' | 'maintenance_records'
  ledgerFilterAddr: '',

  // Connectivity state
  apiConnected: false,
  wsConnected: false,
  standaloneFallback: false,
  standaloneSandboxWs: true, // Allows testing WS disconnect lock even in standalone mode
  lastWsTickAt: null,
  wsTickCount: 0,
  walPendingCount: 0,

  // Data collections (stored unfiltered only in standalone seed; in API mode replaced by live server scoped data)
  _seedMaster: seed,
  protocols: createDefaultProtocolTemplates(),
  nocodeTables: seed.nocodeTables,
  mappings: seed.mappings,
  projects: seed.projects,
  sites: seed.sites,
  terminals: seed.terminals,
  maintenanceRecords: seed.maintenanceRecords,
  commandLogs: seed.commandLogs,
  anomalyLogs: seed.anomalyLogs,
  latestReceiptsByDevice: {
    '0x0101': {
      receiptStatus: 'applied_confirmed',
      receiptLabel: '已生效',
      seqId: 42,
      updatedAt: new Date().toISOString()
    },
    '0x0104': {
      receiptStatus: 'verified_readback',
      receiptLabel: '当前值已核对',
      seqId: 0,
      updatedAt: new Date().toISOString()
    }
  },
  historyByDevice: {}, // deviceAddr -> [{ ts, temperature, pressure, flow_rate, voltage, pump_running }]
  layouts: {
    grid: null,
    canvas: null
  },
  toasts: []
});

/* ---------- Toast Helper ---------- */
let toastSeq = 1;
export function pushToast(message, type = 'info', durationMs = 3600) {
  const id = toastSeq++;
  store.toasts.push({ id, message, type });
  setTimeout(() => {
    const idx = store.toasts.findIndex((t) => t.id === id);
    if (idx !== -1) store.toasts.splice(idx, 1);
  }, durationMs);
}

/* ---------- Computed Site-Scoped Views ---------- */
export const currentAccountMeta = computed(() => {
  return ACCOUNT_OPTIONS.find((a) => a.account === store.currentAccount) || ACCOUNT_OPTIONS[0];
});

export const visibleSites = computed(() => {
  if (store.apiConnected) return store.sites;
  const groups = currentAccountMeta.value.allowedGroups;
  return store.sites.filter((s) => groups.includes(s.siteGroup || 'SITE_GROUP_A'));
});

export const visibleProjects = computed(() => {
  if (store.apiConnected) return store.projects;
  const projIds = new Set(visibleSites.value.map((s) => Number(s.projectId)));
  return store.projects.filter((p) => projIds.has(Number(p.id)));
});

export const visibleTerminals = computed(() => {
  if (store.apiConnected) return store.terminals;
  const groups = currentAccountMeta.value.allowedGroups;
  return store.terminals.filter((t) => groups.includes(t.siteGroup || 'SITE_GROUP_A'));
});

export const visibleMaintenanceRecords = computed(() => {
  if (store.apiConnected) return store.maintenanceRecords;
  const allowedSiteIds = new Set(visibleSites.value.map((s) => Number(s.id)));
  return store.maintenanceRecords.filter((r) => allowedSiteIds.has(Number(r.siteId)));
});

export const globalStats = computed(() => {
  const list = visibleTerminals.value;
  const total = list.length;
  let online = 0;
  let offline = 0;
  let alarm = 0;
  for (const t of list) {
    if (t.onlineStatus === 'online') {
      online++;
      if (t.alarmActive) alarm++;
    } else {
      offline++;
    }
  }
  const onlineRate = total > 0 ? ((online / total) * 100).toFixed(1) : '0.0';
  return { total, online, offline, alarm, onlineRate };
});

export const selectedTerminal = computed(() => {
  const list = visibleTerminals.value;
  return (
    list.find((t) => t.deviceAddr === store.selectedTerminalAddr) ||
    list[0] ||
    null
  );
});

/**
 * Anti-Blind-Control Check (V1.2 Sections 2.4, 4.1, 5.2):
 * Remote control MUST be disabled whenever:
 * 1) Target terminal is missing or `onlineStatus !== 'online'`
 * 2) Real-time WebSocket channel is disconnected (`!wsConnected` in API mode, or `!standaloneSandboxWs` in standalone mode)
 */
export function getControlLockState(terminal) {
  if (!terminal) {
    return { locked: true, reason: '未选择终端 · 禁止盲控' };
  }
  const channelAlive = store.apiConnected ? store.wsConnected : store.standaloneSandboxWs;
  if (!channelAlive) {
    return { locked: true, reason: '实时 WebSocket 通道断开 · 禁止盲控' };
  }
  if (terminal.onlineStatus !== 'online') {
    return { locked: true, reason: '终端离线 · 禁止盲控' };
  }
  return { locked: false, reason: '' };
}

/* ---------- History Ring Buffer Helper ---------- */
function appendTerminalHistory(terminal) {
  if (!terminal || terminal.onlineStatus !== 'online') return;
  const addr = terminal.deviceAddr;
  if (!store.historyByDevice[addr]) {
    // Seed initial 18 points for instant smooth trend rendering
    const initArr = [];
    const baseT = Number(terminal.latestMetrics?.temperature ?? 24);
    const baseP = Number(terminal.latestMetrics?.pressure ?? 0.42);
    const baseF = Number(terminal.latestMetrics?.flow_rate ?? 110);
    const now = Date.now();
    for (let i = 18; i >= 1; i--) {
      const wave = Math.sin((now / 1000 - i) * 0.45);
      initArr.push({
        ts: new Date(now - i * 1000).toISOString(),
        temperature: Number((baseT + wave * 0.35).toFixed(2)),
        pressure: Number((baseP + wave * 0.012).toFixed(3)),
        flow_rate: Number((Math.max(0, baseF + wave * 3.2)).toFixed(1)),
        voltage: Number(terminal.latestMetrics?.voltage ?? 24.0),
        pump_running: Number(terminal.latestMetrics?.pump_running ?? 1)
      });
    }
    store.historyByDevice[addr] = initArr;
  }
  const buf = store.historyByDevice[addr];
  buf.push({
    ts: terminal.lastSeenAt || new Date().toISOString(),
    temperature: Number(terminal.latestMetrics?.temperature ?? 0),
    pressure: Number(terminal.latestMetrics?.pressure ?? 0),
    flow_rate: Number(terminal.latestMetrics?.flow_rate ?? 0),
    voltage: Number(terminal.latestMetrics?.voltage ?? 24),
    pump_running: Number(terminal.latestMetrics?.pump_running ?? 0)
  });
  if (buf.length > 60) {
    buf.splice(0, buf.length - 60);
  }
}

/* ---------- Unified API Request Helper (Always sends X-User-Account) ---------- */
export async function apiRequest(path, options = {}) {
  const headers = {
    'X-User-Account': store.currentAccount,
    ...(options.body && !(options.body instanceof FormData) ? { 'Content-Type': 'application/json' } : {}),
    ...(options.headers || {})
  };
  const fetchOpts = {
    method: options.method || 'GET',
    headers,
    body:
      options.body && typeof options.body === 'object' && !(options.body instanceof FormData)
        ? JSON.stringify(options.body)
        : options.body
  };

  const resp = await fetch(path, fetchOpts);
  const contentType = resp.headers.get('content-type') || '';

  if (options.expectBlob || contentType.includes('text/csv') || contentType.includes('application/octet-stream')) {
    if (!resp.ok) {
      const errText = await resp.text();
      const err = new Error(errText || `HTTP ${resp.status}`);
      err.status = resp.status;
      throw err;
    }
    return await resp.blob();
  }

  let data = null;
  const text = await resp.text();
  if (text) {
    try {
      data = JSON.parse(text);
    } catch {
      data = { raw: text };
    }
  }

  if (!resp.ok) {
    const msg = data?.message || data?.error || `HTTP ${resp.status}`;
    const err = new Error(msg);
    err.status = resp.status;
    err.payload = data;
    throw err;
  }
  return data;
}

/* ---------- Data Loaders ---------- */
export async function refreshAllData() {
  try {
    // Probe health or snapshots first
    const [sitesRes, projectsRes, terminalsRes, snapsRes] = await Promise.all([
      apiRequest('/api/v1/ledgers/sites'),
      apiRequest('/api/v1/ledgers/projects'),
      apiRequest('/api/v1/ledgers/terminals'),
      apiRequest('/api/v1/realtime/snapshots').catch(() => null)
    ]);

    store.apiConnected = true;
    store.standaloneFallback = false;

    const sitesList = extractList(sitesRes, ['data', 'items', 'rows', 'sites']).map((s) => ({
      id: s.id,
      projectId: s.projectId ?? s.project_id ?? 1,
      code: s.code || `SITE-${s.id}`,
      name: s.name || `站点 #${s.id}`,
      address: s.address || '',
      siteGroup: s.siteGroup || s.site_group || 'SITE_GROUP_A',
      contactPerson: s.contactPerson || s.contact_person || ''
    }));
    store.sites = sitesList;

    const siteMap = {};
    for (const s of sitesList) siteMap[s.id] = s;

    store.projects = extractList(projectsRes, ['data', 'items', 'rows', 'projects']).map((p) => ({
      id: p.id,
      code: p.code || `PRJ-${p.id}`,
      name: p.name || `项目 #${p.id}`,
      region: p.region || '',
      ownerOrg: p.ownerOrg || p.owner_org || '',
      remark: p.remark || ''
    }));

    // Merge ledger terminals + live snapshots
    const ledgerTerminals = extractList(terminalsRes, ['data', 'items', 'rows', 'terminals']);
    const snapTerminals = snapsRes ? extractList(snapsRes, ['snapshots', 'terminals', 'data', 'items']) : [];
    const snapByAddr = {};
    for (const st of snapTerminals) {
      const addr = normalizeAddr(st.deviceAddr ?? st.device_addr ?? st.addr);
      snapByAddr[addr] = st;
    }

    const mergedRaw = ledgerTerminals.length > 0
      ? ledgerTerminals.map((lt) => {
          const addr = normalizeAddr(lt.deviceAddr ?? lt.device_addr);
          return snapByAddr[addr] ? { ...lt, ...snapByAddr[addr], id: lt.id } : lt;
        })
      : snapTerminals;

    store.terminals = mergedRaw.map((t) => normalizeTerminal(t, siteMap));
    for (const t of store.terminals.slice(0, 40)) {
      appendTerminalHistory(t);
    }

    if (
      store.terminals.length > 0 &&
      !store.terminals.some((t) => t.deviceAddr === store.selectedTerminalAddr)
    ) {
      store.selectedTerminalAddr = store.terminals[0].deviceAddr;
    }

    // Load secondary resources non-blockingly
    await Promise.allSettled([
      loadProtocols(),
      loadNocodeTablesAndMappings(),
      loadMaintenanceRecords(),
      loadCommandAndAnomalyLogs(),
      loadSavedLayouts()
    ]);
  } catch {
    // Graceful fallback to built-in standalone reactive engine
    if (!store.apiConnected) {
      store.standaloneFallback = true;
      for (const t of store.terminals) {
        appendTerminalHistory(t);
      }
    }
  }
}

function normalizeProtocolCommand(cmd, idx = 0) {
  const rawSlots = Array.isArray(cmd?.slots)
    ? cmd.slots
    : Array.isArray(cmd?.fields)
      ? cmd.fields
      : [];
  const slots = rawSlots.map((s, sIdx) => {
    const fKey = s.fieldKey || s.field_key || s.key || `slot_${sIdx}`;
    const lbl = s.label || s.name || fKey || `槽位 #${sIdx}`;
    const rawRole = s.gpsRole || s.gps_role || '';
    const gpsRole =
      rawRole === 'lon' || rawRole === 'lat'
        ? rawRole
        : fKey === 'lon'
          ? 'lon'
          : fKey === 'lat'
            ? 'lat'
            : 'none';
    return {
      slotIndex: Number(s.slotIndex ?? s.slot_index ?? sIdx),
      fieldKey: fKey,
      key: s.key || fKey,
      label: lbl,
      name: s.name || lbl,
      dataType: s.dataType || s.data_type || 'float32',
      scale: Number(s.scale ?? 1),
      offset: Number(s.offset ?? 0),
      unit: s.unit || '',
      gpsRole,
      gpsFormat: s.gpsFormat || s.gps_format || 'float_deg',
      coordSystem: s.coordSystem || s.coord_system || 'WGS84'
    };
  });
  const cleanCmdHex = String(cmd?.cmdHex || cmd?.cmd_hex || '0101')
    .replace(/^0x/i, '')
    .toUpperCase()
    .padStart(4, '0');
  const count = Number(cmd?.expectedSlots ?? cmd?.slotCount ?? cmd?.expectedN ?? slots.length);
  return {
    ...cmd,
    cmdHex: cleanCmdHex,
    name: cmd?.name || `命令 #${idx + 1}`,
    direction: cmd?.direction || 'uplink',
    expectedSlots: count,
    slotCount: slots.length,
    expectedN: slots.length,
    slots,
    fields: slots
  };
}

export async function loadProtocols() {
  if (!store.apiConnected) return;
  const res = await apiRequest('/api/v1/protocols');
  const list = extractList(res, ['protocols', 'data', 'items']);
  if (list.length > 0) {
    store.protocols = list.map((p) => {
      const rawCmds = Array.isArray(p.commands)
        ? p.commands
        : typeof p.commands === 'string'
          ? JSON.parse(p.commands)
          : createDefaultProtocolTemplates()[0].commands;
      return {
        id: p.id,
        name: p.name,
        versionType: p.versionType || p.version_type || '14+4N',
        headerHex: p.headerHex || p.header_hex || 'AA55',
        tailHex: p.tailHex || p.tail_hex || '55AA',
        endianness: p.endianness || 'little',
        checksumAlgo: p.checksumAlgo || p.checksum_algo || 'CRC16-MODBUS',
        isActive: p.isActive ?? p.is_active ?? true,
        commands: (rawCmds || []).map((c, idx) => normalizeProtocolCommand(c, idx))
      };
    });
  }
}

export async function loadNocodeTablesAndMappings() {
  if (!store.apiConnected) return;
  const [tblRes, mapRes] = await Promise.all([
    apiRequest('/api/v1/nocode/tables'),
    apiRequest('/api/v1/mappings')
  ]);
  const tbls = extractList(tblRes, ['tables', 'data', 'items']);
  if (tbls.length > 0) {
    store.nocodeTables = tbls.map((t) => {
      const sp = t.storagePolicy || t.storage_policy || {};
      return {
        tableName: t.tableName || t.table_name,
        displayName: t.displayName || t.display_name || t.tableName || t.table_name,
        isSystem: Boolean(t.isSystem ?? t.is_system ?? false),
        storagePolicy: {
          mode: sp.mode || 'periodic',
          periodicIntervalSec: Number(sp.periodicIntervalSec ?? sp.periodic_interval_sec ?? sp.intervalSec ?? sp.interval_sec ?? 15),
          onChangeEnabled: Boolean(sp.onChangeEnabled ?? sp.on_change_enabled ?? true),
          deltaThreshold: Number(sp.deltaThreshold ?? sp.delta_threshold ?? sp.defaultDeltaThreshold ?? 0.05),
          onAlarmImmediate: Boolean(sp.onAlarmImmediate ?? sp.on_alarm_immediate ?? sp.alarmImmediate ?? sp.on_alarm ?? true),
          retentionDays: Number(sp.retentionDays ?? sp.retention_days ?? 180),
          offlineWalBackfill: Boolean(sp.offlineWalBackfill ?? sp.offline_wal_backfill ?? sp.walEnabled ?? sp.wal_backfill ?? true)
        },
        columns: (t.columns || []).map((c, idx) => ({
          colKey: c.colKey || c.col_key || c.name,
          displayName: c.displayName || c.display_name || c.colKey || c.col_key,
          dataType: normalizeDataTypeLabel(c.dataType || c.data_type),
          unit: c.unit || '',
          sortOrder: c.sortOrder ?? c.sort_order ?? idx + 1
        }))
      };
    });
  }

  const maps = extractList(mapRes, ['mappings', 'data', 'items']);
  if (maps.length > 0) {
    store.mappings = maps.map((m) => ({
      id: m.id,
      templateId: m.templateId || m.template_id || 'tpl-14n-default',
      cmdHex: m.cmdHex || m.cmd_hex || '0001',
      fieldKey: m.fieldKey || m.field_key,
      targetTable: m.targetTable || m.target_table || 'telemetry_records',
      targetColumn: m.targetColumn || m.target_column,
      syncToLedgerGps: Boolean(m.syncToLedgerGps ?? m.sync_to_ledger_gps ?? false)
    }));
  }
}

export async function loadMaintenanceRecords() {
  if (!store.apiConnected) return;
  const res = await apiRequest('/api/v1/ledgers/maintenance_records');
  const list = extractList(res, ['data', 'items', 'rows', 'records']);
  store.maintenanceRecords = list.map((r) => ({
    id: r.id,
    terminalId: r.terminalId ?? r.terminal_id,
    deviceAddr: r.deviceAddr || r.device_addr || '',
    siteId: r.siteId ?? r.site_id,
    maintainer: r.maintainer || '',
    recordType: r.recordType || r.record_type || '日常巡检',
    summary: r.summary || '',
    handledAt: r.handledAt || r.handled_at || r.createdAt || r.created_at || new Date().toISOString()
  }));
}

export async function loadCommandAndAnomalyLogs() {
  if (!store.apiConnected) return;
  const [cmdRes, anomRes] = await Promise.all([
    apiRequest('/api/v1/commands/logs'),
    apiRequest('/api/v1/anomalies')
  ]);
  const cmds = extractList(cmdRes, ['logs', 'commands', 'data', 'items']);
  store.commandLogs = cmds.map(normalizeCommandLog);
  for (const c of store.commandLogs) {
    if (c.deviceAddr && !store.latestReceiptsByDevice[c.deviceAddr]) {
      store.latestReceiptsByDevice[c.deviceAddr] = {
        receiptStatus: c.receiptStatus,
        receiptLabel: c.receiptLabel,
        seqId: c.seqId,
        updatedAt: c.confirmedAt || c.issuedAt
      };
    }
  }

  const anoms = extractList(anomRes, ['anomalies', 'logs', 'data', 'items']);
  store.anomalyLogs = anoms.map(normalizeAnomalyLog);
}

function normalizeCommandLog(c) {
  const status = c.receiptStatus || c.receipt_status || 'pending';
  return {
    id: c.id || c.commandUid || c.command_uid || Date.now(),
    commandUid: c.commandUid || c.command_uid || `CMD-${c.id || Date.now()}`,
    deviceAddr: normalizeAddr(c.deviceAddr ?? c.device_addr),
    protocolVersion: c.protocolVersion || c.protocol_version || '14+4N',
    cmdHex: c.cmdHex || c.cmd_hex || '0x0101',
    seqId: Number(c.seqId ?? c.seq_id ?? 0),
    actionLabel: c.actionLabel || c.action_label || c.action || '远程控制指令',
    receiptStatus: status,
    receiptLabel: c.receiptLabel || c.receipt_label || RECEIPT_META[status]?.label || status,
    retryCount: Number(c.retryCount ?? c.retry_count ?? 0),
    issuedBy: c.issuedBy || c.issued_by || store.currentAccount,
    issuedAt: c.issuedAt || c.issued_at || c.createdAt || new Date().toISOString(),
    confirmedAt: c.confirmedAt || c.confirmed_at || null
  };
}

function normalizeAnomalyLog(a) {
  const reason = a.reason || a.anomalyType || 'crc_mismatch';
  return {
    id: a.id || Date.now() + Math.random(),
    occurredAt: a.occurredAt || a.occurred_at || a.timestamp || new Date().toISOString(),
    sourceAddr: a.sourceAddr || a.source_addr || 'TCP:9100',
    transport: (a.transport || 'TCP').toUpperCase(),
    reason,
    recoveryAction:
      a.recoveryAction ||
      a.recovery_action ||
      (reason === 'bad_length'
        ? '非法帧长拦截 -> 1字节滑动重同步'
        : reason === 'tail_mismatch'
          ? '帧尾失配拦截 -> 1字节滑动重同步'
          : 'CRC16校验不通过 -> 1字节滑动重同步'),
    rawHex: a.rawHex || a.raw_hex || ''
  };
}

const GRID_WIDGET_TYPE_ALIAS = {
  stat_card: 'stat_card',
  metric_card: 'stat_card',
  radial_gauge: 'radial_gauge',
  gauge_ring: 'radial_gauge',
  trend_chart: 'trend_chart',
  remote_control: 'remote_control',
  control_card: 'remote_control',
  quick_ledger_form: 'quick_ledger_form',
  ledger_form: 'quick_ledger_form',
  detail_table: 'detail_table'
};

const SCADA_NODE_TYPE_ALIAS = {
  live_readout: 'live_readout',
  live_value: 'live_readout',
  tri_state_lamp: 'tri_state_lamp',
  status_lamp: 'tri_state_lamp',
  sparkline: 'sparkline',
  mini_trend: 'sparkline',
  alarm_tag: 'alarm_tag',
  alarm_badge: 'alarm_tag',
  scada_control: 'scada_control'
};

const DEFAULT_METRIC_UNITS = {
  pressure: 'MPa',
  temperature: '℃',
  flow_rate: 'm³/h',
  voltage: 'V'
};

function normalizeGridLayoutConfig(cfg) {
  if (!cfg || typeof cfg !== 'object') return null;
  const rawWidgets = Array.isArray(cfg.widgets) ? cfg.widgets : [];
  if (rawWidgets.length === 0) return cfg;
  return {
    ...cfg,
    widgets: rawWidgets.map((w, idx) => {
      const mappedType = GRID_WIDGET_TYPE_ALIAS[w.type] || 'stat_card';
      const metricKey = w.metricKey || w.field || (Array.isArray(w.fields) ? w.fields[0] : '') || 'pressure';
      const colSpan = Math.max(1, Math.min(4, Number(w.colSpan ?? w.span ?? 1)));
      return {
        ...w,
        id: w.id || `w-seed-${idx}`,
        type: mappedType,
        title: w.title || '监控组件',
        metricKey,
        colSpan,
        deviceAddr: w.deviceAddr ? normalizeAddr(w.deviceAddr) : undefined
      };
    })
  };
}

function normalizeCanvasLayoutConfig(cfg) {
  if (!cfg || typeof cfg !== 'object') return null;
  const rawNodes = Array.isArray(cfg.nodes) ? cfg.nodes : [];
  if (rawNodes.length === 0) return cfg;
  const cw = Number(cfg.canvasWidth) || 1200;
  const ch = Number(cfg.canvasHeight) || 680;
  const usePixelConversion = Boolean(
    rawNodes.some((nd) => Number(nd.x) > 100 || Number(nd.y) > 100) ||
      (cfg.canvasWidth && rawNodes.some((nd) => Number(nd.x) > 85 || Number(nd.y) > 85))
  );

  return {
    ...cfg,
    nodes: rawNodes.map((n, idx) => {
      const mappedType = SCADA_NODE_TYPE_ALIAS[n.type] || 'live_readout';
      const metricKey = n.metricKey || n.field || 'pressure';
      let x = Number(n.x ?? 20);
      let y = Number(n.y ?? 20);
      if (usePixelConversion || x > 100 || y > 100) {
        x = (x / cw) * 100;
        y = (y / ch) * 100;
      }
      x = Number(Math.max(1, Math.min(82, x)).toFixed(1));
      y = Number(Math.max(2, Math.min(84, y)).toFixed(1));
      return {
        ...n,
        id: n.id || `sn-seed-${idx}`,
        type: mappedType,
        label: n.label || n.title || '组态图元',
        metricKey,
        unit: n.unit ?? DEFAULT_METRIC_UNITS[metricKey] ?? '',
        x,
        y,
        deviceAddr: n.deviceAddr ? normalizeAddr(n.deviceAddr) : undefined
      };
    })
  };
}

export async function loadSavedLayouts() {
  if (!store.apiConnected) return;
  const res = await apiRequest('/api/v1/layouts');
  const list = extractList(res, ['layouts', 'data', 'items']);
  for (const item of list) {
    const rawMode = String(item.mode || '').toLowerCase();
    const keyStr = String(item.layoutKey || item.layout_key || '').toLowerCase();
    const isCanvas = rawMode === 'canvas' || rawMode === 'scada' || keyStr.includes('canvas') || keyStr.includes('scada');
    const cfg = typeof item.configJson === 'string'
      ? JSON.parse(item.configJson)
      : item.configJson || item.config_json || item.config;
    if (!isCanvas && cfg) store.layouts.grid = normalizeGridLayoutConfig(cfg);
    if (isCanvas && cfg) store.layouts.canvas = normalizeCanvasLayoutConfig(cfg);
  }
}

/* ---------- Command Dispatch Action (Rigorous SeqID / Readback / 409 Lock) ---------- */
let localSeqCounter = 43;

export async function dispatchTerminalCommand({
  terminal,
  actionLabel = '远程启泵指令',
  cmdHex = '0101',
  pumpSwitch = 1,
  targetPressure = 0.45,
  simulateTimeout = false
}) {
  const lock = getControlLockState(terminal);
  if (lock.locked) {
    pushToast(`已拦截：${lock.reason}`, 'error');
    return { ok: false, receiptStatus: 'rejected_offline', reason: lock.reason };
  }

  const addr = terminal.deviceAddr;
  const is14 = (terminal.protocolVersion || '14+4N') === '14+4N';

  // Mark pending immediately on UI control widget
  store.latestReceiptsByDevice[addr] = {
    receiptStatus: 'pending',
    receiptLabel: '等待回执...',
    seqId: is14 ? localSeqCounter : 0,
    updatedAt: new Date().toISOString()
  };

  if (store.apiConnected) {
    try {
      // Resolve downlink command code dynamically from the active server protocol template
      const activeTpl =
        store.protocols.find((p) => p.id === terminal.templateId) ||
        store.protocols.find((p) => p.versionType === (terminal.protocolVersion || '14+4N'));
      const downCmd = (activeTpl?.commands || []).find((c) => c.direction === 'downlink' || c.isControl);
      const resolvedCmdHex = (downCmd?.cmdHex || cmdHex || (is14 ? '0101' : '0102')).replace(/^0x/i, '');

      const payload = {
        deviceAddr: addr,
        device_addr: addr,
        protocolVersion: terminal.protocolVersion || '14+4N',
        templateId: terminal.templateId || activeTpl?.id,
        cmdHex: resolvedCmdHex,
        actionLabel,
        action: pumpSwitch ? 'start_pump' : 'stop_pump',
        params: {
          pumpSwitch: Number(pumpSwitch),
          pump_running: Number(pumpSwitch),
          targetPressure: Number(targetPressure)
        },
        payload: {
          pumpSwitch: Number(pumpSwitch),
          targetPressure: Number(targetPressure)
        },
        slotValues: is14 ? [Number(pumpSwitch), Number(targetPressure)] : [Number(pumpSwitch)],
        slots: is14
          ? [
              { type: 'uint32', value: Number(pumpSwitch) },
              { type: 'float32', value: Number(targetPressure) }
            ]
          : [{ type: 'uint32', value: Number(pumpSwitch) }],
        targetField: 'pump_running',
        expectedValue: Number(pumpSwitch),
        simulateTimeout
      };
      const res = await apiRequest('/api/v1/commands/send', {
        method: 'POST',
        body: payload
      });
      const cmdObj = normalizeCommandLog(res?.command || res?.data || res || {});
      store.commandLogs.unshift(cmdObj);
      store.latestReceiptsByDevice[addr] = {
        receiptStatus: cmdObj.receiptStatus,
        receiptLabel: RECEIPT_META[cmdObj.receiptStatus]?.label || cmdObj.receiptLabel,
        seqId: cmdObj.seqId,
        updatedAt: cmdObj.confirmedAt || cmdObj.issuedAt
      };
      pushToast(
        `${terminal.name} (${addr})：${RECEIPT_META[cmdObj.receiptStatus]?.label || cmdObj.receiptLabel}${cmdObj.seqId ? ` [SeqID=${cmdObj.seqId}]` : ''}`,
        cmdObj.receiptStatus === 'unknown_or_timeout' ? 'info' : 'success'
      );
      return { ok: true, ...cmdObj };
    } catch (err) {
      if (err.status === 409) {
        store.latestReceiptsByDevice[addr] = {
          receiptStatus: 'rejected_offline',
          receiptLabel: '离线禁控拒绝',
          seqId: 0,
          updatedAt: new Date().toISOString()
        };
        pushToast(`网关 409 防盲控拦截：${err.message}`, 'error');
        await loadCommandAndAnomalyLogs().catch(() => {});
        return { ok: false, receiptStatus: 'rejected_offline' };
      }
      pushToast(`指令发送异常：${err.message}`, 'error');
      return { ok: false, error: err.message };
    }
  }

  // Standalone fallback command state machine simulation
  const seqId = is14 ? localSeqCounter++ : 0;
  return new Promise((resolve) => {
    setTimeout(() => {
      const receiptStatus = simulateTimeout
        ? 'unknown_or_timeout'
        : is14
          ? 'applied_confirmed'
          : 'verified_readback';
      const receiptLabel = RECEIPT_META[receiptStatus].label;
      if (!simulateTimeout) {
        terminal.latestMetrics.pump_running = Number(pumpSwitch);
        if (targetPressure) terminal.latestMetrics.pressure = Number(targetPressure);
        terminal.lastSeenAt = new Date().toISOString();
      }
      const entry = {
        id: Date.now(),
        commandUid: `CMD-SIM-${seqId || Date.now().toString().slice(-4)}`,
        deviceAddr: addr,
        protocolVersion: terminal.protocolVersion,
        cmdHex: '0x' + cmdHex.replace(/^0x/i, ''),
        seqId,
        actionLabel,
        receiptStatus,
        receiptLabel,
        retryCount: 0,
        issuedBy: store.currentAccount,
        issuedAt: new Date(Date.now() - 280).toISOString(),
        confirmedAt: simulateTimeout ? null : new Date().toISOString()
      };
      store.commandLogs.unshift(entry);
      store.latestReceiptsByDevice[addr] = {
        receiptStatus,
        receiptLabel,
        seqId,
        updatedAt: new Date().toISOString()
      };
      pushToast(
        `${terminal.name}：${receiptLabel}${seqId ? ` (同号回执 SeqID=${seqId})` : ' (10+4N 回读核对)'}`,
        receiptStatus === 'unknown_or_timeout' ? 'info' : 'success'
      );
      resolve({ ok: true, ...entry });
    }, 320);
  });
}

/* ---------- Protocol Hex Preview Action ---------- */
export async function previewProtocolHex(rawHex, template) {
  const localDecoded = decodeHexPreviewLocal(rawHex, template);
  if (!store.apiConnected) {
    return { source: 'local_engine', ...localDecoded };
  }
  try {
    const serverRes = await apiRequest('/api/v1/protocols/preview', {
      method: 'POST',
      body: {
        templateId: template?.id,
        versionType: template?.versionType || '14+4N',
        headerHex: template?.headerHex || 'AA55',
        tailHex: template?.tailHex || '55AA',
        endianness: template?.endianness || 'little',
        checksumAlgo: template?.checksumAlgo || 'CRC16-MODBUS',
        commands: template?.commands || [],
        rawHex,
        hex: rawHex
      }
    });
    return {
      source: 'gateway_api',
      serverResponse: serverRes,
      ...localDecoded
    };
  } catch {
    return { source: 'local_engine', ...localDecoded };
  }
}

/* ---------- Real-Time 1s WebSocket Manager ---------- */
let wsInstance = null;
let wsReconnectTimer = null;
let standaloneTicker = null;
let currentWsSession = 0;

export function connectRealtimeWs() {
  currentWsSession++;
  const mySession = currentWsSession;

  if (wsReconnectTimer) {
    clearTimeout(wsReconnectTimer);
    wsReconnectTimer = null;
  }
  if (wsInstance) {
    try {
      wsInstance.onclose = null;
      wsInstance.close();
    } catch {
      // ignore
    }
    wsInstance = null;
  }
  store.wsConnected = false;

  if (typeof window === 'undefined') return;
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  const url = `${proto}//${window.location.host}/ws/realtime?account=${encodeURIComponent(store.currentAccount)}`;

  try {
    const ws = new WebSocket(url);
    wsInstance = ws;

    ws.onopen = () => {
      if (mySession !== currentWsSession) return;
      store.wsConnected = true;
      store.apiConnected = true;
      store.standaloneFallback = false;
      store.lastWsTickAt = new Date().toISOString();
    };

    ws.onmessage = (evt) => {
      if (mySession !== currentWsSession) return;
      store.lastWsTickAt = new Date().toISOString();
      store.wsTickCount++;
      try {
        const msg = JSON.parse(evt.data);
        handleWsEvent(msg);
      } catch {
        // ignore malformed frame
      }
    };

    ws.onerror = () => {
      // handled in onclose
    };

    ws.onclose = () => {
      if (mySession !== currentWsSession) return;
      store.wsConnected = false;
      wsReconnectTimer = setTimeout(() => {
        if (mySession === currentWsSession) connectRealtimeWs();
      }, 2500);
    };
  } catch {
    store.wsConnected = false;
  }
}

function handleWsEvent(msg) {
  const type = msg.type || msg.event || (msg.snapshots || msg.terminals ? 'snapshot_tick' : '');
  if (type === 'snapshot_tick' || Array.isArray(msg.terminals) || Array.isArray(msg.snapshots) || Array.isArray(msg.data)) {
    const incoming = extractList(msg, ['terminals', 'snapshots', 'data', 'items']);
    if (typeof msg.walPendingCount === 'number') {
      store.walPendingCount = msg.walPendingCount;
    }
    if (incoming.length === 0) return;

    const siteMap = {};
    for (const s of store.sites) siteMap[s.id] = s;
    const existingByAddr = {};
    for (const t of store.terminals) existingByAddr[t.deviceAddr] = t;

    const updatedList = [];
    const seenAddrs = new Set();

    for (const raw of incoming) {
      const addr = normalizeAddr(raw.deviceAddr ?? raw.device_addr ?? raw.addr);
      seenAddrs.add(addr);
      const prev = existingByAddr[addr] || {};
      // Preserve stale lastSeenAt when offline so offline cache is NEVER disguised as fresh live data!
      const merged = { ...prev, ...raw };
      const norm = normalizeTerminal(merged, siteMap);
      if (norm.onlineStatus !== 'online' && prev.lastSeenAt && !raw.lastSeenAt && !raw.last_seen_at) {
        norm.lastSeenAt = prev.lastSeenAt;
      }
      updatedList.push(norm);
      if (updatedList.length <= 50 || addr === store.selectedTerminalAddr) {
        appendTerminalHistory(norm);
      }
    }

    // If snapshot tick sent partial delta rather than full scope list, keep untouched scoped terminals
    if (msg.partial) {
      for (const oldT of store.terminals) {
        if (!seenAddrs.has(oldT.deviceAddr)) updatedList.push(oldT);
      }
    }
    store.terminals = updatedList;
    return;
  }

  if (type === 'command_receipt') {
    const rawCmd = msg.command || msg.data || msg;
    const normCmd = normalizeCommandLog(rawCmd);
    const existingIdx = store.commandLogs.findIndex(
      (c) =>
        (c.commandUid && c.commandUid === normCmd.commandUid) ||
        (normCmd.seqId > 0 && c.deviceAddr === normCmd.deviceAddr && c.seqId === normCmd.seqId)
    );
    if (existingIdx >= 0) {
      store.commandLogs.splice(existingIdx, 1, normCmd);
    } else {
      store.commandLogs.unshift(normCmd);
    }
    store.latestReceiptsByDevice[normCmd.deviceAddr] = {
      receiptStatus: normCmd.receiptStatus,
      receiptLabel: RECEIPT_META[normCmd.receiptStatus]?.label || normCmd.receiptLabel,
      seqId: normCmd.seqId,
      updatedAt: normCmd.confirmedAt || new Date().toISOString()
    };
    return;
  }

  if (type === 'frame_anomaly') {
    const normAnom = normalizeAnomalyLog(msg.anomaly || msg.data || msg);
    store.anomalyLogs.unshift(normAnom);
    if (store.anomalyLogs.length > 100) store.anomalyLogs.length = 100;
  }
}

/* ---------- Account Switcher & Drill-Down Navigation ---------- */
export async function switchActiveAccount(account) {
  if (!ACCOUNT_OPTIONS.some((a) => a.account === account)) return;
  store.currentAccount = account;
  connectRealtimeWs();
  await refreshAllData();
  const visible = visibleTerminals.value;
  if (visible.length > 0 && !visible.some((t) => t.deviceAddr === store.selectedTerminalAddr)) {
    store.selectedTerminalAddr = visible[0].deviceAddr;
  }
  const meta = ACCOUNT_OPTIONS.find((a) => a.account === account);
  pushToast(`已切换账号：${meta?.shortLabel}（当前可见终端 ${visible.length} 台）`, 'success');
}

export function drillDownToTerminal(deviceAddr, targetTab, options = {}) {
  store.selectedTerminalAddr = normalizeAddr(deviceAddr);
  if (targetTab === 'nocode') {
    store.nocodeSubTab = options.nocodeSubTab || 'ledger';
    store.ledgerEntityTab = options.ledgerEntityTab || 'maintenance_records';
    store.ledgerFilterAddr = store.selectedTerminalAddr;
  }
  store.activeTab = targetTab;
}

/* ---------- Standalone 1s Demo Telemetry Simulator (active ONLY when backend offline) ---------- */
export function startPortalLifecycle() {
  refreshAllData();
  connectRealtimeWs();

  if (standaloneTicker) clearInterval(standaloneTicker);
  standaloneTicker = setInterval(() => {
    if (store.apiConnected || !store.standaloneFallback || !store.standaloneSandboxWs) return;
    const nowIso = new Date().toISOString();
    store.lastWsTickAt = nowIso;
    store.wsTickCount++;
    const tSec = Date.now() / 1000;

    for (let i = 0; i < store.terminals.length; i++) {
      const term = store.terminals[i];
      if (term.onlineStatus !== 'online') {
        // Offline terminals NEVER update lastSeenAt or disguise cached values!
        continue;
      }
      const wave = Math.sin(tSec * 0.6 + i) * 0.08;
      term.latestMetrics.temperature = Number((23.5 + (i % 6) * 1.2 + wave * 3.5).toFixed(2));
      if (!term.alarmActive) {
        term.latestMetrics.pressure = Number((0.38 + (i % 5) * 0.045 + wave * 0.14).toFixed(3));
      } else {
        term.latestMetrics.pressure = Number((0.75 + Math.abs(wave) * 0.15).toFixed(3));
      }
      term.latestMetrics.flow_rate = Number(
        (term.latestMetrics.pump_running ? 98 + (i % 7) * 12 + wave * 25 : 0).toFixed(1)
      );
      if (!term.manualCoordOverride) {
        term.lon = Number((term.lon + Math.sin(tSec * 0.2 + i) * 0.00002).toFixed(6));
        term.lat = Number((term.lat + Math.cos(tSec * 0.2 + i) * 0.00002).toFixed(6));
      }
      term.lastSeenAt = nowIso;
      term.locationUpdatedAt = nowIso;
      appendTerminalHistory(term);
    }
  }, 1000);
}

export function formatDateTime(isoStr) {
  if (!isoStr) return '无采集记录';
  const d = new Date(isoStr);
  if (Number.isNaN(d.getTime())) return String(isoStr);
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}
