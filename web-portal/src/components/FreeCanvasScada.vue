<template>
  <div class="scada-page">
    <!-- Top SCADA Control Bar -->
    <section class="panel scada-toolbar">
      <div class="scada-bar-left">
        <h2 class="panel-title">
          <span>模式 B · 工业组态自由画布 (SCADA)</span>
          <span class="badge" :class="editMode ? 'badge-warn' : 'badge-online'">
            {{ editMode ? '组态编辑态 · 自由拖拽 (X, Y)' : '运行监盘态 · 1s 实时刷新' }}
          </span>
        </h2>

        <div class="scada-term-picker">
          <label>关联工艺终端：</label>
          <select class="select mono" style="width: auto; min-width: 225px" v-model="store.selectedTerminalAddr">
            <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
              {{ t.deviceAddr }} · {{ t.name }} ({{ t.protocolVersion }} / {{ t.onlineStatus === 'online' ? '在线' : '离线' }})
            </option>
          </select>
        </div>
      </div>

      <div class="scada-bar-right">
        <button
          type="button"
          class="btn btn-sm"
          :class="editMode ? 'btn-warn' : 'btn-primary'"
          @click="editMode = !editMode"
        >
          {{ editMode ? '✓ 锁定画布切回运行态' : '✎ 开启自由拖拽编辑' }}
        </button>

        <!-- Custom Process Background Upload (PNG/JPG/SVG via FileReader DataURL) -->
        <label class="btn btn-sm upload-bg-label" title="上传自定义设备照片或工艺底图 (PNG/JPG/SVG)">
          <span>🖼 上传工艺底图</span>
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
          恢复内置泵站工艺图
        </button>

        <div v-if="editMode" class="scada-add-group">
          <select class="select btn-sm" style="width: auto" v-model="addNodeType">
            <option value="live_readout">+ 1秒实时数值读数</option>
            <option value="tri_state_lamp">+ 多态指示灯 (绿/灰/闪红)</option>
            <option value="sparkline">+ 迷你趋势火花线</option>
            <option value="alarm_tag">+ 告警标签</option>
            <option value="scada_control">+ 远程启停/设参按钮</option>
          </select>
          <button type="button" class="btn btn-sm btn-success" @click="addScadaNode">放置图元</button>
        </div>

        <button type="button" class="btn btn-sm btn-primary" :disabled="savingCanvas" @click="saveScadaLayout">
          {{ savingCanvas ? '保存中...' : '保存组态画布' }}
        </button>
      </div>
    </section>

    <!-- Anti-Blind-Control Global Alert Strip when Offline / WS Down -->
    <div v-if="controlLock.locked" class="blind-control-lock-banner">
      <span>⛔ 防盲控保护生效中：{{ controlLock.reason }}</span>
      <span class="mono">
        （最后采集时间：{{ formatDateTime(focusTerm?.lastSeenAt) }} · 画布所有远程控制组件已自动置灰锁定）
      </span>
    </div>

    <!-- Free-Coordinate SCADA Viewport -->
    <div class="scada-stage-outer panel">
      <div
        ref="canvasRef"
        class="scada-stage"
        :class="{ 'show-grid': editMode }"
        @pointermove="onPointerMove"
        @pointerup="onPointerUp"
        @pointerleave="onPointerUp"
      >
        <!-- Custom Uploaded Background Image -->
        <img
          v-if="customBgDataUrl"
          :src="customBgDataUrl"
          alt="自定义工业工艺底图"
          class="custom-bg-img"
        />

        <!-- Built-in Crisp Industrial Booster Pump Station Process SVG Schematic -->
        <svg
          v-else
          viewBox="0 0 1200 620"
          class="builtin-process-svg"
          preserveAspectRatio="xMidYMid meet"
        >
          <defs>
            <linearGradient id="pipeFluid" x1="0%" y1="0%" x2="100%" y2="0%">
              <stop offset="0%" stop-color="#0ea5e9" stop-opacity="0.75" />
              <stop offset="50%" stop-color="#38bdf8" stop-opacity="0.95" />
              <stop offset="100%" stop-color="#0284c7" stop-opacity="0.75" />
            </linearGradient>
            <linearGradient id="tankWater" x1="0%" y1="0%" x2="0%" y2="100%">
              <stop offset="0%" stop-color="#38bdf8" stop-opacity="0.45" />
              <stop offset="100%" stop-color="#0369a1" stop-opacity="0.82" />
            </linearGradient>
          </defs>

          <!-- Subtle Blueprint Frame -->
          <rect x="16" y="16" width="1168" height="588" rx="10" fill="none" stroke="rgba(56,189,248,0.18)" stroke-width="1.5" />
          <text x="36" y="46" fill="#64748b" font-size="13" font-weight="600">
            STANDARD BOOSTER PUMP STATION P&amp;ID · 梯级增压泵站标准工艺流程图 ({{ focusTerm?.name || '未选终端' }})
          </text>

          <!-- 1. Raw Water Intake Reservoir (Left) -->
          <rect x="55" y="250" width="175" height="230" rx="6" fill="rgba(15,23,42,0.85)" stroke="#475569" stroke-width="3" />
          <rect x="60" y="315" width="165" height="160" rx="3" fill="url(#tankWater)" />
          <line x1="60" y1="315" x2="225" y2="315" stroke="#7dd3fc" stroke-width="2" stroke-dasharray="6 4" />
          <text x="142" y="285" text-anchor="middle" fill="#cbd5e1" font-size="14" font-weight="700">原水进水前池</text>
          <text x="142" y="455" text-anchor="middle" fill="#bae6fd" font-size="12" class="mono">INTAKE TANK T-101</text>

          <!-- Suction Main Pipe -->
          <rect x="230" y="395" width="195" height="22" fill="#1e293b" stroke="#475569" stroke-width="2" />
          <rect
            v-if="isPumpFlowing"
            x="234"
            y="400"
            width="187"
            height="12"
            fill="url(#pipeFluid)"
            class="pipe-flow-anim"
          />

          <!-- 2. Booster Pump #1 (Main Variable-Frequency Pump) -->
          <g transform="translate(465, 405)">
            <rect x="-48" y="38" width="96" height="16" rx="3" fill="#334155" />
            <circle
              cx="0"
              cy="0"
              r="46"
              fill="#0f172a"
              :stroke="pumpStrokeColor"
              stroke-width="4"
            />
            <g :class="{ 'impeller-spin': isPumpFlowing }">
              <line x1="-28" y1="0" x2="28" y2="0" :stroke="pumpStrokeColor" stroke-width="3.5" />
              <line x1="0" y1="-28" x2="0" y2="28" :stroke="pumpStrokeColor" stroke-width="3.5" />
              <line x1="-20" y1="-20" x2="20" y2="20" :stroke="pumpStrokeColor" stroke-width="2.5" />
              <line x1="-20" y1="20" x2="20" y2="-20" :stroke="pumpStrokeColor" stroke-width="2.5" />
            </g>
            <circle cx="0" cy="0" r="10" :fill="pumpStrokeColor" />
            <text x="0" y="74" text-anchor="middle" fill="#e2e8f0" font-size="13" font-weight="700">
              1# 变频主增压泵 P-101
            </text>
          </g>

          <!-- Discharge Vertical + Horizontal Manifold -->
          <rect x="454" y="220" width="22" height="140" fill="#1e293b" stroke="#475569" stroke-width="2" />
          <rect x="454" y="220" width="490" height="22" fill="#1e293b" stroke="#475569" stroke-width="2" />
          <rect
            v-if="isPumpFlowing"
            x="460"
            y="225"
            width="480"
            height="12"
            fill="url(#pipeFluid)"
          />

          <!-- 3. Pressure Manifold & Electromagnetic Flowmeter -->
          <g transform="translate(685, 231)">
            <rect x="-34" y="-26" width="68" height="52" rx="8" fill="#0f172a" stroke="#38bdf8" stroke-width="2.5" />
            <text x="0" y="5" text-anchor="middle" fill="#7dd3fc" font-size="13" font-weight="700" class="mono">FIT</text>
            <text x="0" y="44" text-anchor="middle" fill="#94a3b8" font-size="12">电磁流量计</text>
          </g>

          <!-- 4. Motorized Regulating Valve -->
          <g transform="translate(845, 231)">
            <polygon points="-24,-18 0,0 -24,18" fill="#1e293b" stroke="#34d399" stroke-width="2.2" />
            <polygon points="24,-18 0,0 24,18" fill="#1e293b" stroke="#34d399" stroke-width="2.2" />
            <line x1="0" y1="0" x2="0" y2="-30" stroke="#34d399" stroke-width="2.5" />
            <rect x="-14" y="-44" width="28" height="16" rx="3" fill="#065f46" stroke="#34d399" stroke-width="1.5" />
            <text x="0" y="42" text-anchor="middle" fill="#94a3b8" font-size="12">电动稳压阀 MOV</text>
          </g>

          <!-- 5. High-Level Outlet Tower (Right) -->
          <rect x="944" y="155" width="190" height="325" rx="8" fill="rgba(15,23,42,0.85)" stroke="#475569" stroke-width="3" />
          <rect x="950" y="245" width="178" height="229" rx="4" fill="url(#tankWater)" />
          <text x="1039" y="195" text-anchor="middle" fill="#cbd5e1" font-size="14" font-weight="700">高位清水调蓄塔</text>
          <text x="1039" y="455" text-anchor="middle" fill="#bae6fd" font-size="12" class="mono">OUTLET TOWER T-201</text>
        </svg>

        <!-- Freely Positioned SCADA Nodes (Arbitrary X%, Y% Coordinates) -->
        <div
          v-for="(node, idx) in scadaNodes"
          :key="node.id"
          class="scada-node"
          :class="{ 'node-editing': editMode, 'node-dragging': draggingIdx === idx }"
          :style="{ left: `${node.x}%`, top: `${node.y}%` }"
          @pointerdown="onNodePointerDown($event, idx)"
        >
          <!-- Edit Mode Coordinate Bar -->
          <div v-if="editMode" class="node-edit-header">
            <span class="mono">({{ Math.round(node.x) }}%, {{ Math.round(node.y) }}%)</span>
            <button type="button" class="node-del-btn" @pointerdown.stop @click="removeNode(idx)">✕</button>
          </div>

          <!-- Type 1: 1秒实时数值读数 (live_readout) -->
          <div v-if="node.type === 'live_readout'" class="scada-readout-box">
            <div class="readout-label">{{ node.label }}</div>
            <div class="readout-val-row">
              <span class="readout-lcd mono">{{ getNodeMetric(node) }}</span>
              <span class="readout-unit">{{ node.unit }}</span>
            </div>
            <div class="readout-ts mono">
              {{ nodeTerm(node)?.onlineStatus === 'online' ? '1s实时' : '离线缓存' }} · {{ shortTs(nodeTerm(node)?.lastSeenAt) }}
            </div>
          </div>

          <!-- Type 2: 多态指示灯 (tri_state_lamp: 正常绿 / 离线灰 / 告警闪烁红) -->
          <div v-else-if="node.type === 'tri_state_lamp'" class="scada-lamp-box">
            <span class="industrial-lamp" :class="getLampStateClass(node)"></span>
            <div class="lamp-texts">
              <div class="lamp-title">{{ node.label }}</div>
              <div class="lamp-status-label">{{ getLampStateText(node) }}</div>
            </div>
          </div>

          <!-- Type 3: 迷你趋势火花线 (sparkline) -->
          <div v-else-if="node.type === 'sparkline'" class="scada-spark-box">
            <div class="spark-top">
              <span>{{ node.label }}</span>
              <strong class="mono">{{ getNodeMetric(node) }} {{ node.unit }}</strong>
            </div>
            <svg viewBox="0 0 150 42" class="spark-svg">
              <polyline
                :points="buildSparklinePoints(node)"
                fill="none"
                stroke="#38bdf8"
                stroke-width="2"
              />
            </svg>
          </div>

          <!-- Type 4: 告警标签 (alarm_tag) -->
          <div
            v-else-if="node.type === 'alarm_tag'"
            class="scada-alarm-tag"
            :class="
              nodeTerm(node)?.onlineStatus !== 'online'
                ? 'is-offline'
                : nodeTerm(node)?.alarmActive
                  ? 'is-alarm'
                  : 'is-normal'
            "
          >
            <span class="alarm-icon">
              {{ nodeTerm(node)?.onlineStatus !== 'online' ? '⚠' : nodeTerm(node)?.alarmActive ? '🚨' : '✓' }}
            </span>
            <div>
              <div class="alarm-main-text">
                {{
                  nodeTerm(node)?.onlineStatus !== 'online'
                    ? '终端通信失联 (Offline)'
                    : nodeTerm(node)?.alarmActive
                      ? nodeTerm(node).alarmMessage || '出口超压越限告警'
                      : '工艺运行正常 · 无活动告警'
                }}
              </div>
              <div class="alarm-sub-ts mono">最后上报: {{ formatDateTime(nodeTerm(node)?.lastSeenAt) }}</div>
            </div>
          </div>

          <!-- Type 5: 远程启停/设参控制按钮 (scada_control with Rigorous Receipt Badge & Offline Lock) -->
          <div
            v-else-if="node.type === 'scada_control'"
            class="scada-ctrl-box"
            :class="{ 'is-locked': nodeControlLock(node).locked }"
            @pointerdown.stop="editMode ? onNodePointerDown($event, idx) : null"
          >
            <div class="scada-ctrl-head">
              <strong>{{ node.label }} ({{ nodeTerm(node)?.protocolVersion }})</strong>
              <!-- Rigorous Receipt Badge: 已生效 / 当前值已核对 / 本次执行未知/超时 / 离线禁控 -->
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
                启泵
              </button>
              <button
                type="button"
                class="btn btn-xs btn-danger"
                :disabled="nodeControlLock(node).locked || editMode || busyCmd"
                @click="issueScadaCmd(node, 0, false)"
              >
                停泵
              </button>
              <input
                type="number"
                step="0.02"
                min="0.1"
                max="1.2"
                class="input mono scada-sp-input"
                v-model.number="scadaSetpoint"
                :disabled="nodeControlLock(node).locked || editMode"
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

            <div class="scada-receipt-footnote">
              <span v-if="nodeControlLock(node).locked" class="lock-note">⛔ {{ nodeControlLock(node).reason }}</span>
              <span v-else class="receipt-explain">{{ nodeReceiptExplainText(node) }}</span>
              <button
                v-if="!nodeControlLock(node).locked && !editMode"
                type="button"
                class="timeout-test-link"
                title="模拟丢包超时无回执场景，验证「本次执行未知 / 超时」状态徽章"
                @click="issueScadaCmd(node, 1, false, true)"
              >
                模拟超时态
              </button>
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
const editMode = ref(false);
const savingCanvas = ref(false);
const addNodeType = ref('live_readout');
const customBgDataUrl = ref(store.layouts.canvas?.backgroundDataUrl || '');

