<template>
  <div class="gis-page">
    <!-- Clean Map Filter Toolbar -->
    <section class="card gis-filter-bar">
      <div class="filter-left">
        <select class="select project-select" v-model="projectFilter" aria-label="按项目筛选地图设备">
          <option value="">全部项目（共 {{ visibleProjects.length }} 个）</option>
          <option v-for="p in visibleProjects" :key="p.id" :value="String(p.id)">
            {{ p.name }}
          </option>
        </select>

        <div class="status-pills">
          <button
            v-for="sf in statusFilterOpts"
            :key="sf.key"
            type="button"
            class="pill-btn"
            :class="{ active: statusFilter === sf.key }"
            @click="statusFilter = sf.key"
          >
            <span v-if="sf.dot" class="legend-dot" :class="sf.dot"></span>
            <span>{{ sf.label }} ({{ sf.count }})</span>
          </button>
        </div>
      </div>

      <div class="filter-right">
        <input
          class="input map-search-input"
          v-model="rosterSearch"
          placeholder="查找设备名称或编号..."
          aria-label="查找设备"
        />
        <span class="badge badge-online">本地离线地图已就绪</span>
      </div>
    </section>

    <!-- Main Full-Height Map Card + Compact Device List -->
    <div class="gis-main-grid">
      <div
        ref="viewportRef"
        class="map-viewport card"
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

        <!-- Layer 2: Clean Light Vector River/Lake & Coordinate Fallback Layer -->
        <svg
          :viewBox="`0 0 ${viewSize.w} ${viewSize.h}`"
          class="vector-fallback-svg"
          :class="{ 'has-raster-tiles': loadedTileCount > 0 }"
          aria-hidden="true"
        >
          <g class="graticule-group">
            <g v-for="mer in graticuleMeridians" :key="`lon-${mer.lon}`">
              <line
                :x1="mer.x"
                y1="0"
                :x2="mer.x"
                :y2="viewSize.h"
                stroke="rgba(100, 116, 139, 0.16)"
                stroke-dasharray="4 4"
              />
              <text :x="mer.x + 5" y="18" fill="#64748B" font-size="11">
                东经 {{ mer.lon.toFixed(1) }}°
              </text>
            </g>
            <g v-for="par in graticuleParallels" :key="`lat-${par.lat}`">
              <line
                x1="0"
                :y1="par.y"
                :x2="viewSize.w"
                :y2="par.y"
                stroke="rgba(100, 116, 139, 0.16)"
                stroke-dasharray="4 4"
              />
              <text x="10" :y="par.y - 5" fill="#64748B" font-size="11">
                北纬 {{ par.lat.toFixed(1) }}°
              </text>
            </g>
          </g>

          <g class="hydro-contours">
            <polyline
              :points="projectPoly(YANGTZE_RIVER_COORDS)"
              fill="none"
              stroke="rgba(59, 130, 246, 0.32)"
              stroke-width="8"
              stroke-linecap="round"
              stroke-linejoin="round"
            />
            <polyline
              :points="projectPoly(QIANTANG_RIVER_COORDS)"
              fill="none"
              stroke="rgba(59, 130, 246, 0.25)"
              stroke-width="5"
              stroke-linecap="round"
            />
            <polygon
              :points="projectPoly(TAIHU_LAKE_COORDS)"
              fill="rgba(96, 165, 250, 0.24)"
              stroke="rgba(37, 99, 235, 0.35)"
              stroke-width="1.5"
            />
            <polygon
              :points="projectPoly(WANNAN_CONTOUR_OUTER)"
              fill="rgba(16, 185, 129, 0.07)"
              stroke="rgba(16, 185, 129, 0.24)"
              stroke-width="1.2"
              stroke-dasharray="6 4"
            />
            <text
              v-for="lbl in regionVectorLabels"
              :key="lbl.text"
              :x="lbl.pos.x"
              :y="lbl.pos.y"
              fill="#64748B"
              font-size="12.5"
              font-weight="600"
              text-anchor="middle"
            >
              {{ lbl.text }}
            </text>
          </g>
        </svg>

        <!-- Layer 3: Plotted Device Markers -->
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
            :title="`${m.terminal.name}（${m.terminal.deviceAddr}）`"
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

        <!-- Floating Zoom Controls -->
        <div class="map-zoom-controls" @pointerdown.stop>
          <button type="button" class="zoom-btn" title="放大地图" @click="changeZoom(1)">+</button>
          <button type="button" class="zoom-btn" title="缩小地图" @click="changeZoom(-1)">−</button>
          <button type="button" class="zoom-btn fit-btn" title="自动居中显示全部设备" @click="fitVisibleTerminals">
            重置视野
          </button>
        </div>

        <!-- Bottom Legend -->
        <div class="map-bottom-legend" @pointerdown.stop>
          <span><i class="legend-dot online"></i> 正常运行</span>
          <span><i class="legend-dot alarm"></i> 当前告警</span>
          <span><i class="legend-dot offline"></i> 离线失联</span>
        </div>

        <!-- Clean White Detail Card / Drawer on Marker Click -->
        <aside
          v-if="popupTerminal"
          class="terminal-detail-card"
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
                      ? '离线'
                      : popupTerminal.alarmActive
                        ? '告警'
                        : '正常'
                  }}
                </span>
              </div>
              <div class="popup-sub">
                编号 {{ popupTerminal.deviceAddr }} · {{ findSiteName(popupTerminal.siteId) }}
              </div>
            </div>
            <button type="button" class="btn btn-xs" @click="popupTerminalAddr = ''">关闭</button>
          </div>

          <!-- Offline Stale Data Warning -->
          <div v-if="popupTerminal.onlineStatus !== 'online'" class="stale-cache-notice">
            该设备当前处于离线状态，下方展示的是断线前最后一次记录，请勿视作实时数据。
          </div>
          <div v-else-if="popupTerminal.alarmActive" class="active-alarm-notice">
            告警提示：{{ popupTerminal.alarmMessage || '监测数值超出正常范围' }}
          </div>

          <!-- Readings Grid -->
          <div class="popup-metrics-grid num-tabular">
            <div class="p-metric">
              <span>出水压力</span>
              <strong>{{ popupTerminal.latestMetrics?.pressure ?? '-' }} <small>MPa</small></strong>
            </div>
            <div class="p-metric">
              <span>瞬时流量</span>
              <strong>{{ popupTerminal.latestMetrics?.flow_rate ?? '-' }} <small>m³/h</small></strong>
            </div>
            <div class="p-metric">
              <span>设备温度</span>
              <strong>{{ popupTerminal.latestMetrics?.temperature ?? '-' }} <small>℃</small></strong>
            </div>
            <div class="p-metric">
              <span>水泵状态</span>
              <strong>
                {{
                  popupTerminal.onlineStatus !== 'online'
                    ? '离线未知'
                    : popupTerminal.latestMetrics?.pump_running
                      ? '运行中'
                      : '已停机'
                }}
              </strong>
            </div>
          </div>

          <div class="popup-ts-box num-tabular">
            <div>最后上报时间：<strong>{{ formatDateTime(popupTerminal.lastSeenAt) }}</strong></div>
            <div>
              地理位置：东经 {{ popupTerminal.lon?.toFixed(4) }}°，北纬 {{ popupTerminal.lat?.toFixed(4) }}°
              <span class="coord-src">（{{ popupTerminal.manualCoordOverride ? '人工校准位置' : '设备自动定位' }}）</span>
            </div>
          </div>

          <!-- Remote Control Section with Strict Offline Lock -->
          <div class="popup-control-box">
            <div class="popup-ctrl-head">
              <strong>远程控制</strong>
              <span class="badge" :class="popupReceiptBadgeClass">{{ popupReceiptText }}</span>
            </div>

            <div v-if="popupControlLock.locked" class="blind-control-lock-banner" style="margin-bottom: 10px">
              <span>⚠</span>
              <span>{{ popupControlLock.reason }}</span>
            </div>

            <div class="popup-ctrl-btns">
              <button
                type="button"
                class="btn btn-sm btn-success"
                :disabled="popupControlLock.locked || sendingPopupCmd"
                @click="sendPopupCommand(1, false)"
              >
                启动水泵
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                :disabled="popupControlLock.locked || sendingPopupCmd"
                @click="sendPopupCommand(0, false)"
              >
                停止水泵
              </button>
              <input
                type="number"
                step="0.02"
                min="0.1"
                max="1.2"
                class="input num-tabular popup-sp-input"
                v-model.number="popupSetpoint"
                :disabled="popupControlLock.locked"
                aria-label="设定目标压力"
              />
              <button
                type="button"
                class="btn btn-sm btn-primary"
                :disabled="popupControlLock.locked || sendingPopupCmd"
                @click="sendPopupCommand(1, true)"
              >
                设压
              </button>
            </div>
          </div>

          <!-- 1-Click Jump Buttons (Plain Chinese Nav Names) -->
          <div class="popup-jump-bar">
            <button
              type="button"
              class="btn btn-xs"
              @click="drillDownToTerminal(popupTerminal.deviceAddr, 'grid')"
            >
              运行总览
            </button>
            <button
              type="button"
              class="btn btn-xs"
              @click="drillDownToTerminal(popupTerminal.deviceAddr, 'canvas')"
            >
              工艺画面
            </button>
            <button
              type="button"
              class="btn btn-xs"
              @click="drillDownToTerminal(popupTerminal.deviceAddr, 'nocode', { nocodeSubTab: 'ledger', ledgerEntityTab: 'maintenance_records' })"
            >
              数据与台账
            </button>
          </div>
        </aside>
      </div>

      <!-- Right Compact Device Directory -->
      <aside class="card gis-roster-card">
        <div class="roster-head">
          <strong>设备列表（{{ filteredGisTerminals.length }} 台）</strong>
          <span class="roster-hint">点击设备在地图中居中查看</span>
        </div>

        <div class="roster-list">
          <button
            v-for="t in filteredGisTerminals"
            :key="t.deviceAddr"
            type="button"
            class="roster-item"
            :class="{ active: popupTerminal?.deviceAddr === t.deviceAddr }"
            @click="focusOnTerminal(t)"
          >
            <div class="roster-item-top">
              <span
                class="status-dot"
                :class="t.onlineStatus !== 'online' ? 'offline' : t.alarmActive ? 'alarm' : 'online'"
              ></span>
              <span class="roster-name">{{ t.name }}</span>
            </div>
            <div class="roster-item-sub num-tabular">
              <span>{{ findSiteName(t.siteId) }}</span>
              <span>{{ t.latestMetrics?.pressure ?? '-' }} MPa</span>
            </div>
          </button>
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

