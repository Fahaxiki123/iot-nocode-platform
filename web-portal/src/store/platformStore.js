import { reactive, computed } from 'vue';
import {
  cleanHex,
  createDefaultProtocolTemplates,
  decodeHexPreviewLocal
} from '../utils/protocolCodec.js';

export const RECEIPT_META = {
  applied_confirmed: {
    label: '已生效',
    badgeClass: 'badge-online',
    desc: '设备已执行确认且回读数值在允许误差范围内'
  },
  verified_readback: {
    label: '当前值已核对（无请求号·仅核对最新上报值）',
    badgeClass: 'badge-info',
    desc: '老协议无请求序号，已通过发令后设备最新上报状态核对一致'
  },
  readback_mismatch: {
    label: '回读值不符',
    badgeClass: 'badge-alarm',
    desc: '设备回执的实际生效值与下发目标设定值偏差超出允许范围'
  },
  exec_failed: {
    label: '设备执行失败',
    badgeClass: 'badge-alarm',
    desc: '设备返回拒绝执行或硬件错误状态码'
  },
  invalid_receipt: {
    label: '回执格式异常',
    badgeClass: 'badge-alarm',
    desc: '收到的回执帧缺少结果码或数据项数量不匹配'
  },
  session_disconnected: {
    label: '连接中断·已停止重发',
    badgeClass: 'badge-warn',
    desc: '设备通讯会话断开或重连，已自动终止旧指令重试防止误动作'
  },
  unknown_or_timeout: {
    label: '本次执行未知 / 超时',
    badgeClass: 'badge-warn',
    desc: '规定时间内未收到有效确认回执'
  },
  rejected_offline: {
    label: '设备离线·已禁控',
    badgeClass: 'badge-alarm',
    desc: '设备当前处于离线状态，系统已拒绝下发远程指令'
  },
  pending: {
    label: '等待响应',
    badgeClass: 'badge-purple',
    desc: '指令已发送，正在等待设备确认'
  }
};

/* ---------- Address & Coordinate Helpers ---------- */
export function normalizeAddr(addr) {
  if (addr === undefined || addr === null || String(addr).trim() === '') return '';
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

export function hasTerminalCoords(terminal) {
  return Boolean(
    terminal &&
      terminal.lon !== null &&
      terminal.lon !== undefined &&
      terminal.lat !== null &&
      terminal.lat !== undefined &&
      Number.isFinite(Number(terminal.lon)) &&
      Number.isFinite(Number(terminal.lat))
  );
}

export function getCoordSourceLabel(terminal) {
  if (!hasTerminalCoords(terminal)) return '位置未知';
  if (terminal.manualCoordOverride) return '人工锁定坐标';
  return 'GPS自动定位';
}

export function formatReceiptBadgeText(receiptObj, fallbackText = '可远程操作') {
  if (!receiptObj) return fallbackText;
  const base = RECEIPT_META[receiptObj.receiptStatus]?.label || receiptObj.receiptLabel || receiptObj.receiptStatus;
  if (receiptObj.seqId && Number(receiptObj.seqId) > 0) {
    return `${base} #${receiptObj.seqId}`;
  }
  if (receiptObj.commandUid) {
    const shortUid = String(receiptObj.commandUid).slice(-6);
    return `${base} [${shortUid}]`;
  }
  return base;
}

/* ---------- Normalization Helpers ---------- */
function extractList(payload, candidateKeys = ['data', 'items', 'rows', 'list', 'terminals', 'snapshots', 'tables', 'protocols', 'mappings', 'logs', 'anomalies', 'users']) {
  if (Array.isArray(payload)) return payload;
  if (!payload || typeof payload !== 'object') return [];
  for (const k of candidateKeys) {
    if (Array.isArray(payload[k])) return payload[k];
  }
  return [];
}

function parseNullableCoord(val) {
  if (val === null || val === undefined || val === '') return null;
  const num = Number(val);
  if (!Number.isFinite(num)) return null;
  return num;
}

function normalizeTerminal(raw, siteMapById = {}) {
  const siteId = raw.siteId ?? raw.site_id ?? 1;
  const siteObj = siteMapById[siteId];
  const rawMetrics = raw.latestMetrics || raw.latest_metrics || raw.metrics || {};

  // Only populate metrics that actually exist (no synthetic values when absent)
  const metrics = { ...rawMetrics };
  if (raw.temperature !== undefined && metrics.temperature === undefined) metrics.temperature = Number(raw.temperature);
  if (raw.pressure !== undefined && metrics.pressure === undefined) metrics.pressure = Number(raw.pressure);
  if ((raw.flow_rate ?? raw.flowRate) !== undefined && metrics.flow_rate === undefined) {
    metrics.flow_rate = Number(raw.flow_rate ?? raw.flowRate);
  }
  if (metrics.flowRate !== undefined && metrics.flow_rate === undefined) {
    metrics.flow_rate = Number(metrics.flowRate);
  }
  if (raw.voltage !== undefined && metrics.voltage === undefined) metrics.voltage = Number(raw.voltage);
  if ((raw.pump_running ?? raw.pumpRunning) !== undefined && metrics.pump_running === undefined) {
    metrics.pump_running = raw.pump_running ?? raw.pumpRunning ? 1 : 0;
  } else if (typeof metrics.pump_running === 'boolean') {
    metrics.pump_running = metrics.pump_running ? 1 : 0;
  } else if (metrics.pumpRunning !== undefined && metrics.pump_running === undefined) {
    metrics.pump_running = metrics.pumpRunning ? 1 : 0;
  }
  if ((raw.alarm_code ?? raw.alarmCode) !== undefined && metrics.alarm_code === undefined) {
    metrics.alarm_code = Number(raw.alarm_code ?? raw.alarmCode);
  }

  const rawStatus = String(
    raw.onlineStatus ??
      raw.online_status ??
      (typeof raw.online === 'boolean' ? (raw.online ? 'online' : 'offline') : 'offline')
  ).toLowerCase();

  let onlineStatus = rawStatus;
  if (onlineStatus !== 'online' && onlineStatus !== 'offline') {
    onlineStatus = onlineStatus === 'alarm' ? 'online' : 'offline';
  }

  const alarmCode = Number(raw.alarmCode ?? raw.alarm_code ?? metrics.alarm_code ?? 0);
  const alarmActive = Boolean(
    onlineStatus === 'online' &&
      (rawStatus === 'alarm' ||
        raw.alarmActive ||
        raw.alarm_active ||
        raw.hasAlarm ||
        alarmCode > 0 ||
        (Number.isFinite(Number(metrics.pressure)) && Number(metrics.pressure) > 0.72) ||
        (Number.isFinite(Number(metrics.temperature)) && Number(metrics.temperature) > 65))
  );

  // Strict Nullable GPS (#17): NEVER default missing/null/0,0 coordinates to fake Taihu coordinates!
  let lon = parseNullableCoord(raw.lon ?? raw.longitude);
  let lat = parseNullableCoord(raw.lat ?? raw.latitude);
  if (lon === 0 && lat === 0) {
    lon = null;
    lat = null;
  }

  const addr = normalizeAddr(raw.deviceAddr ?? raw.device_addr ?? raw.addr);
  const protoVer = raw.protocolVersion || raw.protocol_version || '14+4N';

  return {
    id: raw.id ?? raw.terminalId ?? raw.terminal_id ?? addr,
    deviceAddr: addr,
    name: raw.name || raw.terminalName || raw.terminal_name || `设备 ${addr}`,
    projectId: raw.projectId ?? raw.project_id ?? siteObj?.projectId ?? 1,
    siteId,
    siteGroup: raw.siteGroup || raw.site_group || siteObj?.siteGroup || 'SITE_GROUP_A',
    siteName: raw.siteName || raw.site_name || siteObj?.name || `站点 #${siteId}`,
    protocolVersion: protoVer,
    templateId: raw.templateId || raw.template_id || (protoVer === '10+4N' ? 'tpl-10n-legacy' : 'tpl-14n-default'),
    lon,
    lat,
    coordSystem: raw.coordSystem || raw.coord_system || 'WGS84',
    manualCoordOverride: Boolean(raw.manualCoordOverride ?? raw.manual_coord_override ?? false),
    locationUpdatedAt: raw.locationUpdatedAt || raw.location_updated_at || null,
    onlineStatus,
    alarmActive,
    alarmCode,
    alarmMessage: raw.alarmMessage || raw.alarm_message || (alarmActive ? `遥测越限告警 (状态码:${alarmCode || 102})` : ''),
    lastSeenAt: raw.lastSeenAt || raw.last_seen_at || raw.recordedAt || raw.recorded_at || null,
    firmwareVer: raw.firmwareVer || raw.firmware_ver || '',
    remark: raw.remark || '',
    latestMetrics: metrics
  };
}

function normalizeDataTypeLabel(dt) {
  const s = String(dt || '').toLowerCase();
  if (['数值', 'number', 'float', 'float32', 'float64', 'float8', 'double', 'double precision', 'int', 'int32', 'integer', 'numeric'].includes(s)) return '数值';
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

function normalizeAuthUser(u) {
  if (!u || typeof u !== 'object') return null;
  const account = u.account || u.username || '';
  if (!account) return null;
  const role = u.role || (account === 'admin' ? 'global_admin' : 'operator');
  const isAdmin = role === 'global_admin' || role === 'admin' || account === 'admin';
  const rawGroups = u.allowedSiteGroups || u.allowed_site_groups || (u.allowedSiteGroup || u.allowed_site_group ? [u.allowedSiteGroup || u.allowed_site_group] : []);
  const allowedGroups = rawGroups.includes('ALL') || isAdmin
    ? ['SITE_GROUP_A', 'SITE_GROUP_B']
    : rawGroups.length > 0
      ? rawGroups
      : ['SITE_GROUP_A'];
  const scopeLabel = isAdmin || rawGroups.includes('ALL')
    ? '全部站点'
    : allowedGroups.includes('SITE_GROUP_B') && !allowedGroups.includes('SITE_GROUP_A')
      ? '二区站点'
      : '一区站点';

  const cleanDisplayName = String(u.displayName || u.display_name || account)
    .replace(/[（(][^）)]*站点[^）)]*[）)]\s*$/, '')
    .trim();

  return {
    id: u.id,
    account,
    displayName: cleanDisplayName || account,
    role,
    isAdmin,
    allowedGroups,
    allowedSiteGroup: isAdmin ? 'ALL' : allowedGroups[0] || 'SITE_GROUP_A',
    scopeLabel,
    canControl: Boolean(u.canControl ?? u.can_control ?? true),
    canEditNocode: Boolean(u.canEditNocode ?? u.can_edit_nocode ?? isAdmin),
    isActive: Boolean(u.isActive ?? u.is_active ?? true)
  };
}

