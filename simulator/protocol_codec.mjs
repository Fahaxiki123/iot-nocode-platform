#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V2.0 Golden Protocol & Auth Codec)
 * simulator/protocol_codec.mjs
 *
 * 零外部依赖 (Node.js v26 built-in node:crypto, node:path, node:url)
 *
 * V2.0 黄金协议字节规范（specStatus: "pending_board_lock" / "待与真机板端最终锁定"）：
 *   1. 新版 14+4N (tpl-14n-default, AA55..55AA, CRC16-MODBUS LE):
 *      - 0x0001 (uplink,   8槽=32B, FrameLen=46B): temperature, pressure, flow_rate, voltage, pump_running, alarm_code, lon, lat
 *      - 0x0101 (downlink, 2槽=8B,  FrameLen=22B): pump_switch (uint32), target_pressure (float32, tolerance=0.02)
 *                capabilities: ["pump_switch", "set_pressure"], pairedAckCmdHex: "8101"
 *      - 0x8101 (ack,      2槽=8B,  FrameLen=22B): exec_code (uint32, 1=成功, 0=拒绝, >=2=硬件错误), applied_pressure (float32)
 *   2. 旧版 10+4N (tpl-10n-legacy, AA55..55AA, CRC16-MODBUS LE):
 *      - 0x0002 (uplink,   4槽=16B, FrameLen=26B): temperature, pressure, voltage, pump_running (无 alarm_code, 无 GPS)
 *      - 0x0003 (uplink,   1槽=4B,  FrameLen=14B): pump_running (仅状态上报，不污染其他指标)
 *      - 0x0102 (downlink, 1槽=4B,  FrameLen=14B): pump_switch (uint32) — capabilities: ["pump_switch"] (不支持设压!)
 *   3. 严格安全拆帧：
 *      - 按终端绑定 template_id / protocol_version 优先匹配 + 严格校验命令字期望槽位数（移除 fallbackSlots 借槽位隐患）
 *      - 拒绝 NaN / ±Infinity 畸形浮点数并记为 invalid_float_nan_inf 异常滑动恢复
 *      - 半帧组装截止超时 frameAssemblyTimeoutMs (默认 500ms)：合法帧长(如 502B)残帧超时立即记录 incomplete_frame_timeout 并向右滑动 1 字节恢复后续正常帧
 */

import crypto from 'node:crypto';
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

// ============================================================================
// V2.0 PBKDF2-SHA256 密码哈希与常量时间校验 (与 Go stdlib / PostgreSQL 种子 100% 互通)
// 格式: pbkdf2_sha256$120000$<salt_hex>$<dk_32byte_hex>
// ============================================================================
export function hashPasswordPbkdf2(password, saltHex = crypto.randomBytes(16).toString('hex'), iterations = 120000) {
  const saltBuf = Buffer.from(saltHex, 'hex');
  const dk = crypto.pbkdf2Sync(String(password), saltBuf, iterations, 32, 'sha256');
  return `pbkdf2_sha256$${iterations}$${saltBuf.toString('hex')}$${dk.toString('hex')}`;
}

export function verifyPasswordPbkdf2(password, storedHash) {
  if (typeof storedHash !== 'string' || !storedHash.startsWith('pbkdf2_sha256$')) return false;
  const parts = storedHash.split('$');
  if (parts.length !== 4) return false;
  const iterations = Number(parts[1]);
  const saltHex = parts[2];
  const expectedHex = parts[3];
  if (!Number.isInteger(iterations) || iterations < 1000 || !saltHex || !expectedHex) return false;
  try {
    const saltBuf = Buffer.from(saltHex, 'hex');
    const expectedBuf = Buffer.from(expectedHex, 'hex');
    if (expectedBuf.length !== 32) return false;
    const actualBuf = crypto.pbkdf2Sync(String(password), saltBuf, iterations, 32, 'sha256');
    return crypto.timingSafeEqual(actualBuf, expectedBuf);
  } catch {
    return false;
  }
}

/**
 * 16-bit 校验算法（覆盖帧头至数据末尾 Header..Data-end）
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
 */
export function ddmmToDecimal(val) {
  const num = Number(val);
  if (!Number.isFinite(num)) return null;
  const sign = num < 0 ? -1 : 1;
  const abs = Math.abs(num);
  const deg = Math.floor(abs / 100);
  const min = abs - deg * 100;
  return sign * (deg + min / 60);
}

export function decimalToDdmm(degVal) {
  const num = Number(degVal);
  if (!Number.isFinite(num)) return null;
  const sign = num < 0 ? -1 : 1;
  const abs = Math.abs(num);
  const deg = Math.floor(abs);
  const min = (abs - deg) * 60;
  return sign * (deg * 100 + min);
}

