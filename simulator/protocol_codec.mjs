#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V1.2 Section 2 & Appendix)
 * 双协议字节级编解码、CRC16 多算法校验、GPS 度分/坐标系对齐与 1 字节滑动坏帧恢复引擎
 * (Zero-dependency Node.js v26 ES Module)
 *
 * 兼容两版协议：
 *   1. 旧版 10+4N: Header(2B) + DeviceAddr(2B) + Cmd(2B) + Data(N*4B) + Checksum(2B) + Tail(2B)
 *   2. 新版 14+4N: Header(2B) + FrameLen(2B, uint16_le) + DeviceAddr(2B) + Cmd(2B) + SeqID(2B, uint16_le)
 *                  + Data(N*4B, 0<=N<=124) + CRC16(2B) + Tail(2B)
 *                  合法条件：14 <= FrameLen <= 512 且 (FrameLen - 14) % 4 === 0
 *
 * 直接执行可打印 V1.2 附页要求的 3 条标准 14+4N 联调十六进制样例：
 *   node simulator/protocol_codec.mjs
 */

import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);

export function cleanHex(hexStr) {
  return String(hexStr || '')
    .replace(/0x/gi, '')
    .replace(/[^0-9a-fA-F]/g, '')
    .toUpperCase();
}

export function hexToBuffer(hexStr) {
  const clean = cleanHex(hexStr);
  const even = clean.length % 2 === 0 ? clean : '0' + clean;
  return Buffer.from(even, 'hex');
}

export function bufferToHex(buf, spaced = true) {
  const u8 = buf instanceof Uint8Array ? buf : Buffer.from(buf || []);
  const parts = new Array(u8.length);
  for (let i = 0; i < u8.length; i++) {
    parts[i] = u8[i].toString(16).padStart(2, '0').toUpperCase();
  }
  return spaced ? parts.join(' ') : parts.join('');
}

export function normalizeDeviceAddr(addr) {
  if (typeof addr === 'number') {
    return '0x' + (addr & 0xffff).toString(16).padStart(4, '0').toUpperCase();
  }
  const clean = cleanHex(addr).padStart(4, '0').slice(-4);
  return '0x' + clean;
}

export function parseDeviceAddrUint16(addr) {
  if (typeof addr === 'number') return addr & 0xffff;
  const clean = cleanHex(addr);
  return parseInt(clean || '0', 16) & 0xffff;
}

/**
 * 16-bit 校验算法（覆盖帧头至数据末尾 Header..Data-end）
 * - CRC16-MODBUS : poly 0xA001 (reflected 0x8005), init 0xFFFF
 * - CRC16-CCITT  : poly 0x1021, init 0xFFFF
 * - SUM16        : 16位累加和 (& 0xFFFF)
 * - XOR16        : 偶奇字节双路异或
 */
