const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');

const source = fs.readFileSync('web/js/views/settings.js', 'utf8');
const settle = () => new Promise(resolve => setImmediate(resolve));

function settings(admin = true) {
  const elements = {};
  const calls = [], downloads = [], prompts = [], notices = [];
  const state = { confirm: true, admin };
  const sample = category => ({
    category, total: 2, used_bytes: 220, limit_bytes: 32768, max_entries: 300,
    through: '9007199254740993', unexpected: 'synthetic-marker',
    entries: [{
      time: '2026-01-02T03:04:05Z', area: 'talk', level: 'info',
      ...(category === 'operations' ? { action: '开始对讲' } : { error: '建立对讲失败' }),
      extra: 'synthetic-marker'
    }]
  });
  const CH = {
    ui: { esc: v => String(v).replaceAll('<', '&lt;'), pageHead() { return ''; }, infoHint() { return ''; },
      toast: message => notices.push(message) },
    icon() { return ''; },
    router: { register(name, view) { this.view = view; } },
    auth: { isAdmin: () => state.admin, requireAdmin: () => state.admin, firstRunHTML() { return ''; },
      roleLabel() { return ''; }, state: { unlocked: true } },
    store: { state: { settings: {}, devices: [] } }, safety: { stopped: () => false },
  };
  const document = {
    getElementById: id => elements[id] || null,
    createElement: () => ({ click() { downloads.push(this.download); } })
  };
  const URL = {
    createObjectURL(blob) { state.blob = blob; return 'blob:test'; },
    revokeObjectURL() { state.revoked = true; }
  };
  const context = vm.createContext({
    window: { CH, confirm(label) { prompts.push(label); return state.confirm; } },
    document, URL, Blob, URLSearchParams, setTimeout, clearTimeout, AbortController,
    async fetch(path, options) {
      const [endpoint, query] = path.split('?');
      assert.equal(endpoint, '/api/v1/diagnostics');
      assert.equal(options.mode, 'same-origin');
      assert.equal(options.cache, 'no-store');
      assert.equal(options.body, undefined);
      const method = options.method, params = new URLSearchParams(query);
      calls.push({ method, params });
      const data = state.respond ? await state.respond(method, params)
        : method === 'GET' ? sample(params.get('category')) : { removed: 1 };
      return { status: 200, ok: true, json: async () => data };
    }
  });
  vm.runInContext(fs.readFileSync('web/js/api.js', 'utf8'), context);
  vm.runInContext(source, context);
  const html = CH.router.view.render();
  for (const [, id] of html.matchAll(/id="(diagnostics-[\w-]+|auth-open)"/g)) {
    elements[id] = { value: id === 'diagnostics-category' ? 'runtime' : '', isConnected: true,
      addEventListener(type, fn) { this[type] = fn; } };
  }
  CH.router.view.mount();
  const field = name => elements['diagnostics-' + name];
  async function fire(name, event = 'click') {
    const el = field(name);
    if (!el.disabled) await el[event]();
    await settle();
  }
  return { field, fire, html, calls, prompts, notices, downloads, state, sample };
}

test('log controls and reads are limited to administrators', async () => {
  const guest = settings(false);
  assert.doesNotMatch(guest.html, /diagnostics-card/);
  assert.equal(guest.calls.length, 0);
  const s = settings();
  await settle();
  assert.match(s.html, /操作日志/);
  assert.match(s.html, /运行日志/);
  assert.equal((s.html.match(/type="datetime-local"/g) || []).length, 2);
  assert.match(s.html, /重启/);
  assert.equal(s.calls[0].params.get('category'), 'runtime');
  assert.equal(Number(s.field('limit').value), 32);
  assert.match(s.field('usage').textContent, /32/);
  assert.match(s.field('list').innerHTML, /建立对讲失败/);
  s.state.admin = false;
  for (const button of ['export', 'clear', 'save-limit', 'refresh']) await s.fire(button);
  assert.equal(s.calls.length, 1);
});

test('developer stages and durations survive export but never enter operation rows', async () => {
  const s = settings();
  await settle();
  s.state.respond = (_, params) => {
    const data = s.sample(params.get('category'));
    Object.assign(data.entries[0], {level:'warn', result:'通道占用', duration_ms:0});
    return data;
  };
  await s.fire('refresh');
  assert.match(s.html, /开发者日志/);
  assert.match(s.field('description').textContent, /耗时/);
  assert.match(s.field('list').innerHTML, /警告.*talk.*建立对讲失败.*通道占用.*0 ms/);
  await s.fire('export');
  const row = JSON.parse(await s.state.blob.text()).entries[0];
  assert.equal(row.result, '通道占用');
  assert.equal(row.duration_ms, 0);
  assert.equal(row.extra, undefined);
  s.field('category').value = 'operations';
  await s.fire('category', 'change');
  assert.match(s.field('description').textContent, /登录/);
  assert.doesNotMatch(s.field('list').innerHTML, /警告|通道占用|0 ms/);
  await s.fire('export');
  assert.doesNotMatch(await s.state.blob.text(), /duration_ms|result|synthetic-marker/);
});

