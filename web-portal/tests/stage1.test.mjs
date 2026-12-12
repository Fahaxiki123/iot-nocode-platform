import { test, beforeEach } from 'node:test';
import assert from 'node:assert/strict';
import { render, editor, getScript } from './vueHarness.mjs';
import { createSSRApp, reactive, nextTick, effectScope } from 'vue';
import { renderToString } from 'vue/server-renderer';
import {
  store, hasScope, previewSchedule, normalizeAuthUser, formatDateTime, normalizeTerminal, normalizeAddr,
  bindingIssue, bindCommand, getTerminalControlCommands, getControlLockState,
  dispatchTerminalCommand, handleWsEvent, previewProtocolHex, loadProtocols,
  resolveTerminalMetric, refreshAllData, loadNocodeTablesAndMappings, saveLayout, selectLayoutGroup,
  connectRealtimeWs, disconnectRealtimeWs, metricTime, formatMetricNumber, loadAuditPage
} from '../src/store/platformStore.js';
import { getBuiltInHexPresets, decodeHexPreviewLocal } from '../src/utils/protocolCodec.js';

const user = {
  account: 'operator', role: 'operator', isActive: true,
  scopes: [
    { siteGroup: 'WEST', canControl: true, canEditNocode: true },
    { siteGroup: 'EAST', canControl: false, canEditNocode: false }
  ]
};
const login = () => normalizeAuthUser(user);
const online = {
  id: 7, deviceAddr: '0x009A', name: '甲', templateId: 'main', siteGroup: 'WEST',
  onlineStatus: 'online', downlinkSessionAvailable: true, protocolVersion: '14+4N'
};
function templates() {
  return [{
    id: 'main', revision: 3, isActive: true, versionType: '14+4N', name: '传感器',
    commands: ['0101', '0102'].map((cmdHex, idx) => ({
      cmdHex, direction: 'downlink', name: idx ? '定时' : '温度',
      slots: [{ fieldKey: idx ? 'timer' : 'target', dataType: 'float32', label: idx ? '定时' : '温度' }]
    }))
  }];
}

beforeEach(() => {
  Object.assign(store, {
    authUser: login(), protocols: templates(), terminals: [normalizeTerminal(online)],
    protocolsError: '', pendingTerminals: [], passwordMinBytes: 8, localPreview: false, toasts: [],
    mappings: [], nocodeTables: [], sites: [], historyByDevice: {}, authChecking: false,
    latestReceiptsByDevice: {}, commandsByUid: {}, commandLogs: [], apiConnected: true,
    wsConnected: true, layouts: { grid: null, canvas: null }, savedLayouts: [], layoutGroup: 'WEST'
  });
});

const response = (data, status = 200) => new Response(JSON.stringify(data), { status });

