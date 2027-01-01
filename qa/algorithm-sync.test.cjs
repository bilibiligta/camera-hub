const { test } = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');

// Real poll, API serializer, store and mounted form; only network and controls are simulated.
function fixture(admin = true) {
  const state = {
    server: {enabled: true, confidence: .7, targets: {one: ['local-motion']}, revision: 'r1'},
    writes: [], notices: [], fields: {}
  };
  const field = key => state.fields[key] ??= {
    checked: false, disabled: false,
    addEventListener(name, fn) { this[name] = fn; },
    getAttribute() { return key.startsWith('algo-1-') ? 'two' : 'one'; }
  };
  const CH = {
    icon: () => '', ui: {esc: String, toast: text => state.notices.push(text)},
    auth: {state: {unlocked: true, role: admin ? 'admin' : 'viewer'}, isAdmin: () => admin,
      requireAdmin: () => admin, restore: async () => false, bindHeaderButton() {}, onSetupSuccess() {}},
    router: {currentView: () => 'baby', register(key, v) {state.view = v;}, bind() {}, render() {}},
    safety: {stopped: () => false, bindHeader() {}}
  };
  const storage = new Map();
  const window = {CH, localStorage: {getItem:k => storage.get(k), setItem:(k,v) => storage.set(k,v)}, setInterval(fn) {state.poll = fn;}};
  const document = {documentElement: {setAttribute() {}}, getElementById: id =>
    !admin && id === 'algo-save' ? null : field(id)};
  const fetch = async (url, options) => {
    assert.equal(url, '/api/v1/algorithms');
    if (options.method === 'POST') {
      const body = JSON.parse(options.body);
      state.writes.push(body);
      if (body.revision !== state.server.revision) return Response.json({error:'stale'}, {status:409});
      state.server = {...state.server, ...body, revision: 'saved'};
    }
    return Response.json(state.server);
  };
  const context = vm.createContext({window, document, fetch, setTimeout, clearTimeout, AbortController});
  for (const name of ['api', 'store', 'views/baby', 'app']) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, '../web/js', name + '.js'), 'utf8'), context);
  }
  CH.api.setToken('test-only');
  CH.api.loadEvents = async () => [];
  CH.api.loadSafetyStatus = async () => ({});
  CH.store.state.devices = ['one','two'].map(ID => ({ID, Enabled:true, Capabilities:{Audio:true}}));
  CH.applyAlgorithm(state.server);
  field('algo-enabled').checked = field('algo-0-local-motion').checked = true;
  field('algo-confidence').value = '70';
  state.view.mount();
  state.api = CH.api; state.field = field;
  return state;
}

test('轮询合并 HA 开关和运行态，保留其他设备上的草稿并携带新版本', async () => {
  const s = fixture(), f = s.field;
  f('algo-1-local-sound').checked = true;
  f('algo-confidence').value = '88';
  s.server = {...s.server, revision:'r2', targets:{one:['local-face']},
    runtime:{one:{'local-face':{enabled:true,status:'unavailable'}}}};
  await s.poll();
  assert.equal(f('algo-0-local-motion').checked, false);
  assert.equal(f('algo-0-local-face').checked, true);
  assert.match(f('algo-report-0').innerHTML, /模型未就绪 人脸识别/);
  await f('algo-save').click();
  assert.equal(s.writes[0].confidence, .88);
  assert.equal(s.writes[0].revision, 'r2');
  assert.deepEqual(s.writes[0].targets, {one:['local-face'],two:['local-sound']});
});

test('保存竞争时不自动覆盖远端选择，保留本地编辑等待再次确认', async () => {
  const s = fixture(), f = s.field;
  f('algo-0-local-motion').checked = false;
  s.server = {...s.server, revision:'r2', targets:{one:['local-motion'],two:['local-sound']}};
  await f('algo-save').click();
  assert.equal(s.writes.length, 1);
  assert.match(s.notices.join(''), /核对/);
  assert.equal(f('algo-0-local-motion').checked, false);
  assert.equal(f('algo-1-local-sound').checked, true);
  await f('algo-save').click();
  assert.equal(s.writes[1].revision, 'r2');
  assert.deepEqual(s.writes[1].targets, {two:['local-sound']});
});

test('关闭最后一项仍保留启用状态，显式空映射不回退全设备', async () => {
  const s = fixture(), f = s.field;
  f('algo-0-local-motion').checked = false;
  await f('algo-save').click();
  assert.equal(s.writes[0].enabled, true);
  assert.deepEqual(s.writes[0].targets, {});
  assert.equal(s.writes[0].model, '');
  await s.poll();
  assert.equal(f('algo-0-local-motion').checked, false);
});

test('只读用户无保存按钮也同步远端开关及全局状态', async () => {
  const s = fixture(false), f = s.field;
  s.server = {...s.server, enabled:false, confidence:.81, revision:'r2', targets:{}};
  await s.poll();
  assert.equal(f('algo-enabled').checked, false);
  assert.equal(f('algo-confidence').value, '81');
  assert.equal(f('algo-0-local-motion').checked, false);
  assert.equal(s.writes.length, 0);
});

test('其他端刚启用未渲染的设备时，禁止整表保存覆盖新设备', async () => {
  const s = fixture(), f = s.field;
  s.server = {...s.server, revision:'r2', targets:{three:['local-motion']}};
  await s.poll();
  await f('algo-save').click();
  assert.equal(s.writes.length, 0);
  assert.match(s.notices.join(''), /设备列表/);
});

test('冲突重取中出现的缺模型选项仍可取消，重试不误删远端选择', async () => {
  const s = fixture(), f = s.field;
  f('algo-1-local-face').disabled = true;
  s.server = {...s.server, revision:'r2', targets:{two:['local-face']}};
  await f('algo-save').click();
  assert.equal(f('algo-1-local-face').checked, true);
  assert.equal(f('algo-1-local-face').disabled, false);
  await f('algo-save').click();
  assert.deepEqual(s.writes[1].targets, {two:['local-face']});
  f('algo-1-local-face').checked = false;
  await f('algo-save').click();
  assert.equal(f('algo-1-local-face').disabled, true);
  assert.deepEqual(s.writes[2].targets, {});
});

test('先启动的轮询迟到不能撤销已经保存的切换', async () => {
  const s = fixture(), f = s.field;
  let resolve;
  const delayed = new Promise(done => { resolve = done; });
  s.api.loadAlgorithms = () => delayed;
  const old = s.poll();
  f('algo-0-local-motion').checked = false;
  await f('algo-save').click();
  resolve({enabled:true, targets:{one:['local-motion']}, revision:'r1'});
  await old;
  assert.equal(f('algo-0-local-motion').checked, false);
  await f('algo-save').click();
  assert.equal(s.writes[1].revision, 'saved');
});
