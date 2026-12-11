<template>
  <!-- Boot Session Verification Loading State -->
  <div v-if="store.authChecking" class="boot-checking-screen">
    <div class="boot-card">正在验证登录会话...</div>
  </div>

  <!-- Unauthenticated -> Clean Light-Theme Enterprise Login View -->
  <LoginView v-else-if="!isAuthenticated" />

  <!-- Authenticated -> Light-Theme Enterprise Workbench -->
  <div v-else class="workbench-layout">
    <aside class="workbench-sidebar" aria-label="主导航菜单">
      <div class="sidebar-brand">
        <div class="brand-mark" aria-hidden="true">
          <svg viewBox="0 0 32 32" width="26" height="26" fill="none">
            <rect width="32" height="32" rx="8" fill="#2563EB" />
            <circle cx="16" cy="16" r="5" stroke="#FFFFFF" stroke-width="2.2" />
            <path d="M16 6v3.5M16 22.5V26M6 16h3.5M22.5 16H26" stroke="#FFFFFF" stroke-width="2.2" stroke-linecap="round" />
          </svg>
        </div>
        <div class="brand-texts">
          <div class="brand-name">远程监控工作台</div>
          <div class="brand-caption">分散站点与设备管理</div>
        </div>
      </div>

      <nav class="sidebar-nav">
        <div class="nav-group-label">日常监控与运营</div>
        <button
          v-for="item in primaryNavItems"
          :key="item.key"
          type="button"
          class="sidebar-link"
          :class="{ active: store.activeTab === item.key }"
          @click="selectNav(item.key)"
        >
          <span class="nav-icon" v-html="item.svg"></span>
          <span class="nav-text">{{ item.label }}</span>
        </button>

        <div class="sidebar-spacer"></div>

        <div class="nav-group-label">技术维护</div>
        <button
          type="button"
          class="sidebar-link"
          :class="{ active: store.activeTab === 'protocol' }"
          @click="selectNav('protocol')"
        >
          <span class="nav-icon" v-html="settingsIcon"></span>
          <span class="nav-text">系统接入设置</span>
        </button>
      </nav>
    </aside>

    <div class="workbench-content-col">
      <TopHeader />

      <nav class="mobile-nav-strip" aria-label="移动端导航">
        <button
          v-for="item in allNavItems"
          :key="item.key"
          type="button"
          class="mobile-nav-btn"
          :class="{ active: store.activeTab === item.key }"
          @click="selectNav(item.key)"
        >
          {{ item.label }}
        </button>
      </nav>

      <main class="workbench-main">
        <GridBuilder v-if="store.activeTab === 'grid'" />
        <FreeCanvasScada v-else-if="store.activeTab === 'canvas'" />
        <OfflineGisScreen v-else-if="store.activeTab === 'gis'" />
        <NoCodeDatabase v-else-if="store.activeTab === 'nocode'" />
        <ProtocolStudio v-else />
      </main>
    </div>
  </div>

  <!-- Global Toast Stack (visible on both Login & Workbench) -->
  <div v-if="store.toasts.length" class="toast-stack" role="status" aria-live="polite">
    <div
      v-for="t in store.toasts"
      :key="t.id"
      class="toast-item"
      :class="t.type"
    >
      <span>{{ t.type === 'error' ? '⚠' : t.type === 'success' ? '✓' : 'ℹ' }}</span>
      <span>{{ t.message }}</span>
    </div>
  </div>
</template>

<script setup>
import { onMounted } from 'vue';
import LoginView from './components/LoginView.vue';
import TopHeader from './components/TopHeader.vue';
import GridBuilder from './components/GridBuilder.vue';
import FreeCanvasScada from './components/FreeCanvasScada.vue';
import OfflineGisScreen from './components/OfflineGisScreen.vue';
import NoCodeDatabase from './components/NoCodeDatabase.vue';
import ProtocolStudio from './components/ProtocolStudio.vue';
import { store, isAuthenticated, startPortalLifecycle } from './store/platformStore.js';

const primaryNavItems = [
  {
    key: 'grid',
    label: '运行总览',
    svg: '<svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="2.5" y="2.5" width="6" height="6" rx="1.5"/><rect x="11.5" y="2.5" width="6" height="6" rx="1.5"/><rect x="2.5" y="11.5" width="6" height="6" rx="1.5"/><rect x="11.5" y="11.5" width="6" height="6" rx="1.5"/></svg>'
  },
  {
    key: 'canvas',
    label: '工艺画面',
    svg: '<svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M2.5 14.5h4l2.5-9 3 11 2-5h3.5" stroke-linecap="round" stroke-linejoin="round"/></svg>'
  },
  {
    key: 'gis',
    label: '地图分布',
    svg: '<svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M10 17.5s5.5-4.8 5.5-9.2a5.5 5.5 0 1 0-11 0c0 4.4 5.5 9.2 5.5 9.2Z"/><circle cx="10" cy="8.2" r="2"/></svg>'
  },
  {
    key: 'nocode',
    label: '数据与台账',
    svg: '<svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.8"><rect x="3" y="3" width="14" height="14" rx="2"/><path d="M3 7.5h14M7.5 7.5V17"/></svg>'
  }
];

