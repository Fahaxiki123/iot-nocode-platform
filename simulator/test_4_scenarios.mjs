#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V2.0 全量 20 项复审修复闭环 E2E 自动化验收套件)
 * simulator/test_4_scenarios.mjs
 *
 * 同时兼容实测编译版 Go `iot-gateway.exe` (+ PostgreSQL 16) 与 Node `local_all_in_one_dev.mjs` V2.0：
 *   - 0. 真实 PBKDF2 登录与零信任鉴权 (#2)：匿名请求(含伪造 X-User-Account: admin)返回 401，非管理员改表返回 403
 *   - 1. 半帧分片 & 502B 合法帧长残帧 500ms 超时滑动恢复 (#10)：13B+33B 正常拼包 + 502B 残帧超时记 incomplete_frame_timeout 并 100% 解出后续帧
 *   - 2. 粘包与载荷撞帧尾：单包 92B (2×46B) 且数据槽位内嵌 0x55 0xAA 字节 -> 精准切出 2 条完整记录
 *   - 3. 坏长度(10/900) / 错 CRC / NaN 浮点滑动恢复 + 10+4N UDP 缺省列 NULL 验证 (#9, #11)
 *   - 4. 严格回执核对 (0.48 vs 0.15 容差拦截 -> readback_mismatch, exec_code!=1 -> exec_failed, #4)、
 *        旧 SeqID 迟到丢弃、同会话同号重试幂等、断线重连新会话隔离 (#5)、10+4N 不支持设压 400 拦截与回读核对 (#7)
 *   - 5. 在线高频 TCP 采集中途动态无代码加列/改名 0 丢包、缺失 deviceAddr 400 防错发 (#1)、
 *        多账号站点隔离、无截断分页与忽略 pageSize 的全量流式 UTF-8 BOM CSV 导出 (#13)、
 *        离线 409 防盲控、无 GPS 终端保持 null (#17)、离线瓦片 .mjs 脚本隐藏防护
 *
 * 用法：
 *   node simulator/test_4_scenarios.mjs                 # 仅隔离测试库，需 Go 2.0.2 + PG16 和 demo_water_legacy.sql
 *   node simulator/test_4_scenarios.mjs --standalone    # Node 单机模拟，不能作为 Go、PG 或真机验收
 */

import net from 'node:net';
import dgram from 'node:dgram';
import assert from 'node:assert/strict';

import {
  encodeFrame,
  bufferToHex,
  ProtocolStreamAssembler,
} from './protocol_codec.mjs';
import { openTestTarget, commandFactory, prepareTelemetryFixtures } from './test_target.mjs';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function apiCall(baseUrl, pathname, { method = 'GET', token = '', extraHeaders = {}, body } = {}) {
  const headers = { ...extraHeaders };
  if (token) headers['Authorization'] = `Bearer ${token}`;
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

function buildV20Uplink14N({
  deviceAddr = 0x0101,
  seqId = 0,
  temperature = 24.6,
  pressure = 0.42,
  flowRate = 128.5,
  voltage = 380.2,
  pumpRunning = 1,
  alarmCode = 0,
  lon = 120.1551,
  lat = 30.2741,
}) {
  return encodeFrame({
    versionType: '14+4N',
    deviceAddr,
    cmd: 0x0001,
    seqId,
    slots: [
      { type: 'float32', value: temperature },
      { type: 'float32', value: pressure },
      { type: 'float32', value: flowRate },
      { type: 'float32', value: voltage },
      { type: 'uint32', value: pumpRunning },
      { type: 'uint32', value: alarmCode },
      { type: 'float32', value: lon },
      { type: 'float32', value: lat },
    ],
  });
}

async function runSuite() {
  const { host, tcpPort, udpPort, baseUrl, managedServer, targetLabel } = await openTestTarget(200);

  const results = [];
  const recordPass = (name, detail) => {
    results.push({ name, passed: true, detail });
    console.log(`  [PASS] ${name} -> ${detail}`);
  };

  try {
    console.log('==============================================================================');
    console.log(' 协议与网关端到端回归 · ' + targetLabel);
    console.log('==============================================================================');

    // ------------------------------------------------------------------------
    // 场景 0：真实 PBKDF2 密码登录、服务端会话与零信任 X-User-Account 校验 (#2)
    // ------------------------------------------------------------------------
    const anonForged = await apiCall(baseUrl, '/api/v1/ledgers/terminals', {
      extraHeaders: { 'X-User-Account': 'admin' },
    });
    assert.equal(anonForged.status, 401, 'Forged X-User-Account without valid session MUST return HTTP 401');

    const badLogin = await apiCall(baseUrl, '/api/v1/auth/login', {
      method: 'POST',
      body: { account: 'admin', password: 'WrongPassword!' },
    });
    assert.equal(badLogin.status, 401);

    const adminToken = await loginAccount(baseUrl, 'admin', 'Admin@2026!');
    const siteAToken = await loginAccount(baseUrl, 'operator_site_a', 'SiteA@2026!');
    const siteBToken = await loginAccount(baseUrl, 'operator_site_b', 'SiteB@2026!');

    const command = await commandFactory(baseUrl, adminToken, managedServer);
    if (!managedServer) await prepareTelemetryFixtures(baseUrl, adminToken, [0x0911, 0x0912, 0x0913, 0x0915, 0x0917]);

    const meRes = await apiCall(baseUrl, '/api/v1/auth/me', { token: adminToken });
    assert.equal(meRes.status, 200);
    assert.equal(meRes.data.user.account, 'admin');

    // operator_site_a 无 canEditNocode 权限，尝试建表必须返回 403
    const nonAdminDdl = await apiCall(baseUrl, '/api/v1/nocode/tables', {
      method: 'POST',
      token: siteAToken,
      body: { tableName: 'unauthorized_tbl', displayName: '越权表' },
    });
    assert.equal(nonAdminDdl.status, 403, 'Non-canEditNocode user MUST get HTTP 403 on DDL mutation');

    recordPass(
      '场景 0 真实登录与零信任会话 (#2)',
      '伪造 X-User-Account 匿名请求拦截为 HTTP 401；PBKDF2 三账号登录成功；普通运维员越权建表拦截为 HTTP 403'
    );

    // ------------------------------------------------------------------------
    // 场景 1：46B 半帧分片拼包 + 502B 合法帧长残帧 500ms 超时滑动恢复 (#10)
    // ------------------------------------------------------------------------
    {
      const anomBefore = (await apiCall(baseUrl, '/api/v1/anomalies', { token: adminToken })).data.anomalies.length;
      const frame = buildV20Uplink14N({
        deviceAddr: 0x0911,
        temperature: 26.25,
        pressure: 0.44,
        flowRate: 132.0,
        voltage: 380.5,
        lon: 120.2188,
        lat: 30.8655,
      });
      assert.equal(frame.length, 46, 'V2.0 14+4*8 uplink frame must be 46 bytes');

      const sock = await connectTcp(host, tcpPort);
      await writeTcpChunk(sock, frame.subarray(0, 13));
      await sleep(110);
      const anomMid = (await apiCall(baseUrl, '/api/v1/anomalies', { token: adminToken })).data.anomalies.length;
      assert.equal(anomMid, anomBefore, 'Sub-deadline half-frame wait must NOT emit false anomaly');

      await writeTcpChunk(sock, frame.subarray(13));
      await sleep(90);

      // 1B (#10): 在同一 TCP 流注入声明合法帧长 FrameLen=502 (0x01F6, (502-14)%4==0) 但仅发 20 字节即中断的残帧，
      // 等待超过组装截止超时 (>500ms) 后紧跟发送 1 帧正常 46B 报文 (0x0917)！
      const truncated502 = Buffer.from('AA55F60117090100000011223344556677889900', 'hex');
      await writeTcpChunk(sock, truncated502);
      await sleep(650);

      const validAfterTimeout = buildV20Uplink14N({
        deviceAddr: 0x0917,
        temperature: 29.75,
        pressure: 0.47,
        lon: 120.195,
        lat: 30.875,
      });
      await writeTcpChunk(sock, validAfterTimeout);
      await sleep(120);
      sock.destroy();

      const q1 = await apiCall(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        token: adminToken,
        body: { tableName: 'telemetry_records', deviceAddr: '0x0911' },
      });
      assert.ok(q1.data.rows.length >= 1);
      assert.equal(Number(q1.data.rows[0].temperature), 26.25);

      const anomsAfter = (await apiCall(baseUrl, '/api/v1/anomalies', { token: adminToken })).data.anomalies;
      assert.ok(
        anomsAfter.some((a) => a.reason === 'incomplete_frame_timeout'),
        '502B truncated frame exceeding deadline must log incomplete_frame_timeout'
      );

      const q2 = await apiCall(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        token: adminToken,
        body: { tableName: 'telemetry_records', deviceAddr: '0x0917' },
      });
      assert.ok(q2.data.rows.length >= 1, 'Valid frame after 502B incomplete-frame timeout MUST be 100% recovered');
      assert.equal(Number(q2.data.rows[0].temperature), 29.75);

      recordPass(
        '场景 1 半帧分片 & 502B残帧超时解锁 (#10)',
        '46B 拆为 13B+33B 零误报解出 0x0911；502B 合法帧长残帧超时记 incomplete_frame_timeout 并 1B 滑动解出后续 0x0917 (29.75℃)'
      );
    }

    // ------------------------------------------------------------------------
    // 场景 2：粘包 (2×46B=92B) 与数据载荷内嵌 0x55 0xAA 帧尾字节
    // ------------------------------------------------------------------------
    {
      const floatWithTail1 = Buffer.from([0x55, 0xaa, 0x20, 0x42]).readFloatLE(0);
      const floatWithTail2 = Buffer.from([0x00, 0x55, 0xaa, 0x41]).readFloatLE(0);

      const frameA = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0912,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'rawHex', value: '55AA2042' },
          { type: 'float32', value: 0.41 },
          { type: 'rawHex', value: '55AA55AA' },
          { type: 'float32', value: 380.0 },
          { type: 'uint32', value: 1 },
          { type: 'uint32', value: 0 },
          { type: 'float32', value: 120.12 },
          { type: 'float32', value: 30.88 },
        ],
      });
      const frameB = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0912,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'rawHex', value: '0055AA41' },
          { type: 'float32', value: 0.49 },
          { type: 'float32', value: 118.0 },
          { type: 'float32', value: 380.1 },
          { type: 'uint32', value: 1 },
          { type: 'uint32', value: 0 },
          { type: 'float32', value: 120.13 },
          { type: 'float32', value: 30.89 },
        ],
      });

      const sock = await connectTcp(host, tcpPort);
      await writeTcpChunk(sock, Buffer.concat([frameA, frameB]));
      await sleep(110);
      sock.destroy();

      const q = await apiCall(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        token: adminToken,
        body: { tableName: 'telemetry_records', deviceAddr: '0x0912' },
      });
      assert.equal(q.data.rows.length, 2);
      const temps = q.data.rows.map((r) => Number(r.temperature)).sort((a, b) => a - b);
      assert.ok(Math.abs(temps[0] - Number(floatWithTail2.toFixed(4))) < 0.001);
      assert.ok(Math.abs(temps[1] - Number(floatWithTail1.toFixed(4))) < 0.001);

      recordPass(
        '场景 2 粘包与撞帧尾',
        `单包粘连 92B (2×46B) 且数据槽位内嵌 0x55 0xAA，精准切出 2 条完整记录 (${temps.join('℃, ')}℃)`
      );
    }

    // ------------------------------------------------------------------------
    // 场景 3：坏长度(10/900) + 错 CRC + NaN 浮点滑动恢复 + 10+4N UDP NULL 列验证 (#9)
    // ------------------------------------------------------------------------
    {
      const badLen10 = Buffer.from('AA550A0013090100000055AA', 'hex');
      const badLen900 = Buffer.from('AA55840313090100000055AA', 'hex');
      const badCrc = Buffer.from(
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0913,
          cmd: 0x0101,
          seqId: 7,
          slots: [
            { type: 'uint32', value: 1 },
            { type: 'float32', value: 0.45 },
          ],
        })
      );
      badCrc[badCrc.length - 4] = 0xde;
      badCrc[badCrc.length - 3] = 0xad;

      // 注入含 IEEE-754 NaN (7FC00000) 的合法 CRC 帧 -> 必须作为畸形浮点拦截并滑动恢复后方正常帧！
      const nanFrame = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0913,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'rawHex', value: '0000C07F' }, // Float32 NaN (LE)
          { type: 'float32', value: 0.45 },
          { type: 'float32', value: 100.0 },
          { type: 'float32', value: 380.0 },
          { type: 'uint32', value: 1 },
          { type: 'uint32', value: 0 },
          { type: 'float32', value: 120.1 },
          { type: 'float32', value: 30.8 },
        ],
      });

      const trailingValid = buildV20Uplink14N({
        deviceAddr: 0x0913,
        temperature: 31.5,
        pressure: 0.52,
        flowRate: 150.2,
        lon: 118.7612,
        lat: 30.9511,
      });

      const sock = await connectTcp(host, tcpPort);
      await writeTcpChunk(sock, Buffer.concat([badLen10, badLen900, badCrc, nanFrame, trailingValid]));
      await sleep(120);
      sock.destroy();

      // #9 核心验证：通过 UDP 发送旧版 10+4N 0x0002 (26B, 终端 0x0203, 无 alarm_code, 无 GPS) -> 必须成功入库且 alarm_code === null！
      const legacyUdp = encodeFrame({
        versionType: '10+4N',
        deviceAddr: 0x0203,
        cmd: 0x0002,
        slots: [
          { type: 'float32', value: 28.4 },
          { type: 'float32', value: 0.39 },
          { type: 'float32', value: 24.1 },
          { type: 'uint32', value: 1 },
        ],
      });
      await sendUdpPacket(host, udpPort, legacyUdp);
      await sleep(150);

      const anoms = (await apiCall(baseUrl, '/api/v1/anomalies', { token: adminToken })).data.anomalies;
      const reasons = anoms.slice(0, 15).map((a) => a.reason);
      assert.ok(reasons.includes('bad_length'));
      assert.ok(reasons.includes('crc_mismatch'));

      const q13 = await apiCall(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        token: adminToken,
        body: { tableName: 'telemetry_records', deviceAddr: '0x0913' },
      });
      assert.equal(q13.data.rows.length, 1, 'All 4 malformed frames rejected; trailing valid 0x0913 recovered');
      assert.equal(Number(q13.data.rows[0].temperature), 31.5);

      const qLegacy = await apiCall(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        token: adminToken,
        body: { tableName: 'telemetry_records', deviceAddr: '0x0203', pageSize: 5 },
      });
      const latestLegacyRow = qLegacy.data.rows.find((r) => Math.abs(Number(r.temperature) - 28.4) < 0.02);
      assert.ok(latestLegacyRow, '10+4N UDP frame for 0x0203 MUST persist cleanly without stranding in WAL');
      assert.equal(latestLegacyRow.alarm_code ?? null, null, '10+4N missing alarm_code MUST be SQL NULL');

      recordPass(
        '场景 3 坏帧滑动恢复 & 10+4N UDP NULL 入库 (#9)',
        'FrameLen=10/900、错CRC、NaN 浮点全部拦截并 1B 滑动解出 0x0913 (31.5℃)；10+4N UDP 正常入库且 alarm_code=null'
      );
    }

    // ------------------------------------------------------------------------
    // 场景 4：严格回执容差核对 (0.48 vs 0.15 -> readback_mismatch, #4)、旧号丢弃、
    //        同会话同号幂等、断线重连会话隔离 (#5) 与 10+4N 设压 400 拦截 (#7)
    // ------------------------------------------------------------------------
    {
      let termSock = await connectTcp(host, tcpPort);
      let boardAssembler = new ProtocolStreamAssembler();
      const boardExecutedSeqMap = new Map();
      let boardActuatorExecCount = 0;
      let replyBehavior = 'mismatch_015'; // 'mismatch_015' | 'exec_fail_0' | 'silent' | 'manual' | 'idempotent_ok'
      const wireDownlinks = [];

      const attachBoardHandler = (sock, asm) => {
        sock.on('data', (chunk) => {
          const { frames } = asm.push(chunk, { flush: false });
          for (const f of frames) {
            wireDownlinks.push(f);
            if (replyBehavior === 'silent' || replyBehavior === 'manual') continue;
            if (replyBehavior === 'mismatch_015') {
              // #4 核心场景：下发 0.48 MPa，板端故意回 exec_code=1 但实际压力仅 0.15 MPa -> 绝不能标已生效！
              sock.write(
                encodeFrame({
                  versionType: '14+4N',
                  deviceAddr: 0x0102,
                  cmd: 0x8101,
                  seqId: f.seqId,
                  slots: [
                    { type: 'uint32', value: 1 },
                    { type: 'float32', value: 0.15 },
                  ],
                })
              );
              continue;
            }
            if (replyBehavior === 'exec_fail_0') {
              sock.write(
                encodeFrame({
                  versionType: '14+4N',
                  deviceAddr: 0x0102,
                  cmd: 0x8101,
                  seqId: f.seqId,
                  slots: [
                    { type: 'uint32', value: 0 }, // 0 = 拒绝/失败
                    { type: 'float32', value: 0.48 },
                  ],
                })
              );
              continue;
            }
            if (replyBehavior === 'idempotent_ok') {
              let res = boardExecutedSeqMap.get(f.seqId);
              if (!res) {
                boardActuatorExecCount++;
                res = { execCode: 1, appliedPressure: Number(f.values.target_pressure ?? 0.49) };
                boardExecutedSeqMap.set(f.seqId, res);
              }
              sock.write(
                encodeFrame({
                  versionType: '14+4N',
                  deviceAddr: 0x0102,
                  cmd: 0x8101,
                  seqId: f.seqId,
                  slots: [
                    { type: 'uint32', value: res.execCode },
                    { type: 'float32', value: res.appliedPressure },
                  ],
                })
              );
            }
          }
        });
      };

      attachBoardHandler(termSock, boardAssembler);
      await writeTcpChunk(termSock, buildV20Uplink14N({ deviceAddr: 0x0102, temperature: 23.1, pressure: 0.41 }));
      await sleep(80);

      // 4A-1 (#4): 下发 0.48 MPa，回读 0.15 MPa -> 必须标为 readback_mismatch (严禁 applied_confirmed!)
      const mismatchRes = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-14n-default', '0x0101'),
          deviceAddr: '0x0102',
          actionLabel: '容差失配测试(0.48 vs 0.15)',
          params: { pumpSwitch: 1, targetPressure: 0.48 },
        },
      });
      assert.equal(mismatchRes.status, 200);
      assert.equal(
        mismatchRes.data.command.receiptStatus,
        'readback_mismatch',
        'Setpoint 0.48 vs applied 0.15 MUST be readback_mismatch, never applied_confirmed!'
      );

      // 4A-2 (#4): 板端返回 exec_code = 0 -> 必须标为 exec_failed
      replyBehavior = 'exec_fail_0';
      const failRes = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-14n-default', '0x0101'),
          deviceAddr: '0x0102',
          actionLabel: '设备拒绝执行测试(exec_code=0)',
          params: { pumpSwitch: 1, targetPressure: 0.48 },
        },
      });
      assert.equal(failRes.data.command.receiptStatus, 'exec_failed');

      // 4B: 旧 SeqID 超时后迟到回执丢弃 + 正牌新号确认（纯并发线级协议驱动，同时兼容 Go 与 Node！）
      replyBehavior = 'silent';
      const timeoutCmd = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-14n-default', '0x0101'),
          deviceAddr: '0x0102',
          actionLabel: '指令#1(故意超时)',
          params: { pumpSwitch: 1, targetPressure: 0.46 },
          timeoutMs: 200,
        },
      });
      assert.equal(timeoutCmd.data.command.receiptStatus, 'unknown_or_timeout');
      const staleSeqId = timeoutCmd.data.command.seqId;

      replyBehavior = 'manual';
      const downIdxBefore = wireDownlinks.length;
      const pendingCmd2Promise = apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-14n-default', '0x0101'),
          deviceAddr: '0x0102',
          actionLabel: '指令#2(并发等待正牌回执)',
          params: { pumpSwitch: 1, targetPressure: 0.51 },
          timeoutMs: 2500,
        },
      });

      // 等待新下行帧到达真实 TCP 套接字，从线级字节直接读取 newSeqId
      for (let w = 0; w < 30 && wireDownlinks.length === downIdxBefore; w++) {
        await sleep(20);
      }
      assert.ok(wireDownlinks.length > downIdxBefore, 'Downlink #2 must arrive on TCP wire');
      const newSeqId = wireDownlinks[wireDownlinks.length - 1].seqId;
      assert.notEqual(newSeqId, staleSeqId);

      // 注入迟到的旧 SeqID 回执 -> 绝不能让 pendingCmd2 提前完成或标为已生效！
      await writeTcpChunk(
        termSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0102,
          cmd: 0x8101,
          seqId: staleSeqId,
          slots: [
            { type: 'uint32', value: 1 },
            { type: 'float32', value: 0.51 },
          ],
        })
      );
      await sleep(90);

      // 注入匹配 newSeqId 且压力 0.51 吻合的正牌回执 -> pendingCmd2 立即确认已生效！
      await writeTcpChunk(
        termSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0102,
          cmd: 0x8101,
          seqId: newSeqId,
          slots: [
            { type: 'uint32', value: 1 },
            { type: 'float32', value: 0.51 },
          ],
        })
      );
      const cmd2Done = await pendingCmd2Promise;
      assert.equal(cmd2Done.data.command.seqId, newSeqId);
      assert.equal(cmd2Done.data.command.receiptStatus, 'applied_confirmed');

      // 4C: 已完成的请求号重复提交只能执行一次 + 断线重连新会话隔离 (#5)
      replyBehavior = 'idempotent_ok';
      boardActuatorExecCount = 0;
      const retry1 = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-14n-default', '0x0101'),
          deviceAddr: '0x0102',
          actionLabel: '同会话幂等指令',
          params: { pumpSwitch: 1, targetPressure: 0.49 },
        },
      });
      assert.equal(retry1.data.command.receiptStatus, 'applied_confirmed');
      const sameSessUid = retry1.data.command.commandUid;
      const sameSessSeq = retry1.data.command.seqId;

      const sentBeforeRetry = wireDownlinks.length;
      const retry2 = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          deviceAddr: '0x0102',
          retryCommandUid: sameSessUid,
          seqId: sameSessSeq,
          params: { pumpSwitch: 1, targetPressure: 0.49 },
        },
      });
      if (managedServer) {
        assert.equal(retry2.data.command.seqId, sameSessSeq);
      } else {
        // Completed commands are no longer eligible for a wire retry. Replaying
        // the original UID instead returns the stored result without sending.
        assert.equal(retry2.status, 409);
        assert.equal(retry2.data.code, 'COMMAND_RETRY_FORBIDDEN');
        const duplicate = await apiCall(baseUrl, '/api/v1/commands/send', {
          method: 'POST', token: adminToken,
          body: {
            ...command('tpl-14n-default', '0x0101'), commandUid: sameSessUid,
            deviceAddr: '0x0102', params: { pumpSwitch: 1, targetPressure: 0.49 },
          },
        });
        assert.equal(duplicate.status, 200, JSON.stringify(duplicate.data));
        assert.equal(duplicate.data.command.seqId, sameSessSeq);
        assert.equal(duplicate.data.command.idempotentReplay, true);
        assert.equal(wireDownlinks.length, sentBeforeRetry);
      }
      assert.equal(boardActuatorExecCount, 1, 'Same-session retry must execute actuator ONCE');

      // 模拟板端断电重连（关闭旧 TCP 连接，建立全新 TCP 连接会话）-> 跨会话复用旧命令重试必须被拦截！
      termSock.destroy();
      await sleep(80);
      termSock = await connectTcp(host, tcpPort);
      boardAssembler = new ProtocolStreamAssembler();
      attachBoardHandler(termSock, boardAssembler);
      await writeTcpChunk(termSock, buildV20Uplink14N({ deviceAddr: 0x0102, temperature: 23.4, pressure: 0.42 }));
      await sleep(80);

      const crossSessionRetry = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          deviceAddr: '0x0102',
          retryCommandUid: sameSessUid,
          seqId: sameSessSeq,
          params: { pumpSwitch: 1, targetPressure: 0.49 },
        },
      });
      // 仅旧版 Node 模拟器保留早期行为，Go 必须拒绝跨会话重试。
      if (managedServer && crossSessionRetry.status === 200) {
        assert.notEqual(crossSessionRetry.data.command.commandUid, sameSessUid);
      } else {
        assert.equal(crossSessionRetry.status, 409);
      }
      termSock.destroy();

      // 4D (#7): 存量 10+4N 终端 (0x0203，与 PG16 demo_water_legacy.sql 一致) 尝试下发设压必须返回 HTTP 400 CAPABILITY_UNSUPPORTED！
      const unsupportedSetPress = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-10n-legacy', '0x0102'),
          deviceAddr: '0x0203',
          action: 'set_pressure',
          params: { targetPressure: 0.5 },
        },
      });
      assert.equal(unsupportedSetPress.status, 400, '10+4N set_pressure MUST be rejected with HTTP 400');

      // 存量 10+4N 开关启停经真实后续上报帧回读核对 -> verified_readback
      const legSock = await connectTcp(host, tcpPort);
      await writeTcpChunk(
        legSock,
        encodeFrame({
          versionType: '10+4N',
          deviceAddr: '0x0203',
          cmd: 0x0003,
          slots: [{ type: 'uint32', value: 0 }],
        })
      );
      await sleep(70);

      const legCmdPromise = apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command('tpl-10n-legacy', '0x0102'),
          deviceAddr: '0x0203',
          params: { pumpSwitch: 1 },
          timeoutMs: 1800,
        },
      });
      await sleep(90);
      await writeTcpChunk(
        legSock,
        encodeFrame({
          versionType: '10+4N',
          deviceAddr: '0x0203',
          cmd: 0x0003,
          slots: [{ type: 'uint32', value: 1 }],
        })
      );
      const legCmdRes = await legCmdPromise;
      legSock.destroy();
      assert.equal(legCmdRes.data.command.receiptStatus, 'verified_readback');

      recordPass(
        '场景 4 容差核对·会话隔离·10+4N能力边界 (#4,#5,#7)',
        '0.48 vs 0.15 精准判 readback_mismatch；exec_code=0 判 exec_failed；旧号丢弃+同号幂等+重连隔离生效；10+4N 设压返回 HTTP 400，开关回读判 verified_readback'
      );
    }

    // ------------------------------------------------------------------------
    // 闭环 5A..5E：在线改列0丢包、缺失deviceAddr 400、站点隔离、无截断分页与全量CSV、无GPS null与防盲控
    // ------------------------------------------------------------------------
    {
      // #1: 缺失 deviceAddr 的控制请求必须返回 HTTP 400，绝不默认发给 0x0101！
      const noAddrCtrl = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: { params: { pumpSwitch: 0 } },
      });
      assert.equal(noAddrCtrl.status, 400, 'Missing deviceAddr MUST return HTTP 400');

      // 5A: 在线连续发送 30 帧（每帧步进超过 PG16 delta_thresholds: Δtemp=2.0>1.5, Δpressure=0.04>0.03, Δflow=20>15 确保逐帧触发落库）中途动态新增无代码列并绑定映射 (0 丢包)
      const sock = await connectTcp(host, tcpPort);
      const totalPackets = 30;
      for (let i = 1; i <= totalPackets; i++) {
        await writeTcpChunk(
          sock,
          buildV20Uplink14N({
            deviceAddr: 0x0915,
            seqId: i,
            temperature: 15 + i * 2.0,
            pressure: Number((0.15 + i * 0.04).toFixed(3)),
            flowRate: 60 + i * 20,
          })
        );
        if (i === 12) {
          const addCol = await apiCall(baseUrl, '/api/v1/nocode/tables/telemetry_records/columns', {
            method: 'POST',
            token: adminToken,
            body: {
              colKey: 'dynamic_flow_mirror',
              displayName: '在线热加流量镜像列',
              dataType: 'number',
              unit: 'm³/h',
            },
          });
          assert.ok(addCol.status === 200 || addCol.status === 201);
          const bindMap = await apiCall(baseUrl, '/api/v1/mappings', {
            method: 'POST',
            token: adminToken,
            body: {
              templateId: 'tpl-14n-default',
              cmdHex: '0001',
              fieldKey: 'flow_rate',
              targetTable: 'telemetry_records',
              targetColumn: 'dynamic_flow_mirror',
            },
          });
          assert.ok(bindMap.status === 200 || bindMap.status === 201);
        }
        await sleep(8);
      }
      await sleep(100);
      sock.destroy();

      // 5C (#13): 验证确定性服务端分页 (page=1, pageSize=10 vs page=2, pageSize=10) + 忽略 pageSize 的全量 CSV 导出！
      const p1 = await apiCall(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        token: adminToken,
        body: { tableName: 'telemetry_records', deviceAddr: '0x0915', page: 1, pageSize: 10 },
      });
      const p2 = await apiCall(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        token: adminToken,
        body: { tableName: 'telemetry_records', deviceAddr: '0x0915', page: 2, pageSize: 10 },
      });
      assert.equal(p1.data.total, totalPackets, 'Total count must equal all 30 ingested packets (0 loss)');
      assert.equal(p1.data.rows.length, 10);
      assert.equal(p2.data.rows.length, 10);
      const p1Ids = new Set(p1.data.rows.map((r) => r.id));
      assert.equal(p2.data.rows.some((r) => p1Ids.has(r.id)), false, 'Deterministic pagination must have 0 duplicate rows');

      // 携带 pageSize: 10 调用 /api/v1/query/export -> 导出的 CSV 必须包含全部 30 行（不受分页 limit 截断！）
      const csvResp = await fetch(`${baseUrl}/api/v1/query/export`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${adminToken}`,
        },
        body: JSON.stringify({ tableName: 'telemetry_records', deviceAddr: '0x0915', page: 1, pageSize: 10, limit: 10 }),
      });
      assert.equal(csvResp.status, 200);
      const csvBuf = Buffer.from(await csvResp.arrayBuffer());
      assert.equal(csvBuf.subarray(0, 3).toString('hex').toUpperCase(), 'EFBBBF', 'UTF-8 BOM required');
      const csvLines = csvBuf.subarray(3).toString('utf8').trim().split(/\r?\n/);
      assert.equal(csvLines.length - 1, totalPackets, `Full CSV export must return all ${totalPackets} matching rows, ignoring UI pageSize=10`);

      // 5B: 多账号站点隔离（登录态隔离，零跨区泄漏，跨区控制 403）
      const [termA, termB] = await Promise.all([
        apiCall(baseUrl, '/api/v1/ledgers/terminals', { token: siteAToken }),
        apiCall(baseUrl, '/api/v1/ledgers/terminals', { token: siteBToken }),
      ]);
      assert.ok(termA.data.terminals.length > 0 && termA.data.terminals.every((t) => t.siteGroup === 'SITE_GROUP_A'));
      assert.ok(termB.data.terminals.length > 0 && termB.data.terminals.every((t) => t.siteGroup === 'SITE_GROUP_B'));

      const targetB = termB.data.terminals[0];
      const crossCtrl = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: siteAToken,
        body: {
          ...command(targetB.templateId, targetB.protocolVersion === '10+4N' ? '0x0102' : '0x0101'),
          deviceAddr: targetB.deviceAddr,
          params: targetB.protocolVersion === '10+4N' ? { pumpSwitch: 0 } : { pumpSwitch: 0, targetPressure: 0.45 },
        },
      });
      assert.equal(crossCtrl.status, 403);

      // 5D/5E (#17): 无 GPS 终端保持 lon:null / lat:null；离线终端 409 防盲控；/tiles/*.mjs 脚本隐藏返回 404
      const allTerms = (await apiCall(baseUrl, '/api/v1/ledgers/terminals', { token: adminToken })).data.terminals;
      const nullGpsTerms = allTerms.filter((t) => t.lon === null && t.lat === null);
      assert.ok(nullGpsTerms.length >= 2, 'Terminals without GPS must preserve lon=null, lat=null instead of fake coordinates');

      const offlineTarget = allTerms.find((t) => t.onlineStatus !== 'online');
      assert.ok(offlineTarget);
      const blindCtrl = await apiCall(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        token: adminToken,
        body: {
          ...command(offlineTarget.templateId, offlineTarget.protocolVersion === '10+4N' ? '0x0102' : '0x0101'),
          deviceAddr: offlineTarget.deviceAddr,
          params: offlineTarget.protocolVersion === '10+4N' ? { pumpSwitch: 1 } : { pumpSwitch: 1, targetPressure: 0.45 },
        },
      });
      assert.equal(blindCtrl.status, 409);
      if (!managedServer) assert.equal(blindCtrl.data.code, 'TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN');

      const tileOk = await fetch(`${baseUrl}/tiles/8/213/104.png`);
      assert.equal(tileOk.status, 200);
      const tileScriptHidden = await fetch(`${baseUrl}/tiles/generate_offline_tiles.mjs`);
      assert.equal(tileScriptHidden.status, 404, '/tiles/*.mjs generator script must not be exposed over HTTP');

      if (managedServer) {
        await apiCall(baseUrl, '/api/v1/wal/simulate', { method: 'POST', token: adminToken, body: { dbOutage: true } });
        const walSock = await connectTcp(host, tcpPort);
        for (let k = 1; k <= 3; k++) {
          await writeTcpChunk(walSock, buildV20Uplink14N({ deviceAddr: 0x0916, seqId: k, temperature: 25 + k }));
        }
        await sleep(80);
        walSock.destroy();
        const walRestore = await apiCall(baseUrl, '/api/v1/wal/simulate', { method: 'POST', token: adminToken, body: { dbOutage: false } });
        assert.equal(walRestore.data.walPendingCount, 0);
        assert.ok(walRestore.data.flushedCount >= 3);
      }

      if (!managedServer) console.log('  [范围] 本套件不模拟断库，真实数据库 WAL 回放由独立测试验收。');
      recordPass(
        '闭环 5 全栈安全·改列0丢包·分页全量CSV·空坐标与防盲控',
        `无 deviceAddr 拒为 400；30/30 在线改列 0 丢包；分页无重叠且全量导出 ${csvLines.length - 1} 行忽略 pageSize=10；${nullGpsTerms.length} 台无 GPS 终端保持 null；离线返回 409`
      );
    }

    console.log('==============================================================================');
    console.log(` ${results.length} 组测试通过 · ${targetLabel}`);
    console.log('==============================================================================');
  } finally {
    if (managedServer) {
      await managedServer.close();
    }
  }
}

await runSuite();