const REGION_ANCHORS = [
  { text: '浙北太湖水网片区', lon: 120.32, lat: 31.18 },
  { text: '嘉兴平原供水片区', lon: 120.62, lat: 30.65 },
  { text: '皖南山地泵站片区', lon: 118.58, lat: 30.42 }
];

const viewportRef = ref(null);
const viewSize = reactive({ w: 1080, h: 620 });
const zoom = ref(8);
const centerLon = ref(119.55);
const centerLat = ref(30.55);

const isPanning = ref(false);
const panStart = reactive({ x: 0, y: 0, lon: 119.55, lat: 30.55 });

const failedTiles = reactive({});
const loadedTiles = reactive({});

const projectFilter = ref('');
const statusFilter = ref('all');
const rosterSearch = ref('');
const popupTerminalAddr = ref(store.gisOpenDetailAddr || '');
const popupSetpoint = ref(0.46);
const sendingPopupCmd = ref(false);

function findSiteName(siteId) {
  return store.sites.find((s) => Number(s.id) === Number(siteId))?.name || `站点 #${siteId}`;
}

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

const normalOnlineCount = computed(() => Math.max(0, stats.value.online - stats.value.alarm));

const statusFilterOpts = computed(() => [
  { key: 'all', label: '全部', dot: '', count: stats.value.total },
  { key: 'online', label: '正常', dot: 'online', count: normalOnlineCount.value },
  { key: 'alarm', label: '告警', dot: 'alarm', count: stats.value.alarm },
  { key: 'offline', label: '离线', dot: 'offline', count: stats.value.offline }
]);

