<template>
  <div class="gis-bigscreen">
    <!-- Top Big-Screen HUD Bar -->
    <section class="gis-hud-bar panel">
      <div class="hud-kpi-group">
        <div class="hud-metric">
          <span class="hud-label">纳管在线率</span>
          <strong class="hud-value text-emerald mono">{{ stats.onlineRate }}%</strong>
          <small class="mono">({{ stats.online }}/{{ stats.total }})</small>
        </div>
        <div class="hud-divider"></div>
        <div class="hud-metric">
          <span class="hud-label">当前活动告警</span>
          <strong class="hud-value text-crimson mono">{{ stats.alarm }}</strong>
          <small>台</small>
        </div>
        <div class="hud-divider"></div>
        <div class="hud-metric">
          <span class="hud-label">离线失联</span>
          <strong class="hud-value text-slate mono">{{ stats.offline }}</strong>
          <small>台</small>
        </div>
      </div>

      <!-- Project & Status Filters -->
      <div class="hud-filters">
        <select class="select hud-select" v-model="projectFilter">
          <option value="">全部可见项目 ({{ visibleProjects.length }})</option>
          <option v-for="p in visibleProjects" :key="p.id" :value="String(p.id)">
            {{ p.name }}
          </option>
        </select>

        <div class="status-filter-pills">
          <button
            v-for="sf in statusFilterOpts"
            :key="sf.key"
            type="button"
            class="btn btn-xs"
            :class="{ 'btn-primary': statusFilter === sf.key }"
            @click="statusFilter = sf.key"
          >
            <span v-if="sf.dot" class="legend-dot" :class="sf.dot"></span>
            <span>{{ sf.label }} ({{ sf.count }})</span>
          </button>
        </div>
      </div>

      <!-- Coordinate Alignment & Offline Tile Engine Identification -->
      <div class="hud-coord-badges">
        <span class="badge badge-online" title="所有终端上报 float_deg / ddmm / GCJ-02 坐标已在网关入库前统一对齐为 WGS-84">
          ⊕ WGS-84 坐标系已对齐
        </span>
        <span class="badge badge-info" title="优先加载本地磁盘离线瓦片 /tiles/{z}/{x}/{y}.png，叠加内置矢量水系与经纬网格，零外网依赖">
          🗺 100% 离线瓦片引擎 (Z={{ zoom }})
        </span>
      </div>
    </section>

    <!-- Main Split: Interactive Offline Map Viewport + Collapsible Quick-Locate Drawer -->
    <div class="gis-main-stage">
      <!-- Offline XYZ Tile + Vector Fallback Viewport -->
      <div
        ref="viewportRef"
        class="map-viewport"
        @pointerdown="onMapPointerDown"
        @pointermove="onMapPointerMove"
        @pointerup="onMapPointerUp"
        @pointerleave="onMapPointerUp"
        @wheel.prevent="onMapWheel"
      >
        <!-- Layer 1: Local Offline XYZ Tiles (/tiles/{z}/{x}/{y}.png) -->
        <div class="xyz-tile-layer" aria-hidden="true">
          <img
            v-for="tile in visibleTiles"
            :key="tile.key"
            v-show="!failedTiles[tile.key]"
            :src="tile.url"
            alt=""
            class="xyz-tile-img"
            :style="{
              left: `${tile.left}px`,
              top: `${tile.top}px`,
              width: '256px',
              height: '256px'
            }"
            @load="onTileLoaded(tile.key)"
            @error="onTileError(tile.key)"
          />
        </div>

        <!-- Layer 2: High-Contrast Offline Coordinate Grid & Hydrographic Contour SVG Fallback -->
        <svg
          :viewBox="`0 0 ${viewSize.w} ${viewSize.h}`"
          class="vector-fallback-svg"
          :class="{ 'has-raster-tiles': loadedTileCount > 0 }"
          aria-hidden="true"
        >
          <!-- Longitude / Latitude Graticule Lines -->
          <g class="graticule-group">
            <g v-for="mer in graticuleMeridians" :key="`lon-${mer.lon}`">
              <line
                :x1="mer.x"
                y1="0"
                :x2="mer.x"
                :y2="viewSize.h"
                stroke="rgba(56, 189, 248, 0.17)"
                stroke-dasharray="4 4"
              />
              <text :x="mer.x + 4" y="16" fill="rgba(148, 163, 184, 0.72)" font-size="10.5" class="mono">
                {{ mer.lon.toFixed(1) }}°E
              </text>
            </g>
            <g v-for="par in graticuleParallels" :key="`lat-${par.lat}`">
              <line
                x1="0"
                :y1="par.y"
                :x2="viewSize.w"
                :y2="par.y"
                stroke="rgba(56, 189, 248, 0.17)"
                stroke-dasharray="4 4"
              />
              <text x="8" :y="par.y - 4" fill="rgba(148, 163, 184, 0.72)" font-size="10.5" class="mono">
                {{ par.lat.toFixed(1) }}°N
              </text>
            </g>
          </g>

          <!-- Offline Vector Hydrography & Elevation Contours (Yangtze / Taihu / Qiantang / Southern Anhui Hills) -->
          <g class="hydro-contours">
            <!-- Yangtze River Corridor -->
            <polyline
              :points="projectPoly(YANGTZE_RIVER_COORDS)"
              fill="none"
              stroke="rgba(14, 165, 233, 0.36)"
              stroke-width="7"
              stroke-linecap="round"
              stroke-linejoin="round"
            />
            <!-- Qiantang / Fuchun River -->
            <polyline
              :points="projectPoly(QIANTANG_RIVER_COORDS)"
              fill="none"
              stroke="rgba(56, 189, 248, 0.28)"
              stroke-width="4.5"
              stroke-linecap="round"
            />
            <!-- Taihu Lake Basin Polygon -->
            <polygon
              :points="projectPoly(TAIHU_LAKE_COORDS)"
              fill="rgba(14, 165, 233, 0.16)"
              stroke="rgba(56, 189, 248, 0.42)"
              stroke-width="1.6"
            />
            <!-- Southern Anhui Mountain Contour Loops -->
            <polygon
              :points="projectPoly(WANNAN_CONTOUR_OUTER)"
              fill="rgba(16, 185, 129, 0.05)"
              stroke="rgba(52, 211, 153, 0.22)"
              stroke-width="1.2"
              stroke-dasharray="6 4"
            />
            <polygon
              :points="projectPoly(WANNAN_CONTOUR_INNER)"
              fill="rgba(16, 185, 129, 0.06)"
              stroke="rgba(52, 211, 153, 0.28)"
              stroke-width="1.2"
            />

            <!-- Geographic Region Labels -->
            <text
              v-for="lbl in regionVectorLabels"
              :key="lbl.text"
              :x="lbl.pos.x"
              :y="lbl.pos.y"
              fill="rgba(148, 163, 184, 0.55)"
              font-size="12"
              font-weight="600"
              text-anchor="middle"
            >
              {{ lbl.text }}
            </text>
          </g>
        </svg>

        <!-- Layer 3: Plotted Terminal Markers (Up to 200+ Terminals) -->
        <div class="markers-layer">
          <button
            v-for="m in projectedMarkers"
            :key="m.terminal.deviceAddr"
            type="button"
            class="gis-marker"
            :class="[
              m.statusClass,
              { 'is-selected': popupTerminal?.deviceAddr === m.terminal.deviceAddr }
            ]"
            :style="{ left: `${m.x}px`, top: `${m.y}px` }"
            :title="`${m.terminal.name} (${m.terminal.deviceAddr}) · ${m.terminal.lon}, ${m.terminal.lat}`"
            @pointerdown.stop
            @click.stop="selectMarker(m.terminal)"
          >
            <span v-if="m.statusClass === 'marker-alarm'" class="alarm-radar-ring"></span>
            <span class="marker-core"></span>
            <span v-if="zoom >= 8 || popupTerminal?.deviceAddr === m.terminal.deviceAddr" class="marker-caption">
              {{ m.terminal.name }}
            </span>
          </button>
        </div>

        <!-- Map Zoom & Fit Floating Controls -->
        <div class="map-zoom-controls" @pointerdown.stop>
          <button type="button" class="zoom-btn" title="放大瓦片层级" @click="changeZoom(1)">+</button>
          <span class="zoom-level mono">Z{{ zoom }}</span>
          <button type="button" class="zoom-btn" title="缩小瓦片层级" @click="changeZoom(-1)">−</button>
          <button type="button" class="zoom-btn fit-btn" title="自适应聚焦全部可见终端" @click="fitVisibleTerminals">
            复位
          </button>
        </div>

        <!-- Bottom-Left Legend & Live Cursor WGS-84 Readout -->
        <div class="map-bottom-hud" @pointerdown.stop>
          <div class="legend-items">
            <span><i class="legend-dot online"></i> 在线正常</span>
            <span><i class="legend-dot alarm"></i> 触发告警</span>
            <span><i class="legend-dot offline"></i> 离线失联</span>
          </div>
          <div class="cursor-coords mono">
            光标 WGS-84: {{ cursorLonLat.lon.toFixed(5) }}°E, {{ cursorLonLat.lat.toFixed(5) }}°N
          </div>
        </div>

        <!-- Terminal Detail Inspection Popup (Anti-Blind-Control + Exact Timestamp + 1-Click Drill-Down) -->
        <aside
          v-if="popupTerminal"
          class="terminal-popup panel"
          @pointerdown.stop
          @wheel.stop
        >
          <div class="popup-head">
            <div>
              <div class="popup-title-row">
                <h3>{{ popupTerminal.name }}</h3>
                <span class="badge" :class="markerBadgeClass(popupTerminal)">
                  {{
                    popupTerminal.onlineStatus !== 'online'
                      ? '离线失联'
                      : popupTerminal.alarmActive
                        ? '触发告警'
                        : '在线运行'
                  }}
                </span>
              </div>
              <div class="popup-meta mono">
                <span>{{ popupTerminal.deviceAddr }}</span>
                <span>· {{ popupTerminal.protocolVersion }}</span>
                <span>· {{ popupTerminal.siteGroup }}</span>
              </div>
            </div>
            <button type="button" class="btn btn-xs" @click="popupTerminalAddr = ''">✕</button>
          </div>

          <!-- Offline Stale Data Warning: Never disguise cached data as live! -->
          <div v-if="popupTerminal.onlineStatus !== 'online'" class="stale-cache-warning">
            ⚠ 终端已通信失联：下方数值仅为断线前<strong>最后一次历史缓存快照</strong>，绝非当前实时值！
          </div>
          <div v-else-if="popupTerminal.alarmActive" class="active-alarm-strip">
            🚨 活动告警：{{ popupTerminal.alarmMessage || '遥测参数超阈值告警' }}
          </div>

          <!-- Exact Last Acquisition Timestamp & WGS-84 Coordinates -->
          <div class="popup-ts-box mono">
            <div>
              <span class="ts-label">最后采集时间：</span>
              <strong :class="popupTerminal.onlineStatus === 'online' ? 'text-emerald' : 'text-amber'">
                {{ formatDateTime(popupTerminal.lastSeenAt) }}
              </strong>
            </div>
            <div>
              <span class="ts-label">WGS-84 坐标：</span>
              <span>{{ popupTerminal.lon?.toFixed(6) }}°E, {{ popupTerminal.lat?.toFixed(6) }}°N</span>
              <span class="coord-mode-tag">
                ({{ popupTerminal.manualCoordOverride ? '人工校准锁定' : '报文自动定位' }})
              </span>
            </div>
          </div>

          <!-- Telemetry Metrics Grid -->
          <div class="popup-metrics-grid">
            <div class="p-metric-card">
              <span>出水温度</span>
              <strong class="mono">{{ popupTerminal.latestMetrics?.temperature ?? '-' }} <small>℃</small></strong>
            </div>
            <div class="p-metric-card">
              <span>管网压力</span>
              <strong class="mono">{{ popupTerminal.latestMetrics?.pressure ?? '-' }} <small>MPa</small></strong>
            </div>
            <div class="p-metric-card">
              <span>瞬时流量</span>
              <strong class="mono">{{ popupTerminal.latestMetrics?.flow_rate ?? '-' }} <small>m³/h</small></strong>
            </div>
            <div class="p-metric-card">
              <span>主泵状态</span>
              <strong class="mono">
                {{ popupTerminal.latestMetrics?.pump_running ? '运行中' : '已停止' }}
              </strong>
            </div>
          </div>

          <!-- Controlled Command Box with Strict Anti-Blind-Control Lock -->
          <div class="popup-control-section">
            <div class="popup-ctrl-head">
              <span>受控远程指令 ({{ popupTerminal.protocolVersion }})</span>
              <span class="badge" :class="popupReceiptBadgeClass">
                {{ popupReceiptText }}
              </span>
            </div>

            <!-- Strict Anti-Blind-Control Banner when Offline or WS Disconnected -->
            <div v-if="popupControlLock.locked" class="blind-control-lock-banner" style="margin-bottom: 8px">
              <span>⛔</span>
              <span>{{ popupControlLock.reason }}</span>
            </div>

            <div class="popup-ctrl-btns">
              <button
                type="button"
                class="btn btn-sm btn-success"
                :disabled="popupControlLock.locked || sendingPopupCmd"
                @click="sendPopupCommand(1, false)"
              >
                远程启泵
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                :disabled="popupControlLock.locked || sendingPopupCmd"
                @click="sendPopupCommand(0, false)"
              >
                远程停泵
              </button>
              <input
                type="number"
                step="0.02"
                min="0.1"
                max="1.2"
                class="input mono popup-sp-input"
                v-model.number="popupSetpoint"
                :disabled="popupControlLock.locked"
              />
              <button
                type="button"
                class="btn btn-sm btn-primary"
                :disabled="popupControlLock.locked || sendingPopupCmd"
                @click="sendPopupCommand(1, true)"
              >
                设压(MPa)
              </button>
            </div>
          </div>

          <!-- 1-Click Drill-Down Buttons to Grid / Free Canvas SCADA / Maintenance Ledger -->
          <div class="popup-drilldown-bar">
            <button
              type="button"
              class="btn btn-xs btn-primary"
              @click="drillDownToTerminal(popupTerminal.deviceAddr, 'grid')"
            >
              📈 趋势与积木页
            </button>
            <button
              type="button"
              class="btn btn-xs btn-primary"
              @click="drillDownToTerminal(popupTerminal.deviceAddr, 'canvas')"
            >
              ⚙ 工业组态画布
            </button>
            <button
              type="button"
              class="btn btn-xs"
              @click="drillDownToTerminal(popupTerminal.deviceAddr, 'nocode', { ledgerEntityTab: 'maintenance_records' })"
            >
              📋 检修关联台账
            </button>
          </div>
        </aside>
      </div>

      <!-- Right Sidebar: Terminal Quick-Locate List (Supports 200+ Terminals) -->
      <aside class="gis-roster-sidebar panel">
        <div class="roster-header">
          <strong>终端分布名录 ({{ filteredGisTerminals.length }})</strong>
          <input
            class="input roster-search"
            v-model="rosterSearch"
            placeholder="检索地址/名称/站点..."
          />
        </div>

        <div class="roster-list">
          <div
            v-for="t in filteredGisTerminals"
            :key="t.deviceAddr"
            class="roster-item"
            :class="{ active: popupTerminal?.deviceAddr === t.deviceAddr }"
            @click="focusOnTerminal(t)"
          >
            <div class="roster-item-top">
              <span class="status-dot" :class="t.onlineStatus !== 'online' ? 'offline' : t.alarmActive ? 'alarm' : 'online'"></span>
              <strong class="mono">{{ t.deviceAddr }}</strong>
              <span class="roster-name">{{ t.name }}</span>
            </div>
            <div class="roster-item-sub mono">
              <span>{{ t.pressure ?? t.latestMetrics?.pressure }} MPa</span>
              <span>{{ t.lon?.toFixed(3) }}°, {{ t.lat?.toFixed(3) }}°</span>
              <span class="badge badge-offline" style="font-size: 10px; padding: 0 5px">{{ t.siteGroup }}</span>
            </div>
          </div>
        </div>
      </aside>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted, onBeforeUnmount, watch } from 'vue';
