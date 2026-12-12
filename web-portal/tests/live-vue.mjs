// Component + HTTP integration, only for a disposable loopback gateway and
// fresh PostgreSQL schema. This creates records, never sends terminal commands.
import assert from 'node:assert/strict';
import { randomBytes } from 'node:crypto';
import { editor } from './vueHarness.mjs';
import { store, loginWithPassword, logoutSession, refreshAllData, hasScope, saveLayout,
  selectLayoutGroup, canEditLayout, previewSchedule } from '../src/store/platformStore.js';

const endpoint = process.env.IOT_UI_TEST_URL;
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(endpoint) || !process.env.IOT_UI_TEST_ADMIN_PASSWORD) {
  throw Error('Supply IOT_UI_TEST_URL and IOT_UI_TEST_ADMIN_PASSWORD for an empty disposable loopback gateway.');
}
const http = globalThis.fetch;
globalThis.fetch = async (path, init) => {
  assert.match(path, /^\/api\/v1\//);
  const res = await http(endpoint + path, { ...init, redirect:'error', signal:AbortSignal.timeout(15000) });
  if (init.method !== 'GET' || !res.ok) console.log(init.method, path, res.status);
  if (!res.ok) throw Error('API call failed: ' + (await res.clone().json()).message);
  return res;
};
function check(message) {
  const error = store.toasts.find(t => t.type === 'error');
  if (error) throw Error(message + ' failed: ' + error.message);
  console.log('PASS', message);
}
const probe = await (await http(endpoint + '/api/v1/health', {redirect:'error'})).json();
assert.ok(probe.pgConfigured && probe.dbConnected && probe.authStoreReady && probe.totalTerminals === 0);
await loginWithPassword('admin', process.env.IOT_UI_TEST_ADMIN_PASSWORD);
try {
  assert.equal(store.passwordMinBytes, 16);
  assert.ok(!store.protocols.length && !store.projects.length && !store.sites.length && !store.terminals.length && !store.pendingTerminals.length);
  assert.equal(store.usersList.length,1);
  check('empty production bootstrap and admin login');
  const ledger = await editor('NoCodeDatabase');
  const studio = await editor('ProtocolStudio');
  store.ledgerEntityTab = 'projects';
  ledger.openLedgerCreateModal();
  Object.assign(ledger.projectForm,{ code:'TEST_ORG', name:'测试单位' });
  await ledger.saveProject();
  check('create project');
  assert.equal(store.projects.length,1);
  const groups = ['WEST','EAST','SOUTH'];
  for (const group of groups) {
    store.ledgerEntityTab = 'sites';
    ledger.openLedgerCreateModal();
    Object.assign(ledger.siteForm,{ code:'SITE_' + group, name:'测试站点 ' + group, siteGroup:group });
    await ledger.saveSite();
    check('create site ' + group);
  }
  studio.createNewTemplate();
  const draft = studio.editingTpl.value;
  draft.name = '实验测点';
  draft.commands[0].name = '定时采样';
  studio.addCommand();
  studio.activeCommand.value.name = '突发事件';
  studio.activeCommand.value.eventOnly = true;
  await studio.saveTemplate();
  check('save protocol and preview sample');
  assert.equal(store.protocols[0].revision,1);
  assert.equal(store.protocols[0].commands[1].eventOnly,true);
  assert.equal(studio.previewResult.value?.valid,true);
  for (const [idx,group] of groups.entries()) {
    store.ledgerEntityTab = 'terminals';
    ledger.openLedgerCreateModal();
    Object.assign(ledger.terminalForm, { name:'试验终端 ' + group, deviceAddr:'000' + (idx + 1),
      siteId:store.sites.find(s => s.siteGroup === group).id, commMode:'sleep_wake', reportIntervalSec:900 });
    await ledger.saveTerminal();
    check('register terminal ' + group);
  }
  assert.equal(store.terminals.length,3);
  assert.equal(previewSchedule(store.terminals[0]).duration,'48 分钟');
  Object.assign(ledger.newTableForm,{tableName:'level_samples',displayName:'液位记录'});
  await ledger.handleCreateTable();
  check('create table');
  ledger.openAddColumnModal();
  Object.assign(ledger.colModalForm,{colKey:'sample_level',displayName:'测量值',unit:'m',templateId:draft.id});
  ledger.onColModalTemplateChange();
  await ledger.submitColumnModal();
  check('create mapped column');
  assert.equal(store.mappings.filter(m => m.templateId === draft.id && m.targetColumn === 'sample_level').length,1);
  studio.editingTpl.value.name = '实验测点修订';
  assert.equal(studio.impact.value.mappings.length,1);
  assert.equal(studio.impact.value.devices.length,3);
  await studio.saveTemplate();
  check('save revision 2 and inspect impact');
  assert.equal(store.protocols[0].revision,2);
  studio.duplicateTemplate();
  const copyId = studio.editingTpl.value.id;
  await studio.saveTemplate();
  check('copy disabled protocol without terminal bindings');
  assert.equal(store.protocols.find(t => t.id === copyId).isActive,false);
  assert.equal(store.mappings.some(m => m.templateId === copyId),false);
  const account = 'ui_operator', password = randomBytes(25).toString('hex');
  studio.openCreateUserModal();
  Object.assign(studio.userForm, {account,password,role:'operator',displayName:'跨组试验员',
    scopes:[{siteGroup:'WEST',canControl:true,canEditNocode:true},{siteGroup:'EAST',canControl:false}]});
  await studio.submitUserModal();
  check('create scoped user');
  await logoutSession();
  await loginWithPassword(account,password);
  assert.equal(hasScope('WEST','canControl'),true);
  assert.equal(hasScope('EAST','canControl'),false);
  assert.deepEqual(store.terminals.map(t=>t.siteGroup).sort(),['EAST','WEST']);
  selectLayoutGroup('WEST');
  assert.equal(canEditLayout.value,true);
  await saveLayout('grid',{widgets:[]});
  selectLayoutGroup('EAST');
  assert.equal(canEditLayout.value,false);
  await assert.rejects(saveLayout('grid',{widgets:[]}),/权限/);
  await refreshAllData();
  check('operator login, scoped visibility and layout permission');
} finally {
  await logoutSession();
}
