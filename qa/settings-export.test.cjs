const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');

// 覆盖「设置 → 导出配置」按钮：v1.7.30 起该 handler 引用了 mount() 作用域内不存在的
// 变量，点击会抛 ReferenceError。用例只断言导出的 JSON 载荷与容错行为，不依赖真实网络。
function exportButton(state, admin = true) {
  let captured = null;
  const elements = {
    'config-export': {addEventListener() {}, set onclick(fn) { this._click = fn; }, click(){ this._click(); }},
    'auth-open': {addEventListener() {}}
  };
  const document = {
    getElementById: id => elements[id] || null,
    createElement: () => ({href: '', download: '', click() {}})
  };
  const URL = {
    createObjectURL: blob => { captured = blob; return 'blob:test'; },
    revokeObjectURL() {}
  };
  class Blob {
    constructor(parts) { this.parts = parts; }
  }
  const CH = {
    ui: {toast() {}},
    auth: {isAdmin: () => admin, requireAdmin: () => admin, state: {unlocked: true}},
    safety: {restore() {}},
    api: {async loadDiagnostics() { return null; }},
    store: {subscribe() {}, state, updateSettings() {}},
    normalizeRecordPolicy: p => p,
    router: {register(name, view) { this.view = view; }, render() {}}
  };
  vm.runInNewContext(fs.readFileSync('web/js/views/settings.js', 'utf8'), {
    window: {CH}, document, URL, Blob, FormData, navigator: {}, clearTimeout, setTimeout, console
  });
  CH.router.view.mount();
  elements['config-export'].click();
  if (!captured) return null;
  const payload = JSON.parse(captured.parts[0]);
  assert.equal(captured.parts[0].includes('password'), false);
  return payload;
}

test('config export carries whitelisted settings and device fields', () => {
  const payload = exportButton({
    settings: {talkTimeoutSec: 30, nightDND: false, nightStart: '22:00', nightEnd: '07:00', recordingPath: '/media', retentionDays: 7, storageQuotaGB: 20},
    devices: [{ID: 'cam1', Name: '前门', Protocol: 'onvif', Enabled: true, StreamURL: 'private', SubStreamURL: 'private', TalkProtocol: 'rtsp', Capabilities: {}}],
    storage: {}, recordPolicies: []
  });
  assert.equal(payload.format, 'camera-hub-config');
  assert.equal(payload.version, 2);
  assert.deepEqual(Object.keys(payload.settings).sort(), ['nightDND', 'nightEnd', 'nightStart', 'retentionDays', 'storageQuotaGB', 'talkTimeoutSec']);
  assert.equal(payload.settings.retentionDays, 7);
  assert.deepEqual(payload.devices, [{protocol: 'onvif', options: {talk_protocol: 'rtsp'}}]);
  assert.doesNotMatch(JSON.stringify(payload), /cam1|前门|private|\/media/);
});

test('non-admin and incomplete server snapshots cannot trigger a download', () => {
  assert.equal(exportButton({}, false), null);
  for (const storage of [{loading: true}, {policiesUnavailable: true}]) {
    assert.equal(exportButton({storage}), null);
  }
  assert.equal(exportButton({backendError: true}), null);
});

test('config export survives a store without settings or devices loaded', () => {
  const payload = exportButton({});
  assert.deepEqual(payload.devices, []);
  assert.equal(payload.settings.retentionDays, undefined);
});