import {
  store,
  RECEIPT_META,
  visibleProjects,
  visibleTerminals,
  globalStats,
  getControlLockState,
  dispatchTerminalCommand,
  drillDownToTerminal,
  formatDateTime
} from '../store/platformStore.js';

const stats = globalStats;

/* ---------- Vector Hydrography & Contour Reference Coordinates (WGS-84) ---------- */
const YANGTZE_RIVER_COORDS = [
  [117.55, 30.72],
  [118.12, 31.18],
  [118.52, 31.65],
  [119.15, 32.08],
  [119.92, 32.16],
  [120.72, 31.92],
  [121.45, 31.56]
];

const QIANTANG_RIVER_COORDS = [
  [118.45, 29.55],
  [119.18, 29.74],
  [119.68, 29.96],
  [120.18, 30.25],
  [120.78, 30.38],
  [121.35, 30.42]
];

const TAIHU_LAKE_COORDS = [
  [119.94, 31.38],
  [120.22, 31.49],
  [120.54, 31.32],
  [120.48, 31.02],
  [120.14, 30.94],
  [119.91, 31.12]
];

const WANNAN_CONTOUR_OUTER = [
  [117.88, 29.55],
  [119.08, 29.62],
  [119.22, 31.12],
  [118.15, 31.16]
];

