<template>
  <div class="grid-builder-page">
    <!-- Toolbar -->
    <section class="panel builder-toolbar">
      <div class="toolbar-left">
        <h2 class="panel-title">
          <span>模式 A · 响应式网格积木监控台</span>
          <span class="badge" :class="editMode ? 'badge-warn' : 'badge-online'">
            {{ editMode ? '积木编排模式 (支持拖拽/跨列/增删)' : '实时运行监控态 (PC 4列 / 移动端自动单列)' }}
          </span>
        </h2>

        <div class="focus-terminal-picker">
          <label>聚焦终端：</label>
          <select class="select mono" style="width: auto; min-width: 220px" v-model="store.selectedTerminalAddr">
            <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
              {{ t.deviceAddr }} · {{ t.name }} [{{ t.onlineStatus === 'online' ? (t.alarmActive ? '告警' : '在线') : '离线' }}]
            </option>
          </select>
        </div>
      </div>

      <div class="toolbar-right">
        <button
          type="button"
          class="btn btn-sm"
          :class="editMode ? 'btn-warn' : 'btn-primary'"
          @click="editMode = !editMode"
        >
          {{ editMode ? '✓ 完成编排切回运行态' : '✎ 进入积木拖拽编排' }}
        </button>

        <div v-if="editMode" class="add-widget-group">
          <select class="select btn-sm" style="width: auto" v-model="newWidgetType">
            <option value="stat_card">+ 数字卡片</option>
            <option value="radial_gauge">+ 环形仪表盘 (SVG)</option>
            <option value="trend_chart">+ 实时/历史趋势曲线</option>
            <option value="remote_control">+ 远程参数/开关控制卡</option>
            <option value="quick_ledger_form">+ 台账快捷录入卡</option>
            <option value="detail_table">+ 筛选明细表格</option>
          </select>
          <button type="button" class="btn btn-sm btn-success" @click="addWidget">添加积木</button>
        </div>

        <button type="button" class="btn btn-sm btn-primary" :disabled="savingLayout" @click="saveGridLayout">
          {{ savingLayout ? '保存中...' : '保存布局' }}
        </button>
        <button type="button" class="btn btn-sm" @click="resetDefaultWidgets">重置默认</button>
      </div>
    </section>

    <!-- 4-Column Responsive CSS Grid (Reflows to 1-Column <= 768px) -->
    <div class="widgets-grid">
      <article
        v-for="(w, idx) in widgets"
        :key="w.id"
        class="panel widget-card"
        :class="[`span-${w.colSpan}`, { 'is-editing': editMode, 'is-drag-over': dragOverIdx === idx }]"
        :draggable="editMode"
        @dragstart="onDragStart(idx)"
        @dragover.prevent="onDragOver(idx)"
        @dragleave="dragOverIdx = -1"
        @drop="onDrop(idx)"
      >
        <!-- Widget Header -->
        <div class="widget-head">
          <div class="widget-title-wrap">
            <span v-if="editMode" class="drag-handle" title="按住拖拽排序">⋮⋮</span>
            <input
              v-if="editMode"
              class="input input-xs"
              v-model="w.title"
              style="width: 155px"
            />
            <h3 v-else class="widget-title">{{ w.title }}</h3>
          </div>

          <!-- Edit Mode Controls: Width Span 1~4 & Reorder & Delete -->
          <div v-if="editMode" class="widget-edit-bar">
            <select
              v-if="['stat_card', 'radial_gauge', 'trend_chart'].includes(w.type)"
              class="select input-xs"
              v-model="w.metricKey"
              title="绑定指标"
            >
              <option value="pressure">压力 (MPa)</option>
              <option value="temperature">温度 (℃)</option>
              <option value="flow_rate">流量 (m³/h)</option>
              <option value="voltage">电压 (V)</option>
            </select>
            <div class="span-pills" title="设置桌面端列宽 (1~4列)">
              <button
                v-for="sp in [1, 2, 3, 4]"
                :key="sp"
                type="button"
                class="span-btn"
                :class="{ active: w.colSpan === sp }"
                @click="w.colSpan = sp"
              >
                {{ sp }}列
              </button>
            </div>
            <button type="button" class="btn btn-xs" :disabled="idx === 0" @click="moveWidget(idx, -1)">←</button>
            <button type="button" class="btn btn-xs" :disabled="idx === widgets.length - 1" @click="moveWidget(idx, 1)">→</button>
            <button type="button" class="btn btn-xs btn-danger" @click="removeWidget(idx)">✕</button>
          </div>

          <span v-else-if="focusTerm" class="badge" :class="termStatusBadgeClass(focusTerm)">
            {{ focusTerm.onlineStatus !== 'online' ? '离线缓存' : focusTerm.alarmActive ? '越限告警' : '1s 实时' }}
          </span>
        </div>

        <!-- 1. 数字卡片 (stat_card) -->
        <div v-if="w.type === 'stat_card'" class="stat-widget-body">
          <div class="stat-main-row">
            <span class="stat-big-num mono" :class="{ muted: focusTerm?.onlineStatus !== 'online' }">
              {{ getMetricValue(w.metricKey) }}
            </span>
            <span class="stat-unit">{{ metricMeta(w.metricKey).unit }}</span>
          </div>
          <div class="stat-footer">
            <span class="mono">{{ focusTerm?.deviceAddr }} · {{ focusTerm?.name }}</span>
            <span class="stat-ts mono">
              {{ focusTerm?.onlineStatus === 'online' ? '实时' : '历史缓存' }}:
              {{ formatTimeOnly(focusTerm?.lastSeenAt) }}
            </span>
          </div>
        </div>

        <!-- 2. 环形仪表盘 (radial_gauge - Crisp Custom SVG) -->
        <div v-else-if="w.type === 'radial_gauge'" class="gauge-widget-body">
          <svg viewBox="0 0 180 135" class="radial-svg">
            <defs>
              <linearGradient :id="`gaugeGrad_${w.id}`" x1="0%" y1="0%" x2="100%" y2="0%">
                <stop offset="0%" stop-color="#10b981" />
                <stop offset="65%" stop-color="#38bdf8" />
                <stop offset="100%" stop-color="#ef4444" />
              </linearGradient>
            </defs>
            <!-- Background Track Arc -->
            <path
              :d="describeArc(90, 86, 62, -125, 125)"
              fill="none"
              stroke="rgba(148,163,184,0.18)"
              stroke-width="13"
              stroke-linecap="round"
            />
            <!-- Active Value Arc -->
            <path
              :d="describeArc(90, 86, 62, -125, gaugeEndAngle(w.metricKey))"
              fill="none"
              :stroke="`url(#gaugeGrad_${w.id})`"
              stroke-width="13"
              stroke-linecap="round"
            />
            <!-- Center Readout -->
            <text x="90" y="84" text-anchor="middle" fill="#f8fafc" font-size="23" font-weight="700" class="mono">
              {{ getMetricValue(w.metricKey) }}
            </text>
            <text x="90" y="104" text-anchor="middle" fill="#94a3b8" font-size="11">
              {{ metricMeta(w.metricKey).label }} ({{ metricMeta(w.metricKey).unit }})
            </text>
            <text x="26" y="126" text-anchor="middle" fill="#64748b" font-size="10" class="mono">
              {{ metricMeta(w.metricKey).min }}
            </text>
            <text x="154" y="126" text-anchor="middle" fill="#64748b" font-size="10" class="mono">
              {{ metricMeta(w.metricKey).max }}
            </text>
          </svg>
        </div>

        <!-- 3. 实时/历史趋势曲线 (trend_chart - Custom Interactive SVG) -->
        <div v-else-if="w.type === 'trend_chart'" class="trend-widget-body">
          <div class="trend-subbar">
            <div class="metric-switch-pills">
              <button
                v-for="mk in ['pressure', 'temperature', 'flow_rate']"
                :key="mk"
                type="button"
                class="btn btn-xs"
                :class="{ 'btn-primary': w.metricKey === mk }"
                @click="w.metricKey = mk"
              >
                {{ metricMeta(mk).label }}
              </button>
            </div>
            <div class="trend-stats mono">
              <span>最新: <strong>{{ trendStats(w.metricKey).last }}</strong> {{ metricMeta(w.metricKey).unit }}</span>
              <span>均值: {{ trendStats(w.metricKey).avg }}</span>
              <span>峰值: {{ trendStats(w.metricKey).max }}</span>
            </div>
          </div>

          <svg viewBox="0 0 560 160" class="trend-svg" preserveAspectRatio="none">
            <defs>
              <linearGradient :id="`areaGrad_${w.id}`" x1="0" y1="0" x2="0" y2="1">
                <stop offset="0%" stop-color="#38bdf8" stop-opacity="0.38" />
                <stop offset="100%" stop-color="#38bdf8" stop-opacity="0.01" />
              </linearGradient>
            </defs>
            <line v-for="gy in [30, 75, 120]" :key="gy" x1="10" :y1="gy" x2="550" :y2="gy" stroke="rgba(148,163,184,0.12)" stroke-dasharray="4 4" />
            <path :d="buildTrendAreaPath(w.metricKey)" :fill="`url(#areaGrad_${w.id})`" />
            <polyline
              :points="buildTrendPolyline(w.metricKey)"
              fill="none"
              stroke="#38bdf8"
              stroke-width="2.4"
              stroke-linejoin="round"
            />
            <circle
              v-for="(pt, pIdx) in getTrendPointsCoords(w.metricKey)"
              :key="pIdx"
              :cx="pt.x"
              :cy="pt.y"
              :r="pIdx === getTrendPointsCoords(w.metricKey).length - 1 ? 4.2 : 2"
              :fill="pIdx === getTrendPointsCoords(w.metricKey).length - 1 ? '#10b981' : '#38bdf8'"
            />
          </svg>
        </div>

        <!-- 4. 远程参数/开关控制按钮 (remote_control - Anti-Blind-Control + Rigorous Receipt) -->
        <div v-else-if="w.type === 'remote_control'" class="ctrl-widget-body">
          <div class="ctrl-target-row">
            <div>
              <strong class="mono">{{ focusTerm?.deviceAddr }}</strong>
              <span> · {{ focusTerm?.name }}</span>
              <span class="badge badge-offline" style="margin-left: 6px">{{ focusTerm?.protocolVersion }}</span>
            </div>
            <span class="badge" :class="currentReceiptBadgeClass">
              回执状态: {{ currentReceiptText }}
            </span>
          </div>

          <div v-if="controlLock.locked" class="blind-control-lock-banner">
            <span>⛔</span>
            <span>{{ controlLock.reason }}（控制按钮已强制置灰禁控）</span>
          </div>

          <div class="ctrl-actions-row">
            <button
              type="button"
              class="btn btn-success"
              :disabled="controlLock.locked || sendingCmd"
              @click="sendGridCommand(1)"
            >
              远程启泵 (Start)
            </button>
            <button
              type="button"
              class="btn btn-danger"
              :disabled="controlLock.locked || sendingCmd"
              @click="sendGridCommand(0)"
            >
              远程停泵 (Stop)
            </button>
            <div class="setpoint-inline">
              <label>目标压力(MPa)</label>
              <input
                type="number"
                step="0.02"
                min="0.1"
                max="1.2"
                class="input mono input-xs"
                style="width: 78px"
                v-model.number="targetPressureInput"
                :disabled="controlLock.locked"
              />
              <button
                type="button"
                class="btn btn-sm btn-primary"
                :disabled="controlLock.locked || sendingCmd"
                @click="sendGridCommand(1, true)"
              >
                下发设参
              </button>
            </div>
          </div>
        </div>

        <!-- 5. 台账快捷录入卡 (quick_ledger_form) -->
        <div v-else-if="w.type === 'quick_ledger_form'" class="quick-ledger-body">
          <div class="quick-form-row">
            <select class="select input-xs" v-model="quickLedger.recordType">
              <option value="日常巡检">日常巡检</option>
              <option value="告警复核">告警复核</option>
              <option value="定检校准">定检校准</option>
            </select>
            <input class="input input-xs" v-model="quickLedger.maintainer" placeholder="责任人" />
          </div>
          <input
            class="input input-xs"
            v-model="quickLedger.summary"
            :placeholder="`登记 ${focusTerm?.name || '当前终端'} 现场处置摘要...`"
          />
          <button type="button" class="btn btn-sm btn-primary" @click="submitQuickLedger">
            一键写入检修关联台账
          </button>
        </div>

        <!-- 6. 筛选明细表格 (detail_table) -->
        <div v-else-if="w.type === 'detail_table'" class="detail-table-body">
          <div class="detail-filter-bar">
            <div class="filter-pills">
              <button
                v-for="f in ['all', 'online', 'alarm', 'offline']"
                :key="f"
                type="button"
                class="btn btn-xs"
                :class="{ 'btn-primary': tableStatusFilter === f }"
                @click="tableStatusFilter = f"
              >
                {{ { all: '全部', online: '在线', alarm: '告警', offline: '离线' }[f] }}
              </button>
            </div>
            <input
              class="input input-xs"
              style="max-width: 200px"
              v-model="tableKeyword"
              placeholder="搜索终端地址或名称..."
            />
          </div>

          <div class="table-wrap" style="max-height: 220px; overflow-y: auto">
            <table class="data-table">
              <thead>
                <tr>
                  <th>终端地址</th>
                  <th>名称</th>
                  <th>隔离分区</th>
                  <th>状态</th>
                  <th>温度(℃)</th>
                  <th>压力(MPa)</th>
                  <th>流量(m³/h)</th>
                  <th>最后采集时间</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="t in filteredTableTerminals"
                  :key="t.deviceAddr"
                  :class="{ 'selected-row': t.deviceAddr === store.selectedTerminalAddr }"
                  style="cursor: pointer"
                  @click="store.selectedTerminalAddr = t.deviceAddr"
                >
                  <td class="mono"><strong>{{ t.deviceAddr }}</strong></td>
                  <td>{{ t.name }}</td>
                  <td><span class="badge badge-offline">{{ t.siteGroup }}</span></td>
                  <td>
                    <span class="badge" :class="termStatusBadgeClass(t)">
                      {{ t.onlineStatus !== 'online' ? '离线' : t.alarmActive ? '告警' : '在线' }}
                    </span>
                  </td>
                  <td class="mono">{{ t.latestMetrics?.temperature }}</td>
                  <td class="mono">{{ t.latestMetrics?.pressure }}</td>
                  <td class="mono">{{ t.latestMetrics?.flow_rate }}</td>
                  <td class="mono">{{ formatDateTime(t.lastSeenAt) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </article>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, watch } from 'vue';
import {
  store,
  RECEIPT_META,
  visibleTerminals,
  selectedTerminal,
  getControlLockState,
  dispatchTerminalCommand,
  apiRequest,
  loadMaintenanceRecords,
  pushToast,
  formatDateTime
} from '../store/platformStore.js';

const editMode = ref(false);
const savingLayout = ref(false);
const newWidgetType = ref('stat_card');
const dragFromIdx = ref(-1);
const dragOverIdx = ref(-1);

const targetPressureInput = ref(0.46);
const sendingCmd = ref(false);
const tableStatusFilter = ref('all');
const tableKeyword = ref('');

const quickLedger = reactive({
  recordType: '日常巡检',
  maintainer: '值班员',
  summary: ''
});

function createDefaultWidgets() {
  return [
    { id: 'w-stat-p', type: 'stat_card', title: '管网实时压力', metricKey: 'pressure', colSpan: 1 },
    { id: 'w-stat-t', type: 'stat_card', title: '出水温度读数', metricKey: 'temperature', colSpan: 1 },
    { id: 'w-stat-f', type: 'stat_card', title: '瞬时供水流量', metricKey: 'flow_rate', colSpan: 1 },
    { id: 'w-gauge-p', type: 'radial_gauge', title: '稳压负载环形表', metricKey: 'pressure', colSpan: 1 },
    { id: 'w-trend-1', type: 'trend_chart', title: '秒级实时/历史趋势曲线', metricKey: 'pressure', colSpan: 2 },
    { id: 'w-ctrl-1', type: 'remote_control', title: '远程启停与稳压设参 (含防盲控&严谨回执)', metricKey: 'pressure', colSpan: 2 },
    { id: 'w-table-1', type: 'detail_table', title: '可见终端实时遥测筛选明细表', metricKey: 'pressure', colSpan: 3 },
    { id: 'w-ledger-1', type: 'quick_ledger_form', title: '检修台账快捷录入卡', metricKey: 'pressure', colSpan: 1 }
  ];
}

const widgets = ref(
  Array.isArray(store.layouts.grid?.widgets) && store.layouts.grid.widgets.length > 0
    ? JSON.parse(JSON.stringify(store.layouts.grid.widgets))
    : createDefaultWidgets()
);

watch(
  () => store.layouts.grid,
  (val) => {
    if (Array.isArray(val?.widgets) && val.widgets.length > 0) {
      widgets.value = JSON.parse(JSON.stringify(val.widgets));
    }
  }
);

const focusTerm = selectedTerminal;
const controlLock = computed(() => getControlLockState(focusTerm.value));

const currentReceiptObj = computed(() => {
  const addr = focusTerm.value?.deviceAddr;
  return (addr && store.latestReceiptsByDevice[addr]) || null;
});

const currentReceiptText = computed(() => {
  if (controlLock.value.locked) return '离线禁控';
  if (!currentReceiptObj.value) return '待发令';
  const r = currentReceiptObj.value;
  return `${RECEIPT_META[r.receiptStatus]?.label || r.receiptLabel}${r.seqId ? ` (#${r.seqId})` : ''}`;
});

const currentReceiptBadgeClass = computed(() => {
  if (controlLock.value.locked) return 'badge-offline';
  if (!currentReceiptObj.value) return 'badge-offline';
  return RECEIPT_META[currentReceiptObj.value.receiptStatus]?.badgeClass || 'badge-info';
});

const filteredTableTerminals = computed(() => {
  return visibleTerminals.value.filter((t) => {
    if (tableStatusFilter.value === 'online' && t.onlineStatus !== 'online') return false;
    if (tableStatusFilter.value === 'offline' && t.onlineStatus === 'online') return false;
    if (tableStatusFilter.value === 'alarm' && !t.alarmActive) return false;
    if (tableKeyword.value.trim()) {
      const kw = tableKeyword.value.trim().toLowerCase();
      if (!t.deviceAddr.toLowerCase().includes(kw) && !t.name.toLowerCase().includes(kw)) return false;
    }
    return true;
  });
});

function metricMeta(key) {
  const map = {
    pressure: { label: '管网压力', unit: 'MPa', min: 0, max: 1.0 },
    temperature: { label: '出水温度', unit: '℃', min: 0, max: 80 },
    flow_rate: { label: '瞬时流量', unit: 'm³/h', min: 0, max: 300 },
    voltage: { label: '供电电压', unit: 'V', min: 18, max: 30 }
  };
  return map[key] || map.pressure;
}

function getMetricValue(key) {
  const val = focusTerm.value?.latestMetrics?.[key];
  return val !== undefined && val !== null ? val : '-';
}

function termStatusBadgeClass(t) {
  if (!t || t.onlineStatus !== 'online') return 'badge-offline';
  if (t.alarmActive) return 'badge-alarm';
  return 'badge-online';
}

function formatTimeOnly(iso) {
  if (!iso) return '-';
  const s = formatDateTime(iso);
  return s.slice(11) || s;
}

/* ---------- SVG Radial Gauge Helpers ---------- */
function polarToCartesian(cx, cy, r, angleDeg) {
  const rad = ((angleDeg - 90) * Math.PI) / 180.0;
  return {
    x: cx + r * Math.cos(rad),
    y: cy + r * Math.sin(rad)
  };
}

function describeArc(cx, cy, r, startAngle, endAngle) {
  const clampedEnd = Math.max(startAngle + 1, Math.min(125, endAngle));
  const start = polarToCartesian(cx, cy, r, clampedEnd);
  const end = polarToCartesian(cx, cy, r, startAngle);
  const largeArcFlag = clampedEnd - startAngle <= 180 ? '0' : '1';
  return `M ${start.x.toFixed(2)} ${start.y.toFixed(2)} A ${r} ${r} 0 ${largeArcFlag} 0 ${end.x.toFixed(2)} ${end.y.toFixed(2)}`;
}

function gaugeEndAngle(metricKey) {
  const meta = metricMeta(metricKey);
  const raw = Number(focusTerm.value?.latestMetrics?.[metricKey] ?? 0);
  const ratio = Math.max(0, Math.min(1, (raw - meta.min) / (meta.max - meta.min || 1)));
  return -125 + ratio * 250;
}

/* ---------- SVG Trend Curve Helpers ---------- */
function getHistorySeries(metricKey) {
  const addr = focusTerm.value?.deviceAddr;
  const hist = (addr && store.historyByDevice[addr]) || [];
  if (hist.length >= 2) {
    return hist.slice(-30).map((h) => Number(h[metricKey] ?? 0));
  }
  const cur = Number(focusTerm.value?.latestMetrics?.[metricKey] ?? 0.42);
  return [cur * 0.97, cur * 0.99, cur * 1.01, cur];
}

function getTrendPointsCoords(metricKey) {
  const series = getHistorySeries(metricKey);
  const minVal = Math.min(...series);
  const maxVal = Math.max(...series);
  const span = Math.max(0.02, (maxVal - minVal) * 1.25);
  const low = minVal - span * 0.12;
  const w = 536;
  const h = 122;
  return series.map((v, idx) => {
    const x = 12 + (idx / Math.max(1, series.length - 1)) * w;
    const y = 140 - Math.max(0, Math.min(1, (v - low) / span)) * h;
    return { x: Number(x.toFixed(1)), y: Number(y.toFixed(1)), v };
  });
}

function buildTrendPolyline(metricKey) {
  return getTrendPointsCoords(metricKey)
    .map((p) => `${p.x},${p.y}`)
    .join(' ');
}

function buildTrendAreaPath(metricKey) {
  const pts = getTrendPointsCoords(metricKey);
  if (pts.length === 0) return '';
  const line = pts.map((p, i) => `${i === 0 ? 'M' : 'L'} ${p.x} ${p.y}`).join(' ');
  return `${line} L ${pts[pts.length - 1].x} 148 L ${pts[0].x} 148 Z`;
}

function trendStats(metricKey) {
  const s = getHistorySeries(metricKey);
  const last = s[s.length - 1] ?? 0;
  const avg = s.reduce((a, b) => a + b, 0) / (s.length || 1);
  const max = Math.max(...s);
  return {
    last: Number(last.toFixed(3)),
    avg: Number(avg.toFixed(3)),
    max: Number(max.toFixed(3))
  };
}

/* ---------- Drag & Layout Persistence ---------- */
function onDragStart(idx) {
  dragFromIdx.value = idx;
}
function onDragOver(idx) {
  dragOverIdx.value = idx;
}
function onDrop(targetIdx) {
  const from = dragFromIdx.value;
  dragOverIdx.value = -1;
  dragFromIdx.value = -1;
  if (from < 0 || from === targetIdx) return;
  const [moved] = widgets.value.splice(from, 1);
  widgets.value.splice(targetIdx, 0, moved);
}

function moveWidget(idx, delta) {
  const target = idx + delta;
  if (target < 0 || target >= widgets.value.length) return;
  const [moved] = widgets.value.splice(idx, 1);
  widgets.value.splice(target, 0, moved);
}

function addWidget() {
  const titleMap = {
    stat_card: '新增实时数字卡',
    radial_gauge: '新增环形仪表盘',
    trend_chart: '新增实时趋势曲线',
    remote_control: '新增远程控制卡',
    quick_ledger_form: '新增快捷台账录入',
    detail_table: '新增遥测明细表格'
  };
  const spanMap = {
    stat_card: 1,
    radial_gauge: 1,
    trend_chart: 2,
    remote_control: 2,
    quick_ledger_form: 1,
    detail_table: 4
  };
  widgets.value.push({
    id: `w-${Date.now().toString().slice(-5)}`,
    type: newWidgetType.value,
    title: titleMap[newWidgetType.value] || '积木组件',
    metricKey: 'pressure',
    colSpan: spanMap[newWidgetType.value] || 1
  });
}

function removeWidget(idx) {
  widgets.value.splice(idx, 1);
}

function resetDefaultWidgets() {
  widgets.value = createDefaultWidgets();
  pushToast('已恢复默认网格积木布局', 'info');
}

async function saveGridLayout() {
  savingLayout.value = true;
  try {
    const configJson = { widgets: widgets.value };
    store.layouts.grid = JSON.parse(JSON.stringify(configJson));
    if (store.apiConnected) {
      await apiRequest('/api/v1/layouts', {
        method: 'POST',
        body: {
          layoutKey: 'default_grid',
          layout_key: 'default_grid',
          mode: 'grid',
          title: '模式A默认网格积木页',
          configJson,
          config_json: configJson
        }
      });
    }
    pushToast('模式 A 网格积木布局已持久化保存', 'success');
  } catch (err) {
    pushToast(`保存布局失败：${err.message}`, 'error');
  } finally {
    savingLayout.value = false;
  }
}

/* ---------- Remote Command & Quick Ledger ---------- */
async function sendGridCommand(pumpSwitch, withSetpoint = false) {
  if (!focusTerm.value) return;
  sendingCmd.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: focusTerm.value,
      actionLabel: withSetpoint
        ? `设定目标稳压 ${targetPressureInput.value} MPa`
        : pumpSwitch
          ? '网格页远程启泵'
          : '网格页远程停泵',
      cmdHex: focusTerm.value.protocolVersion === '10+4N' ? '0102' : '0101',
      pumpSwitch,
      targetPressure: targetPressureInput.value
    });
  } finally {
    sendingCmd.value = false;
  }
}