export function computeChecksum16(bytes, algo = 'CRC16-MODBUS') {
  const upper = String(algo || 'CRC16-MODBUS').toUpperCase();
  if (upper.includes('CCITT')) {
    let crc = 0xffff;
    for (let i = 0; i < bytes.length; i++) {
      crc ^= (bytes[i] << 8) & 0xffff;
      for (let b = 0; b < 8; b++) {
        crc = crc & 0x8000 ? ((crc << 1) ^ 0x1021) & 0xffff : (crc << 1) & 0xffff;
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
  // 默认标准：CRC16-MODBUS (poly 0xA001, init 0xFFFF)
  let crc = 0xffff;
  for (let i = 0; i < bytes.length; i++) {
    crc ^= bytes[i];
    for (let b = 0; b < 8; b++) {
      crc = crc & 0x0001 ? ((crc >>> 1) ^ 0xa001) & 0xffff : (crc >>> 1) & 0xffff;
    }
  }
  return crc & 0xffff;
}

/**
 * GPS 度分格式 (DDMM.MMMM) <-> 十进制度 (DD.DDDDDD) 互转
 * 例：12009.3060 -> 120 + 9.3060 / 60 = 120.1551
 */
export function ddmmToDecimal(val) {
  const num = Number(val);
  if (!Number.isFinite(num)) return 0;
  const sign = num < 0 ? -1 : 1;
  const abs = Math.abs(num);
  const deg = Math.floor(abs / 100);
  const min = abs - deg * 100;
  return sign * (deg + min / 60);
}

export function decimalToDdmm(degVal) {
  const num = Number(degVal);
  if (!Number.isFinite(num)) return 0;
  const sign = num < 0 ? -1 : 1;
  const abs = Math.abs(num);
  const deg = Math.floor(abs);
  const min = (abs - deg) * 60;
  return sign * (deg * 100 + min);
}

// GCJ-02 / BD-09 -> WGS-84 坐标系对齐（V1.2 Section 5.2）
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
      sourceSystem: sys,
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
    sourceSystem: sys,
  };
}

/**
 * 构造字节级精确的 14+4N 或 10+4N 二进制帧 Buffer
 */
export function encodeFrame({
  versionType = '14+4N',
  headerHex = 'AA55',
  tailHex = '55AA',
  endianness = 'little',
  checksumAlgo = 'CRC16-MODBUS',
  deviceAddr = 0x0101,
  cmd = 0x0001,
  seqId = 0,
  slots = [], // [{ type: 'float32'|'uint32'|'int32'|'rawHex', value }]
}) {
  const is14 = versionType === '14+4N';
  const little = endianness !== 'big';
  const n = slots.length;
  if (n > 124) {
    throw new RangeError(`Slot count N=${n} exceeds V1.2 maximum 124 (max FrameLen=512B)`);
  }
  const totalLen = (is14 ? 14 : 10) + n * 4;
  const buf = Buffer.alloc(totalLen);

  const hdr = hexToBuffer(headerHex.padEnd(4, '0'));
  const tail = hexToBuffer(tailHex.padEnd(4, '0'));
  buf[0] = hdr[0] ?? 0xaa;
  buf[1] = hdr[1] ?? 0x55;

  let offset = 2;
  const addrU16 = parseDeviceAddrUint16(deviceAddr);
  const cmdU16 = typeof cmd === 'string' ? parseInt(cleanHex(cmd) || '0', 16) & 0xffff : cmd & 0xffff;

  if (is14) {
    // V1.2 附页：帧长度 2B 小端 uint16_le（当模板设为 big 时亦支持模板端序）
    if (little) buf.writeUInt16LE(totalLen, offset);
    else buf.writeUInt16BE(totalLen, offset);
    offset += 2;
  }

  if (little) {
    buf.writeUInt16LE(addrU16, offset);
    buf.writeUInt16LE(cmdU16, offset + 2);
  } else {
    buf.writeUInt16BE(addrU16, offset);
    buf.writeUInt16BE(cmdU16, offset + 2);
  }
  offset += 4;

  if (is14) {
    if (little) buf.writeUInt16LE(seqId & 0xffff, offset);
    else buf.writeUInt16BE(seqId & 0xffff, offset);
    offset += 2;
  }

  for (const slot of slots) {
    const t = slot?.type || slot?.dataType || 'float32';
    if (t === 'rawHex' || t === 'bytes') {
      const raw = Buffer.isBuffer(slot.value) ? slot.value : hexToBuffer(String(slot.value || '00000000'));
      raw.copy(buf, offset, 0, Math.min(4, raw.length));
    } else if (t === 'uint32') {
      const v = Number(slot.value ?? 0) >>> 0;
      if (little) buf.writeUInt32LE(v, offset);
      else buf.writeUInt32BE(v, offset);
    } else if (t === 'int32') {
      const v = Number(slot.value ?? 0) | 0;
      if (little) buf.writeInt32LE(v, offset);
      else buf.writeInt32BE(v, offset);
    } else {
      const v = Number(slot?.value ?? 0);
      if (little) buf.writeFloatLE(v, offset);
      else buf.writeFloatBE(v, offset);
    }
    offset += 4;
  }

  const crc = computeChecksum16(buf.subarray(0, offset), checksumAlgo);
  if (little) buf.writeUInt16LE(crc, offset);
  else buf.writeUInt16BE(crc, offset);
  offset += 2;

  buf[offset] = tail[0] ?? 0x55;
  buf[offset + 1] = tail[1] ?? 0xaa;
  return buf;
}

export function buildFrameHex(opts) {
  return bufferToHex(encodeFrame(opts), true);
}

/**
 * 默认内置双协议模板（与 db/init/04_seed_demo.sql 及 web-portal 完全同构）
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
            { slotIndex: 5, fieldKey: 'lat', label: '终端纬度', dataType: 'float32', scale: 1, offset: 0, unit: '°N', gpsRole: 'lat', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
        {
          cmdHex: '0101',
          name: '远程启停与目标压力控制下发',
          direction: 'downlink',
          expectedSlots: 2,
          slots: [
            { slotIndex: 0, fieldKey: 'pump_switch', label: '主泵启停指令', dataType: 'uint32', scale: 1, offset: 0, unit: '0停/1启', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'target_pressure', label: '目标稳压设定', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
        {
          cmdHex: '8101',
          name: '控制执行同号回执 (SeqID 匹配生效)',
          direction: 'receipt',
          expectedSlots: 2,
          slots: [
            { slotIndex: 0, fieldKey: 'exec_code', label: '执行结果码', dataType: 'uint32', scale: 1, offset: 0, unit: '1=已生效', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'applied_pressure', label: '当前生效设定值', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
      ],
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
            { slotIndex: 3, fieldKey: 'pump_running', label: '水泵状态回读', dataType: 'uint32', scale: 1, offset: 0, unit: '状态', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
        {
          cmdHex: '0102',
          name: '老设备无序号开关控制 (回读核对)',
          direction: 'downlink',
          expectedSlots: 1,
          slots: [
            { slotIndex: 0, fieldKey: 'pump_switch', label: '水泵启停开关', dataType: 'uint32', scale: 1, offset: 0, unit: '0停/1启', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
      ],
    },
  ];
}

/**
 * 解析单帧已校验通过的 14+4N 或 10+4N 报文，输出完整分段明细、工程值与 WGS-84 坐标
 */
export function parseValidatedFrame(frameBuf, streamOffset, tpl, is14, little, checksumAlgo, expectedCrc, actualCrc) {
  const frameLen = frameBuf.length;
  const addrOffset = is14 ? 4 : 2;
  const cmdOffset = is14 ? 6 : 4;
  const dataOffset = is14 ? 10 : 6;
  const nSlots = (frameLen - (is14 ? 14 : 10)) / 4;

  const readU16 = (off) => (little ? frameBuf.readUInt16LE(off) : frameBuf.readUInt16BE(off));
  const readU32 = (off) => (little ? frameBuf.readUInt32LE(off) : frameBuf.readUInt32BE(off));
  const readI32 = (off) => (little ? frameBuf.readInt32LE(off) : frameBuf.readInt32BE(off));
  const readF32 = (off) => (little ? frameBuf.readFloatLE(off) : frameBuf.readFloatBE(off));

  const deviceAddrNum = readU16(addrOffset);
  const deviceAddrHex = '0x' + deviceAddrNum.toString(16).padStart(4, '0').toUpperCase();
  const cmdNum = readU16(cmdOffset);
  const cmdHex = cmdNum.toString(16).padStart(4, '0').toUpperCase();
  const seqId = is14 ? readU16(8) : 0;

  const cmdDef = (tpl.commands || []).find((c) => cleanHex(c.cmdHex || c.cmd_hex) === cmdHex);

  const segments = [
    {
      name: '帧头 Header',
      range: '0..1 (2B)',
      hex: bufferToHex(frameBuf.subarray(0, 2)),
      meaning: `固定同步头 (${bufferToHex(frameBuf.subarray(0, 2), false)})`,
      kind: 'header',
    },
  ];
  if (is14) {
    segments.push({
      name: '总帧长 FrameLen',
      range: '2..3 (2B)',
      hex: bufferToHex(frameBuf.subarray(2, 4)),
      meaning: `${frameLen} 字节 (14 + 4×${nSlots}, uint16_${little ? 'le' : 'be'})`,
      kind: 'len',
    });
  }
  segments.push({
    name: '终端地址 Addr',
    range: `${addrOffset}..${addrOffset + 1} (2B)`,
    hex: bufferToHex(frameBuf.subarray(addrOffset, addrOffset + 2)),
    meaning: `${deviceAddrHex} (#${deviceAddrNum})`,
    kind: 'addr',
  });
  segments.push({
    name: '命令码 Cmd',
    range: `${cmdOffset}..${cmdOffset + 1} (2B)`,
    hex: bufferToHex(frameBuf.subarray(cmdOffset, cmdOffset + 2)),
    meaning: `0x${cmdHex}${cmdDef ? ' · ' + cmdDef.name : ''}`,
    kind: 'cmd',
  });
  if (is14) {
    segments.push({
      name: '请求号 SeqID',
      range: '8..9 (2B)',
      hex: bufferToHex(frameBuf.subarray(8, 10)),
      meaning: `SeqID = ${seqId} (0x${seqId.toString(16).padStart(4, '0').toUpperCase()})`,
      kind: 'seq',
    });
  }

  const decodedFields = [];
  const valuesMap = {};
  let rawLon = null;
  let rawLat = null;
  let coordSys = 'WGS84';

  for (let i = 0; i < nSlots; i++) {
    const pos = dataOffset + i * 4;
    const slotBytes = frameBuf.subarray(pos, pos + 4);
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
      coordSystem: 'WGS84',
    };
    const dt = slotDef.dataType || slotDef.data_type || 'float32';
    let rawVal = 0;
    if (dt === 'uint32') rawVal = readU32(pos);
    else if (dt === 'int32') rawVal = readI32(pos);
    else rawVal = readF32(pos);

    const scale = Number(slotDef.scale ?? 1);
    const off = Number(slotDef.offset ?? 0);
    let engVal = rawVal * scale + off;

    const fieldKey = slotDef.fieldKey || slotDef.field_key || `slot_${i}`;
    const gpsRole =
      slotDef.gpsRole ||
      slotDef.gps_role ||
      (fieldKey === 'lon' ? 'lon' : fieldKey === 'lat' ? 'lat' : 'none');
    const gpsFmt = slotDef.gpsFormat || slotDef.gps_format || 'float_deg';

    if ((gpsRole === 'lon' || gpsRole === 'lat') && gpsFmt === 'ddmm') {
      engVal = ddmmToDecimal(engVal);
    }
    if (gpsRole === 'lon') {
      rawLon = engVal;
      coordSys = slotDef.coordSystem || slotDef.coord_system || 'WGS84';
    } else if (gpsRole === 'lat') {
      rawLat = engVal;
      coordSys = slotDef.coordSystem || slotDef.coord_system || coordSys;
    }

    const roundedVal = dt === 'float32' ? Number(engVal.toFixed(6)) : engVal;
    const displayVal = dt === 'float32' && gpsRole === 'none' ? Number(engVal.toFixed(4)) : roundedVal;
    valuesMap[fieldKey] = displayVal;

    decodedFields.push({
      slotIndex: i,
      fieldKey,
      label: slotDef.label || fieldKey,
      dataType: dt,
      rawHex: bufferToHex(slotBytes),
      value: displayVal,
      unit: slotDef.unit || '',
      gpsRole,
      gpsFormat: gpsFmt,
    });

    segments.push({
      name: `槽位[${i}] ${slotDef.label || fieldKey}`,
      range: `${pos}..${pos + 3} (4B)`,
      hex: bufferToHex(slotBytes),
      meaning: `${displayVal} ${slotDef.unit || ''} (${dt})`.trim(),
      kind: 'data',
    });
  }

  segments.push({
    name: `校验码 ${checksumAlgo}`,
    range: `${frameLen - 4}..${frameLen - 3} (2B)`,
    hex: bufferToHex(frameBuf.subarray(frameLen - 4, frameLen - 2)),
    meaning: `0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ✓ 校验通过`,
    kind: 'crc',
  });
  segments.push({
    name: '帧尾 Tail',
    range: `${frameLen - 2}..${frameLen - 1} (2B)`,
    hex: bufferToHex(frameBuf.subarray(frameLen - 2, frameLen)),
    meaning: `结束定界符 (${bufferToHex(frameBuf.subarray(frameLen - 2, frameLen), false)})`,
    kind: 'tail',
  });

  const wgs84 = rawLon !== null && rawLat !== null ? alignToWgs84(rawLon, rawLat, coordSys) : null;
  if (wgs84) {
    valuesMap.lon = wgs84.lon;
    valuesMap.lat = wgs84.lat;
  }

  return {
    protocolVersion: is14 ? '14+4N' : '10+4N',
    templateId: tpl.id,
    streamOffset,
    frameLen,
    deviceAddr: deviceAddrHex,
    deviceAddrRaw: cleanHex(deviceAddrHex),
    deviceAddrNum,
    cmdHex: '0x' + cmdHex,
    cmdCode: cmdHex,
    cmdName: cmdDef?.name || '自定义/未命名命令',
    direction: cmdDef?.direction || (cmdNum >= 0x8000 ? 'receipt' : 'uplink'),
    seqId,
    slotCount: nSlots,
    crcValid: actualCrc === expectedCrc,
    expectedCrcHex: '0x' + expectedCrc.toString(16).padStart(4, '0').toUpperCase(),
    actualCrcHex: '0x' + actualCrc.toString(16).padStart(4, '0').toUpperCase(),
    rawHex: bufferToHex(frameBuf),
    segments,
    decodedFields,
    values: valuesMap,
    wgs84,
  };
}

