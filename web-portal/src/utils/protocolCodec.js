/**
 * V2.0 黄金协议字节级编解码与校验引擎 (旧版 10+4N & 新版 14+4N)
 * 严格对齐 Go registry.go / db/init/04_seed_demo.sql / simulator/protocol_codec.mjs / README.md:
 * - tpl-14n-default (14+4N):
 *   - 0x0001 (uplink,   8 slots = 32B, FrameLen=46B): temperature, pressure, flow_rate, voltage, pump_running, alarm_code, lon, lat
 *   - 0x0101 (downlink, 2 slots =  8B, FrameLen=22B): pump_switch, target_pressure (capabilities: ['pump_switch','set_pressure'], tolerance=0.02)
 *   - 0x8101 (receipt,  2 slots =  8B, FrameLen=22B): exec_code (1=成功,0=拒绝,>=2=硬件错误), applied_pressure
 * - tpl-10n-legacy (10+4N):
 *   - 0x0002 (uplink,   4 slots = 16B, Total=26B): temperature, pressure, voltage, pump_running (无 alarm_code, 无 GPS)
 *   - 0x0003 (uplink,   1 slot  =  4B, Total=14B): pump_running (仅状态帧)
 *   - 0x0102 (downlink, 1 slot  =  4B, Total=14B): pump_switch (capabilities: ['pump_switch'] ONLY, 不支持 set_pressure)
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

export function computeChecksum16(bytes, algo = 'CRC16-MODBUS') {
  const upper = String(algo || 'CRC16-MODBUS').toUpperCase();
  if (upper.includes('CCITT')) {
    let crc = 0xffff;
    for (let i = 0; i < bytes.length; i++) {
      crc ^= (bytes[i] << 8) & 0xffff;
      for (let b = 0; b < 8; b++) {
        if (crc & 0x8000) crc = ((crc << 1) ^ 0x1021) & 0xffff;
        else crc = (crc << 1) & 0xffff;
      }
    }
    return crc & 0xffff;
  }
  if (upper.includes('SUM')) {
    let sum = 0;
    for (let i = 0; i < bytes.length; i++) sum = (sum + bytes[i]) & 0xffff;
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
  // CRC16-MODBUS (poly 0xA001, init 0xFFFF, little-endian)
  let crc = 0xffff;
  for (let i = 0; i < bytes.length; i++) {
    crc ^= bytes[i];
    for (let b = 0; b < 8; b++) {
      if (crc & 0x0001) crc = ((crc >>> 1) ^ 0xa001) & 0xffff;
      else crc = (crc >>> 1) & 0xffff;
    }
  }
  return crc & 0xffff;
}

export function ddmmToDecimal(val) {
  if (!Number.isFinite(val)) return 0;
  const sign = val < 0 ? -1 : 1;
  const abs = Math.abs(val);
  const deg = Math.floor(abs / 100);
  const min = abs - deg * 100;
  return sign * (deg + min / 60);
}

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
    return null;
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

export function buildFrameHex({
  versionType = '14+4N',
  headerHex = 'AA55',
  tailHex = '55AA',
  endianness = 'little',
  checksumAlgo = 'CRC16-MODBUS',
  deviceAddr = 0x0101,
  cmd = 0x0001,
  seqId = 1,
  slots = []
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

  const crc = computeChecksum16(u8.subarray(0, offset), checksumAlgo);
  view.setUint16(offset, crc, little);
  offset += 2;

  u8[offset] = tail[0] ?? 0x55;
  u8[offset + 1] = tail[1] ?? 0xaa;

  return bytesToHex(u8, true);
}

/**
 * Golden V2.0 Protocol Templates (1:1 identical across Go, PG16, Node, Portal, README)
 */
