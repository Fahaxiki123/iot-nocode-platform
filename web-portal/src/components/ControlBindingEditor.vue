<template>
  <div class="binding-editor">
    <select class="select" :value="validCode" :disabled="!commands.length" aria-label="绑定控制命令"
      @change="bindCommand(binding, terminal, $event.target.value)">
      <option value="">{{ commands.length ? '请选择控制命令' : '无可用下发命令' }}</option>
      <option v-for="cmd in commands" :key="cmd.cmdHex" :value="cmd.cmdHex">
        {{ cmd.name }} · 0x{{ cmd.cmdHex }}
      </option>
    </select>
  </div>
</template>

<script setup>
import { computed } from 'vue';
import { bindCommand, bindingIssue, getTerminalControlCommands } from '../store/platformStore.js';
import { cleanHex } from '../utils/protocolCodec.js';
const props = defineProps({ binding: { type: Object, required: true }, terminal: Object });
const commands = computed(() => getTerminalControlCommands(props.terminal));
const validCode = computed(() => bindingIssue(props.binding, props.terminal) ? '' : cleanHex(props.binding.cmdHex));
</script>

<style scoped>
.binding-editor { min-width: 126px; max-width: 220px; }
.binding-editor select { padding: 5px 8px; min-width: 0; font-size: 12px; }
</style>