/**
 * 有状态 TCP 字节流拆帧与 1 字节滑动坏帧恢复状态机
 * - 支持半帧（TCP 分片等待收齐 FrameLen 后零误报解出）
 * - 支持粘包与数据载荷内出现 0x55 0xAA 帧尾（严格按 FrameLen 切帧，绝不扫描载荷帧尾）
 * - 支持 FrameLen < 14、FrameLen > 512、(FrameLen-14)%4 !== 0、帧尾不符、CRC16 错误时：
 *   立即记录异常日志并向右滑动 1 字节重找帧头，确保后方紧跟的正常帧 100% 解出！
 * - 同时并列兼容旧版 10+4N 存量终端报文
 */
export class ProtocolStreamAssembler {
  constructor(templates = createDefaultProtocolTemplates()) {
    this.setTemplates(templates);
    this.buffer = Buffer.alloc(0);
    this.totalStreamOffset = 0;
  }

  setTemplates(templates) {
    const list = Array.isArray(templates) && templates.length > 0 ? templates : createDefaultProtocolTemplates();
    this.templates = list;
    this.tpl14 = list.find((t) => (t.versionType || t.version_type) === '14+4N' && t.isActive !== false) || list[0];
    this.tpl10 = list.find((t) => (t.versionType || t.version_type) === '10+4N' && t.isActive !== false) || null;
  }

