<template>
  <div class="overview-page">
    <!-- ==================== 标准简洁总览视图 ==================== -->
    <template v-if="!customLayoutMode">
      <!-- Row 1: 3-Second Focus — 4 Clickable KPI Summary Cards -->
      <section class="kpi-row" aria-label="核心运行指标">
        <button
          type="button"
          class="kpi-card"
          :class="{ selected: statusFilter === 'all' }"
          @click="setKpiFilter('all')"
        >
          <div class="kpi-top">
            <span class="kpi-label">设备总数</span>
            <span class="kpi-tag neutral">{{ store.authUser?.scopeLabel || '当前视角' }}</span>
          </div>
          <div class="kpi-number num-tabular">{{ stats.total }} <small>台</small></div>
          <div class="kpi-foot">点击查看当前权限内所有设备</div>
        </button>

        <button
          type="button"
          class="kpi-card"
          :class="{ selected: statusFilter === 'online' }"
          @click="setKpiFilter('online')"
        >
          <div class="kpi-top">
            <span class="kpi-label">正常运行</span>
            <span class="kpi-tag green">在线率 {{ stats.onlineRate }}%</span>
          </div>
          <div class="kpi-number text-green num-tabular">{{ normalRunningCount }} <small>台</small></div>
          <div class="kpi-foot">通讯与监测指标均正常</div>
        </button>

        <button
          type="button"
          class="kpi-card"
          :class="{ selected: statusFilter === 'alarm', 'has-alert': stats.alarm > 0 }"
          @click="setKpiFilter('alarm')"
        >
          <div class="kpi-top">
            <span class="kpi-label">当前告警</span>
            <span class="kpi-tag" :class="stats.alarm > 0 ? 'red' : 'green'">
              {{ stats.alarm > 0 ? '需重点关注' : '运行平稳' }}
            </span>
          </div>
          <div class="kpi-number num-tabular" :class="stats.alarm > 0 ? 'text-red' : ''">
            {{ stats.alarm }} <small>台</small>
          </div>
          <div class="kpi-foot">{{ stats.alarm > 0 ? '点击筛选查看异常告警设备' : '当前无超限告警设备' }}</div>
        </button>

        <button
          type="button"
          class="kpi-card"
          :class="{ selected: statusFilter === 'offline' }"
          @click="setKpiFilter('offline')"
        >
          <div class="kpi-top">
            <span class="kpi-label">离线失联</span>
            <span class="kpi-tag slate">自动防误控保护</span>
          </div>
          <div class="kpi-number text-slate num-tabular">{{ stats.offline }} <small>台</small></div>
          <div class="kpi-foot">离线期间自动锁定远程控制</div>
        </button>
      </section>

      <!-- Row 2: Visual Analytics (Dynamic No-Code Metric Trend Chart + Alerts Feed) -->
      <section class="analytics-row">
        <div class="card trend-overview-card">
          <div class="card-header">
            <div>
              <h2 class="card-title">重点设备运行趋势</h2>
              <div class="card-subtitle">动态联动无代码数据表数值字段，实时跟踪单机曲线变化</div>
            </div>

            <div class="trend-controls">
              <select
                class="select trend-device-select"
                v-model="store.selectedTerminalAddr"
                aria-label="选择查看趋势的设备"
              >
                <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
                  {{ t.name }}（{{ t.deviceAddr }}）
                </option>
              </select>

              <div class="metric-pill-group">
                <button
                  v-for="m in dynamicNumericMetrics.slice(0, 5)"
                  :key="m.key"
                  type="button"
                  class="pill-tab"
                  :class="{ active: overviewMetric === m.key }"
                  @click="overviewMetric = m.key"
                >
                  {{ m.label }}
                </button>
                <select
                  v-if="dynamicNumericMetrics.length > 5"
                  class="select btn-xs"
                  style="width: auto; min-width: 120px"
                  v-model="overviewMetric"
                >
                  <option v-for="m in dynamicNumericMetrics" :key="m.key" :value="m.key">
                    {{ m.label }}
                  </option>
                </select>
              </div>
            </div>
          </div>

          <div class="trend-summary-strip num-tabular">
            <div class="t-stat">
              <span>当前读数</span>
              <strong>{{ trendStats(overviewMetric, focusTerm).last }} {{ metricMeta(overviewMetric).unit }}</strong>
            </div>
            <div class="t-stat">
              <span>近期平均</span>
              <strong>{{ trendStats(overviewMetric, focusTerm).avg }} {{ metricMeta(overviewMetric).unit }}</strong>
            </div>
            <div class="t-stat">
              <span>最高峰值</span>
              <strong>{{ trendStats(overviewMetric, focusTerm).max }} {{ metricMeta(overviewMetric).unit }}</strong>
            </div>
            <div class="t-stat">
              <span>设备状态</span>
              <span class="badge" :class="termStatusBadgeClass(focusTerm)">
                {{ termStatusText(focusTerm) }}
              </span>
            </div>
          </div>

          <div class="chart-box">
            <svg viewBox="0 0 640 185" class="clean-trend-svg" preserveAspectRatio="none">
              <defs>
                <linearGradient id="overviewBlueArea" x1="0" y1="0" x2="0" y2="1">
                  <stop offset="0%" stop-color="#2563EB" stop-opacity="0.2" />
                  <stop offset="100%" stop-color="#2563EB" stop-opacity="0.0" />
                </linearGradient>
              </defs>
              <line
                v-for="gy in [32, 84, 136]"
                :key="gy"
                x1="14"
                :y1="gy"
                x2="626"
                :y2="gy"
                stroke="#E2E8F0"
                stroke-dasharray="4 4"
              />
              <path :d="buildTrendAreaPath(overviewMetric, focusTerm, 612, 140)" fill="url(#overviewBlueArea)" />
              <polyline
                :points="buildTrendPolyline(overviewMetric, focusTerm, 612, 140)"
                fill="none"
                stroke="#2563EB"
                stroke-width="2.5"
                stroke-linejoin="round"
                stroke-linecap="round"
              />
              <circle
                v-for="(pt, pIdx) in getTrendPointsCoords(overviewMetric, focusTerm, 612, 140)"
                :key="pIdx"
                :cx="pt.x"
                :cy="pt.y"
                :r="pIdx === getTrendPointsCoords(overviewMetric, focusTerm, 612, 140).length - 1 ? 4.5 : 2.2"
                :fill="pIdx === getTrendPointsCoords(overviewMetric, focusTerm, 612, 140).length - 1 ? '#1D4ED8' : '#60A5FA'"
              />
            </svg>
          </div>
        </div>

        <!-- Right: Active Alerts & Offline Attention List -->
        <div class="card alerts-feed-card">
          <div class="card-header">
            <div>
              <h2 class="card-title">异常与待处理提醒</h2>
              <div class="card-subtitle">优先展示当前超限告警或离线失联设备</div>
            </div>
            <span class="badge" :class="attentionTerminals.length > 0 ? 'badge-warn' : 'badge-online'">
              {{ attentionTerminals.length > 0 ? `${attentionTerminals.length} 项待关注` : '全部正常' }}
            </span>
          </div>

          <div v-if="attentionTerminals.length > 0" class="attention-list">
            <div
              v-for="item in attentionTerminals.slice(0, 5)"
              :key="item.deviceAddr"
              class="attention-item"
            >
              <div class="att-left">
                <span
                  class="status-dot"
                  :class="item.onlineStatus !== 'online' ? 'offline' : 'alarm'"
                ></span>
                <div>
                  <div class="att-name">{{ item.name }}（{{ item.deviceAddr }}）</div>
                  <div class="att-reason">
                    {{
                      item.onlineStatus !== 'online'
                        ? `通讯中断 · 最后在线 ${formatShortTime(item.lastSeenAt)}`
                        : item.alarmMessage || `出水压力偏高 (${formatMetricNumber(item.latestMetrics?.pressure, '-')} MPa)`
                    }}
                  </div>
                </div>
              </div>
              <button type="button" class="btn btn-xs" @click="openDeviceDrawer(item)">
                查看详情
              </button>
            </div>
          </div>

          <div v-else class="calm-empty-state">
            <div class="calm-check">✓</div>
            <div class="calm-title">当前所有设备运行平稳</div>
            <div class="calm-desc">未检测到压力超限告警或离线失联设备</div>
          </div>
        </div>
      </section>

      <!-- Row 3: Spacious Real-Time Device Status List -->
      <section class="card device-list-card">
        <div class="card-header">
          <div>
            <h2 class="card-title">设备实时状态列表</h2>
            <div class="card-subtitle">
              共筛选出 <strong>{{ filteredTableTerminals.length }}</strong> 台设备，点击「远程操作 / 详情」可执行受控启停或登记检修
            </div>
          </div>

          <div class="list-filter-bar">
            <input
              class="input search-input"
              v-model="tableKeyword"
              placeholder="搜索设备名称或编号..."
              aria-label="搜索设备名称或编号"
            />

            <select class="select site-filter-select" v-model="siteFilter" aria-label="按站点筛选">
              <option value="">全部所属站点</option>
              <option v-for="s in visibleSites" :key="s.id" :value="String(s.id)">
                {{ s.name }}
              </option>
            </select>

            <div class="status-pills">
              <button
                v-for="st in statusPills"
                :key="st.key"
                type="button"
                class="pill-tab"
                :class="{ active: statusFilter === st.key }"
                @click="setKpiFilter(st.key)"
              >
                {{ st.label }}
              </button>
            </div>

            <button
              type="button"
              class="btn btn-sm"
              title="切换到自定义积木卡片排版模式"
              @click="customLayoutMode = true"
            >
              自定义排版
            </button>
          </div>
        </div>

        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>设备名称与编号</th>
                <th>所属站点</th>
                <th>协议</th>
                <th>运行状态</th>
                <th>出水压力</th>
                <th>瞬时流量</th>
                <th>设备温度</th>
                <th>水泵状态</th>
                <th>最后更新时间</th>
                <th style="text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="t in pagedTerminals" :key="t.deviceAddr">
                <td>
                  <div class="dev-primary-name">{{ t.name }}</div>
                  <div class="dev-sub-code code-text">编号 {{ t.deviceAddr }}</div>
                </td>
                <td>{{ findSiteName(t.siteId) }}</td>
                <td><span class="badge badge-offline">{{ t.protocolVersion }}</span></td>
                <td>
                  <span class="badge" :class="termStatusBadgeClass(t)">
                    {{ termStatusText(t) }}
                  </span>
                </td>
                <td class="num-tabular">
                  <strong>{{ formatMetricNumber(t.latestMetrics?.pressure) }}</strong>
                  <span v-if="t.latestMetrics?.pressure !== undefined && t.latestMetrics?.pressure !== null" class="unit-muted"> MPa</span>
                </td>
                <td class="num-tabular">
                  {{ formatMetricNumber(t.latestMetrics?.flow_rate) }}
                  <span v-if="t.latestMetrics?.flow_rate !== undefined && t.latestMetrics?.flow_rate !== null" class="unit-muted"> m³/h</span>
                </td>
                <td class="num-tabular">
                  {{ formatMetricNumber(t.latestMetrics?.temperature) }}
                  <span v-if="t.latestMetrics?.temperature !== undefined && t.latestMetrics?.temperature !== null" class="unit-muted"> °C</span>
                </td>
                <td>
                  <span class="pump-text" :class="{ running: t.onlineStatus === 'online' && t.latestMetrics?.pump_running }">
                    {{
                      t.onlineStatus !== 'online'
                        ? '未知（离线）'
                        : t.latestMetrics?.pump_running === undefined
                          ? '—'
                          : t.latestMetrics.pump_running
                            ? '运行中'
                            : '已停机'
                    }}
                  </span>
                </td>
                <td class="num-tabular text-muted">{{ formatDateTime(t.lastSeenAt) }}</td>
                <td style="text-align: right">
                  <button type="button" class="btn btn-sm" @click="openDeviceDrawer(t)">
                    远程操作 / 详情
                  </button>
                </td>
              </tr>
              <tr v-if="pagedTerminals.length === 0">
                <td colspan="10" class="empty-table-msg">没有符合当前筛选条件的设备</td>
              </tr>
            </tbody>
          </table>
        </div>

        <div v-if="totalPages > 1" class="pagination-bar">
          <span class="page-info">
            第 {{ currentPage }} / {{ totalPages }} 页（共 {{ filteredTableTerminals.length }} 台设备）
          </span>
          <div class="page-btns">
            <button type="button" class="btn btn-sm" :disabled="currentPage <= 1" @click="currentPage--">
              上一页
            </button>
            <button type="button" class="btn btn-sm" :disabled="currentPage >= totalPages" @click="currentPage++">
              下一页
            </button>
          </div>
        </div>
      </section>
    </template>

    <!-- ==================== 自定义积木排版视图 (严格 honoring w.deviceAddr 绑定 — #1) ==================== -->
    <template v-else>
      <section class="card custom-editor-bar">
        <div class="editor-bar-left">
          <span class="badge badge-info">自定义积木排版</span>
          <span class="editor-tip">每张卡片支持绑定独立设备与动态字段，电脑端 1~4 列可调，手机端自动单列流式排布</span>
        </div>

        <div class="editor-bar-right">
          <select class="select btn-sm" style="width: auto; min-width: 170px" v-model="newWidgetType">
            <option value="stat_card">+ 新增数值卡片</option>
            <option value="radial_gauge">+ 新增环形仪表盘</option>
            <option value="trend_chart">+ 新增实时趋势图</option>
            <option value="remote_control">+ 新增远程控制卡</option>
            <option value="quick_ledger_form">+ 新增检修快捷登记</option>
            <option value="detail_table">+ 新增设备状态表</option>
          </select>
          <button type="button" class="btn btn-sm" @click="addWidget">添加组件</button>
          <button type="button" class="btn btn-sm" @click="resetDefaultWidgets">恢复默认</button>
          <button type="button" class="btn btn-sm btn-primary" :disabled="savingLayout" @click="saveGridLayout">
            {{ savingLayout ? '保存中...' : '保存排版' }}
          </button>
          <button type="button" class="btn btn-sm" @click="customLayoutMode = false">
            返回标准总览
          </button>
        </div>
      </section>

      <div class="widgets-grid">
        <article
          v-for="(w, idx) in widgets"
          :key="w.id"
          class="card widget-card is-editing"
          :class="[`span-${w.colSpan}`, { 'is-drag-over': dragOverIdx === idx }]"
          draggable="true"
          @dragstart="onDragStart(idx)"
          @dragover.prevent="onDragOver(idx)"
          @dragleave="dragOverIdx = -1"
          @drop="onDrop(idx)"
        >
          <div class="widget-head">
            <div class="widget-title-wrap">
              <span class="drag-handle" title="拖拽排序">⋮⋮</span>
              <input class="input input-compact" v-model="w.title" style="width: 145px" />
            </div>

            <div class="widget-edit-bar">
              <!-- Explicit Device Binding Selector per Widget (#1) -->
              <select
                v-if="w.type !== 'detail_table'"
                class="select input-compact"
                style="min-width: 140px"
                v-model="w.deviceAddr"
                title="指定绑定设备"
              >
                <option value="">跟随当前设备</option>
                <option
                  v-if="w.deviceAddr && !visibleTerminals.some((t) => t.deviceAddr === w.deviceAddr)"
                  :value="w.deviceAddr"
                >
                  无权限/未知 ({{ w.deviceAddr }})
                </option>
                <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
                  {{ t.deviceAddr }} · {{ t.name }}
                </option>
              </select>

              <!-- Dynamic Metric Selector from store.nocodeTables (#14) -->
              <select
                v-if="['stat_card', 'radial_gauge', 'trend_chart'].includes(w.type)"
                class="select input-compact"
                style="min-width: 120px"
                v-model="w.metricKey"
              >
                <option v-for="m in dynamicNumericMetrics" :key="m.key" :value="m.key">
                  {{ m.label }}
                </option>
              </select>

              <div class="span-pills">
                <button
                  v-for="sp in [1, 2, 3, 4]"
                  :key="sp"
                  type="button"
                  class="span-btn"
                  :class="{ active: w.colSpan === sp }"
                  @click="w.colSpan = sp"
                >
                  {{ sp }}列
                </button>
              </div>
              <button type="button" class="btn btn-xs" :disabled="idx === 0" @click="moveWidget(idx, -1)">←</button>
              <button type="button" class="btn btn-xs" :disabled="idx === widgets.length - 1" @click="moveWidget(idx, 1)">→</button>
              <button type="button" class="btn btn-xs btn-danger" @click="removeWidget(idx)">删除</button>
            </div>
          </div>

          <!-- Widget Bodies strictly using resolveWidgetBinding(w) -->
          <div v-if="w.type === 'stat_card'" class="stat-widget-body">
            <div class="stat-main-row">
              <span class="stat-big-num num-tabular">{{ getWidgetMetricValue(w) }}</span>
              <span v-if="widgetTerm(w)" class="stat-unit">{{ metricMeta(w.metricKey).unit }}</span>
            </div>
            <div class="stat-footer">
              <span>{{ widgetTerm(w) ? `${widgetTerm(w).name} (${widgetTerm(w).deviceAddr})` : resolveWidgetBinding(w).reason }}</span>
              <span v-if="widgetTerm(w)">更新于 {{ formatShortTime(widgetTerm(w).lastSeenAt) }}</span>
            </div>
          </div>

          <div v-else-if="w.type === 'radial_gauge'" class="gauge-widget-body">
            <svg viewBox="0 0 180 130" class="radial-svg">
              <path
                :d="describeArc(90, 86, 60, -120, 120)"
                fill="none"
                stroke="#E2E8F0"
                stroke-width="12"
                stroke-linecap="round"
              />
              <path
                :d="describeArc(90, 86, 60, -120, gaugeEndAngle(w.metricKey, widgetTerm(w)))"
                fill="none"
                stroke="#2563EB"
                stroke-width="12"
                stroke-linecap="round"
              />
              <text x="90" y="84" text-anchor="middle" fill="#0F172A" font-size="22" font-weight="700">
                {{ getWidgetMetricValue(w) }}
              </text>
              <text x="90" y="104" text-anchor="middle" fill="#64748B" font-size="11">
                {{ metricMeta(w.metricKey).label }} ({{ metricMeta(w.metricKey).unit }})
              </text>
            </svg>
          </div>

          <div v-else-if="w.type === 'trend_chart'" class="trend-widget-body">
            <svg viewBox="0 0 560 145" class="clean-trend-svg" preserveAspectRatio="none">
              <polyline
                :points="buildTrendPolyline(w.metricKey, widgetTerm(w), 536, 115)"
                fill="none"
                stroke="#2563EB"
                stroke-width="2.4"
              />
            </svg>
          </div>

          <!-- Remote Control Widget: Visibly shows bound deviceAddr + protocol badge & honors w.deviceAddr (#1, #7) -->
          <div v-else-if="w.type === 'remote_control'" class="ctrl-widget-body">
            <div class="ctrl-preview-note">
              <span>绑定设备：</span>
              <strong class="code-text">{{ widgetTerm(w)?.deviceAddr || w.deviceAddr || '未绑定' }}</strong>
              <span v-if="widgetTerm(w)" class="badge badge-info" style="margin-left: 6px">
                {{ widgetTerm(w).protocolVersion }}
              </span>
              <span class="badge" :class="widgetReceiptBadgeClass(w)" style="margin-left: 6px">
                {{ widgetReceiptText(w) }}
              </span>
            </div>

            <div v-if="resolveWidgetBinding(w).locked" class="blind-control-lock-banner" style="margin-bottom: 10px">
              <span>⚠</span>
              <span>{{ resolveWidgetBinding(w).reason }}</span>
            </div>

            <div class="ctrl-actions-row">
              <button
                type="button"
                class="btn btn-sm btn-success"
                :disabled="resolveWidgetBinding(w).locked || sendingCmd"
                @click="sendGridCommand(w, 1, false)"
              >
                启动水泵
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                :disabled="resolveWidgetBinding(w).locked || sendingCmd"
                @click="sendGridCommand(w, 0, false)"
              >
                停止水泵
              </button>
              <template v-if="widgetSupportsSetPressure(w)">
                <input
                  type="number"
                  step="0.02"
                  min="0.1"
                  max="1.2"
                  class="input num-tabular input-compact"
                  style="width: 82px"
                  v-model.number="targetPressureInput"
                  :disabled="resolveWidgetBinding(w).locked"
                />
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  :disabled="resolveWidgetBinding(w).locked || sendingCmd"
                  @click="sendGridCommand(w, 1, true)"
                >
                  设压(MPa)
                </button>
              </template>
            </div>
          </div>

          <div v-else-if="w.type === 'quick_ledger_form'" class="quick-ledger-body">
            <input class="input" v-model="quickLedger.summary" placeholder="输入现场巡检或维修记录..." />
            <button type="button" class="btn btn-sm btn-primary" @click="submitQuickLedger(widgetTerm(w))">保存检修记录</button>
          </div>

          <div v-else-if="w.type === 'detail_table'" class="detail-table-preview">
            已嵌入设备实时状态表格（当前可见 {{ visibleTerminals.length }} 台设备）
          </div>
        </article>
      </div>
    </template>

    <!-- ==================== 远程操作与设备详情侧滑抽屉 ==================== -->
    <div v-if="drawerTerminal" class="drawer-backdrop" @click.self="drawerAddr = ''">
      <aside class="drawer-panel" aria-label="设备详情与远程操作">
        <div class="drawer-head">
          <div>
            <div class="drawer-title-line">
              <h3>{{ drawerTerminal.name }}</h3>
              <span class="badge" :class="termStatusBadgeClass(drawerTerminal)">
                {{ termStatusText(drawerTerminal) }}
              </span>
            </div>
            <div class="drawer-sub">
              设备编号 <span class="code-text">{{ drawerTerminal.deviceAddr }}</span>
              · 协议 <span class="code-text">{{ drawerTerminal.protocolVersion }}</span>
              · {{ findSiteName(drawerTerminal.siteId) }}
            </div>
          </div>
          <button type="button" class="btn btn-sm" @click="drawerAddr = ''">关闭</button>
        </div>

        <div v-if="drawerTerminal.onlineStatus !== 'online'" class="stale-notice">
          该设备当前处于离线状态，下方展示的是断线前最后一次上报记录（{{ formatDateTime(drawerTerminal.lastSeenAt) }}），并非实时数值。
        </div>

        <!-- Dynamic Readings Grid -->
        <div class="drawer-metrics-section">
          <div class="drawer-metrics-grid num-tabular">
            <div v-for="m in dynamicNumericMetrics" :key="m.key" class="d-metric">
              <span>{{ m.label }}</span>
              <strong>
                {{ formatMetricNumber(drawerTerminal.latestMetrics?.[m.key]) }}
                <small v-if="drawerTerminal.latestMetrics?.[m.key] !== undefined && drawerTerminal.latestMetrics?.[m.key] !== null">{{ m.unit }}</small>
              </strong>
            </div>
          </div>

          <div class="drawer-time-line">
            最后上报时间：<strong>{{ formatDateTime(drawerTerminal.lastSeenAt) }}</strong>
          </div>
        </div>

        <!-- Remote Control Card: Visibly displays bound deviceAddr + protocol badge + capability-aware setpoint -->
        <div class="drawer-section-box">
          <div class="drawer-sec-head">
            <div class="ctrl-header-tags">
              <strong>远程操作控制</strong>
              <span class="badge badge-offline code-text">{{ drawerTerminal.deviceAddr }}</span>
              <span class="badge badge-info">{{ drawerTerminal.protocolVersion }}</span>
            </div>
            <span class="badge" :class="drawerReceiptBadgeClass">{{ drawerReceiptText }}</span>
          </div>

          <div v-if="drawerLock.locked" class="blind-control-lock-banner" style="margin-bottom: 12px">
            <span>⚠</span>
            <span>{{ drawerLock.reason }}</span>
          </div>

          <div class="drawer-ctrl-buttons">
            <button
              type="button"
              class="btn btn-success"
              :disabled="drawerLock.locked || sendingCmd"
              @click="sendDrawerCommand(1, false)"
            >
              启动水泵
            </button>
            <button
              type="button"
              class="btn btn-danger"
              :disabled="drawerLock.locked || sendingCmd"
              @click="sendDrawerCommand(0, false)"
            >
              停止水泵
            </button>
          </div>

          <div v-if="drawerSupportsSetPressure" class="drawer-setpoint-row">
            <label>目标压力 (MPa)</label>
            <input
              type="number"
              step="0.02"
              min="0.1"
              max="1.2"
              class="input num-tabular"
              style="width: 110px"
              v-model.number="targetPressureInput"
              :disabled="drawerLock.locked"
            />
            <button
              type="button"
              class="btn btn-primary"
              :disabled="drawerLock.locked || sendingCmd"
              @click="sendDrawerCommand(1, true)"
            >
              发送设定
            </button>
          </div>
          <div v-else class="legacy-only-switch-note">
            该设备采用老设备兼容协议（10+4N），仅支持水泵启停开关控制，不支持远程设定目标压力。
          </div>
        </div>

        <!-- Quick Maintenance Note -->
        <div class="drawer-section-box">
          <div class="drawer-sec-head">
            <strong>快捷登记检修记录</strong>
          </div>
          <div class="form-grid" style="margin-bottom: 10px">
            <div class="form-field">
              <label>记录类型</label>
              <select class="select" v-model="quickLedger.recordType">
                <option value="日常巡检">日常巡检</option>
                <option value="告警复核">告警复核</option>
                <option value="通信抢修">通信抢修</option>
              </select>
            </div>
            <div class="form-field">
              <label>处理人员</label>
              <input class="input" v-model="quickLedger.maintainer" placeholder="姓名" />
            </div>
          </div>
          <div class="form-field" style="margin-bottom: 10px">
            <label>处理情况说明</label>
            <input class="input" v-model="quickLedger.summary" placeholder="填写现场检查或维修处理结果..." />
          </div>
          <button type="button" class="btn btn-sm btn-primary" @click="submitQuickLedger(drawerTerminal)">
            保存至检修台账
          </button>
        </div>

        <div class="drawer-jump-footer">
          <button type="button" class="btn btn-sm" @click="jumpFromDrawer('canvas')">
            前往工艺画面
          </button>
          <button type="button" class="btn btn-sm" @click="jumpFromDrawer('gis')">
            在地图中查看位置
          </button>
        </div>
      </aside>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, watch } from 'vue';
import {
  store,
  RECEIPT_META,
  normalizeAddr,
  visibleSites,
  visibleTerminals,
  globalStats,
  selectedTerminal,
  dynamicNumericMetrics,
  getMetricMetaByKey,
  getTerminalCapabilities,
  getControlLockState,
  formatReceiptBadgeText,
  dispatchTerminalCommand,
  drillDownToTerminal,
  apiRequest,
  loadMaintenanceRecords,
  pushToast,
  formatMetricNumber,
  formatDateTime
} from '../store/platformStore.js';

const stats = globalStats;
const focusTerm = selectedTerminal;

const customLayoutMode = ref(false);
const savingLayout = ref(false);
const newWidgetType = ref('stat_card');
const dragFromIdx = ref(-1);
const dragOverIdx = ref(-1);

const overviewMetric = ref('pressure');
const statusFilter = ref('all');
const siteFilter = ref('');
const tableKeyword = ref('');
const currentPage = ref(1);
const PAGE_SIZE = 10;

const drawerAddr = ref('');
const targetPressureInput = ref(0.48);
const sendingCmd = ref(false);

const quickLedger = reactive({
  recordType: '日常巡检',
  maintainer: '值班员',
  summary: ''
});

const statusPills = [
  { key: 'all', label: '全部' },
  { key: 'online', label: '正常' },
  { key: 'alarm', label: '告警' },
  { key: 'offline', label: '离线' }
];

const normalRunningCount = computed(() => Math.max(0, stats.value.online - stats.value.alarm));

const attentionTerminals = computed(() => {
  const alarms = visibleTerminals.value.filter((t) => t.onlineStatus === 'online' && t.alarmActive);
  const offlines = visibleTerminals.value.filter((t) => t.onlineStatus !== 'online');
  return [...alarms, ...offlines];
});

const filteredTableTerminals = computed(() => {
  const kw = tableKeyword.value.trim().toLowerCase();
  return visibleTerminals.value.filter((t) => {
    if (siteFilter.value && String(t.siteId) !== siteFilter.value) return false;
    if (statusFilter.value === 'online' && (t.onlineStatus !== 'online' || t.alarmActive)) return false;
    if (statusFilter.value === 'alarm' && !(t.onlineStatus === 'online' && t.alarmActive)) return false;
    if (statusFilter.value === 'offline' && t.onlineStatus === 'online') return false;
    if (kw) {
      if (!t.deviceAddr.toLowerCase().includes(kw) && !t.name.toLowerCase().includes(kw)) return false;
    }
    return true;
  });
});

const totalPages = computed(() => Math.max(1, Math.ceil(filteredTableTerminals.value.length / PAGE_SIZE)));
const pagedTerminals = computed(() => {
  const start = (currentPage.value - 1) * PAGE_SIZE;
  return filteredTableTerminals.value.slice(start, start + PAGE_SIZE);
});

watch([statusFilter, siteFilter, tableKeyword, () => store.authUser?.account], () => {
  currentPage.value = 1;
});

function setKpiFilter(key) {
  statusFilter.value = key;
  currentPage.value = 1;
}

function findSiteName(siteId) {
  return store.sites.find((s) => Number(s.id) === Number(siteId))?.name || `站点 #${siteId}`;
}

function termStatusBadgeClass(t) {
  if (!t || t.onlineStatus !== 'online') return 'badge-offline';
  if (t.alarmActive) return 'badge-alarm';
  return 'badge-online';
}

function termStatusText(t) {
  if (!t || t.onlineStatus !== 'online') return '离线';
  if (t.alarmActive) return '告警';
  return '正常';
}

function formatShortTime(iso) {
  if (!iso) return '-';
  return formatDateTime(iso).slice(11) || formatDateTime(iso);
}

function metricMeta(key) {
  return getMetricMetaByKey(key);
}

/* ---------- Slide-Over Drawer State ---------- */
const drawerTerminal = computed(() => {
  if (!drawerAddr.value) return null;
  return visibleTerminals.value.find((t) => t.deviceAddr === drawerAddr.value) || null;
});

const drawerLock = computed(() => getControlLockState(drawerTerminal.value));
const drawerSupportsSetPressure = computed(() => getTerminalCapabilities(drawerTerminal.value).supportsSetPressure);

const drawerReceiptText = computed(() => {
  if (drawerLock.value.locked) return '设备离线·已禁控';
  const r = store.latestReceiptsByDevice[drawerTerminal.value?.deviceAddr];
  return formatReceiptBadgeText(r, '就绪');
});

const drawerReceiptBadgeClass = computed(() => {
  if (drawerLock.value.locked) return 'badge-offline';
  const r = store.latestReceiptsByDevice[drawerTerminal.value?.deviceAddr];
  if (!r) return 'badge-info';
  return RECEIPT_META[r.receiptStatus]?.badgeClass || 'badge-info';
});

function openDeviceDrawer(t) {
  store.selectedTerminalAddr = t.deviceAddr;
  drawerAddr.value = t.deviceAddr;
}

function jumpFromDrawer(targetTab) {
  const addr = drawerTerminal.value?.deviceAddr;
  drawerAddr.value = '';
  if (addr) drillDownToTerminal(addr, targetTab);
}

async function sendDrawerCommand(pumpSwitch, isSetpoint = false) {
  if (!drawerTerminal.value) return;
  sendingCmd.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: drawerTerminal.value,
      actionLabel: isSetpoint
        ? `调整目标压力至 ${targetPressureInput.value} MPa`
        : pumpSwitch
          ? '远程启动水泵'
          : '远程停止水泵',
      pumpSwitch,
      targetPressure: targetPressureInput.value,
      isSetpoint
    });
  } finally {
    sendingCmd.value = false;
  }
}

