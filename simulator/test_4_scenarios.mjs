#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V1.2 附页四场景 + 一期/二期/三期核心闭环自动化验收测试套件)
 * simulator/test_4_scenarios.mjs
 *
 * 零外部依赖 (仅使用 Node.js v26 内置模块)，通过真实 TCP/UDP :9100 套接字与 HTTP /api/v1/* 验证：
 *   1. [必测场景 1] 半帧（分片）：1 帧 14+4N 拆为两段延迟 TCP 分片发送 -> 100% 完整解码入库、0 误报
 *   2. [必测场景 2] 粘包与撞帧尾：单包拼接 2 帧且载荷内故意嵌入 0x55 0xAA 帧尾字节 -> 严格按帧长切出 2 条记录不误切
 *   3. [必测场景 3] 坏长度 / 错 CRC：连续注入 FrameLen=10、FrameLen=900、篡改 CRC 坏帧并紧跟 1 帧正常帧 ->
 *                   畸形帧拒入业务表并记入 /api/v1/anomalies，1 字节滑动重同步 100% 解出紧跟正常帧
 *   4. [必测场景 4] 旧回执与同号重试：上一条超时后注入旧 SeqID 迟到回执（严禁误标新指令「已生效」）+
 *                   同一 SeqID 连续重发 2 次（幂等去重，终端模拟板仅动作 1 次并回显同号「已生效」）+ 10+4N 回读核对
 *   5. [一期/三期闭环] 在线高频 TCP 采集中途无代码新增/改名字段与绑定映射（0 丢包）、
 *                   operator_site_a vs operator_site_b 跨区数据与控制权限严格隔离、
 *                   同口径查询与 UTF-8 BOM Excel CSV 导出行数/内容一致、
 *                   离线终端 HTTP 409 防盲控拦截、本地离线 GIS 瓦片 PNG 分发、WAL 断库本地缓冲自动补写
 *
 * 支持两种运行方式：
 *   - 若 local_all_in_one_dev.mjs 已在后台运行 (:8080 / :9100)，直接连入实测；
 *   - 若尚未启动，自动在进程内拉起临时实测服务，测完自动干净关闭。
 */

import net from 'node:net';
import dgram from 'node:dgram';
import assert from 'node:assert/strict';
import fs from 'node:fs';

import {
  encodeFrame,
  bufferToHex,
  ProtocolStreamAssembler,
} from './protocol_codec.mjs';
import { startAllInOneServer } from './local_all_in_one_dev.mjs';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function probeRunningServer(baseUrl) {
  try {
    const res = await fetch(`${baseUrl}/api/v1/health`, { signal: AbortSignal.timeout(1200) });
    if (!res.ok) return null;
    return await res.json();
  } catch {
    return null;
  }
}

