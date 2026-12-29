// node --test qa/player.test.cjs。所有轨道、信令和时钟均在本地模拟。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');
const test = require('node:test');
const { setImmediate: flush } = require('node:timers/promises');
const source = new vm.Script(fs.readFileSync(path.join(__dirname, '../web/js/webrtc-player.js'), 'utf8'),
  { filename: 'webrtc-player.js' });
const client = new vm.Script(fs.readFileSync(path.join(__dirname, '../web/js/api.js'), 'utf8'),
  { filename: 'api.js' });

function track(kind) {
  return {
    kind, readyState: 'live',
    stop() { this.readyState = 'ended'; },
    end() { this.stop(); this.onended?.(); }
  };
}

function browser(opts = {}) {
  const timers = new Map(), listeners = new Set(), peers = [], signals = [];
  let seq = 0, now = 10000;
  const document = {
    hidden: !!opts.hidden,
    addEventListener(type, fn) { assert.equal(type, 'visibilitychange'); listeners.add(fn); },
    removeEventListener(type, fn) { listeners.delete(fn); },
    createElement(tag) {
      if (tag !== 'video') return {};
      const frames = new Map();
      const video = {
        frames, count: 0, dropped: 0, currentTime: 0, setAttribute() {},
        async play() { if (opts.play) await opts.play(); },
        size() { this.videoWidth = 320; this.videoHeight = 200; },
        frame() {
          this.size();
          this.count++;
          for (const [key, callback] of [...frames]) { frames.delete(key); callback(); }
        }
      };
      if (opts.monitor === 'quality') {
        video.getVideoPlaybackQuality = () => ({totalVideoFrames: video.count, droppedVideoFrames: video.dropped});
      } else if (opts.monitor === 'webkit') {
        Object.defineProperty(video, 'webkitDecodedFrameCount', { get: () => video.count });
      } else if (opts.monitor !== 'stats') {
        video.requestVideoFrameCallback = fn => { frames.set(++seq, fn); return seq; };
        video.cancelVideoFrameCallback = key => frames.delete(key);
      }
      return video;
    }
  };
  class MediaStream {
    tracks = [];
    getTracks() { return this.tracks.slice(); }
    addTrack(t) { this.tracks.push(t); }
    removeTrack(t) { this.tracks = this.tracks.filter(x => x !== t); }
  }
  class RTCPeerConnection {
    constructor() {
      assert.ok(peers.every(peer => peer.closed), '建立下一条连接前须关闭上一条');
      peers.push(this);
    }
    iceGatheringState = opts.gathering ? 'gathering' : 'complete';
    listeners = {};
    addEventListener(name, fn) { this.listeners[name] = fn; }
    iceConnectionState = 'new';
    transceivers = [];
    video = track('video');
    audio = track('audio');
    decoded = 0;
    addTransceiver(kind, options) { this.transceivers.push([kind, options.direction]); }
    async createOffer() { return opts.offer ? opts.offer(peers.length) : {sdp:'offer'}; }
    async setLocalDescription(offer) { this.localDescription = offer; }
    async setRemoteDescription(answer) {
      this.answer = answer.sdp;
      if (opts.negotiate) return opts.negotiate(this);
      this.ontrack({track: this.video});
      this.ontrack({track: this.audio});
    }
    async getStats(t) {
      if (opts.stats) return opts.stats(this, t);
      return [
        { type: 'inbound-rtp', kind: 'audio', framesDecoded: now },
        { type: 'inbound-rtp', kind: 'video', framesDecoded: this.decoded }
      ];
    }
    ice(state) { this.iceConnectionState = state; this.oniceconnectionstatechange?.(); }
    close() { this.closed = true; }
  }
  const window = {
    MediaStream, RTCPeerConnection,
    CH: {
      store: opts.store,
      api: {
        getToken: opts.getToken,
        async webrtcSignal(id, offer, channel, profile) {
          signals.push([id, offer, channel, profile]);
          return opts.signal ? opts.signal(signals.length) : 'answer';
        }
      }
    }
  };
  const context = vm.createContext({
    window, document, AbortController, fetch: opts.fetch,
    Date: class extends Date { static now() { return now; } },
    setTimeout(fn, delay) { timers.set(++seq, {fn, at: now + delay}); return seq; },
    clearTimeout(id) { timers.delete(id); }
  });
  if (opts.fetch) {
    window.localStorage = {getItem: key => key === 'camera-hub-session' ? 'session-a' : null};
    client.runInContext(context);
  }
  source.runInContext(context);
  const api = window.CH.WebRTCPlayer;
  return {
    api, timers, listeners, peers, signals,
    async attach(overrides = {}) {
      const states = [], nodes = [];
      const player = api.attach({
        container: {appendChild(n) { nodes.push(n); }},
        deviceId: 'one', onStatus: (state, detail) => states.push({state, detail}),
        ...overrides
      });
      const peer = peers.at(-1);
      await flush();
      return { player, video: player._video, peer, states, status: nodes[1],
        state: () => states.at(-1).state, count: name => states.filter(x => x.state === name).length };
    },
    hide(hidden) {
      document.hidden = hidden;
      for (const fn of listeners) fn();
    },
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
}

test('设备录像起点经播放器送到同源接口，定位失败不改播默认时间', async () => {
  const calls=[];
  const b=browser({fetch:async url=>{calls.push(url);return {status:404,ok:false,text:async()=>''};}});
  const a=await b.attach({archiveIndex:2,archiveStart:'2026-12-26T01:15:27.000Z',autoRecover:false});
  assert.deepEqual(calls,['/api/v1/devices/one/archive-play?index=2&start=2026-12-26T01%3A15%3A27.000Z']);
  assert.match(a.states.at(-1).detail,/所选时刻/);
  a.player.dispose();
});

test('GB 弹窗保留通道信令、默认静音和本机声音偏好，无需状态回调', async () => {
  const b = browser();
  const opts = { deviceId: 'gb28181-123', gbChannel: '123', onStatus: undefined };
  const { video, peer, status } = await b.attach(opts);
  assert.deepEqual(b.signals, [['gb28181-123', 'offer', '123', undefined]]);
  assert.equal(peer.answer, 'answer');
  assert.deepEqual(peer.transceivers, [['video', 'recvonly'], ['audio', 'recvonly']]);
  assert.deepEqual(video.srcObject.getTracks(), [peer.video, peer.audio]);
  assert.equal(video.muted, true);
  video.frame();
  assert.match(status.className, /is-live/);
  b.api.setAudioEnabled(opts.deviceId, true);
  assert.equal(video.muted, false);
  assert.equal(b.peers.length, 1);
  const second = await b.attach(opts);
  assert.equal(peer.closed, true);
  assert.equal(second.video.muted, false);
  b.api.reset();
  assert.equal(b.api.isAudioEnabled(opts.deviceId), false);
  assert.equal(second.peer.closed, true);
});

test('首帧有 20 秒宽限，只有收到新视频帧才能取消等待中的重试', async () => {
  const b = browser();
  const p = await b.attach({profile: 'sub'});
  assert.deepEqual(b.signals, [['one', 'offer', undefined, 'sub']]);
  p.video.size();
  p.video.onloadeddata();
  p.video.onplaying();
  p.peer.ice('connected');
  p.video.currentTime = 100;
  b.advance(19999);
  assert.equal(p.state(), 'connecting');
  assert.doesNotMatch(p.status.textContent, /重试/);
  b.advance(1);
  assert.equal(p.state(), 'connecting');
  assert.match(p.status.textContent, /首帧超时.*重试/);
  p.video.frame();
  assert.equal(p.state(), 'live');
  b.advance(2000);
  assert.equal(b.peers.length, 1);
});

test('仅收到音轨也会等待首帧超时，晚到视频轨可恢复', async () => {
  const b = browser({negotiate: pc => pc.ontrack({track: pc.audio})});
  const p = await b.attach();
  p.video.frame();
  b.advance(20000);
  assert.match(p.status.textContent, /首帧超时/);
  p.peer.ontrack({track: p.peer.video});
  assert.equal(p.state(), 'connecting');
  p.video.frame();
  assert.equal(p.state(), 'live');
  b.advance(2000);
  assert.equal(b.peers.length, 1);
});

test('持续视频不重复通知，卡帧 12 秒后报错，必须有新帧才能恢复', async () => {
  const b = browser();
  const p = await b.attach();
  for (let i = 0; i < 30; i++) {
    p.video.frame();
    b.advance(1000);
  }
  assert.equal(p.count('live'), 1);
  b.advance(10999);
  assert.equal(p.state(), 'live');
  b.advance(1);
  assert.equal(p.state(), 'error');
  assert.match(p.status.textContent, /停止更新/);
  p.peer.ice('completed');
  p.video.onplaying();
  p.video.onloadeddata();
  p.video.onresize?.();
  p.video.currentTime++;
  b.advance(30000);
  assert.equal(p.count('error'), 1);
  assert.equal(p.state(), 'error');
  p.video.frame();
  assert.equal(p.state(), 'live');
  assert.equal(p.count('live'), 2);
});

test('音轨结束不影响视频，视频轨结束即报错，迟到的回调不能恢复', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  const [late] = p.video.frames.values();
  p.peer.audio.end();
  assert.equal(p.state(), 'live');
  p.peer.video.end();
  assert.equal(p.state(), 'error');
  assert.match(p.status.textContent, /视频轨已结束/);
  assert.equal(p.video.frames.size, 0);
  assert.equal(b.timers.size, 0);
  late();
  p.peer.ice('connected');
  b.hide(true); b.hide(false);
  p.peer.ontrack({track: track('audio')});
  b.advance(30000);
  assert.equal(p.state(), 'error');
  assert.equal(p.count('error'), 1);
});

