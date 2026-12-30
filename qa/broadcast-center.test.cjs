/* 广播中心（媒体库 + 任务记录 + 定时播送）前端契约测试。
 * 只依赖 web/js/api.js 与 web/js/views/broadcast.js 的公开契约；所有网络调用均被 stub，
 * 设备 ID / 媒体 ID 使用 cam-gate、m-gate 这类占位名。 */
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const API_SRC = fs.readFileSync(path.join(ROOT, 'web/js/api.js'), 'utf8');
const VIEW_SRC = fs.readFileSync(path.join(ROOT, 'web/js/views/broadcast.js'), 'utf8');
const PREFIX = '/api/v1';
const File = require('node:buffer').File;
const { Response, Blob, FormData } = globalThis;

function jsonResponse(payload, status = 200) {
  return new Response(JSON.stringify(payload), { status, headers: { 'Content-Type': 'application/json' } });
}

/* 真实 api.js + stub fetch：不产生任何网络请求。 */
function apiClient(initialReply) {
  const storage = new Map();
  const calls = [];
  let reply = initialReply || (() => jsonResponse({}));
  const window = {
    CH: { auth: { handleUnauthorized() {} } },
    FormData, Blob, File,
    localStorage: {
      getItem: key => (storage.has(key) ? storage.get(key) : null),
      setItem: (key, value) => storage.set(key, String(value)),
      removeItem: key => storage.delete(key)
    }
  };
  vm.runInNewContext(API_SRC, {
    window,
    fetch: async (url, opts) => { calls.push({ url, opts }); return reply(url, opts); },
    setTimeout, clearTimeout, AbortController, Response, Blob, FormData, File
  });
  const api = window.CH.api;
  api.setToken('test-only');
  return { api, calls, respond(fn) { reply = fn; } };
}

function header(opts, name) {
  const h = (opts && opts.headers) || {};
  if (typeof h.get === 'function') return h.get(name);
  const hit = Object.keys(h).find(k => k.toLowerCase() === name.toLowerCase());
  return hit === undefined ? undefined : h[hit];
}

function assertAuthenticated(call) {
  assert.equal(header(call.opts, 'Authorization'), 'Bearer test-only');
}

function plain(value) {
  return JSON.parse(JSON.stringify(value));
}

/* ---------------- API 客户端契约 ---------------- */

test('广播媒体库与任务列表：GET 同源 PREFIX 下的地址并返回完整载荷', async () => {
  const mediaItem = { id: 'm-gate', name: '晨间提示', ext: '.wav', size: 4096, created_at: '2026-01-02T03:04:05Z', url: PREFIX + '/broadcast/media/m-gate' };
  const taskItem = { id: 't-gate', name: '晨间广播', status: 'pending', created_at: '2026-01-02T03:04:05Z', device_ids: ['cam-gate'], total_devices: 1, ok_devices: 0, failed_devices: 0 };
  const mediaPayload = { items: [mediaItem], total_bytes: 4096, limit_bytes: 200 << 20, max_file_bytes: 10 << 20 };
  const tasksPayload = { items: [taskItem] };
  const { api, calls, respond } = apiClient();
  respond(url => {
    if (url === PREFIX + '/broadcast/media') return jsonResponse(mediaPayload);
    if (url === PREFIX + '/broadcast/tasks') return jsonResponse(tasksPayload);
    throw new Error('意外的请求地址：' + url);
  });

  const media = await api.mediaLibrary();
  assert.deepEqual(plain(media), mediaPayload);
  const tasks = await api.broadcastTasks();
  assert.deepEqual(plain(tasks), tasksPayload);

  assert.equal(calls.length, 2);
  for (const [call, url] of [[calls[0], PREFIX + '/broadcast/media'], [calls[1], PREFIX + '/broadcast/tasks']]) {
    assert.equal(call.url, url);
    assert.equal(String(call.opts.method || 'GET').toUpperCase(), 'GET');
    assertAuthenticated(call);
    assert.equal(call.opts.body, undefined);
  }
});

test('uploadMedia 以 multipart/form-data 的 file 字段上传，Content-Type 留给 FormData 生成', async () => {
  const file = new File([Buffer.from('RIFF....WAVE')], '提示音.wav', { type: 'audio/wav' });
  const payload = { item: { id: 'm-new', name: '提示音', ext: '.wav', size: file.size } };
  const { api, calls } = apiClient(() => jsonResponse(payload, 201));

  const result = await api.uploadMedia(file);
  assert.equal(calls.length, 1);
  const call = calls[0];
  assert.equal(call.url, PREFIX + '/broadcast/media');
  assert.equal(String(call.opts.method || '').toUpperCase(), 'POST');
  assertAuthenticated(call);
  assert.ok(call.opts.body instanceof FormData, '上传体必须是 FormData（由浏览器自动设置 boundary）');
  assert.equal(call.opts.body.get('file').name, '提示音.wav');
  assert.equal(call.opts.body.get('file').size, file.size);
  // 不得手写无 boundary 的 multipart 头；若显式设置则必须带 boundary。
  const ct = header(call.opts, 'Content-Type');
  assert.ok(ct === undefined || /multipart\/form-data;\s*boundary=/i.test(ct), 'Content-Type 必须由 FormData 生成 boundary');
  const data = result && result.ok === true ? result.data : result;
  assert.deepEqual(plain(data), payload);
});