  /**
   * 推入一段新收到的 TCP 字节流（或 flush=true 结束静态预览）
   * @returns {{ frames: Array, anomalies: Array }}
   */
  push(chunk, { flush = false } = {}) {
    const inBuf = Buffer.isBuffer(chunk) ? chunk : hexToBuffer(String(chunk || ''));
    if (inBuf.length > 0) {
      this.buffer = this.buffer.length === 0 ? Buffer.from(inBuf) : Buffer.concat([this.buffer, inBuf]);
    }

    const frames = [];
    const anomalies = [];
    let cursor = 0;

    const tpl14 = this.tpl14;
    const isPrimary14 = (tpl14.versionType || tpl14.version_type || '14+4N') === '14+4N';
    const hdr14 = hexToBuffer((tpl14.headerHex || tpl14.header_hex || 'AA55').padEnd(4, '0'));
    const tail14 = hexToBuffer((tpl14.tailHex || tpl14.tail_hex || '55AA').padEnd(4, '0'));
    const little14 = (tpl14.endianness || 'little') !== 'big';
    const algo14 = tpl14.checksumAlgo || tpl14.checksum_algo || 'CRC16-MODBUS';

    const tpl10 = this.tpl10;
    const hdr10 = tpl10 ? hexToBuffer((tpl10.headerHex || tpl10.header_hex || 'AA55').padEnd(4, '0')) : null;
    const tail10 = tpl10 ? hexToBuffer((tpl10.tailHex || tpl10.tail_hex || '55AA').padEnd(4, '0')) : null;
    const little10 = tpl10 ? (tpl10.endianness || 'little') !== 'big' : true;
    const algo10 = tpl10 ? tpl10.checksumAlgo || tpl10.checksum_algo || 'CRC16-MODBUS' : 'CRC16-MODBUS';

    while (cursor < this.buffer.length) {
      const rem = this.buffer.length - cursor;
      if (rem < 2) {
        if (flush && rem > 0) {
          anomalies.push({
            offset: this.totalStreamOffset + cursor,
            reason: 'incomplete_half_frame',
            message: `末尾残留 ${rem}B 不足帧头 2B`,
            rawHex: bufferToHex(this.buffer.subarray(cursor)),
          });
          cursor = this.buffer.length;
        }
        break;
      }

      const b0 = this.buffer[cursor];
      const b1 = this.buffer[cursor + 1];
      const match14Hdr = isPrimary14 && b0 === hdr14[0] && b1 === hdr14[1];
      const match10Hdr = tpl10 && b0 === hdr10[0] && b1 === hdr10[1];

      if (!match14Hdr && !match10Hdr) {
        // 非帧头噪点字节，向后滑动 1 字节
        cursor += 1;
        continue;
      }

      // 优先检查是否命中已注册命令的旧版 10+4N 存量帧（避免老设备地址 >512 被误判为 14+4N 坏帧长）
      if (match10Hdr && (!isPrimary14 || tpl10)) {
        if (rem >= 6) {
          const cmd10Val = little10 ? this.buffer.readUInt16LE(cursor + 4) : this.buffer.readUInt16BE(cursor + 4);
          const cmd10Hex = cmd10Val.toString(16).padStart(4, '0').toUpperCase();
          const cmd10Def = (tpl10.commands || []).find((c) => cleanHex(c.cmdHex || c.cmd_hex) === cmd10Hex);

          if (cmd10Def || !isPrimary14) {
            const expectedN = cmd10Def
              ? Number(cmd10Def.expectedSlots ?? cmd10Def.slots?.length ?? 0)
              : Math.max(0, Math.min(124, Math.floor((rem - 10) / 4)));
            const len10 = 10 + expectedN * 4;

            if (rem < len10) {
              // 若仅激活了 10+4N，或 14+4N 帧长明显非法（如老设备地址 0x0201=513）且命令匹配 10+4N，则等待半帧收齐
              const possibleLen14 = little14 ? this.buffer.readUInt16LE(cursor + 2) : this.buffer.readUInt16BE(cursor + 2);
              const looksLikeValid14Len =
                isPrimary14 && possibleLen14 >= 14 && possibleLen14 <= 512 && (possibleLen14 - 14) % 4 === 0;
              if (!looksLikeValid14Len) {
                if (flush) {
                  anomalies.push({
                    offset: this.totalStreamOffset + cursor,
                    reason: 'incomplete_half_frame',
                    message: `偏移 ${this.totalStreamOffset + cursor}B 10+4N 命令 0x${cmd10Hex} 期望 ${len10}B，当前仅 ${rem}B`,
                    rawHex: bufferToHex(this.buffer.subarray(cursor)),
                  });
                  cursor = this.buffer.length;
                }
                break;
              }
            } else {
              const candidate10 = this.buffer.subarray(cursor, cursor + len10);
              const t0 = candidate10[len10 - 2];
              const t1 = candidate10[len10 - 1];
              if (t0 === tail10[0] && t1 === tail10[1]) {
                const actualCrc10 = little10
                  ? candidate10.readUInt16LE(len10 - 4)
                  : candidate10.readUInt16BE(len10 - 4);
                const expectedCrc10 = computeChecksum16(candidate10.subarray(0, len10 - 4), algo10);
                if (actualCrc10 === expectedCrc10) {
                  frames.push(
                    parseValidatedFrame(
                      Buffer.from(candidate10),
                      this.totalStreamOffset + cursor,
                      tpl10,
                      false,
                      little10,
                      algo10,
                      expectedCrc10,
                      actualCrc10
                    )
                  );
                  cursor += len10;
                  continue;
                } else if (!isPrimary14) {
                  anomalies.push({
                    offset: this.totalStreamOffset + cursor,
                    reason: 'crc_mismatch',
                    message: `偏移 ${this.totalStreamOffset + cursor}B 10+4N 校验失败：收到 0x${actualCrc10.toString(16).padStart(4, '0').toUpperCase()} ≠ 期望 0x${expectedCrc10.toString(16).padStart(4, '0').toUpperCase()}，滑动 1 字节重同步`,
                    rawHex: bufferToHex(candidate10),
                    actualCrcHex: actualCrc10.toString(16).padStart(4, '0').toUpperCase(),
                    expectedCrcHex: expectedCrc10.toString(16).padStart(4, '0').toUpperCase(),
                  });
                  cursor += 1;
                  continue;
                }
              } else if (!isPrimary14) {
                anomalies.push({
                  offset: this.totalStreamOffset + cursor,
                  reason: 'tail_mismatch',
                  message: `偏移 ${this.totalStreamOffset + cursor}B 10+4N 帧尾不符，向右滑动 1 字节重同步`,
                  rawHex: bufferToHex(candidate10),
                });
                cursor += 1;
                continue;
              }
            }
          }
        } else if (!isPrimary14) {
          if (flush) {
            anomalies.push({
              offset: this.totalStreamOffset + cursor,
              reason: 'incomplete_half_frame',
              message: `偏移 ${this.totalStreamOffset + cursor}B 剩余 ${rem}B 不足 10+4N 最小 10B`,
              rawHex: bufferToHex(this.buffer.subarray(cursor)),
            });
            cursor = this.buffer.length;
          }
          break;
        }
      }

      // 新版 14+4N 严格按 FrameLen 切帧与 1 字节滑动恢复
      if (rem < 4) {
        // 连 FrameLen(2B) 都尚未收齐 -> 半帧等待下一包
        if (flush) {
          anomalies.push({
            offset: this.totalStreamOffset + cursor,
            reason: 'incomplete_half_frame',
            message: `偏移 ${this.totalStreamOffset + cursor}B 仅收到 ${rem}B，等待总帧长字段`,
            rawHex: bufferToHex(this.buffer.subarray(cursor)),
          });
          cursor = this.buffer.length;
        }
        break;
      }

      const frameLen = little14 ? this.buffer.readUInt16LE(cursor + 2) : this.buffer.readUInt16BE(cursor + 2);

      // 规则 1：合法长度必须满足 14 <= FrameLen <= 512 且 (FrameLen - 14) % 4 === 0
      if (frameLen < 14 || frameLen > 512 || (frameLen - 14) % 4 !== 0) {
        const snapEnd = Math.min(this.buffer.length, cursor + 14);
        anomalies.push({
          offset: this.totalStreamOffset + cursor,
          reason: 'bad_length',
          frameLen,
          message: `偏移 ${this.totalStreamOffset + cursor}B 非法帧长 FrameLen=${frameLen}（须满足 14≤L≤512 且 (L-14)%4==0），丢弃疑似帧头并滑动 1 字节重同步`,
          rawHex: bufferToHex(this.buffer.subarray(cursor, snapEnd)),
        });
        cursor += 1;
        continue;
      }

      // 规则 2：合法帧长但当前缓冲区字节尚未收齐 -> TCP 半帧等待后续分片（不报异常、不误切）
      if (rem < frameLen) {
        if (flush) {
          anomalies.push({
            offset: this.totalStreamOffset + cursor,
            reason: 'incomplete_half_frame',
            frameLen,
            message: `偏移 ${this.totalStreamOffset + cursor}B 声明帧长 ${frameLen}B，当前仅收到 ${rem}B（半帧等待拼包）`,
            rawHex: bufferToHex(this.buffer.subarray(cursor)),
          });
          cursor = this.buffer.length;
        }
        break;
      }

      // 规则 3：严格按 FrameLen 取整帧（无视载荷内部出现的 0x55 0xAA！）
      const frameBuf = this.buffer.subarray(cursor, cursor + frameLen);
      const t0 = frameBuf[frameLen - 2];
      const t1 = frameBuf[frameLen - 1];
      if (t0 !== tail14[0] || t1 !== tail14[1]) {
        anomalies.push({
          offset: this.totalStreamOffset + cursor,
          reason: 'tail_mismatch',
          frameLen,
          message: `偏移 ${this.totalStreamOffset + cursor}B 帧尾 ${bufferToHex([t0, t1], false)} ≠ ${bufferToHex(tail14, false)}，滑动 1 字节重同步`,
          rawHex: bufferToHex(frameBuf),
        });
        cursor += 1;
        continue;
      }

      // 规则 4：校验 CRC16（覆盖 Header..Data-end）
      const actualCrc = little14 ? frameBuf.readUInt16LE(frameLen - 4) : frameBuf.readUInt16BE(frameLen - 4);
      const expectedCrc = computeChecksum16(frameBuf.subarray(0, frameLen - 4), algo14);
      if (actualCrc !== expectedCrc) {
        anomalies.push({
          offset: this.totalStreamOffset + cursor,
          reason: 'crc_mismatch',
          frameLen,
          message: `偏移 ${this.totalStreamOffset + cursor}B 校验失败：收到 0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ≠ 期望 0x${expectedCrc.toString(16).padStart(4, '0').toUpperCase()} (${algo14})，滑动 1 字节重同步`,
          rawHex: bufferToHex(frameBuf),
          actualCrcHex: actualCrc.toString(16).padStart(4, '0').toUpperCase(),
          expectedCrcHex: expectedCrc.toString(16).padStart(4, '0').toUpperCase(),
        });
        cursor += 1;
        continue;
      }

      // 完整合法 14+4N 帧！
      frames.push(
        parseValidatedFrame(
          Buffer.from(frameBuf),
          this.totalStreamOffset + cursor,
          tpl14,
          true,
          little14,
          algo14,
          expectedCrc,
          actualCrc
        )
      );
      cursor += frameLen;
    }

    if (cursor > 0) {
      this.totalStreamOffset += cursor;
      this.buffer = Buffer.from(this.buffer.subarray(cursor));
    }

    return { frames, anomalies, bufferedBytes: this.buffer.length };
  }
}

