<template>
  <div class="scada-page">
    <!-- Clean Header Bar: Pure Monitoring Mode by default; Editor tools tucked behind 编辑画面 -->
    <section class="card scada-header-card">
      <div class="scada-bar-left">
        <span class="scada-station-title">泵站工艺组态监盘</span>
        <span class="scada-binding-note">
          画布内每个监控卡片与控制面板均按其<strong>独立绑定的设备编号</strong>精确取值与下发指令（绝不跨设备误发）
        </span>
      </div>

      <div class="scada-bar-right">
        <!-- Editor Controls (Visible ONLY when editMode is ON) -->
        <template v-if="editMode">
          <label class="btn btn-sm upload-bg-label" title="仅支持 PNG / JPG / WebP 位图（不超过 5MB）">
            <span>上传底图 (PNG/JPG)</span>
            <input
              type="file"
              accept="image/png,image/jpeg,image/webp"
              style="display: none"
              @change="onBackgroundUpload"
            />
          </label>
          <button
            v-if="customBgDataUrl"
            type="button"
            class="btn btn-sm"
            @click="restoreBuiltInSvgBg"
          >
            恢复默认流程图
          </button>

          <select class="select btn-sm" style="width: auto; min-width: 150px" v-model="addNodeType">
            <option value="live_readout">+ 实时数值卡片</option>
            <option value="tri_state_lamp">+ 运行状态指示灯</option>
            <option value="sparkline">+ 迷你趋势曲线</option>
            <option value="alarm_tag">+ 告警提示牌</option>
            <option value="scada_control">+ 远程控制面板</option>
          </select>

          <select
            class="select btn-sm"
            style="width: auto; min-width: 185px"
            v-model="newNodeDeviceAddr"
            title="为新增组件指定绑定设备"
          >
            <option value="">— 请选择绑定设备 —</option>
            <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
              绑定：{{ t.name }} ({{ t.deviceAddr }})
            </option>
          </select>

          <button type="button" class="btn btn-sm" @click="addScadaNode">添加组件</button>

          <button type="button" class="btn btn-sm btn-primary" :disabled="savingCanvas" @click="saveScadaLayout">
            {{ savingCanvas ? '保存中...' : '保存画面' }}
          </button>
        </template>

        <button
          type="button"
          class="btn btn-sm"
          :class="editMode ? 'btn-warn' : ''"
          @click="toggleEditMode"
        >
          {{ editMode ? '完成编辑' : '编辑画面' }}
        </button>
      </div>
    </section>

    <!-- Clean Light Process Diagram Stage -->
    <div class="card scada-stage-card">
      <div
        ref="canvasRef"
        class="scada-stage"
        :class="{ 'show-grid': editMode }"
        @pointermove="onPointerMove"
        @pointerup="onPointerUp"
        @pointerleave="onPointerUp"
      >
        <!-- Custom Uploaded Raster Background (PNG/JPG/WebP <= 5MB) -->
        <img
          v-if="customBgDataUrl"
          :src="customBgDataUrl"
          alt="现场工艺底图"
          class="custom-bg-img"
        />

        <!-- Clean Light/Neutral Industrial Booster Pump Station P&ID Vector Diagram -->
        <svg
          v-else
          viewBox="0 0 1200 600"
          class="builtin-process-svg"
          preserveAspectRatio="xMidYMid meet"
        >
          <defs>
            <linearGradient id="lightWaterFill" x1="0%" y1="0%" x2="0%" y2="100%">
              <stop offset="0%" stop-color="#93C5FD" stop-opacity="0.45" />
              <stop offset="100%" stop-color="#3B82F6" stop-opacity="0.72" />
            </linearGradient>
            <linearGradient id="lightPipeFlow" x1="0%" y1="0%" x2="100%" y2="0%">
              <stop offset="0%" stop-color="#60A5FA" />
              <stop offset="50%" stop-color="#2563EB" />
              <stop offset="100%" stop-color="#60A5FA" />
            </linearGradient>
          </defs>

          <text x="36" y="42" fill="#64748B" font-size="14" font-weight="600">
            泵站标准供水工艺流程画面
          </text>

          <!-- 1. Raw Water Intake Tank -->
          <rect x="60" y="240" width="175" height="230" rx="8" fill="#FFFFFF" stroke="#94A3B8" stroke-width="2.5" />
          <rect x="66" y="310" width="163" height="154" rx="4" fill="url(#lightWaterFill)" />
          <line x1="66" y1="310" x2="229" y2="310" stroke="#2563EB" stroke-width="1.8" stroke-dasharray="6 4" />
          <text x="147" y="278" text-anchor="middle" fill="#334155" font-size="14" font-weight="600">原水进水池</text>

          <!-- Suction Pipe -->
          <rect x="235" y="388" width="188" height="20" rx="2" fill="#E2E8F0" stroke="#94A3B8" stroke-width="1.8" />
          <rect
            v-if="anyBoundPumpRunning"
            x="239"
            y="393"
            width="180"
            height="10"
            rx="2"
            fill="url(#lightPipeFlow)"
          />

          <!-- 2. Main Booster Pump -->
          <g transform="translate(465, 398)">
            <rect x="-46" y="38" width="92" height="14" rx="3" fill="#CBD5E1" />
            <circle
              cx="0"
              cy="0"
              r="44"
              fill="#FFFFFF"
              :stroke="pumpStrokeColor"
              stroke-width="3.5"
            />
            <g :class="{ 'impeller-spin': anyBoundPumpRunning }">
              <line x1="-26" y1="0" x2="26" y2="0" :stroke="pumpStrokeColor" stroke-width="3" />
              <line x1="0" y1="-26" x2="0" y2="26" :stroke="pumpStrokeColor" stroke-width="3" />
              <line x1="-18" y1="-18" x2="18" y2="18" :stroke="pumpStrokeColor" stroke-width="2.2" />
              <line x1="-18" y1="18" x2="18" y2="-18" :stroke="pumpStrokeColor" stroke-width="2.2" />
            </g>
            <circle cx="0" cy="0" r="9" :fill="pumpStrokeColor" />
            <text x="0" y="72" text-anchor="middle" fill="#1E293B" font-size="13.5" font-weight="600">
              主增压水泵
            </text>
          </g>

          <!-- Discharge Riser & Header -->
          <rect x="455" y="220" width="20" height="134" fill="#E2E8F0" stroke="#94A3B8" stroke-width="1.8" />
          <rect x="455" y="220" width="490" height="20" fill="#E2E8F0" stroke="#94A3B8" stroke-width="1.8" />
          <rect
            v-if="anyBoundPumpRunning"
            x="460"
            y="225"
            width="480"
            height="10"
            rx="2"
            fill="url(#lightPipeFlow)"
          />

          <!-- 3. Flowmeter -->
          <g transform="translate(685, 230)">
            <rect x="-34" y="-25" width="68" height="50" rx="8" fill="#FFFFFF" stroke="#2563EB" stroke-width="2.2" />
            <text x="0" y="5" text-anchor="middle" fill="#1D4ED8" font-size="13" font-weight="700">流量计</text>
            <text x="0" y="42" text-anchor="middle" fill="#64748B" font-size="12">管网计量段</text>
          </g>

          <!-- 4. Motorized Regulating Valve -->
          <g transform="translate(845, 230)">
            <polygon points="-22,-16 0,0 -22,16" fill="#FFFFFF" stroke="#059669" stroke-width="2" />
            <polygon points="22,-16 0,0 22,16" fill="#FFFFFF" stroke="#059669" stroke-width="2" />
            <line x1="0" y1="0" x2="0" y2="-28" stroke="#059669" stroke-width="2.2" />
            <rect x="-14" y="-42" width="28" height="15" rx="3" fill="#ECFDF5" stroke="#059669" stroke-width="1.6" />
            <text x="0" y="40" text-anchor="middle" fill="#64748B" font-size="12">电动调节阀</text>
          </g>

          <!-- 5. Outlet Water Tower -->
          <rect x="945" y="155" width="188" height="315" rx="8" fill="#FFFFFF" stroke="#94A3B8" stroke-width="2.5" />
          <rect x="951" y="245" width="176" height="219" rx="4" fill="url(#lightWaterFill)" />
          <text x="1039" y="192" text-anchor="middle" fill="#334155" font-size="14" font-weight="600">高位供水调蓄塔</text>
        </svg>

        <!-- Clean Floating SCADA Cards (Each strictly bound to its own node.deviceAddr — #1) -->
        <div
          v-for="(node, idx) in scadaNodes"
          :key="node.id"
          class="scada-node"
          :class="{ 'node-editing': editMode, 'node-dragging': draggingIdx === idx }"
          :style="{ left: `${node.x}%`, top: `${node.y}%` }"
          @pointerdown="onNodePointerDown($event, idx)"
        >
          <!-- Edit Mode Header: Explicit Device Binding Selector + Delete (#1) -->
          <div v-if="editMode" class="node-edit-header" @pointerdown.stop>
            <select
              class="node-bind-select"
              v-model="node.deviceAddr"
              title="显式指定该组件绑定的设备地址"
            >
              <option value="">— 未绑定设备 —</option>
              <option
                v-if="node.deviceAddr && !isDeviceInVisibleScope(node.deviceAddr)"
                :value="node.deviceAddr"
              >
                无权限/未知 ({{ node.deviceAddr }})
              </option>
              <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
                {{ t.deviceAddr }} · {{ t.name }}
              </option>
            </select>
            <button type="button" class="node-del-btn" @click="removeNode(idx)">删除</button>
          </div>

          <!-- 1. Live Value Card -->
          <div v-if="node.type === 'live_readout'" class="scada-readout-card">
            <div class="readout-top-row">
              <span class="readout-label">{{ node.label }}</span>
              <span class="bound-addr-chip code-text">{{ node.deviceAddr || '未绑定' }}</span>
            </div>
            <div class="readout-val-row num-tabular">
              <span class="readout-num">{{ getNodeMetric(node) }}</span>
              <span v-if="nodeTerm(node)" class="readout-unit">{{ node.unit }}</span>
            </div>
            <div class="readout-ts">
              <template v-if="!nodeTerm(node)">
                {{ resolveNodeBinding(node).reason }}
              </template>
              <template v-else>
                {{ nodeTerm(node).onlineStatus === 'online' ? '实时更新' : '离线缓存' }} · {{ shortTs(nodeTerm(node).lastSeenAt) }}
              </template>
            </div>
          </div>

          <!-- 2. Multi-State Indicator Lamp -->
          <div v-else-if="node.type === 'tri_state_lamp'" class="scada-lamp-card">
            <span class="industrial-lamp" :class="getLampStateClass(node)"></span>
            <div>
              <div class="lamp-title">
                {{ node.label }}
                <span class="bound-addr-chip code-text">{{ node.deviceAddr || '未绑定' }}</span>
              </div>
              <div class="lamp-status-label">{{ getLampStateText(node) }}</div>
            </div>
          </div>

          <!-- 3. Mini Sparkline Card -->
          <div v-else-if="node.type === 'sparkline'" class="scada-spark-card">
            <div class="spark-top num-tabular">
              <span>{{ node.label }} ({{ node.deviceAddr || '未绑定' }})</span>
              <strong>{{ getNodeMetric(node) }} {{ nodeTerm(node) ? node.unit : '' }}</strong>
            </div>
            <svg viewBox="0 0 150 40" class="spark-svg">
              <polyline
                :points="buildSparklinePoints(node)"
                fill="none"
                stroke="#2563EB"
                stroke-width="2"
                stroke-linecap="round"
              />
            </svg>
          </div>

          <!-- 4. Status / Alert Tag -->
          <div
            v-else-if="node.type === 'alarm_tag'"
            class="scada-alarm-card"
            :class="
              !nodeTerm(node) || nodeTerm(node).onlineStatus !== 'online'
                ? 'is-offline'
                : nodeTerm(node).alarmActive
                  ? 'is-alarm'
                  : 'is-normal'
            "
          >
            <span class="alarm-dot"></span>
            <div>
              <div class="alarm-main-text">
                <template v-if="!nodeTerm(node)">
                  {{ resolveNodeBinding(node).reason }}
                </template>
                <template v-else>
                  {{
                    nodeTerm(node).onlineStatus !== 'online'
                      ? `设备离线 (${node.deviceAddr})`
                      : nodeTerm(node).alarmActive
                        ? nodeTerm(node).alarmMessage || '出水压力超限告警'
                        : '现场运行平稳 · 无告警'
                  }}
                </template>
              </div>
              <div v-if="nodeTerm(node)" class="alarm-sub-ts">
                {{ node.deviceAddr }} · 上报于 {{ shortTs(nodeTerm(node).lastSeenAt) }}
              </div>
            </div>
          </div>

          <!-- 5. Clean Remote Control Panel (Visibly shows bound deviceAddr + protocol badge, NEVER falls back!) -->
          <div
            v-else-if="node.type === 'scada_control'"
            class="scada-ctrl-card"
            :class="{ 'is-locked': nodeControlLock(node).locked }"
            @pointerdown.stop="editMode ? onNodePointerDown($event, idx) : null"
          >
            <div class="scada-ctrl-head">
              <div class="ctrl-title-meta">
                <strong>{{ node.label }}</strong>
                <span class="badge badge-offline code-text">{{ node.deviceAddr || '未绑定' }}</span>
                <span v-if="nodeTerm(node)" class="badge badge-info">
                  {{ nodeTerm(node).protocolVersion }}
                </span>
              </div>
              <span class="badge" :class="nodeReceiptBadgeClass(node)">
                {{ nodeReceiptDisplayLabel(node) }}
              </span>
            </div>

            <div class="scada-ctrl-btns">
              <button
                type="button"
                class="btn btn-xs btn-success"
                :disabled="nodeControlLock(node).locked || editMode || busyCmd"
                @click="issueScadaCmd(node, 1, false)"
              >
                启动水泵
              </button>
              <button
                type="button"
                class="btn btn-xs btn-danger"
                :disabled="nodeControlLock(node).locked || editMode || busyCmd"
                @click="issueScadaCmd(node, 0, false)"
              >
                停止水泵
              </button>

              <!-- Setpoint controls shown ONLY when bound device protocol supports set_pressure (#7) -->
              <template v-if="nodeSupportsSetPressure(node)">
                <input
                  type="number"
                  step="0.02"
                  min="0.1"
                  max="1.2"
                  class="input num-tabular scada-sp-input"
                  v-model.number="scadaSetpoint"
                  :disabled="nodeControlLock(node).locked || editMode"
                  aria-label="目标压力设定"
                />
                <button
                  type="button"
                  class="btn btn-xs btn-primary"
                  :disabled="nodeControlLock(node).locked || editMode || busyCmd"
                  @click="issueScadaCmd(node, 1, true)"
                >
                  设压(MPa)
                </button>
              </template>
              <span v-else-if="nodeTerm(node)" class="legacy-no-sp-tag">
                老协议仅支持启停
              </span>
            </div>

            <div v-if="nodeControlLock(node).locked" class="scada-lock-hint">
              {{ nodeControlLock(node).reason }}
            </div>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, watch } from 'vue';
import {
  store,
  RECEIPT_META,
  normalizeAddr,
  visibleTerminals,
  getTerminalCapabilities,
  getControlLockState,
  formatReceiptBadgeText,
  dispatchTerminalCommand,
  apiRequest,
  pushToast,
  formatMetricNumber,
  formatDateTime
} from '../store/platformStore.js';

const canvasRef = ref(null);
const editMode = ref(false);
const savingCanvas = ref(false);
const addNodeType = ref('live_readout');
const newNodeDeviceAddr = ref('');
const customBgDataUrl = ref(store.layouts.canvas?.backgroundDataUrl || '');

const draggingIdx = ref(-1);
const dragOffset = ref({ dx: 0, dy: 0 });
const scadaSetpoint = ref(0.48);
const busyCmd = ref(false);

const MAX_BG_BYTES = 5 * 1024 * 1024;
const ALLOWED_RASTER_MIMES = ['image/png', 'image/jpeg', 'image/webp'];

function defaultFirstVisibleAddr() {
  return visibleTerminals.value[0]?.deviceAddr || '0x0101';
}

function createDefaultScadaNodes() {
  const addr = defaultFirstVisibleAddr();
  return [
    { id: 'sn-lamp', type: 'tri_state_lamp', label: '主水泵运行状态', x: 6, y: 13, deviceAddr: addr },
    { id: 'sn-pres', type: 'live_readout', label: '主管出水压力', metricKey: 'pressure', unit: 'MPa', x: 30, y: 11, deviceAddr: addr },
    { id: 'sn-flow', type: 'sparkline', label: '瞬时流量走势', metricKey: 'flow_rate', unit: 'm³/h', x: 53, y: 11, deviceAddr: addr },
    { id: 'sn-alarm', type: 'alarm_tag', label: '现场告警状态', x: 75, y: 12, deviceAddr: addr },
    { id: 'sn-ctrl', type: 'scada_control', label: '主泵远程控制', x: 3, y: 65, deviceAddr: addr }
  ];
}

const scadaNodes = ref(
  Array.isArray(store.layouts.canvas?.nodes) && store.layouts.canvas.nodes.length > 0
    ? JSON.parse(JSON.stringify(store.layouts.canvas.nodes))
    : createDefaultScadaNodes()
);

watch(
  () => store.layouts.canvas,
  (val) => {
    if (Array.isArray(val?.nodes) && val.nodes.length > 0) {
      scadaNodes.value = JSON.parse(JSON.stringify(val.nodes));
    }
    if (val?.backgroundDataUrl !== undefined) {
      customBgDataUrl.value = val.backgroundDataUrl || '';
    }
  }
);

function isDeviceInVisibleScope(addr) {
  const norm = normalizeAddr(addr);
  return Boolean(norm && visibleTerminals.value.some((t) => t.deviceAddr === norm));
}

/**
 * Strict Node Binding Resolution (#1):
 * NEVER falls back to selectedTerminal / focusTerm when unbound, filtered out by RBAC, or deleted!
 */
function resolveNodeBinding(node) {
  const boundAddr = node?.deviceAddr ? normalizeAddr(node.deviceAddr) : '';
  if (!boundAddr) {
    return {
      status: 'unbound',
      terminal: null,
      locked: true,
      reason: '组件未绑定设备 · 请在编辑画面中指定设备'
    };
  }
  const found = visibleTerminals.value.find((t) => t.deviceAddr === boundAddr) || null;
  if (!found) {
    return {
      status: 'missing_or_forbidden',
      terminal: null,
      boundAddr,
      locked: true,
      reason: `绑定设备 (${boundAddr}) 不在当前账号权限范围或不存在 · 已禁止控制`
    };
  }
  const lock = getControlLockState(found);
  return {
    status: 'ok',
    terminal: found,
    boundAddr,
    locked: lock.locked,
    reason: lock.reason
  };
}

function nodeTerm(node) {
  return resolveNodeBinding(node).terminal;
}

function nodeControlLock(node) {
  const res = resolveNodeBinding(node);
  return { locked: res.locked, reason: res.reason };
}

function nodeSupportsSetPressure(node) {
  const t = nodeTerm(node);
  if (!t) return false;
  return getTerminalCapabilities(t).supportsSetPressure;
}

const anyBoundPumpRunning = computed(() => {
  return scadaNodes.value.some((n) => {
    const t = nodeTerm(n);
    return t && t.onlineStatus === 'online' && Number(t.latestMetrics?.pump_running ?? 0) > 0;
  });
});

const pumpStrokeColor = computed(() => {
  const firstTerm = scadaNodes.value.map((n) => nodeTerm(n)).find(Boolean);
  if (!firstTerm || firstTerm.onlineStatus !== 'online') return '#94A3B8';
  if (firstTerm.alarmActive) return '#EF4444';
  return anyBoundPumpRunning.value ? '#10B981' : '#F59E0B';
});

function getLampStateClass(node) {
  const t = nodeTerm(node);
  if (!t || t.onlineStatus !== 'online') return 'lamp-offline';
  if (t.alarmActive) return 'lamp-alarm';
  return 'lamp-online';
}

function getLampStateText(node) {
  const bind = resolveNodeBinding(node);
  if (!bind.terminal) return bind.status === 'unbound' ? '未绑定设备' : '无权限或不存在';
  const t = bind.terminal;
  if (t.onlineStatus !== 'online') return '离线失联';
  if (t.alarmActive) return '异常告警';
  return Number(t.latestMetrics?.pump_running ?? 0) > 0 ? '正常运行中' : '在线待机';
}

function nodeReceipt(node) {
  const addr = nodeTerm(node)?.deviceAddr;
  return (addr && store.latestReceiptsByDevice[addr]) || null;
}

function nodeReceiptDisplayLabel(node) {
  const bind = resolveNodeBinding(node);
  if (!bind.terminal) return bind.status === 'unbound' ? '未绑定·已禁控' : '无权限·已禁控';
  if (bind.locked) return '设备离线·已禁控';
  return formatReceiptBadgeText(nodeReceipt(node), '可远程操作');
}

function nodeReceiptBadgeClass(node) {
  if (nodeControlLock(node).locked) return 'badge-offline';
  const r = nodeReceipt(node);
  if (!r) return 'badge-info';
  return RECEIPT_META[r.receiptStatus]?.badgeClass || 'badge-info';
}

function getNodeMetric(node) {
  const t = nodeTerm(node);
  if (!t) return '—';
  const val = t.latestMetrics?.[node.metricKey || 'pressure'];
  return formatMetricNumber(val, '—');
}

function shortTs(iso) {
  if (!iso) return '-';
  return formatDateTime(iso).slice(11) || formatDateTime(iso);
}

function buildSparklinePoints(node) {
  const t = nodeTerm(node);
  if (!t) return '4,22 146,22';
  const metricKey = node.metricKey || 'pressure';
  const hist = store.historyByDevice[t.deviceAddr] || [];
  const curVal = Number(t.latestMetrics?.[metricKey] ?? 0);
  const vals = hist.length >= 2
    ? hist.slice(-20).map((h) => Number(h[metricKey] ?? curVal))
    : [curVal, curVal];
  const min = Math.min(...vals);
  const max = Math.max(...vals);
  const span = Math.max(0.02, max - min);
  return vals
    .map((v, i) => {
      const x = 4 + (i / Math.max(1, vals.length - 1)) * 142;
      const y = 34 - ((v - min) / span) * 26;
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(' ');
}

function toggleEditMode() {
  editMode.value = !editMode.value;
  if (editMode.value && !newNodeDeviceAddr.value) {
    newNodeDeviceAddr.value = visibleTerminals.value[0]?.deviceAddr || '';
  }
}

/* ---------- Strict Raster-Only Background Upload (Blocks SVG XSS & >5MB — #32 item 3.6) ---------- */
function onBackgroundUpload(evt) {
  const file = evt.target.files?.[0];
  evt.target.value = '';
  if (!file) return;

  const lowerName = String(file.name || '').toLowerCase();
  if (lowerName.endsWith('.svg') || file.type === 'image/svg+xml' || !ALLOWED_RASTER_MIMES.includes(file.type)) {
    pushToast('安全限制：仅支持上传 PNG、JPG 或 WebP 位图，禁止上传 SVG 文件', 'error');
    return;
  }
  if (file.size > MAX_BG_BYTES) {
    pushToast('底图文件大小不能超过 5MB', 'error');
    return;
  }

  const reader = new FileReader();
  reader.onload = () => {
    const resultStr = String(reader.result || '');
    if (!/^data:image\/(png|jpeg|webp);base64,/i.test(resultStr)) {
      pushToast('图片格式校验未通过，请上传标准 PNG/JPG/WebP 图片', 'error');
      return;
    }
    customBgDataUrl.value = resultStr;
    pushToast(`已载入底图「${file.name}」，可拖拽组件调整位置`, 'success');
  };
  reader.readAsDataURL(file);
}

function restoreBuiltInSvgBg() {
  customBgDataUrl.value = '';
  pushToast('已恢复默认泵站工艺流程图', 'info');
}

function onNodePointerDown(evt, idx) {
  if (!editMode.value || !canvasRef.value) return;
  const rect = canvasRef.value.getBoundingClientRect();
  const node = scadaNodes.value[idx];
  const pointerXPct = ((evt.clientX - rect.left) / rect.width) * 100;
  const pointerYPct = ((evt.clientY - rect.top) / rect.height) * 100;
  draggingIdx.value = idx;
  dragOffset.value = {
    dx: pointerXPct - node.x,
    dy: pointerYPct - node.y
  };
}

function onPointerMove(evt) {
  if (draggingIdx.value < 0 || !editMode.value || !canvasRef.value) return;
  const rect = canvasRef.value.getBoundingClientRect();
  const rawX = ((evt.clientX - rect.left) / rect.width) * 100 - dragOffset.value.dx;
  const rawY = ((evt.clientY - rect.top) / rect.height) * 100 - dragOffset.value.dy;
  const node = scadaNodes.value[draggingIdx.value];
  node.x = Number(Math.max(1, Math.min(78, rawX)).toFixed(1));
  node.y = Number(Math.max(2, Math.min(82, rawY)).toFixed(1));
}

function onPointerUp() {
  draggingIdx.value = -1;
}

function addScadaNode() {
  if (!newNodeDeviceAddr.value) {
    pushToast('请先在下拉框中选择新组件要绑定的目标设备', 'error');
    return;
  }
  const presets = {
    live_readout: { label: '供电电压', metricKey: 'voltage', unit: 'V' },
    tri_state_lamp: { label: '水泵状态指示' },
    sparkline: { label: '压力变化走势', metricKey: 'pressure', unit: 'MPa' },
    alarm_tag: { label: '现场运行状态牌' },
    scada_control: { label: '远程控制面板' }
  };
  scadaNodes.value.push({
    id: `sn-${Date.now().toString().slice(-5)}`,
    type: addNodeType.value,
    ...presets[addNodeType.value],
    deviceAddr: normalizeAddr(newNodeDeviceAddr.value),
    x: 22 + (scadaNodes.value.length % 4) * 8,
    y: 34 + (scadaNodes.value.length % 3) * 8
  });
}

function removeNode(idx) {
  scadaNodes.value.splice(idx, 1);
}

async function saveScadaLayout() {
  const unbound = scadaNodes.value.find((n) => !n.deviceAddr);
  if (unbound) {
    pushToast(`组件「${unbound.label}」尚未绑定设备，请绑定后再保存画面`, 'error');
    return;
  }
  savingCanvas.value = true;
  try {
    const configJson = {
      nodes: scadaNodes.value,
      backgroundDataUrl: customBgDataUrl.value
    };
    store.layouts.canvas = JSON.parse(JSON.stringify(configJson));
    await apiRequest('/api/v1/layouts', {
      method: 'POST',
      body: {
        layoutKey: 'default_pump_scada',
        layout_key: 'default_pump_scada',
        mode: 'scada',
        title: '泵站工艺监控画面',
        configJson
      }
    });
    pushToast('工艺画面及组件设备绑定已保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  } finally {
    savingCanvas.value = false;
  }
}

async function issueScadaCmd(node, pumpSwitch, isSetpoint = false) {
  const bind = resolveNodeBinding(node);
  if (!bind.terminal || bind.locked) {
    pushToast(`已拦截：${bind.reason}`, 'error');
    return;
  }
  busyCmd.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: bind.terminal,
      actionLabel: isSetpoint
        ? `设定目标压力 ${scadaSetpoint.value} MPa`
        : pumpSwitch
          ? '启动水泵'
          : '停止水泵',
      cmdHex: node?.cmdHex,
      pumpSwitch,
      targetPressure: scadaSetpoint.value,
      isSetpoint
    });
  } finally {
    busyCmd.value = false;
  }
}
</script>

<style scoped>
.scada-page {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.scada-header-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  padding: 14px 22px;
  flex-wrap: wrap;
}

.scada-bar-left {
  display: flex;
  align-items: baseline;
  gap: 12px;
  flex-wrap: wrap;
}

.scada-station-title {
  font-size: 15.5px;
  font-weight: 700;
  color: var(--text-primary);
}

.scada-binding-note {
  font-size: 13px;
  color: var(--text-muted);
}

.scada-bar-right {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.upload-bg-label {
  cursor: pointer;
}

.scada-stage-card {
  padding: 16px;
  overflow-x: auto;
}

.scada-stage {
  position: relative;
  width: 100%;
  min-width: 840px;
  aspect-ratio: 1200 / 600;
  max-height: 70vh;
  background: linear-gradient(180deg, #f8fafc 0%, #f1f5f9 100%);
  border: 1px solid var(--border-light);
  border-radius: 10px;
  overflow: hidden;
  user-select: none;
}

.scada-stage.show-grid {
  background-image:
    linear-gradient(rgba(37, 99, 235, 0.08) 1px, transparent 1px),
    linear-gradient(90deg, rgba(37, 99, 235, 0.08) 1px, transparent 1px),
    linear-gradient(180deg, #f8fafc 0%, #f1f5f9 100%);
  background-size: 40px 40px, 40px 40px, 100% 100%;
}

.builtin-process-svg,
.custom-bg-img {
  width: 100%;
  height: 100%;
  object-fit: contain;
  display: block;
  pointer-events: none;
}

@keyframes spinImpeller {
  from { transform: rotate(0deg); }
  to { transform: rotate(360deg); }
}

.impeller-spin {
  animation: spinImpeller 1.6s linear infinite;
}

.scada-node {
  position: absolute;
  z-index: 10;
}

.scada-node.node-editing {
  cursor: move;
  outline: 1.5px dashed var(--primary);
  outline-offset: 2px;
  border-radius: 10px;
}

.scada-node.node-dragging {
  z-index: 30;
}

.node-edit-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 6px;
  padding: 4px 8px;
  background: var(--primary);
  color: #ffffff;
  font-size: 11.5px;
  border-radius: 8px 8px 0 0;
}

.node-bind-select {
  background: #ffffff;
  color: var(--text-primary);
  border: none;
  border-radius: 4px;
  font-size: 11.5px;
  padding: 2px 6px;
  max-width: 180px;
}

.node-del-btn {
  background: transparent;
  border: none;
  color: #fee2e2;
  cursor: pointer;
  font-size: 11.5px;
  white-space: nowrap;
}

.bound-addr-chip {
  font-size: 11px;
  padding: 1px 6px;
  border-radius: 4px;
  background: var(--bg-muted);
  color: var(--text-secondary);
}

/* 1. Readout Card */
.scada-readout-card {
  min-width: 170px;
  padding: 10px 14px;
  background: rgba(255, 255, 255, 0.96);
  border: 1px solid var(--border-light);
  border-radius: 10px;
  box-shadow: 0 4px 14px rgba(15, 23, 42, 0.07);
}

.readout-top-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.readout-label {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-muted);
}

.readout-val-row {
  display: flex;
  align-items: baseline;
  gap: 5px;
  margin: 2px 0;
}

.readout-num {
  font-size: 22px;
  font-weight: 700;
  color: var(--text-primary);
}

.readout-unit {
  font-size: 12.5px;
  color: var(--text-secondary);
}

.readout-ts {
  font-size: 11px;
  color: #94a3b8;
}

/* 2. Lamp Card */
.scada-lamp-card {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 14px;
  background: rgba(255, 255, 255, 0.96);
  border: 1px solid var(--border-light);
  border-radius: 999px;
  box-shadow: 0 4px 12px rgba(15, 23, 42, 0.06);
}

.industrial-lamp {
  width: 14px;
  height: 14px;
  border-radius: 50%;
  flex-shrink: 0;
}

.lamp-online {
  background: #10b981;
  box-shadow: 0 0 0 4px rgba(16, 185, 129, 0.2);
}

.lamp-offline {
  background: #94a3b8;
}

@keyframes redLampPulse {
  0%, 100% {
    background: #ef4444;
    box-shadow: 0 0 0 5px rgba(239, 68, 68, 0.25);
  }
  50% {
    background: #fca5a5;
    box-shadow: 0 0 0 1px rgba(239, 68, 68, 0.1);
  }
}

.lamp-alarm {
  animation: redLampPulse 0.9s infinite ease-in-out;
}

.lamp-title {
  font-size: 12.5px;
  font-weight: 600;
  color: var(--text-primary);
  display: flex;
  align-items: center;
  gap: 6px;
}

.lamp-status-label {
  font-size: 11.5px;
  color: var(--text-muted);
}

/* 3. Sparkline Card */
.scada-spark-card {
  width: 205px;
  padding: 10px 12px;
  background: rgba(255, 255, 255, 0.96);
  border: 1px solid var(--border-light);
  border-radius: 10px;
  box-shadow: 0 4px 14px rgba(15, 23, 42, 0.07);
}

.spark-top {
  display: flex;
  justify-content: space-between;
  font-size: 12px;
  color: var(--text-secondary);
  margin-bottom: 4px;
}

.spark-top strong {
  color: var(--primary);
}

.spark-svg {
  width: 100%;
  height: 38px;
  background: var(--bg-subtle);
  border-radius: 6px;
}

/* 4. Status / Alarm Tag */
.scada-alarm-card {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 14px;
  border-radius: 10px;
  background: rgba(255, 255, 255, 0.96);
  border: 1px solid var(--border-light);
  box-shadow: 0 4px 12px rgba(15, 23, 42, 0.06);
}

.alarm-dot {
  width: 10px;
  height: 10px;
  border-radius: 50%;
  flex-shrink: 0;
}

.scada-alarm-card.is-normal .alarm-dot {
  background: var(--green);
}

.scada-alarm-card.is-offline {
  background: #f8fafc;
}
.scada-alarm-card.is-offline .alarm-dot {
  background: #94a3b8;
}

.scada-alarm-card.is-alarm {
  background: var(--red-bg);
  border-color: var(--red-border);
  color: var(--red-text);
}
.scada-alarm-card.is-alarm .alarm-dot {
  background: var(--red);
}

.alarm-main-text {
  font-size: 13px;
  font-weight: 600;
}

.alarm-sub-ts {
  font-size: 11px;
  color: var(--text-muted);
}

/* 5. Control Card */
.scada-ctrl-card {
  min-width: 240px;
  max-width: 310px;
  padding: 10px 12px;
  background: rgba(255, 255, 255, 0.98);
  border: 1px solid var(--border-light);
  border-radius: 10px;
  box-shadow: 0 6px 18px rgba(15, 23, 42, 0.09);
}

.scada-ctrl-card.is-locked {
  background: #f8fafc;
  border-color: #cbd5e1;
}

.scada-ctrl-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  margin-bottom: 8px;
  flex-wrap: wrap;
}

.ctrl-title-meta {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
}

.scada-ctrl-btns {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-wrap: wrap;
}

.scada-sp-input {
  width: 66px;
  padding: 3px 6px;
  font-size: 12.5px;
}

.legacy-no-sp-tag {
  font-size: 11.5px;
  color: var(--text-muted);
  padding: 2px 6px;
  background: var(--bg-subtle);
  border-radius: 4px;
}

.scada-lock-hint {
  margin-top: 8px;
  font-size: 12px;
  color: var(--amber-text);
  font-weight: 500;
}
</style>