const draggingIdx = ref(-1);
const dragOffset = ref({ dx: 0, dy: 0 });
const scadaSetpoint = ref(0.48);
const busyCmd = ref(false);

function createDefaultScadaNodes() {
  return [
    { id: 'sn-lamp', type: 'tri_state_lamp', label: '1#主增压泵多态指示', x: 32, y: 78 },
    { id: 'sn-temp', type: 'live_readout', label: '泵腔出水温度', metricKey: 'temperature', unit: '℃', x: 18, y: 15 },
    { id: 'sn-pres', type: 'live_readout', label: '出口汇流排压力', metricKey: 'pressure', unit: 'MPa', x: 40, y: 14 },
    { id: 'sn-flow', type: 'sparkline', label: 'FIT 瞬时流量火花线', metricKey: 'flow_rate', unit: 'm³/h', x: 58, y: 12 },
    { id: 'sn-alarm', type: 'alarm_tag', label: '工艺告警监测牌', x: 4, y: 80 },
    { id: 'sn-ctrl', type: 'scada_control', label: '主泵远程启停与稳压控制箱', x: 58, y: 72 }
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

const isPumpFlowing = computed(() => {
  return (
    focusTerm.value?.onlineStatus === 'online' &&
    Number(focusTerm.value?.latestMetrics?.pump_running ?? 0) > 0
  );
});

const pumpStrokeColor = computed(() => {
  if (!focusTerm.value || focusTerm.value.onlineStatus !== 'online') return '#64748b';
  if (focusTerm.value.alarmActive) return '#ef4444';
  return isPumpFlowing.value ? '#10b981' : '#f59e0b';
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

/* Multi-State Pilot Lamp: 正常绿 / 离线灰 / 告警闪烁红 */
function getLampStateClass(node) {
  const t = nodeTerm(node);
  if (!t || t.onlineStatus !== 'online') return 'lamp-offline';
  if (t.alarmActive) return 'lamp-alarm';
  return 'lamp-online';
}

function getLampStateText(node) {
  const t = nodeTerm(node);
  if (!t || t.onlineStatus !== 'online') return '离线失联 (灰)';
  if (t.alarmActive) return '触发告警 (闪烁红)';
  return Number(t.latestMetrics?.pump_running ?? 0) > 0 ? '在线运行 (正常绿)' : '在线待机 (正常绿)';
}

/* Rigorous Command Receipt State per SCADA Node */
function nodeReceipt(node) {
  const addr = nodeTerm(node)?.deviceAddr;
  return (addr && store.latestReceiptsByDevice[addr]) || null;
}

function nodeReceiptDisplayLabel(node) {
  const lock = nodeControlLock(node);
  if (lock.locked) return '离线禁控';
  const r = nodeReceipt(node);
  const t = nodeTerm(node);
  if (!r) {
    return t?.protocolVersion === '10+4N' ? '待发令 (回读核对体制)' : '待发令 (SeqID同号回执)';
  }
  const base = RECEIPT_META[r.receiptStatus]?.label || r.receiptLabel;
  return r.seqId > 0 ? `${base} #${r.seqId}` : base;
}

function nodeReceiptBadgeClass(node) {
  if (nodeControlLock(node).locked) return 'badge-offline';
  const r = nodeReceipt(node);
  if (!r) return 'badge-offline';
  return RECEIPT_META[r.receiptStatus]?.badgeClass || 'badge-info';
}

function nodeReceiptExplainText(node) {
  const r = nodeReceipt(node);
  const t = nodeTerm(node);
  if (!r) {
    return t?.protocolVersion === '14+4N'
      ? '14+4N 仅收到同 SeqID 回执才标「已生效」'
      : '10+4N 无请求号，回读一致标「当前值已核对」';
  }
  return RECEIPT_META[r.receiptStatus]?.desc || '';
}

function getNodeMetric(node) {
  const t = nodeTerm(node);
  const val = t?.latestMetrics?.[node.metricKey || 'pressure'];
  return val !== undefined && val !== null ? val : '-';
}

function shortTs(iso) {
  if (!iso) return '无时间戳';
  return formatDateTime(iso).slice(11);
}

function buildSparklinePoints(node) {
  const t = nodeTerm(node);
  const metricKey = node.metricKey || 'pressure';
  const addr = t?.deviceAddr;
  const hist = (addr && store.historyByDevice[addr]) || [];
  const vals = hist.length >= 2
    ? hist.slice(-20).map((h) => Number(h[metricKey] ?? 0))
    : [100, 104, 102, 106, Number(t?.latestMetrics?.[metricKey] ?? 105)];
  const min = Math.min(...vals);
  const max = Math.max(...vals);
  const span = Math.max(0.02, max - min);
  return vals
    .map((v, i) => {
      const x = 4 + (i / Math.max(1, vals.length - 1)) * 142;
      const y = 36 - ((v - min) / span) * 28;
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    })
    .join(' ');
}

/* ---------- Custom Background Image Upload ---------- */
function onBackgroundUpload(evt) {
  const file = evt.target.files?.[0];
  if (!file) return;
  const reader = new FileReader();
  reader.onload = () => {
    customBgDataUrl.value = String(reader.result || '');
    pushToast(`已载入自定义工艺底图「${file.name}」，可开启编辑态拖拽对齐图元坐标`, 'success');
  };
  reader.readAsDataURL(file);
  evt.target.value = '';
}

function restoreBuiltInSvgBg() {
  customBgDataUrl.value = '';
  pushToast('已切回内置标准增压泵站矢量工艺底图', 'info');
}

/* ---------- Free (X, Y) Pointer Dragging ---------- */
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
  node.x = Number(Math.max(1, Math.min(82, rawX)).toFixed(1));
  node.y = Number(Math.max(2, Math.min(84, rawY)).toFixed(1));
}

function onPointerUp() {
  draggingIdx.value = -1;
}

function addScadaNode() {
  const presets = {
    live_readout: { label: '供电母线电压', metricKey: 'voltage', unit: 'V' },
    tri_state_lamp: { label: '工艺联锁指示灯' },
    sparkline: { label: '稳压波动火花线', metricKey: 'pressure', unit: 'MPa' },
    alarm_tag: { label: '现场告警状态牌' },
    scada_control: { label: '2#辅泵远程控制箱' }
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
          layout_key: 'default_scada_canvas',
          mode: 'canvas',
          title: '模式B工业组态自由画布',
          configJson,
          config_json: configJson
        }
      });
    }
    pushToast('模式 B 工业组态自由画布坐标与底图配置已保存', 'success');
  } catch (err) {
    pushToast(`保存组态画布失败：${err.message}`, 'error');
  } finally {
    savingCanvas.value = false;
  }
}