const WANNAN_CONTOUR_INNER = [
  [118.16, 29.74],
  [118.88, 29.81],
  [118.96, 30.98],
  [118.31, 30.96]
];

const REGION_ANCHORS = [
  { text: '太湖流域平原水网区 (SITE_GROUP_A)', lon: 120.32, lat: 31.18 },
  { text: '杭嘉湖梯级供水走廊', lon: 120.48, lat: 30.58 },
  { text: '皖南山地高扬程泵站群 (SITE_GROUP_B)', lon: 118.58, lat: 30.42 },
  { text: '长江干流航道', lon: 118.85, lat: 31.82 }
];

/* ---------- Map Viewport & Web Mercator Projection State ---------- */
const viewportRef = ref(null);
const viewSize = reactive({ w: 1080, h: 620 });
const zoom = ref(8);
const centerLon = ref(119.55);
const centerLat = ref(30.55);

const isPanning = ref(false);
const panStart = reactive({ x: 0, y: 0, lon: 119.55, lat: 30.55 });
const cursorLonLat = reactive({ lon: 119.55, lat: 30.55 });

const failedTiles = reactive({});
const loadedTiles = reactive({});

const projectFilter = ref('');
const statusFilter = ref('all');
const rosterSearch = ref('');
const popupTerminalAddr = ref(store.selectedTerminalAddr || '0x0101');
const popupSetpoint = ref(0.46);
const sendingPopupCmd = ref(false);

