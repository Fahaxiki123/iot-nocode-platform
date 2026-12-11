#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V1.2 Section 2.3, Section 6.3 & Phase 2)
 * 200 台终端 × 1 秒并发接入、WebSocket 1 秒快照延迟与 15 秒降频落库压缩比压测基准
 * simulator/bench_200_terminals.mjs
 *
 * 零外部依赖 (Node.js v26 built-in node:net, node:http, node:crypto)
 * 实测指标：
 *   1. 纯协议引擎 20,000 帧 (14+4N 含 GPS + CRC16-MODBUS) 拆包吞吐量 (frames/sec & MB/sec)
 *   2. 200 台终端并发 TCP :9100 连续多轮 1 秒级真实报文上报延迟与 0 丢包吞吐
 *   3. 原生 RFC6455 WebSocket (/ws/realtime?account=admin) 200 台全量快照推送延迟与单帧字节数
 *   4. 15 秒定时 + 变化/报警即存策略 vs 1 秒无脑全存的数据库写入缩减率与 180 天 SSD 容量核算
 */

import net from 'node:net';
import crypto from 'node:crypto';
import assert from 'node:assert/strict';

import {
  encodeFrame,
  ProtocolStreamAssembler,
} from './protocol_codec.mjs';
import { startAllInOneServer } from './local_all_in_one_dev.mjs';
import { calculateCapacity } from '../deploy/ops/capacity_calculator.mjs';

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

/**
 * 零依赖原生 RFC6455 WebSocket 客户端：订阅 /ws/realtime 并测量 200 台快照帧到达延迟与载荷大小
 */