test('deleteMedia 与 mediaBlob 使用带 id 的媒体地址、DELETE/GET 与鉴权；mediaBlob 返回 Blob', async () => {
  const { api, calls, respond } = apiClient();
  respond((url, opts) => {
    if (String(opts.method || 'GET').toUpperCase() === 'GET' && url.endsWith('/media/m-gate')) {
      return new Response(new Blob(['RIFFaudio']), { status: 200, headers: { 'Content-Type': 'audio/wav' } });
    }
    return jsonResponse({ ok: true });
  });

  const blob = await api.mediaBlob('m-gate');
  assert.equal(calls[0].url, PREFIX + '/broadcast/media/m-gate');
  assert.equal(String(calls[0].opts.method || 'GET').toUpperCase(), 'GET');
  assertAuthenticated(calls[0]);
  assert.ok(blob && typeof blob.arrayBuffer === 'function', 'mediaBlob 必须解析为 Blob');
  assert.equal(await blob.text(), 'RIFFaudio');

  const deleted = await api.deleteMedia('m-gate');
  assert.equal(calls[1].url, PREFIX + '/broadcast/media/m-gate');
  assert.equal(String(calls[1].opts.method || '').toUpperCase(), 'DELETE');
  assertAuthenticated(calls[1]);
  assert.equal(deleted.ok, true);
  assert.deepEqual(plain(deleted.data), { ok: true });
});

test('任务记录 CRUD：create/update/delete 的方法、地址、JSON 体与 {ok,data} 解包', async () => {
  const created = { item: { id: 't-new', name: '晚间广播', status: 'scheduled', device_ids: ['cam-gate'], media_ids: ['m-gate'], scheduled_at: '2026-01-02T12:00:00Z', total_devices: 1, ok_devices: 0, failed_devices: 0, created_at: '2026-01-02T03:04:05Z' } };
  const updated = { item: Object.assign({}, created.item, { status: 'canceled' }) };
  const { api, calls, respond } = apiClient();
  respond((url, opts) => {
    const method = String(opts.method || 'GET').toUpperCase();
    if (method === 'POST' && url.endsWith('/broadcast/tasks')) return jsonResponse(created, 201);
    if (method === 'PATCH' && url.endsWith('/broadcast/tasks/t-new')) return jsonResponse(updated);
    return jsonResponse({ ok: true });
  });

  const createPayload = { name: '晚间广播', device_ids: ['cam-gate'], media_ids: ['m-gate'], scheduled_at: '2026-01-02T12:00:00Z' };
  const createResult = await api.createBroadcastTask(createPayload);
  assert.equal(calls[0].url, PREFIX + '/broadcast/tasks');
  assert.equal(String(calls[0].opts.method || '').toUpperCase(), 'POST');
  assertAuthenticated(calls[0]);
  assert.match(header(calls[0].opts, 'Content-Type') || '', /^application\/json\b/i);
  assert.deepEqual(JSON.parse(calls[0].opts.body), createPayload);
  assert.equal(createResult.ok, true);
  assert.deepEqual(plain(createResult.data), created);

  const patch = { status: 'canceled' };
  const updateResult = await api.updateBroadcastTask('t-new', patch);
  assert.equal(calls[1].url, PREFIX + '/broadcast/tasks/t-new');
  assert.equal(String(calls[1].opts.method || '').toUpperCase(), 'PATCH');
  assertAuthenticated(calls[1]);
  assert.deepEqual(JSON.parse(calls[1].opts.body), patch);
  assert.equal(updateResult.ok, true);
  assert.deepEqual(plain(updateResult.data), updated);

  const deleteResult = await api.deleteBroadcastTask('t-new');
  assert.equal(calls[2].url, PREFIX + '/broadcast/tasks/t-new');
  assert.equal(String(calls[2].opts.method || '').toUpperCase(), 'DELETE');
  assertAuthenticated(calls[2]);
  assert.equal(deleteResult.ok, true);
  assert.deepEqual(plain(deleteResult.data), { ok: true });
});

/* ---------------- 视图测试工具 ---------------- */

function esc(value) {
  return String(value == null ? '' : value)
    .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
}

/* 与 web/js/ui.js 的 fmtSize 一致：参数单位是 MB。 */
function fmtSize(mb) {
  return mb >= 1024 ? (mb / 1024).toFixed(2) + ' GB' : Math.round(mb) + ' MB';
}

function emptyState(title, desc) {
  return '<div class="empty-state"><strong>' + esc(title) + '</strong><span>' + esc(desc || '') + '</span></div>';
}