/* ---------- Strict Widget-Level Device Binding Resolution (#1) ---------- */
function resolveWidgetBinding(w) {
  if (w?.deviceAddr) {
    const bound = normalizeAddr(w.deviceAddr);
    const found = visibleTerminals.value.find((t) => t.deviceAddr === bound) || null;
    if (!found) {
      // NEVER fall back to focusTerm when an explicit w.deviceAddr is out-of-scope or missing!
      return {
        terminal: null,
        locked: true,
        reason: `绑定设备 (${bound}) 不在当前权限范围或不存在 · 已禁止控制`
      };
    }
    const lock = getControlLockState(found);
    return { terminal: found, locked: lock.locked, reason: lock.reason };
  }
  const term = focusTerm.value;
  const lock = getControlLockState(term);
  return { terminal: term, locked: lock.locked, reason: lock.reason };
}

function widgetTerm(w) {
  return resolveWidgetBinding(w).terminal;
}

function widgetSupportsSetPressure(w) {
  return getTerminalCapabilities(widgetTerm(w)).supportsSetPressure;
}

function getWidgetMetricValue(w) {
  const t = widgetTerm(w);
  if (!t) return '—';
  const val = t.latestMetrics?.[w.metricKey];
  return formatMetricNumber(val, '—');
}

function widgetReceiptText(w) {
  const bind = resolveWidgetBinding(w);
  if (!bind.terminal) return '无权限·已禁控';
  if (bind.locked) return '设备离线·已禁控';
  const r = store.latestReceiptsByDevice[bind.terminal.deviceAddr];
  return formatReceiptBadgeText(r, '就绪');
}

