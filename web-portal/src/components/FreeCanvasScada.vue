<template>
  <div class="scada-page">
    <!-- Clean Header Bar: Pure Monitoring Mode by default; Editor tools tucked behind 编辑画面 -->
    <section class="card scada-header-card">
      <div class="scada-bar-left">
        <label for="scada-device-select" class="picker-label">当前监控设备：</label>
        <select
          id="scada-device-select"
          class="select device-select"
          v-model="store.selectedTerminalAddr"
        >
          <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
            {{ t.name }}（编号 {{ t.deviceAddr }}）
          </option>
        </select>

        <span v-if="focusTerm" class="badge" :class="focusBadgeClass">
          {{ focusStatusLabel }}
        </span>
      </div>

      <div class="scada-bar-right">
        <!-- Editor Controls (Visible ONLY when editMode is ON) -->
        <template v-if="editMode">
          <label class="btn btn-sm upload-bg-label" title="上传现场设备照片或工艺底图">
            <span>上传自定义底图</span>
            <input
              type="file"
              accept=".png,.jpg,.jpeg,.svg,image/*"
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

          <select class="select btn-sm" style="width: auto; min-width: 160px" v-model="addNodeType">
            <option value="live_readout">+ 实时数值卡片</option>
            <option value="tri_state_lamp">+ 运行状态指示灯</option>
            <option value="sparkline">+ 迷你趋势曲线</option>
            <option value="alarm_tag">+ 告警提示牌</option>
            <option value="scada_control">+ 远程控制面板</option>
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
          @click="editMode = !editMode"
        >
          {{ editMode ? '完成编辑' : '编辑画面' }}
        </button>
      </div>
    </section>

    <!-- Offline Protection Notice Banner (Only shown when selected device is offline or disconnected) -->
    <div v-if="controlLock.locked" class="blind-control-lock-banner">
      <span>⚠</span>
      <span>{{ controlLock.reason }}（最后上报时间：{{ formatDateTime(focusTerm?.lastSeenAt) }}）</span>
    </div>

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
        <!-- Custom Uploaded Background -->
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

          <!-- Subtle Diagram Title -->
          <text x="36" y="42" fill="#64748B" font-size="14" font-weight="600">
            泵站标准供水工艺流程 · {{ focusTerm?.name || '现场站点' }}
          </text>

          <!-- 1. Raw Water Intake Tank (Left) -->
          <rect x="60" y="240" width="175" height="230" rx="8" fill="#FFFFFF" stroke="#94A3B8" stroke-width="2.5" />
          <rect x="66" y="310" width="163" height="154" rx="4" fill="url(#lightWaterFill)" />
          <line x1="66" y1="310" x2="229" y2="310" stroke="#2563EB" stroke-width="1.8" stroke-dasharray="6 4" />
          <text x="147" y="278" text-anchor="middle" fill="#334155" font-size="14" font-weight="600">原水进水池</text>

          <!-- Suction Pipe -->
          <rect x="235" y="388" width="188" height="20" rx="2" fill="#E2E8F0" stroke="#94A3B8" stroke-width="1.8" />
          <rect
            v-if="isPumpFlowing"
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
            <g :class="{ 'impeller-spin': isPumpFlowing }">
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
            v-if="isPumpFlowing"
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

          <!-- 5. Outlet Water Tower (Right) -->
          <rect x="945" y="155" width="188" height="315" rx="8" fill="#FFFFFF" stroke="#94A3B8" stroke-width="2.5" />
          <rect x="951" y="245" width="176" height="219" rx="4" fill="url(#lightWaterFill)" />
          <text x="1039" y="192" text-anchor="middle" fill="#334155" font-size="14" font-weight="600">高位供水调蓄塔</text>
        </svg>

        <!-- Clean Floating SCADA Cards -->
        <div
          v-for="(node, idx) in scadaNodes"
          :key="node.id"
          class="scada-node"
          :class="{ 'node-editing': editMode, 'node-dragging': draggingIdx === idx }"
          :style="{ left: `${node.x}%`, top: `${node.y}%` }"
          @pointerdown="onNodePointerDown($event, idx)"
        >
          <!-- Edit Mode Header (Hidden in Pure Monitoring Mode!) -->
          <div v-if="editMode" class="node-edit-header">
            <span>可拖拽移动</span>
            <button type="button" class="node-del-btn" @pointerdown.stop @click="removeNode(idx)">删除</button>
          </div>

          <!-- 1. Live Value Card -->
          <div v-if="node.type === 'live_readout'" class="scada-readout-card">
            <div class="readout-label">{{ node.label }}</div>
            <div class="readout-val-row num-tabular">
              <span class="readout-num">{{ getNodeMetric(node) }}</span>
              <span class="readout-unit">{{ node.unit }}</span>
            </div>
            <div class="readout-ts">
              {{ nodeTerm(node)?.onlineStatus === 'online' ? '实时更新' : '离线记录' }} · {{ shortTs(nodeTerm(node)?.lastSeenAt) }}
            </div>
          </div>

          <!-- 2. Multi-State Indicator Lamp -->
          <div v-else-if="node.type === 'tri_state_lamp'" class="scada-lamp-card">
            <span class="industrial-lamp" :class="getLampStateClass(node)"></span>
            <div>
              <div class="lamp-title">{{ node.label }}</div>
              <div class="lamp-status-label">{{ getLampStateText(node) }}</div>
            </div>
          </div>

          <!-- 3. Mini Sparkline Card -->
          <div v-else-if="node.type === 'sparkline'" class="scada-spark-card">
            <div class="spark-top num-tabular">
              <span>{{ node.label }}</span>
              <strong>{{ getNodeMetric(node) }} {{ node.unit }}</strong>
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
              nodeTerm(node)?.onlineStatus !== 'online'
                ? 'is-offline'
                : nodeTerm(node)?.alarmActive
                  ? 'is-alarm'
                  : 'is-normal'
            "
          >
            <span class="alarm-dot"></span>
            <div>
              <div class="alarm-main-text">
                {{
                  nodeTerm(node)?.onlineStatus !== 'online'
                    ? '设备通讯离线'
                    : nodeTerm(node)?.alarmActive
                      ? nodeTerm(node).alarmMessage || '出水压力超限告警'
                      : '现场运行平稳 · 无告警'
                }}
              </div>
              <div class="alarm-sub-ts">上报于 {{ shortTs(nodeTerm(node)?.lastSeenAt) }}</div>
            </div>
          </div>

          <!-- 5. Clean Remote Control Panel -->
          <div
            v-else-if="node.type === 'scada_control'"
            class="scada-ctrl-card"
            :class="{ 'is-locked': nodeControlLock(node).locked }"
            @pointerdown.stop="editMode ? onNodePointerDown($event, idx) : null"
          >
            <div class="scada-ctrl-head">
              <strong>{{ node.label }}</strong>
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
  visibleTerminals,
  selectedTerminal,
  getControlLockState,
  dispatchTerminalCommand,
  apiRequest,
  pushToast,
  formatDateTime
} from '../store/platformStore.js';

