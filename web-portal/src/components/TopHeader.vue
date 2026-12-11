<template>
  <header class="portal-header">
    <div class="header-top-row">
      <!-- Brand & Architecture Version -->
      <div class="brand-block">
        <div class="brand-logo" aria-hidden="true">
          <svg viewBox="0 0 32 32" width="26" height="26" fill="none">
            <rect x="2" y="2" width="28" height="28" rx="7" stroke="#38bdf8" stroke-width="2" fill="rgba(56,189,248,0.12)" />
            <circle cx="16" cy="16" r="5" stroke="#10b981" stroke-width="2" />
            <path d="M16 5v4M16 23v4M5 16h4M23 16h4" stroke="#38bdf8" stroke-width="2" stroke-linecap="round" />
          </svg>
        </div>
        <div>
          <div class="brand-title">
            分散终端远程监控与无代码配置平台
            <span class="version-pill">V1.2</span>
          </div>
          <div class="brand-sub">
            10+4N / 14+4N 双协议网关 · PG16 统一主库 · 双模式无代码监控 · 离线 GIS 大屏
          </div>
        </div>
      </div>

      <!-- Global Telemetry Counters & 1s WS Channel Status -->
      <div class="header-metrics-strip">
        <div class="ws-pill" :class="wsStatusClass" :title="wsTooltip">
          <span class="status-dot" :class="wsDotClass"></span>
          <span class="ws-label">{{ wsStatusText }}</span>
          <span v-if="lastTickTimeShort" class="ws-time mono">{{ lastTickTimeShort }}</span>
          <button
            v-if="store.standaloneFallback"
            type="button"
            class="btn btn-xs ws-sim-toggle"
            @click="toggleStandaloneWs"
          >
            {{ store.standaloneSandboxWs ? '模拟断链' : '恢复通道' }}
          </button>
        </div>

        <div class="kpi-chip">
          <span class="kpi-name">可见终端</span>
          <strong class="kpi-val mono">{{ stats.total }}</strong>
        </div>
        <div class="kpi-chip online">
          <span class="kpi-name">在线</span>
          <strong class="kpi-val mono">{{ stats.online }}</strong>
        </div>
        <div class="kpi-chip offline">
          <span class="kpi-name">离线</span>
          <strong class="kpi-val mono">{{ stats.offline }}</strong>
        </div>
        <div class="kpi-chip alarm">
          <span class="kpi-name">告警</span>
          <strong class="kpi-val mono">{{ stats.alarm }}</strong>
        </div>
      </div>

      <!-- Account / Site-Isolation Switcher & NocoBase Base Link -->
      <div class="header-actions-block">
        <div class="account-switcher">
          <label for="account-select" class="switcher-label">
            <span class="isolation-tag">{{ accountMeta.roleBadge }}</span>
          </label>
          <select
            id="account-select"
            class="select account-select"
            :value="store.currentAccount"
            @change="onAccountChange($event.target.value)"
          >
            <option
              v-for="opt in ACCOUNT_OPTIONS"
              :key="opt.account"
              :value="opt.account"
            >
              {{ opt.label }}
            </option>
          </select>
        </div>

        <a
          href="/nocobase/"
          target="_blank"
          rel="noopener noreferrer"
          class="btn btn-sm nocobase-link-btn"
          title="打开统一主库共享的 NocoBase 社区版无代码底座管理后台 (/nocobase/)"
        >
          <span>NocoBase 底座管理</span>
          <span aria-hidden="true">↗</span>
        </a>
      </div>
    </div>

    <!-- 5 Integrated Workspace Navigation Tabs -->
    <nav class="workspace-tabs" aria-label="主工作区导航">
      <button
        v-for="tab in tabs"
        :key="tab.key"
        type="button"
        class="tab-btn"
        :class="{ active: store.activeTab === tab.key }"
        @click="selectTab(tab.key)"
      >
        <span class="tab-part-tag">{{ tab.part }}</span>
        <span class="tab-title">{{ tab.label }}</span>
      </button>
    </nav>
  </header>
