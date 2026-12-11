<template>
  <div class="nocode-workspace">
    <!-- Top Sub-Navigation Banner + Site Isolation Indicator -->
    <div class="nocode-subnav-bar panel">
      <div class="subnav-tabs">
        <button
          v-for="st in subTabs"
          :key="st.key"
          type="button"
          class="btn"
          :class="{ 'btn-primary': store.nocodeSubTab === st.key }"
          @click="store.nocodeSubTab = st.key"
        >
          <span>{{ st.icon }}</span>
          <span>{{ st.label }}</span>
        </button>
      </div>

      <div class="nocode-scope-banner">
        <span class="badge badge-purple">{{ accountMeta.roleBadge }}</span>
        <span class="scope-hint">
          统一 PostgreSQL 16 主库直连 · NocoBase 社区版零商业外部库插件 · 改字段不丢包
        </span>
      </div>
    </div>

    <!-- ==================== 1. 无代码建表与改字段 ==================== -->
    <section v-if="store.nocodeSubTab === 'schema'" class="schema-grid">
      <!-- Left: Table List + Create New Business Table -->
      <div class="panel">
        <div class="panel-header">
          <div>
            <h2 class="panel-title">业务数据表目录 (零 SQL 建表)</h2>
            <div class="panel-subtitle">调用 <code>/api/v1/nocode/tables</code> 动态创建 PG16 业务表并广播网关热重载</div>
          </div>
        </div>

        <div class="table-cards-list">
          <div
            v-for="tbl in store.nocodeTables"
            :key="tbl.tableName"
            class="tbl-card"
            :class="{ active: activeTableName === tbl.tableName }"
            @click="activeTableName = tbl.tableName"
          >
            <div class="tbl-card-top">
              <strong>{{ tbl.displayName }}</strong>
              <span class="badge" :class="tbl.isSystem ? 'badge-info' : 'badge-online'">
                {{ tbl.isSystem ? '系统分区主表' : '无代码自建表' }}
              </span>
            </div>
            <div class="tbl-card-sub mono">
              <span>表名: {{ tbl.tableName }}</span>
              <span>字段: {{ tbl.columns?.length || 0 }} 列</span>
              <span>策略: {{ tbl.storagePolicy?.periodicIntervalSec || 15 }}s 定时</span>
            </div>
          </div>
        </div>

        <div class="create-table-box">
          <h4>+ 新建无代码业务表</h4>
          <div class="form-grid">
            <div class="form-field">
              <label>表英文标识 (仅限小写字母/数字/下划线)</label>
              <input class="input mono" v-model="newTableForm.tableName" placeholder="例如: water_quality_log" />
            </div>
            <div class="form-field">
              <label>表中文业务名称</label>
              <input class="input" v-model="newTableForm.displayName" placeholder="例如: 水质在线监测明细表" />
            </div>
          </div>
          <button
            type="button"
            class="btn btn-primary"
            style="margin-top: 10px"
            :disabled="creatingTable"
            @click="handleCreateTable"
          >
            {{ creatingTable ? '建表中...' : '立即无代码建表 (无需写 SQL)' }}
          </button>
        </div>
      </div>

      <!-- Right: Columns Editor for Selected Table -->
      <div class="panel" v-if="activeTable">
        <div class="panel-header">
          <div>
            <h2 class="panel-title">
              <span>字段结构管理 · {{ activeTable.displayName }}</span>
              <span class="badge badge-offline mono">{{ activeTable.tableName }}</span>
            </h2>
            <div class="panel-subtitle">
              支持在线新增或重命名字段（数值 / 文本 / 开关 / 时间 / 经纬度）与物理单位，实时采集链路零中断
            </div>
          </div>
        </div>

        <!-- Add Column Inline Form -->
        <div class="add-col-bar">
          <div class="form-field">
            <label>字段标识 (col_key)</label>
            <input class="input mono" v-model="newColForm.colKey" placeholder="例如: dissolved_o2" />
          </div>
          <div class="form-field">
            <label>字段中文名</label>
            <input class="input" v-model="newColForm.displayName" placeholder="例如: 溶解氧浓度" />
          </div>
          <div class="form-field">
            <label>无代码字段类型</label>
            <select class="select" v-model="newColForm.dataType">
              <option value="数值">数值 (Number)</option>
              <option value="文本">文本 (Text)</option>
              <option value="开关">开关 (Boolean)</option>
              <option value="时间">时间 (Timestamptz)</option>
              <option value="经纬度">经纬度 (WGS-84 GPS)</option>
            </select>
          </div>
          <div class="form-field">
            <label>单位</label>
            <input class="input" v-model="newColForm.unit" placeholder="例如: mg/L" style="width: 90px" />
          </div>
          <div class="form-field" style="justify-content: flex-end">
            <button type="button" class="btn btn-success" @click="handleAddColumn">+ 新增字段</button>
          </div>
        </div>

        <!-- Existing Columns Table (Inline Rename & Unit Update) -->
        <div class="table-wrap" style="margin-top: 12px">
          <table class="data-table">
            <thead>
              <tr>
                <th>排序</th>
                <th>物理列名 (col_key)</th>
                <th>业务显示名称 (可在线改名)</th>
                <th>业务类型</th>
                <th>工程单位 (可修改)</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(col, idx) in activeTable.columns" :key="col.colKey">
                <td class="mono">#{{ idx + 1 }}</td>
                <td class="mono"><strong>{{ col.colKey }}</strong></td>
                <td>
                  <input class="input input-compact" v-model="col.displayName" />
                </td>
                <td>
                  <select class="select input-compact" v-model="col.dataType">
                    <option value="数值">数值</option>
                    <option value="文本">文本</option>
                    <option value="开关">开关</option>
                    <option value="时间">时间</option>
                    <option value="经纬度">经纬度</option>
                  </select>
                </td>
                <td>
                  <input class="input input-compact" v-model="col.unit" style="width: 85px" />
                </td>
                <td>
                  <button type="button" class="btn btn-xs btn-primary" @click="handleUpdateColumn(col)">
                    保存修改
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </section>

    <!-- ==================== 2. 报文字段映射与入库策略 ==================== -->
    <section v-if="store.nocodeSubTab === 'mapping'" class="schema-grid">
      <!-- Left: Protocol Field -> Table Column Binding -->
      <div class="panel">
        <div class="panel-header">
          <div>
            <h2 class="panel-title">报文字段 → 库表列无代码绑定</h2>
            <div class="panel-subtitle">
              调用 <code>/api/v1/mappings</code> 将协议解析槽位映射到目标业务表，支持自动同步刷新终端台账经纬度
            </div>
          </div>
        </div>

        <div class="form-grid mapping-form-box">
          <div class="form-field">
            <label>源协议模板</label>
            <select class="select" v-model="newMapForm.templateId">
              <option v-for="p in store.protocols" :key="p.id" :value="p.id">
                [{{ p.versionType }}] {{ p.name }}
              </option>
            </select>
          </div>
          <div class="form-field">
            <label>命令码 Hex</label>
            <input class="input mono" v-model="newMapForm.cmdHex" placeholder="0001" />
          </div>
          <div class="form-field">
            <label>报文槽位标识 (fieldKey)</label>
            <select class="select mono" v-model="newMapForm.fieldKey">
              <option v-for="f in availableProtocolFields" :key="f.fieldKey" :value="f.fieldKey">
                {{ f.fieldKey }} ({{ f.label }})
              </option>
            </select>
          </div>
          <div class="form-field">
            <label>目标数据表</label>
            <select class="select" v-model="newMapForm.targetTable">
              <option v-for="t in store.nocodeTables" :key="t.tableName" :value="t.tableName">
                {{ t.displayName }} ({{ t.tableName }})
              </option>
            </select>
          </div>
          <div class="form-field">
            <label>目标字段列</label>
            <select class="select mono" v-model="newMapForm.targetColumn">
              <option v-for="c in targetTableColumns" :key="c.colKey" :value="c.colKey">
                {{ c.colKey }} ({{ c.displayName }})
              </option>
            </select>
          </div>
          <div class="form-field" style="justify-content: flex-end">
            <label class="checkbox-line">
              <input type="checkbox" v-model="newMapForm.syncToLedgerGps" />
              <span>同步更新终端台账最新经纬度</span>
            </label>
            <button type="button" class="btn btn-primary" @click="handleCreateMapping">+ 绑定字段映射</button>
          </div>
        </div>

        <div class="table-wrap" style="margin-top: 12px">
          <table class="data-table">
            <thead>
              <tr>
                <th>协议模板</th>
                <th>命令码</th>
                <th>源字段</th>
                <th>→ 目标表.目标列</th>
                <th>GPS台账联动</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="m in store.mappings" :key="m.id">
                <td class="mono">{{ m.templateId }}</td>
                <td class="mono">0x{{ m.cmdHex }}</td>
                <td class="mono"><strong>{{ m.fieldKey }}</strong></td>
                <td class="mono text-cyan">{{ m.targetTable }}.{{ m.targetColumn }}</td>
                <td>
                  <span class="badge" :class="m.syncToLedgerGps ? 'badge-online' : 'badge-offline'">
                    {{ m.syncToLedgerGps ? '自动刷新终端经纬度' : '普通遥测入库' }}
                  </span>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Right: Decoupled Storage Policy Configurator -->
      <div class="panel" v-if="policyTable">
        <div class="panel-header">
          <div>
            <h2 class="panel-title">实时推送与入库策略解耦配置</h2>
            <div class="panel-subtitle">
              V1.2 核心原则：前端 WebSocket 维持 <strong>1 秒级内存快照推送</strong>，数据库按策略降频/触发写入并启用本地 WAL 断网补传
            </div>
          </div>
          <select class="select" style="width: auto" v-model="policyTableName">
            <option v-for="t in store.nocodeTables" :key="t.tableName" :value="t.tableName">
              {{ t.displayName }}
            </option>
          </select>
        </div>

        <div class="policy-cards">
          <div class="policy-item">
            <div class="policy-item-head">
              <strong>定时抽样入库周期 (默认 10~15s)</strong>
              <span class="badge badge-info">降低 93% 磁盘写入</span>
            </div>
            <p>200 台终端每秒上报帧实时刷新内存快照，每隔设定秒数批量落盘一次。</p>
            <div class="inline-field">
              <label>存储间隔 (秒)：</label>
              <input
                type="number"
                min="1"
                max="3600"
                class="input mono"
                style="width: 110px"
                v-model.number="policyTable.storagePolicy.periodicIntervalSec"
              />
              <span class="unit-hint">推荐 10 ~ 15 秒</span>
            </div>
          </div>

          <div class="policy-item">
            <div class="policy-item-head">
              <label class="checkbox-line">
                <input type="checkbox" v-model="policyTable.storagePolicy.onChangeEnabled" />
                <strong>变化超阈值立即补存 (Delta Trigger)</strong>
              </label>
            </div>
            <p>即使未到定时周期，当关键物理量突变超过设定阈值时立即落盘，绝不漏掉水锤或阶跃波动。</p>
            <div class="inline-field">
              <label>变化阈值：</label>
              <input
                type="number"
                step="0.01"
                class="input mono"
                style="width: 110px"
                v-model.number="policyTable.storagePolicy.deltaThreshold"
              />
            </div>
          </div>

          <div class="policy-item">
            <div class="policy-item-head">
              <label class="checkbox-line">
                <input type="checkbox" v-model="policyTable.storagePolicy.onAlarmImmediate" />
                <strong>报警触发即存 (Alarm Immediate)</strong>
              </label>
              <span class="badge badge-alarm">高优先级必存</span>
            </div>
            <p>终端上报越限告警码或状态跳变时，零延迟立即写入分区主表并留存告警现场。</p>
          </div>

          <div class="policy-item">
            <div class="policy-item-head">
              <strong>历史保留天数 &amp; 本地 WAL 断网补传</strong>
              <span class="badge badge-online">WAL 缓存防丢数</span>
            </div>
            <div class="form-grid" style="margin-top: 8px">
              <div class="form-field">
                <label>分区自动保留天数 (Retention Days)</label>
                <input type="number" min="7" max="3650" class="input mono" v-model.number="policyTable.storagePolicy.retentionDays" />
              </div>
              <div class="form-field" style="justify-content: center">
                <label class="checkbox-line">
                  <input type="checkbox" v-model="policyTable.storagePolicy.offlineWalBackfill" />
                  <span>启用网关本地磁盘 WAL 断网缓存与恢复自动补传</span>
                </label>
              </div>
            </div>
          </div>
        </div>

        <button type="button" class="btn btn-primary" style="margin-top: 12px" @click="saveStoragePolicy">
          保存入库与断网补传策略
        </button>
      </div>
    </section>

    <!-- ==================== 3. 多表关联人工台账 ==================== -->
    <section v-if="store.nocodeSubTab === 'ledger'" class="panel">
      <div class="panel-header">
        <div>
          <h2 class="panel-title">
            <span>多表关联人工台账 (项目 ↔ 站点 ↔ 终端台账 ↔ 检修记录)</span>
            <span class="badge badge-purple">当前账号: {{ store.currentAccount }}</span>
          </h2>
          <div class="panel-subtitle">
            切换顶部账号即可实时验证一区 (<code>SITE_GROUP_A</code>) 与二区 (<code>SITE_GROUP_B</code>) 站点级数据隔离，终端表支持人工坐标校准
          </div>
        </div>

        <div class="entity-tab-pills">
          <button
            v-for="et in entityTabs"
            :key="et.key"
            type="button"
            class="btn btn-sm"
            :class="{ 'btn-primary': store.ledgerEntityTab === et.key }"
            @click="switchEntityTab(et.key)"
          >
            {{ et.label }} ({{ getEntityCount(et.key) }})
          </button>
        </div>
      </div>

      <!-- Projects CRUD -->
      <div v-if="store.ledgerEntityTab === 'projects'">
        <div class="ledger-quick-form">
          <input class="input mono" v-model="projectForm.code" placeholder="项目编码 PRJ-..." />
          <input class="input" v-model="projectForm.name" placeholder="项目名称" />
          <input class="input" v-model="projectForm.region" placeholder="所属区域" />
          <input class="input" v-model="projectForm.ownerOrg" placeholder="建设/运营单位" />
          <input class="input" v-model="projectForm.remark" placeholder="备注说明" />
          <button type="button" class="btn btn-success" @click="saveProject">
            {{ projectForm.id ? '更新项目' : '+ 新增项目' }}
          </button>
          <button v-if="projectForm.id" type="button" class="btn btn-sm" @click="resetProjectForm">取消</button>
        </div>
        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>ID</th>
                <th>项目编码</th>
                <th>项目名称</th>
                <th>所属区域</th>
                <th>运营单位</th>
                <th>下辖可见站点数</th>
                <th>备注</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="p in visibleProjects" :key="p.id">
                <td class="mono">#{{ p.id }}</td>
                <td class="mono"><strong>{{ p.code }}</strong></td>
                <td>{{ p.name }}</td>
                <td>{{ p.region }}</td>
                <td>{{ p.ownerOrg }}</td>
                <td class="mono">{{ countSitesForProject(p.id) }} 个站点</td>
                <td>{{ p.remark }}</td>
                <td>
                  <div class="row-btns">
                    <button type="button" class="btn btn-xs" @click="editProject(p)">编辑</button>
                    <button type="button" class="btn btn-xs btn-danger" @click="deleteEntity('projects', p.id)">删除</button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Sites CRUD -->
      <div v-if="store.ledgerEntityTab === 'sites'">
        <div class="ledger-quick-form">
          <select class="select" v-model.number="siteForm.projectId">
            <option v-for="p in visibleProjects" :key="p.id" :value="p.id">所属项目: {{ p.name }}</option>
          </select>
          <input class="input mono" v-model="siteForm.code" placeholder="站点编码 SITE-..." />
          <input class="input" v-model="siteForm.name" placeholder="站点名称" />
          <select class="select" v-model="siteForm.siteGroup">
            <option value="SITE_GROUP_A">SITE_GROUP_A (一区隔离组)</option>
            <option value="SITE_GROUP_B">SITE_GROUP_B (二区隔离组)</option>
          </select>
          <input class="input" v-model="siteForm.address" placeholder="详细地址" />
          <input class="input" v-model="siteForm.contactPerson" placeholder="站点负责人" />
          <button type="button" class="btn btn-success" @click="saveSite">
            {{ siteForm.id ? '更新站点' : '+ 新增站点' }}
          </button>
        </div>
        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>站点编码</th>
                <th>站点名称</th>
                <th>关联项目</th>
                <th>权限隔离分区</th>
                <th>下辖终端数</th>
                <th>地址</th>
                <th>负责人</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="s in visibleSites" :key="s.id">
                <td class="mono"><strong>{{ s.code }}</strong></td>
                <td>{{ s.name }}</td>
                <td>{{ findProjectName(s.projectId) }}</td>
                <td>
                  <span class="badge" :class="s.siteGroup === 'SITE_GROUP_A' ? 'badge-info' : 'badge-purple'">
                    {{ s.siteGroup }}
                  </span>
                </td>
                <td class="mono">{{ countTerminalsForSite(s.id) }} 台</td>
                <td>{{ s.address }}</td>
                <td>{{ s.contactPerson }}</td>
                <td>
                  <div class="row-btns">
                    <button type="button" class="btn btn-xs" @click="editSite(s)">编辑</button>
                    <button type="button" class="btn btn-xs btn-danger" @click="deleteEntity('sites', s.id)">删除</button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Terminals CRUD (with Latest WGS-84 GPS & Manual Coordinate Calibration) -->
      <div v-if="store.ledgerEntityTab === 'terminals'">
        <div class="ledger-quick-form terminals-form-grid">
          <input class="input mono" v-model="terminalForm.deviceAddr" placeholder="终端地址 如 0x0109" />
          <input class="input" v-model="terminalForm.name" placeholder="终端台账名称" />
          <select class="select" v-model.number="terminalForm.siteId">
            <option v-for="s in visibleSites" :key="s.id" :value="s.id">
              {{ s.name }} ({{ s.siteGroup }})
            </option>
          </select>
          <select class="select" v-model="terminalForm.protocolVersion">
            <option value="14+4N">新版 14+4N</option>
            <option value="10+4N">旧版 10+4N</option>
          </select>
          <input class="input mono" type="number" step="0.000001" v-model.number="terminalForm.lon" placeholder="WGS84 经度" />
          <input class="input mono" type="number" step="0.000001" v-model.number="terminalForm.lat" placeholder="WGS84 纬度" />
          <label class="checkbox-line">
            <input type="checkbox" v-model="terminalForm.manualCoordOverride" />
            <span>锁定人工校准坐标</span>
          </label>
          <button type="button" class="btn btn-success" @click="saveTerminal">
            {{ terminalForm.id ? '保存终端/坐标校准' : '+ 注册终端' }}
          </button>
          <button v-if="store.ledgerFilterAddr" type="button" class="btn btn-sm" @click="store.ledgerFilterAddr = ''">
            清除筛选 ({{ store.ledgerFilterAddr }})
          </button>
        </div>

        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>终端地址</th>
                <th>终端名称</th>
                <th>所属站点 / 隔离组</th>
                <th>协议</th>
                <th>在线状态</th>
                <th>最新 WGS-84 经纬度</th>
                <th>坐标来源 / 人工校准</th>
                <th>最后上报时间</th>
                <th>联动操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="t in filteredLedgerTerminals" :key="t.deviceAddr">
                <td class="mono"><strong>{{ t.deviceAddr }}</strong></td>
                <td>{{ t.name }}</td>
                <td>
                  {{ findSiteName(t.siteId) }}
                  <span class="badge badge-offline">{{ t.siteGroup }}</span>
                </td>
                <td><span class="badge badge-info">{{ t.protocolVersion }}</span></td>
                <td>
                  <span class="badge" :class="t.onlineStatus !== 'online' ? 'badge-offline' : t.alarmActive ? 'badge-alarm' : 'badge-online'">
                    {{ t.onlineStatus !== 'online' ? '离线失联' : t.alarmActive ? '在线告警' : '在线正常' }}
                  </span>
                </td>
                <td class="mono">{{ t.lon?.toFixed(6) }}, {{ t.lat?.toFixed(6) }}</td>
                <td>
                  <span class="badge" :class="t.manualCoordOverride ? 'badge-warn' : 'badge-online'">
                    {{ t.manualCoordOverride ? '人工校准锁定' : '报文自动上报' }}
                  </span>
                </td>
                <td class="mono">{{ formatDateTime(t.lastSeenAt) }}</td>
                <td>
                  <div class="row-btns">
                    <button type="button" class="btn btn-xs btn-primary" @click="editTerminalCalibration(t)">
                      坐标校准
                    </button>
                    <button type="button" class="btn btn-xs" @click="drillDownToTerminal(t.deviceAddr, 'gis')">
                      地图定位
                    </button>
                    <button type="button" class="btn btn-xs" @click="drillDownToTerminal(t.deviceAddr, 'canvas')">
                      组态监盘
                    </button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Maintenance Records CRUD -->
      <div v-if="store.ledgerEntityTab === 'maintenance_records'">
        <div class="ledger-quick-form">
          <select class="select" v-model="maintForm.deviceAddr">
            <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
              {{ t.deviceAddr }} · {{ t.name }}
            </option>
          </select>
          <input class="input" v-model="maintForm.maintainer" placeholder="检修责任人 (如: 沈工)" />
          <select class="select" v-model="maintForm.recordType">
            <option value="日常巡检">日常巡检</option>
            <option value="告警复核">告警复核</option>
            <option value="通信抢修">通信抢修</option>
            <option value="定检校准">定检校准</option>
          </select>
          <input class="input" v-model="maintForm.summary" placeholder="检修处置结论与备件更换记录" style="grid-column: span 2" />
          <button type="button" class="btn btn-success" @click="saveMaintenanceRecord">+ 登记检修台账</button>
          <button v-if="store.ledgerFilterAddr" type="button" class="btn btn-sm" @click="store.ledgerFilterAddr = ''">
            显示全部终端记录
          </button>
        </div>

        <div class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>单号</th>
                <th>关联终端</th>
                <th>所属站点</th>
                <th>检修类型</th>
                <th>责任人</th>
                <th>处置摘要</th>
                <th>登记时间</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="r in filteredMaintenanceRecords" :key="r.id">
                <td class="mono">#{{ r.id }}</td>
                <td class="mono"><strong>{{ r.deviceAddr || findTerminalAddr(r.terminalId) }}</strong></td>
                <td>{{ findSiteName(r.siteId) }}</td>
                <td><span class="badge badge-info">{{ r.recordType }}</span></td>
                <td>{{ r.maintainer }}</td>
                <td>{{ r.summary }}</td>
                <td class="mono">{{ formatDateTime(r.handledAt) }}</td>
                <td>
                  <button type="button" class="btn btn-xs btn-danger" @click="deleteEntity('maintenance_records', r.id)">
                    删除
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </section>

    <!-- ==================== 4. 无代码查询表单与同口径导出 ==================== -->
    <section v-if="store.nocodeSubTab === 'query'" class="panel">
      <div class="panel-header">
        <div>
          <h2 class="panel-title">无代码多条件组合查询与同口径 Excel (.csv) 导出</h2>
          <div class="panel-subtitle">
            同一套筛选参数同时驱动 <code>POST /api/v1/query/execute</code> 在线预览与 <code>POST /api/v1/query/export</code> UTF-8 BOM 表格下载，确保「所查即所导」
          </div>
        </div>
        <div class="query-header-btns">
          <button type="button" class="btn btn-primary" :disabled="queryLoading" @click="executeNoCodeQuery">
            {{ queryLoading ? '查询中...' : '执行条件查询' }}
          </button>
          <button type="button" class="btn btn-success" :disabled="exportLoading" @click="exportSameCriteriaCsv">
            {{ exportLoading ? '生成导出...' : '一键同口径导出 Excel (.csv)' }}
          </button>
        </div>
      </div>

      <!-- Filter Form -->
      <div class="form-grid query-filter-grid">
        <div class="form-field">
          <label>查询目标表</label>
          <select class="select" v-model="queryForm.tableName">
            <option v-for="t in store.nocodeTables" :key="t.tableName" :value="t.tableName">
              {{ t.displayName }} ({{ t.tableName }})
            </option>
          </select>
        </div>
        <div class="form-field">
          <label>所属项目筛选</label>
          <select class="select" v-model="queryForm.projectId">
            <option value="">全部可见项目</option>
            <option v-for="p in visibleProjects" :key="p.id" :value="String(p.id)">{{ p.name }}</option>
          </select>
        </div>
        <div class="form-field">
          <label>所属站点筛选</label>
          <select class="select" v-model="queryForm.siteId">
            <option value="">全部可见站点</option>
            <option v-for="s in visibleSites" :key="s.id" :value="String(s.id)">
              {{ s.name }} ({{ s.siteGroup }})
            </option>
          </select>
        </div>
        <div class="form-field">
          <label>指定终端地址</label>
          <select class="select mono" v-model="queryForm.deviceAddr">
            <option value="">全部可见终端</option>
            <option v-for="t in visibleTerminals" :key="t.deviceAddr" :value="t.deviceAddr">
              {{ t.deviceAddr }} · {{ t.name }}
            </option>
          </select>
        </div>
        <div class="form-field">
          <label>时间范围预设</label>
          <select class="select" v-model="queryForm.timeRange" @change="applyTimeRangePreset">
            <option value="1h">最近 1 小时</option>
            <option value="24h">最近 24 小时</option>
            <option value="7d">最近 7 天</option>
            <option value="all">全部历史区间</option>
          </select>
        </div>
        <div class="form-field">
          <label>聚合统计指标列</label>
          <select class="select" v-model="queryForm.aggField">
            <option value="pressure">管网压力 (pressure)</option>
            <option value="temperature">出水温度 (temperature)</option>
            <option value="flow_rate">瞬时流量 (flow_rate)</option>
            <option value="voltage">供电电压 (voltage)</option>
          </select>
        </div>
        <div class="form-field">
          <label>排序规则</label>
          <select class="select" v-model="queryForm.sortDir">
            <option value="DESC">采集时间降序 (最新在前)</option>
            <option value="ASC">采集时间升序 (最早在前)</option>
          </select>
        </div>
      </div>

      <!-- Summary Aggregations Strip (条数 / 均值 / 最大 / 最小) -->
      <div class="agg-summary-strip">
        <div class="agg-card">
          <span>命中记录总条数 (Count)</span>
          <strong class="mono">{{ querySummary.count }} 条</strong>
        </div>
        <div class="agg-card">
          <span>{{ queryForm.aggField }} 平均值 (Avg)</span>
          <strong class="mono text-cyan">{{ querySummary.avg }}</strong>
        </div>
        <div class="agg-card">
          <span>{{ queryForm.aggField }} 最大值 (Max)</span>
          <strong class="mono text-amber">{{ querySummary.max }}</strong>
        </div>
        <div class="agg-card">
          <span>{{ queryForm.aggField }} 最小值 (Min)</span>
          <strong class="mono text-emerald">{{ querySummary.min }}</strong>
        </div>
      </div>

      <!-- Preview Result Table -->
      <div class="table-wrap" style="margin-top: 12px">
        <table class="data-table">
          <thead>
            <tr>
              <th>采集时间</th>
              <th>终端地址</th>
              <th>终端名称</th>
              <th>所属站点</th>
              <th>温度 (℃)</th>
              <th>压力 (MPa)</th>
              <th>流量 (m³/h)</th>
              <th>泵状态</th>
              <th v-for="dc in extraDynamicQueryCols" :key="dc.colKey">
                {{ dc.displayName }}<span v-if="dc.unit"> ({{ dc.unit }})</span>
              </th>
              <th>WGS-84 经纬度</th>
              <th>入库触发原因</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(row, idx) in queryRows" :key="idx">
              <td class="mono">{{ formatDateTime(row.recordedAt) }}</td>
              <td class="mono"><strong>{{ row.deviceAddr }}</strong></td>
              <td>{{ row.terminalName }}</td>
              <td>{{ row.siteName }}</td>
              <td class="mono">{{ row.temperature }}</td>
              <td class="mono">{{ row.pressure }}</td>
              <td class="mono">{{ row.flow_rate }}</td>
              <td>
                <span class="badge" :class="row.pump_running ? 'badge-online' : 'badge-offline'">
                  {{ row.pump_running ? '运行中' : '已停泵' }}
                </span>
              </td>
              <td v-for="dc in extraDynamicQueryCols" :key="dc.colKey" class="mono">
                {{ row.dynamicVals?.[dc.colKey] ?? '-' }}
              </td>
              <td class="mono">{{ row.lon }}, {{ row.lat }}</td>
              <td><span class="badge badge-info">{{ row.triggerReason }}</span></td>
            </tr>
            <tr v-if="queryRows.length === 0">
              <td :colspan="10 + extraDynamicQueryCols.length" style="text-align: center; padding: 20px; color: var(--text-muted)">
                当前筛选条件下暂无命中记录
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </div>
</template>

