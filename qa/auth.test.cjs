// node --test qa/auth.test.cjs。运行实际会话、弹窗和 REST 客户端，所有请求由内存中的模拟服务响应。
const {test} = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const {setImmediate: flush} = require('node:timers/promises');

const scripts = ['store.js', 'api.js', 'ui.js', 'auth.js'].map(file =>
  new vm.Script(fs.readFileSync(path.join(__dirname, '../web/js', file), 'utf8'), {filename: file}));
const firstRun = {error: 'first run: admin account not configured'};
const session = (role, token) => ({authenticated: true, role, token});

// 只模拟通用弹窗使用的控件。点击、关闭、禁用和请求取消逻辑均由页面脚本执行。
class Element {
  constructor() {
    this.attrs = {};
    this.handlers = {};
    this.value = '';
    this.children = [];
    this.classList = {toggle() {}};
  }
  setAttribute(key, value) { this.attrs[key] = value; }
  addEventListener(key, fn) { (this.handlers[key] ??= new Set()).add(fn); }
  removeEventListener(key, fn) { this.handlers[key]?.delete(fn); }
  dispatch(key, event = {}) { for (const fn of this.handlers[key] || []) fn(event); }
  click() { if (!this.disabled) this.dispatch('click'); }
  focus() {}
  get lastElementChild() { return this.children.at(-1); }
  appendChild(child) { child.parent = this; this.children.push(child); }
  remove() { this.parent.children = this.parent.children.filter(el => el !== this); }
  set innerHTML(html) {
    this.fields = new Map();
    for (const [, id, data] of html.matchAll(/id="(auth-[\w-]+)"|(data-(?:modal-(?:ok|cancel)|auth-error))\b/g)) {
      this.fields.set(id ? '#' + id : '[' + data + ']', new Element());
    }
  }
  querySelector(selector) {
    return this.fields.get(selector.startsWith('input:not') ? '#auth-username' : selector);
  }
  querySelectorAll(selector) {
    assert.equal(selector, 'input[type="password"]');
    return [this.querySelector('#auth-password'), this.querySelector('#auth-password-2')].filter(Boolean);
  }
}

function page() {
  const window = new Element(), document = new Element();
  const root = new Element(), header = new Element();
  const dialogs = [], requests = [], notices = [], refreshes = [], store = new Map();
  document.getElementById = id => ({'modal-root': root, 'auth-button': header})[id];
  document.createElement = () => new Element();
  document.querySelectorAll = selector => {
    if (selector === 'dialog[open]') return dialogs;
    assert.equal(selector, '#modal-root [data-modal-cancel]');
    return root.children.map(el => el.querySelector('[data-modal-cancel]'));
  };
  window.localStorage = {
    getItem: key => store.get(key), setItem: (key, value) => store.set(key, value),
    removeItem: key => store.delete(key)
  };
  let resets = 0, stops = 0;
  const CH = window.CH = {
    icon: () => '', router: {render() {}}, WebRTCPlayer: {reset() { resets++; }}
  };
  // 即使请求已取消也允许模拟响应到达，检验应用层对过期结果的处理。
  function fetch(url, options) {
    return new Promise((resolve, reject) => requests.push({
      url, options, reject,
      respond(status, body = {}) {
        resolve({status, ok: status >= 200 && status < 300, json: async () => body,
          text: async () => JSON.stringify(body)});
      }
    }));
  }
  const context = vm.createContext({window, document, AbortController, fetch,
    setTimeout(fn, ms) { if (ms === 0) fn(); }, clearTimeout() {}});
  for (const script of scripts) script.runInContext(context);
  CH.ui.toast = message => notices.push(message);
  CH.store.subscribe('ptz-stop', () => stops++);
  CH.auth.bindHeaderButton();
  CH.auth.onSetupSuccess(() => refreshes.push({role: CH.auth.state.role, count: CH.store.state.devices.length}));
  const find = selector => root.lastElementChild.querySelector(selector);
  function submit() {
    find('#auth-username').value = 'example';
    find('#auth-password').value = 'synthetic input';
    if (find('#auth-password-2')) find('#auth-password-2').value = 'synthetic input';
    find('[data-modal-ok]').click();
  }
  async function login(role, token = 'current') {
    CH.auth.openModal('login');
    submit();
    requests.at(-1).respond(200, session(role, token));
    await flush();
    assert.equal(CH.api.getToken(), token);
    assert.equal(CH.auth.state.role, role);
  }
  return {CH, window, dialogs, requests, notices, refreshes, root, header, find, submit, login,
    mode() { return root.lastElementChild?.attrs['data-auth-modal']; },
    cancel() { find('[data-modal-cancel]').click(); },
    ok() { find('[data-modal-ok]').click(); },
    storage(value) {
      if (value) CH.api.setToken(value); else CH.api.clearToken();
      window.dispatch('storage', {key: 'camera-hub-session', newValue: value});
    },
    counters() { return {stops, resets}; }
  };
}

