<template>
  <div class="access-settings-page">
    <!-- Top Horizontal Sub-Tabs (4th tab 账号与权限 visible only to global admin) -->
    <div class="subnav-row">
      <div class="subtab-bar" role="tablist">
        <button
          type="button"
          class="subtab-btn"
          :class="{ active: activeSubTab === 'config' }"
          @click="activeSubTab = 'config'"
        >
          协议数据项配置
        </button>
        <button
          type="button"
          class="subtab-btn"
          :class="{ active: activeSubTab === 'tester' }"
          @click="activeSubTab = 'tester'"
        >
          报文在线解析测试
        </button>
        <button
          type="button"
          class="subtab-btn"
          :class="{ active: activeSubTab === 'logs' }"
          @click="activeSubTab = 'logs'"
        >
          控制回执与异常日志
        </button>
        <button
          v-if="isAdminUser"
          type="button"
          class="subtab-btn"
          :class="{ active: activeSubTab === 'users' }"
          @click="openUsersSubTab"
        >
          账号与权限
        </button>
      </div>
    </div>

    <!-- ==================== 1. 协议数据项配置 (Default) ==================== -->
    <section v-if="activeSubTab === 'config'" class="card">
      <div class="card-header">
        <div>
          <h2 class="card-title">
            <span>设备上报与控制数据项定义</span>
            <span class="badge badge-warn">待与真机板端最终锁定</span>
          </h2>
          <div class="card-subtitle">配置现场设备按顺序上报的各项监测数值、单位与经纬度坐标字段</div>
        </div>

        <div class="tpl-toolbar">
          <select
            class="select tpl-select"
            v-model="selectedTplId"
            @change="loadSelectedTemplate"
            aria-label="选择协议模板"
          >
            <option v-if="editingTpl._isNewDraft" :value="editingTpl.id">{{ editingTpl.name }}（草稿）</option>
            <option v-if="!editingTpl.id" value="" disabled>暂无模板</option>
            <option v-for="p in store.protocols" :key="p.id" :value="p.id">
              {{ friendlyTemplateTitle(p) }} · 修订 {{ p.revision }}{{ p.isActive ? '' : '（已停用）' }}
            </option>
          </select>
          <button
            type="button"
            class="btn btn-sm"
            :disabled="!canEditNocodeConfig || savingTpl || !!store.protocolsError"
            @click="createNewTemplate"
          >
            + 新建协议模板
          </button>
          <button class="btn btn-sm" type="button" :disabled="!canEditNocodeConfig || savingTpl || !editingTpl.id || !!store.protocolsError"
            @click="duplicateTemplate">复制为草稿</button>
          <button
            type="button"
            class="btn btn-primary"
            :disabled="savingTpl || !canEditNocodeConfig || !editingTpl.id || !!store.protocolsError || staleDraft"
            @click="saveTemplate"
          >
            {{ savingTpl ? '保存中...' : '保存配置' }}
          </button>
        </div>
      </div>

      <div v-if="!canEditNocodeConfig" class="readonly-hint-banner">
        当前登录账号仅具查看与在线测试权限；如需修改协议模板结构，请使用管理员账号登录。
      </div>

      <div v-if="store.protocolsError" class="readonly-hint-banner" role="alert">
        模板状态未知，已暂停控制与保存。{{ store.protocolsError }}
        <button type="button" class="btn btn-xs" @click="retryProtocolLoad">重试</button>
      </div>
      <div v-else-if="!editingTpl.id" class="readonly-hint-banner">尚无协议模板。请按终端报文说明创建模板并测包，再登记或认领设备。</div>
      <template v-else>
      <div v-if="staleDraft" class="readonly-hint-banner" role="alert">
        此模板已被修改或删除。可将当前内容复制为新草稿，或放弃本地编辑。
        <button type="button" class="btn btn-xs" @click="discardDraft">放弃并重新载入</button>
      </div>
      <div class="cmd-basic-row">
        <label class="form-field">模板名称
          <input class="input" v-model.trim="editingTpl.name" :disabled="!canEditNocodeConfig" />
        </label>
        <label class="checkbox-inline">
          <input type="checkbox" v-model="editingTpl.isActive" :disabled="!canEditNocodeConfig" />启用此模板
        </label>
      </div>
      <p v-if="editingTpl._isNewDraft" class="scope-note">草稿尚未关联设备。请先测包，保存并启用后再到设备台账中绑定。</p>
      <details v-else-if="impact && canEditNocodeConfig" class="advanced-accordion impact">
        <summary>
          保存影响预览 · {{ impact.devices.length }} 台设备，{{ impact.mappings.length }} 条映射，{{ impact.widgets.length }} 个页面组件
          <span v-if="impact.controls" class="badge badge-warn">{{ impact.controls }} 个控制按钮需重新绑定</span>
          <span v-if="impact.invalid" class="badge badge-warn">{{ impact.invalid }} 条映射将失效</span>
        </summary>
        <div class="accordion-body">
          <p>按当前账号已加载的台账、映射和已保存页面统计。保存后修订号递增，旧版固定按钮将锁定。</p>
          <p v-if="!editingTpl.isActive || impact.versionChanged">停用模板或变更协议结构后，原设备的绑定将无法继续使用。</p>
          <ul>
            <li v-for="device in impact.devices" :key="device.id">{{ device.siteGroup || '待认领' }} · {{ device.name }}（{{ device.deviceAddr }}）</li>
            <li v-for="mapping in impact.mappings" :key="mapping.id">
              {{ mapping.targetTable }}.{{ mapping.targetColumn }} ← 0x{{ mapping.cmdHex }} / {{ mapping.fieldKey }} · {{ mapping.valid ? '请核对字段含义与单位' : '映射失效' }}
            </li>
            <li v-for="item in impact.widgets" :key="item.key">{{ item.label }} · {{ item.control ? '需重新绑定' : '请核对测点与单位' }}</li>
          </ul>
        </div>
      </details>
      <!-- Command Type Selector Bar -->
      <div class="cmd-selector-bar">
        <div class="cmd-pills">
          <button
            v-for="(cmd, cIdx) in editingTpl.commands"
            :key="cIdx"
            type="button"
            class="cmd-pill"
            :class="{ active: activeCmdIdx === cIdx }"
            @click="activeCmdIdx = cIdx"
          >
            <span>{{ cmd.name }}</span>
            <span class="cmd-count">{{ cmd.slots?.length || 0 }} 项</span>
          </button>
          <button
            type="button"
            class="btn btn-sm"
            :disabled="!canEditNocodeConfig"
            @click="addCommand"
          >
            + 新增指令类型
          </button>
        </div>
      </div>

      <!-- Active Command Fields & Balanced 8-Column Data-Slot Table -->
      <div v-if="activeCommand" class="cmd-editor-panel">
        <div class="cmd-basic-row">
          <div class="form-field" style="min-width: 220px; flex: 1">
            <label>指令业务名称</label>
            <input
              class="input"
              v-model="activeCommand.name"
              :disabled="!canEditNocodeConfig"
              placeholder="例如：周期数据上报"
            />
          </div>
          <div class="form-field" style="min-width: 175px">
            <label>通讯方向</label>
            <select class="select" v-model="activeCommand.direction" :disabled="!canEditNocodeConfig" @change="onDirectionChanged">
              <option value="uplink">设备主动上报</option>
              <option value="downlink">平台远程控制下发</option>
              <option value="receipt">设备执行结果回执</option>
            </select>
          </div>
          <div class="form-field" style="width: 130px">
            <label>指令编号 (Hex)</label>
            <input
              class="input code-text"
              v-model="activeCommand.cmdHex"
              :disabled="!canEditNocodeConfig"
              maxlength="4"
            />
          </div>
          <div v-if="activeCommand.direction === 'downlink' && editingTpl.versionType === '14+4N'" class="form-field">
            <label>配对回执编号</label>
            <input class="input code-text" :disabled="!canEditNocodeConfig" v-model.trim="activeCommand.pairedCmdHex" placeholder="如 0x8101" />
          </div>
          <div class="add-slot-btn-wrap">
            <button
              type="button"
              class="btn btn-success"
              :disabled="!canEditNocodeConfig"
              @click="addSlot"
            >
              + 添加数据项
            </button>
            <button class="btn btn-sm btn-danger" type="button" :disabled="!canEditNocodeConfig" @click="removeCommand">移除指令</button>
          </div>
        </div>

        <label v-if="activeCommand.direction === 'uplink'" class="checkbox-inline event-option">
          <input type="checkbox" v-model="activeCommand.eventOnly" :disabled="!canEditNocodeConfig" />
          仅作事件上报。突发告警可更新测点，常规签到时间和失联判定时间保持不变。
        </label>

        <div class="table-wrap slots-table-wrap">
          <table class="data-table slots-data-table">
            <thead>
              <tr>
                <th style="width: 62px">顺序</th>
                <th style="width: 152px">数据项中文名称</th>
                <th style="width: 162px">内部英文标识</th>
                <th style="width: 152px">数值类型</th>
                <th style="width: 84px">换算倍率</th>
                <th style="width: 96px">计量单位</th>
                <th>{{ activeCommand.direction === 'downlink' ? '控制控件与范围约束' : '位置坐标设置' }}</th>
                <th style="width: 72px; text-align: right">操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="(slot, sIdx) in activeCommand.slots" :key="sIdx">
                <td class="num-tabular text-muted" style="white-space: nowrap">第 {{ sIdx + 1 }} 项</td>
                <td>
                  <input
                    class="input slot-name-input"
                    v-model="slot.label"
                    :disabled="!canEditNocodeConfig"
                    placeholder="如：出水压力"
                  />
                </td>
                <td>
                  <input
                    class="input code-text field-key-input"
                    v-model="slot.fieldKey"
                    :disabled="!canEditNocodeConfig"
                    placeholder="如：pressure"
                  />
                </td>
                <td>
                  <select class="select wide-type-select" v-model="slot.dataType" :disabled="!canEditNocodeConfig">
                    <option value="float32">小数 (Float)</option>
                    <option value="uint32">整数 (Uint)</option>
                    <option value="int32">有符号整数 (Int)</option>
                  </select>
                </td>
                <td>
                  <input
                    class="input num-tabular slot-scale-input"
                    type="number"
                    step="0.01"
                    v-model.number="slot.scale"
                    :disabled="!canEditNocodeConfig"
                  />
                  <label>偏移
                    <input type="number" class="input" step="any" v-model.number="slot.offset" :disabled="!canEditNocodeConfig" />
                  </label>
                </td>
                <td>
                  <input
                    class="input slot-unit-input"
                    v-model="slot.unit"
                    :disabled="!canEditNocodeConfig"
                    placeholder="如 MPa"
                  />
                </td>
                <td>
                  <!-- Downlink Control Slot Constraints: controlWidget/controlKind, min, max, enumLabels -->
                  <div v-if="activeCommand.direction === 'downlink'" class="ctrl-constraints-cell">
                    <select
                      class="select ctrl-widget-select"
                      :value="getSlotControlWidget(slot)"
                      :disabled="!canEditNocodeConfig"
                      @change="setSlotControlWidget(slot, $event.target.value)"
                    >
                      <option value="number">数值设定</option>
                      <option value="switch">开关量 (0/1)</option>
                    </select>
                    <template v-if="getSlotControlWidget(slot) === 'switch'">
                      <input
                        class="input ctrl-enum-input"
                        :value="getSlotEnumLabel(slot, '0')"
                        :disabled="!canEditNocodeConfig"
                        placeholder="0: 停机"
                        title="开关值 0 显示标签"
                        @input="setSlotEnumLabel(slot, '0', $event.target.value)"
                      />
                      <input
                        class="input ctrl-enum-input"
                        :value="getSlotEnumLabel(slot, '1')"
                        :disabled="!canEditNocodeConfig"
                        placeholder="1: 启动"
                        title="开关值 1 显示标签"
                        @input="setSlotEnumLabel(slot, '1', $event.target.value)"
                      />
                    </template>
                    <template v-else>
                      <input
                        class="input num-tabular ctrl-bound-input"
                        type="number"
                        step="any"
                        :value="slot.min ?? ''"
                        :disabled="!canEditNocodeConfig"
                        placeholder="最小值"
                        title="允许下发最小值 (min)"
                        @input="setSlotBound(slot, 'min', $event.target.value)"
                      />
                      <span class="bound-sep">~</span>
                      <input
                        class="input num-tabular ctrl-bound-input"
                        type="number"
                        step="any"
                        :value="slot.max ?? ''"
                        :disabled="!canEditNocodeConfig"
                        placeholder="最大值"
                        title="允许下发最大值 (max)"
                        @input="setSlotBound(slot, 'max', $event.target.value)"
                      />
                    </template>
                  </div>

                  <!-- Uplink / Receipt GPS Coordinate Settings -->
                  <div v-else class="gps-settings-cell">
                    <select class="select gps-role-select" v-model="slot.gpsRole" :disabled="!canEditNocodeConfig">
                      <option value="none">普通监测数值</option>
                      <option value="lon">设备经度坐标</option>
                      <option value="lat">设备纬度坐标</option>
                    </select>
                    <select
                      v-if="slot.gpsRole && slot.gpsRole !== 'none'"
                      class="select gps-sub-select"
                      v-model="slot.gpsFormat"
                      :disabled="!canEditNocodeConfig"
                    >
                      <option value="float_deg">十进制度数</option>
                      <option value="ddmm">度分格式 (DDMM)</option>
                    </select>
                    <select
                      v-if="slot.gpsRole && slot.gpsRole !== 'none'"
                      class="select gps-sub-select"
                      v-model="slot.coordSystem"
                      :disabled="!canEditNocodeConfig"
                    >
                      <option value="WGS84">标准 WGS-84</option>
                      <option value="GCJ02">国测局坐标转换</option>
                      <option value="BD09">百度坐标转换</option>
                    </select>
                  </div>
                  <label v-if="activeCommand.direction === 'downlink'">
                    回读字段
                    <input class="input" v-model.trim="slot.ackFieldKey" :disabled="!canEditNocodeConfig" placeholder="回执中的标识" />
                  </label>
                </td>
                <td style="text-align: right; white-space: nowrap">
                  <button
                    type="button"
                    class="btn btn-xs btn-danger"
                    :disabled="!canEditNocodeConfig"
                    @click="removeSlot(sIdx)"
                  >
                    删除
                  </button>
                </td>
              </tr>
              <tr v-if="!activeCommand.slots?.length">
                <td colspan="8" class="empty-msg">当前指令尚未添加数据项</td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>

      <!-- Folded Low-Level Framing Parameters Accordion -->
      <details class="advanced-accordion">
        <summary>高级通讯帧参数（帧头、帧尾、校验算法与字节顺序 — 技术人员可展开查看）</summary>
        <div class="accordion-body form-grid">
          <div class="form-field">
            <label>协议结构版本</label>
            <select class="select" v-model="editingTpl.versionType" :disabled="!canEditNocodeConfig">
              <option value="14+4N">新版标准协议 14+4N（带帧长与回执序号）</option>
              <option value="10+4N">老设备兼容协议 10+4N（按固定项数识别）</option>
            </select>
          </div>
          <div class="form-field">
            <label>起始帧头标识 (Hex)</label>
            <input class="input code-text" v-model="editingTpl.headerHex" :disabled="!canEditNocodeConfig" maxlength="4" />
          </div>
          <div class="form-field">
            <label>结束帧尾标识 (Hex)</label>
            <input class="input code-text" v-model="editingTpl.tailHex" :disabled="!canEditNocodeConfig" maxlength="4" />
          </div>
          <div class="form-field">
            <label>多字节排列顺序</label>
            <select class="select" v-model="editingTpl.endianness" :disabled="!canEditNocodeConfig">
              <option value="little">小端字节序（低位在前 · 推荐）</option>
              <option value="big">大端字节序（高位在前）</option>
            </select>
          </div>
          <div class="form-field">
            <label>数据完整性校验算法</label>
            <select class="select" v-model="editingTpl.checksumAlgo" :disabled="!canEditNocodeConfig">
              <option value="CRC16-MODBUS">CRC16 工业标准校验 (Modbus)</option>
              <option value="CRC16-CCITT">CRC16 通讯校验 (CCITT)</option>
              <option value="SUM16">16位累加和校验 (SUM16)</option>
              <option value="XOR16">双字节异或校验 (XOR16)</option>
            </select>
          </div>
        </div>
      </details>
      </template>
    </section>

    <!-- ==================== 2. 报文在线解析测试 ==================== -->
    <section v-else-if="activeSubTab === 'tester'" class="tester-stack">
      <div class="card">
        <div class="card-header">
          <div>
            <h2 class="card-title">设备报文在线解析与校验测试</h2>
            <div class="card-subtitle">粘贴现场设备抓包数据，或点击下方示例调用服务端真实解析引擎校验数值与经纬度</div>
          </div>
          <button type="button" class="btn btn-primary" :disabled="previewLoading || !editingTpl.id || !rawHexInput.trim()" @click="runHexPreview">
            {{ previewLoading ? '正在解析...' : '开始解析验证' }}
          </button>
        </div>

        <div v-if="!editingTpl.id" class="readonly-hint-banner">请先在协议设置中选择或创建模板。</div>
        <div class="preset-bar">
          <span class="preset-label">快速填入示例：</span>
          <button
            v-for="preset in presets"
            :key="preset.key"
            type="button"
            class="btn btn-sm"
            :class="{ 'btn-primary': activePresetKey === preset.key }"
            @click="applyPreset(preset)"
          >
            {{ preset.label }}
          </button>
        </div>

        <div class="form-field">
          <label>待测试十六进制报文内容</label>
          <textarea
            class="textarea code-text"
            rows="3"
            v-model="rawHexInput"
            placeholder="粘贴十六进制字节串，例如 AA 55 ..."
          ></textarea>
        </div>

        <div v-if="previewError" class="result-status-banner is-fail" style="margin-top: 14px; margin-bottom: 0">
          解析请求失败：{{ previewError }}
        </div>
      </div>

      <!-- Human-Readable Decoded Result Card -->
      <div v-if="previewResult" class="card">
        <div
          class="result-status-banner"
          :class="
            previewResult.valid
              ? 'is-pass'
              : previewResult.recoveredAfterSliding
                ? 'is-recovered'
                : 'is-fail'
          "
        >
          <div class="banner-main">
            <strong v-if="previewResult.valid">
              校验通过 √ · 已成功解析出 {{ previewResult.frames.length }} 帧完整设备数据
            </strong>
            <strong v-else-if="previewResult.recoveredAfterSliding">
              异常自动恢复成功 √ · 检测到前段含有损坏数据，系统已逐字节滑动重同步并完整恢复后续正常报文
            </strong>
            <strong v-else>
              报文校验未通过 · 请核对协议模板或检查数据是否完整
            </strong>
          </div>
          <ul v-if="previewResult.anomalies?.length" class="anomaly-explain-list">
            <li v-for="(anom, idx) in previewResult.anomalies" :key="idx">
              {{ friendlyAnomalyExplain(anom) }}
            </li>
          </ul>
        </div>

        <template v-if="previewResult.primary">
          <div class="decoded-summary-grid">
            <div class="d-sum-item">
              <span>设备编号</span>
              <strong class="code-text">{{ previewResult.primary.deviceAddr }}</strong>
            </div>
            <div class="d-sum-item">
              <span>报文业务类型</span>
              <strong>{{ previewResult.primary.cmdName }}</strong>
            </div>
            <div class="d-sum-item">
              <span>回执确认序号</span>
              <strong class="num-tabular">
                {{ previewResult.versionType === '14+4N' ? `第 ${previewResult.primary.seqId} 号` : '无（老协议 10+4N）' }}
              </strong>
            </div>
            <div class="d-sum-item">
              <span>数据完整性校验</span>
              <strong class="text-green">校验一致 √</strong>
            </div>
          </div>

          <div v-if="previewResult.primary.wgs84" class="gps-decoded-banner num-tabular">
            <span>解析出 WGS-84 标准地理坐标：</span>
            <strong>
              东经 {{ previewResult.primary.wgs84.lon }}°，北纬 {{ previewResult.primary.wgs84.lat }}°
            </strong>
            <span class="gps-tag">源基准 {{ previewResult.primary.wgs84.sourceSystem }} → WGS-84</span>
          </div>

          <div v-if="previewResult.primary.decodedFields?.length" class="table-wrap" style="margin-top: 16px">
            <table class="data-table">
              <thead>
                <tr>
                  <th>顺序</th>
                  <th>数据项名称</th>
                  <th>解析结果</th>
                  <th>数值类型</th>
                  <th>内部标识</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="f in previewResult.primary.decodedFields" :key="f.slotIndex">
                  <td class="num-tabular text-muted">第 {{ f.slotIndex + 1 }} 项</td>
                  <td class="cell-bold">{{ f.label }}</td>
                  <td class="num-tabular decoded-highlight">
                    <strong>{{ f.value }}</strong>
                    <span v-if="f.unit" class="unit-label">{{ f.unit }}</span>
                  </td>
                  <td>{{ friendlySlotType(f.dataType) }}</td>
                  <td class="code-text text-muted">{{ f.fieldKey }}</td>
                </tr>
              </tbody>
            </table>
          </div>

          <details class="advanced-accordion" style="margin-top: 18px">
            <summary>查看底层字节拆解明细（供通讯联调核对字节位置）</summary>
            <div class="accordion-body byte-cards-grid">
              <div
                v-for="(seg, idx) in previewResult.primary.segments"
                :key="idx"
                class="byte-seg-card"
              >
                <div class="byte-card-head">
                  <span class="byte-title">{{ seg.name }}</span>
                  <span class="byte-pos code-text">字节 {{ seg.range }}</span>
                </div>
                <div class="byte-hex code-text">{{ seg.hex }}</div>
                <div class="byte-meaning">{{ seg.meaning }}</div>
              </div>
            </div>
          </details>
        </template>
      </div>
    </section>

    <!-- ==================== 3. 控制回执与异常日志 ==================== -->
    <section v-else-if="activeSubTab === 'logs'" class="card">
      <div class="card-header">
        <div class="log-type-pills">
          <button
            type="button"
            class="pill-btn"
            :class="{ active: activeLogTab === 'commands' }"
            @click="activeLogTab = 'commands'"
          >
            远程控制回执记录
          </button>
          <button
            type="button"
            class="pill-btn"
            :class="{ active: activeLogTab === 'anomalies' }"
            @click="activeLogTab = 'anomalies'"
          >
            通信异常记录
          </button>
        </div>

        <button type="button" class="btn btn-sm" @click="refreshAuditLogs">刷新记录</button>
      </div>

      <div class="scope-row" style="margin-bottom: 12px">
        <button class="btn btn-xs" :disabled="auditLoading || auditPage === 1" @click="goToAuditPage(auditPage - 1)">上一页</button>
        <span>第 {{ auditPage }} 页</span>
        <button class="btn btn-xs" :disabled="auditLoading || !hasMoreAudit" @click="goToAuditPage(auditPage + 1)">下一页</button>
      </div>
      <!-- Command Receipts Table -->
      <div v-if="activeLogTab === 'commands'" class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th>发送时间</th>
              <th>设备编号</th>
              <th>协议</th>
              <th>控制操作内容</th>
              <th>请求号 / 追踪码</th>
              <th>执行回执状态</th>
              <th>操作人</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="cmd in displayedAuditRows" :key="cmd.commandUid || cmd.id">
              <td class="num-tabular">{{ formatDateTime(cmd.issuedAt) }}</td>
              <td class="code-text cell-bold">{{ cmd.deviceAddr }}</td>
              <td><span class="badge badge-offline">{{ cmd.protocolVersion }}</span></td>
              <td>{{ cmd.actionLabel }}</td>
              <td class="code-text">
                {{ cmd.seqId > 0 ? `#${cmd.seqId}` : '-' }}
                <span class="text-muted">({{ String(cmd.commandUid || '').slice(-6) }})</span>
              </td>
              <td>
                <span class="badge" :class="receiptBadge(cmd.receiptStatus)">
                  {{ formatReceiptBadgeText(cmd) }}
                </span>
              </td>
              <td>{{ cmd.issuedBy || '-' }}</td>
            </tr>
            <tr v-if="displayedAuditRows.length === 0">
              <td colspan="7" class="empty-msg">暂无远程控制操作记录</td>
            </tr>
          </tbody>
        </table>
      </div>

      <!-- Frame Anomaly Recovery Logs Table -->
      <div v-else class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th>发生时间</th>
              <th>通讯来源</th>
              <th>异常类型</th>
              <th>系统自动处理结果</th>
              <th>原始异常数据片段</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="anom in displayedAuditRows" :key="anom.id">
              <td class="num-tabular">{{ formatDateTime(anom.occurredAt) }}</td>
              <td class="code-text">{{ anom.transport }} · {{ anom.sourceAddr }}</td>
              <td>
                <span class="badge badge-warn">{{ friendlyAnomalyReason(anom.reason) }}</span>
              </td>
              <td>{{ anom.recoveryAction }}</td>
              <td class="code-text hex-snippet" :title="anom.rawHex">{{ anom.rawHex }}</td>
            </tr>
            <tr v-if="displayedAuditRows.length === 0">
              <td colspan="5" class="empty-msg">当前页无异常记录</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <!-- ==================== 4. 账号与权限 (Admin Only — #2) ==================== -->
    <section v-else-if="activeSubTab === 'users' && isAdminUser" class="card">
      <div class="card-header">
        <div>
          <h2 class="card-title">系统账号与站点权限管理</h2>
          <div class="card-subtitle">管理登录用户密码、站点数据隔离范围、远程控制授权与库表配置权限</div>
        </div>
        <div style="display: flex; gap: 10px">
          <button type="button" class="btn btn-sm" @click="loadAuthUsers">刷新列表</button>
          <button type="button" class="btn btn-primary btn-sm" :disabled="!store.authUser?.hasScopeData" @click="openCreateUserModal">+ 新增账号</button>
        </div>
      </div>

      <div class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th>登录账号</th>
              <th>显示姓名</th>
              <th>所属角色</th>
              <th>允许访问站点范围</th>
              <th>远程控制权限</th>
              <th>协议与库表修改权限</th>
              <th>账号状态</th>
              <th style="text-align: right">操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="u in store.usersList" :key="u.account">
              <td class="code-text cell-bold">{{ u.account }}</td>
              <td>{{ u.displayName }}</td>
              <td>{{ u.isAdmin ? '全局管理员' : u.role === 'viewer' ? '观察员' : '操作员' }}</td>
              <td>{{ u.scopeLabel }}</td>
              <td>{{ permissionGroups(u, 'canControl') }}</td>
              <td>{{ permissionGroups(u, 'canEditNocode') }}</td>
              <td>
                <span class="badge" :class="u.isActive ? 'badge-online' : 'badge-alarm'">
                  {{ u.isActive ? '正常启用' : '已停用' }}
                </span>
              </td>
              <td style="text-align: right">
                <button type="button" class="btn btn-xs" :disabled="!u.hasScopeData" @click="openEditUserModal(u)">编辑权限 / 重置密码</button>
              </td>
            </tr>
            <tr v-if="store.usersList.length === 0">
              <td colspan="8" class="empty-msg">正在加载账号列表...</td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>

    <!-- ==================== MODAL: 新增 / 编辑系统账号 ==================== -->
    <div v-if="showUserModal" class="modal-backdrop" @click.self="showUserModal = false">
      <div class="modal-card">
        <div class="modal-header">
          <h3>{{ isEditingUser ? `编辑账号权限 · ${userForm.account}` : '新增系统登录账号' }}</h3>
          <button type="button" class="btn btn-xs" @click="showUserModal = false">✕</button>
        </div>

        <div class="form-grid">
          <div class="form-field">
            <label>登录账号标识</label>
            <input
              class="input code-text"
              v-model.trim="userForm.account"
              :disabled="isEditingUser"
              placeholder="例如：operator_east"
            />
          </div>
          <div class="form-field">
            <label>显示姓名</label>
            <input class="input" v-model.trim="userForm.displayName" placeholder="例如：东区值班专员" />
          </div>
          <div class="form-field">
            <label>{{ isEditingUser ? '重置密码（留空则保持原密码）' : '初始登录密码' }}</label>
            <input
              class="input"
              type="password"
              v-model="userForm.password"
              autocomplete="new-password"
              :placeholder="isEditingUser ? '不修改密码请留空' : '至少 ' + store.passwordMinBytes + ' 字节'"
            />
            <span class="scope-note">生产环境至少 16 字节，请使用独立密码。</span>
          </div>
          <div class="form-field">
            <label>账号角色</label>
            <select class="select" v-model="userForm.role" @change="onRoleChanged">
              <option value="viewer">观察员（只读）</option>
              <option value="operator">操作员</option>
              <option value="global_admin">全局管理员（可管理账号）</option>
            </select>
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label>管理范围与权限</label>
            <p class="scope-note">选择全部站点不会提升账号角色。分组配置权限只允许编辑该组布局。全局配置权限还允许修改协议与表结构。</p>
            <div class="scope-row" v-for="(s, index) in userForm.scopes" :key="index">
              <select class="select" v-model="s.siteGroup" :disabled="userForm.role === 'global_admin'" aria-label="站点分组">
                <option value="" disabled>选择分组</option>
                <option v-if="userForm.scopes.length === 1" value="ALL">全部站点</option>
                <option v-for="group in siteGroups" :key="group" :value="group">{{ group }}</option>
              </select>
              <template v-if="userForm.role !== 'viewer'">
                <label class="checkbox-inline"><input type="checkbox" v-model="s.canControl" />控制</label>
                <label class="checkbox-inline"><input type="checkbox" v-model="s.canManageAssets" />台账</label>
                <label class="checkbox-inline"><input type="checkbox" v-model="s.canEditNocode" />配置</label>
                <label class="checkbox-inline"><input type="checkbox" v-model="s.canAckAlarm" />告警确认</label>
              </template>
              <button v-if="userForm.scopes.length > 1" class="btn btn-xs" @click="userForm.scopes.splice(index, 1)">移除</button>
            </div>
            <button v-if="userForm.role !== 'global_admin' && !userForm.scopes.some(s => s.siteGroup === 'ALL')"
              type="button" class="btn btn-sm" :disabled="userForm.scopes.length >= siteGroups.length" @click="addScope">+ 添加分组</button>
          </div>
          <div class="form-field" style="grid-column: 1 / -1">
            <label class="checkbox-inline">
              <input type="checkbox" v-model="userForm.isActive" />
              <span>账号启用状态（取消勾选后立即禁止登录）</span>
            </label>
          </div>
        </div>

        <div class="modal-footer">
          <button type="button" class="btn" @click="showUserModal = false">取消</button>
          <button type="button" class="btn btn-primary" :disabled="savingUser" @click="submitUserModal">
            {{ savingUser ? '保存中...' : '保存账号' }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup>
import { ref, reactive, computed, watch, onMounted } from 'vue';
import {
  store, siteGroups, loadProtocols,
  RECEIPT_META,
  isAdminUser,
  canEditNocodeConfig,
  formatReceiptBadgeText,
  apiRequest,
  previewProtocolHex,
  loadCommandAndAnomalyLogs, loadAuditPage,
  loadAuthUsers,
  pushToast,
  formatDateTime
} from '../store/platformStore.js';
import { getBuiltInHexPresets } from '../utils/protocolCodec.js';
import { copyTemplateDraft, templateImpact } from '../utils/templateImpact.js';

const activeSubTab = ref('config');
const activeLogTab = ref('commands');

const presets = computed(() => getBuiltInHexPresets(editingTpl.value.id ? [editingTpl.value] : []));
const selectedTplId = ref(store.protocols[0]?.id || '');
const editingTpl = ref(cloneTpl(store.protocols[0]));
const activeCmdIdx = ref(0);
const savingTpl = ref(false);
const impact = computed(() => templateImpact(editingTpl.value, store));
const staleDraft = computed(() => {
  const draft = editingTpl.value;
  if (!draft.id || draft._isNewDraft) return false;
  const current = store.protocols.find(p => p.id === draft.id);
  return !current || !draft.revision || current.revision !== draft.revision;
});

const activePresetKey = ref(presets.value[0]?.key || '');
const rawHexInput = ref(presets.value[0]?.hex || '');
const previewLoading = ref(false);
const previewResult = ref(null);
const previewError = ref('');

/* ---------- Admin User Management State ---------- */
const showUserModal = ref(false);
const isEditingUser = ref(false);
const savingUser = ref(false);
const userForm = reactive({
  account: '',
  displayName: '',
  password: '',
  role: 'viewer',
  scopes: [],
  isActive: true
});

function cloneTpl(tpl) {
  return JSON.parse(
    JSON.stringify(
      tpl || {
        id: '',
        name: '自定义设备通讯模板',
        versionType: '14+4N',
        specStatus: 'pending_board_lock',
        headerHex: 'AA55',
        tailHex: '55AA',
        endianness: 'little',
        checksumAlgo: 'CRC16-MODBUS',
        commands: []
      }
    )
  );
}

const activeCommand = computed(() => {
  const cmds = editingTpl.value.commands || [];
  return cmds[activeCmdIdx.value] || cmds[0] || null;
});

function friendlyTemplateTitle(p) {
  if ((p.versionType || p.version_type) === '10+4N') {
    return `老设备兼容协议 (10+4N) · ${p.name}`;
  }
  return `新版标准协议 (14+4N) · ${p.name}`;
}

function friendlySlotType(dt) {
  if (dt === 'uint32') return '整数 (Uint)';
  if (dt === 'int32') return '有符号整数 (Int)';
  return '小数 (Float)';
}

function friendlyAnomalyReason(reason) {
  const map = {
    crc_mismatch: '数据校验不一致',
    bad_length: '报文长度越界/非法',
    tail_mismatch: '结束标识不匹配',
    incomplete_half_frame: '半帧数据待补齐',
    incomplete_frame_timeout: '半帧等待超时 (500ms)',
    stale_seq_receipt: '迟到/旧请求号回执丢弃',
    unknown_cmd_10n: '未注册命令码拦截',
    slot_count_mismatch: '数据项数量不匹配'
  };
  return map[reason] || reason;
}

function friendlyAnomalyExplain(anom) {
  return anom.message || friendlyAnomalyReason(anom.reason);
}

function loadSelectedTemplate() {
  const found = store.protocols.find((p) => p.id === selectedTplId.value);
  if (found) {
    editingTpl.value = cloneTpl(found);
    activeCmdIdx.value = 0;
    previewResult.value = null;
    previewError.value = '';
    activePresetKey.value = presets.value[0]?.key || '';
    rawHexInput.value = presets.value[0]?.hex || '';
  }
}

async function retryProtocolLoad() {
  try { await loadProtocols(); }
  catch (err) { pushToast(err.message, 'error'); }
}

function discardDraft() {
  const current = store.protocols.find(p => p.id === selectedTplId.value);
  editingTpl.value = cloneTpl(current);
  if (current) loadSelectedTemplate();
  else selectedTplId.value = '';
}

function onDirectionChanged() {
  const cmd = activeCommand.value;
  cmd.eventOnly = false;
  cmd.isControl = cmd.direction === 'downlink';
  cmd.isReceipt = cmd.direction === 'receipt';
  delete cmd.pairedCmdHex;
  delete cmd.capabilities;
}

function duplicateTemplate() {
  if (!canEditNocodeConfig.value || !editingTpl.value.id) return;
  const id = 'tpl-' + crypto.getRandomValues(new Uint32Array(2)).join('-');
  startDraft(copyTemplateDraft(editingTpl.value, id));
  pushToast('已复制协议定义。副本默认停用，不含设备、凭据、权限、映射和待发指令。', 'info');
}

function createNewTemplate() {
  if (!canEditNocodeConfig.value) return;
  const newId = 'tpl-' + crypto.getRandomValues(new Uint32Array(2)).join('-');
  const fresh = {
    id: newId,
    name: `自定义设备协议 (${newId.slice(-4)})`,
    versionType: '14+4N',
    specStatus: 'pending_board_lock',
    headerHex: 'AA55',
    tailHex: '55AA',
    endianness: 'little',
    checksumAlgo: 'CRC16-MODBUS',
    isActive: true,
    _isNewDraft: true,
    commands: [
      {
        cmdHex: '0005',
        name: '扩展传感器数据上报',
        direction: 'uplink',
        expectedSlots: 1,
        slots: [{ slotIndex: 0, fieldKey: 'metric_1', label: '测点 1', dataType: 'float32', scale: 1, offset: 0, unit: '', gpsRole: 'none' }]
      }
    ]
  };
  startDraft(fresh);
  pushToast('已新建协议模板草稿，配置完成后请点击「保存配置」', 'info');
}

function startDraft(fresh) {
  previewResult.value = null;
  previewError.value = '';
  selectedTplId.value = fresh.id;
  editingTpl.value = cloneTpl(fresh);
  activePresetKey.value = presets.value[0]?.key || '';
  rawHexInput.value = presets.value[0]?.hex || '';
  activeCmdIdx.value = 0;
}

function removeCommand() {
  if (!canEditNocodeConfig.value || !activeCommand.value) return;
  editingTpl.value.commands.splice(activeCmdIdx.value, 1);
  activeCmdIdx.value = 0;
}

function addCommand() {
  if (!canEditNocodeConfig.value) return;
  editingTpl.value.commands.push({
    cmdHex: '0010',
    name: '新增数据指令',
    direction: 'uplink',
    expectedSlots: 1,
    slots: [
      {
        slotIndex: 0,
        fieldKey: 'metric_0',
        label: '新增监测项',
        dataType: 'float32',
        scale: 1,
        offset: 0,
        unit: '',
        gpsRole: 'none',
        gpsFormat: 'float_deg',
        coordSystem: 'WGS84'
      }
    ]
  });
  activeCmdIdx.value = editingTpl.value.commands.length - 1;
}

function getSlotControlWidget(slot) {
  const raw = String(slot?.controlWidget || slot?.controlKind || '').toLowerCase();
  if (raw === 'switch' || raw === 'number') return raw;
  return String(slot?.fieldKey || '').toLowerCase().includes('switch') ? 'switch' : 'number';
}

function setSlotControlWidget(slot, val) {
  slot.controlWidget = val;
  slot.controlKind = val;
  if (val === 'switch') {
    slot.min = 0;
    slot.max = 1;
    if (!slot.enumLabels || typeof slot.enumLabels !== 'object') {
      slot.enumLabels = { '0': '停机', '1': '启动' };
    }
  }
}

function getSlotEnumLabel(slot, key) {
  return slot?.enumLabels?.[key] ?? '';
}

function setSlotEnumLabel(slot, key, text) {
  if (!slot.enumLabels || typeof slot.enumLabels !== 'object') {
    slot.enumLabels = { '0': '停机', '1': '启动' };
  }
  slot.enumLabels = { ...slot.enumLabels, [key]: text };
}

function setSlotBound(slot, field, rawVal) {
  if (rawVal === '' || rawVal === null || rawVal === undefined) {
    slot[field] = null;
    return;
  }
  const num = Number(rawVal);
  slot[field] = Number.isFinite(num) ? num : null;
}

function addSlot() {
  if (!canEditNocodeConfig.value || !activeCommand.value) return;
  const idx = activeCommand.value.slots.length;
  const isDownlink = activeCommand.value.direction === 'downlink';
  activeCommand.value.slots.push({
    slotIndex: idx,
    fieldKey: `field_${idx + 1}`,
    label: isDownlink ? `控制参数 ${idx + 1}` : `监测数据项 ${idx + 1}`,
    dataType: 'float32',
    scale: 1,
    offset: 0,
    unit: '',
    controlWidget: isDownlink ? 'number' : undefined,
    controlKind: isDownlink ? 'number' : undefined,
    min: null,
    max: null,
    gpsRole: 'none',
    gpsFormat: 'float_deg',
    coordSystem: 'WGS84'
  });
  activeCommand.value.expectedSlots = activeCommand.value.slots.length;
}

function removeSlot(sIdx) {
  if (!canEditNocodeConfig.value || !activeCommand.value) return;
  activeCommand.value.slots.splice(sIdx, 1);
  activeCommand.value.slots.forEach((s, idx) => {
    s.slotIndex = idx;
  });
  activeCommand.value.expectedSlots = activeCommand.value.slots.length;
}

async function saveTemplate() {
  if (!canEditNocodeConfig.value || savingTpl.value || staleDraft.value || store.protocolsError) return;
  savingTpl.value = true;
  try {
    if (!editingTpl.value.name?.trim()) throw new Error('请填写模板名称');
    const used = new Set();
    for (const c of editingTpl.value.commands) {
      if (!/^[0-9a-f]{1,4}$/i.test(c.cmdHex)) throw new Error('请填写合法十六进制命令码');
      c.cmdHex = c.cmdHex.toUpperCase().padStart(4, '0');
      if (used.has(c.cmdHex)) throw new Error('命令编号不能重复');
      used.add(c.cmdHex);
      const fields = new Set(c.slots.map(s => s.fieldKey.trim()));
      if (fields.size !== c.slots.length || fields.has('')) throw new Error('字段标识不能为空或重复');
      c.isControl = c.direction === 'downlink';
      c.isReceipt = c.direction === 'receipt';
      c.eventOnly = c.direction === 'uplink' && c.eventOnly === true;
      if (!c.isControl) delete c.capabilities;
      if (c.direction === 'uplink') delete c.pairedCmdHex;
      const isDownlink = c.direction === 'downlink';
      const slots = (c.slots || []).map((s, idx) => {
        const widget = isDownlink ? getSlotControlWidget(s) : undefined;
        if (!Number.isFinite(s.scale) || !s.scale || !Number.isFinite(s.offset ?? 0)) throw new Error('请提供非零倍率和有效偏移');
        const parsedMin = s.min === '' || s.min === null || s.min === undefined ? null : Number(s.min);
        const parsedMax = s.max === '' || s.max === null || s.max === undefined ? null : Number(s.max);
        return {
          ...s,
          slotIndex: idx,
          fieldKey: s.fieldKey.trim(),
          key: s.fieldKey.trim(),
          ackFieldKey: isDownlink ? s.ackFieldKey : undefined,
          name: s.label,
          controlWidget: widget || undefined,
          controlKind: widget || undefined,
          min: Number.isFinite(parsedMin) ? parsedMin : null,
          max: Number.isFinite(parsedMax) ? parsedMax : null,
          enumLabels: s.enumLabels && Object.keys(s.enumLabels).length ? { ...s.enumLabels } : undefined
        };
      });
      c.slots = slots;
      c.fields = slots;
      c.expectedSlots = slots.length;
      c.slotCount = slots.length;
      c.expectedN = slots.length;
    }
    const isNewDraft = Boolean(editingTpl.value._isNewDraft);
    const cleanBody = cloneTpl(editingTpl.value);
    delete cleanBody._isNewDraft;
    cleanBody.isActive = cleanBody.isActive !== false;

    if (!isNewDraft) {
      await apiRequest(`/api/v1/protocols/${encodeURIComponent(cleanBody.id)}`, {
        method: 'PUT',
        body: cleanBody
      });
    } else {
      await apiRequest('/api/v1/protocols', {
        method: 'POST',
        body: cleanBody
      });
    }
    await loadProtocols();
    loadSelectedTemplate();
    pushToast('协议模板已保存', 'success');
    if (rawHexInput.value) await runHexPreview();
  } catch (err) {
    if (err.payload?.code === 'TEMPLATE_STALE') await retryProtocolLoad();
    pushToast(`保存失败：${err.message}`, 'error');
  } finally {
    savingTpl.value = false;
  }
}

async function applyPreset(preset) {
  activePresetKey.value = preset.key;
  rawHexInput.value = preset.hex;
  await runHexPreview();
}

async function runHexPreview() {
  previewLoading.value = true;
  previewError.value = '';
  try {
    previewResult.value = await previewProtocolHex(rawHexInput.value, editingTpl.value);
  } catch (err) {
    previewError.value = err.message || '服务端报文预览调用失败';
    previewResult.value = null;
  } finally {
    previewLoading.value = false;
  }
}

const auditPageSize = 30;
const auditPage = ref(1);
const auditLoading = ref(false);
const auditHistory = ref({ rows: [], more: false });
const recentAudit = computed(() => activeLogTab.value === 'commands' ? store.commandLogs : store.anomalyLogs);
const displayedAuditRows = computed(() => auditPage.value === 1 ? recentAudit.value.slice(0, auditPageSize) : auditHistory.value.rows);
const hasMoreAudit = computed(() => auditPage.value === 1 ? recentAudit.value.length > auditPageSize : auditHistory.value.more);
watch(activeLogTab, () => { auditPage.value = 1; });
async function goToAuditPage(page) {
  if (page === 1) { auditPage.value = 1; return; }
  const kind = activeLogTab.value;
  auditLoading.value = true;
  try {
    const history = await loadAuditPage(kind, (page - 1) * auditPageSize, auditPageSize);
    if (kind === activeLogTab.value) {
      auditHistory.value = history;
      auditPage.value = page;
    }
  } catch (err) {
    pushToast(err.message, 'error');
  } finally {
    auditLoading.value = false;
  }
}

async function refreshAuditLogs() {
  try {
    await loadCommandAndAnomalyLogs();
    auditPage.value = 1;
    pushToast('已刷新最新控制回执与异常日志', 'info');
  } catch (err) { pushToast(err.message, 'error'); }
}

function receiptBadge(status) {
  return RECEIPT_META[status]?.badgeClass || 'badge-offline';
}

/* ---------- Admin User Management Actions ---------- */
async function openUsersSubTab() {
  activeSubTab.value = 'users';
  await loadAuthUsers().catch((err) => pushToast(`加载账号列表失败：${err.message}`, 'error'));
}

function permissionGroups(user, key) {
  return user.scopes.filter(s => s[key]).map(s => s.siteGroup === 'ALL' ? '全部站点' : s.siteGroup).join('、') || '无';
}

function newScope(siteGroup = '') {
  return { siteGroup, canControl: false, canManageAssets: false, canEditNocode: false, canAckAlarm: false };
}

function addScope() {
  userForm.scopes.push(newScope(siteGroups.value.find(g => !userForm.scopes.some(s => s.siteGroup === g))));
}

function onRoleChanged() {
  if (userForm.role === 'global_admin') {
    userForm.scopes = [{ siteGroup: 'ALL', canControl: true, canManageAssets: true, canEditNocode: true, canAckAlarm: true }];
  } else {
    userForm.scopes = userForm.scopes.map(s => newScope(s.siteGroup));
  }
}

function openCreateUserModal() {
  isEditingUser.value = false;
  Object.assign(userForm, { account: '', displayName: '', password: '', role: 'viewer', scopes: [newScope()], isActive: true });
  showUserModal.value = true;
}

function openEditUserModal(u) {
  isEditingUser.value = true;
  Object.assign(userForm, {
    account: u.account,
    displayName: u.displayName,
    password: '',
    role: u.role === 'site_operator' ? 'operator' : u.role,
    scopes: u.scopes.length ? u.scopes.map(s => ({ ...s })) : [newScope()],
    isActive: u.isActive
  });
  showUserModal.value = true;
}

async function submitUserModal() {
  if (!isAdminUser.value) return;
  if (!store.authUser?.hasScopeData) return pushToast('当前网关不支持分组权限，请同步升级网关', 'error');
  if (!userForm.account || !userForm.displayName) {
    pushToast('请填写登录账号和显示姓名', 'error');
    return;
  }
  if (!isEditingUser.value && !userForm.password) {
    pushToast('请为新账号设置初始登录密码', 'error');
    return;
  }
  if (userForm.password && new TextEncoder().encode(userForm.password.trim()).length < store.passwordMinBytes) {
    return pushToast('新密码至少需要 ' + store.passwordMinBytes + ' 字节', 'error');
  }
  savingUser.value = true;
  try {
    const groups = userForm.scopes.map(s => s.siteGroup);
    if (!groups.length || groups.some(g => !g) || new Set(groups).size !== groups.length ||
        (groups.length > 1 && groups.includes('ALL'))) throw new Error('请选择有效且不重复的分组');
    const body = {
      account: userForm.account,
      displayName: userForm.displayName,
      role: userForm.role,
      scopes: userForm.scopes,
      isActive: userForm.isActive,
      ...(userForm.password ? { password: userForm.password } : {})
    };
    if (isEditingUser.value) {
      await apiRequest(`/api/v1/auth/users/${encodeURIComponent(userForm.account)}`, {
        method: 'PATCH',
        body
      });
    } else {
      await apiRequest('/api/v1/auth/users', {
        method: 'POST',
        body
      });
    }
    await loadAuthUsers();
    showUserModal.value = false;
    pushToast('账号权限已保存', 'success');
  } catch (err) {
    pushToast(`保存账号失败：${err.message}`, 'error');
  } finally {
    savingUser.value = false;
  }
}

watch(
  () => store.protocols,
  (newProtos) => {
    const found = newProtos.find(p => p.id === selectedTplId.value) ||
      (!selectedTplId.value ? newProtos[0] : null);
    // A refresh after reconnect must not overwrite local edits or silently
    // upgrade their revision. Keep the old draft available to copy.
    if (editingTpl.value.id) return;
    selectedTplId.value = found?.id || '';
    editingTpl.value = cloneTpl(found);
    activeCmdIdx.value = 0;
    previewResult.value = null;
    const activePreset = presets.value[0];
    if (activePreset) {
      rawHexInput.value = activePreset.hex;
      runHexPreview();
    }
  }
);

onMounted(() => {
  if (editingTpl.value.id && rawHexInput.value) runHexPreview();
});
</script>

<style scoped>
.event-option { margin-bottom: 16px; line-height: 1.5; }
.impact { margin-bottom: 14px; }
.impact .accordion-body { max-height: 230px; overflow: auto; font-size: 13px; }
.impact ul { padding-left: 20px; line-height: 1.8; }
.scope-note { margin: 0; font-size: 12px; color: var(--text-muted); }
.scope-row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.scope-row select { width: auto; max-width: 175px; }
.scope-row label { white-space: nowrap; }
.access-settings-page {
  display: flex;
  flex-direction: column;
  gap: 18px;
  min-width: 0;
  max-width: 100%;
}

.subnav-row {
  display: flex;
  align-items: center;
  min-width: 0;
  max-width: 100%;
}

.tpl-toolbar {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
}

.tpl-select {
  width: auto;
  min-width: 280px;
}

.readonly-hint-banner {
  padding: 10px 14px;
  margin-bottom: 14px;
  border-radius: var(--radius-sm);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  color: var(--text-secondary);
  font-size: 13px;
}

.cmd-selector-bar {
  margin-bottom: 16px;
}

.cmd-pills {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}

.cmd-pill {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  padding: 8px 14px;
  border-radius: 8px;
  border: 1px solid var(--border-light);
  background: var(--bg-subtle);
  color: var(--text-secondary);
  font-family: inherit;
  font-size: 13.5px;
  font-weight: 500;
  cursor: pointer;
  transition: all 0.14s ease;
}

.cmd-pill:hover {
  border-color: #93c5fd;
  color: var(--text-primary);
}

.cmd-pill.active {
  background: var(--primary-soft);
  border-color: var(--primary);
  color: var(--primary);
  font-weight: 600;
}

.cmd-count {
  font-size: 12px;
  padding: 1px 7px;
  border-radius: 999px;
  background: #ffffff;
  border: 1px solid var(--border-light);
}

.cmd-editor-panel {
  padding: 18px;
  border-radius: var(--radius-md);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
}

.cmd-basic-row {
  display: flex;
  align-items: flex-end;
  gap: 14px;
  margin-bottom: 16px;
  flex-wrap: wrap;
}

.add-slot-btn-wrap {
  margin-left: auto;
}

.slots-data-table th,
.slots-data-table td {
  padding: 10px 8px;
}

.slots-data-table .input,
.slots-data-table .select {
  padding: 6px 8px;
  font-size: 13.5px;
}

.slot-name-input {
  width: 136px;
}

.field-key-input {
  width: 146px;
}

.wide-type-select {
  min-width: 136px;
  width: 136px;
}

.slot-scale-input {
  width: 68px;
}

.slot-unit-input {
  width: 80px;
}

.gps-settings-cell,
.ctrl-constraints-cell {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
}

.ctrl-widget-select {
  width: 112px;
}

.ctrl-bound-input {
  width: 72px;
}

.ctrl-enum-input {
  width: 76px;
}

.bound-sep {
  color: var(--text-muted);
  font-size: 12px;
}

.gps-role-select {
  width: auto;
  min-width: 138px;
}

.gps-sub-select {
  width: auto;
  min-width: 138px;
}

.advanced-accordion {
  margin-top: 20px;
  border: 1px solid var(--border-light);
  border-radius: var(--radius-sm);
  background: #ffffff;
  overflow: hidden;
}

.advanced-accordion summary {
  padding: 13px 18px;
  font-size: 14px;
  font-weight: 600;
  color: var(--text-secondary);
  background: var(--bg-subtle);
  cursor: pointer;
  user-select: none;
}

.advanced-accordion summary:hover {
  color: var(--primary);
}

.accordion-body {
  padding: 18px;
  border-top: 1px solid var(--border-light);
}

.tester-stack {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.preset-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  margin-bottom: 14px;
}

.preset-label {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-secondary);
}

.result-status-banner {
  padding: 14px 18px;
  border-radius: var(--radius-sm);
  margin-bottom: 16px;
  font-size: 14px;
}

.result-status-banner.is-pass {
  background: var(--green-bg);
  border: 1px solid var(--green-border);
  color: var(--green-text);
}

.result-status-banner.is-recovered {
  background: var(--amber-bg);
  border: 1px solid var(--amber-border);
  color: var(--amber-text);
}

.result-status-banner.is-fail {
  background: var(--red-bg);
  border: 1px solid var(--red-border);
  color: var(--red-text);
}

.anomaly-explain-list {
  margin: 8px 0 0;
  padding-left: 18px;
  font-size: 13px;
}

.decoded-summary-grid {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 14px;
  margin-bottom: 14px;
}

.d-sum-item {
  padding: 12px 16px;
  border-radius: var(--radius-sm);
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.d-sum-item span {
  font-size: 12.5px;
  color: var(--text-muted);
}

.d-sum-item strong {
  font-size: 15px;
  color: var(--text-primary);
}

.text-green {
  color: var(--green-text) !important;
}

.text-muted {
  color: var(--text-muted);
}

.cell-bold {
  font-weight: 600;
  color: var(--text-primary);
}

.gps-decoded-banner {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 12px 16px;
  border-radius: var(--radius-sm);
  background: var(--primary-soft);
  border: 1px solid var(--primary-border);
  color: var(--text-primary);
  font-size: 14px;
}

.gps-tag {
  font-size: 12px;
  padding: 2px 8px;
  border-radius: 999px;
  background: #ffffff;
  color: var(--primary);
  font-weight: 600;
}

.decoded-highlight strong {
  font-size: 16px;
  color: var(--primary);
}

.unit-label {
  margin-left: 4px;
  color: var(--text-secondary);
}

.byte-cards-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(225px, 1fr));
  gap: 12px;
}

