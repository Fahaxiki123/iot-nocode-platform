#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V2.0.1 真实 200 独立并发连接 + 200+终端 WS 快照 + 880 帧逐帧对账基准)
 * simulator/bench_200_terminals.mjs
 *
 * V2.0.1 加固口径：
 *   1. 彻底禁用 WebSocket URL `?token=` 鉴权：先断言 `?token=` 被拒为 HTTP 401，再使用 HttpOnly Cookie / Bearer 头建连。
 *   2. 先建立全部 **200 条真实独立 TCP 长连接** 并完成首轮上报（确保 200 台终端已全部活跃上线），**随后**再开启 WebSocket
 *      实测真实 **>=200 台在线终端** 的 1s 快照字节数与推送延迟（杜绝“先测 10 台旧种子再建 200 连接”失真基准）。
 *   3. 完整 4 轮并发（800 帧 TCP 14+4N + 80 帧 UDP 10+4N = **880 帧**）后，从 `/api/v1/health` 逐帧核对：
 *      `deltaReceived == 880 == deltaPersisted + deltaThrottled + deltaWalQueued + deltaFailed` 且 `deltaFailed == 0`！
 */

import net from 'node:net';
import dgram from 'node:dgram';
import crypto from 'node:crypto';
import assert from 'node:assert/strict';

import {
  encodeFrame,
  ProtocolStreamAssembler,
} from './protocol_codec.mjs';
import { startAllInOneServer } from './local_all_in_one_dev.mjs';
import { calculateCapacity } from '../deploy/ops/capacity_calculator.mjs';

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

async function probeV20Server(baseUrl) {
  try {
    const res = await fetch(`${baseUrl}/api/v1/health`, { signal: AbortSignal.timeout(1200) });
    if (!res.ok) return null;
    const authProbe = await fetch(`${baseUrl}/api/v1/auth/me`, { signal: AbortSignal.timeout(1000) });
    if (authProbe.status !== 401) return null;
    return await res.json();
  } catch {
    return null;
  }
}

function probeWsQueryTokenRejected(host, port, token) {
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64');
    const sock = net.createConnection({ host, port }, () => {
      sock.write(
        [
          `GET /ws/realtime?token=${encodeURIComponent(token)} HTTP/1.1`,
          `Host: ${host}:${port}`,
          'Upgrade: websocket',
          'Connection: Upgrade',
          `Sec-WebSocket-Key: ${key}`,
          'Sec-WebSocket-Version: 13',
          '\r\n',
        ].join('\r\n')
      );
    });
    let data = '';
    const timer = setTimeout(() => {
      sock.destroy();
      reject(new Error('WS ?token= rejection probe timed out'));
    }, 3000);
    sock.on('data', (chunk) => {
      data += chunk.toString('utf8');
      if (data.includes('\r\n')) {
        clearTimeout(timer);
        sock.destroy();
        const statusLine = data.split('\r\n')[0];
        const statusCode = Number((statusLine.match(/HTTP\/\d\.\d\s+(\d{3})/) || [])[1] || 0);
        resolve({ statusCode, statusLine });
      }
    });
    sock.on('error', (err) => {
      clearTimeout(timer);
      reject(err);
    });
  });
}