<script setup>
import { ref, reactive, computed, onMounted, watch } from 'vue';
import {
  store,
  normalizeAddr,
  currentAccountMeta,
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

const accountMeta = currentAccountMeta;

const subTabs = [
  { key: 'schema', icon: '⊞', label: '1. 无代码建表与改字段' },
  { key: 'mapping', icon: '⇄', label: '2. 报文字段映射与入库策略' },
  { key: 'ledger', icon: '▤', label: '3. 多表关联人工台账 & 坐标校准' },
  { key: 'query', icon: '⌕', label: '4. 无代码查询与同口径 CSV 导出' }
];

const entityTabs = [
  { key: 'projects', label: '项目表 (projects)' },
  { key: 'sites', label: '站点表 (sites)' },
  { key: 'terminals', label: '终端台账表 (terminals)' },
  { key: 'maintenance_records', label: '检修记录表 (maintenance)' }
];

/* ---------- 1. Schema Management ---------- */
const activeTableName = ref(store.nocodeTables[0]?.tableName || 'telemetry_records');
const creatingTable = ref(false);
const newTableForm = reactive({
  tableName: '',
  displayName: ''
});
const newColForm = reactive({
  colKey: '',
  displayName: '',
  dataType: '数值',
  unit: ''
});

const activeTable = computed(() => {
  return store.nocodeTables.find((t) => t.tableName === activeTableName.value) || store.nocodeTables[0] || null;
});

async function handleCreateTable() {
  const cleanName = newTableForm.tableName.trim().toLowerCase();
  if (!/^[a-z][a-z0-9_]{2,40}$/.test(cleanName)) {
    pushToast('表英文标识须以小写字母开头，仅含小写字母、数字和下划线 (3~41位)', 'error');
    return;
  }
  if (!newTableForm.displayName.trim()) {
    pushToast('请填写表中文业务名称', 'error');
    return;
  }
  creatingTable.value = true;
  try {
    const payload = {
      tableName: cleanName,
      table_name: cleanName,
      displayName: newTableForm.displayName.trim(),
      display_name: newTableForm.displayName.trim(),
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
        columns: [
          { colKey: 'metric_value', displayName: '默认监测值', dataType: '数值', unit: '', sortOrder: 1 }
        ]
      });
    }
    activeTableName.value = cleanName;
    newTableForm.tableName = '';
    newTableForm.displayName = '';
    pushToast(`已无代码创建业务表「${cleanName}」，网关映射已热同步`, 'success');
  } catch (err) {
    pushToast(`创建业务表失败：${err.message}`, 'error');
  } finally {
    creatingTable.value = false;
  }
}