/* Web Mercator Math (256px XYZ Slippy Tiles) */
function lonToWorldPx(lon, z) {
  const scale = 256 * Math.pow(2, z);
  return ((lon + 180) / 360) * scale;
}

function latToWorldPx(lat, z) {
  const clamped = Math.max(-85.05, Math.min(85.05, lat));
  const rad = (clamped * Math.PI) / 180;
  const scale = 256 * Math.pow(2, z);
  return ((1 - Math.log(Math.tan(rad) + 1 / Math.cos(rad)) / Math.PI) / 2) * scale;
}

function worldPxToLon(px, z) {
  const scale = 256 * Math.pow(2, z);
  return (px / scale) * 360 - 180;
}

function worldPxToLat(py, z) {
  const scale = 256 * Math.pow(2, z);
  const n = Math.PI - (2 * Math.PI * py) / scale;
  return (180 / Math.PI) * Math.atan(0.5 * (Math.exp(n) - Math.exp(-n)));
}

function projectLonLatToScreen(lon, lat) {
  const cx = lonToWorldPx(centerLon.value, zoom.value);
  const cy = latToWorldPx(centerLat.value, zoom.value);
  const wx = lonToWorldPx(lon, zoom.value);
  const wy = latToWorldPx(lat, zoom.value);
  return {
    x: viewSize.w / 2 + (wx - cx),
    y: viewSize.h / 2 + (wy - cy)
  };
}

function projectPoly(coords) {
  return coords
    .map(([lon, lat]) => {
      const p = projectLonLatToScreen(lon, lat);
      return `${p.x.toFixed(1)},${p.y.toFixed(1)}`;
    })
    .join(' ');
}