export function createDefaultProtocolTemplates() {
  return [
    {
      id: 'tpl-14n-default',
      name: '标准双向确认协议',
      versionType: '14+4N',
      specStatus: 'pending_board_lock',
      headerHex: 'AA55',
      tailHex: '55AA',
      endianness: 'little',
      checksumAlgo: 'CRC16-MODBUS',
      isActive: true,
      commands: [
        {
          cmdHex: '0001',
          name: '周期遥测与定位上报 (8项)',
          direction: 'uplink',
          expectedSlots: 8,
          slots: [
            { slotIndex: 0, fieldKey: 'temperature', label: '出水温度', dataType: 'float32', scale: 1, offset: 0, unit: '°C', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'pressure', label: '出水压力', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 2, fieldKey: 'flow_rate', label: '瞬时流量', dataType: 'float32', scale: 1, offset: 0, unit: 'm³/h', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 3, fieldKey: 'voltage', label: '供电电压', dataType: 'float32', scale: 1, offset: 0, unit: 'V', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 4, fieldKey: 'pump_running', label: '水泵运行状态', dataType: 'uint32', scale: 1, offset: 0, unit: '', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 5, fieldKey: 'alarm_code', label: '告警状态码', dataType: 'uint32', scale: 1, offset: 0, unit: '', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 6, fieldKey: 'lon', label: '设备经度', dataType: 'float32', scale: 1, offset: 0, unit: '°E', gpsRole: 'lon', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 7, fieldKey: 'lat', label: '设备纬度', dataType: 'float32', scale: 1, offset: 0, unit: '°N', gpsRole: 'lat', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        },
        {
          cmdHex: '0101',
          name: '远程启停与目标压力下发',
          direction: 'downlink',
          expectedSlots: 2,
          capabilities: ['pump_switch', 'set_pressure'],
          pairedAckCmd: '8101',
          slots: [
            {
              slotIndex: 0,
              fieldKey: 'pump_switch',
              label: '水泵启停控制',
              dataType: 'uint32',
              scale: 1,
              offset: 0,
              unit: '',
              controlWidget: 'switch',
              controlKind: 'switch',
              min: 0,
              max: 1,
              enumLabels: { '0': '停机', '1': '启动' },
              gpsRole: 'none',
              gpsFormat: 'float_deg',
              coordSystem: 'WGS84'
            },
            {
              slotIndex: 1,
              fieldKey: 'target_pressure',
              label: '目标压力设定',
              dataType: 'float32',
              scale: 1,
              offset: 0,
              unit: 'MPa',
              tolerance: 0.02,
              controlWidget: 'number',
              controlKind: 'number',
              min: 0.05,
              max: 2.5,
              gpsRole: 'none',
              gpsFormat: 'float_deg',
              coordSystem: 'WGS84'
            }
          ]
        },
        {
          cmdHex: '8101',
          name: '设备同序号执行回执',
          direction: 'receipt',
          expectedSlots: 2,
          pairedDownCmd: '0101',
          slots: [
            { slotIndex: 0, fieldKey: 'exec_code', label: '执行结果码 (1=成功)', dataType: 'uint32', scale: 1, offset: 0, unit: '', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'applied_pressure', label: '实际生效压力', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        }
      ]
    },
    {
      id: 'tpl-10n-legacy',
      name: '存量老设备兼容协议',
      versionType: '10+4N',
      specStatus: 'pending_board_lock',
      headerHex: 'AA55',
      tailHex: '55AA',
      endianness: 'little',
      checksumAlgo: 'CRC16-MODBUS',
      isActive: true,
      commands: [
        {
          cmdHex: '0002',
          name: '老设备常规四项上报',
          direction: 'uplink',
          expectedSlots: 4,
          slots: [
            { slotIndex: 0, fieldKey: 'temperature', label: '设备温度', dataType: 'float32', scale: 1, offset: 0, unit: '°C', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'pressure', label: '出水压力', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 2, fieldKey: 'voltage', label: '供电电压', dataType: 'float32', scale: 1, offset: 0, unit: 'V', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 3, fieldKey: 'pump_running', label: '水泵状态', dataType: 'uint32', scale: 1, offset: 0, unit: '', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        },
        {
          cmdHex: '0003',
          name: '老设备仅开关状态上报',
          direction: 'uplink',
          expectedSlots: 1,
          slots: [
            { slotIndex: 0, fieldKey: 'pump_running', label: '水泵状态', dataType: 'uint32', scale: 1, offset: 0, unit: '', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
          ]
        },
        {
          cmdHex: '0102',
          name: '老设备水泵启停开关 (不支持设压)',
          direction: 'downlink',
          expectedSlots: 1,
          capabilities: ['pump_switch'],
          slots: [
            {
              slotIndex: 0,
              fieldKey: 'pump_switch',
              label: '水泵启停开关',
              dataType: 'uint32',
              scale: 1,
              offset: 0,
              unit: '',
              controlWidget: 'switch',
              controlKind: 'switch',
              min: 0,
              max: 1,
              enumLabels: { '0': '停机', '1': '启动' },
              gpsRole: 'none',
              gpsFormat: 'float_deg',
              coordSystem: 'WGS84'
            }
          ]
        }
      ]
    }
  ];
}

export function getBuiltInHexPresets(templates) {
  const list = Array.isArray(templates) && templates.length > 0 ? templates : createDefaultProtocolTemplates();
  const tpl14 = list.find((t) => (t.versionType || t.version_type) === '14+4N') || createDefaultProtocolTemplates()[0];
  const tpl10 = list.find((t) => (t.versionType || t.version_type) === '10+4N') || createDefaultProtocolTemplates()[1];

  const cmd14Up = (tpl14.commands || []).find((c) => c.direction === 'uplink') || tpl14.commands?.[0];
  const cmd14Down = (tpl14.commands || []).find((c) => c.direction === 'downlink' || c.isControl) || tpl14.commands?.[1] || cmd14Up;
  const cmd14Rcpt = (tpl14.commands || []).find((c) => c.direction === 'receipt' || c.direction === 'ack' || c.isReceipt) || tpl14.commands?.[2] || cmd14Down;
  const cmd10Up = (tpl10.commands || []).find((c) => cleanHex(c.cmdHex) === '0002' || c.direction === 'uplink') || tpl10.commands?.[0];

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
    target_pressure: 0.48,
    exec_code: 1,
    applied_pressure: 0.48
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
    { type: 'float32', value: 24.1 },
    { type: 'uint32', value: 1 },
    { type: 'uint32', value: 0 },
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
    deviceAddr: 0x0203,
    cmd: parseCmdNum(cmd10Up, 0x0002),
    slots: slots10Up
  });

  const validBytes = hexToBytes(sample14Receipt);
  const badBytes = new Uint8Array(validBytes);
  badBytes[badBytes.length - 4] = 0xde;
  badBytes[badBytes.length - 3] = 0xad;
  const sampleBadCrcWithTrailingValid = `${bytesToHex(badBytes, true)} ${sample14Receipt}`;

  return [
    {
      key: '14n_gps_uplink',
      label: '标准上报样例（含经纬度）',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: `总帧长 ${14 + slots14Up.length * 4}B，命令 0x0001 (8项)，含温度/压力/流量/电压/状态/告警码及经纬度`,
      hex: sample14UplinkGps
    },
    {
      key: '14n_ctrl_down',
      label: '远程控制下发样例',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: `总帧长 ${14 + slots14Down.length * 4}B，命令 0x0101，请求序号 #42，启泵=1 + 目标压力 0.48 MPa`,
      hex: sample14Control
    },
    {
      key: '14n_seq_receipt',
      label: '设备执行回执样例',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: `总帧长 ${14 + slots14Rcpt.length * 4}B，回执命令 0x8101，同序号 #42，执行结果码=1 且生效压力=0.48 MPa`,
      hex: sample14Receipt
    },
    {
      key: '10n_legacy_uplink',
      label: '老设备上报样例',
      versionType: '10+4N',
      templateId: tpl10.id || 'tpl-10n-legacy',
      description: `总帧长 ${10 + slots10Up.length * 4}B，老设备命令 0x0002 (4项常规遥测，无定位坐标)`,
      hex: sample10Legacy
    },
    {
      key: 'bad_crc_sliding',
      label: '损坏报文自动恢复样例',
      versionType: '14+4N',
      templateId: tpl14.id || 'tpl-14n-default',
      description: '首帧校验码损坏被拦截记录，系统向后逐字节滑动重同步并完整恢复后方正常帧',
      hex: sampleBadCrcWithTrailingValid
    }
  ];
}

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
          message: `偏移 ${cursor}B 处剩余 ${bytes.length - cursor}B < 最小帧长 14B`,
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
          message: `偏移 ${cursor}B 帧长 ${frameLen} 非法，向右滑动 1 字节重同步`,
          rawHex: bytesToHex(bytes.subarray(cursor, Math.min(bytes.length, cursor + 14)))
        });
        cursor += 1;
        continue;
      }
      if (cursor + frameLen > bytes.length) {
        anomalies.push({
          offset: cursor,
          reason: 'incomplete_half_frame',
          message: `偏移 ${cursor}B 声明帧长 ${frameLen}B，当前仅收到 ${bytes.length - cursor}B（超时 500ms 后将触发 incomplete_frame_timeout 滑动恢复）`,
          rawHex: bytesToHex(bytes.subarray(cursor))
        });
        break;
      }
      const frameBytes = bytes.subarray(cursor, cursor + frameLen);
      const cmdNum = new DataView(frameBytes.buffer, frameBytes.byteOffset, frameLen).getUint16(6, little);
      const cmdHex = cmdNum.toString(16).padStart(4, '0').toUpperCase();
      const cmdDef = (tpl.commands || []).find((c) => cleanHex(c.cmdHex || c.cmd_hex) === cmdHex);
      const actualSlots = (frameLen - 14) / 4;

      if (cmdDef && Number(cmdDef.expectedSlots ?? cmdDef.slots?.length ?? actualSlots) !== actualSlots) {
        anomalies.push({
          offset: cursor,
          reason: 'slot_count_mismatch',
          message: `偏移 ${cursor}B 命令 0x${cmdHex} 期望 ${cmdDef.expectedSlots ?? cmdDef.slots?.length} 项但收到 ${actualSlots} 项，向右滑动 1 字节`,
          rawHex: bytesToHex(frameBytes)
        });
        cursor += 1;
        continue;
      }

      const t0 = frameBytes[frameLen - 2];
      const t1 = frameBytes[frameLen - 1];
      if (t0 !== tailBytes[0] || t1 !== tailBytes[1]) {
        anomalies.push({
          offset: cursor,
          reason: 'tail_mismatch',
          message: `偏移 ${cursor}B 帧尾不匹配，向右滑动 1 字节重同步`,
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
          message: `偏移 ${cursor}B 校验失败：收到 0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ≠ 期望 0x${expectedCrc.toString(16).padStart(4, '0').toUpperCase()}，滑动 1 字节继续捕获后续帧`,
          rawHex: bytesToHex(frameBytes)
        });
        cursor += 1;
        continue;
      }
      frames.push(parseSingleValidFrame(frameBytes, cursor, tpl, true, little, checksumAlgo, expectedCrc, actualCrc));
      cursor += frameLen;
    } else {
      if (cursor + 10 > bytes.length) {
        anomalies.push({
          offset: cursor,
          reason: 'incomplete_half_frame',
          message: `偏移 ${cursor}B 剩余不足 10B`,
          rawHex: bytesToHex(bytes.subarray(cursor))
        });
        break;
      }
      const view = new DataView(bytes.buffer, bytes.byteOffset + cursor, bytes.length - cursor);
      const cmdVal = view.getUint16(4, little);
      const cmdHex = cmdVal.toString(16).padStart(4, '0').toUpperCase();
      const cmdDef = (tpl.commands || []).find((c) => cleanHex(c.cmdHex || c.cmd_hex) === cmdHex);
      if (!cmdDef) {
        anomalies.push({
          offset: cursor,
          reason: 'unknown_cmd_10n',
          message: `偏移 ${cursor}B 未知的 10+4N 命令码 0x${cmdHex}，滑动 1 字节`,
          rawHex: bytesToHex(bytes.subarray(cursor, Math.min(bytes.length, cursor + 10)))
        });
        cursor += 1;
        continue;
      }
      const expectedN = Number(cmdDef.expectedSlots ?? cmdDef.slots?.length ?? 0);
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
          message: `偏移 ${cursor}B 帧尾不匹配，滑动 1 字节重同步`,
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
          message: `偏移 ${cursor}B 校验失败，滑动 1 字节重同步`,
          rawHex: bytesToHex(frameBytes)
        });
        cursor += 1;
        continue;
      }
      frames.push(parseSingleValidFrame(frameBytes, cursor, tpl, false, little, checksumAlgo, expectedCrc, actualCrc));
      cursor += frameLen;
    }
  }

  return {
    valid: frames.length > 0 && anomalies.length === 0,
    hasValidFrame: frames.length > 0,
    recoveredAfterSliding: frames.length > 0 && anomalies.length > 0,
    versionType,
    checksumAlgo,
    totalBytes: bytes.length,
    frames,
    anomalies,
    primary: frames[0] || null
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
      name: '起始帧头',
      range: '0..1 (2B)',
      hex: bytesToHex(frameBytes.subarray(0, 2)),
      meaning: `固定同步头 (${bytesToHex(frameBytes.subarray(0, 2), false)})`,
      kind: 'header'
    }
  ];
  if (is14) {
    segments.push({
      name: '报文总长',
      range: '2..3 (2B)',
      hex: bytesToHex(frameBytes.subarray(2, 4)),
      meaning: `${frameLen} 字节 (14 + 4×${nSlots})`,
      kind: 'len'
    });
  }
  segments.push({
    name: '设备地址',
    range: `${addrOffset}..${addrOffset + 1} (2B)`,
    hex: bytesToHex(frameBytes.subarray(addrOffset, addrOffset + 2)),
    meaning: `${deviceAddrHex}`,
    kind: 'addr'
  });
  segments.push({
    name: '指令编号',
    range: `${cmdOffset}..${cmdOffset + 1} (2B)`,
    hex: bytesToHex(frameBytes.subarray(cmdOffset, cmdOffset + 2)),
    meaning: `0x${cmdHex} ${cmdDef ? '· ' + cmdDef.name : ''}`,
    kind: 'cmd'
  });
  if (is14) {
    segments.push({
      name: '请求序号',
      range: '8..9 (2B)',
      hex: bytesToHex(frameBytes.subarray(8, 10)),
      meaning: `序号 #${seqId}`,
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
    const slotDef = cmdDef?.slots?.[i];
    if (!slotDef) continue;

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
      label: slotDef.label || slotDef.fieldKey || `第 ${i + 1} 项`,
      dataType: dt,
      rawHex: bytesToHex(slotBytes),
      value: displayVal,
      unit: slotDef.unit || '',
      gpsRole,
      gpsFormat: gpsFmt
    });

    segments.push({
      name: `第${i + 1}项 · ${slotDef.label || slotDef.fieldKey}`,
      range: `${pos}..${pos + 3} (4B)`,
      hex: bytesToHex(slotBytes),
      meaning: `${displayVal} ${slotDef.unit || ''}`,
      kind: 'data'
    });
  }

  segments.push({
    name: `校验码 (${checksumAlgo})`,
    range: `${frameLen - 4}..${frameLen - 3} (2B)`,
    hex: bytesToHex(frameBytes.subarray(frameLen - 4, frameLen - 2)),
    meaning: `0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ✓`,
    kind: 'crc'
  });
  segments.push({
    name: '结束帧尾',
    range: `${frameLen - 2}..${frameLen - 1} (2B)`,
    hex: bytesToHex(frameBytes.subarray(frameLen - 2, frameLen)),
    meaning: `结束标识 (${bytesToHex(frameBytes.subarray(frameLen - 2, frameLen), false)})`,
    kind: 'tail'
  });

  const wgs84 = rawLon !== null && rawLat !== null ? alignToWgs84(rawLon, rawLat, coordSys) : null;

  return {
    streamOffset,
    frameLen,
    deviceAddr: deviceAddrHex,
    cmdHex: '0x' + cmdHex,
    cmdName: cmdDef?.name || `指令 0x${cmdHex}`,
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