async function issueScadaCmd(node, pumpSwitch, isSetpoint = false, simulateTimeout = false) {
  const targetTerm = nodeTerm(node);
  if (!targetTerm) return;
  busyCmd.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: targetTerm,
      actionLabel: simulateTimeout
        ? '组态控制超时验证指令'
        : isSetpoint
          ? `组态设定出口压力 ${scadaSetpoint.value} MPa`
          : pumpSwitch
            ? '组态远程启泵'
            : '组态远程停泵',
      cmdHex: node?.cmdHex || (targetTerm.protocolVersion === '10+4N' ? '0102' : '0101'),
      pumpSwitch,
      targetPressure: scadaSetpoint.value,
      simulateTimeout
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
  gap: 12px;
}

.scada-toolbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 16px;
  flex-wrap: wrap;
}

.scada-bar-left,
.scada-bar-right {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.scada-term-picker {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  color: var(--text-secondary);
}

.upload-bg-label {
  cursor: pointer;
}

.scada-add-group {
  display: flex;
  align-items: center;
  gap: 6px;
}

/* Stage Viewport */
.scada-stage-outer {
  padding: 10px;
  overflow-x: auto;
}

.scada-stage {
  position: relative;
  width: 100%;
  min-width: 820px;
  aspect-ratio: 1200 / 620;
  max-height: 70vh;
  background: radial-gradient(circle at 50% 45%, #101c34 0%, #070d19 100%);
  border: 1px solid rgba(56, 189, 248, 0.25);
  border-radius: 8px;
  overflow: hidden;
  user-select: none;
}

.scada-stage.show-grid {
  background-image:
    linear-gradient(rgba(56, 189, 248, 0.1) 1px, transparent 1px),
    linear-gradient(90deg, rgba(56, 189, 248, 0.1) 1px, transparent 1px),
    radial-gradient(circle at 50% 45%, #101c34 0%, #070d19 100%);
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
  from {
    transform: rotate(0deg);
  }
  to {
    transform: rotate(360deg);
  }
}

.impeller-spin {
  animation: spinImpeller 1.5s linear infinite;
}

/* Free Coordinate SCADA Nodes */
.scada-node {
  position: absolute;
  z-index: 10;
  transition: box-shadow 0.15s ease;
}

.scada-node.node-editing {
  cursor: move;
  outline: 1.5px dashed #38bdf8;
  outline-offset: 2px;
  border-radius: 7px;
}

.scada-node.node-dragging {
  z-index: 30;
  box-shadow: 0 12px 26px rgba(0, 0, 0, 0.75);
}

.node-edit-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: 2px 6px;
  background: rgba(2, 132, 199, 0.9);
  color: #fff;
  font-size: 10.5px;
  border-radius: 5px 5px 0 0;
}

.node-del-btn {
  background: transparent;
  border: none;
  color: #fecaca;
  cursor: pointer;
  font-size: 11px;
  padding: 0 3px;
}

/* 1. LCD Readout */
.scada-readout-box {
  min-width: 155px;
  padding: 8px 11px;
  background: rgba(8, 15, 28, 0.92);
  border: 1px solid rgba(56, 189, 248, 0.42);
  border-radius: 7px;
  box-shadow: 0 8px 20px rgba(0, 0, 0, 0.55);
}

.readout-label {
  font-size: 11px;
  color: #94a3b8;
}

.readout-val-row {
  display: flex;
  align-items: baseline;
  gap: 5px;
  margin: 2px 0;
}

.readout-lcd {
  font-size: 22px;
  font-weight: 700;
  color: #38bdf8;
  text-shadow: 0 0 10px rgba(56, 189, 248, 0.35);
}

.readout-unit {
  font-size: 11.5px;
  color: #cbd5e1;
}

.readout-ts {
  font-size: 10px;
  color: #64748b;
}

/* 2. Multi-State Pilot Lamp */
.scada-lamp-box {
  display: flex;
  align-items: center;
  gap: 9px;
  padding: 8px 12px;
  background: rgba(8, 15, 28, 0.92);
  border: 1px solid var(--border-subtle);
  border-radius: 999px;
}

.industrial-lamp {
  width: 18px;
  height: 18px;
  border-radius: 50%;
  flex-shrink: 0;
  border: 2px solid rgba(255, 255, 255, 0.25);
}

.lamp-online {
  background: radial-gradient(circle at 35% 35%, #6ee7b7, #059669);
  box-shadow: 0 0 14px #10b981;
}

.lamp-offline {
  background: radial-gradient(circle at 35% 35%, #94a3b8, #475569);
  box-shadow: none;
}

@keyframes scadaRedFlash {
  0%, 100% {
    background: radial-gradient(circle at 35% 35%, #fca5a5, #dc2626);
    box-shadow: 0 0 18px #ef4444;
    transform: scale(1.06);
  }
  50% {
    background: #450a0a;
    box-shadow: 0 0 3px #ef4444;
    transform: scale(0.95);
  }
}

.lamp-alarm {
  animation: scadaRedFlash 0.75s infinite ease-in-out;
}

.lamp-title {
  font-size: 11.5px;
  font-weight: 600;
  color: #e2e8f0;
}

.lamp-status-label {
  font-size: 10.5px;
  color: #94a3b8;
}

/* 3. Sparkline */
.scada-spark-box {
  width: 195px;
  padding: 8px 10px;
  background: rgba(8, 15, 28, 0.92);
  border: 1px solid rgba(56, 189, 248, 0.35);
  border-radius: 7px;
}

.spark-top {
  display: flex;
  justify-content: space-between;
  font-size: 11px;
  color: #cbd5e1;
  margin-bottom: 4px;
}

.spark-top strong {
  color: #38bdf8;
}

.spark-svg {
  width: 100%;
  height: 40px;
  background: rgba(15, 23, 42, 0.7);
  border-radius: 4px;
}

/* 4. Alarm Tag */
.scada-alarm-tag {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 8px 12px;
  border-radius: 7px;
  background: rgba(8, 15, 28, 0.94);
  border: 1px solid var(--border-subtle);
}

.scada-alarm-tag.is-normal {
  border-color: rgba(16, 185, 129, 0.45);
  color: #6ee7b7;
}

.scada-alarm-tag.is-offline {
  border-color: rgba(148, 163, 184, 0.4);
  color: #cbd5e1;
}

.scada-alarm-tag.is-alarm {
  border-color: #ef4444;
  background: rgba(69, 10, 10, 0.92);
  color: #fecaca;
  animation: alarmPulseBorder 1.1s infinite;
}

.alarm-main-text {
  font-size: 12px;
  font-weight: 700;
}

.alarm-sub-ts {
  font-size: 10px;
  opacity: 0.8;
}

/* 5. SCADA Control Box */
.scada-ctrl-box {
  min-width: 285px;
  padding: 10px 12px;
  background: rgba(10, 18, 34, 0.95);
  border: 1px solid rgba(56, 189, 248, 0.45);
  border-radius: 8px;
  box-shadow: 0 10px 26px rgba(0, 0, 0, 0.65);
}

.scada-ctrl-box.is-locked {
  border-color: rgba(100, 116, 139, 0.45);
  background: rgba(15, 23, 42, 0.92);
  filter: saturate(0.45);
}

.scada-ctrl-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  font-size: 12px;
  margin-bottom: 8px;
}

.scada-ctrl-btns {
  display: flex;
  align-items: center;
  gap: 6px;
}

.scada-sp-input {
  width: 66px;
  padding: 3px 6px;
  font-size: 12px;
}

.scada-receipt-footnote {
  margin-top: 6px;
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 10.5px;
  color: var(--text-secondary);
}

.lock-note {
  color: #fca5a5;
  font-weight: 600;
}

.timeout-test-link {
  background: transparent;
  border: none;
  color: #fbbf24;
  font-size: 10.5px;
  text-decoration: underline;
  cursor: pointer;
  padding: 0;
}
</style>
