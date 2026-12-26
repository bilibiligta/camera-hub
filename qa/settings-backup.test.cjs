'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');

const scripts = ['api', 'store', 'app', 'views/settings'].map(name =>
  new vm.Script(fs.readFileSync('web/js/' + name + '.js', 'utf8'), {filename: name + '.js'}));
const marker = 'synthetic-private';
const format = 'camera-hub-config';
const periods = [{days: [1, 3], start: '21:30', end: '01:00'}, {days: [6], start: '08:00', end: '09:00'}];
const prefs = {retentionDays: 25, storageQuotaGB: 50, talkTimeoutSec: 45, talkVolume: 75};
const options = {preview_mode: 'demand', preview_bitrate: '3', onvif_low_preview: true, talk_protocol: 'multitrans'};
const recording = {retentionDays: 21, quotaMB: 5120, segmentMinutes: 12, eventPreSeconds: 0, eventPostSeconds: 300,
  profile: 'sub', periods};
const file = () => ({format, version: 2, settings: {...prefs}, algorithms: {confidence: 0.83},
  devices: [{protocol: 'onvif', options: {...options}, recording: structuredClone(recording), models: ['local-motion', 'local-cry']}]});

// Exercise the actual client serializers, store and normalizers. No browser, file downloads or network.
function fixture() {
  const writes = [], reads = [], notices = [], prompts = [], blobs = [], elements = {};
  const state = {admin: true, confirm: true, writes, reads, notices, prompts, blobs, elements};
  const devices = ['first', 'second'].map((id, i) => ({
    id, name: '设备' + (i + 1), protocol: 'onvif', enabled: true, transcode_h264: true,
    preview_bitrate: '2', preview_mode: 'demand', onvif_low_preview: false, talk_protocol: 'rtsp',
    capabilities: {audio: true, ptz: false, record: true, talk: false, events: true},
    stream_url: marker, sub_stream_url: marker, stream_error: marker
  }));
  const policies = devices.map(({id}) => ({
    deviceId: id, enabled: true, audio: false, profile: 'main', schedule: {enabled: false},
    retention_days: 14, max_bytes: 2048 * 1048576, segment_minutes: 5, event_recording: false,
    event_window_enabled: false, record_reminders: false, event_pre_seconds: 150, event_post_seconds: 150
  }));
  const algorithms = {confidence: 0.7, enabled: false, action: 'notify', model: 'local-human',
    targets: {second: ['local-human']}, devices: 'second', paused: 'second'};
  const server = {record: {days: 14, max_gb: 20}, recording_path: marker, algorithms};
  Object.assign(state, {server, algorithms, devices, policies});
  const storage = new Map();
  const CH = state.CH = {
    WebRTCPlayer: {isAudioEnabled: () => false},
    ui: {toast(message, tone) { notices.push({message, tone}); },
      esc: v => String(v).replaceAll('<', '&lt;'), openModal(opts) { state.modal = opts; }},
    auth: {isAdmin: () => state.admin, requireAdmin: () => state.admin, state: {unlocked: true, role: 'admin'}},
    safety: {stopped: () => !!state.stopped}, router: {register(name, view) { this.view = view; }, render() {}}
  };
  const document = {
    readyState: 'loading', addEventListener() {},
    getElementById: id => elements[id] || null,
    createElement: () => ({click() {}})
  };
  for (const id of ['auth-open', 'config-export', 'config-import', 'config-import-file', 'config-mapping']) {
    elements[id] = {isConnected: true, addEventListener() {}, click() {}};
  }
  const context = vm.createContext({
    window: {CH, localStorage: {getItem: key => storage.get(key), setItem: (k,v) => storage.set(k,v), removeItem: k => storage.delete(k)},
      confirm(message) { prompts.push(message); return state.confirm; }},
    document, Blob, setTimeout, clearTimeout, AbortController,
    URL: {createObjectURL(blob) { blobs.push(blob); return ''; }, revokeObjectURL() {}},
    async fetch(path, {method, body}) {
      const endpoint = path.slice('/api/v1/'.length);
      if (method === 'GET') reads.push(endpoint);
      else writes.push({method, endpoint, data: JSON.parse(body)});
      if (state.intercept) await state.intercept(endpoint, method);
      const data = body && JSON.parse(body);
      let result;
      if (endpoint === 'devices') result = devices;
      else if (endpoint === 'record/policies') result = policies;
      else if (endpoint === 'settings') {
        if (data?.record) Object.assign(server.record, data.record);
        result = server;
      } else if (endpoint === 'algorithms') {
        if (data) Object.assign(algorithms, data);
        result = algorithms;
      } else if (method === 'PUT' && endpoint.startsWith('devices/')) {
        Object.assign(devices.find(d => d.id === endpoint.split('/').at(-1)), data);
        result = {status: 'updated'};
      } else if (method === 'PUT' && endpoint.startsWith('record/policies/')) {
        result = Object.assign(policies.find(p => p.deviceId === endpoint.split('/').at(-1)), data);
      } else throw Error(marker);
      return {ok: true, status: 200, json: async () => structuredClone(result)};
    }
  });
  scripts.forEach(script => script.runInContext(context));
  CH.api.setToken('fixture');
  state.load = () => {
    CH.store.state.devices = devices.map(CH.normalizeDevice);
    CH.store.state.recordPolicies = policies.map(CH.normalizeRecordPolicy);
    CH.store.updateSettings({recordingPath: marker, retentionDays: server.record.days, storageQuotaGB: server.record.max_gb});
    CH.applyAlgorithm(algorithms);
  };
  state.load();
  CH.router.view.mount();
  state.export = async () => {
    await elements['config-export'].onclick();
    return blobs.length && JSON.parse(await blobs.at(-1).text());
  };
  state.open = async (value, size) => {
    state.modal = null;
    const input = elements['config-import-file'];
    const raw = typeof value === 'string' ? value : JSON.stringify(value);
    input.files = [{size: size ?? Buffer.byteLength(raw), async text() { state.fileRead = true; return raw; }}];
    input.value = 'fixture';
    await input.onchange();
    assert.equal(input.value, '');
  };
  state.apply = async (targets = ['0'], unchecked = []) => {
    assert.ok(state.modal?.onConfirm);
    return state.modal.onConfirm({isConnected: true, querySelector(selector) {
      const index = Number(selector.split('-').at(-1));
      return {checked: !unchecked.includes(selector), value: targets[index] ?? ''};
    }});
  };
  return state;
}

