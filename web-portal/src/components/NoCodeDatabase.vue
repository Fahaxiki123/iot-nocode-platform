<template>
  <div class="data-ledger-page">
    <!-- Top Horizontal Sub-Tab Bar (Strictly ONE task at a time) -->
    <div class="subnav-row">
      <div class="subtab-bar" role="tablist">
        <button
          v-for="tab in subTabs"
          :key="tab.key"
          type="button"
          class="subtab-btn"
          :class="{ active: normalizedSubTab === tab.key }"
          @click="store.nocodeSubTab = tab.key"
        >
          {{ tab.label }}
        </button>
      </div>
    </div>

    <!-- ==================== 1. 历史数据查询 (Server-Side Pagination & Full Uncapped CSV Export — #13) ==================== -->
    <template v-if="normalizedSubTab === 'query'">
      <section class="card filter-card">
        <div class="query-filters-row">
          <div class="form-field">
            <label>数据表</label>
            <select class="select table-picker-select" v-model="queryForm.tableName" @change="onFilterCriteriaChanged">
              <option v-for="t in queryableTables" :key="t.tableName" :value="t.tableName">
                {{ cleanTableDisplayName(t) }}
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>所属项目</label>
            <select class="select" v-model="queryForm.projectId" @change="onFilterCriteriaChanged">
              <option value="">全部项目</option>
              <option v-for="p in visibleProjects" :key="p.id" :value="String(p.id)">
                {{ p.name }}
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>所属站点</label>
            <select class="select" v-model="queryForm.siteId" @change="onFilterCriteriaChanged">
              <option value="">全部站点</option>
              <option v-for="s in visibleSites" :key="s.id" :value="String(s.id)">
                {{ s.name }}
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>选择设备</label>
            <select class="select" v-model="queryForm.deviceAddr" @change="onFilterCriteriaChanged">
              <option value="">全部设备</option>
              <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
                {{ t.name }}（{{ t.deviceAddr }}）
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>时间范围</label>
            <select class="select" v-model="queryForm.timeRange" @change="onTimePresetChanged">
              <option value="1h">最近 1 小时</option>
              <option value="24h">最近 24 小时</option>
              <option value="7d">最近 7 天</option>
              <option value="all">全部历史记录</option>
            </select>
          </div>

          <div class="query-action-btns">
            <button type="button" class="btn btn-primary" :disabled="queryLoading" @click="onSearchBtnClick">
              {{ queryLoading ? '查询中...' : '查询' }}
            </button>
            <button type="button" class="btn btn-success" :disabled="exportLoading || queryLoading || !!queryError" @click="exportSameCriteriaCsv">
              {{ exportLoading ? '正在导出全量...' : '导出 CSV' }}
            </button>
          </div>
        </div>
      </section>

      <!-- Explicit Error Banner on Query/Export Failure (Zero Fake Fallback Data! — #13) -->
      <div v-if="queryError" class="query-error-banner" role="alert">
        <span>⚠ 查询或导出失败：{{ queryError }}</span>
        <button type="button" class="btn btn-xs" @click="executeNoCodeQuery">重试</button>
      </div>

      <!-- 3 Clean Summary Stat Cards (Uncapped Full-Match Totals) -->
      <section class="summary-3-grid">
        <div class="card stat-summary-card">
          <div class="sum-label">匹配记录总条数（全量不截断）</div>
          <div class="sum-val num-tabular">{{ querySummary.count }} <small>条</small></div>
          <div class="sum-note">点击导出将下载全部 {{ querySummary.count }} 条记录</div>
        </div>

        <div class="card stat-summary-card">
          <div class="sum-top-inline">
            <span class="sum-label">全量指标平均值</span>
            <select class="select sum-metric-select" v-model="queryForm.aggField" @change="executeNoCodeQuery">
              <option v-for="mc in queryAggMetricOptions" :key="mc.key" :value="mc.key">
                {{ mc.label }}{{ mc.unit ? ` (${mc.unit})` : '' }}
              </option>
            </select>
          </div>
          <div class="sum-val text-primary num-tabular">
            {{ querySummary.avg }} <small>{{ aggUnit }}</small>
          </div>
          <div class="sum-note">当前筛选范围内所有匹配记录的真实均值</div>
        </div>

        <div class="card stat-summary-card">
          <div class="sum-label">最高 / 最低区间</div>
          <div class="sum-val num-tabular">
            {{ querySummary.max }} <span class="range-sep">~</span> {{ querySummary.min }}
            <small>{{ aggUnit }}</small>
          </div>
          <div class="sum-note">用于排查波动峰值与低谷</div>
        </div>
      </section>

      <!-- Spacious Paginated Results Table -->
      <section class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">历史监测数据明细</h2>
            <div class="card-subtitle">
              共匹配 <strong>{{ queryTotal }}</strong> 条记录，当前展示第 {{ queryPage }} 页（每页 {{ queryPageSize }} 条）
            </div>
          </div>

          <div style="display: flex; align-items: center; gap: 10px; flex-wrap: wrap">
            <select class="select" style="width: auto; min-width: 135px" v-model.number="queryPageSize" @change="onFilterCriteriaChanged">
              <option :value="20">每页 20 条</option>
              <option :value="50">每页 50 条</option>
              <option :value="100">每页 100 条</option>
            </select>
            <select class="select" style="width: auto; min-width: 155px" v-model="queryForm.sortDir" @change="onFilterCriteriaChanged">
              <option value="DESC">最新记录优先</option>
              <option value="ASC">最早记录优先</option>
            </select>
          </div>
        </div>

        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>记录时间</th>
                <th>设备名称</th>
                <th>所属站点</th>
                <th v-for="dc in extraDynamicQueryCols" :key="dc.colKey">
                  {{ dc.displayName }}<span v-if="dc.unit"> ({{ dc.unit }})</span>
                </th>
                <th>保存触发方式</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(row, idx) in queryRows" :key="row.id || idx">
                <td class="num-tabular">{{ formatDateTime(row.recordedAt) }}</td>
                <td>
                  <div class="cell-bold">{{ row.terminalName }}</div>
                  <div class="cell-sub code-text">{{ row.deviceAddr }}</div>
                </td>
                <td>{{ row.siteName }}</td>
                <td v-for="dc in extraDynamicQueryCols" :key="dc.colKey" class="num-tabular">
                  {{ row.dynamicVals?.[dc.colKey] ?? '—' }}
                </td>
                <td>
                  <span class="badge" :class="String(row.triggerReason).includes('alarm') ? 'badge-alarm' : 'badge-info'">
                    {{ friendlyTriggerReason(row.triggerReason) }}
                  </span>
                </td>
              </tr>
              <tr v-if="!queryLoading && queryRows.length === 0">
                <td :colspan="4 + extraDynamicQueryCols.length" class="empty-msg">
                  {{ queryError ? '查询请求未成功，请重试' : '当前筛选条件下暂无历史记录（0 条）' }}
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- True Server-Side Pagination Controls -->
        <div v-if="queryTotal > 0" class="pagination-row">
          <span>
            第 {{ queryPage }} / {{ queryTotalPages }} 页（共 {{ queryTotal }} 条匹配记录）
          </span>
          <div class="page-btns">
            <button type="button" class="btn btn-sm" :disabled="queryPage <= 1 || queryLoading" @click="goToQueryPage(1)">
              首页
            </button>
            <button type="button" class="btn btn-sm" :disabled="queryPage <= 1 || queryLoading" @click="goToQueryPage(queryPage - 1)">
              上一页
            </button>
            <button type="button" class="btn btn-sm" :disabled="queryPage >= queryTotalPages || queryLoading" @click="goToQueryPage(queryPage + 1)">
              下一页
            </button>
            <button type="button" class="btn btn-sm" :disabled="queryPage >= queryTotalPages || queryLoading" @click="goToQueryPage(queryTotalPages)">
              末页
            </button>
          </div>
        </div>
      </section>
    </template>

    <!-- ==================== 2. 项目与设备台账 ==================== -->
    <template v-else-if="normalizedSubTab === 'ledger'">
      <section class="card">
        <div class="card-header">
          <div class="entity-switch-bar">
            <button
              v-for="et in entityTabs"
              :key="et.key"
              type="button"
              class="pill-btn"
              :class="{ active: store.ledgerEntityTab === et.key }"
              @click="switchEntityTab(et.key)"
            >
              {{ et.label }}（{{ getEntityCount(et.key) }}）
            </button>
          </div>

          <div class="ledger-toolbar-right">
            <button type="button" class="btn btn-sm" @click="reloadLedgers">刷新台账</button>
            <input
              v-if="store.ledgerEntityTab === 'terminals'"
              class="input"
              style="width: 210px"
              v-model="ledgerKeyword"
              placeholder="搜索设备名称或编号..."
            />
            <button
              v-if="store.ledgerFilterAddr"
              type="button"
              class="btn btn-sm"
              @click="store.ledgerFilterAddr = ''"
            >
              显示全部（当前仅看 {{ store.ledgerFilterAddr }}）
            </button>
            <button type="button" class="btn btn-primary" :disabled="!mayCreateLedger" @click="openLedgerCreateModal">
              + {{ createButtonLabel }}
            </button>
          </div>
        </div>

        <!-- 2A. 设备台账 (Nullable GPS + GPS自动定位 vs 人工锁定坐标 vs 位置未知 — #17) -->
        <div v-if="store.ledgerEntityTab === 'terminals'">
          <div v-if="!activeTemplates.length || !visibleSites.length" class="storage-rule-banner">
            <strong>接入新设备</strong>
            <p>先建项目和站点。在系统接入设置中按报文说明建立、测试并启用模板，再预登记设备或认领已发现的地址。未认领前禁止控制。</p>
            <button class="btn btn-sm" @click="store.activeTab = 'protocol'">进入系统接入设置</button>
          </div>
          <section v-if="isAdminUser && store.pendingTerminals.length" class="storage-rule-banner">
            <strong>待认领设备（{{ store.pendingTerminals.length }}）</strong>
            <div v-for="p in store.pendingTerminals" :key="p.deviceAddr" class="pending-line">
              <span>{{ p.deviceAddr }} · {{ p.protocolVersion }} · {{ findProtocolTemplateName(p.templateId) }} · 未分配站点，已禁控</span>
              <span v-if="claimIssue(p)">{{ claimIssue(p) }}</span>
              <button class="btn btn-sm" :disabled="!!claimIssue(p)" @click="openTerminalEditModal(p)">审核认领</button>
            </div>
          </section>
          <div class="table-wrap">
            <table class="data-table">
              <thead>
                <tr>
                  <th>设备名称</th>
                  <th>设备编号</th>
                  <th>所属站点</th>
                  <th>协议体制</th>
                  <th>运行状态</th>
                  <th>WGS-84 经纬度</th>
                  <th>位置定位方式</th>
                  <th>最后上报时间</th>
                  <th style="text-align: right">操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="t in pagedLedgerTerminals" :key="t.deviceAddr">
                  <td class="cell-bold">{{ t.name }}</td>
                  <td class="code-text">{{ t.deviceAddr }}</td>
                  <td>{{ findSiteName(t.siteId) }}</td>
                  <td>
                    <span class="badge badge-offline" :title="t.templateId">
                      {{ t.protocolVersion }}<template v-if="t.templateId && t.templateId !== 'tpl-14n-default' && t.templateId !== 'tpl-10n-legacy'"> · {{ findProtocolTemplateName(t.templateId) }}</template>
                    </span>
                  </td>
                  <td>
                    <span class="badge" :class="t.onlineStatus !== 'online' ? 'badge-offline' : t.alarmActive ? 'badge-alarm' : 'badge-online'">
                      {{ terminalStatus(t) }}
                    </span>
                    <div class="cell-sub">{{ t.downlinkSessionAvailable ? '下行可用' : '不可下发' }}</div>
                  </td>
                  <td class="num-tabular">
                    <template v-if="hasTerminalCoords(t)">
                      {{ t.lon.toFixed(5) }}°, {{ t.lat.toFixed(5) }}°
                    </template>
                    <span v-else class="text-muted">位置未知</span>
                  </td>
                  <td>
                    <span
                      class="badge"
                      :class="!hasTerminalCoords(t) ? 'badge-offline' : t.manualCoordOverride ? 'badge-warn' : 'badge-online'"
                    >
                      {{ getCoordSourceLabel(t) }}
                    </span>
                  </td>
                  <td class="num-tabular text-muted">{{ formatDateTime(t.lastSeenAt) }}</td>
                  <td style="text-align: right">
                    <div class="row-actions-right">
                      <button type="button" class="btn btn-xs" :disabled="!canManage(t.siteGroup)" @click="openTerminalEditModal(t)">通信 / 坐标</button>
                      <button type="button" class="btn btn-xs" @click="drillDownToTerminal(t.deviceAddr, 'gis')">地图查看</button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-if="terminalTotalPages > 1" class="pagination-row">
            <span>第 {{ terminalPage }} / {{ terminalTotalPages }} 页（共 {{ filteredLedgerTerminals.length }} 台设备）</span>
            <div class="page-btns">
              <button type="button" class="btn btn-sm" :disabled="terminalPage <= 1" @click="terminalPage--">上一页</button>
              <button type="button" class="btn btn-sm" :disabled="terminalPage >= terminalTotalPages" @click="terminalPage++">下一页</button>
            </div>
          </div>
        </div>

        <!-- 2B. 站点列表 -->
        <div v-else-if="store.ledgerEntityTab === 'sites'" class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>站点名称</th>
                <th>站点编号</th>
                <th>所属项目</th>
                <th>所属片区</th>
                <th>设备数量</th>
                <th>详细地址</th>
                <th>现场负责人</th>
                <th style="text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in visibleSites" :key="s.id">
                <td class="cell-bold">{{ s.name }}</td>
                <td class="code-text">{{ s.code }}</td>
                <td>{{ findProjectName(s.projectId) }}</td>
                <td>
                  <span class="badge badge-info">
                    {{ s.siteGroup }}
                  </span>
                </td>
                <td class="num-tabular">{{ countTerminalsForSite(s.id) }} 台</td>
                <td>{{ s.address }}</td>
                <td>{{ s.contactPerson }}</td>
                <td style="text-align: right">
                  <div class="row-actions-right">
                    <button type="button" class="btn btn-xs" :disabled="!canManage(s.siteGroup)" @click="openSiteEditModal(s)">编辑</button>
                    <button type="button" class="btn btn-xs btn-danger" :disabled="!canManage(s.siteGroup)" @click="deleteEntity('sites', s.id)">删除</button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- 2C. 项目管理 -->
        <div v-else-if="store.ledgerEntityTab === 'projects'" class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>项目名称</th>
                <th>项目编号</th>
                <th>覆盖区域</th>
                <th>建设 / 运营单位</th>
                <th>下辖站点数</th>
                <th>备注说明</th>
                <th style="text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="p in visibleProjects" :key="p.id">
                <td class="cell-bold">{{ p.name }}</td>
                <td class="code-text">{{ p.code }}</td>
                <td>{{ p.region }}</td>
                <td>{{ p.ownerOrg }}</td>
                <td class="num-tabular">{{ countSitesForProject(p.id) }} 个</td>
                <td>{{ p.remark }}</td>
                <td style="text-align: right">
                  <div class="row-actions-right">
                    <button type="button" class="btn btn-xs" :disabled="!isAdminUser" @click="openProjectEditModal(p)">编辑</button>
                    <button type="button" class="btn btn-xs btn-danger" :disabled="!isAdminUser" @click="deleteEntity('projects', p.id)">删除</button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- 2D. 检修记录 -->
        <div v-else class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>关联设备</th>
                <th>所属站点</th>
                <th>工作类型</th>
                <th>处理人员</th>
                <th>现场处理情况</th>
                <th>登记时间</th>
                <th style="text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in filteredMaintenanceRecords" :key="r.id">
                <td class="cell-bold">{{ findTerminalDisplay(r) }}</td>
                <td>{{ findSiteName(r.siteId) }}</td>
                <td><span class="badge badge-info">{{ friendlyRecordType(r.recordType) }}</span></td>
                <td>{{ r.maintainer }}</td>
                <td>{{ r.summary }}</td>
                <td class="num-tabular text-muted">{{ formatDateTime(r.handledAt) }}</td>
                <td style="text-align: right">
                  <button type="button" class="btn btn-xs btn-danger" :disabled="!canManage(store.sites.find(s => s.id === r.siteId)?.siteGroup)" @click="deleteEntity('maintenance_records', r.id)">
                    删除
                  </button>
                </td>
              </tr>
              <tr v-if="filteredMaintenanceRecords.length === 0">
                <td colspan="7" class="empty-msg">暂无检修维护记录</td>
              </tr>
            </tbody>
          </table>
        </div>
      </section>
    </template>

    <!-- ==================== 3. 表结构、字段映射与存储策略 (#14, #32 item 3.5) ==================== -->
    <template v-else>
      <div v-if="!canEditNocodeConfig" class="readonly-banner">
        当前登录账号为只读查看权限；新增业务表、增改字段、绑定协议槽位与修改存储策略需管理员权限。
      </div>

      <div class="schema-two-col">
        <!-- Left: Clean Table List -->
        <aside class="card table-list-sidebar">
          <div class="sidebar-top-head">
            <h2 class="card-title">数据表清单</h2>
            <button
              type="button"
              class="btn btn-sm btn-primary"
              :disabled="!canEditNocodeConfig"
              @click="showCreateTableModal = true"
            >
              + 新建表
            </button>
          </div>

          <div class="table-items-stack">
            <button
              v-for="tbl in store.nocodeTables"
              :key="tbl.tableName"
              type="button"
              class="table-select-card"
              :class="{ active: activeTableName === tbl.tableName }"
              @click="activeTableName = tbl.tableName"
            >
              <div class="t-card-title">{{ cleanTableDisplayName(tbl) }}</div>
              <div class="t-card-meta">
                <span>{{ tbl.columns?.length || 0 }} 个字段</span>
                <span v-if="tbl.storagePolicy?.mode === 'periodic'">· 每 {{ tbl.storagePolicy.periodicIntervalSec }} 秒保存</span>
              </div>
            </button>
          </div>
        </aside>

        <!-- Right: Selected Table Columns, Full Multi-Template Mappings & Plain-Chinese Storage Rule -->
        <section v-if="activeTable" class="card table-detail-main">
          <div class="card-header">
            <div>
              <h2 class="card-title">
                <span>{{ cleanTableDisplayName(activeTable) }}</span>
                <span class="badge" :class="activeTable.isSystem ? 'badge-info' : 'badge-online'">
                  {{ activeTable.isSystem ? '核心数据表' : '自定义业务表' }}
                </span>
              </h2>
              <div class="card-subtitle">支持为任意协议模板与任意命令码绑定字段入库映射，实时采集零中断</div>
            </div>

            <div class="detail-head-actions">
              <button
                type="button"
                class="btn btn-sm"
                :disabled="!canEditNocodeConfig"
                @click="openMappingModal()"
              >
                + 绑定协议槽位映射
              </button>
              <button
                type="button"
                class="btn btn-sm"
                :disabled="!canEditNocodeConfig"
                @click="editPolicy"
              >
                修改存储规则
              </button>
              <button
                type="button"
                class="btn btn-primary btn-sm"
                :disabled="!canEditNocodeConfig"
                @click="openAddColumnModal"
              >
                + 新增字段
              </button>
            </div>
          </div>

          <!-- Plain-Chinese Combined Storage Rule Banner -->
          <div class="storage-rule-banner">
            <div class="rule-title">当前自动保存与断网补传规则</div>
            <div class="rule-desc">
              <span v-if="activeTable.storagePolicy.mode === 'periodic'">定时保存间隔 {{ activeTable.storagePolicy.periodicIntervalSec }} 秒。</span>
              <span v-else-if="activeTable.storagePolicy.mode === 'high_freq'">高频保存间隔 {{ activeTable.storagePolicy.highFreqIntervalMs }} 毫秒。</span>
              <span v-else-if="activeTable.storagePolicy.mode === 'on_alarm'">告警时保存。</span>
              <span v-if="activeTable.storagePolicy.mode === 'on_change' || (activeTable.storagePolicy.mode === 'periodic' && activeTable.storagePolicy.onChangeEnabled)">
                变化补存默认阈值 {{ activeTable.storagePolicy.deltaThreshold }}，独立阈值优先。
              </span>
              <span v-if="activeTable.storagePolicy?.onAlarmImmediate">触发或恢复告警时立即保存；</span>
              历史保留设置 <strong>{{ activeTable.storagePolicy?.retentionDays || 180 }} 天</strong>。
              <span v-if="activeTable.storagePolicy?.offlineWalBackfill">数据库临时中断时本地磁盘 WAL 缓存并在恢复后幂等补传。</span>
            </div>
          </div>

          <!-- Clean Columns & Multi-Template Bindings Table -->
          <div class="table-wrap">
            <table class="data-table">
              <thead>
                <tr>
                  <th>字段名称</th>
                  <th>内部标识</th>
                  <th>数据类型</th>
                  <th>单位</th>
                  <th>已绑定的协议模板与命令槽位</th>
                  <th style="text-align: right">操作</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="col in activeTable.columns" :key="col.colKey">
                  <td class="cell-bold">{{ col.displayName }}</td>
                  <td class="code-text text-muted">{{ col.colKey }}</td>
                  <td>
                    <span class="badge badge-offline">{{ friendlyDataType(col.dataType) }}</span>
                  </td>
                  <td>{{ col.unit || '—' }}</td>
                  <td>
                    <div v-if="getMappingsForColumn(activeTable.tableName, col.colKey).length" class="mapping-chips-wrap">
                      <span
                        v-for="mp in getMappingsForColumn(activeTable.tableName, col.colKey)"
                        :key="mp.id"
                        class="badge badge-online mapping-chip"
                      >
                        <span>{{ mp.templateId }} / 0x{{ mp.cmdHex }} → {{ mp.fieldKey }}</span>
                        <span v-if="mp.syncToLedgerGps" title="自动同步更新终端台账经纬度">(GPS)</span>
                        <button
                          v-if="canEditNocodeConfig && mp.id"
                          type="button"
                          class="chip-del-btn"
                          title="解除该映射"
                          @click="handleDeleteMapping(mp.id)"
                        >
                          ✕
                        </button>
                      </span>
                    </div>
                    <span v-else class="text-muted">未绑定上报槽位</span>
                  </td>
                  <td style="text-align: right; white-space: nowrap">
                    <div class="row-actions-right">
                      <button
                        type="button"
                        class="btn btn-xs"
                        :disabled="!canEditNocodeConfig"
                        @click="openMappingModal(col.colKey)"
                      >
                        绑定槽位
                      </button>
                      <button
                        type="button"
                        class="btn btn-xs"
                        :disabled="!canEditNocodeConfig"
                        @click="openEditColumnModal(col)"
                      >
                        修改字段
                      </button>
                    </div>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>
      </div>
    </template>

    <!-- ==================== MODAL 1: 台账新增 / 编辑弹窗 ==================== -->
    <div v-if="activeLedgerModal" class="modal-backdrop" @click.self="activeLedgerModal = ''">
      <div class="modal-card">
        <div class="modal-header">
          <h3>{{ ledgerModalTitle }}</h3>
          <button type="button" class="btn btn-xs" @click="activeLedgerModal = ''">✕</button>
        </div>

        <!-- 设备台账表单 (支持留空经纬度代表位置未知 — #17) -->
        <div v-if="activeLedgerModal === 'terminals'" class="form-grid">
          <div class="form-field">
            <label>设备名称</label>
            <input class="input" v-model="terminalForm.name" placeholder="例如：太湖取水#9号泵" />
          </div>
          <div class="form-field">
            <label>设备编号</label>
            <input class="input code-text" v-model.trim="terminalForm.deviceAddr" :disabled="terminalForm.claiming" placeholder="例如：0x0109" />
          </div>
          <div class="form-field">
            <label>所属站点</label>
            <select class="select" v-model.number="terminalForm.siteId">
              <option :value="null" disabled>请核对并选择所属站点</option>
              <option v-for="s in manageableSites" :key="s.id" :value="s.id">{{ s.name }} · {{ s.siteGroup }}</option>
            </select>
          </div>
          <div class="form-field">
            <label>绑定协议模板</label>
            <select class="select" v-model="terminalForm.templateId" :disabled="terminalForm.claiming" @change="onTerminalTemplateChange">
              <option value="" disabled>请选择已测包的模板</option>
              <option v-for="tpl in activeTemplates" :key="tpl.id" :value="tpl.id">
                {{ tpl.name }}（{{ tpl.versionType }} · 修订 {{ tpl.revision }} · {{ tpl.id }}）
              </option>
              <option
                v-if="terminalForm.templateId && !activeTemplates.some((p) => p.id === terminalForm.templateId)"
                :value="terminalForm.templateId"
              >
                {{ terminalForm.templateId }}（失效，请重新选择）
              </option>
            </select>
          </div>
          <div class="form-field">
            <label>通信模式</label>
            <select class="select" v-model="terminalForm.commMode" @change="onModeChanged">
              <option value="always_online">常连</option>
              <option value="low_freq_short_conn">定时短连接</option>
              <option value="low_freq_udp">定时 UDP</option>
              <option value="sleep_wake">休眠唤醒</option>
            </select>
          </div>
          <div class="comm-block">
            <div class="comm-inputs">
              <label>上报周期（秒）
                <input class="input" type="number" :min="isPeriodic ? 1 : 0" v-model.number="terminalForm.reportIntervalSec" />
              </label>
              <label>可连续漏报（次）
                <input class="input" type="number" min="0" v-model.number="terminalForm.maxMissedReports" />
              </label>
              <label>额外宽限（秒）
                <input class="input" type="number" min="0" v-model.number="terminalForm.graceSec" />
              </label>
            </div>
            <p>仅配置平台失联判断，不会更改终端实际上报周期。常连周期填 0 时使用网关默认超时。</p>
            <template v-if="deadlinePreview">
              <strong>距最后一次常规上报 {{ deadlinePreview.duration }} 后判定失联</strong>
              <div v-if="deadlinePreview.next">预计下次上报 {{ deadlinePreview.next }} · 失联判定 {{ deadlinePreview.deadline }}</div>
              <div v-else>收到首次常规上报后显示预计上报与失联时刻。</div>
            </template>
          </div>
          <div class="form-field">
            <label>WGS-84 经度（未知可留空）</label>
            <input class="input num-tabular" type="text" v-model.trim="terminalForm.lonInput" placeholder="如 120.1551，未知留空" />
          </div>
          <div class="form-field">
            <label>WGS-84 纬度（未知可留空）</label>
            <input class="input num-tabular" type="text" v-model.trim="terminalForm.latInput" placeholder="如 30.2741，未知留空" />
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label class="checkbox-row">
              <input type="checkbox" v-model="terminalForm.manualCoordOverride" />
              <span>锁定人工校准坐标（勾选后不再被设备自动上报 GPS 覆盖，适用于地下井室等无信号点位）</span>
            </label>
          </div>
        </div>

        <!-- 站点表单 -->
        <div v-else-if="activeLedgerModal === 'sites'" class="form-grid">
          <div class="form-field">
            <label>站点名称</label>
            <input class="input" v-model="siteForm.name" placeholder="例如：嘉兴城东加压泵站" />
          </div>
          <div class="form-field">
            <label>站点编号</label>
            <input class="input code-text" v-model="siteForm.code" placeholder="例如：SITE-A03" />
          </div>
          <div class="form-field">
            <label>所属项目</label>
            <select class="select" v-model.number="siteForm.projectId">
              <option v-for="p in visibleProjects" :key="p.id" :value="p.id">{{ p.name }}</option>
            </select>
          </div>
          <div class="form-field">
            <label>所属管理片区</label>
            <input v-if="canManage('ALL')" class="input" list="site-group-options" v-model.trim="siteForm.siteGroup" placeholder="输入新组名，例 NORTH_01" />
            <datalist id="site-group-options"><option v-for="g in siteGroups" :key="g" :value="g" /></datalist>
            <select v-if="!canManage('ALL')" class="select" v-model="siteForm.siteGroup">
              <option v-for="g in siteGroups.filter(canManage)" :key="g" :value="g">{{ g }}</option>
            </select>
          </div>
          <div class="form-field">
            <label>现场负责人及电话</label>
            <input class="input" v-model="siteForm.contactPerson" placeholder="例如：张工 13800000000" />
          </div>
          <div class="form-field">
            <label>详细地址</label>
            <input class="input" v-model="siteForm.address" placeholder="站点所在位置" />
          </div>
        </div>

        <!-- 项目表单 -->
        <div v-else-if="activeLedgerModal === 'projects'" class="form-grid">
          <div class="form-field">
            <label>项目名称</label>
            <input class="input" v-model="projectForm.name" placeholder="例如：浙北智慧水务二期" />
          </div>
          <div class="form-field">
            <label>项目编号</label>
            <input class="input code-text" v-model="projectForm.code" placeholder="例如：PRJ-ZB-02" />
          </div>
          <div class="form-field">
            <label>覆盖区域</label>
            <input class="input" v-model="projectForm.region" placeholder="例如：湖州 / 嘉兴片区" />
          </div>
          <div class="form-field">
            <label>建设 / 运营单位</label>
            <input class="input" v-model="projectForm.ownerOrg" placeholder="运营管理机构名称" />
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label>备注说明</label>
            <input class="input" v-model="projectForm.remark" placeholder="项目简要说明" />
          </div>
        </div>

        <!-- 检修记录表单 -->
        <div v-else-if="activeLedgerModal === 'maintenance_records'" class="form-grid">
          <div class="form-field">
            <label>关联设备</label>
            <select class="select" v-model="maintForm.deviceAddr">
              <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
                {{ t.name }}（{{ t.deviceAddr }}）
              </option>
            </select>
          </div>
          <div class="form-field">
            <label>工作类型</label>
            <select class="select" v-model="maintForm.recordType">
              <option value="日常巡检">日常巡检</option>
              <option value="告警复核">告警复核</option>
              <option value="通信抢修">通信抢修</option>
              <option value="定检校准">定检校准</option>
            </select>
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label>处理人员</label>
            <input class="input" v-model="maintForm.maintainer" placeholder="填写巡检或维修人员姓名" />
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label>现场处理情况说明</label>
            <input class="input" v-model="maintForm.summary" placeholder="填写故障原因、处理过程与更换备件情况" />
          </div>
        </div>

        <div class="modal-footer">
          <button type="button" class="btn" @click="activeLedgerModal = ''">取消</button>
          <button type="button" class="btn btn-primary" @click="submitActiveLedgerModal">保存</button>
        </div>
      </div>
    </div>

    <!-- ==================== MODAL 2: 新建数据表弹窗 ==================== -->
    <div v-if="showCreateTableModal" class="modal-backdrop" @click.self="showCreateTableModal = false">
      <div class="modal-card">
        <div class="modal-header">
          <h3>新建自定义业务数据表</h3>
          <button type="button" class="btn btn-xs" @click="showCreateTableModal = false">✕</button>
        </div>
        <div class="form-grid">
          <div class="form-field" style="grid-column: 1 / -1">
            <label>数据表中文名称</label>
            <input class="input" v-model="newTableForm.displayName" placeholder="例如：出厂水水质监测表" />
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label>内部英文表名（小写字母开头，仅含小写字母、数字与下划线）</label>
            <input class="input code-text" v-model="newTableForm.tableName" placeholder="例如：water_quality_log" />
          </div>
        </div>
        <div class="modal-footer">
          <button type="button" class="btn" @click="showCreateTableModal = false">取消</button>
          <button type="button" class="btn btn-primary" :disabled="creatingTable" @click="handleCreateTable">
            {{ creatingTable ? '创建中...' : '创建数据表' }}
          </button>
        </div>
      </div>
    </div>

    <!-- ==================== MODAL 3: 新增 / 修改字段弹窗 (支持任意协议模板与命令码映射!) ==================== -->
    <div v-if="showColumnModal" class="modal-backdrop" @click.self="showColumnModal = false">
      <div class="modal-card">
        <div class="modal-header">
          <h3>{{ isEditingColumn ? '修改字段信息' : '新增数据字段' }}</h3>
          <button type="button" class="btn btn-xs" @click="showColumnModal = false">✕</button>
        </div>
        <div class="form-grid">
          <div class="form-field">
            <label>字段显示名称</label>
            <input class="input" v-model="colModalForm.displayName" placeholder="例如：溶解氧浓度" />
          </div>
          <div class="form-field">
            <label>内部英文标识</label>
            <input
              class="input code-text"
              v-model="colModalForm.colKey"
              :disabled="isEditingColumn"
              placeholder="例如：dissolved_o2"
            />
          </div>
          <div class="form-field">
            <label>数据类型</label>
            <select class="select" v-model="colModalForm.dataType" :disabled="isEditingColumn">
              <option value="数值">小数 / 数值</option>
              <option value="文本">文字说明</option>
              <option value="开关">开关状态（是/否）</option>
              <option value="时间">日期时间</option>
              <option value="经纬度">地理经纬度</option>
            </select>
            <span v-if="isEditingColumn" class="field-immutable-hint">
              已有列不支持直接改数据类型，请新增列
            </span>
          </div>
          <div class="form-field">
            <label>计量单位（选填）</label>
            <input class="input" v-model="colModalForm.unit" placeholder="例如：mg/L、°C、MPa" />
          </div>

          <template v-if="!isEditingColumn">
            <div class="form-field">
              <label>关联协议模板（选填）</label>
              <select class="select" v-model="colModalForm.templateId" @change="onColModalTemplateChange">
                <option value="">不自动绑定协议</option>
                <option v-for="p in activeTemplates" :key="p.id" :value="p.id">
                  [{{ p.versionType }}] {{ p.name }}
                </option>
              </select>
            </div>
            <div v-if="colModalForm.templateId" class="form-field">
              <label>关联上报命令码</label>
              <select class="select" v-model="colModalForm.cmdHex" @change="onColModalCmdChange">
                <option v-for="c in colModalCommands" :key="c.cmdHex" :value="c.cmdHex">
                  0x{{ c.cmdHex }} · {{ c.name }}
                </option>
              </select>
            </div>
            <div v-if="colModalForm.templateId" class="form-field" style="grid-column: 1 / -1">
              <label>关联报文数据槽位</label>
              <select class="select" v-model="colModalForm.bindFieldKey">
                <option v-for="s in colModalSlots" :key="s.fieldKey" :value="s.fieldKey">
                  {{ s.label }} ({{ s.fieldKey }})
                </option>
              </select>
            </div>
          </template>
        </div>
        <div class="modal-footer">
          <button type="button" class="btn" @click="showColumnModal = false">取消</button>
          <button type="button" class="btn btn-primary" @click="submitColumnModal">保存字段</button>
        </div>
      </div>
    </div>

    <!-- ==================== MODAL 4: 任意协议模板与命令槽位映射弹窗 (#14, #32 item 3.5) ==================== -->
    <div v-if="showMappingModal && activeTable" class="modal-backdrop" @click.self="showMappingModal = false">
      <div class="modal-card">
        <div class="modal-header">
          <h3>绑定协议槽位入库映射 · {{ cleanTableDisplayName(activeTable) }}</h3>
          <button type="button" class="btn btn-xs" @click="showMappingModal = false">✕</button>
        </div>

        <div class="form-grid">
          <div class="form-field" style="grid-column: 1 / -1">
            <label>源协议模板（支持任意新老或自建模板）</label>
            <select class="select" v-model="mappingForm.templateId" @change="onMapTemplateChange">
              <option v-for="p in activeTemplates" :key="p.id" :value="p.id">
                [{{ p.versionType }}] {{ p.name }} ({{ p.id }})
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>源命令码</label>
            <select class="select" v-model="mappingForm.cmdHex" @change="onMapCmdChange">
              <option v-for="c in mappingModalCommands" :key="c.cmdHex" :value="c.cmdHex">
                0x{{ c.cmdHex }} · {{ c.name }}
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>报文数据项标识 (fieldKey)</label>
            <select class="select" v-model="mappingForm.fieldKey">
              <option v-for="s in mappingModalSlots" :key="s.fieldKey" :value="s.fieldKey">
                {{ s.label }} ({{ s.fieldKey }})
              </option>
            </select>
          </div>

          <div class="form-field" style="grid-column: 1 / -1">
            <label>写入目标列 ({{ activeTable.tableName }})</label>
            <select class="select" v-model="mappingForm.targetColumn">
              <option v-for="col in activeTable.columns" :key="col.colKey" :value="col.colKey">
                {{ col.displayName }} ({{ col.colKey }})
              </option>
            </select>
          </div>

          <div class="form-field" style="grid-column: 1 / -1">
            <label class="checkbox-row">
              <input type="checkbox" v-model="mappingForm.syncToLedgerGps" />
              <span>同时将该经纬度字段自动同步更新至「设备台账」最新位置（若台账未开启人工坐标锁定）</span>
            </label>
          </div>
        </div>

        <div class="modal-footer">
          <button type="button" class="btn" @click="showMappingModal = false">取消</button>
          <button type="button" class="btn btn-primary" @click="submitMappingModal">保存映射绑定</button>
        </div>
      </div>
    </div>

    <!-- ==================== MODAL 5: 存储规则设置弹窗 ==================== -->
    <div v-if="showPolicyModal && activeTable" class="modal-backdrop" @click.self="showPolicyModal = false">
      <div class="modal-card">
        <div class="modal-header">
          <h3>调整数据保存规则 · {{ cleanTableDisplayName(activeTable) }}</h3>
          <button type="button" class="btn btn-xs" @click="showPolicyModal = false">✕</button>
        </div>

        <div class="policy-modal-fields">
          <label>保存方式
            <select class="select" v-model="policyDraft.mode">
              <option value="periodic">定时及补存</option>
              <option value="on_change">仅变化与心跳</option>
              <option value="on_alarm">仅告警</option>
              <option value="high_freq">高频</option>
            </select>
          </label>
          <label v-if="policyDraft.mode === 'high_freq'">最短间隔（毫秒）
            <input class="input" type="number" min="1" v-model.number="policyDraft.highFreqIntervalMs" />
          </label>
          <label v-for="(_, key) in policyDraft.deltaThresholds" :key="key">{{ key }} 独立变化阈值
            <input class="input" type="number" step="any" min="0" v-model.number="policyDraft.deltaThresholds[key]" />
          </label>
          <div class="form-field">
            <label>定时保存间隔（秒）— 推荐 10 ~ 15 秒</label>
            <input
              type="number"
              min="1"
              max="3600"
              class="input num-tabular"
              v-model.number="policyDraft.periodicIntervalSec"
            />
          </div>

          <label class="checkbox-row">
            <input type="checkbox" v-model="policyDraft.onChangeEnabled" />
            <span>同时开启变化超阈值立即补存（定时周期内发生短时突刺立即落盘）</span>
          </label>

          <div v-if="policyDraft.onChangeEnabled" class="form-field">
            <label>触发立即补存的最小变化幅度</label>
            <input
              type="number"
              step="0.01"
              class="input num-tabular"
              v-model.number="policyDraft.deltaThreshold"
            />
          </div>

          <label class="checkbox-row">
            <input type="checkbox" v-model="policyDraft.onAlarmImmediate" />
            <span>设备触发或恢复告警时立即保存记录</span>
          </label>

          <div class="form-field">
            <label>历史分区保留天数（默认 180 天）</label>
            <input
              type="number"
              min="7"
              max="3650"
              class="input num-tabular"
              v-model.number="policyDraft.retentionDays"
            />
          </div>

          <label class="checkbox-row">
            <input type="checkbox" v-model="policyDraft.offlineWalBackfill" />
            <span>启用本地磁盘 WAL 断网缓存与恢复后幂等自动补传</span>
          </label>
        </div>

        <div class="modal-footer">
          <button type="button" class="btn" @click="showPolicyModal = false">取消</button>
          <button type="button" class="btn btn-primary" @click="saveStoragePolicy">保存规则</button>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted, watch } from 'vue';
import {
  store, siteGroups, hasScope, isAdminUser, terminalStatus, previewSchedule,
  normalizeAddr,
  hasTerminalCoords,
  getCoordSourceLabel,
  canEditNocodeConfig,
  visibleProjects,
  visibleSites,
  visibleTerminals,
  visibleMaintenanceRecords,
  businessTypeToBackendType,
  apiRequest,
  refreshAllData,
  loadNocodeTablesAndMappings,
  loadMaintenanceRecords,
  drillDownToTerminal,
  pushToast,
  formatMetricNumber,
  formatDateTime
} from '../store/platformStore.js';

const subTabs = [
  { key: 'query', label: '历史数据查询' },
  { key: 'ledger', label: '项目与设备台账' },
  { key: 'schema', label: '表结构与存储策略' }
];

const normalizedSubTab = computed(() => {
  if (store.nocodeSubTab === 'mapping') return 'schema';
  if (['query', 'ledger', 'schema'].includes(store.nocodeSubTab)) return store.nocodeSubTab;
  return 'query';
});

const entityTabs = [
  { key: 'terminals', label: '设备台账' },
  { key: 'sites', label: '站点列表' },
  { key: 'projects', label: '项目管理' },
  { key: 'maintenance_records', label: '检修记录' }
];

const queryableTables = computed(() => {
  if (store.nocodeTables.length > 0) return store.nocodeTables;
  return [{ tableName: 'telemetry_records', displayName: '终端综合遥测历史主表', columns: [] }];
});

function cleanTableDisplayName(tbl) {
  return String(tbl?.displayName || tbl?.tableName || '')
    .replace(/\s*\(PG16[^)]*\)/gi, '')
    .replace(/\s*\(无代码自建\)/g, '')
    .trim();
}

/* ==================== 1. 历史数据查询与全量流式导出 (#13 — Zero Fake Fallback!) ==================== */
const queryForm = reactive({
  tableName: store.nocodeTables[0]?.tableName || 'telemetry_records',
  projectId: '',
  siteId: '',
  deviceAddr: '',
  timeRange: '24h',
  startTime: '',
  endTime: '',
  aggField: '',
  sortDir: 'DESC'
});

const queryPage = ref(1);
const queryPageSize = ref(20);
const queryTotal = ref(0);
const queryLoading = ref(false);
const exportLoading = ref(false);
const queryError = ref('');
const queryRows = ref([]);

const querySummary = reactive({
  count: 0,
  avg: '—',
  max: '—',
  min: '—'
});

const queryAggMetricOptions = computed(() => {
  const tbl = store.nocodeTables.find((t) => t.tableName === queryForm.tableName);
  const cols = (tbl?.columns || []).filter(
    (c) => c.dataType === '数值' && !['lon', 'lat', 'alarm_code'].includes(c.colKey)
  );
  if (cols.length > 0) {
    return cols.map((c) => ({ key: c.colKey, label: c.displayName, unit: c.unit || '' }));
  }
  return [];
});

const aggUnit = computed(() => {
  return queryAggMetricOptions.value.find((m) => m.key === queryForm.aggField)?.unit || '';
});

const extraDynamicQueryCols = computed(() =>
  store.nocodeTables.find(t => t.tableName === queryForm.tableName)?.columns || []
);

const queryTotalPages = computed(() => Math.max(1, Math.ceil(queryTotal.value / queryPageSize.value)));

function friendlyTriggerReason(raw) {
  const s = String(raw || '').toLowerCase();
  if (s.includes('alarm')) return '告警立即保存';
  if (s.includes('delta') || s.includes('change')) return '波动超阈值补存';
  if (s.includes('wire') || s.includes('realtime')) return '实时上报保存';
  return '定时自动保存';
}

function applyTimeRangePreset() {
  const now = Date.now();
  queryForm.endTime = new Date(now).toISOString();
  if (queryForm.timeRange === '1h') queryForm.startTime = new Date(now - 3600 * 1000).toISOString();
  else if (queryForm.timeRange === '24h') queryForm.startTime = new Date(now - 24 * 3600 * 1000).toISOString();
  else if (queryForm.timeRange === '7d') queryForm.startTime = new Date(now - 7 * 24 * 3600 * 1000).toISOString();
  else {
    queryForm.startTime = '';
    queryForm.endTime = '';
  }
}

function onTimePresetChanged() {
  applyTimeRangePreset();
  queryPage.value = 1;
  executeNoCodeQuery();
}

function onFilterCriteriaChanged() {
  queryPage.value = 1;
  if (!queryAggMetricOptions.value.some((m) => m.key === queryForm.aggField)) {
    queryForm.aggField = queryAggMetricOptions.value[0]?.key || '';
  }
  executeNoCodeQuery();
}

function onSearchBtnClick() {
  if (queryForm.timeRange !== 'all') applyTimeRangePreset();
  queryPage.value = 1;
  executeNoCodeQuery();
}

function goToQueryPage(nextPage) {
  queryPage.value = Math.max(1, Math.min(queryTotalPages.value, nextPage));
  executeNoCodeQuery();
}

function buildFilterCriteriaOnly() {
  return {
    tableName: queryForm.tableName,
    table: queryForm.tableName,
    projectId: queryForm.projectId ? Number(queryForm.projectId) : undefined,
    siteId: queryForm.siteId ? Number(queryForm.siteId) : undefined,
    deviceAddr: queryForm.deviceAddr || undefined,
    startTime: queryForm.startTime || undefined,
    endTime: queryForm.endTime || undefined,
    aggField: queryForm.aggField,
    sortBy: 'recorded_at',
    sortDir: queryForm.sortDir
  };
}

function applyServerSummary(serverSummary = null, totalCount = 0) {
  const field = queryForm.aggField;
  const metricEntry = serverSummary?.metrics?.[field];
  querySummary.count = totalCount;

  if (metricEntry && metricEntry.count > 0 && metricEntry.avg !== null && metricEntry.avg !== undefined) {
    querySummary.avg = Number(metricEntry.avg).toFixed(2);
    querySummary.max = Number(metricEntry.max).toFixed(2);
    querySummary.min = Number(metricEntry.min).toFixed(2);
    return;
  }
  if (serverSummary?.avg !== undefined && serverSummary?.avg !== null) {
    querySummary.avg = Number(serverSummary.avg).toFixed(2);
    querySummary.max = serverSummary.max !== undefined ? Number(serverSummary.max).toFixed(2) : '—';
    querySummary.min = serverSummary.min !== undefined ? Number(serverSummary.min).toFixed(2) : '—';
    return;
  }
  // A page is not a population. Never synthesize "all rows" statistics.
  querySummary.avg = '—';
  querySummary.max = '—';
  querySummary.min = '—';
}

let querySequence = 0;
async function executeNoCodeQuery() {
  if (!queryForm.aggField) queryForm.aggField = queryAggMetricOptions.value[0]?.key || '';
  const pending = ++querySequence;
  queryLoading.value = true;
  queryError.value = '';
  try {
    const criteria = {
      ...buildFilterCriteriaOnly(),
      page: queryPage.value,
      pageSize: queryPageSize.value,
      limit: queryPageSize.value,
      offset: (queryPage.value - 1) * queryPageSize.value
    };
    const res = await apiRequest('/api/v1/query/execute', {
      method: 'POST',
      body: criteria
    });
    if (pending !== querySequence) return;
    const rawRows = Array.isArray(res) ? res : res?.rows || res?.items || res?.data || [];
    const total = Number(
      res?.total ?? res?.summary?.totalCount ?? res?.aggregations?.count ?? rawRows.length
    );
    queryTotal.value = total;

    queryRows.value = rawRows.map((r) => {
      const rawAddr = r.deviceAddr ?? r.device_addr;
      const normAddr = rawAddr ? normalizeAddr(rawAddr) : '';
      const term = normAddr ? store.terminals.find((t) => t.deviceAddr === normAddr) : null;
      const dyn = {};
      for (const dc of extraDynamicQueryCols.value) {
        const value = Object.hasOwn(r, dc.colKey) ? r[dc.colKey] : r.metrics?.[dc.colKey];
        dyn[dc.colKey] = typeof value === 'boolean' ? (value ? '是' : '否') : value;
      }
      return {
        id: r.id,
        recordedAt: r.recordedAt || r.recorded_at || r.timestamp || '',
        deviceAddr: normAddr || term?.deviceAddr || '-',
        terminalName: r.terminalName || r.terminal_name || term?.name || '-',
        siteName: r.siteName || r.site_name || findSiteName(r.siteId ?? r.site_id ?? term?.siteId),
        dynamicVals: dyn,
        triggerReason: r.triggerReason || r.trigger_reason || 'periodic'
      };
    });

    applyServerSummary(res?.summary || res?.aggregations || null, total);
  } catch (err) {
    if (pending !== querySequence) return;
    // ZERO synthetic fallback rows on error! (#13)
    queryError.value = err.message || '历史数据查询失败';
    queryRows.value = [];
    queryTotal.value = 0;
    querySummary.count = 0;
    querySummary.avg = '—';
    querySummary.max = '—';
    querySummary.min = '—';
  } finally {
    if (pending === querySequence) queryLoading.value = false;
  }
}

async function exportSameCriteriaCsv() {
  exportLoading.value = true;
  queryError.value = '';
  try {
    // Send filter criteria WITHOUT limit/offset/pageSize so backend streams ALL matching rows! (#13)
    const criteria = buildFilterCriteriaOnly();
    const blob = await apiRequest('/api/v1/query/export', {
      method: 'POST',
      body: criteria,
      expectBlob: true
    });

    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-');
    a.href = url;
    a.download = `${queryForm.tableName}_${stamp}.csv`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
    pushToast(`同口径全量导出完成（共 ${queryTotal.value} 条匹配记录）`, 'success');
  } catch (err) {
    // ZERO synthetic CSV fallback on export failure! (#13)
    queryError.value = `导出失败：${err.message}`;
    pushToast(`导出失败：${err.message}`, 'error');
  } finally {
    exportLoading.value = false;
  }
}

/* ==================== 2. 项目与设备台账 (Modal CRUD + Nullable GPS) ==================== */
const activeLedgerModal = ref('');
const ledgerKeyword = ref('');
const terminalPage = ref(1);
const TERMINAL_PAGE_SIZE = 10;

const projectForm = reactive({ id: null, code: '', name: '', region: '', ownerOrg: '', remark: '' });
const siteForm = reactive({ id: null, projectId: null, code: '', name: '', siteGroup: '', address: '', contactPerson: '' });
const terminalForm = reactive({
  id: null,
  deviceAddr: '',
  name: '',
  siteId: null, claiming: false, lastRegularAt: null,
  commMode: 'always_online', reportIntervalSec: 0, maxMissedReports: 2, graceSec: 180,
  templateId: '',
  protocolVersion: '14+4N',
  lonInput: '',
  latInput: '',
  manualCoordOverride: false
});
const maintForm = reactive({
  deviceAddr: '',
  maintainer: '张工',
  recordType: '日常巡检',
  summary: ''
});

const activeTemplates = computed(() => store.protocols.filter(p => p.isActive));
const canManage = group => isAdminUser.value || hasScope(group, 'canManageAssets');
const manageableSites = computed(() => visibleSites.value.filter(s => canManage(s.siteGroup)));
function claimIssue(device) {
  if (!isAdminUser.value) return '仅全局管理员可认领';
  if (!Number.isSafeInteger(device?.id) || device.id < 1) return '设备尚未登记，请刷新';
  if (!manageableSites.value.length) return '请先建立站点';
  const template = activeTemplates.value.find(t => t.id === device.templateId && t.versionType === device.protocolVersion);
  if (!template || (device.templateRevision && device.templateRevision !== template.revision)) return '上报模板失效或已变更，请核对后刷新';
  return '';
}
const mayCreateLedger = computed(() => {
  const group = store.ledgerEntityTab;
  if (group === 'projects') return isAdminUser.value;
  if (group === 'sites') return visibleProjects.value.length > 0 && (canManage('ALL') || siteGroups.value.some(canManage));
  if (group === 'terminals') return manageableSites.value.length > 0 && activeTemplates.value.length > 0;
  return visibleTerminals.value.some(t => canManage(t.siteGroup));
});
async function reloadLedgers() {
  try { await refreshAllData(); }
  catch (e) { pushToast(e.message, 'error'); }
}

const isPeriodic = computed(() => terminalForm.commMode !== 'always_online');
function onModeChanged() {
  if (isPeriodic.value && !terminalForm.reportIntervalSec) terminalForm.reportIntervalSec = 900;
  if (!isPeriodic.value) terminalForm.reportIntervalSec = 0;
}
const deadlinePreview = computed(() => previewSchedule(terminalForm));

const createButtonLabel = computed(() => {
  const map = {
    terminals: '新增设备',
    sites: '新增站点',
    projects: '新增项目',
    maintenance_records: '登记检修记录'
  };
  return map[store.ledgerEntityTab] || '新增记录';
});

const ledgerModalTitle = computed(() => {
  if (activeLedgerModal.value === 'terminals' && terminalForm.claiming) return '认领设备并绑定站点';
  if (activeLedgerModal.value === 'terminals') return terminalForm.id ? '编辑设备信息与坐标校准' : '新增设备台账';
  if (activeLedgerModal.value === 'sites') return siteForm.id ? '编辑站点信息' : '新增站点';
  if (activeLedgerModal.value === 'projects') return projectForm.id ? '编辑项目信息' : '新增项目';
  return '登记现场检修记录';
});

const filteredLedgerTerminals = computed(() => {
  let list = visibleTerminals.value;
  if (store.ledgerFilterAddr) {
    list = list.filter((t) => t.deviceAddr === store.ledgerFilterAddr);
  }
  const kw = ledgerKeyword.value.trim().toLowerCase();
  if (kw) {
    list = list.filter((t) => t.name.toLowerCase().includes(kw) || t.deviceAddr.toLowerCase().includes(kw));
  }
  return list;
});

const terminalTotalPages = computed(() => Math.max(1, Math.ceil(filteredLedgerTerminals.value.length / TERMINAL_PAGE_SIZE)));
const pagedLedgerTerminals = computed(() => {
  const start = (terminalPage.value - 1) * TERMINAL_PAGE_SIZE;
  return filteredLedgerTerminals.value.slice(start, start + TERMINAL_PAGE_SIZE);
});

const filteredMaintenanceRecords = computed(() => {
  if (!store.ledgerFilterAddr) return visibleMaintenanceRecords.value;
  return visibleMaintenanceRecords.value.filter(
    (r) => (r.deviceAddr ? normalizeAddr(r.deviceAddr) : findTerminalAddr(r.terminalId)) === store.ledgerFilterAddr
  );
});

function switchEntityTab(key) {
  store.ledgerEntityTab = key;
  terminalPage.value = 1;
}

function getEntityCount(key) {
  if (key === 'projects') return visibleProjects.value.length;
  if (key === 'sites') return visibleSites.value.length;
  if (key === 'terminals') return visibleTerminals.value.length;
  return visibleMaintenanceRecords.value.length;
}

function findProjectName(pid) {
  return store.projects.find((p) => Number(p.id) === Number(pid))?.name || `项目 #${pid}`;
}
function findSiteName(sid) {
  return store.sites.find((s) => Number(s.id) === Number(sid))?.name || `站点 #${sid}`;
}
function findProtocolTemplateName(tplId) {
  return store.protocols.find((p) => p.id === tplId)?.name || tplId;
}
function onTerminalTemplateChange() {
  const chosen = store.protocols.find((p) => p.id === terminalForm.templateId);
  if (chosen) {
    terminalForm.protocolVersion = chosen.versionType || chosen.version_type || '14+4N';
  }
}
function findTerminalAddr(tid) {
  return store.terminals.find((t) => Number(t.id) === Number(tid))?.deviceAddr || `#${tid}`;
}
function findTerminalDisplay(rec) {
  const addr = rec.deviceAddr ? normalizeAddr(rec.deviceAddr) : findTerminalAddr(rec.terminalId);
  const term = store.terminals.find((t) => t.deviceAddr === addr || Number(t.id) === Number(rec.terminalId));
  return term ? `${term.name}（${term.deviceAddr}）` : addr;
}
function friendlyRecordType(rt) {
  const map = { routine: '日常巡检', calibration: '定检校准', repair: '通信抢修' };
  return map[rt] || rt || '日常巡检';
}
function countSitesForProject(pid) {
  return visibleSites.value.filter((s) => Number(s.projectId) === Number(pid)).length;
}
function countTerminalsForSite(sid) {
  return visibleTerminals.value.filter((t) => Number(t.siteId) === Number(sid)).length;
}

function openLedgerCreateModal() {
  const tab = store.ledgerEntityTab;
  if (tab === 'terminals') {
    const defaultTpl = activeTemplates.value.length === 1 ? activeTemplates.value[0] : null;
    Object.assign(terminalForm, {
      id: null,
      deviceAddr: '',
      name: '',
      siteId: manageableSites.value[0]?.id, claiming: false, lastRegularAt: null,
      commMode: 'always_online', reportIntervalSec: 0, maxMissedReports: 2, graceSec: 180,
      templateId: defaultTpl?.id || '',
      protocolVersion: defaultTpl?.versionType || defaultTpl?.version_type || '14+4N',
      lonInput: '',
      latInput: '',
      manualCoordOverride: false
    });
  } else if (tab === 'sites') {
    Object.assign(siteForm, {
      id: null,
      projectId: visibleProjects.value[0]?.id ?? null,
      code: '',
      name: '',
      siteGroup: manageableSites.value[0]?.siteGroup || siteGroups.value.find(canManage) || '',
      address: '',
      contactPerson: ''
    });
  } else if (tab === 'projects') {
    Object.assign(projectForm, { id: null, code: '', name: '', region: '', ownerOrg: '', remark: '' });
  } else {
    Object.assign(maintForm, {
      deviceAddr: visibleTerminals.value.find(t => canManage(t.siteGroup))?.deviceAddr || '',
      maintainer: store.authUser?.displayName || '张工',
      recordType: '日常巡检',
      summary: ''
    });
  }
  activeLedgerModal.value = tab;
}

function openTerminalEditModal(t) {
  const resolvedTplId = t.templateId || '';
  const chosenTpl = store.protocols.find((p) => p.id === resolvedTplId);
  Object.assign(terminalForm, {
    id: t.id,
    deviceAddr: t.deviceAddr,
    name: t.name,
    siteId: t.siteId || (manageableSites.value.length === 1 ? manageableSites.value[0].id : null),
    claiming: t.claimStatus === 'pending_claim', lastRegularAt: t.lastRegularAt,
    commMode: t.commMode, reportIntervalSec: t.reportIntervalSec,
    maxMissedReports: t.maxMissedReports, graceSec: t.graceSec,
    templateId: resolvedTplId,
    protocolVersion: chosenTpl?.versionType || chosenTpl?.version_type || t.protocolVersion || '14+4N',
    lonInput: hasTerminalCoords(t) ? String(t.lon) : '',
    latInput: hasTerminalCoords(t) ? String(t.lat) : '',
    manualCoordOverride: t.manualCoordOverride
  });
  activeLedgerModal.value = 'terminals';
}

function openSiteEditModal(s) {
  Object.assign(siteForm, s);
  activeLedgerModal.value = 'sites';
}

function openProjectEditModal(p) {
  Object.assign(projectForm, p);
  activeLedgerModal.value = 'projects';
}

async function submitActiveLedgerModal() {
  if (activeLedgerModal.value === 'terminals') await saveTerminal();
  else if (activeLedgerModal.value === 'sites') await saveSite();
  else if (activeLedgerModal.value === 'projects') await saveProject();
  else if (activeLedgerModal.value === 'maintenance_records') await saveMaintenanceRecord();
}

async function saveProject() {
  if (!projectForm.name.trim()) {
    pushToast('请填写项目名称', 'error');
    return;
  }
  try {
    if (projectForm.id) {
      await apiRequest(`/api/v1/ledgers/projects/${projectForm.id}`, { method: 'PUT', body: projectForm });
    } else {
      await apiRequest('/api/v1/ledgers/projects', { method: 'POST', body: projectForm });
    }
    await refreshAllData();
    activeLedgerModal.value = '';
    pushToast('项目信息已保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

async function saveSite() {
  siteForm.siteGroup = siteForm.siteGroup.toUpperCase();
  if (!/^[A-Z0-9_]{2,32}$/.test(siteForm.siteGroup) || siteForm.siteGroup === 'ALL') {
    pushToast('分组名需为 2 至 32 位英文字母、数字或下划线，不能使用保留名 ALL', 'error');
    return;
  }
  if (!siteForm.name.trim()) {
    pushToast('请填写站点名称', 'error');
    return;
  }
  try {
    if (siteForm.id) {
      await apiRequest(`/api/v1/ledgers/sites/${siteForm.id}`, { method: 'PUT', body: siteForm });
    } else {
      await apiRequest('/api/v1/ledgers/sites', { method: 'POST', body: siteForm });
    }
    await refreshAllData();
    activeLedgerModal.value = '';
    pushToast('站点信息已保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

async function saveTerminal() {
  if (!terminalForm.deviceAddr.trim() || !terminalForm.name.trim()) {
    pushToast('请填写设备名称与设备编号', 'error');
    return;
  }
  const hasLon = terminalForm.lonInput !== '';
  const hasLat = terminalForm.latInput !== '';
  if (hasLon !== hasLat) {
    pushToast('经度与纬度须同时填写，或同时留空表示位置未知', 'error');
    return;
  }
  const parsedLon = hasLon ? Number(terminalForm.lonInput) : null;
  const parsedLat = hasLat ? Number(terminalForm.latInput) : null;
  if (hasLon && (!Number.isFinite(parsedLon) || !Number.isFinite(parsedLat) || Math.abs(parsedLon) > 180 ||
      Math.abs(parsedLat) > 90 || (parsedLon === 0 && parsedLat === 0))) {
    pushToast('请输入合法的经纬度数字', 'error');
    return;
  }

  const siteObj = manageableSites.value.find(s => s.id === terminalForm.siteId);
  const chosenTpl = activeTemplates.value.find(p => p.id === terminalForm.templateId);
  if (!siteObj || !chosenTpl) return pushToast('请选择有权限的站点和已启用的协议模板', 'error');
  if (terminalForm.claiming) {
    const pending = store.pendingTerminals.find(p => p.id === terminalForm.id);
    if (claimIssue(pending) || pending.deviceAddr !== terminalForm.deviceAddr || pending.templateId !== chosenTpl.id) {
      return pushToast('待认领记录、原地址或模板已改变，请重新核对', 'error');
    }
  }
  const { commMode, reportIntervalSec, maxMissedReports, graceSec } = terminalForm;
  if (![reportIntervalSec, maxMissedReports, graceSec].every(n => Number.isSafeInteger(n) && n >= 0) ||
      (isPeriodic.value && !reportIntervalSec)) return pushToast('通信周期与宽限须为非负整数，低频周期必须大于 0', 'error');
  if ((reportIntervalSec && !deadlinePreview.value) || [reportIntervalSec, maxMissedReports, graceSec].some(n => n > 2147483647)) {
    return pushToast('失联判定时间超出支持范围', 'error');
  }
  if (!/^(?:0x)?[\da-f]{1,4}$/i.test(terminalForm.deviceAddr)) return pushToast('当前协议需要 1 至 4 位十六进制设备地址', 'error');
  const payload = {
    id: terminalForm.id,
    deviceAddr: normalizeAddr(terminalForm.deviceAddr),
    name: terminalForm.name.trim(),
    siteId: siteObj.id,
    projectId: siteObj.projectId,
    siteGroup: siteObj.siteGroup,
    protocolVersion: chosenTpl.versionType,
    templateId: chosenTpl.id,
    commMode, reportIntervalSec, maxMissedReports, graceSec,
    lon: parsedLon,
    lat: parsedLat,
    manualCoordOverride: Boolean(hasLon && terminalForm.manualCoordOverride)
  };
  try {
    if (terminalForm.claiming) {
      await apiRequest('/api/v1/ledgers/terminals/' + terminalForm.id + '/claim', { method: 'POST', body: payload });
    } else if (terminalForm.id) {
      await apiRequest(`/api/v1/ledgers/terminals/${encodeURIComponent(terminalForm.id)}`, {
        method: 'PUT',
        body: payload
      });
    } else {
      await apiRequest('/api/v1/ledgers/terminals', { method: 'POST', body: payload });
    }
    await refreshAllData();
    activeLedgerModal.value = '';
    pushToast('设备台账及位置信息已保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

async function saveMaintenanceRecord() {
  if (!maintForm.summary.trim()) {
    pushToast('请填写现场处理情况说明', 'error');
    return;
  }
  const term = visibleTerminals.value.find(t => t.deviceAddr === maintForm.deviceAddr);
  if (!term || !canManage(term.siteGroup)) return pushToast('请选择可管理的设备', 'error');
  try {
    await apiRequest('/api/v1/ledgers/maintenance_records', {
      method: 'POST',
      body: {
        terminalId: term?.id,
        deviceAddr: term?.deviceAddr,
        siteId: term?.siteId,
        maintainer: maintForm.maintainer.trim() || store.authUser?.displayName || '值班员',
        recordType: maintForm.recordType,
        summary: maintForm.summary.trim(),
        handledAt: new Date().toISOString()
      }
    });
    await loadMaintenanceRecords();
    activeLedgerModal.value = '';
    pushToast('检修记录已登记保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

async function deleteEntity(entity, id) {
  try {
    await apiRequest(`/api/v1/ledgers/${entity}/${encodeURIComponent(id)}`, { method: 'DELETE' });
    await refreshAllData();
    pushToast('记录已删除', 'info');
  } catch (err) {
    pushToast(`删除失败：${err.message}`, 'error');
  }
}

/* ==================== 3. 表结构、多模板槽位映射与存储策略 (#14, #32 item 3.5) ==================== */
const activeTableName = ref(store.nocodeTables[0]?.tableName || 'telemetry_records');
const showCreateTableModal = ref(false);
const showColumnModal = ref(false);
const showMappingModal = ref(false);
const showPolicyModal = ref(false);
const isEditingColumn = ref(false);
const creatingTable = ref(false);

const newTableForm = reactive({ tableName: '', displayName: '' });
const colModalForm = reactive({
  colKey: '',
  displayName: '',
  dataType: '数值',
  unit: '',
  templateId: '',
  cmdHex: '',
  bindFieldKey: ''
});

const mappingForm = reactive({
  templateId: '',
  cmdHex: '',
  fieldKey: '',
  targetColumn: '',
  syncToLedgerGps: false
});

const policyDraft = ref({});
function editPolicy() {
  policyDraft.value = JSON.parse(JSON.stringify(activeTable.value.storagePolicy));
  showPolicyModal.value = true;
}

const activeTable = computed(() => {
  return store.nocodeTables.find((t) => t.tableName === activeTableName.value) || store.nocodeTables[0] || null;
});

watch(
  () => store.nocodeTables,
  (tbls) => {
    if (tbls.length > 0 && !tbls.some((t) => t.tableName === activeTableName.value)) {
      activeTableName.value = tbls[0].tableName;
    }
  }
);

/* Dynamic template -> command -> slot selectors (supports ALL templates & commands!) */
const colModalCommands = computed(() => {
  const tpl = store.protocols.find((p) => p.id === colModalForm.templateId);
  return tpl?.commands.filter(c => c.direction === 'uplink') || [];
});

const colModalSlots = computed(() => {
  const cmd = colModalCommands.value.find((c) => c.cmdHex === colModalForm.cmdHex) || colModalCommands.value[0];
  return cmd?.slots || [];
});

function onColModalTemplateChange() {
  const cmds = colModalCommands.value;
  colModalForm.cmdHex = cmds[0]?.cmdHex || '';
  onColModalCmdChange();
}

function onColModalCmdChange() {
  colModalForm.bindFieldKey = colModalSlots.value[0]?.fieldKey || '';
}

const mappingModalCommands = computed(() => {
  const tpl = store.protocols.find((p) => p.id === mappingForm.templateId);
  return tpl?.commands.filter(c => c.direction === 'uplink') || [];
});

const mappingModalSlots = computed(() => {
  const cmd = mappingModalCommands.value.find((c) => c.cmdHex === mappingForm.cmdHex) || mappingModalCommands.value[0];
  return cmd?.slots || [];
});

function onMapTemplateChange() {
  mappingForm.cmdHex = mappingModalCommands.value[0]?.cmdHex || '';
  onMapCmdChange();
}

function onMapCmdChange() {
  mappingForm.fieldKey = mappingModalSlots.value[0]?.fieldKey || '';
}

function friendlyDataType(dt) {
  const map = {
    数值: '小数 / 数值',
    文本: '文字',
    开关: '开关状态',
    时间: '日期时间',
    经纬度: '地理经纬度'
  };
  return map[dt] || dt || '小数 / 数值';
}

function getMappingsForColumn(tableName, colKey) {
  return store.mappings.filter((m) => m.targetTable === tableName && m.targetColumn === colKey);
}

function openAddColumnModal() {
  if (!canEditNocodeConfig.value) return;
  isEditingColumn.value = false;
  Object.assign(colModalForm, {
    colKey: '',
    displayName: '',
    dataType: '数值',
    unit: '',
    templateId: '',
    cmdHex: '',
    bindFieldKey: ''
  });
  showColumnModal.value = true;
}

function openEditColumnModal(col) {
  if (!canEditNocodeConfig.value) return;
  isEditingColumn.value = true;
  Object.assign(colModalForm, {
    colKey: col.colKey,
    displayName: col.displayName,
    dataType: col.dataType || '数值',
    unit: col.unit || '',
    templateId: '',
    cmdHex: '',
    bindFieldKey: ''
  });
  showColumnModal.value = true;
}

function openMappingModal(preselectedColKey = '') {
  if (!canEditNocodeConfig.value || !activeTable.value) return;
  const firstTpl = activeTemplates.value.find(t => t.commands.some(c => c.direction === 'uplink'));
  mappingForm.templateId = firstTpl?.id || '';
  onMapTemplateChange();
  mappingForm.targetColumn = preselectedColKey || activeTable.value.columns?.[0]?.colKey || '';
  mappingForm.syncToLedgerGps = mappingForm.targetColumn === 'lon' || mappingForm.targetColumn === 'lat';
  showMappingModal.value = true;
}

async function submitMappingModal() {
  if (!activeTable.value || !mappingForm.templateId || !mappingForm.cmdHex || !mappingForm.fieldKey || !mappingForm.targetColumn) {
    pushToast('请完整选择源协议模板、命令码、槽位与目标字段列', 'error');
    return;
  }
  try {
    await apiRequest('/api/v1/mappings', {
      method: 'POST',
      body: {
        templateId: mappingForm.templateId,
        cmdHex: mappingForm.cmdHex.replace(/^0x/i, ''),
        fieldKey: mappingForm.fieldKey,
        targetTable: activeTable.value.tableName,
        targetColumn: mappingForm.targetColumn,
        syncToLedgerGps: Boolean(mappingForm.syncToLedgerGps)
      }
    });
    await loadNocodeTablesAndMappings();
    showMappingModal.value = false;
    pushToast(`已绑定映射：${mappingForm.templateId}/0x${mappingForm.cmdHex}.${mappingForm.fieldKey} → ${activeTable.value.tableName}.${mappingForm.targetColumn}`, 'success');
  } catch (err) {
    pushToast(`绑定映射失败：${err.message}`, 'error');
  }
}

async function handleDeleteMapping(mappingId) {
  if (!canEditNocodeConfig.value) return;
  try {
    await apiRequest(`/api/v1/mappings/${encodeURIComponent(mappingId)}`, { method: 'DELETE' });
    await loadNocodeTablesAndMappings();
    pushToast('已解除字段映射', 'info');
  } catch (err) {
    pushToast(`解除映射失败：${err.message}`, 'error');
  }
}

async function handleCreateTable() {
  const cleanName = newTableForm.tableName.trim().toLowerCase();
  if (!/^[a-z][a-z0-9_]{1,47}$/.test(cleanName)) {
    pushToast('内部英文表名须以小写字母开头，仅含小写字母、数字与下划线 (2~48位)', 'error');
    return;
  }
  if (!newTableForm.displayName.trim()) {
    pushToast('请填写数据表中文名称', 'error');
    return;
  }
  creatingTable.value = true;
  try {
    const payload = {
      tableName: cleanName,
      displayName: newTableForm.displayName.trim(),
      storagePolicy: {
        mode: 'periodic',
        periodicIntervalSec: 15,
        intervalSec: 15,
        onChangeEnabled: true,
        deltaThreshold: 0.05,
        defaultDeltaThreshold: 0.05,
        onAlarmImmediate: true,
        alarmImmediate: true,
        retentionDays: 180,
        offlineWalBackfill: true,
        walEnabled: true
      }
    };
    await apiRequest('/api/v1/nocode/tables', { method: 'POST', body: payload });
    await loadNocodeTablesAndMappings();
    activeTableName.value = cleanName;
    newTableForm.tableName = '';
    newTableForm.displayName = '';
    showCreateTableModal.value = false;
    pushToast(`已创建数据表「${payload.displayName}」`, 'success');
  } catch (err) {
    pushToast(`创建失败：${err.message}`, 'error');
  } finally {
    creatingTable.value = false;
  }
}

async function submitColumnModal() {
  if (!activeTable.value) return;
  if (!colModalForm.displayName.trim()) {
    pushToast('请填写字段显示名称', 'error');
    return;
  }

  if (isEditingColumn.value) {
    try {
      await apiRequest(
        `/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/columns/${encodeURIComponent(colModalForm.colKey)}`,
        {
          method: 'PATCH',
          body: {
            displayName: colModalForm.displayName.trim(),
            unit: colModalForm.unit.trim()
          }
        }
      );
      await loadNocodeTablesAndMappings();
      showColumnModal.value = false;
      pushToast('字段信息已更新', 'success');
    } catch (err) {
      pushToast(`更新失败：${err.message}`, 'error');
    }
    return;
  }

  const colKey = colModalForm.colKey.trim().toLowerCase();
  if (!/^[a-z][a-z0-9_]{1,47}$/.test(colKey)) {
    pushToast('内部英文标识须以小写字母开头，仅含小写字母、数字与下划线', 'error');
    return;
  }
  try {
    if (colModalForm.templateId && (!colModalForm.cmdHex || !colModalForm.bindFieldKey)) {
      throw new Error('所选模板没有可映射的上报槽位，请改选模板或取消自动绑定');
    }
    await apiRequest(`/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/columns`, {
      method: 'POST',
      body: {
        colKey,
        displayName: colModalForm.displayName.trim(),
        dataType: businessTypeToBackendType(colModalForm.dataType),
        unit: colModalForm.unit.trim(),
        templateId: colModalForm.templateId || undefined,
        cmdHex: colModalForm.cmdHex || undefined,
        bindFieldKey: colModalForm.bindFieldKey || undefined,
        syncToLedgerGps: colKey === 'lon' || colKey === 'lat'
      }
    });
    await loadNocodeTablesAndMappings();
    showColumnModal.value = false;
    pushToast(`已新增字段「${colModalForm.displayName}」`, 'success');
  } catch (err) {
    pushToast(`新增失败：${err.message}`, 'error');
  }
}

async function saveStoragePolicy() {
  if (!activeTable.value) return;
  try {
    const sp = policyDraft.value;
    const dualCompatPolicy = {
      ...sp,
      mode: sp.mode,
      periodicIntervalSec: Number(sp.periodicIntervalSec ?? 15),
      intervalSec: Number(sp.periodicIntervalSec ?? 15),
      onChangeEnabled: Boolean(sp.onChangeEnabled),
      deltaThreshold: Number(sp.deltaThreshold ?? 0.05),
      defaultDeltaThreshold: Number(sp.deltaThreshold ?? 0.05),
      onAlarmImmediate: Boolean(sp.onAlarmImmediate),
      alarmImmediate: Boolean(sp.onAlarmImmediate),
      retentionDays: Number(sp.retentionDays ?? 180),
      offlineWalBackfill: Boolean(sp.offlineWalBackfill),
      walEnabled: Boolean(sp.offlineWalBackfill)
    };
    await apiRequest(`/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/policy`, {
      method: 'PUT',
      body: dualCompatPolicy
    });
    await loadNocodeTablesAndMappings();
    showPolicyModal.value = false;
    pushToast('自动保存与变化补存规则已更新', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

watch(
  () => store.authUser?.account,
  (acc) => {
    if (acc) {
      queryPage.value = 1;
      terminalPage.value = 1;
      executeNoCodeQuery();
    }
  }
);

onMounted(() => {
  applyTimeRangePreset();
  executeNoCodeQuery();
});
</script>

<style scoped>
.comm-block { grid-column: 1 / -1; background: var(--bg-subtle); padding: 12px; font-size: 12px; line-height: 1.6; }
.comm-block p { margin: 8px 0; color: var(--text-secondary); }
.comm-inputs { display: grid; grid-template-columns: repeat(auto-fit,minmax(128px,1fr)); gap: 8px; }
.pending-line { display: flex; align-items: center; justify-content: space-between; gap: 8px; margin: 6px 0; }
.data-ledger-page {
  display: flex;
  flex-direction: column;
  gap: 18px;
  min-width: 0;
  max-width: 100%;
}

.subnav-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  min-width: 0;
  max-width: 100%;
}

.readonly-banner {
  padding: 10px 16px;
  border-radius: var(--radius-sm);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  color: var(--text-secondary);
  font-size: 13px;
}

.query-error-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 16px;
  border-radius: var(--radius-sm);
  background: var(--red-bg);
  border: 1px solid var(--red-border);
  color: var(--red-text);
  font-size: 13.5px;
  font-weight: 500;
}

.filter-card {
  padding: 18px 22px;
}

.query-filters-row {
  display: grid;
  grid-template-columns: 1.45fr 0.95fr 1.05fr 1.25fr 0.95fr auto;
  gap: 14px;
  align-items: end;
}

.table-picker-select {
  min-width: 205px;
}

.query-action-btns {
  display: flex;
  gap: 10px;
}

.summary-3-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 18px;
}

.stat-summary-card {
  padding: 18px 22px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.sum-top-inline {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}

.sum-label {
  font-size: 13.5px;
  font-weight: 600;
  color: var(--text-secondary);
}

.sum-metric-select {
  width: auto;
  min-width: 145px;
  padding: 4px 10px;
  font-size: 12.5px;
}

.sum-val {
  font-size: 28px;
  font-weight: 700;
  color: var(--text-primary);
  line-height: 1.2;
}

.sum-val small {
  font-size: 13.5px;
  font-weight: 500;
  color: var(--text-muted);
}

.text-primary { color: var(--primary); }
.text-muted { color: var(--text-muted); }

.range-sep {
  font-weight: 400;
  color: #94a3b8;
  margin: 0 2px;
}

.sum-note {
  font-size: 12.5px;
  color: var(--text-muted);
}

.cell-bold {
  font-weight: 600;
  color: var(--text-primary);
}

.cell-sub {
  font-size: 12px;
  color: var(--text-muted);
}

.empty-msg {
  text-align: center;
  padding: 32px !important;
  color: var(--text-muted);
}

.pagination-row {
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

.entity-switch-bar {
  display: inline-flex;
  background: var(--bg-muted);
  padding: 4px;
  border-radius: 9px;
  gap: 4px;
  flex-wrap: wrap;
}

.pill-btn {
  border: none;
  background: transparent;
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 13.5px;
  font-weight: 500;
  padding: 6px 14px;
  border-radius: 6px;
  cursor: pointer;
}

.pill-btn.active {
  background: #ffffff;
  color: var(--primary);
  font-weight: 600;
  box-shadow: 0 1px 2px rgba(15, 23, 42, 0.06);
}

.ledger-toolbar-right {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.row-actions-right {
  display: inline-flex;
  justify-content: flex-end;
  gap: 6px;
}

.schema-two-col {
  display: grid;
  grid-template-columns: 300px 1fr;
  gap: 18px;
  align-items: start;
}

.sidebar-top-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 14px;
}

.table-items-stack {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.table-select-card {
  width: 100%;
  text-align: left;
  font-family: inherit;
  padding: 12px 14px;
  border-radius: 9px;
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  cursor: pointer;
  transition: all 0.14s ease;
}

.table-select-card:hover {
  border-color: #93c5fd;
}

.table-select-card.active {
  background: var(--primary-soft);
  border-color: var(--primary);
}

.t-card-title {
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
}

.t-card-meta {
  margin-top: 4px;
  font-size: 12px;
  color: var(--text-muted);
  display: flex;
  gap: 6px;
}

.detail-head-actions {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}

.storage-rule-banner {
  padding: 14px 18px;
  border-radius: var(--radius-sm);
  background: var(--primary-soft);
  border: 1px solid var(--primary-border);
  margin-bottom: 18px;
}

.rule-title {
  font-size: 13px;
  font-weight: 700;
  color: var(--primary);
  margin-bottom: 4px;
}

.rule-desc {
  font-size: 13.5px;
  color: var(--text-primary);
  line-height: 1.6;
}

.mapping-chips-wrap {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.mapping-chip {
  display: inline-flex;
  align-items: center;
  gap: 5px;
}

.chip-del-btn {
  border: none;
  background: transparent;
  color: var(--green-text);
  cursor: pointer;
  font-size: 11px;
  padding: 0 2px;
}

.checkbox-row {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  font-size: 13.5px;
  color: var(--text-primary);
  cursor: pointer;
}

.checkbox-row input {
  margin-top: 3px;
}

.field-immutable-hint {
  font-size: 11.5px;
  color: var(--amber-text);
  margin-top: 2px;
}

.policy-modal-fields {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

@media (max-width: 1150px) {
  .query-filters-row { grid-template-columns: repeat(2, 1fr); }
  .summary-3-grid { grid-template-columns: 1fr; }
  .schema-two-col { grid-template-columns: 1fr; }
}

@media (max-width: 640px) {
  .query-filters-row { grid-template-columns: 1fr; }
  .table-picker-select { min-width: 0; }
}
</style>