test('empty bootstrap renders every workspace without silently restoring sample commands', async t => {
  t.mock.method(globalThis, 'fetch', async () => response({ protocols: [] }));
  await loadProtocols();
  assert.equal(store.protocols.length, 0);
  assert.equal(getTerminalControlCommands(online).length, 0);
  store.terminals = [];
  assert.match(await render('ProtocolStudio'), /尚无协议模板/);
  assert.match(await render('GridBuilder'), /暂无已登记设备/);
  assert.match(await render('FreeCanvasScada'), /设备工艺组态/);
  assert.match(await render('OfflineGisScreen'), /位置未知/);
  assert.match(await render('NoCodeDatabase'), /历史数据查询/);
  assert.doesNotMatch(await render('TopHeader'), /href="\/nocobase\//);
});

test('local preview warning and control lock require an explicit boolean capability', async t => {
  let localPreview;
  t.mock.method(globalThis, 'fetch', async path => {
    if (path.endsWith('/health')) return response({ capabilities: { localPreview } });
    if (path.endsWith('/protocols')) return response({ protocols: templates() });
    return response([]);
  });
  for (localPreview of [undefined, true, false, 'true']) {
    await refreshAllData();
    const html = await render('TopHeader');
    assert.equal(html.includes('本机演示 · 模拟数据 · 关闭即重置'), localPreview === true);
    assert.equal(getControlLockState(online).locked, localPreview === true);
  }
});

test('C12 pin never switches to another command after command deletion, revision, replacement or disablement', async () => {
  const pin = {};
  bindCommand(pin, online, '0x0102');
  assert.equal(bindingIssue(pin, online), '');
  assert.match(await render('DynamicCommandPanel', { binding: pin, terminal: online }), /定时/);
  for (const next of [
    [], [{ ...templates()[0], isActive: false }], [{ ...templates()[0], id: 'other' }],
    [{ ...templates()[0], revision: 4 }],
    [{ ...templates()[0], commands: [{ cmdHex: '0102', direction: 'downlink', slots: [{ fieldKey: 'other' }] }] }],
    [{ ...templates()[0], commands: [templates()[0].commands[0]] }]
  ]) {
    store.protocols = next;
    const html = await render('DynamicCommandPanel', { binding: pin, terminal: online });
    assert.match(html, /重新绑定/);
    assert.doesNotMatch(html, /<button/);
  }
  store.protocols = templates();
  assert.ok(bindingIssue(pin, { ...online, id: 18 }));
  store.protocols[0].commands[1].direction = 'uplink';
  store.protocols[0].commands[1].isControl = true;
  assert.ok(bindingIssue(pin, online));
});

function globalAdmin() {
  return normalizeAuthUser({
    account: 'admin', role: 'global_admin',
    scopes: [{ siteGroup: 'ALL', canEditNocode: true, canManageAssets: true }]
  });
}

test('event-only uplink survives refresh and save, changing direction removes event metadata', async t => {
  store.authUser = globalAdmin();
  const protocol = templates()[0];
  Object.assign(protocol.commands[0], { direction: 'uplink', eventOnly: true });
  let submitted;
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    if (path.endsWith('/preview')) return response({ valid: false });
    if (init.method === 'PUT') {
      submitted = JSON.parse(init.body);
      Object.assign(protocol, submitted, { revision: protocol.revision + 1 });
    }
    return response({ protocols:[protocol] });
  });
  await loadProtocols();
  const page = await editor('ProtocolStudio');
  assert.equal(page.activeCommand.value.eventOnly, true);
  await page.saveTemplate();
  assert.equal(submitted.commands[0].eventOnly, true);
  assert.equal(submitted.revision, 3);
  assert.equal(page.editingTpl.value.revision, 4);
  page.activeCommand.value.direction = 'receipt';
  page.onDirectionChanged();
  await page.saveTemplate();
  assert.equal(submitted.commands[0].isControl, false);
  assert.equal(submitted.commands[0].isReceipt, true);
  assert.equal(submitted.commands[0].eventOnly, false);
});

test('template impact covers existing controls, readings and mappings, copies never carry bindings or credentials', async () => {
  store.authUser = globalAdmin();
  const original = store.protocols[0];
  original.authSecret = 'fixture';
  Object.assign(original.commands[0], { direction:'uplink', eventOnly:true });
  store.savedLayouts = [{ siteGroup:'WEST', layoutKey:'overview', configJson:{ widgets:[
    { id:'ctrl', cmdHex:'0102', templateId:'main' },
    { id:'chart', metricKey:'level', deviceAddr:online.deviceAddr },
    { id:'other', cmdHex:'0102', templateId:'elsewhere' }
  ] } }];
  store.mappings = [{ id:9, fieldKey:'target', cmdHex:'0101', templateId:'main', targetColumn:'level', targetTable:'readings' }];
  const page = await editor('ProtocolStudio');
  assert.equal(page.impact.value.devices.length, 1);
  assert.equal(page.impact.value.controls, 1);
  assert.equal(page.impact.value.widgets.length, 2);
  assert.equal(page.impact.value.invalid, 0);
  page.activeCommand.value.slots[0].fieldKey = 'other';
  assert.equal(page.impact.value.invalid, 1);
  page.duplicateTemplate();
  const copy = page.editingTpl.value;
  assert.notEqual(copy.id, 'main');
  assert.ok(copy._isNewDraft);
  assert.equal(copy.isActive, false);
  assert.equal(copy.authSecret, undefined);
  assert.equal(copy.revision, undefined);
  assert.equal(copy.commands[0].eventOnly, true);
  assert.equal(page.impact.value, null);
  assert.equal(original.commands[0].slots[0].fieldKey, 'target');
});

