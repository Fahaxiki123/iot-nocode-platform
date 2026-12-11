<template>
  <div class="access-settings-page">
    <!-- Top 3 Horizontal Sub-Tabs (Zero collision between field config and hex tester) -->
    <div class="subnav-row">
      <div class="subtab-bar" role="tablist">
        <button
          type="button"
          class="subtab-btn"
          :class="{ active: activeSubTab === 'config' }"
          @click="activeSubTab = 'config'"
        >
          协议数据项配置
        </button>
        <button
          type="button"
          class="subtab-btn"
          :class="{ active: activeSubTab === 'tester' }"
          @click="activeSubTab = 'tester'"
        >
          报文在线解析测试
        </button>
        <button
          type="button"
          class="subtab-btn"
          :class="{ active: activeSubTab === 'logs' }"
          @click="activeSubTab = 'logs'"
        >
          控制回执与异常日志
        </button>
      </div>
    </div>

    <!-- ==================== 1. 协议数据项配置 (Default) ==================== -->
    <section v-if="activeSubTab === 'config'" class="card">
      <div class="card-header">
        <div>
          <h2 class="card-title">设备上报与控制数据项定义</h2>
          <div class="card-subtitle">配置现场设备按顺序上报的各项监测数值、单位与经纬度坐标字段</div>
        </div>

        <div class="tpl-toolbar">
          <select
            class="select tpl-select"
            v-model="selectedTplId"
            @change="loadSelectedTemplate"
            aria-label="选择协议模板"
          >
            <option v-for="p in store.protocols" :key="p.id" :value="p.id">
              {{ friendlyTemplateTitle(p) }}
            </option>
          </select>
          <button type="button" class="btn btn-sm" @click="createNewTemplate">+ 新建协议模板</button>
          <button type="button" class="btn btn-primary" :disabled="savingTpl" @click="saveTemplate">
            {{ savingTpl ? '保存中...' : '保存配置' }}
          </button>
        </div>
      </div>

      <!-- Command Type Selector Bar -->
      <div class="cmd-selector-bar">
        <div class="cmd-pills">
          <button
            v-for="(cmd, cIdx) in editingTpl.commands"
            :key="cIdx"
            type="button"
            class="cmd-pill"
            :class="{ active: activeCmdIdx === cIdx }"
            @click="activeCmdIdx = cIdx"
          >
            <span>{{ cmd.name }}</span>
            <span class="cmd-count">{{ cmd.slots?.length || 0 }} 项</span>
          </button>
          <button type="button" class="btn btn-sm" @click="addCommand">+ 新增指令类型</button>
        </div>
      </div>

      <!-- Active Command Fields & Spacious Data-Slot Table -->
      <div v-if="activeCommand" class="cmd-editor-panel">
        <div class="cmd-basic-row">
          <div class="form-field" style="min-width: 240px; flex: 1">
            <label>指令业务名称</label>
            <input class="input" v-model="activeCommand.name" placeholder="例如：周期数据上报" />
          </div>
          <div class="form-field" style="min-width: 180px">
            <label>通讯方向</label>
            <select class="select" v-model="activeCommand.direction">
              <option value="uplink">设备主动上报</option>
              <option value="downlink">平台远程控制下发</option>
              <option value="receipt">设备执行结果回执</option>
            </select>
          </div>
          <div class="form-field" style="width: 140px">
            <label>指令编号 (Hex)</label>
            <input class="input code-text" v-model="activeCommand.cmdHex" maxlength="4" />
          </div>
          <div class="add-slot-btn-wrap">
            <button type="button" class="btn btn-success" @click="addSlot">+ 添加数据项</button>
          </div>
        </div>

        <!-- Wide, Zero-Truncation Data-Slot Table (Fits 100% inside 1440x900 without horizontal clipping) -->
        <div class="table-wrap slots-table-wrap">
          <table class="data-table slots-data-table">
            <thead>
              <tr>
                <th style="width: 62px">顺序</th>
                <th style="width: 152px">数据项中文名称</th>
                <th style="width: 162px">内部英文标识</th>
                <th style="width: 152px">数值类型</th>
                <th style="width: 84px">换算倍率</th>
                <th style="width: 96px">计量单位</th>
                <th>位置坐标设置</th>
                <th style="width: 72px; text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(slot, sIdx) in activeCommand.slots" :key="sIdx">
                <td class="num-tabular text-muted" style="white-space: nowrap">第 {{ sIdx + 1 }} 项</td>
                <td>
                  <input class="input slot-name-input" v-model="slot.label" placeholder="如：出水压力" />
                </td>
                <td>
                  <input class="input code-text field-key-input" v-model="slot.fieldKey" placeholder="如：pressure" />
                </td>
                <td>
                  <select class="select wide-type-select" v-model="slot.dataType">
                    <option value="float32">小数 (Float)</option>
                    <option value="uint32">整数 (Uint)</option>
                    <option value="int32">有符号整数 (Int)</option>
                  </select>
                </td>
                <td>
                  <input class="input num-tabular slot-scale-input" type="number" step="0.01" v-model.number="slot.scale" />
                </td>
                <td>
                  <input class="input slot-unit-input" v-model="slot.unit" placeholder="如 MPa" />
                </td>
                <td>
                  <div class="gps-settings-cell">
                    <select class="select gps-role-select" v-model="slot.gpsRole">
                      <option value="none">普通监测数值</option>
                      <option value="lon">设备经度坐标</option>
                      <option value="lat">设备纬度坐标</option>
                    </select>
                    <select
                      v-if="slot.gpsRole && slot.gpsRole !== 'none'"
                      class="select gps-sub-select"
                      v-model="slot.gpsFormat"
                    >
                      <option value="float_deg">十进制度数</option>
                      <option value="ddmm">度分格式 (DDMM)</option>
                    </select>
                    <select
                      v-if="slot.gpsRole && slot.gpsRole !== 'none'"
                      class="select gps-sub-select"
                      v-model="slot.coordSystem"
                    >
                      <option value="WGS84">标准地图坐标</option>
                      <option value="GCJ02">国测局坐标转换</option>
                      <option value="BD09">百度坐标转换</option>
                    </select>
                  </div>
                </td>
                <td style="text-align: right; white-space: nowrap">
                  <button type="button" class="btn btn-xs btn-danger" @click="removeSlot(sIdx)">删除</button>
                </td>
              </tr>
              <tr v-if="!activeCommand.slots?.length">
                <td colspan="8" class="empty-msg">当前指令尚未添加数据项，请点击右上角「+ 添加数据项」</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Folded Low-Level Framing Parameters Accordion -->
      <details class="advanced-accordion">
        <summary>高级通讯帧参数（帧头、帧尾、校验算法与字节顺序 — 技术人员可展开调整）</summary>
        <div class="accordion-body form-grid">
          <div class="form-field">
            <label>协议模板显示名称</label>
            <input class="input" v-model="editingTpl.name" />
          </div>
          <div class="form-field">
            <label>协议结构版本</label>
            <select class="select" v-model="editingTpl.versionType">
              <option value="14+4N">新版标准协议（带帧长与回执序号）</option>
              <option value="10+4N">老设备兼容协议（按固定项数识别）</option>
            </select>
          </div>
          <div class="form-field">
            <label>起始帧头标识 (Hex)</label>
            <input class="input code-text" v-model="editingTpl.headerHex" maxlength="4" />
          </div>
          <div class="form-field">
            <label>结束帧尾标识 (Hex)</label>
            <input class="input code-text" v-model="editingTpl.tailHex" maxlength="4" />
          </div>
          <div class="form-field">
            <label>多字节排列顺序</label>
            <select class="select" v-model="editingTpl.endianness">
              <option value="little">小端字节序（低位在前 · 推荐）</option>
              <option value="big">大端字节序（高位在前）</option>
            </select>
          </div>
          <div class="form-field">
            <label>数据完整性校验算法</label>
            <select class="select" v-model="editingTpl.checksumAlgo">
              <option value="CRC16-MODBUS">CRC16 工业标准校验 (Modbus)</option>
              <option value="CRC16-CCITT">CRC16 通讯校验 (CCITT)</option>
              <option value="SUM16">16位累加和校验 (SUM16)</option>
              <option value="XOR16">双字节异或校验 (XOR16)</option>
            </select>
          </div>
        </div>
      </details>
    </section>

    <!-- ==================== 2. 报文在线解析测试 ==================== -->
    <section v-else-if="activeSubTab === 'tester'" class="tester-stack">
      <div class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">设备报文在线解析与校验测试</h2>
            <div class="card-subtitle">粘贴现场设备抓包数据，或点击下方示例一键验证数值与位置解析是否正确</div>
          </div>
          <button type="button" class="btn btn-primary" :disabled="previewLoading" @click="runHexPreview">
            {{ previewLoading ? '正在解析...' : '开始解析验证' }}
          </button>
        </div>

        <div class="preset-bar">
          <span class="preset-label">快速填入示例：</span>
          <button
            v-for="preset in presets"
            :key="preset.key"
            type="button"
            class="btn btn-sm"
            :class="{ 'btn-primary': activePresetKey === preset.key }"
            @click="applyPreset(preset)"
          >
            {{ friendlyPresetLabel(preset) }}
          </button>
        </div>

        <div class="form-field">
          <label>待测试十六进制报文内容</label>
          <textarea
            class="textarea code-text"
            rows="3"
            v-model="rawHexInput"
            placeholder="粘贴十六进制字节串，例如 AA 55 ..."
          ></textarea>
        </div>
      </div>

      <!-- Human-Readable Decoded Result Card -->
      <div v-if="previewResult" class="card">
        <!-- Clear Plain-Chinese Result Banner FIRST -->
        <div
          class="result-status-banner"
          :class="
            previewResult.valid
              ? 'is-pass'
              : previewResult.recoveredAfterSliding
                ? 'is-recovered'
                : 'is-fail'
          "
        >
          <div class="banner-main">
            <strong v-if="previewResult.valid">
              校验通过 √ · 已成功解析出 {{ previewResult.frames.length }} 帧完整设备数据
            </strong>
            <strong v-else-if="previewResult.recoveredAfterSliding">
              异常自动恢复成功 √ · 检测到前段含有损坏数据，系统已自动跳过异常字节并完整恢复后续正常报文
            </strong>
            <strong v-else>
              报文校验未通过 · 请核对协议模板或检查数据是否完整
            </strong>
          </div>
          <ul v-if="previewResult.anomalies?.length" class="anomaly-explain-list">
            <li v-for="(anom, idx) in previewResult.anomalies" :key="idx">
              {{ friendlyAnomalyExplain(anom) }}
            </li>
          </ul>
        </div>

        <template v-if="previewResult.primary">
          <!-- 4-Card Summary Strip -->
          <div class="decoded-summary-grid">
            <div class="d-sum-item">
              <span>设备编号</span>
              <strong class="code-text">{{ previewResult.primary.deviceAddr }}</strong>
            </div>
            <div class="d-sum-item">
              <span>报文业务类型</span>
              <strong>{{ previewResult.primary.cmdName }}</strong>
            </div>
            <div class="d-sum-item">
              <span>回执确认序号</span>
              <strong class="num-tabular">
                {{ previewResult.versionType === '14+4N' ? `第 ${previewResult.primary.seqId} 号` : '无（老设备协议）' }}
              </strong>
            </div>
            <div class="d-sum-item">
              <span>数据完整性校验</span>
              <strong class="text-green">校验一致 √</strong>
            </div>
          </div>

          <!-- Decoded Location Banner (when GPS present) -->
          <div v-if="previewResult.primary.wgs84" class="gps-decoded-banner num-tabular">
            <span>解析出设备地理位置：</span>
            <strong>
              东经 {{ previewResult.primary.wgs84.lon }}°，北纬 {{ previewResult.primary.wgs84.lat }}°
            </strong>
            <span class="gps-tag">已自动转换为标准地图坐标</span>
          </div>

          <!-- Spacious Decoded Values Table -->
          <div v-if="previewResult.primary.decodedFields?.length" class="table-wrap" style="margin-top: 16px">
            <table class="data-table">
              <thead>
                <tr>
                  <th>顺序</th>
                  <th>数据项名称</th>
                  <th>解析结果</th>
                  <th>数值类型</th>
                  <th>内部标识</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="f in previewResult.primary.decodedFields" :key="f.slotIndex">
                  <td class="num-tabular text-muted">第 {{ f.slotIndex + 1 }} 项</td>
                  <td class="cell-bold">{{ f.label }}</td>
                  <td class="num-tabular decoded-highlight">
                    <strong>{{ f.value }}</strong>
                    <span v-if="f.unit" class="unit-label">{{ f.unit }}</span>
                  </td>
                  <td>{{ friendlySlotType(f.dataType) }}</td>
                  <td class="code-text text-muted">{{ f.fieldKey }}</td>
                </tr>
              </tbody>
            </table>
          </div>

          <!-- Folded Raw Byte-by-Byte Hex Breakdown Accordion -->
          <details class="advanced-accordion" style="margin-top: 18px">
            <summary>查看底层字节拆解明细（供通讯联调核对字节位置）</summary>
            <div class="accordion-body byte-cards-grid">
              <div
                v-for="(seg, idx) in previewResult.primary.segments"
                :key="idx"
                class="byte-seg-card"
              >
                <div class="byte-card-head">
                  <span class="byte-title">{{ seg.name }}</span>
                  <span class="byte-pos code-text">字节 {{ seg.range }}</span>
                </div>
                <div class="byte-hex code-text">{{ seg.hex }}</div>
                <div class="byte-meaning">{{ seg.meaning }}</div>
              </div>
            </div>
          </details>
        </template>
      </div>
    </section>

    <!-- ==================== 3. 控制回执与异常日志 ==================== -->
    <section v-else class="card">
      <div class="card-header">
        <div class="log-type-pills">
          <button
            type="button"
            class="pill-btn"
            :class="{ active: activeLogTab === 'commands' }"
            @click="activeLogTab = 'commands'"
          >
            远程控制回执记录（{{ store.commandLogs.length }}）
          </button>
          <button
            type="button"
            class="pill-btn"
            :class="{ active: activeLogTab === 'anomalies' }"
            @click="activeLogTab = 'anomalies'"
          >
            通讯异常自动恢复记录（{{ store.anomalyLogs.length }}）
          </button>
        </div>

        <button type="button" class="btn btn-sm" @click="refreshAuditLogs">刷新记录</button>
      </div>

      <!-- Command Receipts Table -->
      <div v-if="activeLogTab === 'commands'" class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th>发送时间</th>
              <th>目标设备编号</th>
              <th>控制操作内容</th>
              <th>确认序号</th>
              <th>执行状态</th>
              <th>操作账号</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="cmd in store.commandLogs.slice(0, 25)" :key="cmd.id">
              <td class="num-tabular">{{ formatDateTime(cmd.issuedAt) }}</td>
              <td class="code-text cell-bold">{{ cmd.deviceAddr }}</td>
              <td>{{ cmd.actionLabel }}</td>
              <td class="num-tabular">{{ cmd.seqId > 0 ? `#${cmd.seqId}` : '状态回读核对' }}</td>
              <td>
                <span class="badge" :class="receiptBadge(cmd.receiptStatus)">
                  {{ RECEIPT_META[cmd.receiptStatus]?.label || cmd.receiptLabel }}
                </span>
              </td>
              <td>{{ friendlyAccountName(cmd.issuedBy) }}</td>
            </tr>
            <tr v-if="store.commandLogs.length === 0">
              <td colspan="6" class="empty-msg">暂无远程控制操作记录</td>
            </tr>
          </tbody>
        </table>
      </div>

      <!-- Frame Anomaly Recovery Logs Table -->
      <div v-else class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th>发生时间</th>
              <th>通讯来源</th>
              <th>异常类型</th>
              <th>系统自动处理结果</th>
              <th>原始异常数据片段</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="anom in store.anomalyLogs.slice(0, 25)" :key="anom.id">
              <td class="num-tabular">{{ formatDateTime(anom.occurredAt) }}</td>
              <td class="code-text">{{ anom.transport }} · {{ anom.sourceAddr }}</td>
              <td>
                <span class="badge badge-warn">{{ friendlyAnomalyReason(anom.reason) }}</span>
              </td>
              <td>自动跳过异常字节并恢复后续正常数据接收</td>
              <td class="code-text hex-snippet" :title="anom.rawHex">{{ anom.rawHex }}</td>
            </tr>
            <tr v-if="store.anomalyLogs.length === 0">
              <td colspan="5" class="empty-msg">通讯链路运行良好，暂无异常报文记录</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>