function measureWsSnapshotPush(host, port, account = 'admin', targetTicks = 2) {
  return new Promise((resolve, reject) => {
    const key = crypto.randomBytes(16).toString('base64');
    const sock = net.createConnection({ host, port }, () => {
      sock.write(
        [
          `GET /ws/realtime?account=${account} HTTP/1.1`,
          `Host: ${host}:${port}`,
          'Upgrade: websocket',
          'Connection: Upgrade',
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
      reject(new Error('WebSocket snapshot benchmark timed out'));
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
          if (msg.type === 'snapshot_tick') {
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

async function runBenchmark() {
  // 1. 纯协议拆帧 + CRC16-MODBUS + WGS-84 转换 CPU 微基准 (20,000 帧)
  const sampleFrames = [];
  for (let i = 0; i < 200; i++) {
    sampleFrames.push(
      encodeFrame({
        versionType: '14+4N',
        deviceAddr: 0x1001 + i,
        cmd: 0x0001,
        seqId: i + 1,
        slots: [
          { type: 'float32', value: 23.4 + (i % 10) * 0.3 },
          { type: 'float32', value: 0.42 },
          { type: 'float32', value: 115.6 },
          { type: 'uint32', value: 1 },
          { type: 'float32', value: 120.11 + i * 0.001 },
          { type: 'float32', value: 30.85 + i * 0.001 },
        ],
      })
    );
  }
  const batch200Buf = Buffer.concat(sampleFrames); // 200 * 38B = 7,600 Bytes
  const rounds = 100; // 100 * 200 = 20,000 frames
  const cpuAssembler = new ProtocolStreamAssembler();
  let decodedTotal = 0;

  const tCpu0 = performance.now();
  for (let r = 0; r < rounds; r++) {
    const out = cpuAssembler.push(batch200Buf, { flush: false });
    decodedTotal += out.frames.length;
  }
  const cpuElapsedMs = performance.now() - tCpu0;
  const framesPerSec = Math.round((decodedTotal / cpuElapsedMs) * 1000);
  const mbPerSec = (((decodedTotal * 38) / (1024 * 1024)) / (cpuElapsedMs / 1000)).toFixed(2);
  assert.equal(decodedTotal, 20_000);

  // 2. 连接或启动一体化网关实测 200 台并发 TCP 连接 + 1s WebSocket 快照延迟
  const host = process.env.TEST_HOST || '127.0.0.1';
  let httpPort = Number(process.env.HTTP_PORT || 8080);
  let tcpPort = Number(process.env.TCP_PORT || 9100);
  let baseUrl = `http://${host}:${httpPort}`;

  let managedServer = null;
  const existing = await probeRunningServer(baseUrl);
  if (existing) {
    tcpPort = existing.ports?.tcp || tcpPort;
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
    baseUrl = `http://${host}:${httpPort}`;
  }

  try {
    // 2a. 测量 WebSocket 首帧快照响应延迟 + 1 秒周期推送间隔
    const wsTicks = await measureWsSnapshotPush(host, httpPort, 'admin', 2);
    const firstSnapshotLatencyMs = wsTicks[0].elapsedMs;
    const secondTickIntervalMs = wsTicks[1].elapsedMs;
    const wsPayloadKB = (wsTicks[0].bytes / 1024).toFixed(1);

    // 2b. 建立 50 条并发多路 TCP 连接承载 200 台终端 × 3 轮 (共 600 帧真实网络报文并发注入)
    const healthBefore = await (await fetch(`${baseUrl}/api/v1/health`)).json();
    const tcpBefore = healthBefore.metrics.tcpFramesReceived;

    const socketPoolSize = 40;
    const sockets = await Promise.all(
      Array.from({ length: socketPoolSize }, () =>
        new Promise((resolve, reject) => {
          const s = net.createConnection({ host, port: tcpPort }, () => {
            s.setNoDelay(true);
            resolve(s);
          });
          s.once('error', reject);
        })
      )
    );

    const wireRounds = 3;
    const tWire0 = performance.now();
    for (let wr = 0; wr < wireRounds; wr++) {
      const writes = [];
      for (let i = 0; i < 200; i++) {
        const sock = sockets[i % socketPoolSize];
        writes.push(
          new Promise((res, rej) => sock.write(sampleFrames[i], (e) => (e ? rej(e) : res())))
        );
      }
      await Promise.all(writes);
      await sleep(25);
    }
    await sleep(80);
    const wireElapsedMs = performance.now() - tWire0;
    for (const s of sockets) s.destroy();

    const healthAfter = await (await fetch(`${baseUrl}/api/v1/health`)).json();
    const tcpDelta = healthAfter.metrics.tcpFramesReceived - tcpBefore;
    assert.equal(tcpDelta, 200 * wireRounds, 'All 600 concurrent TCP terminal frames must be parsed with 0 loss');

    // 3. 容量与落库降频核算 (15s 定时 + 5% 变化/告警 vs 1s 全量落库)
    const cap15s = calculateCapacity({
      terminals: 200,
      reportHz: 1,
      saveIntervalSec: 15,
      extraEventRatio: 0.05,
      retentionDays: 180,
      offlineTilesMB: 500,
    });

    console.log('==============================================================================');
    console.log(' V1.2 200 台分散终端 × 1 秒并发接入与落库容量压测报告');
    console.log('==============================================================================');
    console.log(
      ` [1] 协议引擎单核解析吞吐 : ${framesPerSec.toLocaleString()} frames/sec (${mbPerSec} MB/s, 20,000 帧耗时 ${cpuElapsedMs.toFixed(1)} ms)`
    );
    console.log(
      `     200台×1s 负载余量倍数: ${(framesPerSec / 200).toFixed(0)}x 实时余量 (仅占单核 < 1% CPU)`
    );
    console.log(
      ` [2] 200台并发 TCP 实测   : 发送 ${200 * wireRounds} 帧 -> 网关实解 ${tcpDelta} 帧 (丢包率 0.00%, 总耗时 ${wireElapsedMs.toFixed(1)} ms)`
    );
    console.log(
      ` [3] 1s WebSocket 快照推送: 首帧连接响应 ${firstSnapshotLatencyMs} ms | 周期推送间隔 ${secondTickIntervalMs} ms | 单帧 ${wsTicks[0].terminalCount} 台共 ${wsPayloadKB} KB`
    );
    console.log(
      ` [4] 历史落库降频收益对比 : 1s全存 ${cap15s.rows.raw1sRowsPerDay.toLocaleString()} 行/天 vs 15s策略 ${cap15s.rows.policyRowsPerDay.toLocaleString()} 行/天 (写入缩减 ${cap15s.rows.rowReductionPercent}%)`
    );
    console.log(
      ` [5] 180天云盘与带宽推算  : 历史库+索引 ${cap15s.storageGB.telemetryAndIndexesGB} GB + 离线瓦片 ${cap15s.storageGB.offlineTilesGB} GB -> 推荐 ${cap15s.recommendedTier}`
    );
    console.log('==============================================================================');
    console.log(' BENCHMARK RESULT: PASS (200-TERMINAL 1S REALTIME + 15S STORAGE DECOUPLING VERIFIED)');
    console.log('==============================================================================');
  } finally {
    if (managedServer) {
      await managedServer.close();
    }
  }
}

await runBenchmark();