test('远端描述尚未完成时结束视频轨，协商完成不会覆盖错误', async () => {
  const b = browser({negotiate(pc) {
    pc.ontrack({track: pc.video});
    pc.video.end();
    pc.ontrack({track: pc.audio});
  }});
  const p = await b.attach();
  b.advance(30000);
  assert.equal(p.state(), 'error');
  assert.match(p.status.textContent, /视频轨已结束/);
  assert.equal(b.timers.size, 0);
});

test('更换视频轨后移除旧视频并等待新帧，忽略旧轨事件', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  const endOld = p.peer.video.onended;
  const [oldFrame] = p.video.frames.values();
  const next = track('video');
  p.peer.ontrack({track: next});
  assert.equal(p.peer.video.readyState, 'ended');
  assert.equal(p.peer.video.onended, null);
  assert.deepEqual(p.video.srcObject.getTracks(), [p.peer.audio, next]);
  endOld(); oldFrame();
  assert.equal(p.state(), 'connecting');
  p.video.frame();
  assert.equal(p.state(), 'live');
  next.end();
  assert.equal(p.state(), 'error');
});

test('后台暂停首帧计时，返回后重新给予完整宽限', async () => {
  const b = browser({hidden: true});
  const p = await b.attach();
  b.advance(60000);
  assert.equal(p.state(), 'connecting');
  assert.equal(b.timers.size, 0);
  b.hide(false);
  b.advance(19000);
  b.hide(true);
  b.advance(60000);
  b.hide(false);
  b.advance(19000);
  assert.doesNotMatch(p.status.textContent, /重试/);
  assert.equal(p.count('error'), 0);
  p.video.frame();
  assert.equal(p.state(), 'live');
});