async function handleAddColumn() {
  if (!activeTable.value) return;
  const colKey = newColForm.colKey.trim().toLowerCase();
  if (!/^[a-z][a-z0-9_]{1,40}$/.test(colKey)) {
    pushToast('字段标识须以小写字母开头，仅含小写字母、数字与下划线', 'error');
    return;
  }
  if (!newColForm.displayName.trim()) {
    pushToast('请填写字段中文名', 'error');
    return;
  }
  try {
    const payload = {
      colKey,
      col_key: colKey,
      displayName: newColForm.displayName.trim(),
      display_name: newColForm.displayName.trim(),
      dataType: businessTypeToBackendType(newColForm.dataType),
      data_type: businessTypeToBackendType(newColForm.dataType),
      businessType: newColForm.dataType,
      unit: newColForm.unit.trim()
    };
    if (store.apiConnected) {
      await apiRequest(`/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/columns`, {
        method: 'POST',
        body: payload
      });
      await loadNocodeTablesAndMappings();
    } else {
      activeTable.value.columns.push({
        colKey,
        displayName: newColForm.displayName.trim(),
        dataType: newColForm.dataType,
        unit: newColForm.unit.trim(),
        sortOrder: activeTable.value.columns.length + 1
      });
    }
    newColForm.colKey = '';
    newColForm.displayName = '';
    newColForm.unit = '';
    pushToast(`字段「${colKey}」已动态加入表 ${activeTable.value.tableName}（在线采集 0 丢包）`, 'success');
  } catch (err) {
    pushToast(`新增字段失败：${err.message}`, 'error');
  }
}