/**
 * 一次性无状态预览解析（供 POST /api/v1/protocols/preview 与 UDP 单包解析调用）
 */
export function previewHexFrames(rawHexInput, templateOrList) {
  const templates = Array.isArray(templateOrList)
    ? templateOrList
    : templateOrList
      ? [templateOrList]
      : createDefaultProtocolTemplates();
  const primaryTpl = templates[0];
  const assembler = new ProtocolStreamAssembler(templates);
  const bytes = Buffer.isBuffer(rawHexInput) ? rawHexInput : hexToBuffer(String(rawHexInput || ''));
  const { frames, anomalies } = assembler.push(bytes, { flush: true });
  const primary = frames[0] || null;
  return {
    valid: frames.length > 0 && anomalies.length === 0,
    hasValidFrame: frames.length > 0,
    recoveredAfterSliding: frames.length > 0 && anomalies.length > 0,
    versionType: primary?.protocolVersion || primaryTpl.versionType || primaryTpl.version_type || '14+4N',
    checksumAlgo: primaryTpl.checksumAlgo || primaryTpl.checksum_algo || 'CRC16-MODBUS',
    totalBytes: bytes.length,
    frames,
    anomalies,
    primary,
  };
}

/**
 * V1.2 附页要求的 3 条标准新版 14+4N 联调十六进制样例 + 旧版 10+4N 对照样例
 */