/* Visible Offline XYZ Tiles (/tiles/{z}/{x}/{y}.png) */
const visibleTiles = computed(() => {
  const z = zoom.value;
  const maxTile = Math.pow(2, z);
  const cx = lonToWorldPx(centerLon.value, z);
  const cy = latToWorldPx(centerLat.value, z);
  const leftWorld = cx - viewSize.w / 2;
  const topWorld = cy - viewSize.h / 2;

  const minTx = Math.floor(leftWorld / 256);
  const maxTx = Math.floor((leftWorld + viewSize.w) / 256);
  const minTy = Math.max(0, Math.floor(topWorld / 256));
  const maxTy = Math.min(maxTile - 1, Math.floor((topWorld + viewSize.h) / 256));

  const tiles = [];
  for (let tx = minTx; tx <= maxTx; tx++) {
    const wrappedX = ((tx % maxTile) + maxTile) % maxTile;
    for (let ty = minTy; ty <= maxTy; ty++) {
      const key = `${z}/${wrappedX}/${ty}`;
      tiles.push({
        key,
        url: `/tiles/${z}/${wrappedX}/${ty}.png`,
        left: Math.round(tx * 256 - leftWorld),
        top: Math.round(ty * 256 - topWorld)
      });
    }
  }
  return tiles;
});

const loadedTileCount = computed(() => Object.keys(loadedTiles).length);

function onTileLoaded(key) {
  loadedTiles[key] = true;
}
function onTileError(key) {
  failedTiles[key] = true;
}

/* Graticule Grid Lines */
const graticuleMeridians = computed(() => {
  const step = zoom.value >= 10 ? 0.2 : zoom.value >= 8 ? 0.5 : 1.0;
  const leftLon = worldPxToLon(lonToWorldPx(centerLon.value, zoom.value) - viewSize.w / 2, zoom.value);
  const rightLon = worldPxToLon(lonToWorldPx(centerLon.value, zoom.value) + viewSize.w / 2, zoom.value);
  const start = Math.floor(leftLon / step) * step;
  const arr = [];
  for (let lon = start; lon <= rightLon + step; lon += step) {
    const p = projectLonLatToScreen(lon, centerLat.value);
    arr.push({ lon: Number(lon.toFixed(2)), x: p.x });
  }
  return arr;
});

const graticuleParallels = computed(() => {
  const step = zoom.value >= 10 ? 0.2 : zoom.value >= 8 ? 0.5 : 1.0;
  const topLat = worldPxToLat(latToWorldPx(centerLat.value, zoom.value) - viewSize.h / 2, zoom.value);
  const botLat = worldPxToLat(latToWorldPx(centerLat.value, zoom.value) + viewSize.h / 2, zoom.value);
  const start = Math.floor(botLat / step) * step;
  const arr = [];
  for (let lat = start; lat <= topLat + step; lat += step) {
    const p = projectLonLatToScreen(centerLon.value, lat);
    arr.push({ lat: Number(lat.toFixed(2)), y: p.y });
  }
  return arr;
});

const regionVectorLabels = computed(() => {
  return REGION_ANCHORS.map((r) => ({
    text: r.text,
    pos: projectLonLatToScreen(r.lon, r.lat)
  }));
});

/* Filtered Terminals & Projected Markers (Supports 200+ Terminals) */
const statusFilterOpts = computed(() => [
  { key: 'all', label: '全部', dot: '', count: stats.value.total },
  { key: 'online', label: '在线', dot: 'online', count: stats.value.online },
  { key: 'alarm', label: '告警', dot: 'alarm', count: stats.value.alarm },
  { key: 'offline', label: '离线', dot: 'offline', count: stats.value.offline }
]);

const filteredGisTerminals = computed(() => {
  const kw = rosterSearch.value.trim().toLowerCase();
  return visibleTerminals.value.filter((t) => {
    if (projectFilter.value && String(t.projectId) !== projectFilter.value) return false;
    if (statusFilter.value === 'online' && t.onlineStatus !== 'online') return false;
    if (statusFilter.value === 'offline' && t.onlineStatus === 'online') return false;
    if (statusFilter.value === 'alarm' && !t.alarmActive) return false;
    if (kw) {
      const match =
        t.deviceAddr.toLowerCase().includes(kw) ||
        t.name.toLowerCase().includes(kw) ||
        String(t.siteGroup).toLowerCase().includes(kw);
      if (!match) return false;
    }
    return true;
  });
});

const projectedMarkers = computed(() => {
  return filteredGisTerminals.value
    .slice(0, 220)
    .map((t) => {
      const pos = projectLonLatToScreen(Number(t.lon || 120.15), Number(t.lat || 30.27));
      const statusClass =
        t.onlineStatus !== 'online'
          ? 'marker-offline'
          : t.alarmActive
            ? 'marker-alarm'
            : 'marker-online';
      return {
        terminal: t,
        x: pos.x,
        y: pos.y,
        statusClass,
        inBounds: pos.x >= -30 && pos.x <= viewSize.w + 30 && pos.y >= -30 && pos.y <= viewSize.h + 30
      };
    })
    .filter((m) => m.inBounds);
});

/* Active Terminal Detail Popup & Anti-Blind-Control */
const popupTerminal = computed(() => {
  if (!popupTerminalAddr.value) return null;
  return visibleTerminals.value.find((t) => t.deviceAddr === popupTerminalAddr.value) || null;
});

const popupControlLock = computed(() => getControlLockState(popupTerminal.value));

const popupReceiptObj = computed(() => {
  const addr = popupTerminal.value?.deviceAddr;
  return (addr && store.latestReceiptsByDevice[addr]) || null;
});