test('后台暂停卡帧检测，前台必须看到新帧，忽略后台已恢复的 ICE 波动', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  b.advance(11000);
  const [late] = p.video.frames.values();
  b.hide(true);
  assert.equal(b.timers.size, 0);
  assert.equal(p.video.frames.size, 0);
  p.peer.ice('disconnected');
  b.advance(60000);
  p.peer.ice('connected');
  b.hide(false);
  late();
  assert.equal(p.state(), 'connecting');
  b.advance(11000);
  assert.equal(p.count('error'), 0);
  p.video.frame();
  assert.equal(p.state(), 'live');
});

test('后台 ICE 故障仍存在，回到前台后报告错误', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  b.hide(true);
  p.peer.ice('failed');
  assert.equal(p.count('error'), 0);
  b.hide(false);
  assert.equal(p.state(), 'error');
  assert.match(p.status.textContent, /连接失败/);
});

test('ICE 断开后，恢复连接只重置计时，不恢复旧画面', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  const [late] = p.video.frames.values();
  p.peer.ice('disconnected');
  assert.equal(p.state(), 'error');
  p.peer.ice('connected');
  p.peer.ice('completed');
  late();
  p.video.onplaying();
  assert.equal(p.state(), 'connecting');
  b.advance(12000);
  assert.equal(p.state(), 'error');
  p.video.frame();
  assert.equal(p.state(), 'live');
});

test('ICE 恢复时视频轨已结束，须等替代轨和新帧', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  p.peer.ice('disconnected');
  p.peer.video.end();
  p.peer.ice('connected');
  assert.match(p.status.textContent, /视频轨已结束/);
  p.peer.ontrack({track: track('video')});
  assert.equal(p.state(), 'connecting');
  p.video.frame();
  assert.equal(p.state(), 'live');
});