test('未登录时只弹一次，重复确认和失败的登录不会叠加弹窗', async () => {
  const p = page();
  const done = p.CH.auth.restore();
  p.requests[0].respond(401);
  assert.equal(await done, false);
  p.header.click();
  p.CH.auth.handleUnauthorized();
  p.CH.auth.openModal('setup');
  assert.equal(p.root.children.length, 1);
  assert.equal(p.mode(), 'login');
  p.submit();
  p.ok();
  assert.equal(p.requests.length, 2);
  p.requests[1].respond(401, {error: 'private detail'});
  await flush();
  assert.equal(p.root.children.length, 1);
  assert.equal(p.find('[data-auth-error]').textContent, '用户名或密码错误');
  assert.equal(p.find('[data-modal-ok]').disabled, false);
  p.submit();
  p.requests[2].respond(200, session('admin', 'accepted'));
  await flush();
  assert.equal(p.CH.api.getToken(), 'accepted');
  assert.equal(p.CH.auth.isAdmin(), true);
  assert.equal(p.root.children.length, 0);
  assert.equal(p.refreshes.length, 1);
});

test('只有确认的首启响应进入设置，取消后仍可从页眉重新打开，只设置一次', async () => {
  const p = page();
  const offline = p.CH.auth.restore();
  p.requests[0].respond(503, {error: 'gateway maintenance'});
  await offline;
  assert.equal(p.mode(), undefined);
  assert.equal(p.CH.auth.firstRunHTML(), '');
  const first = p.CH.auth.restore();
  p.requests[1].respond(503, firstRun);
  await first;
  p.CH.auth.markFirstRun();
  p.CH.auth.openModal('setup');
  p.CH.auth.openModal('login');
  assert.equal(p.mode(), 'setup');
  assert.equal(p.root.children.length, 1);
  p.cancel();
  p.header.click();
  assert.equal(p.mode(), 'setup');
  p.submit();
  p.ok();
  assert.equal(p.requests.length, 3);
  assert.equal(p.requests[2].url, '/api/v1/setup');
  p.requests[2].respond(200);
  await flush();
  assert.equal(p.requests[3].url, '/api/v1/auth/session');
  p.requests[3].respond(200, session('admin', 'created'));
  await flush();
  assert.equal(p.CH.auth.state.firstRun, false);
  assert.equal(p.CH.auth.state.configured, true);
  assert.equal(p.CH.auth.isAdmin(), true);
  assert.equal(p.root.children.length, 0);
  assert.equal(p.refreshes.length, 1);
});

test('登录发现后端尚未初始化时改用设置，账号建好后自动登录失败可直接重试登录', async () => {
  const p = page();
  p.header.click();
  p.submit();
  p.requests[0].respond(503, firstRun);
  await flush();
  assert.equal(p.mode(), 'setup');
  p.submit();
  p.requests[1].respond(200);
  await flush();
  p.requests[2].reject(Error('unavailable'));
  await flush();
  assert.equal(p.mode(), 'login');
  assert.equal(p.root.children.length, 1);
  assert.equal(p.find('#auth-password').value, '');
  await p.login('admin');
  assert.equal(p.requests.filter(r => r.url === '/api/v1/setup').length, 1);
});

