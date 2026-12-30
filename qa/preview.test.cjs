// node --test qa/preview.test.cjs。模拟浏览器与网络时序，不申请麦克风权限。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const test = require('node:test');
const { setImmediate: flush } = require('node:timers/promises');
const scripts = ['store.js', 'views/preview.js'].map(name => new vm.Script(
  fs.readFileSync(path.join(__dirname, '../web/js', name), 'utf8'), { filename: name }
));

function deferred() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return { promise, resolve };
}

class Element {
  listeners = {};
  style = {};
  dataset = {};
  attrs = {};
  disabled = false;
  classes = new Set();
  classList = {
    add: name => this.classes.add(name), remove: name => this.classes.delete(name),
    toggle: (name, active) => active ? this.classes.add(name) : this.classes.delete(name)
  };
  click() { this.fire('click'); }
  addEventListener(type, fn) { (this.listeners[type] ??= []).push(fn); }
  removeEventListener(type, fn) { this.listeners[type] = (this.listeners[type] || []).filter(cb => cb !== fn); }
  fire(type, fields = {}) {
    const event = { type, button: 0, pointerId: 1, preventDefault() {}, ...fields };
    for (const fn of this.listeners[type] || []) fn(event);
  }
  setAttribute(name, value) { this.attrs[name] = value; }
  getAttribute(name) { return this.attrs[name]; }
  querySelector() { return this.label ??= {}; }
}

