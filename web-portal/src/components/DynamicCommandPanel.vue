<template>
  <div class="dcp-root" :class="{ 'is-compact': compact }">
    <!-- 0. Terminal missing / unbound / forbidden -->
    <div v-if="!terminal" class="dcp-readonly-banner is-muted">
      {{ effectiveLock.reason || '未绑定有效设备，无法执行控制操作' }}
    </div>

    <div v-else-if="fixedIssue" class="dcp-readonly-banner" role="status">{{ fixedIssue }}</div>

    <!-- 1. Read-Only Sensor (0 downlink commands declared in bound template) -->
    <div v-else-if="!findTerminalTemplate(terminal)" class="dcp-readonly-banner">模板缺失或已停用，请核对设备绑定</div>
    <div v-else-if="downlinkCommands.length === 0" class="dcp-readonly-banner">
      <span class="dcp-ro-icon" aria-hidden="true">ℹ</span>
      <span>纯监测传感器（该终端仅支持数据上报，未配置控制命令）</span>
    </div>

    <!-- 2. Dynamic Template-Driven Downlink Controls -->
    <div v-else class="dcp-body">
      <!-- Command selector when a board declares multiple downlink commands -->
      <div v-if="!fixed && (downlinkCommands.length > 1 || !activeCmd)" class="dcp-cmd-switcher">
        <label class="dcp-small-label">控制指令</label>
        <select class="select dcp-cmd-select" v-model="selectedCmdHex" :disabled="isInteractionDisabled">
          <option value="" disabled>请重新选择有效命令</option>
          <option v-for="c in downlinkCommands" :key="c.cmdHex" :value="c.cmdHex">
            0x{{ c.cmdHex }} · {{ c.name }}
          </option>
        </select>
      </div>

      <template v-if="activeCmd">
        <!-- Case A: Single-Slot Switch Command (e.g. 10+4N 0x0102 pump_switch) -->
        <div
          v-if="activeCmd.slots.length === 1 && activeCmd.slots[0].controlWidget === 'switch'"
          class="dcp-single-switch"
        >
          <div v-if="!compact" class="dcp-cmd-caption">
            <span>{{ activeCmd.name }}</span>
            <span class="code-text dcp-hex-tag">0x{{ activeCmd.cmdHex }}</span>
          </div>
          <div class="dcp-btn-row">
            <button
              type="button"
              class="btn btn-success"
              :class="compact ? 'btn-xs' : 'btn-sm'"
              :disabled="isInteractionDisabled"
              @click="submitSingleSwitch(1)"
            >
              {{ getSwitchLabel(activeCmd.slots[0], '1', '启动/开启') }} (1)
            </button>
            <button
              type="button"
              class="btn btn-danger"
              :class="compact ? 'btn-xs' : 'btn-sm'"
              :disabled="isInteractionDisabled"
              @click="submitSingleSwitch(0)"
            >
              {{ getSwitchLabel(activeCmd.slots[0], '0', '停机/关闭') }} (0)
            </button>
          </div>
        </div>

        <!-- Case B: Single-Slot Numeric Setpoint Command (e.g. 0x0103 / 0x0105 target_temp) -->
        <div
          v-else-if="activeCmd.slots.length === 1"
          class="dcp-single-number"
        >
          <div class="dcp-slot-label-row">
            <label class="dcp-slot-label">
              {{ activeCmd.slots[0].label }}
              <span v-if="activeCmd.slots[0].unit" class="dcp-unit">({{ activeCmd.slots[0].unit }})</span>
            </label>
            <span v-if="formatRangeHint(activeCmd.slots[0])" class="dcp-range-hint num-tabular">
              {{ formatRangeHint(activeCmd.slots[0]) }}
            </span>
          </div>
          <div class="dcp-inline-input-row">
            <input
              type="number"
              step="any"
              :min="activeCmd.slots[0].min ?? undefined"
              :max="activeCmd.slots[0].max ?? undefined"
              class="input num-tabular dcp-num-input"
              :class="{ 'is-invalid': slotErrors[0] && slotTouched[0] }"
              v-model="slotInputs[0]"
              :placeholder="slotPlaceholder(activeCmd.slots[0])"
              :disabled="isInteractionDisabled"
              @input="slotTouched[0] = true"
              @blur="slotTouched[0] = true"
            />
            <button
              type="button"
              class="btn btn-primary"
              :class="compact ? 'btn-xs' : 'btn-sm'"
              :disabled="isInteractionDisabled || !isFormValid"
              @click="submitFormCommand"
            >
              {{ sending ? '下发中...' : '下发设定' }}
            </button>
          </div>
          <div v-if="slotErrors[0] && slotTouched[0]" class="dcp-error-text">
            {{ slotErrors[0] }}
          </div>
        </div>

        <!-- Case C: >=2-Slot Combined Command (e.g. 0x0101 / 0x0104 — ZERO implicit slot fill!) -->
        <div v-else class="dcp-combo-form">
          <div class="dcp-combo-notice">
            组合指令 <span class="code-text">0x{{ activeCmd.cmdHex }}</span>：需同时确认全部 {{ activeCmd.slots.length }} 项参数，绝不自动补填默认值
          </div>

          <div class="dcp-combo-grid">
            <div v-for="(slot, idx) in activeCmd.slots" :key="slot.fieldKey + '-' + idx" class="dcp-slot-field">
              <div class="dcp-slot-label-row">
                <label class="dcp-slot-label">
                  {{ slot.label }}
                  <span v-if="slot.unit" class="dcp-unit">({{ slot.unit }})</span>
                </label>
                <span v-if="slot.controlWidget !== 'switch' && formatRangeHint(slot)" class="dcp-range-hint num-tabular">
                  {{ formatRangeHint(slot) }}
                </span>
              </div>

              <!-- Switch slot inside combo command: MUST explicitly pick 0 or 1 -->
              <select
                v-if="slot.controlWidget === 'switch'"
                class="select dcp-combo-select"
                :class="{ 'is-invalid': slotErrors[idx] && slotTouched[idx] }"
                v-model="slotInputs[idx]"
                :disabled="isInteractionDisabled"
                @change="slotTouched[idx] = true"
              >
                <option value="">请选择状态（必选）</option>
                <option value="0">{{ getSwitchLabel(slot, '0', '保持/设为停机') }} (0)</option>
                <option value="1">{{ getSwitchLabel(slot, '1', '设为启动') }} (1)</option>
              </select>

              <!-- Numeric slot inside combo command -->
              <input
                v-else
                type="number"
                step="any"
                :min="slot.min ?? undefined"
                :max="slot.max ?? undefined"
                class="input num-tabular dcp-num-input"
                :class="{ 'is-invalid': slotErrors[idx] && slotTouched[idx] }"
                v-model="slotInputs[idx]"
                :placeholder="slotPlaceholder(slot)"
                :disabled="isInteractionDisabled"
                @input="slotTouched[idx] = true"
                @blur="slotTouched[idx] = true"
              />

              <div v-if="slotErrors[idx] && slotTouched[idx]" class="dcp-error-text">
                {{ slotErrors[idx] }}
              </div>
            </div>
          </div>

          <div class="dcp-combo-footer">
            <button
              type="button"
              class="btn btn-primary dcp-combo-submit"
              :class="compact ? 'btn-xs' : 'btn-sm'"
              :disabled="isInteractionDisabled || !isFormValid"
              @click="submitFormCommand"
            >
              {{ sending ? '下发中...' : '确认下发组合指令' }}
            </button>
            <span v-if="!isFormValid && !isInteractionDisabled" class="dcp-missing-hint">
              {{ firstValidationHint }}
            </span>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup>