const SESSION_TOKEN_KEY = 'iot_v2_session_token';

/* ---------- Central Reactive Store (Zero pre-seeded fake #42 receipt logs!) ---------- */
export const store = reactive({
  // Real Session Auth State (#2)
  authChecking: true,
  authUser: null,
  authToken: typeof window !== 'undefined' ? window.sessionStorage.getItem(SESSION_TOKEN_KEY) || '' : '',

  // Active Navigation State
  activeTab: 'grid', // Default landing page: 运行总览 ('grid' | 'canvas' | 'gis' | 'nocode' | 'protocol')
  selectedTerminalAddr: '',
  gisOpenDetailAddr: '',
  nocodeSubTab: 'query', // 'query' | 'ledger' | 'schema'
  ledgerEntityTab: 'terminals', // 'terminals' | 'sites' | 'projects' | 'maintenance_records'
  ledgerFilterAddr: '',

  // Connectivity State
  apiConnected: false,
  wsConnected: false,
  lastWsTickAt: null,
  wsTickCount: 0,
  walPendingCount: 0,

  // Live Scoped Data Collections
  protocols: createDefaultProtocolTemplates(),
  nocodeTables: [],
  mappings: [],
  projects: [],
  sites: [],
  terminals: [],
  maintenanceRecords: [],
  commandLogs: [],
  anomalyLogs: [],

  // Strict Receipt Tracking by commandUid & newest issuedAt (#6)
  commandsByUid: {},
  latestReceiptsByDevice: {},

  historyByDevice: {},
  layouts: {
    grid: null,
    canvas: null
  },
  usersList: [],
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

/* ---------- Computed Views & Dynamic No-Code Metrics (#14) ---------- */
export const isAuthenticated = computed(() => Boolean(store.authUser?.account));
export const isAdminUser = computed(() => Boolean(store.authUser?.isAdmin));
export const canEditNocodeConfig = computed(() => Boolean(store.authUser?.canEditNocode));

export const visibleProjects = computed(() => store.projects);
export const visibleSites = computed(() => store.sites);
export const visibleTerminals = computed(() => store.terminals);
export const visibleMaintenanceRecords = computed(() => store.maintenanceRecords);

export const globalStats = computed(() => {
  const list = visibleTerminals.value;
  const total = list.length;
  let online = 0;
  let offline = 0;
  let alarm = 0;
  let unknownGps = 0;
  for (const t of list) {
    if (!hasTerminalCoords(t)) unknownGps++;
    if (t.onlineStatus === 'online') {
      online++;
      if (t.alarmActive) alarm++;
    } else {
      offline++;
    }
  }
  const onlineRate = total > 0 ? ((online / total) * 100).toFixed(1) : '0.0';
  return { total, online, offline, alarm, unknownGps, onlineRate };
});

export const selectedTerminal = computed(() => {
  const list = visibleTerminals.value;
  return list.find((t) => t.deviceAddr === store.selectedTerminalAddr) || list[0] || null;
});

const DEFAULT_FALLBACK_METRICS = [
  { key: 'pressure', label: '出水压力', unit: 'MPa', min: 0, max: 1.0 },
  { key: 'flow_rate', label: '瞬时流量', unit: 'm³/h', min: 0, max: 500 },
  { key: 'temperature', label: '出水温度', unit: '°C', min: 0, max: 80 },
  { key: 'voltage', label: '供电电压', unit: 'V', min: 0, max: 420 }
];

const METRIC_RANGE_DEFAULTS = {
  pressure: { min: 0, max: 1.0 },
  flow_rate: { min: 0, max: 500 },
  temperature: { min: 0, max: 80 },
  voltage: { min: 0, max: 420 }
};

/**
 * Dynamic Numeric Metric Definitions driven directly by store.nocodeTables (#14)
 */
export const dynamicNumericMetrics = computed(() => {
  const seen = new Set();
  const out = [];
  for (const tbl of store.nocodeTables) {
    for (const col of tbl.columns || []) {
      const k = col.colKey;
      if (!k || seen.has(k) || ['lon', 'lat', 'alarm_code'].includes(k)) continue;
      if (col.dataType === '数值') {
        seen.add(k);
        const bounds = METRIC_RANGE_DEFAULTS[k] || { min: 0, max: 100 };
        out.push({
          key: k,
          label: col.displayName || k,
          unit: col.unit || '',
          min: bounds.min,
          max: bounds.max
        });
      }
    }
  }
  if (out.length === 0) return DEFAULT_FALLBACK_METRICS;
  return out;
});

export function getMetricMetaByKey(key) {
  return (
    dynamicNumericMetrics.value.find((m) => m.key === key) ||
    DEFAULT_FALLBACK_METRICS.find((m) => m.key === key) || {
      key,
      label: key,
      unit: '',
      min: 0,
      max: 100
    }
  );
}

/**
 * Resolve a live metric value for a terminal, supporting both direct keys
 * and mapped No-Code target column aliases (e.g. oxygen_raw -> oxygen_percent).
 */
export function resolveTerminalMetric(terminal, metricKey) {
  if (!terminal || !metricKey) return undefined;
  const metrics = terminal.latestMetrics || {};
  if (metrics[metricKey] !== undefined && metrics[metricKey] !== null) {
    return metrics[metricKey];
  }
  const tplId = terminal.templateId || '';
  const exactMap = store.mappings.find(
    (m) => m.targetColumn === metricKey && (!tplId || m.templateId === tplId)
  );
  if (exactMap && metrics[exactMap.fieldKey] !== undefined && metrics[exactMap.fieldKey] !== null) {
    return metrics[exactMap.fieldKey];
  }
  const anyMap = store.mappings.find((m) => m.targetColumn === metricKey);
  if (anyMap && metrics[anyMap.fieldKey] !== undefined && metrics[anyMap.fieldKey] !== null) {
    return metrics[anyMap.fieldKey];
  }
  return undefined;
}

/**
 * Find the exact bound ProtocolTemplate for a terminal (NEVER silently falling back
 * to another template when an explicit templateId is configured!).
 */
export function findTerminalTemplate(terminal) {
  if (!terminal) return null;
  if (terminal.templateId) {
    return store.protocols.find((p) => p.id === terminal.templateId) || null;
  }
  const defaultId = (terminal.protocolVersion || '14+4N') === '10+4N' ? 'tpl-10n-legacy' : 'tpl-14n-default';
  return store.protocols.find((p) => p.id === defaultId) || null;
}

function parseNullableBound(v) {
  if (v === null || v === undefined || v === '') return null;
  const n = Number(v);
  return Number.isFinite(n) ? n : null;
}

function normalizeControlSlot(slot, idx = 0) {
  const fieldKey = slot.fieldKey || slot.field_key || slot.key || `slot_${idx}`;
  const rawWidget = String(slot.controlWidget || slot.control_widget || slot.controlKind || slot.control_kind || '').toLowerCase();
  const inferredSwitch = rawWidget === 'switch' || (!rawWidget && (fieldKey.toLowerCase().includes('switch') || (slot.enumLabels && Object.keys(slot.enumLabels).length === 2)));
  const widget = inferredSwitch ? 'switch' : 'number';
  const rawMin = parseNullableBound(slot.min);
  const rawMax = parseNullableBound(slot.max);
  const min = rawMin !== null ? rawMin : widget === 'switch' ? 0 : null;
  const max = rawMax !== null ? rawMax : widget === 'switch' ? 1 : null;
  const rawEnum = slot.enumLabels || slot.enum_labels || null;
  let enumLabels = null;
  if (rawEnum && typeof rawEnum === 'object' && Object.keys(rawEnum).length > 0) {
    enumLabels = { ...rawEnum };
  } else if (widget === 'switch') {
    enumLabels = { '0': '停机/关闭', '1': '启动/开启' };
  }
  return {
    ...slot,
    slotIndex: Number(slot.slotIndex ?? idx),
    fieldKey,
    label: slot.label || slot.name || fieldKey,
    dataType: slot.dataType || slot.data_type || (widget === 'switch' ? 'uint32' : 'float32'),
    unit: slot.unit || '',
    controlWidget: widget,
    controlKind: widget,
    min,
    max,
    enumLabels
  };
}

/**
 * Return ALL declared downlink control commands for a terminal's bound protocol template.
 * NEVER defaults to commands[0] and NEVER infers control capabilities from protocolVersion!
 */
export function getTerminalControlCommands(terminal) {
  const tpl = findTerminalTemplate(terminal);
  if (!tpl || !Array.isArray(tpl.commands)) return [];
  return tpl.commands
    .filter((c) => {
      const dir = String(c?.direction || '').toLowerCase();
      return dir === 'downlink' || dir === 'down' || Boolean(c?.isControl);
    })
    .map((c) => {
      const rawSlots = Array.isArray(c.slots) ? c.slots : Array.isArray(c.fields) ? c.fields : [];
      return {
        ...c,
        cmdHex: cleanHex(c.cmdHex || c.cmd_hex || ''),
        name: c.name || `控制指令 0x${cleanHex(c.cmdHex || c.cmd_hex || '')}`,
        slots: rawSlots.map((s, idx) => normalizeControlSlot(s, idx))
      };
    });
}

/**
 * Legacy-compatible helper retained for capability checks (strictly template-driven).
 */
export function getTerminalCapabilities(terminal) {
  const cmds = getTerminalControlCommands(terminal);
  if (cmds.length === 0) {
    return { hasControlCommands: false, supportsPumpSwitch: false, supportsSetPressure: false, downCmdHex: '' };
  }
  const primary = cmds[0];
  const allSlots = cmds.flatMap((c) => c.slots || []);
  return {
    hasControlCommands: true,
    supportsPumpSwitch: allSlots.some((s) => s.controlWidget === 'switch' || s.fieldKey === 'pump_switch'),
    supportsSetPressure: allSlots.some((s) => ['target_pressure', 'target_pressure_setpoint'].includes(s.fieldKey)),
    downCmdHex: primary.cmdHex
  };
}

/**
 * Anti-Blind-Control Check
 */
export function getControlLockState(terminal) {
  if (!terminal || !terminal.deviceAddr) {
    return { locked: true, reason: '未绑定有效设备，已禁止远程控制' };
  }
  if (store.authUser && !store.authUser.canControl) {
    return { locked: true, reason: '当前账号无远程控制权限' };
  }
  if (!store.wsConnected) {
    return { locked: true, reason: '实时连接已断开，已禁止远程控制' };
  }
  if (terminal.onlineStatus !== 'online') {
    return { locked: true, reason: '设备当前离线，已禁止远程控制' };
  }
  return { locked: false, reason: '' };
}

/* ---------- Dynamic History Ring Buffer ---------- */
function appendTerminalHistory(terminal) {
  if (!terminal || !terminal.deviceAddr || terminal.onlineStatus !== 'online') return;
  const addr = terminal.deviceAddr;
  if (!store.historyByDevice[addr]) {
    store.historyByDevice[addr] = [];
  }
  const buf = store.historyByDevice[addr];
  const sample = { ts: terminal.lastSeenAt || new Date().toISOString() };
  for (const [k, v] of Object.entries(terminal.latestMetrics || {})) {
    const num = Number(v);
    if (Number.isFinite(num)) sample[k] = num;
  }
  // Project active mapped target columns (e.g. oxygen_raw -> oxygen_percent) into live trend history
  for (const m of store.mappings) {
    if (m.targetColumn && sample[m.targetColumn] === undefined && sample[m.fieldKey] !== undefined) {
      if (!terminal.templateId || m.templateId === terminal.templateId) {
        sample[m.targetColumn] = sample[m.fieldKey];
      }
    }
  }
  buf.push(sample);
  if (buf.length > 60) {
    buf.splice(0, buf.length - 60);
  }
}

/* ---------- Unified Authenticated API Client (Zero X-User-Account trust!) ---------- */
export async function apiRequest(path, options = {}) {
  const headers = {
    ...(options.body && !(options.body instanceof FormData) ? { 'Content-Type': 'application/json' } : {}),
    ...(store.authToken ? { Authorization: `Bearer ${store.authToken}` } : {}),
    ...(options.headers || {})
  };

  const resp = await fetch(path, {
    method: options.method || 'GET',
    credentials: 'include',
    headers,
    body:
      options.body && typeof options.body === 'object' && !(options.body instanceof FormData)
        ? JSON.stringify(options.body)
        : options.body
  });

  if (resp.status === 401 && !options.skipAuthRedirect) {
    clearClientAuthState();
    const err = new Error('登录会话已失效，请重新登录');
    err.status = 401;
    throw err;
  }

  const contentType = resp.headers.get('content-type') || '';
  if (options.expectBlob || contentType.includes('text/csv') || contentType.includes('application/octet-stream')) {
    if (!resp.ok) {
      const errText = await resp.text();
      let parsedMsg = errText;
      try {
        const j = JSON.parse(errText);
        parsedMsg = j.message || j.error || errText;
      } catch {
        // plain text
      }
      const err = new Error(parsedMsg || `导出失败 (HTTP ${resp.status})`);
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
    const msg = data?.message || data?.error || `请求失败 (HTTP ${resp.status})`;
    const err = new Error(msg);
    err.status = resp.status;
    err.payload = data;
    throw err;
  }
  return data;
}

/* ---------- Real Authentication Lifecycle (#2) ---------- */
function clearClientAuthState() {
  disconnectRealtimeWs();
  store.authUser = null;
  store.authToken = '';
  if (typeof window !== 'undefined') {
    window.sessionStorage.removeItem(SESSION_TOKEN_KEY);
  }
  store.activeTab = 'grid';
  store.ledgerFilterAddr = '';
  store.gisOpenDetailAddr = '';
  store.selectedTerminalAddr = '';
  store.layouts = { grid: null, canvas: null };
  store.projects = [];
  store.sites = [];
  store.terminals = [];
  store.maintenanceRecords = [];
  store.commandLogs = [];
  store.anomalyLogs = [];
  store.commandsByUid = {};
  store.latestReceiptsByDevice = {};
  store.historyByDevice = {};
  store.usersList = [];
}

export async function checkSessionOnBoot() {
  store.authChecking = true;
  try {
    const res = await apiRequest('/api/v1/auth/me', { skipAuthRedirect: true });
    const user = normalizeAuthUser(res?.user || res?.data || res);
    if (user) {
      store.authUser = user;
      if (res?.token) {
        store.authToken = res.token;
        window.sessionStorage.setItem(SESSION_TOKEN_KEY, res.token);
      }
      store.apiConnected = true;
      await refreshAllData();
      connectRealtimeWs();
    } else {
      clearClientAuthState();
    }
  } catch {
    clearClientAuthState();
  } finally {
    store.authChecking = false;
  }
}

export async function loginWithPassword(account, password) {
  const res = await apiRequest('/api/v1/auth/login', {
    method: 'POST',
    skipAuthRedirect: true,
    body: {
      account: String(account || '').trim(),
      username: String(account || '').trim(),
      password: String(password || '')
    }
  });
  const token = res?.token || res?.sessionToken || '';
  if (token) {
    store.authToken = token;
    if (typeof window !== 'undefined') {
      window.sessionStorage.setItem(SESSION_TOKEN_KEY, token);
    }
  }
  const user = normalizeAuthUser(res?.user || res?.data || res);
  if (!user) {
    throw new Error('服务端未返回有效用户信息');
  }
  store.authUser = user;
  store.apiConnected = true;
  await refreshAllData();
  connectRealtimeWs();
  pushToast(`欢迎登录，${user.displayName}（${user.scopeLabel}）`, 'success');
  return user;
}

export async function logoutSession() {
  try {
    await apiRequest('/api/v1/auth/logout', { method: 'POST', skipAuthRedirect: true });
  } catch {
    // ignore network error on logout
  }
  clearClientAuthState();
  pushToast('已安全退出登录', 'info');
}

export async function loadAuthUsers() {
  if (!store.authUser?.isAdmin) return;
  const res = await apiRequest('/api/v1/auth/users');
  const list = extractList(res, ['users', 'data', 'items']);
  store.usersList = list.map((u) => normalizeAuthUser(u)).filter(Boolean);
}

/* ---------- Data Loaders ---------- */
export async function refreshAllData() {
  if (!store.authUser) return;
  const [sitesRes, projectsRes, terminalsRes, snapsRes] = await Promise.all([
    apiRequest('/api/v1/ledgers/sites'),
    apiRequest('/api/v1/ledgers/projects'),
    apiRequest('/api/v1/ledgers/terminals'),
    apiRequest('/api/v1/realtime/snapshots').catch(() => null)
  ]);

  store.apiConnected = true;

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

  const ledgerTerminals = extractList(terminalsRes, ['data', 'items', 'rows', 'terminals']);
  const snapTerminals = snapsRes ? extractList(snapsRes, ['snapshots', 'terminals', 'data', 'items']) : [];
  const snapByAddr = {};
  for (const st of snapTerminals) {
    const addr = normalizeAddr(st.deviceAddr ?? st.device_addr ?? st.addr);
    if (addr) snapByAddr[addr] = st;
  }

  const mergedRaw = ledgerTerminals.length > 0
    ? ledgerTerminals.map((lt) => {
        const addr = normalizeAddr(lt.deviceAddr ?? lt.device_addr);
        return snapByAddr[addr] ? { ...lt, ...snapByAddr[addr], id: lt.id } : lt;
      })
    : snapTerminals;

  store.terminals = mergedRaw.map((t) => normalizeTerminal(t, siteMap));
  for (const t of store.terminals.slice(0, 50)) {
    appendTerminalHistory(t);
  }

  if (
    store.terminals.length > 0 &&
    !store.terminals.some((t) => t.deviceAddr === store.selectedTerminalAddr)
  ) {
    store.selectedTerminalAddr = store.terminals[0].deviceAddr;
  }

  const tasks = [
    loadProtocols(),
    loadNocodeTablesAndMappings(),
    loadMaintenanceRecords(),
    loadCommandAndAnomalyLogs(),
    loadSavedLayouts()
  ];
  if (store.authUser?.isAdmin) {
    tasks.push(loadAuthUsers());
  }
  await Promise.allSettled(tasks);
}

function normalizeProtocolCommand(cmd, idx = 0) {
  const rawSlots = Array.isArray(cmd?.slots)
    ? cmd.slots
    : Array.isArray(cmd?.fields)
      ? cmd.fields
      : [];
  const slots = rawSlots.map((s, sIdx) => {
    const fKey = s.fieldKey || s.field_key || s.key || `slot_${sIdx}`;
    const lbl = s.label || s.name || fKey || `数据项 #${sIdx + 1}`;
    const rawRole = s.gpsRole || s.gps_role || '';
    const gpsRole =
      rawRole === 'lon' || rawRole === 'lat'
        ? rawRole
        : fKey === 'lon'
          ? 'lon'
          : fKey === 'lat'
            ? 'lat'
            : 'none';
    const rawWidget = s.controlWidget || s.control_widget || s.controlKind || s.control_kind || '';
    const minVal = parseNullableBound(s.min);
    const maxVal = parseNullableBound(s.max);
    const rawEnum = s.enumLabels || s.enum_labels || null;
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
      tolerance: s.tolerance !== undefined && s.tolerance !== null && s.tolerance !== '' ? Number(s.tolerance) : undefined,
      controlWidget: rawWidget || undefined,
      controlKind: rawWidget || undefined,
      min: minVal,
      max: maxVal,
      enumLabels: rawEnum && typeof rawEnum === 'object' ? { ...rawEnum } : undefined,
      gpsRole,
      gpsFormat: s.gpsFormat || s.gps_format || 'float_deg',
      coordSystem: s.coordSystem || s.coord_system || 'WGS84'
    };
  });
  const cleanCmdHex = String(cmd?.cmdHex || cmd?.cmd_hex || '0001')
    .replace(/^0x/i, '')
    .toUpperCase()
    .padStart(4, '0');
  const count = Number(cmd?.expectedSlots ?? cmd?.slotCount ?? cmd?.expectedN ?? slots.length);
  const rawDir = String(cmd?.direction || 'uplink').toLowerCase();
  const direction = rawDir === 'ack' ? 'receipt' : rawDir === 'up' ? 'uplink' : rawDir === 'down' ? 'downlink' : rawDir;
  return {
    ...cmd,
    cmdHex: cleanCmdHex,
    name: cmd?.name || `指令 #${idx + 1}`,
    direction,
    capabilities: Array.isArray(cmd?.capabilities) ? cmd.capabilities : undefined,
    pairedAckCmd: cmd?.pairedAckCmd || cmd?.paired_ack_cmd,
    pairedDownCmd: cmd?.pairedDownCmd || cmd?.paired_down_cmd,
    expectedSlots: count,
    slotCount: slots.length,
    expectedN: slots.length,
    slots,
    fields: slots
  };
}

export async function loadProtocols() {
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
        specStatus: p.specStatus || p.spec_status || 'pending_board_lock',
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
  const [tblRes, mapRes] = await Promise.all([
    apiRequest('/api/v1/nocode/tables'),
    apiRequest('/api/v1/mappings')
  ]);
  const tbls = extractList(tblRes, ['tables', 'data', 'items']);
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

  const maps = extractList(mapRes, ['mappings', 'data', 'items']);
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

export async function loadMaintenanceRecords() {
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

/* ---------- Strict Monotonic Receipt Tracking by commandUid (#6 & v2.0.1) ---------- */
const TERMINAL_RECEIPT_STATUSES = new Set([
  'applied_confirmed',
  'verified_readback',
  'exec_failed',
  'readback_mismatch',
  'invalid_receipt',
  'session_disconnected',
  'unknown_or_timeout',
  'rejected_offline'
]);

function receiptStatusRank(status) {
  return TERMINAL_RECEIPT_STATUSES.has(status) ? 2 : 1;
}

function mergeCommandRecordMonotonic(existing, incoming) {
  if (!existing) return incoming;
  if (!incoming) return existing;
  if (existing.commandUid && incoming.commandUid && existing.commandUid === incoming.commandUid) {
    const existingRank = receiptStatusRank(existing.receiptStatus);
    const incomingRank = receiptStatusRank(incoming.receiptStatus);
    if (existingRank > incomingRank) {
      // NEVER regress a terminal state (applied_confirmed / exec_failed / etc.) back to pending!
      return {
        ...incoming,
        ...existing,
        id: existing.id || incoming.id,
        seqId: existing.seqId || incoming.seqId
      };
    }
    if (
      existingRank === incomingRank &&
      Number(existing.stateVersion || 0) > Number(incoming.stateVersion || 0)
    ) {
      return existing;
    }
  }
  return incoming;
}

function upsertCommandLogMonotonic(cmdObj) {
  if (!cmdObj) return cmdObj;
  const existingByUid = cmdObj.commandUid ? store.commandsByUid[cmdObj.commandUid] : null;
  const merged = mergeCommandRecordMonotonic(existingByUid, cmdObj);
  if (merged.commandUid) {
    store.commandsByUid[merged.commandUid] = merged;
  }
  const idx = store.commandLogs.findIndex(
    (c) => c.commandUid && merged.commandUid && c.commandUid === merged.commandUid
  );
  if (idx >= 0) {
    const cur = mergeCommandRecordMonotonic(store.commandLogs[idx], merged);
    store.commandLogs.splice(idx, 1, cur);
    return cur;
  }
  store.commandLogs.unshift(merged);
  return merged;
}

function applyCommandRecordToReceiptState(cmdObj) {
  if (!cmdObj || !cmdObj.deviceAddr) return null;
  const existingByUid = cmdObj.commandUid ? store.commandsByUid[cmdObj.commandUid] : null;
  const effective = mergeCommandRecordMonotonic(existingByUid, cmdObj);
  if (effective.commandUid) {
    store.commandsByUid[effective.commandUid] = effective;
  }

  const addr = effective.deviceAddr;
  const current = store.latestReceiptsByDevice[addr];
  const incomingIssuedMs = new Date(effective.issuedAt || 0).getTime() || 0;
  const currentIssuedMs = current ? new Date(current.issuedAt || 0).getTime() || 0 : -1;

  if (current && current.commandUid && current.commandUid === effective.commandUid) {
    if (receiptStatusRank(current.receiptStatus) > receiptStatusRank(effective.receiptStatus)) {
      return effective;
    }
  }

  if (
    !current ||
    (current.commandUid && current.commandUid === effective.commandUid) ||
    incomingIssuedMs >= currentIssuedMs
  ) {
    store.latestReceiptsByDevice[addr] = {
      commandUid: effective.commandUid,
      receiptStatus: effective.receiptStatus,
      receiptLabel: RECEIPT_META[effective.receiptStatus]?.label || effective.receiptLabel,
      seqId: effective.seqId,
      stateVersion: Number(effective.stateVersion || 0),
      issuedAt: effective.issuedAt,
      updatedAt: effective.confirmedAt || effective.issuedAt
    };
  }
  return effective;
}

export async function loadCommandAndAnomalyLogs() {
  const [cmdRes, anomRes] = await Promise.all([
    apiRequest('/api/v1/commands/logs'),
    apiRequest('/api/v1/anomalies')
  ]);
  const rawCmds = extractList(cmdRes, ['logs', 'commands', 'data', 'items']).map(normalizeCommandLog);
  // Preserve monotonic terminal finality across stale HTTP logs on reconnect!
  const cmds = rawCmds.map((c) => mergeCommandRecordMonotonic(store.commandsByUid[c.commandUid], c));
  // Sort strictly by issuedAt DESC, id DESC so the newest command per device always wins (#6)
  cmds.sort((a, b) => {
    const ta = new Date(a.issuedAt || 0).getTime() || 0;
    const tb = new Date(b.issuedAt || 0).getTime() || 0;
    if (tb !== ta) return tb - ta;
    return Number(b.id || 0) - Number(a.id || 0);
  });
  store.commandLogs = cmds;

  // Process oldest-to-newest monotonically (never downgrading an already-terminal commandUid!)
  for (let i = cmds.length - 1; i >= 0; i--) {
    applyCommandRecordToReceiptState(cmds[i]);
  }

  const anoms = extractList(anomRes, ['anomalies', 'logs', 'data', 'items']);
  store.anomalyLogs = anoms.map(normalizeAnomalyLog);
}

function normalizeCommandLog(c) {
  const status = c.receiptStatus || c.receipt_status || 'pending';
  return {
    id: c.id || 0,
    commandUid: c.commandUid || c.command_uid || `CMD-${c.id || Date.now()}`,
    deviceAddr: normalizeAddr(c.deviceAddr ?? c.device_addr),
    protocolVersion: c.protocolVersion || c.protocol_version || '14+4N',
    cmdHex: c.cmdHex || c.cmd_hex || '0x0101',
    seqId: Number(c.seqId ?? c.seq_id ?? 0),
    stateVersion: Number(c.stateVersion ?? c.state_version ?? 0),
    actionLabel: c.actionLabel || c.action_label || c.action || '远程控制指令',
    receiptStatus: status,
    receiptLabel: RECEIPT_META[status]?.label || c.receiptLabel || c.receipt_label || status,
    retryCount: Number(c.retryCount ?? c.retry_count ?? 0),
    issuedBy: c.issuedBy || c.issued_by || '',
    issuedAt: c.issuedAt || c.issued_at || c.createdAt || new Date().toISOString(),
    confirmedAt: c.confirmedAt || c.confirmed_at || null,
    detail: c.detail || ''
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
      (reason === 'incomplete_frame_timeout'
        ? '半帧等待超时 (500ms) -> 1字节滑动重同步'
        : reason === 'bad_length'
          ? '非法帧长拦截 -> 1字节滑动重同步'
          : reason === 'tail_mismatch'
            ? '帧尾失配拦截 -> 1字节滑动重同步'
            : '校验不通过 -> 1字节滑动重同步'),
    rawHex: a.rawHex || a.raw_hex || ''
  };
}

/* ---------- Layout Normalization ---------- */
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
  temperature: '°C',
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
        label: n.label || n.title || '组态组件',
        metricKey,
        unit: n.unit ?? DEFAULT_METRIC_UNITS[metricKey] ?? '',
        x,
        y,
        // Preserve explicit deviceAddr strictly (empty string if unbound — never auto-fallback!)
        deviceAddr: n.deviceAddr ? normalizeAddr(n.deviceAddr) : ''
      };
    })
  };
}