test('后台出现断线，切回时 ICE 仍在检查，不能沿用离开前的播放状态', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  b.hide(true);
  p.peer.ice('disconnected');
  p.peer.ice('checking');
  b.hide(false);
  assert.equal(p.state(), 'error');
  p.peer.ice('completed');
  assert.equal(p.state(), 'connecting');
  p.video.frame();
  assert.equal(p.state(), 'live');
});

test('协商未完成就离开页面，协商晚到不会重新开启监测', async () => {
  let finish;
  const b = browser({negotiate(pc) {
    pc.ontrack({track: pc.video});
    return new Promise(resolve => { finish = resolve; });
  }});
  const p = await b.attach();
  p.player.dispose();
  finish();
  await flush();
  assert.equal(p.state(), 'closed');
  assert.equal(b.timers.size, 0);
  assert.equal(p.video.frames.size, 0);
  assert.equal(b.listeners.size, 0);
});

test('切换实例和卸载时回收计时器、事件和媒体，晚到回调不跨实例', async () => {
  const b = browser();
  const old = await b.attach();
  old.video.frame();
  const [late] = old.video.frames.values();
  const end = old.peer.video.onended;
  const p = await b.attach({deviceId: 'two'});
  assert.equal(old.video.srcObject, null);
  assert.equal(old.peer.video.readyState, 'ended');
  assert.equal(old.peer.audio.readyState, 'ended');
  assert.equal(old.peer.video.onended, null);
  assert.equal(old.video.frames.size, 0);
  assert.equal(b.listeners.size, 1);
  assert.equal(b.timers.size, 1);
  p.video.frame();
  end(); late(); old.peer.ice('failed'); old.player.dispose();
  assert.equal(old.state(), 'closed');
  assert.equal(old.count('closed'), 1);
  assert.equal(p.state(), 'live');
  b.api.dispose();
  assert.equal(p.state(), 'closed');
  assert.equal(p.video.frames.size, 0);
  assert.equal(b.listeners.size, 0);
  assert.equal(b.timers.size, 0);
});

for (const monitor of ['quality', 'webkit']) {
  test('无逐帧回调时仅靠视频帧数识别卡顿和恢复 - ' + monitor, async () => {
    const b = browser({monitor});
    const p = await b.attach();
    p.video.size();
    p.video.onloadeddata();
    assert.equal(p.state(), 'live');
    for (let i = 0; i < 20; i++) { p.video.frame(); b.advance(1000); }
    assert.equal(p.count('live'), 1);
    if (monitor === 'quality') { p.video.count++; p.video.dropped++; }
    p.video.currentTime += 100;
    b.advance(12000);
    p.video.onplaying();
    assert.equal(p.state(), 'error');
    p.video.frame();
    b.advance(1000);
    assert.equal(p.state(), 'live');
    b.hide(true);
    p.video.frame();
    b.hide(false);
    b.advance(1000);
    assert.equal(p.state(), 'connecting');
    p.video.frame(); b.advance(1000);
    assert.equal(p.state(), 'live');
  });
}

test('没有视频帧计数时检查入站视频解码统计，忽略音频计数变化', async () => {
  const b = browser({monitor: 'stats'});
  const p = await b.attach();
  p.video.size();
  p.peer.decoded++;
  b.advance(1000); await flush();
  assert.equal(p.state(), 'live');
  for (let i = 0; i < 12; i++) { b.advance(1000); await flush(); }
  assert.equal(p.state(), 'error');
  p.peer.decoded++;
  b.advance(1000); await flush();
  assert.equal(p.state(), 'live');
});

test('过期的解码统计不能改变新一轮监测和已卸载页面', async () => {
  const pending = [];
  const b = browser({monitor: 'stats', stats: () => new Promise(resolve => pending.push(resolve))});
  const p = await b.attach();
  p.video.size();
  const stats = framesDecoded => [{type: 'inbound-rtp', kind: 'video', framesDecoded}];
  pending.shift()(stats(1));
  await flush();
  b.advance(1000);
  b.hide(true); b.hide(false);
  pending.shift()(stats(2));
  await flush();
  assert.equal(p.state(), 'connecting');
  p.player.dispose();
  pending.shift()(stats(3));
  await flush();
  assert.equal(p.state(), 'closed');
  assert.equal(b.timers.size, 0);
});

function signalError(status, message = 'private-upstream-detail') {
  return Object.assign(new Error(message), {status});
}