async function apiJson(baseUrl, pathname, { method = 'GET', account = 'admin', body } = {}) {
  const headers = { 'X-User-Account': account };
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

async function runSuite() {
  const host = process.env.TEST_HOST || '127.0.0.1';
  let httpPort = Number(process.env.HTTP_PORT || 8080);
  let tcpPort = Number(process.env.TCP_PORT || 9100);
  let udpPort = Number(process.env.UDP_PORT || 9100);
  let baseUrl = `http://${host}:${httpPort}`;

  let managedServer = null;
  const existing = await probeRunningServer(baseUrl);
  if (existing) {
    tcpPort = existing.ports?.tcp || tcpPort;
    udpPort = existing.ports?.udp || udpPort;
    console.log(`[E2E] Attached to running server at ${baseUrl} (TCP:${tcpPort}, UDP:${udpPort})`);
  } else {
    managedServer = await startAllInOneServer({
      bindHost: host,
      httpPort: 0, // 自动分配空闲端口避免冲突
      tcpPort: 0,
      udpPort: 0,
      terminalCount: 200,
      quiet: true,
    });
    httpPort = managedServer.ports.http;
    tcpPort = managedServer.ports.tcp;
    udpPort = managedServer.ports.udp;
    baseUrl = `http://${host}:${httpPort}`;
    console.log(`[E2E] Bootstrapped ephemeral all-in-one server at ${baseUrl} (TCP:${tcpPort}, UDP:${udpPort})`);
  }

  const results = [];
  const recordPass = (name, detail) => {
    results.push({ name, passed: true, detail });
    console.log(`  [PASS] ${name} -> ${detail}`);
  };

  try {
    console.log('==============================================================================');
    console.log(' V1.2 协议必测四场景 + 无代码闭环与安全隔离 E2E 自动化验证');
    console.log('==============================================================================');

    // ------------------------------------------------------------------------
    // 场景 1：半帧（TCP 分片延迟到达）
    // ------------------------------------------------------------------------
    {
      const anomBefore = (await apiJson(baseUrl, '/api/v1/anomalies')).data.anomalies.length;
      const frame = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0911,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'float32', value: 26.25 },
          { type: 'float32', value: 0.44 },
          { type: 'float32', value: 132.0 },
          { type: 'uint32', value: 1 },
          { type: 'float32', value: 120.2188 },
          { type: 'float32', value: 30.8655 },
        ],
      });
      assert.equal(frame.length, 38, '14+4*6 frame must be 38 bytes');

      const sock = await connectTcp(host, tcpPort);
      // 第一片仅发前 11 字节（截断在第一个数据槽位中间）
      await writeTcpChunk(sock, frame.subarray(0, 11));
      await sleep(110);
      // 半帧等待期间不得误报任何异常
      const anomMid = (await apiJson(baseUrl, '/api/v1/anomalies')).data.anomalies.length;
      assert.equal(anomMid, anomBefore, 'Half-frame waiting must NOT trigger false anomaly');

      // 延迟发送剩余 27 字节
      await writeTcpChunk(sock, frame.subarray(11));
      await sleep(90);
      sock.destroy();

      const q = await apiJson(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        body: { tableName: 'telemetry_records', deviceAddr: '0x0911', limit: 10 },
      });
      assert.equal(q.status, 200);
      assert.equal(q.data.rows.length, 1, 'Split half-frame must assemble into exactly 1 decoded record');
      assert.equal(Number(q.data.rows[0].temperature), 26.25);
      assert.ok(Math.abs(Number(q.data.rows[0].lon) - 120.2188) < 0.0002);
      assert.ok(Math.abs(Number(q.data.rows[0].lat) - 30.8655) < 0.0002);

      recordPass(
        '场景 1 半帧（分片）',
        `38B 14+4N 报文拆为 11B + 27B 延迟 110ms 发送，完整拼包解出 0x0911 (26.25℃, WGS84 120.2188,30.8655)，误报数=0`
      );
    }

    // ------------------------------------------------------------------------
    // 场景 2：粘包与数据载荷故意包含 0x55 0xAA 帧尾字节
    // ------------------------------------------------------------------------
    {
      // IEEE-754 float32 小端字节 [0x55, 0xAA, 0x20, 0x42] = 40.16634，内部原样含有帧尾 0x55 0xAA！
      // IEEE-754 float32 小端字节 [0x00, 0x55, 0xAA, 0x41] = 21.291504，内部同样嵌有 0x55 0xAA！
      const floatWithTailBytes1 = Buffer.from([0x55, 0xaa, 0x20, 0x42]).readFloatLE(0);
      const floatWithTailBytes2 = Buffer.from([0x00, 0x55, 0xaa, 0x41]).readFloatLE(0);

      const frameA = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0912,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'rawHex', value: '55AA2042' }, // 载荷内直接嵌入 55 AA！
          { type: 'float32', value: 0.41 },
          { type: 'rawHex', value: '55AA55AA' }, // 甚至连续两个 55 AA！
          { type: 'uint32', value: 1 },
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
          { type: 'rawHex', value: '0055AA41' }, // 载荷偏移 1..2 嵌入 55 AA！
          { type: 'float32', value: 0.49 },
          { type: 'float32', value: 118.0 },
          { type: 'uint32', value: 1 },
          { type: 'float32', value: 120.13 },
          { type: 'float32', value: 30.89 },
        ],
      });

      assert.ok(bufferToHex(frameA.subarray(10, 34), false).includes('55AA'), 'Payload A must contain 55AA');
      assert.ok(bufferToHex(frameB.subarray(10, 34), false).includes('55AA'), 'Payload B must contain 55AA');

      const stickyPacket = Buffer.concat([frameA, frameB]); // 76B 单包粘连发送
      const sock = await connectTcp(host, tcpPort);
      await writeTcpChunk(sock, stickyPacket);
      await sleep(90);
      sock.destroy();

      const q = await apiJson(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        body: { tableName: 'telemetry_records', deviceAddr: '0x0912', limit: 10 },
      });
      assert.equal(q.data.rows.length, 2, 'Sticky packet with inner 0x55 0xAA must decode into exact 2 frames');
      const temps = q.data.rows.map((r) => Number(r.temperature)).sort((a, b) => a - b);
      assert.ok(Math.abs(temps[0] - Number(floatWithTailBytes2.toFixed(4))) < 0.001);
      assert.ok(Math.abs(temps[1] - Number(floatWithTailBytes1.toFixed(4))) < 0.001);

      recordPass(
        '场景 2 粘包与撞帧尾',
        `单包粘连 76B (2×38B) 且数据槽位内嵌 0x55 0xAA 字节，按 FrameLen 精准切出 2 条完整记录 (${temps.join('℃, ')}℃)`
      );
    }

    // ------------------------------------------------------------------------
    // 场景 3：坏长度 (FrameLen=10 / FrameLen=900) + 错 CRC 紧跟正常帧 -> 1字节滑动恢复
    // ------------------------------------------------------------------------
    {
      // 畸形帧 1: FrameLen = 10 (< 14)
      const badLen10 = Buffer.from('AA550A0013090100000055AA', 'hex');
      // 畸形帧 2: FrameLen = 900 (0x0384 > 512)
      const badLen900 = Buffer.from('AA55840313090100000055AA', 'hex');
      // 畸形帧 3: 合法帧长 22B 但篡改 CRC 为 DE AD
      const goodForTamper = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0913,
        cmd: 0x0101,
        seqId: 7,
        slots: [
          { type: 'uint32', value: 1 },
          { type: 'float32', value: 0.45 },
        ],
      });
      const badCrcFrame = Buffer.from(goodForTamper);
      badCrcFrame[badCrcFrame.length - 4] = 0xde;
      badCrcFrame[badCrcFrame.length - 3] = 0xad;

      // 紧跟在 3 个坏帧之后的 1 帧完全正常 14+4N 遥测报文
      const trailingValid = encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x0913,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'float32', value: 31.5 },
          { type: 'float32', value: 0.52 },
          { type: 'float32', value: 150.2 },
          { type: 'uint32', value: 1 },
          { type: 'float32', value: 118.7612 },
          { type: 'float32', value: 30.9511 },
        ],
      });

      const tortureStream = Buffer.concat([badLen10, badLen900, badCrcFrame, trailingValid]);
      const sock = await connectTcp(host, tcpPort);
      await writeTcpChunk(sock, tortureStream);
      await sleep(100);
      sock.destroy();

      // 同时测试 UDP 通道上传 1 帧旧版 10+4N 存量报文
      const legacyUdp = encodeFrame({
        versionType: '10+4N',
        deviceAddr: 0x0201,
        cmd: 0x0002,
        slots: [
          { type: 'float32', value: 28.4 },
          { type: 'float32', value: 0.39 },
          { type: 'float32', value: 24.1 },
          { type: 'uint32', value: 1 },
        ],
      });
      await sendUdpPacket(host, udpPort, legacyUdp);
      await sleep(70);

      const anomRes = await apiJson(baseUrl, '/api/v1/anomalies');
      const recentAnoms = anomRes.data.anomalies.slice(0, 10);
      const reasons = recentAnoms.map((a) => a.reason);
      assert.ok(reasons.includes('bad_length'), 'Must log bad_length anomaly for FrameLen=10 / 900');
      assert.ok(reasons.includes('crc_mismatch'), 'Must log crc_mismatch anomaly for corrupted CRC');

      const q = await apiJson(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        body: { tableName: 'telemetry_records', deviceAddr: '0x0913', limit: 10 },
      });
      assert.equal(q.data.rows.length, 1, 'Malformed frames rejected; trailing valid frame 100% recovered');
      assert.equal(Number(q.data.rows[0].temperature), 31.5);
      assert.equal(Number(q.data.rows[0].pressure), 0.52);

      recordPass(
        '场景 3 坏长度 / 错 CRC 滑动恢复',
        `连续注入 FrameLen=10、FrameLen=900、错CRC(DEAD) 后紧跟正常帧，异常日志精准捕获 bad_length/crc_mismatch，1B 滑动重同步 100% 解出 0x0913 (31.5℃, 0.52MPa)`
      );
    }

    // ------------------------------------------------------------------------
    // 场景 4：旧请求号迟到回执丢弃 + 同一请求号连续重发 2 次幂等不重复动作 + 10+4N 回读核对
    // ------------------------------------------------------------------------
    {
      // 用真实 TCP 连接模拟一台带幂等状态机的 14+4N 板端终端 (0x0102)
      const termSock = await connectTcp(host, tcpPort);
      const boardAssembler = new ProtocolStreamAssembler();
      const boardExecutedSeqMap = new Map();
      let boardActuatorExecCount = 0;
      let holdReplyMode = true; // 第一条指令故意不回，制造超时
      const receivedDownlinks = [];

      termSock.on('data', (chunk) => {
        const { frames } = boardAssembler.push(chunk, { flush: false });
        for (const f of frames) {
          receivedDownlinks.push(f);
          if (holdReplyMode) continue;

          // 板端严格按 V1.2 附页实现同号判重幂等：已执行过的 SeqID 直接返回原结果，绝不二次动作！
          let result = boardExecutedSeqMap.get(f.seqId);
          if (!result) {
            boardActuatorExecCount++;
            result = {
              execCode: 1,
              appliedPressure: Number(f.values.target_pressure ?? 0.48),
            };
            boardExecutedSeqMap.set(f.seqId, result);
          }
          const receipt = encodeFrame({
            versionType: '14+4N',
            deviceAddr: 0x0102,
            cmd: 0x8101,
            seqId: f.seqId,
            slots: [
              { type: 'uint32', value: result.execCode },
              { type: 'float32', value: result.appliedPressure },
            ],
          });
          termSock.write(receipt);
        }
      });

      // 先发一帧心跳上报让网关将该真实 TCP 连接绑定至 0x0102
      await writeTcpChunk(
        termSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0102,
          cmd: 0x0001,
          seqId: 0,
          slots: [
            { type: 'float32', value: 23.1 },
            { type: 'float32', value: 0.41 },
            { type: 'float32', value: 110.0 },
            { type: 'uint32', value: 1 },
            { type: 'float32', value: 120.1125 },
            { type: 'float32', value: 30.8941 },
          ],
        })
      );
      await sleep(70);

      // 4A-1: 下发第 1 条控制指令，板端静默不回 -> 200ms 超时标为 unknown_or_timeout
      const cmd1Res = await apiJson(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        body: {
          deviceAddr: '0x0102',
          cmdHex: '0101',
          actionLabel: '指令#1(模拟超时)',
          params: { pumpSwitch: 1, targetPressure: 0.46 },
          timeoutMs: 180,
        },
      });
      assert.equal(cmd1Res.status, 200);
      assert.equal(cmd1Res.data.command.receiptStatus, 'unknown_or_timeout');
      const staleSeqId = cmd1Res.data.command.seqId;
      assert.ok(staleSeqId > 0);

      // 4A-2: 下发第 2 条全新控制指令（异步挂起等待新请求号 newSeqId）
      const cmd2Res = await apiJson(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        body: {
          deviceAddr: '0x0102',
          cmdHex: '0101',
          actionLabel: '指令#2(等待新号回执)',
          params: { pumpSwitch: 1, targetPressure: 0.51 },
          waitForReceipt: false,
          timeoutMs: 3000,
        },
      });
      assert.equal(cmd2Res.status, 202);
      const newCommandUid = cmd2Res.data.command.commandUid;
      const newSeqId = cmd2Res.data.command.seqId;
      assert.notEqual(newSeqId, staleSeqId, 'New command must have incremented SeqID');

      // 4A-3: 故意向网关注入上一条已超时旧请求号 staleSeqId 的迟到回执！
      await writeTcpChunk(
        termSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: '0x0102',
          cmd: 0x8101,
          seqId: staleSeqId,
          slots: [
            { type: 'uint32', value: 1 },
            { type: 'float32', value: 0.46 },
          ],
        })
      );
      await sleep(80);

      // 核查：旧回执必须被丢弃，指令#2 仍保持 pending，绝不能被误标「已生效」！
      const logsMid = (await apiJson(baseUrl, '/api/v1/commands/logs')).data;
      const cmd2Mid = logsMid.logs.find((c) => c.commandUid === newCommandUid);
      assert.equal(cmd2Mid.receiptStatus, 'pending', 'Stale SeqID receipt MUST NOT mark newer pending command confirmed!');
      assert.ok(
        logsMid.staleReceiptDiscards.some((d) => d.staleSeqId === staleSeqId),
        'Stale SeqID discard must be audited'
      );

      // 现在注入匹配 newSeqId 的正牌回执 -> 指令#2 立即变为 applied_confirmed (已生效)
      await writeTcpChunk(
        termSock,
        encodeFrame({
          versionType: '14+4N',
          deviceAddr: '0x0102',
          cmd: 0x8101,
          seqId: newSeqId,
          slots: [
            { type: 'uint32', value: 1 },
            { type: 'float32', value: 0.51 },
          ],
        })
      );
      await sleep(80);
      const logsAfter = (await apiJson(baseUrl, '/api/v1/commands/logs')).data;
      const cmd2After = logsAfter.logs.find((c) => c.commandUid === newCommandUid);
      assert.equal(cmd2After.receiptStatus, 'applied_confirmed', 'Matching SeqID receipt must confirm command');
      assert.equal(cmd2After.receiptLabel, '已生效');

      // 4B: 同一请求号连续重发 2 次控制指令 -> 板端自动回复模式开启，验证板端仅执行 1 次物理动作！
      holdReplyMode = false;
      boardActuatorExecCount = 0;
      const downCountBefore = receivedDownlinks.length;

      const retryFirst = await apiJson(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        body: {
          deviceAddr: '0x0102',
          cmdHex: '0101',
          actionLabel: '同号幂等测试指令',
          params: { pumpSwitch: 1, targetPressure: 0.49 },
        },
      });
      assert.equal(retryFirst.data.command.receiptStatus, 'applied_confirmed');
      const retrySeq = retryFirst.data.command.seqId;
      const retryUid = retryFirst.data.command.commandUid;

      // 使用相同 SeqID / retryCommandUid 再次重发第 2 次
      const retrySecond = await apiJson(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        body: {
          deviceAddr: '0x0102',
          cmdHex: '0101',
          retryCommandUid: retryUid,
          seqId: retrySeq,
          actionLabel: '同号幂等测试指令(重发)',
          params: { pumpSwitch: 1, targetPressure: 0.49 },
        },
      });
      assert.equal(retrySecond.data.command.seqId, retrySeq, 'Retry must reuse identical SeqID');
      assert.equal(retrySecond.data.command.receiptStatus, 'applied_confirmed');
      assert.equal(receivedDownlinks.length - downCountBefore, 2, 'Board received both transmissions');
      assert.equal(boardActuatorExecCount, 1, 'Idempotent deduplication: board actuator executed ONCE across 2 sends!');
      termSock.destroy();

      // 4C: 验证存量 10+4N 老终端 (0x0104) 无请求号回读核对 -> 当前值已核对 (verified_readback)
      const legacyCtrl = await apiJson(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        body: {
          deviceAddr: '0x0104',
          protocolVersion: '10+4N',
          cmdHex: '0102',
          params: { pumpSwitch: 1 },
        },
      });
      assert.equal(legacyCtrl.data.command.seqId, 0);
      assert.equal(legacyCtrl.data.command.receiptStatus, 'verified_readback');
      assert.equal(legacyCtrl.data.command.receiptLabel, '当前值已核对');

      recordPass(
        '场景 4 旧回执丢弃与同号重试幂等',
        `旧号 SeqID=${staleSeqId} 迟到回执被精准丢弃不误标新号 SeqID=${newSeqId}；同号 SeqID=${retrySeq} 连续发 2 次板端仅动作 1 次并标「已生效」；10+4N 标「当前值已核对」`
      );
    }

    // ------------------------------------------------------------------------
    // 闭环核验 5A：高频 TCP 实时采集中途动态无代码加列 / 改名 / 绑映射（0 丢包！）
    // ------------------------------------------------------------------------
    {
      const sock = await connectTcp(host, tcpPort);
      const totalPackets = 30;
      let schemaEditedMidStream = false;

      for (let i = 1; i <= totalPackets; i++) {
        const frame = encodeFrame({
          versionType: '14+4N',
          deviceAddr: 0x0915,
          cmd: 0x0001,
          seqId: i,
          slots: [
            { type: 'float32', value: 20 + i * 0.1 },
            { type: 'float32', value: 0.4 },
            { type: 'float32', value: 100 + i }, // flow_rate = 101..130
            { type: 'uint32', value: 1 },
            { type: 'float32', value: 120.15 },
            { type: 'float32', value: 30.89 },
          ],
        });
        await writeTcpChunk(sock, frame);

        // 在第 12 帧采集中途在线无代码新增列、修改列显示名并绑定动态映射！
        if (i === 12) {
          const addColRes = await apiJson(baseUrl, '/api/v1/nocode/tables/telemetry_records/columns', {
            method: 'POST',
            body: {
              colKey: 'dynamic_flow_mirror',
              displayName: '在线热加流量镜像列',
              dataType: 'number',
              unit: 'm³/h',
            },
          });
          assert.equal(addColRes.status, 201);

          const patchColRes = await apiJson(
            baseUrl,
            '/api/v1/nocode/tables/telemetry_records/columns/dynamic_flow_mirror',
            {
              method: 'PATCH',
              body: { displayName: '在线改名流量校准列', unit: 'm³/h' },
            }
          );
          assert.equal(patchColRes.status, 200);

          const bindRes = await apiJson(baseUrl, '/api/v1/mappings', {
            method: 'POST',
            body: {
              templateId: 'tpl-14n-default',
              cmdHex: '0001',
              fieldKey: 'flow_rate',
              targetTable: 'telemetry_records',
              targetColumn: 'dynamic_flow_mirror',
            },
          });
          assert.equal(bindRes.status, 201);
          schemaEditedMidStream = true;
        }
        await sleep(8);
      }
      await sleep(90);
      sock.destroy();

      assert.ok(schemaEditedMidStream);
      const q = await apiJson(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        body: { tableName: 'telemetry_records', deviceAddr: '0x0915', limit: 100 },
      });
      assert.equal(q.data.rows.length, totalPackets, `Expected 0 packet loss (${totalPackets}/${totalPackets} rows)`);
      const populatedNewCol = q.data.rows.filter((r) => Number.isFinite(Number(r.dynamic_flow_mirror)));
      assert.ok(
        populatedNewCol.length >= 15,
        'Frames arriving after mid-stream no-code column bind must populate new column immediately'
      );

      recordPass(
        '一期闭环 5A 在线无代码改列零丢包',
        `TCP 连续发送 ${totalPackets} 帧中途动态新增并改名字段 dynamic_flow_mirror，实收落库 ${q.data.rows.length}/${totalPackets} 帧 (0 丢包)，新列自动写入 ${populatedNewCol.length} 条`
      );
    }

    // ------------------------------------------------------------------------
    // 闭环核验 5B：两类账号 (operator_site_a vs operator_site_b) 站点数据与控制严格隔离
    // ------------------------------------------------------------------------
    {
      const [resAdmin, resA, resB] = await Promise.all([
        apiJson(baseUrl, '/api/v1/ledgers/terminals', { account: 'admin' }),
        apiJson(baseUrl, '/api/v1/ledgers/terminals', { account: 'operator_site_a' }),
        apiJson(baseUrl, '/api/v1/ledgers/terminals', { account: 'operator_site_b' }),
      ]);

      assert.ok(resA.data.terminals.length >= 100);
      assert.ok(resB.data.terminals.length >= 100);
      assert.equal(
        resA.data.terminals.every((t) => t.siteGroup === 'SITE_GROUP_A'),
        true,
        'operator_site_a must ONLY see SITE_GROUP_A terminals'
      );
      assert.equal(
        resB.data.terminals.every((t) => t.siteGroup === 'SITE_GROUP_B'),
        true,
        'operator_site_b must ONLY see SITE_GROUP_B terminals'
      );
      assert.equal(
        resAdmin.data.terminals.length,
        resA.data.terminals.length + resB.data.terminals.length,
        'admin sees exact union of SITE_GROUP_A + SITE_GROUP_B'
      );

      // 跨区越权控制拦截：operator_site_a 尝试控制二区终端 0x0301 -> HTTP 403
      const crossSiteCtrl = await apiJson(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        account: 'operator_site_a',
        body: { deviceAddr: '0x0301', cmdHex: '0101', params: { pumpSwitch: 0 } },
      });
      assert.equal(crossSiteCtrl.status, 403, 'Cross-site control must be rejected with HTTP 403');

      recordPass(
        '一期闭环 5B 多账号站点权限隔离',
        `operator_site_a 仅见一区 ${resA.data.terminals.length} 台、operator_site_b 仅见二区 ${resB.data.terminals.length} 台（零越界泄漏），跨区控制返回 HTTP 403`
      );
    }

    // ------------------------------------------------------------------------
    // 闭环核验 5C：同口径无代码查询与 UTF-8 BOM Excel CSV 导出严格一致
    // ------------------------------------------------------------------------
    {
      const criteria = {
        tableName: 'telemetry_records',
        siteId: 101,
        aggField: 'pressure',
        sortBy: 'recorded_at',
        sortDir: 'DESC',
        limit: 40,
      };
      const execRes = await apiJson(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        account: 'operator_site_a',
        body: criteria,
      });
      assert.equal(execRes.status, 200);
      assert.ok(execRes.data.rows.length > 0);

      const csvResp = await fetch(`${baseUrl}/api/v1/query/export`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          'X-User-Account': 'operator_site_a',
        },
        body: JSON.stringify(criteria),
      });
      assert.equal(csvResp.status, 200);
      assert.ok((csvResp.headers.get('content-type') || '').includes('text/csv'));

      const rawCsvBuf = Buffer.from(await csvResp.arrayBuffer());
      // 验证 UTF-8 BOM (EF BB BF) 确保中文 Excel 零乱码
      assert.equal(rawCsvBuf[0], 0xef);
      assert.equal(rawCsvBuf[1], 0xbb);
      assert.equal(rawCsvBuf[2], 0xbf);

      const csvText = rawCsvBuf.subarray(3).toString('utf8').trim();
      const csvLines = csvText.split(/\r?\n/);
      const csvDataRowCount = csvLines.length - 1; // 减去首行表头
      assert.equal(
        csvDataRowCount,
        execRes.data.rows.length,
        `CSV exported rows (${csvDataRowCount}) must match query/execute rows (${execRes.data.rows.length})`
      );
      assert.equal(csvText.includes('SITE_GROUP_B'), false, 'Scoped CSV export must never leak SITE_GROUP_B rows');

      recordPass(
        '一期闭环 5C 同口径查询与 CSV 导出',
        `查询预览 ${execRes.data.rows.length} 行 (均值压力=${execRes.data.summary.avg}MPa) 与 UTF-8 BOM Excel CSV 导出 ${csvDataRowCount} 行 100% 同口径吻合`
      );
    }

    // ------------------------------------------------------------------------
    // 闭环核验 5D & 5E & 5F：HTTP 409 离线防盲控 + 离线 PNG 瓦片分发 + WAL 断库补写
    // ------------------------------------------------------------------------
    {
      // 5D: 离线终端 0x0107 控制下发必须立即返回 HTTP 409 且保留历史最后在线时刻
      const snaps = await apiJson(baseUrl, '/api/v1/realtime/snapshots');
      const offlineTerm = snaps.data.snapshots.find((t) => t.deviceAddr === '0x0107');
      assert.ok(offlineTerm, 'Offline terminal 0x0107 must exist');
      assert.equal(offlineTerm.onlineStatus, 'offline');
      const ageMinutes = (Date.now() - new Date(offlineTerm.lastSeenAt).getTime()) / 60_000;
      assert.ok(ageMinutes > 10, 'Offline terminal lastSeenAt must remain true historical timestamp, never faked as fresh');

      const blindCtrl = await apiJson(baseUrl, '/api/v1/commands/send', {
        method: 'POST',
        body: { deviceAddr: '0x0107', cmdHex: '0101', params: { pumpSwitch: 1 } },
      });
      assert.equal(blindCtrl.status, 409, 'Offline terminal control MUST return HTTP 409');
      assert.equal(blindCtrl.data.error, 'TERMINAL_OFFLINE_BLIND_CONTROL_FORBIDDEN');
      assert.equal(blindCtrl.data.receiptStatus, 'rejected_offline');

      // 5E: 离线 GIS 瓦片静态分发（示范区真实瓦片 + 越界 fallback 瓦片均返回 HTTP 200 合法 PNG）
      for (const tilePath of ['/tiles/8/213/104.png', '/tiles/10/999/999.png']) {
        const tRes = await fetch(`${baseUrl}${tilePath}`);
        assert.equal(tRes.status, 200, `Offline tile ${tilePath} must return HTTP 200`);
        assert.equal(tRes.headers.get('content-type'), 'image/png');
        const pngBuf = Buffer.from(await tRes.arrayBuffer());
        assert.equal(pngBuf.subarray(0, 8).toString('hex').toUpperCase(), '89504E470D0A1A0A', 'Valid PNG signature');
      }

      // 5F: WAL 本地磁盘缓冲断库补写验证
      await apiJson(baseUrl, '/api/v1/wal/simulate', { method: 'POST', body: { dbOutage: true } });
      const walSock = await connectTcp(host, tcpPort);
      for (let k = 1; k <= 3; k++) {
        await writeTcpChunk(
          walSock,
          encodeFrame({
            versionType: '14+4N',
            deviceAddr: 0x0916,
            cmd: 0x0001,
            seqId: k,
            slots: [
              { type: 'float32', value: 25 + k },
              { type: 'float32', value: 0.43 },
              { type: 'float32', value: 112.0 },
              { type: 'uint32', value: 1 },
              { type: 'float32', value: 120.16 },
              { type: 'float32', value: 30.87 },
            ],
          })
        );
      }
      await sleep(80);
      walSock.destroy();

      const healthDuringOutage = (await apiJson(baseUrl, '/api/v1/health')).data;
      assert.ok(healthDuringOutage.walPendingCount >= 3, 'Frames must queue in WAL during simulated DB outage');

      const walRestore = await apiJson(baseUrl, '/api/v1/wal/simulate', {
        method: 'POST',
        body: { dbOutage: false },
      });
      assert.equal(walRestore.data.walPendingCount, 0);
      assert.ok(walRestore.data.flushedCount >= 3);

      const qWal = await apiJson(baseUrl, '/api/v1/query/execute', {
        method: 'POST',
        body: { tableName: 'telemetry_records', deviceAddr: '0x0916', limit: 10 },
      });
      assert.equal(qWal.data.rows.length, 3, 'All 3 WAL-buffered frames backfilled automatically on DB recovery');

      recordPass(
        '三期闭环 5D/5E/5F 防盲控·离线瓦片·WAL补写',
        `离线终端 0x0107 控制返回 HTTP 409 (rejected_offline)；离线瓦片 /tiles/8/213/104.png 返回合法 PNG；WAL 断库缓存 ${walRestore.data.flushedCount} 帧恢复后 100% 自动补写`
      );
    }

    console.log('==============================================================================');
    console.log(` ALL ${results.length}/${results.length} V1.2 E2E SCENARIOS PASSED (100% PASS)`);
    console.log('==============================================================================');
  } finally {
    if (managedServer) {
      await managedServer.close();
    }
  }
}

await runSuite();