test('a deleted template is never recreated by saving a stale editor', async t => {
  store.authUser = globalAdmin();
  const page = await editor('ProtocolStudio');
  store.protocols = [];
  const fetch = t.mock.method(globalThis, 'fetch', () => assert.fail('unexpected write'));
  assert.equal(page.staleDraft.value, true);
  await page.saveTemplate();
  assert.equal(fetch.mock.callCount(),0);
});

test('production account form obeys server UTF-8 byte limit without requiring a reset for permission edits', async t => {
  store.authUser = globalAdmin();
  const saved = [];
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    if (path.endsWith('/health')) return response({capabilities:{passwordMinBytes:16}});
    if (init.method !== 'GET') saved.push(JSON.parse(init.body));
    return response([]);
  });
  await refreshAllData();
  const page = await editor('ProtocolStudio');
  page.openCreateUserModal();
  Object.assign(page.userForm, { account: 'observer', displayName:'只读账号', password:'123456789012345' });
  page.userForm.scopes[0].siteGroup = 'ALL';
  await page.submitUserModal();
  assert.equal(saved.length,0);
  assert.match(store.toasts.at(-1).message,/16 字节/);
  page.userForm.password = '测试专用ab12';
  await page.submitUserModal();
  assert.equal(saved.length,1);
  page.openEditUserModal(login());
  await page.submitUserModal();
  assert.equal(saved.length,2);
  assert.equal('password' in saved[1],false);
});

test('pending device claim retains observed address, template and original check-in, requires an explicit site', async t => {
  store.authUser = globalAdmin();
  store.sites = [{id:13,siteGroup:'WEST',projectId:10},{id:14,siteGroup:'EAST',projectId:20}];
  const pending = normalizeTerminal({ ...online, claimStatus:'pending_claim', siteGroup:'', templateRevision:3,
    lastRegularAt:'2026-12-12T00:00:00Z', lastCommAt:'2026-12-12T00:41:00Z',
    commMode:'sleep_wake', reportIntervalSec:900, maxMissedReports:2, graceSec:180 });
  store.pendingTerminals = [pending];
  const writes = [];
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    if (init.method !== 'GET') writes.push([path,JSON.parse(init.body)]);
    return response([]);
  });
  const page = await editor('NoCodeDatabase');
  assert.match(page.claimIssue({...pending,templateRevision:2}),/变更/);
  page.openTerminalEditModal(pending);
  assert.equal(page.deadlinePreview.value.deadline, formatDateTime('2026-12-12T00:48:00Z'));
  assert.equal(page.terminalForm.siteId,null);
  await page.saveTerminal();
  assert.equal(writes.length,0);
  page.terminalForm.siteId = 14;
  page.terminalForm.deviceAddr = '0x009B';
  await page.saveTerminal();
  assert.equal(writes.length,0);
  page.terminalForm.deviceAddr = pending.deviceAddr;
  await page.saveTerminal();
  assert.equal(writes.length,1);
  assert.equal(writes[0][0], '/api/v1/ledgers/terminals/7/claim');
  assert.equal(writes[0][1].siteId,14);
  assert.equal(writes[0][1].templateId,'main');
});