for (const mode of ['setup', 'login']) {
  test(mode + ' 关闭即取消，迟到的成功响应不会保存会话或自动登录', async () => {
    const p = page();
    p.CH.auth.openModal(mode);
    p.submit();
    const input = p.find('#auth-password');
    const req = p.requests[0];
    p.cancel();
    assert.equal(input.value, '');
    assert.equal(req.options.signal.aborted, true);
    await p.login('view', 'new');
    req.respond(200, session('admin', 'expired'));
    await flush();
    assert.equal(p.requests.length, 2);
    assert.equal(p.CH.api.getToken(), 'new');
    assert.equal(p.CH.auth.state.role, 'view');
    assert.equal(p.refreshes.length, 1);
  });
}

for (const role of ['admin', 'view', 'event']) {
  test(role + ' 均可从页眉退出，服务端已失效或离线时也能清除本机会话', async () => {
    const p = page();
    await p.login(role);
    assert.equal(p.header.attrs['aria-label'], '退出登录');
    p.header.click();
    p.header.click();
    assert.equal(p.mode(), 'logout');
    assert.equal(p.root.children.length, 1);
    p.ok();
    const req = p.requests.at(-1);
    assert.equal(req.url, '/api/v1/auth/logout');
    assert.equal(req.options.headers.Authorization, 'Bearer current');
    if (role === 'event') req.reject(Error('offline'));
    else req.respond(role === 'admin' ? 200 : 401);
    await flush();
    assert.equal(p.CH.api.getToken(), '');
    assert.equal(p.CH.auth.state.unlocked, false);
    assert.equal(p.root.children.length, 0);
    assert.equal(p.header.attrs['aria-label'], '使用用户名密码登录');
  });
}

test('会话失效立即停止播放、清除旧表单并允许快速重新登录，旧的 401 不会清新会话', async () => {
  const p = page();
  await p.login('view');
  p.CH.ui.openModal({body: '<input id="auth-password" type="password">'});
  const a = p.CH.api.loadDevices().catch(e => e.status);
  const b = p.CH.api.loadEvents().catch(e => e.status);
  p.requests[1].respond(401);
  assert.equal(await a, 401);
  assert.equal(p.root.children.length, 1);
  assert.equal(p.mode(), 'login');
  assert.equal(p.CH.api.getToken(), '');
  await p.login('admin', 'new');
  p.requests[2].respond(401);
  assert.equal(await b, 401);
  assert.equal(p.CH.api.getToken(), 'new');
  assert.equal(p.mode(), undefined);
  const c = p.CH.api.loadEvents().catch(e => e.status);
  p.requests.at(-1).respond(401);
  assert.equal(await c, 401);
  assert.equal(p.mode(), 'login');
  assert.equal(p.CH.api.getToken(), '');
});

test('切换为仅事件账号前清空旧设备、录像、订阅规则与播放器状态', async () => {
  const p = page();
  await p.login('admin');
  const s = p.CH.store.state;
  for (const key of ['devices', 'events', 'recordings', 'recordPolicies', 'recordPlans']) s[key] = [{id:'old'}];
  s.eventRules = {motion: {enabled: true}};
  s.gb28181 = {enabled:true, devices:[{id:'old'}]};
  s.settings.recordingPath = '/old';
  s.talkActiveDeviceId = s.selectedDeviceId = 'old';
  s.storage = {available:true, path:'/old'};
  let closed = false;
  p.dialogs.push({close() { closed = true; }});
  const before = p.counters();
  await p.login('event', 'limited');
  for (const key of ['devices', 'events', 'recordings', 'recordPolicies', 'recordPlans']) assert.equal(s[key].length, 0);
  assert.equal(s.settings.recordingPath, '/data/recordings');
  assert.equal(s.storage.available, false);
  assert.equal(s.talkActiveDeviceId, null);
  assert.equal(s.selectedDeviceId, null);
  assert.equal(s.gb28181.devices.length, 0);
  assert.equal(s.rulesUnavailable, true);
  assert.equal(Object.keys(s.eventRules).length, 0);
  assert.equal(closed, true);
  assert.deepEqual(p.counters(), {stops: before.stops + 1, resets: before.resets + 1});
  assert.deepEqual(p.refreshes.at(-1), {role: 'event', count: 0});
});