import { ref, computed, watch } from 'vue';
import { cleanHex } from '../utils/protocolCodec.js';
import {
  getTerminalControlCommands, bindingIssue, findTerminalTemplate,
  getControlLockState,
  dispatchTerminalCommand
} from '../store/platformStore.js';

const props = defineProps({
  terminal: {
    type: Object,
    default: null
  },
  lockState: {
    type: Object,
    default: null
  },
  binding: Object,
  preferredCmdHex: {
    type: String,
    default: ''
  },
  compact: {
    type: Boolean,
    default: false
  },
  disabledEdit: {
    type: Boolean,
    default: false
  }
});

const sending = ref(false);
const selectedCmdHex = ref('');
const slotInputs = ref([]);
const slotTouched = ref([]);

const effectiveLock = computed(() => {
  if (props.lockState) return props.lockState;
  return getControlLockState(props.terminal);
});

const isInteractionDisabled = computed(() => {
  return Boolean(fixedIssue.value || effectiveLock.value?.locked || props.disabledEdit || sending.value);
});

const downlinkCommands = computed(() => getTerminalControlCommands(props.terminal));

const fixed = computed(() => Boolean(props.binding || props.preferredCmdHex));
const fixedIssue = computed(() => {
  if (props.binding) return bindingIssue(props.binding, props.terminal);
  if (props.preferredCmdHex && !downlinkCommands.value.some(c => c.cmdHex === cleanHex(props.preferredCmdHex))) {
    return '固定命令不可用，请重新绑定';
  }
  return '';
});

const activeCmd = computed(() => {
  if (fixedIssue.value) return null;
  const hex = fixed.value ? cleanHex(props.binding?.cmdHex || props.preferredCmdHex) : selectedCmdHex.value;
  return downlinkCommands.value.find(c => c.cmdHex === hex) || null;
});