function widgetReceiptBadgeClass(w) {
  const bind = resolveWidgetBinding(w);
  if (bind.locked) return 'badge-offline';
  const r = store.latestReceiptsByDevice[bind.terminal?.deviceAddr];
  if (!r) return 'badge-info';
  return RECEIPT_META[r.receiptStatus]?.badgeClass || 'badge-info';
}

/* ---------- Trend & SVG Radial Helpers (Zero fabricated sine-wave history!) ---------- */
function getHistorySeries(metricKey, term) {
  const addr = term?.deviceAddr;
  const hist = (addr && store.historyByDevice[addr]) || [];
  const validPts = hist
    .map((h) => Number(h[metricKey]))
    .filter((n) => Number.isFinite(n));
  if (validPts.length >= 2) {
    return validPts.slice(-30);
  }
  const cur = Number(term?.latestMetrics?.[metricKey]);
  if (Number.isFinite(cur)) return [cur, cur];
  return [0, 0];
}

function getTrendPointsCoords(metricKey, term, width = 612, height = 140) {
  const series = getHistorySeries(metricKey, term);
  const minVal = Math.min(...series);
  const maxVal = Math.max(...series);
  const span = Math.max(0.02, (maxVal - minVal) * 1.3);
  const low = minVal - span * 0.15;
  return series.map((v, idx) => {
    const x = 14 + (idx / Math.max(1, series.length - 1)) * width;
    const y = 20 + height - Math.max(0, Math.min(1, (v - low) / span)) * height;
    return { x: Number(x.toFixed(1)), y: Number(y.toFixed(1)), v };
  });
}