test('旧校验和退出请求晚于新登录返回时，保留新会话', async () => {
  const p = page();
  const restoring = p.CH.auth.restore();
  await p.login('admin', 'first');
  p.requests[0].respond(401);
  assert.equal(await restoring, false);
  assert.equal(p.CH.api.getToken(), 'first');
  p.header.click();
  p.ok();
  const old = p.requests.at(-1);
  p.cancel();
  await p.login('event', 'second');
  old.respond(200);
  await flush();
  assert.equal(p.CH.api.getToken(), 'second');
  assert.equal(p.CH.auth.state.role, 'event');
  assert.equal(p.mode(), undefined);
});

test('其他标签页登录、退出时清空数据并校验新身份，忽略迟到的旧校验', async () => {
  const p = page();
  await p.login('admin');
  p.CH.store.state.devices = [{id:'old'}];
  p.storage('other');
  assert.equal(p.CH.auth.isAdmin(), false);
  assert.equal(p.CH.store.state.devices.length, 0);
  assert.equal(p.requests.at(-1).options.headers.Authorization, 'Bearer other');
  p.requests.at(-1).respond(200, session('event'));
  await flush();
  assert.equal(p.CH.auth.state.role, 'event');
  p.storage('later');
  p.storage(null);
  p.requests.at(-1).respond(200, session('admin'));
  await flush();
  assert.equal(p.CH.api.getToken(), '');
  assert.equal(p.CH.auth.state.unlocked, false);
});

test('缺失令牌的响应、存储失败和演示模式都不授予管理员权限', async () => {
  const p = page();
  p.header.click();
  p.submit();
  p.requests[0].respond(200, session('admin'));
  await flush();
  assert.equal(p.CH.auth.isAdmin(), false);
  assert.equal(p.mode(), 'login');
  p.window.localStorage.setItem = () => { throw Error('blocked'); };
  p.submit();
  p.requests[1].respond(200, session('admin','unsaved'));
  await flush();
  assert.equal(p.CH.auth.isAdmin(), false);
  assert.equal(p.CH.api.getToken(), '');
  p.CH.api.setDemo(true);
  p.header.click();
  await p.CH.auth.restore();
  assert.equal(p.requests.length, 2);
  assert.equal(p.refreshes.length, 0);
});

test('服务端已完成首次设置时改为普通登录，不重发设置或显示后端敏感详情', async () => {
  const p = page();
  p.CH.auth.markFirstRun();
  p.header.click();
  p.submit();
  p.requests[0].respond(403, {error:'private detail'});
  await flush();
  assert.equal(p.mode(), 'login');
  assert.equal(p.find('#auth-password').value, '');
  assert.equal(p.CH.auth.state.firstRun, false);
  assert.equal(p.notices.some(text => text.includes('private detail')), false);
  await p.login('admin');
  assert.equal(p.requests[1].url, '/api/v1/auth/session');
});

test('自动登录期间取消设置，迟到的登录响应不能恢复权限', async () => {
  const p = page();
  p.CH.auth.openModal('setup');
  p.submit();
  p.requests[0].respond(200);
  await flush();
  p.cancel();
  assert.equal(p.requests[1].options.signal.aborted, true);
  p.requests[1].respond(200, session('admin', 'late'));
  await flush();
  assert.equal(p.CH.api.getToken(), '');
  assert.equal(p.refreshes.length, 0);
  p.header.click();
  assert.equal(p.mode(), 'login');
});

test('切换身份时存储写入失败不会留用原管理员令牌', async () => {
  const p = page();
  await p.login('admin');
  p.CH.auth.openModal('login');
  p.window.localStorage.setItem = () => { throw Error('blocked'); };
  p.submit();
  p.requests.at(-1).respond(200, session('view', 'not-saved'));
  await flush();
  assert.equal(p.CH.auth.state.unlocked, false);
  assert.equal(p.CH.api.getToken(), '');
  assert.equal(p.refreshes.length, 1);
});
