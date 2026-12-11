#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V2.0 Golden Spec & Real Session Auth All-in-One Server)
 * simulator/local_all_in_one_dev.mjs
 *
 * 零外部依赖 (Node.js v26 built-in node:http, node:net, node:dgram, node:crypto, node:fs, node:path)
 * 完整对齐 V2.0 全部 20 项复审修复口径：
 *   - 真实 PBKDF2-SHA256 密码登录 (/api/v1/auth/login|logout|me|users) + HttpOnly Cookie / Bearer 会话鉴权
 *     （彻底废除信任客户端 X-User-Account / ?account= / req.IssuedBy / WS switch_account，未登录一律 401，越权一律 403）
 *   - V2.0 黄金协议模板 (14+4N: 0x0001 8槽46B / 0x0101 2槽22B / 0x8101 2槽22B; 10+4N: 0x0002 4槽26B / 0x0003 1槽14B / 0x0102 1槽14B)
 *   - 严格回执核对：同连接会话 sessionID + 同 SeqID + 配对 0x8101 + exec_code===1 + |applied_pressure - target_pressure|<=0.02
 *   - 连接会话纪元隔离 (sessionID)：断线重连立即终止旧会话重试并标 session_disconnected，防止跨重连误动作
 *   - 500ms 半帧组装截止超时 (incomplete_frame_timeout) + 周期性空闲扫描 + 1字节滑动恢复
 *   - 无默认伪造坐标（无 GPS 终端严格保持 lon:null, lat:null）、无缺省借用 metrics（10+4N 缺省列严格存 null）
 *   - 无截断服务端分页 (page/pageSize, ORDER BY recordedAt DESC, id DESC) + 全量流式 CSV 导出（含防公式注入转义）
 *   - record_uid 幂等去重 WAL 缓冲 + wal_quarantine.jsonl 坏行隔离
 */

import http from 'node:http';
import net from 'node:net';
import dgram from 'node:dgram';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  cleanHex,
  bufferToHex,
  normalizeDeviceAddr,
  normalizeCommandDirection,
  encodeFrame,
  createDefaultProtocolTemplates,
  ProtocolStreamAssembler,
  previewHexFrames,
  hashPasswordPbkdf2,
  verifyPasswordPbkdf2,
} from './protocol_codec.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const PROJECT_ROOT = path.resolve(__dirname, '..');

const WS_GUID = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11';
const IDENTIFIER_RE = /^[a-z][a-z0-9_]{1,62}$/;
const PRESSURE_TOLERANCE = 0.02;

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.mjs': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.webp': 'image/webp',
  '.svg': 'image/svg+xml',
  '.ico': 'image/x-icon',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.csv': 'text/csv; charset=utf-8',
};

const RECEIPT_LABELS = {
  applied_confirmed: '已生效',
  verified_readback: '当前值已核对',
  readback_mismatch: '回读值不符',
  exec_failed: '设备执行失败',
  invalid_receipt: '回执格式异常',
  session_disconnected: '连接重连中断',
  unknown_or_timeout: '本次执行未知 / 超时',
  rejected_offline: '离线禁控拒绝',
  pending: '等待回执...',
};

// ============================================================================
// IPv4 CIDR 白名单
// ============================================================================
function ipv4ToUint32(ip) {
  const parts = ip.split('.').map((x) => Number(x));
  if (parts.length !== 4 || parts.some((n) => !Number.isInteger(n) || n < 0 || n > 255)) return null;
  return (((parts[0] << 24) >>> 0) + (parts[1] << 16) + (parts[2] << 8) + parts[3]) >>> 0;
}

function parseCidrList(cidrStr) {
  return String(cidrStr || '127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
    .map((entry) => {
      const [ipPart, bitsStr] = entry.split('/');
      const bits = bitsStr !== undefined ? Number(bitsStr) : 32;
      const base = ipv4ToUint32(ipPart);
      if (base === null || bits < 0 || bits > 32) return null;
      const mask = bits === 0 ? 0 : (~((1 << (32 - bits)) - 1)) >>> 0;
      return { cidr: entry, net: (base & mask) >>> 0, mask };
    })
    .filter(Boolean);
}

function isRemoteIpAllowed(remoteAddress, parsedCidrs) {
  if (!remoteAddress || remoteAddress === '::1' || remoteAddress === 'localhost') return true;
  const cleaned = remoteAddress.startsWith('::ffff:') ? remoteAddress.slice(7) : remoteAddress;
  const ipNum = ipv4ToUint32(cleaned);
  if (ipNum === null) return remoteAddress.startsWith('fe80:') || remoteAddress === '::1';
  if (parsedCidrs.length === 0) return true;
  return parsedCidrs.some((c) => (ipNum & c.mask) >>> 0 === c.net);
}

// ============================================================================
// RFC6455 WebSocket 编解码（含 1MB 消息上限防 DoS）
// ============================================================================
function encodeWsTextFrame(str) {
  const payload = Buffer.from(str, 'utf8');
  const len = payload.length;
  let header;
  if (len < 126) {
    header = Buffer.from([0x81, len]);
  } else if (len < 65536) {
    header = Buffer.alloc(4);
    header[0] = 0x81;
    header[1] = 126;
    header.writeUInt16BE(len, 2);
  } else {
    header = Buffer.alloc(10);
    header[0] = 0x81;
    header[1] = 127;
    header.writeBigUInt64BE(BigInt(len), 2);
  }
  return Buffer.concat([header, payload]);
}

function encodeWsControlFrame(opcode, payload = Buffer.alloc(0)) {
  const len = Math.min(125, payload.length);
  return Buffer.concat([Buffer.from([0x80 | (opcode & 0x0f), len]), payload.subarray(0, len)]);
}

function encodeWsCloseFrame(statusCode = 4401, reason = '') {
  const reasonBuf = Buffer.from(String(reason || ''), 'utf8').subarray(0, 120);
  const payload = Buffer.alloc(2 + reasonBuf.length);
  payload.writeUInt16BE(statusCode & 0xffff, 0);
  reasonBuf.copy(payload, 2);
  return encodeWsControlFrame(0x08, payload);
}

function snakeToCamel(key) {
  return String(key || '').replace(/_([a-z0-9])/g, (_, ch) => ch.toUpperCase());
}

function isTerminalReceiptStatus(status) {
  return Boolean(status && status !== 'pending');
}

function attachWsFrameReader(socket, onClose) {
  let buf = Buffer.alloc(0);
  const MAX_WS_PAYLOAD = 1024 * 1024; // 1MB 上限防内存耗尽
  socket.on('data', (chunk) => {
    buf = buf.length === 0 ? chunk : Buffer.concat([buf, chunk]);
    if (buf.length > MAX_WS_PAYLOAD + 64) {
      socket.destroy();
      onClose();
      return;
    }
    while (buf.length >= 2) {
      const opcode = buf[0] & 0x0f;
      const masked = (buf[1] & 0x80) !== 0;
      let payloadLen = buf[1] & 0x7f;
      let offset = 2;
      if (payloadLen === 126) {
        if (buf.length < 4) return;
        payloadLen = buf.readUInt16BE(2);
        offset = 4;
      } else if (payloadLen === 127) {
        if (buf.length < 10) return;
        payloadLen = Number(buf.readBigUInt64BE(2));
        offset = 10;
      }
      if (payloadLen > MAX_WS_PAYLOAD) {
        socket.destroy();
        onClose();
        return;
      }
      const maskBytes = masked ? 4 : 0;
      if (buf.length < offset + maskBytes + payloadLen) return;
      const mask = masked ? buf.subarray(offset, offset + 4) : null;
      const rawPayload = Buffer.from(buf.subarray(offset + maskBytes, offset + maskBytes + payloadLen));
      if (masked && mask) {
        for (let i = 0; i < rawPayload.length; i++) rawPayload[i] ^= mask[i & 3];
      }
      buf = buf.subarray(offset + maskBytes + payloadLen);

      if (opcode === 0x08) {
        try {
          socket.end(encodeWsControlFrame(0x08));
        } catch {}
        onClose();
        return;
      }
      if (opcode === 0x09) {
        try {
          socket.write(encodeWsControlFrame(0x0a, rawPayload));
        } catch {}
      }
      // #2 修复：彻底移除客户端发送 {"type":"switch_account"} 自提权通道！
    }
  });
}

// ============================================================================
// Cookie 解析与 CSV 公式注入防护
// ============================================================================
function parseCookies(cookieHeader) {
  const out = {};
  if (!cookieHeader) return out;
  for (const part of String(cookieHeader).split(';')) {
    const eq = part.indexOf('=');
    if (eq > 0) {
      out[part.slice(0, eq).trim()] = decodeURIComponent(part.slice(eq + 1).trim());
    }
  }
  return out;
}

function escapeCsvCellSafe(val) {
  if (val === null || val === undefined) return '';
  let s = typeof val === 'object' ? JSON.stringify(val) : String(val);
  // Addendum 修复：对字符串以 =, +, -, @ 开头的单元格前置单引号防 Excel 公式注入（保留纯负数数值本身）
  if (/^[=+\-@]/.test(s) && !(typeof val === 'number' || /^-[0-9]+(\.[0-9]+)?$/.test(s))) {
    s = "'" + s;
  }
  return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
}

// ============================================================================
// 初始化状态（含 PBKDF2 账号、无 GPS 终端样本、零伪造回执）
// ============================================================================
function createInitialState({ terminalCount = 200, walFilePath, walQuarantinePath }) {
  const now = Date.now();

  // V2.0 PBKDF2-SHA256 预置三账号 (iot_users + iot_site_permissions)
  const users = new Map([
    [
      'admin',
      {
        id: 1,
        account: 'admin',
        displayName: '全局系统管理员',
        role: 'global_admin',
        allowedSiteGroup: 'ALL',
        allowedSiteGroups: ['SITE_GROUP_A', 'SITE_GROUP_B'],
        canControl: true,
        canEditNocode: true,
        isActive: true,
        passwordHash: hashPasswordPbkdf2('Admin@2026!', 'a1b2c3d4e5f60718293a4b5c6d7e8f90'),
      },
    ],
    [
      'operator_site_a',
      {
        id: 2,
        account: 'operator_site_a',
        displayName: '一区站点运维专员',
        role: 'site_a_operator',
        allowedSiteGroup: 'SITE_GROUP_A',
        allowedSiteGroups: ['SITE_GROUP_A'],
        canControl: true,
        canEditNocode: false,
        isActive: true,
        passwordHash: hashPasswordPbkdf2('SiteA@2026!', '11223344556677889900aabbccddeeff'),
      },
    ],
    [
      'operator_site_b',
      {
        id: 3,
        account: 'operator_site_b',
        displayName: '二区站点运维专员',
        role: 'site_b_operator',
        allowedSiteGroup: 'SITE_GROUP_B',
        allowedSiteGroups: ['SITE_GROUP_B'],
        canControl: true,
        canEditNocode: false,
        isActive: true,
        passwordHash: hashPasswordPbkdf2('SiteB@2026!', 'ffeeddccbbaa00998877665544332211'),
      },
    ],
  ]);

  const projects = [
    {
      id: 1,
      code: 'PRJ-ZB-01',
      name: '浙北智慧水务一期',
      region: '浙江省湖州/嘉兴片区',
      ownerOrg: '浙北水务集团调度中心',
      remark: '平原河网取水与梯级增压泵站群 (SITE_GROUP_A)',
      createdAt: new Date(now - 86400_000 * 30).toISOString(),
      updatedAt: new Date(now - 3600_000).toISOString(),
    },
    {
      id: 2,
      code: 'PRJ-WN-02',
      name: '皖南山区泵站群',
      region: '安徽省宣城/黄山片区',
      ownerOrg: '皖南山地供水运营公司',
      remark: '高扬程山地加压与调蓄站点群 (SITE_GROUP_B)',
      createdAt: new Date(now - 86400_000 * 25).toISOString(),
      updatedAt: new Date(now - 3600_000).toISOString(),
    },
  ];

  const sites = [
    {
      id: 101,
      projectId: 1,
      code: 'SITE-A01',
      name: '湖州太湖取水一泵站',
      address: '浙江省湖州市吴兴区滨湖大道 18 号',
      siteGroup: 'SITE_GROUP_A',
      contactPerson: '沈工 (13805720101)',
    },
    {
      id: 102,
      projectId: 1,
      code: 'SITE-A02',
      name: '嘉兴南湖平原增压二站',
      address: '浙江省嘉兴市秀洲区运河东路 66 号',
      siteGroup: 'SITE_GROUP_A',
      contactPerson: '周工 (13805730202)',
    },
    {
      id: 201,
      projectId: 2,
      code: 'SITE-B01',
      name: '宣城敬亭山高位泵站',
      address: '安徽省宣城市宣州区水阳江北大道 89 号',
      siteGroup: 'SITE_GROUP_B',
      contactPerson: '许工 (13905630101)',
    },
    {
      id: 202,
      projectId: 2,
      code: 'SITE-B02',
      name: '黄山徽州调蓄加压站',
      address: '安徽省黄山市徽州区丰乐河路 12 号',
      siteGroup: 'SITE_GROUP_B',
      contactPerson: '程工 (13905590202)',
    },
  ];

  const siteAnchor = {
    101: { projectId: 1, siteGroup: 'SITE_GROUP_A', baseLon: 120.115, baseLat: 30.892, prefix: '太湖取水' },
    102: { projectId: 1, siteGroup: 'SITE_GROUP_A', baseLon: 120.755, baseLat: 30.762, prefix: '嘉兴增压' },
    201: { projectId: 2, siteGroup: 'SITE_GROUP_B', baseLon: 118.758, baseLat: 30.952, prefix: '敬亭高位' },
    202: { projectId: 2, siteGroup: 'SITE_GROUP_B', baseLon: 118.336, baseLat: 29.826, prefix: '徽州调蓄' },
  };
  const siteIds = [101, 102, 201, 202];

  const terminals = [];
  const terminalsByAddr = new Map();

  for (let i = 0; i < terminalCount; i++) {
    let siteId;
    let addrHex;
    let unitNo;
    let isOffline = false;
    let isAlarm = false;
    let isLegacy = false;
    let manualCoordOverride = false;
    let hasNoGps = false;

    if (i < 32) {
      const sIdx = Math.floor(i / 8);
      const k = (i % 8) + 1;
      siteId = siteIds[sIdx];
      unitNo = k;
      addrHex = '0x' + `${(sIdx + 1).toString(16).padStart(2, '0')}${k.toString(16).padStart(2, '0')}`.toUpperCase();

      // 前 10 台核心示范终端 (0x0101..0x0104, 0x0201..0x0203, 0x0301..0x0303) 与 PG16 db/init/04_seed_demo.sql 1:1 对齐
      const pgSeedOverrides = {
        '0x0101': { isLegacy: false, isOffline: false, isAlarm: false, manualCoordOverride: false, hasNoGps: false },
        '0x0102': { isLegacy: false, isOffline: false, isAlarm: false, manualCoordOverride: false, hasNoGps: false },
        '0x0103': { isLegacy: false, isOffline: false, isAlarm: true, manualCoordOverride: false, hasNoGps: false },
        '0x0104': { isLegacy: false, isOffline: false, isAlarm: false, manualCoordOverride: true, hasNoGps: false },
        '0x0201': { isLegacy: false, isOffline: false, isAlarm: false, manualCoordOverride: false, hasNoGps: false },
        '0x0202': { isLegacy: false, isOffline: true, isAlarm: false, manualCoordOverride: false, hasNoGps: false },
        '0x0203': { isLegacy: true, isOffline: false, isAlarm: false, manualCoordOverride: false, hasNoGps: true },
        '0x0301': { isLegacy: false, isOffline: false, isAlarm: false, manualCoordOverride: false, hasNoGps: false },
        '0x0302': { isLegacy: true, isOffline: false, isAlarm: false, manualCoordOverride: false, hasNoGps: true },
        '0x0303': { isLegacy: true, isOffline: true, isAlarm: false, manualCoordOverride: true, hasNoGps: false },
      };

      if (pgSeedOverrides[addrHex]) {
        ({ isLegacy, isOffline, isAlarm, manualCoordOverride, hasNoGps } = pgSeedOverrides[addrHex]);
      } else {
        isOffline = k === 7;
        isAlarm = k === 3;
        isLegacy = k === 8;
        manualCoordOverride = addrHex === '0x0105';
        hasNoGps = addrHex === '0x0108' || addrHex === '0x0308';
      }
    } else {
      const extraIdx = i - 32;
      const sIdx = extraIdx % 4;
      siteId = siteIds[sIdx];
      unitNo = 9 + Math.floor(extraIdx / 4);
      const numAddr = 0x0501 + extraIdx;
      addrHex = '0x' + numAddr.toString(16).padStart(4, '0').toUpperCase();
      isOffline = extraIdx % 21 === 20;
      isAlarm = !isOffline && extraIdx % 29 === 5;
      isLegacy = extraIdx % 10 === 9;
    }

    const sc = siteAnchor[siteId];
    const ringAngle = (i * 2.39996) % (Math.PI * 2);
    const ringRadius = 0.018 + (i % 17) * 0.011;
    const lon = hasNoGps ? null : Number((sc.baseLon + Math.cos(ringAngle) * ringRadius * 1.15).toFixed(6));
    const lat = hasNoGps ? null : Number((sc.baseLat + Math.sin(ringAngle) * ringRadius * 0.92).toFixed(6));
    const seenTs = isOffline
      ? new Date(now - (25 + (i % 15) * 3) * 60_000).toISOString()
      : new Date(now - (i % 9) * 100).toISOString();

    const term = {
      id: i + 1,
      deviceAddr: addrHex,
      name: `${sc.prefix}#${unitNo}号终端`,
      projectId: sc.projectId,
      siteId,
      siteGroup: sc.siteGroup,
      siteName: sites.find((s) => s.id === siteId)?.name || '',
      protocolVersion: isLegacy ? '10+4N' : '14+4N',
      templateId: isLegacy ? 'tpl-10n-legacy' : 'tpl-14n-default',
      lon,
      lat,
      coordSystem: 'WGS84',
      manualCoordOverride,
      locationUpdatedAt: hasNoGps ? null : seenTs,
      onlineStatus: isOffline ? 'offline' : 'online',
      alarmActive: !isOffline && isAlarm,
      alarmCode: isLegacy ? null : !isOffline && isAlarm ? 102 : 0,
      alarmMessage: !isOffline && isAlarm ? '出口管网超压告警 (>0.72MPa)' : '',
      lastSeenAt: seenTs,
      firmwareVer: isLegacy ? 'v1.0.8-legacy' : 'v2.4.1-seq',
      remark: hasNoGps
        ? '室内无 GPS 模块存量终端（位置未知）'
        : isOffline
          ? '4G APN 信号盲区离线（防盲控锁定）'
          : manualCoordOverride
            ? '地下井室人工 RTK 坐标锁定'
            : isLegacy
              ? '存量 10+4N 兼容终端'
              : '标准 14+4N 自动定位终端',
      latestMetrics: isLegacy
        ? {
            temperature: Number((22.0 + (i % 8) * 1.15).toFixed(2)),
            pressure: !isOffline && isAlarm ? 0.77 : Number((0.36 + (i % 6) * 0.045).toFixed(3)),
            voltage: Number((23.8 + (i % 5) * 0.22).toFixed(2)),
            pump_running: isOffline ? 0 : 1,
          }
        : {
            temperature: Number((22.0 + (i % 8) * 1.15).toFixed(2)),
            pressure: !isOffline && isAlarm ? 0.77 : Number((0.36 + (i % 6) * 0.045).toFixed(3)),
            flow_rate: isOffline ? 0 : Number((92 + (i % 10) * 13.5).toFixed(1)),
            voltage: Number((380.0 + (i % 5) * 0.8).toFixed(1)),
            pump_running: isOffline ? 0 : 1,
            alarm_code: !isOffline && isAlarm ? 102 : 0,
          },
      _simSessionId: `sim-boot-${addrHex}`,
      _simSeqCounter: 0,
      _simExecutedSeqs: new Map(),
      _simActuatorExecCount: 0,
    };

    terminals.push(term);
    terminalsByAddr.set(addrHex, term);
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
      handledAt: new Date(now - 3600_000 * 5).toISOString(),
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
      handledAt: new Date(now - 3600_000 * 2).toISOString(),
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
      handledAt: new Date(now - 3600_000 * 8).toISOString(),
    },
  ];

  const protocols = createDefaultProtocolTemplates();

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
        retentionDays: 180,
        offlineWalBackfill: true,
      },
      columns: [
        { colKey: 'temperature', displayName: '出水温度', dataType: 'number', unit: '°C', sortOrder: 1 },
        { colKey: 'pressure', displayName: '管网压力', dataType: 'number', unit: 'MPa', sortOrder: 2 },
        { colKey: 'flow_rate', displayName: '瞬时流量', dataType: 'number', unit: 'm³/h', sortOrder: 3 },
        { colKey: 'voltage', displayName: '供电电压', dataType: 'number', unit: 'V', sortOrder: 4 },
        { colKey: 'pump_running', displayName: '主泵运行开关', dataType: 'boolean', unit: '', sortOrder: 5 },
        { colKey: 'alarm_code', displayName: '告警状态码', dataType: 'number', unit: '', sortOrder: 6 },
        { colKey: 'lon', displayName: '终端经度(WGS84)', dataType: 'gps', unit: '°E', sortOrder: 7 },
        { colKey: 'lat', displayName: '终端纬度(WGS84)', dataType: 'gps', unit: '°N', sortOrder: 8 },
      ],
    },
    {
      tableName: 'pump_energy_daily',
      displayName: '泵站能耗与水质扩展表 (无代码自建)',
      isSystem: false,
      storagePolicy: {
        mode: 'periodic',
        periodicIntervalSec: 15,
        onChangeEnabled: true,
        deltaThreshold: 0.1,
        onAlarmImmediate: true,
        retentionDays: 180,
        offlineWalBackfill: true,
      },
      columns: [
        { colKey: 'turbidity', displayName: '原水浊度', dataType: 'number', unit: 'NTU', sortOrder: 1 },
        { colKey: 'residual_chlorine', displayName: '余氯浓度', dataType: 'number', unit: 'mg/L', sortOrder: 2 },
        { colKey: 'valve_open_flag', displayName: '电动蝶阀到位', dataType: 'boolean', unit: '', sortOrder: 3 },
      ],
    },
  ];

  // V2.0 黄金协议映射：14+4N 0x0001 (8槽位) + 10+4N 0x0002 (4槽位，无 alarm_code/无 GPS) + 10+4N 0x0003 (1槽位)
  const mappings = [
    { id: 1, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'temperature', targetTable: 'telemetry_records', targetColumn: 'temperature', syncToLedgerGps: false },
    { id: 2, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'pressure', targetTable: 'telemetry_records', targetColumn: 'pressure', syncToLedgerGps: false },
    { id: 3, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'flow_rate', targetTable: 'telemetry_records', targetColumn: 'flow_rate', syncToLedgerGps: false },
    { id: 4, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'voltage', targetTable: 'telemetry_records', targetColumn: 'voltage', syncToLedgerGps: false },
    { id: 5, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'pump_running', targetTable: 'telemetry_records', targetColumn: 'pump_running', syncToLedgerGps: false },
    { id: 6, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'alarm_code', targetTable: 'telemetry_records', targetColumn: 'alarm_code', syncToLedgerGps: false },
    { id: 7, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'lon', targetTable: 'telemetry_records', targetColumn: 'lon', syncToLedgerGps: true },
    { id: 8, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'lat', targetTable: 'telemetry_records', targetColumn: 'lat', syncToLedgerGps: true },
    { id: 9, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'temperature', targetTable: 'telemetry_records', targetColumn: 'temperature', syncToLedgerGps: false },
    { id: 10, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'pressure', targetTable: 'telemetry_records', targetColumn: 'pressure', syncToLedgerGps: false },
    { id: 11, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'voltage', targetTable: 'telemetry_records', targetColumn: 'voltage', syncToLedgerGps: false },
    { id: 12, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'pump_running', targetTable: 'telemetry_records', targetColumn: 'pump_running', syncToLedgerGps: false },
    { id: 13, templateId: 'tpl-10n-legacy', cmdHex: '0003', fieldKey: 'pump_running', targetTable: 'telemetry_records', targetColumn: 'pump_running', syncToLedgerGps: false },
  ];

  const tableRows = {
    telemetry_records: [],
    pump_energy_daily: [],
  };
  const persistedRecordUids = new Set();
  let rowSeq = 1;

  const seedSampleTerminals = terminals.filter((t) => t.onlineStatus === 'online').slice(0, 24);
  for (let step = 20; step >= 1; step--) {
    const recTs = new Date(now - step * 15_000).toISOString();
    for (const term of seedSampleTerminals) {
      const wave = Math.sin(step * 0.4 + term.id) * 0.04;
      const isLegacy = term.protocolVersion === '10+4N';
      const recUid = `seed-${term.deviceAddr}-${step}`;
      persistedRecordUids.add(recUid);
      tableRows.telemetry_records.push({
        id: rowSeq++,
        recordUid: recUid,
        recordedAt: recTs,
        deviceAddr: term.deviceAddr,
        terminalName: term.name,
        terminalId: term.id,
        projectId: term.projectId,
        siteId: term.siteId,
        siteGroup: term.siteGroup,
        siteName: term.siteName,
        cmdHex: isLegacy ? '0x0002' : '0x0001',
        seqId: 0,
        temperature: Number((term.latestMetrics.temperature + wave * 4).toFixed(2)),
        pressure: Number((term.latestMetrics.pressure + wave * 0.2).toFixed(3)),
        flow_rate: isLegacy ? null : Number(Math.max(0, (term.latestMetrics.flow_rate ?? 100) + wave * 35).toFixed(1)),
        voltage: term.latestMetrics.voltage,
        pump_running: term.latestMetrics.pump_running,
        alarm_code: isLegacy ? null : term.alarmCode,
        lon: isLegacy ? null : term.lon,
        lat: isLegacy ? null : term.lat,
        triggerReason: term.alarmActive ? 'on_alarm' : 'periodic_15s',
      });
    }
  }

  return {
    startedAt: now,
    users,
    sessions: new Map(), // token -> { token, user, expiresAtMs }
    projects,
    sites,
    terminals,
    terminalsByAddr,
    maintenanceRecords,
    protocols,
    nocodeTables,
    mappings,
    tableRows,
    persistedRecordUids,
    rowSeq,
    // #6 修复：清空伪造的 #42 预置“已生效”演示命令记录
    commandLogs: [],
    commandLogIdCounter: 1000,
    perDeviceSeqCounter: new Map(), // deviceAddr -> uint16 (1..65535)
    anomalyLogs: [],
    anomalyIdCounter: 800,
    staleReceiptDiscards: [],
    layouts: new Map(),
    // 传输会话纪元隔离 (#5)
    sessionEpochCounter: 1,
    externalTcpByAddr: new Map(), // deviceAddr -> { socket, sessionId }
    externalUdpByAddr: new Map(), // deviceAddr -> { address, port, sessionId }
    activeTcpAssemblers: new Set(),
    activeCommandsByDevice: new Map(), // deviceAddr -> commandRecord
    pendingCommandWaiters: new Map(), // commandUid -> { resolve, timer }
    staleOrFinishedSeqByDevice: new Map(),
    lastSavedStateByTableAddr: new Map(),
    // WAL 幂等缓冲与坏行隔离 (#12)
    walFilePath,
    walQuarantinePath,
    dbOutageSimulated: false,
    walPendingQueue: [],
    walQuarantinedCount: 0,
    metrics: {
      tcpFramesReceived: 0,
      udpFramesReceived: 0,
      simFramesGenerated: 0,
      totalRawFrames1s: 0,
      totalPersistedRows: tableRows.telemetry_records.length,
      anomaliesRecovered: 0,
      staleReceiptsDiscarded: 0,
      duplicateRetriesDeduplicated: 0,
      walReplayedTotal: 0,
    },
    ingestStats: {
      framesReceivedTotal: 0,
      framesPersistedTotal: 0,
      framesThrottledByPolicyTotal: 0,
      framesWalQueuedTotal: 0,
      framesFailedTotal: 0,
    },
  };
}