// GCJ-02 / BD-09 -> WGS-84 坐标系对齐（空值严格返回 null，绝不伪造 0.0 或示例坐标！）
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
  if (lon === null || lon === undefined || lat === null || lat === undefined) return null;
  const sys = String(coordSystem || 'WGS84').toUpperCase();
  let gLon = Number(lon);
  let gLat = Number(lat);
  if (!Number.isFinite(gLon) || !Number.isFinite(gLat)) return null;
  if (Math.abs(gLon) > 180 || Math.abs(gLat) > 90) return null;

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
  slots = [],
}) {
  const is14 = versionType === '14+4N';
  const little = endianness !== 'big';
  const n = slots.length;
  if (n > 124) {
    throw new RangeError(`Slot count N=${n} exceeds maximum 124 (max FrameLen=512B)`);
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
 * V2.0 黄金统一双协议模板（Go registry.go / PG 04_seed_demo.sql / Node simulator / Web Portal / README 1:1 完全同构）
 */
export function createDefaultProtocolTemplates() {
  return [
    {
      id: 'tpl-14n-default',
      name: '新版 14+4N 标准测控与同号回执协议',
      versionType: '14+4N',
      specStatus: 'pending_board_lock',
      specStatusLabel: '待与真机板端最终锁定',
      headerHex: 'AA55',
      tailHex: '55AA',
      endianness: 'little',
      checksumAlgo: 'CRC16-MODBUS',
      isActive: true,
      commands: [
        {
          cmdHex: '0001',
          name: '综合遥测含经纬度周期上报 (8槽位 46B)',
          direction: 'uplink',
          expectedSlots: 8,
          slotCount: 8,
          slots: [
            { slotIndex: 0, fieldKey: 'temperature', label: '出水温度', dataType: 'float32', scale: 1, offset: 0, unit: '°C', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'pressure', label: '管网压力', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 2, fieldKey: 'flow_rate', label: '瞬时流量', dataType: 'float32', scale: 1, offset: 0, unit: 'm³/h', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 3, fieldKey: 'voltage', label: '供电电压', dataType: 'float32', scale: 1, offset: 0, unit: 'V', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 4, fieldKey: 'pump_running', label: '主泵运行状态', dataType: 'uint32', scale: 1, offset: 0, unit: '0/1', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 5, fieldKey: 'alarm_code', label: '告警状态码', dataType: 'uint32', scale: 1, offset: 0, unit: '0=正常', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 6, fieldKey: 'lon', label: '终端WGS84经度', dataType: 'float32', scale: 1, offset: 0, unit: '°E', gpsRole: 'lon', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 7, fieldKey: 'lat', label: '终端WGS84纬度', dataType: 'float32', scale: 1, offset: 0, unit: '°N', gpsRole: 'lat', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
        {
          cmdHex: '0101',
          name: '远程启停与目标压力控制下发 (2槽位 22B)',
          direction: 'downlink',
          pairedAckCmdHex: '8101',
          pairedCmdHex: '0x8101',
          capabilities: ['pump_switch', 'set_pressure'],
          expectedSlots: 2,
          slotCount: 2,
          slots: [
            {
              slotIndex: 0,
              fieldKey: 'pump_switch',
              label: '主泵启停指令',
              dataType: 'uint32',
              scale: 1,
              offset: 0,
              unit: '0停/1启',
              controlWidget: 'switch',
              controlKind: 'switch',
              min: 0,
              max: 1,
              enumLabels: { '0': '停机', '1': '启动' },
              gpsRole: 'none',
              gpsFormat: 'float_deg',
              coordSystem: 'WGS84',
            },
            {
              slotIndex: 1,
              fieldKey: 'target_pressure',
              label: '目标稳压设定',
              dataType: 'float32',
              scale: 1,
              offset: 0,
              unit: 'MPa',
              controlWidget: 'number',
              controlKind: 'number',
              min: 0.05,
              max: 2.5,
              tolerance: 0.02,
              gpsRole: 'none',
              gpsFormat: 'float_deg',
              coordSystem: 'WGS84',
            },
          ],
        },
        {
          cmdHex: '8101',
          name: '控制执行同号回执 (配对 0x0101, 2槽位 22B)',
          direction: 'ack',
          pairedDownlinkCmdHex: '0101',
          pairedCmdHex: '0x0101',
          expectedSlots: 2,
          slotCount: 2,
          slots: [
            { slotIndex: 0, fieldKey: 'exec_code', label: '执行结果码 (1=成功,0=拒绝,>=2=故障)', dataType: 'uint32', scale: 1, offset: 0, unit: '1=成功', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'applied_pressure', label: '实际生效压力回读值', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', tolerance: 0.02, gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
      ],
    },
    {
      id: 'tpl-10n-legacy',
      name: '旧版 10+4N 存量终端兼容协议',
      versionType: '10+4N',
      specStatus: 'pending_board_lock',
      specStatusLabel: '待与真机板端最终锁定',
      headerHex: 'AA55',
      tailHex: '55AA',
      endianness: 'little',
      checksumAlgo: 'CRC16-MODBUS',
      isActive: true,
      commands: [
        {
          cmdHex: '0002',
          name: '存量设备四遥上报 (4槽位 26B, 无告警码/无GPS)',
          direction: 'uplink',
          expectedSlots: 4,
          slotCount: 4,
          slots: [
            { slotIndex: 0, fieldKey: 'temperature', label: '腔体温度', dataType: 'float32', scale: 1, offset: 0, unit: '°C', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 1, fieldKey: 'pressure', label: '出口压力', dataType: 'float32', scale: 1, offset: 0, unit: 'MPa', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 2, fieldKey: 'voltage', label: '供电电压', dataType: 'float32', scale: 1, offset: 0, unit: 'V', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
            { slotIndex: 3, fieldKey: 'pump_running', label: '水泵状态回读', dataType: 'uint32', scale: 1, offset: 0, unit: '0/1', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
        {
          cmdHex: '0003',
          name: '存量设备单状态上报 (1槽位 14B, 仅水泵状态)',
          direction: 'uplink',
          expectedSlots: 1,
          slotCount: 1,
          slots: [
            { slotIndex: 0, fieldKey: 'pump_running', label: '水泵运行状态', dataType: 'uint32', scale: 1, offset: 0, unit: '0/1', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          ],
        },
        {
          cmdHex: '0102',
          name: '存量设备继电器启停控制 (1槽位 14B, 仅支持启停/不支持设压)',
          direction: 'downlink',
          capabilities: ['pump_switch'],
          expectedSlots: 1,
          slotCount: 1,
          slots: [
            {
              slotIndex: 0,
              fieldKey: 'pump_switch',
              label: '水泵启停开关',
              dataType: 'uint32',
              scale: 1,
              offset: 0,
              unit: '0停/1启',
              controlWidget: 'switch',
              controlKind: 'switch',
              min: 0,
              max: 1,
              enumLabels: { '0': '停机', '1': '启动' },
              gpsRole: 'none',
              gpsFormat: 'float_deg',
              coordSystem: 'WGS84',
            },
          ],
        },
      ],
    },
  ];
}

function getCommandSlots(cmdDef) {
  return cmdDef?.slots || cmdDef?.fields || [];
}

export function normalizeCommandDirection(dir, cmdNum = 0, isReceipt = false, isControl = false) {
  const s = String(dir || '').trim().toLowerCase();
  if (s === 'ack' || s === 'receipt' || isReceipt) return 'ack';
  if (s === 'down' || s === 'downlink' || s === 'control' || isControl) return 'downlink';
  if (s === 'up' || s === 'uplink' || s === 'telemetry') return 'uplink';
  return cmdNum >= 0x8000 ? 'ack' : 'uplink';
}

/**
 * 解析单帧已通过结构与 CRC 校验的报文（若含 NaN/±Inf 浮点或槽位数失配则返回 { anomaly }）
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
  const cmdSlots = getCommandSlots(cmdDef);

  // #11 修复：严格校验已定义命令的期望槽位数，彻底废除借用其他命令槽位的 fallbackSlots！
  if (cmdDef) {
    const expectedSlots = Number(cmdDef.expectedSlots ?? cmdDef.slotCount ?? cmdDef.expectedN ?? cmdSlots.length);
    if (Number.isFinite(expectedSlots) && nSlots !== expectedSlots) {
      return {
        errorAnomaly: {
          offset: streamOffset,
          reason: 'slot_count_mismatch',
          frameLen,
          message: `偏移 ${streamOffset}B 命令 0x${cmdHex} 实际槽位数 ${nSlots} ≠ 模板期望 ${expectedSlots}，拒绝错位解析并滑动 1 字节`,
          rawHex: bufferToHex(frameBuf),
        },
      };
    }
  }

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
    meaning: `0x${cmdHex}${cmdDef ? ' · ' + cmdDef.name : ' · 未注册自定义命令'}`,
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
    // 若命令未在模板中注册，仅以中立 slot_0..slot_k 暴露原始值，绝不借用 0x0001 的业务列名！
    const slotDef = cmdDef
      ? cmdSlots[i]
      : {
          slotIndex: i,
          fieldKey: `slot_${i}`,
          label: `未命名槽位 #${i}`,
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
    else {
      rawVal = readF32(pos);
      // Addendum 修复：拒绝 IEEE-754 NaN / ±Infinity 污染数据库与前端图表
      if (!Number.isFinite(rawVal)) {
        return {
          errorAnomaly: {
            offset: streamOffset,
            reason: 'invalid_float_nan_inf',
            frameLen,
            message: `偏移 ${streamOffset}B 槽位[${i}] 含非法浮点值 (NaN/Inf: ${bufferToHex(slotBytes)})，记异常并滑动 1 字节`,
            rawHex: bufferToHex(frameBuf),
          },
        };
      }
    }

    const scale = Number(slotDef.scale ?? 1);
    const off = Number(slotDef.offset ?? 0);
    let engVal = rawVal * scale + off;

    const fieldKey = slotDef.fieldKey || slotDef.field_key || slotDef.key || `slot_${i}`;
    const gpsRole =
      slotDef.gpsRole ||
      slotDef.gps_role ||
      (fieldKey === 'lon' ? 'lon' : fieldKey === 'lat' ? 'lat' : 'none');
    const gpsFmt = slotDef.gpsFormat || slotDef.gps_format || 'float_deg';

    if ((gpsRole === 'lon' || gpsRole === 'lat') && gpsFmt === 'ddmm') {
      engVal = ddmmToDecimal(engVal);
      if (engVal === null) {
        return {
          errorAnomaly: {
            offset: streamOffset,
            reason: 'invalid_gps_coord',
            frameLen,
            message: `偏移 ${streamOffset}B GPS 度分格式非法`,
            rawHex: bufferToHex(frameBuf),
          },
        };
      }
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
      label: slotDef.label || slotDef.name || fieldKey,
      dataType: dt,
      rawHex: bufferToHex(slotBytes),
      value: displayVal,
      unit: slotDef.unit || '',
      gpsRole,
      gpsFormat: gpsFmt,
    });

    segments.push({
      name: `槽位[${i}] ${slotDef.label || slotDef.name || fieldKey}`,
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

  const direction = normalizeCommandDirection(cmdDef?.direction, cmdNum, Boolean(cmdDef?.isReceipt), Boolean(cmdDef?.isControl));

  return {
    frame: {
      protocolVersion: is14 ? '14+4N' : '10+4N',
      templateId: tpl.id,
      streamOffset,
      frameLen,
      deviceAddr: deviceAddrHex,
      deviceAddrRaw: cleanHex(deviceAddrHex),
      deviceAddrNum,
      cmdHex: '0x' + cmdHex,
      cmdCode: cmdHex,
      cmdName: cmdDef?.name || '未注册自定义命令',
      knownCommand: Boolean(cmdDef),
      direction,
      pairedAckCmdHex: cmdDef?.pairedAckCmdHex || (direction === 'downlink' ? cmdDef?.pairedCmdHex : null) || null,
      pairedDownlinkCmdHex: cmdDef?.pairedDownlinkCmdHex || (direction === 'ack' ? cmdDef?.pairedCmdHex : null) || null,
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
    },
  };
}

/**
 * V2.0 有状态字节流拆帧器（含终端绑定模板优先路由 + 半帧截止超时 incomplete_frame_timeout 1字节滑动恢复）
 */
export class ProtocolStreamAssembler {
  constructor(templates = createDefaultProtocolTemplates(), options = {}) {
    this.setTemplates(templates);
    this.resolveDeviceBinding = typeof options.resolveDeviceBinding === 'function' ? options.resolveDeviceBinding : null;
    this.frameAssemblyTimeoutMs = Math.max(50, Number(options.frameAssemblyTimeoutMs ?? 500));
    this.buffer = Buffer.alloc(0);
    this.totalStreamOffset = 0;
    this.partialStallSinceMs = null;
    this.partialExpectedLen = null;
  }

  setTemplates(templates) {
    const list = Array.isArray(templates) && templates.length > 0 ? templates : createDefaultProtocolTemplates();
    this.templates = list;
    this.tplById = new Map(list.map((t) => [t.id, t]));
    this.activeTpls14 = list.filter((t) => (t.versionType || t.version_type || '14+4N') === '14+4N' && t.isActive !== false);
    this.activeTpls10 = list.filter((t) => (t.versionType || t.version_type) === '10+4N' && t.isActive !== false);
    this.tpl14 = this.activeTpls14[0] || list[0];
    this.tpl10 = this.activeTpls10[0] || null;
  }

  /**
   * 周期性超时扫描：当合法帧长残帧（如声明 FrameLen=502B 但中断未发完）驻留超过 frameAssemblyTimeoutMs 时，
   * 立即记 incomplete_frame_timeout 异常并向右滑动 1 字节恢复后续正常帧！
   */
  sweepExpired(nowMs = Date.now()) {
    if (
      this.buffer.length === 0 ||
      this.partialStallSinceMs === null ||
      nowMs - this.partialStallSinceMs < this.frameAssemblyTimeoutMs
    ) {
      return { frames: [], anomalies: [], bufferedBytes: this.buffer.length };
    }

    const snapEnd = Math.min(this.buffer.length, 24);
    const timeoutAnomaly = {
      offset: this.totalStreamOffset,
      reason: 'incomplete_frame_timeout',
      frameLen: this.partialExpectedLen ?? this.buffer.length,
      message: `偏移 ${this.totalStreamOffset}B 半帧等待超过 ${this.frameAssemblyTimeoutMs}ms 仍未收齐（声明长度=${this.partialExpectedLen ?? '?'}B，实收=${this.buffer.length}B），向右滑动 1 字节重同步`,
      rawHex: bufferToHex(this.buffer.subarray(0, snapEnd)),
    };

    // 向右滑动 1 字节丢弃超时残帧伪帧头，并立即重扫缓冲区内后续已到达的完整正常帧
    this.buffer = Buffer.from(this.buffer.subarray(1));
    this.totalStreamOffset += 1;
    this.partialStallSinceMs = null;
    this.partialExpectedLen = null;

    const next = this.push(Buffer.alloc(0), { flush: false, nowMs });
    return {
      frames: next.frames,
      anomalies: [timeoutAnomaly, ...next.anomalies],
      bufferedBytes: next.bufferedBytes,
    };
  }

  /**
   * V2.0.1 多候选 10+4N 评估：当 0x002E(=46B) 等存量地址与 14+4N 合法帧长重合时，
   * 仅返回评估结果而不提前滑动游标，交由主循环同时对照 14+4N 候选决定，杜绝 0x002E 误切！
   */
  _eval10NCandidate(cursor, rem, tpl10) {
    if (!tpl10) return { status: 'not_applicable' };
    const little10 = (tpl10.endianness || 'little') !== 'big';
    if (rem < 6) {
      return { status: 'need_more', expectedLen: 10, boundMatch: false };
    }
    const addr10U16 = little10 ? this.buffer.readUInt16LE(cursor + 2) : this.buffer.readUInt16BE(cursor + 2);
    const addr10Hex = normalizeDeviceAddr(addr10U16);
    const binding = this.resolveDeviceBinding ? this.resolveDeviceBinding(addr10Hex) : null;
    if (binding && binding.protocolVersion === '14+4N') {
      return { status: 'not_applicable' };
    }

    const boundMatch = binding?.protocolVersion === '10+4N';
    const boundTpl =
      binding?.templateId && (this.tplById.get(binding.templateId)?.versionType || this.tplById.get(binding.templateId)?.version_type) === '10+4N'
        ? this.tplById.get(binding.templateId)
        : null;
    const candidateTpls = boundTpl ? [boundTpl] : this.activeTpls10.length > 0 ? this.activeTpls10 : [tpl10];

    let bestNeedMore = null;
    let firstInvalid = null;

    for (const activeTpl of candidateTpls) {
      const aLittle = (activeTpl.endianness || 'little') !== 'big';
      const aAlgo = activeTpl.checksumAlgo || activeTpl.checksum_algo || 'CRC16-MODBUS';
      const aTail = hexToBuffer((activeTpl.tailHex || activeTpl.tail_hex || '55AA').padEnd(4, '0'));
      const cmd10Val = aLittle ? this.buffer.readUInt16LE(cursor + 4) : this.buffer.readUInt16BE(cursor + 4);
      const cmd10Hex = cmd10Val.toString(16).padStart(4, '0').toUpperCase();
      const cmd10Def = (activeTpl.commands || []).find((c) => cleanHex(c.cmdHex || c.cmd_hex) === cmd10Hex);
      if (!cmd10Def) continue;

      const cmdSlots = getCommandSlots(cmd10Def);
      const expectedN = Number(cmd10Def.expectedSlots ?? cmd10Def.slotCount ?? cmd10Def.expectedN ?? cmdSlots.length);
      const len10 = 10 + expectedN * 4;

      if (rem < len10) {
        if (!bestNeedMore || len10 < bestNeedMore.expectedLen) {
          bestNeedMore = { status: 'need_more', expectedLen: len10, boundMatch };
        }
        continue;
      }

      const candidate10 = this.buffer.subarray(cursor, cursor + len10);
      if (candidate10[len10 - 2] !== aTail[0] || candidate10[len10 - 1] !== aTail[1]) {
        if (!firstInvalid) {
          firstInvalid = {
            status: 'invalid',
            boundMatch,
            anomaly: {
              offset: this.totalStreamOffset + cursor,
              reason: 'tail_mismatch',
              frameLen: len10,
              message: `偏移 ${this.totalStreamOffset + cursor}B 10+4N 帧尾不符，向右滑动 1 字节`,
              rawHex: bufferToHex(candidate10),
            },
          };
        }
        continue;
      }

      const actualCrc10 = aLittle ? candidate10.readUInt16LE(len10 - 4) : candidate10.readUInt16BE(len10 - 4);
      const expectedCrc10 = computeChecksum16(candidate10.subarray(0, len10 - 4), aAlgo);
      if (actualCrc10 !== expectedCrc10) {
        if (!firstInvalid) {
          firstInvalid = {
            status: 'invalid',
            boundMatch,
            anomaly: {
              offset: this.totalStreamOffset + cursor,
              reason: 'crc_mismatch',
              frameLen: len10,
              message: `偏移 ${this.totalStreamOffset + cursor}B 10+4N CRC 校验失败，向右滑动 1 字节`,
              rawHex: bufferToHex(candidate10),
            },
          };
        }
        continue;
      }

      const parsed = parseValidatedFrame(
        Buffer.from(candidate10),
        this.totalStreamOffset + cursor,
        activeTpl,
        false,
        aLittle,
        aAlgo,
        expectedCrc10,
        actualCrc10
      );
      if (parsed.errorAnomaly) {
        if (!firstInvalid) {
          firstInvalid = { status: 'invalid', boundMatch, anomaly: parsed.errorAnomaly };
        }
        continue;
      }
      return { status: 'valid', frame: parsed.frame, consumed: len10, boundMatch };
    }

    if (bestNeedMore) return bestNeedMore;
    if (firstInvalid) return firstInvalid;
    return { status: 'not_applicable' };
  }

  /**
   * V2.0.1 多候选 14+4N 评估：按 FrameLen、设备绑定模板、尾字节、CRC16 与槽位一致性进行独立校验。
   */
  _eval14NCandidate(cursor, rem, tpl14) {
    if (!tpl14) return { status: 'not_applicable' };
    const little14 = (tpl14.endianness || 'little') !== 'big';
    const algo14 = tpl14.checksumAlgo || tpl14.checksum_algo || 'CRC16-MODBUS';
    const tail14 = hexToBuffer((tpl14.tailHex || tpl14.tail_hex || '55AA').padEnd(4, '0'));

    if (rem < 4) {
      return { status: 'need_more', expectedLen: 14, boundMatch: false };
    }

    const frameLen = little14 ? this.buffer.readUInt16LE(cursor + 2) : this.buffer.readUInt16BE(cursor + 2);
    if (frameLen < 14 || frameLen > 512 || (frameLen - 14) % 4 !== 0) {
      const snapEnd = Math.min(this.buffer.length, cursor + 14);
      return {
        status: 'invalid',
        boundMatch: false,
        anomaly: {
          offset: this.totalStreamOffset + cursor,
          reason: 'bad_length',
          frameLen,
          message: `偏移 ${this.totalStreamOffset + cursor}B 非法帧长 FrameLen=${frameLen}（须满足 14≤L≤512 且 (L-14)%4==0），滑动 1 字节重同步`,
          rawHex: bufferToHex(this.buffer.subarray(cursor, snapEnd)),
        },
      };
    }

    let binding = null;
    if (rem >= 6) {
      const addrU16 = little14 ? this.buffer.readUInt16LE(cursor + 4) : this.buffer.readUInt16BE(cursor + 4);
      const addrHex = normalizeDeviceAddr(addrU16);
      binding = this.resolveDeviceBinding ? this.resolveDeviceBinding(addrHex) : null;
      if (binding && binding.protocolVersion === '10+4N') {
        return { status: 'not_applicable' };
      }
    }

    const boundMatch = binding?.protocolVersion === '14+4N';
    if (rem < frameLen) {
      return { status: 'need_more', expectedLen: frameLen, boundMatch };
    }

    const frameBuf = this.buffer.subarray(cursor, cursor + frameLen);
    const boundTpl =
      binding?.templateId && (this.tplById.get(binding.templateId)?.versionType || this.tplById.get(binding.templateId)?.version_type) === '14+4N'
        ? this.tplById.get(binding.templateId)
        : null;

    const candidateTpls = [];
    if (boundTpl) {
      candidateTpls.push(boundTpl);
    } else {
      candidateTpls.push(tpl14);
      for (const extra of this.activeTpls14) {
        if (extra.id !== tpl14.id) candidateTpls.push(extra);
      }
    }

    let firstInvalid = null;
    for (const activeTpl of candidateTpls) {
      const activeLittle = (activeTpl.endianness || 'little') !== 'big';
      const activeAlgo = activeTpl.checksumAlgo || activeTpl.checksum_algo || algo14;
      const activeTail = hexToBuffer((activeTpl.tailHex || activeTpl.tail_hex || '55AA').padEnd(4, '0'));
      if (frameBuf[frameLen - 2] !== activeTail[0] || frameBuf[frameLen - 1] !== activeTail[1]) {
        if (!firstInvalid) {
          firstInvalid = {
            status: 'invalid',
            boundMatch,
            anomaly: {
              offset: this.totalStreamOffset + cursor,
              reason: 'tail_mismatch',
              frameLen,
              message: `偏移 ${this.totalStreamOffset + cursor}B 帧尾不符，滑动 1 字节重同步`,
              rawHex: bufferToHex(frameBuf),
            },
          };
        }
        continue;
      }

      const actualCrc = activeLittle ? frameBuf.readUInt16LE(frameLen - 4) : frameBuf.readUInt16BE(frameLen - 4);
      const expectedCrc = computeChecksum16(frameBuf.subarray(0, frameLen - 4), activeAlgo);
      if (actualCrc !== expectedCrc) {
        if (!firstInvalid) {
          firstInvalid = {
            status: 'invalid',
            boundMatch,
            anomaly: {
              offset: this.totalStreamOffset + cursor,
              reason: 'crc_mismatch',
              frameLen,
              message: `偏移 ${this.totalStreamOffset + cursor}B 校验失败：收到 0x${actualCrc.toString(16).padStart(4, '0').toUpperCase()} ≠ 期望 0x${expectedCrc.toString(16).padStart(4, '0').toUpperCase()} (${activeAlgo})，滑动 1 字节重同步`,
              rawHex: bufferToHex(frameBuf),
              actualCrcHex: actualCrc.toString(16).padStart(4, '0').toUpperCase(),
              expectedCrcHex: expectedCrc.toString(16).padStart(4, '0').toUpperCase(),
            },
          };
        }
        continue;
      }

      const parsed = parseValidatedFrame(
        Buffer.from(frameBuf),
        this.totalStreamOffset + cursor,
        activeTpl,
        true,
        activeLittle,
        activeAlgo,
        expectedCrc,
        actualCrc
      );
      if (parsed.errorAnomaly) {
        if (!firstInvalid) {
          firstInvalid = { status: 'invalid', boundMatch, anomaly: parsed.errorAnomaly };
        }
        continue;
      }

      // 若未显式绑定且当前模板不认识该命令字，尝试后续自定义模板；否则直接采纳
      if (!boundTpl && !parsed.frame.knownCommand && candidateTpls.length > 1) {
        const better = candidateTpls.slice(1).find((t) =>
          (t.commands || []).some((c) => cleanHex(c.cmdHex || c.cmd_hex) === parsed.frame.cmdCode)
        );
        if (better) continue;
      }
      return { status: 'valid', frame: parsed.frame, consumed: frameLen, boundMatch };
    }

    return (
      firstInvalid || {
        status: 'invalid',
        boundMatch,
        anomaly: {
          offset: this.totalStreamOffset + cursor,
          reason: 'tail_mismatch',
          frameLen,
          message: `偏移 ${this.totalStreamOffset + cursor}B 帧尾/校验不符，滑动 1 字节重同步`,
          rawHex: bufferToHex(frameBuf),
        },
      }
    );
  }

  push(chunk, { flush = false, nowMs = Date.now() } = {}) {
    const preExpiredAnomalies = [];
    // 新分片抵达时，若此前残帧已超过组装截止时间，先执行 1 字节超时滑动解锁
    if (
      this.buffer.length > 0 &&
      this.partialStallSinceMs !== null &&
      nowMs - this.partialStallSinceMs >= this.frameAssemblyTimeoutMs
    ) {
      const snapEnd = Math.min(this.buffer.length, 24);
      preExpiredAnomalies.push({
        offset: this.totalStreamOffset,
        reason: 'incomplete_frame_timeout',
        frameLen: this.partialExpectedLen ?? this.buffer.length,
        message: `偏移 ${this.totalStreamOffset}B 半帧等待超时 (>${this.frameAssemblyTimeoutMs}ms)，滑动 1 字节恢复后续帧`,
        rawHex: bufferToHex(this.buffer.subarray(0, snapEnd)),
      });
      this.buffer = Buffer.from(this.buffer.subarray(1));
      this.totalStreamOffset += 1;
      this.partialStallSinceMs = null;
      this.partialExpectedLen = null;
    }

    const inBuf = Buffer.isBuffer(chunk) ? chunk : hexToBuffer(String(chunk || ''));
    if (inBuf.length > 0) {
      this.buffer = this.buffer.length === 0 ? Buffer.from(inBuf) : Buffer.concat([this.buffer, inBuf]);
    }

    const frames = [];
    const anomalies = [...preExpiredAnomalies];
    let cursor = 0;
    let stalledExpectedLen = null;

    const tpl14 = this.tpl14;
    const isPrimary14 = (tpl14.versionType || tpl14.version_type || '14+4N') === '14+4N';
    const hdr14 = hexToBuffer((tpl14.headerHex || tpl14.header_hex || 'AA55').padEnd(4, '0'));

    const tpl10 = this.tpl10 || (!isPrimary14 ? tpl14 : null);
    const hdr10 = tpl10 ? hexToBuffer((tpl10.headerHex || tpl10.header_hex || 'AA55').padEnd(4, '0')) : null;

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
        } else {
          stalledExpectedLen = 2;
        }
        break;
      }

      const b0 = this.buffer[cursor];
      const b1 = this.buffer[cursor + 1];
      const match14Hdr = isPrimary14 && b0 === hdr14[0] && b1 === hdr14[1];
      const match10Hdr = Boolean(tpl10 && b0 === hdr10[0] && b1 === hdr10[1]);

      if (!match14Hdr && !match10Hdr) {
        cursor += 1;
        continue;
      }

      // V2.0.1 双候选并行评估 (10+4N vs 14+4N)：彻底消除 0x002E(=46B) 帧长/地址碰撞误切！
      const c10 = match10Hdr ? this._eval10NCandidate(cursor, rem, tpl10) : { status: 'not_applicable' };
      const c14 = match14Hdr ? this._eval14NCandidate(cursor, rem, tpl14) : { status: 'not_applicable' };

      // 1. 两个候选均有效时，优先绑定匹配者（同级优先 14+4N）
      if (c10.status === 'valid' && c14.status === 'valid') {
        const chosen = c10.boundMatch && !c14.boundMatch ? c10 : c14;
        frames.push(chosen.frame);
        cursor += chosen.consumed;
        continue;
      }
      // 2. 单方有效时立即采纳（例如 26B 的 0x002E 10+4N 帧 CRC 通过，不因 14+4N 46B 缺字节而阻塞！）
      if (c14.status === 'valid') {
        frames.push(c14.frame);
        cursor += c14.consumed;
        continue;
      }
      if (c10.status === 'valid') {
        frames.push(c10.frame);
        cursor += c10.consumed;
        continue;
      }

      // 3. 任一候选处于合理半帧等待状态（例如 46B 14+4N 帧分片到达 26B 时 10+4N 失败但 14+4N 仍在等剩余 20B）
      const need14 = c14.status === 'need_more';
      const need10 = c10.status === 'need_more';
      if (need14 || need10) {
        const expLen =
          need14 && need10
            ? Math.min(c14.expectedLen, c10.expectedLen)
            : need14
              ? c14.expectedLen
              : c10.expectedLen;
        if (flush) {
          // 一次性预览/UDP 数据报模式下，若某候选明确失败而另一候选缺字节，优先给出清晰异常并滑动或终止
          anomalies.push({
            offset: this.totalStreamOffset + cursor,
            reason: 'incomplete_half_frame',
            frameLen: expLen,
            message: `偏移 ${this.totalStreamOffset + cursor}B 声明帧长 ${expLen}B，当前仅收到 ${rem}B`,
            rawHex: bufferToHex(this.buffer.subarray(cursor)),
          });
          cursor = this.buffer.length;
        } else {
          stalledExpectedLen = expLen;
        }
        break;
      }

      // 4. 双方均非有效且无需继续等待：记录最佳异常诊断并向右滑动 1 字节重同步！
      let chosenAnomaly = null;
      if (c10.status === 'invalid' && c10.boundMatch && c14.status !== 'invalid') {
        chosenAnomaly = c10.anomaly;
      } else if (c14.status === 'invalid') {
        chosenAnomaly = c14.anomaly;
      } else if (c10.status === 'invalid') {
        chosenAnomaly = c10.anomaly;
      } else {
        chosenAnomaly = {
          offset: this.totalStreamOffset + cursor,
          reason: 'unknown_cmd_or_format',
          message: `偏移 ${this.totalStreamOffset + cursor}B 未命中有效协议帧，滑动 1 字节`,
          rawHex: bufferToHex(this.buffer.subarray(cursor, Math.min(this.buffer.length, cursor + 10))),
        };
      }
      anomalies.push(chosenAnomaly);
      cursor += 1;
    }

    if (cursor > 0) {
      this.totalStreamOffset += cursor;
      this.buffer = Buffer.from(this.buffer.subarray(cursor));
      this.partialStallSinceMs = null;
      this.partialExpectedLen = null;
    }

    if (this.buffer.length > 0 && stalledExpectedLen !== null) {
      if (this.partialStallSinceMs === null) {
        this.partialStallSinceMs = nowMs;
      }
      this.partialExpectedLen = stalledExpectedLen;
    } else if (this.buffer.length === 0) {
      this.partialStallSinceMs = null;
      this.partialExpectedLen = null;
    }

    return { frames, anomalies, bufferedBytes: this.buffer.length };
  }
}

/**
 * 一次性无状态预览解析（供 POST /api/v1/protocols/preview 与 UDP 数据报校验调用）
 */
export function previewHexFrames(rawHexInput, templateOrList, options = {}) {
  const templates = Array.isArray(templateOrList)
    ? templateOrList
    : templateOrList
      ? [templateOrList]
      : createDefaultProtocolTemplates();
  const primaryTpl = templates[0];
  const assembler = new ProtocolStreamAssembler(templates, options);
  const bytes = Buffer.isBuffer(rawHexInput) ? rawHexInput : hexToBuffer(String(rawHexInput || ''));
  const { frames, anomalies } = assembler.push(bytes, { flush: true });
  const primary = frames[0] || null;
  return {
    valid: frames.length > 0 && anomalies.length === 0,
    hasValidFrame: frames.length > 0,
    recoveredAfterSliding: frames.length > 0 && anomalies.length > 0,
    specStatus: primaryTpl.specStatus || 'pending_board_lock',
    versionType: primary?.protocolVersion || primaryTpl.versionType || primaryTpl.version_type || '14+4N',
    checksumAlgo: primaryTpl.checksumAlgo || primaryTpl.checksum_algo || 'CRC16-MODBUS',
    totalBytes: bytes.length,
    frames,
    anomalies,
    primary,
  };
}

/**
 * V2.0 黄金统一标准十六进制联调样例（与 Go 网关、PG16 种子、前端联调台及 README 100% 字节级一致）
 */
export function getCanonicalV20Samples() {
  // 1. 新版 14+4N 定时上报（8 槽位 = 32B 数据，总长 46B）：温度/压力/流量/电压/主泵/告警码/WGS84经纬度
  const uplinkWithGps = encodeFrame({
    versionType: '14+4N',
    deviceAddr: 0x0101,
    cmd: 0x0001,
    seqId: 0x0000,
    slots: [
      { type: 'float32', value: 24.6 }, // [0] temperature (°C)
      { type: 'float32', value: 0.42 }, // [1] pressure (MPa)
      { type: 'float32', value: 128.5 }, // [2] flow_rate (m³/h)
      { type: 'float32', value: 380.2 }, // [3] voltage (V)
      { type: 'uint32', value: 1 }, // [4] pump_running (1=运行)
      { type: 'uint32', value: 0 }, // [5] alarm_code (0=正常)
      { type: 'float32', value: 120.1551 }, // [6] lon (°E, WGS-84)
      { type: 'float32', value: 30.2741 }, // [7] lat (°N, WGS-84)
    ],
  });

  // 2. 新版 14+4N 控制下发（2 槽位 = 8B 数据，总长 22B）：非零 SeqID = 42 (0x002A)
  const controlDownlink = encodeFrame({
    versionType: '14+4N',
    deviceAddr: 0x0101,
    cmd: 0x0101,
    seqId: 42,
    slots: [
      { type: 'uint32', value: 1 }, // [0] pump_switch = 1
      { type: 'float32', value: 0.48 }, // [1] target_pressure = 0.48 MPa (tolerance ±0.02)
    ],
  });

  // 3. 新版 14+4N 同号执行成功回执（2 槽位 = 8B 数据，总长 22B）：exec_code=1 且 |0.48-0.48|<=0.02 -> 判定「已生效」
  const executionReceipt = encodeFrame({
    versionType: '14+4N',
    deviceAddr: 0x0101,
    cmd: 0x8101,
    seqId: 42,
    slots: [
      { type: 'uint32', value: 1 }, // [0] exec_code = 1 (成功)
      { type: 'float32', value: 0.48 }, // [1] applied_pressure = 0.48 MPa
    ],
  });

  // 4. 旧版 10+4N 存量终端四遥上报（终端 0x0203，4 槽位 = 16B 数据，总长 26B，无告警码/无GPS）
  const legacy10nUplink = encodeFrame({
    versionType: '10+4N',
    deviceAddr: 0x0203,
    cmd: 0x0002,
    slots: [
      { type: 'float32', value: 27.8 },
      { type: 'float32', value: 0.36 },
      { type: 'float32', value: 24.2 },
      { type: 'uint32', value: 1 },
    ],
  });

  return {
    specStatus: 'pending_board_lock (待与真机板端最终锁定)',
    spec: {
      header: 'AA 55',
      tail: '55 AA',
      endianness: 'little-endian (uint16_le / uint32_le / float32_le)',
      checksum: 'CRC16-MODBUS (poly=0xA001, init=0xFFFF, 覆盖 Header..Data末尾, 小端2字节存放)',
      receiptRule:
        '仅当同一连接会话 sessionID + 同 SeqID + 配对回执 0x8101 + exec_code===1 + |applied_pressure - target_pressure|<=0.02 全部满足时才标「已生效」(applied_confirmed)',
    },
    samples: [
      {
        id: '14n_uplink_gps',
        title: '样例 1：新版 14+4N 综合遥测含经纬度上报 (8槽位, 46B)',
        frameLen: uplinkWithGps.length,
        deviceAddr: '0x0101',
        cmd: '0x0001',
        seqId: '0x0000 (0)',
        hex: bufferToHex(uplinkWithGps),
      },
      {
        id: '14n_control_downlink',
        title: '样例 2：新版 14+4N 远程控制下发 (2槽位, 22B, SeqID=42)',
        frameLen: controlDownlink.length,
        deviceAddr: '0x0101',
        cmd: '0x0101',
        seqId: '0x002A (42)',
        hex: bufferToHex(controlDownlink),
      },
      {
        id: '14n_same_seq_receipt',
        title: '样例 3：新版 14+4N 同号执行回执 (2槽位, 22B, SeqID=42, exec_code=1, applied=0.48)',
        frameLen: executionReceipt.length,
        deviceAddr: '0x0101',
        cmd: '0x8101',
        seqId: '0x002A (42)',
        hex: bufferToHex(executionReceipt),
      },
      {
        id: '10n_legacy_uplink',
        title: '对照样例 4：旧版 10+4N 存量设备四遥上报 (4槽位, 26B, 无告警码/无GPS)',
        frameLen: legacy10nUplink.length,
        deviceAddr: '0x0203',
        cmd: '0x0002',
        seqId: 'N/A',
        hex: bufferToHex(legacy10nUplink),
      },
    ],
  };
}

export const getCanonicalV12Samples = getCanonicalV20Samples;

const isMain = process.argv[1] && path.resolve(process.argv[1]) === path.resolve(__filename);

if (isMain) {
  const report = getCanonicalV20Samples();
  console.log('==============================================================================');
  console.log(` V2.0 黄金统一协议规范 — ${report.specStatus}`);
  console.log('==============================================================================');
  console.log(` 帧头/帧尾 : ${report.spec.header} ... ${report.spec.tail}`);
  console.log(` 字节序    : ${report.spec.endianness}`);
  console.log(` 校验规则  : ${report.spec.checksum}`);
  console.log(` 回执口径  : ${report.spec.receiptRule}`);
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
