// 运行 node --test qa/talk.test.cjs。使用隔离的模拟浏览器，不访问麦克风或网络。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');
const { setImmediate: nextTurn } = require('node:timers/promises');

const source = (name) => fs.readFileSync(path.join(__dirname, '../web/js', name), 'utf8');
const talk = new vm.Script(source('talk.js'), { filename: 'talk.js' });
const worklet = new vm.Script(source('talk-worklet.js'), { filename: 'talk-worklet.js' });

function deferred() {
  let resolve, reject;
  const promise = new Promise((ok, fail) => { resolve = ok; reject = fail; });
  return { promise, resolve, reject };
}

function audioProcessor(sampleRate) {
  const frames = [];
  let Processor;
  class AudioWorkletProcessor {
    port = {
      postMessage(frame, transfer) {
        assert.equal(transfer[0], frame.buffer);
        frames.push(structuredClone(frame, { transfer: [frame.buffer] }));
      }
    };
  }
  worklet.runInNewContext({
    sampleRate, AudioWorkletProcessor, Uint8Array,
    registerProcessor(name, cls) { assert.equal(name, 'camera-talk'); Processor = cls; }
  });
  const processor = new Processor();
  return {
    frames,
    feed(samples, block = 128) {
      for (let pos = 0; pos < samples.length; pos += block) {
        assert.equal(processor.process([[samples.subarray(pos, pos + block)]]), true);
      }
    },
    processor
  };
}

// 使用各 G.711 A-law 量化段的重建值作为输入，覆盖全部 256 个码字。
function decodePCMA(code) {
  const a = code ^ 0x55;
  const exponent = (a >> 4) & 7;
  const mantissa = (a & 15) << 4;
  const pcm = exponent ? (mantissa + 264) << (exponent - 1) : mantissa + 8;
  return (a & 128 ? pcm : -pcm) / 32768;
}

test('A-law 全部码字、静音和正负过载裁剪', () => {
  const w = audioProcessor(8000);
  const samples = new Float32Array(320);
  for (let i = 0; i < 256; i++) samples[i] = decodePCMA(i);
  samples.set([0, -2, 2], 256);
  w.feed(samples);
  assert.equal(w.frames.length, 1);
  const data = w.frames[0];
  for (let i = 0; i < 256; i++) assert.equal(data[i], i);
  assert.deepEqual([...data.subarray(256, 259)], [0xd5, 0x2a, 0xaa]);
});

for (const rate of [44100, 48000, 96000]) {
  test(rate + ' Hz 跨音频块重采样，40 毫秒一包，无累计漂移', () => {
    const w = audioProcessor(rate);
    assert.equal(w.processor.process([]), true);
    const half = rate / 50; // 20 ms
    const signal = new Float32Array(2 * rate);
    for (let i = 0; i < signal.length; i++) {
      signal[i] = decodePCMA(Math.floor(i / half) % 2 ? 0x35 : 0xb5);
    }
    w.feed(signal.subarray(0, half * 2 - 1));
    assert.equal(w.frames.length, 0);
    w.feed(signal.subarray(half * 2 - 1), 127);
    assert.equal(w.frames.length, 50);
    for (const packet of w.frames) {
      assert.equal(packet.length, 320);
      assert(packet.subarray(0, 160).every((x) => x === 0xb5));
      assert(packet.subarray(160).every((x) => x === 0x35));
    }
  });
}

function browser(opts = {}) {
  const state = {
    calls: [], failures: [], warnings: [], packets: [], contexts: 0, closed: 0,
    permission: 0, stopped: 0, inputs: 0, disconnected: 0
  };
  const track = { stop() { state.stopped++; } };
  const stream = { getTracks: () => [track], getAudioTracks: () => [track] };
  const gain = { gain: {}, connect(node) { assert.equal(node, state.processor); } };
  class AudioContext {
    constructor() { state.contexts++; }
    async resume() {}
    audioWorklet = {
      async addModule(url) {
        assert.equal(url.href, 'https://example.invalid/ui/js/talk-worklet.js');
        if (opts.addModule) await opts.addModule();
      }
    };
    createGain() { return gain; }
    createMediaStreamSource(mic) {
      assert.equal(mic, stream);
      state.inputs++;
      return { connect(target) { assert.equal(target, gain); return target; } };
    }
    async close() { state.closed++; }
  }
  class AudioWorkletNode {
    constructor(ctx, name, options) {
      assert(ctx instanceof AudioContext);
      assert.equal(name, 'camera-talk');
      assert.equal(options.numberOfOutputs, 0);
      this.port = {};
      state.processor = this;
    }
    disconnect() { state.disconnected++; }
  }
  const api = {
    isDemo: () => !!opts.demo,
    async talk(id, action) {
      assert.equal(id, 'synthetic');
      state.calls.push(action);
      return opts[action] ? opts[action]() : { ok: true };
    },
    async sendAudio(id, packet, signal) {
      assert.equal(id, 'synthetic');
      state.packets.push({ packet, signal });
      if (opts.send) await opts.send(packet, signal);
    }
  };
  const sandbox = {
    AbortController, URL, Uint8Array, AudioContext, AudioWorkletNode,
    isSecureContext: opts.secure !== false,
    CH: { api, ui: { toast(msg) { state.warnings.push(msg); } } },
    document: { baseURI: 'https://example.invalid/ui/' },
    navigator: { mediaDevices: { async getUserMedia(constraints) {
      state.permission++;
      assert.equal(constraints.audio.channelCount, 1);
      assert.equal(constraints.video, false);
      if (opts.permission) await opts.permission();
      return stream;
    } } }
  };
  sandbox.window = sandbox;
  talk.runInNewContext(sandbox);
  const open = () => sandbox.CH.Talk.open('synthetic', opts.volume ?? 40, (message) => state.failures.push(message));
  const session = open();
  const emit = (code) => state.processor.port.onmessage?.({ data: new Uint8Array(320).fill(code) });
  return { session, state, emit, gain, track, open };
}

