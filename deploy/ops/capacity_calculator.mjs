#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V1.2 Section 2.3 & 6.3)
 * 云服务器磁盘容量、入库行数与带宽实算工具（零外部依赖 Node.js ES Module）
 *
 * 用法：
 *   node deploy/ops/capacity_calculator.mjs
 *   node deploy/ops/capacity_calculator.mjs --terminals=200 --interval=15 --days=180 --tiles-mb=600
 */

import { parseArgs } from 'node:util';

export function calculateCapacity({
  terminals = 200,
  reportHz = 1,
  saveIntervalSec = 15,
  extraEventRatio = 0.05, // 变化超阈值 + 报警触发额外落库比例（默认 5%）
  retentionDays = 180,
  frameBytes = 38, // 典型 14+4N (N=6 含经纬度+温压流电) = 38 字节
  tcpIpOverheadBytes = 54,
  pgRowBytes = 240, // PostgreSQL 16 单行数据 + Tuple Header + JSONB 扩展均值
  indexOverheadRatio = 0.45, // 复合分区索引 (device_addr, recorded_at) + (site_id, recorded_at)
  walAndSystemReserveGB = 12, // OS + Docker 镜像 + NocoBase + PG WAL 预留
  offlineTilesMB = 500,
  safetyMarginRatio = 0.25,
} = {}) {
  const rawRowsPerDay = terminals * reportHz * 86400;
  const rawRowsPerMonth = rawRowsPerDay * 30;

  const periodicRowsPerDay = Math.ceil((terminals * 86400) / Math.max(1, saveIntervalSec));
  const eventRowsPerDay = Math.ceil(periodicRowsPerDay * extraEventRatio);
  const actualRowsPerDay = periodicRowsPerDay + eventRowsPerDay;
  const totalRetainedRows = actualRowsPerDay * retentionDays;
  const rowReductionPercent = Number(((1 - actualRowsPerDay / rawRowsPerDay) * 100).toFixed(2));

  const rawTableBytes = totalRetainedRows * pgRowBytes;
  const indexedDbBytes = rawTableBytes * (1 + indexOverheadRatio);
  const indexedDbGB = indexedDbBytes / 1024 ** 3;
  const offlineTilesGB = offlineTilesMB / 1024;
  const subtotalGB = indexedDbGB + offlineTilesGB + walAndSystemReserveGB;
  const recommendedDiskGB = Math.ceil((subtotalGB * (1 + safetyMarginRatio)) / 10) * 10;

  // 网络带宽核算：200 台 × 1Hz 上行 + WebSocket 并发看板推送
  const wireBytesPerSec = terminals * reportHz * (frameBytes + tcpIpOverheadBytes);
  const ingressKbps = (wireBytesPerSec * 8) / 1000;
  const wsViewers = 5;
  const wsSnapshotBytesPerSec = wsViewers * (terminals * 95); // ~19KB/s per viewer gzip前
  const recommendedBandwidthMbps = Math.max(
    3,
    Math.ceil((((wireBytesPerSec + wsSnapshotBytesPerSec) * 8) / 1_000_000) * 2.5)
  );

  const recommendedTier =
    terminals <= 30 && recommendedDiskGB <= 60
      ? '联调 / 小规模试用：2 核 4G 内存 + 60GB SSD + 3Mbps 带宽（参考 ¥200~500/年）'
      : `正式生产（${terminals} 台规模）：4 核 8G 内存 + ${Math.max(100, recommendedDiskGB)}GB SSD + ${Math.max(5, recommendedBandwidthMbps)}Mbps 带宽`;

  return {
    inputs: {
      terminals,
      reportHz,
      saveIntervalSec,
      extraEventRatio,
      retentionDays,
      frameBytes,
      offlineTilesMB,
    },
    rows: {
      raw1sRowsPerDay: rawRowsPerDay,
      raw1sRowsPer30Days: rawRowsPerMonth,
      policyRowsPerDay: actualRowsPerDay,
      totalRetainedRows,
      rowReductionPercent,
    },
    storageGB: {
      telemetryAndIndexesGB: Number(indexedDbGB.toFixed(2)),
      offlineTilesGB: Number(offlineTilesGB.toFixed(2)),
      osDockerWalReserveGB: walAndSystemReserveGB,
      recommendedSsdGB: Math.max(60, recommendedDiskGB),
    },
    network: {
      terminalIngressKbps: Number(ingressKbps.toFixed(1)),
      recommendedBandwidthMbps: terminals <= 30 ? 3 : Math.max(5, recommendedBandwidthMbps),
    },
    recommendedTier,
  };
}