test('backup excludes private values even under public-looking keys, including free-form names and IDs', async () => {
  const s = fixture();
  const {settings, devices, recordPolicies} = s.CH.store.state;
  const id = marker + '-id';
  Object.assign(settings, {apiBase: marker, algorithmModel: marker, algorithmDevices: id, algorithmTargets: {
    [id]: ['local-motion', marker], [marker]: [marker]}, nightStart: marker, algorithmInputs: [marker]});
  Object.assign(devices[0], {ID: id, Name: marker, PreviewBitrate: marker, ONVIFVideo: marker, Username: marker,
    Password: marker, TalkProtocol: marker, Capabilities: {Audio: true, extra: marker}});
  Object.assign(recordPolicies[0], {deviceId: id, error: marker,
    schedule: {enabled: true, periods: periods.map(p => ({...p, extra: marker}))}});
  const saved = await s.export();
  assert.ok(saved);
  assert.equal(JSON.stringify(saved).includes(marker), false);
  assert.doesNotMatch(Object.keys(saved.devices[0]).join(), /url|name|id|token|password|capabilities/i);
  assert.equal('recordingPath' in saved.settings, false);
  assert.deepEqual(saved.devices[0].models, ['local-motion']);
  assert.deepEqual(saved.devices[0].recording.periods, periods);
  assert.equal(s.writes.length, 0);
});

test('reject unsafe or malformed files as a whole before preview, without echoing input', async () => {
  for (const change of [
    f => f.settings.automationEnabled = true, f => f.settings.ptzEnabled = true,
    f => f.settings.recordingPath = marker, f => f.settings.retentionDays = '1',
    f => f.settings.talkTimeoutSec = -1, f => f.settings.storageQuotaGB = Number.MAX_SAFE_INTEGER,
    f => f.settings.nightEnd = '24:05', f => f.algorithms.action = 'talk', f => f.algorithms.confidence = 0,
    f => f.devices[0].models.push(marker), f => f.devices[0].models.push('local-cry'),
    f => f.devices[0].options.talk_protocol = marker, f => f.devices[0].options.preview_mode = 'always',
    f => f.devices[0].options.enabled = true, f => f.devices[0].options.onvif_low_preview = 1,
    f => f.devices[0].recording.periods[1].days.push(6), f => f.devices[0].recording.periods[1].start = marker,
    f => f.devices[0].recording.eventPostSeconds = 0, f => f.devices[0].recording.segmentMinutes = 61,
    f => f.devices[0].recording.audio = true, f => f.devices[0].recording.eventWindowEnabled = true,
    f => f.devices[0].recording.quotaMB = 1e12, f => f.devices.push(null), f => f.devices = {},
    f => f.devices[0].options = JSON.parse('{"__proto__":{}}'), f => f.version = 3,
    f => { f.version = 1; f.devices = []; f.settings.recordEnabled = true; },
    f => { f.version = 1; f.devices = []; f.settings.algorithmEnabled = true; },
    f => { f.version = 1; f.devices = [{id: 'first', protocol: 'onvif', password: marker}]; }
  ]) {
    const s = fixture(), data = file();
    change(data);
    if (data.version === 1) delete data.algorithms;
    await s.open(data);
    assert.equal(s.writes.length, 0);
    assert.ok(!s.modal && s.notices.at(-1)?.tone === 'error');
    assert.ok(!JSON.stringify(s.notices).includes(marker));
  }
  const s = fixture();
  await s.open(file(), 2 ** 22);
  assert.ok(!s.fileRead && !s.modal);
  await s.open(marker);
  assert.ok(!JSON.stringify(s.notices).includes(marker));
});