test('首次信令网络故障、超时和 5xx 只重试一次，保留设备、码流和声音设置', async () => {
  for (const error of [new TypeError('Failed to fetch'), signalError(0, 'WebRTC 信令超时'),
    Object.assign(new Error(), {name:'NetworkError'}), Object.assign(new Error(), {name:'TimeoutError'}),
    signalError(500), signalError(502), signalError(503), signalError(504)]) {
    const b = browser({signal(n) { if (n === 1) throw error; return 'answer-2'; }});
    const p = await b.attach({profile:'sub'});
    assert.equal(p.peer.closed, true);
    assert.equal(p.state(), 'connecting');
    assert.match(p.status.textContent, /重试一次/);
    assert.equal(b.timers.size, 1);
    b.api.setAudioEnabled('one', true);
    b.advance(1499);
    assert.equal(b.peers.length, 1);
    b.advance(1); await flush();
    assert.deepEqual(b.signals, [['one','offer',undefined,'sub'], ['one','offer',undefined,'sub']]);
    assert.equal(b.peers[1].answer, 'answer-2');
    assert.deepEqual(b.peers[1].transceivers, [['video','recvonly'], ['audio','recvonly']]);
    assert.equal(p.video.muted, false);
    assert.equal(b.api.isAudioEnabled('one'), true);
    assert.equal(p.count('closed'), 0);
    assert.equal(p.count('error'), 0);
    p.video.frame();
    assert.equal(p.state(), 'live');
    p.player.dispose();
    assert.equal(b.timers.size, 0);
    assert.equal(b.listeners.size, 0);
  }
});

test('国标通道重试仍用原通道，第二次 5xx 报错且不显示响应正文', async () => {
  const b = browser({signal() { throw signalError(502); }});
  const p = await b.attach({deviceId:'gb28181-123', gbChannel:'123'});
  b.advance(1500); await flush();
  assert.equal(p.state(), 'error');
  assert.match(p.status.textContent, /HTTP 502/);
  assert.doesNotMatch(JSON.stringify(p.states), /private-upstream-detail/);
  assert.equal(b.peers.every(pc => pc.closed), true);
  assert.equal(b.timers.size, 0);
  b.hide(true); b.hide(false);
  b.advance(120000); await flush();
  assert.deepEqual(b.signals, Array(2).fill(['gb28181-123','offer','123',undefined]));
});

test('鉴权、禁用、4xx、显式取消和本地配置错误均不触发自动重试', async () => {
  for (const error of [400,401,403,404,408,409,422,429,499].map(code => signalError(code)).concat([
    signalError(502, '{"error":"go2rtc WebRTC 信令返回状态码 401"}'),
    signalError(503, 'disabled by safety policy'), signalError(503, 'unauthorized'),
    signalError(0, '无效的本地接口地址'),
    Object.assign(new Error(), {name:'AbortError'}), new Error('private-upstream-detail')
  ])) {
    const b = browser({signal() { throw error; }});
    const p = await b.attach();
    b.advance(60000); await flush();
    assert.equal(p.state(), 'error');
    assert.equal(b.signals.length, 1);
    assert.equal(b.peers.length, 1);
    assert.equal(b.timers.size, 0);
    assert.doesNotMatch(p.status.textContent, /private-upstream-detail/);
  }
});

test('本地 SDP、浏览器协商及自动播放受限不重试', async () => {
  for (const opts of [
    {offer: () => ({sdp:''})}, {signal: () => ''},
    {negotiate() { throw new TypeError('private-upstream-detail'); }},
    {play() { throw Object.assign(new Error(), {name:'NotAllowedError'}); }}
  ]) {
    const b = browser(opts);
    const p = await b.attach();
    b.advance(60000); await flush();
    assert.equal(p.state(), 'error');
    assert.equal(b.peers.length, 1);
    assert.doesNotMatch(p.status.textContent, /private-upstream-detail/);
  }
});

test('未收到首帧时重建一次，旧媒体、事件与迟到帧不影响新连接', async () => {
  const b = browser();
  const p = await b.attach();
  const trackEvent = p.peer.ontrack, iceEvent = p.peer.oniceconnectionstatechange;
  const oldEnd = p.peer.video.onended, [oldFrame] = p.video.frames.values();
  b.advance(21500); await flush();
  assert.equal(b.peers.length, 2);
  assert.equal(p.peer.closed, true);
  assert.equal(p.peer.audio.readyState, 'ended');
  assert.equal(p.peer.video.readyState, 'ended');
  assert.equal(p.video.muted, true);
  assert.equal(p.video.frames.size, 1);
  const next = b.peers[1];
  p.video.size();
  trackEvent({track: track('video')}); iceEvent(); oldEnd(); oldFrame();
  assert.equal(p.state(), 'connecting');
  assert.deepEqual(p.video.srcObject.getTracks(), [next.video, next.audio]);
  b.advance(20000);
  assert.equal(p.state(), 'error');
  assert.match(p.status.textContent, /未收到/);
  b.advance(60000); await flush();
  assert.equal(b.signals.length, 2);
  p.video.frame();
  assert.equal(p.state(), 'live');
});

