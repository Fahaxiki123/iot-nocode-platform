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

    <!-- ==================== 1. 历史数据查询 (Default) ==================== -->
    <template v-if="normalizedSubTab === 'query'">
      <!-- Clean Filter Bar -->
      <section class="card filter-card">
        <div class="query-filters-row">
          <div class="form-field">
            <label>数据表</label>
            <select class="select table-picker-select" v-model="queryForm.tableName" @change="executeNoCodeQuery">
              <option v-for="t in store.nocodeTables" :key="t.tableName" :value="t.tableName">
                {{ cleanTableDisplayName(t) }}
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>所属项目</label>
            <select class="select" v-model="queryForm.projectId">
              <option value="">全部项目</option>
              <option v-for="p in visibleProjects" :key="p.id" :value="String(p.id)">
                {{ p.name }}
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>所属站点</label>
            <select class="select" v-model="queryForm.siteId">
              <option value="">全部站点</option>
              <option v-for="s in visibleSites" :key="s.id" :value="String(s.id)">
                {{ s.name }}
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>选择设备</label>
            <select class="select" v-model="queryForm.deviceAddr">
              <option value="">全部设备</option>
              <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
                {{ t.name }}（{{ t.deviceAddr }}）
              </option>
            </select>
          </div>

          <div class="form-field">
            <label>时间范围</label>
            <select class="select" v-model="queryForm.timeRange" @change="applyTimeRangePreset">
              <option value="1h">最近 1 小时</option>
              <option value="24h">最近 24 小时</option>
              <option value="7d">最近 7 天</option>
              <option value="all">全部历史记录</option>
            </select>
          </div>

          <div class="query-action-btns">
            <button type="button" class="btn btn-primary" :disabled="queryLoading" @click="executeNoCodeQuery">
              {{ queryLoading ? '查询中...' : '查询' }}
            </button>
            <button type="button" class="btn btn-success" :disabled="exportLoading" @click="exportSameCriteriaCsv">
              {{ exportLoading ? '正在导出...' : '导出 Excel (.csv)' }}
            </button>
          </div>
        </div>
      </section>

      <!-- 3 Clean Summary Stat Cards -->
      <section class="summary-3-grid">
        <div class="card stat-summary-card">
          <div class="sum-label">查询记录总数</div>
          <div class="sum-val num-tabular">{{ querySummary.count }} <small>条</small></div>
          <div class="sum-note">与导出表格条数严格一致</div>
        </div>

        <div class="card stat-summary-card">
          <div class="sum-top-inline">
            <span class="sum-label">指标平均值</span>
            <select class="select sum-metric-select" v-model="queryForm.aggField">
              <option value="pressure">出水压力 (MPa)</option>
              <option value="temperature">设备温度 (℃)</option>
              <option value="flow_rate">瞬时流量 (m³/h)</option>
              <option value="voltage">供电电压 (V)</option>
            </select>
          </div>
          <div class="sum-val text-primary num-tabular">
            {{ querySummary.avg }} <small>{{ aggUnit }}</small>
          </div>
          <div class="sum-note">当前筛选范围内的算术均值</div>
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

      <!-- One Spacious Results Table -->
      <section class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">历史监测数据明细</h2>
            <div class="card-subtitle">按采集时间展示各项记录，点击上方「导出 Excel (.csv)」可下载相同筛选条件的表格文件</div>
          </div>
          <select class="select" style="width: auto; min-width: 155px" v-model="queryForm.sortDir" @change="executeNoCodeQuery">
            <option value="DESC">最新记录优先</option>
            <option value="ASC">最早记录优先</option>
          </select>
        </div>

        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>记录时间</th>
                <th>设备名称</th>
                <th>所属站点</th>
                <th>设备温度 (℃)</th>
                <th>出水压力 (MPa)</th>
                <th>瞬时流量 (m³/h)</th>
                <th>水泵状态</th>
                <th v-for="dc in extraDynamicQueryCols" :key="dc.colKey">
                  {{ dc.displayName }}<span v-if="dc.unit"> ({{ dc.unit }})</span>
                </th>
                <th>保存方式</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(row, idx) in pagedQueryRows" :key="idx">
                <td class="num-tabular">{{ formatDateTime(row.recordedAt) }}</td>
                <td>
                  <div class="cell-bold">{{ row.terminalName }}</div>
                  <div class="cell-sub code-text">{{ row.deviceAddr }}</div>
                </td>
                <td>{{ row.siteName }}</td>
                <td class="num-tabular">{{ row.temperature }}</td>
                <td class="num-tabular"><strong>{{ row.pressure }}</strong></td>
                <td class="num-tabular">{{ row.flow_rate }}</td>
                <td>
                  <span class="badge" :class="row.pump_running ? 'badge-online' : 'badge-offline'">
                    {{ row.pump_running ? '运行中' : '已停机' }}
                  </span>
                </td>
                <td v-for="dc in extraDynamicQueryCols" :key="dc.colKey" class="num-tabular">
                  {{ row.dynamicVals?.[dc.colKey] ?? '-' }}
                </td>
                <td>
                  <span class="badge" :class="String(row.triggerReason).includes('alarm') ? 'badge-alarm' : 'badge-info'">
                    {{ friendlyTriggerReason(row.triggerReason) }}
                  </span>
                </td>
              </tr>
              <tr v-if="pagedQueryRows.length === 0">
                <td :colspan="8 + extraDynamicQueryCols.length" class="empty-msg">
                  当前筛选条件下暂无历史记录
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <div v-if="queryTotalPages > 1" class="pagination-row">
          <span>第 {{ queryPage }} / {{ queryTotalPages }} 页（共 {{ queryRows.length }} 条）</span>
          <div class="page-btns">
            <button type="button" class="btn btn-sm" :disabled="queryPage <= 1" @click="queryPage--">上一页</button>
            <button type="button" class="btn btn-sm" :disabled="queryPage >= queryTotalPages" @click="queryPage++">下一页</button>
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
            <button type="button" class="btn btn-primary" @click="openLedgerCreateModal">
              + {{ createButtonLabel }}
            </button>
          </div>
        </div>

        <!-- 2A. 设备台账 (terminals) -->
        <div v-if="store.ledgerEntityTab === 'terminals'">
          <div class="table-wrap">
            <table class="data-table">
              <thead>
                <tr>
                  <th>设备名称</th>
                  <th>设备编号</th>
                  <th>所属站点</th>
                  <th>运行状态</th>
                  <th>地理坐标（经度, 纬度）</th>
                  <th>位置校准方式</th>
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
                    <span class="badge" :class="t.onlineStatus !== 'online' ? 'badge-offline' : t.alarmActive ? 'badge-alarm' : 'badge-online'">
                      {{ t.onlineStatus !== 'online' ? '离线' : t.alarmActive ? '告警' : '正常' }}
                    </span>
                  </td>
                  <td class="num-tabular">{{ t.lon?.toFixed(5) }}°, {{ t.lat?.toFixed(5) }}°</td>
                  <td>
                    <span class="badge" :class="t.manualCoordOverride ? 'badge-warn' : 'badge-online'">
                      {{ t.manualCoordOverride ? '人工锁定坐标' : '设备自动定位' }}
                    </span>
                  </td>
                  <td class="num-tabular text-muted">{{ formatDateTime(t.lastSeenAt) }}</td>
                  <td style="text-align: right">
                    <div class="row-actions-right">
                      <button type="button" class="btn btn-xs" @click="openTerminalEditModal(t)">编辑 / 校准位置</button>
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

        <!-- 2B. 站点列表 (sites) -->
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
                    {{ s.siteGroup === 'SITE_GROUP_B' ? '二区站点' : '一区站点' }}
                  </span>
                </td>
                <td class="num-tabular">{{ countTerminalsForSite(s.id) }} 台</td>
                <td>{{ s.address }}</td>
                <td>{{ s.contactPerson }}</td>
                <td style="text-align: right">
                  <div class="row-actions-right">
                    <button type="button" class="btn btn-xs" @click="openSiteEditModal(s)">编辑</button>
                    <button type="button" class="btn btn-xs btn-danger" @click="deleteEntity('sites', s.id)">删除</button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- 2C. 项目管理 (projects) -->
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
                    <button type="button" class="btn btn-xs" @click="openProjectEditModal(p)">编辑</button>
                    <button type="button" class="btn btn-xs btn-danger" @click="deleteEntity('projects', p.id)">删除</button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>

        <!-- 2D. 检修记录 (maintenance_records) -->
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
                  <button type="button" class="btn btn-xs btn-danger" @click="deleteEntity('maintenance_records', r.id)">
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

    <!-- ==================== 3. 表结构与存储策略 ==================== -->
    <template v-else>
      <div class="schema-two-col">
        <!-- Left: Clean Table List -->
        <aside class="card table-list-sidebar">
          <div class="sidebar-top-head">
            <h2 class="card-title">数据表清单</h2>
            <button type="button" class="btn btn-sm btn-primary" @click="showCreateTableModal = true">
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
                <span>· 每 {{ tbl.storagePolicy?.periodicIntervalSec || 15 }} 秒保存</span>
              </div>
            </button>
          </div>
        </aside>

        <!-- Right: Selected Table Columns, Protocol Field Bindings & Plain-Chinese Storage Rule -->
        <section v-if="activeTable" class="card table-detail-main">
          <div class="card-header">
            <div>
              <h2 class="card-title">
                <span>{{ cleanTableDisplayName(activeTable) }}</span>
                <span class="badge" :class="activeTable.isSystem ? 'badge-info' : 'badge-online'">
                  {{ activeTable.isSystem ? '核心数据表' : '自定义业务表' }}
                </span>
              </h2>
              <div class="card-subtitle">可随时新增或修改监测数据字段，调整过程不影响现场设备正常上报</div>
            </div>

            <div class="detail-head-actions">
              <button type="button" class="btn btn-sm" @click="openPolicyModal">修改存储规则</button>
              <button type="button" class="btn btn-primary btn-sm" @click="openAddColumnModal">+ 新增字段</button>
            </div>
          </div>

          <!-- Plain-Chinese Storage Rule Banner -->
          <div class="storage-rule-banner">
            <div class="rule-title">当前自动保存规则</div>
            <div class="rule-desc">
              每 <strong>{{ activeTable.storagePolicy?.periodicIntervalSec || 15 }} 秒</strong>自动保存一次；
              <span v-if="activeTable.storagePolicy?.onChangeEnabled">数据大幅突变（超过 {{ activeTable.storagePolicy.deltaThreshold }}）时立即保存；</span>
              <span v-if="activeTable.storagePolicy?.onAlarmImmediate">触发告警时立即保存；</span>
              历史数据保留 <strong>{{ activeTable.storagePolicy?.retentionDays || 180 }} 天</strong>；
              <span v-if="activeTable.storagePolicy?.offlineWalBackfill">网络或数据库临时中断时自动在本地缓存并在恢复后补传。</span>
            </div>
          </div>

          <!-- Clean Columns & Bindings Table -->
          <div class="table-wrap">
            <table class="data-table">
              <thead>
                <tr>
                  <th>字段名称</th>
                  <th>内部标识</th>
                  <th>数据类型</th>
                  <th>单位</th>
                  <th>关联设备上报项</th>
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
                    <span v-if="findBindingForColumn(activeTable.tableName, col.colKey)" class="badge badge-online">
                      已关联：{{ findBindingForColumn(activeTable.tableName, col.colKey) }}
                    </span>
                    <span v-else class="text-muted">未关联（人工或扩展字段）</span>
                  </td>
                  <td style="text-align: right">
                    <button type="button" class="btn btn-xs" @click="openEditColumnModal(col)">
                      修改名称 / 单位
                    </button>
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

        <!-- 设备台账表单 -->
        <div v-if="activeLedgerModal === 'terminals'" class="form-grid">
          <div class="form-field">
            <label>设备名称</label>
            <input class="input" v-model="terminalForm.name" placeholder="例如：太湖取水#9号泵" />
          </div>
          <div class="form-field">
            <label>设备编号</label>
            <input class="input code-text" v-model="terminalForm.deviceAddr" placeholder="例如：0x0109" />
          </div>
          <div class="form-field">
            <label>所属站点</label>
            <select class="select" v-model.number="terminalForm.siteId">
              <option v-for="s in visibleSites" :key="s.id" :value="s.id">{{ s.name }}</option>
            </select>
          </div>
          <div class="form-field">
            <label>通讯协议类型</label>
            <select class="select" v-model="terminalForm.protocolVersion">
              <option value="14+4N">新版标准协议（带回执确认）</option>
              <option value="10+4N">老设备兼容协议</option>
            </select>
          </div>
          <div class="form-field">
            <label>经度坐标</label>
            <input class="input num-tabular" type="number" step="0.000001" v-model.number="terminalForm.lon" />
          </div>
          <div class="form-field">
            <label>纬度坐标</label>
            <input class="input num-tabular" type="number" step="0.000001" v-model.number="terminalForm.lat" />
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label class="checkbox-row">
              <input type="checkbox" v-model="terminalForm.manualCoordOverride" />
              <span>锁定以上人工校准坐标（勾选后不再被设备自动上报位置覆盖，适合地下井室等弱信号场景）</span>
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
            <select class="select" v-model="siteForm.siteGroup">
              <option value="SITE_GROUP_A">一区站点（浙北片区）</option>
              <option value="SITE_GROUP_B">二区站点（皖南片区）</option>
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
            <label>内部英文表名（小写字母与下划线，例如 water_quality_log）</label>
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

    <!-- ==================== MODAL 3: 新增 / 修改字段弹窗 ==================== -->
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
            <select class="select" v-model="colModalForm.dataType">
              <option value="数值">小数 / 数值</option>
              <option value="文本">文字说明</option>
              <option value="开关">开关状态（是/否）</option>
              <option value="时间">日期时间</option>
              <option value="经纬度">地理经纬度</option>
            </select>
          </div>
          <div class="form-field">
            <label>计量单位（选填）</label>
            <input class="input" v-model="colModalForm.unit" placeholder="例如：mg/L、℃、MPa" />
          </div>
          <div v-if="!isEditingColumn" class="form-field" style="grid-column: 1 / -1">
            <label>自动关联设备上报数据项（选填）</label>
            <select class="select" v-model="colModalForm.bindFieldKey">
              <option value="">不关联（仅作为扩展或人工录入字段）</option>
              <option v-for="f in availableProtocolFields" :key="f.fieldKey" :value="f.fieldKey">
                关联设备上报项：{{ f.label }} ({{ f.fieldKey }})
              </option>
            </select>
          </div>
        </div>
        <div class="modal-footer">
          <button type="button" class="btn" @click="showColumnModal = false">取消</button>
          <button type="button" class="btn btn-primary" @click="submitColumnModal">保存字段</button>
        </div>
      </div>
    </div>

    <!-- ==================== MODAL 4: 存储规则设置弹窗 ==================== -->
    <div v-if="showPolicyModal && activeTable" class="modal-backdrop" @click.self="showPolicyModal = false">
      <div class="modal-card">
        <div class="modal-header">
          <h3>调整数据保存规则 · {{ cleanTableDisplayName(activeTable) }}</h3>
          <button type="button" class="btn btn-xs" @click="showPolicyModal = false">✕</button>
        </div>

        <div class="policy-modal-fields">
          <div class="form-field">
            <label>定时保存间隔（秒）— 推荐 10 ~ 15 秒</label>
            <input
              type="number"
              min="1"
              max="3600"
              class="input num-tabular"
              v-model.number="activeTable.storagePolicy.periodicIntervalSec"
            />
          </div>

          <label class="checkbox-row">
            <input type="checkbox" v-model="activeTable.storagePolicy.onChangeEnabled" />
            <span>数据大幅波动时立即保存（不等待定时周期）</span>
          </label>

          <div v-if="activeTable.storagePolicy.onChangeEnabled" class="form-field">
            <label>触发立即保存的最小波动幅度</label>
            <input
              type="number"
              step="0.01"
              class="input num-tabular"
              v-model.number="activeTable.storagePolicy.deltaThreshold"
            />
          </div>

          <label class="checkbox-row">
            <input type="checkbox" v-model="activeTable.storagePolicy.onAlarmImmediate" />
            <span>设备触发超限告警时立即保存现场记录</span>
          </label>

          <div class="form-field">
            <label>历史数据保留天数</label>
            <input
              type="number"
              min="7"
              max="3650"
              class="input num-tabular"
              v-model.number="activeTable.storagePolicy.retentionDays"
            />
          </div>

          <label class="checkbox-row">
            <input type="checkbox" v-model="activeTable.storagePolicy.offlineWalBackfill" />
            <span>启用断网本地缓存（数据库临时中断时缓存数据，恢复后自动补传）</span>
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
  store,
  normalizeAddr,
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

