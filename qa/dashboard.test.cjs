// node --test qa/dashboard.test.cjs。只使用模拟 API、浏览器和本地虚拟时钟。
const assert = require('node:assert/strict');
const test = require('node:test');
const path = require('node:path');
const fs = require('node:fs');
const vm = require('node:vm');
const { setImmediate: flush } = require('node:timers/promises');
const scripts = ['store', 'ui', 'views/overview', 'views/baby', 'views/recording', 'views/events',
  'views/settings', 'app'].map(name => new vm.Script(
  fs.readFileSync(path.join(__dirname, '../web/js', name + '.js'), 'utf8'), {filename: name}
));

function pending() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return {promise, resolve};
}

class Element {
  listeners = {};
  style = {};
  innerHTML = '';
  isConnected = true;
  constructor(tag = '') {
    this.attrs = Object.fromEntries([...tag.matchAll(/([\w-]+)="([^"]*)"/g)].map(m => [m[1], m[2]]));
    Object.assign(this, this.attrs);
    this.disabled = /\sdisabled\b/.test(tag);
    this.checked = /\schecked\b/.test(tag);
  }
  addEventListener(type, fn) { this.listeners[type] = fn; }
  replaceChildren(...nodes) { this.children = nodes; this.innerHTML = ''; }
  fire(type) { return this.listeners[type]?.(); }
  setAttribute(k, v) { this.attrs[k] = v; }
  getAttribute(k) { return this.attrs[k]; }
  reportValidity() {
    if (this.type !== 'number') return true;
    return Number.isInteger(+this.value) && +this.value >= +this.min && +this.value <= +this.max;
  }
}

function event(type, data) {
  return {type, timestamp: '2026-01-01T01:02:03Z', data, device_id: 'one'};
}

async function browser(page, opts = {}) {
  const views = {}, header = {'theme-toggle': new Element(), 'event-badge': new Element()};
  const b = {
    token: 'session-a', notices: [], calls: [], writes: [], errors: [], warnings: [], renders: 0,
    dom: {}, buttons: [], editing: false,
    events: opts.events || [],
    algorithm: {enabled: true, model: 'local-motion', confidence: 0.7, scheduled: 3, action: 'notify',
      local_scheduled: {one: ['local-motion']}},
    safety: {safety_stopped: false, automation_enabled: true, talk_enabled: false, record_enabled: false},
    policies: [{deviceId: 'one', enabled: true, retention_days: 3, used_bytes: 256 * 1024,
      max_bytes: 4 * 1048576, recording: true, kind: 'schedule'}],
    recordings: [{device_id: 'one', size: 4096, name: 'clip.mp4'}],
    storage: {used_bytes: 768 * 1024, quota_bytes: 32 * 1073741824, file_count: 2},
    el: id => b.dom[id]
  };
  const storage = new Map();
  const window = {
    localStorage: {getItem: k => storage.get(k), setItem: (k,v) => storage.set(k,v)},
    location: {search: '', href: 'https://example.invalid/?color=light#/settings', reload() { b.reloaded = true; }},
    setInterval(fn, delay) { assert.equal(delay, 5000); b.poll = fn; },
    CH: { icon: () => '', deviceCard: () => '', WebRTCPlayer: {isAudioEnabled: () => false} }
  };
  const document = b.document = {
    documentElement: new Element(), readyState: 'complete',
    getElementById: id => header[id] || b.dom[id],
    querySelector: selector => selector === '[data-refresh]' ? b.refresh : b.editing ? {} : null,
    querySelectorAll: selector => selector === '[data-type]' ? b.buttons :
      selector === '[id^="rule-"]' ? Object.values(b.dom).filter(x => x.id.startsWith('rule-')) : []
  };
  const ctx = vm.createContext({window, document, URL, AbortController, setTimeout() {}, clearTimeout() {},
    console: {warn(...args) { b.warnings.push(args); }, error(...args) { b.errors.push(args); }}});
  scripts[0].runInContext(ctx);
  scripts[1].runInContext(ctx);
  const CH = b.CH = window.CH;
  const api = CH.api = {
    setBase() {}, getToken() { return b.token; },
    loadDevices: async () => [{id: 'one', name: '门口 <一>', enabled: true, capabilities: {audio: true, record: true}}],
    loadEvents: async () => b.events,
    loadAlgorithms: async () => b.algorithm,
    loadSettings: async () => ({recording_path: '/clips', algorithms: b.algorithm, safety: b.safety}),
    loadGbStatus: async () => ({enabled: true, devices: []}),
    loadRecordings: async () => b.recordings,
    loadStorage: async () => b.storage,
    loadRecordPolicies: async () => b.policies,
    loadSafetyStatus: async () => b.safety,
    loadEventRules: async () => ({rules: {human: false}, automation: true}),
    async saveAlgorithm(config) { b.writes.push(config); return {ok: true, data: {...config, scheduled: 4}}; },
    async saveSettings(patch) { b.writes.push(patch); return {ok: true, data: []}; },
    async saveEventRules(rules) { b.writes.push(rules); return {ok: true}; },
    ...opts.api
  };
  for (const key of Object.keys(api).filter(x => x.startsWith('load'))) {
    const fn = api[key];
    api[key] = (...args) => { b.calls.push(key); return fn(...args); };
  }
  CH.auth = {
    state: {role: opts.role || 'admin', unlocked: true}, roleLabel: String,
    isAdmin() { return CH.auth.state.role === 'admin'; }, requireAdmin() { return CH.auth.isAdmin(); },
    bindHeaderButton() {}, onSetupSuccess(fn) { b.load = fn; }, restore: async () => true,
    firstRunHTML: () => '', openModal(mode) { b.modal = mode; }, markFirstRun() { b.firstRun = true; }
  };
  CH.safety = {stopped: () => !!CH.store.state.settings.safetyStopped, bindHeader() {}, renderChrome() {}};
  CH.ui.toast = msg => b.notices.push(msg);
  CH.ui.confirm = opts => { b.confirm = opts.onConfirm; };
  let current;
  CH.router = {
    register(name, view) { views[name] = view; },
    bind() {}, currentView() { return page; },
    go(name) { page = name; this.render(); },
    render() {
      b.renders++;
      current?.unmount?.();
      for (const node of Object.values(b.dom)) node.isConnected = false;
      current = views[page];
      b.dom = {};
      b.buttons = [];
      if (!current) return;
      b.html = current.render();
      for (const [tag] of b.html.matchAll(/<[a-z0-9]+[^>]*>/g)) {
        const el = new Element(tag);
        if (el.id) b.dom[el.id] = el;
        if (tag.includes('data-type=')) b.buttons.push(el);
        if (tag.includes('data-refresh=')) b.refresh = el;
      }
      current.mount?.();
    }
  };
  b.go = name => CH.router.go(name);
  b.view = name => views[name].render();
  for (const script of scripts.slice(2)) script.runInContext(ctx);
  await flush();
  assert.deepEqual(b.errors, []);
  return b;
}

test('设备状态区分按需待机、等待首包、正在收包和小米中继，轮询不刷新整页', async () => {
  const camera = {id:'one', enabled:true, protocol:'onvif', stream_url:'/local-preview', media_inputs:0, media_readers:0};
  const relay = {id:'two', enabled:true, protocol:'xiaomi', stream_ready:true};
  const b = await browser('overview', {api:{loadDevices:async () => [camera, relay]}});
  const [d, x] = b.CH.store.state.devices;
  assert.match(b.CH.ui.statusBadge(d), /按需待机/);
  assert.match(b.CH.ui.statusBadge(x), /中继已注册/);
  assert.match(b.view('overview'), /原生取流.*0 .*路.*0 .*读取/);
  const renders = b.renders;
  Object.assign(camera, {media_inputs:1, media_readers:3, stream_ready:false});
  await b.poll();
  assert.match(b.CH.ui.statusBadge(d), /等待视频/);
  assert.match(b.el('overview-stats').innerHTML, /原生取流.*1 .*路.*3 .*读取/);
  camera.stream_ready=true;
  await b.poll();
  assert.match(b.CH.ui.statusBadge(d), /正在收流/);
  assert.equal(b.renders, renders);
  Object.assign(camera, {media_inputs:0, media_readers:0, stream_ready:false});
  await b.poll();
  assert.match(b.CH.ui.statusBadge(d), /按需待机/);
});

test('历史查询按本地时刻、设备和来源筛选，分页与实时轮询互不覆盖', async () => {
  const queries = [];
  const old = event('human', {source:'onvif',channel:5});
  const b = await browser('events', {api:{loadEventHistory:async filters => {
    queries.push(filters);
    return filters.before ? {events:[event('motion',{source:'xm',channel:7})]} : {events:[old],next:'next-page'};
  }}});
  b.el('events-start').value='2026-01-01T01:00:00';
  b.el('events-end').value='2026-01-02T00:00:00';
  b.el('events-source').value='native';
  b.el('events-source').fire('change');
  b.el('events-device').value='one';
  b.el('events-device').fire('change');
  await b.el('events-search').fire('click');
  assert.equal(queries[0].start,new Date('2026-01-01T01:00:00').toISOString());
  assert.equal(queries[0].source,'native');
  assert.equal(queries[0].device_id,'one');
  assert.match(b.el('events-feed').innerHTML,/通道 5/);
  b.events=[event('human',{source:'onvif',channel:8})];
  await b.poll();
  assert.doesNotMatch(b.el('events-feed').innerHTML,/通道 8/);
  await b.el('events-older').fire('click');
  assert.equal(queries[1].before,'next-page');
  assert.match(b.el('events-feed').innerHTML,/通道 7/);
  await b.el('events-newer').fire('click');
  assert.match(b.el('events-feed').innerHTML,/通道 5/);
  b.el('events-live').fire('click');
  assert.match(b.el('events-feed').innerHTML,/通道 8/);
  assert.equal(b.el('events-start').value,'');
});

test('历史查询拒绝倒置时间，迟到结果不能恢复已退出的历史页面', async () => {
  const waiting=pending();
  let requests=0;
  const b=await browser('events', {api:{loadEventHistory:()=>{requests++;return waiting.promise;}}});
  b.el('events-start').value='2026-01-03T10:00';
  b.el('events-end').value='2026-01-02T10:00';
  await b.el('events-search').fire('click');
  assert.equal(requests,0);
  b.el('events-end').value='';
  const search=b.el('events-search').fire('click');
  assert.equal(requests,1);
  b.go('overview');
  waiting.resolve({events:[event('motion',{source:'xm',channel:9})]});
  await search;
  b.go('events');
  assert.doesNotMatch(b.el('events-feed').innerHTML,/通道 9/);
});

test('分析结果区分原生上报、外部哭声与本地帧差和音量得分', async () => {
  const b = await browser('baby', {events: [
    event('motion', {detector: 'local-motion', score: 0.88}),
    event('sound', {detector: 'local-sound', score: 0.913}),
    event('motion', {source: 'xm', channel: 0}), event('baby_cry', {message: '外部原文'}),
    event('sound', {detector: 'local-motion', score: 0.625})
  ]});
  assert.match(b.html, /平台检测结果.*2 条/);
  assert.match(b.html, /平台灰度帧差 · 检测得分 88%/);
  assert.match(b.html, /平台音量检测 · 检测得分 91%/);
  assert.match(b.html, /外部哭声提醒/);
  assert.match(b.html, /已调度 3 个任务，含设备告警订阅/);
  assert.match(b.html, /1 台设备.*1 项平台分析/);
  assert.doesNotMatch(b.html, /XM 设备上报|外部原文|63%|baby-dnd|baby-cooldown/);
});

test('轮询只替换分析结果和调度说明，焦点离开后仍保留尚未保存的表单', async () => {
  const b = await browser('baby');
  const renders = b.renders;
  const slider = b.el('algo-confidence');
  slider.value = '82';
  slider.fire('input');
  b.el('algo-0-local-sound').checked = true;
  b.el('algo-enabled').checked = false;
  b.events = [event('motion', {detector: 'local-motion', score: 0.88})];
  b.algorithm.scheduled = 7;
  await b.poll();
  assert.equal(b.renders, renders);
  assert.equal(b.el('algo-confidence'), slider);
  assert.equal(b.el('algo-confidence-value').textContent, '82%');
  assert.equal(b.el('algo-0-local-sound').checked, true);
  assert.equal(b.el('algo-enabled').checked, false);
  assert.match(b.el('algo-results').innerHTML, /88%/);
  assert.match(b.el('algo-status').innerHTML, /7 个任务/);
  b.events = [event('motion', {detector: 'local-motion', score: 0.94})];
  await b.poll();
  assert.match(b.el('algo-results').innerHTML, /94%/);
  assert.deepEqual(b.errors, []);
});

test('算法保存只接受提醒动作，使用服务端返回值且不会重新挂载页面', async () => {
  const b = await browser('baby');
  const renders = b.renders;
  b.el('algo-0-local-motion').checked = false;
  b.el('algo-0-local-sound').checked = true;
  b.el('algo-confidence').value = '90';
  b.el('algo-action').value = 'move';
  await b.el('algo-save').fire('click');
  assert.deepEqual(JSON.parse(JSON.stringify(b.writes[0])), {enabled: true, model: 'local-sound',
    targets: {one: ['local-sound']}, confidence: 0.9, action: 'notify'});
  assert.equal(b.CH.store.state.settings.algorithmModel, 'local-sound');
  assert.equal(b.CH.store.state.settings.algorithmScheduled, 4);
  assert.equal(b.renders, renders);
  assert.equal(b.el('algo-save').disabled, false);
});

test('算法配置可以同时保存多个平台检测模型', async () => {
  const b = await browser('baby');
  b.el('algo-0-local-motion').checked = true;
  b.el('algo-0-local-sound').checked = true;
  await b.el('algo-save').fire('click');
  assert.equal(b.writes[0].model, 'local-motion,local-sound');
  assert.equal(b.CH.store.state.settings.algorithmModel, 'local-motion,local-sound');
});

test('配置保存失败保留草稿，退出会话后迟到的成功响应不污染当前会话', async () => {
  const b = await browser('baby');
  const button = b.el('algo-save');
  b.el('algo-0-local-sound').checked = true;
  b.CH.api.saveAlgorithm = async () => { throw new Error('raw error'); };
  await button.fire('click');
  assert.equal(b.el('algo-0-local-sound').checked, true);
  assert.equal(b.CH.store.state.settings.algorithmModel, 'local-motion');
  assert.doesNotMatch(b.notices.join(''), /raw error/);
  const wait = pending();
  b.CH.api.saveAlgorithm = () => wait.promise;
  const saving = button.fire('click');
  assert.equal(button.disabled, true);
  b.token = 'session-b';
  wait.resolve({ok: true});
  await saving;
  assert.equal(b.CH.store.state.settings.algorithmModel, 'local-motion');
});

test('按设备选择补充能力，声明、上报和本地调度互相独立', async () => {
  const settings = {enabled: true, confidence: 0.7, model: 'local-motion,local-sound',
    targets: {one:['local-motion'],two:['local-sound']}, subscriptions: {one:'subscribed',two:'retrying'},
    event_topics: {one:['motion','human']}, native_observed: {one:['motion']}, local_scheduled: {two:['local-sound']}};
  const b = await browser('baby', {api: {
    loadAlgorithms: async () => settings,
    loadDevices: async () => [
      {id:'one', name:'门口 <一>', enabled:true, capabilities:{events:true}},
      {id:'two', name:'房间', enabled:true, capabilities:{audio:true,events:true}},
      {id:'three', name:'走廊', enabled:true, capabilities:{audio:true}}
    ]
  }});
  assert.equal(b.el('algo-0-local-motion').checked, true);
  assert.equal(b.el('algo-0-local-sound').disabled, true);
  assert.equal(b.el('algo-1-local-sound').checked, true);
  assert.equal(b.el('algo-1-local-motion').checked, false);
  assert.equal(b.el('algo-2-local-sound').checked, false);
  assert.match(b.html, /门口 &lt;一&gt;/);
  assert.match(b.html, /设备声明.*人形/);
  assert.match(b.html, /原生已收到.*移动/);
  assert.match(b.html, /等待重试/);
  assert.doesNotMatch(b.html, /原生已收到 移动侦测、人形/);
  settings.native_observed.two = ['sound'];
  settings.local_scheduled = {};
  await b.poll();
  assert.match(b.el('algo-report-1').innerHTML, /原生已收到.*声音/);
  assert.match(b.el('algo-status').innerHTML, /0 项平台分析/);
  await b.el('algo-save').fire('click');
  assert.deepEqual(JSON.parse(JSON.stringify(b.writes[0].targets)), {one:['local-motion'],two:['local-sound']});
  assert.equal(b.el('algo-0-local-sound').disabled, true);
});

test('首次开启时没有选择不能隐式启用全部设备，清空后可关闭', async () => {
  const b = await browser('baby', {api: {loadAlgorithms: async () => ({enabled:false, model:'local-motion'})}});
  assert.equal(b.el('algo-0-local-motion').checked, false);
  b.el('algo-enabled').checked = true;
  await b.el('algo-save').fire('click');
  assert.equal(b.writes.length, 0);
  assert.match(b.notices.join(''), /请选择/);
  b.el('algo-enabled').checked = false;
  await b.el('algo-save').fire('click');
  assert.deepEqual(Object.keys(b.writes[0].targets), []);
});

test('视觉服务启动期间可选择内置人形，无需安装可选模型', async () => {
  const b=await browser('baby',{api:{loadAlgorithms:async()=>({enabled:true,targets:{},vision_configured:true,vision_available:{}})}});
  assert.equal(b.el('algo-0-local-human').disabled,false);
  assert.equal(b.el('algo-0-local-face').disabled,true);
  assert.match(b.html,/内置人形侦测可勾选/);
  b.el('algo-0-local-human').checked=true;
  await b.el('algo-save').fire('click');
  assert.deepEqual([...b.writes[0].targets.one],['local-human']);
});

test('视觉服务按已加载模型开放选项并区分本地、人形和设备镜头遮挡', async () => {
  const b = await browser('baby', {
    api: {loadAlgorithms: async () => ({enabled:true, targets:{one:['local-human']},
      vision_available:{'local-human':true,'local-face':false,'local-baby-cover':false}})},
    events: [event('human',{detector:'local-human',score:.91}),event('face_recognized',{detector:'local-face',score:.88}),
      event('baby_face_covered',{detector:'local-baby-cover',score:.85}),event('video_tamper',{source:'xm'})]
  });
  assert.equal(b.el('algo-0-local-human').checked, true);
  assert.equal(b.el('algo-0-local-human').disabled, false);
  assert.equal(b.el('algo-0-local-face').disabled, true);
  assert.equal(b.el('algo-0-local-baby-cover').disabled, true);
  assert.match(b.html, /平台检测结果.*3 条/);
  assert.match(b.html, /疑似婴儿面部遮挡/);
  assert.doesNotMatch(b.html, /XM 设备上报|平台音量检测/);
  await b.el('algo-save').fire('click');
  assert.deepEqual([...b.writes[0].targets.one], ['local-human']);
});

test('调用算法接口失败时使用设置快照，两个来源都不可用时锁定编辑', async () => {
  const fail = async () => { throw new Error('private detail'); };
  const b = await browser('baby', {api: {loadAlgorithms: fail}});
  assert.match(b.html, /已调度 3 个任务/);
  assert.doesNotMatch(JSON.stringify(b.warnings), /private detail/);
  const failed = await browser('baby', {api: {loadAlgorithms: fail, loadSettings: fail}});
  assert.equal(failed.el('algo-save').disabled, true);
  assert.match(failed.html, /未能读取算法配置/);
});

test('告警字段转义，通道零正常显示，筛选器和规则切换不受轮询影响', async () => {
  const b = await browser('events', {events: [
    event('gb28181_alarm', {channel_id: '7', priority: '2', message: '<img src=x>'}),
    event('motion', {source: 'xm', channel: 0})
  ]});
  assert.match(b.html, /通道 7 · 优先级 2 · &lt;img src=x&gt;/);
  assert.match(b.html, /XM 设备上报 · 通道 0/);
  assert.match(b.html, /门口 &lt;一&gt;/);
  assert.match(b.html, /联动录像/);
  assert.doesNotMatch(b.html, /夜间免打扰|<img src=x>/);
  const renders = b.renders;
  b.buttons.find(x => x.attrs['data-type'] === 'motion').fire('click');
  const feed = b.el('events-feed');
  assert.doesNotMatch(feed.innerHTML, /国标告警/);
  b.events.push(event('motion', {detector: 'local-motion', score: 0.8}));
  await b.poll();
  assert.match(feed.innerHTML, /检测得分 80%/);
  assert.doesNotMatch(feed.innerHTML, /国标告警/);
  assert.equal(b.renders, renders);
  const snapshot = feed.innerHTML;
  b.go('overview');
  b.events = [event('sound', {detector: 'local-sound', score: 0.72})];
  await b.poll();
  assert.equal(feed.innerHTML, snapshot);
  assert.match(b.el('overview-recent').innerHTML, /检测得分 72%/);
  assert.deepEqual(b.errors, []);
});

test('告警截图缺失时只在点击后取录像帧，不触发回放', async () => {
  const calls = [];
  const b = await browser('events', {api: {
    async eventImage(e, signal, archive) { calls.push(!!archive); if (!archive) throw {status:404}; return new Blob(['fixture']); },
    async eventRecording(e) { calls.push(e.Type); return {name:'clip.mp4',offset:8.5}; }
  }});
  const thumb = {setAttribute(){},replaceChildren(img) { this.image = img; }};
  const row = {isConnected:true, dataset:{eventRow:'0'}, querySelector:s=>s==='img'?thumb.image:thumb};
  const select = b.document.querySelectorAll;
  b.document.querySelectorAll = s => s === '#events-feed [data-event-row]' ? [row] : select(s);
  let zoom;
  b.document.createElement = tag => tag === 'img' ? {cloneNode(){return {src:this.src};}} : {
    querySelector(){return {};}, appendChild(img){this.image=img;}, showModal(){this.open=true;},close(){this.open=false;}
  };
  b.document.body = {appendChild(dialog){zoom=dialog;}};
  b.events = [{...event('human',{source:'onvif'}),timestamp:new Date(Date.now()-60000).toISOString()}];
  await b.poll();
  await flush();
  assert.equal(thumb.textContent,'录像取帧');
  assert.deepEqual(calls,[false]);
  const click = b.el('events-feed').listeners.click;
  await click({target:{closest:s=>s==='.event-shot'?thumb:row}});
  assert.equal(zoom.open,true);
  assert.equal(zoom.image.src,thumb.image.src);
  assert.deepEqual(calls,[false,true]);
  await click({target:{closest:s=>s==='.event-shot'?thumb:row}});
  assert.deepEqual(calls,[false,true]);
  b.go('overview');
});

test('事件中心按实时告警加载图片，放大与按时段回放互不触发，离页撤销请求', async () => {
  const calls = [];
  const b = await browser('events', {api: {
    async eventImage(e, signal) { calls.push([e.Type, signal]); return new Blob(['fixture']); },
    async eventRecording(e) { calls.push(e.Type); return {name:'clip.mp4',offset:8.5}; }
  }});
  const thumb = {replaceChildren(img) { this.image = img; }};
  const row = {isConnected:true, dataset:{eventRow:'0'}, querySelector:s=>s==='img'?thumb.image:thumb};
  const select = b.document.querySelectorAll;
  b.document.querySelectorAll = s => s === '#events-feed [data-event-row]' ? [row] : select(s);
  let zoom;
  b.document.createElement = tag => tag === 'img' ? {cloneNode(){return {src:this.src};}} : {
    querySelector(){return {};}, appendChild(img){this.image=img;}, showModal(){this.open=true;},close(){this.open=false;}
  };
  b.document.body = {appendChild(dialog){zoom=dialog;}};
  b.events = [event('human',{source:'onvif'})];
  await b.poll();
  await flush();
  assert.match(b.el('events-feed').innerHTML,/data-event-row="0"/);
  assert.equal(thumb.disabled,false);
  const click = b.el('events-feed').listeners.click;
  await click({target:{closest:s=>s==='.event-shot'?thumb:row}});
  assert.equal(zoom.open,true);
  assert.equal(zoom.image.src,thumb.image.src);
  assert.equal(calls.length,1);
  zoom.close();
  b.CH.replayEvent = (id,offset)=>{calls.push([id,offset]);};
  await click({target:{closest:s=>s==='.event-shot'?null:row}});
  assert.deepEqual(calls.slice(1),['human',['one/clip.mp4',8.5]]);
  b.go('overview');
  assert.equal(calls[0][1].aborted,true);
});

test('提醒规则串行保存，失败时恢复原值并允许重试', async () => {
  const b = await browser('events');
  const sw = b.el('rule-motion');
  assert.equal(b.el('rule-human').checked, false);
  const wait = pending();
  const save = b.CH.api.saveEventRules;
  b.CH.api.saveEventRules = () => wait.promise;
  sw.checked = false;
  const updating = sw.fire('change');
  assert.equal(b.el('rule-human').disabled, true);
  wait.resolve({ok: false});
  await updating;
  assert.equal(sw.checked, true);
  assert.equal(sw.disabled, false);
  b.CH.api.saveEventRules = save;
  sw.checked = false;
  await sw.fire('change');
  assert.equal(b.writes[0].human.enabled, false);
  assert.equal(b.CH.store.state.eventRules.motion.enabled, false);
});

test('仅事件角色只读取事件，未显示虚构规则或触发设备查询', async () => {
  const b = await browser('events', {role: 'event'});
  await b.poll();
  assert.deepEqual(b.calls, ['loadEvents', 'loadEvents']);
  assert.doesNotMatch(b.html, /rule-motion|允许提醒/);
  b.go('devices');
  await b.poll();
  b.go('baby');
  await b.poll();
  assert.ok(b.calls.every(key => key === 'loadEvents'));
  assert.equal(b.el('algo-save'), undefined);
});

test('后台、弹窗和正在输入时不打断设备界面，事件失败不妨碍目录更新', async () => {
  const b = await browser('devices');
  const renders = b.renders;
  b.calls.length = 0;
  b.document.hidden = true;
  await b.poll();
  assert.deepEqual(b.calls, []);
  b.document.hidden = false;
  b.editing = true;
  await b.poll();
  assert.deepEqual(b.calls, ['loadEvents']);
  b.editing = false;
  const wait = pending();
  b.CH.api.loadGbStatus = () => wait.promise;
  const first = b.poll();
  b.editing = true;
  wait.resolve({enabled: true, devices: [{id: 'a'}]});
  await first;
  assert.equal(b.renders, renders);
  b.editing = false;
  b.CH.api.loadEvents = async () => { throw new Error(); };
  await b.poll();
  assert.equal(b.renders, renders + 1);
});

test('设置不提供伪通知或 API 地址选项，对讲限值按数字处理且不清空录像目录草稿', async () => {
  const b = await browser('settings');
  assert.doesNotMatch(b.html, /set-cooldown|api-base|夜间免打扰|通知冷却/);
  assert.equal(b.el('set-timeout').max, '3600');
  const path = b.el('recording-path');
  path.value = '/unsaved';
  assert.doesNotMatch(b.html, /set-max-day|set-max-night/);
  b.CH.store.saveTalkLimits({talkVolume: 275});
  const timeout = b.el('set-timeout');
  timeout.value = '45';
  assert.equal(b.CH.store.state.settings.talkTimeoutSec, 0);
  b.el('save-talk-limits').fire('click');
  assert.equal(b.CH.store.defaultSettings().talkVolume, 275);
  assert.equal(b.CH.store.defaultSettings().talkTimeoutSec, 45);
  timeout.value = '0';
  b.el('save-talk-limits').fire('click');
  assert.equal(b.CH.store.defaultSettings().talkTimeoutSec, 0);
  assert.equal(path.value, '/unsaved');
  assert.equal(b.writes.length, 0);
});

test('无需单独开启对讲', async () => {
  const b = await browser('settings');
  assert.ok(!b.el('set-talk'));
  assert.equal(b.CH.store.defaultSettings().talkEnabled,true);
});

test('目录占用和单设备配额独立，初次加载保留不足 1 MB 的分片', async () => {
  const b = await browser('recording');
  assert.match(b.el('record-devices').innerHTML, /256 KB \/ 4 MB/);
  assert.match(b.el('record-devices').innerHTML, /定时录像中/);
  assert.match(b.el('record-archive').innerHTML, /4 KB/);
  assert.match(b.el('record-storage').innerHTML, /录像目录总占用.*768 KB/);
  assert.doesNotMatch(b.el('record-storage').innerHTML, /待归档原片/);
  assert.match(b.view('overview'), /录像目录占用.*768 KB/);
  assert.equal(b.CH.store.state.recordPolicies[0].usedMB, 0.25);
  assert.equal(b.CH.normalizeRecordPolicy({usedMB: 9.5}).usedMB, 9.5);
  b.storage = {used_bytes: 2 * 1048576};
  b.policies[0].used_bytes = 1048576;
  await b.refresh.onclick();
  assert.match(b.html, /1 MB \/ 4 MB/);
  assert.match(b.html, /录像目录总占用.*2 MB/);
});

test('事件缓存单独显示秒数和不足提示，不被显示成手动录像', async () => {
  const b = await browser('recording',{api:{
    loadRecordPolicies: async () => [{deviceId:'one', enabled:true, event_recording:true,
      event_window_enabled:true, event_pre_seconds:150, event_post_seconds:150, buffering:true,
      buffered_seconds:72, partial_window:true, event_pending:true, segment_minutes:8}]
  }});
  const html = b.el('record-devices').innerHTML;
  assert.match(html, /预录 72 \/ 150 秒/);
  assert.match(html, /延录中/);
  assert.match(html, /上次预录不足/);
  assert.match(html, /事件前 150 秒.*事件后 150 秒/);
  assert.doesNotMatch(html, /手动录像中/);
});

test('录像目录区分待归档和遗留原片，容量只计一次', async () => {
  const b = await browser('recording', {api: {loadStorage: async () => ({
    used_bytes: 768 * 1024, post_bytes: 512 * 1024, orphan_post_bytes: 128 * 1024
  })}});
  assert.match(b.el('record-storage').innerHTML, /总占用.*768 KB.*待归档原片 512 KB.*遗留原片 128 KB/);
  const active = await browser('recording', {api: {loadStorage: async () => ({
    used_bytes: 768 * 1024, post_bytes: 512 * 1024
  })}});
  assert.doesNotMatch(active.el('record-storage').innerHTML, /遗留原片/);
});

test('统计接口失败不误报零用量', async () => {
  const b = await browser('recording', {api: {loadStorage: async () => { throw new Error(); }}});
  assert.match(b.el('record-storage').innerHTML, /暂无统计/);
  assert.match(b.view('overview'), /暂无统计/);
  assert.doesNotMatch(b.view('overview'), /256 GB|126.4 GB/);
});

test('慢速 NAS 不阻塞设备、设置和检测结果，完成时不会覆盖已编辑的表单', async () => {
  const wait = pending();
  const b = await browser('baby', {api: {loadStorage: () => wait.promise}});
  assert.equal(b.CH.store.state.devices.length, 1);
  assert.equal(b.CH.store.state.storage.loading, true);
  assert.match(b.html, /已调度 3 个任务/);
  const renders = b.renders;
  b.el('algo-0-local-sound').checked = true;
  wait.resolve(b.storage);
  await flush();
  assert.equal(b.CH.store.state.storage.available, true);
  assert.equal(b.el('algo-0-local-sound').checked, true);
  assert.equal(b.renders, renders);
});

test('录像目录尚在加载时切换页面，不重复遍历目录，统计到达后局部刷新当前总览', async () => {
  const wait = pending();
  const b = await browser('recording', {api: {loadStorage: () => wait.promise}});
  const old = b.el('record-storage');
  assert.match(b.html, /正在读取录像目录/);
  b.go('overview');
  b.go('recording');
  b.go('overview');
  const renders = b.renders;
  assert.equal(b.calls.filter(key => key === 'loadStorage').length, 1);
  wait.resolve(b.storage);
  await flush();
  assert.equal(old.innerHTML, '');
  assert.match(b.el('overview-stats').innerHTML, /768 KB/);
  assert.equal(b.renders, renders);
  assert.deepEqual(b.errors, []);
});

test('录像列表或策略请求失败时不把接口错误当作空目录', async () => {
  const fail = async () => { throw new Error(); };
  const b = await browser('recording', {api: {loadRecordings: fail, loadRecordPolicies: fail}});
  assert.match(b.el('record-archive').innerHTML, /未能读取录像列表/);
  assert.match(b.el('record-devices').innerHTML, /未能读取录像策略/);
  assert.match(b.el('record-storage').innerHTML, /768 KB/);
});

test('更换录像目录后立即失效旧列表，迟到的旧目录刷新无法覆盖新目录', async () => {
  const b = await browser('settings');
  const wait = pending();
  b.CH.api.loadRecordings = () => wait.promise;
  const old = b.CH.refreshRecordData();
  const next = pending();
  b.CH.api.loadRecordings = () => next.promise;
  b.el('recording-path').value = '/archive';
  const saving = b.el('recording-path-save').fire('click');
  await flush();
  assert.equal(b.CH.store.state.recordings.length, 0);
  assert.equal(b.CH.store.state.storage.available, false);
  next.resolve([{device_id: 'one', name: 'new.mp4'}]);
  await saving;
  wait.resolve([{device_id: 'one', name: 'old.mp4'}]);
  await old;
  assert.equal(b.CH.store.state.recordings[0].ID, 'one/new.mp4');
  assert.equal(b.CH.store.state.storage.path, '/archive');
  assert.deepEqual({...b.writes[0]}, {recordingPath: '/archive'});
});

test('通用 503 不显示首次创建账号向导或暴露错误详情', async () => {
  const fail = async () => { throw Object.assign(new Error('raw error'), {status: 503}); };
  const b = await browser('overview', {api: {loadDevices: fail}});
  assert.equal(b.firstRun, undefined);
  assert.equal(b.modal, undefined);
  assert.doesNotMatch(b.notices.join(''), /raw error/);
});

test('事件中心组合筛选设备和来源，近期设备上报排除平台算法', async () => {
  const b = await browser('events', {events:[
    event('motion',{source:'onvif',channel:0}),
    event('sound',{detector:'local-sound',score:0.77}),
    {...event('motion',{source:'xm',channel:2}), device_id:'two'}
  ]});
  const feed=b.el('events-feed'), source=b.el('events-source'), device=b.el('events-device');
  device.value='one'; device.fire('change');
  source.value='native'; source.fire('change');
  assert.match(feed.innerHTML,/ONVIF 设备上报 · 通道 0/);
  assert.doesNotMatch(feed.innerHTML,/通道 2|77%/);
  source.value='local'; source.fire('change');
  assert.match(feed.innerHTML,/77%/);
  assert.doesNotMatch(feed.innerHTML,/ONVIF/);
  assert.match(b.el('events-observed').innerHTML,/平台分析 声音检测/);
  assert.match(b.el('events-observed').innerHTML,/已收到/);
});

test('设备订阅状态独立刷新，不打断已选筛选条件', async () => {
  const b = await browser('events', {events:[event('motion',{source:'onvif'})]});
  const count = b.renders;
  const source = b.el('events-source');
  source.value='local';
  source.fire('change');
  for (const [phase,label] of [['retrying','等待重试'],['subscribed','已订阅'],['idle','未订阅']]) {
    b.algorithm.subscriptions = {one:phase};
    await b.poll();
    assert.ok(b.el('events-observed').innerHTML.includes(label));
    assert.doesNotMatch(b.el('events-feed').innerHTML,/ONVIF 设备上报/);
  }
  b.algorithm.subscriptions = {one:'retrying'};
  b.algorithm.subscription_errors = {one:'设备拒绝告警订阅（SIP 403）'};
  b.algorithm.subscription_epochs = {one:3};
  await b.poll();
  assert.match(b.el('events-observed').innerHTML,/SIP 403.*重订 3 次/);
  b.algorithm.subscription_epochs = {one:4};
  await b.poll();
  assert.match(b.el('events-observed').innerHTML,/重订 4 次/);
  assert.equal(b.renders,count);
});

test('ONVIF 声明的主题与已收到的事件分开展示', async () => {
  const b = await browser('events',{events:[event('motion',{source:'onvif'})]});
  b.algorithm.event_topics = {one:['human','unknown']};
  await b.poll();
  const card = b.el('events-observed').innerHTML;
  assert.match(card,/设备声明 人形识别 · 已收到 设备原生 移动侦测/);
  assert.doesNotMatch(card,/unknown/);
});
