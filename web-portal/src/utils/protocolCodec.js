/**
 * V1.2 双协议字节级编解码与校验引擎 (旧版 10+4N & 新版 14+4N)
 * 用于：
 * 1. 生成字节级精确、CRC16-MODBUS 真实的预设联调报文样例
 * 2. 在独立演示模式或网关离线时提供 100% 一致的本地报文分段解析与 1 字节滑动恢复模拟
 * 3. GCJ-02 / BD-09 / DDMM 度分格式 -> WGS-84 标准坐标对齐
 */

export function cleanHex(hexStr) {
  return String(hexStr || '').replace(/[^0-9a-fA-F]/g, '').toUpperCase();
}

export function hexToBytes(hexStr) {
  const clean = cleanHex(hexStr);
  const len = Math.floor(clean.length / 2);
  const out = new Uint8Array(len);
  for (let i = 0; i < len; i++) {
    out[i] = parseInt(clean.slice(i * 2, i * 2 + 2), 16);
  }
  return out;
}

export function bytesToHex(bytes, spaced = true) {
  const arr = Array.from(bytes, (b) => b.toString(16).padStart(2, '0').toUpperCase());
  return spaced ? arr.join(' ') : arr.join('');
}

/**
 * Checksum Algorithms over bytes[start..endExclusive]
 * - CRC16-MODBUS (poly 0xA001, init 0xFFFF)
 * - CRC16-CCITT  (poly 0x1021, init 0xFFFF)
 * - SUM16        (uint16 sum & 0xFFFF)
 * - XOR16        (alternating high/low byte XOR)
 */
export function computeChecksum16(bytes, algo = 'CRC16-MODBUS') {
  const upper = String(algo || 'CRC16-MODBUS').toUpperCase();
  if (upper.includes('CCITT')) {
    let crc = 0xffff;
    for (let i = 0; i < bytes.length; i++) {
      crc ^= (bytes[i] << 8) & 0xffff;
      for (let b = 0; b < 8; b++) {
        if (crc & 0x8000) {
          crc = ((crc << 1) ^ 0x1021) & 0xffff;
        } else {
          crc = (crc << 1) & 0xffff;
        }
      }
    }
    return crc & 0xffff;
  }
  if (upper.includes('SUM')) {
    let sum = 0;
    for (let i = 0; i < bytes.length; i++) {
      sum = (sum + bytes[i]) & 0xffff;
    }
    return sum;
  }
  if (upper.includes('XOR')) {
    let hi = 0;
    let lo = 0;
    for (let i = 0; i < bytes.length; i++) {
      if (i % 2 === 0) lo ^= bytes[i];
      else hi ^= bytes[i];
    }
    return ((hi << 8) | lo) & 0xffff;
  }
  // Default: CRC16-MODBUS (poly 0xA001, init 0xFFFF)
  let crc = 0xffff;
  for (let i = 0; i < bytes.length; i++) {
    crc ^= bytes[i];
    for (let b = 0; b < 8; b++) {
      if (crc & 0x0001) {
        crc = ((crc >>> 1) ^ 0xa001) & 0xffff;
      } else {
        crc = (crc >>> 1) & 0xffff;
      }
    }
  }
  return crc & 0xffff;
}

/**
 * DDMM.MMMM 度分格式转十进制度
 * 例: 12009.3060 -> 120 + 9.3060/60 = 120.1551
 */
export function ddmmToDecimal(val) {
  if (!Number.isFinite(val)) return 0;
  const sign = val < 0 ? -1 : 1;
  const abs = Math.abs(val);
  const deg = Math.floor(abs / 100);
  const min = abs - deg * 100;
  return sign * (deg + min / 60);
}

/**
 * 坐标系对齐到标准 WGS-84 (支持 WGS84 / GCJ02 / BD09)
 */
const PI = Math.PI;
const X_PI = (PI * 3000.0) / 180.0;
const AXIS = 6378245.0;
const EE = 0.00669342162296594323;

function outOfChina(lon, lat) {
  return lon < 72.004 || lon > 137.8347 || lat < 0.8293 || lat > 55.8271;
}

function transformLat(x, y) {
  let ret = -100.0 + 2.0 * x + 3.0 * y + 0.2 * y * y + 0.1 * x * y + 0.2 * Math.sqrt(Math.abs(x));
  ret += ((20.0 * Math.sin(6.0 * x * PI) + 20.0 * Math.sin(2.0 * x * PI)) * 2.0) / 3.0;
  ret += ((20.0 * Math.sin(y * PI) + 40.0 * Math.sin((y / 3.0) * PI)) * 2.0) / 3.0;
  ret += ((160.0 * Math.sin((y / 12.0) * PI) + 320 * Math.sin((y * PI) / 30.0)) * 2.0) / 3.0;
  return ret;
}