function cleanTableDisplayName(tbl) {
  return String(tbl?.displayName || tbl?.tableName || '')
    .replace(/\s*\(PG16[^)]*\)/gi, '')
    .replace(/\s*\(无代码自建\)/g, '')
    .trim();
}

/* ==================== 1. 历史数据查询与导出 ==================== */
const queryForm = reactive({
  tableName: 'telemetry_records',
  projectId: '',
  siteId: '',
  deviceAddr: '',
  timeRange: '24h',
  startTime: '',
  endTime: '',
  aggField: 'pressure',
  sortDir: 'DESC',
  limit: 120
});

const queryLoading = ref(false);
const exportLoading = ref(false);
const queryRows = ref([]);
const queryPage = ref(1);
const QUERY_PAGE_SIZE = 12;

const querySummary = reactive({
  count: 0,
  avg: '-',
  max: '-',
  min: '-'
});

const aggUnit = computed(() => {
  const units = { pressure: 'MPa', temperature: '℃', flow_rate: 'm³/h', voltage: 'V' };
  return units[queryForm.aggField] || '';
});

const BUILTIN_BASE_KEYS = new Set([
  'temperature',
  'pressure',
  'flow_rate',
  'voltage',
  'pump_running',
  'alarm_code',
  'lon',
  'lat'
]);