test('removing a selected command does not select its neighbour and same-size slot changes erase prior inputs', async () => {
  const panel = await getScript('DynamicCommandPanel');
  const scope = effectScope();
  try {
    const props = reactive({ terminal: normalizeTerminal(online) });
    const state = scope.run(() => panel.setup(props, { expose() {} }));
    state.selectedCmdHex.value = '0102';
    await nextTick();
    state.slotInputs.value[0] = 15;
    store.protocols[0].commands[1].slots[0].fieldKey = 'new_target';
    await nextTick();
    assert.deepEqual(state.slotInputs.value, ['']);
    store.protocols[0].commands.pop();
    await nextTick();
    assert.equal(state.selectedCmdHex.value, '');
    assert.equal(state.activeCmd.value, null);
  } finally {
    scope.stop();
  }
});

test('group rights, unavailable sessions, pending claim and scheduled sleep are independent', async t => {
  assert.equal(hasScope('WEST', 'canControl'), true);
  assert.equal(hasScope('EAST', 'canControl'), false);
  assert.equal(hasScope('OTHER', 'canControl'), false);
  assert.equal(normalizeAuthUser({ ...user, scopes: [{ siteGroup: 'ALL' }] }).isAdmin, false);
  assert.equal(getControlLockState(online).locked, false);
  for (const patch of [{ siteGroup: 'EAST' }, { claimStatus: 'pending_claim' },
    { downlinkSessionAvailable: false }, { onlineStatus: 'sleeping' }, { templateId: 'unknown' }]) {
    assert.equal(getControlLockState({ ...online, ...patch }).locked, true);
  }
  const fetch = t.mock.method(globalThis, 'fetch', () => assert.fail('unexpected API call'));
  selectLayoutGroup('EAST');
  await assert.rejects(saveLayout('grid', {}), /权限/);
  selectLayoutGroup('WEST');
  await assert.rejects(saveLayout('scada', { backgroundDataUrl: 'x'.repeat(2097152) }), /2 MB/);
  assert.equal(fetch.mock.callCount(), 0);
});

test('control sends revision, zero survives, null and stale controls do not make requests, conflicts stay distinct', async t => {
  const seen = [];
  t.mock.method(globalThis, 'fetch', async (_, init) => {
    seen.push(JSON.parse(init.body));
    return response({ code: 'INTERLOCK_PRECONDITION_FAILED', message: '阻断' }, 409);
  });
  const cmdDef = getTerminalControlCommands(online)[0];
  const send = v => dispatchTerminalCommand({ terminal: online, cmdDef, slotValues: [v] });
  assert.equal((await send(null)).ok, false);
  assert.equal((await send(0)).receiptStatus, 'INTERLOCK_PRECONDITION_FAILED');
  store.protocols[0].revision++;
  assert.equal((await send(3)).ok, false);
  assert.equal(seen.length, 1);
  assert.deepEqual(seen[0].slotValues, [0]);
  assert.equal(seen[0].templateId, 'main');
  assert.equal(seen[0].templateRevision, 3);
  assert.equal(store.latestReceiptsByDevice[online.deviceAddr], undefined);
});

test('full snapshots clear devices, support all 200 trends and never invent alarms or cross-template aliases', () => {
  store.mappings = [{ fieldKey: 'raw', targetColumn: 'water_cut', templateId: 'other' }];
  const list = Array.from({ length: 200 }, (_, idx) => ({
    ...online, id: idx + 1, deviceAddr: normalizeAddr(idx + 1),
    latestMetrics: { pressure: 0.74, temperature: 90, raw: 58 }, alarmActive: false, alarmCode: 0,
    lastCollectedAt: '2026-12-01T12:00:00Z', metricCollectedAt: { pressure: '2026-12-01T11:59:00Z' }
  }));
  handleWsEvent({ type: 'snapshot_tick', terminals: list });
  assert.equal(Object.keys(store.historyByDevice).length, 200);
  assert.equal(store.terminals[0].alarmActive, false);
  assert.equal(resolveTerminalMetric(store.terminals[0], 'water_cut'), undefined);
  assert.match(metricTime(store.terminals[0], 'pressure'), /:59:00/);
  assert.notEqual(normalizeAddr(1), normalizeAddr(65537));
  assert.equal(formatMetricNumber('9007199254740993'), '9007199254740993');
  handleWsEvent({ type: 'snapshot_tick', terminals: [] });
  assert.deepEqual(store.terminals, []);
  assert.deepEqual(store.historyByDevice, {});
});

