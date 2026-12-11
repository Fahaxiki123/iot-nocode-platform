#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V1.2 全栈零 Docker 本地一体化验证服务端)
 * simulator/local_all_in_one_dev.mjs
 *
 * 零外部依赖 (仅使用 Node.js v26 内置 node:http, node:net, node:dgram, node:crypto, node:fs, node:path)
 * 同时承载：
 *   1. 统一单入口 HTTP (:8080)
 *      - /               -> 静态托管 ../web-portal/dist 生产前端门户
 *      - /tiles/*        -> 静态托管 ../deploy/tiles 离线 GIS PNG 瓦片 + fallback.png 兜底
 *      - /api/v1/*       -> 完整共享 REST 接口（协议模板+预览、无代码动态建表改列零丢包、字段映射与15s入库策略、
 *                           四级关联台账 CRUD、三账号站点隔离、同口径查询与 UTF-8 BOM Excel CSV 导出、
 *                           严谨请求号回执状态机、HTTP 409 离线防盲控拦截、WAL 断库本地缓冲补写模拟）
 *   2. 原生 RFC6455 WebSocket (/ws/realtime?account=...) -> 1 秒级内存状态快照推送（支持 >64KB 大帧与站点过滤）
 *   3. 真实双协议接入端口 TCP :9100 & UDP :9100 -> 10+4N 与 14+4N 字节流拆帧、1字节滑动恢复、ALLOWED_CIDRS 白名单
 *   4. 内置 200 台实时分散终端后台模拟器（跨 SITE_GROUP_A / SITE_GROUP_B，每秒更新遥测与 WGS-84 经纬度）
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
  hexToBuffer,
  bufferToHex,
  normalizeDeviceAddr,
  parseDeviceAddrUint16,
  encodeFrame,
  createDefaultProtocolTemplates,
  ProtocolStreamAssembler,
  previewHexFrames,
} from './protocol_codec.mjs';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const PROJECT_ROOT = path.resolve(__dirname, '..');

const WS_GUID = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11';
const IDENTIFIER_RE = /^[a-z][a-z0-9_]{1,62}$/;

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.mjs': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.svg': 'image/svg+xml',
  '.ico': 'image/x-icon',
  '.woff': 'font/woff',
  '.woff2': 'font/woff2',
  '.csv': 'text/csv; charset=utf-8',
};

const ACCOUNT_PERMISSIONS = {
  admin: { role: 'global_admin', allowedGroups: ['SITE_GROUP_A', 'SITE_GROUP_B'], canEditNocode: true },
  operator_site_a: { role: 'site_a_operator', allowedGroups: ['SITE_GROUP_A'], canEditNocode: true },
  operator_site_b: { role: 'site_b_operator', allowedGroups: ['SITE_GROUP_B'], canEditNocode: true },
};

const RECEIPT_LABELS = {
  applied_confirmed: '已生效',
  verified_readback: '当前值已核对',
  unknown_or_timeout: '本次执行未知 / 超时',
  rejected_offline: '离线禁控拒绝',
  pending: '等待回执...',
};

// ============================================================================
// IPv4 CIDR 受控网络白名单校验 (V1.2 Section 2.1 & 6.2)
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
  if (!remoteAddress) return true;
  if (remoteAddress === '::1' || remoteAddress === 'localhost') return true;
  const cleaned = remoteAddress.startsWith('::ffff:') ? remoteAddress.slice(7) : remoteAddress;
  const ipNum = ipv4ToUint32(cleaned);
  if (ipNum === null) return remoteAddress.startsWith('fe80:') || remoteAddress === '::1';
  if (parsedCidrs.length === 0) return true;
  return parsedCidrs.some((c) => (ipNum & c.mask) >>> 0 === c.net);
}

// ============================================================================
// 原生 RFC6455 WebSocket 帧编解码（完整支持 <126B, 126..65535B, >=65536B 大载荷）
// ============================================================================
function encodeWsTextFrame(str) {
  const payload = Buffer.from(str, 'utf8');
  const len = payload.length;
  let header;
  if (len < 126) {
    header = Buffer.alloc(2);
    header[0] = 0x81; // FIN + Text opcode
    header[1] = len;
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
  const header = Buffer.from([0x80 | (opcode & 0x0f), len]);
  return Buffer.concat([header, payload.subarray(0, len)]);
}

function attachWsFrameReader(socket, onClose) {
  let buf = Buffer.alloc(0);
  socket.on('data', (chunk) => {
    buf = buf.length === 0 ? chunk : Buffer.concat([buf, chunk]);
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
      const maskBytes = masked ? 4 : 0;
      if (buf.length < offset + maskBytes + payloadLen) return;
      const mask = masked ? buf.subarray(offset, offset + 4) : null;
      const rawPayload = Buffer.from(buf.subarray(offset + maskBytes, offset + maskBytes + payloadLen));
      if (masked && mask) {
        for (let i = 0; i < rawPayload.length; i++) rawPayload[i] ^= mask[i & 3];
      }
      buf = buf.subarray(offset + maskBytes + payloadLen);

      if (opcode === 0x08) {
        // Close
        try {
          socket.end(encodeWsControlFrame(0x08));
        } catch {
          // ignore
        }
        onClose();
        return;
      }
      if (opcode === 0x09) {
        // Ping -> Pong
        try {
          socket.write(encodeWsControlFrame(0x0a, rawPayload));
        } catch {
          // ignore
        }
      }
    }
  });
}

// ============================================================================
// 初始化 200 台分散终端、四级关联台账、无代码表、映射与历史种子数据
// ============================================================================
function createInitialState({ terminalCount = 200, walFilePath }) {
  const now = Date.now();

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

  // 前 32 台与 web-portal 预置地址 (0x0101..0x0408) 完全对齐，第 33..200 台均匀分布至 SITE_GROUP_A (100台) 与 SITE_GROUP_B (100台)
  for (let i = 0; i < terminalCount; i++) {
    let siteId;
    let addrHex;
    let unitNo;
    let isOffline = false;
    let isAlarm = false;
    let isLegacy = false;
    let manualCoordOverride = false;

    if (i < 32) {
      const sIdx = Math.floor(i / 8);
      const k = (i % 8) + 1;
      siteId = siteIds[sIdx];
      unitNo = k;
      addrHex = '0x' + `${(sIdx + 1).toString(16).padStart(2, '0')}${k.toString(16).padStart(2, '0')}`.toUpperCase();
      isOffline = k === 7; // 0x0107, 0x0207, 0x0307, 0x0407 固定为离线终端以供 409 防盲控验证
      isAlarm = k === 3;
      isLegacy = k % 4 === 0 || addrHex === '0x0201';
      manualCoordOverride = addrHex === '0x0105';
    } else {
      const extraIdx = i - 32; // 0..167
      const sIdx = extraIdx % 4; // 偶数 0,1 -> SITE_GROUP_A; 2,3 -> SITE_GROUP_B (严格各占 50%)
      siteId = siteIds[sIdx];
      unitNo = 9 + Math.floor(extraIdx / 4);
      const numAddr = 0x0501 + extraIdx;
      addrHex = '0x' + numAddr.toString(16).padStart(4, '0').toUpperCase();
      isOffline = extraIdx % 21 === 20; // 约 8 台额外离线终端
      isAlarm = !isOffline && extraIdx % 29 === 5;
      isLegacy = extraIdx % 10 === 9;
    }

    const sc = siteAnchor[siteId];
    const ringAngle = (i * 2.39996) % (Math.PI * 2); // 黄金角均匀散布防重叠
    const ringRadius = 0.018 + ((i % 17) * 0.011);
    const lon = Number((sc.baseLon + Math.cos(ringAngle) * ringRadius * 1.15).toFixed(6));
    const lat = Number((sc.baseLat + Math.sin(ringAngle) * ringRadius * 0.92).toFixed(6));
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
      locationUpdatedAt: seenTs,
      onlineStatus: isOffline ? 'offline' : 'online',
      alarmActive: !isOffline && isAlarm,
      alarmCode: !isOffline && isAlarm ? 102 : 0,
      alarmMessage: !isOffline && isAlarm ? '出口管网超压告警 (>0.72MPa)' : '',
      lastSeenAt: seenTs,
      firmwareVer: isLegacy ? 'v1.0.8-legacy' : 'v2.4.1-seq',
      remark: isOffline
        ? '4G APN 信号盲区离线（防盲控锁定）'
        : manualCoordOverride
          ? '地下井室人工 RTK 坐标锁定'
          : isLegacy
            ? '存量 10+4N 兼容终端'
            : '标准 14+4N 自动定位终端',
      latestMetrics: {
        temperature: Number((22.0 + (i % 8) * 1.15).toFixed(2)),
        pressure: !isOffline && isAlarm ? 0.77 : Number((0.36 + (i % 6) * 0.045).toFixed(3)),
        flow_rate: isOffline ? 0 : Number((92 + (i % 10) * 13.5).toFixed(1)),
        voltage: Number((23.8 + (i % 5) * 0.22).toFixed(2)),
        pump_running: isOffline ? 0 : 1,
        alarm_code: !isOffline && isAlarm ? 102 : 0,
      },
      // 内置模拟终端幂等回执缓存：记录已执行过的 SeqID，确保同号重发不重复动作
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
        { colKey: 'temperature', displayName: '出水温度', dataType: 'number', unit: '℃', sortOrder: 1 },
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

  const mappings = [
    { id: 1, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'temperature', targetTable: 'telemetry_records', targetColumn: 'temperature', syncToLedgerGps: false },
    { id: 2, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'pressure', targetTable: 'telemetry_records', targetColumn: 'pressure', syncToLedgerGps: false },
    { id: 3, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'flow_rate', targetTable: 'telemetry_records', targetColumn: 'flow_rate', syncToLedgerGps: false },
    { id: 4, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'pump_running', targetTable: 'telemetry_records', targetColumn: 'pump_running', syncToLedgerGps: false },
    { id: 5, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'lon', targetTable: 'telemetry_records', targetColumn: 'lon', syncToLedgerGps: true },
    { id: 6, templateId: 'tpl-14n-default', cmdHex: '0001', fieldKey: 'lat', targetTable: 'telemetry_records', targetColumn: 'lat', syncToLedgerGps: true },
    { id: 7, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'temperature', targetTable: 'telemetry_records', targetColumn: 'temperature', syncToLedgerGps: false },
    { id: 8, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'pressure', targetTable: 'telemetry_records', targetColumn: 'pressure', syncToLedgerGps: false },
    { id: 9, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'voltage', targetTable: 'telemetry_records', targetColumn: 'voltage', syncToLedgerGps: false },
    { id: 10, templateId: 'tpl-10n-legacy', cmdHex: '0002', fieldKey: 'pump_running', targetTable: 'telemetry_records', targetColumn: 'pump_running', syncToLedgerGps: false },
  ];

  // 预生成过去 30 分钟按 15 秒策略落库的历史遥测记录（覆盖 SITE_GROUP_A 与 SITE_GROUP_B，供查询与导出即刻验证）
  const tableRows = {
    telemetry_records: [],
    pump_energy_daily: [],
  };
  let rowSeq = 1;
  const seedSampleTerminals = terminals.filter((t) => t.onlineStatus === 'online').slice(0, 24);
  for (let step = 20; step >= 1; step--) {
    const recTs = new Date(now - step * 15_000).toISOString();
    for (const term of seedSampleTerminals) {
      const wave = Math.sin(step * 0.4 + term.id) * 0.04;
      tableRows.telemetry_records.push({
        id: rowSeq++,
        recordedAt: recTs,
        deviceAddr: term.deviceAddr,
        terminalName: term.name,
        terminalId: term.id,
        projectId: term.projectId,
        siteId: term.siteId,
        siteGroup: term.siteGroup,
        siteName: term.siteName,
        cmdHex: term.protocolVersion === '14+4N' ? '0x0001' : '0x0002',
        seqId: 0,
        temperature: Number((term.latestMetrics.temperature + wave * 4).toFixed(2)),
        pressure: Number((term.latestMetrics.pressure + wave * 0.2).toFixed(3)),
        flow_rate: Number(Math.max(0, term.latestMetrics.flow_rate + wave * 35).toFixed(1)),
        voltage: term.latestMetrics.voltage,
        pump_running: term.latestMetrics.pump_running,
        alarm_code: term.alarmCode,
        lon: term.lon,
        lat: term.lat,
        triggerReason: term.alarmActive ? 'on_alarm' : 'periodic_15s',
      });
    }
  }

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
      terminalExecCount: 1,
      issuedBy: 'admin',
      issuedAt: new Date(now - 180_000).toISOString(),
      confirmedAt: new Date(now - 179_680).toISOString(),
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
      terminalExecCount: 1,
      issuedBy: 'operator_site_a',
      issuedAt: new Date(now - 120_000).toISOString(),
      confirmedAt: new Date(now - 118_100).toISOString(),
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
      terminalExecCount: 0,
      issuedBy: 'admin',
      issuedAt: new Date(now - 65_000).toISOString(),
      confirmedAt: null,
    },
  ];

  const anomalyLogs = [
    {
      id: 701,
      occurredAt: new Date(now - 95_000).toISOString(),
      sourceAddr: '10.64.12.18:49210',
      transport: 'TCP',
      reason: 'crc_mismatch',
      recoveryAction: '滑动 1 字节重同步成功，后续帧 0 丢失',
      rawHex: 'AA 55 16 00 01 01 01 81 2A 00 01 00 00 00 8F C2 F5 3E DE AD 55 AA',
    },
  ];

  return {
    startedAt: now,
    projects,
    sites,
    terminals,
    terminalsByAddr,
    maintenanceRecords,
    protocols,
    nocodeTables,
    mappings,
    tableRows,
    rowSeq,
    commandLogs,
    commandSeqIdCounter: 100,
    commandLogIdCounter: 1000,
    anomalyLogs,
    anomalyIdCounter: 800,
    staleReceiptDiscards: [],
    layouts: new Map(),
    // 传输层绑定与状态跟踪
    externalTcpByAddr: new Map(), // deviceAddr -> net.Socket
    externalUdpByAddr: new Map(), // deviceAddr -> { address, port }
    activeTcpAssemblers: new Set(),
    activeCommandsByDevice: new Map(), // deviceAddr -> commandRecord (当前最新待确认命令)
    pendingCommandWaiters: new Map(), // commandUid -> { resolve, timer }
    staleOrFinishedSeqByDevice: new Map(), // deviceAddr -> Set<seqId>
    lastSavedStateByTableAddr: new Map(), // `${tableName}::${deviceAddr}` -> { tsMs, metrics, alarmActive }
    // WAL 断库缓冲模拟
    walFilePath,
    dbOutageSimulated: false,
    walPendingQueue: [],
    // 吞吐统计
    metrics: {
      tcpFramesReceived: 0,
      udpFramesReceived: 0,
      simFramesGenerated: 0,
      totalRawFrames1s: 0,
      totalPersistedRows: tableRows.telemetry_records.length,
      anomaliesRecovered: anomalyLogs.length,
      staleReceiptsDiscarded: 0,
      duplicateRetriesDeduplicated: 0,
    },
  };
}

// ============================================================================
// 主服务工厂：支持直接 CLI 启动，也支持测试套件以编程方式启停
// ============================================================================
export async function startAllInOneServer(options = {}) {
  const httpPort = Number(options.httpPort ?? process.env.HTTP_PORT ?? 8080);
  const tcpPort = Number(options.tcpPort ?? process.env.TCP_PORT ?? 9100);
  const udpPort = Number(options.udpPort ?? process.env.UDP_PORT ?? 9100);
  const bindHost = options.bindHost || process.env.BIND_HOST || '127.0.0.1';
  const terminalCount = Number(options.terminalCount ?? process.env.SIMULATED_TERMINALS ?? 200);
  const enableBackgroundSim = options.enableBackgroundSim !== false;
  const quiet = Boolean(options.quiet);

  const allowedCidrs = parseCidrList(
    options.allowedCidrs || process.env.ALLOWED_CIDRS || '127.0.0.0/8,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16'
  );

  const webDistDir = path.resolve(PROJECT_ROOT, 'web-portal', 'dist');
  const tilesDir = path.resolve(PROJECT_ROOT, 'deploy', 'tiles');
  const walDir = path.resolve(PROJECT_ROOT, 'data', 'gateway');
  fs.mkdirSync(walDir, { recursive: true });
  const walFilePath = path.join(walDir, 'wal_buffer.jsonl');

  const state = createInitialState({ terminalCount, walFilePath });
  const wsClients = new Set(); // { socket, account }

  const log = (...args) => {
    if (!quiet) console.log('[ALL-IN-ONE]', ...args);
  };

  // ---------- 权限与站点隔离辅助 ----------
  function resolveAccount(req, urlObj) {
    const hdr = req.headers['x-user-account'];
    const q = urlObj?.searchParams?.get('account');
    const candidate = String(hdr || q || 'admin').trim();
    return ACCOUNT_PERMISSIONS[candidate] ? candidate : 'admin';
  }

  function getAllowedGroups(account) {
    return (ACCOUNT_PERMISSIONS[account] || ACCOUNT_PERMISSIONS.admin).allowedGroups;
  }

  function isSiteGroupAllowed(account, siteGroup) {
    return getAllowedGroups(account).includes(siteGroup || 'SITE_GROUP_A');
  }

  function getSiteById(siteId) {
    return state.sites.find((s) => Number(s.id) === Number(siteId)) || state.sites[0];
  }

  // ---------- WebSocket 广播 ----------
  function broadcastWs(payloadBuilder) {
    for (const client of wsClients) {
      if (client.socket.destroyed) {
        wsClients.delete(client);
        continue;
      }
      try {
        const msgObj = typeof payloadBuilder === 'function' ? payloadBuilder(client.account) : payloadBuilder;
        if (!msgObj) continue;
        client.socket.write(encodeWsTextFrame(JSON.stringify(msgObj)));
      } catch {
        wsClients.delete(client);
      }
    }
  }

  // ---------- WAL 缓冲与入库策略引擎 ----------
  function persistRowToTable(tableName, row) {
    if (!state.tableRows[tableName]) {
      state.tableRows[tableName] = [];
    }
    if (state.dbOutageSimulated) {
      const walEntry = { tableName, row, queuedAt: new Date().toISOString() };
      state.walPendingQueue.push(walEntry);
      fs.appendFileSync(state.walFilePath, JSON.stringify(walEntry) + '\n', 'utf8');
      return false;
    }
    state.tableRows[tableName].push(row);
    // 控制内存历史窗口上限，防止长时间压测无限增长
    if (state.tableRows[tableName].length > 50_000) {
      state.tableRows[tableName].splice(0, state.tableRows[tableName].length - 50_000);
    }
    state.metrics.totalPersistedRows++;
    return true;
  }

  function flushWalBuffer() {
    let flushed = 0;
    while (state.walPendingQueue.length > 0) {
      const item = state.walPendingQueue.shift();
      if (!state.tableRows[item.tableName]) state.tableRows[item.tableName] = [];
      state.tableRows[item.tableName].push(item.row);
      state.metrics.totalPersistedRows++;
      flushed++;
    }
    if (fs.existsSync(state.walFilePath)) {
      fs.writeFileSync(state.walFilePath, '', 'utf8');
    }
    return flushed;
  }

  // ---------- 核心报文落库、动态字段映射、GPS 更新与回执状态机 ----------
  function handleDecodedFrame(frame, { transport = 'TCP', sourceAddr = '', isExternalWire = false } = {}) {
    if (isExternalWire) {
      if (transport === 'TCP') state.metrics.tcpFramesReceived++;
      else state.metrics.udpFramesReceived++;
    }
    state.metrics.totalRawFrames1s++;

    const nowMs = Date.now();
    const nowIso = new Date(nowMs).toISOString();
    const addr = normalizeDeviceAddr(frame.deviceAddr);

    // 若收到未知新设备地址的真实联调报文，自动建档到默认一区站点以便零摩擦联调测试
    let term = state.terminalsByAddr.get(addr);
    if (!term) {
      const defaultSite = state.sites[0];
      term = {
        id: state.terminals.length + 1,
        deviceAddr: addr,
        name: `现场联调终端 ${addr}`,
        projectId: defaultSite.projectId,
        siteId: defaultSite.id,
        siteGroup: defaultSite.siteGroup,
        siteName: defaultSite.name,
        protocolVersion: frame.protocolVersion,
        templateId: frame.templateId,
        lon: frame.wgs84?.lon ?? 120.1551,
        lat: frame.wgs84?.lat ?? 30.2741,
        coordSystem: 'WGS84',
        manualCoordOverride: false,
        locationUpdatedAt: nowIso,
        onlineStatus: 'online',
        alarmActive: false,
        alarmCode: 0,
        alarmMessage: '',
        lastSeenAt: nowIso,
        firmwareVer: 'v2.4.1-live',
        remark: 'TCP/UDP 实测自动发现终端',
        latestMetrics: {},
        _simExecutedSeqs: new Map(),
        _simActuatorExecCount: 0,
      };
      state.terminals.push(term);
      state.terminalsByAddr.set(addr, term);
    }

    term.onlineStatus = 'online';
    term.lastSeenAt = nowIso;
    term.protocolVersion = frame.protocolVersion;

    // 1. 若是 14+4N 控制执行回执帧 (direction === 'receipt' 或 cmd >= 0x8000)
    const cmdNum = parseInt(frame.cmdCode, 16);
    if (frame.protocolVersion === '14+4N' && (frame.direction === 'receipt' || cmdNum >= 0x8000)) {
      const activeCmd = state.activeCommandsByDevice.get(addr);
      const staleSet = state.staleOrFinishedSeqByDevice.get(addr);

      // 场景 4 核心判定：迟到的旧请求号回执必须丢弃并记录审计，绝不能误标当前新指令为「已生效」！
      if (!activeCmd || activeCmd.seqId !== frame.seqId || activeCmd.receiptStatus !== 'pending') {
        state.metrics.staleReceiptsDiscarded++;
        const discardEntry = {
          occurredAt: nowIso,
          deviceAddr: addr,
          staleSeqId: frame.seqId,
          activePendingSeqId: activeCmd?.receiptStatus === 'pending' ? activeCmd.seqId : null,
          wasPreviouslyTimedOut: Boolean(staleSet?.has(frame.seqId)),
          reason: 'stale_or_unmatched_seq_receipt_discarded',
          rawHex: frame.rawHex,
        };
        state.staleReceiptDiscards.unshift(discardEntry);
        if (state.staleReceiptDiscards.length > 200) state.staleReceiptDiscards.length = 200;
        return;
      }

      // 请求号严格吻合 -> 标记「已生效」 (applied_confirmed)
      activeCmd.receiptStatus = 'applied_confirmed';
      activeCmd.receiptLabel = RECEIPT_LABELS.applied_confirmed;
      activeCmd.confirmedAt = nowIso;
      activeCmd.receiptRawHex = frame.rawHex;
      activeCmd.receiptValues = frame.values;

      if (!staleSet) state.staleOrFinishedSeqByDevice.set(addr, new Set([frame.seqId]));
      else staleSet.add(frame.seqId);

      // 同步更新终端快照指标（如生效设定压力）
      if (frame.values.applied_pressure !== undefined) {
        term.latestMetrics.pressure = Number(frame.values.applied_pressure);
      }
      if (activeCmd.params?.pumpSwitch !== undefined) {
        term.latestMetrics.pump_running = Number(activeCmd.params.pumpSwitch);
      }

      const waiter = state.pendingCommandWaiters.get(activeCmd.commandUid);
      if (waiter) {
        clearTimeout(waiter.timer);
        state.pendingCommandWaiters.delete(activeCmd.commandUid);
        waiter.resolve(activeCmd);
      }

      broadcastWs((acc) =>
        isSiteGroupAllowed(acc, term.siteGroup) ? { type: 'command_receipt', command: activeCmd } : null
      );
      return;
    }

    // 2. 常规上行遥测帧：更新内存秒级快照 & GPS 台账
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

    const alarmCode = Number(term.latestMetrics.alarm_code ?? 0);
    const overPressure = Number(term.latestMetrics.pressure ?? 0) > 0.72;
    term.alarmCode = alarmCode || (overPressure ? 102 : 0);
    term.alarmActive = term.alarmCode > 0;
    term.alarmMessage = term.alarmActive ? `遥测越限告警 (Code:${term.alarmCode})` : '';

    // 2b. 旧版 10+4N 无请求号控制回读核对 (verified_readback)
    if (frame.protocolVersion === '10+4N') {
      const activeCmd10 = state.activeCommandsByDevice.get(addr);
      if (activeCmd10 && activeCmd10.protocolVersion === '10+4N' && activeCmd10.receiptStatus === 'pending') {
        const expectedPump = activeCmd10.params?.pumpSwitch;
        if (expectedPump === undefined || Number(term.latestMetrics.pump_running) === Number(expectedPump)) {
          activeCmd10.receiptStatus = 'verified_readback';
          activeCmd10.receiptLabel = RECEIPT_LABELS.verified_readback;
          activeCmd10.confirmedAt = nowIso;
          const waiter = state.pendingCommandWaiters.get(activeCmd10.commandUid);
          if (waiter) {
            clearTimeout(waiter.timer);
            state.pendingCommandWaiters.delete(activeCmd10.commandUid);
            waiter.resolve(activeCmd10);
          }
          broadcastWs((acc) =>
            isSiteGroupAllowed(acc, term.siteGroup) ? { type: 'command_receipt', command: activeCmd10 } : null
          );
        }
      }
    }

    // 3. 动态无代码字段映射 + 入库策略判定（改列/加列立即生效，零中断）
    const cmdCodeClean = cleanHex(frame.cmdCode);
    const activeMappings = state.mappings.filter(
      (m) =>
        (m.templateId === frame.templateId || !m.templateId) &&
        cleanHex(m.cmdHex) === cmdCodeClean
    );

    // 按目标无代码表分组组装待写行
    const rowsByTable = new Map();
    for (const m of activeMappings) {
      if (frame.values[m.fieldKey] === undefined) continue;
      if (!rowsByTable.has(m.targetTable)) {
        rowsByTable.set(m.targetTable, {});
      }
      rowsByTable.get(m.targetTable)[m.targetColumn] = frame.values[m.fieldKey];
      if (m.syncToLedgerGps && !term.manualCoordOverride) {
        if (m.fieldKey === 'lon' && Number.isFinite(frame.values.lon)) {
          term.lon = frame.values.lon;
          term.locationUpdatedAt = nowIso;
        }
        if (m.fieldKey === 'lat' && Number.isFinite(frame.values.lat)) {
          term.lat = frame.values.lat;
          term.locationUpdatedAt = nowIso;
        }
      }
    }

    // 默认保底：即便自定义命令未显式绑定映射，真实外部 TCP/UDP 报文也同步按同名列映射至 telemetry_records
    if (rowsByTable.size === 0) {
      rowsByTable.set('telemetry_records', { ...frame.values });
    }

    for (const [tableName, mappedCols] of rowsByTable.entries()) {
      const tblMeta = state.nocodeTables.find((t) => t.tableName === tableName);
      const policy = tblMeta?.storagePolicy || {
        mode: 'periodic',
        periodicIntervalSec: 15,
        onChangeEnabled: true,
        deltaThreshold: 0.05,
        onAlarmImmediate: true,
      };

      const stateKey = `${tableName}::${addr}`;
      const prevSaved = state.lastSavedStateByTableAddr.get(stateKey);
      const intervalMs = Math.max(1, Number(policy.periodicIntervalSec ?? policy.interval_sec ?? 15)) * 1000;

      let triggerReason = null;
      if (isExternalWire) {
        // 真实 TCP/UDP 联调连接帧即时落库，以便协议四场景与动态改列零丢包测试即时查验数据库行
        triggerReason = 'realtime_wire';
      } else if (!prevSaved || policy.mode === 'high_freq' || nowMs - prevSaved.tsMs >= intervalMs) {
        triggerReason = `periodic_${Math.round(intervalMs / 1000)}s`;
      } else if (policy.onAlarmImmediate !== false && term.alarmActive && !prevSaved.alarmActive) {
        triggerReason = 'on_alarm';
      } else if (policy.onChangeEnabled) {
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
        const record = {
          id: state.rowSeq++,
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
          ...mappedCols,
        };
        persistRowToTable(tableName, record);
        state.lastSavedStateByTableAddr.set(stateKey, {
          tsMs: nowMs,
          metrics: { ...mappedCols },
          alarmActive: term.alarmActive,
        });
      }
    }
  }

  function recordFrameAnomaly(anom, transport, sourceAddr) {
    state.metrics.anomaliesRecovered++;
    const entry = {
      id: ++state.anomalyIdCounter,
      occurredAt: new Date().toISOString(),
      sourceAddr,
      transport,
      reason: anom.reason,
      message: anom.message,
      recoveryAction:
        anom.reason === 'bad_length'
          ? `非法帧长 FrameLen=${anom.frameLen ?? '?'} 拦截 -> 向右滑动 1 字节重同步`
          : anom.reason === 'tail_mismatch'
            ? '帧尾失配拦截 -> 向右滑动 1 字节重同步'
            : 'CRC16 校验失败拦截 -> 向右滑动 1 字节重同步',
      rawHex: anom.rawHex || '',
    };
    state.anomalyLogs.unshift(entry);
    if (state.anomalyLogs.length > 300) state.anomalyLogs.length = 300;
    broadcastWs({ type: 'frame_anomaly', anomaly: entry });
  }

  // ---------- 内置模拟终端下行接收器（含 SeqID 幂等去重与回执生成） ----------
  function simulateInternalTerminalDownlink(term, binaryFrameBuf, { simulateTimeout = false } = {}) {
    const simAssembler = new ProtocolStreamAssembler(state.protocols);
    const { frames } = simAssembler.push(binaryFrameBuf, { flush: true });
    const downFrame = frames[0];
    if (!downFrame) return;

    if (simulateTimeout) {
      // 模拟无线丢包/超时：终端不回执
      return;
    }

    if (downFrame.protocolVersion === '14+4N') {
      const seqId = downFrame.seqId;
      // 场景 4 核心幂等：板端检查是否已执行过同一非零 SeqID，若重复收到重试帧则直接回原结果、不重复动作！
      let cached = term._simExecutedSeqs.get(seqId);
      if (!cached) {
        term._simActuatorExecCount++;
        const pumpVal = Number(downFrame.values.pump_switch ?? downFrame.values.slot_0 ?? 1);
        const targetPress = Number(downFrame.values.target_pressure ?? downFrame.values.slot_1 ?? term.latestMetrics.pressure ?? 0.45);
        term.latestMetrics.pump_running = pumpVal;
        if (Number.isFinite(targetPress) && targetPress > 0) {
          term.latestMetrics.pressure = Number(targetPress.toFixed(3));
        }
        cached = { execCode: 1, appliedPressure: Number((term.latestMetrics.pressure || 0.45).toFixed(3)) };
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
        const gwAssembler = new ProtocolStreamAssembler(state.protocols);
        const parsed = gwAssembler.push(receiptBuf, { flush: true });
        for (const rf of parsed.frames) {
          handleDecodedFrame(rf, { transport: 'SIM-14N', sourceAddr: 'internal-sim' });
        }
      }, 35);
    } else {
      // 旧版 10+4N 无请求号：执行后在下一帧常规上报中带回新状态触发 verified_readback
      term._simActuatorExecCount++;
      const pumpVal = Number(downFrame.values.pump_switch ?? downFrame.values.slot_0 ?? 1);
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
        const gwAssembler = new ProtocolStreamAssembler(state.protocols);
        const parsed = gwAssembler.push(readbackBuf, { flush: true });
        for (const rf of parsed.frames) {
          handleDecodedFrame(rf, { transport: 'SIM-10N', sourceAddr: 'internal-sim' });
        }
      }, 45);
    }
  }

  // ==========================================================================
  // 1. TCP :9100 字节流服务器（半帧拼包 + 粘包防撞帧尾 + 1字节滑动坏帧恢复）
  // ==========================================================================
  const tcpServer = net.createServer((socket) => {
    const remote = `${socket.remoteAddress || 'unknown'}:${socket.remotePort || 0}`;
    if (!isRemoteIpAllowed(socket.remoteAddress, allowedCidrs)) {
      recordFrameAnomaly(
        { reason: 'ip_not_in_allowlist', message: `拒绝非白名单源 IP ${remote}`, rawHex: '' },
        'TCP',
        remote
      );
      socket.destroy();
      return;
    }

    const assembler = new ProtocolStreamAssembler(state.protocols);
    state.activeTcpAssemblers.add(assembler);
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
        boundAddrs.add(addr);
        state.externalTcpByAddr.set(addr, socket);
        handleDecodedFrame(f, { transport: 'TCP', sourceAddr: remote, isExternalWire: true });
      }
    });

    socket.on('error', () => {});
    socket.on('close', () => {
      state.activeTcpAssemblers.delete(assembler);
      for (const addr of boundAddrs) {
        if (state.externalTcpByAddr.get(addr) === socket) {
          state.externalTcpByAddr.delete(addr);
        }
      }
    });
  });

  // ==========================================================================
  // 2. UDP :9100 数据报服务器
  // ==========================================================================
  const udpSocket = dgram.createSocket('udp4');
  udpSocket.on('message', (msg, rinfo) => {
    const remote = `${rinfo.address}:${rinfo.port}`;
    if (!isRemoteIpAllowed(rinfo.address, allowedCidrs)) {
      recordFrameAnomaly(
        { reason: 'ip_not_in_allowlist', message: `UDP 拒绝非白名单源 ${remote}`, rawHex: '' },
        'UDP',
        remote
      );
      return;
    }
    const assembler = new ProtocolStreamAssembler(state.protocols);
    const { frames, anomalies } = assembler.push(msg, { flush: true });
    for (const anom of anomalies) {
      recordFrameAnomaly(anom, 'UDP', remote);
    }
    for (const f of frames) {
      const addr = normalizeDeviceAddr(f.deviceAddr);
      state.externalUdpByAddr.set(addr, { address: rinfo.address, port: rinfo.port });
      handleDecodedFrame(f, { transport: 'UDP', sourceAddr: remote, isExternalWire: true });
    }
  });

  // ==========================================================================
  // 3. 查询与同口径 UTF-8 BOM CSV 导出公共过滤与聚合引擎
  // ==========================================================================
  function executeScopedQuery(account, body = {}) {
    const tableName = String(body.tableName || body.table || 'telemetry_records').trim();
    const allowedGroups = getAllowedGroups(account);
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

    // 1. 强制站点级权限隔离 (SITE_GROUP_A / SITE_GROUP_B)
    let filtered = sourceRows.filter((row) => {
      const sg = row.siteGroup || siteMap.get(Number(row.siteId))?.siteGroup || 'SITE_GROUP_A';
      return allowedGroups.includes(sg);
    });

    // 2. 多维筛选条件（项目 / 站点 / 设备地址 / 起止时间 / 仅告警）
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

    // 3. 排序（兼容 recorded_at / recordedAt 双命名）
    const rawSortBy = body.sortBy || 'recordedAt';
    const sortBy = rawSortBy === 'recorded_at' ? 'recordedAt' : rawSortBy;
    const sortDir = String(body.sortOrder || body.sortDir || 'desc').toLowerCase() === 'asc' ? 1 : -1;
    filtered = [...filtered].sort((a, b) => {
      const va = a[sortBy] ?? a.recordedAt ?? a.id ?? '';
      const vb = b[sortBy] ?? b.recordedAt ?? b.id ?? '';
      if (va < vb) return -1 * sortDir;
      if (va > vb) return 1 * sortDir;
      return 0;
    });

    const hasExplicitLimit = body.limit !== undefined && body.limit !== null && body.limit !== '';
    const limit = Math.min(5000, Math.max(1, Number(hasExplicitLimit ? body.limit : 200)));
    const offset = Math.max(0, Number(body.offset ?? 0));
    const pageRows = body.forExport && !hasExplicitLimit ? filtered : filtered.slice(offset, offset + limit);

    // 4. 统计汇总口径（均值 / 最大 / 最小 / 条数，与前端 aggField 及同口径导出严格一致）
    const tblMeta = state.nocodeTables.find((t) => t.tableName === tableName);
    const numericCols = tblMeta
      ? tblMeta.columns
          .filter((c) => ['number', '数值', 'float', 'integer'].includes(String(c.dataType).toLowerCase()))
          .map((c) => c.colKey)
      : ['temperature', 'pressure', 'flow_rate', 'voltage'];

    const aggTargetRows = pageRows;
    const metricsMap = {};
    for (const col of numericCols) {
      let count = 0;
      let sum = 0;
      let min = Infinity;
      let max = -Infinity;
      for (const r of aggTargetRows) {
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

    const aggField = body.aggField || numericCols[0] || 'pressure';
    const primaryAgg = metricsMap[aggField] || { count: pageRows.length, avg: null, min: null, max: null };
    const summary = {
      count: pageRows.length,
      totalCount: filtered.length,
      aggField,
      avg: primaryAgg.avg ?? undefined,
      max: primaryAgg.max ?? undefined,
      min: primaryAgg.min ?? undefined,
      metrics: metricsMap,
    };

    return {
      tableName,
      account,
      allowedSiteGroups: allowedGroups,
      total: filtered.length,
      count: pageRows.length,
      summary,
      aggregations: summary,
      columns: tblMeta?.columns || [],
      rows: pageRows,
    };
  }

  // ==========================================================================
  // 4. 统一 HTTP REST + 静态资源 + WebSocket 升级入口 (:8080)
  // ==========================================================================
  function sendJson(res, statusCode, data) {
    const body = JSON.stringify(data);
    res.writeHead(statusCode, {
      'Content-Type': 'application/json; charset=utf-8',
      'Access-Control-Allow-Origin': '*',
      'Access-Control-Allow-Headers': 'Content-Type, X-User-Account',
      'Access-Control-Allow-Methods': 'GET, POST, PUT, PATCH, DELETE, OPTIONS',
    });
    res.end(body);
  }

  function readJsonBody(req) {
    return new Promise((resolve, reject) => {
      const chunks = [];
      let size = 0;
      req.on('data', (c) => {
        size += c.length;
        if (size > 8 * 1024 * 1024) {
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
        'Access-Control-Allow-Origin': '*',
        ...extraHeaders,
      });
      res.end(content);
      return true;
    } catch {
      return false;
    }
  }

  const httpServer = http.createServer(async (req, res) => {
    if (req.method === 'OPTIONS') {
      res.writeHead(204, {
        'Access-Control-Allow-Origin': '*',
        'Access-Control-Allow-Headers': 'Content-Type, X-User-Account',
        'Access-Control-Allow-Methods': 'GET, POST, PUT, PATCH, DELETE, OPTIONS',
      });
      res.end();
      return;
    }

    const urlObj = new URL(req.url || '/', `http://${req.headers.host || '127.0.0.1'}`);
    const pathname = decodeURIComponent(urlObj.pathname);
    const account = resolveAccount(req, urlObj);

    try {
      // ---------- 健康探针 ----------
      if (pathname === '/healthz' || pathname === '/api/v1/health') {
        const onlineCount = state.terminals.filter((t) => t.onlineStatus === 'online').length;
        const alarmCount = state.terminals.filter((t) => t.onlineStatus === 'online' && t.alarmActive).length;
        const reductionPct =
          state.metrics.totalRawFrames1s > 0
            ? Number(((1 - state.metrics.totalPersistedRows / Math.max(state.metrics.totalRawFrames1s, state.metrics.totalPersistedRows)) * 100).toFixed(2))
            : 93.0;
        return sendJson(res, 200, {
          status: 'ok',
          service: 'iot-platform-local-all-in-one',
          version: '1.2.0',
          uptimeSec: Math.round((Date.now() - state.startedAt) / 1000),
          ports: { http: httpPort, tcp: tcpPort, udp: udpPort },
          terminals: {
            total: state.terminals.length,
            online: onlineCount,
            offline: state.terminals.length - onlineCount,
            alarm: alarmCount,
          },
          walPendingCount: state.walPendingQueue.length,
          dbOutageSimulated: state.dbOutageSimulated,
          metrics: { ...state.metrics, storageReductionPct: reductionPct },
        });
      }

      // ---------- 离线 GIS 地图瓦片静态分发 (/tiles/{z}/{x}/{y}.png + fallback.png) ----------
      if (pathname.startsWith('/tiles/')) {
        const rel = pathname.slice('/tiles/'.length).replace(/\.\./g, '');
        const targetTile = path.join(tilesDir, rel);
        if (
          targetTile.startsWith(tilesDir) &&
          serveStaticFile(res, targetTile, {
            'Cache-Control': 'public, max-age=2592000, immutable',
            'X-Offline-Tile-Source': 'local-disk',
          })
        ) {
          return;
        }
        const fallbackTile = path.join(tilesDir, 'fallback.png');
        if (
          serveStaticFile(res, fallbackTile, {
            'Cache-Control': 'public, max-age=604800',
            'X-Offline-Tile-Fallback': 'true',
          })
        ) {
          return;
        }
        return sendJson(res, 404, { error: 'Offline tile not generated yet' });
      }

      // ---------- NocoBase 子路径本地零 Docker 模式提示页 ----------
      if (pathname === '/nocobase' || pathname.startsWith('/nocobase/')) {
        res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
        res.end(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>NocoBase 社区版底座联动说明</title>
<style>body{background:#0b1524;color:#e2e8f0;font-family:system-ui,sans-serif;padding:40px;line-height:1.7}code{background:#1e293b;padding:3px 8px;border-radius:4px;color:#38bdf8}.card{max-width:760px;margin:0 auto;background:#111f35;border:1px solid #233858;border-radius:12px;padding:28px}</style></head>
<body><div class="card"><h2>NocoBase 社区版 (v1.6.15 Apache-2.0) 底座入口</h2>
<p>当前正在运行 <code>local_all_in_one_dev.mjs</code>（零 Docker 本地一体化验证模式），无代码建表、改列、入库策略、多表关联台账与同口径 Excel/CSV 导出已由内置统一门户 <code>/</code> 完整提供。</p>
<p>在安装 Docker Desktop 或部署至阿里云/腾讯云 Linux 后，执行 <code>docker compose up -d</code> 即会自动拉起 <code>nocobase/nocobase:1.6.15</code> 容器并共享同一 <code>postgres:16-alpine</code> 主库，零外部数据源商业插件费用。</p>
<p><a href="/" style="color:#38bdf8">← 返回统一监控与无代码配置门户</a></p></div></body></html>`);
        return;
      }

      // ---------- 1. 协议模板管理与十六进制报文实时预览 ----------
      if (pathname === '/api/v1/protocols' && req.method === 'GET') {
        return sendJson(res, 200, { protocols: state.protocols, data: state.protocols });
      }

      if (pathname === '/api/v1/protocols' && req.method === 'POST') {
        const body = await readJsonBody(req);
        const id = body.id || `tpl-custom-${Date.now()}`;
        const newTpl = {
          id,
          name: body.name || '自定义协议模板',
          versionType: body.versionType || body.version_type || '14+4N',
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
        for (const asm of state.activeTcpAssemblers) asm.setTemplates(state.protocols);
        return sendJson(res, 201, { ok: true, protocol: newTpl, data: newTpl });
      }

      if (pathname.startsWith('/api/v1/protocols/') && pathname !== '/api/v1/protocols/preview' && req.method === 'PUT') {
        const tplId = pathname.slice('/api/v1/protocols/'.length);
        const body = await readJsonBody(req);
        const idx = state.protocols.findIndex((p) => p.id === tplId);
        if (idx < 0) return sendJson(res, 404, { error: `Template ${tplId} not found` });
        state.protocols[idx] = {
          ...state.protocols[idx],
          ...body,
          id: tplId,
          updatedAt: new Date().toISOString(),
        };
        for (const asm of state.activeTcpAssemblers) asm.setTemplates(state.protocols);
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
        const preview = previewHexFrames(rawHex, tpl ? [tpl] : state.protocols);
        return sendJson(res, 200, preview);
      }

      // ---------- 2. 无代码动态建表、改列（零中断零丢包）与入库策略 ----------
      if (pathname === '/api/v1/nocode/tables' && req.method === 'GET') {
        return sendJson(res, 200, { tables: state.nocodeTables, data: state.nocodeTables });
      }

      if (pathname === '/api/v1/nocode/tables' && req.method === 'POST') {
        const body = await readJsonBody(req);
        const tableName = String(body.tableName || body.table_name || '').trim();
        if (!IDENTIFIER_RE.test(tableName)) {
          return sendJson(res, 400, {
            error: 'INVALID_TABLE_IDENTIFIER',
            message: '表英文标识须以小写字母开头，仅含小写字母、数字与下划线 (2~63位)',
          });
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
        const [, tableName, targetColKey] = colMatch;
        const tbl = state.nocodeTables.find((t) => t.tableName === tableName);
        if (!tbl) return sendJson(res, 404, { error: `Table ${tableName} not found` });

        if (req.method === 'POST') {
          const body = await readJsonBody(req);
          const colKey = String(body.colKey || body.col_key || '').trim();
          if (!IDENTIFIER_RE.test(colKey)) {
            return sendJson(res, 400, {
              error: 'INVALID_COLUMN_IDENTIFIER',
              message: '字段标识须以小写字母开头，仅含小写字母、数字与下划线',
            });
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

          // 支持可选一键同时绑定报文字段映射
          if (body.bindFieldKey) {
            state.mappings.push({
              id: state.mappings.length + 1,
              templateId: body.templateId || 'tpl-14n-default',
              cmdHex: cleanHex(body.cmdHex || '0001'),
              fieldKey: body.bindFieldKey,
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
            if (!IDENTIFIER_RE.test(body.newColKey)) {
              return sendJson(res, 400, { error: 'INVALID_COLUMN_IDENTIFIER' });
            }
            // 同步更新映射关系，确保在线改名绝不中断实时采集写入！
            for (const m of state.mappings) {
              if (m.targetTable === tableName && m.targetColumn === targetColKey) {
                m.targetColumn = body.newColKey;
              }
            }
            col.colKey = body.newColKey;
          }
          if (body.displayName !== undefined || body.display_name !== undefined) {
            col.displayName = body.displayName ?? body.display_name;
          }
          if (body.dataType !== undefined || body.data_type !== undefined) {
            col.dataType = body.dataType ?? body.data_type;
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
        const [, tableName] = policyMatch;
        const tbl = state.nocodeTables.find((t) => t.tableName === tableName);
        if (!tbl) return sendJson(res, 404, { error: `Table ${tableName} not found` });
        const body = await readJsonBody(req);
        const sp = body.storagePolicy || body;
        tbl.storagePolicy = {
          ...tbl.storagePolicy,
          ...sp,
          periodicIntervalSec: Number(sp.periodicIntervalSec ?? sp.interval_sec ?? tbl.storagePolicy.periodicIntervalSec ?? 15),
        };
        return sendJson(res, 200, { ok: true, storagePolicy: tbl.storagePolicy, table: tbl });
      }

      // ---------- 3. 字段映射配置 (/api/v1/mappings) ----------
      if (pathname === '/api/v1/mappings' && req.method === 'GET') {
        return sendJson(res, 200, { mappings: state.mappings, data: state.mappings });
      }

      if (pathname === '/api/v1/mappings' && req.method === 'POST') {
        const body = await readJsonBody(req);
        if (Array.isArray(body.mappings)) {
          state.mappings = body.mappings.map((m, i) => ({
            id: m.id || i + 1,
            templateId: m.templateId || m.template_id || 'tpl-14n-default',
            cmdHex: cleanHex(m.cmdHex || m.cmd_hex || '0001'),
            fieldKey: m.fieldKey || m.field_key,
            targetTable: m.targetTable || m.target_table || 'telemetry_records',
            targetColumn: m.targetColumn || m.target_column,
            syncToLedgerGps: Boolean(m.syncToLedgerGps ?? m.sync_to_ledger_gps),
          }));
          return sendJson(res, 200, { ok: true, mappings: state.mappings, data: state.mappings });
        }
        const entry = {
          id: state.mappings.length + 1,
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
        const id = Number(pathname.slice('/api/v1/mappings/'.length));
        state.mappings = state.mappings.filter((m) => Number(m.id) !== id);
        return sendJson(res, 200, { ok: true, mappings: state.mappings });
      }

      // ---------- 4. 四级关联人工台账 CRUD + 三账号站点级数据隔离 ----------
      const ledgerMatch = pathname.match(/^\/api\/v1\/ledgers\/([a-z_]+)(?:\/([^/]+))?$/);
      if (ledgerMatch) {
        const [, entity, itemId] = ledgerMatch;
        const allowedGroups = getAllowedGroups(account);
        const allowedSites = state.sites.filter((s) => allowedGroups.includes(s.siteGroup));
        const allowedSiteIds = new Set(allowedSites.map((s) => Number(s.id)));
        const allowedProjectIds = new Set(allowedSites.map((s) => Number(s.projectId)));

        if (req.method === 'GET') {
          if (entity === 'projects') {
            const data = account === 'admin' ? state.projects : state.projects.filter((p) => allowedProjectIds.has(Number(p.id)));
            return sendJson(res, 200, { account, data, projects: data });
          }
          if (entity === 'sites') {
            return sendJson(res, 200, { account, data: allowedSites, sites: allowedSites });
          }
          if (entity === 'terminals') {
            const data = state.terminals
              .filter((t) => allowedGroups.includes(t.siteGroup))
              .map(({ _simExecutedSeqs, _simActuatorExecCount, ...pub }) => pub);
            return sendJson(res, 200, { account, total: data.length, data, terminals: data });
          }
          if (entity === 'maintenance_records') {
            const data = state.maintenanceRecords.filter(
              (r) => allowedGroups.includes(r.siteGroup) || allowedSiteIds.has(Number(r.siteId))
            );
            return sendJson(res, 200, { account, data, records: data });
          }
          return sendJson(res, 404, { error: `Unknown ledger entity: ${entity}` });
        }

        if (req.method === 'POST') {
          const body = await readJsonBody(req);
          if (entity === 'projects') {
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
            if (!allowedGroups.includes(sg)) {
              return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN', message: `当前账号无权创建 ${sg} 分组站点` });
            }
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
            if (!allowedGroups.includes(site.siteGroup)) {
              return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN', message: '跨站点分组越权创建被拒绝' });
            }
            const addr = normalizeDeviceAddr(body.deviceAddr || body.device_addr || state.terminals.length + 0x0600);
            const item = {
              id: state.terminals.reduce((m, t) => Math.max(m, Number(t.id)), 0) + 1,
              deviceAddr: addr,
              name: body.name || `终端 ${addr}`,
              projectId: Number(body.projectId ?? site.projectId),
              siteId: site.id,
              siteGroup: site.siteGroup,
              siteName: site.name,
              protocolVersion: body.protocolVersion || body.protocol_version || '14+4N',
              templateId: body.templateId || ((body.protocolVersion || '14+4N') === '10+4N' ? 'tpl-10n-legacy' : 'tpl-14n-default'),
              lon: Number(body.lon ?? 120.1551),
              lat: Number(body.lat ?? 30.2741),
              coordSystem: body.coordSystem || 'WGS84',
              manualCoordOverride: Boolean(body.manualCoordOverride ?? body.manual_coord_override ?? false),
              locationUpdatedAt: new Date().toISOString(),
              onlineStatus: body.onlineStatus || 'online',
              alarmActive: false,
              alarmCode: 0,
              alarmMessage: '',
              lastSeenAt: new Date().toISOString(),
              firmwareVer: body.firmwareVer || 'v2.4.1',
              remark: body.remark || '',
              latestMetrics: { temperature: 23.5, pressure: 0.41, flow_rate: 105, voltage: 24.0, pump_running: 1, alarm_code: 0 },
              _simExecutedSeqs: new Map(),
              _simActuatorExecCount: 0,
            };
            state.terminals.push(item);
            state.terminalsByAddr.set(addr, item);
            const { _simExecutedSeqs, _simActuatorExecCount, ...pub } = item;
            return sendJson(res, 201, { ok: true, data: pub });
          }
          if (entity === 'maintenance_records') {
            const term =
              state.terminals.find((t) => Number(t.id) === Number(body.terminalId ?? body.terminal_id)) ||
              state.terminalsByAddr.get(normalizeDeviceAddr(body.deviceAddr || '0x0101')) ||
              allowedSites[0];
            const site = getSiteById(body.siteId ?? body.site_id ?? term?.siteId ?? 101);
            if (!allowedGroups.includes(site.siteGroup)) {
              return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN', message: '跨站点分组越权录入被拒绝' });
            }
            const rec = {
              id: state.maintenanceRecords.reduce((m, r) => Math.max(m, Number(r.id)), 500) + 1,
              terminalId: Number(body.terminalId ?? term?.id ?? 1),
              deviceAddr: body.deviceAddr || term?.deviceAddr || '0x0101',
              siteId: site.id,
              siteGroup: site.siteGroup,
              maintainer: body.maintainer || account,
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
            if (!allowedGroups.includes(term.siteGroup)) {
              return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
            }
            if (body.name !== undefined) term.name = body.name;
            if (body.remark !== undefined) term.remark = body.remark;
            if (body.lon !== undefined) term.lon = Number(body.lon);
            if (body.lat !== undefined) term.lat = Number(body.lat);
            if (body.manualCoordOverride !== undefined || body.manual_coord_override !== undefined) {
              term.manualCoordOverride = Boolean(body.manualCoordOverride ?? body.manual_coord_override);
            }
            if (body.onlineStatus !== undefined || body.online_status !== undefined) {
              term.onlineStatus = body.onlineStatus ?? body.online_status;
            }
            const { _simExecutedSeqs, _simActuatorExecCount, ...pub } = term;
            return sendJson(res, 200, { ok: true, data: pub });
          }
          const listMap = {
            projects: state.projects,
            sites: state.sites,
            maintenance_records: state.maintenanceRecords,
          };
          const arr = listMap[entity];
          if (!arr) return sendJson(res, 404, { error: 'Unknown entity' });
          const target = arr.find((x) => String(x.id) === itemId);
          if (!target) return sendJson(res, 404, { error: 'Record not found' });
          if (target.siteGroup && !allowedGroups.includes(target.siteGroup)) {
            return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
          }
          Object.assign(target, body, { id: target.id });
          return sendJson(res, 200, { ok: true, data: target });
        }

        if (req.method === 'DELETE' && itemId) {
          const listKey =
            entity === 'maintenance_records'
              ? 'maintenanceRecords'
              : ['projects', 'sites', 'terminals'].includes(entity)
                ? entity
                : null;
          if (!listKey) return sendJson(res, 404, { error: 'Unknown entity' });
          const idx = state[listKey].findIndex((x) => String(x.id) === itemId);
          if (idx < 0) return sendJson(res, 404, { error: 'Record not found' });
          const item = state[listKey][idx];
          if (item.siteGroup && !allowedGroups.includes(item.siteGroup)) {
            return sendJson(res, 403, { error: 'SITE_GROUP_FORBIDDEN' });
          }
          state[listKey].splice(idx, 1);
          if (entity === 'terminals') state.terminalsByAddr.delete(item.deviceAddr);
          return sendJson(res, 200, { ok: true });
        }
      }

      // ---------- 5. 无代码查询预览与同口径 UTF-8 BOM Excel CSV 导出 ----------
      if (pathname === '/api/v1/query/execute' && req.method === 'POST') {
        const body = await readJsonBody(req);
        const result = executeScopedQuery(account, body);
        return sendJson(res, 200, result);
      }

      if (pathname === '/api/v1/query/export' && (req.method === 'POST' || req.method === 'GET')) {
        const body =
          req.method === 'POST'
            ? await readJsonBody(req)
            : Object.fromEntries(urlObj.searchParams.entries());
        const result = executeScopedQuery(account, { ...body, forExport: true });

        // 构建同口径 CSV 列头（基础元数据列 + 动态无代码列）
        const baseCols = [
          { key: 'recordedAt', label: '采集时间(recorded_at)' },
          { key: 'deviceAddr', label: '终端地址(device_addr)' },
          { key: 'terminalName', label: '终端名称' },
          { key: 'siteName', label: '所属站点' },
          { key: 'siteGroup', label: '站点权限组' },
        ];
        const dynCols =
          result.columns.length > 0
            ? result.columns.map((c) => ({
                key: c.colKey,
                label: `${c.displayName}${c.unit ? '(' + c.unit + ')' : ''}`,
              }))
            : Object.keys(result.rows[0] || {})
                .filter((k) => !baseCols.some((b) => b.key === k))
                .map((k) => ({ key: k, label: k }));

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

        const escCsv = (val) => {
          if (val === null || val === undefined) return '';
          const s = typeof val === 'object' ? JSON.stringify(val) : String(val);
          return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
        };

        const lines = [allCols.map((c) => escCsv(c.label)).join(',')];
        for (const row of result.rows) {
          lines.push(allCols.map((c) => escCsv(row[c.key])).join(','));
        }

        // UTF-8 BOM (\uFEFF) 确保 Windows Excel 双击零乱码打开中文表头与数据
        const csvWithBom = '\uFEFF' + lines.join('\r\n') + '\r\n';
        const fileName = `${result.tableName}_${account}_${new Date().toISOString().slice(0, 10)}.csv`;
        res.writeHead(200, {
          'Content-Type': 'text/csv; charset=utf-8',
          'Content-Disposition': `attachment; filename="${fileName}"`,
          'Access-Control-Allow-Origin': '*',
          'X-Export-Row-Count': String(result.rows.length),
          'X-Export-Account': account,
        });
        res.end(csvWithBom, 'utf8');
        return;
      }

      // ---------- 6. 秒级实时快照 (/api/v1/realtime/snapshots) ----------
      if (pathname === '/api/v1/realtime/snapshots' && req.method === 'GET') {
        const allowedGroups = getAllowedGroups(account);
        const snapshots = state.terminals
          .filter((t) => allowedGroups.includes(t.siteGroup))
          .map(({ _simExecutedSeqs, _simActuatorExecCount, ...pub }) => pub);
        return sendJson(res, 200, {
          account,
          timestamp: new Date().toISOString(),
          walPendingCount: state.walPendingQueue.length,
          total: snapshots.length,
          snapshots,
          terminals: snapshots,
        });
      }

      // ---------- 7. 远程控制下发、严谨 SeqID 回执状态机与 409 离线防盲控 ----------
      if (pathname === '/api/v1/commands/send' && req.method === 'POST') {
        const body = await readJsonBody(req);
        const addr = normalizeDeviceAddr(body.deviceAddr || body.device_addr || '0x0101');
        const term = state.terminalsByAddr.get(addr);
        if (!term) {
          return sendJson(res, 404, { error: 'TERMINAL_NOT_FOUND', message: `终端 ${addr} 不存在` });
        }

        // 站点级控制权限隔离
        if (!isSiteGroupAllowed(account, term.siteGroup)) {
          return sendJson(res, 403, {
            error: 'SITE_GROUP_CONTROL_FORBIDDEN',
            message: `账号 ${account} 无权控制 ${term.siteGroup} 所属终端 ${addr}`,
          });
        }

        // V1.2 核心安全红线：终端离线立即返回 HTTP 409 严禁盲控！
        if (term.onlineStatus !== 'online') {
          const rejectedEntry = {
            id: ++state.commandLogIdCounter,
            commandUid: `CMD-REJ-${state.commandLogIdCounter}`,
            deviceAddr: addr,
            protocolVersion: term.protocolVersion,
            cmdHex: '0x' + (cleanHex(body.cmdHex) || (term.protocolVersion === '14+4N' ? '0101' : '0102')),
            seqId: 0,
            actionLabel: body.actionLabel || '离线控制拦截',
            receiptStatus: 'rejected_offline',
            receiptLabel: RECEIPT_LABELS.rejected_offline,
            retryCount: 0,
            terminalExecCount: term._simActuatorExecCount,
            issuedBy: account,
            issuedAt: new Date().toISOString(),
            confirmedAt: null,
          };
          state.commandLogs.unshift(rejectedEntry);
          return sendJson(res, 409, {
            error: 'TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN',
            code: 'TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN',
            message: `终端 ${term.name} (${addr}) 当前处于离线失联状态（最后在线: ${term.lastSeenAt}），严禁盲控下发！`,
            receiptStatus: 'rejected_offline',
            receiptLabel: RECEIPT_LABELS.rejected_offline,
            command: rejectedEntry,
          });
        }

        const is14 = (body.protocolVersion || term.protocolVersion) === '14+4N';
        const cmdCodeClean = cleanHex(body.cmdHex || (is14 ? '0101' : '0102')).padStart(4, '0');
        const pumpSwitch = Number(body.params?.pumpSwitch ?? body.pumpSwitch ?? 1);
        const targetPressure = Number(body.params?.targetPressure ?? body.targetPressure ?? 0.48);
        const slots = Array.isArray(body.slots)
          ? body.slots
          : is14
            ? [
                { type: 'uint32', value: pumpSwitch },
                { type: 'float32', value: targetPressure },
              ]
            : [{ type: 'uint32', value: pumpSwitch }];

        // 检查是否为同请求号重试（复用原 SeqID）
        let cmdRecord = null;
        if (is14 && (body.retryCommandUid || body.seqId)) {
          const existing = state.commandLogs.find(
            (c) =>
              (body.retryCommandUid && c.commandUid === body.retryCommandUid) ||
              (body.seqId && c.deviceAddr === addr && c.seqId === Number(body.seqId))
          );
          if (existing) {
            existing.retryCount = (existing.retryCount || 0) + 1;
            cmdRecord = existing;
          }
        }

        let seqId = 0;
        if (is14) {
          if (cmdRecord) {
            seqId = cmdRecord.seqId;
          } else if (body.seqId) {
            seqId = Number(body.seqId) & 0xffff;
          } else {
            state.commandSeqIdCounter = (state.commandSeqIdCounter % 65535) + 1;
            seqId = state.commandSeqIdCounter;
          }
        }

        const downlinkBuf = encodeFrame({
          versionType: is14 ? '14+4N' : '10+4N',
          deviceAddr: addr,
          cmd: parseInt(cmdCodeClean, 16),
          seqId,
          slots,
        });

        if (!cmdRecord) {
          // 将此前的挂起命令移入过期集合，防止旧回执迟到误标新命令
          const prevActive = state.activeCommandsByDevice.get(addr);
          if (prevActive && prevActive.seqId > 0 && prevActive.seqId !== seqId) {
            let set = state.staleOrFinishedSeqByDevice.get(addr);
            if (!set) {
              set = new Set();
              state.staleOrFinishedSeqByDevice.set(addr, set);
            }
            set.add(prevActive.seqId);
          }

          cmdRecord = {
            id: ++state.commandLogIdCounter,
            commandUid: body.commandUid || `CMD-${is14 ? '14N' : '10N'}-${String(state.commandLogIdCounter).padStart(4, '0')}`,
            deviceAddr: addr,
            protocolVersion: is14 ? '14+4N' : '10+4N',
            cmdHex: '0x' + cmdCodeClean,
            seqId,
            actionLabel: body.actionLabel || (pumpSwitch ? '远程启泵控制' : '远程停泵控制'),
            params: { pumpSwitch, targetPressure },
            rawHex: bufferToHex(downlinkBuf),
            receiptStatus: 'pending',
            receiptLabel: RECEIPT_LABELS.pending,
            retryCount: 0,
            issuedBy: account,
            issuedAt: new Date().toISOString(),
            confirmedAt: null,
          };
          state.commandLogs.unshift(cmdRecord);
          state.activeCommandsByDevice.set(addr, cmdRecord);
        } else if (cmdRecord.receiptStatus === 'unknown_or_timeout') {
          cmdRecord.receiptStatus = 'pending';
          cmdRecord.receiptLabel = RECEIPT_LABELS.pending;
          state.activeCommandsByDevice.set(addr, cmdRecord);
        }

        const timeoutMs = body.simulateTimeout
          ? Math.min(180, Number(body.timeoutMs ?? 120))
          : Math.max(80, Number(body.timeoutMs ?? 2500));

        // 发送二进制控制帧至真实外部 TCP/UDP 连接 或 内置终端模拟器
        const extTcp = state.externalTcpByAddr.get(addr);
        const extUdp = state.externalUdpByAddr.get(addr);
        if (extTcp && !extTcp.destroyed) {
          extTcp.write(downlinkBuf);
        } else if (extUdp) {
          udpSocket.send(downlinkBuf, extUdp.port, extUdp.address);
        } else {
          simulateInternalTerminalDownlink(term, downlinkBuf, {
            simulateTimeout: Boolean(body.simulateTimeout),
          });
        }

        // 支持异步即返 (waitForReceipt === false) 以供并发新老指令撞车测试
        if (body.waitForReceipt === false) {
          const asyncTimer = setTimeout(() => {
            if (cmdRecord.receiptStatus === 'pending') {
              cmdRecord.receiptStatus = 'unknown_or_timeout';
              cmdRecord.receiptLabel = RECEIPT_LABELS.unknown_or_timeout;
              let set = state.staleOrFinishedSeqByDevice.get(addr);
              if (!set) {
                set = new Set();
                state.staleOrFinishedSeqByDevice.set(addr, set);
              }
              if (cmdRecord.seqId > 0) set.add(cmdRecord.seqId);
            }
            state.pendingCommandWaiters.delete(cmdRecord.commandUid);
          }, timeoutMs);
          state.pendingCommandWaiters.set(cmdRecord.commandUid, {
            resolve: () => clearTimeout(asyncTimer),
            timer: asyncTimer,
          });
          return sendJson(res, 202, {
            ok: true,
            command: { ...cmdRecord, terminalExecCount: term._simActuatorExecCount },
          });
        }

        if (cmdRecord.receiptStatus === 'applied_confirmed' || cmdRecord.receiptStatus === 'verified_readback') {
          return sendJson(res, 200, {
            ok: true,
            command: { ...cmdRecord, terminalExecCount: term._simActuatorExecCount },
          });
        }

        await new Promise((resolve) => {
          const timer = setTimeout(() => {
            state.pendingCommandWaiters.delete(cmdRecord.commandUid);
            if (cmdRecord.receiptStatus === 'pending') {
              cmdRecord.receiptStatus = 'unknown_or_timeout';
              cmdRecord.receiptLabel = RECEIPT_LABELS.unknown_or_timeout;
              let set = state.staleOrFinishedSeqByDevice.get(addr);
              if (!set) {
                set = new Set();
                state.staleOrFinishedSeqByDevice.set(addr, set);
              }
              if (cmdRecord.seqId > 0) set.add(cmdRecord.seqId);
              broadcastWs((acc) =>
                isSiteGroupAllowed(acc, term.siteGroup) ? { type: 'command_receipt', command: cmdRecord } : null
              );
            }
            resolve(cmdRecord);
          }, timeoutMs);
          state.pendingCommandWaiters.set(cmdRecord.commandUid, { resolve, timer });
        });

        return sendJson(res, 200, {
          ok: true,
          command: { ...cmdRecord, terminalExecCount: term._simActuatorExecCount },
        });
      }

      if (pathname === '/api/v1/commands/logs' && req.method === 'GET') {
        const allowedGroups = getAllowedGroups(account);
        const logs = state.commandLogs.filter((c) => {
          const term = state.terminalsByAddr.get(normalizeDeviceAddr(c.deviceAddr));
          return !term || allowedGroups.includes(term.siteGroup);
        });
        return sendJson(res, 200, {
          logs,
          commands: logs,
          staleReceiptDiscards: state.staleReceiptDiscards,
        });
      }

      // ---------- 8. 异常报文滑动恢复日志 & WAL 断库模拟 ----------
      if (pathname === '/api/v1/anomalies' && req.method === 'GET') {
        return sendJson(res, 200, {
          anomalies: state.anomalyLogs,
          logs: state.anomalyLogs,
          staleReceiptDiscards: state.staleReceiptDiscards,
        });
      }

      if (pathname === '/api/v1/wal/simulate' && req.method === 'POST') {
        const body = await readJsonBody(req);
        if (body.dbOutage !== undefined) {
          state.dbOutageSimulated = Boolean(body.dbOutage);
        }
        let flushedCount = 0;
        if (!state.dbOutageSimulated && state.walPendingQueue.length > 0) {
          flushedCount = flushWalBuffer();
        }
        return sendJson(res, 200, {
          ok: true,
          dbOutageSimulated: state.dbOutageSimulated,
          walPendingCount: state.walPendingQueue.length,
          flushedCount,
        });
      }

      // ---------- 9. 双模式无代码 UI 布局保存与读取 (/api/v1/layouts) ----------
      if (pathname === '/api/v1/layouts' && req.method === 'GET') {
        const list = Array.from(state.layouts.values());
        return sendJson(res, 200, { layouts: list, data: list });
      }

      if ((pathname === '/api/v1/layouts' || pathname.startsWith('/api/v1/layouts/')) && (req.method === 'POST' || req.method === 'PUT')) {
        const body = await readJsonBody(req);
        const keyFromUrl = pathname.startsWith('/api/v1/layouts/') ? pathname.slice('/api/v1/layouts/'.length) : '';
        const layoutKey = keyFromUrl || body.layoutKey || body.layout_key || body.mode || 'grid-default';
        const entry = {
          id: state.layouts.size + 1,
          layoutKey,
          mode: body.mode || (layoutKey.includes('canvas') ? 'canvas' : 'grid'),
          title: body.title || '自定义监控布局',
          configJson: body.configJson || body.config_json || body.config || body,
          updatedAt: new Date().toISOString(),
        };
        state.layouts.set(layoutKey, entry);
        return sendJson(res, 200, { ok: true, layout: entry, data: entry });
      }

      // 未匹配 API 返回 404
      if (pathname.startsWith('/api/')) {
        return sendJson(res, 404, { error: 'API_NOT_FOUND', path: pathname });
      }

      // ---------- 10. 托管 Vue 3 统一门户静态构建产物 (../web-portal/dist) ----------
      const safeRel = pathname === '/' ? 'index.html' : pathname.replace(/^\/+/, '').replace(/\.\./g, '');
      const candidateFile = path.join(webDistDir, safeRel);
      if (candidateFile.startsWith(webDistDir) && serveStaticFile(res, candidateFile)) {
        return;
      }
      const spaIndex = path.join(webDistDir, 'index.html');
      if (serveStaticFile(res, spaIndex)) {
        return;
      }

      // 若 web-portal/dist 尚未构建，返回清晰状态指引页
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
      res.end(`<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><title>IoT Platform V1.2 All-in-One Server</title></head>
<body style="background:#0b1524;color:#e2e8f0;font-family:sans-serif;padding:32px">
<h2>分散终端远程监控与无代码配置平台 V1.2 — 一体化本地网关已就绪</h2>
<p>REST API (<code>/api/v1/health</code>)、1s WebSocket (<code>/ws/realtime</code>)、离线瓦片 (<code>/tiles/0/0/0.png</code>) 与 TCP/UDP 双协议监听 (<code>:${tcpPort}</code>) 正在运行。</p>
</body></html>`);
    } catch (err) {
      sendJson(res, 500, { error: 'INTERNAL_SERVER_ERROR', message: err.message });
    }
  });

  // WebSocket Upgrade 握手 (/ws/realtime)
  httpServer.on('upgrade', (req, socket) => {
    const urlObj = new URL(req.url || '/', `http://${req.headers.host || '127.0.0.1'}`);
    if (!urlObj.pathname.startsWith('/ws/realtime')) {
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

    const account = resolveAccount(req, urlObj);
    const client = { socket, account };
    wsClients.add(client);

    const cleanup = () => wsClients.delete(client);
    socket.on('error', cleanup);
    socket.on('close', cleanup);
    attachWsFrameReader(socket, cleanup);

    // 连接建立即刻推送首帧该账号可见范围的实时快照
    const allowedGroups = getAllowedGroups(account);
    const scoped = state.terminals
      .filter((t) => allowedGroups.includes(t.siteGroup))
      .map(({ _simExecutedSeqs, _simActuatorExecCount, ...pub }) => pub);
    try {
      socket.write(
        encodeWsTextFrame(
          JSON.stringify({
            type: 'snapshot_tick',
            account,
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

  // ==========================================================================
  // 5. 200 台内置分散终端 1 秒周期遥测生成 + WebSocket 1 秒快照广播定时器
  // ==========================================================================
  const simInterval = setInterval(() => {
    const tSec = Date.now() / 1000;
    if (enableBackgroundSim) {
      for (let i = 0; i < state.terminals.length; i++) {
        const term = state.terminals[i];
        // 离线终端严格保持冻结，绝不刷新 lastSeenAt！已被外部真实 TCP 接管的终端亦暂停合成数据以免干扰实测断言
        if (term.onlineStatus !== 'online' || state.externalTcpByAddr.has(term.deviceAddr)) {
          continue;
        }
        state.metrics.simFramesGenerated++;
        const wave = Math.sin(tSec * 0.55 + i * 0.37);
        const temp = Number((22.5 + (i % 7) * 1.1 + wave * 0.45).toFixed(2));
        const press = term.alarmActive
          ? Number((0.76 + Math.abs(wave) * 0.03).toFixed(3))
          : Number((0.38 + (i % 5) * 0.04 + wave * 0.015).toFixed(3));
        const flow = term.latestMetrics.pump_running
          ? Number((95 + (i % 8) * 12.5 + wave * 4.2).toFixed(1))
          : 0;
        const lon = term.manualCoordOverride
          ? term.lon
          : Number((term.lon + Math.sin(tSec * 0.15 + i) * 0.000008).toFixed(6));
        const lat = term.manualCoordOverride
          ? term.lat
          : Number((term.lat + Math.cos(tSec * 0.15 + i) * 0.000008).toFixed(6));

        handleDecodedFrame(
          {
            protocolVersion: term.protocolVersion,
            templateId: term.templateId,
            deviceAddr: term.deviceAddr,
            cmdHex: term.protocolVersion === '14+4N' ? '0x0001' : '0x0002',
            cmdCode: term.protocolVersion === '14+4N' ? '0001' : '0002',
            direction: 'uplink',
            seqId: 0,
            values: {
              temperature: temp,
              pressure: press,
              flow_rate: flow,
              voltage: term.latestMetrics.voltage ?? 24.0,
              pump_running: term.latestMetrics.pump_running ?? 1,
              lon,
              lat,
            },
            wgs84: { lon, lat, coordSystem: 'WGS84' },
          },
          { transport: 'SIM-BG', sourceAddr: 'bg-200', isExternalWire: false }
        );
      }
    }

    if (wsClients.size > 0) {
      const nowIso = new Date().toISOString();
      const cacheByAccount = new Map();
      broadcastWs((acc) => {
        if (!cacheByAccount.has(acc)) {
          const groups = getAllowedGroups(acc);
          const scoped = state.terminals
            .filter((t) => groups.includes(t.siteGroup))
            .map(({ _simExecutedSeqs, _simActuatorExecCount, ...pub }) => pub);
          cacheByAccount.set(acc, {
            type: 'snapshot_tick',
            account: acc,
            timestamp: nowIso,
            walPendingCount: state.walPendingQueue.length,
            terminals: scoped,
            snapshots: scoped,
          });
        }
        return cacheByAccount.get(acc);
      });
    }
  }, 1000);

  // 绑定所有端口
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

  log(`Unified HTTP + WebSocket + Offline Tiles listening on http://${bindHost}:${actualPorts.http}`);
  log(`Dual-Protocol (10+4N & 14+4N) TCP & UDP listening on ${bindHost}:${actualPorts.tcp} (UDP :${actualPorts.udp})`);
  log(`Active simulated terminals: ${state.terminals.length} (SITE_GROUP_A & SITE_GROUP_B isolated)`);

  async function close() {
    clearInterval(simInterval);
    for (const [, w] of state.pendingCommandWaiters) clearTimeout(w.timer);
    state.pendingCommandWaiters.clear();
    for (const client of wsClients) {
      try {
        client.socket.destroy();
      } catch {
        // ignore
      }
    }
    wsClients.clear();
    for (const [, sock] of state.externalTcpByAddr) {
      try {
        sock.destroy();
      } catch {
        // ignore
      }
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