const extraDynamicQueryCols = computed(() => {
  const tbl = store.nocodeTables.find((t) => t.tableName === queryForm.tableName);
  if (!tbl || !Array.isArray(tbl.columns)) return [];
  return tbl.columns.filter((c) => !BUILTIN_BASE_KEYS.has(c.colKey));
});

const queryTotalPages = computed(() => Math.max(1, Math.ceil(queryRows.value.length / QUERY_PAGE_SIZE)));
const pagedQueryRows = computed(() => {
  const start = (queryPage.value - 1) * QUERY_PAGE_SIZE;
  return queryRows.value.slice(start, start + QUERY_PAGE_SIZE);
});

function friendlyTriggerReason(raw) {
  const s = String(raw || '').toLowerCase();
  if (s.includes('alarm')) return '告警立即保存';
  if (s.includes('delta') || s.includes('change')) return '波动突变保存';
  if (s.includes('wire') || s.includes('realtime')) return '实时上报保存';
  return '定时自动保存';
}

function applyTimeRangePreset() {
  const now = Date.now();
  queryForm.endTime = new Date(now).toISOString();
  if (queryForm.timeRange === '1h') queryForm.startTime = new Date(now - 3600 * 1000).toISOString();
  else if (queryForm.timeRange === '24h') queryForm.startTime = new Date(now - 24 * 3600 * 1000).toISOString();
  else if (queryForm.timeRange === '7d') queryForm.startTime = new Date(now - 7 * 24 * 3600 * 1000).toISOString();
  else queryForm.startTime = '';
}