test('selected category and local time range bound the download and confirmed removal', async () => {
  const s = settings();
  await settle();
  s.field('category').value = 'operations';
  await s.fire('category', 'change');
  assert.match(s.field('list').innerHTML, /开始对讲/);
  const start = '2026-01-01T01:02:03', end = '2026-01-04T01:02:03';
  s.field('start').value = start;
  s.field('end').value = end;
  await s.fire('refresh');
  await s.fire('export');
  assert.match(s.downloads[0], /operations.*\.json$/);
  const contents = await s.state.blob.text();
  assert.ok(!contents.includes('synthetic-marker'));
  assert.equal(JSON.parse(contents).entries[0].action, '开始对讲');
  assert.ok(s.state.revoked);
  s.state.confirm = false;
  await s.fire('clear');
  assert.ok(!s.calls.some(c => c.method === 'DELETE'));
  assert.match(s.prompts.at(-1), /操作日志/);
  s.state.confirm = true;
  await s.fire('clear');
  const remove = s.calls.find(c => c.method === 'DELETE');
  const download = s.calls.find(c => c.params.get('download') === '1');
  for (const call of [remove, download]) {
    assert.equal(call.params.get('category'), 'operations');
    assert.equal(call.params.get('start'), new Date(start).toISOString());
    assert.equal(call.params.get('end'), new Date(end).toISOString());
    assert.equal(call.params.get('through'), '9007199254740993');
  }
});

test('reversed or unfinished ranges never cause a broad delete, quotas are per category', async () => {
  const s = settings();
  await settle();
  s.field('start').value = '2026-01-03T12:00';
  s.field('end').value = '2026-01-01T12:00';
  await s.fire('refresh');
  await s.fire('clear');
  s.field('start').value = '';
  s.field('start').validity = { badInput: true };
  await s.fire('refresh');
  await s.fire('export');
  assert.equal(s.calls.length, 1);
  s.field('end').value = '';
  s.field('start').validity.badInput = false;
  await s.fire('refresh');
  s.field('limit').value = '1.5';
  await s.fire('save-limit');
  s.field('limit').value = '4';
  s.state.confirm = false;
  await s.fire('save-limit');
  assert.equal(s.calls.filter(c => c.method === 'PATCH').length, 0);
  s.state.confirm = true;
  await s.fire('save-limit');
  const updates = s.calls.filter(c => c.method === 'PATCH');
  assert.equal(updates.length, 1);
  assert.equal(updates[0].params.get('category'), 'runtime');
  assert.equal(updates[0].params.get('limit_kib'), '4');
  assert.equal(updates[0].params.size, 2);
});

test('stale responses, unsupported backends and raw transport errors cannot populate the log', async () => {
  const s = settings();
  await settle();
  let resolve;
  s.state.respond = () => new Promise(done => { resolve = done; });
  const old = s.fire('refresh');
  s.state.respond = null;
  s.field('category').value = 'operations';
  await s.fire('category', 'change');
  resolve(s.sample('runtime'));
  await old;
  assert.match(s.field('list').innerHTML, /开始对讲/);
  assert.doesNotMatch(s.field('list').innerHTML, /建立对讲失败/);
  s.state.respond = () => ({ entries: [{error: 'synthetic-marker'}] });
  await s.fire('refresh');
  assert.ok(!s.field('list').innerHTML.includes('synthetic-marker'));
  assert.ok(s.field('clear').disabled && s.field('export').disabled);
  s.state.respond = () => { throw Error('synthetic-marker'); };
  await s.fire('refresh');
  assert.ok(!s.notices.join('').includes('synthetic-marker'));
  assert.ok(!s.field('list').innerHTML.includes('synthetic-marker'));
});

test('downloads reject a changed selection and nested untrusted fields', async () => {
  const s = settings();
  await settle();
  s.state.respond = () => ({ ...s.sample('runtime'), through: '9007199254740994' });
  await s.fire('export');
  assert.equal(s.downloads.length, 0);
  s.state.respond = () => {
    const data = s.sample('runtime');
    data.entries[0].error = { extra: 'synthetic-marker' };
    return data;
  };
  await s.fire('export');
  assert.equal(s.downloads.length, 0);
  await s.fire('refresh');
  assert.ok(s.field('clear').disabled);
});

test('empty categories allow quota changes without allowing export or removal', async () => {
  const s = settings();
  await settle();
  s.state.respond = () => ({ ...s.sample('runtime'), total: 0, entries: [], through: '0', used_bytes: 0 });
  await s.fire('refresh');
  assert.ok(s.field('clear').disabled && s.field('export').disabled);
  assert.ok(!s.field('save-limit').disabled);
  assert.match(s.field('list').innerHTML, /暂无/);
});