// ============================================================================
// 主服务工厂
// ============================================================================
export async function startAllInOneServer(options = {}) {
  const httpPort = Number(options.httpPort ?? process.env.HTTP_PORT ?? 8080);
  const tcpPort = Number(options.tcpPort ?? process.env.TCP_PORT ?? 9100);
  const udpPort = Number(options.udpPort ?? process.env.UDP_PORT ?? 9100);
  const bindHost = options.bindHost || process.env.BIND_HOST || '127.0.0.1';
  const terminalCount = Number(options.terminalCount ?? process.env.SIMULATED_TERMINALS ?? 200);
  const frameAssemblyTimeoutMs = Number(options.frameAssemblyTimeoutMs ?? process.env.FRAME_ASSEMBLY_TIMEOUT_MS ?? 500);
  const enableBackgroundSim = options.enableBackgroundSim !== false;
  const quiet = Boolean(options.quiet);

  const allowedCidrs = parseCidrList(
    options.allowedCidrs || process.env.ALLOWED_CIDRS || '127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16'
  );

  const webDistDir = path.resolve(PROJECT_ROOT, 'web-portal', 'dist');
  const tilesDir = path.resolve(PROJECT_ROOT, 'deploy', 'tiles');
  const walDir = path.resolve(PROJECT_ROOT, 'data', 'gateway');
  fs.mkdirSync(walDir, { recursive: true });
  const walFilePath = options.walFilePath || path.join(walDir, 'wal_buffer.jsonl');
  const walQuarantinePath = options.walQuarantinePath || path.join(walDir, 'wal_quarantine.jsonl');

  const state = createInitialState({ terminalCount, walFilePath, walQuarantinePath });
  const wsClients = new Set();

  const log = (...args) => {
    if (!quiet) console.log('[ALL-IN-ONE-V2]', ...args);
  };

  function resolveDeviceBinding(addrHex) {
    const term = state.terminalsByAddr.get(normalizeDeviceAddr(addrHex));
    if (!term) return null;
    return { protocolVersion: term.protocolVersion, templateId: term.templateId };
  }

  // ---------- 真实服务端会话鉴权 (#2) ----------
  function toPublicUser(u) {
    return {
      id: u.id,
      account: u.account,
      displayName: u.displayName,
      role: u.role,
      allowedSiteGroup: u.allowedSiteGroup,
      allowedSiteGroups: u.allowedSiteGroups,
      canControl: u.canControl,
      canEditNocode: u.canEditNocode,
      isActive: u.isActive,
    };
  }

  function extractSessionToken(req, urlObj, allowQueryToken = false) {
    const authHdr = String(req.headers['authorization'] || '');
    if (authHdr.toLowerCase().startsWith('bearer ')) {
      return authHdr.slice(7).trim();
    }
    const cookies = parseCookies(req.headers['cookie']);
    if (cookies.iot_session) {
      return cookies.iot_session;
    }
    if (allowQueryToken && urlObj?.searchParams?.get('token')) {
      return urlObj.searchParams.get('token').trim();
    }
    return null;
  }

  function authenticateRequest(req, urlObj, allowQueryToken = false) {
    const token = extractSessionToken(req, urlObj, allowQueryToken);
    if (!token) return null;
    const sess = state.sessions.get(token);
    if (!sess) return null;
    if (Date.now() > sess.expiresAtMs) {
      state.sessions.delete(token);
      return null;
    }
    const freshUser = state.users.get(sess.user.account);
    if (!freshUser || !freshUser.isActive) {
      state.sessions.delete(token);
      return null;
    }
    return { token, user: freshUser };
  }

  function isSiteGroupAllowed(user, siteGroup) {
    return user.allowedSiteGroups.includes(siteGroup || 'SITE_GROUP_A');
  }

  function getSiteById(siteId) {
    return state.sites.find((s) => Number(s.id) === Number(siteId)) || state.sites[0];
  }

  function getActiveSessionIdForDevice(addr) {
    const tcpSess = state.externalTcpByAddr.get(addr);
    if (tcpSess && !tcpSess.socket.destroyed) return tcpSess.sessionId;
    const udpSess = state.externalUdpByAddr.get(addr);
    if (udpSess) return udpSess.sessionId;
    const term = state.terminalsByAddr.get(addr);
    if (term && term.onlineStatus === 'online' && enableBackgroundSim) return term._simSessionId;
    return null;
  }

  // 当连接断开或切换新会话时，立即中断该设备旧会话下的挂起指令与重试 (#5)
  function abortPendingCommandOnSessionChange(addr, oldSessionId, reasonMsg = '连接重连中断') {
    const activeCmd = state.activeCommandsByDevice.get(addr);
    if (activeCmd && activeCmd.receiptStatus === 'pending' && (!oldSessionId || activeCmd.sessionId === oldSessionId)) {
      activeCmd.receiptStatus = 'session_disconnected';
      activeCmd.receiptLabel = reasonMsg;
      const waiter = state.pendingCommandWaiters.get(activeCmd.commandUid);
      if (waiter) {
        clearTimeout(waiter.timer);
        if (waiter.retryTimer) clearInterval(waiter.retryTimer);
        state.pendingCommandWaiters.delete(activeCmd.commandUid);
        waiter.resolve(activeCmd);
      }
    }
  }

  // ---------- WebSocket 广播与会话吊销即时踢线 (V2.0.1) ----------
  function revokeWsClients({ token = null, account = null, code = 4401, reason = 'session_revoked' } = {}) {
    let closedCount = 0;
    for (const client of Array.from(wsClients)) {
      const matchToken = token && client.token === token;
      const matchAccount = account && client.account === account;
      if (!matchToken && !matchAccount) continue;
      wsClients.delete(client);
      closedCount++;
      try {
        if (!client.socket.destroyed) {
          client.socket.write(encodeWsTextFrame(JSON.stringify({ type: 'session_revoked', reason })));
          client.socket.end(encodeWsCloseFrame(code, reason));
          setTimeout(() => {
            try {
              if (!client.socket.destroyed) client.socket.destroy();
            } catch {}
          }, 30);
        }
      } catch {
        try {
          client.socket.destroy();
        } catch {}
      }
    }
    return closedCount;
  }

  function broadcastWs(payloadBuilder) {
    for (const client of wsClients) {
      if (client.socket.destroyed) {
        wsClients.delete(client);
        continue;
      }
      try {
        const msgObj = typeof payloadBuilder === 'function' ? payloadBuilder(client.user) : payloadBuilder;
        if (!msgObj) continue;
        client.socket.write(encodeWsTextFrame(JSON.stringify(msgObj)));
      } catch {
        wsClients.delete(client);
      }
    }
  }

  // ---------- 原子幂等 WAL 写入、坏行隔离与回放 (#12) ----------
  function writeWalEntrySync(entry) {
    const line = JSON.stringify(entry) + '\n';
    const fd = fs.openSync(state.walFilePath, 'a');
    try {
      fs.writeSync(fd, line, null, 'utf8');
      fs.fsyncSync(fd);
    } finally {
      fs.closeSync(fd);
    }
  }

  function persistRowToTable(tableName, row) {
    if (!state.tableRows[tableName]) state.tableRows[tableName] = [];
    const recUid = row.recordUid || crypto.randomUUID();
    row.recordUid = recUid;

    if (state.dbOutageSimulated) {
      const walEntry = { recordUid: recUid, tableName, row, queuedAt: new Date().toISOString() };
      state.walPendingQueue.push(walEntry);
      writeWalEntrySync(walEntry);
      return false;
    }

    // record_uid 幂等去重（等价于 PG ON CONFLICT (record_uid, recorded_at) DO NOTHING）
    if (state.persistedRecordUids.has(recUid)) {
      return true;
    }
    state.persistedRecordUids.add(recUid);
    state.tableRows[tableName].push(row);
    if (state.tableRows[tableName].length > 80_000) {
      state.tableRows[tableName].splice(0, state.tableRows[tableName].length - 80_000);
    }
    state.metrics.totalPersistedRows++;
    return true;
  }

  function flushWalBufferFromDisk() {
    let flushed = 0;
    let quarantined = 0;
    if (fs.existsSync(state.walFilePath)) {
      const content = fs.readFileSync(state.walFilePath, 'utf8');
      const lines = content.split(/\r?\n/).filter((l) => l.trim().length > 0);
      for (const line of lines) {
        try {
          const item = JSON.parse(line);
          if (!item || !item.tableName || !item.row) throw new Error('Missing tableName or row');
          const recUid = item.recordUid || item.row.recordUid || crypto.createHash('sha256').update(line).digest('hex').slice(0, 32);
          item.row.recordUid = recUid;
          if (!state.persistedRecordUids.has(recUid)) {
            state.persistedRecordUids.add(recUid);
            if (!state.tableRows[item.tableName]) state.tableRows[item.tableName] = [];
            state.tableRows[item.tableName].push(item.row);
            state.metrics.totalPersistedRows++;
            state.metrics.walReplayedTotal++;
          }
          flushed++;
        } catch {
          // 坏行隔离至 wal_quarantine.jsonl，绝不静默丢失也不阻塞正常 WAL 回放！
          fs.appendFileSync(state.walQuarantinePath, line + '\n', 'utf8');
          state.walQuarantinedCount++;
          quarantined++;
        }
      }
      // 原子临时文件替换清空已回放 WAL
      const tmpPath = `${state.walFilePath}.tmp`;
      fs.writeFileSync(tmpPath, '', 'utf8');
      fs.renameSync(tmpPath, state.walFilePath);
    }
    state.walPendingQueue = [];
    return { flushed, quarantined };
  }

  // ---------- 核心报文落库、严格回执校验与无污染快照更新 ----------
  function handleDecodedFrame(frame, { transport = 'TCP', sourceAddr = '', sessionId = '', isExternalWire = false } = {}) {
    if (isExternalWire) {
      if (transport === 'TCP') state.metrics.tcpFramesReceived++;
      else state.metrics.udpFramesReceived++;
    }
    state.metrics.totalRawFrames1s++;

    const nowMs = Date.now();
    const nowIso = new Date(nowMs).toISOString();
    const addr = normalizeDeviceAddr(frame.deviceAddr);

    let term = state.terminalsByAddr.get(addr);
    if (!term) {
      const defaultSite = state.sites[0];
      // #17 修复：自动发现的未知终端若首帧无 GPS，严禁赋默认太湖坐标，严格置 null！
      term = {
        id: state.terminals.reduce((m, t) => Math.max(m, Number(t.id)), 0) + 1,
        deviceAddr: addr,
        name: `现场联调终端 ${addr}`,
        projectId: defaultSite.projectId,
        siteId: defaultSite.id,
        siteGroup: defaultSite.siteGroup,
        siteName: defaultSite.name,
        protocolVersion: frame.protocolVersion,
        templateId: frame.templateId,
        lon: frame.wgs84 ? frame.wgs84.lon : null,
        lat: frame.wgs84 ? frame.wgs84.lat : null,
        coordSystem: 'WGS84',
        manualCoordOverride: false,
        locationUpdatedAt: frame.wgs84 ? nowIso : null,
        onlineStatus: 'online',
        alarmActive: false,
        alarmCode: frame.values.alarm_code !== undefined ? Number(frame.values.alarm_code) : null,
        alarmMessage: '',
        lastSeenAt: nowIso,
        firmwareVer: 'v2.4.1-live',
        remark: 'TCP/UDP 实测自动发现终端',
        latestMetrics: {},
        _simSessionId: sessionId || `wire-${addr}`,
        _simSeqCounter: 0,
        _simExecutedSeqs: new Map(),
        _simActuatorExecCount: 0,
      };
      state.terminals.push(term);
      state.terminalsByAddr.set(addr, term);
    }

    term.onlineStatus = 'online';
    term.lastSeenAt = nowIso;

    // 1. 严格回执判定 (V2.0.1 单调终态锁 + 模板驱动通用容差核对)：仅当 direction === 'ack' 时进入回执状态机
    if (frame.protocolVersion === '14+4N' && frame.direction === 'ack') {
      const activeCmd = state.activeCommandsByDevice.get(addr);
      const staleSet = state.staleOrFinishedSeqByDevice.get(addr);

      // 必须同时满足：存在 pending 指令 + SeqID 一致 + 配对 ACK 命令字一致 + 同一连接 sessionId！
      const expectedAckCmd = cleanHex(activeCmd?.pairedAckCmdHex || '');
      const actualAckCmd = cleanHex(frame.cmdCode);
      const sameSession = !activeCmd?.sessionId || !sessionId || activeCmd.sessionId === sessionId;

      if (
        !activeCmd ||
        isTerminalReceiptStatus(activeCmd.receiptStatus) ||
        activeCmd.seqId !== frame.seqId ||
        (expectedAckCmd && actualAckCmd !== expectedAckCmd) ||
        !sameSession
      ) {
        state.metrics.staleReceiptsDiscarded++;
        state.staleReceiptDiscards.unshift({
          occurredAt: nowIso,
          deviceAddr: addr,
          staleSeqId: frame.seqId,
          cmdHex: frame.cmdHex,
          sessionId,
          expectedSessionId: activeCmd?.sessionId || null,
          activePendingSeqId: activeCmd?.receiptStatus === 'pending' ? activeCmd.seqId : null,
          wasPreviouslyTimedOut: Boolean(staleSet?.has(frame.seqId)),
          reason: !sameSession ? 'cross_session_stale_receipt_discarded' : 'stale_or_unpaired_seq_receipt_discarded',
          rawHex: frame.rawHex,
        });
        if (state.staleReceiptDiscards.length > 200) state.staleReceiptDiscards.length = 200;
        return;
      }

      // #4 修复 A：缺少 exec_code 槽位 (如 0 槽位 14B 帧) -> invalid_receipt (回执格式异常)
      const hasExecCode = Object.prototype.hasOwnProperty.call(frame.values, 'exec_code');
      let mismatchDetail = null;
      if (hasExecCode && Number(frame.values.exec_code) === 1) {
        // 模板驱动通用容差校验（支持 target_pressure -> applied_pressure、target_temp -> applied_temp 及任意自定义数值槽位）
        const slotDefs = Array.isArray(activeCmd._slotDefs) ? activeCmd._slotDefs : [];
        const sentSlotParams = activeCmd.slotParams || {};
        for (const sDef of slotDefs) {
          const tol = Number(sDef.tolerance ?? 0);
          if (!(tol > 0)) continue;
          const fk = sDef.fieldKey || sDef.key;
          if (!fk || sentSlotParams[fk] === undefined || sentSlotParams[fk] === null) continue;
          const expectedVal = Number(sentSlotParams[fk]);
          const suffix = fk.replace(/^target_/, '');
          const appliedKey = `applied_${suffix}`;
          let actualVal;
          if (Object.prototype.hasOwnProperty.call(frame.values, appliedKey)) {
            actualVal = Number(frame.values[appliedKey]);
          } else if (Object.prototype.hasOwnProperty.call(frame.values, fk)) {
            actualVal = Number(frame.values[fk]);
          } else if (frame.decodedFields && frame.decodedFields.length >= 2) {
            const idx = Number(sDef.slotIndex ?? 0);
            const fallbackField =
              frame.decodedFields.length === slotDefs.length + 1
                ? frame.decodedFields[idx + 1]
                : frame.decodedFields[idx];
            if (fallbackField) actualVal = Number(fallbackField.value);
          }
          if (!Number.isFinite(actualVal) || Math.abs(actualVal - expectedVal) > tol) {
            mismatchDetail = `${RECEIPT_LABELS.readback_mismatch} (${fk} 设定=${expectedVal}, 实回=${actualVal ?? '无'}, 容差=±${tol})`;
            break;
          }
        }
      }

      if (!hasExecCode || frame.slotCount < 1) {
        activeCmd.receiptStatus = 'invalid_receipt';
        activeCmd.receiptLabel = RECEIPT_LABELS.invalid_receipt;
        activeCmd.confirmedAt = nowIso;
        activeCmd.receiptRawHex = frame.rawHex;
        activeCmd.stateVersion = (activeCmd.stateVersion || 1) + 1;
      } else if (Number(frame.values.exec_code) !== 1) {
        // #4 修复 B：exec_code !== 1 (0=拒绝, >=2=硬件故障) -> exec_failed (设备执行失败)
        activeCmd.receiptStatus = 'exec_failed';
        activeCmd.receiptLabel = `${RECEIPT_LABELS.exec_failed} (code=${frame.values.exec_code})`;
        activeCmd.confirmedAt = nowIso;
        activeCmd.receiptRawHex = frame.rawHex;
        activeCmd.stateVersion = (activeCmd.stateVersion || 1) + 1;
      } else if (mismatchDetail) {
        // #4 修复 C：超出设定容差 -> readback_mismatch (回读值不符)，严禁标已生效！
        activeCmd.receiptStatus = 'readback_mismatch';
        activeCmd.receiptLabel = mismatchDetail;
        activeCmd.confirmedAt = nowIso;
        activeCmd.receiptRawHex = frame.rawHex;
        activeCmd.receiptValues = frame.values;
        activeCmd.stateVersion = (activeCmd.stateVersion || 1) + 1;
        if (Number.isFinite(Number(frame.values.applied_pressure))) {
          term.latestMetrics.pressure = Number(frame.values.applied_pressure);
        }
      } else {
        // 全部严格核对通过 -> applied_confirmed (已生效)
        activeCmd.receiptStatus = 'applied_confirmed';
        activeCmd.receiptLabel = RECEIPT_LABELS.applied_confirmed;
        activeCmd.confirmedAt = nowIso;
        activeCmd.receiptRawHex = frame.rawHex;
        activeCmd.receiptValues = frame.values;
        activeCmd.stateVersion = (activeCmd.stateVersion || 1) + 1;
        if (Number.isFinite(Number(frame.values.applied_pressure))) {
          term.latestMetrics.pressure = Number(frame.values.applied_pressure);
        }
        if (Number.isFinite(Number(frame.values.applied_temp))) {
          term.latestMetrics.temperature = Number(frame.values.applied_temp);
        }
        if (activeCmd.slotParams?.pump_switch !== undefined) {
          term.latestMetrics.pump_running = Number(activeCmd.slotParams.pump_switch);
        } else if (activeCmd.params?.pumpSwitch !== undefined) {
          term.latestMetrics.pump_running = Number(activeCmd.params.pumpSwitch);
        }
      }

      if (!staleSet) state.staleOrFinishedSeqByDevice.set(addr, new Set([frame.seqId]));
      else staleSet.add(frame.seqId);

      const waiter = state.pendingCommandWaiters.get(activeCmd.commandUid);
      if (waiter) {
        clearTimeout(waiter.timer);
        if (waiter.retryTimer) clearInterval(waiter.retryTimer);
        state.pendingCommandWaiters.delete(activeCmd.commandUid);
        waiter.resolve(activeCmd);
      }

      broadcastWs((u) => (isSiteGroupAllowed(u, term.siteGroup) ? { type: 'command_receipt', command: activeCmd } : null));
      return;
    }

    // 2. 常规上行遥测帧：仅更新本帧实际携带的字段（不篡改未携带字段，无 GPS 绝不填假坐标！）
    for (const [k, v] of Object.entries(frame.values)) {
      if (k !== 'lon' && k !== 'lat') {
        term.latestMetrics[k] = v;
      }
    }

    if (frame.wgs84 && !term.manualCoordOverride) {
      term.lon = frame.wgs84.lon;
      term.lat = frame.wgs84.lat;
      term.locationUpdatedAt = nowIso;
    }

    if (Object.prototype.hasOwnProperty.call(frame.values, 'alarm_code')) {
      term.alarmCode = Number(frame.values.alarm_code);
    }
    const overPressure =
      Object.prototype.hasOwnProperty.call(frame.values, 'pressure') && Number(frame.values.pressure) > 0.72;
    term.alarmActive = (term.alarmCode !== null && term.alarmCode > 0) || overPressure;
    term.alarmMessage = term.alarmActive ? `遥测越限告警 (Code:${term.alarmCode || 102})` : '';

    // 2b. 旧版 10+4N 无请求号控制回读核对 (#7：必须严格发生在 issuedAtMs 之后的新上报帧且状态吻合)
    if (frame.protocolVersion === '10+4N' && Object.prototype.hasOwnProperty.call(frame.values, 'pump_running')) {
      const activeCmd10 = state.activeCommandsByDevice.get(addr);
      if (
        activeCmd10 &&
        activeCmd10.protocolVersion === '10+4N' &&
        activeCmd10.receiptStatus === 'pending' &&
        nowMs >= activeCmd10.issuedAtMs &&
        (!activeCmd10.sessionId || !sessionId || activeCmd10.sessionId === sessionId)
      ) {
        const expectedPump = Number(activeCmd10.params?.pumpSwitch);
        const actualPump = Number(frame.values.pump_running);
        if (actualPump === expectedPump) {
          activeCmd10.receiptStatus = 'verified_readback';
          activeCmd10.receiptLabel = RECEIPT_LABELS.verified_readback;
          activeCmd10.confirmedAt = nowIso;
        } else {
          activeCmd10.receiptStatus = 'readback_mismatch';
          activeCmd10.receiptLabel = `${RECEIPT_LABELS.readback_mismatch} (期望=${expectedPump}, 回读=${actualPump})`;
          activeCmd10.confirmedAt = nowIso;
        }
        const waiter = state.pendingCommandWaiters.get(activeCmd10.commandUid);
        if (waiter) {
          clearTimeout(waiter.timer);
          if (waiter.retryTimer) clearInterval(waiter.retryTimer);
          state.pendingCommandWaiters.delete(activeCmd10.commandUid);
          waiter.resolve(activeCmd10);
        }
        broadcastWs((u) => (isSiteGroupAllowed(u, term.siteGroup) ? { type: 'command_receipt', command: activeCmd10 } : null));
      }
    }

    // 3. 动态无代码字段映射 + 映射目标列名实时投影 + 组合入库策略 (periodic || on_change || on_alarm 含告警恢复) + 逐帧精确记账 (V2.0.1)
    if (isExternalWire) {
      state.ingestStats.framesReceivedTotal++;
    }

    const cmdCodeClean = cleanHex(frame.cmdCode);
    const activeMappings = state.mappings.filter(
      (m) =>
        (m.templateId === frame.templateId || !m.templateId) &&
        cleanHex(m.cmdHex) === cmdCodeClean
    );

    const rowsByTable = new Map();
    for (const m of activeMappings) {
      if (!Object.prototype.hasOwnProperty.call(frame.values, m.fieldKey)) continue;
      if (!rowsByTable.has(m.targetTable)) rowsByTable.set(m.targetTable, {});
      const mappedVal = frame.values[m.fieldKey];
      rowsByTable.get(m.targetTable)[m.targetColumn] = mappedVal;
      // V2.0.1: 将映射后的业务目标列名（如 oxygen_raw -> oxygen_percent）实时投影到 term.latestMetrics，确保快照与前端读数 100% 同步！
      if (m.targetColumn && m.targetColumn !== 'lon' && m.targetColumn !== 'lat') {
        term.latestMetrics[m.targetColumn] = mappedVal;
      }
      if (m.syncToLedgerGps && !term.manualCoordOverride && frame.wgs84) {
        if (m.fieldKey === 'lon') {
          term.lon = frame.wgs84.lon;
          term.locationUpdatedAt = nowIso;
        }
        if (m.fieldKey === 'lat') {
          term.lat = frame.wgs84.lat;
          term.locationUpdatedAt = nowIso;
        }
      }
    }

    if (rowsByTable.size === 0 && isExternalWire) {
      rowsByTable.set('telemetry_records', { ...frame.values });
    }

    let framePersisted = false;
    let frameWalQueued = false;
    let frameFailed = false;

    for (const [tableName, mappedCols] of rowsByTable.entries()) {
      const tblMeta = state.nocodeTables.find((t) => t.tableName === tableName);
      if (!tblMeta) continue;
      const policy = tblMeta.storagePolicy || {
        mode: 'periodic',
        periodicIntervalSec: 15,
        onChangeEnabled: true,
        deltaThreshold: 0.05,
        onAlarmImmediate: true,
      };

      const stateKey = `${tableName}::${addr}`;
      const prevSaved = state.lastSavedStateByTableAddr.get(stateKey);
      const intervalMs = Math.max(1, Number(policy.periodicIntervalSec ?? policy.interval_sec ?? 15)) * 1000;

      // #14 修复：periodic 与 on_change / on_alarm(含告警触发与恢复 >0 -> 0) 并联协同触发！
      let triggerReason = null;
      if (!prevSaved || policy.mode === 'high_freq' || nowMs - prevSaved.tsMs >= intervalMs) {
        triggerReason = isExternalWire && !prevSaved ? 'realtime_first' : `periodic_${Math.round(intervalMs / 1000)}s`;
      } else if (policy.onAlarmImmediate !== false && Boolean(term.alarmActive) !== Boolean(prevSaved.alarmActive)) {
        triggerReason = term.alarmActive ? 'on_alarm_trigger' : 'on_alarm_recovery';
      } else if (policy.onChangeEnabled !== false || policy.mode === 'on_change') {
        const threshold = Number(policy.deltaThreshold ?? 0.05);
        for (const [col, val] of Object.entries(mappedCols)) {
          if (col === 'lon' || col === 'lat') continue;
          const prevVal = prevSaved.metrics?.[col];
          if (typeof val === 'number' && typeof prevVal === 'number' && Math.abs(val - prevVal) >= threshold) {
            triggerReason = `delta_${col}`;
            break;
          }
        }
      }

      if (triggerReason) {
        // #9 修复：缺省列严格写入 null，绝不夹带旧帧残留值！
        const nullFilledCols = {};
        for (const colDef of tblMeta.columns) {
          nullFilledCols[colDef.colKey] = Object.prototype.hasOwnProperty.call(mappedCols, colDef.colKey)
            ? mappedCols[colDef.colKey]
            : null;
        }
        const recordUid = `${tableName}-${addr}-${nowMs}-${state.rowSeq}`;
        const record = {
          id: state.rowSeq++,
          recordUid,
          recordedAt: nowIso,
          deviceAddr: addr,
          terminalName: term.name,
          terminalId: term.id,
          projectId: term.projectId,
          siteId: term.siteId,
          siteGroup: term.siteGroup,
          siteName: term.siteName,
          cmdHex: frame.cmdHex,
          seqId: frame.seqId,
          transport,
          sourceAddr,
          triggerReason,
          ...nullFilledCols,
          ...mappedCols,
        };
        try {
          const savedDirect = persistRowToTable(tableName, record);
          if (savedDirect) framePersisted = true;
          else frameWalQueued = true;
          state.lastSavedStateByTableAddr.set(stateKey, {
            tsMs: nowMs,
            metrics: { ...mappedCols },
            alarmActive: Boolean(term.alarmActive),
          });
        } catch {
          frameFailed = true;
        }
      }
    }

    if (isExternalWire) {
      if (frameFailed) state.ingestStats.framesFailedTotal++;
      else if (framePersisted) state.ingestStats.framesPersistedTotal++;
      else if (frameWalQueued) state.ingestStats.framesWalQueuedTotal++;
      else state.ingestStats.framesThrottledByPolicyTotal++;
    }
  }

  function recordFrameAnomaly(anom, transport, sourceAddr) {
    state.metrics.anomaliesRecovered++;
    const entry = {
      id: ++state.anomalyIdCounter,
      recordUid: `anom-${Date.now()}-${state.anomalyIdCounter}`,
      occurredAt: new Date().toISOString(),
      sourceAddr,
      transport,
      reason: anom.reason,
      message: anom.message,
      recoveryAction:
        anom.reason === 'incomplete_frame_timeout'
          ? `半帧等待超时 (>${frameAssemblyTimeoutMs}ms) -> 向右滑动 1 字节恢复后续帧`
          : anom.reason === 'bad_length'
            ? `非法帧长 FrameLen=${anom.frameLen ?? '?'} -> 向右滑动 1 字节重同步`
            : anom.reason === 'tail_mismatch'
              ? '帧尾失配 -> 向右滑动 1 字节重同步'
              : '校验/格式不通过 -> 向右滑动 1 字节重同步',
      rawHex: anom.rawHex || '',
    };
    state.anomalyLogs.unshift(entry);
    if (state.anomalyLogs.length > 300) state.anomalyLogs.length = 300;
    broadcastWs({ type: 'frame_anomaly', anomaly: entry });
  }

  // ---------- 内置模拟终端下行接收器 ----------
  function simulateInternalTerminalDownlink(term, binaryFrameBuf, { simulateTimeout = false, sessionId } = {}) {
    const simAssembler = new ProtocolStreamAssembler(state.protocols, { resolveDeviceBinding });
    const { frames } = simAssembler.push(binaryFrameBuf, { flush: true });
    const downFrame = frames[0];
    if (!downFrame || simulateTimeout) return;

    if (downFrame.protocolVersion === '14+4N') {
      const seqId = downFrame.seqId;
      let cached = term._simExecutedSeqs.get(seqId);
      if (!cached) {
        term._simActuatorExecCount++;
        const pumpVal = Number(downFrame.values.pump_switch ?? 1);
        const targetPress = Number(downFrame.values.target_pressure ?? term.latestMetrics.pressure ?? 0.48);
        term.latestMetrics.pump_running = pumpVal;
        if (Number.isFinite(targetPress) && targetPress > 0) {
          term.latestMetrics.pressure = Number(targetPress.toFixed(3));
        }
        cached = { execCode: 1, appliedPressure: Number((term.latestMetrics.pressure || 0.48).toFixed(3)) };
        term._simExecutedSeqs.set(seqId, cached);
      } else {
        state.metrics.duplicateRetriesDeduplicated++;
      }

      const receiptBuf = encodeFrame({
        versionType: '14+4N',
        deviceAddr: term.deviceAddr,
        cmd: 0x8101,
        seqId,
        slots: [
          { type: 'uint32', value: cached.execCode },
          { type: 'float32', value: cached.appliedPressure },
        ],
      });

      setTimeout(() => {
        const gwAssembler = new ProtocolStreamAssembler(state.protocols, { resolveDeviceBinding });
        const parsed = gwAssembler.push(receiptBuf, { flush: true });
        for (const rf of parsed.frames) {
          handleDecodedFrame(rf, { transport: 'SIM-14N', sourceAddr: 'internal-sim', sessionId });
        }
      }, 30);
    } else {
      term._simActuatorExecCount++;
      const pumpVal = Number(downFrame.values.pump_switch ?? 1);
      term.latestMetrics.pump_running = pumpVal;
      const readbackBuf = encodeFrame({
        versionType: '10+4N',
        deviceAddr: term.deviceAddr,
        cmd: 0x0002,
        slots: [
          { type: 'float32', value: term.latestMetrics.temperature ?? 25.0 },
          { type: 'float32', value: term.latestMetrics.pressure ?? 0.4 },
          { type: 'float32', value: term.latestMetrics.voltage ?? 24.0 },
          { type: 'uint32', value: pumpVal },
        ],
      });
      setTimeout(() => {
        const gwAssembler = new ProtocolStreamAssembler(state.protocols, { resolveDeviceBinding });
        const parsed = gwAssembler.push(readbackBuf, { flush: true });
        for (const rf of parsed.frames) {
          handleDecodedFrame(rf, { transport: 'SIM-10N', sourceAddr: 'internal-sim', sessionId });
        }
      }, 35);
    }
  }

  // ==========================================================================
  // 1. TCP :9100 字节流服务器（会话纪元 sessionId + 500ms 半帧超时扫描）
  // ==========================================================================
  const tcpServer = net.createServer((socket) => {
    const remote = `${socket.remoteAddress || 'unknown'}:${socket.remotePort || 0}`;
    if (!isRemoteIpAllowed(socket.remoteAddress, allowedCidrs)) {
      recordFrameAnomaly({ reason: 'ip_not_in_allowlist', message: `拒绝非白名单源 IP ${remote}`, rawHex: '' }, 'TCP', remote);
      socket.destroy();
      return;
    }

    const sessionId = `tcp-sess-${state.sessionEpochCounter++}`;
    socket.setTimeout(90_000);
    socket.on('timeout', () => socket.destroy());

    const assembler = new ProtocolStreamAssembler(state.protocols, {
      resolveDeviceBinding,
      frameAssemblyTimeoutMs,
    });
    const asmMeta = { assembler, remote, socket, sessionId };
    state.activeTcpAssemblers.add(asmMeta);
    const boundAddrs = new Set();

    socket.on('data', (chunk) => {
      const { frames, anomalies } = assembler.push(chunk, { flush: false });
      for (const anom of anomalies) {
        if (anom.reason !== 'incomplete_half_frame') {
          recordFrameAnomaly(anom, 'TCP', remote);
        }
      }
      for (const f of frames) {
        const addr = normalizeDeviceAddr(f.deviceAddr);
        const prevSess = state.externalTcpByAddr.get(addr);
        if (prevSess && prevSess.sessionId !== sessionId) {
          // 同一设备以新 TCP 连接重连：旧连接下的未决命令立即中止，严禁跨重连重发！
          abortPendingCommandOnSessionChange(addr, prevSess.sessionId);
        }
        boundAddrs.add(addr);
        state.externalTcpByAddr.set(addr, { socket, sessionId });
        const term = state.terminalsByAddr.get(addr);
        if (term) {
          // 新会话重置板端模拟去重窗口（模拟真实单片机断电重连 RAM 清空）
          if (term._lastWireSessionId !== sessionId) {
            term._lastWireSessionId = sessionId;
            term._simExecutedSeqs.clear();
          }
        }
        handleDecodedFrame(f, { transport: 'TCP', sourceAddr: remote, sessionId, isExternalWire: true });
      }
    });

    socket.on('error', () => {});
    socket.on('close', () => {
      state.activeTcpAssemblers.delete(asmMeta);
      for (const addr of boundAddrs) {
        const cur = state.externalTcpByAddr.get(addr);
        if (cur && cur.socket === socket) {
          state.externalTcpByAddr.delete(addr);
          abortPendingCommandOnSessionChange(addr, sessionId);
        }
      }
    });
  });

  // 100ms 周期扫描所有打开的 TCP 流：超过 500ms 的残帧立即记 incomplete_frame_timeout 并滑动 1B 解锁！
  const assemblySweepTimer = setInterval(() => {
    const nowMs = Date.now();
    for (const meta of state.activeTcpAssemblers) {
      const { frames, anomalies } = meta.assembler.sweepExpired(nowMs);
      for (const anom of anomalies) {
        recordFrameAnomaly(anom, 'TCP', meta.remote);
      }
      for (const f of frames) {
        const addr = normalizeDeviceAddr(f.deviceAddr);
        state.externalTcpByAddr.set(addr, { socket: meta.socket, sessionId: meta.sessionId });
        handleDecodedFrame(f, { transport: 'TCP', sourceAddr: meta.remote, sessionId: meta.sessionId, isExternalWire: true });
      }
    }
  }, 100);

  // ==========================================================================
  // 2. UDP :9100 数据报服务器（含源端口变化会话更新）
  // ==========================================================================
  const udpSocket = dgram.createSocket('udp4');
  udpSocket.on('message', (msg, rinfo) => {
    const remote = `${rinfo.address}:${rinfo.port}`;
    if (!isRemoteIpAllowed(rinfo.address, allowedCidrs)) {
      recordFrameAnomaly({ reason: 'ip_not_in_allowlist', message: `UDP 拒绝非白名单源 ${remote}`, rawHex: '' }, 'UDP', remote);
      return;
    }
    if (msg.length < 10 || msg.length > 512) {
      recordFrameAnomaly(
        { reason: 'bad_length', frameLen: msg.length, message: `UDP 数据报长度 ${msg.length}B 越界 (10..512B)`, rawHex: bufferToHex(msg.subarray(0, 24)) },
        'UDP',
        remote
      );
      return;
    }
    const assembler = new ProtocolStreamAssembler(state.protocols, { resolveDeviceBinding });
    const { frames, anomalies } = assembler.push(msg, { flush: true });
    for (const anom of anomalies) recordFrameAnomaly(anom, 'UDP', remote);
    for (const f of frames) {
      const addr = normalizeDeviceAddr(f.deviceAddr);
      const prevUdp = state.externalUdpByAddr.get(addr);
      let sessionId = prevUdp?.sessionId;
      if (!prevUdp || prevUdp.address !== rinfo.address || prevUdp.port !== rinfo.port) {
        if (prevUdp) abortPendingCommandOnSessionChange(addr, prevUdp.sessionId);
        sessionId = `udp-sess-${state.sessionEpochCounter++}`;
        state.externalUdpByAddr.set(addr, { address: rinfo.address, port: rinfo.port, sessionId });
      }
      handleDecodedFrame(f, { transport: 'UDP', sourceAddr: remote, sessionId, isExternalWire: true });
    }
  });

  // ==========================================================================
  // 3. 无截断分页查询与全量同条件流式 CSV 导出 (#13 + 表白名单校验)
  // ==========================================================================
  function executeScopedQuery(user, body = {}) {
    const tableName = String(body.tableName || body.table || 'telemetry_records').trim();
    const isRegisteredNocode = state.nocodeTables.some((t) => t.tableName === tableName);
    if (!isRegisteredNocode && tableName !== 'terminals' && tableName !== 'maintenance_records') {
      const err = new Error(`表 ${tableName} 未在无代码表目录中注册`);
      err.statusCode = 400;
      throw err;
    }

    const allowedGroups = user.allowedSiteGroups;
    const siteMap = new Map(state.sites.map((s) => [Number(s.id), s]));

    let sourceRows = [];
    if (tableName === 'terminals') {
      sourceRows = state.terminals.map((t) => ({
        id: t.id,
        deviceAddr: t.deviceAddr,
        name: t.name,
        projectId: t.projectId,
        siteId: t.siteId,
        siteGroup: t.siteGroup,
        siteName: t.siteName,
        protocolVersion: t.protocolVersion,
        onlineStatus: t.onlineStatus,
        lon: t.lon,
        lat: t.lat,
        lastSeenAt: t.lastSeenAt,
        ...t.latestMetrics,
      }));
    } else if (tableName === 'maintenance_records') {
      sourceRows = state.maintenanceRecords.map((r) => ({
        ...r,
        siteGroup: r.siteGroup || siteMap.get(Number(r.siteId))?.siteGroup || 'SITE_GROUP_A',
      }));
    } else {
      sourceRows = state.tableRows[tableName] || [];
    }

    let filtered = sourceRows.filter((row) => {
      const sg = row.siteGroup || siteMap.get(Number(row.siteId))?.siteGroup || 'SITE_GROUP_A';
      return allowedGroups.includes(sg);
    });

    if (body.projectId !== undefined && body.projectId !== '' && body.projectId !== 'all') {
      const pid = Number(body.projectId);
      filtered = filtered.filter((r) => Number(r.projectId) === pid);
    }
    if (body.siteId !== undefined && body.siteId !== '' && body.siteId !== 'all') {
      const sid = Number(body.siteId);
      filtered = filtered.filter((r) => Number(r.siteId) === sid);
    }
    const addrFilter = String(body.deviceAddr || body.device_addr || '').trim();
    if (addrFilter && addrFilter !== 'all') {
      const cleanNeedle = cleanHex(addrFilter);
      filtered = filtered.filter((r) => {
        const rAddr = String(r.deviceAddr || '');
        return (
          rAddr.toUpperCase().includes(addrFilter.toUpperCase()) ||
          (cleanNeedle && cleanHex(rAddr).includes(cleanNeedle))
        );
      });
    }
    const startTs = body.startTime || body.from || body.startAt;
    if (startTs) {
      const minMs = new Date(startTs).getTime();
      if (!Number.isNaN(minMs)) {
        filtered = filtered.filter((r) => new Date(r.recordedAt || r.handledAt || r.lastSeenAt || 0).getTime() >= minMs);
      }
    }
    const endTs = body.endTime || body.to || body.endAt;
    if (endTs) {
      const maxMs = new Date(endTs).getTime();
      if (!Number.isNaN(maxMs)) {
        filtered = filtered.filter((r) => new Date(r.recordedAt || r.handledAt || r.lastSeenAt || 0).getTime() <= maxMs);
      }
    }
    if (body.alarmOnly) {
      filtered = filtered.filter((r) => Number(r.alarm_code ?? r.alarmCode ?? 0) > 0 || Number(r.pressure ?? 0) > 0.72);
    }

    // #13 修复：确定性双键排序 ORDER BY recorded_at DESC, id DESC（绝无翻页重行或漏行！）
    const rawSortBy = body.sortBy || 'recordedAt';
    const sortBy = rawSortBy === 'recorded_at' ? 'recordedAt' : rawSortBy;
    const sortDir = String(body.sortOrder || body.sortDir || 'desc').toLowerCase() === 'asc' ? 1 : -1;
    filtered = [...filtered].sort((a, b) => {
      const va = a[sortBy] ?? a.recordedAt ?? '';
      const vb = b[sortBy] ?? b.recordedAt ?? '';
      if (va < vb) return -1 * sortDir;
      if (va > vb) return 1 * sortDir;
      return ((Number(a.id) || 0) - (Number(b.id) || 0)) * sortDir;
    });

    // 全量匹配行统计（不受分页截断，无 10,000 硬上限！）
    const tblMeta = state.nocodeTables.find((t) => t.tableName === tableName);
    const numericCols = tblMeta
      ? tblMeta.columns
          .filter((c) => ['number', '数值', '小数', '整数', 'float', 'integer'].includes(String(c.dataType).toLowerCase()))
          .map((c) => c.colKey)
      : ['temperature', 'pressure', 'flow_rate', 'voltage'];

    const metricsMap = {};
    for (const col of numericCols) {
      let count = 0;
      let sum = 0;
      let min = Infinity;
      let max = -Infinity;
      for (const r of filtered) {
        if (r[col] === null || r[col] === undefined || r[col] === '') continue;
        const v = Number(r[col]);
        if (Number.isFinite(v)) {
          count++;
          sum += v;
          if (v < min) min = v;
          if (v > max) max = v;
        }
      }
      metricsMap[col] =
        count > 0
          ? {
              count,
              avg: Number((sum / count).toFixed(4)),
              min: Number(min.toFixed(4)),
              max: Number(max.toFixed(4)),
            }
          : { count: 0, avg: null, min: null, max: null };
    }

    const pageSize = Math.min(5000, Math.max(1, Number(body.pageSize ?? body.limit ?? 50)));
    const page = Math.max(1, Number(body.page ?? (body.offset !== undefined ? Math.floor(Number(body.offset) / pageSize) + 1 : 1)));
    const offset = body.offset !== undefined ? Math.max(0, Number(body.offset)) : (page - 1) * pageSize;

    // #13 修复：导出接口返回全量匹配结果，彻底忽略前端分页 pageSize / limit！
    const pageRows = body.forExport ? filtered : filtered.slice(offset, offset + pageSize);

    const aggField = body.aggField || numericCols[0] || 'pressure';
    const primaryAgg = metricsMap[aggField] || { count: 0, avg: null, min: null, max: null };
    const summary = {
      count: filtered.length,
      totalCount: filtered.length,
      pageCount: pageRows.length,
      aggField,
      avg: primaryAgg.avg,
      max: primaryAgg.max,
      min: primaryAgg.min,
      metrics: metricsMap,
    };

    return {
      tableName,
      account: user.account,
      allowedSiteGroups: allowedGroups,
      total: filtered.length,
      page,
      pageSize,
      totalPages: Math.max(1, Math.ceil(filtered.length / pageSize)),
      count: pageRows.length,
      summary,
      aggregations: summary,
      columns: tblMeta?.columns || [],
      rows: pageRows,
    };
  }

  // ==========================================================================
  // 4. HTTP REST + 认证会话 + 静态资源入口 (:8080)
  // ==========================================================================
  function sendJson(res, statusCode, data, extraHeaders = {}) {
    res.writeHead(statusCode, {
      'Content-Type': 'application/json; charset=utf-8',
      'Cache-Control': 'no-store',
      ...extraHeaders,
    });
    res.end(JSON.stringify(data));
  }

  function readJsonBody(req) {
    return new Promise((resolve, reject) => {
      const chunks = [];
      let size = 0;
      req.on('data', (c) => {
        size += c.length;
        if (size > 4 * 1024 * 1024) {
          reject(new Error('Payload too large'));
          req.destroy();
          return;
        }
        chunks.push(c);
      });
      req.on('end', () => {
        if (chunks.length === 0) return resolve({});
        const text = Buffer.concat(chunks).toString('utf8');
        try {
          resolve(text ? JSON.parse(text) : {});
        } catch (err) {
          reject(new Error(`Invalid JSON: ${err.message}`));
        }
      });
      req.on('error', reject);
    });
  }

  function serveStaticFile(res, filePath, extraHeaders = {}) {
    try {
      if (!fs.existsSync(filePath) || !fs.statSync(filePath).isFile()) return false;
      const ext = path.extname(filePath).toLowerCase();
      const contentType = MIME_TYPES[ext] || 'application/octet-stream';
      const content = fs.readFileSync(filePath);
      res.writeHead(200, {
        'Content-Type': contentType,
        'Content-Length': content.length,
        ...extraHeaders,
      });
      res.end(content);
      return true;
    } catch {
      return false;
    }
  }

  const httpServer = http.createServer(async (req, res) => {
    const urlObj = new URL(req.url || '/', `http://${req.headers.host || '127.0.0.1'}`);
    const pathname = decodeURIComponent(urlObj.pathname);

    try {
      // ---------- 公开健康探针 (含 WAL 队列、隔离指标与逐帧精确记账 ingestStats) ----------
      if (pathname === '/healthz' || pathname === '/api/v1/health') {
        const onlineCount = state.terminals.filter((t) => t.onlineStatus === 'online').length;
        const alarmCount = state.terminals.filter((t) => t.onlineStatus === 'online' && t.alarmActive).length;
        const ingestStats = {
          received: state.ingestStats.framesReceivedTotal,
          persisted: state.ingestStats.framesPersistedTotal,
          throttled: state.ingestStats.framesThrottledByPolicyTotal,
          walQueued: state.ingestStats.framesWalQueuedTotal,
          failed: state.ingestStats.framesFailedTotal,
          ...state.ingestStats,
        };
        return sendJson(res, 200, {
          status: 'ok',
          service: 'iot-platform-local-all-in-one',
          version: '2.0.1',
          specStatus: 'pending_board_lock',
          uptimeSec: Math.round((Date.now() - state.startedAt) / 1000),
          ports: { http: httpPort, tcp: tcpPort, udp: udpPort },
          terminals: {
            total: state.terminals.length,
            online: onlineCount,
            offline: state.terminals.length - onlineCount,
            alarm: alarmCount,
          },
          wal: {
            pendingCount: state.walPendingQueue.length,
            quarantinedCount: state.walQuarantinedCount,
            replayedTotal: state.metrics.walReplayedTotal,
            dbOutageSimulated: state.dbOutageSimulated,
          },
          walPendingCount: state.walPendingQueue.length,
          dbOutageSimulated: state.dbOutageSimulated,
          ingestStats,
          framesReceivedTotal: ingestStats.framesReceivedTotal,
          framesPersistedTotal: ingestStats.framesPersistedTotal,
          framesThrottledByPolicyTotal: ingestStats.framesThrottledByPolicyTotal,
          framesWalQueuedTotal: ingestStats.framesWalQueuedTotal,
          framesFailedTotal: ingestStats.framesFailedTotal,
          metrics: state.metrics,
        });
      }

      // ---------- 公开离线瓦片分发（隐藏 .mjs 脚本，越界 fallback 短缓存 60s） ----------
      if (pathname.startsWith('/tiles/')) {
        const rel = pathname.slice('/tiles/'.length).replace(/\.\./g, '');
        if (rel === 'metadata.json') {
          if (serveStaticFile(res, path.join(tilesDir, 'metadata.json'), { 'Cache-Control': 'public, max-age=300' })) return;
        }
        if (/^(fallback\.png|[0-9]+\/[0-9]+\/[0-9]+\.png)$/.test(rel)) {
          const targetTile = path.join(tilesDir, rel);
          if (
            targetTile.startsWith(tilesDir) &&
            serveStaticFile(res, targetTile, {
              'Cache-Control': rel === 'fallback.png' ? 'public, max-age=60' : 'public, max-age=2592000, immutable',
              'X-Offline-Tile-Source': 'local-disk',
            })
          ) {
            return;
          }
          const fallbackTile = path.join(tilesDir, 'fallback.png');
          if (
            serveStaticFile(res, fallbackTile, {
              'Cache-Control': 'public, max-age=60',
              'X-Offline-Tile-Fallback': 'true',
            })
          ) {
            return;
          }
        }
        return sendJson(res, 404, { error: 'TILE_NOT_FOUND' });
      }

      if (pathname === '/nocobase' || pathname.startsWith('/nocobase/')) {
        const nbAuth = authenticateRequest(req, urlObj, false);
        if (!nbAuth) {
          return sendJson(res, 401, { error: 'UNAUTHORIZED', message: '访问 NocoBase 数据后台前请先登录管理员账号' });
        }
        if (nbAuth.user.role !== 'global_admin' && nbAuth.user.role !== 'admin') {
          return sendJson(res, 403, { error: 'FORBIDDEN_ADMIN_ONLY', message: '仅全局管理员可访问 NocoBase 后台' });
        }
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
        res.end(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>NocoBase 1.6.15 (AGPL-3.0) 数据后台说明</title></head>
<body style="background:#f4f6f9;color:#0f172a;font-family:system-ui,sans-serif;padding:40px">
<div style="max-width:720px;margin:0 auto;background:#fff;border:1px solid #e2e8f0;border-radius:12px;padding:28px">
<h2>NocoBase 社区版 (v1.6.15 · AGPL-3.0) 数据后台入口（管理员专属鉴权通过）</h2>
<p>当前为本地一体化运行模式，所有数据查询、导出、台账维护与无代码表结构管理均已在主工作台提供。在四容器 Docker Compose 环境下，本路径由 Nginx <code>auth_request /api/v1/auth/verify-admin</code> 鉴权通过后代理至 <code>nocobase-app:80</code>（以独立 <code>nocobase_user</code> 角色连接同一 PostgreSQL 16 主库）。</p>
<p><a href="/" style="color:#2563eb">← 返回运行监控工作台</a></p></div></body></html>`);
        return;
      }

      // ---------- 认证接口 (/api/v1/auth/login | logout | me | users) ----------
      if (pathname === '/api/v1/auth/login' && req.method === 'POST') {
        const body = await readJsonBody(req);
        const acct = String(body.account || body.username || '').trim();
        const pwd = String(body.password || '');
        const user = state.users.get(acct);
        if (!user || !user.isActive || !verifyPasswordPbkdf2(pwd, user.passwordHash)) {
          return sendJson(res, 401, { error: 'INVALID_CREDENTIALS', message: '账号或密码错误' });
        }
        const token = crypto.randomBytes(32).toString('hex');
        state.sessions.set(token, {
          token,
          user,
          createdAtMs: Date.now(),
          expiresAtMs: Date.now() + 86400_000,
        });
        return sendJson(
          res,
          200,
          { ok: true, token, user: toPublicUser(user) },
          { 'Set-Cookie': `iot_session=${token}; Path=/; HttpOnly; SameSite=Lax; Max-Age=86400` }
        );
      }

      if (pathname === '/api/v1/auth/logout' && req.method === 'POST') {
        const token = extractSessionToken(req, urlObj, false);
        if (token) {
          state.sessions.delete(token);
          revokeWsClients({ token, code: 4401, reason: 'logout' });
        }
        return sendJson(
          res,
          200,
          { ok: true },
          { 'Set-Cookie': 'iot_session=; Path=/; HttpOnly; SameSite=Lax; Max-Age=0' }
        );
      }

      // ---------- 所有受保护 /api/v1/* 接口强制服务端会话鉴权（零信任 X-User-Account） ----------
      if (pathname.startsWith('/api/')) {
        const auth = authenticateRequest(req, urlObj, false);
        if (!auth) {
          return sendJson(res, 401, { error: 'UNAUTHORIZED', message: '登录会话已失效或未登录，请先登录' });
        }
        const currentUser = auth.user;

        if (pathname === '/api/v1/auth/me' && req.method === 'GET') {
          return sendJson(res, 200, { authenticated: true, user: toPublicUser(currentUser) });
        }

        // V2.0.1: 供 Nginx auth_request / Caddy forward_auth 保护 /nocobase/ 入口的管理员鉴权端点
        if (pathname === '/api/v1/auth/verify-admin' && req.method === 'GET') {
          if (currentUser.role !== 'global_admin' && currentUser.role !== 'admin') {
            return sendJson(res, 403, { error: 'FORBIDDEN_ADMIN_ONLY', message: '仅全局管理员可访问 NocoBase 后台' });
          }
          return sendJson(
            res,
            200,
            { ok: true, admin: true, account: currentUser.account, role: currentUser.role },
            { 'X-Auth-Admin-Account': currentUser.account }
          );
        }

        if (pathname === '/api/v1/auth/users') {
          if (currentUser.role !== 'global_admin') {
            return sendJson(res, 403, { error: 'FORBIDDEN_ADMIN_ONLY', message: '仅全局管理员可管理账号与权限' });
          }
          if (req.method === 'GET') {
            const list = Array.from(state.users.values()).map(toPublicUser);
            return sendJson(res, 200, { users: list, data: list });
          }
          if (req.method === 'POST') {
            const body = await readJsonBody(req);
            const acct = String(body.account || '').trim();
            const pwd = String(body.password || '');
            if (!IDENTIFIER_RE.test(acct) || pwd.length < 8) {
              return sendJson(res, 400, { error: 'INVALID_USER_INPUT', message: '账号需为小写字母数字下划线，密码至少 8 位' });
            }
            if (state.users.has(acct)) {
              return sendJson(res, 409, { error: 'USER_ALREADY_EXISTS', message: `账号 ${acct} 已存在` });
            }
            const group = body.allowedSiteGroup || 'SITE_GROUP_A';
            const newUser = {
              id: state.users.size + 1,
              account: acct,
              displayName: body.displayName || acct,
              role: group === 'ALL' ? 'global_admin' : 'site_operator',
              allowedSiteGroup: group,
              allowedSiteGroups: group === 'ALL' ? ['SITE_GROUP_A', 'SITE_GROUP_B'] : [group],
              canControl: body.canControl !== false,
              canEditNocode: Boolean(body.canEditNocode ?? group === 'ALL'),
              isActive: true,
              passwordHash: hashPasswordPbkdf2(pwd),
            };
            state.users.set(acct, newUser);
            return sendJson(res, 201, { ok: true, user: toPublicUser(newUser) });
          }
        }

        if (pathname.startsWith('/api/v1/auth/users/') && req.method === 'PATCH') {
          if (currentUser.role !== 'global_admin') {
            return sendJson(res, 403, { error: 'FORBIDDEN_ADMIN_ONLY', message: '仅全局管理员可修改账号权限' });
          }
          const targetAcct = pathname.slice('/api/v1/auth/users/'.length);
          const targetUser = state.users.get(targetAcct);
          if (!targetUser) return sendJson(res, 404, { error: 'USER_NOT_FOUND' });
          const body = await readJsonBody(req);
          let shouldRevoke = false;
          if (body.displayName !== undefined) targetUser.displayName = body.displayName;
          if (body.password && String(body.password).length >= 8) {
            targetUser.passwordHash = hashPasswordPbkdf2(String(body.password));
            shouldRevoke = true;
          }
          if (body.role !== undefined && body.role !== targetUser.role) {
            targetUser.role = String(body.role);
            shouldRevoke = true;
          }
          if (body.allowedSiteGroup && body.allowedSiteGroup !== targetUser.allowedSiteGroup) {
            targetUser.allowedSiteGroup = body.allowedSiteGroup;
            targetUser.allowedSiteGroups =
              body.allowedSiteGroup === 'ALL' ? ['SITE_GROUP_A', 'SITE_GROUP_B'] : [body.allowedSiteGroup];
            shouldRevoke = true;
          }
          if (body.canControl !== undefined && Boolean(body.canControl) !== targetUser.canControl) {
            targetUser.canControl = Boolean(body.canControl);
            shouldRevoke = true;
          }
          if (body.canEditNocode !== undefined && Boolean(body.canEditNocode) !== targetUser.canEditNocode) {
            targetUser.canEditNocode = Boolean(body.canEditNocode);
            shouldRevoke = true;
          }
          if (body.isActive !== undefined && Boolean(body.isActive) !== targetUser.isActive) {
            targetUser.isActive = Boolean(body.isActive);
            if (!targetUser.isActive) shouldRevoke = true;
          }
          if (shouldRevoke) {
            for (const [tok, sess] of state.sessions.entries()) {
              if (sess.user?.account === targetAcct) state.sessions.delete(tok);
            }
            revokeWsClients({ account: targetAcct, code: 4401, reason: 'user_permissions_or_status_changed' });
          }
          return sendJson(res, 200, { ok: true, user: toPublicUser(targetUser) });
        }

        // ---------- 1. 协议模板与预览（写操作强制要求 canEditNocode） ----------
        if (pathname === '/api/v1/protocols' && req.method === 'GET') {
          return sendJson(res, 200, { protocols: state.protocols, data: state.protocols });
        }

        if (pathname === '/api/v1/protocols' && req.method === 'POST') {
          if (!currentUser.canEditNocode) {
            return sendJson(res, 403, { error: 'NOCODE_EDIT_FORBIDDEN', message: '当前账号无协议配置修改权限' });
          }
          const body = await readJsonBody(req);
          const id = body.id || `tpl-custom-${Date.now()}`;
          const newTpl = {
            id,
            name: body.name || '自定义协议模板',
            versionType: body.versionType || body.version_type || '14+4N',
            specStatus: body.specStatus || 'pending_board_lock',
            headerHex: cleanHex(body.headerHex || body.header_hex || 'AA55') || 'AA55',
            tailHex: cleanHex(body.tailHex || body.tail_hex || '55AA') || '55AA',
            endianness: body.endianness || 'little',
            checksumAlgo: body.checksumAlgo || body.checksum_algo || 'CRC16-MODBUS',
            isActive: body.isActive ?? true,
            commands: Array.isArray(body.commands) ? body.commands : [],
            updatedAt: new Date().toISOString(),
          };
          const existIdx = state.protocols.findIndex((p) => p.id === id);
          if (existIdx >= 0) state.protocols[existIdx] = newTpl;
          else state.protocols.push(newTpl);
          for (const meta of state.activeTcpAssemblers) meta.assembler.setTemplates(state.protocols);
          return sendJson(res, 201, { ok: true, protocol: newTpl, data: newTpl });
        }

        if (pathname.startsWith('/api/v1/protocols/') && pathname !== '/api/v1/protocols/preview' && req.method === 'PUT') {
          if (!currentUser.canEditNocode) {
            return sendJson(res, 403, { error: 'NOCODE_EDIT_FORBIDDEN', message: '当前账号无协议配置修改权限' });
          }
          const tplId = pathname.slice('/api/v1/protocols/'.length);
          const body = await readJsonBody(req);
          const idx = state.protocols.findIndex((p) => p.id === tplId);
          if (idx < 0) return sendJson(res, 404, { error: `Template ${tplId} not found` });
          state.protocols[idx] = { ...state.protocols[idx], ...body, id: tplId, updatedAt: new Date().toISOString() };
          for (const meta of state.activeTcpAssemblers) meta.assembler.setTemplates(state.protocols);
          return sendJson(res, 200, { ok: true, protocol: state.protocols[idx], data: state.protocols[idx] });
        }

        if (pathname === '/api/v1/protocols/preview' && req.method === 'POST') {
          const body = await readJsonBody(req);
          const rawHex = body.rawHex || body.hex || '';
          let tpl = null;
          if (body.commands && Array.isArray(body.commands) && body.commands.length > 0) {
            tpl = {
              id: body.templateId || 'preview-inline',
              versionType: body.versionType || '14+4N',
              headerHex: body.headerHex || 'AA55',
              tailHex: body.tailHex || '55AA',
              endianness: body.endianness || 'little',
              checksumAlgo: body.checksumAlgo || 'CRC16-MODBUS',
              commands: body.commands,
            };
          } else if (body.templateId) {
            tpl = state.protocols.find((p) => p.id === body.templateId) || null;
          }
          const preview = previewHexFrames(rawHex, tpl ? [tpl] : state.protocols, { resolveDeviceBinding });
          return sendJson(res, 200, preview);
        }

        // ---------- 2. 无代码动态建表、改列与策略（写操作强制要求 canEditNocode） ----------
        if (pathname === '/api/v1/nocode/tables' && req.method === 'GET') {
          return sendJson(res, 200, { tables: state.nocodeTables, data: state.nocodeTables });
        }

        if (pathname === '/api/v1/nocode/tables' && req.method === 'POST') {
          if (!currentUser.canEditNocode) {
            return sendJson(res, 403, { error: 'NOCODE_EDIT_FORBIDDEN', message: '当前账号无建表权限' });
          }
          const body = await readJsonBody(req);
          const tableName = String(body.tableName || body.table_name || '').trim();
          if (!IDENTIFIER_RE.test(tableName)) {
            return sendJson(res, 400, { error: 'INVALID_TABLE_IDENTIFIER', message: '表英文标识须以小写字母开头，仅含小写字母数字下划线' });
          }
          if (state.nocodeTables.some((t) => t.tableName === tableName)) {
            return sendJson(res, 409, { error: 'TABLE_ALREADY_EXISTS', message: `表 ${tableName} 已存在` });
          }
          const newTable = {
            tableName,
            displayName: body.displayName || body.display_name || tableName,
            isSystem: false,
            storagePolicy: {
              mode: 'periodic',
              periodicIntervalSec: 15,
              onChangeEnabled: true,
              deltaThreshold: 0.05,
              onAlarmImmediate: true,
              retentionDays: 180,
              offlineWalBackfill: true,
              ...(body.storagePolicy || body.storage_policy || {}),
            },
            columns: Array.isArray(body.columns)
              ? body.columns.map((c, idx) => ({
                  colKey: c.colKey || c.col_key,
                  displayName: c.displayName || c.display_name || c.colKey,
                  dataType: c.dataType || c.data_type || 'number',
                  unit: c.unit || '',
                  sortOrder: c.sortOrder ?? idx + 1,
                }))
              : [],
          };
          state.nocodeTables.push(newTable);
          state.tableRows[tableName] = state.tableRows[tableName] || [];
          return sendJson(res, 201, { ok: true, table: newTable, data: newTable });
        }

        const colMatch = pathname.match(/^\/api\/v1\/nocode\/tables\/([a-z0-9_]+)\/columns(?:\/([a-z0-9_]+))?$/);
        if (colMatch) {
          if (!currentUser.canEditNocode) {
            return sendJson(res, 403, { error: 'NOCODE_EDIT_FORBIDDEN', message: '当前账号无改表结构权限' });
          }
          const [, tableName, targetColKey] = colMatch;
          const tbl = state.nocodeTables.find((t) => t.tableName === tableName);
          if (!tbl) return sendJson(res, 404, { error: `Table ${tableName} not found` });

          if (req.method === 'POST') {
            const body = await readJsonBody(req);
            const colKey = String(body.colKey || body.col_key || '').trim();
            if (!IDENTIFIER_RE.test(colKey)) {
              return sendJson(res, 400, { error: 'INVALID_COLUMN_IDENTIFIER' });
            }
            const existing = tbl.columns.find((c) => c.colKey === colKey);
            const colObj = {
              colKey,
              displayName: body.displayName || body.display_name || colKey,
              dataType: body.dataType || body.data_type || 'number',
              unit: body.unit ?? '',
              sortOrder: body.sortOrder ?? tbl.columns.length + 1,
            };
            if (existing) Object.assign(existing, colObj);
            else tbl.columns.push(colObj);

            // 支持任意 templateId + cmdHex 的一键绑定（不再写死 tpl-14n-default！）
            const bindField = body.bindFieldKey || body.fieldKey;
            if (bindField) {
              state.mappings.push({
                id: state.mappings.reduce((m, x) => Math.max(m, Number(x.id)), 0) + 1,
                templateId: body.templateId || body.template_id || 'tpl-14n-default',
                cmdHex: cleanHex(body.cmdHex || body.cmd_hex || '0001'),
                fieldKey: bindField,
                targetTable: tableName,
                targetColumn: colKey,
                syncToLedgerGps: Boolean(body.syncToLedgerGps),
              });
            }
            return sendJson(res, 201, { ok: true, column: colObj, table: tbl });
          }

          if (req.method === 'PATCH' || req.method === 'PUT') {
            const body = await readJsonBody(req);
            const col = tbl.columns.find((c) => c.colKey === targetColKey);
            if (!col) return sendJson(res, 404, { error: `Column ${targetColKey} not found` });
            if (body.newColKey && body.newColKey !== targetColKey) {
              if (!IDENTIFIER_RE.test(body.newColKey)) return sendJson(res, 400, { error: 'INVALID_COLUMN_IDENTIFIER' });
              for (const m of state.mappings) {
                if (m.targetTable === tableName && m.targetColumn === targetColKey) m.targetColumn = body.newColKey;
              }
              col.colKey = body.newColKey;
            }
            if (body.displayName !== undefined || body.display_name !== undefined) {
              col.displayName = body.displayName ?? body.display_name;
            }
            const reqDataType = body.dataType ?? body.data_type;
            if (reqDataType !== undefined && String(reqDataType).trim() !== '') {
              const normReqType = String(reqDataType).trim().toLowerCase();
              const normCurType = String(col.dataType || 'number').trim().toLowerCase();
              if (normReqType !== normCurType) {
                return sendJson(res, 400, {
                  error: 'UNSUPPORTED_COLUMN_TYPE_CHANGE',
                  code: 'UNSUPPORTED_COLUMN_TYPE_CHANGE',
                  message: `已有物理列 ${targetColKey} 不支持直接修改数据类型 (${col.dataType} -> ${reqDataType})，请新增列并重新配置映射`,
                });
              }
            }
            if (body.unit !== undefined) col.unit = body.unit;
            return sendJson(res, 200, { ok: true, column: col, table: tbl });
          }

          if (req.method === 'DELETE' && targetColKey) {
            tbl.columns = tbl.columns.filter((c) => c.colKey !== targetColKey);
            state.mappings = state.mappings.filter((m) => !(m.targetTable === tableName && m.targetColumn === targetColKey));
            return sendJson(res, 200, { ok: true, table: tbl });
          }
        }

        const policyMatch = pathname.match(/^\/api\/v1\/nocode\/tables\/([a-z0-9_]+)\/policy$/);
        if (policyMatch && (req.method === 'PUT' || req.method === 'POST')) {
          if (!currentUser.canEditNocode) {
            return sendJson(res, 403, { error: 'NOCODE_EDIT_FORBIDDEN', message: '当前账号无存储策略修改权限' });
          }
          const [, tableName] = policyMatch;
          const tbl = state.nocodeTables.find((t) => t.tableName === tableName);
          if (!tbl) return sendJson(res, 404, { error: `Table ${tableName} not found` });
          const body = await readJsonBody(req);
          const sp = body.storagePolicy || body;
          tbl.storagePolicy = {
            ...tbl.storagePolicy,
            ...sp,
            periodicIntervalSec: Number(sp.periodicIntervalSec ?? sp.interval_sec ?? tbl.storagePolicy.periodicIntervalSec ?? 15),
            onChangeEnabled: Boolean(sp.onChangeEnabled ?? sp.on_change_enabled ?? tbl.storagePolicy.onChangeEnabled ?? true),
            retentionDays: Number(sp.retentionDays ?? sp.retention_days ?? tbl.storagePolicy.retentionDays ?? 180),
          };
          return sendJson(res, 200, { ok: true, storagePolicy: tbl.storagePolicy, table: tbl });
        }

        // ---------- 3. 字段映射 (/api/v1/mappings) ----------
        if (pathname === '/api/v1/mappings' && req.method === 'GET') {
          return sendJson(res, 200, { mappings: state.mappings, data: state.mappings });
        }

        if (pathname === '/api/v1/mappings' && req.method === 'POST') {
          if (!currentUser.canEditNocode) {
            return sendJson(res, 403, { error: 'NOCODE_EDIT_FORBIDDEN', message: '当前账号无字段映射修改权限' });
          }
          const body = await readJsonBody(req);
          const entry = {
            id: state.mappings.reduce((m, x) => Math.max(m, Number(x.id)), 0) + 1,
            templateId: body.templateId || body.template_id || 'tpl-14n-default',
            cmdHex: cleanHex(body.cmdHex || body.cmd_hex || '0001'),
            fieldKey: body.fieldKey || body.field_key,
            targetTable: body.targetTable || body.target_table || 'telemetry_records',
            targetColumn: body.targetColumn || body.target_column,
            syncToLedgerGps: Boolean(body.syncToLedgerGps ?? body.sync_to_ledger_gps),
          };
          const dupIdx = state.mappings.findIndex(
            (m) =>
              m.templateId === entry.templateId &&
              cleanHex(m.cmdHex) === entry.cmdHex &&
              m.fieldKey === entry.fieldKey &&
              m.targetTable === entry.targetTable &&
              m.targetColumn === entry.targetColumn
          );
          if (dupIdx >= 0) state.mappings[dupIdx] = { ...state.mappings[dupIdx], ...entry };
          else state.mappings.push(entry);
          return sendJson(res, 201, { ok: true, mapping: entry, mappings: state.mappings });
        }

        if (pathname.startsWith('/api/v1/mappings/') && req.method === 'DELETE') {
          if (!currentUser.canEditNocode) {
            return sendJson(res, 403, { error: 'NOCODE_EDIT_FORBIDDEN' });
          }
          const id = Number(pathname.slice('/api/v1/mappings/'.length));
          state.mappings = state.mappings.filter((m) => Number(m.id) !== id);
          return sendJson(res, 200, { ok: true, mappings: state.mappings });
        }

        // ---------- 4. 四级关联台账 CRUD（严格按登录会话站点组过滤） ----------
        const ledgerMatch = pathname.match(/^\/api\/v1\/ledgers\/([a-z_]+)(?:\/([^/]+))?$/);
        if (ledgerMatch) {
          const [, entity, itemId] = ledgerMatch;
          const allowedGroups = currentUser.allowedSiteGroups;
          const allowedSites = state.sites.filter((s) => allowedGroups.includes(s.siteGroup));
          const allowedSiteIds = new Set(allowedSites.map((s) => Number(s.id)));
          const allowedProjectIds = new Set(allowedSites.map((s) => Number(s.projectId)));

          const stripPrivate = ({ _simExecutedSeqs, _simActuatorExecCount, _simSessionId, _simSeqCounter, _lastWireSessionId, ...pub }) => pub;

          if (req.method === 'GET') {
            if (entity === 'projects') {
              const data = currentUser.role === 'global_admin' ? state.projects : state.projects.filter((p) => allowedProjectIds.has(Number(p.id)));
              return sendJson(res, 200, { account: currentUser.account, data, projects: data });
            }
            if (entity === 'sites') {
              return sendJson(res, 200, { account: currentUser.account, data: allowedSites, sites: allowedSites });
            }
            if (entity === 'terminals') {
              const data = state.terminals.filter((t) => allowedGroups.includes(t.siteGroup)).map(stripPrivate);
              return sendJson(res, 200, { account: currentUser.account, total: data.length, data, terminals: data });
            }
            if (entity === 'maintenance_records') {
              const data = state.maintenanceRecords.filter(
                (r) => allowedGroups.includes(r.siteGroup) || allowedSiteIds.has(Number(r.siteId))
              );
              return sendJson(res, 200, { account: currentUser.account, data, records: data });
            }
            return sendJson(res, 404, { error: `Unknown ledger entity: ${entity}` });
          }

          if (req.method === 'POST') {
            const body = await readJsonBody(req);
            if (entity === 'projects') {
              if (currentUser.role !== 'global_admin') {
                return sendJson(res, 403, { error: 'FORBIDDEN_ADMIN_ONLY' });
              }
              const item = {
                id: state.projects.reduce((m, p) => Math.max(m, Number(p.id)), 0) + 1,
                code: body.code || `PRJ-${Date.now().toString().slice(-4)}`,
                name: body.name || '新建项目',
                region: body.region || '',
                ownerOrg: body.ownerOrg || body.owner_org || '',
                remark: body.remark || '',
              };
              state.projects.push(item);
              return sendJson(res, 201, { ok: true, data: item });
            }
            if (entity === 'sites') {
              const sg = body.siteGroup || body.site_group || allowedGroups[0];
              if (!allowedGroups.includes(sg)) return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
              const item = {
                id: state.sites.reduce((m, s) => Math.max(m, Number(s.id)), 0) + 1,
                projectId: Number(body.projectId ?? body.project_id ?? 1),
                code: body.code || `SITE-${Date.now().toString().slice(-4)}`,
                name: body.name || '新建站点',
                address: body.address || '',
                siteGroup: sg,
                contactPerson: body.contactPerson || body.contact_person || '',
              };
              state.sites.push(item);
              return sendJson(res, 201, { ok: true, data: item });
            }
            if (entity === 'terminals') {
              const site = getSiteById(body.siteId ?? body.site_id ?? allowedSites[0]?.id ?? 101);
              if (!allowedGroups.includes(site.siteGroup)) return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
              const addr = normalizeDeviceAddr(body.deviceAddr || body.device_addr);
              const hasCoord = body.lon !== undefined && body.lon !== null && body.lon !== '' && body.lat !== undefined && body.lat !== null && body.lat !== '';
              const protoVer = body.protocolVersion || body.protocol_version || '14+4N';
              const item = {
                id: state.terminals.reduce((m, t) => Math.max(m, Number(t.id)), 0) + 1,
                deviceAddr: addr,
                name: body.name || `终端 ${addr}`,
                projectId: Number(body.projectId ?? site.projectId),
                siteId: site.id,
                siteGroup: site.siteGroup,
                siteName: site.name,
                protocolVersion: protoVer,
                templateId: body.templateId || body.template_id || (protoVer === '10+4N' ? 'tpl-10n-legacy' : 'tpl-14n-default'),
                lon: hasCoord ? Number(body.lon) : null,
                lat: hasCoord ? Number(body.lat) : null,
                coordSystem: body.coordSystem || 'WGS84',
                manualCoordOverride: Boolean(body.manualCoordOverride ?? body.manual_coord_override ?? false),
                locationUpdatedAt: hasCoord ? new Date().toISOString() : null,
                onlineStatus: body.onlineStatus || 'offline',
                alarmActive: false,
                alarmCode: null,
                alarmMessage: '',
                lastSeenAt: null,
                firmwareVer: body.firmwareVer || 'v2.4.1',
                remark: body.remark || '',
                latestMetrics: {},
                _simSessionId: `sim-new-${addr}`,
                _simSeqCounter: 0,
                _simExecutedSeqs: new Map(),
                _simActuatorExecCount: 0,
              };
              state.terminals.push(item);
              state.terminalsByAddr.set(addr, item);
              return sendJson(res, 201, { ok: true, data: stripPrivate(item) });
            }
            if (entity === 'maintenance_records') {
              const term =
                state.terminals.find((t) => Number(t.id) === Number(body.terminalId ?? body.terminal_id)) ||
                (body.deviceAddr ? state.terminalsByAddr.get(normalizeDeviceAddr(body.deviceAddr)) : null);
              const site = getSiteById(body.siteId ?? body.site_id ?? term?.siteId ?? allowedSites[0]?.id ?? 101);
              if (!allowedGroups.includes(site.siteGroup)) return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
              const rec = {
                id: state.maintenanceRecords.reduce((m, r) => Math.max(m, Number(r.id)), 500) + 1,
                terminalId: Number(body.terminalId ?? term?.id ?? 1),
                deviceAddr: body.deviceAddr || term?.deviceAddr || '',
                siteId: site.id,
                siteGroup: site.siteGroup,
                maintainer: body.maintainer || currentUser.displayName || currentUser.account,
                recordType: body.recordType || body.record_type || '现场巡检',
                summary: body.summary || '',
                handledAt: body.handledAt || new Date().toISOString(),
              };
              state.maintenanceRecords.unshift(rec);
              return sendJson(res, 201, { ok: true, data: rec });
            }
          }

          if ((req.method === 'PUT' || req.method === 'PATCH') && itemId) {
            const body = await readJsonBody(req);
            if (entity === 'terminals') {
              const term =
                state.terminals.find((t) => String(t.id) === itemId) ||
                state.terminalsByAddr.get(normalizeDeviceAddr(itemId));
              if (!term) return sendJson(res, 404, { error: 'Terminal not found' });
              if (!allowedGroups.includes(term.siteGroup)) return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
              if (body.name !== undefined) term.name = body.name;
              if (body.remark !== undefined) term.remark = body.remark;
              if (body.protocolVersion !== undefined) term.protocolVersion = body.protocolVersion;
              if (body.templateId !== undefined) term.templateId = body.templateId;
              if (body.lon !== undefined) term.lon = body.lon === null || body.lon === '' ? null : Number(body.lon);
              if (body.lat !== undefined) term.lat = body.lat === null || body.lat === '' ? null : Number(body.lat);
              if (body.manualCoordOverride !== undefined || body.manual_coord_override !== undefined) {
                term.manualCoordOverride = Boolean(body.manualCoordOverride ?? body.manual_coord_override);
              }
              if (term.lon !== null && term.lat !== null && (body.lon !== undefined || body.lat !== undefined)) {
                term.locationUpdatedAt = new Date().toISOString();
              }
              return sendJson(res, 200, { ok: true, data: stripPrivate(term) });
            }
            const listMap = { projects: state.projects, sites: state.sites, maintenance_records: state.maintenanceRecords };
            const arr = listMap[entity];
            if (!arr) return sendJson(res, 404, { error: 'Unknown entity' });
            const target = arr.find((x) => String(x.id) === itemId);
            if (!target) return sendJson(res, 404, { error: 'Record not found' });
            if (target.siteGroup && !allowedGroups.includes(target.siteGroup)) return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
            Object.assign(target, body, { id: target.id });
            return sendJson(res, 200, { ok: true, data: target });
          }

          if (req.method === 'DELETE' && itemId) {
            const listKey = entity === 'maintenance_records' ? 'maintenanceRecords' : ['projects', 'sites', 'terminals'].includes(entity) ? entity : null;
            if (!listKey) return sendJson(res, 404, { error: 'Unknown entity' });
            const idx = state[listKey].findIndex((x) => String(x.id) === itemId);
            if (idx < 0) return sendJson(res, 404, { error: 'Record not found' });
            const item = state[listKey][idx];
            if (item.siteGroup && !allowedGroups.includes(item.siteGroup)) return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
            state[listKey].splice(idx, 1);
            if (entity === 'terminals') state.terminalsByAddr.delete(item.deviceAddr);
            return sendJson(res, 200, { ok: true });
          }
        }

        // ---------- 5. 无代码查询与全量流式 CSV 导出 (#13) ----------
        if (pathname === '/api/v1/query/execute' && req.method === 'POST') {
          const body = await readJsonBody(req);
          const result = executeScopedQuery(currentUser, body);
          return sendJson(res, 200, result);
        }

        if (pathname === '/api/v1/query/export' && (req.method === 'POST' || req.method === 'GET')) {
          const body = req.method === 'POST' ? await readJsonBody(req) : Object.fromEntries(urlObj.searchParams.entries());
          const result = executeScopedQuery(currentUser, { ...body, forExport: true });

          const baseCols = [
            { key: 'recordedAt', label: '采集时间(recorded_at)' },
            { key: 'deviceAddr', label: '终端地址(device_addr)' },
            { key: 'terminalName', label: '终端名称' },
            { key: 'siteName', label: '所属站点' },
            { key: 'siteGroup', label: '站点权限组' },
          ];
          const dynCols =
            result.columns.length > 0
              ? result.columns.map((c) => ({ key: c.colKey, label: `${c.displayName}${c.unit ? '(' + c.unit + ')' : ''}` }))
              : [];
          const allCols =
            result.tableName === 'maintenance_records'
              ? [
                  { key: 'id', label: '记录ID' },
                  { key: 'deviceAddr', label: '终端地址' },
                  { key: 'siteGroup', label: '站点分组' },
                  { key: 'maintainer', label: '检修人' },
                  { key: 'recordType', label: '类型' },
                  { key: 'summary', label: '检修内容' },
                  { key: 'handledAt', label: '处理时间' },
                ]
              : [...baseCols, ...dynCols];

          const fileName = `${result.tableName}_${currentUser.account}_${new Date().toISOString().slice(0, 10)}.csv`;
          res.writeHead(200, {
            'Content-Type': 'text/csv; charset=utf-8',
            'Content-Disposition': `attachment; filename="${fileName}"`,
            'X-Export-Row-Count': String(result.rows.length),
            'X-Export-Account': currentUser.account,
          });
          // 流式分块写出 UTF-8 BOM + 全量行（支持万行以上导出零内存暴涨）
          res.write('\uFEFF' + allCols.map((c) => escapeCsvCellSafe(c.label)).join(',') + '\r\n');
          for (const row of result.rows) {
            res.write(allCols.map((c) => escapeCsvCellSafe(row[c.key])).join(',') + '\r\n');
          }
          res.end();
          return;
        }

        // ---------- 6. 秒级实时快照 ----------
        if (pathname === '/api/v1/realtime/snapshots' && req.method === 'GET') {
          const allowedGroups = currentUser.allowedSiteGroups;
          const snapshots = state.terminals
            .filter((t) => allowedGroups.includes(t.siteGroup))
            .map(({ _simExecutedSeqs, _simActuatorExecCount, _simSessionId, _simSeqCounter, _lastWireSessionId, ...pub }) => pub);
          return sendJson(res, 200, {
            account: currentUser.account,
            timestamp: new Date().toISOString(),
            walPendingCount: state.walPendingQueue.length,
            total: snapshots.length,
            snapshots,
            terminals: snapshots,
          });
        }

        // ---------- 7. 远程控制下发：严格设备绑定、能力校验、会话纪元隔离与 409 防盲控 (#1,#4,#5,#7) ----------
        if (pathname === '/api/v1/commands/send' && req.method === 'POST') {
          if (!currentUser.canControl) {
            return sendJson(res, 403, { error: 'CONTROL_PERMISSION_FORBIDDEN', message: '当前账号无远程控制权限' });
          }
          const body = await readJsonBody(req);
          const rawAddr = body.deviceAddr ?? body.device_addr;
          // #1 修复：严禁在缺失 deviceAddr 时静默回退到 0x0101！
          if (!rawAddr || String(rawAddr).trim() === '') {
            return sendJson(res, 400, { error: 'MISSING_DEVICE_ADDR', message: '控制请求必须明确指定目标设备地址 deviceAddr' });
          }

          const addr = normalizeDeviceAddr(rawAddr);
          const term = state.terminalsByAddr.get(addr);
          if (!term) {
            return sendJson(res, 404, { error: 'TERMINAL_NOT_FOUND', message: `终端 ${addr} 不存在` });
          }

          if (!isSiteGroupAllowed(currentUser, term.siteGroup)) {
            return sendJson(res, 403, {
              error: 'SITE_GROUP_CONTROL_FORBIDDEN',
              message: `账号 ${currentUser.account} 无权控制 ${term.siteGroup} 所属终端 ${addr}`,
            });
          }

          // Addendum 修复：禁止调用方覆盖终端台账绑定的协议版本或模板！
          if (body.protocolVersion && body.protocolVersion !== term.protocolVersion) {
            return sendJson(res, 400, {
              error: 'PROTOCOL_OVERRIDE_FORBIDDEN',
              message: `禁止覆盖终端已绑定协议版本 (${term.protocolVersion})`,
            });
          }

          // V2.0.1: 100% 模板驱动控制校验 — 严禁任何硬编码设备能力假设、严禁隐式补填任何控制槽位！
          const boundTpl =
            state.protocols.find((p) => p.id === term.templateId) ||
            state.protocols.find((p) => p.versionType === term.protocolVersion);
          const is14 = term.protocolVersion === '14+4N';
          const downlinkCmds = (boundTpl?.commands || []).filter((c) => {
            const cNum = parseInt(cleanHex(c.cmdHex || c.cmd_hex || '0') || '0', 16);
            return normalizeCommandDirection(c.direction, cNum, Boolean(c.isReceipt), Boolean(c.isControl)) === 'downlink';
          });

          if (downlinkCmds.length === 0) {
            return sendJson(res, 400, {
              error: 'NO_CONTROL_COMMANDS_DECLARED',
              code: 'NO_CONTROL_COMMANDS_DECLARED',
              message: `终端 ${addr} 绑定的协议模板 (${boundTpl?.id || term.templateId}) 未声明任何下行控制命令（纯监测只读设备禁止下发控制）`,
            });
          }

          let downCmdDef = null;
          const reqCmdClean = cleanHex(body.cmdHex || body.cmd_hex || '');
          if (reqCmdClean) {
            downCmdDef = downlinkCmds.find((c) => cleanHex(c.cmdHex || c.cmd_hex) === reqCmdClean) || null;
            if (!downCmdDef) {
              return sendJson(res, 400, {
                error: 'COMMAND_NOT_DECLARED',
                code: 'COMMAND_NOT_DECLARED',
                message: `命令 0x${reqCmdClean} 未在终端 ${addr} 绑定的协议模板 (${boundTpl.id}) 中声明为下行控制命令`,
              });
            }
          } else if (downlinkCmds.length === 1) {
            downCmdDef = downlinkCmds[0];
          } else if (body.action) {
            downCmdDef = downlinkCmds.find((c) => Array.isArray(c.capabilities) && c.capabilities.includes(body.action)) || null;
            if (!downCmdDef) {
              return sendJson(res, 400, {
                error: 'CAPABILITY_UNSUPPORTED',
                code: 'CAPABILITY_UNSUPPORTED',
                message: `终端 ${addr} 绑定模板不支持动作 ${body.action}`,
              });
            }
          } else {
            return sendJson(res, 400, {
              error: 'COMMAND_CMD_HEX_REQUIRED',
              code: 'COMMAND_CMD_HEX_REQUIRED',
              message: `终端 ${addr} 绑定模板包含多条下行控制命令，请明确指定 cmdHex`,
            });
          }

          const declaredSlots = [...(downCmdDef.slots || downCmdDef.fields || [])].sort(
            (a, b) => Number(a.slotIndex ?? 0) - Number(b.slotIndex ?? 0)
          );
          const capabilities = Array.isArray(downCmdDef.capabilities) ? downCmdDef.capabilities : [];
          const hasPressureSlot = declaredSlots.some((s) => (s.fieldKey || s.key) === 'target_pressure');
          const wantsSetPressure =
            body.action === 'set_pressure' ||
            (!hasPressureSlot &&
              (body.targetPressure !== undefined ||
                body.params?.targetPressure !== undefined ||
                body.params?.target_pressure !== undefined));
          if (wantsSetPressure && !hasPressureSlot && !capabilities.includes('set_pressure')) {
            return sendJson(res, 400, {
              error: 'CAPABILITY_UNSUPPORTED',
              code: 'CAPABILITY_UNSUPPORTED',
              message: `终端 ${addr} (${term.protocolVersion}) 命令 0x${cleanHex(downCmdDef.cmdHex || downCmdDef.cmd_hex)} 不支持远程设定压力`,
            });
          }

          // 同时检查在线状态与真实活跃传输会话 (#1 & #5)
          const activeSessionId = getActiveSessionIdForDevice(addr);
          if (term.onlineStatus !== 'online' || !activeSessionId) {
            const rejectedEntry = {
              id: ++state.commandLogIdCounter,
              commandUid: `CMD-REJ-${state.commandLogIdCounter}`,
              deviceAddr: addr,
              protocolVersion: term.protocolVersion,
              cmdHex: '0x' + cleanHex(downCmdDef.cmdHex || downCmdDef.cmd_hex).padStart(4, '0'),
              seqId: 0,
              sessionId: null,
              actionLabel: body.actionLabel || '离线控制拦截',
              receiptStatus: 'rejected_offline',
              receiptLabel: RECEIPT_LABELS.rejected_offline,
              retryCount: 0,
              issuedBy: currentUser.account, // 强制取自服务端会话！
              issuedAt: new Date().toISOString(),
              confirmedAt: null,
            };
            state.commandLogs.unshift(rejectedEntry);
            return sendJson(res, 409, {
              error: 'TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN',
              code: 'TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN',
              message: `终端 ${term.name} (${addr}) 当前离线或无活跃连接会话，严禁盲控下发！`,
              receiptStatus: 'rejected_offline',
              receiptLabel: RECEIPT_LABELS.rejected_offline,
              command: rejectedEntry,
            });
          }

          // 严格逐槽位校验：所有模板声明槽位必须显式传入且符合数据类型与 [min, max] / switch 范围，严禁隐式补全默认值！
          const isRetryReq = is14 && Boolean(body.retryCommandUid || body.retryOfCommandUid || body.seqId);
          let cmdRecord = null;
          if (isRetryReq) {
            const retryUid = body.retryCommandUid || body.retryOfCommandUid;
            const existing = state.commandLogs.find(
              (c) =>
                (retryUid && c.commandUid === retryUid) ||
                (body.seqId && c.deviceAddr === addr && c.seqId === Number(body.seqId))
            );
            if (existing) {
              if (existing.sessionId && existing.sessionId !== activeSessionId) {
                return sendJson(res, 409, {
                  error: 'SESSION_CHANGED_RETRY_FORBIDDEN',
                  code: 'SESSION_CHANGED_RETRY_FORBIDDEN',
                  message: '设备连接已重连产生新会话，严禁将旧连接上的控制指令跨会话重发',
                });
              }
              existing.retryCount = (existing.retryCount || 0) + 1;
              cmdRecord = existing;
            }
          }

          const cmdCodeClean = cleanHex(downCmdDef.cmdHex || downCmdDef.cmd_hex).padStart(4, '0');
          let slots = [];
          const resolvedSlotParams = {};

          if (!cmdRecord) {
            if (Array.isArray(body.slotValues) && body.slotValues.length !== declaredSlots.length) {
              return sendJson(res, 400, {
                error: 'MISSING_REQUIRED_SLOTS',
                code: 'MISSING_REQUIRED_SLOTS',
                message: `命令 0x${cmdCodeClean} 要求精确传入 ${declaredSlots.length} 个控制槽位，实际收到 ${body.slotValues.length} 个`,
              });
            }
            if (Array.isArray(body.slots) && body.slots.length !== declaredSlots.length) {
              return sendJson(res, 400, {
                error: 'MISSING_REQUIRED_SLOTS',
                code: 'MISSING_REQUIRED_SLOTS',
                message: `命令 0x${cmdCodeClean} 要求精确传入 ${declaredSlots.length} 个控制槽位，实际收到 ${body.slots.length} 个`,
              });
            }

            const paramsBag = {
              ...(body.payload && typeof body.payload === 'object' ? body.payload : {}),
              ...(body.params && typeof body.params === 'object' ? body.params : {}),
              ...(body.slotValues && !Array.isArray(body.slotValues) && typeof body.slotValues === 'object' ? body.slotValues : {}),
            };

            const lookupSlotValue = (slotDef, idx) => {
              if (Array.isArray(body.slotValues)) return body.slotValues[idx];
              if (Array.isArray(body.slots)) {
                const sObj = body.slots[idx];
                return sObj && typeof sObj === 'object' ? sObj.value : sObj;
              }
              const fk = slotDef.fieldKey || slotDef.key;
              const camel = snakeToCamel(fk);
              const keysToTry = [fk, camel];
              for (const k of keysToTry) {
                if (!k) continue;
                if (paramsBag[k] !== undefined && paramsBag[k] !== null && paramsBag[k] !== '') return paramsBag[k];
                if (body[k] !== undefined && body[k] !== null && body[k] !== '') return body[k];
              }
              return undefined;
            };

            for (let i = 0; i < declaredSlots.length; i++) {
              const sDef = declaredSlots[i];
              const fk = sDef.fieldKey || sDef.key || `slot_${i}`;
              const label = sDef.label || sDef.name || fk;
              const rawVal = lookupSlotValue(sDef, i);
              if (rawVal === undefined || rawVal === null || rawVal === '') {
                return sendJson(res, 400, {
                  error: 'MISSING_REQUIRED_SLOTS',
                  code: 'MISSING_REQUIRED_SLOTS',
                  message: `命令 0x${cmdCodeClean} 缺少必填槽位 [${i}] ${fk} (${label})，严禁隐式补填默认值`,
                });
              }
              const numVal = Number(rawVal);
              if (!Number.isFinite(numVal)) {
                return sendJson(res, 400, {
                  error: 'INVALID_COMMAND_PARAMS',
                  code: 'INVALID_COMMAND_PARAMS',
                  message: `槽位 [${i}] ${fk} (${label}) 含非法非有限数值`,
                });
              }
              const dt = sDef.dataType || sDef.data_type || 'float32';
              const widget = sDef.controlWidget || sDef.controlKind || '';
              if (widget === 'switch') {
                const enumKeys = sDef.enumLabels && typeof sDef.enumLabels === 'object' ? Object.keys(sDef.enumLabels) : ['0', '1'];
                if (!Number.isInteger(numVal) || !enumKeys.includes(String(numVal))) {
                  return sendJson(res, 400, {
                    error: 'PARAM_OUT_OF_RANGE',
                    code: 'PARAM_OUT_OF_RANGE',
                    message: `开关槽位 [${i}] ${fk} (${label}) 仅允许枚举值 [${enumKeys.join(', ')}]，收到 ${numVal}`,
                  });
                }
              } else if (sDef.enumLabels && typeof sDef.enumLabels === 'object' && Object.keys(sDef.enumLabels).length > 0) {
                const enumKeys = Object.keys(sDef.enumLabels);
                if (!enumKeys.includes(String(numVal))) {
                  return sendJson(res, 400, {
                    error: 'PARAM_OUT_OF_RANGE',
                    code: 'PARAM_OUT_OF_RANGE',
                    message: `枚举槽位 [${i}] ${fk} (${label}) 允许值 [${enumKeys.join(', ')}]，收到 ${numVal}`,
                  });
                }
              }
              if (dt === 'uint32' && (!Number.isInteger(numVal) || numVal < 0 || numVal > 0xffffffff)) {
                return sendJson(res, 400, {
                  error: 'PARAM_OUT_OF_RANGE',
                  code: 'PARAM_OUT_OF_RANGE',
                  message: `无符号整型槽位 [${i}] ${fk} 数值越界: ${numVal}`,
                });
              }
              if (dt === 'int32' && (!Number.isInteger(numVal) || numVal < -2147483648 || numVal > 2147483647)) {
                return sendJson(res, 400, {
                  error: 'PARAM_OUT_OF_RANGE',
                  code: 'PARAM_OUT_OF_RANGE',
                  message: `有符号整型槽位 [${i}] ${fk} 数值越界: ${numVal}`,
                });
              }
              if (sDef.min !== undefined && sDef.min !== null && numVal < Number(sDef.min)) {
                return sendJson(res, 400, {
                  error: 'PARAM_OUT_OF_RANGE',
                  code: 'PARAM_OUT_OF_RANGE',
                  message: `槽位 [${i}] ${fk} (${label}) 数值 ${numVal} 小于下限 ${sDef.min}`,
                });
              }
              if (sDef.max !== undefined && sDef.max !== null && numVal > Number(sDef.max)) {
                return sendJson(res, 400, {
                  error: 'PARAM_OUT_OF_RANGE',
                  code: 'PARAM_OUT_OF_RANGE',
                  message: `槽位 [${i}] ${fk} (${label}) 数值 ${numVal} 大于上限 ${sDef.max}`,
                });
              }
              resolvedSlotParams[fk] = numVal;
              slots.push({ type: dt, value: numVal });
            }
          }

          let seqId = 0;
          if (is14) {
            if (cmdRecord) {
              seqId = cmdRecord.seqId;
            } else {
              const curSeq = state.perDeviceSeqCounter.get(addr) || 100;
              seqId = (curSeq % 65535) + 1;
              state.perDeviceSeqCounter.set(addr, seqId);
            }
          }

          const downlinkBuf = cmdRecord
            ? Buffer.from(cleanHex(cmdRecord.rawHex), 'hex')
            : encodeFrame({
                versionType: is14 ? '14+4N' : '10+4N',
                headerHex: boundTpl?.headerHex || 'AA55',
                tailHex: boundTpl?.tailHex || '55AA',
                endianness: boundTpl?.endianness || 'little',
                checksumAlgo: boundTpl?.checksumAlgo || 'CRC16-MODBUS',
                deviceAddr: addr,
                cmd: parseInt(cmdCodeClean, 16),
                seqId,
                slots,
              });

          const nowMs = Date.now();
          if (!cmdRecord) {
            const prevActive = state.activeCommandsByDevice.get(addr);
            if (prevActive && prevActive.seqId > 0 && prevActive.seqId !== seqId) {
              let set = state.staleOrFinishedSeqByDevice.get(addr);
              if (!set) {
                set = new Set();
                state.staleOrFinishedSeqByDevice.set(addr, set);
              }
              set.add(prevActive.seqId);
            }
            const compatParams = { ...resolvedSlotParams };
            if (resolvedSlotParams.pump_switch !== undefined) compatParams.pumpSwitch = resolvedSlotParams.pump_switch;
            if (resolvedSlotParams.target_pressure !== undefined) compatParams.targetPressure = resolvedSlotParams.target_pressure;
            const pairedAckHex = cleanHex(downCmdDef.pairedAckCmdHex || downCmdDef.pairedCmdHex || '');
            cmdRecord = {
              id: ++state.commandLogIdCounter,
              commandUid: `CMD-${is14 ? '14N' : '10N'}-${String(state.commandLogIdCounter).padStart(4, '0')}`,
              deviceAddr: addr,
              protocolVersion: is14 ? '14+4N' : '10+4N',
              templateId: boundTpl?.id || term.templateId,
              cmdHex: '0x' + cmdCodeClean,
              pairedAckCmdHex: pairedAckHex || null,
              seqId,
              sessionId: activeSessionId,
              actionLabel: body.actionLabel || downCmdDef.name || `控制下发 0x${cmdCodeClean}`,
              params: compatParams,
              slotParams: resolvedSlotParams,
              _slotDefs: declaredSlots,
              rawHex: bufferToHex(downlinkBuf),
              receiptStatus: 'pending',
              receiptLabel: RECEIPT_LABELS.pending,
              stateVersion: 1,
              retryCount: 0,
              issuedBy: currentUser.account, // 强制使用服务端登录身份
              issuedAtMs: nowMs,
              issuedAt: new Date(nowMs).toISOString(),
              confirmedAt: null,
            };
            state.commandLogs.unshift(cmdRecord);
            state.activeCommandsByDevice.set(addr, cmdRecord);
          } else if (cmdRecord.receiptStatus === 'unknown_or_timeout') {
            cmdRecord.receiptStatus = 'pending';
            cmdRecord.receiptLabel = RECEIPT_LABELS.pending;
            cmdRecord.stateVersion = (cmdRecord.stateVersion || 1) + 1;
            state.activeCommandsByDevice.set(addr, cmdRecord);
          }

          const stripCmdPrivate = ({ _slotDefs, ...pub }) => pub;

          const timeoutMs = body.simulateTimeout
            ? Math.min(180, Math.max(60, Number(body.timeoutMs ?? 120)))
            : Math.min(30_000, Math.max(80, Number(body.timeoutMs ?? 2500)));

          // V2.0.1: 先注册 waiter（在写 TCP/UDP 之前！），杜绝 <1ms 极速回执竞态！
          let waitPromise = null;
          if (body.waitForReceipt !== false && cmdRecord.receiptStatus === 'pending') {
            waitPromise = new Promise((resolve) => {
              const timer = setTimeout(() => {
                state.pendingCommandWaiters.delete(cmdRecord.commandUid);
                if (!isTerminalReceiptStatus(cmdRecord.receiptStatus)) {
                  cmdRecord.receiptStatus = 'unknown_or_timeout';
                  cmdRecord.receiptLabel = RECEIPT_LABELS.unknown_or_timeout;
                  cmdRecord.stateVersion = (cmdRecord.stateVersion || 1) + 1;
                  let set = state.staleOrFinishedSeqByDevice.get(addr);
                  if (!set) {
                    set = new Set();
                    state.staleOrFinishedSeqByDevice.set(addr, set);
                  }
                  if (cmdRecord.seqId > 0) set.add(cmdRecord.seqId);
                  broadcastWs((u) => (isSiteGroupAllowed(u, term.siteGroup) ? { type: 'command_receipt', command: stripCmdPrivate(cmdRecord) } : null));
                }
                resolve(cmdRecord);
              }, timeoutMs);
              state.pendingCommandWaiters.set(cmdRecord.commandUid, { resolve, timer });
            });
          } else if (body.waitForReceipt === false && cmdRecord.receiptStatus === 'pending') {
            const asyncTimer = setTimeout(() => {
              if (!isTerminalReceiptStatus(cmdRecord.receiptStatus)) {
                cmdRecord.receiptStatus = 'unknown_or_timeout';
                cmdRecord.receiptLabel = RECEIPT_LABELS.unknown_or_timeout;
                cmdRecord.stateVersion = (cmdRecord.stateVersion || 1) + 1;
              }
              state.pendingCommandWaiters.delete(cmdRecord.commandUid);
            }, timeoutMs);
            state.pendingCommandWaiters.set(cmdRecord.commandUid, {
              resolve: () => clearTimeout(asyncTimer),
              timer: asyncTimer,
            });
          }

          const extTcp = state.externalTcpByAddr.get(addr);
          const extUdp = state.externalUdpByAddr.get(addr);
          if (extTcp && !extTcp.socket.destroyed) {
            await new Promise((resolveWrite, rejectWrite) => {
              extTcp.socket.write(downlinkBuf, (err) => (err ? rejectWrite(err) : resolveWrite()));
            });
          } else if (extUdp) {
            await new Promise((resolveSend, rejectSend) => {
              udpSocket.send(downlinkBuf, extUdp.port, extUdp.address, (err) => (err ? rejectSend(err) : resolveSend()));
            });
          } else {
            simulateInternalTerminalDownlink(term, downlinkBuf, {
              simulateTimeout: Boolean(body.simulateTimeout),
              sessionId: activeSessionId,
            });
          }

          if (body.waitForReceipt === false) {
            return sendJson(res, 202, {
              ok: true,
              command: { ...stripCmdPrivate(cmdRecord), terminalExecCount: term._simActuatorExecCount },
            });
          }

          if (waitPromise && cmdRecord.receiptStatus === 'pending') {
            await waitPromise;
          }

          return sendJson(res, 200, {
            ok: true,
            command: { ...stripCmdPrivate(cmdRecord), terminalExecCount: term._simActuatorExecCount },
          });
        }

        if (pathname === '/api/v1/commands/logs' && req.method === 'GET') {
          const allowedGroups = currentUser.allowedSiteGroups;
          const logs = state.commandLogs
            .filter((c) => {
              const term = state.terminalsByAddr.get(normalizeDeviceAddr(c.deviceAddr));
              return !term || allowedGroups.includes(term.siteGroup);
            })
            .map(({ _slotDefs, ...pub }) => pub);
          return sendJson(res, 200, {
            logs,
            commands: logs,
            staleReceiptDiscards: state.staleReceiptDiscards,
          });
        }

        if (pathname === '/api/v1/anomalies' && req.method === 'GET') {
          return sendJson(res, 200, {
            anomalies: state.anomalyLogs,
            logs: state.anomalyLogs,
            staleReceiptDiscards: state.staleReceiptDiscards,
          });
        }

        if (pathname === '/api/v1/wal/simulate' && req.method === 'POST') {
          if (currentUser.role !== 'global_admin') {
            return sendJson(res, 403, { error: 'FORBIDDEN_ADMIN_ONLY' });
          }
          const body = await readJsonBody(req);
          if (body.dbOutage !== undefined) state.dbOutageSimulated = Boolean(body.dbOutage);
          let replayStats = { flushed: 0, quarantined: 0 };
          if (!state.dbOutageSimulated) {
            replayStats = flushWalBufferFromDisk();
          }
          return sendJson(res, 200, {
            ok: true,
            dbOutageSimulated: state.dbOutageSimulated,
            walPendingCount: state.walPendingQueue.length,
            flushedCount: replayStats.flushed,
            quarantinedCount: replayStats.quarantined,
          });
        }

        if (pathname === '/api/v1/admin/maintenance/partitions' && req.method === 'POST') {
          if (currentUser.role !== 'global_admin') {
            return sendJson(res, 403, { error: 'FORBIDDEN_ADMIN_ONLY' });
          }
          return sendJson(res, 200, {
            ok: true,
            ensuredMonthsAhead: 6,
            retentionDays: 180,
            walProtected: state.walPendingQueue.length > 0,
          });
        }

        if (pathname === '/api/v1/layouts' && req.method === 'GET') {
          const list = Array.from(state.layouts.values());
          return sendJson(res, 200, { layouts: list, data: list });
        }

        if ((pathname === '/api/v1/layouts' || pathname.startsWith('/api/v1/layouts/')) && (req.method === 'POST' || req.method === 'PUT')) {
          const body = await readJsonBody(req);
          const keyFromUrl = pathname.startsWith('/api/v1/layouts/') ? pathname.slice('/api/v1/layouts/'.length) : '';
          const layoutKey = keyFromUrl || body.layoutKey || body.layout_key || body.mode || 'default_grid_overview';
          const entry = {
            id: state.layouts.size + 1,
            layoutKey,
            mode: body.mode || (layoutKey.includes('canvas') || layoutKey.includes('scada') ? 'canvas' : 'grid'),
            title: body.title || '自定义监控布局',
            configJson: body.configJson || body.config_json || body.config || body,
            updatedBy: currentUser.account,
            updatedAt: new Date().toISOString(),
          };
          state.layouts.set(layoutKey, entry);
          return sendJson(res, 200, { ok: true, layout: entry, data: entry });
        }

        return sendJson(res, 404, { error: 'API_NOT_FOUND', path: pathname });
      }

      // ---------- 托管 Vue 3 前端静态门户 ----------
      const safeRel = pathname === '/' ? 'index.html' : pathname.replace(/^\/+/, '').replace(/\.\./g, '');
      const candidateFile = path.join(webDistDir, safeRel);
      if (candidateFile.startsWith(webDistDir) && serveStaticFile(res, candidateFile)) return;
      const spaIndex = path.join(webDistDir, 'index.html');
      if (serveStaticFile(res, spaIndex)) return;

      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
      res.end('<h2>IoT Platform V2.0 Server Ready</h2>');
    } catch (err) {
      const code = err.statusCode || 500;
      sendJson(res, code, { error: code === 400 ? 'BAD_REQUEST' : 'INTERNAL_SERVER_ERROR', message: err.message });
    }
  });

  // V2.0.1 WebSocket 握手：仅允许 HttpOnly Cookie 或 Authorization: Bearer，彻底禁用 ?token= URL 传参！
  httpServer.on('upgrade', (req, socket) => {
    const urlObj = new URL(req.url || '/', `http://${req.headers.host || '127.0.0.1'}`);
    if (!urlObj.pathname.startsWith('/ws/realtime')) {
      socket.destroy();
      return;
    }
    const auth = authenticateRequest(req, urlObj, false);
    if (!auth) {
      socket.write('HTTP/1.1 401 Unauthorized\r\nConnection: close\r\n\r\n');
      socket.destroy();
      return;
    }
    const key = req.headers['sec-websocket-key'];
    if (!key) {
      socket.destroy();
      return;
    }
    const accept = crypto.createHash('sha1').update(key + WS_GUID).digest('base64');
    socket.write(
      [
        'HTTP/1.1 101 Switching Protocols',
        'Upgrade: websocket',
        'Connection: Upgrade',
        `Sec-WebSocket-Accept: ${accept}`,
        '\r\n',
      ].join('\r\n')
    );

    const client = { socket, user: auth.user, token: auth.token, account: auth.user.account };
    wsClients.add(client);

    const cleanup = () => wsClients.delete(client);
    socket.on('error', cleanup);
    socket.on('close', cleanup);
    attachWsFrameReader(socket, cleanup);

    const allowedGroups = auth.user.allowedSiteGroups;
    const scoped = state.terminals
      .filter((t) => allowedGroups.includes(t.siteGroup))
      .map(({ _simExecutedSeqs, _simActuatorExecCount, _simSessionId, _simSeqCounter, _lastWireSessionId, ...pub }) => pub);
    try {
      socket.write(
        encodeWsTextFrame(
          JSON.stringify({
            type: 'snapshot_tick',
            account: auth.user.account,
            timestamp: new Date().toISOString(),
            walPendingCount: state.walPendingQueue.length,
            terminals: scoped,
            snapshots: scoped,
          })
        )
      );
    } catch {
      cleanup();
    }
  });

  // 200 台后台模拟终端 1 秒遥测更新（严格区分 14+4N 8槽与 10+4N 4槽无GPS，绝不给 lon:null 终端编造坐标！）
  const simInterval = setInterval(() => {
    const tSec = Date.now() / 1000;
    if (enableBackgroundSim) {
      for (let i = 0; i < state.terminals.length; i++) {
        const term = state.terminals[i];
        if (term.onlineStatus !== 'online' || state.externalTcpByAddr.has(term.deviceAddr)) continue;
        state.metrics.simFramesGenerated++;
        const wave = Math.sin(tSec * 0.55 + i * 0.37);
        const temp = Number((22.5 + (i % 7) * 1.1 + wave * 0.45).toFixed(2));
        const press = term.alarmActive
          ? Number((0.76 + Math.abs(wave) * 0.03).toFixed(3))
          : Number((0.38 + (i % 5) * 0.04 + wave * 0.015).toFixed(3));

        if (term.protocolVersion === '10+4N') {
          handleDecodedFrame(
            {
              protocolVersion: '10+4N',
              templateId: term.templateId,
              deviceAddr: term.deviceAddr,
              cmdHex: '0x0002',
              cmdCode: '0002',
              direction: 'uplink',
              seqId: 0,
              values: {
                temperature: temp,
                pressure: press,
                voltage: term.latestMetrics.voltage ?? 24.0,
                pump_running: term.latestMetrics.pump_running ?? 1,
              },
              wgs84: null,
            },
            { transport: 'SIM-BG', sourceAddr: 'bg-10n', sessionId: term._simSessionId, isExternalWire: false }
          );
        } else {
          const flow = term.latestMetrics.pump_running ? Number((95 + (i % 8) * 12.5 + wave * 4.2).toFixed(1)) : 0;
          const hasGps = term.lon !== null && term.lat !== null;
          const lon = !hasGps
            ? null
            : term.manualCoordOverride
              ? term.lon
              : Number((term.lon + Math.sin(tSec * 0.15 + i) * 0.000008).toFixed(6));
          const lat = !hasGps
            ? null
            : term.manualCoordOverride
              ? term.lat
              : Number((term.lat + Math.cos(tSec * 0.15 + i) * 0.000008).toFixed(6));
          const vals = {
            temperature: temp,
            pressure: press,
            flow_rate: flow,
            voltage: term.latestMetrics.voltage ?? 380.2,
            pump_running: term.latestMetrics.pump_running ?? 1,
            alarm_code: term.alarmActive ? 102 : 0,
          };
          if (hasGps) {
            vals.lon = lon;
            vals.lat = lat;
          }
          handleDecodedFrame(
            {
              protocolVersion: '14+4N',
              templateId: term.templateId,
              deviceAddr: term.deviceAddr,
              cmdHex: '0x0001',
              cmdCode: '0001',
              direction: 'uplink',
              seqId: 0,
              values: vals,
              wgs84: hasGps ? { lon, lat, coordSystem: 'WGS84' } : null,
            },
            { transport: 'SIM-BG', sourceAddr: 'bg-14n', sessionId: term._simSessionId, isExternalWire: false }
          );
        }
      }
    }

    if (wsClients.size > 0) {
      const nowIso = new Date().toISOString();
      const cacheByAcct = new Map();
      broadcastWs((u) => {
        if (!cacheByAcct.has(u.account)) {
          const scoped = state.terminals
            .filter((t) => u.allowedSiteGroups.includes(t.siteGroup))
            .map(({ _simExecutedSeqs, _simActuatorExecCount, _simSessionId, _simSeqCounter, _lastWireSessionId, ...pub }) => pub);
          cacheByAcct.set(u.account, {
            type: 'snapshot_tick',
            account: u.account,
            timestamp: nowIso,
            walPendingCount: state.walPendingQueue.length,
            terminals: scoped,
            snapshots: scoped,
          });
        }
        return cacheByAcct.get(u.account);
      });
    }
  }, 1000);

  await new Promise((resolve, reject) => {
    tcpServer.once('error', reject);
    tcpServer.listen(tcpPort, bindHost, resolve);
  });
  await new Promise((resolve, reject) => {
    udpSocket.once('error', reject);
    udpSocket.bind(udpPort, bindHost, resolve);
  });
  await new Promise((resolve, reject) => {
    httpServer.once('error', reject);
    httpServer.listen(httpPort, bindHost, resolve);
  });

  const actualPorts = {
    http: httpServer.address().port,
    tcp: tcpServer.address().port,
    udp: udpSocket.address().port,
  };

  log(`HTTP + Auth + WS + Offline Tiles listening on http://${bindHost}:${actualPorts.http}`);
  log(`Dual-Protocol V2.0 TCP & UDP listening on ${bindHost}:${actualPorts.tcp} (UDP :${actualPorts.udp})`);

  async function close() {
    clearInterval(simInterval);
    clearInterval(assemblySweepTimer);
    for (const [, w] of state.pendingCommandWaiters) {
      clearTimeout(w.timer);
      if (w.retryTimer) clearInterval(w.retryTimer);
    }
    state.pendingCommandWaiters.clear();
    for (const client of wsClients) {
      try {
        client.socket.destroy();
      } catch {}
    }
    wsClients.clear();
    for (const [, sess] of state.externalTcpByAddr) {
      try {
        sess.socket.destroy();
      } catch {}
    }
    await Promise.allSettled([
      new Promise((r) => httpServer.close(() => r())),
      new Promise((r) => tcpServer.close(() => r())),
      new Promise((r) => udpSocket.close(() => r())),
    ]);
    log('All listeners stopped cleanly.');
  }

  return { httpServer, tcpServer, udpSocket, state, ports: actualPorts, close };
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === path.resolve(__filename);

if (isMain) {
  const srv = await startAllInOneServer();
  const shutdown = async () => {
    await srv.close();
    process.exit(0);
  };
  process.on('SIGINT', shutdown);
  process.on('SIGTERM', shutdown);
}