function browser(opts = {}) {
  const window = new Element(), document = new Element(), timers = new Map();
  let now = 10000, sequence = 0, view, picker, dom;
  const ctx = vm.createContext({
    window, document, console,
    Date: class extends Date { static now() { return now; } },
    setTimeout(fn, ms) { timers.set(++sequence, { fn, at: now + ms }); return sequence; },
    clearTimeout(id) { timers.delete(id); }
  });
  scripts[0].runInContext(ctx);
  const CH = window.CH;
  const store = CH.store;
  const cameras = ['one', 'two'].map(ID => ({
    ID, Name: ID, Enabled: true, Online: true, Protocol: 'onvif', SubStreamURL: 'demo',
    Capabilities: { PTZ: true, Talk: true, Audio: true }
  }));
  store.set({ devices: cameras, selectedDeviceId: 'one' });
  store.updateSettings({ safetyStopped: false, talkEnabled: true, ptzMaxDurationMs: 800,
    ptzCooldownMs: 1000, talkTimeoutSec: 2, talkVolume: 60, talkMaxDay: 40, talkMaxNight: 40 });
  const s = {
    window, document, store, players: [], audio: new Map(), moves: [], stops: [], sessions: [],
    notices: [], gates: 0, admin: true, timers,
    el: name => dom[name],
    live() { s.players.at(-1).onStatus('live'); },
    change(id) {
      store.set({ selectedDeviceId: id, talkActiveDeviceId: null }, 'device');
      picker();
    },
    leave() { view.unmount(); },
    advance(ms) {
      const end = now + ms;
      for (;;) {
        const next = [...timers].sort((a, b) => a[1].at - b[1].at)[0];
        if (!next || next[1].at > end) break;
        now = next[1].at;
        timers.delete(next[0]);
        next[1].fn();
      }
      now = end;
    }
  };
  const directions = ['up', 'left', 'right', 'down', 'zoomIn', 'zoomOut'];
  document.getElementById = name => dom[name];
  document.querySelector = selector => ({'.ptt-status':dom.talkStatus,'.player-shell':dom.shell})[selector];
  document.exitFullscreen = async () => {
    document.fullscreenElement = null;
    document.fire('fullscreenchange');
  };
  document.querySelectorAll = selector => ({
    '.pad-button[data-dir]': directions.map(name => dom[name]),
    '#stream-switch button': [dom.main, dom.sub],
    '[data-audio-toggle]': [dom.audio]
  })[selector] || [];
  CH.router = {
    register(name, instance) { assert.equal(name, 'preview'); view = instance; },
    currentView: () => 'preview',
    render() {
      view.unmount();
      const html = view.render();
      s.html = html;
      dom = { talkStatus: new Element(), audio: new Element(), shell: new Element() };
      if (!opts.windowOnly) dom.shell.requestFullscreen = async () => {
        document.fullscreenElement = dom.shell;
        document.fire('fullscreenchange');
      };
      for (const [, name] of html.matchAll(/\bid="([^"]+)"/g)) dom[name] = new Element();
      dom['preview-stats'].hidden = true;
      for (const dir of directions) {
        dom[dir] = new Element();
        dom[dir].dataset.dir = dir;
      }
      for (const profile of ['main', 'sub']) {
        dom[profile] = new Element();
        dom[profile].setAttribute('data-profile', profile);
      }
      view.mount();
    }
  };
  CH.ui = {
    pageHead: () => '', devicePickerHTML: () => '', infoHint: () => '', esc: String,
    bindDevicePicker(fn) { picker = fn; }, confirm(cfg) { s.confirm = cfg.onConfirm; },
    toast(message) { s.notices.push(message); }
  };
  CH.icon = () => '';
  CH.auth = { isAdmin: () => s.admin, requireAdmin: () => s.admin };
  CH.safety = { stopped: () => store.state.settings.safetyStopped };
  CH.api = {
    async enableActuatorGates() { s.gates++; return opts.gate ? opts.gate() : { ok: true }; },
    async ptz(id, direction, ms) {
      s.moves.push([id, direction, ms]);
      return opts.move ? opts.move(id) : { ok: true };
    },
    async ptzStop(id) { s.stops.push(id); return opts.stop ? opts.stop(id) : { ok: true }; },
    async saveSettings() { return { ok: true, localOnly: ['talkVolume'] }; }
  };
  CH.Talk = {
    open(id, volume, fail) {
      const session = { id, volume, fail, closed: 0, close() { this.closed++; },
        async start() { return opts.start ? opts.start() : true; } };
      s.sessions.push(session);
      return session;
    }
  };
  CH.WebRTCPlayer = {
    attach(args) {
      const player = { ...args, closed: 0, dispose() { this.closed++; args.onStatus('closed'); } };
      s.players.push(player);
      args.onStatus('connecting');
      return player;
    },
    isAudioEnabled(id) { return !!s.audio.get(id); },
    setAudioEnabled(id, enabled) { s.audio.set(id, enabled); }
  };
  if (opts.http) {
    window.MediaSource = class {};
    window.RTCPeerConnection = class {};
    CH.HTTPPreview = { attach(args) { return CH.WebRTCPlayer.attach({...args, http:true}); } };
  }
  scripts[1].runInContext(ctx);
  CH.router.render();
  return s;
}

test('画内工具均在全屏容器内部，模式和音量设置仍在外部', () => {
  const b = browser();
  const shell = b.html.split('class="player-shell">')[1].split('</section>')[0];
  for (const id of ['preview-ptz','preview-pad','pad-stop','ptt-button','preview-toggle','preview-info','preview-fullscreen','stream-switch']) {
    assert(shell.includes('id="' + id + '"'), id);
    assert.equal(b.html.split('id="' + id + '"').length, 2);
  }
  assert.match(shell, /data-audio-toggle=/);
  assert.doesNotMatch(shell, /id="talk-(mode|volume)"/);
  assert(b.el('talk-mode') && b.el('talk-volume'));
  assert.equal(b.el('preview-pad').hidden,true);
  b.leave();
});