function buildSameCriteriaPayload() {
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
    sortDir: queryForm.sortDir,
    limit: queryForm.limit
  };
}

function buildLocalFallbackQueryRows() {
  let list = visibleTerminals.value.slice();
  if (queryForm.projectId) list = list.filter((t) => String(t.projectId) === String(queryForm.projectId));
  if (queryForm.siteId) list = list.filter((t) => String(t.siteId) === String(queryForm.siteId));
  if (queryForm.deviceAddr) list = list.filter((t) => t.deviceAddr === queryForm.deviceAddr);

  const rows = [];
  for (const t of list) {
    const siteName = findSiteName(t.siteId);
    for (let k = 0; k < 2; k++) {
      const ts = new Date(new Date(t.lastSeenAt || Date.now()).getTime() - k * 15000).toISOString();
      rows.push({
        recordedAt: ts,
        deviceAddr: t.deviceAddr,
        terminalName: t.name,
        siteName,
        temperature: Number((Number(t.latestMetrics?.temperature ?? 24) - k * 0.1).toFixed(2)),
        pressure: Number((Number(t.latestMetrics?.pressure ?? 0.42) - k * 0.004).toFixed(3)),
        flow_rate: Number((Number(t.latestMetrics?.flow_rate ?? 100) - k * 1.2).toFixed(1)),
        voltage: Number(t.latestMetrics?.voltage ?? 24.0),
        pump_running: Number(t.latestMetrics?.pump_running ?? 1),
        lon: t.lon,
        lat: t.lat,
        dynamicVals: {},
        triggerReason: t.alarmActive && k === 0 ? 'on_alarm' : 'periodic_15s'
      });
    }
  }
  rows.sort((a, b) =>
    queryForm.sortDir === 'ASC'
      ? a.recordedAt.localeCompare(b.recordedAt)
      : b.recordedAt.localeCompare(a.recordedAt)
  );
  return rows;
}