async function submitQuickLedger() {
  if (!quickLedger.summary.trim()) {
    pushToast('请输入检修摘要内容', 'error');
    return;
  }
  const term = focusTerm.value;
  const payload = {
    terminalId: term?.id,
    deviceAddr: term?.deviceAddr,
    siteId: term?.siteId,
    recordType: quickLedger.recordType,
    maintainer: quickLedger.maintainer || store.currentAccount,
    summary: quickLedger.summary.trim(),
    handledAt: new Date().toISOString()
  };
  if (store.apiConnected) {
    await apiRequest('/api/v1/ledgers/maintenance_records', { method: 'POST', body: payload });
    await loadMaintenanceRecords();
  } else {
    store.maintenanceRecords.unshift({
      id: Date.now() % 100000,
      ...payload,
      siteGroup: term?.siteGroup || 'SITE_GROUP_A'
    });
  }
  quickLedger.summary = '';
  pushToast(`已为 ${term?.name} 登记快捷检修记录`, 'success');
}
</script>

<style scoped>
.grid-builder-page {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.builder-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 16px;
  flex-wrap: wrap;
}

.toolbar-left,
.toolbar-right {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.focus-terminal-picker {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  color: var(--text-secondary);
}

.add-widget-group {
  display: flex;
  align-items: center;
  gap: 6px;
}

/* 4-Column Responsive Grid -> Auto 1-Column on Mobile <= 768px */
.widgets-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 14px;
}