test('收起云台、切换统计或 Esc 都立即停止移动，方向盘和统计互斥', async () => {
  for (const action of ['collapse','stats','escape']) {
    const b = browser();
    b.live();
    const toggle = b.el('preview-ptz');
    toggle.click();
    assert.equal(toggle.getAttribute('aria-expanded'),'true');
    assert.equal(b.el('preview-pad').hidden,false);
    b.el('left').fire('pointerdown',{pointerType:'touch'});
    await flush();
    if (action==='stats') b.el('preview-info').click();
    if (action==='collapse') toggle.click();
    if (action==='escape') b.document.fire('keydown',{key:'Escape'});
    await flush();
    assert.equal(b.el('preview-pad').hidden,true);
    assert.equal(toggle.getAttribute('aria-expanded'),'false');
    assert.deepEqual(b.stops,['one']);
    toggle.click();
    assert.equal(b.el('preview-stats').hidden,true);
    b.leave();
    assert.equal(b.document.listeners.keydown.length,0);
  }
});

for (const windowOnly of [true,false]) {
  test('原生或窗口全屏切换码流保留工具，停止旧对讲并忽略过期回调 ' + windowOnly, async () => {
    const b = browser({windowOnly});
    b.live();
    const full = b.el('preview-fullscreen');
    full.click();
    await flush();
    if (windowOnly) assert(b.el('shell').classes.has('is-window-full'));
    else assert.equal(b.document.fullscreenElement,b.el('shell'));
    assert.equal(full.textContent,'退出全屏');
    const ptt = b.el('ptt-button');
    ptt.fire('pointerdown',{pointerType:'touch'});
    await flush();
    assert.equal(ptt.getAttribute('aria-pressed'),'true');
    b.el('sub').click();
    assert.equal(b.sessions[0].closed,1);
    assert.equal(b.el('preview-fullscreen'),full);
    assert.equal(b.players[1].profile,'sub');
    b.players[0].onStatus('live');
    assert.equal(ptt.disabled,true);
    b.live();
    ptt.fire('keydown',{key:'Enter'});
    await flush();
    if (windowOnly) b.document.fire('keydown',{key:'Escape'});
    else await b.document.exitFullscreen();
    assert.equal(b.sessions[1].closed,1);
    assert.equal(full.textContent,'全屏');
    assert(!b.el('shell').classes.has('is-window-full'));
    b.leave();
    assert.equal(b.document.listeners.fullscreenchange.length,0);
  });
}

test('自动模式只在未收到首帧时切换一次，停播和登录失效不触发回退', () => {
  for (const mode of ['timeout','stop','live','auth']) {
    const b=browser({http:true});
    const first=b.players[0];
    if(mode==='stop')b.el('preview-toggle').fire('click');
    if(mode==='live')b.live();
    if(mode==='auth')first.onStatus('error','HTTP 401');
    b.advance(26000);
    assert.equal(b.players.length,mode==='timeout'?2:1);
    if(mode==='timeout'){
      assert.equal(first.closed,1);
      assert.equal(b.players[1].http,true);
      first.onStatus('live');
      assert.equal(b.el('ptt-button').disabled,true);
    }
    b.leave();
  }
});

test('后台超时或普通错误回到前台后仅切换一次兼容预览', () => {
  for (const reason of ['timeout', 'error']) {
    const b = browser({http:true});
    b.document.hidden = true;
    b.document.fire('visibilitychange');
    if (reason === 'error') b.players[0].onStatus('error', '实时画面协商失败');
    b.advance(reason === 'error' ? 1 : 13000);
    assert.equal(b.players.length, 1);
    b.document.hidden = false;
    b.document.fire('visibilitychange');
    b.document.fire('visibilitychange');
    b.advance(26000);
    assert.equal(b.players.length, 2, reason);
    assert.equal(b.players[0].closed, 1);
    assert.equal(b.players[1].http, true);
    b.leave();
  }
});