.byte-seg-card {
  padding: 12px 14px;
  border-radius: 8px;
  background: var(--bg-subtle);
  border: 1px solid var(--border-light);
}

.byte-card-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  margin-bottom: 6px;
}

.byte-title {
  font-size: 13px;
  font-weight: 600;
  color: var(--text-primary);
  white-space: nowrap;
}

.byte-pos {
  font-size: 11.5px;
  color: var(--text-muted);
  white-space: nowrap;
}

.byte-hex {
  font-size: 13.5px;
  font-weight: 700;
  color: var(--primary);
  margin-bottom: 4px;
}

.byte-meaning {
  font-size: 12.5px;
  color: var(--text-secondary);
}

.log-type-pills {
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

.hex-snippet {
  max-width: 280px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--text-secondary);
}

.checkbox-inline {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: 13.5px;
  cursor: pointer;
}

.empty-msg {
  text-align: center;
  padding: 28px !important;
  color: var(--text-muted);
}

@media (max-width: 960px) {
  .decoded-summary-grid {
    grid-template-columns: repeat(2, 1fr);
  }
  .tpl-select {
    min-width: 200px;
    width: 100%;
  }
}

@media (max-width: 600px) {
  .decoded-summary-grid {
    grid-template-columns: 1fr;
  }
}
</style>