async function handleUpdateColumn(col) {
  if (!activeTable.value) return;
  try {
    if (store.apiConnected) {
      await apiRequest(
        `/api/v1/nocode/tables/${encodeURIComponent(activeTable.value.tableName)}/columns/${encodeURIComponent(col.colKey)}`,
        {
          method: 'PATCH',
          body: {
            displayName: col.displayName,
            display_name: col.displayName,
            dataType: businessTypeToBackendType(col.dataType),
            unit: col.unit
          }
        }
      );
    }
    pushToast(`已更新字段「${col.colKey} → ${col.displayName}」元数据`, 'success');
  } catch (err) {
    pushToast(`更新字段失败：${err.message}`, 'error');
  }
}

/* ---------- 2. Field Mappings & Storage Policy ---------- */
const policyTableName = ref(store.nocodeTables[0]?.tableName || 'telemetry_records');
const policyTable = computed(() => {
  return store.nocodeTables.find((t) => t.tableName === policyTableName.value) || store.nocodeTables[0] || null;
});

const newMapForm = reactive({
  templateId: store.protocols[0]?.id || 'tpl-14n-default',
  cmdHex: '0001',
  fieldKey: 'temperature',
  targetTable: 'telemetry_records',
  targetColumn: 'temperature',
  syncToLedgerGps: false
});