<script setup>
import { ref, computed, watch, onMounted } from 'vue';
import {
  store,
  RECEIPT_META,
  apiRequest,
  previewProtocolHex,
  loadCommandAndAnomalyLogs,
  pushToast,
  formatDateTime
} from '../store/platformStore.js';
import { getBuiltInHexPresets } from '../utils/protocolCodec.js';

const activeSubTab = ref('config'); // 'config' | 'tester' | 'logs'
const activeLogTab = ref('commands'); // 'commands' | 'anomalies'

const presets = computed(() => getBuiltInHexPresets(store.protocols));
const selectedTplId = ref(store.protocols[0]?.id || 'tpl-14n-default');
const editingTpl = ref(cloneTpl(store.protocols[0]));
const activeCmdIdx = ref(0);
const savingTpl = ref(false);

const initialPresets = getBuiltInHexPresets(store.protocols);
const activePresetKey = ref(initialPresets[0].key);
const rawHexInput = ref(initialPresets[0].hex);
const previewLoading = ref(false);
const previewResult = ref(null);

function cloneTpl(tpl) {
  return JSON.parse(
    JSON.stringify(
      tpl || {
        id: 'tpl-14n-custom',
        name: '自定义设备通讯模板',
        versionType: '14+4N',
        headerHex: 'AA55',
        tailHex: '55AA',
        endianness: 'little',
        checksumAlgo: 'CRC16-MODBUS',
        commands: []
      }
    )
  );
}