</template>

<script setup>
import { computed } from 'vue';
import {
  store,
  ACCOUNT_OPTIONS,
  currentAccountMeta,
  globalStats,
  switchActiveAccount,
  pushToast
} from '../store/platformStore.js';

const tabs = [
  { key: 'protocol', part: '局部 1', label: '协议配置与联调台' },
  { key: 'nocode', part: '局部 2', label: '无代码数据库与台账导出' },
  { key: 'grid', part: '局部 3A', label: '网格积木式监控页' },
  { key: 'canvas', part: '局部 3B', label: '工业组态自由画布' },
  { key: 'gis', part: '局部 4', label: '离线 GIS 地图大屏' }
];

const stats = globalStats;
const accountMeta = currentAccountMeta;

const wsStatusClass = computed(() => {
  if (store.wsConnected) return 'is-live';
  if (store.standaloneFallback && store.standaloneSandboxWs) return 'is-sandbox';
  return 'is-down';
});

const wsDotClass = computed(() => {
  if (store.wsConnected) return 'online';
  if (store.standaloneFallback && store.standaloneSandboxWs) return 'online';
  return 'alarm';
});

const wsStatusText = computed(() => {
  if (store.wsConnected) return 'WS 1s 实时通道已连接';
  if (store.standaloneFallback && store.standaloneSandboxWs) return '独立演示沙箱 (1s 模拟)';
  return 'WS 实时通道断开 · 禁控锁定';
});

const wsTooltip = computed(() => {
  if (store.wsConnected) {
    return `已连接 /ws/realtime?account=${store.currentAccount}，累计接收 ${store.wsTickCount} 帧秒级快照`;
  }
  if (store.standaloneFallback) {
    return '后端未启动时自动启用内置演示数据，连接网关后自动切换真实 REST + 1s WS';
  }
  return '实时 WebSocket 断开，远程控制已自动锁定防止盲控';
});

const lastTickTimeShort = computed(() => {
  if (!store.lastWsTickAt) return '';
  const d = new Date(store.lastWsTickAt);
  if (Number.isNaN(d.getTime())) return '';
  return d.toTimeString().slice(0, 8);
});

function onAccountChange(nextAccount) {
  switchActiveAccount(nextAccount);
}

function selectTab(key) {
  store.activeTab = key;
  if (typeof window !== 'undefined' && window.history?.replaceState) {
    window.history.replaceState(null, '', `#${key}`);
  }
}

function toggleStandaloneWs() {
  store.standaloneSandboxWs = !store.standaloneSandboxWs;
  pushToast(
    store.standaloneSandboxWs
      ? '已恢复沙箱实时通道，在线终端可正常发令'
      : '已模拟 WS 实时通道断链：所有远程控制按钮已自动置灰锁定（防盲控）',
    store.standaloneSandboxWs ? 'success' : 'error'
  );
}
</script>

<style scoped>
.portal-header {
  background: linear-gradient(180deg, #0d1628 0%, #0a1120 100%);
  border-bottom: 1px solid var(--border-subtle);
  position: sticky;
  top: 0;
  z-index: 200;
  backdrop-filter: blur(10px);
}

.header-top-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  padding: 10px 18px;
  flex-wrap: wrap;
}

.brand-block {
  display: flex;
  align-items: center;
  gap: 10px;
}

