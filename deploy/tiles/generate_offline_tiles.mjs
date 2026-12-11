#!/usr/bin/env node
/**
 * 分散终端远程监控与无代码配置平台 (V1.2 Section 5.1 & 6.1)
 * 零外部依赖离线 GIS 瓦片生成器 (Pure Node.js v26 built-in node:zlib + node:fs)
 *
 * 生成标准 XYZ Web Mercator 真实 PNG 瓦片：
 *   deploy/tiles/{z}/{x}/{y}.png  (Zoom 0..10 覆盖华东示范区：浙北智慧水务一期 & 皖南山区泵站群)
 *   deploy/tiles/fallback.png     (越界离线坐标网格兜底瓦片)
 */

import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { fileURLToPath } from 'node:url';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);

// IEEE 802.3 CRC32 查找表（标准 PNG Chunk 校验）
const CRC_TABLE = new Uint32Array(256);
for (let n = 0; n < 256; n++) {
  let c = n;
  for (let k = 0; k < 8; k++) {
    c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  }
  CRC_TABLE[n] = c >>> 0;
}

function crc32(buf) {
  let c = 0xffffffff;
  for (let i = 0; i < buf.length; i++) {
    c = CRC_TABLE[(c ^ buf[i]) & 0xff] ^ (c >>> 8);
  }
  return (c ^ 0xffffffff) >>> 0;
}

function makePngChunk(typeStr, dataBuf) {
  const typeBuf = Buffer.from(typeStr, 'ascii');
  const lenBuf = Buffer.alloc(4);
  lenBuf.writeUInt32BE(dataBuf.length, 0);
  const crcInput = Buffer.concat([typeBuf, dataBuf]);
  const crcBuf = Buffer.alloc(4);
  crcBuf.writeUInt32BE(crc32(crcInput), 0);
  return Buffer.concat([lenBuf, typeBuf, dataBuf, crcBuf]);
}

export function encodeRgbPng(width, height, rgbPixels) {
  const signature = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth = 8
  ihdr[9] = 2; // color type = 2 (Truecolor RGB)
  ihdr[10] = 0;
  ihdr[11] = 0;
  ihdr[12] = 0;

  const stride = width * 3;
  const rawScanlines = Buffer.alloc((stride + 1) * height);
  for (let y = 0; y < height; y++) {
    const rowStart = y * (stride + 1);
    rawScanlines[rowStart] = 0; // Filter type 0 (None)
    rgbPixels.copy(rawScanlines, rowStart + 1, y * stride, (y + 1) * stride);
  }

  const compressed = zlib.deflateSync(rawScanlines, { level: 6 });
  return Buffer.concat([
    signature,
    makePngChunk('IHDR', ihdr),
    makePngChunk('IDAT', compressed),
    makePngChunk('IEND', Buffer.alloc(0)),
  ]);
}

// 极简 5x7 像素字模（用于在瓦片角落标注离线层级坐标 Z/X/Y）
const FONT_5X7 = {
  '0': [0x0e, 0x11, 0x13, 0x15, 0x19, 0x11, 0x0e],
  '1': [0x04, 0x0c, 0x04, 0x04, 0x04, 0x04, 0x0e],
  '2': [0x0e, 0x11, 0x01, 0x06, 0x08, 0x10, 0x1f],
  '3': [0x1f, 0x02, 0x04, 0x06, 0x01, 0x11, 0x0e],
  '4': [0x02, 0x06, 0x0a, 0x12, 0x1f, 0x02, 0x02],
  '5': [0x1f, 0x10, 0x1e, 0x01, 0x01, 0x11, 0x0e],
  '6': [0x06, 0x08, 0x10, 0x1e, 0x11, 0x11, 0x0e],
  '7': [0x1f, 0x01, 0x02, 0x04, 0x08, 0x08, 0x08],
  '8': [0x0e, 0x11, 0x11, 0x0e, 0x11, 0x11, 0x0e],
  '9': [0x0e, 0x11, 0x11, 0x0f, 0x01, 0x02, 0x0c],
  Z: [0x1f, 0x01, 0x02, 0x04, 0x08, 0x10, 0x1f],
  O: [0x0e, 0x11, 0x11, 0x11, 0x11, 0x11, 0x0e],
  F: [0x1f, 0x10, 0x10, 0x1e, 0x10, 0x10, 0x10],
  L: [0x10, 0x10, 0x10, 0x10, 0x10, 0x10, 0x1f],
  I: [0x0e, 0x04, 0x04, 0x04, 0x04, 0x04, 0x0e],
  N: [0x11, 0x19, 0x15, 0x13, 0x11, 0x11, 0x11],
  E: [0x1f, 0x10, 0x10, 0x1e, 0x10, 0x10, 0x1f],
  '/': [0x01, 0x02, 0x02, 0x04, 0x08, 0x08, 0x10],
  '-': [0x00, 0x00, 0x00, 0x1f, 0x00, 0x00, 0x00],
  ' ': [0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00],
};