test('首帧前 ICE 连续断开只重试一次，首帧后的断线或换轨不自动重连', async () => {
  const b = browser();
  const p = await b.attach();
  p.peer.ice('disconnected');
  p.peer.ice('failed');
  p.peer.ice('failed');
  assert.equal(b.timers.size, 1);
  b.advance(1500); await flush();
  assert.equal(b.signals.length, 2);
  b.peers[1].ice('failed');
  b.advance(60000); await flush();
  assert.equal(p.state(), 'error');
  assert.equal(b.signals.length, 2);

  const c = browser();
  const q = await c.attach();
  q.peer.ice('disconnected');
  c.advance(1300);
  q.peer.ice('connected');
  c.advance(1500); await flush();
  assert.equal(c.peers.length, 1);
  q.video.frame();
  q.peer.ontrack({track:track('video')});
  c.advance(60000); await flush();
  assert.equal(q.state(), 'error');
  q.peer.ice('failed');
  c.advance(60000); await flush();
  assert.equal(c.peers.length, 1);
});

test('一次重试额度由信令、首帧超时和 ICE 共享，请求未完成时不重复发送', async () => {
  let reject;
  const b = browser({signal(n) {
    if (n === 1) return new Promise((_, fail) => { reject = fail; });
    return 'answer';
  }});
  const p = await b.attach();
  p.peer.ice('failed');
  b.advance(60000); await flush();
  assert.equal(b.signals.length, 1);
  reject(signalError(504)); await flush();
  b.advance(1500); await flush();
  b.advance(60000); await flush();
  assert.equal(p.state(), 'error');
  b.peers[1].ice('failed');
  b.advance(60000); await flush();
  assert.equal(b.signals.length, 2);
});

test('离开页面、关流、退出登录或切换实例会取消等待中的重试', async () => {
  for (const action of ['dispose', 'close', 'reset', 'replace']) {
    const b = browser({signal(n) { if (n === 1) throw signalError(503); return 'answer'; }});
    const p = await b.attach();
    assert.equal(b.timers.size, 1);
    if (action === 'dispose') p.player.dispose();
    if (action === 'close') b.api.dispose();
    if (action === 'reset') b.api.reset();
    if (action === 'replace') (await b.attach({deviceId:'two'})).video.frame();
    b.advance(7000); await flush();
    assert.equal(p.state(), 'closed');
    assert.equal(p.count('closed'), 1);
    assert.deepEqual(b.signals.map(args => args[0]), action === 'replace' ? ['one','two'] : ['one']);
    b.api.dispose();
    assert.equal(b.timers.size, 0);
    assert.equal(b.listeners.size, 0);
  }
});

test('等待重试期间变更会话、停用或移除设备、切换码流与后台隐藏时不发信令', async () => {
  for (const action of ['token', 'disabled', 'removed', 'profile', 'selected', 'hidden', 'detached', 'gb']) {
    let token = 'session-a';
    const state = {devices:[{ID:'one', Enabled:true}], streamProfile:'main', gb28181:{enabled:true}};
    const b = browser({store:{state}, getToken: () => token, signal() { throw signalError(503); }});
    const p = await b.attach(action === 'gb' ? {gbChannel:'123'} : {profile:'main'});
    assert.equal(b.timers.size, 1);
    if (action === 'token') token = 'session-b';
    if (action === 'disabled') state.devices[0].Enabled = false;
    if (action === 'removed') state.devices = [];
    if (action === 'profile') state.streamProfile = 'sub';
    if (action === 'selected') state.selectedDeviceId = 'other';
    if (action === 'hidden') b.hide(true);
    if (action === 'detached') p.video.isConnected = false;
    if (action === 'gb') state.gb28181.enabled = false;
    b.advance(10000); await flush();
    assert.equal(b.peers.length, 1);
    assert.equal(b.signals.length, 1);
    assert.equal(b.timers.size, 0);
  }
});