.brand-logo {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.brand-title {
  font-size: 15.5px;
  font-weight: 700;
  letter-spacing: 0.2px;
  display: flex;
  align-items: center;
  gap: 8px;
  color: #f8fafc;
}

.version-pill {
  font-size: 11px;
  font-weight: 700;
  padding: 1px 7px;
  border-radius: 99px;
  background: rgba(56, 189, 248, 0.18);
  border: 1px solid rgba(56, 189, 248, 0.45);
  color: #7dd3fc;
}

.brand-sub {
  font-size: 11.5px;
  color: var(--text-secondary);
}

.header-metrics-strip {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.ws-pill {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 4px 10px;
  border-radius: 999px;
  font-size: 12px;
  border: 1px solid var(--border-subtle);
  background: rgba(15, 23, 42, 0.8);
}

.ws-pill.is-live {
  border-color: rgba(16, 185, 129, 0.4);
  color: #6ee7b7;
}

.ws-pill.is-sandbox {
  border-color: rgba(56, 189, 248, 0.4);
  color: #7dd3fc;
}

.ws-pill.is-down {
  border-color: rgba(239, 68, 68, 0.55);
  background: rgba(127, 29, 29, 0.35);
  color: #fecaca;
}

.ws-time {
  font-size: 11px;
  opacity: 0.85;
}

.ws-sim-toggle {
  margin-left: 2px;
}

.kpi-chip {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border-radius: var(--radius-sm);
  background: rgba(22, 34, 56, 0.75);
  border: 1px solid var(--border-subtle);
  font-size: 12px;
}

.kpi-name {
  color: var(--text-secondary);
}

.kpi-val {
  font-size: 13.5px;
  color: #f8fafc;
}

.kpi-chip.online .kpi-val {
  color: #34d399;
}

.kpi-chip.offline .kpi-val {
  color: #94a3b8;
}

.kpi-chip.alarm .kpi-val {
  color: #f87171;
}

.header-actions-block {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.account-switcher {
  display: flex;
  align-items: center;
  gap: 7px;
}

.isolation-tag {
  display: inline-block;
  padding: 3px 8px;
  border-radius: var(--radius-sm);
  font-size: 11.5px;
  font-weight: 600;
  background: rgba(99, 102, 241, 0.18);
  border: 1px solid rgba(99, 102, 241, 0.45);
  color: #c7d2fe;
  white-space: nowrap;
}

.account-select {
  width: auto;
  min-width: 245px;
  padding: 5px 10px;
  font-size: 12.5px;
  font-weight: 600;
  background: #091222;
  border-color: rgba(56, 189, 248, 0.35);
}

.nocobase-link-btn {
  border-color: rgba(56, 189, 248, 0.4);
  color: #7dd3fc;
  text-decoration: none;
}

.nocobase-link-btn:hover {
  text-decoration: none;
  background: rgba(56, 189, 248, 0.16);
}

.workspace-tabs {
  display: flex;
  align-items: stretch;
  gap: 4px;
  padding: 0 18px;
  border-top: 1px solid rgba(148, 163, 184, 0.1);
  overflow-x: auto;
}

.tab-btn {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 9px 14px;
  background: transparent;
  border: none;
  border-bottom: 2px solid transparent;
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 13px;
  font-weight: 600;
  cursor: pointer;
  white-space: nowrap;
  transition: all 0.15s ease;
}

.tab-btn:hover {
  color: var(--text-primary);
  background: rgba(56, 189, 248, 0.06);
}

.tab-btn.active {
  color: #38bdf8;
  border-bottom-color: #38bdf8;
  background: linear-gradient(180deg, transparent 0%, rgba(56, 189, 248, 0.1) 100%);
}

.tab-part-tag {
  font-size: 10.5px;
  padding: 1px 6px;
  border-radius: 4px;
  background: rgba(148, 163, 184, 0.14);
  color: #cbd5e1;
}

.tab-btn.active .tab-part-tag {
  background: rgba(56, 189, 248, 0.22);
  color: #bae6fd;
}

@media (max-width: 768px) {
  .header-top-row {
    padding: 10px;
  }
  .brand-sub {
    display: none;
  }
  .account-select {
    min-width: 180px;
  }
  .workspace-tabs {
    padding: 0 8px;
  }
  .tab-btn {
    padding: 8px 10px;
    font-size: 12px;
  }
}
</style>