const canvasRef = ref(null);
const editMode = ref(false); // Pure Monitoring Mode by default!
const savingCanvas = ref(false);
const addNodeType = ref('live_readout');
const customBgDataUrl = ref(store.layouts.canvas?.backgroundDataUrl || '');

const draggingIdx = ref(-1);
const dragOffset = ref({ dx: 0, dy: 0 });
const scadaSetpoint = ref(0.48);
const busyCmd = ref(false);

function createDefaultScadaNodes() {
  return [
    { id: 'sn-temp', type: 'live_readout', label: '出水温度', metricKey: 'temperature', unit: '℃', x: 18, y: 14 },
    { id: 'sn-pres', type: 'live_readout', label: '主管出水压力', metricKey: 'pressure', unit: 'MPa', x: 39, y: 14 },
    { id: 'sn-flow', type: 'sparkline', label: '瞬时流量走势', metricKey: 'flow_rate', unit: 'm³/h', x: 59, y: 13 },
    { id: 'sn-alarm', type: 'alarm_tag', label: '现场告警状态', x: 5, y: 81 },
    { id: 'sn-lamp', type: 'tri_state_lamp', label: '主水泵运行状态', x: 31, y: 81 },
    { id: 'sn-ctrl', type: 'scada_control', label: '远程启停与压力设定', x: 58, y: 74 }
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

const focusTerm = selectedTerminal;
const controlLock = computed(() => getControlLockState(focusTerm.value));

const focusBadgeClass = computed(() => {
  if (!focusTerm.value || focusTerm.value.onlineStatus !== 'online') return 'badge-offline';
  if (focusTerm.value.alarmActive) return 'badge-alarm';
  return 'badge-online';
});

const focusStatusLabel = computed(() => {
  if (!focusTerm.value || focusTerm.value.onlineStatus !== 'online') return '当前离线';
  if (focusTerm.value.alarmActive) return '当前告警';
  return '运行正常';
});

const isPumpFlowing = computed(() => {
  return (
    focusTerm.value?.onlineStatus === 'online' &&
    Number(focusTerm.value?.latestMetrics?.pump_running ?? 0) > 0
  );
});

const pumpStrokeColor = computed(() => {
  if (!focusTerm.value || focusTerm.value.onlineStatus !== 'online') return '#94A3B8';
  if (focusTerm.value.alarmActive) return '#EF4444';
  return isPumpFlowing.value ? '#10B981' : '#F59E0B';
});

function nodeTerm(node) {
  if (node?.deviceAddr) {
    const found = visibleTerminals.value.find((t) => t.deviceAddr === node.deviceAddr);
    if (found) return found;
  }
  return focusTerm.value;
}

function nodeControlLock(node) {
  return getControlLockState(nodeTerm(node));
}

function getLampStateClass(node) {
  const t = nodeTerm(node);
  if (!t || t.onlineStatus !== 'online') return 'lamp-offline';
  if (t.alarmActive) return 'lamp-alarm';
  return 'lamp-online';
}

function getLampStateText(node) {
  const t = nodeTerm(node);
  if (!t || t.onlineStatus !== 'online') return '离线失联';
  if (t.alarmActive) return '异常告警';
  return Number(t.latestMetrics?.pump_running ?? 0) > 0 ? '正常运行中' : '在线待机';
}

function nodeReceipt(node) {
  const addr = nodeTerm(node)?.deviceAddr;
  return (addr && store.latestReceiptsByDevice[addr]) || null;
}

function nodeReceiptDisplayLabel(node) {
  if (nodeControlLock(node).locked) return '设备离线·已禁控';
  const r = nodeReceipt(node);
  if (!r) return '可远程操作';
  return RECEIPT_META[r.receiptStatus]?.label || r.receiptLabel;
}

function nodeReceiptBadgeClass(node) {
  if (nodeControlLock(node).locked) return 'badge-offline';
  const r = nodeReceipt(node);
  if (!r) return 'badge-info';
  return RECEIPT_META[r.receiptStatus]?.badgeClass || 'badge-info';
}

function getNodeMetric(node) {
  const t = nodeTerm(node);
  const val = t?.latestMetrics?.[node.metricKey || 'pressure'];
  return val !== undefined && val !== null ? val : '-';
}

function shortTs(iso) {
  if (!iso) return '-';
  return formatDateTime(iso).slice(11) || formatDateTime(iso);
}

function buildSparklinePoints(node) {
  const t = nodeTerm(node);
  const metricKey = node.metricKey || 'pressure';
  const addr = t?.deviceAddr;
  const hist = (addr && store.historyByDevice[addr]) || [];
  const vals = hist.length >= 2
    ? hist.slice(-20).map((h) => Number(h[metricKey] ?? 0))
    : [100, 103, 101, 105, Number(t?.latestMetrics?.[metricKey] ?? 104)];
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

function onBackgroundUpload(evt) {
  const file = evt.target.files?.[0];
  if (!file) return;
  const reader = new FileReader();
  reader.onload = () => {
    customBgDataUrl.value = String(reader.result || '');
    pushToast(`已载入底图「${file.name}」，可拖拽卡片对齐设备位置`, 'success');
  };
  reader.readAsDataURL(file);
  evt.target.value = '';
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
  node.x = Number(Math.max(1, Math.min(80, rawX)).toFixed(1));
  node.y = Number(Math.max(2, Math.min(82, rawY)).toFixed(1));
}

function onPointerUp() {
  draggingIdx.value = -1;
}

function addScadaNode() {
  const presets = {
    live_readout: { label: '供电电压', metricKey: 'voltage', unit: 'V' },
    tri_state_lamp: { label: '辅泵状态指示' },
    sparkline: { label: '压力变化走势', metricKey: 'pressure', unit: 'MPa' },
    alarm_tag: { label: '现场运行状态牌' },
    scada_control: { label: '辅泵远程控制' }
  };
  scadaNodes.value.push({
    id: `sn-${Date.now().toString().slice(-5)}`,
    type: addNodeType.value,
    ...presets[addNodeType.value],
    x: 24 + (scadaNodes.value.length % 4) * 8,
    y: 34 + (scadaNodes.value.length % 3) * 8
  });
}

function removeNode(idx) {
  scadaNodes.value.splice(idx, 1);
}

async function saveScadaLayout() {
  savingCanvas.value = true;
  try {
    const configJson = {
      nodes: scadaNodes.value,
      backgroundDataUrl: customBgDataUrl.value
    };
    store.layouts.canvas = JSON.parse(JSON.stringify(configJson));
    if (store.apiConnected) {
      await apiRequest('/api/v1/layouts', {
        method: 'POST',
        body: {
          layoutKey: 'default_scada_canvas',
          mode: 'canvas',
          title: '泵站工艺监控画面',
          configJson
        }
      });
    }
    pushToast('工艺画面排版已保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  } finally {
    savingCanvas.value = false;
  }
}

async function issueScadaCmd(node, pumpSwitch, isSetpoint = false) {
  const targetTerm = nodeTerm(node);
  if (!targetTerm) return;
  busyCmd.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: targetTerm,
      actionLabel: isSetpoint
        ? `设定目标压力 ${scadaSetpoint.value} MPa`
        : pumpSwitch
          ? '启动水泵'
          : '停止水泵',
      cmdHex: node?.cmdHex,
      pumpSwitch,
      targetPressure: scadaSetpoint.value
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

.scada-bar-left,
.scada-bar-right {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.picker-label {
  font-size: 14px;
  font-weight: 600;
  color: var(--text-secondary);
}

.device-select {
  width: auto;
  min-width: 240px;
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
  min-width: 820px;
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

/* Floating Cards on Canvas */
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
  padding: 3px 8px;
  background: var(--primary);
  color: #ffffff;
  font-size: 11.5px;
  border-radius: 8px 8px 0 0;
}

.node-del-btn {
  background: transparent;
  border: none;
  color: #fee2e2;
  cursor: pointer;
  font-size: 11.5px;
}

/* 1. Readout Card */
.scada-readout-card {
  min-width: 158px;
  padding: 10px 14px;
  background: rgba(255, 255, 255, 0.96);
  border: 1px solid var(--border-light);
  border-radius: 10px;
  box-shadow: 0 4px 14px rgba(15, 23, 42, 0.07);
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
}

.lamp-status-label {
  font-size: 11.5px;
  color: var(--text-muted);
}

/* 3. Sparkline Card */
.scada-spark-card {
  width: 196px;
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
  min-width: 295px;
  padding: 12px 14px;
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
  gap: 10px;
  font-size: 13px;
  margin-bottom: 10px;
}

.scada-ctrl-btns {
  display: flex;
  align-items: center;
  gap: 6px;
}

.scada-sp-input {
  width: 72px;
  padding: 4px 8px;
  font-size: 13px;
}

.scada-lock-hint {
  margin-top: 8px;
  font-size: 12px;
  color: var(--amber-text);
  font-weight: 500;
}
</style>