test('重试协商中切换账号或关流，迟到信令不绑定媒体也不再重试', async () => {
  for (const action of ['token', 'close']) {
    let token = 'session-a', finish;
    const b = browser({getToken: () => token, signal(n) {
      if (n === 1) throw signalError(503);
      return new Promise(resolve => { finish = resolve; });
    }});
    const p = await b.attach();
    b.advance(1500); await flush();
    if (action === 'token') token = 'session-b';
    else p.player.dispose();
    finish('answer'); await flush();
    b.advance(60000); await flush();
    assert.equal(p.state(), 'closed');
    assert.equal(p.video.srcObject, null);
    assert.equal(b.peers[1].closed, true);
    assert.equal(b.peers[1].answer, undefined);
    assert.equal(b.signals.length, 2);
    assert.equal(b.timers.size, 0);
  }
});

function pendingFetch() {
  const calls = [];
  function fetch(url, {signal}) {
    assert.ok(calls.every(c => c.signal.aborted), '同一时间只能有一条信令请求');
    return new Promise((resolve, reject) => {
      calls.push({url, signal, resolve});
      signal.addEventListener('abort', () => reject(Object.assign(new Error(), {name:'AbortError'})), {once:true});
    });
  }
  return {fetch, calls};
}

test('实际 API 经 25 秒才取消超时信令，两次请求独立计时且不并发', async () => {
  const {fetch, calls} = pendingFetch();
  const b = browser({fetch});
  const p = await b.attach({profile:'sub'});
  assert.equal(calls[0].url, '/api/v1/devices/one/webrtc?profile=sub');
  b.advance(24999); await flush();
  assert.equal(calls[0].signal.aborted, false);
  assert.equal(calls.length, 1);
  b.advance(1); await flush();
  assert.equal(calls[0].signal.aborted, true);
  assert.match(p.status.textContent, /重试一次/);
  b.advance(1500); await flush();
  assert.equal(calls.length, 2);
  assert.equal(calls[1].url, calls[0].url);
  b.advance(24999); await flush();
  assert.equal(calls[1].signal.aborted, false);
  b.advance(1); await flush();
  assert.equal(calls[1].signal.aborted, true);
  assert.equal(p.state(), 'error');
  assert.equal(b.timers.size, 0);
  b.advance(120000); await flush();
  assert.equal(calls.length, 2);
});

test('实际 API 关流立即取消首轮或第二轮信令并释放超时器，取消不视为超时', async () => {
  for (const attempt of [1, 2]) {
    const {fetch, calls} = pendingFetch();
    const b = browser({fetch});
    const p = await b.attach({deviceId:'gb28181-123', gbChannel:'123'});
    if (attempt === 2) {
      b.advance(25000); await flush();
      b.advance(1500); await flush();
    }
    const call = calls.at(-1);
    assert.equal(call.url, '/api/v1/gb28181/channels/123/webrtc');
    assert.equal(call.signal.aborted, false);
    b.advance(1000);
    p.player.dispose();
    assert.equal(call.signal.aborted, true);
    await flush();
    assert.equal(b.timers.size, 0);
    b.advance(120000); await flush();
    assert.equal(calls.length, attempt);
    assert.equal(p.state(), 'closed');
    assert.equal(p.count('error'), 0);
  }
});

test('实际 API 慢速成功响应取消超时器，与首帧计时独立', async () => {
  const {fetch, calls} = pendingFetch();
  const b = browser({fetch});
  const p = await b.attach();
  b.advance(24999);
  calls[0].resolve({ok:true, status:200, text:async () => 'slow-answer'});
  await flush();
  assert.equal(p.peer.answer, 'slow-answer');
  b.advance(19999); await flush();
  assert.equal(calls[0].signal.aborted, false);
  assert.doesNotMatch(p.status.textContent, /重试/);
  p.video.frame();
  assert.equal(p.state(), 'live');
  p.player.dispose();
  assert.equal(b.timers.size, 0);
});

test('小米播放中卡帧或视频轨结束后退避重连，后台不重新拉流', async () => {
  const b = browser();
  const p = await b.attach({autoRecover:true});
  p.video.frame();
  b.api.setAudioEnabled('one', true);
  b.advance(12000);
  assert.equal(p.state(), 'connecting');
  p.video.frame();
  b.advance(1500);
  assert.equal(b.peers.length, 1);
  p.peer.video.end();
  b.hide(true);
  b.advance(5000);
  assert.equal(b.peers.length, 1);
  b.hide(false);
  b.advance(1500); await flush();
  assert.equal(b.peers.length, 2);
  assert.equal(p.video.muted, false);
  p.video.frame();
  b.advance(14999);
  assert.equal(b.peers.length, 2);
  b.advance(1); await flush();
  assert.equal(b.peers.length, 3);
  for (let i=0;i<=30;i++) { p.video.frame(); b.advance(1000); }
  b.peers.at(-1).ice('failed');
  b.advance(1500); await flush();
  assert.equal(b.peers.length, 4);
  p.player.dispose();
  assert.equal(b.timers.size, 0);
});