test('演示及非安全页面不会请求麦克风', async () => {
  const demo = browser({ demo: true });
  assert.equal(await demo.session.start(), true);
  demo.session.close();
  assert.equal(demo.state.permission, 0);
  assert.deepEqual(demo.state.calls, []);
  const blocked = browser({ secure: false });
  await assert.rejects(blocked.session.start(), /HTTPS/);
  assert.equal(blocked.state.contexts, 0);
});

test('松手后才允许麦克风，立即停止迟到的音轨且不请求设备', async () => {
  const permission = deferred();
  const { session, state } = browser({ permission: () => permission.promise });
  const start = session.start();
  await nextTurn();
  assert.equal(state.permission, 1);
  session.close();
  assert.equal(state.closed, 1);
  permission.resolve();
  assert.equal(await start, false);
  assert.equal(state.stopped, 1);
  assert.equal(state.inputs, 0);
  assert.deepEqual(state.calls, []);
});

test('连接设备时松手，不上传音频并在迟到的成功响应后确认停止', async () => {
  const ready = deferred();
  const { session, state, emit } = browser({ start: () => ready.promise });
  const start = session.start();
  await nextTurn();
  emit(1);
  assert.deepEqual(state.calls, ['start']);
  session.close();
  assert.equal(state.stopped, 1);
  assert.deepEqual(state.calls, ['start', 'stop']);
  ready.resolve({ ok: true });
  assert.equal(await start, false);
  assert.equal(state.inputs, 0);
  assert.equal(state.packets.length, 0);
  assert.deepEqual(state.calls, ['start', 'stop', 'stop']);
});

test('松手时立即停止音轨并中止上传，迟到的发送失败不再报警', async () => {
  const upload = deferred();
  const { session, state, emit, gain } = browser({ send: () => upload.promise });
  assert.equal(await session.start(), true);
  assert.equal(gain.gain.value, 0.4);
  emit(3);
  emit(4);
  assert.equal(state.packets.length, 1);
  assert.equal(state.packets[0].signal.aborted, false);
  session.close();
  session.close();
  assert.equal(state.packets[0].signal.aborted, true);
  assert.equal(state.stopped, 1);
  assert.equal(state.disconnected, 1);
  assert.equal(state.closed, 1);
  upload.reject(new Error('已取消'));
  emit(5);
  await nextTurn();
  assert.equal(state.packets.length, 1);
  assert.deepEqual(state.failures, []);
  assert.deepEqual(state.calls, ['start', 'stop']);
});

test('上传缓慢时只保留最近 200 ms，顺序发送且单包不超过 1600 字节', async () => {
  const upload = deferred();
  const { session, state, emit, gain } = browser({ send: () => upload.promise, volume: 150 });
  assert.equal(await session.start(), true);
  assert.equal(gain.gain.value, 1.5);
  for (let i = 1; i <= 10; i++) emit(i);
  assert.equal(state.packets.length, 1);
  upload.resolve();
  await nextTurn();
  assert.equal(state.packets.length, 2);
  const { packet } = state.packets[1];
  assert.equal(packet.length, 1600);
  for (let n = 0; n < 5; n++) assert(packet.subarray(320 * n, 320 * (n + 1)).every(x => x === 6 + n));
  session.close();
});