function transformLon(x, y) {
  let ret = 300.0 + x + 2.0 * y + 0.1 * x * x + 0.1 * x * y + 0.1 * Math.sqrt(Math.abs(x));
  ret += ((20.0 * Math.sin(6.0 * x * PI) + 20.0 * Math.sin(2.0 * x * PI)) * 2.0) / 3.0;
  ret += ((20.0 * Math.sin(x * PI) + 40.0 * Math.sin((x / 3.0) * PI)) * 2.0) / 3.0;
  ret += ((150.0 * Math.sin((x / 12.0) * PI) + 300.0 * Math.sin((x / 30.0) * PI)) * 2.0) / 3.0;
  return ret;
}

export function alignToWgs84(lon, lat, coordSystem = 'WGS84') {
  const sys = String(coordSystem || 'WGS84').toUpperCase();
  let gLon = Number(lon);
  let gLat = Number(lat);
  if (!Number.isFinite(gLon) || !Number.isFinite(gLat)) {
    return { lon: 0, lat: 0, coordSystem: 'WGS84', sourceSystem: sys };
  }
  if (sys === 'WGS84' || sys === 'WGS-84' || outOfChina(gLon, gLat)) {
    return {
      lon: Number(gLon.toFixed(6)),
      lat: Number(gLat.toFixed(6)),
      coordSystem: 'WGS84',
      sourceSystem: sys
    };
  }
  if (sys === 'BD09' || sys === 'BD-09') {
    const x = gLon - 0.0065;
    const y = gLat - 0.006;
    const z = Math.sqrt(x * x + y * y) - 0.00002 * Math.sin(y * X_PI);
    const theta = Math.atan2(y, x) - 0.000003 * Math.cos(x * X_PI);
    gLon = z * Math.cos(theta);
    gLat = z * Math.sin(theta);
  }
  // GCJ-02 -> WGS-84 exact delta subtraction
  let dLat = transformLat(gLon - 105.0, gLat - 35.0);
  let dLon = transformLon(gLon - 105.0, gLat - 35.0);
  const radLat = (gLat / 180.0) * PI;
  let magic = Math.sin(radLat);
  magic = 1 - EE * magic * magic;
  const sqrtMagic = Math.sqrt(magic);
  dLat = (dLat * 180.0) / (((AXIS * (1 - EE)) / (magic * sqrtMagic)) * PI);
  dLon = (dLon * 180.0) / ((AXIS / sqrtMagic) * Math.cos(radLat) * PI);
  return {
    lon: Number((gLon - dLon).toFixed(6)),
    lat: Number((gLat - dLat).toFixed(6)),
    coordSystem: 'WGS84',
    sourceSystem: sys
  };
}

/**
 * Build a byte-exact 14+4N or 10+4N frame
 */
export function buildFrameHex({
  versionType = '14+4N',
  headerHex = 'AA55',
  tailHex = '55AA',
  endianness = 'little',
  checksumAlgo = 'CRC16-MODBUS',
  deviceAddr = 0x0101,
  cmd = 0x0001,
  seqId = 1,
  slots = [] // [{ type: 'float32'|'uint32'|'int32', value: number }]
}) {
  const is14 = versionType === '14+4N';
  const little = endianness !== 'big';
  const n = slots.length;
  const totalLen = (is14 ? 14 : 10) + n * 4;
  const buf = new ArrayBuffer(totalLen);
  const view = new DataView(buf);
  const u8 = new Uint8Array(buf);

  const hdr = hexToBytes(headerHex.padEnd(4, '0'));
  const tail = hexToBytes(tailHex.padEnd(4, '0'));
  u8[0] = hdr[0] ?? 0xaa;
  u8[1] = hdr[1] ?? 0x55;

  let offset = 2;
  if (is14) {
    view.setUint16(offset, totalLen, little);
    offset += 2;
  }
  view.setUint16(offset, deviceAddr & 0xffff, little);
  offset += 2;
  view.setUint16(offset, cmd & 0xffff, little);
  offset += 2;
  if (is14) {
    view.setUint16(offset, seqId & 0xffff, little);
    offset += 2;
  }

  for (const slot of slots) {
    const t = slot.type || 'float32';
    const v = Number(slot.value ?? 0);
    if (t === 'uint32') view.setUint32(offset, v >>> 0, little);
    else if (t === 'int32') view.setInt32(offset, v | 0, little);
    else view.setFloat32(offset, v, little);
    offset += 4;
  }

  const crcInput = u8.subarray(0, offset);
  const crc = computeChecksum16(crcInput, checksumAlgo);
  view.setUint16(offset, crc, little);
  offset += 2;

  u8[offset] = tail[0] ?? 0x55;
  u8[offset + 1] = tail[1] ?? 0xaa;

  return bytesToHex(u8, true);
}