function recomputeSummary(rows, serverSummary = null) {
  const field = queryForm.aggField;
  const metricEntry = serverSummary?.metrics?.[field];
  const nums = rows
    .map((r) => Number(r[field] ?? r.dynamicVals?.[field]))
    .filter((n) => Number.isFinite(n));
  querySummary.count = serverSummary?.count ?? rows.length;
  if (metricEntry && metricEntry.count > 0 && metricEntry.avg !== null && metricEntry.avg !== undefined) {
    querySummary.avg = Number(metricEntry.avg).toFixed(2);
    querySummary.max = Number(metricEntry.max).toFixed(2);
    querySummary.min = Number(metricEntry.min).toFixed(2);
    return;
  }
  if (nums.length === 0) {
    querySummary.avg = '-';
    querySummary.max = '-';
    querySummary.min = '-';
    return;
  }
  const sum = nums.reduce((a, b) => a + b, 0);
  querySummary.avg = (sum / nums.length).toFixed(2);
  querySummary.max = Math.max(...nums).toFixed(2);
  querySummary.min = Math.min(...nums).toFixed(2);
}

async function executeNoCodeQuery() {
  queryLoading.value = true;
  queryPage.value = 1;
  try {
    const criteria = buildSameCriteriaPayload();
    if (store.apiConnected) {
      const res = await apiRequest('/api/v1/query/execute', {
        method: 'POST',
        body: criteria
      });
      const rawRows = Array.isArray(res) ? res : res?.rows || res?.items || res?.data || [];
      if (rawRows.length > 0) {
        queryRows.value = rawRows.map((r) => {
          const rawAddr = r.deviceAddr ?? r.device_addr;
          const normAddr = rawAddr ? normalizeAddr(rawAddr) : '';
          const term = normAddr ? store.terminals.find((t) => t.deviceAddr === normAddr) : null;
          const dyn = {};
          for (const dc of extraDynamicQueryCols.value) {
            dyn[dc.colKey] = r[dc.colKey] ?? r.metrics?.[dc.colKey] ?? '-';
          }
          return {
            recordedAt: r.recordedAt || r.recorded_at || r.timestamp || new Date().toISOString(),
            deviceAddr: normAddr || term?.deviceAddr || '-',
            terminalName: r.terminalName || r.terminal_name || term?.name || '-',
            siteName: r.siteName || r.site_name || findSiteName(r.siteId ?? r.site_id ?? term?.siteId),
            temperature: r.temperature ?? r.metrics?.temperature ?? '-',
            pressure: r.pressure ?? r.metrics?.pressure ?? '-',
            flow_rate: r.flow_rate ?? r.flowRate ?? r.metrics?.flow_rate ?? '-',
            voltage: r.voltage ?? r.metrics?.voltage ?? 24.0,
            pump_running: r.pump_running ?? r.pumpRunning ?? 1,
            lon: r.lon ?? term?.lon ?? '-',
            lat: r.lat ?? term?.lat ?? '-',
            dynamicVals: dyn,
            triggerReason: r.triggerReason || r.trigger_reason || 'periodic_15s'
          };
        });
        recomputeSummary(queryRows.value, res?.summary || res?.aggregations || null);
        return;
      }
      if (Array.isArray(rawRows) && rawRows.length === 0) {
        queryRows.value = [];
        recomputeSummary([], res?.summary || res?.aggregations || { count: 0 });
        return;
      }
    }
    queryRows.value = buildLocalFallbackQueryRows();
    recomputeSummary(queryRows.value);
  } catch {
    queryRows.value = buildLocalFallbackQueryRows();
    recomputeSummary(queryRows.value);
  } finally {
    queryLoading.value = false;
  }
}

async function exportSameCriteriaCsv() {
  exportLoading.value = true;
  try {
    const criteria = buildSameCriteriaPayload();
    let blob = null;
    if (store.apiConnected) {
      blob = await apiRequest('/api/v1/query/export', {
        method: 'POST',
        body: criteria,
        expectBlob: true
      }).catch(() => null);
    }

    if (!blob) {
      if (queryRows.value.length === 0) {
        queryRows.value = buildLocalFallbackQueryRows();
        recomputeSummary(queryRows.value);
      }
      const headers = [
        '记录时间',
        '设备编号',
        '设备名称',
        '所属站点',
        '设备温度(℃)',
        '出水压力(MPa)',
        '瞬时流量(m3/h)',
        '水泵状态',
        '经度',
        '纬度',
        '保存方式'
      ];
      const lines = [headers.join(',')];
      for (const r of queryRows.value) {
        lines.push(
          [
            formatDateTime(r.recordedAt),
            r.deviceAddr,
            `"${String(r.terminalName).replace(/"/g, '""')}"`,
            `"${String(r.siteName).replace(/"/g, '""')}"`,
            r.temperature,
            r.pressure,
            r.flow_rate,
            r.pump_running ? '运行中' : '已停机',
            r.lon,
            r.lat,
            friendlyTriggerReason(r.triggerReason)
          ].join(',')
        );
      }
      blob = new Blob(['\uFEFF' + lines.join('\r\n')], { type: 'text/csv;charset=utf-8;' });
    }

    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-');
    a.href = url;
    a.download = `历史监测数据_${stamp}.csv`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
    pushToast(`已导出 ${querySummary.count} 条记录，可直接用 Excel 打开`, 'success');
  } finally {
    exportLoading.value = false;
  }
}