const activeCommand = computed(() => {
  const cmds = editingTpl.value.commands || [];
  return cmds[activeCmdIdx.value] || cmds[0] || null;
});

function friendlyTemplateTitle(p) {
  if ((p.versionType || p.version_type) === '10+4N') {
    return `老设备兼容协议 · ${p.name.replace(/旧版\s*10\+4N\s*/g, '')}`;
  }
  return `新版标准协议（带回执确认）· ${p.name.replace(/新版\s*14\+4N\s*/g, '')}`;
}

function friendlyPresetLabel(preset) {
  const map = {
    '14n_gps_uplink': '标准上报样例（含经纬度）',
    '14n_ctrl_down': '远程控制下发样例',
    '14n_seq_receipt': '设备执行回执样例',
    '10n_legacy_uplink': '老设备上报样例',
    'bad_crc_sliding': '损坏报文自动恢复样例'
  };
  return map[preset.key] || preset.label;
}

function friendlySlotType(dt) {
  if (dt === 'uint32') return '整数 (Uint)';
  if (dt === 'int32') return '有符号整数 (Int)';
  return '小数 (Float)';
}

function friendlyAnomalyReason(reason) {
  const map = {
    crc_mismatch: '数据校验不一致',
    bad_length: '报文长度异常',
    tail_mismatch: '结束标识不匹配',
    incomplete_half_frame: '数据尚未接收完整'
  };
  return map[reason] || reason;
}