test('小米临时故障最多重试五次，鉴权失败立即停止', async () => {
  for (const code of [502,401]) {
    const b = browser({signal:async()=>{throw signalError(code);}});
    const p = await b.attach({autoRecover:true});
    for (const delay of [1500,3000,6000,12000,24000,60000]) {
      b.advance(delay); await flush();
    }
    assert.equal(b.signals.length,code===502?6:1);
    assert.equal(p.state(),'error');
  }
});

test('非增量 ICE 等候晚到的 IPv6 候选，重连保留完整收集时间', async () => {
  const b = browser({gathering:true});
  const p = await b.attach({autoRecover:true});
  assert.equal(p.state(), 'connecting');
  const addCandidate = peer => {
    peer.localDescription.sdp += '\r\na=candidate:1 1 UDP 1 192.0.2.1 5000 typ host\r\n';
    peer.listeners.icecandidate();
  };
  addCandidate(p.peer);
  b.advance(700); await flush();
  assert.equal(b.signals.length, 0);
  p.peer.localDescription.sdp += '\r\na=candidate:2 1 UDP 1 2001:db8::1 5001 typ host\r\n';
  p.peer.listeners.icecandidate({candidate:null});
  await flush();
  assert.equal(b.signals.length, 1);
  assert.match(b.signals[0][1], /2001:db8::1/);
  p.video.frame();
  assert.equal(p.state(), 'live');
  p.peer.ice('failed');
  b.advance(1500); await flush();
  addCandidate(b.peers[1]);
  b.advance(2499); await flush();
  assert.equal(b.signals.length, 1);
  b.advance(1); await flush();
  assert.equal(b.signals.length, 2);
  p.player.dispose();
});

test('普通预览异步收集 ICE 完成后只协商一次', async () => {
  const b = browser({gathering:true});
  const p = await b.attach();
  p.peer.iceGatheringState = 'complete';
  p.peer.listeners.icegatheringstatechange();
  await flush();
  b.advance(3000); await flush();
  assert.equal(b.signals.length, 1);
  p.video.frame();
  assert.equal(p.state(), 'live');
  p.player.dispose();
});

test('对讲后仅在视频持续卡帧时重连，健康流和再次按下对讲均保留连接', async () => {
  for (const action of ['stalled', 'healthy', 'nextTalk', 'stop', 'hidden', 'ordinary']) {
    const b = browser();
    const p = await b.attach({autoRecover: action !== 'ordinary'});
    p.video.frame();
    p.player.checkAfterTalk();
    if (action === 'healthy') p.video.frame();
    if (action === 'nextTalk') p.player.cancelTalkCheck();
    if (action === 'stop') p.player.dispose();
    if (action === 'hidden') b.hide(true);
    b.advance(5000); await flush();
    assert.equal(b.peers.length, action === 'stalled' ? 2 : 1, action);
    if (action === 'hidden') {
      b.hide(false);
      p.video.frame();
      b.advance(5000); await flush();
      assert.equal(b.peers.length, 1);
    }
    p.player.dispose();
    assert.equal(b.timers.size, 0);
  }
});

test('媒体统计按接收字节差和时间差计算视频码率，展示实际音频编码', async () => {
  const b = browser();
  const p = await b.attach();
  p.video.frame();
  let n = 0;
  p.peer.getStats = async () => new Map([
    ['v', {id:'v', type:'inbound-rtp', kind:'video', timestamp:1000*n, bytesReceived:100+250000*n, framesDecoded:25*n}],
    ['a', {type:'inbound-rtp', kind:'audio', codecId:'codec', bytesReceived:100}],
    ['codec', {mimeType:'audio/opus'}]
  ]);
  assert.doesNotMatch(await p.player.mediaInfo(), /kbps/);
  n++;
  assert.match(await p.player.mediaInfo(), /2000 kbps · 25 fps · 音频 opus/);
  p.player.dispose();
  assert.equal(await p.player.mediaInfo(), '');
});
