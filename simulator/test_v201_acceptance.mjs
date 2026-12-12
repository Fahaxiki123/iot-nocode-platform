#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V2.0.1 专项加固与三类设备模板驱动控制验收套件)
 * simulator/test_v201_acceptance.mjs
 *
 * 同时兼容编译版 Go `iot-gateway.exe` (+ PostgreSQL 16) 与 `--standalone` 零依赖本地一体化服务：
 *   1. 三类设备模板驱动控制闭环（含线级精确 HEX 字节打印与 0 字节拦截断言）：
 *      - 设备 A (`0x0401`): 纯只读传感器模板 (0 条下行指令) -> 控制请求返回 HTTP 400 + 0 线级字节
 *      - 设备 B (`0x0402`): 独立温控器模板 (1 槽 0x0103 `target_temp` [-40..80°C]) -> 越界 99.0°C 返回 HTTP 400 + 0 字节；有效 -18.5°C 精确发送 18B `14+4N` 帧并收 `0x8103` 确认
 *      - 设备 C (`0x0403`): 组合控制泵站板 (`tpl-14n-default` 2 槽 0x0101) -> 缺失 `pump_switch` / 越界返回 HTTP 400 + 0 字节；停机 `[0, 0.61]` 与运行 `[1, 0.61]` 精确发送 22B `14+4N` 帧并打印完整 HEX
 *   2. `0x002E` (=46B) 存量 10+4N 地址与 46B 14+4N 帧多候选共存（同时覆盖 TCP 分片/粘包 与 UDP）
 *   3. 即时回执单调终态不回退校验（连续 5 次模拟端即时回执全部保持 `applied_confirmed`，日志无回退 `pending`）
 *   4. WebSocket 安全加固：URL `?token=` 拒为 401；Cookie/Bearer 建连成功；登出 (`logout`) 与停用账号 (`isActive=false`) 在 <500ms 内即时断开活跃 WS
 *   5. `/api/v1/auth/verify-admin` 管理员门禁（匿名 401 / 普通运维 403 / 管理员 200）
 *   6. 映射目标列名实时投影 (`oxygen_raw` -> `oxygen_percent` 实时出现在 `/api/v1/realtime/snapshots`)
 *   7. 已有无代码列禁止修改 `dataType`（`PATCH` 改类型返回 HTTP 400，改中文名/单位返回 HTTP 200）
 *
 * 用法：
 *   node simulator/test_v201_acceptance.mjs                 # 仅隔离测试库，需 Go 2.0.2 + PG16 和 demo_water_legacy.sql
 *   node simulator/test_v201_acceptance.mjs --standalone    # Node 单机模拟，不能作为 Go、PG 或真机验收
 */

import net from 'node:net';
import dgram from 'node:dgram';
import crypto from 'node:crypto';
import assert from 'node:assert/strict';

import {
  encodeFrame,
  bufferToHex,
  ProtocolStreamAssembler,
} from './protocol_codec.mjs';
import { openTestTarget, commandFactory } from './test_target.mjs';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function apiCall(baseUrl, pathname, { method = 'GET', token = '', cookie = '', extraHeaders = {}, body } = {}) {
  const headers = { ...extraHeaders };
  if (token) headers['Authorization'] = `Bearer ${token}`;
  if (cookie) headers['Cookie'] = cookie;
  let payload;
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }
  const res = await fetch(`${baseUrl}${pathname}`, { method, headers, body: payload });
  const text = await res.text();
  let data = null;
  try {
    data = text ? JSON.parse(text) : null;
  } catch {
    data = { raw: text };
  }
  return { status: res.status, headers: res.headers, data };
}

async function loginAccount(baseUrl, account, password) {
  const res = await apiCall(baseUrl, '/api/v1/auth/login', {
    method: 'POST',
    body: { account, password },
  });
  assert.equal(res.status, 200, `Login failed for ${account}: ${JSON.stringify(res.data)}`);
  assert.ok(res.data?.token, `Login token missing for ${account}`);
  return res.data.token;
}

function connectTcp(host, port) {
  return new Promise((resolve, reject) => {
    const sock = net.createConnection({ host, port }, () => {
      sock.setNoDelay(true);
      resolve(sock);
    });
    sock.once('error', reject);
  });
}

function writeTcpChunk(sock, buf) {
  return new Promise((resolve, reject) => {
    sock.write(buf, (err) => (err ? reject(err) : resolve()));
  });
}

function sendUdpPacket(host, port, buf) {
  return new Promise((resolve, reject) => {
    const client = dgram.createSocket('udp4');
    client.send(buf, port, host, (err) => {
      client.close();
      if (err) reject(err);
      else resolve();
    });
  });
}