test('scheduled check-in and per-metric age are independent of recent alarms and partial reports', () => {
  const schedule = { lastRegularAt: '2026-12-12T00:00:00Z', lastCommAt: '2026-12-12T00:38:00Z',
    reportIntervalSec: 900, maxMissedReports: 2, graceSec: 180 };
  assert.deepEqual(previewSchedule(schedule), {
    next: formatDateTime('2026-12-12T00:15:00Z'), deadline: formatDateTime('2026-12-12T00:48:00Z'), duration: '48 分钟'
  });
  assert.equal(previewSchedule({ ...schedule, maxMissedReports: 0 }).duration, '18 分钟');
  assert.equal(previewSchedule({ ...schedule, reportIntervalSec: 0 }), null);
  const t = normalizeTerminal({ ...online, ...schedule, staleMetrics: ['level'],
    metricCollectedAt: { level: '2026-12-12T00:01:00Z', temp: '2026-12-12T00:38:00Z' } });
  assert.match(metricTime(t, 'level'), /过期/);
  assert.doesNotMatch(metricTime(t, 'temp'), /过期/);
});

test('only matching template and command may project a mapped metric', () => {
  store.mappings = [{ templateId: 'main', cmdHex: '0001', fieldKey: 'raw', targetColumn: 'water_cut' }];
  const t = normalizeTerminal({ ...online, latestMetrics: { raw: 55 }, metricCommands: { raw: '0x0002' } });
  assert.equal(resolveTerminalMetric(t, 'water_cut'), undefined);
  t.metricCommands.raw = '0x0001';
  assert.equal(resolveTerminalMetric(t, 'water_cut'), 55);
  delete t.metricCommands.raw;
  assert.equal(resolveTerminalMetric(t, 'water_cut'), undefined);
  t.latestMetrics.water_cut = 95;
  t.metricCommands.water_cut = '0x0002';
  assert.equal(resolveTerminalMetric(t, 'water_cut'), undefined);
});

test('Go flat preview, malformed frames and endian order', async t => {
  const template = { ...templates()[0], endianness: 'big' };
  const samples = getBuiltInHexPresets([template]);
  assert.equal(decodeHexPreviewLocal(samples[0].hex, template).primary.seqId, 42);
  assert.equal(decodeHexPreviewLocal(samples.at(-1).hex, template).valid, false);
  let flat = { valid: true, cmdHex: '0x0101', fields: [{ key: 'target', value: 42 }], segments: [{ offset: 0, length: 2 }] };
  t.mock.method(globalThis, 'fetch', async () => response(flat));
  const parsed = await previewProtocolHex(samples[0].hex, template);
  assert.equal(parsed.frames.length, 1);
  assert.equal(parsed.primary.decodedFields[0].value, 42);
  flat = { valid: false, anomalyReason: 'crc_mismatch', message: 'CRC mismatch' };
  const bad = await previewProtocolHex(samples.at(-1).hex, template);
  assert.equal(bad.primary, null);
  assert.equal(bad.anomalies[0].reason, 'crc_mismatch');
});

