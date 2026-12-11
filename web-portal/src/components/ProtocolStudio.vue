<template>
  <div class="protocol-studio">
    <!-- Top Section: Dual Protocol Template Editor + Live Hex Frame Previewer -->
    <div class="studio-grid">
      <!-- Left Column: Visual Protocol Template Configurator (10+4N & 14+4N) -->
      <section class="panel">
        <div class="panel-header">
          <div>
            <h2 class="panel-title">
              <span>双协议可视化模板配置台</span>
              <span class="badge" :class="editingTpl.versionType === '14+4N' ? 'badge-info' : 'badge-warn'">
                {{ editingTpl.versionType }}
              </span>
            </h2>
            <div class="panel-subtitle">
              同时兼容存量旧版 <code>10+4N</code> 与带帧长/请求号的新版 <code>14+4N</code>，零代码调整字节序、校验算法与 N×4B 经纬度槽位
            </div>
          </div>

          <div class="tpl-header-actions">
            <select class="select tpl-select" v-model="selectedTplId" @change="loadSelectedTemplate">
              <option v-for="p in store.protocols" :key="p.id" :value="p.id">
                [{{ p.versionType }}] {{ p.name }}
              </option>
            </select>
            <button type="button" class="btn btn-sm" @click="createNewTemplate">+ 新建模板</button>
            <button type="button" class="btn btn-sm btn-primary" :disabled="savingTpl" @click="saveTemplate">
              {{ savingTpl ? '保存中...' : '保存并热更新网关' }}
            </button>
          </div>
        </div>

        <!-- Visual Frame Anatomy Strip -->
        <div class="frame-anatomy-strip">
          <div class="anatomy-seg seg-header">Header<br /><small>2B ({{ editingTpl.headerHex }})</small></div>
          <div v-if="editingTpl.versionType === '14+4N'" class="anatomy-seg seg-len">
            FrameLen<br /><small>2B [14..512]</small>
          </div>
          <div class="anatomy-seg seg-addr">DeviceAddr<br /><small>2B 终端地址</small></div>
          <div class="anatomy-seg seg-cmd">Cmd<br /><small>2B 命令码</small></div>
          <div v-if="editingTpl.versionType === '14+4N'" class="anatomy-seg seg-seq">
            SeqID<br /><small>2B 请求号</small>
          </div>
          <div class="anatomy-seg seg-data">Data Payload<br /><small>N × 4B (0≤N≤124)</small></div>
          <div class="anatomy-seg seg-crc">{{ editingTpl.checksumAlgo }}<br /><small>2B 校验</small></div>
          <div class="anatomy-seg seg-tail">Tail<br /><small>2B ({{ editingTpl.tailHex }})</small></div>
        </div>

        <!-- Base Framing Fields -->
        <div class="form-grid base-config-grid">
          <div class="form-field">
            <label>模板名称</label>
            <input class="input" v-model="editingTpl.name" placeholder="输入协议模板名称" />
          </div>
          <div class="form-field">
            <label>协议帧版本体制</label>
            <select class="select" v-model="editingTpl.versionType">
              <option value="14+4N">新版 14+4N (含2B帧长 + 2B SeqID)</option>
              <option value="10+4N">旧版 10+4N (按命令期望槽位定界)</option>
            </select>
          </div>
          <div class="form-field">
            <label>帧头 Hex (2字节)</label>
            <input class="input mono" v-model="editingTpl.headerHex" maxlength="4" />
          </div>
          <div class="form-field">
            <label>帧尾 Hex (2字节)</label>
            <input class="input mono" v-model="editingTpl.tailHex" maxlength="4" />
          </div>
          <div class="form-field">
            <label>多字节字节序 (Endianness)</label>
            <select class="select" v-model="editingTpl.endianness">
              <option value="little">Little-Endian (小端序 · 推荐)</option>
              <option value="big">Big-Endian (大端序)</option>
            </select>
          </div>
          <div class="form-field">
            <label>校验和算法 (Header..Data末字节)</label>
            <select class="select" v-model="editingTpl.checksumAlgo">
              <option value="CRC16-MODBUS">CRC16-MODBUS (Poly 0xA001, Init 0xFFFF)</option>
              <option value="CRC16-CCITT">CRC16-CCITT (Poly 0x1021, Init 0xFFFF)</option>
              <option value="SUM16">SUM16 (16位累加和)</option>
              <option value="XOR16">XOR16 (双字节交替异或)</option>
            </select>
          </div>
        </div>

        <!-- Command Selector & N*4B Slot Editor -->
        <div class="cmd-section-bar">
          <div class="cmd-tabs">
            <button
              v-for="(cmd, cIdx) in editingTpl.commands"
              :key="cIdx"
              type="button"
              class="btn btn-sm"
              :class="{ 'btn-primary': activeCmdIdx === cIdx }"
              @click="activeCmdIdx = cIdx"
            >
              <span class="mono">0x{{ cmd.cmdHex }}</span>
              <span>{{ cmd.name }}</span>
              <span class="badge badge-offline">{{ cmd.slots?.length || 0 }}×4B</span>
            </button>
            <button type="button" class="btn btn-sm" @click="addCommand">+ 新增命令码</button>
          </div>
        </div>

        <div v-if="activeCommand" class="active-cmd-box">
          <div class="form-grid cmd-meta-grid">
            <div class="form-field">
              <label>命令码 Hex (2B)</label>
              <input class="input mono" v-model="activeCommand.cmdHex" maxlength="4" />
            </div>
            <div class="form-field">
              <label>命令业务说明</label>
              <input class="input" v-model="activeCommand.name" />
            </div>
            <div class="form-field">
              <label>报文方向</label>
              <select class="select" v-model="activeCommand.direction">
                <option value="uplink">上报遥测 (Uplink)</option>
                <option value="downlink">控制下发 (Downlink)</option>
                <option value="receipt">执行回执 (Receipt)</option>
              </select>
            </div>
            <div class="form-field cmd-slot-btn-wrap">
              <label>数据区总长：{{ (activeCommand.slots?.length || 0) * 4 }} 字节</label>
              <button type="button" class="btn btn-sm btn-success" @click="addSlot">+ 增加 4B 数据槽位</button>
            </div>
          </div>

          <div class="table-wrap slots-table-wrap">
            <table class="data-table">
              <thead>
                <tr>
                  <th>槽位</th>
                  <th>字节偏移</th>
                  <th>字段标识</th>
                  <th>中文名称</th>
                  <th>4B类型</th>
                  <th>倍率</th>
                  <th>单位</th>
                  <th>GPS角色 / 格式 / 源坐标系</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(slot, sIdx) in activeCommand.slots" :key="sIdx">
                  <td class="mono">#{{ sIdx }}</td>
                  <td class="mono">
                    {{ (editingTpl.versionType === '14+4N' ? 10 : 6) + sIdx * 4 }}..{{
                      (editingTpl.versionType === '14+4N' ? 13 : 9) + sIdx * 4
                    }}
                  </td>
                  <td><input class="input input-compact mono" v-model="slot.fieldKey" /></td>
                  <td><input class="input input-compact" v-model="slot.label" /></td>
                  <td>
                    <select class="select input-compact" v-model="slot.dataType">
                      <option value="float32">float32</option>
                      <option value="uint32">uint32</option>
                      <option value="int32">int32</option>
                    </select>
                  </td>
                  <td>
                    <input class="input input-compact mono" type="number" step="0.01" v-model.number="slot.scale" style="width: 64px" />
                  </td>
                  <td>
                    <input class="input input-compact" v-model="slot.unit" style="width: 64px" />
                  </td>
                  <td>
                    <div class="gps-inline-controls">
                      <select class="select input-compact" v-model="slot.gpsRole">
                        <option value="none">普通遥测</option>
                        <option value="lon">经度 (lon)</option>
                        <option value="lat">纬度 (lat)</option>
                      </select>
                      <select
                        v-if="slot.gpsRole && slot.gpsRole !== 'none'"
                        class="select input-compact"
                        v-model="slot.gpsFormat"
                        title="GPS 编码格式"
                      >
                        <option value="float_deg">float_deg (十进制度)</option>
                        <option value="ddmm">ddmm (度分 DDMM.MMMM)</option>
                      </select>
                      <select
                        v-if="slot.gpsRole && slot.gpsRole !== 'none'"
                        class="select input-compact"
                        v-model="slot.coordSystem"
                        title="源坐标系（网关入库前自动对齐为 WGS-84）"
                      >
                        <option value="WGS84">WGS-84直通</option>
                        <option value="GCJ02">GCJ-02→WGS84</option>
                        <option value="BD09">BD-09→WGS84</option>
                      </select>
                    </div>
                  </td>
                  <td>
                    <button type="button" class="btn btn-xs btn-danger" @click="removeSlot(sIdx)">删除</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>

      <!-- Right Column: Live Hex Frame Previewer & Byte-Segment Breakdown -->
      <section class="panel">
        <div class="panel-header">
          <div>
            <h2 class="panel-title">
              <span>在线十六进制报文解析与联调预览台</span>
              <span v-if="previewResult" class="badge" :class="previewBadgeClass">
                {{ previewStatusText }}
              </span>
            </h2>
            <div class="panel-subtitle">
              粘贴任意原始 Hex 字节流或一键载入 V1.2 五大标准联调样例，调用 <code>POST /api/v1/protocols/preview</code> 验证校验码与 WGS-84 坐标对齐
            </div>
          </div>
          <button type="button" class="btn btn-primary" :disabled="previewLoading" @click="runHexPreview">
            {{ previewLoading ? '解析中...' : '立即解析报文' }}
          </button>
        </div>

        <!-- 5 Built-in 1-Click Preset Buttons -->
        <div class="preset-buttons-bar">
          <span class="preset-title">一键标准样例：</span>
          <button
            v-for="preset in presets"
            :key="preset.key"
            type="button"
            class="btn btn-sm"
            :class="{
              'btn-primary': activePresetKey === preset.key,
              'btn-warn': preset.key === 'bad_crc_sliding' && activePresetKey !== preset.key
            }"
            @click="applyPreset(preset)"
          >
            {{ preset.label }}
          </button>
        </div>

        <div v-if="activePresetDesc" class="preset-desc-hint">
          {{ activePresetDesc }}
        </div>

        <div class="form-field" style="margin-top: 8px">
          <label>待测十六进制字节流 (支持空格/换行分隔，支持多帧粘包与坏帧混合输入)</label>
          <textarea
            class="textarea mono"
            rows="3"
            v-model="rawHexInput"
            placeholder="例如: AA 55 26 00 01 01 01 00 6C 00 ..."
          ></textarea>
        </div>

        <!-- Anomaly / 1-Byte Sliding Resync Alert -->
        <div v-if="previewResult?.anomalies?.length" class="sliding-recovery-alert">
          <div class="recovery-title">
            检测到 {{ previewResult.anomalies.length }} 处异常字节段 · 已执行 1 字节滑动重同步 (1-Byte Sliding Resync)
          </div>
          <ul class="recovery-list">
            <li v-for="(anom, idx) in previewResult.anomalies" :key="idx">
              <span class="badge badge-alarm">{{ anom.reason }}</span>
              <span>{{ anom.message }}</span>
            </li>
          </ul>
          <div v-if="previewResult.recoveredAfterSliding" class="recovery-ok-line">
            ✓ 滑动恢复成功：异常字节后方的合法帧（共 {{ previewResult.frames.length }} 帧）已被完整无损捕获！
          </div>
        </div>

        <!-- Decoded Frame Breakdown -->
        <div v-if="previewResult?.primary" class="preview-breakdown">
          <div class="frame-summary-cards">
            <div class="mini-kv">
              <span>终端地址</span>
              <strong class="mono">{{ previewResult.primary.deviceAddr }}</strong>
            </div>
            <div class="mini-kv">
              <span>命令码</span>
              <strong class="mono">{{ previewResult.primary.cmdHex }}</strong>
            </div>
            <div class="mini-kv">
              <span>请求号 SeqID</span>
              <strong class="mono">
                {{ previewResult.versionType === '14+4N' ? `#${previewResult.primary.seqId}` : '无 (10+4N)' }}
              </strong>
            </div>
            <div class="mini-kv">
              <span>CRC 校验比对</span>
              <strong class="mono text-emerald">
                {{ previewResult.primary.actualCrcHex }} = {{ previewResult.primary.expectedCrcHex }} ✓
              </strong>
            </div>
          </div>

          <!-- Byte Segment Color Breakdown -->
          <div class="segment-pills-wrap">
            <div
              v-for="(seg, idx) in previewResult.primary.segments"
              :key="idx"
              class="seg-pill"
              :class="`seg-kind-${seg.kind}`"
            >
              <div class="seg-top">
                <span class="seg-name">{{ seg.name }}</span>
                <span class="seg-range mono">{{ seg.range }}</span>
              </div>
              <div class="seg-hex mono">{{ seg.hex }}</div>
              <div class="seg-meaning">{{ seg.meaning }}</div>
            </div>
          </div>

          <!-- WGS-84 Aligned Coordinate Card -->
          <div v-if="previewResult.primary.wgs84" class="wgs84-card">
            <div class="wgs84-badge">WGS-84 统一坐标基准已对齐</div>
            <div class="wgs84-coords mono">
              <span>经度 Lon: <strong>{{ previewResult.primary.wgs84.lon }}° E</strong></span>
              <span>纬度 Lat: <strong>{{ previewResult.primary.wgs84.lat }}° N</strong></span>
              <span class="wgs84-src">源基准: {{ previewResult.primary.wgs84.sourceSystem }} → 标准 WGS-84 (自动入台账&离线地图)</span>
            </div>
          </div>

          <!-- Decoded Values Table -->
          <div v-if="previewResult.primary.decodedFields?.length" class="table-wrap" style="margin-top: 10px">
            <table class="data-table">
              <thead>
                <tr>
                  <th>槽位</th>
                  <th>字段标识</th>
                  <th>业务名称</th>
                  <th>原始 4B Hex</th>
                  <th>类型</th>
                  <th>解码物理值</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="f in previewResult.primary.decodedFields" :key="f.slotIndex">
                  <td class="mono">#{{ f.slotIndex }}</td>
                  <td class="mono">{{ f.fieldKey }}</td>
                  <td>{{ f.label }}</td>
                  <td class="mono">{{ f.rawHex }}</td>
                  <td class="mono">{{ f.dataType }}</td>
                  <td class="mono decoded-val-cell">
                    <strong>{{ f.value }}</strong>
                    <span class="unit-text">{{ f.unit }}</span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>
    </div>

    <!-- Bottom Section: Live Anomaly Sliding Recovery Log & Command Receipt Audit Table -->
    <div class="audit-grid">
      <!-- Live Frame Anomaly Log (/api/v1/anomalies) -->
      <section class="panel">
        <div class="panel-header">
          <div>
            <h3 class="panel-title">
              <span>异常报文 1 字节滑动恢复日志</span>
              <span class="badge badge-warn">{{ store.anomalyLogs.length }} 条记录</span>
            </h3>
            <div class="panel-subtitle">
              实时监控 <code>/api/v1/anomalies</code>：坏长度 (&lt;14 / &gt;512 / 非4倍数)、错 CRC、错帧尾的滑动重同步审计
            </div>
          </div>
          <button type="button" class="btn btn-sm" @click="refreshAuditLogs">刷新日志</button>
        </div>

        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>发生时间</th>
                <th>来源链路</th>
                <th>异常原因</th>
                <th>网关恢复动作</th>
                <th>原始异常字节片段 (Hex)</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="anom in store.anomalyLogs.slice(0, 12)" :key="anom.id">
                <td class="mono">{{ formatDateTime(anom.occurredAt) }}</td>
                <td class="mono">
                  <span class="badge badge-offline">{{ anom.transport }}</span>
                  {{ anom.sourceAddr }}
                </td>
                <td>
                  <span class="badge badge-alarm">{{ anom.reason }}</span>
                </td>
                <td>{{ anom.recoveryAction }}</td>
                <td class="mono hex-ellipsis" :title="anom.rawHex">{{ anom.rawHex }}</td>
              </tr>
              <tr v-if="store.anomalyLogs.length === 0">
                <td colspan="5" class="empty-cell">当前链路运行平稳，暂无坏帧或 CRC 异常报文</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>

      <!-- Live Command Receipt Audit Table (/api/v1/commands/logs) -->
      <section class="panel">
        <div class="panel-header">
          <div>
            <h3 class="panel-title">
              <span>远程控制指令与回执审计表</span>
              <span class="badge badge-info">{{ store.commandLogs.length }} 条指令</span>
            </h3>
            <div class="panel-subtitle">
              实时同步 <code>/api/v1/commands/logs</code>：严格区分 14+4N 同 SeqID「已生效」、10+4N「当前值已核对」、「未知/超时」与 409 离线禁控拦截
            </div>
          </div>
          <button type="button" class="btn btn-sm" @click="refreshAuditLogs">刷新回执</button>
        </div>

        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>发令时间</th>
                <th>终端地址</th>
                <th>协议体制</th>
                <th>SeqID</th>
                <th>控制动作</th>
                <th>严谨回执状态</th>
                <th>操作账号</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="cmd in store.commandLogs.slice(0, 12)" :key="cmd.id">
                <td class="mono">{{ formatDateTime(cmd.issuedAt) }}</td>
                <td class="mono"><strong>{{ cmd.deviceAddr }}</strong></td>
                <td>
                  <span class="badge" :class="cmd.protocolVersion === '14+4N' ? 'badge-info' : 'badge-offline'">
                    {{ cmd.protocolVersion }}
                  </span>
                </td>
                <td class="mono">{{ cmd.seqId > 0 ? `#${cmd.seqId}` : '-' }}</td>
                <td>{{ cmd.actionLabel }}</td>
                <td>
                  <span class="badge" :class="receiptBadge(cmd.receiptStatus)">
                    {{ RECEIPT_META[cmd.receiptStatus]?.label || cmd.receiptLabel }}
                  </span>
                </td>
                <td class="mono">{{ cmd.issuedBy }}</td>
              </tr>
              <tr v-if="store.commandLogs.length === 0">
                <td colspan="7" class="empty-cell">暂无远程控制发令记录</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </div>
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