function buildTrendPolyline(metricKey, term, width = 612, height = 140) {
  return getTrendPointsCoords(metricKey, term, width, height)
    .map((p) => `${p.x},${p.y}`)
    .join(' ');
}

function buildTrendAreaPath(metricKey, term, width = 612, height = 140) {
  const pts = getTrendPointsCoords(metricKey, term, width, height);
  if (pts.length === 0) return '';
  const baseY = 20 + height + 8;
  const line = pts.map((p, i) => `${i === 0 ? 'M' : 'L'} ${p.x} ${p.y}`).join(' ');
  return `${line} L ${pts[pts.length - 1].x} ${baseY} L ${pts[0].x} ${baseY} Z`;
}

function trendStats(metricKey, term) {
  const curRaw = term?.latestMetrics?.[metricKey];
  if (curRaw === undefined || curRaw === null) {
    return { last: '—', avg: '—', max: '—' };
  }
  const s = getHistorySeries(metricKey, term);
  const last = s[s.length - 1] ?? 0;
  const avg = s.reduce((a, b) => a + b, 0) / (s.length || 1);
  const max = Math.max(...s);
  return {
    last: Number(last.toFixed(2)),
    avg: Number(avg.toFixed(2)),
    max: Number(max.toFixed(2))
  };
}