test('preview, explicit selection and final confirmation precede any mutation', async () => {
  const s = fixture();
  await s.open(file());
  assert.equal(s.writes.length, 0);
  assert.match(s.modal?.body || '', /重新填写/);
  assert.ok(!s.modal.body.includes(marker));
  s.confirm = false;
  await s.apply();
  assert.equal(s.prompts.length, 1);
  assert.equal(s.writes.length, 0);
  assert.equal(s.CH.store.state.settings.talkTimeoutSec, 0);
});

test('legacy input cannot supply endpoints, credentials, names, switches or capabilities to device updates', async () => {
  const s = fixture();
  await s.open({format, version: 1, settings: {recordingPath: marker, talkTimeoutSec: 36},
    devices: [{id: 'first', name: marker, enabled: false, protocol: 'onvif', stream_url: marker, sub_stream_url: marker,
      capabilities: {PTZ: true}, talk_protocol: 'multitrans'}]});
  assert.equal(s.writes.length, 0);
  assert.ok(s.modal && !s.modal.body.includes(marker));
  assert.match(s.modal.body, /旧版文件/);
  await s.apply();
  assert.equal(s.writes.length, 1);
  assert.equal(s.writes[0].endpoint, 'devices/first');
  assert.equal(s.writes[0].data.talk_protocol, 'multitrans');
  assert.equal(s.writes[0].data.enabled, true);
  assert.equal(s.writes[0].data.capabilities.ptz, false);
  assert.equal(s.writes[0].data.transcode_h264, true);
  assert.ok(!JSON.stringify(s.writes).includes(marker));
  assert.equal(s.CH.store.defaultSettings().talkTimeoutSec, 36);
  assert.equal(s.notices.at(-1).tone, 'ok');
});

test('v2 restore writes only chosen device options, disabled periods and explicit model targets', async () => {
  const s = fixture();
  await s.open(file());
  await s.apply();
  assert.equal(s.notices.at(-1).tone, 'ok', s.notices.at(-1).message);
  assert.deepEqual(s.writes.map(w=>w.endpoint), ['settings', 'devices/first', 'record/policies/first', 'algorithms']);
  assert.deepEqual(s.server.record, {days:25,max_gb:50});
  assert.deepEqual(s.policies[0].schedule,{enabled:false,periods});
  assert.equal(s.policies[0].event_pre_seconds,0);
  assert.equal(s.policies[0].event_post_seconds,300);
  assert.equal(s.policies[0].audio,false);
  assert.equal(s.policies[1].segment_minutes,5);
  assert.deepEqual(s.algorithms.targets,{first:['local-motion','local-cry'],second:['local-human']});
  assert.equal(s.algorithms.enabled,false);
  assert.equal(s.algorithms.confidence,0.83);
  assert.ok(!JSON.stringify(s.writes).includes(marker));
});

test('v2 restore stops at a failed write and reports partial completion without echoing the server error', async () => {
  const s = fixture();
  s.intercept = async (endpoint, method) => {
    if (endpoint === 'record/policies/first' && method === 'PUT') throw Error(marker);
  };
  await s.open(file());
  await s.apply();
  assert.deepEqual(s.writes.map(w=>w.endpoint), ['settings', 'devices/first', 'record/policies/first']);
  assert.equal(s.notices.at(-1).tone,'error');
  assert.match(s.notices.at(-1).message,/2 项成功/);
  assert.ok(!JSON.stringify(s.notices).includes(marker));
  assert.equal(s.algorithms.confidence,0.7);
});