const popupReceiptText = computed(() => {
  if (popupControlLock.value.locked) return '离线禁控';
  if (!popupReceiptObj.value) return '待发令';
  const r = popupReceiptObj.value;
  return `${RECEIPT_META[r.receiptStatus]?.label || r.receiptLabel}${r.seqId ? ` (#${r.seqId})` : ''}`;
});

const popupReceiptBadgeClass = computed(() => {
  if (popupControlLock.value.locked) return 'badge-offline';
  if (!popupReceiptObj.value) return 'badge-offline';
  return RECEIPT_META[popupReceiptObj.value.receiptStatus]?.badgeClass || 'badge-info';
});

function markerBadgeClass(t) {
  if (!t || t.onlineStatus !== 'online') return 'badge-offline';
  if (t.alarmActive) return 'badge-alarm';
  return 'badge-online';
}

/* ---------- Map Interaction Handlers ---------- */
function onMapPointerDown(evt) {
  isPanning.value = true;
  panStart.x = evt.clientX;
  panStart.y = evt.clientY;
  panStart.lon = centerLon.value;
  panStart.lat = centerLat.value;
}

function onMapPointerMove(evt) {
  if (viewportRef.value) {
    const rect = viewportRef.value.getBoundingClientRect();
    const mx = evt.clientX - rect.left;
    const my = evt.clientY - rect.top;
    const cx = lonToWorldPx(centerLon.value, zoom.value);
    const cy = latToWorldPx(centerLat.value, zoom.value);
    cursorLonLat.lon = worldPxToLon(cx + (mx - viewSize.w / 2), zoom.value);
    cursorLonLat.lat = worldPxToLat(cy + (my - viewSize.h / 2), zoom.value);
  }

  if (!isPanning.value) return;
  const dx = evt.clientX - panStart.x;
  const dy = evt.clientY - panStart.y;
  const startWx = lonToWorldPx(panStart.lon, zoom.value);
  const startWy = latToWorldPx(panStart.lat, zoom.value);
  centerLon.value = worldPxToLon(startWx - dx, zoom.value);
  centerLat.value = Math.max(-75, Math.min(75, worldPxToLat(startWy - dy, zoom.value)));
}

function onMapPointerUp() {
  isPanning.value = false;
}

function onMapWheel(evt) {
  const delta = evt.deltaY < 0 ? 1 : -1;
  changeZoom(delta);
}

function changeZoom(delta) {
  zoom.value = Math.max(5, Math.min(12, zoom.value + delta));
}

function fitVisibleTerminals() {
  const list = filteredGisTerminals.value;
  if (list.length === 0) return;
  const lons = list.map((t) => Number(t.lon)).filter((n) => Number.isFinite(n));
  const lats = list.map((t) => Number(t.lat)).filter((n) => Number.isFinite(n));
  if (lons.length === 0 || lats.length === 0) return;
  const minLon = Math.min(...lons);
  const maxLon = Math.max(...lons);
  const minLat = Math.min(...lats);
  const maxLat = Math.max(...lats);
  centerLon.value = (minLon + maxLon) / 2;
  centerLat.value = (minLat + maxLat) / 2;
  const span = Math.max(maxLon - minLon, maxLat - minLat);
  if (span < 0.35) zoom.value = 10;
  else if (span < 1.1) zoom.value = 9;
  else if (span < 3.0) zoom.value = 8;
  else zoom.value = 7;
}

function selectMarker(terminal) {
  popupTerminalAddr.value = terminal.deviceAddr;
  store.selectedTerminalAddr = terminal.deviceAddr;
}

function focusOnTerminal(terminal) {
  popupTerminalAddr.value = terminal.deviceAddr;
  store.selectedTerminalAddr = terminal.deviceAddr;
  if (Number.isFinite(terminal.lon) && Number.isFinite(terminal.lat)) {
    centerLon.value = terminal.lon;
    centerLat.value = terminal.lat;
    if (zoom.value < 9) zoom.value = 9;
  }
}

async function sendPopupCommand(pumpSwitch, withSetpoint = false) {
  if (!popupTerminal.value) return;
  sendingPopupCmd.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: popupTerminal.value,
      actionLabel: withSetpoint
        ? `GIS大屏设压 ${popupSetpoint.value} MPa`
        : pumpSwitch
          ? 'GIS大屏远程启泵'
          : 'GIS大屏远程停泵',
      cmdHex: popupTerminal.value.protocolVersion === '10+4N' ? '0102' : '0101',
      pumpSwitch,
      targetPressure: popupSetpoint.value
    });
  } finally {
    sendingPopupCmd.value = false;
  }
}

/* Auto-fit map when switching account (proving site-group isolation visually on GIS map!) */
watch(
  () => store.currentAccount,
  () => {
    fitVisibleTerminals();
    if (visibleTerminals.value.length > 0) {
      popupTerminalAddr.value = visibleTerminals.value[0].deviceAddr;
    }
  }
);

let resizeObs = null;
function measureViewport() {
  if (!viewportRef.value) return;
  const rect = viewportRef.value.getBoundingClientRect();
  if (rect.width > 100) viewSize.w = Math.round(rect.width);
  if (rect.height > 100) viewSize.h = Math.round(rect.height);
}