function polarToCartesian(cx, cy, r, angleDeg) {
  const rad = ((angleDeg - 90) * Math.PI) / 180.0;
  return { x: cx + r * Math.cos(rad), y: cy + r * Math.sin(rad) };
}

function describeArc(cx, cy, r, startAngle, endAngle) {
  const clampedEnd = Math.max(startAngle + 1, Math.min(120, endAngle));
  const start = polarToCartesian(cx, cy, r, clampedEnd);
  const end = polarToCartesian(cx, cy, r, startAngle);
  const largeArcFlag = clampedEnd - startAngle <= 180 ? '0' : '1';
  return `M ${start.x.toFixed(2)} ${start.y.toFixed(2)} A ${r} ${r} 0 ${largeArcFlag} 0 ${end.x.toFixed(2)} ${end.y.toFixed(2)}`;
}

function gaugeEndAngle(metricKey, term) {
  const meta = metricMeta(metricKey);
  const raw = Number(term?.latestMetrics?.[metricKey] ?? 0);
  const ratio = Math.max(0, Math.min(1, (raw - meta.min) / (meta.max - meta.min || 1)));
  return -120 + ratio * 240;
}

/* ---------- Custom Grid Mode State & Persistence ---------- */
function createDefaultWidgets() {
  const addr = visibleTerminals.value[0]?.deviceAddr || '';
  return [
    { id: 'w-stat-p', type: 'stat_card', title: '出水压力', metricKey: 'pressure', colSpan: 1, deviceAddr: addr },
    { id: 'w-stat-f', type: 'stat_card', title: '瞬时流量', metricKey: 'flow_rate', colSpan: 1, deviceAddr: addr },
    { id: 'w-stat-t', type: 'stat_card', title: '出水温度', metricKey: 'temperature', colSpan: 1, deviceAddr: addr },
    { id: 'w-gauge-p', type: 'radial_gauge', title: '压力负载表', metricKey: 'pressure', colSpan: 1, deviceAddr: addr },
    { id: 'w-trend-1', type: 'trend_chart', title: '实时运行趋势', metricKey: 'pressure', colSpan: 2, deviceAddr: addr },
    { id: 'w-ctrl-1', type: 'remote_control', title: '水泵受控启停', metricKey: 'pressure', colSpan: 2, deviceAddr: addr }
  ];
}