// A removed command never silently changes the button into another action.
watch(() => props.terminal?.id, () => {
  const cmds = downlinkCommands.value;
  selectedCmdHex.value = !fixed.value && cmds.length === 1 ? cmds[0].cmdHex : '';
}, { immediate: true });
watch(downlinkCommands, cmds => {
  if (selectedCmdHex.value && !cmds.some(c => c.cmdHex === selectedCmdHex.value)) selectedCmdHex.value = '';
});

watch(() => JSON.stringify([props.terminal?.id, props.terminal?.deviceAddr, props.terminal?.templateId,
  activeCmd.value?.templateRevision, activeCmd.value?.cmdHex, activeCmd.value?.slots, effectiveLock.value.locked]),
  () => {
    const count = activeCmd.value?.slots?.length || 0;
    slotInputs.value = Array(count).fill('');
    slotTouched.value = Array(count).fill(false);
  }, { immediate: true }
);

function getSwitchLabel(slot, key, fallback) {
  const map = slot?.enumLabels;
  if (map && typeof map === 'object' && map[String(key)]) {
    return map[String(key)];
  }
  return fallback;
}

function formatRangeHint(slot) {
  if (!slot) return '';
  const hasMin = slot.min !== null && slot.min !== undefined;
  const hasMax = slot.max !== null && slot.max !== undefined;
  if (hasMin && hasMax) return `${slot.min} ~ ${slot.max}${slot.unit ? ` ${slot.unit}` : ''}`;
  if (hasMin) return `≥ ${slot.min}${slot.unit ? ` ${slot.unit}` : ''}`;
  if (hasMax) return `≤ ${slot.max}${slot.unit ? ` ${slot.unit}` : ''}`;
  return '';
}

function slotPlaceholder(slot) {
  const hasMin = slot && slot.min !== null && slot.min !== undefined;
  const hasMax = slot && slot.max !== null && slot.max !== undefined;
  if (props.compact) {
    if (hasMin && hasMax) return `${slot.min}~${slot.max}`;
    if (hasMin) return `≥${slot.min}`;
    if (hasMax) return `≤${slot.max}`;
    return slot?.label || '数值';
  }
  const hint = formatRangeHint(slot);
  return hint ? `输入 ${hint}` : `输入${slot?.label || '数值'}`;
}

function validateSlotValue(slot, raw) {
  if (raw === '' || raw === null || raw === undefined) {
    return slot.controlWidget === 'switch' ? `请选择「${slot.label}」` : `请填写「${slot.label}」`;
  }
  const num = Number(raw);
  if (!Number.isFinite(num)) {
    return `「${slot.label}」必须是有效数值`;
  }
  if (slot.controlWidget === 'switch') {
    if (num !== 0 && num !== 1) return `「${slot.label}」仅允许 0 或 1`;
    return '';
  }
  if (slot.enumLabels && !Object.hasOwn(slot.enumLabels, String(num))) {
    return '请选择允许的值 ' + Object.keys(slot.enumLabels).join('、');
  }
  if (slot.min !== null && slot.min !== undefined && num < slot.min) {
    return `「${slot.label}」不得小于 ${slot.min}${slot.unit ? ` ${slot.unit}` : ''}`;
  }
  if (slot.max !== null && slot.max !== undefined && num > slot.max) {
    return `「${slot.label}」不得大于 ${slot.max}${slot.unit ? ` ${slot.unit}` : ''}`;
  }
  return '';
}

const slotErrors = computed(() => {
  const slots = activeCmd.value?.slots || [];
  return slots.map((s, idx) => validateSlotValue(s, slotInputs.value[idx]));
});

const isFormValid = computed(() => {
  const slots = activeCmd.value?.slots || [];
  if (slots.length === 0) return false;
  return slotErrors.value.every((err) => !err);
});

const firstValidationHint = computed(() => {
  return slotErrors.value.find((e) => Boolean(e)) || '';
});

async function submitSingleSwitch(val) {
  if (!props.terminal || !activeCmd.value || isInteractionDisabled.value) return;
  const slot = activeCmd.value.slots[0];
  const label = getSwitchLabel(slot, String(val), val === 1 ? '启动' : '停机');
  sending.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: props.terminal,
      cmdDef: activeCmd.value,
      cmdHex: activeCmd.value.cmdHex,
      slotValues: [Number(val)],
      params: { [slot.fieldKey]: Number(val) },
      actionLabel: `${activeCmd.value.name}：${label}`
    });
  } finally {
    sending.value = false;
  }
}