function drawText(buf, width, height, text, startX, startY, r, g, b) {
  let cursorX = startX;
  for (const ch of text) {
    const glyph = FONT_5X7[ch];
    if (glyph) {
      for (let gy = 0; gy < 7; gy++) {
        const rowBits = glyph[gy];
        for (let gx = 0; gx < 5; gx++) {
          if (rowBits & (1 << (4 - gx))) {
            const px = cursorX + gx;
            const py = startY + gy;
            if (px >= 0 && px < width && py >= 0 && py < height) {
              const idx = (py * width + px) * 3;
              buf[idx] = r;
              buf[idx + 1] = g;
              buf[idx + 2] = b;
            }
          }
        }
      }
    }
    cursorX += 6;
  }
}

// Web Mercator 经纬度 <-> 瓦片坐标换算 (WGS-84)
function lon2tileX(lon, z) {
  return Math.floor(((lon + 180) / 360) * (1 << z));
}

function lat2tileY(lat, z) {
  const rad = (lat * Math.PI) / 180;
  return Math.floor(((1 - Math.log(Math.tan(rad) + 1 / Math.cos(rad)) / Math.PI) / 2) * (1 << z));
}

function pixelToLonLat(z, tileX, tileY, px, py) {
  const n = 1 << z;
  const u = (tileX + px / 256) / n;
  const v = (tileY + py / 256) / n;
  const lon = u * 360 - 180;
  const latRad = Math.atan(Math.sinh(Math.PI * (1 - 2 * v)));
  const lat = (latRad * 180) / Math.PI;
  return { lon, lat };
}

function distToSegment(px, py, ax, ay, bx, by) {
  const l2 = (bx - ax) ** 2 + (by - ay) ** 2;
  if (l2 === 0) return Math.hypot(px - ax, py - ay);
  let t = ((px - ax) * (bx - ax) + (py - ay) * (by - ay)) / l2;
  t = Math.max(0, Math.min(1, t));
  return Math.hypot(px - (ax + t * (bx - ax)), py - (ay + t * (by - ay)));
}

// 华东示范区主要水系折线（长江、钱塘江、苕溪/太湖流域、皖南水阳江）
const RIVER_PATHS = [
  // 长江下游干流
  [
    [117.2, 30.55],
    [117.9, 31.15],
    [118.55, 31.72],
    [119.35, 32.15],
    [120.3, 31.95],
    [121.25, 31.62],
    [121.95, 31.38],
  ],
  // 钱塘江 - 富春江 - 新安江
  [
    [118.4, 29.62],
    [119.25, 29.55],
    [119.95, 29.98],
    [120.22, 30.25],
    [120.85, 30.36],
  ],
  // 东苕溪 -> 太湖（浙北智慧水务一期）
  [
    [119.65, 30.42],
    [119.98, 30.68],
    [120.1, 30.92],
    [120.14, 31.08],
  ],
  // 水阳江 / 青弋江（皖南山区泵站群）
  [
    [118.38, 30.18],
    [118.62, 30.65],
    [118.75, 30.96],
    [118.58, 31.35],
  ],
];

