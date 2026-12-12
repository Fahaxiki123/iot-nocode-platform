<template>
  <select v-if="layoutGroups.length" aria-label="画面分组" class="select" :value="store.layoutGroup" @change="selectLayoutGroup($event.target.value)">
    <option v-for="g in layoutGroups" :key="g" :value="g">{{ g === 'ALL' ? '全局布局' : g }}</option>
  </select>
</template>
<script setup>
import { store, layoutGroups, selectLayoutGroup } from '../store/platformStore.js';
</script>
<style scoped>
.select { width: auto; max-width: 180px; }
</style>