const widgets = ref(
  Array.isArray(store.layouts.grid?.widgets) && store.layouts.grid.widgets.length > 0
    ? JSON.parse(JSON.stringify(store.layouts.grid.widgets))
    : createDefaultWidgets()
);

watch(
  () => store.layouts.grid,
  (val) => {
    if (Array.isArray(val?.widgets) && val.widgets.length > 0) {
      widgets.value = JSON.parse(JSON.stringify(val.widgets));
    }
  }
);

function onDragStart(idx) {
  dragFromIdx.value = idx;
}
function onDragOver(idx) {
  dragOverIdx.value = idx;
}
function onDrop(targetIdx) {
  const from = dragFromIdx.value;
  dragOverIdx.value = -1;
  dragFromIdx.value = -1;
  if (from < 0 || from === targetIdx) return;
  const [moved] = widgets.value.splice(from, 1);
  widgets.value.splice(targetIdx, 0, moved);
}

function moveWidget(idx, delta) {
  const target = idx + delta;
  if (target < 0 || target >= widgets.value.length) return;
  const [moved] = widgets.value.splice(idx, 1);
  widgets.value.splice(target, 0, moved);
}

function addWidget() {
  const titleMap = {
    stat_card: '实时数值卡片',
    radial_gauge: '环形仪表盘',
    trend_chart: '实时运行曲线',
    remote_control: '远程启停控制',
    quick_ledger_form: '检修记录快捷录入',
    detail_table: '设备状态表格'
  };
  widgets.value.push({
    id: `w-${Date.now().toString().slice(-5)}`,
    type: newWidgetType.value,
    title: titleMap[newWidgetType.value] || '监控卡片',
    metricKey: dynamicNumericMetrics.value[0]?.key || 'pressure',
    deviceAddr: focusTerm.value?.deviceAddr || '',
    colSpan: ['trend_chart', 'remote_control'].includes(newWidgetType.value) ? 2 : newWidgetType.value === 'detail_table' ? 4 : 1
  });
}