test('网络失败、麦克风断开或音频处理异常都立即清理媒体并只通知一次', async () => {
  for (const reason of ['send', 'track', 'processor']) {
    const { session, state, emit, track } = browser({ send: async () => { throw new Error('传输失败'); } });
    await session.start();
    if (reason === 'send') emit(1);
    else if (reason === 'track') track.onended();
    else state.processor.onprocessorerror();
    await nextTurn();
    session.close();
    assert.equal(state.stopped, 1);
    assert.equal(state.closed, 1);
    assert.deepEqual(state.calls, ['start', 'stop']);
    assert.equal(state.failures.length, 1);
  }
});

test('拒绝权限、工作模块加载失败或设备拒绝时，启动流程自行清理', async () => {
  const reject = async () => { throw new Error('拒绝'); };
  for (const options of [{ permission: reject }, { addModule: reject }, { start: async () => ({ ok: false, error: '拒绝', status: 409 }) }]) {
    const { session, state } = browser(options);
    await assert.rejects(session.start(), options.addModule ? /模块加载失败/ : /拒绝/);
    assert.equal(state.closed, 1);
    assert.equal(state.stopped, options.start ? 1 : 0);
    assert.deepEqual(state.calls, options.start ? ['start'] : []);
    session.close();
    assert.equal(state.closed, 1);
  }
});

test('同次按压的重复启动最多申请一次麦克风，结束后不可重启', async () => {
  const { session, state } = browser();
  await Promise.all([session.start(), session.start()]);
  assert.equal(state.permission, 1);
  assert.deepEqual(state.calls, ['start']);
  session.close();
  assert.equal(await session.start(), false);
  assert.equal(state.contexts, 1);
});


test('启动请求超时，尝试释放设备且同步停止麦克风', async () => {
  const { session, state } = browser({ start: async () => ({ ok: false, status: 0, error: '超时' }) });
  await assert.rejects(session.start(), /超时/);
  assert.equal(state.closed, 1);
  assert.equal(state.stopped, 1);
  assert.deepEqual(state.calls, ['start', 'stop']);
});

test('松手后才拒绝授权时，不再显示启动错误', async () => {
  const permission = deferred();
  const { session, state } = browser({ permission: () => permission.promise });
  const start = session.start();
  await nextTurn();
  session.close();
  permission.reject(new Error('拒绝'));
  assert.equal(await start, false);
  assert.equal(state.closed, 1);
  assert.deepEqual(state.calls, []);
  assert.deepEqual(state.failures, []);
});

test('设备停止失败时提示检查设备，麦克风仍会立即释放', async () => {
  for (const stop of [async () => ({ ok: false }), async () => { throw new Error('断开'); }]) {
    const { session, state } = browser({ stop });
    await session.start();
    session.close();
    assert.equal(state.stopped, 1);
    await nextTurn();
    assert.equal(state.warnings.length, 1);
    assert.match(state.warnings[0], /本机已停止采集/);
    assert.deepEqual(state.calls, ['start', 'stop']);
  }
});

test('快速松手后再次按压，上一轮晚到的停止请求不会打断新会话', async () => {
  const ready = deferred(), stopped = deferred();
  let first = true;
  const { session, state, open } = browser({
    start: () => {
      if (!first) return { ok: true };
      first = false;
      return ready.promise;
    },
    stop: () => stopped.promise
  });
  const previous = session.start();
  await nextTurn();
  session.close();
  const second = open();
  const next = second.start();
  await nextTurn();
  assert.deepEqual(state.calls, ['start', 'stop']);
  ready.resolve({ ok: true });
  await nextTurn();
  assert.deepEqual(state.calls, ['start', 'stop', 'stop']);
  stopped.resolve({ ok: true });
  assert.equal(await previous, false);
  assert.equal(await next, true);
  assert.deepEqual(state.calls, ['start', 'stop', 'stop', 'start']);
  assert.equal(state.inputs, 1);
  second.close();
  assert.deepEqual(state.calls, ['start', 'stop', 'stop', 'start', 'stop']);
});

test('等待上一轮结束期间已松手，不会在上一轮结束后重新发起对讲', async () => {
  const stopped = deferred();
  const { session, state, open } = browser({ stop: () => stopped.promise });
  assert.equal(await session.start(), true);
  session.close();
  const second = open();
  const next = second.start();
  await nextTurn();
  second.close();
  stopped.resolve({ ok: true });
  assert.equal(await next, false);
  assert.equal(state.permission, 1);
  assert.equal(state.stopped, 1);
  assert.equal(state.closed, 2);
  assert.deepEqual(state.calls, ['start', 'stop']);
});

test('对讲中麦克风增益跟随滑块，结束后不再改变', async () => {
  const {session, gain} = browser();
  session.setVolume(90);
  await session.start();
  assert.equal(gain.gain.value, .9);
  session.setVolume(100);
  assert.equal(gain.gain.value, 1);
  session.setVolume(0);
  assert.equal(gain.gain.value, 0);
  session.close();
  session.setVolume(75);
  assert.equal(gain.gain.value, 0);
});
