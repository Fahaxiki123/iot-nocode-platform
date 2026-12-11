<template>
  <div class="portal-shell">
    <TopHeader />

    <main class="workspace-main">
      <ProtocolStudio v-if="store.activeTab === 'protocol'" />
      <NoCodeDatabase v-else-if="store.activeTab === 'nocode'" />
      <GridBuilder v-else-if="store.activeTab === 'grid'" />
      <FreeCanvasScada v-else-if="store.activeTab === 'canvas'" />
      <OfflineGisScreen v-else />
    </main>

    <!-- Global Non-Blocking Toast Notifications -->
    <div v-if="store.toasts.length" class="toast-stack" role="status" aria-live="polite">
      <div
        v-for="t in store.toasts"
        :key="t.id"
        class="toast-item"
        :class="t.type"
      >
        <span>{{ t.type === 'error' ? '⛔' : t.type === 'success' ? '✓' : 'ℹ' }}</span>
        <span>{{ t.message }}</span>
      </div>
    </div>
  </div>
</template>

<script setup>
import { onMounted } from 'vue';
import TopHeader from './components/TopHeader.vue';
import ProtocolStudio from './components/ProtocolStudio.vue';
import NoCodeDatabase from './components/NoCodeDatabase.vue';
import GridBuilder from './components/GridBuilder.vue';
import FreeCanvasScada from './components/FreeCanvasScada.vue';
import OfflineGisScreen from './components/OfflineGisScreen.vue';
import { store, startPortalLifecycle } from './store/platformStore.js';

const validTabs = ['protocol', 'nocode', 'grid', 'canvas', 'gis'];

onMounted(() => {
  if (typeof window !== 'undefined') {
    const hash = window.location.hash.replace(/^#/, '').trim();
    if (validTabs.includes(hash)) {
      store.activeTab = hash;
    } else {
      store.activeTab = 'protocol';
    }
  }
  startPortalLifecycle();
});
</script>

<style scoped>
.portal-shell {
  min-height: 100vh;
  display: flex;
  flex-direction: column;
}
</style>
