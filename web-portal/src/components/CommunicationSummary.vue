<template>
  <div class="comm-summary" v-if="terminal">
    <strong>{{ channel }}</strong>
    <span>最近通信 {{ formatDateTime(terminal.lastCommAt) }}</span>
    <span>最近采样 {{ formatDateTime(terminal.lastCollectedAt) }}</span>
    <template v-if="terminal.reportIntervalSec > 0">
      <span>常规签到 {{ terminal.lastRegularAt ? formatDateTime(terminal.lastRegularAt) : '等待首次签到' }}</span>
      <span>预计上报 {{ formatDateTime(terminal.nextExpectedCheckinAt) }}</span>
      <span>失联判定 {{ formatDateTime(terminal.offlineDeadlineAt) }}</span>
    </template>
  </div>
</template>
<script setup>
import { computed } from 'vue';
import { formatDateTime, store } from '../store/platformStore.js';
const props = defineProps({ terminal: Object });
const channel = computed(() => {
  if (!store.wsConnected) return '实时连接中断 · 显示上次快照';
  if (props.terminal.onlineStatus === 'sleeping') return '按计划等待 · 当前不可下发';
  return props.terminal.downlinkSessionAvailable ? '下行通道可用' : '当前无下行通道';
});
</script>
<style scoped>
.comm-summary {
  display: flex; flex-wrap: wrap; gap: 4px 16px; color: var(--text-secondary);
  padding: 8px 0; font-size: 12px; line-height: 1.6;
}
.comm-summary strong { display: block; flex-basis: 100%; color: var(--text-primary); }
</style>