const filteredGisTerminals = computed(() => {
  const kw = rosterSearch.value.trim().toLowerCase();
  return visibleTerminals.value.filter((t) => {
    if (projectFilter.value && String(t.projectId) !== projectFilter.value) return false;
    if (statusFilter.value === 'online' && (t.onlineStatus !== 'online' || t.alarmActive)) return false;
    if (statusFilter.value === 'offline' && t.onlineStatus === 'online') return false;
    if (statusFilter.value === 'alarm' && !(t.onlineStatus === 'online' && t.alarmActive)) return false;
    if (kw) {
      if (!t.deviceAddr.toLowerCase().includes(kw) && !t.name.toLowerCase().includes(kw)) return false;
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
  if (popupControlLock.value.locked) return '设备离线·已禁控';
  if (!popupReceiptObj.value) return '可远程操作';
  return RECEIPT_META[popupReceiptObj.value.receiptStatus]?.label || popupReceiptObj.value.receiptLabel;
});

const popupReceiptBadgeClass = computed(() => {
  if (popupControlLock.value.locked) return 'badge-offline';
  if (!popupReceiptObj.value) return 'badge-info';
  return RECEIPT_META[popupReceiptObj.value.receiptStatus]?.badgeClass || 'badge-info';
});

function markerBadgeClass(t) {
  if (!t || t.onlineStatus !== 'online') return 'badge-offline';
  if (t.alarmActive) return 'badge-alarm';
  return 'badge-online';
}

function onMapPointerDown(evt) {
  isPanning.value = true;
  panStart.x = evt.clientX;
  panStart.y = evt.clientY;
  panStart.lon = centerLon.value;
  panStart.lat = centerLat.value;
}

function onMapPointerMove(evt) {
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
  changeZoom(evt.deltaY < 0 ? 1 : -1);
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
        ? `设定目标压力 ${popupSetpoint.value} MPa`
        : pumpSwitch
          ? '远程启动水泵'
          : '远程停止水泵',
      pumpSwitch,
      targetPressure: popupSetpoint.value
    });
  } finally {
    sendingPopupCmd.value = false;
  }
}