export async function loadSavedLayouts() {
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

/* ---------- Strict Template-Driven Command Dispatch (Zero Implicit Slot Filling!) ---------- */
export async function dispatchTerminalCommand({
  terminal,
  cmdDef = null,
  cmdHex = '',
  slotValues = null,
  params = null,
  actionLabel = ''
}) {
  if (!terminal || !terminal.deviceAddr) {
    pushToast('未绑定目标设备，已拦截指令下发', 'error');
    return { ok: false, receiptStatus: 'rejected_unbound' };
  }

  const lock = getControlLockState(terminal);
  if (lock.locked) {
    pushToast(`已拦截：${lock.reason}`, 'error');
    return { ok: false, receiptStatus: 'rejected_offline', reason: lock.reason };
  }

  const downlinkCmds = getTerminalControlCommands(terminal);
  if (downlinkCmds.length === 0) {
    pushToast('该终端仅支持数据上报，未配置远程控制命令', 'error');
    return { ok: false, receiptStatus: 'no_control_commands' };
  }

  const targetHex = cleanHex(cmdDef?.cmdHex || cmdHex || '');
  const resolvedCmd =
    (targetHex && downlinkCmds.find((c) => cleanHex(c.cmdHex) === targetHex)) ||
    (downlinkCmds.length === 1 && !targetHex ? downlinkCmds[0] : null);

  if (!resolvedCmd) {
    pushToast(`控制命令 0x${targetHex || '????'} 未在当前设备协议模板中声明`, 'error');
    return { ok: false, receiptStatus: 'unknown_control_command' };
  }

  const expectedSlots = resolvedCmd.slots || [];
  if (!Array.isArray(slotValues) || slotValues.length !== expectedSlots.length) {
    pushToast(`组合指令参数不完整：需明确提供全部 ${expectedSlots.length} 个参数槽位`, 'error');
    return { ok: false, receiptStatus: 'missing_required_slots' };
  }

  const typedSlots = [];
  const cleanParams = { ...(params || {}) };
  for (let i = 0; i < expectedSlots.length; i++) {
    const s = expectedSlots[i];
    const rawVal = slotValues[i];
    if (rawVal === '' || rawVal === null || rawVal === undefined) {
      pushToast(`请明确填写参数「${s.label}」后再下发`, 'error');
      return { ok: false, receiptStatus: 'missing_required_slots' };
    }
    const num = Number(rawVal);
    if (!Number.isFinite(num)) {
      pushToast(`参数「${s.label}」数值非法`, 'error');
      return { ok: false, receiptStatus: 'param_out_of_range' };
    }
    if (s.controlWidget === 'switch' && num !== 0 && num !== 1) {
      pushToast(`开关参数「${s.label}」必须明确选择 0 或 1`, 'error');
      return { ok: false, receiptStatus: 'param_out_of_range' };
    }
    if (s.min !== null && s.min !== undefined && num < s.min) {
      pushToast(`参数「${s.label}」不能小于 ${s.min}${s.unit ? ` ${s.unit}` : ''}`, 'error');
      return { ok: false, receiptStatus: 'param_out_of_range' };
    }
    if (s.max !== null && s.max !== undefined && num > s.max) {
      pushToast(`参数「${s.label}」不能大于 ${s.max}${s.unit ? ` ${s.unit}` : ''}`, 'error');
      return { ok: false, receiptStatus: 'param_out_of_range' };
    }
    cleanParams[s.fieldKey] = num;
    typedSlots.push({
      fieldKey: s.fieldKey,
      type: s.dataType || (s.controlWidget === 'switch' ? 'uint32' : 'float32'),
      value: num
    });
  }

  const addr = terminal.deviceAddr;
  const clientUid = `cmd-ui-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
  const nowIso = new Date().toISOString();

  applyCommandRecordToReceiptState({
    commandUid: clientUid,
    deviceAddr: addr,
    receiptStatus: 'pending',
    receiptLabel: RECEIPT_META.pending.label,
    seqId: 0,
    issuedAt: nowIso
  });

  try {
    const cleanCmdHex = cleanHex(resolvedCmd.cmdHex);
    const payload = {
      commandUid: clientUid,
      deviceAddr: addr,
      cmdHex: cleanCmdHex,
      actionLabel: actionLabel || resolvedCmd.name || `控制指令 0x${cleanCmdHex}`,
      params: cleanParams,
      payload: cleanParams,
      slotValues: typedSlots.map((s) => s.value),
      slots: typedSlots
    };

    const res = await apiRequest('/api/v1/commands/send', {
      method: 'POST',
      body: payload
    });
    const rawCmdObj = normalizeCommandLog(res?.command || res?.data || res || {});
    const cmdObj = upsertCommandLogMonotonic(rawCmdObj);
    applyCommandRecordToReceiptState(cmdObj);

    const isBadStatus = ['readback_mismatch', 'exec_failed', 'invalid_receipt', 'rejected_offline'].includes(cmdObj.receiptStatus);
    const isWarnStatus = ['unknown_or_timeout', 'session_disconnected'].includes(cmdObj.receiptStatus);
    pushToast(
      `${terminal.name} (${addr})：${RECEIPT_META[cmdObj.receiptStatus]?.label || cmdObj.receiptLabel}${cmdObj.seqId ? ` [#${cmdObj.seqId}]` : ''}`,
      isBadStatus ? 'error' : isWarnStatus ? 'info' : 'success'
    );
    return { ok: !isBadStatus, ...cmdObj };
  } catch (err) {
    if (err.status === 409) {
      applyCommandRecordToReceiptState({
        commandUid: clientUid,
        deviceAddr: addr,
        receiptStatus: 'rejected_offline',
        receiptLabel: RECEIPT_META.rejected_offline.label,
        seqId: 0,
        issuedAt: new Date().toISOString()
      });
      pushToast(`防误控拦截：${err.message}`, 'error');
      await loadCommandAndAnomalyLogs().catch(() => {});
      return { ok: false, receiptStatus: 'rejected_offline' };
    }
    if (store.latestReceiptsByDevice[addr]?.commandUid === clientUid && store.latestReceiptsByDevice[addr]?.receiptStatus === 'pending') {
      delete store.latestReceiptsByDevice[addr];
    }
    pushToast(`指令发送失败：${err.message}`, 'error');
    return { ok: false, error: err.message };
  }
}

/* ---------- Protocol Hex Preview (Real Backend Truth First, Local Segment Fallback Only — Extra #7) ---------- */
function normalizeServerPreviewFrame(sf, localFallbackFrame, tpl) {
  if (!sf || typeof sf !== 'object') return localFallbackFrame || null;
  const rawFields = Array.isArray(sf.decodedFields)
    ? sf.decodedFields
    : Array.isArray(sf.fields)
      ? sf.fields
      : sf.values && typeof sf.values === 'object'
        ? Object.entries(sf.values).map(([k, v], i) => ({ slotIndex: i, fieldKey: k, label: k, value: v, dataType: 'float32', unit: '' }))
        : [];

  const decodedFields = rawFields.map((f, idx) => ({
    slotIndex: Number(f.slotIndex ?? idx),
    fieldKey: f.fieldKey || f.key || `slot_${idx}`,
    label: f.label || f.name || f.fieldKey || f.key || `第 ${idx + 1} 项`,
    dataType: f.dataType || 'float32',
    rawHex: f.rawHex || localFallbackFrame?.decodedFields?.[idx]?.rawHex || '',
    value: typeof f.value === 'number' && f.dataType === 'float32' ? Number(f.value.toFixed(4)) : f.value,
    unit: f.unit ?? localFallbackFrame?.decodedFields?.[idx]?.unit ?? ''
  }));

  let wgs84 = null;
  if (sf.wgs84 && Number.isFinite(Number(sf.wgs84.lon)) && Number.isFinite(Number(sf.wgs84.lat))) {
    wgs84 = {
      lon: Number(Number(sf.wgs84.lon).toFixed(6)),
      lat: Number(Number(sf.wgs84.lat).toFixed(6)),
      sourceSystem: sf.wgs84.sourceSystem || 'WGS84'
    };
  } else if (sf.gps?.hasGps && Number.isFinite(Number(sf.gps.wgs84Lon)) && Number.isFinite(Number(sf.gps.wgs84Lat))) {
    wgs84 = {
      lon: Number(Number(sf.gps.wgs84Lon).toFixed(6)),
      lat: Number(Number(sf.gps.wgs84Lat).toFixed(6)),
      sourceSystem: sf.gps.sourceCoordSystem || 'WGS84'
    };
  }

  const rawSegments = Array.isArray(sf.segments) && sf.segments.length > 0
    ? sf.segments.map((seg) => ({
        name: seg.name || seg.label || '字节段',
        range: seg.range || (seg.offset !== undefined && seg.length !== undefined ? `${seg.offset}..${seg.offset + seg.length - 1} (${seg.length}B)` : ''),
        hex: seg.hex || seg.rawHex || '',
        meaning: seg.meaning || seg.detail || seg.decoded || '',
        kind: seg.kind || 'data'
      }))
    : localFallbackFrame?.segments || [];

  const cmdHexRaw = String(sf.cmdHex || sf.cmdCode || '').replace(/^0x/i, '').toUpperCase().padStart(4, '0');
  const cmdDef = (tpl?.commands || []).find((c) => cleanHex(c.cmdHex) === cmdHexRaw);

  return {
    frameLen: Number(sf.frameLen ?? localFallbackFrame?.frameLen ?? 0),
    deviceAddr: normalizeAddr(sf.deviceAddr ?? localFallbackFrame?.deviceAddr),
    cmdHex: '0x' + cmdHexRaw,
    cmdName: sf.cmdName || cmdDef?.name || localFallbackFrame?.cmdName || `指令 0x${cmdHexRaw}`,
    direction: sf.direction || cmdDef?.direction || 'uplink',
    seqId: Number(sf.seqId ?? 0),
    slotCount: Number(sf.slotCount ?? decodedFields.length),
    crcValid: Boolean(sf.crcValid ?? sf.checksumOk ?? true),
    expectedCrcHex: sf.expectedCrcHex || sf.expectedChecksumHex || localFallbackFrame?.expectedCrcHex || '',
    actualCrcHex: sf.actualCrcHex || sf.checksumHex || localFallbackFrame?.actualCrcHex || '',
    segments: rawSegments,
    decodedFields,
    wgs84
  };
}

export async function previewProtocolHex(rawHex, template) {
  const localDecoded = decodeHexPreviewLocal(rawHex, template);
  if (!store.apiConnected) {
    return { source: 'local_engine', ...localDecoded };
  }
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

  const srvFramesRaw = Array.isArray(serverRes?.frames)
    ? serverRes.frames
    : serverRes?.frame
      ? [serverRes.frame]
      : [];
  const srvAnoms = Array.isArray(serverRes?.anomalies) ? serverRes.anomalies : [];
  const normFrames = srvFramesRaw.map((sf, idx) => normalizeServerPreviewFrame(sf, localDecoded.frames?.[idx], template));
  const hasValidFrame = normFrames.length > 0;
  const hasAnomalies = srvAnoms.length > 0;

  return {
    source: 'gateway_api',
    serverResponse: serverRes,
    valid: Boolean(serverRes?.valid ?? (hasValidFrame && !hasAnomalies)),
    hasValidFrame,
    recoveredAfterSliding: Boolean(serverRes?.recoveredAfterSliding ?? (hasValidFrame && hasAnomalies)),
    versionType: serverRes?.versionType || normFrames[0]?.versionType || template?.versionType || '14+4N',
    checksumAlgo: serverRes?.checksumAlgo || template?.checksumAlgo || 'CRC16-MODBUS',
    frames: normFrames,
    anomalies: srvAnoms,
    primary: normFrames[0] || null
  };
}

/* ---------- Authenticated 1s WebSocket Manager (Cookie-Only /ws/realtime, Zero URL Tokens!) ---------- */
let wsInstance = null;
let wsReconnectTimer = null;
let currentWsSession = 0;

export function disconnectRealtimeWs() {
  currentWsSession++;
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
}

export function connectRealtimeWs() {
  if (!store.authUser) return;
  disconnectRealtimeWs();
  const mySession = currentWsSession;

  if (typeof window === 'undefined') return;
  const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  // Strictly cookie-only same-origin WS URL — NEVER place session tokens in URL query parameters!
  const url = `${proto}//${window.location.host}/ws/realtime`;

  try {
    const ws = new WebSocket(url);
    wsInstance = ws;

    ws.onopen = () => {
      if (mySession !== currentWsSession) return;
      store.wsConnected = true;
      store.apiConnected = true;
      store.lastWsTickAt = new Date().toISOString();
      // Re-fetch command receipts on WS reconnect monotonically (terminal states never regress!)
      loadCommandAndAnomalyLogs().catch(() => {});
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

    ws.onerror = () => {};

    ws.onclose = (evt) => {
      if (mySession !== currentWsSession) return;
      store.wsConnected = false;
      const reasonLower = String(evt?.reason || '').toLowerCase();
      const isAuthRevoked =
        evt?.code === 4401 ||
        evt?.code === 1008 ||
        evt?.code === 4403 ||
        reasonLower.includes('revok') ||
        reasonLower.includes('unauth') ||
        reasonLower.includes('disabled');
      if (isAuthRevoked) {
        clearClientAuthState();
        pushToast('登录会话已失效或权限已变更，请重新登录', 'error');
        return;
      }
      if (store.authUser) {
        // Verify session immediately so server-side logout/disable kicks back to LoginView right away
        apiRequest('/api/v1/auth/me')
          .then(() => {
            if (mySession === currentWsSession && store.authUser) {
              wsReconnectTimer = setTimeout(() => {
                if (mySession === currentWsSession && store.authUser) connectRealtimeWs();
              }, 2500);
            }
          })
          .catch(() => {
            // 401 already cleared client auth state via apiRequest
          });
      }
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
      if (!addr) continue;
      seenAddrs.add(addr);
      const prev = existingByAddr[addr] || {};
      const merged = { ...prev, ...raw };
      const norm = normalizeTerminal(merged, siteMap);
      if (norm.onlineStatus !== 'online' && prev.lastSeenAt && !raw.lastSeenAt && !raw.last_seen_at) {
        norm.lastSeenAt = prev.lastSeenAt;
      }
      updatedList.push(norm);
      if (updatedList.length <= 60 || addr === store.selectedTerminalAddr) {
        appendTerminalHistory(norm);
      }
    }

    if (msg.partial) {
      for (const oldT of store.terminals) {
        if (!seenAddrs.has(oldT.deviceAddr)) updatedList.push(oldT);
      }
    }
    store.terminals = updatedList;
    if (
      store.terminals.length > 0 &&
      !store.terminals.some((t) => t.deviceAddr === store.selectedTerminalAddr)
    ) {
      store.selectedTerminalAddr = store.terminals[0].deviceAddr;
    }
    return;
  }

  if (type === 'auth_revoked' || type === 'session_revoked' || type === 'force_logout') {
    clearClientAuthState();
    pushToast(msg.message || '登录会话已失效，请重新登录', 'error');
    return;
  }

  if (type === 'command_receipt') {
    const rawCmd = msg.command || msg.data || msg;
    const normCmd = normalizeCommandLog(rawCmd);
    const merged = upsertCommandLogMonotonic(normCmd);
    applyCommandRecordToReceiptState(merged);
    return;
  }

  if (type === 'frame_anomaly') {
    const normAnom = normalizeAnomalyLog(msg.anomaly || msg.data || msg);
    store.anomalyLogs.unshift(normAnom);
    if (store.anomalyLogs.length > 100) store.anomalyLogs.length = 100;
  }
}

/* ---------- Drill-Down Navigation ---------- */
export function drillDownToTerminal(deviceAddr, targetTab, options = {}) {
  store.selectedTerminalAddr = normalizeAddr(deviceAddr);
  if (targetTab === 'gis') {
    store.gisOpenDetailAddr = store.selectedTerminalAddr;
  }
  if (targetTab === 'nocode') {
    store.nocodeSubTab = options.nocodeSubTab || 'ledger';
    store.ledgerEntityTab = options.ledgerEntityTab || 'maintenance_records';
    store.ledgerFilterAddr = store.selectedTerminalAddr;
  }
  store.activeTab = targetTab;
}

export function startPortalLifecycle() {
  checkSessionOnBoot();
}

export function formatMetricNumber(val, fallback = '—') {
  if (val === null || val === undefined || val === '') return fallback;
  if (typeof val === 'boolean') return val ? '1' : '0';
  const num = Number(val);
  if (!Number.isFinite(num)) return String(val);
  return Number.isInteger(num) ? String(num) : String(Number(num.toFixed(2)));
}

export function formatDateTime(isoStr) {
  if (!isoStr) return '无采集记录';
  const d = new Date(isoStr);
  if (Number.isNaN(d.getTime())) return String(isoStr);
  const pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}