function removeWidget(idx) {
  widgets.value.splice(idx, 1);
}

function resetDefaultWidgets() {
  widgets.value = createDefaultWidgets();
  pushToast('已恢复默认卡片排版', 'info');
}

async function saveGridLayout() {
  savingLayout.value = true;
  try {
    const configJson = { widgets: widgets.value };
    store.layouts.grid = JSON.parse(JSON.stringify(configJson));
    await apiRequest('/api/v1/layouts', {
      method: 'POST',
      body: {
        layoutKey: 'default_grid_overview',
        layout_key: 'default_grid_overview',
        mode: 'grid',
        title: '运行总览自定义卡片布局',
        configJson
      }
    });
    pushToast('自定义卡片排版已保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  } finally {
    savingLayout.value = false;
  }
}

async function sendGridCommand(widget, pumpSwitch, isSetpoint = false) {
  const bind = resolveWidgetBinding(widget);
  if (!bind.terminal || bind.locked) {
    pushToast(`已拦截：${bind.reason}`, 'error');
    return;
  }
  sendingCmd.value = true;
  try {
    await dispatchTerminalCommand({
      terminal: bind.terminal,
      actionLabel: isSetpoint
        ? `设定目标压力 ${targetPressureInput.value} MPa`
        : pumpSwitch
          ? '远程启动水泵'
          : '远程停止水泵',
      cmdHex: widget?.cmdHex,
      pumpSwitch,
      targetPressure: targetPressureInput.value,
      isSetpoint
    });
  } finally {
    sendingCmd.value = false;
  }
}

async function submitQuickLedger(targetTerm) {
  if (!quickLedger.summary.trim()) {
    pushToast('请填写处理情况说明', 'error');
    return;
  }
  const term = targetTerm || drawerTerminal.value || focusTerm.value;
  if (!term) {
    pushToast('未关联有效设备，无法保存记录', 'error');
    return;
  }
  try {
    await apiRequest('/api/v1/ledgers/maintenance_records', {
      method: 'POST',
      body: {
        terminalId: term.id,
        deviceAddr: term.deviceAddr,
        siteId: term.siteId,
        recordType: quickLedger.recordType,
        maintainer: quickLedger.maintainer || store.authUser?.displayName || '值班员',
        summary: quickLedger.summary.trim(),
        handledAt: new Date().toISOString()
      }
    });
    await loadMaintenanceRecords();
    quickLedger.summary = '';
    pushToast('检修记录已保存至台账', 'success');
  } catch (err) {
    pushToast(`保存检修记录失败：${err.message}`, 'error');
  }
}
</script>

<style scoped>
.overview-page {
  display: flex;
  flex-direction: column;
  gap: 20px;
}

.kpi-row {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 18px;
}

.kpi-card {
  background: #ffffff;
  border: 1px solid var(--border-light);
  border-radius: var(--radius-md);
  box-shadow: var(--shadow-card);
  padding: 20px 22px;
  text-align: left;
  font-family: inherit;
  cursor: pointer;
  transition: all 0.16s ease;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.kpi-card:hover {
  border-color: #93c5fd;
  transform: translateY(-1px);
}

.kpi-card.selected {
  border-color: var(--primary);
  box-shadow: 0 0 0 3px rgba(37, 99, 235, 0.12);
}

.kpi-card.has-alert {
  border-left: 4px solid var(--red);
}

.kpi-top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.kpi-label {
  font-size: 14px;
  font-weight: 600;
  color: var(--text-secondary);
  white-space: nowrap;
}

.kpi-tag {
  font-size: 12px;
  font-weight: 600;
  padding: 2px 8px;
  border-radius: 999px;
  white-space: nowrap;
}
.kpi-tag.neutral { background: var(--primary-soft); color: var(--primary); }
.kpi-tag.green { background: var(--green-bg); color: var(--green-text); }
.kpi-tag.red { background: var(--red-bg); color: var(--red-text); }
.kpi-tag.slate { background: var(--slate-bg); color: var(--slate-text); }

.kpi-number {
  font-size: 31px;
  font-weight: 700;
  color: var(--text-primary);
  line-height: 1.15;
}

.kpi-number small {
  font-size: 14px;
  font-weight: 500;
  color: var(--text-muted);
}

.text-green { color: #059669; }
.text-red { color: #dc2626; }
.text-slate { color: #475569; }
.text-muted { color: var(--text-muted); }

.kpi-foot {
  font-size: 12.5px;
  color: var(--text-muted);
}

.analytics-row {
  display: grid;
  grid-template-columns: 1.55fr 1fr;
  gap: 18px;
  align-items: stretch;
}

.trend-controls {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.trend-device-select {
  width: auto;
  min-width: 210px;
  padding: 6px 10px;
  font-size: 13px;
}

.metric-pill-group,
.status-pills {
  display: inline-flex;
  background: var(--bg-muted);
  padding: 3px;
  border-radius: 8px;
  gap: 2px;
  flex-wrap: wrap;
}

.pill-tab {
  border: none;
  background: transparent;
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 13px;
  font-weight: 500;
  padding: 5px 12px;
  border-radius: 6px;
  cursor: pointer;
  white-space: nowrap;
}

.pill-tab.active {
  background: #ffffff;
  color: var(--primary);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.06);
}

.trend-summary-strip {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 12px;
  padding: 12px 16px;
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  border-radius: var(--radius-sm);
  margin-bottom: 14px;
}

.t-stat {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.t-stat span {
  font-size: 12px;
  color: var(--text-muted);
}

.t-stat strong {
  font-size: 15.5px;
  color: var(--text-primary);
}

.chart-box {
  border: 1px solid #f1f5f9;
  border-radius: var(--radius-sm);
  padding: 8px 4px 2px;
  background: #ffffff;
}

.clean-trend-svg {
  width: 100%;
  height: 175px;
  display: block;
}

.attention-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.attention-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 11px 14px;
  border-radius: var(--radius-sm);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
}

.att-left {
  display: flex;
  align-items: flex-start;
  gap: 10px;
}

.att-left .status-dot {
  margin-top: 6px;
}

.att-name {
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
}

.att-reason {
  font-size: 12.5px;
  color: var(--text-muted);
}

.calm-empty-state {
  flex: 1;
  min-height: 210px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  text-align: center;
  gap: 6px;
}

.calm-check {
  width: 44px;
  height: 44px;
  border-radius: 50%;
  background: var(--green-bg);
  color: var(--green-text);
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: 20px;
  font-weight: 700;
}

.calm-title {
  font-size: 15px;
  font-weight: 600;
  color: var(--text-primary);
}

.calm-desc {
  font-size: 13px;
  color: var(--text-muted);
}

.list-filter-bar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.search-input {
  width: 210px;
  padding: 6px 12px;
  font-size: 13.5px;
}

.site-filter-select {
  width: auto;
  min-width: 175px;
  padding: 6px 12px;
  font-size: 13.5px;
}

.dev-primary-name {
  font-weight: 600;
  color: var(--text-primary);
}

.dev-sub-code {
  font-size: 12px;
  color: var(--text-muted);
}

.unit-muted {
  font-size: 12px;
  color: var(--text-muted);
}

.pump-text {
  font-size: 13px;
  color: var(--text-muted);
}
.pump-text.running {
  color: var(--green-text);
  font-weight: 600;
}

.empty-table-msg {
  text-align: center;
  padding: 32px !important;
  color: var(--text-muted);
}

.pagination-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-top: 16px;
  font-size: 13px;
  color: var(--text-muted);
  flex-wrap: wrap;
  gap: 10px;
}

.page-btns {
  display: flex;
  gap: 8px;
}

/* Drawer */
.drawer-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding-bottom: 14px;
  border-bottom: 1px solid var(--border-light);
}

.drawer-title-line {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.drawer-title-line h3 {
  margin: 0;
  font-size: 18px;
  color: var(--text-primary);
}

.drawer-sub {
  margin-top: 4px;
  font-size: 13px;
  color: var(--text-muted);
}

.stale-notice {
  padding: 12px 14px;
  border-radius: var(--radius-sm);
  background: var(--amber-bg);
  border: 1px solid var(--amber-border);
  color: var(--amber-text);
  font-size: 13px;
}

.drawer-metrics-section {
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  border-radius: var(--radius-sm);
  padding: 14px;
}

.drawer-metrics-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}

.d-metric {
  background: #ffffff;
  border: 1px solid var(--border-light);
  border-radius: 8px;
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.d-metric span {
  font-size: 12px;
  color: var(--text-muted);
}

.d-metric strong {
  font-size: 18px;
  color: var(--text-primary);
}

.d-metric small {
  font-size: 12px;
  font-weight: 400;
  color: var(--text-muted);
}

.drawer-time-line {
  margin-top: 10px;
  font-size: 12.5px;
  color: var(--text-secondary);
}

.drawer-section-box {
  border: 1px solid var(--border-light);
  border-radius: var(--radius-sm);
  padding: 16px;
}

.drawer-sec-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 12px;
  font-size: 14px;
}

.ctrl-header-tags {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.drawer-ctrl-buttons {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 10px;
  margin-bottom: 12px;
}

.drawer-setpoint-row {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  font-size: 13px;
  color: var(--text-secondary);
}

.legacy-only-switch-note {
  padding: 8px 10px;
  border-radius: 6px;
  background: var(--bg-subtle);
  color: var(--text-muted);
  font-size: 12.5px;
}

.drawer-jump-footer {
  display: flex;
  gap: 10px;
  margin-top: auto;
  padding-top: 12px;
  border-top: 1px solid var(--border-light);
}

.drawer-jump-footer .btn {
  flex: 1;
}

/* Custom Layout Mode */
.custom-editor-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 14px;
  padding: 14px 20px;
  flex-wrap: wrap;
}

.editor-bar-left,
.editor-bar-right {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.editor-tip {
  font-size: 13px;
  color: var(--text-secondary);
}

.widgets-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 16px;
}

.span-1 { grid-column: span 1; }
.span-2 { grid-column: span 2; }
.span-3 { grid-column: span 3; }
.span-4 { grid-column: span 4; }

.widget-card.is-editing {
  border: 1.5px dashed #93c5fd;
}

.widget-card.is-drag-over {
  border-color: var(--primary);
  background: var(--primary-soft);
}

.widget-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 12px;
  flex-wrap: wrap;
}

.widget-title-wrap {
  display: flex;
  align-items: center;
  gap: 6px;
}

.drag-handle {
  cursor: grab;
  color: var(--primary);
  font-weight: 700;
}

.widget-edit-bar {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.input-compact {
  padding: 5px 8px;
  font-size: 13px;
}

.span-pills {
  display: inline-flex;
  border: 1px solid var(--border-light);
  border-radius: 6px;
  overflow: hidden;
}

.span-btn {
  border: none;
  background: var(--bg-subtle);
  color: var(--text-secondary);
  font-size: 12px;
  padding: 4px 8px;
  cursor: pointer;
}

.span-btn.active {
  background: var(--primary);
  color: #ffffff;
}

.stat-main-row {
  display: flex;
  align-items: baseline;
  gap: 6px;
  margin: 8px 0;
}

.stat-big-num {
  font-size: 28px;
  font-weight: 700;
  color: var(--text-primary);
}

.stat-unit {
  color: var(--text-muted);
}

.stat-footer {
  display: flex;
  justify-content: space-between;
  font-size: 12.5px;
  color: var(--text-muted);
  gap: 8px;
  flex-wrap: wrap;
}

.radial-svg {
  width: 100%;
  max-width: 190px;
  display: block;
  margin: 0 auto;
}

.ctrl-preview-note {
  font-size: 13px;
  color: var(--text-secondary);
  margin-bottom: 10px;
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}

.ctrl-actions-row {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.quick-ledger-body {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.detail-table-preview {
  padding: 18px;
  background: var(--bg-subtle);
  border-radius: 8px;
  text-align: center;
  color: var(--text-secondary);
  font-size: 13px;
}

@media (max-width: 1150px) {
  .kpi-row { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .analytics-row { grid-template-columns: 1fr; }
  .widgets-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .span-3, .span-4 { grid-column: span 2; }
}

@media (max-width: 768px) {
  .kpi-row { grid-template-columns: 1fr 1fr; gap: 12px; }
  .kpi-card { padding: 14px; min-width: 0; }
  .kpi-top { flex-direction: column; align-items: flex-start; gap: 6px; }
  .kpi-number { font-size: 24px; }
  .trend-summary-strip { grid-template-columns: repeat(2, 1fr); }
  .search-input, .site-filter-select { width: 100%; }
  .widgets-grid { grid-template-columns: 1fr; }
  .span-1, .span-2, .span-3, .span-4 { grid-column: span 1 !important; }
}
</style>
