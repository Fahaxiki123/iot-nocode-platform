<template>
  <header class="workbench-topbar">
    <!-- Left: Current Page Title & Brief Plain-Chinese Subtitle -->
    <div class="topbar-page-heading">
      <h1 class="page-main-title">{{ activePageMeta.title }}</h1>
      <span class="page-sub-desc">{{ activePageMeta.subtitle }}</span>
    </div>

    <!-- Right: Compact Realtime Status + Site-View Switcher + Data Admin Link -->
    <div class="topbar-right-controls">
      <div class="conn-indicator" :class="connClass" :title="connTooltip">
        <span class="status-dot" :class="connDotClass"></span>
        <span>{{ connText }}</span>
      </div>

      <div class="view-switcher">
        <label for="site-view-select" class="view-label">当前视角：</label>
        <select
          id="site-view-select"
          class="select view-select"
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
        class="btn btn-sm admin-link"
        title="打开数据管理后台"
      >
        <span>数据后台</span>
        <span aria-hidden="true">↗</span>
      </a>
    </div>
  </header>
</template>

<script setup>
import { computed } from 'vue';
import {
  store,
  ACCOUNT_OPTIONS,
  switchActiveAccount
} from '../store/platformStore.js';

const PAGE_HEADERS = {
  grid: {
    title: '运行总览',
    subtitle: '实时掌握各站点设备在线状态、关键指标走势与告警提醒'
  },
  canvas: {
    title: '工艺画面',
    subtitle: '直观查看泵站现场工艺流程、实时仪表读数与远程启停控制'
  },
  gis: {
    title: '地图分布',
    subtitle: '按地理位置查看分散设备分布、在线状态与单机详情'
  },
  nocode: {
    title: '数据与台账',
    subtitle: '查询导出历史监测记录、维护项目设备台账及自定义存储字段'
  },
  protocol: {
    title: '系统接入设置',
    subtitle: '供技术人员配置设备通讯数据项、在线测试报文与查看通讯日志'
  }
};

const activePageMeta = computed(() => {
  return PAGE_HEADERS[store.activeTab] || PAGE_HEADERS.grid;
});

const connClass = computed(() => {
  if (store.wsConnected) return 'is-ok';
  if (store.standaloneFallback && store.standaloneSandboxWs) return 'is-demo';
  return 'is-down';
});

const connDotClass = computed(() => {
  if (store.wsConnected) return 'online';
  if (store.standaloneFallback && store.standaloneSandboxWs) return 'online';
  return 'alarm';
});

const connText = computed(() => {
  if (store.wsConnected) return '实时连接正常';
  if (store.standaloneFallback && store.standaloneSandboxWs) return '本地演示模式';
  return '实时连接已断开';
});

const connTooltip = computed(() => {
  if (store.wsConnected) return '每秒自动同步现场设备最新状态';
  if (store.standaloneFallback) return '当前展示内置演示数据，接入服务后自动切换实时数据';
  return '实时连接中断期间将自动锁定远程控制';
});

function onAccountChange(nextAccount) {
  switchActiveAccount(nextAccount);
}
</script>

<style scoped>
.workbench-topbar {
  background: #ffffff;
  border-bottom: 1px solid var(--border-light);
  padding: 14px 28px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  flex-wrap: wrap;
  position: sticky;
  top: 0;
  z-index: 120;
}

.topbar-page-heading {
  display: flex;
  align-items: baseline;
  gap: 12px;
  flex-wrap: wrap;
}

.page-main-title {
  margin: 0;
  font-size: 20px;
  font-weight: 700;
  color: var(--text-primary);
  letter-spacing: -0.2px;
}

.page-sub-desc {
  font-size: 13px;
  color: var(--text-muted);
}

.topbar-right-controls {
  display: flex;
  align-items: center;
  gap: 12px;
  flex-wrap: wrap;
}

.conn-indicator {
  display: inline-flex;
  align-items: center;
  gap: 7px;
  padding: 5px 12px;
  border-radius: 999px;
  font-size: 13px;
  font-weight: 500;
  background: var(--green-bg);
  color: var(--green-text);
  border: 1px solid var(--green-border);
}

.conn-indicator.is-demo {
  background: var(--primary-soft);
  color: var(--primary);
  border-color: var(--primary-border);
}

.conn-indicator.is-down {
  background: var(--red-bg);
  color: var(--red-text);
  border-color: var(--red-border);
}

.view-switcher {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.view-label {
  font-size: 13px;
  color: var(--text-secondary);
  font-weight: 500;
  white-space: nowrap;
}

.view-select {
  width: auto;
  min-width: 176px;
  padding: 6px 12px;
  font-size: 13.5px;
  font-weight: 500;
}

.admin-link {
  color: var(--text-secondary);
  text-decoration: none;
}

.admin-link:hover {
  color: var(--primary);
  text-decoration: none;
}

@media (max-width: 768px) {
  .workbench-topbar {
    padding: 12px 16px;
  }
  .page-sub-desc {
    display: none;
  }
  .view-label {
    display: none;
  }
  .view-select {
    min-width: 148px;
  }
}
</style>