function classifyEastChinaTerrain(lon, lat) {
  // 1. 东海及杭州湾喇叭口海域判定
  const eastCoastLon =
    lat > 31.2
      ? 121.85 - (lat - 31.2) * 0.45
      : lat > 30.55
        ? 121.75
        : lat > 30.15
          ? 120.72 + Math.abs(lat - 30.38) * 3.8 // 杭州湾凹入
          : 121.95;
  if (lon > eastCoastLon || lon > 122.4 || lon < 73 || lat < 3 || lat > 55) {
    return { type: 'ocean', elevation: 0 };
  }

  // 2. 太湖湖面 (中心 120.20°E, 31.22°N)
  const taihuDist = Math.hypot((lon - 120.2) * 0.92, (lat - 31.22) * 1.15);
  if (taihuDist < 0.24 + 0.03 * Math.sin(lon * 28 + lat * 22)) {
    return { type: 'lake', elevation: 0 };
  }

  // 3. 主要江河水系
  for (let r = 0; r < RIVER_PATHS.length; r++) {
    const poly = RIVER_PATHS[r];
    const halfWidth = r === 0 ? 0.045 : 0.018;
    for (let i = 0; i < poly.length - 1; i++) {
      const d = distToSegment(lon, lat, poly[i][0], poly[i][1], poly[i + 1][0], poly[i + 1][1]);
      if (d < halfWidth) {
        return { type: 'river', elevation: 0 };
      }
    }
  }

  // 4. 皖南黄山-天目山脉地形高程模拟 (118.1..119.7°E, 29.8..30.8°N)
  const mtn1 = Math.exp(-(((lon - 118.85) / 0.65) ** 2 + ((lat - 30.28) / 0.48) ** 2));
  const mtn2 = Math.exp(-(((lon - 119.45) / 0.42) ** 2 + ((lat - 30.35) / 0.35) ** 2));
  const ripple = 0.5 + 0.5 * Math.sin(lon * 19.5 + Math.cos(lat * 23.1) * 2.2);
  const elevation = Math.min(1, (mtn1 * 0.75 + mtn2 * 0.55) * (0.72 + 0.28 * ripple));
  return { type: 'land', elevation };
}

function renderMapTile(z, tileX, tileY) {
  const W = 256;
  const H = 256;
  const pixels = Buffer.alloc(W * H * 3);
  const graticuleStep = z <= 3 ? 15 : z <= 5 ? 5 : z <= 7 ? 1 : z <= 9 ? 0.25 : 0.1;
  const graticuleTol = (360 / ((1 << z) * 256)) * 0.85;

  for (let py = 0; py < H; py++) {
    for (let px = 0; px < W; px++) {
      const { lon, lat } = pixelToLonLat(z, tileX, tileY, px, py);
      const terrain = classifyEastChinaTerrain(lon, lat);

      let r = 13;
      let g = 24;
      let b = 40;

      if (terrain.type === 'ocean') {
        r = 8;
        g = 22;
        b = 43;
      } else if (terrain.type === 'lake' || terrain.type === 'river') {
        r = 12;
        g = 52;
        b = 88;
      } else {
        // 陆地与等高线分层着色（深色工业大屏高对比度底图）
        const e = terrain.elevation;
        r = Math.round(15 + e * 24);
        g = Math.round(29 + e * 38);
        b = Math.round(46 + e * 26);

        // 等高线纹理
        const contourPhase = (e * 12) % 1;
        if (e > 0.14 && contourPhase < 0.07) {
          r += 10;
          g += 18;
          b += 16;
        }
      }

      // 经纬网刻度线
      const nearLonGrid = Math.abs(lon - Math.round(lon / graticuleStep) * graticuleStep) < graticuleTol;
      const nearLatGrid = Math.abs(lat - Math.round(lat / graticuleStep) * graticuleStep) < graticuleTol;
      if (nearLonGrid || nearLatGrid) {
        r = Math.min(255, r + 14);
        g = Math.min(255, g + 26);
        b = Math.min(255, b + 38);
      }

      // 瓦片边缘微细暗格线
      if (px === 0 || py === 0) {
        r = Math.min(255, r + 9);
        g = Math.min(255, g + 16);
        b = Math.min(255, b + 26);
      }

      const idx = (py * W + px) * 3;
      pixels[idx] = r;
      pixels[idx + 1] = g;
      pixels[idx + 2] = b;
    }
  }

  drawText(pixels, W, H, `Z${z}/${tileX}/${tileY}`, 6, 6, 48, 96, 138);
  return encodeRgbPng(W, H, pixels);
}