test('后台待切换的兼容预览在恢复、停播、换设备、离开或鉴权失败时作废', () => {
  for (const action of ['live', 'stop', 'change', 'sub', 'leave', 'HTTP 401', 'HTTP 403', '摄像头认证失败', '兼容转码已满']) {
    const b = browser({http:true});
    b.document.hidden = true;
    b.document.fire('visibilitychange');
    b.advance(13000);
    if (action === 'live') {
      b.live();
      b.players[0].onStatus('connecting');
    }
    else if (action === 'stop') b.el('preview-toggle').fire('click');
    else if (action === 'change') b.change('two');
    else if (action === 'sub') b.el('sub').fire('click');
    else if (action === 'leave') b.leave();
    else b.players[0].onStatus('error', action);
    b.document.hidden = false;
    b.document.fire('visibilitychange');
    b.advance(1000);
    assert.equal(b.players.length, ['change', 'sub', '兼容转码已满'].includes(action) ? 2 : 1, action);
    assert.ok(!b.players.some(p => p.http), action);
    if (action === 'change') assert.equal(b.players[1].deviceId, 'two');
    b.leave();
  }
});

test('手动停止后重新播放仍启用断流恢复，停止期间不重建连接', () => {
  const b = browser();
  assert.equal(b.players[0].autoRecover,true);
  b.el('preview-toggle').fire('click');
  b.advance(60000);
  assert.equal(b.players.length,1);
  assert.equal(b.players[0].closed,1);
  b.el('preview-toggle').fire('click');
  assert.equal(b.players.length,2);
  assert.equal(b.players[1].autoRecover,true);
  b.leave();
});

test('首帧前和只读会话不启动执行器，开关声音与音量刷新不重建播放器', async () => {
  const b = browser();
  b.el('up').fire('pointerdown');
  assert.equal(b.gates, 0);
  assert.equal(b.el('ptt-button').disabled, true);
  b.live();
  b.el('audio').fire('click');
  assert.equal(b.audio.get('one'), true);
  assert.equal(b.el('audio').getAttribute('aria-pressed'), 'true');
  b.el('audio').fire('click');
  assert.equal(b.audio.get('one'), false);
  b.el('talk-volume').value = '25';
  b.el('talk-volume').fire('change');
  await flush();
  assert.equal(b.store.state.settings.talkVolume, 25);
  assert.match(b.el('talk-volume-label').textContent, /25%/);
  assert.equal(b.el('talk-volume').getAttribute('max'), undefined);
  b.el('talk-volume').value = '250';
  b.el('talk-volume').fire('input');
  b.el('talk-volume').fire('change');
  await flush();
  assert.equal(b.store.state.settings.talkVolume, 250);
  b.el('main').fire('click');
  assert.equal(b.players.length, 1);
  b.admin = false;
  b.store.emit('auth');
  b.el('up').fire('pointerdown');
  b.el('ptt-button').fire('pointerdown');
  assert.equal(b.gates, 0);
  assert.equal(b.sessions.length, 0);
  assert.equal(b.el('pad-stop').disabled, true);
});

test('云台等候授权时松手不会晚到启动，次要指针和鼠标右键无效', async () => {
  const gate = deferred();
  const b = browser({ gate: () => gate.promise });
  b.live();
  const btn = b.el('up');
  btn.fire('pointerdown', { button: 2 });
  btn.fire('pointerdown', { isPrimary: false });
  assert.equal(b.gates, 0);
  btn.setPointerCapture = () => { throw new Error('capture unavailable'); };
  btn.fire('pointerdown');
  b.window.fire('pointerup');
  gate.resolve({ ok: true });
  await flush();
  assert.deepEqual(b.moves, []);
  assert.deepEqual(b.stops, []);
  assert.equal(b.timers.size, 0);
});

test('授权时间计入按压上限，超时后仅停一次并在冷却结束时恢复待命', async () => {
  const gate = deferred();
  const b = browser({ gate: () => gate.promise });
  b.live();
  const btn = b.el('right');
  btn.fire('pointerdown');
  b.advance(300);
  gate.resolve({ ok: true });
  await flush();
  assert.deepEqual(b.moves, [['one', 'right', 500]]);
  btn.fire('pointerup', { pointerId: 9 });
  b.advance(499);
  assert.equal(b.stops.length, 0);
  b.advance(1);
  btn.fire('lostpointercapture');
  await flush();
  assert.deepEqual(b.stops, ['one']);
  assert.equal(btn.disabled, true);
  assert.match(b.el('ptz-status').textContent, /冷却中/);
  b.advance(1000);
  assert.equal(btn.disabled, false);
  assert.match(b.el('ptz-status').textContent, /待命/);
});