/* ==================== 2. 项目与设备台账 (Modal CRUD) ==================== */
const activeLedgerModal = ref('');
const ledgerKeyword = ref('');
const terminalPage = ref(1);
const TERMINAL_PAGE_SIZE = 10;

const projectForm = reactive({ id: null, code: '', name: '', region: '', ownerOrg: '', remark: '' });
const siteForm = reactive({ id: null, projectId: 1, code: '', name: '', siteGroup: 'SITE_GROUP_A', address: '', contactPerson: '' });
const terminalForm = reactive({
  id: null,
  deviceAddr: '',
  name: '',
  siteId: 101,
  protocolVersion: '14+4N',
  lon: 120.1551,
  lat: 30.2741,
  manualCoordOverride: false
});
const maintForm = reactive({
  deviceAddr: visibleTerminals.value[0]?.deviceAddr || '0x0101',
  maintainer: '张工',
  recordType: '日常巡检',
  summary: ''
});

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
    Object.assign(terminalForm, {
      id: null,
      deviceAddr: '',
      name: '',
      siteId: visibleSites.value[0]?.id || 101,
      protocolVersion: '14+4N',
      lon: 120.1551,
      lat: 30.2741,
      manualCoordOverride: false
    });
  } else if (tab === 'sites') {
    Object.assign(siteForm, {
      id: null,
      projectId: visibleProjects.value[0]?.id || 1,
      code: '',
      name: '',
      siteGroup: visibleSites.value[0]?.siteGroup || 'SITE_GROUP_A',
      address: '',
      contactPerson: ''
    });
  } else if (tab === 'projects') {
    Object.assign(projectForm, { id: null, code: '', name: '', region: '', ownerOrg: '', remark: '' });
  } else {
    Object.assign(maintForm, {
      deviceAddr: visibleTerminals.value[0]?.deviceAddr || '0x0101',
      maintainer: '张工',
      recordType: '日常巡检',
      summary: ''
    });
  }
  activeLedgerModal.value = tab;
}