.span-1 {
  grid-column: span 1;
}
.span-2 {
  grid-column: span 2;
}
.span-3 {
  grid-column: span 3;
}
.span-4 {
  grid-column: span 4;
}

.widget-card {
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  transition: border-color 0.16s ease, transform 0.16s ease;
}

.widget-card.is-editing {
  border-style: dashed;
  border-color: rgba(56, 189, 248, 0.45);
}

.widget-card.is-drag-over {
  border-color: #10b981;
  transform: scale(1.01);
}

.widget-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 10px;
  flex-wrap: wrap;
}

.widget-title-wrap {
  display: flex;
  align-items: center;
  gap: 6px;
}

.drag-handle {
  cursor: grab;
  color: #38bdf8;
  font-weight: 700;
  padding: 0 3px;
}

.widget-title {
  margin: 0;
  font-size: 13.5px;
  font-weight: 600;
  color: #e2e8f0;
}

.widget-edit-bar {
  display: flex;
  align-items: center;
  gap: 4px;
  flex-wrap: wrap;
}

.span-pills {
  display: inline-flex;
  border: 1px solid var(--border-subtle);
  border-radius: 5px;
  overflow: hidden;
}

.span-btn {
  background: rgba(9, 16, 29, 0.8);
  border: none;
  color: var(--text-secondary);
  font-size: 11px;
  padding: 2px 6px;
  cursor: pointer;
}