test('快速松手的停止可能先到，晚到的移动仍需补停原设备，不能覆盖新设备', async () => {
  const move = deferred();
  const b = browser({ move: id => id === 'one' ? move.promise : { ok: true } });
  b.live();
  b.el('up').fire('pointerdown');
  await flush();
  b.el('up').fire('pointerup');
  assert.deepEqual(b.stops, ['one']);
  b.advance(1500);
  assert.equal(b.el('up').disabled, true, '同一目标的旧指令还未结束');
  const old = b.players[0];
  b.change('two');
  b.live();
  b.el('left').fire('pointerdown');
  await flush();
  old.onStatus('error');
  move.resolve({ ok: true });
  await flush();
  assert.deepEqual(b.stops, ['one', 'one']);
  assert.match(b.el('ptz-status').textContent, /正在向左/);
  assert.equal(b.store.selectedDevice().Online, true);
  b.window.fire('blur');
  await flush();
  assert.deepEqual(b.stops, ['one', 'one', 'two']);
});

test('手动停止独立发请求，失败不显示已停止，允许重试', async () => {
  let ok = false;
  const b = browser({ stop: () => ({ ok }) });
  b.live();
  b.el('pad-stop').fire('click');
  await flush();
  assert.match(b.el('ptz-status').textContent, /失败/);
  ok = true;
  b.el('pad-stop').fire('click');
  await flush();
  assert.deepEqual(b.stops, ['one', 'one']);
  assert.match(b.el('ptz-status').textContent, /待命/);
});

test('控制冲突被明确拒绝时不向设备发送停止', async () => {
  const b = browser({ move: () => ({ ok: false, status: 409 }) });
  b.live();
  b.el('right').fire('pointerdown');
  await flush();
  assert.deepEqual(b.stops, []);
  assert.match(b.el('ptz-status').textContent, /失败/);
});

test('移动请求返回网关错误仍需发送停止，确认前不应启动同一设备对讲', async () => {
  const ack = deferred();
  const b = browser({ move: () => ({ ok: false, status: 502 }), stop: () => ack.promise });
  b.live();
  b.el('right').fire('pointerdown');
  await flush();
  assert.deepEqual(b.stops, ['one']);
  assert.equal(b.el('ptt-button').disabled, true);
  ack.resolve({ ok: true });
  await flush();
  assert.equal(b.el('ptt-button').disabled, false);
});

test('状态刷新将设备标记离线时立即停止当前动作', async () => {
  const b = browser();
  b.live();
  b.el('down').fire('pointerdown');
  await flush();
  b.store.selectedDevice().Online = false;
  b.store.emit('change');
  assert.deepEqual(b.stops, ['one']);
  await flush();
  b.advance(1500);
  assert.equal(b.el('down').disabled, true);
  assert.equal(b.el('ptt-button').disabled, true);
});

for (const reason of ['keyboard', 'pointercancel', 'blur', 'hidden', 'stream', 'safety', 'device', 'unmount']) {
  test('云台停止与重复事件去重 ' + reason, async () => {
    const b = browser();
    b.live();
    const btn = b.el('down');
    if (reason === 'keyboard') {
      btn.fire('keydown', { key: 'Enter' });
      btn.fire('keydown', { key: 'Enter', repeat: true });
      btn.fire('keyup', { key: ' ' });
    } else btn.fire('pointerdown');
    await flush();
    assert.equal(b.moves.length, 1);
    assert.equal(b.stops.length, 0);
    if (reason === 'keyboard') btn.fire('keyup', { key: 'Enter' });
    if (reason === 'pointercancel') btn.fire('pointercancel');
    if (reason === 'blur') b.window.fire('blur');
    if (reason === 'hidden') { b.document.hidden = true; b.document.fire('visibilitychange'); }
    if (reason === 'stream') b.players[0].onStatus('connecting');
    if (reason === 'safety') b.store.emit('ptz-stop');
    if (reason === 'device') b.change('two');
    if (reason === 'unmount') b.leave();
    await flush();
    assert.deepEqual(b.stops, ['one']);
    btn.fire('blur');
    btn.fire('pointerup');
    b.advance(2000);
    assert.deepEqual(b.stops, ['one']);
  });
}

