const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function setup() {
  const state = { admin: true, session: 'first', calls: 0, changes: 0 };
  const CH = {
    router: { register(name, view) { state.view = view; } },
    ui: { openModal(options) { state.dialog = options; } },
    auth: { isAdmin: () => state.admin, requireAdmin: () => state.admin,
      passwordChanged() { state.changes++; }, handleUnauthorized() { state.expired = true; } },
    api: { getToken: () => state.session, async changePassword(old, next) {
      state.calls++;
      assert.ok(old && next && old !== next);
      return state.result;
    } }
  };
  const document = { getElementById(id) {
    if (id === 'change-password') return { addEventListener(_, fn) { state.open = fn; } };
    if (id === 'auth-open') return { addEventListener() {} };
    return null;
  }};
  const source = fs.readFileSync(path.join(__dirname, '../web/js/views/settings.js'), 'utf8');
  vm.runInNewContext(source, {window: {CH}, document});
  state.view.mount();
  const fields = {};
  state.field = name => fields[name] ||= {value: ''};
  state.submit = () => state.dialog.onConfirm({querySelector: id => state.field(id.slice('#password-'.length))});
  state.fill = () => {
    state.field('current').value = 'temporary-original';
    state.field('next').value = state.field('repeat').value = 'temporary-replacement';
  };
  return state;
}

test('改密仅管理员可用，原密码、长度、同密码、二次确认均在提交前检查', async () => {
  const s = setup();
  s.admin = false;
  s.open();
  assert.equal(s.dialog, undefined);
  s.admin = true;
  s.open();
  assert.equal((s.dialog.body.match(/type="password"/g) || []).length, 3);
  assert.equal(await s.submit(), true);
  s.fill();
  s.field('next').value = s.field('repeat').value = '短密码';
  assert.equal(await s.submit(), true);
  s.field('next').value = s.field('repeat').value = s.field('current').value;
  assert.equal(await s.submit(), true);
  s.fill();
  s.field('repeat').value = '';
  assert.equal(await s.submit(), true);
  assert.equal(s.calls, 0);
  s.fill();
  s.result = {ok: true};
  assert.equal(await s.submit(), false);
  assert.equal(s.changes, 1);
});

test('失败提示不透传敏感错误，旧弹窗不能提交到新会话', async () => {
  const s = setup();
  s.open();
  for (const status of [400, 422, 429, 500, 0]) {
    s.fill();
    s.result = {ok: false, status, error: 'private-marker'};
    assert.equal(await s.submit(), true);
    assert.ok(s.field('error').textContent);
    assert.doesNotMatch(s.field('error').textContent, /private-marker/);
    assert.equal(s.field('current').value, '');
  }
  s.fill();
  s.session = 'second';
  assert.equal(await s.submit(), false);
  assert.equal(s.calls, 5);
  assert.equal(s.changes, 0);
});

test('旧请求成功迟到不会注销后来登录的账号', async () => {
  const s = setup();
  s.open();
  s.fill();
  s.result = {ok: true};
  const pending = s.submit();
  s.session = 'second';
  await pending;
  assert.equal(s.changes, 0);
});

test('当前会话过期时关闭改密窗口并提示登录', async () => {
  const s = setup();
  s.open();
  s.fill();
  s.result = {ok: false, status: 401};
  assert.equal(await s.submit(), false);
  assert.equal(s.expired, true);
  assert.equal(s.changes, 0);
});