function measureAuthenticatedWsSnapshot(host, port, token, targetTicks = 2) {
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64');
    const sock = net.createConnection({ host, port }, () => {
      // V2.0.1: 仅使用 HttpOnly Cookie / Authorization Bearer 头，严禁 ?token= URL 传参！
      sock.write(
        [
          'GET /ws/realtime HTTP/1.1',
          `Host: ${host}:${port}`,
          'Upgrade: websocket',
          'Connection: Upgrade',
          `Cookie: iot_session=${token}`,
          `Authorization: Bearer ${token}`,
          `Sec-WebSocket-Key: ${key}`,
          'Sec-WebSocket-Version: 13',
          '\r\n',
        ].join('\r\n')
      );
    });

    const tStart = performance.now();
    let upgraded = false;
    let buf = Buffer.alloc(0);
    const receivedFrames = [];
    let lastTickTs = tStart;

    const timeout = setTimeout(() => {
      sock.destroy();
      reject(new Error('Authenticated WebSocket snapshot benchmark timed out'));
    }, 6000);

    sock.on('data', (chunk) => {
      buf = buf.length === 0 ? chunk : Buffer.concat([buf, chunk]);
      if (!upgraded) {
        const idx = buf.indexOf('\r\n\r\n');
        if (idx === -1) return;
        const headerStr = buf.subarray(0, idx).toString('utf8');
        if (!headerStr.includes('101 Switching Protocols')) {
          clearTimeout(timeout);
          sock.destroy();
          reject(new Error(`WS upgrade failed: ${headerStr.split('\r\n')[0]}`));
          return;
        }
        upgraded = true;
        buf = buf.subarray(idx + 4);
      }

      while (buf.length >= 2) {
        const opcode = buf[0] & 0x0f;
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
        if (buf.length < offset + payloadLen) return;
        const payloadBuf = buf.subarray(offset, offset + payloadLen);
        buf = buf.subarray(offset + payloadLen);

        if (opcode === 0x01) {
          const now = performance.now();
          const msg = JSON.parse(payloadBuf.toString('utf8'));
          if (msg.type === 'snapshot_tick' || Array.isArray(msg.terminals) || Array.isArray(msg.snapshots)) {
            receivedFrames.push({
              bytes: payloadBuf.length,
              terminalCount: (msg.terminals || msg.snapshots || []).length,
              elapsedMs: Number((now - lastTickTs).toFixed(2)),
            });
            lastTickTs = now;
            if (receivedFrames.length >= targetTicks) {
              clearTimeout(timeout);
              sock.destroy();
              resolve(receivedFrames);
              return;
            }
          }
        }
      }
    });

    sock.on('error', (err) => {
      clearTimeout(timeout);
      reject(err);
    });
  });
}

function extractIngestCounters(health) {
  const s = health?.ingestStats || health?.ingest || {};
  const pick = (...vals) => {
    for (const v of vals) {
      if (typeof v === 'number' && Number.isFinite(v)) return v;
    }
    return null;
  };
  return {
    received: pick(
      s.framesReceivedTotal,
      s.received,
      s.totalFramesReceived,
      s.receivedFrames,
      health?.framesReceivedTotal,
      health?.ingestReceivedTotal
    ),
    persisted: pick(
      s.framesPersistedTotal,
      s.persisted,
      s.persistedRows,
      s.persistedFrames,
      health?.framesPersistedTotal,
      health?.ingestPersistedTotal
    ),
    throttled: pick(
      s.framesThrottledByPolicyTotal,
      s.throttled,
      s.throttledByPolicy,
      s.throttledFrames,
      s.policySkipped,
      health?.framesThrottledByPolicyTotal,
      health?.ingestThrottledTotal
    ),
    walQueued: pick(
      s.framesWalQueuedTotal,
      s.walQueued,
      s.walBuffered,
      s.walQueuedFrames,
      health?.framesWalQueuedTotal,
      health?.ingestWalQueuedTotal,
      0
    ),
    failed: pick(
      s.framesFailedTotal,
      s.failed,
      s.failedFrames,
      s.dbErrors,
      health?.framesFailedTotal,
      health?.ingestFailedTotal,
      0
    ),
  };
}