test('首次按住即可对讲，0 秒不自动中断', async () => {
  const b = browser();
  b.store.state.settings.talkTimeoutSec = 0;
  b.live();
  b.el('ptt-button').fire('pointerdown');
  await flush();
  b.advance(61000);
  assert.equal(b.sessions.length, 1);
  assert.equal(b.sessions[0].closed, 0);
  b.el('ptt-button').fire('pointerup');
  assert.equal(b.sessions[0].closed, 1);
});

test('对讲按压后立即松手，晚到的麦克风授权不会恢复对讲', async () => {
  const start = deferred();
  const b = browser({ start: () => start.promise });
  b.live();
  const ptt = b.el('ptt-button');
  ptt.fire('pointerdown');
  assert.equal(b.sessions[0].volume, 60);
  b.players[0].onStatus('live');
  assert.match(b.el('talkStatus').textContent, /正在连接/);
  ptt.fire('pointerup');
  assert.equal(b.sessions[0].closed, 1);
  start.resolve(true);
  await flush();
  assert.equal(b.store.state.talkActiveDeviceId, null);
  assert.equal(b.timers.size, 0);
});

for (const reason of ['timeout', 'error', 'blur', 'hidden', 'auth', 'device', 'pagehide']) {
  test('对讲同步结束并释放麦克风 ' + reason, async () => {
    const b = browser();
    b.live();
    b.el('ptt-button').fire('keydown', { key: ' ' });
    await flush();
    assert.equal(b.store.state.talkActiveDeviceId, 'one');
    assert.equal(b.el('up').disabled, true);
    if (reason === 'timeout') b.advance(2000);
    if (reason === 'error') b.players[0].onStatus('error');
    if (reason === 'blur') b.window.fire('blur');
    if (reason === 'hidden') { b.document.hidden = true; b.document.fire('visibilitychange'); }
    if (reason === 'auth') { b.admin = false; b.store.emit('auth'); }
    if (reason === 'device') b.change('two');
    if (reason === 'pagehide') b.window.fire('pagehide');
    assert.equal(b.sessions[0].closed, 1);
    assert.equal(b.store.state.talkActiveDeviceId, null);
    b.sessions[0].fail('旧回调');
    b.advance(3000);
    assert.equal(b.sessions[0].closed, 1);
    assert(!b.notices.includes('旧回调'));
  });
}

test('换码流、手动重连和往返缓存恢复都释放旧播放器，过期回调不能改变当前画面', () => {
  const b = browser();
  b.live();
  const old = b.players[0];
  b.el('sub').fire('click');
  assert.equal(old.closed, 1);
  assert.equal(b.players[1].profile, 'sub');
  old.onStatus('live');
  assert.equal(b.store.selectedDevice().Online, false);
  b.players[1].onStatus('error');
  assert.equal(b.el('preview-retry').hidden, false);
  b.el('preview-retry').fire('click');
  assert.equal(b.players[1].closed, 1);
  b.live();
  assert.equal(b.el('preview-retry').hidden, true);
  b.window.fire('pagehide');
  assert.equal(b.players[2].closed, 1);
  assert.equal(b.store.selectedDevice().Online, false);
  b.window.fire('pageshow', { persisted: true });
  assert.equal(b.players.length, 4);
  b.leave();
  assert.equal(b.timers.size, 0);
});