/**
 * Default V1.2 Protocol Templates (14+4N & 10+4N)
 */
export function createDefaultProtocolTemplates() {
  return [
    {
      id: 'tpl-14n-default',
      name: '新版 14+4N 工业带帧长/请求号标准协议',
      versionType: '14+4N',
      headerHex: 'AA55',
      tailHex: '55AA',
      endianness: 'little',
      checksumAlgo: 'CRC16-MODBUS',
      isActive: true,
      commands: [
        {
          cmdHex: '0001',
          name: '周期遥测与GPS上报 (6槽位)',
          direction: 'uplink',
          expectedSlots: 6,
          slots: [
            { slotIndex: 0, fieldKey: 'temperature', label: '出水温度', dataType: 'float32', scale: 1, offset: 0, unit: '℃', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'pressure', label: '管网压力', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 2, fieldKey: 'flow_rate', label: '瞬时流量', dataType: 'float32', scale: 1, offset: 0, unit: 'm³/h', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 3, fieldKey: 'pump_running', label: '主泵运行状态', dataType: 'uint32', scale: 1, offset: 0, unit: '状态', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 4, fieldKey: 'lon', label: '终端经度', dataType: 'float32', scale: 1, offset: 0, unit: '°E', gpsRole: 'lon', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 5, fieldKey: 'lat', label: '终端纬度', dataType: 'float32', scale: 1, offset: 0, unit: '°N', gpsRole: 'lat', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        },
        {
          cmdHex: '0101',
          name: '远程启停与目标压力控制下发',
          direction: 'downlink',
          expectedSlots: 2,
          slots: [
            { slotIndex: 0, fieldKey: 'pump_switch', label: '主泵启停指令', dataType: 'uint32', scale: 1, offset: 0, unit: '0停/1启', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'target_pressure', label: '目标稳压设定', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        },
        {
          cmdHex: '8101',
          name: '控制执行同号回执 (SeqID 匹配生效)',
          direction: 'receipt',
          expectedSlots: 2,
          slots: [
            { slotIndex: 0, fieldKey: 'exec_code', label: '执行结果码', dataType: 'uint32', scale: 1, offset: 0, unit: '1=已生效', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'applied_pressure', label: '当前生效设定值', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        }
      ]
    },
    {
      id: 'tpl-10n-legacy',
      name: '旧版 10+4N 存量终端兼容协议',
      versionType: '10+4N',
      headerHex: 'AA55',
      tailHex: '55AA',
      endianness: 'little',
      checksumAlgo: 'CRC16-MODBUS',
      isActive: true,
      commands: [
        {
          cmdHex: '0002',
          name: '老设备基础四遥上报 (4槽位)',
          direction: 'uplink',
          expectedSlots: 4,
          slots: [
            { slotIndex: 0, fieldKey: 'temperature', label: '腔体温度', dataType: 'float32', scale: 1, offset: 0, unit: '℃', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'pressure', label: '出口压力', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 2, fieldKey: 'voltage', label: '供电电压', dataType: 'float32', scale: 1, offset: 0, unit: 'V', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 3, fieldKey: 'pump_running', label: '水泵状态回读', dataType: 'uint32', scale: 1, offset: 0, unit: '状态', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        },
        {
          cmdHex: '0102',
          name: '老设备无序号开关控制 (回读核对)',
          direction: 'downlink',
          expectedSlots: 1,
          slots: [
            { slotIndex: 0, fieldKey: 'pump_switch', label: '水泵启停开关', dataType: 'uint32', scale: 1, offset: 0, unit: '0停/1启', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        }
      ]
    }
  ];
}

/**
 * 5 Built-in 1-click Hex Frame Presets required by V1.2 Section 2.2
 * Dynamically adapts command codes & slot counts to active server templates (both Go iot-gateway & Node simulator)
 */
export function getBuiltInHexPresets(templates) {
  const list = Array.isArray(templates) && templates.length > 0 ? templates : createDefaultProtocolTemplates();
  const tpl14 = list.find((t) => (t.versionType || t.version_type) === '14+4N') || createDefaultProtocolTemplates()[0];
  const tpl10 = list.find((t) => (t.versionType || t.version_type) === '10+4N') || createDefaultProtocolTemplates()[1];

  const cmd14Up = (tpl14.commands || []).find((c) => c.direction === 'uplink') || tpl14.commands?.[0];
  const cmd14Down = (tpl14.commands || []).find((c) => c.direction === 'downlink' || c.isControl) || tpl14.commands?.[1] || cmd14Up;
  const cmd14Rcpt = (tpl14.commands || []).find((c) => c.direction === 'receipt' || c.isReceipt) || tpl14.commands?.[2] || cmd14Down;
  const cmd10Up = (tpl10.commands || []).find((c) => c.direction === 'uplink') || tpl10.commands?.[0];

  const sampleValuesByKey = {
    temperature: 24.6,
    pressure: 0.42,
    flow_rate: 128.5,
    voltage: 24.1,
    pump_running: 1,
    alarm_code: 0,
    lon: 120.1551,
    lat: 30.2741,
    pump_switch: 1,
    control_target: 1,
    target_pressure: 0.48,
    target_value: 0.48,
    exec_code: 1,
    applied_pressure: 0.48,
    applied_value: 0.48
  };

  const buildSlotsForCmd = (cmd, fallbackSlots) => {
    if (!cmd || !Array.isArray(cmd.slots) || cmd.slots.length === 0) return fallbackSlots;
    return cmd.slots.map((s, idx) => {
      const key = s.fieldKey || s.field_key || '';
      const role = s.gpsRole || s.gps_role || '';
      let val = sampleValuesByKey[key];
      if (val === undefined) {
        if (role === 'lon') val = 120.1551;
        else if (role === 'lat') val = 30.2741;
        else val = idx === 0 ? 1 : 0.48;
      }
      return {
        type: s.dataType || s.data_type || 'float32',
        value: val
      };
    });
  };

  const parseCmdNum = (cmd, fallback) => {
    const h = cleanHex(cmd?.cmdHex || cmd?.cmd_hex || '');
    return h ? parseInt(h, 16) : fallback;
  };

  const slots14Up = buildSlotsForCmd(cmd14Up, [
    { type: 'float32', value: 24.6 },
    { type: 'float32', value: 0.42 },
    { type: 'float32', value: 128.5 },
    { type: 'uint32', value: 1 },
    { type: 'float32', value: 120.1551 },
    { type: 'float32', value: 30.2741 }
  ]);
  const slots14Down = buildSlotsForCmd(cmd14Down, [
    { type: 'uint32', value: 1 },
    { type: 'float32', value: 0.48 }
  ]);
  const slots14Rcpt = buildSlotsForCmd(cmd14Rcpt, [
    { type: 'uint32', value: 1 },
    { type: 'float32', value: 0.48 }
  ]);
  const slots10Up = buildSlotsForCmd(cmd10Up, [
    { type: 'float32', value: 27.8 },
    { type: 'float32', value: 0.36 },
    { type: 'float32', value: 24.2 },
    { type: 'uint32', value: 1 }
  ]);

  const sample14UplinkGps = buildFrameHex({
    versionType: '14+4N',
    headerHex: tpl14.headerHex || 'AA55',
    tailHex: tpl14.tailHex || '55AA',
    endianness: tpl14.endianness || 'little',
    checksumAlgo: tpl14.checksumAlgo || 'CRC16-MODBUS',
    deviceAddr: 0x0101,
    cmd: parseCmdNum(cmd14Up, 0x0001),
    seqId: 108,
    slots: slots14Up
  });

  const sample14Control = buildFrameHex({
    versionType: '14+4N',
    headerHex: tpl14.headerHex || 'AA55',
    tailHex: tpl14.tailHex || '55AA',
    endianness: tpl14.endianness || 'little',
    checksumAlgo: tpl14.checksumAlgo || 'CRC16-MODBUS',
    deviceAddr: 0x0101,
    cmd: parseCmdNum(cmd14Down, 0x0101),
    seqId: 42,
    slots: slots14Down
  });

  const sample14Receipt = buildFrameHex({
    versionType: '14+4N',
    headerHex: tpl14.headerHex || 'AA55',
    tailHex: tpl14.tailHex || '55AA',
    endianness: tpl14.endianness || 'little',
    checksumAlgo: tpl14.checksumAlgo || 'CRC16-MODBUS',
    deviceAddr: 0x0101,
    cmd: parseCmdNum(cmd14Rcpt, 0x8101),
    seqId: 42,
    slots: slots14Rcpt
  });

  const sample10Legacy = buildFrameHex({
    versionType: '10+4N',
    headerHex: tpl10.headerHex || 'AA55',
    tailHex: tpl10.tailHex || '55AA',
    endianness: tpl10.endianness || 'little',
    checksumAlgo: tpl10.checksumAlgo || 'CRC16-MODBUS',
    deviceAddr: 0x0201,
    cmd: parseCmdNum(cmd10Up, 0x0002),
    slots: slots10Up
  });

  // Corrupted CRC frame (flip CRC bytes to DE AD) + trailing valid 14+4N frame to prove 1-byte sliding recovery
  const validBytes = hexToBytes(sample14Receipt);
  const badBytes = new Uint8Array(validBytes);
  badBytes[badBytes.length - 4] = 0xde;
  badBytes[badBytes.length - 3] = 0xad;
  const sampleBadCrcWithTrailingValid = `${bytesToHex(badBytes, true)} ${sample14Receipt}`;

  return [
    {
      key: '14n_gps_uplink',
      label: '14+4N 含经纬度上报样例',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: `帧长 ${14 + slots14Up.length * 4}B (14+4×${slots14Up.length})，终端 0x0101，SeqID=108，含遥测物理量及东经 120.1551° 北纬 30.2741°`,
      hex: sample14UplinkGps
    },
    {
      key: '14n_ctrl_down',
      label: '14+4N 控制下发样例',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: `帧长 ${14 + slots14Down.length * 4}B (14+4×${slots14Down.length})，非零请求号 SeqID=42 (0x002A)，启泵=1 + 目标稳压 0.48 MPa`,
      hex: sample14Control
    },
    {
      key: '14n_seq_receipt',
      label: '14+4N 同号执行回执样例',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: `帧长 ${14 + slots14Rcpt.length * 4}B (14+4×${slots14Rcpt.length})，原样回显 SeqID=42 (0x002A) -> 严格判定「已生效」`,
      hex: sample14Receipt
    },
    {
      key: '10n_legacy_uplink',
      label: '10+4N 老设备上报样例',
      versionType: '10+4N',
      templateId: tpl10.id || 'tpl-10n-legacy',
      description: `帧长 ${10 + slots10Up.length * 4}B (10+4×${slots10Up.length})，存量终端 0x0201，无帧长/无请求号，按期望槽位 N=${slots10Up.length} + CRC16-MODBUS 定界`,
      hex: sample10Legacy
    },
    {
      key: 'bad_crc_sliding',
      label: '坏CRC异常帧样例',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: '首帧 CRC 篡改为 DE AD 触发 crc_mismatch 告警，网关按 1 字节滑动重同步立即捕获后方正常回执帧',
      hex: sampleBadCrcWithTrailingValid
    }
  ];
}

/**
 * Local Byte-Exact Frame Stream Previewer (with 1-byte sliding bad-frame recovery!)
 * Used both as rich segment breakdown enhancer and offline fallback for POST /api/v1/protocols/preview
 */
export function decodeHexPreviewLocal(rawHexInput, template) {
  const tpl = template || createDefaultProtocolTemplates()[0];
  const versionType = tpl.versionType || tpl.version_type || '14+4N';
  const is14 = versionType === '14+4N';
  const little = (tpl.endianness || 'little') !== 'big';
  const checksumAlgo = tpl.checksumAlgo || tpl.checksum_algo || 'CRC16-MODBUS';
  const hdrBytes = hexToBytes((tpl.headerHex || tpl.header_hex || 'AA55').padEnd(4, '0'));
  const tailBytes = hexToBytes((tpl.tailHex || tpl.tail_hex || '55AA').padEnd(4, '0'));
  const bytes = hexToBytes(rawHexInput);

  const anomalies = [];
  const frames = [];
  let cursor = 0;

  while (cursor < bytes.length) {
    // Search header
    if (cursor + 1 >= bytes.length) break;
    if (bytes[cursor] !== hdrBytes[0] || bytes[cursor + 1] !== hdrBytes[1]) {
      cursor += 1;
      continue;
    }

    if (is14) {
      if (cursor + 14 > bytes.length) {
        anomalies.push({
          offset: cursor,
          reason: 'incomplete_half_frame',
          message: `偏移 ${cursor}B 处剩余 ${bytes.length - cursor}B < 最小帧长 14B（半帧等待拼包）`,
          rawHex: bytesToHex(bytes.subarray(cursor))
        });
        break;
      }
      const view = new DataView(bytes.buffer, bytes.byteOffset + cursor, bytes.length - cursor);
      const frameLen = view.getUint16(2, little);
      if (frameLen < 14 || frameLen > 512 || (frameLen - 14) % 4 !== 0) {
        anomalies.push({
          offset: cursor,
          reason: 'bad_length',
          message: `偏移 ${cursor}B 帧长字段 FrameLen=${frameLen} 非法（须满足 14≤L≤512 且 (L-14)%4==0），向右滑动 1 字节重同步`,
          rawHex: bytesToHex(bytes.subarray(cursor, Math.min(bytes.length, cursor + 14)))
        });
        cursor += 1;
        continue;
      }
      if (cursor + frameLen > bytes.length) {
        anomalies.push({
          offset: cursor,
          reason: 'incomplete_half_frame',
          message: `偏移 ${cursor}B 声明帧长 ${frameLen}B，当前仅收到 ${bytes.length - cursor}B（TCP 半帧等待后续分片）`,
          rawHex: bytesToHex(bytes.subarray(cursor))
        });
        break;
      }
      const frameBytes = bytes.subarray(cursor, cursor + frameLen);
      const t0 = frameBytes[frameLen - 2];
      const t1 = frameBytes[frameLen - 1];
      if (t0 !== tailBytes[0] || t1 !== tailBytes[1]) {
        anomalies.push({
          offset: cursor,
          reason: 'tail_mismatch',
          message: `偏移 ${cursor}B 帧尾 ${bytesToHex([t0, t1], false)} ≠ ${bytesToHex(tailBytes, false)}，向右滑动 1 字节重同步`,
          rawHex: bytesToHex(frameBytes)
        });
        cursor += 1;
        continue;
      }
      const fView = new DataView(frameBytes.buffer, frameBytes.byteOffset, frameLen);
      const actualCrc = fView.getUint16(frameLen - 4, little);
      const expectedCrc = computeChecksum16(frameBytes.subarray(0, frameLen - 4), checksumAlgo);
      if (actualCrc !== expectedCrc) {
        anomalies.push({
          offset: cursor,
          reason: 'crc_mismatch',
          message: `偏移 ${cursor}B 校验失败：收到 0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ≠ 期望 0x${expectedCrc.toString(16).padStart(4, '0').toUpperCase()} (${checksumAlgo})，滑动 1 字节继续捕获后续帧`,
          rawHex: bytesToHex(frameBytes),
          actualCrcHex: actualCrc.toString(16).padStart(4, '0').toUpperCase(),
          expectedCrcHex: expectedCrc.toString(16).padStart(4, '0').toUpperCase()
        });
        cursor += 1;
        continue;
      }
      // Valid 14+4N frame!
      frames.push(parseSingleValidFrame(frameBytes, cursor, tpl, true, little, checksumAlgo, expectedCrc, actualCrc));
      cursor += frameLen;
    } else {
      // Old 10+4N: Header(2) + Addr(2) + Cmd(2) + Data(N*4) + Checksum(2) + Tail(2)
      if (cursor + 10 > bytes.length) {
        anomalies.push({
          offset: cursor,
          reason: 'incomplete_half_frame',
          message: `偏移 ${cursor}B 剩余不足 10+4N 最小 10B`,
          rawHex: bytesToHex(bytes.subarray(cursor))
        });
        break;
      }
      const view = new DataView(bytes.buffer, bytes.byteOffset + cursor, bytes.length - cursor);
      const cmdVal = view.getUint16(4, little);
      const cmdHex = cmdVal.toString(16).padStart(4, '0').toUpperCase();
      const cmdDef = (tpl.commands || []).find((c) => cleanHex(c.cmdHex || c.cmd_hex) === cmdHex);
      const expectedN = cmdDef ? Number(cmdDef.expectedSlots ?? cmdDef.slots?.length ?? 0) : Math.floor((bytes.length - cursor - 10) / 4);
      const frameLen = 10 + Math.max(0, Math.min(124, expectedN)) * 4;
      if (cursor + frameLen > bytes.length) {
        anomalies.push({
          offset: cursor,
          reason: 'incomplete_half_frame',
          message: `偏移 ${cursor}B 命令 0x${cmdHex} 期望长度 ${frameLen}B，当前仅 ${bytes.length - cursor}B`,
          rawHex: bytesToHex(bytes.subarray(cursor))
        });
        break;
      }
      const frameBytes = bytes.subarray(cursor, cursor + frameLen);
      const t0 = frameBytes[frameLen - 2];
      const t1 = frameBytes[frameLen - 1];
      if (t0 !== tailBytes[0] || t1 !== tailBytes[1]) {
        anomalies.push({
          offset: cursor,
          reason: 'tail_mismatch',
          message: `偏移 ${cursor}B 10+4N 帧尾不匹配，滑动 1 字节重同步`,
          rawHex: bytesToHex(frameBytes)
        });
        cursor += 1;
        continue;
      }
      const fView = new DataView(frameBytes.buffer, frameBytes.byteOffset, frameLen);
      const actualCrc = fView.getUint16(frameLen - 4, little);
      const expectedCrc = computeChecksum16(frameBytes.subarray(0, frameLen - 4), checksumAlgo);
      if (actualCrc !== expectedCrc) {
        anomalies.push({
          offset: cursor,
          reason: 'crc_mismatch',
          message: `偏移 ${cursor}B 10+4N 校验失败：收到 0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ≠ 期望 0x${expectedCrc.toString(16).padStart(4, '0').toUpperCase()}，滑动 1 字节重同步`,
          rawHex: bytesToHex(frameBytes),
          actualCrcHex: actualCrc.toString(16).padStart(4, '0').toUpperCase(),
          expectedCrcHex: expectedCrc.toString(16).padStart(4, '0').toUpperCase()
        });
        cursor += 1;
        continue;
      }
      frames.push(parseSingleValidFrame(frameBytes, cursor, tpl, false, little, checksumAlgo, expectedCrc, actualCrc));
      cursor += frameLen;
    }
  }

  const primary = frames[0] || null;
  return {
    valid: frames.length > 0 && anomalies.length === 0,
    hasValidFrame: frames.length > 0,
    recoveredAfterSliding: frames.length > 0 && anomalies.length > 0,
    versionType,
    checksumAlgo,
    totalBytes: bytes.length,
    frames,
    anomalies,
    primary
  };
}

function parseSingleValidFrame(frameBytes, streamOffset, tpl, is14, little, checksumAlgo, expectedCrc, actualCrc) {
  const frameLen = frameBytes.length;
  const view = new DataView(frameBytes.buffer, frameBytes.byteOffset, frameLen);
  const addrOffset = is14 ? 4 : 2;
  const cmdOffset = is14 ? 6 : 4;
  const dataOffset = is14 ? 10 : 6;
  const nSlots = (frameLen - (is14 ? 14 : 10)) / 4;

  const deviceAddrNum = view.getUint16(addrOffset, little);
  const deviceAddrHex = '0x' + deviceAddrNum.toString(16).padStart(4, '0').toUpperCase();
  const cmdNum = view.getUint16(cmdOffset, little);
  const cmdHex = cmdNum.toString(16).padStart(4, '0').toUpperCase();
  const seqId = is14 ? view.getUint16(8, little) : 0;

  const cmdDef = (tpl.commands || []).find((c) => cleanHex(c.cmdHex || c.cmd_hex) === cmdHex);
  const segments = [
    {
      name: '帧头 Header',
      range: '0..1 (2B)',
      hex: bytesToHex(frameBytes.subarray(0, 2)),
      meaning: `固定同步头 (${bytesToHex(frameBytes.subarray(0, 2), false)})`,
      kind: 'header'
    }
  ];
  if (is14) {
    segments.push({
      name: '总帧长 FrameLen',
      range: '2..3 (2B)',
      hex: bytesToHex(frameBytes.subarray(2, 4)),
      meaning: `${frameLen} 字节 (14 + 4×${nSlots})`,
      kind: 'len'
    });
  }
  segments.push({
    name: '终端地址 Addr',
    range: `${addrOffset}..${addrOffset + 1} (2B)`,
    hex: bytesToHex(frameBytes.subarray(addrOffset, addrOffset + 2)),
    meaning: `${deviceAddrHex} (#${deviceAddrNum})`,
    kind: 'addr'
  });
  segments.push({
    name: '命令码 Cmd',
    range: `${cmdOffset}..${cmdOffset + 1} (2B)`,
    hex: bytesToHex(frameBytes.subarray(cmdOffset, cmdOffset + 2)),
    meaning: `0x${cmdHex} ${cmdDef ? '· ' + cmdDef.name : ''}`,
    kind: 'cmd'
  });
  if (is14) {
    segments.push({
      name: '请求号 SeqID',
      range: '8..9 (2B)',
      hex: bytesToHex(frameBytes.subarray(8, 10)),
      meaning: `SeqID = ${seqId} (0x${seqId.toString(16).padStart(4, '0').toUpperCase()})`,
      kind: 'seq'
    });
  }

  const decodedFields = [];
  let rawLon = null;
  let rawLat = null;
  let coordSys = 'WGS84';

  for (let i = 0; i < nSlots; i++) {
    const pos = dataOffset + i * 4;
    const slotBytes = frameBytes.subarray(pos, pos + 4);
    const slotDef = cmdDef?.slots?.[i] || {
      slotIndex: i,
      fieldKey: `slot_${i}`,
      label: `数据槽位 #${i}`,
      dataType: 'float32',
      scale: 1,
      offset: 0,
      unit: '',
      gpsRole: 'none',
      gpsFormat: 'float_deg',
      coordSystem: 'WGS84'
    };
    const dt = slotDef.dataType || slotDef.data_type || 'float32';
    let rawVal = 0;
    if (dt === 'uint32') rawVal = view.getUint32(pos, little);
    else if (dt === 'int32') rawVal = view.getInt32(pos, little);
    else rawVal = view.getFloat32(pos, little);

    const scale = Number(slotDef.scale ?? 1);
    const off = Number(slotDef.offset ?? 0);
    let engVal = rawVal * scale + off;

    const gpsRole = slotDef.gpsRole || slotDef.gps_role || (slotDef.fieldKey === 'lon' ? 'lon' : slotDef.fieldKey === 'lat' ? 'lat' : 'none');
    const gpsFmt = slotDef.gpsFormat || slotDef.gps_format || 'float_deg';
    if ((gpsRole === 'lon' || gpsRole === 'lat') && gpsFmt === 'ddmm') {
      engVal = ddmmToDecimal(engVal);
    }
    if (gpsRole === 'lon') {
      rawLon = engVal;
      coordSys = slotDef.coordSystem || slotDef.coord_system || 'WGS84';
    }
    if (gpsRole === 'lat') {
      rawLat = engVal;
      coordSys = slotDef.coordSystem || slotDef.coord_system || coordSys;
    }

    const displayVal = dt === 'float32' ? Number(engVal.toFixed(4)) : engVal;
    decodedFields.push({
      slotIndex: i,
      fieldKey: slotDef.fieldKey || slotDef.field_key || `slot_${i}`,
      label: slotDef.label || slotDef.fieldKey || `槽位 ${i}`,
      dataType: dt,
      rawHex: bytesToHex(slotBytes),
      value: displayVal,
      unit: slotDef.unit || '',
      gpsRole,
      gpsFormat: gpsFmt
    });

    segments.push({
      name: `槽位[${i}] ${slotDef.label || slotDef.fieldKey}`,
      range: `${pos}..${pos + 3} (4B)`,
      hex: bytesToHex(slotBytes),
      meaning: `${displayVal} ${slotDef.unit || ''} (${dt})`,
      kind: 'data'
    });
  }

  segments.push({
    name: `校验码 ${checksumAlgo}`,
    range: `${frameLen - 4}..${frameLen - 3} (2B)`,
    hex: bytesToHex(frameBytes.subarray(frameLen - 4, frameLen - 2)),
    meaning: `0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ✓ 校验通过`,
    kind: 'crc'
  });
  segments.push({
    name: '帧尾 Tail',
    range: `${frameLen - 2}..${frameLen - 1} (2B)`,
    hex: bytesToHex(frameBytes.subarray(frameLen - 2, frameLen)),
    meaning: `结束定界符 (${bytesToHex(frameBytes.subarray(frameLen - 2, frameLen), false)})`,
    kind: 'tail'
  });

  const wgs84 = rawLon !== null && rawLat !== null ? alignToWgs84(rawLon, rawLat, coordSys) : null;

  return {
    streamOffset,
    frameLen,
    deviceAddr: deviceAddrHex,
    cmdHex: '0x' + cmdHex,
    cmdName: cmdDef?.name || '自定义/未命名命令',
    direction: cmdDef?.direction || 'uplink',
    seqId,
    slotCount: nSlots,
    crcValid: actualCrc === expectedCrc,
    expectedCrcHex: '0x' + expectedCrc.toString(16).padStart(4, '0').toUpperCase(),
    actualCrcHex: '0x' + actualCrc.toString(16).padStart(4, '0').toUpperCase(),
    segments,
    decodedFields,
    wgs84
  };
}