function makeDocument() {
  const elements = Object.create(null);

  function makeElement(id) {
    const el = {
      id,
      _html: '',
      _text: '',
      _extra: '',
      _handlers: Object.create(null),
      value: '',
      files: [],
      disabled: false,
      hidden: false,
      checked: false,
      className: '',
      dataset: {},
      style: {},
      parentNode: null,
      children: [],
      get innerHTML() { return this._html + this._extra; },
      set innerHTML(value) { this._html = String(value == null ? '' : value); this._extra = ''; },
      get textContent() { return this._text; },
      set textContent(value) { this._text = String(value == null ? '' : value); },
      get outerHTML() { return '<div id="' + this.id + '">' + this.innerHTML + this._text + '</div>'; },
      addEventListener(type, cb) {
        (this._handlers[type] = this._handlers[type] || []).push(cb);
        if (type !== 'close') this[type] = cb; // 保留原生 dialog.close()，兼容已有 element.click() 调用
      },
      removeEventListener() {},
      appendChild(child) { this.children.push(child); this._extra += child.outerHTML || child.textContent || child.innerHTML || ''; return child; },
      setAttribute() {}, getAttribute() { return null; }, removeAttribute() {},
      querySelector() { return null; }, querySelectorAll() { return []; },
      closest() { return null; }, matches() { return false; },
      showModal() { this.open = true; },
      close() { this.open = false; fire(this, 'close'); },
      focus() {}, select() {}, scrollIntoView() {}, remove() {},
      classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } }
    };
    return el;
  }

  const document = {
    getElementById(id) { return elements[id] || (elements[id] = makeElement(id)); },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    createElement(tag) { return makeElement('__' + tag + '_' + Object.keys(elements).length); },
    addEventListener() {},
    get body() { return this.getElementById('__body'); }
  };
  return { elements, document };
}

function fire(el, type, extra) {
  const event = Object.assign({
    type, target: el, currentTarget: el, preventDefault() {}, stopPropagation() {},
    key: '', value: el ? el.value : ''
  }, extra || {});
  for (const handler of ((el && el._handlers && el._handlers[type]) || [])) handler.call(el, event);
}

async function settle(rounds = 6) {
  for (let i = 0; i < rounds; i++) await new Promise(resolve => setImmediate(resolve));
}