.span-btn.active {
  background: #0284c7;
  color: #fff;
}

.input-xs {
  padding: 4px 7px;
  font-size: 12px;
}

/* Stat Card */
.stat-main-row {
  display: flex;
  align-items: baseline;
  gap: 8px;
  margin: 8px 0 12px;
}

.stat-big-num {
  font-size: 32px;
  font-weight: 700;
  color: #38bdf8;
  line-height: 1.1;
}

.stat-big-num.muted {
  color: #94a3b8;
}

.stat-unit {
  font-size: 13px;
  color: var(--text-secondary);
}

.stat-footer {
  display: flex;
  justify-content: space-between;
  font-size: 11.5px;
  color: var(--text-secondary);
  gap: 6px;
  flex-wrap: wrap;
}

/* Gauge */
.gauge-widget-body {
  display: flex;
  justify-content: center;
  align-items: center;
}

.radial-svg {
  width: 100%;
  max-width: 195px;
  height: auto;
}

/* Trend */
.trend-subbar {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  margin-bottom: 6px;
  flex-wrap: wrap;
}

.metric-switch-pills {
  display: flex;
  gap: 5px;
}

.trend-stats {
  display: flex;
  gap: 12px;
  font-size: 11.5px;
  color: var(--text-secondary);
}

.trend-stats strong {
  color: #38bdf8;
}

.trend-svg {
  width: 100%;
  height: 155px;
  background: rgba(9, 16, 29, 0.55);
  border-radius: 6px;
}

/* Control Widget */
.ctrl-widget-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.ctrl-target-row {
  display: flex;
  justify-content: space-between;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  font-size: 12.5px;
}

.ctrl-actions-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.setpoint-inline {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
  font-size: 12px;
  color: var(--text-secondary);
}

/* Quick Ledger */
.quick-ledger-body {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.quick-form-row {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px;
}

/* Detail Table */
.detail-filter-bar {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  margin-bottom: 8px;
  flex-wrap: wrap;
}

.filter-pills {
  display: flex;
  gap: 4px;
}

.selected-row {
  background: rgba(56, 189, 248, 0.14) !important;
}

@media (max-width: 1100px) {
  .widgets-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .span-3,
  .span-4 {
    grid-column: span 2;
  }
}

@media (max-width: 768px) {
  .widgets-grid {
    grid-template-columns: 1fr;
  }
  .span-1,
  .span-2,
  .span-3,
  .span-4 {
    grid-column: span 1 !important;
  }
  .setpoint-inline {
    margin-left: 0;
  }
}
</style>