const presets = computed(() => getBuiltInHexPresets(store.protocols));
const selectedTplId = ref(store.protocols[0]?.id || 'tpl-14n-default');
const editingTpl = ref(cloneTpl(store.protocols[0]));
const activeCmdIdx = ref(0);
const savingTpl = ref(false);

const initialPresets = getBuiltInHexPresets(store.protocols);
const activePresetKey = ref(initialPresets[0].key);
const activePresetDesc = ref(initialPresets[0].description);
const rawHexInput = ref(initialPresets[0].hex);
const previewLoading = ref(false);
const previewResult = ref(null);

function cloneTpl(tpl) {
  return JSON.parse(
    JSON.stringify(
      tpl || {
        id: 'tpl-14n-custom',
        name: '新建 14+4N 协议模板',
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

const previewBadgeClass = computed(() => {
  if (!previewResult.value) return 'badge-offline';
  if (previewResult.value.valid) return 'badge-online';
  if (previewResult.value.recoveredAfterSliding) return 'badge-warn';
  return 'badge-alarm';
});

const previewStatusText = computed(() => {
  if (!previewResult.value) return '待解析';
  if (previewResult.value.valid) return `校验通过 · 解码 ${previewResult.value.frames.length} 帧`;
  if (previewResult.value.recoveredAfterSliding) return '发现坏帧 · 1字节滑动重同步恢复成功';
  return '报文校验失败 / 半帧待拼包';
});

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
    name: `自定义 14+4N 采集模板 (${newId.slice(-4)})`,
    versionType: '14+4N',
    headerHex: 'AA55',
    tailHex: '55AA',
    endianness: 'little',
    checksumAlgo: 'CRC16-MODBUS',
    isActive: true,
    commands: [
      {
        cmdHex: '0005',
        name: '扩展传感器上报',
        direction: 'uplink',
        expectedSlots: 3,
        slots: [
          { slotIndex: 0, fieldKey: 'water_level', label: '前池液位', dataType: 'float32', scale: 1, offset: 0, unit: 'm', gpsRole: 'none', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          { slotIndex: 1, fieldKey: 'lon', label: '经度', dataType: 'float32', scale: 1, offset: 0, unit: '°E', gpsRole: 'lon', gpsFormat: 'float_deg', coordSystem: 'WGS84' },
          { slotIndex: 2, fieldKey: 'lat', label: '纬度', dataType: 'float32', scale: 1, offset: 0, unit: '°N', gpsRole: 'lat', gpsFormat: 'float_deg', coordSystem: 'WGS84' }
        ]
      }
    ]
  };
  store.protocols.push(fresh);
  selectedTplId.value = newId;
  editingTpl.value = cloneTpl(fresh);
  activeCmdIdx.value = 0;
  pushToast('已创建新协议模板草稿，编辑槽位后可点击「保存并热更新网关」', 'info');
}

function addCommand() {
  editingTpl.value.commands.push({
    cmdHex: '0010',
    name: '新增业务命令',
    direction: 'uplink',
    expectedSlots: 1,
    slots: [
      {
        slotIndex: 0,
        fieldKey: 'metric_0',
        label: '监测参数 #0',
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
    fieldKey: `field_${idx}`,
    label: `新增槽位 #${idx}`,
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
    pushToast(`协议模板「${editingTpl.value.name}」已保存生效`, 'success');
    await runHexPreview();
  } catch (err) {
    pushToast(`保存协议模板失败：${err.message}`, 'error');
  } finally {
    savingTpl.value = false;
  }
}

async function applyPreset(preset) {
  activePresetKey.value = preset.key;
  activePresetDesc.value = preset.description;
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
  pushToast('已同步最新异常滑动恢复日志与指令回执记录', 'info');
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
      activePresetDesc.value = activePreset.description;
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
.protocol-studio {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.studio-grid {
  display: grid;
  grid-template-columns: 1.15fr 1fr;
  gap: 16px;
  align-items: start;
}

.audit-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 16px;
}

.tpl-header-actions {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.tpl-select {
  width: auto;
  min-width: 240px;
}

/* Frame Anatomy Diagram */
.frame-anatomy-strip {
  display: flex;
  align-items: stretch;
  gap: 4px;
  margin-bottom: 14px;
  overflow-x: auto;
  padding-bottom: 2px;
}

.anatomy-seg {
  flex: 1;
  min-width: 78px;
  padding: 6px 8px;
  border-radius: 6px;
  font-size: 11.5px;
  font-weight: 700;
  text-align: center;
  border: 1px solid rgba(148, 163, 184, 0.25);
  background: rgba(15, 23, 42, 0.75);
}

.anatomy-seg small {
  font-weight: 400;
  font-size: 10.5px;
  color: var(--text-secondary);
}

.seg-header,
.seg-tail {
  border-color: rgba(148, 163, 184, 0.45);
  color: #e2e8f0;
}
.seg-len {
  border-color: rgba(56, 189, 248, 0.5);
  background: rgba(56, 189, 248, 0.12);
  color: #7dd3fc;
}
.seg-addr {
  border-color: rgba(16, 185, 129, 0.45);
  background: rgba(16, 185, 129, 0.1);
  color: #6ee7b7;
}
.seg-cmd {
  border-color: rgba(245, 158, 11, 0.5);
  background: rgba(245, 158, 11, 0.1);
  color: #fcd34d;
}
.seg-seq {
  border-color: rgba(168, 85, 247, 0.5);
  background: rgba(168, 85, 247, 0.14);
  color: #d8b4fe;
}
.seg-data {
  flex: 1.7;
  border-color: rgba(59, 130, 246, 0.5);
  background: rgba(59, 130, 246, 0.12);
  color: #93c5fd;
}
.seg-crc {
  border-color: rgba(236, 72, 153, 0.5);
  background: rgba(236, 72, 153, 0.12);
  color: #f9a8d4;
}

.base-config-grid {
  margin-bottom: 14px;
}

.cmd-section-bar {
  margin-bottom: 10px;
}

.cmd-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.active-cmd-box {
  padding: 12px;
  background: rgba(9, 16, 29, 0.65);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-sm);
}

.cmd-meta-grid {
  margin-bottom: 10px;
}

.cmd-slot-btn-wrap {
  justify-content: flex-end;
}

.input-compact {
  padding: 4px 7px;
  font-size: 12px;
}

.gps-inline-controls {
  display: flex;
  gap: 4px;
  min-width: 170px;
}

/* Hex Previewer */
.preset-buttons-bar {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  margin-bottom: 8px;
}

.preset-title {
  font-size: 12px;
  color: var(--text-secondary);
  font-weight: 600;
}

.preset-desc-hint {
  font-size: 12px;
  padding: 7px 10px;
  border-radius: var(--radius-sm);
  background: rgba(56, 189, 248, 0.1);
  border: 1px solid rgba(56, 189, 248, 0.25);
  color: #bae6fd;
}

.sliding-recovery-alert {
  margin-top: 12px;
  padding: 10px 12px;
  border-radius: var(--radius-sm);
  background: rgba(120, 53, 15, 0.28);
  border: 1px solid rgba(245, 158, 11, 0.5);
}

.recovery-title {
  font-size: 12.5px;
  font-weight: 700;
  color: #fcd34d;
  margin-bottom: 6px;
}

.recovery-list {
  margin: 0;
  padding-left: 16px;
  font-size: 12px;
  color: #fde68a;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.recovery-ok-line {
  margin-top: 7px;
  font-size: 12.5px;
  font-weight: 700;
  color: #34d399;
}

.preview-breakdown {
  margin-top: 12px;
}

.frame-summary-cards {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(130px, 1fr));
  gap: 8px;
  margin-bottom: 10px;
}

.mini-kv {
  padding: 7px 10px;
  border-radius: var(--radius-sm);
  background: rgba(9, 16, 29, 0.78);
  border: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.mini-kv span {
  font-size: 11px;
  color: var(--text-secondary);
}

.text-emerald {
  color: #34d399;
}

.segment-pills-wrap {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(155px, 1fr));
  gap: 7px;
}

.seg-pill {
  padding: 7px 9px;
  border-radius: 6px;
  background: rgba(15, 23, 42, 0.85);
  border-left: 3px solid #64748b;
  border-top: 1px solid rgba(148, 163, 184, 0.14);
  border-right: 1px solid rgba(148, 163, 184, 0.14);
  border-bottom: 1px solid rgba(148, 163, 184, 0.14);
}

.seg-kind-len {
  border-left-color: #38bdf8;
}
.seg-kind-addr {
  border-left-color: #10b981;
}
.seg-kind-cmd {
  border-left-color: #f59e0b;
}
.seg-kind-seq {
  border-left-color: #a855f7;
}
.seg-kind-data {
  border-left-color: #3b82f6;
}
.seg-kind-crc {
  border-left-color: #ec4899;
}

.seg-top {
  display: flex;
  justify-content: space-between;
  font-size: 11px;
  color: var(--text-secondary);
}

.seg-name {
  font-weight: 600;
  color: #e2e8f0;
}

.seg-hex {
  font-size: 12.5px;
  font-weight: 700;
  color: #7dd3fc;
  margin: 3px 0 2px;
}

.seg-meaning {
  font-size: 11px;
  color: #cbd5e1;
}

.wgs84-card {
  margin-top: 10px;
  padding: 9px 12px;
  border-radius: var(--radius-sm);
  background: linear-gradient(90deg, rgba(6, 78, 59, 0.45) 0%, rgba(15, 23, 42, 0.85) 100%);
  border: 1px solid rgba(16, 185, 129, 0.45);
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 8px;
}

.wgs84-badge {
  font-size: 12px;
  font-weight: 700;
  color: #34d399;
}

.wgs84-coords {
  display: flex;
  flex-wrap: wrap;
  gap: 14px;
  font-size: 12.5px;
  color: #e2e8f0;
}

.wgs84-src {
  font-family: var(--font-sans);
  font-size: 11.5px;
  color: #6ee7b7;
}

.decoded-val-cell strong {
  color: #38bdf8;
  font-size: 13.5px;
}

.unit-text {
  margin-left: 4px;
  color: var(--text-secondary);
}

.hex-ellipsis {
  max-width: 220px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.empty-cell {
  text-align: center;
  color: var(--text-muted);
  padding: 18px !important;
}

@media (max-width: 1200px) {
  .studio-grid,
  .audit-grid {
    grid-template-columns: 1fr;
  }
}
</style>