const settingsIcon =
  '<svg viewBox="0 0 20 20" width="18" height="18" fill="none" stroke="currentColor" stroke-width="1.8"><circle cx="10" cy="10" r="2.6"/><path d="M10 2.5v2M10 15.5v2M2.5 10h2M15.5 10h2M4.7 4.7l1.4 1.4M13.9 13.9l1.4 1.4M15.3 4.7l-1.4 1.4M6.1 13.9l-1.4 1.4" stroke-linecap="round"/></svg>';

const allNavItems = [...primaryNavItems, { key: 'protocol', label: '系统接入设置' }];
const validTabs = ['grid', 'canvas', 'gis', 'nocode', 'protocol'];

function selectNav(key) {
  store.activeTab = key;
  if (typeof window !== 'undefined' && window.history?.replaceState) {
    window.history.replaceState(null, '', `#${key}`);
  }
}

onMounted(() => {
  if (typeof window !== 'undefined') {
    const hash = window.location.hash.replace(/^#/, '').trim();
    if (validTabs.includes(hash)) {
      store.activeTab = hash;
    } else {
      store.activeTab = 'grid';
    }
  }
  startPortalLifecycle();
});
</script>

<style scoped>
.boot-checking-screen {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  background: var(--bg-app);
}

.boot-card {
  padding: 18px 28px;
  border-radius: var(--radius-md);
  background: #ffffff;
  border: 1px solid var(--border-light);
  box-shadow: var(--shadow-card);
  color: var(--text-secondary);
  font-size: 14px;
  font-weight: 500;
}

.workbench-layout {
  min-height: 100vh;
  display: flex;
  background: var(--bg-app);
}

.workbench-sidebar {
  width: 228px;
  flex-shrink: 0;
  background: #ffffff;
  border-right: 1px solid var(--border-light);
  display: flex;
  flex-direction: column;
  position: sticky;
  top: 0;
  height: 100vh;
  z-index: 130;
}

.sidebar-brand {
  display: flex;
  align-items: center;
  gap: 11px;
  padding: 18px 20px;
  border-bottom: 1px solid var(--border-light);
}

.brand-mark {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.brand-name {
  font-size: 15.5px;
  font-weight: 700;
  color: var(--text-primary);
  line-height: 1.25;
}

.brand-caption {
  font-size: 12px;
  color: var(--text-muted);
}

.sidebar-nav {
  flex: 1;
  padding: 16px 12px 20px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.nav-group-label {
  padding: 6px 10px 4px;
  font-size: 11.5px;
  font-weight: 600;
  color: #94a3b8;
  letter-spacing: 0.4px;
}

.sidebar-spacer {
  flex: 1;
  min-height: 24px;
  border-bottom: 1px solid #f1f5f9;
  margin-bottom: 10px;
}

.sidebar-link {
  display: flex;
  align-items: center;
  gap: 10px;
  width: 100%;
  padding: 10px 12px;
  border: none;
  border-radius: 9px;
  background: transparent;
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 14px;
  font-weight: 500;
  cursor: pointer;
  text-align: left;
  transition: all 0.14s ease;
}

.sidebar-link:hover {
  background: var(--bg-subtle);
  color: var(--text-primary);
}

.sidebar-link.active {
  background: var(--primary-soft);
  color: var(--primary);
  font-weight: 600;
}

.nav-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.workbench-content-col {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
}

.mobile-nav-strip {
  display: none;
}

.workbench-main {
  flex: 1;
  padding: 22px 28px 32px;
  max-width: 1680px;
  width: 100%;
  min-width: 0;
  margin: 0 auto;
}

@media (max-width: 768px) {
  .workbench-sidebar {
    display: none;
  }
  .mobile-nav-strip {
    display: flex;
    gap: 6px;
    padding: 8px 14px;
    background: #ffffff;
    border-bottom: 1px solid var(--border-light);
    overflow-x: auto;
  }
  .mobile-nav-btn {
    border: 1px solid var(--border-light);
    background: var(--bg-subtle);
    color: var(--text-secondary);
    padding: 6px 12px;
    border-radius: 999px;
    font-size: 13px;
    font-weight: 500;
    white-space: nowrap;
    cursor: pointer;
  }
  .mobile-nav-btn.active {
    background: var(--primary);
    border-color: var(--primary);
    color: #ffffff;
    font-weight: 600;
  }
  .workbench-main {
    padding: 14px 14px 24px;
  }
}
</style>