const isMain =
  process.argv[1] &&
  import.meta.url.endsWith(process.argv[1].replace(/\\/g, '/').split('/').pop());

if (isMain) {
  const { values } = parseArgs({
    options: {
      terminals: { type: 'string', default: '200' },
      interval: { type: 'string', default: '15' },
      days: { type: 'string', default: '180' },
      'tiles-mb': { type: 'string', default: '500' },
      json: { type: 'boolean', default: false },
    },
    strict: false,
  });

  const primary = calculateCapacity({
    terminals: Number(values.terminals),
    saveIntervalSec: Number(values.interval),
    retentionDays: Number(values.days),
    offlineTilesMB: Number(values['tiles-mb']),
  });

  const rawFull1s = calculateCapacity({
    terminals: Number(values.terminals),
    saveIntervalSec: 1,
    extraEventRatio: 0,
    retentionDays: Number(values.days),
    offlineTilesMB: Number(values['tiles-mb']),
  });

  if (values.json) {
    console.log(JSON.stringify({ recommendedPolicy: primary, unthrottled1sRaw: rawFull1s }, null, 2));
    process.exit(0);
  }

  console.log('==============================================================================');
  console.log(' V1.2 Section 2.3 & 6.3 云服务器磁盘与带宽容量实算报告');
  console.log('==============================================================================');
  console.log(
    ` 终端规模: ${primary.inputs.terminals} 台 | 实时刷新: 1 秒 WebSocket 快照 | 历史存频: 每 ${primary.inputs.saveIntervalSec} 秒 + 变化/报警即存`
  );
  console.log(
    ` 保留周期: ${primary.inputs.retentionDays} 天 | 离线底图包预算: ${primary.inputs.offlineTilesMB} MB`
  );
  console.log('------------------------------------------------------------------------------');
  console.log(
    ` [对比] 若每秒全量无脑落库 : ${primary.rows.raw1sRowsPerDay.toLocaleString()} 行/天 (${primary.rows.raw1sRowsPer30Days.toLocaleString()} 行/月) -> 需约 ${rawFull1s.storageGB.recommendedSsdGB} GB SSD`
  );
  console.log(
    ` [推荐] 按需策略实际落库   : ${primary.rows.policyRowsPerDay.toLocaleString()} 行/天 (累计保留 ${primary.rows.totalRetainedRows.toLocaleString()} 行)`
  );
  console.log(` [收益] 数据库写入与磁盘缩减: ${primary.rows.rowReductionPercent}% （实时看数走内存 1s WebSocket，互不干扰）`);
  console.log('------------------------------------------------------------------------------');
  console.log(` 历史表 + 分区索引占用     : ${primary.storageGB.telemetryAndIndexesGB} GB`);
  console.log(` 离线 GIS 瓦片静态包占用   : ${primary.storageGB.offlineTilesGB} GB`);
  console.log(` 系统 + 容器镜像 + WAL预留 : ${primary.storageGB.osDockerWalReserveGB} GB`);
  console.log(` 建议云盘起步总容量 (+25%) : ${primary.storageGB.recommendedSsdGB} GB SSD`);
  console.log(` 终端上行总流量 (200台×1s) : ${primary.network.terminalIngressKbps} kbps`);
  console.log(` 推荐云服务器规格          : ${primary.recommendedTier}`);
  console.log('==============================================================================');
}