function stripTags(value) {
  return String(value == null ? '' : value).replace(/<[^>]*>/g, ' ').replace(/&[a-z#0-9]+;/gi, ' ')
    .replace(/\s+/g, ' ').trim();
}

function elementText(el) {
  if (!el) return '';
  return stripTags((el.innerHTML || '') + ' ' + (el.textContent || ''));
}

const MEDIA_PAYLOAD = {
  items: [
    { id: 'm-gate', name: '晨间提示', ext: '.wav', size: 3 * 1024 * 1024, created_at: '2026-01-02T03:04:05Z', url: PREFIX + '/broadcast/media/m-gate' },
    { id: 'm-yard', name: 'yard-alarm', ext: '.mp3', size: 1 * 1024 * 1024, created_at: '2026-01-01T03:04:05Z', url: PREFIX + '/broadcast/media/m-yard' }
  ],
  total_bytes: 4 * 1024 * 1024,
  limit_bytes: 200 * 1024 * 1024,
  max_file_bytes: 10 * 1024 * 1024
};

/* 加载视图。api 默认全部 stub；realApi=true 时在沙箱内加载真实 api.js 并用 fetch stub 观察网络。 */
function loadPage(options = {}) {
  const { elements, document } = makeDocument();
  const calls = [];
  const toasts = [];
  const fetches = [];
  const storage = new Map();
  const mediaPayload = options.media || { items: [], total_bytes: 0, limit_bytes: 200 * 1024 * 1024, max_file_bytes: 10 * 1024 * 1024 };
  const taskItems = options.tasks || [];
  const devices = options.devices || [];

  const stubApi = {
    async mediaLibrary() { calls.push('mediaLibrary'); return plain(mediaPayload); },
    async broadcastTasks() { calls.push('broadcastTasks'); return { items: plain(taskItems) }; },
    async uploadMedia() { calls.push('uploadMedia'); throw new Error('测试 stub 不应收到非法上传'); },
    async deleteMedia(id) { calls.push('deleteMedia:' + id); return { ok: true, data: { ok: true } }; },
    async createBroadcastTask() { calls.push('createBroadcastTask'); return { ok: true, data: { item: { id: 't-new' } } }; },
    async updateBroadcastTask(id, patch) { calls.push('updateBroadcastTask:' + id); return { ok: true, data: { item: { id, status: patch && patch.status } } }; },
    async deleteBroadcastTask(id) { calls.push('deleteBroadcastTask:' + id); return { ok: true, data: { ok: true } }; },
    async speech() { calls.push('speech'); throw new Error('unused'); },
    async talk() { calls.push('talk'); return { ok: true }; },
    async sendAudio() { calls.push('sendAudio'); }
  };

  const hub = {
    router: { register(name, view) { this.name = name; this.view = view; } },
    ui: {
      esc, fmtSize, emptyState,
      toast(message) { toasts.push(String(message)); },
      fmtDateTime(value) { return String(value || ''); },
      fmtTime(value) { return String(value || ''); }
    },
    auth: { requireAdmin() { return true; } },
    store: { state: { devices: plain(devices) }, PROTOCOL_LABELS: {} },
    api: Object.assign(stubApi, options.api || {})
  };

  const window = {
    CH: hub,
    document,
    FormData, Blob, File, Response,
    localStorage: {
      getItem: key => (storage.has(key) ? storage.get(key) : null),
      setItem: (key, value) => storage.set(key, String(value)),
      removeItem: key => storage.delete(key)
    }
  };

  const sandbox = {
    window, document, AbortController, File, Blob, FormData, Response,
    URL: { createObjectURL() { return 'blob:test-only'; }, revokeObjectURL() {} },
    navigator: { mediaDevices: null },
    setTimeout, clearTimeout, setImmediate, console,
    performance: { now: () => Date.now() }
  };
  vm.createContext(sandbox);

  if (options.realApi) {
    sandbox.fetch = async (url, opts) => {
      fetches.push({ url: String(url), opts });
      return options.respond ? options.respond(String(url), opts) : jsonResponse({});
    };
    vm.runInContext(API_SRC, sandbox);
    window.CH.api.setToken('test-only');
  }

  vm.runInContext(VIEW_SRC, sandbox);
  return { hub, view: hub.router.view, elements, document, calls, toasts, fetches, window, sandbox };
}

/* ---------------- 页面契约 ---------------- */

test('广播中心 render 保留全部既有控件 id，并新增媒体库与任务记录控件 id', () => {
  const { view } = loadPage();
  assert.equal(typeof view.render, 'function');
  const html = view.render();
  const ids = [
    'broadcast-media-list', 'broadcast-media-input', 'broadcast-media-upload', 'broadcast-media-status',
    'broadcast-media-usage', 'broadcast-tasks', 'broadcast-tasks-refresh',
    'broadcast-files', 'broadcast-record', 'broadcast-record-status', 'broadcast-text', 'broadcast-voice',
    'broadcast-speech', 'speech-status', 'broadcast-segments', 'broadcast-at', 'broadcast-start',
    'broadcast-stop', 'broadcast-status'
  ];
  for (const id of ids) assert.match(html, new RegExp('id="' + id + '"'), '缺少控件 id：' + id);
});

test('媒体库渲染：每行带 data-media-id 及添加/删除按钮，显示容量占用', async () => {
  const page = loadPage({ media: MEDIA_PAYLOAD });
  page.view.mount();
  await settle();

  assert.ok(page.calls.includes('mediaLibrary'), 'mount 后应加载媒体库');
  const list = page.document.getElementById('broadcast-media-list');
  const html = list.innerHTML || '';
  for (const id of ['m-gate', 'm-yard']) {
    assert.ok(html.includes('data-media-id="' + id + '"'), '媒体行缺少 data-media-id：' + id);
  }
  // 按 data-media-id 切片，逐行检查按钮。
  for (const [id, name] of [['m-gate', '晨间提示'], ['m-yard', 'yard-alarm']]) {
    const start = html.indexOf('data-media-id="' + id + '"');
    const next = html.indexOf('data-media-id="', start + 1);
    const row = html.slice(start, next === -1 ? html.length : next);
    assert.ok(row.includes('data-media-add'), id + ' 行缺少 data-media-add');
    assert.ok(row.includes('data-media-del'), id + ' 行缺少 data-media-del');
    assert.ok(row.includes(name), id + ' 行缺少媒体名');
  }
  assert.equal((html.match(/data-media-id=/g) || []).length, 2);

  const usage = elementText(page.document.getElementById('broadcast-media-usage'));
  assert.match(usage, /4(?:\.0+)?\s*MB/, '容量占用应显示已用 4 MB，实际：' + usage);
  assert.match(usage, /200(?:\.0+)?\s*MB/, '容量占用应显示上限 200 MB，实际：' + usage);
  assert.ok(usage.length > 0 && usage !== 'undefined');
});

test('媒体库空态使用中文文案而不是空白', async () => {
  const page = loadPage({ media: { items: [], total_bytes: 0, limit_bytes: 200 * 1024 * 1024, max_file_bytes: 10 * 1024 * 1024 } });
  page.view.mount();
  await settle();

  const text = elementText(page.document.getElementById('broadcast-media-list'));
  assert.match(text, /[\u4e00-\u9fff]/, '空态必须有中文文案');
  assert.match(text, /暂无|还没有|尚未|没有|为空/, '空态文案应说明当前没有音频，实际：' + text);
});

test('任务记录渲染：混合状态徽标、成功/失败计数、取消按钮只出现在 pending/scheduled 行', async () => {
  const base = { name: '任务', created_at: '2026-01-02T03:04:05Z', device_ids: ['cam-gate'] };
  const tasks = [
    Object.assign({}, base, { id: 't-pending', name: '待执行任务', status: 'pending', total_devices: 1, ok_devices: 0, failed_devices: 0 }),
    Object.assign({}, base, { id: 't-scheduled', name: '定时任务', status: 'scheduled', scheduled_at: '2026-01-02T12:00:00Z', total_devices: 1, ok_devices: 0, failed_devices: 0 }),
    Object.assign({}, base, { id: 't-running', name: '执行中任务', status: 'running', started_at: '2026-01-02T03:05:00Z', total_devices: 2, ok_devices: 1, failed_devices: 0 }),
    Object.assign({}, base, { id: 't-done', name: '完成任务', status: 'done', total_devices: 3, ok_devices: 2, failed_devices: 1, ended_at: '2026-01-02T03:06:00Z' }),
    Object.assign({}, base, { id: 't-failed', name: '失败任务', status: 'failed', total_devices: 2, ok_devices: 0, failed_devices: 2, error: '设备无响应', ended_at: '2026-01-02T03:07:00Z' }),
    Object.assign({}, base, { id: 't-canceled', name: '取消任务', status: 'canceled', total_devices: 1, ok_devices: 0, failed_devices: 0, ended_at: '2026-01-02T03:08:00Z' })
  ];
  const page = loadPage({ tasks });
  page.view.mount();
  await settle();

  assert.ok(page.calls.includes('broadcastTasks'), 'mount 后应加载任务记录');
  const html = page.document.getElementById('broadcast-tasks').innerHTML || '';
  assert.equal((html.match(/data-task-id=/g) || []).length, tasks.length, '每条任务都应渲染 data-task-id');
  for (const task of tasks) assert.ok(html.includes('data-task-id="' + task.id + '"'), '缺少任务行：' + task.id);

  const rowFor = id => {
    const start = html.indexOf('data-task-id="' + id + '"');
    const next = html.indexOf('data-task-id="', start + 1);
    return html.slice(start, next === -1 ? html.length : next);
  };
  const badgeFor = row => {
    const match = row.match(/<span\b[^>]*class="[^"]*\bbadge\b[^"]*"[^>]*>([\s\S]*?)<\/span>/i);
    return match ? stripTags(match[1]) : '';
  };

  const expected = {
    pending: /待执行|待处理|待发送|等待|排队/,
    scheduled: /已计划|已排期|已安排|定时|计划|待播/,
    running: /执行中|运行中|播送中|发送中|进行中|广播中/,
    done: /已完成|完成|成功/,
    failed: /失败/,
    canceled: /已取消|取消/
  };
  for (const task of tasks) {
    const row = rowFor(task.id);
    assert.match(row, /class="[^"]*\bbadge\b[^"]*"/, task.id + ' 行缺少状态徽标');
    const badge = badgeFor(row);
    assert.match(badge, expected[task.status], task.id + ' 状态徽标文案不符：' + badge);
  }

  // 成功/失败计数：用完成/失败任务核对真实数字。
  const countPattern = (word, n) => new RegExp('(?:' + word + '\\D{0,4}' + n + '(?!\\d)|' + n + '\\s*(?:台|个|路)?\\s*' + word + ')');
  const doneRow = rowFor('t-done');
  assert.match(stripTags(doneRow), countPattern('成功', 2), '完成任务应显示成功 2：' + stripTags(doneRow));
  assert.match(stripTags(doneRow), countPattern('失败', 1), '完成任务应显示失败 1：' + stripTags(doneRow));
  const failedRow = rowFor('t-failed');
  assert.match(stripTags(failedRow), countPattern('成功', 0), '失败任务应显示成功 0：' + stripTags(failedRow));
  assert.match(stripTags(failedRow), countPattern('失败', 2), '失败任务应显示失败 2：' + stripTags(failedRow));

  // 取消按钮只对仍可取消的状态（pending / scheduled）出现。
  for (const task of tasks) {
    const row = rowFor(task.id);
    const hasCancel = /data-task-cancel(?=[\s>=])/.test(row);
    const shouldHave = task.status === 'pending' || task.status === 'scheduled';
    assert.equal(hasCancel, shouldHave, task.id + '（' + task.status + '）取消按钮出现与否不符');
  }
});

/* ---------------- 上传预校验：走真实 api.js，fetch stub 记录网络 ---------------- */

function uploadPrecheckCase(file, expectedMessage) {
  return async () => {
    const page = loadPage({ realApi: true, respond: () => jsonResponse({ item: { id: 'm-never' } }, 201) });
    page.view.mount();
    await settle();
    const baseline = page.fetches.length;

    const input = page.document.getElementById('broadcast-media-input');
    input.files = [file];
    input.value = 'C:\\fakepath\\' + file.name;
    fire(input, 'change', { target: input, files: input.files });
    const button = page.document.getElementById('broadcast-media-upload');
    fire(button, 'click', { target: button });
    await settle();

    const mediaFetches = page.fetches.slice(baseline).filter(call => String(call.url).includes('/broadcast/media'));
    assert.equal(mediaFetches.length, 0, '预校验失败时不得发起任何媒体上传请求，实际：' + JSON.stringify(mediaFetches.map(c => c.url)));

    const feedback = [elementText(page.document.getElementById('broadcast-media-status')), page.toasts.join(' ')].join(' ').trim();
    assert.match(feedback, /[\u4e00-\u9fff]/, '预校验失败必须给出中文提示，实际：' + feedback);
    assert.match(feedback, expectedMessage, '中文提示不符合预期：' + feedback);
  };
}

test('上传预校验：非法扩展名（.txt）不发请求并给出中文提示', uploadPrecheckCase(
  new File(['not audio'], 'notes.txt', { type: 'text/plain' }),
  /不接受|仅支持|格式|扩展名|类型|不支持|音频文件/
));

test('上传预校验：超过 10MB 不发请求并给出中文提示', uploadPrecheckCase(
  new File([Buffer.alloc(10 * 1024 * 1024 + 1)], 'oversize.wav', { type: 'audio/wav' }),
  /10\s*(?:\.0+)?\s*(?:MB|M|兆)|大小|上限|过大|超过/
));

/* ---------------- 既有纯函数未回归 ---------------- */

test('CH.Broadcast 仍导出 encode/chunks/pacedSend，编码、分包与帧节奏行为不变', async () => {
  // 用与旧用例相同的 vm 方式重新加载视图，确保 CH.Broadcast 的导出未回归。
  const storage = new Map();
  const CH = { ui: {}, store: { state: { devices: [], settings: {} }, PROTOCOL_LABELS: {} }, router: { register(n, v) { this.view = v; } } };
  const window = { CH, localStorage: { getItem: k => storage.get(k) ?? null, setItem: (k, v) => storage.set(k, v), removeItem: k => storage.delete(k) } };
  vm.runInNewContext(VIEW_SRC, {
    window, AbortController, document: makeDocument().document, File,
    setTimeout, clearTimeout
  });
  assert.equal(typeof CH.Broadcast.encode, 'function');
  assert.equal(typeof CH.Broadcast.chunks, 'function');
  assert.equal(typeof CH.Broadcast.pacedSend, 'function');

  const mono = new Float32Array([0, 0.999, -0.999, 0]);
  const encoded = CH.Broadcast.encode({ numberOfChannels: 1, length: 4, getChannelData: () => mono }, 8000);
  assert.deepEqual(Array.from(encoded), [0xd5, 0xaa, 0x2a, 0xd5]);

  const source = new Uint8Array(1801); source.fill(0x44);
  const parts = CH.Broadcast.chunks(source);
  assert.deepEqual(Array.from(parts, p => p.length), [1600, 320]);
  assert.equal(parts[1][319], 0xd5, '不足 160 字节的尾包仍需补齐静音');
  assert.equal(parts.flatMap(p => Array.from(p)).filter(x => x === 0x44).length, 1801, '分包不得丢失数据');

  let now = 0; const starts = [];
  await CH.Broadcast.pacedSend([[new Uint8Array(640)]], async frame => {
    assert.equal(frame.length, 160);
    starts.push(now); now += 7;
  }, { aborted: false }, () => now, async ms => { now += ms; });
  assert.deepEqual(starts, [0, 20, 40, 60]);
  assert.equal(now, 80);
});

function openStudio(options = {}) {
  const submitted = [];
  const page = loadPage({
    media: MEDIA_PAYLOAD, devices: [{ ID: 'speaker', Enabled: true, Capabilities: { Talk: true } }],
    ...options,
    api: {
      async createBroadcastTask(body) {
        submitted.push(plain(body));
        return { ok: true, data: { item: { id: 'created' } } };
      },
      ...options.api
    }
  });
  const el = id => page.document.getElementById('broadcast-' + id);
  const speaker = { value: 'speaker', checked: true };
  const selected = [];
  page.document.querySelectorAll = selector => selector.includes('broadcast-device')
    ? (selector.includes(':checked') && !speaker.checked ? [] : [speaker])
    : selected;
  const click = (id, dataset) => fire(el(id), 'click', dataset ? { target: { dataset } } : {});
  page.view.mount();
  return { ...page, el, click, speaker, submitted, selected };
}

test('新建与媒体库分开弹窗，秒级定时，纯文字无需客户端解码，退出页面不取消后台任务', async () => {
  const page = openStudio();
  await settle();
  const html = page.view.render();
  assert.equal((html.match(/<dialog\b/g) || []).length, 2);
  assert.match(html, /id="broadcast-at"[^>]*step="1"/);
  assert.match(html, /bc-sources/);
  page.click('new');
  assert.equal(page.document.getElementById('bc-dialog').open, true);
  page.speaker.checked = true;
  page.el('name').value = '测试任务';
  page.el('text').value = '完整的最后一个字';
  page.el('at').value = '2099-01-02T12:13:47';
  await page.el('start').click();
  page.view.unmount();
  assert.deepEqual(page.submitted, [{
    name: '测试任务', device_ids: ['speaker'], media_ids: [], voice: 'cmn', text: '完整的最后一个字',
    scheduled_at: new Date('2099-01-02T12:13:47').toISOString()
  }]);
  assert.ok(!page.calls.some(v => /talk|sendAudio|updateBroadcastTask/.test(v)));
});

test('逐行重发保留重复媒体、文字、音色与设备选择，允许改设备和时间，运行中可停止', async () => {
  const page = openStudio({ tasks: [{
    id: 'old', name: '前一条', status: 'running', text: 'end', voice: 'en-us',
    device_ids: ['speaker'], media_ids: ['m-gate','m-yard','m-gate']
  }] });
  await settle();
  assert.match(page.el('tasks').innerHTML, /data-task-replay="old"/);
  assert.match(page.el('tasks').innerHTML, /data-task-stop="old"/);
  page.click('tasks', { taskStop: 'old' });
  await settle();
  assert.ok(page.calls.includes('updateBroadcastTask:old'));
  page.speaker.checked = false;
  page.click('tasks', { taskReplay: 'old' });
  await settle();
  assert.equal(page.speaker.checked, true);
  assert.equal(page.el('name').value, '前一条');
  assert.equal(page.el('text').value, 'end');
  assert.equal(page.el('voice').value, 'en-us');
  assert.match(page.el('segments').innerHTML, /晨间提示/);
  page.speaker.value = 'changed';
  page.el('at').value = '2099-03-04T10:00:01';
  page.click('now');
  await page.el('start').click();
  assert.deepEqual(page.submitted, [{
    name:'前一条', device_ids:['changed'], media_ids:['m-gate','m-yard','m-gate'],
    text:'end', voice:'en-us', scheduled_at:''
  }]);
});

test('本地与媒体库混排，上传失败不发残缺任务，重试复用已上传的片段', async () => {
  const uploads = [];
  const page = openStudio({ api: {
    async uploadMedia(file) {
      uploads.push(file.name);
      if (uploads.length === 2) return {ok:false,status:500};
      return { ok:true, data:{item:{id:'clip-'+uploads.length, name:file.name, size:file.size}} };
    }
  }});
  await settle();
  page.el('files').files = [new File(['first'], 'first.wav'), new File(['last'], 'last.wav')];
  fire(page.el('files'),'change');
  page.el('media-select').value = 'm-gate';
  page.click('media-append');
  await page.el('start').click();
  assert.equal(page.submitted.length,0);
  assert.match(page.el('status').textContent,/上传失败.*写权限/);
  await page.el('start').click();
  assert.deepEqual(uploads,['first.wav','last.wav','last.wav']);
  assert.deepEqual(page.submitted[0].media_ids,['clip-1','clip-3','m-gate']);
});

test('管理弹窗按选中行重命名和批删，直接引用媒体 ID 无需下载', async () => {
  const renamed = [];
  const page = openStudio({ api: {async renameMedia(id,name){renamed.push([id,name]);return {ok:true};}} });
  page.window.confirm = () => true;
  page.window.prompt = () => '改名';
  await settle();
  page.click('library-open');
  assert.equal(page.el('library').open,true);
  page.selected.push({value:'m-gate'});
  page.click('media-rename');
  await settle();
  assert.deepEqual(renamed,[['m-gate','改名']]);
  page.selected.push({value:'m-yard'});
  page.click('media-delete');
  await settle();
  assert.deepEqual(page.calls.filter(v=>v.startsWith('deleteMedia:')),['deleteMedia:m-gate','deleteMedia:m-yard']);
  page.click('media-list',{mediaAdd:'m-gate'});
  await settle();
  page.speaker.checked = true;
  await page.el('start').click();
  assert.deepEqual(page.submitted[0].media_ids,['m-gate']);
});

test('录音分段超限立即停收并释放麦克风，未超限的录音按实际格式保存', async () => {
  let recorder, releases = 0;
  const uploaded = [];
  const page = openStudio({api:{async uploadMedia(file){
    uploaded.push(file);
    return {ok:true,data:{item:{id:'recorded'}}};
  }}});
  page.sandbox.navigator.mediaDevices = { async getUserMedia() {
    return {getTracks(){return [{stop(){releases++;}}];}};
  }};
  page.sandbox.MediaRecorder = page.window.MediaRecorder = class {
    constructor(){recorder=this;this.mimeType='audio/mp4';}
    start(slice){this.slice=slice;this.state='recording';}
    stop(){this.state='inactive';this.onstop();}
  };
  await settle();
  await page.el('record').click();
  assert.ok(recorder.slice > 0);
  recorder.ondataavailable({data:{size:10*1024*1024}});
  recorder.ondataavailable({data:{size:1}});
  assert.equal(releases,1);
  assert.match(page.el('record-status').textContent,/10\s*MB/);
  await page.el('record').click();
  recorder.ondataavailable({data:new Blob(['recording'])});
  await page.el('record').click();
  await page.el('start').click();
  assert.equal(releases,2);
  assert.equal(uploaded.length,1);
  assert.match(uploaded[0].name,/\.m4a$/);
  assert.deepEqual(page.submitted[0].media_ids,['recorded']);
});


test('页面离开时撤销未完成上传，既不建任务也不向后台发送取消', async () => {
  let resolveUpload, signal;
  const page = openStudio({api:{uploadMedia(file, controller) {
    signal = controller;
    return new Promise(resolve => {resolveUpload = resolve;});
  }}});
  await settle();
  page.el('files').files = [new File(['sample'],'sample.wav')];
  fire(page.el('files'),'change');
  const starting = page.el('start').click();
  page.view.unmount();
  assert.equal(signal.aborted,true);
  resolveUpload({ok:true,data:{item:{id:'stored'}}});
  await starting;
  assert.equal(page.submitted.length,0);
  assert.ok(!page.calls.some(v=>v.startsWith('updateBroadcastTask:')));
});

test('麦克风权限在页面关闭后才返回时，立即释放且不启动录音', async () => {
  const page = openStudio();
  let approve, released = 0, started = 0;
  page.sandbox.navigator.mediaDevices = { getUserMedia() {
    return new Promise(resolve => {approve = resolve;});
  }};
  page.window.MediaRecorder = class { constructor(){started++;} };
  const pending = page.el('record').click();
  page.view.unmount();
  approve({getTracks(){return [{stop(){released++;}}];}});
  await pending;
  assert.equal(released,1);
  assert.equal(started,0);
});

test('媒体已满时仍可引用，已删除的片段不会被静默跳过，超长文字不会被截取提交', async () => {
  const items = Array.from({length:20},(_,i)=>({id:'m'+i,name:'提示'+i,ext:'.wav',size:1}));
  const page = openStudio({media:{items},tasks:[{id:'old',status:'done',media_ids:['deleted','m2'],device_ids:['speaker']}]});
  await settle();
  page.el('media-input').files = [new File(['extra'],'extra.wav')];
  await page.el('media-upload').click();
  assert.match(page.el('media-status').textContent,/20/);
  assert.ok(!page.calls.includes('uploadMedia'));
  page.click('tasks',{taskReplay:'old'});
  await page.el('start').click();
  assert.match(page.el('status').textContent,/不可用|移除|替换/);
  page.click('segments',{removeSegment:'0'});
  page.el('text').value = '播'.repeat(201);
  await page.el('start').click();
  assert.equal(page.submitted.length,0);
  assert.match(page.el('status').textContent,/200/);
  page.el('text').value = '播'.repeat(199)+'末';
  await page.el('start').click();
  assert.equal(page.submitted[0].text,'播'.repeat(199)+'末');
  assert.deepEqual(page.submitted[0].media_ids,['m2']);
});

test('真实 API 配合模拟请求，手工合成片段只上传一次，任务只带媒体 ID 和选中设备', async () => {
  const page = openStudio({realApi:true, respond(url,opts) {
    if (url.endsWith('/speech')) return new Response(new Blob(['RIFFsynthetic']),{ headers:{'Content-Type':'audio/wav'} });
    if (opts.method === 'POST' && url.endsWith('/media')) return jsonResponse({item:{id:'speech-clip'}},201);
    if (opts.method === 'POST' && url.endsWith('/tasks')) return jsonResponse({item:{id:'task'}},201);
    return jsonResponse({items:[]});
  }});
  await settle();
  page.el('text').value = '合成语音';
  page.el('voice').value = 'cmn';
  await page.el('speech').click();
  await Promise.all([page.el('start').click(),page.el('start').click()]);
  await settle();
  const writes = page.fetches.filter(f=>f.opts.method==='POST');
  assert.deepEqual(writes.map(f=>f.url.split('/').pop()),['speech','media','tasks']);
  const clip = writes[1].opts.body.get('file');
  assert.equal(await clip.text(),'RIFFsynthetic');
  assert.deepEqual(JSON.parse(writes[2].opts.body),{
    name:'广播任务',device_ids:['speaker'],media_ids:['speech-clip'],text:'',voice:'',scheduled_at:''
  });
});

test('日期输入不完整不得转成立即任务，提交过程中冻结可编辑项', async () => {
  let complete;
  const page = openStudio({api:{createBroadcastTask(){return new Promise(resolve=>{complete=resolve;});}}});
  await settle();
  page.el('text').value = '测试';
  page.el('at').validity = {badInput:true};
  await page.el('start').click();
  assert.equal(complete,undefined);
  page.el('at').validity.badInput = false;
  const pending = page.el('start').click();
  const locked = page.el('text').disabled;
  complete({ok:false,status:400});
  await pending;
  assert.equal(locked,true);
  assert.equal(page.el('text').disabled,false);
  assert.equal(page.el('text').value,'测试');
});

test('会话切换从外部关闭任务弹窗时释放录音，不保留未提交的录音片段', async () => {
  const page = openStudio();
  let released = 0;
  page.sandbox.navigator.mediaDevices = { async getUserMedia() {
    return {getTracks(){return [{stop(){released++;}}];}};
  }};
  page.window.MediaRecorder = class {
    start(){this.state='recording';this.ondataavailable({data:new Blob(['sample'])});}
    stop(){this.state='inactive';this.onstop();}
  };
  await settle();
  page.click('new');
  await page.el('record').click();
  const editor = page.document.getElementById('bc-dialog');
  editor.close();
  assert.equal(released,1);
  page.view.unmount();
  assert.doesNotMatch(page.el('segments').innerHTML,/录音-/);
});

test('喇叭音量仅在明确读取 ONVIF 范围后可写，回读失败不显示成功', async () => {
  const devices = [{ID:'front', Name:'门口', Enabled:true, Protocol:'onvif'},
    {ID:'gb', Enabled:true, Protocol:'gb28181', Capabilities:{Talk:true}}];
  const calls = [];
  const page = loadPage({devices,api:{async request(method,path,body) {
    calls.push({method,path,body});
    return {level:body?.level === -3 ? -3 : 0,min:-6,max:7};
  }}});
  const html = page.view.render();
  assert.match(html,/broadcast-speaker-controls" hidden/);
  assert.doesNotMatch(html,/<option value="gb"/);
  page.view.mount();
  const el = id => page.document.getElementById('broadcast-speaker' + id);
  assert.equal(calls.length,0);
  el('').value = 'front';
  await el('-save').click();
  assert.equal(calls.length,0);
  await el('-read').click();
  assert.equal(el('-level').min,'-6');
  assert.equal(el('-level').max,'7');
  assert.equal(el('-level').value,'0');
  assert.equal(el('-save').disabled,true);
  el('-level').value = '-3';
  el('-level').input();
  assert.equal(el('-save').disabled,false);
  assert.equal(calls.length,1);
  await el('-save').click();
  assert.equal(calls[1].method,'PUT');
  assert.equal(calls[1].path,'/api/v1/broadcast/speaker/front');
  assert.deepEqual(plain(calls[1].body),{level:-3});
  assert.match(el('-status').textContent,/已保存/);
  el('-level').value = '4';
  el('-level').input();
  await el('-save').click();
  assert.equal(el('-controls').hidden,true);
  assert.match(el('-status').textContent,/重新读取/);
  page.view.unmount();
});

test('切换设备时不展示旧喇叭回读，不支持的设备不提供调节', async () => {
  let finish;
  const page = loadPage({api:{request(method,path) {
    if (path.endsWith('/first')) return new Promise(resolve => { finish = resolve; });
    return Promise.reject({status:400});
  }}});
  page.view.mount();
  const el = id => page.document.getElementById('broadcast-speaker' + id);
  el('').value = 'first';
  const old = el('-read').click();
  el('').value = 'second';
  el('').change();
  await el('-read').click();
  finish({level:1,min:0,max:10});
  await old;
  assert.equal(el('-controls').hidden,true);
  assert.match(el('-status').textContent,/未提供/);
  page.view.unmount();
});