test('storage rules retain high-frequency mode and per-metric thresholds through a UI save', async t => {
  let submitted;
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    if (path.endsWith('/policy')) submitted = JSON.parse(init.body);
    return response(path.endsWith('/tables') ? [
    { tableName: 't1', storagePolicy: { mode: 'high_freq', deltaThresholds: { sample: 0.03 }, highFreqIntervalMs: 250 } }
    ] : []);
  });
  await loadNocodeTablesAndMappings();
  const rule = store.nocodeTables[0].storagePolicy;
  assert.equal(rule.mode, 'high_freq');
  assert.equal(rule.highFreqIntervalMs, 250);
  assert.equal(rule.deltaThresholds.sample, 0.03);
  const page = await getScript('NoCodeDatabase');
  let state;
  await renderToString(createSSRApp({ setup() {
    state = page.setup({}, { expose() {} });
    return () => null;
  } }));
  state.editPolicy();
  state.policyDraft.value.retentionDays = 90;
  assert.notEqual(rule.retentionDays, 90);
  await state.saveStoragePolicy();
  assert.equal(submitted.retentionDays, 90);
  assert.equal(submitted.mode, 'high_freq');
  assert.equal(submitted.highFreqIntervalMs, 250);
  assert.deepEqual(submitted.deltaThresholds, { sample: 0.03 });
});

test('websocket recovers when the first session check fails, with no service running', async t => {
  const sockets = [];
  class Socket { constructor() { sockets.push(this); } close() {} }
  const oldSocket = globalThis.WebSocket;
  globalThis.WebSocket = Socket;
  globalThis.window = { location: { host: 'localhost', protocol: 'http:' } };
  t.after(() => { disconnectRealtimeWs(); globalThis.WebSocket = oldSocket; delete globalThis.window; });
  let nextFail = true;
  t.mock.method(globalThis, 'fetch', async path => {
    if (path.endsWith('/me') && nextFail) { nextFail = false; throw new Error('offline'); }
    return response(path.endsWith('/me') ? { user } : []);
  });
  connectRealtimeWs();
  sockets[0].onclose({ code: 1006 });
  await new Promise(resolve => setTimeout(resolve, 1100));
  assert.equal(sockets.length, 2);
  sockets[1].onopen();
  sockets[1].onmessage({ data: JSON.stringify({ type: 'snapshot_tick', terminals: [] }) });
  assert.equal(store.wsConnected, true);
});

test('the account form keeps ALL read-only separate from administration and never merges group grants', async t => {
  const submitted = [];
  store.authUser = normalizeAuthUser({ account: 'root', role: 'global_admin', scopes: [{ siteGroup: 'ALL' }] });
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    if (init.method === 'POST' || init.method === 'PATCH') submitted.push(JSON.parse(init.body));
    return response({ users: [] });
  });
  const page = await getScript('ProtocolStudio');
  let state;
  await renderToString(createSSRApp({ setup() {
    state = page.setup({}, { expose() {} });
    return () => null;
  } }));
  state.openCreateUserModal();
  Object.assign(state.userForm, { account: 'observer', password: 'mock-only', displayName: '总部观察员' });
  state.userForm.scopes[0].siteGroup = 'ALL';
  await state.submitUserModal();
  assert.equal(submitted[0].role, 'viewer');
  assert.equal(submitted[0].scopes[0].canControl, false);
  state.openEditUserModal(login());
  await state.submitUserModal();
  assert.deepEqual(submitted[1].scopes.map(s => [s.siteGroup, s.canControl]), [['WEST', true], ['EAST', false]]);
});

test('audit pages use the backend cursor range and show the receipt label actually reported', async t => {
  t.mock.method(globalThis, 'fetch', async path => {
    assert.equal(path, '/api/v1/commands/logs?limit=3&offset=2');
    return response({ logs: Array.from({ length: 3 }, (_, idx) => ({
      id: 3 + idx, receiptStatus: 'applied_confirmed', receiptLabel: '开关状态未核实'
    })) });
  });
  const page = await loadAuditPage('commands', 2, 2);
  assert.equal(page.more, true);
  assert.equal(page.rows.length, 2);
  assert.equal(page.rows[0].receiptLabel, '开关状态未核实');
});