function openRawWebSocket(host, port, { path = '/ws/realtime', headers = {} } = {}) {
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64');
    const sock = net.createConnection({ host, port }, () => {
      const lines = [
        `GET ${path} HTTP/1.1`,
        `Host: ${host}:${port}`,
        'Upgrade: websocket',
        'Connection: Upgrade',
        `Sec-WebSocket-Key: ${key}`,
        'Sec-WebSocket-Version: 13',
        ...Object.entries(headers).map(([k, v]) => `${k}: ${v}`),
        '\r\n',
      ];
      sock.write(lines.join('\r\n'));
    });

    let headerBuf = Buffer.alloc(0);
    let upgraded = false;
    let closed = false;
    let closeResolvers = [];
    const closePromise = new Promise((r) => closeResolvers.push(r));

    const markClosed = (reason) => {
      if (closed) return;
      closed = true;
      for (const fn of closeResolvers) fn(reason);
      closeResolvers = [];
    };

    const timer = setTimeout(() => {
      sock.destroy();
      reject(new Error(`WS handshake timed out for ${path}`));
    }, 3000);

    sock.on('data', (chunk) => {
      if (!upgraded) {
        headerBuf = Buffer.concat([headerBuf, chunk]);
        const idx = headerBuf.indexOf('\r\n\r\n');
        if (idx === -1) return;
        clearTimeout(timer);
        const headerStr = headerBuf.subarray(0, idx).toString('utf8');
        const statusLine = headerStr.split('\r\n')[0];
        const statusCode = Number((statusLine.match(/HTTP\/\d\.\d\s+(\d{3})/) || [])[1] || 0);
        if (statusCode !== 101) {
          sock.destroy();
          resolve({ statusCode, statusLine, upgraded: false, sock: null, closePromise: Promise.resolve('rejected') });
          return;
        }
        upgraded = true;
        const leftover = headerBuf.subarray(idx + 4);
        if (leftover.length >= 2 && (leftover[0] & 0x0f) === 0x08) {
          markClosed('ws_close_frame');
        }
        resolve({ statusCode: 101, statusLine, upgraded: true, sock, closePromise });
        return;
      }
      // 检测服务端发送的 RFC6455 Close 控制帧 (opcode 0x08)
      if (chunk.length >= 2 && (chunk[0] & 0x0f) === 0x08) {
        markClosed('ws_close_frame');
      }
    });

    sock.on('end', () => markClosed('tcp_end'));
    sock.on('close', () => markClosed('tcp_close'));
    sock.on('error', (err) => {
      if (!upgraded) {
        clearTimeout(timer);
        reject(err);
      } else {
        markClosed('tcp_error');
      }
    });
  });
}

async function upsertTerminal(baseUrl, adminToken, siteId, spec) {
  const listRes = await apiCall(baseUrl, '/api/v1/ledgers/terminals', { token: adminToken });
  assert.equal(listRes.status, 200);
  const items = listRes.data.terminals || listRes.data.data || [];
  const found = items.find((t) => String(t.deviceAddr).toUpperCase() === spec.deviceAddr.toUpperCase());
  if (found) {
    assert.ok(process.argv.includes('--standalone'), '请使用新的隔离测试库，测试地址已被登记 ' + spec.deviceAddr);
    const upd = await apiCall(baseUrl, `/api/v1/ledgers/terminals/${found.id}`, {
      method: 'PUT',
      token: adminToken,
      body: { ...spec, siteId },
    });
    assert.ok(upd.status === 200 || upd.status === 201, `Update terminal ${spec.deviceAddr} failed: ${JSON.stringify(upd.data)}`);
    return { id: found.id, created: false };
  }
  const create = await apiCall(baseUrl, '/api/v1/ledgers/terminals', {
    method: 'POST',
    token: adminToken,
    body: { ...spec, siteId },
  });
  assert.ok(create.status === 200 || create.status === 201, `Create terminal ${spec.deviceAddr} failed: ${JSON.stringify(create.data)}`);
  const createdObj = create.data.data || create.data.terminal || create.data.item || {};
  return { id: createdObj.id, created: true };
}