const availableProtocolFields = computed(() => {
  const tpl = store.protocols.find((p) => p.id === newMapForm.templateId) || store.protocols[0];
  const slots = [];
  for (const cmd of tpl?.commands || []) {
    for (const s of cmd.slots || []) {
      slots.push({ fieldKey: s.fieldKey, label: `${s.label} (0x${cmd.cmdHex})` });
    }
  }
  return slots.length ? slots : [{ fieldKey: 'temperature', label: '出水温度' }];
});

const targetTableColumns = computed(() => {
  const tbl = store.nocodeTables.find((t) => t.tableName === newMapForm.targetTable) || store.nocodeTables[0];
  return tbl?.columns || [];
});

async function handleCreateMapping() {
  try {
    const payload = {
      templateId: newMapForm.templateId,
      template_id: newMapForm.templateId,
      cmdHex: newMapForm.cmdHex.replace(/^0x/i, ''),
      cmd_hex: newMapForm.cmdHex.replace(/^0x/i, ''),
      fieldKey: newMapForm.fieldKey,
      field_key: newMapForm.fieldKey,
      targetTable: newMapForm.targetTable,
      target_table: newMapForm.targetTable,
      targetColumn: newMapForm.targetColumn,
      target_column: newMapForm.targetColumn,
      syncToLedgerGps: newMapForm.syncToLedgerGps,
      sync_to_ledger_gps: newMapForm.syncToLedgerGps
    };
    if (store.apiConnected) {
      await apiRequest('/api/v1/mappings', { method: 'POST', body: payload });
      await loadNocodeTablesAndMappings();
    } else {
      store.mappings.push({ id: Date.now(), ...payload });
    }
    pushToast(`已绑定映射：${newMapForm.fieldKey} → ${newMapForm.targetTable}.${newMapForm.targetColumn}`, 'success');
  } catch (err) {
    pushToast(`绑定映射失败：${err.message}`, 'error');
  }
}