function renderFallbackTile() {
  const W = 256;
  const H = 256;
  const pixels = Buffer.alloc(W * H * 3);
  for (let py = 0; py < H; py++) {
    for (let px = 0; px < W; px++) {
      let r = 11;
      let g = 20;
      let b = 34;
      if (px % 32 === 0 || py % 32 === 0) {
        r = 18;
        g = 34;
        b = 56;
      }
      if (px % 128 === 0 || py % 128 === 0) {
        r = 25;
        g = 49;
        b = 78;
      }
      const idx = (py * W + px) * 3;
      pixels[idx] = r;
      pixels[idx + 1] = g;
      pixels[idx + 2] = b;
    }
  }
  drawText(pixels, W, H, 'OFFLINE', 8, 8, 46, 86, 122);
  return encodeRgbPng(W, H, pixels);
}

export function generateOfflineTilePyramid(outDir = __dirname) {
  // 华东示范区域边界（覆盖浙北湖州/杭州/太湖 + 皖南宣城/黄山及周边缓冲带）
  const BBOX = {
    minLon: 117.6,
    maxLon: 121.8,
    minLat: 29.2,
    maxLat: 31.9,
  };

  fs.mkdirSync(outDir, { recursive: true });
  const fallbackBuf = renderFallbackTile();
  fs.writeFileSync(path.join(outDir, 'fallback.png'), fallbackBuf);

  let totalTiles = 1;
  let totalBytes = fallbackBuf.length;
  const perZoomCounts = {};

  for (let z = 0; z <= 10; z++) {
    let xMin;
    let xMax;
    let yMin;
    let yMax;
    const maxIdx = (1 << z) - 1;

    if (z <= 2) {
      // Zoom 0..2 全量全球概览瓦片 (1 + 4 + 16 = 21 张)
      xMin = 0;
      xMax = maxIdx;
      yMin = 0;
      yMax = maxIdx;
    } else {
      const pad = z <= 5 ? 1 : 1;
      xMin = Math.max(0, lon2tileX(BBOX.minLon, z) - pad);
      xMax = Math.min(maxIdx, lon2tileX(BBOX.maxLon, z) + pad);
      // Web Mercator Y 轴北小南大
      yMin = Math.max(0, lat2tileY(BBOX.maxLat, z) - pad);
      yMax = Math.min(maxIdx, lat2tileY(BBOX.minLat, z) + pad);
    }

    let zCount = 0;
    for (let x = xMin; x <= xMax; x++) {
      const xDir = path.join(outDir, String(z), String(x));
      fs.mkdirSync(xDir, { recursive: true });
      for (let y = yMin; y <= yMax; y++) {
        const png = renderMapTile(z, x, y);
        fs.writeFileSync(path.join(xDir, `${y}.png`), png);
        totalTiles++;
        zCount++;
        totalBytes += png.length;
      }
    }
    perZoomCounts[z] = zCount;
  }

  const metadata = {
    scheme: 'xyz',
    format: 'png',
    tileSize: 256,
    crs: 'EPSG:3857 / WGS-84 aligned',
    minZoom: 0,
    maxZoom: 10,
    center: [119.92, 30.65],
    bounds: [BBOX.minLon, BBOX.minLat, BBOX.maxLon, BBOX.maxLat],
    fallbackTile: '/tiles/fallback.png',
    totalTiles,
    totalBytes,
    perZoomCounts,
    generatedAt: new Date().toISOString(),
  };
  fs.writeFileSync(path.join(outDir, 'metadata.json'), JSON.stringify(metadata, null, 2));
  return metadata;
}

const isMain =
  process.argv[1] && path.resolve(process.argv[1]) === path.resolve(__filename);

if (isMain) {
  const t0 = performance.now();
  const meta = generateOfflineTilePyramid(__dirname);
  const elapsedMs = (performance.now() - t0).toFixed(1);
  console.log(
    `[OFFLINE-TILES] Generated ${meta.totalTiles} valid PNG tiles (z=0..10 + fallback.png, ${(meta.totalBytes / 1024).toFixed(1)} KB) in ${elapsedMs} ms`
  );
  console.log(`[OFFLINE-TILES] Zoom distribution:`, JSON.stringify(meta.perZoomCounts));
}