async function runBenchmark() {
  const forceStandalone = process.argv.includes('--standalone') || process.env.FORCE_STANDALONE === '1';

  // 1. V2.0 46B (8槽位含电压/告警码/GPS) 单核协议拆包微基准 (20,000 帧)
  const sample14Frames = [];
  for (let i = 0; i < 200; i++) {
    sample14Frames.push(
      encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x1001 + i,
        cmd: 0x0001,
        seqId: 0,
        slots: [
          { type: 'float32', value: 23.4 + (i % 10) * 0.3 },
          { type: 'float32', value: 0.42 },
          { type: 'float32', value: 115.6 },
          { type: 'float32', value: 380.2 },
          { type: 'uint32', value: 1 },
          { type: 'uint32', value: 0 },
          { type: 'float32', value: 120.11 + i * 0.001 },
          { type: 'float32', value: 30.85 + i * 0.001 },
        ],
      })
    );
  }
  const batch200Buf = Buffer.concat(sample14Frames); // 200 * 46B = 9,200 Bytes
  const cpuAssembler = new ProtocolStreamAssembler();
  let decodedTotal = 0;
  const tCpu0 = performance.now();
  for (let r = 0; r < 100; r++) {
    const out = cpuAssembler.push(batch200Buf, { flush: false });
    decodedTotal += out.frames.length;
  }
  const cpuElapsedMs = performance.now() - tCpu0;
  const framesPerSec = Math.round((decodedTotal / cpuElapsedMs) * 1000);
  const mbPerSec = (((decodedTotal * 46) / (1024 * 1024)) / (cpuElapsedMs / 1000)).toFixed(2);
  assert.equal(decodedTotal, 20_000);

  // 2. 连接已运行的 Go iot-gateway.exe (+ PG16) 或自举独立 V2.0 实例
  const host = process.env.TEST_HOST || '127.0.0.1';
  let httpPort = Number(process.env.HTTP_PORT || 8080);
  let tcpPort = Number(process.env.TCP_PORT || 9100);
  let udpPort = Number(process.env.UDP_PORT || 9100);
  let baseUrl = `http://${host}:${httpPort}`;

  let managedServer = null;
  const existing = forceStandalone ? null : await probeV20Server(baseUrl);
  let targetLabel = 'iot-gateway.exe + PostgreSQL 16';

  if (existing) {
    tcpPort = existing.ports?.tcp || tcpPort;
    udpPort = existing.ports?.udp || udpPort;
    targetLabel = existing.service || targetLabel;
  } else {
    managedServer = await startAllInOneServer({
      bindHost: host,
      httpPort: 0,
      tcpPort: 0,
      udpPort: 0,
      terminalCount: 200,
      quiet: true,
    });
    httpPort = managedServer.ports.http;
    tcpPort = managedServer.ports.tcp;
    udpPort = managedServer.ports.udp;
    baseUrl = `http://${host}:${httpPort}`;
    targetLabel = 'local_all_in_one_dev.mjs (standalone V2.0)';
  }

  try {
    // 真实 PBKDF2 登录获取会话 Token
    const loginRes = await fetch(`${baseUrl}/api/v1/auth/login`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ account: 'admin', password: 'Admin@2026!' }),
    });
    assert.equal(loginRes.status, 200, 'Benchmark admin login failed');
    const { token } = await loginRes.json();

    // 2a. 验证 V2.0.1 安全基线：WebSocket URL ?token= 必须被拒为 HTTP 401！
    const wsQueryProbe = await probeWsQueryTokenRejected(host, httpPort, token);
    assert.equal(
      wsQueryProbe.statusCode,
      401,
      `V2.0.1 requires /ws/realtime?token=... to be rejected with HTTP 401, got: ${wsQueryProbe.statusLine}`
    );

    // 读取压测前健康与逐帧记账基线
    const healthBefore = await (await fetch(`${baseUrl}/api/v1/health`)).json();
    const statsBefore = extractIngestCounters(healthBefore);

    // 2b. 先建立全部 200 条真实独立并发 TCP 连接 (1 台终端 = 1 条独立 TCP Socket) + 20 路 UDP 10+4N 混合并发！
    const REAL_TCP_CONNECTIONS = 200;
    const UDP_PER_ROUND = 20;
    const wireRounds = 4; // 4 rounds * (200 TCP + 20 UDP) = 800 TCP + 80 UDP = 880 frames
    const EXPECTED_TOTAL_FRAMES = (REAL_TCP_CONNECTIONS + UDP_PER_ROUND) * wireRounds;

    const tConn0 = performance.now();
    const sockets = await Promise.all(
      Array.from({ length: REAL_TCP_CONNECTIONS }, () =>
        new Promise((resolve, reject) => {
          const s = net.createConnection({ host, port: tcpPort }, () => {
            s.setNoDelay(true);
            resolve(s);
          });
          s.once('error', reject);
        })
      )
    );
    const connSetupMs = (performance.now() - tConn0).toFixed(1);

    const udpClient = dgram.createSocket('udp4');
    const legacyUdpFrame = encodeFrame({
      versionType: '10+4N',
      deviceAddr: 0x0203,
      cmd: 0x0002,
      slots: [
        { type: 'float32', value: 26.5 },
        { type: 'float32', value: 0.38 },
        { type: 'float32', value: 24.1 },
        { type: 'uint32', value: 1 },
      ],
    });

    const sendOneRound = async () => {
      const writes = sockets.map(
        (sock, idx) => new Promise((res, rej) => sock.write(sample14Frames[idx], (e) => (e ? rej(e) : res())))
      );
      for (let u = 0; u < UDP_PER_ROUND; u++) {
        writes.push(
          new Promise((res, rej) => udpClient.send(legacyUdpFrame, udpPort, host, (e) => (e ? rej(e) : res())))
        );
      }
      await Promise.all(writes);
    };

    const tWire0 = performance.now();
    // 第 1 轮先发送并稍作收敛，确保全部 200 台新连入终端 (0x1001..0x10C8) 均已注册到实时快照中心
    await sendOneRound();
    await sleep(180);

    // 2c. 在 200+ 台在线终端全部活跃就绪后，开启 Cookie/Bearer 鉴权 WebSocket 实测真实 >=200 台终端快照延迟与体积！
    const wsMeasurePromise = measureAuthenticatedWsSnapshot(host, httpPort, token, 2);

    // 并行发送剩余 3 轮 (600 TCP + 60 UDP)
    for (let wr = 1; wr < wireRounds; wr++) {
      await sendOneRound();
      await sleep(30);
    }
    const wireElapsedMs = performance.now() - tWire0;

    const wsTicks = await wsMeasurePromise;
    await sleep(250);

    for (const s of sockets) s.destroy();
    udpClient.close();

    const firstSnapshotLatencyMs = wsTicks[0].elapsedMs;
    const secondTickIntervalMs = wsTicks[1].elapsedMs;
    const wsPayloadKB = (wsTicks[0].bytes / 1024).toFixed(1);
    assert.ok(
      wsTicks[0].terminalCount >= REAL_TCP_CONNECTIONS,
      `WS snapshot benchmark must cover >=${REAL_TCP_CONNECTIONS} live terminals, got ${wsTicks[0].terminalCount}`
    );

    // 验证全部 200 台新连入终端 (0x1001..0x10C8) 均已被实时快照引擎捕获在线
    const snapRes = await fetch(`${baseUrl}/api/v1/realtime/snapshots`, {
      headers: { Authorization: `Bearer ${token}` },
    });
    assert.equal(snapRes.status, 200);
    const snapData = await snapRes.json();
    const snapList = snapData.snapshots || snapData.terminals || [];
    const benchSeen = snapList.filter((t) => {
      const num = parseInt(String(t.deviceAddr || '').replace(/^0x/i, ''), 16);
      return num >= 0x1001 && num <= 0x1000 + REAL_TCP_CONNECTIONS;
    });
    assert.equal(
      benchSeen.length,
      REAL_TCP_CONNECTIONS,
      `All ${REAL_TCP_CONNECTIONS}/${REAL_TCP_CONNECTIONS} dedicated TCP terminal connections must register live snapshots`
    );

    const healthAfter = await (await fetch(`${baseUrl}/api/v1/health`)).json();
    const statsAfter = extractIngestCounters(healthAfter);

    // V2.0.1 严格逐帧对账：deltaReceived == 880 == deltaPersisted + deltaThrottled + deltaWalQueued + deltaFailed，且 deltaFailed == 0
    assert.notEqual(statsAfter.received, null, '/api/v1/health must expose ingestStats received counter');
    assert.notEqual(statsAfter.persisted, null, '/api/v1/health must expose ingestStats persisted counter');
    assert.notEqual(statsAfter.throttled, null, '/api/v1/health must expose ingestStats throttled counter');

    const deltaReceived = statsAfter.received - (statsBefore.received ?? 0);
    const deltaPersisted = statsAfter.persisted - (statsBefore.persisted ?? 0);
    const deltaThrottled = statsAfter.throttled - (statsBefore.throttled ?? 0);
    const deltaWalQueued = (statsAfter.walQueued ?? 0) - (statsBefore.walQueued ?? 0);
    const deltaFailed = (statsAfter.failed ?? 0) - (statsBefore.failed ?? 0);
    const accountedSum = deltaPersisted + deltaThrottled + deltaWalQueued + deltaFailed;

    assert.equal(
      deltaReceived,
      EXPECTED_TOTAL_FRAMES,
      `Exact received frame count mismatch: expected ${EXPECTED_TOTAL_FRAMES}, got ${deltaReceived}`
    );
    assert.equal(deltaFailed, 0, `Ingest failed frame count must be 0, got ${deltaFailed}`);
    assert.equal(
      accountedSum,
      deltaReceived,
      `Per-frame accounting mismatch: persisted(${deltaPersisted}) + throttled(${deltaThrottled}) + walQueued(${deltaWalQueued}) + failed(${deltaFailed}) = ${accountedSum} != received(${deltaReceived})`
    );

    const cap15s = calculateCapacity({
      terminals: 200,
      reportHz: 1,
      saveIntervalSec: 15,
      extraEventRatio: 0.05,
      retentionDays: 180,
      frameBytes: 46,
      offlineTilesMB: 500,
    });

    console.log('==============================================================================');
    console.log(` V2.0.1 200 条独立 TCP + 200+终端 WS + 880 帧逐帧对账报告 [Target: ${targetLabel}]`);
    console.log('==============================================================================');
    console.log(
      ` [1] 46B 8槽协议解析吞吐 : ${framesPerSec.toLocaleString()} frames/sec (${mbPerSec} MB/s, 20,000 帧耗时 ${cpuElapsedMs.toFixed(1)} ms)`
    );
    console.log(
      ` [2] 200条真实独立TCP建连: ${REAL_TCP_CONNECTIONS} 个并发 Socket 握手耗时 ${connSetupMs} ms`
    );
    console.log(
      ` [3] 880帧混合并发与对账 : 发送 ${REAL_TCP_CONNECTIONS * wireRounds} TCP + ${UDP_PER_ROUND * wireRounds} UDP = ${EXPECTED_TOTAL_FRAMES} 帧 (耗时 ${wireElapsedMs.toFixed(1)} ms) -> 在线命中 ${benchSeen.length}/${REAL_TCP_CONNECTIONS} 台`
    );
    console.log(
      `     逐帧精确会计等式    : deltaReceived=${deltaReceived} == persisted(${deltaPersisted}) + throttled(${deltaThrottled}) + walQueued(${deltaWalQueued}) + failed(${deltaFailed})`
    );
    console.log(
      ` [4] 鉴权 1s WS 快照推送 : ?token= 拒为 401 ✓ | Cookie/Bearer 建连首帧 ${firstSnapshotLatencyMs} ms | 间隔 ${secondTickIntervalMs} ms | 单帧 ${wsTicks[0].terminalCount} 台共 ${wsPayloadKB} KB`
    );
    console.log(
      ` [5] WAL 与健康指标      : walPending=${healthAfter.walPendingCount ?? healthAfter.wal?.pendingCount ?? 0} | activeTerminals=${healthAfter.totalTerminals ?? healthAfter.terminals?.total ?? snapList.length}`
    );
    console.log(
      ` [6] 180天容量与降频收益 : 1s全存 ${cap15s.rows.raw1sRowsPerDay.toLocaleString()} 行/天 vs 15s策略 ${cap15s.rows.policyRowsPerDay.toLocaleString()} 行/天 (缩减 ${cap15s.rows.rowReductionPercent}%, 推荐 ${cap15s.recommendedTier})`
    );
    console.log('==============================================================================');
    console.log(' BENCHMARK RESULT: PASS (200 TCP SOCKETS + >=200-TERM WS + 880-FRAME RECONCILIATION VERIFIED)');
    console.log('==============================================================================');
  } finally {
    if (managedServer) {
      await managedServer.close();
    }
  }
}

await runBenchmark();