async function saveStoragePolicy() {
  if (!policyTable.value) return;
  try {
    const sp = policyTable.value.storagePolicy;
    const dualCompatPolicy = {
      ...sp,
      intervalSec: Number(sp.periodicIntervalSec ?? 15),
      defaultDeltaThreshold: Number(sp.deltaThreshold ?? 0.05),
      alarmImmediate: Boolean(sp.onAlarmImmediate),
      walEnabled: Boolean(sp.offlineWalBackfill)
    };
    if (store.apiConnected) {
      await apiRequest(`/api/v1/nocode/tables/${encodeURIComponent(policyTable.value.tableName)}/policy`, {
        method: 'PUT',
        body: dualCompatPolicy
      });
    }
    pushToast(
      `已更新「${policyTable.value.displayName}」入库策略：定时 ${sp.periodicIntervalSec}s + 报警即存 + WAL 补传`,
      'success'
    );
  } catch (err) {
    pushToast(`保存入库策略失败：${err.message}`, 'error');
  }
}

/* ---------- 3. Multi-Table Relational Ledgers ---------- */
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
  maintainer: '沈工',
  recordType: '日常巡检',
  summary: ''
});

const filteredLedgerTerminals = computed(() => {
  if (!store.ledgerFilterAddr) return visibleTerminals.value;
  return visibleTerminals.value.filter((t) => t.deviceAddr === store.ledgerFilterAddr);
});