function friendlyAnomalyExplain(anom) {
  if (anom.reason === 'crc_mismatch') {
    return `字节位置 ${anom.offset} 处检测到校验码不匹配，已自动跳过并重新对齐后续正常数据。`;
  }
  if (anom.reason === 'bad_length') {
    return `字节位置 ${anom.offset} 处报文长度超出合理范围，已自动跳过异常头部。`;
  }
  return anom.message;
}

function friendlyAccountName(acc) {
  if (acc === 'admin') return '全部站点管理员';
  if (acc === 'operator_site_a') return '一区站点专员';
  if (acc === 'operator_site_b') return '二区站点专员';
  return acc;
}

function loadSelectedTemplate() {
  const found = store.protocols.find((p) => p.id === selectedTplId.value);
  if (found) {
    editingTpl.value = cloneTpl(found);
    activeCmdIdx.value = 0;
  }
}

function createNewTemplate() {
  const newId = `tpl-custom-${Date.now().toString().slice(-4)}`;
  const fresh = {
    id: newId,
    name: `自定义设备协议 (${newId.slice(-4)})`,
    versionType: '14+4N',
    headerHex: 'AA55',
    tailHex: '55AA',
    endianness: 'little',
    checksumAlgo: 'CRC16-MODBUS',
    isActive: true,
    commands: [
      {
        cmdHex: '0005',
        name: '扩展传感器数据上报',
        direction: 'uplink',
        expectedSlots: 3,
        slots: [
          { slotIndex: 0, fieldKey: 'water_level', label: '水池液位', dataType: 'float32', scale: 1, offset: 0, unit: 'm', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          { slotIndex: 1, fieldKey: 'lon', label: '经度坐标', dataType: 'float32', scale: 1, offset: 0, unit: '°', gpsRole: 'lon', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          { slotIndex: 2, fieldKey: 'lat', label: '纬度坐标', dataType: 'float32', scale: 1, offset: 0, unit: '°', gpsRole: 'lat', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
        ]
      }
    ]
  };
  store.protocols.push(fresh);
  selectedTplId.value = newId;
  editingTpl.value = cloneTpl(fresh);
  activeCmdIdx.value = 0;
  pushToast('已新建协议模板草稿，配置完成后请点击「保存配置」', 'info');
}

function addCommand() {
  editingTpl.value.commands.push({
    cmdHex: '0010',
    name: '新增数据指令',
    direction: 'uplink',
    expectedSlots: 1,
    slots: [
      {
        slotIndex: 0,
        fieldKey: 'metric_0',
        label: '新增监测项',
        dataType: 'float32',
        scale: 1,
        offset: 0,
        unit: '',
        gpsRole: 'none',
        gpsFormat: 'float_deg',
        coordSystem: 'WGS84'
      }
    ]
  });
  activeCmdIdx.value = editingTpl.value.commands.length - 1;
}

function addSlot() {
  if (!activeCommand.value) return;
  const idx = activeCommand.value.slots.length;
  activeCommand.value.slots.push({
    slotIndex: idx,
    fieldKey: `field_${idx + 1}`,
    label: `监测数据项 ${idx + 1}`,
    dataType: 'float32',
    scale: 1,
    offset: 0,
    unit: '',
    gpsRole: 'none',
    gpsFormat: 'float_deg',
    coordSystem: 'WGS84'
  });
  activeCommand.value.expectedSlots = activeCommand.value.slots.length;
}

function removeSlot(sIdx) {
  if (!activeCommand.value) return;
  activeCommand.value.slots.splice(sIdx, 1);
  activeCommand.value.slots.forEach((s, idx) => {
    s.slotIndex = idx;
  });
  activeCommand.value.expectedSlots = activeCommand.value.slots.length;
}

async function saveTemplate() {
  savingTpl.value = true;
  try {
    for (const c of editingTpl.value.commands) {
      const slots = (c.slots || []).map((s, idx) => ({
        ...s,
        slotIndex: idx,
        key: s.fieldKey,
        name: s.label
      }));
      c.slots = slots;
      c.fields = slots;
      c.expectedSlots = slots.length;
      c.slotCount = slots.length;
      c.expectedN = slots.length;
    }
    const existingIdx = store.protocols.findIndex((p) => p.id === editingTpl.value.id);
    if (store.apiConnected) {
      const isExisting = existingIdx >= 0 && !String(editingTpl.value.id).startsWith('tpl-custom-');
      if (isExisting) {
        await apiRequest(`/api/v1/protocols/${encodeURIComponent(editingTpl.value.id)}`, {
          method: 'PUT',
          body: editingTpl.value
        });
      } else {
        await apiRequest('/api/v1/protocols', {
          method: 'POST',
          body: editingTpl.value
        });
      }
    }
    if (existingIdx >= 0) {
      store.protocols.splice(existingIdx, 1, cloneTpl(editingTpl.value));
    } else {
      store.protocols.push(cloneTpl(editingTpl.value));
    }
    pushToast('协议数据项配置已保存生效', 'success');
    await runHexPreview();
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  } finally {
    savingTpl.value = false;
  }
}

async function applyPreset(preset) {
  activePresetKey.value = preset.key;
  rawHexInput.value = preset.hex;
  const matchingTpl =
    store.protocols.find((p) => p.id === preset.templateId) ||
    store.protocols.find((p) => p.versionType === preset.versionType);
  if (matchingTpl) {
    selectedTplId.value = matchingTpl.id;
    editingTpl.value = cloneTpl(matchingTpl);
    activeCmdIdx.value = 0;
  }
  await runHexPreview();
}

async function runHexPreview() {
  previewLoading.value = true;
  try {
    previewResult.value = await previewProtocolHex(rawHexInput.value, editingTpl.value);
  } finally {
    previewLoading.value = false;
  }
}

async function refreshAuditLogs() {
  await loadCommandAndAnomalyLogs();
  pushToast('已刷新最新控制回执与异常日志', 'info');
}

function receiptBadge(status) {
  return RECEIPT_META[status]?.badgeClass || 'badge-offline';
}

watch(
  () => store.protocols,
  (newProtos) => {
    if (!Array.isArray(newProtos) || newProtos.length === 0) return;
    const found = newProtos.find((p) => p.id === selectedTplId.value) || newProtos[0];
    selectedTplId.value = found.id;
    editingTpl.value = cloneTpl(found);
    activeCmdIdx.value = 0;
    const activePreset = presets.value.find((pr) => pr.key === activePresetKey.value) || presets.value[0];
    if (activePreset) {
      rawHexInput.value = activePreset.hex;
      runHexPreview();
    }
  }
);

onMounted(() => {
  runHexPreview();
});
</script>

<style scoped>
.access-settings-page {
  display: flex;
  flex-direction: column;
  gap: 18px;
  min-width: 0;
  max-width: 100%;
}

.subnav-row {
  display: flex;
  align-items: center;
  min-width: 0;
  max-width: 100%;
}

.tpl-toolbar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.tpl-select {
  width: auto;
  min-width: 280px;
}

/* Command Selector Pills */
.cmd-selector-bar {
  margin-bottom: 16px;
}

.cmd-pills {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.cmd-pill {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 8px 14px;
  border-radius: 8px;
  border: 1px solid var(--border-light);
  background: var(--bg-subtle);
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 13.5px;
  font-weight: 500;
  cursor: pointer;
  transition: all 0.14s ease;
}

.cmd-pill:hover {
  border-color: #93c5fd;
  color: var(--text-primary);
}

.cmd-pill.active {
  background: var(--primary-soft);
  border-color: var(--primary);
  color: var(--primary);
  font-weight: 600;
}

.cmd-count {
  font-size: 12px;
  padding: 1px 7px;
  border-radius: 999px;
  background: #ffffff;
  border: 1px solid var(--border-light);
}

/* Command Editor Box */
.cmd-editor-panel {
  padding: 18px;
  border-radius: var(--radius-md);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
}

.cmd-basic-row {
  display: flex;
  align-items: flex-end;
  gap: 14px;
  margin-bottom: 16px;
  flex-wrap: wrap;
}

.add-slot-btn-wrap {
  margin-left: auto;
}

/* Balanced 8-Column Data-Slot Table — Fits 1440x900 with ZERO Truncation & ZERO Horizontal Clipping */
.slots-data-table th,
.slots-data-table td {
  padding: 10px 8px;
}

.slots-data-table .input,
.slots-data-table .select {
  padding: 6px 8px;
  font-size: 13.5px;
}

.slot-name-input {
  width: 136px;
}

.field-key-input {
  width: 146px;
}

.wide-type-select {
  min-width: 136px;
  width: 136px;
}

.slot-scale-input {
  width: 68px;
}

.slot-unit-input {
  width: 80px;
}

.gps-settings-cell {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.gps-role-select {
  width: auto;
  min-width: 138px;
}

.gps-sub-select {
  width: auto;
  min-width: 138px;
}

/* Collapsible Accordions */
.advanced-accordion {
  margin-top: 20px;
  border: 1px solid var(--border-light);
  border-radius: var(--radius-sm);
  background: #ffffff;
  overflow: hidden;
}

.advanced-accordion summary {
  padding: 13px 18px;
  font-size: 14px;
  font-weight: 600;
  color: var(--text-secondary);
  background: var(--bg-subtle);
  cursor: pointer;
  user-select: none;
}

.advanced-accordion summary:hover {
  color: var(--primary);
}

.accordion-body {
  padding: 18px;
  border-top: 1px solid var(--border-light);
}

/* 2. Online Hex Tester */
.tester-stack {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.preset-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 14px;
}

.preset-label {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-secondary);
}

.result-status-banner {
  padding: 14px 18px;
  border-radius: var(--radius-sm);
  margin-bottom: 16px;
  font-size: 14px;
}

.result-status-banner.is-pass {
  background: var(--green-bg);
  border: 1px solid var(--green-border);
  color: var(--green-text);
}

.result-status-banner.is-recovered {
  background: var(--amber-bg);
  border: 1px solid var(--amber-border);
  color: var(--amber-text);
}

.result-status-banner.is-fail {
  background: var(--red-bg);
  border: 1px solid var(--red-border);
  color: var(--red-text);
}

.anomaly-explain-list {
  margin: 8px 0 0;
  padding-left: 18px;
  font-size: 13px;
}

.decoded-summary-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 14px;
  margin-bottom: 14px;
}

.d-sum-item {
  padding: 12px 16px;
  border-radius: var(--radius-sm);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.d-sum-item span {
  font-size: 12.5px;
  color: var(--text-muted);
}

.d-sum-item strong {
  font-size: 15px;
  color: var(--text-primary);
}

.text-green {
  color: var(--green-text) !important;
}

.text-muted {
  color: var(--text-muted);
}

.cell-bold {
  font-weight: 600;
  color: var(--text-primary);
}

.gps-decoded-banner {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 12px 16px;
  border-radius: var(--radius-sm);
  background: var(--primary-soft);
  border: 1px solid var(--primary-border);
  color: var(--text-primary);
  font-size: 14px;
}

.gps-tag {
  font-size: 12px;
  padding: 2px 8px;
  border-radius: 999px;
  background: #ffffff;
  color: var(--primary);
  font-weight: 600;
}

.decoded-highlight strong {
  font-size: 16px;
  color: var(--primary);
}

.unit-label {
  margin-left: 4px;
  color: var(--text-secondary);
}

/* Folded Byte Breakdown Cards (Wide, never mid-word wrapping!) */
.byte-cards-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(225px, 1fr));
  gap: 12px;
}

.byte-seg-card {
  padding: 12px 14px;
  border-radius: 8px;
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  word-break: normal;
  overflow-wrap: break-word;
}

.byte-card-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  margin-bottom: 6px;
}

.byte-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
}

.byte-pos {
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
}

.byte-hex {
  font-size: 13.5px;
  font-weight: 700;
  color: var(--primary);
  margin-bottom: 4px;
}

.byte-meaning {
  font-size: 12.5px;
  color: var(--text-secondary);
}

/* 3. Audit Logs */
.log-type-pills {
  display: inline-flex;
  background: var(--bg-muted);
  padding: 4px;
  border-radius: 9px;
  gap: 4px;
  flex-wrap: wrap;
}

.pill-btn {
  border: none;
  background: transparent;
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 13.5px;
  font-weight: 500;
  padding: 6px 14px;
  border-radius: 6px;
  cursor: pointer;
}

.pill-btn.active {
  background: #ffffff;
  color: var(--primary);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.06);
}

.hex-snippet {
  max-width: 280px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-secondary);
}

.empty-msg {
  text-align: center;
  padding: 28px !important;
  color: var(--text-muted);
}

@media (max-width: 960px) {
  .decoded-summary-grid {
    grid-template-columns: repeat(2, 1fr);
  }
  .tpl-select {
    min-width: 200px;
    width: 100%;
  }
}

@media (max-width: 600px) {
  .decoded-summary-grid {
    grid-template-columns: 1fr;
  }
}
</style>