onMounted(() => {
  measureViewport();
  fitVisibleTerminals();
  if (typeof ResizeObserver !== 'undefined' && viewportRef.value) {
    resizeObs = new ResizeObserver(measureViewport);
    resizeObs.observe(viewportRef.value);
  }
});

onBeforeUnmount(() => {
  if (resizeObs) resizeObs.disconnect();
});
</script>

<style scoped>
.gis-bigscreen {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

/* Top HUD */
.gis-hud-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  padding: 10px 16px;
  flex-wrap: wrap;
}

.hud-kpi-group {
  display: flex;
  align-items: center;
  gap: 14px;
}

.hud-metric {
  display: flex;
  align-items: baseline;
  gap: 6px;
}

.hud-label {
  font-size: 12px;
  color: var(--text-secondary);
}

.hud-value {
  font-size: 21px;
  font-weight: 800;
}

.hud-divider {
  width: 1px;
  height: 22px;
  background: var(--border-subtle);
}

.text-emerald {
  color: #34d399;
}
.text-crimson {
  color: #f87171;
}
.text-slate {
  color: #cbd5e1;
}
.text-amber {
  color: #fbbf24;
}

.hud-filters {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.hud-select {
  width: auto;
  min-width: 175px;
  padding: 5px 10px;
  font-size: 12.5px;
}

.status-filter-pills {
  display: flex;
  gap: 5px;
  flex-wrap: wrap;
}

.hud-coord-badges {
  display: flex;
  align-items: center;
  gap: 7px;
  flex-wrap: wrap;
}

/* Main GIS Stage */
.gis-main-stage {
  display: grid;
  grid-template-columns: 1fr 295px;
  gap: 12px;
  align-items: stretch;
}

.map-viewport {
  position: relative;
  height: calc(100vh - 190px);
  min-height: 540px;
  background: radial-gradient(circle at 50% 45%, #0c1a30 0%, #050b14 100%);
  border: 1px solid rgba(56, 189, 248, 0.32);
  border-radius: var(--radius-md);
  overflow: hidden;
  cursor: grab;
  user-select: none;
  box-shadow: var(--shadow-panel);
}

.map-viewport:active {
  cursor: grabbing;
}

.xyz-tile-layer {
  position: absolute;
  inset: 0;
  pointer-events: none;
  z-index: 1;
}

.xyz-tile-img {
  position: absolute;
  display: block;
  opacity: 0.88;
  filter: contrast(1.04) saturate(1.05);
}

.vector-fallback-svg {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 2;
}

.vector-fallback-svg.has-raster-tiles .hydro-contours {
  opacity: 0.5;
}

/* Markers Layer */
.markers-layer {
  position: absolute;
  inset: 0;
  z-index: 5;
  pointer-events: none;
}

.gis-marker {
  position: absolute;
  transform: translate(-50%, -50%);
  pointer-events: auto;
  background: transparent;
  border: none;
  cursor: pointer;
  padding: 4px;
  display: inline-flex;
  flex-direction: column;
  align-items: center;
}

.marker-core {
  width: 14px;
  height: 14px;
  border-radius: 50%;
  border: 2px solid #ffffff;
  transition: transform 0.15s ease;
}

.gis-marker:hover .marker-core,
.gis-marker.is-selected .marker-core {
  transform: scale(1.45);
}

.marker-online .marker-core {
  background: #10b981;
  box-shadow: 0 0 12px #10b981;
}

.marker-offline .marker-core {
  background: #64748b;
  border-color: #cbd5e1;
  box-shadow: none;
}

.marker-alarm .marker-core {
  background: #ef4444;
  box-shadow: 0 0 14px #ef4444;
}

.alarm-radar-ring {
  position: absolute;
  top: 2px;
  width: 18px;
  height: 18px;
  border-radius: 50%;
  border: 2px solid #ef4444;
  animation: radarExpand 1.4s infinite ease-out;
  pointer-events: none;
}

@keyframes radarExpand {
  0% {
    transform: scale(0.8);
    opacity: 0.95;
  }
  100% {
    transform: scale(2.6);
    opacity: 0;
  }
}

.marker-caption {
  margin-top: 3px;
  padding: 1px 6px;
  border-radius: 4px;
  background: rgba(6, 11, 20, 0.86);
  border: 1px solid rgba(148, 163, 184, 0.28);
  color: #e2e8f0;
  font-size: 10.5px;
  white-space: nowrap;
  pointer-events: none;
}

.gis-marker.is-selected .marker-caption {
  border-color: #38bdf8;
  color: #7dd3fc;
  font-weight: 700;
}

/* Zoom Controls */
.map-zoom-controls {
  position: absolute;
  top: 14px;
  left: 14px;
  z-index: 12;
  display: flex;
  flex-direction: column;
  gap: 5px;
  background: rgba(11, 18, 32, 0.9);
  border: 1px solid var(--border-subtle);
  padding: 6px;
  border-radius: 8px;
}

.zoom-btn {
  width: 32px;
  height: 30px;
  border-radius: 5px;
  border: 1px solid var(--border-subtle);
  background: var(--bg-panel-alt);
  color: #f8fafc;
  font-size: 15px;
  font-weight: 700;
  cursor: pointer;
}

.zoom-btn:hover {
  border-color: #38bdf8;
  color: #38bdf8;
}

.fit-btn {
  font-size: 11px;
}

.zoom-level {
  text-align: center;
  font-size: 11px;
  color: #7dd3fc;
}

/* Bottom Legend & Coordinates */
.map-bottom-hud {
  position: absolute;
  left: 14px;
  bottom: 12px;
  z-index: 12;
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 6px 12px;
  border-radius: 999px;
  background: rgba(8, 14, 26, 0.9);
  border: 1px solid var(--border-subtle);
  font-size: 11.5px;
  flex-wrap: wrap;
}

.legend-items {
  display: flex;
  align-items: center;
  gap: 12px;
}

.legend-dot {
  display: inline-block;
  width: 9px;
  height: 9px;
  border-radius: 50%;
  margin-right: 4px;
}
.legend-dot.online {
  background: #10b981;
}
.legend-dot.alarm {
  background: #ef4444;
}
.legend-dot.offline {
  background: #64748b;
}

.cursor-coords {
  color: #94a3b8;
}

/* Terminal Detail Inspection Popup */
.terminal-popup {
  position: absolute;
  top: 14px;
  right: 14px;
  width: 375px;
  max-width: calc(100% - 28px);
  z-index: 20;
  background: rgba(11, 19, 35, 0.96);
  border: 1px solid rgba(56, 189, 248, 0.48);
  backdrop-filter: blur(10px);
}

.popup-head {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: 8px;
  margin-bottom: 10px;
}

.popup-title-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.popup-title-row h3 {
  margin: 0;
  font-size: 15px;
  color: #f8fafc;
}

.popup-meta {
  font-size: 11.5px;
  color: var(--text-secondary);
  margin-top: 2px;
  display: flex;
  gap: 6px;
}

.stale-cache-warning {
  padding: 7px 10px;
  margin-bottom: 8px;
  border-radius: 6px;
  background: rgba(120, 53, 15, 0.38);
  border: 1px solid rgba(245, 158, 11, 0.55);
  color: #fde68a;
  font-size: 11.5px;
}

.active-alarm-strip {
  padding: 7px 10px;
  margin-bottom: 8px;
  border-radius: 6px;
  background: rgba(127, 29, 29, 0.45);
  border: 1px solid rgba(239, 68, 68, 0.6);
  color: #fecaca;
  font-size: 12px;
  font-weight: 600;
}

.popup-ts-box {
  padding: 8px 10px;
  border-radius: 6px;
  background: rgba(6, 11, 20, 0.8);
  border: 1px solid var(--border-subtle);
  font-size: 11.5px;
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin-bottom: 10px;
}

.ts-label {
  color: var(--text-secondary);
}

.coord-mode-tag {
  color: #7dd3fc;
  margin-left: 4px;
}

.popup-metrics-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
  margin-bottom: 10px;
}

.p-metric-card {
  padding: 7px 10px;
  border-radius: 6px;
  background: rgba(22, 34, 56, 0.72);
  border: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
}

.p-metric-card span {
  font-size: 11px;
  color: var(--text-secondary);
}

.p-metric-card strong {
  font-size: 16px;
  color: #38bdf8;
}

.p-metric-card small {
  font-size: 11px;
  color: #94a3b8;
  font-weight: 400;
}

.popup-control-section {
  padding: 9px 10px;
  border-radius: 6px;
  background: rgba(6, 11, 20, 0.75);
  border: 1px solid var(--border-subtle);
  margin-bottom: 10px;
}

.popup-ctrl-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 12px;
  font-weight: 600;
  margin-bottom: 8px;
}