const filteredMaintenanceRecords = computed(() => {
  if (!store.ledgerFilterAddr) return visibleMaintenanceRecords.value;
  return visibleMaintenanceRecords.value.filter(
    (r) => (r.deviceAddr || findTerminalAddr(r.terminalId)) === store.ledgerFilterAddr
  );
});

function switchEntityTab(key) {
  store.ledgerEntityTab = key;
}

function getEntityCount(key) {
  if (key === 'projects') return visibleProjects.value.length;
  if (key === 'sites') return visibleSites.value.length;
  if (key === 'terminals') return visibleTerminals.value.length;
  return visibleMaintenanceRecords.value.length;
}

function findProjectName(pid) {
  return store.projects.find((p) => Number(p.id) === Number(pid))?.name || `项目#${pid}`;
}
function findSiteName(sid) {
  return store.sites.find((s) => Number(s.id) === Number(sid))?.name || `站点#${sid}`;
}
function findTerminalAddr(tid) {
  return store.terminals.find((t) => Number(t.id) === Number(tid))?.deviceAddr || `#${tid}`;
}
function countSitesForProject(pid) {
  return visibleSites.value.filter((s) => Number(s.projectId) === Number(pid)).length;
}
function countTerminalsForSite(sid) {
  return visibleTerminals.value.filter((t) => Number(t.siteId) === Number(sid)).length;
}

function editProject(p) {
  Object.assign(projectForm, p);
}
function resetProjectForm() {
  Object.assign(projectForm, { id: null, code: '', name: '', region: '', ownerOrg: '', remark: '' });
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
    resetProjectForm();
    pushToast('项目台账已保存', 'success');
  } catch (err) {
    pushToast(`保存项目失败：${err.message}`, 'error');
  }
}

function editSite(s) {
  Object.assign(siteForm, s);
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
    Object.assign(siteForm, { id: null, code: '', name: '', address: '', contactPerson: '' });
    pushToast('站点台账已保存', 'success');
  } catch (err) {
    pushToast(`保存站点失败：${err.message}`, 'error');
  }
}

function editTerminalCalibration(t) {
  Object.assign(terminalForm, {
    id: t.id,
    deviceAddr: t.deviceAddr,
    name: t.name,
    siteId: t.siteId,
    protocolVersion: t.protocolVersion,
    lon: t.lon,
    lat: t.lat,
    manualCoordOverride: true
  });
  pushToast(`已载入「${t.name}」坐标至上方校准栏，修改经纬度后点击保存即可校准`, 'info');
}

async function saveTerminal() {
  if (!terminalForm.deviceAddr.trim() || !terminalForm.name.trim()) {
    pushToast('请填写终端地址与终端名称', 'error');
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
        (t) => t.id === terminalForm.id || t.deviceAddr === terminalForm.deviceAddr.trim()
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
          deviceAddr: terminalForm.deviceAddr.trim(),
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
    Object.assign(terminalForm, { id: null, deviceAddr: '', name: '', manualCoordOverride: false });
    pushToast('终端台账及 WGS-84 坐标校准已保存生效', 'success');
  } catch (err) {
    pushToast(`保存终端台账失败：${err.message}`, 'error');
  }
}

async function saveMaintenanceRecord() {
  if (!maintForm.summary.trim()) {
    pushToast('请填写检修处置结论摘要', 'error');
    return;
  }
  const term = visibleTerminals.value.find((t) => t.deviceAddr === maintForm.deviceAddr) || visibleTerminals.value[0];
  const payload = {
    terminalId: term?.id,
    terminal_id: term?.id,
    deviceAddr: term?.deviceAddr,
    device_addr: term?.deviceAddr,
    siteId: term?.siteId,
    site_id: term?.siteId,
    maintainer: maintForm.maintainer.trim() || store.currentAccount,
    recordType: maintForm.recordType,
    record_type: maintForm.recordType,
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
    maintForm.summary = '';
    pushToast('已登记检修台账记录', 'success');
  } catch (err) {
    pushToast(`登记检修记录失败：${err.message}`, 'error');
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

/* ---------- 4. No-Code Query & Same-Criteria CSV Export ---------- */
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
  limit: 100
});
const queryLoading = ref(false);
const exportLoading = ref(false);
const queryRows = ref([]);
const querySummary = reactive({
  count: 0,
  avg: '-',
  max: '-',
  min: '-'
});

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
  if (queryForm.projectId) {
    list = list.filter((t) => String(t.projectId) === String(queryForm.projectId));
  }
  if (queryForm.siteId) {
    list = list.filter((t) => String(t.siteId) === String(queryForm.siteId));
  }
  if (queryForm.deviceAddr) {
    list = list.filter((t) => t.deviceAddr === queryForm.deviceAddr);
  }
  const rows = [];
  for (const t of list) {
    const siteName = findSiteName(t.siteId);
    for (let k = 0; k < 2; k++) {
      const ts = new Date(
        new Date(t.lastSeenAt || Date.now()).getTime() - k * 15000
      ).toISOString();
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
        triggerReason: t.alarmActive && k === 0 ? 'on_alarm (告警即存)' : 'periodic_15s (定时入库)'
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

function recomputeSummary(rows, serverSummary = null) {
  const field = queryForm.aggField;
  const metricEntry = serverSummary?.metrics?.[field];
  const nums = rows
    .map((r) => Number(r[field] ?? r.dynamicVals?.[field]))
    .filter((n) => Number.isFinite(n));
  querySummary.count = serverSummary?.count ?? rows.length;
  if (metricEntry && metricEntry.count > 0 && metricEntry.avg !== null && metricEntry.avg !== undefined) {
    querySummary.avg = Number(metricEntry.avg).toFixed(3);
    querySummary.max = Number(metricEntry.max).toFixed(3);
    querySummary.min = Number(metricEntry.min).toFixed(3);
    return;
  }
  if (nums.length === 0) {
    querySummary.avg = serverSummary?.avg ?? '-';
    querySummary.max = serverSummary?.max ?? '-';
    querySummary.min = serverSummary?.min ?? '-';
    return;
  }
  const sum = nums.reduce((a, b) => a + b, 0);
  querySummary.avg = serverSummary?.avg !== undefined ? Number(serverSummary.avg).toFixed(3) : (sum / nums.length).toFixed(3);
  querySummary.max = serverSummary?.max !== undefined ? Number(serverSummary.max).toFixed(3) : Math.max(...nums).toFixed(3);
  querySummary.min = serverSummary?.min !== undefined ? Number(serverSummary.min).toFixed(3) : Math.min(...nums).toFixed(3);
}

async function executeNoCodeQuery() {
  queryLoading.value = true;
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
  } catch (err) {
    queryRows.value = buildLocalFallbackQueryRows();
    recomputeSummary(queryRows.value);
    pushToast(`已使用本地缓存结果展示 (${err.message})`, 'info');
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
      // Build exact same-criteria UTF-8 BOM Excel-compatible CSV locally
      if (queryRows.value.length === 0) {
        queryRows.value = buildLocalFallbackQueryRows();
        recomputeSummary(queryRows.value);
      }
      const headers = [
        '采集时间(recorded_at)',
        '终端地址(device_addr)',
        '终端名称',
        '所属站点',
        '出水温度(℃)',
        '管网压力(MPa)',
        '瞬时流量(m3/h)',
        '水泵运行状态',
        'WGS84经度',
        'WGS84纬度',
        '入库策略触发原因'
      ];
      const lines = [headers.join(',')];
      for (const r of queryRows.value) {
        const vals = [
          formatDateTime(r.recordedAt),
          r.deviceAddr,
          `"${String(r.terminalName).replace(/"/g, '""')}"`,
          `"${String(r.siteName).replace(/"/g, '""')}"`,
          r.temperature,
          r.pressure,
          r.flow_rate,
          r.pump_running ? '运行' : '停止',
          r.lon,
          r.lat,
          `"${String(r.triggerReason).replace(/"/g, '""')}"`
        ];
        lines.push(vals.join(','));
      }
      const csvContent = '\uFEFF' + lines.join('\r\n');
      blob = new Blob([csvContent], { type: 'text/csv;charset=utf-8;' });
    }

    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, '-');
    a.href = url;
    a.download = `${queryForm.tableName}_${store.currentAccount}_${stamp}.csv`;
    document.body.appendChild(a);
    a.click();
    document.body.removeChild(a);
    URL.revokeObjectURL(url);
    pushToast(`同口径导出成功：共导出 ${querySummary.count} 条记录 (UTF-8 BOM Excel 直开无乱码)`, 'success');
  } finally {
    exportLoading.value = false;
  }
}