export function getCanonicalV12Samples() {
  // 1. 新版 14+4N 上报（含经纬度）：终端主动上报 SeqID = 0x0000（亦兼容非零流水号）
  const uplinkWithGps = encodeFrame({
    versionType: '14+4N',
    deviceAddr: 0x0101,
    cmd: 0x0001,
    seqId: 0x0000,
    slots: [
      { type: 'float32', value: 24.6 }, // 温度 24.6 ℃
      { type: 'float32', value: 0.42 }, // 压力 0.42 MPa
      { type: 'float32', value: 128.5 }, // 瞬时流量 128.5 m³/h
      { type: 'uint32', value: 1 }, // 主泵运行 = 1
      { type: 'float32', value: 120.1551 }, // 经度 120.1551 °E (WGS-84)
      { type: 'float32', value: 30.2741 }, // 纬度 30.2741 °N (WGS-84)
    ],
  });

  // 2. 新版 14+4N 控制下发：服务端携带非零递增请求号 SeqID = 42 (0x002A)
  const controlDownlink = encodeFrame({
    versionType: '14+4N',
    deviceAddr: 0x0101,
    cmd: 0x0101,
    seqId: 42,
    slots: [
      { type: 'uint32', value: 1 }, // 启泵 = 1
      { type: 'float32', value: 0.48 }, // 目标稳压 = 0.48 MPa
    ],
  });

  // 3. 新版 14+4N 同号执行回执：板端实际应用后原样带回同号 SeqID = 42 (0x002A) -> 标「已生效」
  const executionReceipt = encodeFrame({
    versionType: '14+4N',
    deviceAddr: 0x0101,
    cmd: 0x8101,
    seqId: 42,
    slots: [
      { type: 'uint32', value: 1 }, // exec_code = 1 (执行成功/已生效)
      { type: 'float32', value: 0.48 }, // 当前生效目标稳压 0.48 MPa
    ],
  });

  // 4. 旧版 10+4N 存量终端上报对照样例
  const legacy10nUplink = encodeFrame({
    versionType: '10+4N',
    deviceAddr: 0x0201,
    cmd: 0x0002,
    slots: [
      { type: 'float32', value: 27.8 },
      { type: 'float32', value: 0.36 },
      { type: 'float32', value: 24.2 },
      { type: 'uint32', value: 1 },
    ],
  });

  return {
    spec: {
      header: 'AA 55',
      tail: '55 AA',
      endianness: 'little-endian (uint16_le / uint32_le / float32_le)',
      checksum: 'CRC16-MODBUS (poly=0xA001, init=0xFFFF, 覆盖 Header..Data末尾, 小端2字节存放)',
      seqIdRule: '终端主动上报填 0x0000；平台控制下发填 0x0001..0xFFFF；终端执行后原样回显同号即标「已生效」，同号重试幂等不重复动作',
    },
    samples: [
      {
        id: '14n_uplink_gps',
        title: '样例 1：新版 14+4N 定时上报（含 WGS-84 经纬度）',
        frameLen: uplinkWithGps.length,
        deviceAddr: '0x0101',
        cmd: '0x0001',
        seqId: '0x0000 (0)',
        hex: bufferToHex(uplinkWithGps),
      },
      {
        id: '14n_control_downlink',
        title: '样例 2：新版 14+4N 远程控制下发（带非零请求号 SeqID=42）',
        frameLen: controlDownlink.length,
        deviceAddr: '0x0101',
        cmd: '0x0101',
        seqId: '0x002A (42)',
        hex: bufferToHex(controlDownlink),
      },
      {
        id: '14n_same_seq_receipt',
        title: '样例 3：新版 14+4N 同号执行回执（回显 SeqID=42 -> 判定「已生效」）',
        frameLen: executionReceipt.length,
        deviceAddr: '0x0101',
        cmd: '0x8101',
        seqId: '0x002A (42)',
        hex: bufferToHex(executionReceipt),
      },
      {
        id: '10n_legacy_uplink',
        title: '对照样例 4：旧版 10+4N 存量设备四遥上报（无帧长/无请求号）',
        frameLen: legacy10nUplink.length,
        deviceAddr: '0x0201',
        cmd: '0x0002',
        seqId: 'N/A',
        hex: bufferToHex(legacy10nUplink),
      },
    ],
  };
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === path.resolve(__filename);

if (isMain) {
  const report = getCanonicalV12Samples();
  console.log('==============================================================================');
  console.log(' V1.2 附页 — 新版 14+4N 字节级标准联调十六进制样例 & CRC16-MODBUS 对准规范');
  console.log('==============================================================================');
  console.log(` 帧头/帧尾 : ${report.spec.header} ... ${report.spec.tail}`);
  console.log(` 字节序    : ${report.spec.endianness}`);
  console.log(` 校验规则  : ${report.spec.checksum}`);
  console.log(` 请求号规则: ${report.spec.seqIdRule}`);
  console.log('------------------------------------------------------------------------------');
  for (const s of report.samples) {
    console.log(` [${s.title}]`);
    console.log(`   总帧长: ${s.frameLen} Bytes | 地址: ${s.deviceAddr} | 指令: ${s.cmd} | SeqID: ${s.seqId}`);
    console.log(`   HEX   : ${s.hex}`);
    const decoded = previewHexFrames(s.hex);
    console.log(
      `   自检  : crcValid=${decoded.primary?.crcValid} | expectedCRC=${decoded.primary?.expectedCrcHex} | values=${JSON.stringify(decoded.primary?.values)}`
    );
    console.log('');
  }
}