.popup-ctrl-btns {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.popup-sp-input {
  width: 68px;
  padding: 4px 6px;
  font-size: 12px;
}

.popup-drilldown-bar {
  display: flex;
  gap: 6px;
  flex-wrap: wrap;
}

.popup-drilldown-bar .btn {
  flex: 1;
}

/* Right Terminal Roster Sidebar */
.gis-roster-sidebar {
  display: flex;
  flex-direction: column;
  height: calc(100vh - 190px);
  min-height: 540px;
  padding: 12px;
}

.roster-header {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 10px;
}

.roster-search {
  padding: 6px 9px;
  font-size: 12px;
}

.roster-list {
  flex: 1;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.roster-item {
  padding: 8px 10px;
  border-radius: 6px;
  background: rgba(9, 16, 29, 0.75);
  border: 1px solid var(--border-subtle);
  cursor: pointer;
  transition: border-color 0.14s ease;
}

.roster-item:hover {
  border-color: rgba(56, 189, 248, 0.42);
}

.roster-item.active {
  border-color: #38bdf8;
  background: rgba(56, 189, 248, 0.12);
}

.roster-item-top {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
}

.roster-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.roster-item-sub {
  margin-top: 4px;
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 11px;
  color: var(--text-secondary);
}

@media (max-width: 1100px) {
  .gis-main-stage {
    grid-template-columns: 1fr;
  }
  .gis-roster-sidebar {
    height: 300px;
    min-height: 260px;
  }
}

@media (max-width: 768px) {
  .map-viewport {
    height: 500px;
    min-height: 460px;
  }
  .terminal-popup {
    top: auto;
    bottom: 8px;
    right: 8px;
    left: 8px;
    width: auto;
    max-height: 75%;
    overflow-y: auto;
  }
}
</style>