watch(
  () => store.currentAccount,
  () => {
    executeNoCodeQuery();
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
.nocode-workspace {
  display: flex;
  flex-direction: column;
  gap: 16px;
}

.nocode-subnav-bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 16px;
  flex-wrap: wrap;
}

.subnav-tabs {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}

.nocode-scope-banner {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.scope-hint {
  font-size: 12px;
  color: var(--text-secondary);
}

.schema-grid {
  display: grid;
  grid-template-columns: 1fr 1.25fr;
  gap: 16px;
  align-items: start;
}

.table-cards-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 14px;
}

.tbl-card {
  padding: 10px 12px;
  border-radius: var(--radius-sm);
  border: 1px solid var(--border-subtle);
  background: rgba(9, 16, 29, 0.7);
  cursor: pointer;
  transition: all 0.15s ease;
}

.tbl-card:hover {
  border-color: rgba(56, 189, 248, 0.4);
}

.tbl-card.active {
  border-color: #38bdf8;
  background: rgba(56, 189, 248, 0.1);
}

.tbl-card-top {
  display: flex;
  justify-content: space-between;
  align-items: center;
  margin-bottom: 4px;
}

.tbl-card-sub {
  display: flex;
  gap: 12px;
  font-size: 11.5px;
  color: var(--text-secondary);
  flex-wrap: wrap;
}

.create-table-box {
  padding: 12px;
  border-radius: var(--radius-sm);
  background: rgba(15, 23, 42, 0.8);
  border: 1px dashed rgba(56, 189, 248, 0.35);
}

.create-table-box h4 {
  margin: 0 0 10px;
  font-size: 13.5px;
  color: #7dd3fc;
}

.add-col-bar {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  padding: 12px;
  background: rgba(9, 16, 29, 0.7);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-sm);
}

.add-col-bar .form-field {
  flex: 1;
  min-width: 120px;
}

.input-compact {
  padding: 4px 8px;
  font-size: 12px;
}

.mapping-form-box {
  padding: 12px;
  background: rgba(9, 16, 29, 0.7);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-sm);
}

.checkbox-line {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-size: 12.5px;
  cursor: pointer;
  color: var(--text-primary);
}

.text-cyan {
  color: #38bdf8;
}
.text-amber {
  color: #fbbf24;
}
.text-emerald {
  color: #34d399;
}

.policy-cards {
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.policy-item {
  padding: 11px 13px;
  border-radius: var(--radius-sm);
  background: rgba(9, 16, 29, 0.72);
  border: 1px solid var(--border-subtle);
}

.policy-item-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
}

.policy-item p {
  margin: 5px 0 8px;
  font-size: 12px;
  color: var(--text-secondary);
}

.inline-field {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 12.5px;
}

.unit-hint {
  font-size: 11.5px;
  color: var(--text-muted);
}

/* Ledgers */
.entity-tab-pills {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}

.ledger-quick-form {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(150px, 1fr));
  gap: 8px;
  margin-bottom: 12px;
  padding: 11px;
  background: rgba(9, 16, 29, 0.72);
  border: 1px solid var(--border-subtle);
  border-radius: var(--radius-sm);
  align-items: center;
}

.row-btns {
  display: flex;
  gap: 5px;
  flex-wrap: wrap;
}

/* Query & Export */
.query-header-btns {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
}

.query-filter-grid {
  margin-bottom: 12px;
}

.agg-summary-strip {
  display: grid;
  grid-template-columns: repeat(4, 1fr);
  gap: 10px;
}

.agg-card {
  padding: 10px 14px;
  border-radius: var(--radius-sm);
  background: rgba(9, 16, 29, 0.85);
  border: 1px solid var(--border-subtle);
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.agg-card span {
  font-size: 11.5px;
  color: var(--text-secondary);
}

.agg-card strong {
  font-size: 18px;
}

@media (max-width: 1100px) {
  .schema-grid {
    grid-template-columns: 1fr;
  }
  .agg-summary-strip {
    grid-template-columns: repeat(2, 1fr);
  }
}

@media (max-width: 640px) {
  .agg-summary-strip {
    grid-template-columns: 1fr;
  }
}
</style>
