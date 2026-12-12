import { cleanHex } from './protocolCodec.js';

// Copy only protocol definitions, never bindings, credentials, grants or requests.
function pick(obj, names) {
  return Object.fromEntries(names.filter(k => obj[k] !== undefined).map(k => [k, obj[k]]));
}

export function copyTemplateDraft(source, id) {
  const template = pick(source, ['versionType', 'headerHex', 'tailHex', 'endianness', 'checksumAlgo']);
  const commands = source.commands.map(c => ({
    ...pick(c, ['name','cmdHex','direction','eventOnly','expectedSlots','pairedCmdHex','capabilities']),
    slots: c.slots.map(s => pick(s, [
      'slotIndex','fieldKey','label','dataType','scale','offset','unit','tolerance','ackFieldKey',
      'min','max','controlWidget','controlKind','enumLabels','gpsRole','gpsFormat','coordSystem'
    ]))
  }));
  return JSON.parse(JSON.stringify({
    ...template, commands, id, name: source.name + ' · 副本',
    specStatus: 'pending_board_lock', isActive: false, _isNewDraft: true
  }));
}

export function templateImpact(draft, store) {
  if (!draft?.id || draft._isNewDraft) return null;
  const original = store.protocols.find(t => t.id === draft.id);
  const versionChanged = original?.versionType !== draft.versionType;
  const devices = [...store.terminals, ...store.pendingTerminals].filter(t => t.templateId === draft.id);
  const addresses = new Set(devices.map(t => t.deviceAddr));
  const mappings = store.mappings.filter(m => m.templateId === draft.id).map(m => ({
    ...m, valid: draft.isActive && !versionChanged && draft.commands.some(c =>
      c.direction === 'uplink' && cleanHex(c.cmdHex) === cleanHex(m.cmdHex) &&
      c.slots.some(s => s.fieldKey === m.fieldKey))
  }));
  const widgets = [];
  for (const layout of store.savedLayouts) {
    const cfg = typeof layout.configJson === 'string' ? JSON.parse(layout.configJson) : layout.configJson;
    for (const w of [...(cfg?.widgets || []), ...(cfg?.nodes || [])]) {
      const control = w.templateId === draft.id && Boolean(w.cmdHex);
      if (!control && (!w.metricKey || !addresses.has(w.deviceAddr))) continue;
      widgets.push({
        key: [layout.siteGroup, layout.layoutKey, w.id].join('/'),
        label: [layout.siteGroup, layout.title || layout.layoutKey, w.title || w.label || w.metricKey || w.cmdHex].join(' · '),
        control
      });
    }
  }
  return { devices, mappings, widgets, versionChanged,
    controls: widgets.filter(w => w.control).length, invalid: mappings.filter(m => !m.valid).length };
}