watch(
  () => store.currentAccount,
  () => {
    fitVisibleTerminals();
    if (visibleTerminals.value.length > 0 && popupTerminalAddr.value) {
      if (!visibleTerminals.value.some((t) => t.deviceAddr === popupTerminalAddr.value)) {
        popupTerminalAddr.value = '';
      }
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
  if (store.gisOpenDetailAddr) {
    const target = visibleTerminals.value.find((t) => t.deviceAddr === store.gisOpenDetailAddr);
    store.gisOpenDetailAddr = '';
    if (target) {
      focusOnTerminal(target);
    } else {
      fitVisibleTerminals();
    }
  } else {
    fitVisibleTerminals();
  }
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
.gis-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.gis-filter-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  padding: 14px 20px;
  flex-wrap: wrap;
}

.filter-left,
.filter-right {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.project-select {
  width: auto;
  min-width: 190px;
}

.status-pills {
  display: inline-flex;
  background: var(--bg-muted);
  padding: 3px;
  border-radius: 8px;
  gap: 3px;
  flex-wrap: wrap;
}

.pill-btn {
  border: none;
  background: transparent;
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 13px;
  font-weight: 500;
  padding: 5px 12px;
  border-radius: 6px;
  cursor: pointer;
  display: inline-flex;
  align-items: center;
  gap: 5px;
}

.pill-btn.active {
  background: #ffffff;
  color: var(--primary);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.06);
}

.map-search-input {
  width: 210px;
  padding: 7px 12px;
}

/* Main Grid */
.gis-main-grid {
  display: grid;
  grid-template-columns: 1fr 290px;
  gap: 16px;
  align-items: stretch;
}

.map-viewport {
  position: relative;
  height: calc(100vh - 205px);
  min-height: 540px;
  padding: 0;
  background: linear-gradient(180deg, #eef4fa 0%, #e5eef7 100%);
  overflow: hidden;
  cursor: grab;
  user-select: none;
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
  opacity: 0.32;
  filter: brightness(1.45) saturate(0.75);
}

.vector-fallback-svg {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  pointer-events: none;
  z-index: 2;
}

/* Markers */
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
  border: 2.5px solid #ffffff;
  box-shadow: 0 2px 5px rgba(15, 23, 42, 0.25);
  transition: transform 0.15s ease;
}

.gis-marker:hover .marker-core,
.gis-marker.is-selected .marker-core {
  transform: scale(1.45);
}

.marker-online .marker-core {
  background: #10b981;
}

.marker-offline .marker-core {
  background: #64748b;
}

.marker-alarm .marker-core {
  background: #ef4444;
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
    opacity: 0.9;
  }
  100% {
    transform: scale(2.5);
    opacity: 0;
  }
}

.marker-caption {
  margin-top: 3px;
  padding: 2px 7px;
  border-radius: 5px;
  background: rgba(255, 255, 255, 0.94);
  border: 1px solid var(--border-light);
  box-shadow: 0 2px 6px rgba(15, 23, 42, 0.08);
  color: var(--text-primary);
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
  pointer-events: none;
}

.gis-marker.is-selected .marker-caption {
  border-color: var(--primary);
  color: var(--primary);
  font-weight: 600;
}

/* Zoom Controls */
.map-zoom-controls {
  position: absolute;
  top: 16px;
  left: 16px;
  z-index: 12;
  display: flex;
  flex-direction: column;
  gap: 6px;
  background: #ffffff;
  border: 1px solid var(--border-light);
  box-shadow: var(--shadow-card);
  padding: 6px;
  border-radius: 10px;
}

.zoom-btn {
  min-width: 34px;
  height: 32px;
  padding: 0 8px;
  border-radius: 6px;
  border: 1px solid var(--border-light);
  background: #ffffff;
  color: var(--text-primary);
  font-size: 15px;
  font-weight: 600;
  cursor: pointer;
}

.zoom-btn:hover {
  border-color: var(--primary);
  color: var(--primary);
}

.fit-btn {
  font-size: 12px;
  font-weight: 500;
}

/* Legend */
.map-bottom-legend {
  position: absolute;
  left: 16px;
  bottom: 14px;
  z-index: 12;
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 8px 14px;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.96);
  border: 1px solid var(--border-light);
  box-shadow: var(--shadow-card);
  font-size: 12.5px;
  color: var(--text-secondary);
}

