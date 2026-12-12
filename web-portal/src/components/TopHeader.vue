<template>
  <header class="workbench-topbar">
    <!-- Left: Current Page Title & Brief Plain-Chinese Subtitle -->
    <div class="topbar-page-heading">
      <h1 class="page-main-title">{{ activePageMeta.title }}</h1>
      <span v-if="store.localPreview" role="status" class="preview-note">本机演示 · 模拟数据 · 关闭即重置</span>
      <span v-else class="page-sub-desc">{{ activePageMeta.subtitle }}</span>
    </div>

    <!-- Right: Compact Realtime Status + Current Authenticated Session + Logout -->
    <div class="topbar-right-controls">
      <div class="conn-indicator" :class="connClass" :title="connTooltip">
        <span class="status-dot" :class="connDotClass"></span>
        <span>{{ connText }}</span>
      </div>

      <div v-if="store.authUser" class="user-session-pill">
        <span class="user-session-text">
          当前登录：<strong>{{ store.authUser.displayName }}</strong> · {{ store.authUser.scopeLabel }}
        </span>
      </div>

      <a
        v-if="store.nocobaseEnabled && store.authUser?.isAdmin"
        href="/nocobase/"
        target="_blank"
        rel="noopener noreferrer"
        class="btn btn-sm admin-link"
        title="打开数据管理后台"
      >
        <span>数据后台</span>
        <span aria-hidden="true">↗</span>
      </a>

      <button
        type="button"
        class="btn btn-sm logout-btn"
        @click="handleLogout"
      >
        退出登录
      </button>
    </div>
  </header>
</template>

<script setup>
import { computed } from 'vue';
import { store, logoutSession } from '../store/platformStore.js';

const PAGE_HEADERS = {
  grid: {
    title: '运行总览',
    subtitle: '查看通信状态、测点趋势与告警'
  },
  canvas: {
    title: '工艺画面',
    subtitle: '查看工艺流程、测点读数与设备控制'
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
    subtitle: '供技术人员配置设备通讯数据项、在线测试报文、查看日志及管理账号权限'
  }
};

const activePageMeta = computed(() => {
  return PAGE_HEADERS[store.activeTab] || PAGE_HEADERS.grid;
});

const connClass = computed(() => (store.wsConnected ? 'is-ok' : 'is-down'));
const connDotClass = computed(() => (store.wsConnected ? 'online' : 'alarm'));
const connText = computed(() => (store.wsConnected ? '实时连接正常' : '实时连接已断开'));
const connTooltip = computed(() =>
  store.localPreview ? '仅同步本机模拟数据，不连接现场设备' :
    store.wsConnected ? '每秒自动同步现场设备最新状态' : '实时连接中断期间将自动锁定远程控制'
);

async function handleLogout() {
  await logoutSession();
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

.preview-note {
  padding: 4px 10px;
  border: 1px solid #f5cb76;
  border-radius: var(--radius-sm);
  background: #fffaeb;
  color: #854d0e;
  font-size: 13px;
  font-weight: 600;
  white-space: nowrap;
}

.topbar-right-controls {
  display: flex;
  align-items: center;
  gap: 10px;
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

.conn-indicator.is-down {
  background: var(--red-bg);
  color: var(--red-text);
  border-color: var(--red-border);
}

.user-session-pill {
  padding: 5px 12px;
  border-radius: var(--radius-sm);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  font-size: 13px;
  color: var(--text-secondary);
}

.user-session-pill strong {
  color: var(--text-primary);
  font-weight: 600;
}

.admin-link {
  color: var(--text-secondary);
  text-decoration: none;
}

.admin-link:hover {
  color: var(--primary);
  text-decoration: none;
}

.logout-btn {
  color: var(--text-secondary);
}

.logout-btn:hover {
  color: var(--red-text);
  border-color: var(--red-border);
  background: var(--red-bg);
}

@media (max-width: 768px) {
  .workbench-topbar {
    padding: 12px 16px;
  }
  .page-sub-desc {
    display: none;
  }
}
</style>