async function runSuite() {
  const { host, httpPort, tcpPort, udpPort, baseUrl, managedServer, targetLabel } = await openTestTarget(40);

  const results = [];
  const recordPass = (name, detail) => {
    results.push({ name, passed: true, detail });
    console.log(`  [PASS] ${name} -> ${detail}`);
  };

  const wireProofHex = {};
  const openSockets = [];
  const createdTerminalIds = [];
  let adminToken = '';

  try {
    console.log('==============================================================================');
    console.log(' 三类设备模板驱动控制回归 · ' + targetLabel);
    console.log('==============================================================================');

    adminToken = await loginAccount(baseUrl, 'admin', 'Admin@2026!');
    const siteAToken = await loginAccount(baseUrl, 'operator_site_a', 'SiteA@2026!');

    // 获取站点 1 (SITE_GROUP_A) 的真实 ID（兼容 PG16 id=1 与 Node id=101）
    const sitesRes = await apiCall(baseUrl, '/api/v1/ledgers/sites', { token: adminToken });
    assert.equal(sitesRes.status, 200);
    const siteList = sitesRes.data.sites || sitesRes.data.data || [];
    const siteA = siteList.find((s) => s.siteGroup === 'SITE_GROUP_A');
    assert.ok(siteA, 'SITE_GROUP_A site must exist');

    // ========================================================================
    // 验收 1：三类设备模板驱动控制闭环（只读传感器 / 独立温控器 / 组合控制板）
    // ========================================================================
    {
      // 1A. 注册纯只读传感器模板 (0 条下行控制命令) + 独立温控器模板 (1 槽 0x0103 target_temp [-40..80°C])
      const readOnlyTpl = {
        id: 'tpl-v201-readonly-sensor',
        name: 'V2.0.1 纯监测只读传感器模板 (0 控制命令)',
        versionType: '14+4N',
        headerHex: 'AA55',
        tailHex: '55AA',
        endianness: 'little',
        checksumAlgo: 'CRC16-MODBUS',
        isActive: true,
        commands: [
          {
            cmdHex: '0x0004',
            name: '水质与溶氧只读遥测上报 (2槽位 22B)',
            direction: 'uplink',
            expectedSlots: 2,
            slotCount: 2,
            slots: [
              { slotIndex: 0, fieldKey: 'oxygen_raw', label: '原始溶氧读数', dataType: 'float32', scale: 1, offset: 0, unit: '%' },
              { slotIndex: 1, fieldKey: 'battery_v', label: '电池电压', dataType: 'float32', scale: 1, offset: 0, unit: 'V' },
            ],
          },
        ],
      };

      const tempCtrlTpl = {
        id: 'tpl-v201-temp-ctrl',
        name: 'V2.0.1 独立单槽温控器模板 (0x0103 18B)',
        versionType: '14+4N',
        headerHex: 'AA55',
        tailHex: '55AA',
        endianness: 'little',
        checksumAlgo: 'CRC16-MODBUS',
        isActive: true,
        commands: [
          {
            cmdHex: '0x0005',
            name: '冷链舱温湿度遥测上报 (2槽位 22B)',
            direction: 'uplink',
            expectedSlots: 2,
            slotCount: 2,
            slots: [
              { slotIndex: 0, fieldKey: 'chamber_temp', label: '舱室温度', dataType: 'float32', scale: 1, offset: 0, unit: '°C' },
              { slotIndex: 1, fieldKey: 'humidity', label: '相对湿度', dataType: 'float32', scale: 1, offset: 0, unit: '%RH' },
            ],
          },
          {
            cmdHex: '0x0103',
            name: '独立目标温度设定 (1槽位 18B)',
            direction: 'downlink',
            isControl: true,
            pairedCmdHex: '0x8103',
            pairedAckCmdHex: '8103',
            expectedSlots: 1,
            slotCount: 1,
            slots: [
              {
                slotIndex: 0,
                fieldKey: 'target_temp',
                label: '目标温度设定',
                dataType: 'float32',
                scale: 1,
                offset: 0,
                unit: '°C',
                controlWidget: 'number',
                controlKind: 'number',
                min: -40,
                max: 80,
                tolerance: 0.5,
              },
            ],
          },
          {
            cmdHex: '0x8103',
            name: '独立温控同号执行回执 (2槽位 22B)',
            direction: 'receipt',
            isReceipt: true,
            pairedCmdHex: '0x0103',
            pairedDownlinkCmdHex: '0103',
            expectedSlots: 2,
            slotCount: 2,
            slots: [
              { slotIndex: 0, fieldKey: 'exec_code', label: '执行结果码', dataType: 'uint32', scale: 1, offset: 0, unit: '' },
              { slotIndex: 1, fieldKey: 'applied_temp', label: '实际生效温度', dataType: 'float32', scale: 1, offset: 0, unit: '°C', tolerance: 0.5 },
            ],
          },
        ],
      };

      const r1 = await apiCall(baseUrl, '/api/v1/protocols', { method: 'POST', token: adminToken, body: readOnlyTpl });
      assert.ok(r1.status === 200 || r1.status === 201, `Save readonly template failed: ${JSON.stringify(r1.data)}`);
      const r2 = await apiCall(baseUrl, '/api/v1/protocols', { method: 'POST', token: adminToken, body: tempCtrlTpl });
      assert.ok(r2.status === 200 || r2.status === 201, `Save temp template failed: ${JSON.stringify(r2.data)}`);

      const command = await commandFactory(baseUrl, adminToken, managedServer);

      // 注册 3 台验收终端
      const tRo = await upsertTerminal(baseUrl, adminToken, siteA.id, {
        deviceAddr: '0x0401',
        name: 'V2.0.1 验收设备1-只读溶氧传感器',
        protocolVersion: '14+4N',
        templateId: 'tpl-v201-readonly-sensor',
        lon: 120.111,
        lat: 30.881,
      });
      if (tRo.created && tRo.id) createdTerminalIds.push(tRo.id);

      const tTemp = await upsertTerminal(baseUrl, adminToken, siteA.id, {
        deviceAddr: '0x0402',
        name: 'V2.0.1 验收设备2-独立冷链温控器',
        protocolVersion: '14+4N',
        templateId: 'tpl-v201-temp-ctrl',
        lon: 120.112,
        lat: 30.882,
      });
      if (tTemp.created && tTemp.id) createdTerminalIds.push(tTemp.id);

      const tCombo = await upsertTerminal(baseUrl, adminToken, siteA.id, {
        deviceAddr: '0x0403',
        name: 'V2.0.1 验收设备3-组合控制泵站板',
        protocolVersion: '14+4N',
        templateId: 'tpl-14n-default',
        lon: 120.113,
        lat: 30.883,
      });
      if (tCombo.created && tCombo.id) createdTerminalIds.push(tCombo.id);

      // --- 设备 1：纯只读传感器 (0x0401) ---
      const roSock = await connectTcp(host, tcpPort);
      openSockets.push(roSock);
      let roWireBytes = 0;
      roSock.on('data', (chunk) => {
        roWireBytes += chunk.length;
      });
      await writeTcpChunk(
        roSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0401,
          cmd: 0x0004,
          seqId: 0,
          slots: [
            { type: 'float32', value: 88.5 },
            { type: 'float32', value: 12.4 },
          ],
        })
      );
      await sleep(80);

      const roReject1 = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: { ...command('tpl-v201-readonly-sensor'), deviceAddr: '0x0401', cmdHex: '0x0101', slotValues: [1, 0.5] },
      });
      assert.equal(roReject1.status, 400, `Read-only sensor MUST return HTTP 400, got ${roReject1.status}: ${JSON.stringify(roReject1.data)}`);

      const roReject2 = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: { ...command('tpl-v201-readonly-sensor'), deviceAddr: '0x0401', params: { pump_switch: 1 } },
      });
      assert.equal(roReject2.status, managedServer ? 400 : 409, 'Missing command must not fall back to another command');
      if (!managedServer) assert.equal(roReject2.data.code, 'TEMPLATE_STALE');
      await sleep(50);
      assert.equal(roWireBytes, 0, `Read-only sensor MUST receive 0 wire bytes, got ${roWireBytes}`);

      // --- 设备 2：独立单槽温控器 (0x0402, 0x0103 18B) ---
      const tempSock = await connectTcp(host, tcpPort);
      openSockets.push(tempSock);
      const tempRawWireChunks = [];
      const tempAsm = new ProtocolStreamAssembler([tempCtrlTpl]);
      tempSock.on('data', (chunk) => {
        tempRawWireChunks.push(Buffer.from(chunk));
        const { frames } = tempAsm.push(chunk, { flush: false });
        for (const f of frames) {
          const appliedT = Number(f.values.target_temp);
          tempSock.write(
            encodeFrame({
              versionType: '14+4N',
              deviceAddr: 0x0402,
              cmd: 0x8103,
              seqId: f.seqId,
              slots: [
                { type: 'uint32', value: 1 },
                { type: 'float32', value: appliedT },
              ],
            })
          );
        }
      });
      await writeTcpChunk(
        tempSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0402,
          cmd: 0x0005,
          seqId: 0,
          slots: [
            { type: 'float32', value: -15.2 },
            { type: 'float32', value: 52.0 },
          ],
        })
      );
      await sleep(80);

      // 越界温度 99.0°C (超出 [-40, 80]) -> HTTP 400 + 0 线级字节！
      const tempOutOfRange = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: { ...command('tpl-v201-temp-ctrl'), deviceAddr: '0x0402', cmdHex: '0x0103', slotValues: [99.0], params: { target_temp: 99.0 } },
      });
      assert.equal(
        tempOutOfRange.status,
        400,
        `Out-of-range temp 99.0°C MUST return HTTP 400, got ${tempOutOfRange.status}: ${JSON.stringify(tempOutOfRange.data)}`
      );
      await sleep(40);
      assert.equal(tempRawWireChunks.length, 0, 'Out-of-range temp command MUST send 0 wire bytes');

      // 合法温度 -18.5°C -> 精确发送 18B (14+4*1) 帧且回执 applied_confirmed！
      const tempOk = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-v201-temp-ctrl'),
          deviceAddr: '0x0402',
          cmdHex: '0x0103',
          slotValues: [-18.5],
          params: { target_temp: -18.5 },
          actionLabel: '冷链目标温度设定 -18.5°C',
        },
      });
      assert.equal(tempOk.status, 200, `Valid temp command failed: ${JSON.stringify(tempOk.data)}`);
      assert.equal(tempOk.data.command.receiptStatus, 'applied_confirmed');
      const tempWireBuf = Buffer.concat(tempRawWireChunks);
      assert.equal(tempWireBuf.length, 18, `1-slot 14+4N temp command MUST be exactly 18 bytes, got ${tempWireBuf.length}B`);
      assert.equal(tempWireBuf.readUInt16LE(2), 18, 'FrameLen must be 18');
      assert.equal(tempWireBuf.readUInt16LE(4), 0x0402, 'DeviceAddr must be 0x0402');
      assert.equal(tempWireBuf.readUInt16LE(6), 0x0103, 'Cmd must be 0x0103');
      assert.ok(Math.abs(tempWireBuf.readFloatLE(10) - -18.5) < 1e-4, 'Slot[0] float32 must be -18.5');
      wireProofHex.temp18B = bufferToHex(tempWireBuf);
      if (!managedServer) {
        // Keep the original button binding and revision while the fixture is
        // edited. Neither an old form nor a refreshed disabled template may send.
        const original = command(tempCtrlTpl.id, '0x0103');
        const disabled = await apiCall(baseUrl, '/api/v1/protocols/' + tempCtrlTpl.id, {
          method: 'PUT', token: adminToken, body: { revision: original.templateRevision, isActive: false },
        });
        assert.equal(disabled.status, 200, JSON.stringify(disabled.data));
        assert.equal(disabled.data.template.revision, original.templateRevision + 1);
        for (const templateRevision of [original.templateRevision, disabled.data.template.revision]) {
          const rejected = await apiCall(baseUrl, '/api/v1/commands/send', {
            method: 'POST', token: adminToken, body: {
              ...original, commandUid: crypto.randomUUID(), templateRevision, deviceAddr: '0x0402', slotValues: [-18.5],
            },
          });
          assert.equal(rejected.status, 409, JSON.stringify(rejected.data));
          assert.equal(rejected.data.code, 'TEMPLATE_STALE');
        }
        await sleep(60);
        assert.equal(Buffer.concat(tempRawWireChunks).length, tempWireBuf.length, 'Disabled template emitted extra bytes');
        recordPass('C12 模板停用', '原修订号与最新修订号两次请求均返回 409 TEMPLATE_STALE，模拟终端新增接收 0 字节');
      }

      // --- 设备 3：组合控制泵站板 (0x0403, tpl-14n-default 0x0101 22B) ---
      const comboSock = await connectTcp(host, tcpPort);
      openSockets.push(comboSock);
      let comboRawChunks = [];
      const comboAsm = new ProtocolStreamAssembler();
      comboSock.on('data', (chunk) => {
        comboRawChunks.push(Buffer.from(chunk));
        const { frames } = comboAsm.push(chunk, { flush: false });
        for (const f of frames) {
          comboSock.write(
            encodeFrame({
              versionType: '14+4N',
              deviceAddr: 0x0403,
              cmd: 0x8101,
              seqId: f.seqId,
              slots: [
                { type: 'uint32', value: 1 },
                { type: 'float32', value: Number(f.values.target_pressure) },
              ],
            })
          );
        }
      });
      await writeTcpChunk(
        comboSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0403,
          cmd: 0x0001,
          seqId: 0,
          slots: [
            { type: 'float32', value: 23.0 },
            { type: 'float32', value: 0.40 },
            { type: 'float32', value: 0.0 },
            { type: 'float32', value: 380.0 },
            { type: 'uint32', value: 0 }, // 当前主泵停机
            { type: 'uint32', value: 0 },
            { type: 'float32', value: 120.113 },
            { type: 'float32', value: 30.883 },
          ],
        })
      );
      await sleep(80);

      // 仅传 target_pressure=0.61 而缺失 pump_switch -> 必须 HTTP 400 + 0 线级字节（绝不允许隐式填 pump_switch=1 启动停机水泵！）
      const partialCombo1 = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: { ...command('tpl-14n-default'), deviceAddr: '0x0403', cmdHex: '0x0101', params: { target_pressure: 0.61 } },
      });
      assert.equal(
        partialCombo1.status,
        400,
        `Combo cmd missing pump_switch MUST return HTTP 400, got ${partialCombo1.status}: ${JSON.stringify(partialCombo1.data)}`
      );

      const partialCombo2 = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: { ...command('tpl-14n-default'), deviceAddr: '0x0403', cmdHex: '0x0101', slotValues: [0.61] },
      });
      assert.equal(partialCombo2.status, 400, 'Combo cmd with 1-element slotValues MUST return HTTP 400');

      const outOfRangeCombo = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: { ...command('tpl-14n-default'), deviceAddr: '0x0403', cmdHex: '0x0101', slotValues: [0, 9.9], params: { pump_switch: 0, target_pressure: 9.9 } },
      });
      assert.equal(outOfRangeCombo.status, 400, 'Combo cmd pressure=9.9 MPa MUST return HTTP 400');
      await sleep(40);
      assert.equal(comboRawChunks.length, 0, 'Rejected partial/out-of-range combo cmds MUST send 0 wire bytes');

      // 显式停机组合指令 [pump_switch=0, target_pressure=0.61] -> 精确 22B 线级帧 (slot0=0, slot1=0.61)
      comboRawChunks = [];
      const comboStopped = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-14n-default'),
          deviceAddr: '0x0403',
          cmdHex: '0x0101',
          slotValues: [0, 0.61],
          params: { pump_switch: 0, target_pressure: 0.61 },
          actionLabel: '组合下发(保持停机+0.61MPa)',
        },
      });
      assert.equal(comboStopped.status, 200);
      assert.equal(comboStopped.data.command.receiptStatus, 'applied_confirmed');
      const comboStopBuf = Buffer.concat(comboRawChunks);
      assert.equal(comboStopBuf.length, 22, '2-slot 14+4N combo command must be 22 bytes');
      assert.equal(comboStopBuf.readUInt32LE(10), 0, 'Stopped pump slot[0] MUST be 0 (never implicitly 1!)');
      assert.ok(Math.abs(comboStopBuf.readFloatLE(14) - 0.61) < 1e-4, 'Slot[1] target_pressure must be 0.61');
      wireProofHex.comboStopped22B = bufferToHex(comboStopBuf);

      // 显式运行组合指令 [pump_switch=1, target_pressure=0.61] -> 精确 22B 线级帧 (slot0=1, slot1=0.61)
      comboRawChunks = [];
      const comboRunning = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-14n-default'),
          deviceAddr: '0x0403',
          cmdHex: '0x0101',
          slotValues: [1, 0.61],
          params: { pump_switch: 1, target_pressure: 0.61 },
          actionLabel: '组合下发(启动+0.61MPa)',
        },
      });
      assert.equal(comboRunning.status, 200);
      assert.equal(comboRunning.data.command.receiptStatus, 'applied_confirmed');
      const comboRunBuf = Buffer.concat(comboRawChunks);
      assert.equal(comboRunBuf.length, 22);
      assert.equal(comboRunBuf.readUInt32LE(10), 1, 'Running pump slot[0] must be 1');
      assert.ok(Math.abs(comboRunBuf.readFloatLE(14) - 0.61) < 1e-4, 'Slot[1] target_pressure must be 0.61');
      wireProofHex.comboRunning22B = bufferToHex(comboRunBuf);

      recordPass(
        '验收 1 三类设备模板驱动控制 (0隐式补全)',
        `只读传感器 400+0B；独立温控 99°C 400+0B / -18.5°C 18B 确认；组合板缺槽位 400+0B / [0,0.61] 与 [1,0.61] 22B 全部确认`
      );
      console.log(`    [WIRE HEX 18B 独立温控 0x0103 -18.5°C ] ${wireProofHex.temp18B}`);
      console.log(`    [WIRE HEX 22B 组合停机 0x0101 0/0.61  ] ${wireProofHex.comboStopped22B}`);
      console.log(`    [WIRE HEX 22B 组合运行 0x0101 1/0.61  ] ${wireProofHex.comboRunning22B}`);

      // ======================================================================
      // 验收 3：模拟端即时回复单调终态不回退校验（连续 5 次）
      // ======================================================================
      const fastUids = [];
      for (let i = 0; i < 5; i++) {
        const pVal = Number((0.42 + i * 0.03).toFixed(2));
        const rFast = await apiCall(baseUrl, '/api/v1/commands/send', {
          method: 'POST',
          token: adminToken,
          body: {
            ...command('tpl-14n-default'),
            deviceAddr: '0x0403',
            cmdHex: '0x0101',
            slotValues: [1, pVal],
            params: { pump_switch: 1, target_pressure: pVal },
            actionLabel: `极速回执单调校验#${i + 1}`,
          },
        });
        assert.equal(rFast.status, 200);
        assert.equal(rFast.data.command.receiptStatus, 'applied_confirmed', `Fast receipt #${i + 1} must stay applied_confirmed`);
        fastUids.push(rFast.data.command.commandUid);
      }
      await sleep(80);
      const logsRes = await apiCall(baseUrl, '/api/v1/commands/logs?deviceAddr=0x0403&limit=20', { token: adminToken });
      assert.equal(logsRes.status, 200);
      const logsList = logsRes.data.logs || logsRes.data.commands || [];
      for (const uid of fastUids) {
        const found = logsList.find((l) => l.commandUid === uid);
        assert.ok(found, `Fast receipt command ${uid} must exist in logs`);
        assert.equal(found.receiptStatus, 'applied_confirmed', `Fast receipt ${uid} MUST NOT regress to pending!`);
      }
      recordPass('验收 3 极速回执单调终态锁', '模拟端无主动延迟，连续 5 次同号回执全部保持 applied_confirmed，日志查询零回退 pending');

      // ======================================================================
      // 验收 6 & 7：映射目标列名实时投影 (`oxygen_raw` -> `oxygen_percent`) + 已有列改类型 400
      // ======================================================================
      const addColRes = await apiCall(baseUrl, '/api/v1/nocode/tables/telemetry_records/columns', {
        method: 'POST',
        token: adminToken,
        body: { colKey: 'oxygen_percent', displayName: '溶解氧饱和度', dataType: 'number', unit: '%' },
      });
      assert.ok(addColRes.status === 200 || addColRes.status === 201 || addColRes.status === 409, `Add oxygen_percent failed: ${JSON.stringify(addColRes.data)}`);

      const mapRes = await apiCall(baseUrl, '/api/v1/mappings', {
        method: 'POST',
        token: adminToken,
        body: {
          templateId: 'tpl-v201-readonly-sensor',
          cmdHex: '0004',
          fieldKey: 'oxygen_raw',
          targetTable: 'telemetry_records',
          targetColumn: 'oxygen_percent',
        },
      });
      assert.ok(mapRes.status === 200 || mapRes.status === 201, `Bind oxygen_raw -> oxygen_percent failed: ${JSON.stringify(mapRes.data)}`);

      await writeTcpChunk(
        roSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0401,
          cmd: 0x0004,
          seqId: 0,
          slots: [
            { type: 'float32', value: 94.25 },
            { type: 'float32', value: 12.6 },
          ],
        })
      );
      await sleep(120);

      const snapAfterMap = await apiCall(baseUrl, '/api/v1/realtime/snapshots', { token: adminToken });
      const roSnap = (snapAfterMap.data.snapshots || snapAfterMap.data.terminals || []).find(
        (t) => String(t.deviceAddr).toUpperCase() === '0X0401'
      );
      assert.ok(roSnap, '0x0401 must exist in realtime snapshots');
      assert.ok(
        Math.abs(Number(roSnap.latestMetrics?.oxygen_percent) - 94.25) < 0.01,
        `Mapped target column oxygen_percent must be projected live into latestMetrics (got ${JSON.stringify(roSnap.latestMetrics)})`
      );
      recordPass('验收 6 映射目标列名实时投影', '0x0401 上报 oxygen_raw=94.25 经映射实时投影为 latestMetrics.oxygen_percent=94.25');

      // 已有列修改 dataType 必须返回 HTTP 400！
      const badTypePatch = await apiCall(baseUrl, '/api/v1/nocode/tables/telemetry_records/columns/oxygen_percent', {
        method: 'PATCH',
        token: adminToken,
        body: { dataType: 'text', displayName: '非法改类型测试' },
      });
      assert.equal(
        badTypePatch.status,
        400,
        `PATCH changing existing column dataType MUST return HTTP 400, got ${badTypePatch.status}: ${JSON.stringify(badTypePatch.data)}`
      );

      // 仅修改显示名称与单位返回 HTTP 200
      const okMetaPatch = await apiCall(baseUrl, '/api/v1/nocode/tables/telemetry_records/columns/oxygen_percent', {
        method: 'PATCH',
        token: adminToken,
        body: { displayName: '溶解氧饱和度(已更新)', unit: '%sat' },
      });
      assert.equal(okMetaPatch.status, 200, `PATCH displayName/unit must succeed, got ${okMetaPatch.status}: ${JSON.stringify(okMetaPatch.data)}`);
      recordPass('验收 7 无代码列数据类型不可变保护', 'PATCH 更改已有列 dataType 返回 HTTP 400；修改中文显示名与单位返回 HTTP 200');
    }

    // ========================================================================
    // 验收 2：`0x002E` (=46B) 存量 10+4N 地址与 46B 14+4N 帧多候选共存 (TCP + UDP)
    // ========================================================================
    {
      const t2e = await upsertTerminal(baseUrl, adminToken, siteA.id, {
        deviceAddr: '0x002E',
        name: 'V2.0.1 边界碰撞测试-存量10+4N(0x002E)',
        protocolVersion: '10+4N',
        templateId: 'tpl-10n-legacy',
      });
      if (t2e.created && t2e.id) createdTerminalIds.push(t2e.id);

      const t0002 = await upsertTerminal(baseUrl, adminToken, siteA.id, {
        deviceAddr: '0x0002',
        name: 'V2.0.1 边界碰撞测试-新版14+4N(0x0002/46B)',
        protocolVersion: '14+4N',
        templateId: 'tpl-14n-default',
      });
      if (t0002.created && t0002.id) createdTerminalIds.push(t0002.id);

      // 最极端碰撞帧：
      //   legacy2E_tcp: AA 55 [2E 00] [02 00] ... (26B, Addr=0x002E 10+4N, Cmd=0x0002)
      //   frame14_0002: AA 55 [2E 00] [02 00] [01 00] ... (46B, FrameLen=46=0x002E, Addr=0x0002 14+4N, Cmd=0x0001)
      //   注意两者前 6 个字节 AA 55 2E 00 02 00 完全相同！！
      const legacy2E_tcp = encodeFrame({
        versionType: '10+4N',
        deviceAddr: 0x002e,
        cmd: 0x0002,
        slots: [
          { type: 'float32', value: 27.25 },
          { type: 'float32', value: 0.35 },
          { type: 'float32', value: 24.0 },
          { type: 'uint32', value: 1 },
        ],
      });
      const frame14_0002_tcp = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0002,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'float32', value: 33.75 },
          { type: 'float32', value: 0.55 },
          { type: 'float32', value: 112.0 },
          { type: 'float32', value: 380.0 },
          { type: 'uint32', value: 1 },
          { type: 'uint32', value: 0 },
          { type: 'float32', value: 120.15 },
          { type: 'float32', value: 30.85 },
        ],
      });
      assert.equal(bufferToHex(legacy2E_tcp.subarray(0, 6)), 'AA 55 2E 00 02 00');
      assert.equal(bufferToHex(frame14_0002_tcp.subarray(0, 6)), 'AA 55 2E 00 02 00');

      const anomBefore = (await apiCall(baseUrl, '/api/v1/anomalies', { token: adminToken })).data.anomalies.length;

      // TCP 分片 (26B+20B 切在最危险的 10+4N 边界上!) + 粘包发送
      const mixSock = await connectTcp(host, tcpPort);
      openSockets.push(mixSock);
      await writeTcpChunk(mixSock, frame14_0002_tcp.subarray(0, 26));
      await sleep(40);
      await writeTcpChunk(mixSock, Buffer.concat([frame14_0002_tcp.subarray(26), legacy2E_tcp]));
      await sleep(120);

      const snapTcp = (await apiCall(baseUrl, '/api/v1/realtime/snapshots', { token: adminToken })).data.snapshots || [];
      const s2eTcp = snapTcp.find((t) => String(t.deviceAddr).toUpperCase() === '0X002E');
      const s02Tcp = snapTcp.find((t) => String(t.deviceAddr).toUpperCase() === '0X0002');
      assert.ok(s2eTcp && Math.abs(Number(s2eTcp.latestMetrics?.temperature) - 27.25) < 0.02, 'TCP 0x002E 10+4N must decode 27.25°C');
      assert.ok(s02Tcp && Math.abs(Number(s02Tcp.latestMetrics?.temperature) - 33.75) < 0.02, 'TCP 46B 14+4N 0x0002 must decode 33.75°C');

      // 结束同址 TCP 会话后再用 UDP，避免并发端点冲突。
      mixSock.destroy();
      await sleep(100);
      // UDP 同样发送前 6 字节完全重合的 26B 10+4N 与 46B 14+4N 数据报
      const legacy2E_udp = encodeFrame({
        versionType: '10+4N',
        deviceAddr: 0x002e,
        cmd: 0x0002,
        slots: [
          { type: 'float32', value: 28.75 },
          { type: 'float32', value: 0.37 },
          { type: 'float32', value: 24.2 },
          { type: 'uint32', value: 1 },
        ],
      });
      const frame14_0002_udp = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0002,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'float32', value: 34.25 },
          { type: 'float32', value: 0.58 },
          { type: 'float32', value: 118.0 },
          { type: 'float32', value: 381.0 },
          { type: 'uint32', value: 1 },
          { type: 'uint32', value: 0 },
          { type: 'float32', value: 120.16 },
          { type: 'float32', value: 30.86 },
        ],
      });
      await sendUdpPacket(host, udpPort, legacy2E_udp);
      await sendUdpPacket(host, udpPort, frame14_0002_udp);
      await sleep(140);

      const snapUdp = (await apiCall(baseUrl, '/api/v1/realtime/snapshots', { token: adminToken })).data.snapshots || [];
      const s2eUdp = snapUdp.find((t) => String(t.deviceAddr).toUpperCase() === '0X002E');
      const s02Udp = snapUdp.find((t) => String(t.deviceAddr).toUpperCase() === '0X0002');
      assert.ok(s2eUdp && Math.abs(Number(s2eUdp.latestMetrics?.temperature) - 28.75) < 0.02, 'UDP 0x002E 10+4N must decode 28.75°C');
      assert.ok(s02Udp && Math.abs(Number(s02Udp.latestMetrics?.temperature) - 34.25) < 0.02, 'UDP 46B 14+4N 0x0002 must decode 34.25°C');

      const anomAfter = (await apiCall(baseUrl, '/api/v1/anomalies', { token: adminToken })).data.anomalies.length;
      assert.equal(anomAfter, anomBefore, '0x002E vs 46B coexistence MUST produce 0 false frame anomalies');

      recordPass(
        '验收 2 0x002E(=46B) 多候选共存 (TCP+UDP)',
        '前 6 字节完全重合 (AA 55 2E 00 02 00) 的 26B 10+4N 与 46B 14+4N 在 TCP(含26B分片+粘包) 及 UDP 下 100% 精准解出且 0 误报异常'
      );
    }

    // ========================================================================
    // 验收 4 & 5：WS 安全加固 (?token= 401 + 登出/停用即时踢线) & verify-admin 门禁
    // ========================================================================
    {
      // 验收 5: /api/v1/auth/verify-admin (401 / 403 / 200)
      const vaAnon = await apiCall(baseUrl, '/api/v1/auth/verify-admin');
      assert.equal(vaAnon.status, 401, `Anonymous verify-admin MUST return 401, got ${vaAnon.status}`);

      const vaSiteA = await apiCall(baseUrl, '/api/v1/auth/verify-admin', { token: siteAToken });
      assert.equal(vaSiteA.status, 403, `Non-admin verify-admin MUST return 403, got ${vaSiteA.status}`);

      const vaAdmin = await apiCall(baseUrl, '/api/v1/auth/verify-admin', { token: adminToken });
      assert.equal(vaAdmin.status, 200, `Admin verify-admin MUST return 200, got ${vaAdmin.status}`);
      recordPass('验收 5 /api/v1/auth/verify-admin 门禁', '匿名返回 401；operator_site_a 返回 403；admin 返回 200');

      // 验收 4: 临时测试账号 WS ?token= 拒为 401 + logout/disable <500ms 即时断连
      const tmpAcct = 'v202_ws_' + crypto.randomBytes(6).toString('hex');
      const tmpPwd = crypto.randomBytes(18).toString('base64url') + 'A1!';
      const createU = await apiCall(baseUrl, '/api/v1/auth/users', {
        method: 'POST',
        token: adminToken,
        body: {
          account: tmpAcct,
          displayName: 'WS吊销验收临时账号',
          password: tmpPwd,
          allowedSiteGroup: 'SITE_GROUP_A',
          canControl: false,
          canEditNocode: false,
        },
      });
      assert.ok([200, 201].includes(createU.status), '无法创建临时测试账号 · ' + JSON.stringify(createU.data));

      const tok1 = await loginAccount(baseUrl, tmpAcct, tmpPwd);

      // 4A. URL ?token= 必须被拒为 HTTP 401
      const queryWs = await openRawWebSocket(host, httpPort, { path: `/ws/realtime?token=${encodeURIComponent(tok1)}` });
      assert.equal(queryWs.statusCode, 401, `WS ?token= MUST return 401, got ${queryWs.statusCode}`);

      // 4B. Cookie 建连成功，随后 logout 必须在 <500ms 内主动关闭 WS
      const cookieWs = await openRawWebSocket(host, httpPort, {
        path: '/ws/realtime',
        headers: { Cookie: `iot_session=${tok1}` },
      });
      assert.equal(cookieWs.statusCode, 101, 'WS Cookie auth must upgrade (101)');

      const tLogout0 = performance.now();
      const logoutRes = await apiCall(baseUrl, '/api/v1/auth/logout', { method: 'POST', token: tok1 });
      assert.equal(logoutRes.status, 200);
      const logoutClosed = await Promise.race([
        cookieWs.closePromise.then(() => true),
        sleep(500).then(() => false),
      ]);
      const logoutDisconnectMs = (performance.now() - tLogout0).toFixed(1);
      if (cookieWs.sock) cookieWs.sock.destroy();
      assert.ok(Number(logoutDisconnectMs) < 500, 'Logout took too long');
      assert.equal(logoutClosed, true, 'Active WS socket MUST be closed within 500ms after POST /api/v1/auth/logout');

      // 4C. Bearer 建连成功，随后管理员停用账号 isActive=false 必须在 <500ms 内主动关闭 WS
      const tok2 = await loginAccount(baseUrl, tmpAcct, tmpPwd);
      const bearerWs = await openRawWebSocket(host, httpPort, {
        path: '/ws/realtime',
        headers: { Authorization: `Bearer ${tok2}` },
      });
      assert.equal(bearerWs.statusCode, 101, 'WS Bearer auth must upgrade (101)');

      const tDisable0 = performance.now();
      const disRes = await apiCall(baseUrl, `/api/v1/auth/users/${tmpAcct}`, {
        method: 'PATCH',
        token: adminToken,
        body: { isActive: false },
      });
      assert.equal(disRes.status, 200);
      const disableClosed = await Promise.race([
        bearerWs.closePromise.then(() => true),
        sleep(500).then(() => false),
      ]);
      const disableDisconnectMs = (performance.now() - tDisable0).toFixed(1);
      if (bearerWs.sock) bearerWs.sock.destroy();
      assert.ok(Number(disableDisconnectMs) < 500, 'Disable took too long');
      assert.equal(disableClosed, true, 'Active WS socket MUST be closed within 500ms after PATCH user isActive=false');

      const afterDisableMe = await apiCall(baseUrl, '/api/v1/auth/me', { token: tok2 });
      assert.equal(afterDisableMe.status, 401, 'Revoked token must return 401 on /api/v1/auth/me');

      recordPass(
        '验收 4 WebSocket 安全与即时吊销',
        `?token= 拒为 401；logout 断连 ${logoutDisconnectMs}ms (<500ms)；停用账号断连 ${disableDisconnectMs}ms (<500ms)`
      );
    }

    console.log('==============================================================================');
    console.log(` ${results.length} 组测试通过 · ${targetLabel}`);
    console.log('==============================================================================');
  } finally {
    for (const s of openSockets) {
      try {
        s.destroy();
      } catch {}
    }
    // 若连接外部常驻网关，清理本次创建的临时验收终端避免污染台账
    if (!managedServer && adminToken && createdTerminalIds.length > 0) {
      for (const id of createdTerminalIds) {
        try {
          await apiCall(baseUrl, `/api/v1/ledgers/terminals/${id}`, { method: 'DELETE', token: adminToken });
        } catch {}
      }
    }
    if (managedServer) {
      await managedServer.close();
    }
  }
}

await runSuite();
