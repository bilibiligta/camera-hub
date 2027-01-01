// 使用真实 Lovelace 元素和内置播放器，DOM、时钟、HA 与音视频轨全部在内存中。
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

test('Lovelace 内嵌播放器和对讲资源与当前源文件一致', () => {
  require('node:child_process').execFileSync(process.execPath, [path.resolve(__dirname, '../deploy/sync-card.cjs')]);
});
const {setImmediate: flush} = require('node:timers/promises');

const cardSource = new vm.Script(fs.readFileSync(path.join(__dirname,
  '../custom_components/camera_hub/www/camera-hub-card.js'), 'utf8'), {filename:'camera-hub-card.js'});

function pending() {
  let resolve;
  const promise = new Promise(done => { resolve = done; });
  return {promise, resolve};
}

class Element {
  constructor(tag = '') {
    this.tag = tag;
    this.attrs = {};
    this.children = [];
    this.dataset = {};
    this.style = {setProperty() {}};
    this.listeners = {};
    const classes = new Set();
    this.classList = {
      add:c => classes.add(c), remove:c => classes.delete(c), contains:c => classes.has(c),
      toggle(c,on){if (on) classes.add(c); else classes.delete(c);}
    };
    this.textContent = '';
    this.hidden = false;
    this.isConnected = true;
  }
  setAttribute(name, value) {
    this.attrs[name] = String(value);
    if (name === 'class') value.split(' ').forEach(c => this.classList.add(c));
    if (name.startsWith('data-')) this.dataset[name.slice(5).replace(/-(.)/g, (_, c) => c.toUpperCase())] = value;
    if (name === 'hidden' || name === 'disabled') this[name] = true;
  }
  getAttribute(name) { return this.attrs[name] ?? null; }
  removeAttribute(name) { delete this.attrs[name]; delete this[name]; }
  set innerHTML(html) {
    this.replaceChildren();
    const stack = [this];
    for (const [, close, tag, attrs, text] of html.replace(/<style>.*?<\/style>/gs,'').matchAll(/<(\/?)([\w-]+)([^>]*)>([^<]*)/g)) {
      if (close) { stack.pop(); continue; }
      const el = new Element(tag);
      if (tag === 'a') el.textContent = text;
      for (const [, name, value] of attrs.matchAll(/([\w-]+)(?:="([^"]*)")?/g)) el.setAttribute(name, value ?? '');
      stack.at(-1).appendChild(el);
      if (!['img','br','input'].includes(tag)) stack.push(el);
    }
  }
  appendChild(child) {
    this.children.push(child);
    if (typeof child === 'object') child.parentNode = child.parentElement = this;
    return child;
  }
  append(...children) { children.forEach(c => this.appendChild(c)); }
  get firstChild() { return this.children[0]; }
  removeChild(child) { this.children.splice(this.children.indexOf(child), 1); }
  replaceChildren(...children) { this.children = []; this.append(...children); }
  querySelectorAll(selector) {
    const classes = [...selector.matchAll(/\.([\w-]+)/g)].map(m=>m[1]);
    const [,tag,name,value] = /^([\w-]*)(?:\[([\w-]+)(?:="([^"]*)")?\])?$/.exec(selector.replace(/\.[\w-]+/g,''));
    return this.children.filter(child => child instanceof Element).flatMap(child => {
      const match = classes.every(c=>child.classList.contains(c)) && (!tag || child.tag === tag) && (!name || name in child.attrs &&
        (value === undefined || child.attrs[name] === value));
      return (match ? [child] : []).concat(child.querySelectorAll(selector));
    });
  }
  querySelector(s) { return this.querySelectorAll(s)[0] ?? null; }
  addEventListener(type, fn) { (this.listeners[type] ??= new Set()).add(fn); }
  removeEventListener(type, fn) { this.listeners[type]?.delete(fn); }
  dispatchEvent(event) { this.lastEvent = event; }
  fire(type, extra = {}) {
    const event = {type, target:this, preventDefault(){}, button:0, isPrimary:true, pointerId:1, ...extra};
    for (const fn of [...(this.listeners[type] || [])]) fn(event);
    this['on' + type]?.(event);
  }
  click() { if (!this.disabled) this.fire('click'); }
  async requestFullscreen() { this.fullscreen = true; }
  async play() {}
  set src(value) { this.source = value; this.loads = (this.loads || 0) + 1; }
  get src() { return this.source; }
}

function setup(config, options = {}) {
  const registry = {}, document = new Element(), window = new Element();
  const calls = [], services = [], subscriptions = [], peers = [], timers = new Map(), mics = [];
  let timer = 0, observer;
  document.hidden = !!options.hidden;
  document.createElement = name => registry[name] ? new registry[name]() : new Element(name);
  class Peer {
    iceGatheringState = 'complete';
    transceivers = [];
    track = {kind:'video', stop(){this.stopped = true;}};
    constructor() { peers.push(this); }
    addTransceiver(kind, opts) { this.transceivers.push([kind, opts.direction]); }
    async createOffer() { return {sdp:'synthetic'}; }
    async setLocalDescription(desc) { this.localDescription = desc; }
    async setRemoteDescription(desc) {
      this.answer = desc.sdp;
      this.ontrack({track:this.track, streams:[{getTracks:() => [this.track]}]});
    }
    async getStats() {
      return options.stats || new Map([['in',{type:'inbound-rtp',kind:'video',bytesReceived:100,framesPerSecond:25}]]);
    }
    close() { this.closed = true; }
  }
  const ctx = {
    window, document, HTMLElement:Element, RTCPeerConnection:Peer,
    customElements:{define:(name, ctor) => {registry[name] = ctor;}, get:n => registry[n]},
    Option:class extends Element {constructor(text, value){super('option'); Object.assign(this,{text,value});}},
    CustomEvent:class {constructor(type, data){this.type = type; Object.assign(this,data);}},
    IntersectionObserver:class {
      constructor(callback) { this.callback = callback; observer = this; }
      observe(target) { this.target = target; }
      disconnect() { this.disconnected = true; }
    },
    setTimeout(fn) { timers.set(++timer, fn); return timer; }, clearTimeout(id){timers.delete(id);},
    crypto:require('node:crypto').webcrypto, URL, Blob, AbortController, btoa, isSecureContext:true,
    navigator:{mediaDevices:{async getUserMedia() {
      const track = {stop(){this.stopped = true;}};
      mics.push(track);
      return {getTracks:()=>[track],getAudioTracks:()=>[track]};
    }}},
    AudioContext:class {
      audioWorklet = {async addModule(){}};
      async resume() {} async close() {}
      createGain(){return {gain:{},connect(){}};}
      createMediaStreamSource(){return {connect:g => g};}
    },
    AudioWorkletNode:class {port = {}; disconnect(){}}
  };
  cardSource.runInNewContext(ctx);
  const states = {};
  for (let i = 1; i <= 8; i++) {
    const id = 'c' + i;
    states['camera.' + id] = {entity_id:'camera.' + id,state:'idle',attributes:{
      device_id:id, friendly_name:'画面' + i, protocol:['rtsp','onvif','gb28181','xm'][(i-1)%4],
      online:true, enabled:true, capabilities:['ptz','talk','audio','record'],
      entity_picture:'/api/camera_proxy/camera.' + id
    }};
    states['sensor.' + id] = {entity_id:'sensor.' + id,state:'event' + i,
      attributes:{device_id:id, camera_hub_kind:'device_last_event', event_count:i}};
    states['switch.' + id] = {entity_id:'switch.' + id,state:'off',
      attributes:{device_id:id, camera_hub_kind:'record_control'}};
  }
  const hass = {
    states, user:Object.hasOwn(options,'user') ? options.user : {is_admin:true},
    async callWS(msg) {
      calls.push(msg);
      if (msg.action === 'offer') return options.answer || 'synthetic-answer';
    },
    async callService(domain, name, args) { services.push({domain, name, ...args}); },
    connection:{async subscribeEvents(fn) {
      const sub = {fn, stopped:0};
      subscriptions.push(sub);
      if (options.subscribe) await options.subscribe;
      return () => { sub.stopped++; };
    }}
  };
  const card = document.createElement('camera-hub-card');
  card.isConnected = false;
  card.setConfig(config);
  card.hass = hass;
  card.isConnected = true;
  card.connectedCallback();
  return {
    ctx, card, document, hass, calls, services, peers, mics, timers, subscriptions, window,
    tiles:() => card.querySelectorAll('[data-action="select"]'),
    role:n => card.querySelector('[data-role="' + n + '"]'),
    action:n => card.querySelector('[data-action="' + n + '"]'),
    update() { card.hass = {...hass}; },
    hide(hidden) { document.hidden = hidden; document.fire('visibilitychange'); },
    intersect(isIntersecting) { observer.callback([{target:card,isIntersecting}]); },
    disconnect() { card.isConnected = false; card.disconnectedCallback(); },
    reconnect() { card.isConnected = true; card.connectedCallback(); },
    offers:() => calls.filter(c => c.action === 'offer'),
    active:() => peers.filter(p => !p.closed)
  };
}

const pair = {layout:2, device_ids:['c1','c2']};

for (const config of [{device_id:'c1'}, pair]) {
  test((config.layout || 1) + ' 路卡片仅向明确的 HA 管理员展示同源管理集成入口', () => {
    const target = '/config/integrations/integration/camera_hub';
    const hidden = node => node && (node.hidden || hidden(node.parentElement));
    const check = (s, admin) => {
      const entries = s.card.querySelectorAll('a').filter(a =>
        a.textContent.includes('管理集成') || a.getAttribute('href') === target);
      const links = entries.filter(a => !hidden(a));
      assert.equal(links.length, admin ? 1 : 0);
      if (admin) {
        assert.equal(links[0].textContent.trim(), '管理集成');
        assert.equal(links[0].getAttribute('href'), target);
      }
      for (const a of entries) {
        assert.doesNotMatch(JSON.stringify([a.attrs, a.textContent]), /synthetic-marker|https?:|token=|\?/i);
      }
      assert.equal(s.offers().length, 0);
      assert.equal(s.services.length, 0);
      assert.equal(s.tiles().length, config.layout || 1);
    };
    const initial = setup(config);
    check(initial, true);
    initial.disconnect();
    for (const user of [{is_admin:false}, undefined, {}, {is_admin:'false'}]) {
      const s = setup(config, {user});
      check(s, false);
      s.hass.states['camera.c1'].attributes.friendly_name = 'synthetic-marker';
      s.hass.user = {is_admin:true};
      s.update();s.update();
      check(s, true);
      s.hass.user = user;
      s.update();
      check(s, false);
      s.disconnect();
    }
  });
}

test('云台松开和切换目标时仅停止原设备，重复释放不产生指令',async()=>{
  const s=setup(pair);
  const [first,second]=s.tiles();
  first.click(); await flush();
  const up=s.card.querySelector('[data-direction="up"]');
  up.fire('pointerdown');
  up.fire('pointerup');
  up.fire('pointercancel');
  up.fire('pointerdown');
  second.click();
  up.fire('lostpointercapture');
  await flush();
  assert.deepEqual(s.services.map(x=>[x.device_id,x.direction]),[['c1','up'],['c1','stop'],['c1','up'],['c1','stop']]);
  s.disconnect();
});


test('旧单机配置挂载及 HA 更新只请求一次静态图，选中才建立只收音视频的预览', async () => {
  const s = setup({device_id:'c1'});
  s.update(); s.update();
  await flush();
  assert.equal(s.peers.length,0);
  assert.equal(s.calls.length,0);
  assert.equal(s.role('controls').hidden,true);
  const [tile] = s.tiles();
  const image = tile.querySelector('img');
  assert.equal(image.src,s.hass.states['camera.c1'].attributes.entity_picture);
  assert.equal(image.loads,1);
  s.card.querySelector('[data-direction="up"]').fire('pointerdown');
  s.action('talk').fire('pointerdown');
  s.action('refresh-recordings').click();
  await flush();
  assert.equal(s.mics.length + s.services.length,0);
  tile.click(); s.update();
  await flush();
  assert.deepEqual(s.offers().map(m => m.device_id), ['c1']);
  assert.deepEqual(s.peers[0].transceivers,[['video','recvonly'],['audio','recvonly']]);
  assert.equal(s.peers[0].answer,'synthetic-answer');
  assert.equal('profile' in s.offers()[0],false);
  assert.equal(tile.querySelector('video').muted,true);
  tile.click();
  assert.equal(s.active().length,0);
  assert.ok(s.peers[0].track.stopped);
  assert.equal(s.timers.size,0);
  assert.equal(tile.querySelector('video'),null);
  assert.equal(image.hidden,false);
  assert.equal(s.role('controls').hidden,true);
  s.disconnect();
});

for (const layout of [1,2,4,8]) {
  test(layout + ' 路布局只按用户点击启动预览，切换和取消关闭旧连接',async () => {
    const device_ids = Array.from({length:layout},(_,i)=>'c'+(i+1));
    const s = setup({layout,device_ids});
    const tiles = s.tiles();
    assert.equal(tiles.length,layout);
    assert.equal(s.card.querySelectorAll('img').length,layout);
    assert.equal(s.peers.length,0);
    for (let i=0;i<layout;i++) {
      tiles[i].click();
      await flush();
      assert.equal(s.active().length,1);
      assert.equal(s.offers().at(-1).device_id,device_ids[i]);
      assert.equal(tiles[i].getAttribute('aria-pressed'),'true');
      assert.equal(s.role('algo-type').textContent,'event'+(i+1));
      assert.equal(s.role('controls').hidden,false);
    }
    tiles.at(-1).click();
    assert.equal(s.active().length,0);
    assert.equal(s.offers().length,layout);
    s.disconnect();
  });
}

test('多路同看按需增加画面，切换只改变控制目标并静音旧画面，退出回收其余连接', async () => {
  const s = setup({layout:4,device_ids:['c1','c2','c3','c4']});
  const [one,two] = s.tiles();
  s.action('multi').click();
  assert.equal(s.peers.length,0);
  one.click(); await flush();
  s.action('sound').click();
  assert.equal(one.querySelector('video').muted,false);
  two.click(); await flush();
  assert.equal(one.querySelector('video').muted,true);
  assert.equal(two.querySelector('video').muted,true);
  assert.equal(s.active().length,2);
  one.click(); await flush();
  assert.equal(s.offers().length,2);
  s.action('multi').click();
  assert.equal(s.active().length,1);
  assert.ok(s.peers[1].closed);
  s.disconnect();
  assert.equal(s.timers.size,0);
});

test('共用控制区、开关、按压对讲、统计、全屏、事件与录像均跟随选择', async () => {
  const s = setup(pair);
  const [one,two] = s.tiles();
  one.click(); await flush();
  s.action('talk').fire('pointerdown'); await flush();
  assert.equal(s.calls.at(-1).action,'start');
  two.click(); await flush();
  assert.ok(s.mics[0].stopped);
  assert.deepEqual(s.calls.filter(m=>m.action==='stop').map(m=>m.device_id),['c1']);
  const up = s.card.querySelector('[data-direction="up"]');
  up.fire('pointerdown',{button:2});
  up.fire('pointerdown');
  s.action('refresh-recordings').click();
  s.card.querySelector('[data-control="record_control"]').click();
  assert.deepEqual(s.services.map(c=>[c.name,c.device_id||c.entity_id]),[
    ['ptz','c2'],['play_recordings','c2'],['turn_on','switch.c2']
  ]);
  assert.equal(s.role('algo-type').textContent,'event2');
  assert.match(s.role('alarm-count').textContent,/2/);
  s.action('fullscreen').click();
  assert.ok(two.fullscreen);
  s.action('stats').click(); await flush();
  assert.match(s.role('stats').textContent,/25 fps/);
  s.subscriptions.at(-1).fn({data:{device_id:'c1',recordings:[{name:'stale'}]}});
  assert.equal(s.role('rec-list').children.length,0);
  s.subscriptions.at(-1).fn({data:{device_id:'c2',recordings:[{name:'clip'}]}});
  const item = s.role('rec-list').firstChild;
  item.click(); await flush();
  assert.equal(s.offers().at(-1).recording,'clip');
  assert.equal(s.offers().at(-1).device_id,'c2');
  assert.equal(s.active().length,1);
  one.click(); await flush();
  assert.equal(s.active().length,1);
  assert.equal(s.role('rec-list').children.length,0);
  assert.equal(s.role('replay').children.length,0);
  assert.equal(s.role('stats').textContent,'');
  const count = s.offers().length;
  item.click(); await flush();
  assert.equal(s.offers().length,count);
  s.disconnect();
});

test('隐藏、离开视口、断开与重挂不自动恢复直播或麦克风，不残留订阅和定时器',async () => {
  const s = setup(pair,{hidden:true});
  assert.equal(s.peers.length,0);
  s.hide(false);
  s.action('multi').click();
  for (const tile of s.tiles()) tile.click();
  await flush();
  s.action('talk').fire('pointerdown'); await flush();
  s.hide(true); s.update(); await flush();
  assert.ok(s.mics[0].stopped);
  assert.equal(s.active().length,0);
  assert.equal(s.timers.size,0);
  assert.ok(s.subscriptions.every(x => x.stopped === 1));
  s.hide(false); s.update();
  assert.equal(s.peers.length,2);
  s.tiles()[0].click(); await flush();
  s.intersect(false);
  assert.equal(s.active().length,0);
  s.intersect(true);
  assert.equal(s.peers.length,3);
  s.tiles()[1].click(); await flush();
  s.disconnect(); s.update(); await flush();
  assert.equal(s.active().length,0);
  assert.equal(s.timers.size,0);
  assert.equal(s.document.listeners.visibilitychange.size,0);
  s.reconnect(); await flush();
  assert.equal(s.peers.length,4);
  assert.equal(s.role('controls').hidden,true);
  s.disconnect();
});

test('等待订阅期间多次 HA 更新不会重复订阅，断开后迟到的订阅立即取消',async () => {
  const gate = pending();
  const s = setup({device_id:'c1',features:['record']},{subscribe:gate.promise});
  s.update(); s.update();
  s.disconnect();
  gate.resolve(); await flush();
  assert.equal(s.subscriptions.length,1);
  assert.equal(s.subscriptions[0].stopped,1);
  assert.equal(s.peers.length,0);
});

test('迟到的信令、统计和旧设备录像通知不能恢复已结束的会话',async () => {
  const answer = pending(), stats = pending();
  const s = setup(pair,{answer:answer.promise,stats:stats.promise});
  const [one,two] = s.tiles();
  one.click(); await flush();
  two.click(); await flush();
  answer.resolve('late'); await flush();
  assert.equal(s.peers[0].answer,undefined);
  s.action('stats').click();
  s.card.setConfig({device_id:'c3'});
  stats.resolve(new Map([['v',{type:'inbound-rtp',kind:'video',bytesReceived:1,framesPerSecond:15}]]));
  await flush();
  s.subscriptions[0].fn({data:{device_id:'c2',recordings:[{name:'late'}]}});
  assert.equal(s.role('rec-list').children.length,0);
  assert.equal(s.role('stats').textContent,'');
  assert.equal(s.active().length,0);
  assert.equal(s.peers.length,2);
  s.disconnect();
});

test('静态图不可用时不靠拉流补图，离线停播，禁用实时功能仍可选设备查看事件',async () => {
  const s = setup(pair);
  const [one,two] = s.tiles();
  one.querySelector('img').fire('error');
  s.update();
  assert.equal(one.querySelector('img').loads,1);
  assert.equal(s.peers.length,0);
  two.click(); await flush();
  s.hass.states['camera.c2'].state = 'unavailable';
  s.update();
  assert.equal(s.active().length,0);
  s.card.setConfig({...pair,features:['alarm']});
  assert.equal(s.card.querySelectorAll('img').length,0);
  s.tiles()[0].click(); await flush();
  assert.equal(s.peers.length,1);
  assert.match(s.role('alarm-count').textContent,/1/);
  s.disconnect();
});

test('编辑器可选 1/2/4/8 和不同摄像头，保留原有配置', () => {
  const s = setup({device_id:'c1'});
  const editor = s.card.constructor.getConfigElement();
  editor.hass = s.hass;
  editor.setConfig({device_id:'c1',duration_ms:600});
  const layout = editor.querySelector('[data-field="layout"]');
  assert.deepEqual(layout.children.map(o=>Number(o.value)), [1,2,4,8]);
  layout.value = '2'; layout.fire('change');
  const second = editor.querySelector('[data-field="device-2"]');
  second.value = 'c2'; second.fire('change');
  const cfg = editor.lastEvent.detail.config;
  assert.equal(cfg.duration_ms,600);
  assert.equal(cfg.layout,2);
  assert.deepEqual([...cfg.device_ids],['c1','c2']);
  s.card.setConfig(cfg);
  assert.equal(s.tiles().length,2);
  assert.throws(()=>s.card.setConfig({layout:3,device_ids:['c1','c2']}));
  s.disconnect();
});


test('页面隐藏立即关闭已建立的单路预览，显示时等待人工重选',async () => {
  const s = setup({device_id:'c1'});
  s.tiles()[0]?.click();
  await flush();
  assert.equal(s.active().length,1);
  s.hide(true); await flush();
  assert.equal(s.active().length,0);
  assert.ok(s.peers[0].track.stopped);
  s.hide(false); s.update();
  assert.equal(s.peers.length,1);
  s.disconnect();
});

test('HA 下发支持的码流列表后才允许切换，切换子码流只重建选中一路',async () => {
  const s = setup(pair);
  s.hass.states['camera.c2'].attributes.stream_profiles = ['main','sub'];
  s.update();
  s.action('multi').click();
  s.tiles()[0].click(); await flush();
  const profile = s.action('profile');
  assert.ok(profile.disabled);
  s.tiles()[1].click(); await flush();
  assert.equal(profile.disabled,false);
  profile.value = 'sub'; profile.fire('change'); await flush();
  assert.equal(s.offers().at(-1).profile,'sub');
  assert.equal(s.offers().at(-1).device_id,'c2');
  assert.equal(s.peers.length,3);
  assert.ok(s.peers[1].closed && !s.peers[0].closed);
  s.disconnect();
});

test('八路同看只发八次协商，单独关闭和全部停止同步回收音视频',async () => {
  const s = setup({device_ids:Array.from({length:8},(_,i)=>'c'+(i+1))});
  s.action('multi').click();
  for (const tile of s.tiles()) tile.click();
  s.update(); await flush();
  assert.equal(s.active().length,8);
  s.tiles()[7].click();
  assert.equal(s.active().length,7);
  s.action('stop-all').click(); await flush();
  assert.equal(s.active().length,0);
  assert.ok(s.peers.every(peer => peer.track.stopped));
  assert.equal(s.offers().length,8);
  assert.equal(s.timers.size,0);
  s.disconnect();
});

test('原生设备缺少单帧图时，取消预览后在内存保留缩小的最后一帧',async () => {
  const s = setup({device_id:'c1'});
  const [tile] = s.tiles();
  tile.querySelector('img').fire('error');
  tile.click(); await flush();
  const video = tile.querySelector('video');
  Object.assign(video,{readyState:2,videoWidth:1920,videoHeight:1080});
  const drawn = [];
  tile.querySelector('canvas').getContext = () => ({drawImage(...args){drawn.push(args);}});
  tile.click();
  assert.equal(drawn.length,1);
  assert.equal(drawn[0][0],video);
  assert.ok(drawn[0][3] <= 480);
  assert.equal(tile.querySelector('canvas').hidden,false);
  assert.equal(s.peers.length,1);
  assert.equal(s.active().length,0);
  s.disconnect();
});

test('四格配置三路时不生成空白格，只读授权逐路隐藏写入控件', async () => {
  const s=setup({layout:4,device_ids:['c1','c2','c3']});
  assert.equal(s.role('grid').children.length,3);
  for (const id of ['c1','c2','c3']) s.hass.states['camera.'+id].attributes.granted_features=['live','record','algo','alarm'];
  s.hass.states['switch.analysis']={entity_id:'switch.analysis',state:'off',attributes:{device_id:'c1',camera_hub_kind:'analysis_control'}};
  s.update();
  s.tiles()[0].click();await flush();
  assert.equal(s.offers().length,1);
  assert.equal(s.role('ptz').hidden,true);
  assert.equal(s.role('talk').hidden,true);
  assert.equal(s.role('record').hidden,false);
  assert.equal(s.role('algo-type').textContent,'event1');
  for(const button of s.card.querySelectorAll('[data-control]')){
    assert.equal(button.hidden,true);
    button.click();
  }
  s.action('talk').fire('pointerdown');
  s.card.querySelector('[data-direction="up"]').fire('pointerdown');
  s.action('refresh-recordings').click();await flush();
  assert.deepEqual(s.services.map(c=>c.name),['play_recordings']);
  assert.equal(s.mics.length,0);
  s.disconnect();
});

test('撤销单路授权会清除静态图和过期操作，保留另一路播放及获准告警', async()=>{
  const s=setup(pair);
  s.action('multi').click();
  s.tiles()[0].click();await flush();
  s.tiles()[1].click();await flush();
  const stale=s.card.querySelector('[data-control="record_control"]').onclick;
  s.hass.states['camera.c2'].attributes.granted_features=['alarm'];
  s.update();await flush();
  assert.equal(s.active().length,1);
  assert.equal(s.tiles()[1].querySelector('img').hidden,true);
  s.tiles()[1].click();await flush();
  assert.equal(s.offers().length,2);
  assert.equal(s.role('record').hidden,true);
  assert.equal(s.role('algo').hidden,true);
  assert.equal(s.role('algo-type').textContent,'');
  assert.match(s.role('alarm-count').textContent,/2/);
  stale();
  s.action('refresh-recordings').click();
  assert.equal(s.services.length,0);
  assert.equal(s.action('stop-all').hidden,false);
  s.action('stop-all').click();
  assert.equal(s.active().length,0);
  s.disconnect();
});

test('明确无媒体权限时不申请预览和麦克风，撤销权限时停止已开启媒体', async () => {
  const s = setup(pair);
  s.tiles()[0].click(); await flush();
  s.action('talk').fire('pointerdown'); await flush();
  s.hass.user.is_admin = false;
  s.update();
  assert.ok(s.mics[0].stopped);
  assert.equal(s.active().length,0);
  s.tiles()[1].click();
  s.action('talk').fire('pointerdown'); await flush();
  assert.equal(s.mics.length,1);
  assert.equal(s.peers.length,1);
  assert.equal(s.role('ptz').hidden,true);
  assert.equal(s.role('record').hidden,true);
  assert.equal(s.action('multi').hidden,true);
  s.action('refresh-recordings').click();
  assert.equal(s.services.length,0);
  assert.match(s.role('alarm-count').textContent,/2/);
  s.disconnect();
});

test('回放结束不自动重启预览，按需恢复直播',async () => {
  const s = setup(pair);
  s.tiles()[0].click(); await flush();
  s.subscriptions[0].fn({data:{device_id:'c1',recordings:[{name:'a'}]}});
  s.role('rec-list').firstChild.click(); await flush();
  s.action('close-replay').click(); await flush();
  assert.equal(s.active().length,0);
  assert.equal(s.peers.length,2);
  s.tiles()[0].click(); await flush();
  assert.equal(s.active().length,1);
  s.disconnect();
});


async function standalone({features = ['live'], delay, denied, lazy} = {}) {
  // 复用同样的模拟轨道，加载独立嵌入组件自己的脚本，不注入 HA 的播放器。
  const s = setup({device_id:'c1',features:[]});
  s.disconnect();
  const {ctx,window,document} = s;
  const requests = [];
  Object.assign(window,{document,RTCPeerConnection:ctx.RTCPeerConnection});
  ctx.fetch = async (path,options) => {
    const leaf = path.split('?')[0].split('/').at(-1);
    const category = path.includes('/recordings/') ? 'replay' : leaf;
    requests.push({category,method:options.method,signal:options.signal});
    if (denied && leaf === 'webrtc') return {ok:false,status:403};
    const result = {
      devices:[{id:'c1',name:'一号',protocol:'rtsp'}],
      events:[{device_id:'c2',type:'human',summary:'unrelated'}],
      recordings:[{device_id:'c1',name:'sample.mp4'}]
    };
    if (leaf === 'webrtc' && delay) await delay;
    return {ok:true,status:200,json:async()=>result[leaf] || {},text:async()=>'synthetic-answer'};
  };
  if (lazy) {
    document.head = {appendChild(script) {
      assert.ok(script.src.endsWith('webrtc-player.js'));
      vm.runInContext(fs.readFileSync(path.join(__dirname,'../web/js/webrtc-player.js'),'utf8'),ctx);
      script.onload();
    }};
  }
  for (const js of lazy ? ['embed-core.js'] : ['webrtc-player.js','embed-core.js']) {
    vm.runInContext(fs.readFileSync(path.join(__dirname,'../web/js',js),'utf8'),ctx,{filename:js});
  }
  const root = document.createElement('div');
  const instance = window.CH.embedCore.mount(root,{device:'c1',features});
  await flush();
  assert.equal(root.querySelector('.embed-device-name').textContent,'一号');
  return {...s, requests, root, instance};
}

test('独立嵌入页挂载不预取流，点击后直接协商，隐藏时释放，事件不跨设备',async () => {
  const s = await standalone({features:['live','algo']});
  assert.deepEqual(s.requests.map(r=>r.category),['devices','events']);
  assert.equal(s.root.querySelector('[data-feature="algo"]').querySelector('[data-embed-badge]').textContent,'0 条');
  const toggle = s.root.querySelector('[data-embed-preview]');
  toggle.click(); await flush();
  assert.equal(s.requests.at(-1).category,'webrtc');
  assert.equal(s.requests.at(-1).method,'POST');
  assert.equal(s.peers[0].answer,'synthetic-answer');
  s.hide(true); s.hide(false);
  assert.ok(s.peers[0].track.stopped);
  assert.equal(s.timers.size,0);
  assert.equal(s.peers.length,1);
  toggle.click(); await flush();
  toggle.click();
  assert.equal(s.peers.length,2);
  assert.equal(s.active().length,0);
  s.instance.dispose();
});

test('独立嵌入组件在协商中卸载会中断请求，晚到应答不再设置媒体',async () => {
  const gate = pending();
  const s = await standalone({delay:gate.promise});
  s.root.querySelector('[data-embed-preview]').click(); await flush();
  s.instance.dispose();
  assert.ok(s.requests.at(-1).signal.aborted);
  gate.resolve(); await flush();
  assert.equal(s.peers[0].answer,undefined);
  assert.equal(s.timers.size,0);
  assert.equal(s.active().length,0);
});

test('独立组件点击录像经同一播放器回放，停止实时预览，不打开返回地址',async () => {
  const s = await standalone({features:['live','record']});
  s.root.querySelector('[data-embed-preview]').click(); await flush();
  s.root.querySelector('[data-rec-index]').click(); await flush();
  assert.deepEqual(s.requests.filter(r=>r.method==='POST').map(r=>r.category),['webrtc','replay']);
  assert.equal(s.active().length,1);
  assert.ok(s.peers[0].closed);
  assert.ok(s.root.querySelector('[data-feature="record"]').querySelector('video').controls);
  s.instance.dispose();
  assert.equal(s.timers.size,0);
  assert.equal(s.active().length,0);
});

test('独立组件按需加载共享播放器，预览被拒后移除该功能并释放连接',async () => {
  const s = await standalone({lazy:true,denied:true});
  assert.equal(s.window.CH.WebRTCPlayer,undefined);
  s.root.querySelector('[data-embed-preview]').click(); await flush();
  assert.equal(s.root.querySelector('[data-feature="live"]'),null);
  assert.equal(s.active().length,0);
  assert.equal(s.timers.size,0);
  assert.equal(s.window.CH.api,undefined);
  s.instance.dispose();
});

test('独立组件在未按压时失焦不发送云台动作，按压时隐藏或卸载则释放',async () => {
  const s = await standalone({features:['ptz','talk']});
  const actions = () => s.requests.filter(r=>r.method==='POST').map(r=>r.category);
  s.window.fire('blur');
  assert.deepEqual(actions(),[]);
  s.root.querySelector('[data-dir="up"]').fire('pointerdown');
  s.hide(true); s.hide(false);
  assert.deepEqual(actions(),['ptz','ptz']);
  s.root.querySelector('[data-embed-ptt]').fire('pointerdown');
  await flush();
  s.instance.dispose(); await flush();
  assert.deepEqual(actions(),['ptz','ptz','talk','talk']);
  assert.equal(s.timers.size,0);
});

test('预览协商失败不会把失败画面计为实时，重新选择才再申请连接',async () => {
  const s = setup({device_id:'c1'});
  s.hass.callWS = async () => { throw new Error('拒绝'); };
  s.tiles()[0].click(); await flush();
  assert.equal(s.active().length,0);
  assert.doesNotMatch(s.role('status').textContent,/实时/);
  assert.match(s.tiles()[0].querySelector('span[data-role="caption"]').textContent,/失败/);
  s.update();
  assert.equal(s.peers.length,1);
  s.disconnect();
});

test('切换 HA 连接后，迟到的对讲启动确认只在原连接上停止',async () => {
  const s = setup({device_id:'c1'});
  const gate = pending(), other = [];
  s.hass.callWS = async msg => {
    s.calls.push(msg);
    return msg.action === 'start' ? gate.promise : 'synthetic-answer';
  };
  s.tiles()[0].click(); await flush();
  s.action('talk').fire('pointerdown'); await flush();
  s.card.hass = {...s.hass,connection:{},callWS:async msg => other.push(msg)};
  gate.resolve(); await flush();
  assert.ok(s.mics[0].stopped);
  assert.equal(s.active().length,0);
  assert.equal(other.length,0);
  assert.equal(s.calls.at(-1).action,'stop');
  s.disconnect();
});

test('两个独立嵌入组件切换时回收前一个，旧组件卸载不能终止新播放',async () => {
  const s = await standalone({lazy:true});
  s.root.querySelector('[data-embed-preview]').click(); await flush();
  const root2 = s.document.createElement('div');
  const second = s.window.CH.embedCore.mount(root2,{device:'c2',features:['live']});
  await flush();
  root2.querySelector('[data-embed-preview]').click(); await flush();
  assert.ok(s.peers[0].closed);
  s.instance.dispose();
  assert.equal(s.active().length,1);
  assert.equal(s.peers[1].answer,'synthetic-answer');
  second.dispose();
  assert.equal(s.active().length,0);
  assert.equal(s.timers.size,0);
});

test('独立 Web Component 在换设备和断开 DOM 时销毁旧实例，不自动重开',async () => {
  const s = await standalone({lazy:true});
  s.instance.dispose();
  s.window.HTMLElement = class extends Element {
    attachShadow() { return this.shadowRoot = new Element(); }
  };
  vm.runInContext(fs.readFileSync(path.join(__dirname,'../web/camera-hub-card.js'),'utf8'),s.ctx);
  const wc = new s.window.CameraHubCard();
  wc.setAttribute('device','c1');
  wc.setAttribute('features','live');
  wc.connectedCallback(); await flush();
  assert.equal(s.peers.length,0);
  wc.shadowRoot.querySelector('[data-embed-preview]').click(); await flush();
  assert.equal(s.active().length,1);
  wc.setAttribute('device','c2');
  wc.attributeChangedCallback('device','c1','c2'); await flush();
  assert.ok(s.peers[0].track.stopped);
  assert.equal(s.peers.length,1);
  wc.shadowRoot.querySelector('[data-embed-preview]').click(); await flush();
  assert.equal(s.active().length,1);
  wc.isConnected = false;
  wc.disconnectedCallback();
  assert.equal(s.active().length,0);
  assert.equal(s.timers.size,0);
});