.legend-dot {
  display: inline-block;
  width: 9px;
  height: 9px;
  border-radius: 50%;
  margin-right: 4px;
}
.legend-dot.online { background: #10b981; }
.legend-dot.alarm { background: #ef4444; }
.legend-dot.offline { background: #64748b; }

/* White Terminal Detail Card */
.terminal-detail-card {
  position: absolute;
  top: 16px;
  right: 16px;
  width: 370px;
  max-width: calc(100% - 32px);
  z-index: 20;
  background: #ffffff;
  border: 1px solid var(--border-light);
  border-radius: var(--radius-md);
  box-shadow: var(--shadow-elevated);
  padding: 18px 20px;
}

.popup-head {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: 10px;
  margin-bottom: 12px;
}

.popup-title-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.popup-title-row h3 {
  margin: 0;
  font-size: 16px;
  color: var(--text-primary);
}

.popup-sub {
  font-size: 12.5px;
  color: var(--text-muted);
  margin-top: 3px;
}

.stale-cache-notice {
  padding: 9px 12px;
  margin-bottom: 12px;
  border-radius: 8px;
  background: var(--amber-bg);
  border: 1px solid var(--amber-border);
  color: var(--amber-text);
  font-size: 12.5px;
}

.active-alarm-notice {
  padding: 9px 12px;
  margin-bottom: 12px;
  border-radius: 8px;
  background: var(--red-bg);
  border: 1px solid var(--red-border);
  color: var(--red-text);
  font-size: 12.5px;
  font-weight: 600;
}

.popup-metrics-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
  margin-bottom: 12px;
}

.p-metric {
  padding: 9px 12px;
  border-radius: 8px;
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.p-metric span {
  font-size: 12px;
  color: var(--text-muted);
}

.p-metric strong {
  font-size: 16.5px;
  color: var(--text-primary);
}

.p-metric small {
  font-size: 12px;
  font-weight: 400;
  color: var(--text-muted);
}

.popup-ts-box {
  font-size: 12.5px;
  color: var(--text-secondary);
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin-bottom: 12px;
}

.coord-src {
  color: var(--text-muted);
}

.popup-control-box {
  padding: 12px;
  border-radius: 8px;
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  margin-bottom: 12px;
}

.popup-ctrl-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 13px;
  margin-bottom: 10px;
}

.popup-ctrl-btns {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.popup-sp-input {
  width: 70px;
  padding: 5px 8px;
  font-size: 13px;
}

.popup-jump-bar {
  display: flex;
  gap: 8px;
}

.popup-jump-bar .btn {
  flex: 1;
}

/* Right Device List */
.gis-roster-card {
  display: flex;
  flex-direction: column;
  height: calc(100vh - 205px);
  min-height: 540px;
  padding: 16px;
}

.roster-head {
  display: flex;
  flex-direction: column;
  gap: 3px;
  margin-bottom: 12px;
}

.roster-hint {
  font-size: 12px;
  color: var(--text-muted);
}

.roster-list {
  flex: 1;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.roster-item {
  width: 100%;
  text-align: left;
  font-family: inherit;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--bg-subtle);
  border: 1px solid transparent;
  cursor: pointer;
  transition: all 0.14s ease;
}

.roster-item:hover {
  background: #f1f5f9;
}

.roster-item.active {
  background: var(--primary-soft);
  border-color: var(--primary-border);
}

.roster-item-top {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-primary);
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
  font-size: 12px;
  color: var(--text-muted);
}

@media (max-width: 1100px) {
  .gis-main-grid {
    grid-template-columns: 1fr;
  }
  .gis-roster-card {
    height: 300px;
    min-height: 260px;
  }
}

@media (max-width: 768px) {
  .map-search-input,
  .project-select {
    width: 100%;
  }
  .map-viewport {
    height: 500px;
    min-height: 460px;
  }
  .terminal-detail-card {
    top: auto;
    bottom: 10px;
    right: 10px;
    left: 10px;
    width: auto;
    max-height: 76%;
    overflow-y: auto;
  }
}
</style>