function openTerminalEditModal(t) {
  Object.assign(terminalForm, {
    id: t.id,
    deviceAddr: t.deviceAddr,
    name: t.name,
    siteId: t.siteId,
    protocolVersion: t.protocolVersion,
    lon: t.lon,
    lat: t.lat,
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
    if (store.apiConnected) {
      if (projectForm.id) {
        await apiRequest(`/api/v1/ledgers/projects/${projectForm.id}`, { method: 'PUT', body: projectForm });
      } else {
        await apiRequest('/api/v1/ledgers/projects', { method: 'POST', body: projectForm });
      }
      await refreshAllData();
    } else {
      if (projectForm.id) {
        const idx = store.projects.findIndex((p) => p.id === projectForm.id);
        if (idx >= 0) store.projects.splice(idx, 1, { ...projectForm });
      } else {
        store.projects.push({ ...projectForm, id: Date.now() % 10000 });
      }
    }
    activeLedgerModal.value = '';
    pushToast('项目信息已保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

async function saveSite() {
  if (!siteForm.name.trim()) {
    pushToast('请填写站点名称', 'error');
    return;
  }
  try {
    if (store.apiConnected) {
      if (siteForm.id) {
        await apiRequest(`/api/v1/ledgers/sites/${siteForm.id}`, { method: 'PUT', body: siteForm });
      } else {
        await apiRequest('/api/v1/ledgers/sites', { method: 'POST', body: siteForm });
      }
      await refreshAllData();
    } else {
      if (siteForm.id) {
        const idx = store.sites.findIndex((s) => s.id === siteForm.id);
        if (idx >= 0) store.sites.splice(idx, 1, { ...siteForm });
      } else {
        store.sites.push({ ...siteForm, id: Date.now() % 10000 });
      }
    }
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
  const siteObj = store.sites.find((s) => Number(s.id) === Number(terminalForm.siteId)) || visibleSites.value[0];
  const payload = {
    ...terminalForm,
    projectId: siteObj?.projectId ?? 1,
    siteGroup: siteObj?.siteGroup ?? 'SITE_GROUP_A'
  };
  try {
    if (store.apiConnected) {
      if (terminalForm.id) {
        await apiRequest(`/api/v1/ledgers/terminals/${encodeURIComponent(terminalForm.id)}`, {
          method: 'PUT',
          body: payload
        });
      } else {
        await apiRequest('/api/v1/ledgers/terminals', { method: 'POST', body: payload });
      }
      await refreshAllData();
    } else {
      const existing = store.terminals.find(
        (t) => t.id === terminalForm.id || t.deviceAddr === normalizeAddr(terminalForm.deviceAddr)
      );
      if (existing) {
        Object.assign(existing, {
          name: terminalForm.name,
          siteId: terminalForm.siteId,
          siteGroup: payload.siteGroup,
          protocolVersion: terminalForm.protocolVersion,
          lon: Number(terminalForm.lon),
          lat: Number(terminalForm.lat),
          manualCoordOverride: terminalForm.manualCoordOverride,
          locationUpdatedAt: new Date().toISOString()
        });
      } else {
        store.terminals.unshift({
          id: Date.now() % 100000,
          deviceAddr: normalizeAddr(terminalForm.deviceAddr),
          name: terminalForm.name.trim(),
          projectId: payload.projectId,
          siteId: payload.siteId,
          siteGroup: payload.siteGroup,
          protocolVersion: terminalForm.protocolVersion,
          lon: Number(terminalForm.lon),
          lat: Number(terminalForm.lat),
          coordSystem: 'WGS84',
          manualCoordOverride: terminalForm.manualCoordOverride,
          locationUpdatedAt: new Date().toISOString(),
          onlineStatus: 'online',
          alarmActive: false,
          lastSeenAt: new Date().toISOString(),
          latestMetrics: { temperature: 24.1, pressure: 0.41, flow_rate: 105, voltage: 24.0, pump_running: 1 }
        });
      }
    }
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
  const term = visibleTerminals.value.find((t) => t.deviceAddr === maintForm.deviceAddr) || visibleTerminals.value[0];
  const payload = {
    terminalId: term?.id,
    deviceAddr: term?.deviceAddr,
    siteId: term?.siteId,
    maintainer: maintForm.maintainer.trim() || store.currentAccount,
    recordType: maintForm.recordType,
    summary: maintForm.summary.trim(),
    handledAt: new Date().toISOString()
  };
  try {
    if (store.apiConnected) {
      await apiRequest('/api/v1/ledgers/maintenance_records', { method: 'POST', body: payload });
      await loadMaintenanceRecords();
    } else {
      store.maintenanceRecords.unshift({
        id: Date.now() % 100000,
        ...payload,
        siteGroup: term?.siteGroup || 'SITE_GROUP_A'
      });
    }
    activeLedgerModal.value = '';
    pushToast('检修记录已登记保存', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

async function deleteEntity(entity, id) {
  try {
    if (store.apiConnected) {
      await apiRequest(`/api/v1/ledgers/${entity}/${encodeURIComponent(id)}`, { method: 'DELETE' });
      await refreshAllData();
    } else {
      const targetMap = {
        projects: store.projects,
        sites: store.sites,
        terminals: store.terminals,
        maintenance_records: store.maintenanceRecords
      };
      const arr = targetMap[entity];
      const idx = arr?.findIndex((x) => x.id === id);
      if (idx >= 0) arr.splice(idx, 1);
    }
    pushToast('记录已删除', 'info');
  } catch (err) {
    pushToast(`删除失败：${err.message}`, 'error');
  }
}

/* ==================== 3. 表结构与存储策略 (Modals) ==================== */
const activeTableName = ref(store.nocodeTables[0]?.tableName || 'telemetry_records');
const showCreateTableModal = ref(false);
const showColumnModal = ref(false);
const showPolicyModal = ref(false);
const isEditingColumn = ref(false);
const creatingTable = ref(false);

const newTableForm = reactive({ tableName: '', displayName: '' });
const colModalForm = reactive({
  colKey: '',
  displayName: '',
  dataType: '数值',
  unit: '',
  bindFieldKey: ''
});

const activeTable = computed(() => {
  return store.nocodeTables.find((t) => t.tableName === activeTableName.value) || store.nocodeTables[0] || null;
});

const availableProtocolFields = computed(() => {
  const tpl = store.protocols[0];
  const slots = [];
  for (const cmd of tpl?.commands || []) {
    if (cmd.direction === 'uplink') {
      for (const s of cmd.slots || []) {
        slots.push({ fieldKey: s.fieldKey, label: s.label, cmdHex: cmd.cmdHex, templateId: tpl.id });
      }
    }
  }
  return slots;
});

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

function findBindingForColumn(tableName, colKey) {
  const found = store.mappings.find((m) => m.targetTable === tableName && m.targetColumn === colKey);
  return found ? found.fieldKey : '';
}

function openAddColumnModal() {
  isEditingColumn.value = false;
  Object.assign(colModalForm, {
    colKey: '',
    displayName: '',
    dataType: '数值',
    unit: '',
    bindFieldKey: ''
  });
  showColumnModal.value = true;
}

function openEditColumnModal(col) {
  isEditingColumn.value = true;
  Object.assign(colModalForm, {
    colKey: col.colKey,
    displayName: col.displayName,
    dataType: col.dataType || '数值',
    unit: col.unit || '',
    bindFieldKey: ''
  });
  showColumnModal.value = true;
}

function openPolicyModal() {
  showPolicyModal.value = true;
}

async function handleCreateTable() {
  const cleanName = newTableForm.tableName.trim().toLowerCase();
  if (!/^[a-z][a-z0-9_]{2,40}$/.test(cleanName)) {
    pushToast('内部英文表名须以小写字母开头，仅含小写字母、数字与下划线', 'error');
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
        onChangeEnabled: true,
        deltaThreshold: 0.05,
        onAlarmImmediate: true,
        retentionDays: 180,
        offlineWalBackfill: true
      }
    };
    if (store.apiConnected) {
      await apiRequest('/api/v1/nocode/tables', { method: 'POST', body: payload });
      await loadNocodeTablesAndMappings();
    } else {
      store.nocodeTables.push({
        tableName: cleanName,
        displayName: newTableForm.displayName.trim(),
        isSystem: false,
        storagePolicy: payload.storagePolicy,
        columns: [{ colKey: 'metric_value', displayName: '默认监测值', dataType: '数值', unit: '', sortOrder: 1 }]
      });
    }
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
      if (store.apiConnected) {
        await apiRequest(
          `/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/columns/${encodeURIComponent(colModalForm.colKey)}`,
          {
            method: 'PATCH',
            body: {
              displayName: colModalForm.displayName.trim(),
              dataType: businessTypeToBackendType(colModalForm.dataType),
              unit: colModalForm.unit.trim()
            }
          }
        );
        await loadNocodeTablesAndMappings();
      } else {
        const target = activeTable.value.columns.find((c) => c.colKey === colModalForm.colKey);
        if (target) {
          target.displayName = colModalForm.displayName.trim();
          target.dataType = colModalForm.dataType;
          target.unit = colModalForm.unit.trim();
        }
      }
      showColumnModal.value = false;
      pushToast('字段信息已更新', 'success');
    } catch (err) {
      pushToast(`更新失败：${err.message}`, 'error');
    }
    return;
  }

  const colKey = colModalForm.colKey.trim().toLowerCase();
  if (!/^[a-z][a-z0-9_]{1,40}$/.test(colKey)) {
    pushToast('内部英文标识须以小写字母开头，仅含小写字母、数字与下划线', 'error');
    return;
  }
  try {
    const payload = {
      colKey,
      displayName: colModalForm.displayName.trim(),
      dataType: businessTypeToBackendType(colModalForm.dataType),
      unit: colModalForm.unit.trim(),
      bindFieldKey: colModalForm.bindFieldKey || undefined
    };
    if (store.apiConnected) {
      await apiRequest(`/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/columns`, {
        method: 'POST',
        body: payload
      });
      if (colModalForm.bindFieldKey) {
        const refField = availableProtocolFields.value.find((f) => f.fieldKey === colModalForm.bindFieldKey);
        await apiRequest('/api/v1/mappings', {
          method: 'POST',
          body: {
            templateId: refField?.templateId || 'tpl-14n-default',
            cmdHex: refField?.cmdHex || '0001',
            fieldKey: colModalForm.bindFieldKey,
            targetTable: activeTable.value.tableName,
            targetColumn: colKey,
            syncToLedgerGps: colKey === 'lon' || colKey === 'lat'
          }
        }).catch(() => {});
      }
      await loadNocodeTablesAndMappings();
    } else {
      activeTable.value.columns.push({
        colKey,
        displayName: colModalForm.displayName.trim(),
        dataType: colModalForm.dataType,
        unit: colModalForm.unit.trim(),
        sortOrder: activeTable.value.columns.length + 1
      });
      if (colModalForm.bindFieldKey) {
        store.mappings.push({
          id: Date.now(),
          templateId: 'tpl-14n-default',
          cmdHex: '0001',
          fieldKey: colModalForm.bindFieldKey,
          targetTable: activeTable.value.tableName,
          targetColumn: colKey,
          syncToLedgerGps: false
        });
      }
    }
    showColumnModal.value = false;
    pushToast(`已新增字段「${colModalForm.displayName}」`, 'success');
  } catch (err) {
    pushToast(`新增失败：${err.message}`, 'error');
  }
}

async function saveStoragePolicy() {
  if (!activeTable.value) return;
  try {
    const sp = activeTable.value.storagePolicy;
    const dualCompatPolicy = {
      ...sp,
      intervalSec: Number(sp.periodicIntervalSec ?? 15),
      defaultDeltaThreshold: Number(sp.deltaThreshold ?? 0.05),
      alarmImmediate: Boolean(sp.onAlarmImmediate),
      walEnabled: Boolean(sp.offlineWalBackfill)
    };
    if (store.apiConnected) {
      await apiRequest(`/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/policy`, {
        method: 'PUT',
        body: dualCompatPolicy
      });
    }
    showPolicyModal.value = false;
    pushToast('自动保存规则已更新', 'success');
  } catch (err) {
    pushToast(`保存失败：${err.message}`, 'error');
  }
}

watch(
  () => store.currentAccount,
  () => {
    executeNoCodeQuery();
    terminalPage.value = 1;
  }
);

watch(
  () => queryForm.aggField,
  () => {
    recomputeSummary(queryRows.value);
  }
);

onMounted(() => {
  applyTimeRangePreset();
  executeNoCodeQuery();
});
</script>

<style scoped>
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

/* 1. Query Filter Bar */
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

/* 3 Summary Cards */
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

.text-primary {
  color: var(--primary);
}

.text-muted {
  color: var(--text-muted);
}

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

/* 2. Ledgers */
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

/* 3. Schema & Storage Policy */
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
  gap: 10px;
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

.policy-modal-fields {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

@media (max-width: 1150px) {
  .query-filters-row {
    grid-template-columns: repeat(2, 1fr);
  }
  .summary-3-grid {
    grid-template-columns: 1fr;
  }
  .schema-two-col {
    grid-template-columns: 1fr;
  }
}

@media (max-width: 640px) {
  .query-filters-row {
    grid-template-columns: 1fr;
  }
  .table-picker-select {
    min-width: 0;
  }
}
</style>