async function submitFormCommand() {
  if (!props.terminal || !activeCmd.value) return;
  slotTouched.value = slotTouched.value.map(() => true);
  if (!isFormValid.value || isInteractionDisabled.value) return;

  const slots = activeCmd.value.slots;
  const values = slots.map((_, idx) => Number(slotInputs.value[idx]));
  const params = {};
  const parts = [];
  slots.forEach((s, idx) => {
    params[s.fieldKey] = values[idx];
    if (s.controlWidget === 'switch') {
      parts.push(`${s.label}=${getSwitchLabel(s, String(values[idx]), String(values[idx]))}(${values[idx]})`);
    } else {
      parts.push(`${s.label}=${values[idx]}${s.unit ? s.unit : ''}`);
    }
  });

  sending.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: props.terminal,
      cmdDef: activeCmd.value,
      cmdHex: activeCmd.value.cmdHex,
      slotValues: values,
      params,
      actionLabel: `${activeCmd.value.name} (${parts.join(', ')})`
    });
  } finally {
    sending.value = false;
  }
}
</script>

<style scoped>
.dcp-root {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.dcp-readonly-banner {
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 8px 10px;
  border-radius: 8px;
  background: #f8fafc;
  border: 1px dashed var(--border-mid);
  color: var(--text-secondary);
  font-size: 12.5px;
  line-height: 1.4;
}

.dcp-readonly-banner.is-muted {
  color: var(--text-muted);
}

.dcp-ro-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 17px;
  height: 17px;
  border-radius: 50%;
  background: var(--blue-bg);
  color: var(--primary);
  font-size: 11px;
  font-weight: 700;
  flex-shrink: 0;
}

.dcp-body {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.dcp-cmd-switcher {
  display: flex;
  align-items: center;
  gap: 8px;
}

.dcp-small-label {
  font-size: 12px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.dcp-cmd-select {
  padding: 4px 8px;
  font-size: 12.5px;
}

.dcp-cmd-caption {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  font-size: 12px;
  color: var(--text-secondary);
  margin-bottom: 6px;
}

.dcp-hex-tag {
  font-size: 11px;
  color: var(--text-muted);
}

.dcp-btn-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.dcp-single-number,
.dcp-combo-form {
  display: flex;
  flex-direction: column;
  gap: 7px;
}

.dcp-combo-notice {
  font-size: 11.5px;
  color: #1d4ed8;
  background: #eff6ff;
  border: 1px solid #bfdbfe;
  border-radius: 6px;
  padding: 5px 8px;
  line-height: 1.35;
}

.dcp-combo-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(120px, 1fr));
  gap: 8px;
}

.dcp-slot-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.dcp-slot-label-row {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 6px;
  flex-wrap: wrap;
}

.dcp-slot-label {
  font-size: 12px;
  font-weight: 600;
  color: var(--text-primary);
}

.dcp-unit {
  font-weight: 400;
  color: var(--text-muted);
}

.dcp-range-hint {
  font-size: 11px;
  color: var(--text-muted);
}

.dcp-inline-input-row {
  display: flex;
  align-items: center;
  gap: 8px;
}

.dcp-num-input,
.dcp-combo-select {
  width: 100%;
  min-width: 0;
  padding: 5px 8px;
  font-size: 12.5px;
}

.dcp-num-input.is-invalid,
.dcp-combo-select.is-invalid {
  border-color: var(--red);
  background: #fffafb;
}

.dcp-error-text {
  font-size: 11.5px;
  color: var(--red-text);
  line-height: 1.3;
}

.dcp-combo-footer {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.dcp-missing-hint {
  font-size: 11.5px;
  color: var(--text-muted);
}

/* Compact overrides for SCADA free-canvas control cards & GIS popups */
.dcp-root.is-compact,
.dcp-root.is-compact .dcp-body,
.dcp-root.is-compact .dcp-single-number,
.dcp-root.is-compact .dcp-combo-form {
  gap: 5px;
}

.dcp-root.is-compact .dcp-combo-notice {
  font-size: 10.5px;
  padding: 3px 6px;
  line-height: 1.3;
}

.dcp-root.is-compact .dcp-combo-grid {
  grid-template-columns: 1fr 1fr;
  gap: 5px;
}

.dcp-root.is-compact .dcp-slot-field {
  gap: 2px;
}

.dcp-root.is-compact .dcp-slot-label {
  font-size: 11px;
}

.dcp-root.is-compact .dcp-range-hint {
  font-size: 10px;
}

.dcp-root.is-compact .dcp-num-input,
.dcp-root.is-compact .dcp-combo-select {
  padding: 3px 6px;
  font-size: 11.5px;
}

.dcp-root.is-compact .dcp-combo-footer {
  gap: 5px;
}

.dcp-root.is-compact .dcp-readonly-banner {
  padding: 6px 8px;
  font-size: 11.5px;
}

.dcp-root.is-compact .dcp-missing-hint {
  font-size: 10.5px;
}
</style>
