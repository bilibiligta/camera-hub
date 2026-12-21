// node --test qa/devices.test.cjs，不连接摄像头、小米云或真实后端。
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');
const { setImmediate: flush } = require('node:timers/promises');

// 表单测试只实现页面使用的元素和选择器。让实际 UI 脚本负责构造 DOM、绑定事件及提交。
class Element {
  constructor(tag, attrs = {}) {
    this.tag = tag;
    this.attrs = attrs;
    this.value = attrs.value || '';
    this.checked = 'checked' in attrs;
    this.disabled = 'disabled' in attrs;
    this.handlers = {};
    this.children = [];
    this.textContent = '';
    this.style = {};
  }
  setAttribute(key, value) { this.attrs[key] = value; }
  getAttribute(key) { return this.attrs[key]; }
  get lastElementChild() { return this.children.at(-1); }
  get isConnected() { return this.tag === 'document' || !!this.parent?.isConnected; }
  appendChild(el) { this.children.push(el); el.parent = this; }
  remove() {
    this.parent.children = this.parent.children.filter(c => c !== this);
    this.parent = null;
  }
  focus() { this.focused = true; }
  addEventListener(name, fn) { (this.handlers[name] ??= new Set()).add(fn); }
  removeEventListener(name, fn) { this.handlers[name]?.delete(fn); }
  dispatch(name, props = {}) {
    const event = { target: this, preventDefault() { this.defaultPrevented = true; }, ...props };
    for (const fn of this.handlers[name] || []) fn(event);
    return event;
  }
  click() { if (!this.disabled) this.dispatch('click'); }
  change(value) { this.value = value; this.dispatch('change'); }
  get innerHTML() { return this.html; }
  set innerHTML(html) {
    for (const child of this.children) child.parent = null;
    this.children = [];
    this.html = html;
    const stack = [this];
    for (const [, close, tag, attributes] of html.matchAll(/<(\/?)([a-z0-9]+)\b([^>]*)>/g)) {
      if (close) { assert.equal(stack.pop().tag, tag); continue; }
      const attrs = Object.fromEntries([...attributes.matchAll(/([\w-]+)(?:="([^"]*)")?/g)]
        .map(([, key, value]) => [key, value ?? '']));
      const child = new Element(tag, attrs);
      const parent = stack.at(-1);
      if (tag === 'option' && (!parent.children.length || 'selected' in attrs)) parent.value = child.value;
      parent.appendChild(child);
      if (!['input', 'img', 'br'].includes(tag)) stack.push(child);
    }
    assert.equal(stack.length, 1);
  }
  matches(selector) {
    if (selector.startsWith('#')) return this.attrs.id === selector.slice(1);
    if (selector.startsWith('input:not')) return this.tag === 'input' && !this.disabled;
    const match = selector.match(/^(\w+)?(?:\[([\w-]+)(?:="([^"]*)")?\])?(:checked)?$/);
    if (!match) throw Error('Unexpected selector ' + selector);
    const [,tag,attr,value,checked] = match;
    return (!tag || tag === this.tag) && (!attr || attr in this.attrs)
      && (value === undefined || value === this.attrs[attr]) && (!checked || this.checked);
  }
  closest(selector) { return this.matches(selector) ? this : this.parent?.closest(selector); }
  querySelectorAll(selector) {
    const [head, rest] = selector.split(' ');
    if (rest) return this.querySelectorAll(head).flatMap(el => el.querySelectorAll(rest));
    return this.children.flatMap(el => [...(el.matches(head) ? [el] : []), ...el.querySelectorAll(head)]);
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] || null; }
}

const scripts = ['store.js', 'ui.js', 'views/devices.js', 'app.js'].map(file =>
  new vm.Script(fs.readFileSync(path.join(__dirname, '../web/js', file), 'utf8'), { filename: file }));
const stream = 'xiaomi://example:de@camera.invalid?did=synthetic&model=sample';
const discovery = [{ stream_url: stream, name: '模拟设备', model: 'sample' }];

function page(protocol, overrides = {}, device = {}) {
  const doc = new Element('document');
  doc.readyState = 'loading';
  doc.createElement = tag => new Element(tag);
  doc.getElementById = id => doc.querySelector('#' + id);
  doc.innerHTML = '<div id="main"></div><div id="modal-root"></div><div id="toast-root"></div>';
  const root = doc.getElementById('modal-root');
  const saved = [];
  const logins = [];
  let view, route;
  const CH = {
    icon: () => '',
    router: {
      register(_, v) { view = v; },
      currentView() { return route || 'devices'; },
      render() { doc.getElementById('main').innerHTML = view.render(); view.mount(); },
      go(name) { route = name; }
    },
    auth: { isAdmin: () => true, requireAdmin: () => true },
    WebRTCPlayer: { isAudioEnabled: () => false },
    api: {
      isDemo: () => false, getToken: () => 'session-a', loadDevices: async () => [],
      createDevice: async config => { saved.push(['create', structuredClone(config)]); return {ok: true}; },
      updateDevice: async (id, config) => { saved.push(['update', id, structuredClone(config)]); return {ok: true}; },
      xiaomiLogin: async config => { logins.push(structuredClone(config)); return {ok: true}; },
      xiaomiDevices: async () => discovery,
      ...overrides
    }
  };
  const context = vm.createContext({ document: doc, window: {CH}, URL, AbortController,
    setTimeout(fn, ms) { if (!ms) fn(); } });
  for (const script of scripts) script.runInContext(context);
  CH.store.state.devices = protocol ? [CH.normalizeDevice({id:'original', name:'原设备', protocol, enabled:false,
    capabilities:{audio:true, ptz:false, talk:false, record:true, events:true}, transcode_h264:false, ...device})] : [];
  CH.router.render();
  doc.querySelector(protocol ? '[data-edit]' : '#device-add').click();
  const form = root.lastElementChild;
  const find = selector => root.lastElementChild.querySelector(selector);
  function wizard() {
    if (!protocol) form.querySelector('#dev-protocol').change('xiaomi');
    form.querySelector('#xiaomi-login-btn').click();
    find('#xm-account').value = 'fixture';
    find('#xm-password').value = ' test value ';
    return root.lastElementChild;
  }
  return {doc, root, saved, logins, form, find, wizard, CH,
    confirm() {find('[data-modal-ok]').click();},
    cancel() {find('[data-modal-cancel]').click();},
    route() {return route;}
  };
}

test('登录、图形验证码、短信验证和选设备全程保留原表单，二次验证不重发账号密码', async () => {
  const requests = [];
  const answers = [{ok:false, status:401, detail:{captcha:'QUJD'}},
    {ok:false, status:401, detail:{verify_phone:true}}, {ok:true}];
  let region;
  const p = page(null, {
    xiaomiLogin: async payload => {requests.push(structuredClone(payload)); return answers.shift();},
    xiaomiDevices: async value => {region=value; return discovery;}
  });
  const child = p.wizard();
  assert.equal(p.root.children.length, 2);
  assert.equal(p.form.inert, true);
  assert.notEqual(child.querySelector('h2').attrs.id, p.form.querySelector('h2').attrs.id);
  p.find('#xm-region').value = 'de';
  const secret = p.find('#xm-password');
  p.confirm();
  p.confirm();
  assert.equal(secret.value, '');
  await flush();
  p.find('#xm-captcha').value = 'ab';
  p.confirm();
  await flush();
  p.find('#xm-verify').value = 'verification';
  p.confirm();
  await flush();
  assert.deepEqual(requests, [
    {account:'fixture',password:' test value ',region:'de'},
    {captcha:'ab',region:'de'}, {verify:'verification',region:'de'}
  ]);
  assert.equal(region,'de');
  assert.equal(p.root.lastElementChild,child);
  p.confirm();
  await flush();
  assert.match(p.find('[data-xm-error]').textContent,/请选择|请先选择/);
  p.find('[name="xm-device"]').checked=true;
  p.confirm();
  await flush();
  assert.equal(p.root.children.length,1);
  assert.equal(p.root.lastElementChild,p.form);
  assert.equal(p.form.inert,false);
  assert.equal(p.find('#dev-name').value,'模拟设备');
  assert.equal(p.find('#dev-xiaomi_device_id').value,stream);
  assert.equal(p.find('#dev-xiaomi_model').value,'sample');
  assert.equal(p.saved.length,0);
  p.confirm();
  await flush();
  assert.equal(p.root.children.length,0);
  const [[kind, config]]=p.saved;
  assert.equal(kind,'create');
  assert.equal(config.transcode_h264,true);
  assert.equal(config.xiaomi_device_id,stream);
  assert.equal('password' in config,false);
  assert.equal('account' in config,false);
  assert.equal('region' in config,false);
});

test('小米编辑向导只改地址和型号，保留设备 ID、名称、开关、能力和转码', async () => {
  const p = page('xiaomi');
  p.find('#dev-name').value='保留名称';
  p.wizard();
  p.confirm();
  await flush();
  p.find('[name="xm-device"]').checked=true;
  p.confirm();
  await flush();
  p.confirm();
  await flush();
  assert.deepEqual(p.saved,[['update','original',{
    id:'original',name:'保留名称',protocol:'xiaomi',enabled:false,
    capabilities:{audio:true,ptz:false,talk:false,record:true,events:true},
    transcode_h264:false,xiaomi_device_id:stream,xiaomi_model:'sample'
  }]]);
});

for (const phase of ['login','list']) {
  test('取消 ' + phase + ' 只关最上层，终止请求并忽略迟到响应', async () => {
    let resolve;
    const pending = new Promise(done => { resolve = done; });
    let signal;
    let lists = 0;
    const p=page('xiaomi',{
      xiaomiLogin: async (_,s) => { signal=s; return phase==='login' ? pending : {ok:true}; },
      xiaomiDevices: async (_,s) => { signal=s; lists++; return pending; }
    });
    p.find('#dev-xiaomi_device_id').value='manual';
    p.wizard();
    p.confirm();
    await flush();
    if (phase==='login') p.doc.dispatch('keydown',{key:'Escape'});
    else p.cancel();
    assert.equal(signal.aborted,true);
    assert.equal(p.root.lastElementChild,p.form);
    assert.equal(p.form.inert,false);
    assert.equal(p.find('#xiaomi-login-btn').disabled,false);
    resolve(phase==='login'?{ok:true}:discovery);
    await flush();
    assert.equal(p.root.children.length,1);
    assert.equal(p.find('#dev-xiaomi_device_id').value,'manual');
    assert.equal(lists,phase==='login'?0:1);
    assert.equal(p.saved.length,0);
    p.cancel();
    assert.equal(p.root.children.length,0);
    assert.equal(p.doc.handlers.keydown.size,0);
  });
}

test('设备发现失败或为空可以重试，仅接收小米地址，不透传上游错误', async () => {
  let calls=0;
  const p=page('xiaomi',{xiaomiDevices:async()=>{
    if (!calls++) throw Error('private-error');
    if(calls===2) return [];
    return [{name:'wrong',stream_url:'http://invalid.example'}, ...discovery];
  }});
  p.wizard();
  p.confirm();
  await flush();
  assert.doesNotMatch(p.find('[data-xm-panel]').innerHTML,/private-error/);
  p.confirm();
  await flush();
  assert.match(p.find('[data-xm-panel]').innerHTML,/未找到/);
  p.confirm();
  await flush();
  assert.equal(p.logins.length,1);
  assert.equal(p.root.lastElementChild.querySelectorAll('[name="xm-device"]').length,1);
  p.cancel();
  assert.equal(p.find('#dev-xiaomi_device_id').value,'');
  assert.equal(p.saved.length,0);
});

for (const protocol of ['rtsp','onvif','xiaomi','xm','gb28181']) {
  test(protocol+' 修改名称时空接入字段不覆盖原配置',async()=>{
    const p=page(protocol);
    p.find('#dev-name').value='变更名称';
    assert.equal(p.find('#dev-protocol').disabled,true);
    assert.equal(p.form.querySelector('[data-protocol-fields]').querySelectorAll('input[required]').length,0);
    p.confirm();
    await flush();
    assert.deepEqual(p.saved,[['update','original',{
      id:'original',name:'变更名称',protocol,enabled:false,
      ...(protocol === 'onvif' ? {onvif_low_preview:false} : {}),
      capabilities:{audio:true,ptz:false,talk:false,record:true,events:true},
      transcode_h264:false
    }]]);
  });
}

test('切换协议丢弃上个协议的字段，XM 通道允许零并拒绝超出范围的数值',async()=>{
  const p=page();
  p.find('#dev-name').value='设备';
  p.find('#dev-password').value='discard';
  p.find('#dev-protocol').change('xm');
  assert.equal(p.find('#dev-password').value,'');
  p.confirm();
  assert.match(p.find('[data-device-error]').textContent,/RTSP/);
  p.find('#dev-rtsp_url').value='rtsp://camera.invalid/main';
  p.find('#dev-password').value=' spacing ';
  p.find('#dev-xm_channel').value='256';
  p.confirm();
  assert.match(p.find('[data-device-error]').textContent,/255/);
  assert.equal(p.saved.length,0);
  p.find('#dev-xm_channel').value='0';
  p.confirm();
  p.confirm();
  await flush();
  assert.equal(p.saved.length,1);
  assert.equal(p.saved[0][1].xm_channel,0);
  assert.equal(p.saved[0][1].password,' spacing ');
  assert.equal(p.saved[0][1].protocol,'xm');
});

test('弹窗错误给出脱敏提示，重复提交受阻，失败后仍可重试',async()=>{
  const p=page();
  let count=0;
  p.CH.ui.openModal({onConfirm: async () => {
    count++;
    if(count===1) throw Error('private-error');
  }});
  p.confirm();
  p.confirm();
  await flush();
  const toast=p.doc.getElementById('toast-root').lastElementChild;
  assert.equal(toast.attrs.role,'alert');
  assert.doesNotMatch(toast.innerHTML,/private-error/);
  assert.equal(count,1);
  assert.equal(p.find('[data-modal-ok]').disabled,false);
  p.confirm();
  await flush();
  assert.equal(p.root.lastElementChild,p.form);
  assert.equal(count,2);
});

test('设备卡实时预览先选中当前设备，再跳转到预览页',()=>{
  const p=page('onvif');
  p.cancel();
  const link=p.doc.querySelector('a[data-preview]');
  const event=p.doc.dispatch('click',{target:link});
  assert.equal(event.defaultPrevented,true);
  assert.equal(p.CH.store.state.selectedDeviceId,'original');
  assert.equal(p.route(),'preview');
});

test('五类协议均能设置兼容预览，仅新建小米设备默认勾选', async () => {
  const p = page();
  for (const protocol of ['rtsp', 'xiaomi', 'onvif', 'xm', 'gb28181']) {
    p.find('#dev-protocol').change(protocol);
    assert.equal(p.find('[name="transcode_h264"]').checked, protocol === 'xiaomi');
    const edit = page(protocol);
    edit.find('[name="transcode_h264"]').checked = true;
    edit.confirm();
    await flush();
    assert.equal(edit.saved[0][2].transcode_h264, true);
  }
});

test('通过实际 REST 客户端取消设备发现，401 验证不会使平台会话退出', async () => {
  const p = page('xiaomi');
  let requests = 0, aborted = false, expired = false;
  p.CH.auth.handleUnauthorized = () => { expired = true; };
  const fetch = async (url, options) => {
    requests++;
    if (requests === 1) return {status:401, ok:false, text: async () => JSON.stringify({verify:true})};
    if (requests === 2) return {status:200, ok:true, json: async () => ({status:'ok'})};
    assert.equal(url,'/api/v1/xiaomi/devices?region=sg');
    return new Promise((resolve, reject) => {
      options.signal.addEventListener('abort', () => {
        aborted = true;
        reject(Object.assign(new Error('cancel'), {name:'AbortError'}));
      });
    });
  };
  const source = fs.readFileSync(path.join(__dirname,'../web/js/api.js'),'utf8');
  vm.runInNewContext(source, { window:{CH:p.CH}, fetch, AbortController, setTimeout, clearTimeout });
  p.wizard();
  p.find('#xm-region').value = 'sg';
  p.confirm();
  await flush();
  p.find('#xm-verify').value = 'sample';
  p.confirm();
  await flush();
  p.cancel();
  await flush();
  assert.equal(requests,3);
  assert.equal(aborted,true);
  assert.equal(expired,false);
  assert.equal(p.root.lastElementChild,p.form);
});

test('新建设备仅提交所选协议的字段，并保留用户设置的转码选项', async () => {
  const cases = {
    rtsp: {rtsp_url:'rtsp://camera.invalid/main',sub_stream_url:'rtsp://camera.invalid/sub'},
    onvif: {onvif_endpoint:'http://camera.invalid/onvif/device_service',onvif_profile:'main'},
    xm: {rtsp_url:'rtsp://camera.invalid/main',xm_endpoint:'camera.invalid:34567',xm_channel:7},
    gb28181: {gb28181_device_id:'synthetic-device',gb28181_channel:'synthetic-channel'},
    xiaomi: {xiaomi_device_id:stream,xiaomi_model:'sample'}
  };
  for (const [protocol, fields] of Object.entries(cases)) {
    const p = page();
    p.find('#dev-name').value = '模拟设备';
    p.find('#dev-protocol').change(protocol);
    for (const [key, value] of Object.entries(fields)) p.find('#dev-'+key).value = String(value);
    p.find('[name="transcode_h264"]').checked = protocol !== 'xiaomi';
    p.confirm();
    await flush();
    const [[kind,config]] = p.saved;
    assert.equal(kind,'create');
    const {capabilities, ...submitted} = config;
    assert.equal(capabilities.audio,true);
    assert.equal(capabilities.record,true);
    assert.deepEqual(submitted,{name:'模拟设备',enabled:true,protocol,transcode_h264:protocol!=='xiaomi',
      ...(protocol === 'onvif' ? {talk_protocol:'rtsp', onvif_low_preview:false} : {}), ...fields});
  }
});

test('ONVIF 低清预览可独立启用或关闭，保留原始 Profile 和转码设置', async () => {
  const p = page(null, {loadDevices: async () => [{id:'sample', ...p.saved[0][1]}]});
  const field = '[name="onvif_low_preview"]';
  assert.equal(p.find(field), null);
  p.find('#dev-protocol').change('onvif');
  assert.equal(p.find(field).checked, false);
  assert.equal(p.find(field).attrs['aria-describedby'], p.find('#dev-low-preview-help').attrs.id);
  p.find(field).checked = true;
  p.find('#dev-protocol').change('xm');
  assert.equal(p.find(field), null);
  p.find('#dev-protocol').change('onvif');
  assert.equal(p.find(field).checked, false);
  p.find('#dev-name').value = '测试';
  p.find('#dev-onvif_endpoint').value = 'http://camera.invalid';
  p.find('#dev-onvif_profile').value = 'main';
  p.find(field).checked = true;
  p.find('[name="transcode_h264"]').checked = true;
  p.confirm();
  await flush();
  assert.equal(p.saved[0][1].onvif_low_preview, true);
  assert.equal(p.saved[0][1].onvif_profile, 'main');
  assert.equal(p.CH.store.state.devices[0].ONVIFLowPreview, true);
  p.doc.querySelector('[data-edit]').click();
  assert.equal(p.find(field).checked, true);
  assert.equal(p.find('#dev-onvif_profile').value, '');
  p.find(field).checked = false;
  p.confirm();
  await flush();
  assert.equal(p.saved[1][2].onvif_low_preview, false);
  assert.equal(p.saved[1][2].transcode_h264, true);
  assert.equal('onvif_profile' in p.saved[1][2], false);
  assert.equal(p.CH.normalizeDevice({Protocol:'onvif',ONVIFLowPreview:true}).ONVIFLowPreview, true);
  assert.equal(p.CH.normalizeDevice({Protocol:'rtsp',ONVIFLowPreview:true}).ONVIFLowPreview, false);
});

function setTalk(p, enabled) {
  const toggle = p.find('[name="cap-Talk"]');
  toggle.checked = enabled;
  toggle.dispatch('change');
}

for (const protocol of ['rtsp', 'onvif']) {
  test(protocol + ' 新建可选择 MULTITRANS，刷新卡片与编辑表单保留回传方式', async () => {
    const p = page(null, { loadDevices: async () => {
      const {name, capabilities, talk_protocol} = p.saved[0][1];
      return [{id:'new', name, protocol, capabilities, talk_protocol}];
    }});
    p.find('#dev-name').value = '模拟设备';
    if (protocol === 'onvif') {
      p.find('#dev-protocol').change(protocol);
      p.find('#dev-onvif_endpoint').value = 'http://camera.invalid/onvif/device_service';
    } else p.find('#dev-rtsp_url').value = 'rtsp://camera.invalid/main';
    const way = p.find('#dev-talk_protocol');
    assert.equal(way.value, 'rtsp');
    assert.equal(way.disabled, protocol === 'rtsp');
    const help = p.find('#dev-talk-help');
    assert.equal(way.attrs['aria-describedby'], help.attrs.id);
    assert.match(p.find('[data-talk-fields]').innerHTML || p.form.innerHTML, /私网地址.*RTSP 端口.*本地账号/);
    setTalk(p, true);
    assert.equal(way.disabled, false);
    way.change('multitrans');
    setTalk(p, false);
    assert.equal(way.disabled, true);
    setTalk(p, true);
    assert.equal(way.value, 'multitrans');
    p.confirm();
    await flush();
    assert.equal(p.saved[0][1].talk_protocol, 'multitrans');
    assert.equal(p.saved[0][1].capabilities.talk, true);
    assert.equal(p.CH.store.state.selectedDeviceId, 'new');
    assert.match(p.doc.getElementById('main').innerHTML, /<dt>对讲方式<\/dt><dd>MULTITRANS<\/dd>/);
    p.doc.querySelector('[data-edit]').click();
    assert.equal(p.find('#dev-talk_protocol').value, 'multitrans');
    assert.equal(p.find('#dev-talk_protocol').disabled, false);
  });

  test(protocol + ' 已停用设备可改回标准 RTSP 对讲，设备状态与其他设置不变', async () => {
    const device = {capabilities:{talk:true, audio:true}, talk_protocol:'multitrans', transcode_h264:true};
    const p = page(protocol, {loadDevices: async () => [{id:'original', ...p.saved[0][2]}]}, device);
    assert.equal(p.find('#dev-talk_protocol').value, 'multitrans');
    assert.equal(p.find('[name="enabled"]').checked, false);
    p.find('#dev-talk_protocol').change('rtsp');
    p.confirm();
    await flush();
    assert.deepEqual(p.saved, [['update', 'original', {
      id:'original', name:'原设备', protocol, enabled:false, transcode_h264:true,
      capabilities:{audio:true, talk:true, ptz:false, record:false, events:false}, talk_protocol:'rtsp',
      ...(protocol === 'onvif' ? {onvif_low_preview:false} : {})
    }]]);
    assert.match(p.doc.getElementById('main').innerHTML, /标准 RTSP 回传/);
    assert.equal(p.CH.store.state.devices[0].TalkProtocol, 'rtsp');
  });

  test(protocol + ' 关闭对讲时忽略方式字段，重新开启可用原选择', async () => {
    const device = {capabilities:{talk:true}, talk_protocol:'multitrans', enabled:true};
    const p = page(protocol, {loadDevices: async () => [{...device, ...p.saved[0][2]}]}, device);
    setTalk(p, false);
    p.confirm();
    await flush();
    assert.equal('talk_protocol' in p.saved[0][2], false);
    assert.equal(p.saved[0][2].capabilities.talk, false);
    assert.match(p.doc.getElementById('main').innerHTML, /<dt>对讲方式<\/dt><dd>未启用<\/dd>/);
    p.doc.querySelector('[data-edit]').click();
    assert.equal(p.find('#dev-talk_protocol').disabled, true);
    setTalk(p, true);
    assert.equal(p.find('#dev-talk_protocol').value, 'multitrans');
  });
}

test('切换接入协议后不沿用上个设备的对讲方式，非 RTSP 和 ONVIF 设备不携带该字段', async () => {
  for (const protocol of ['gb28181','xiaomi','xm']) {
    const p = page();
    setTalk(p, true);
    p.find('#dev-talk_protocol').change('multitrans');
    p.find('#dev-protocol').change(protocol);
    assert.equal(p.find('#dev-talk_protocol'), null);
    p.find('#dev-protocol').change('onvif');
    assert.equal(p.find('#dev-talk_protocol').value, 'rtsp');
    assert.equal(p.find('#dev-talk_protocol').disabled, false);
    p.find('#dev-talk_protocol').change('multitrans');
    p.find('#dev-protocol').change('rtsp');
    assert.equal(p.find('#dev-talk_protocol').value, 'rtsp');
    assert.equal(p.find('#dev-talk_protocol').disabled, true);
    const edit = page(protocol, {}, {capabilities:{talk:true}, talk_protocol:'multitrans'});
    assert.equal(edit.CH.store.state.devices[0].TalkProtocol,'');
    assert.equal(edit.find('#dev-talk_protocol'),null);
    assert.doesNotMatch(edit.doc.getElementById('main').innerHTML, /对讲方式/);
    edit.confirm();
    await flush();
    assert.equal('talk_protocol' in edit.saved[0][2], false);
  }
});

test('对讲方式只接受白名单，MULTITRANS 校验失败保留表单且不展示上游错误', async () => {
  let calls = 0;
  const p = page('rtsp', { updateDevice: async () => {
    calls++;
    return {ok:false, status:400, error:'private-error'};
  }}, {capabilities:{talk:true}});
  assert.equal(p.find('#dev-talk_protocol').value, 'rtsp');
  p.find('#dev-talk_protocol').change('other');
  p.confirm();
  assert.match(p.find('[data-device-error]').textContent, /对讲方式/);
  assert.equal(calls, 0);
  p.find('#dev-talk_protocol').change('multitrans');
  p.confirm();
  await flush();
  assert.equal(calls, 1);
  assert.match(p.find('[data-device-error]').textContent, /本地账号.*私网 RTSP.*端口/);
  assert.doesNotMatch(p.find('[data-device-error]').textContent, /private-error/);
  assert.equal(p.find('[data-modal-ok]').disabled, false);
});

test('换账号后不提交旧表单，也不应用上个账号迟到的设备更新与列表', async () => {
  for (const stage of ['form', 'save', 'list']) {
    let token = 'session-a', writes = 0, reads = 0, finish;
    const pending = new Promise(resolve => { finish = resolve; });
    const p = page('onvif', {
      getToken: () => token,
      updateDevice: async () => { writes++; if (stage === 'save') await pending; return {ok:true}; },
      loadDevices: async () => { reads++; await pending; return [{id:'old'}]; }
    });
    if (stage === 'form') token = 'session-b';
    p.confirm();
    await flush();
    token = 'session-b';
    p.CH.store.state.devices = [{ID:'current'}];
    finish();
    await flush();
    assert.equal(p.CH.store.state.devices[0].ID, 'current');
    assert.equal(writes, stage === 'form' ? 0 : 1);
    assert.equal(reads, stage === 'list' ? 1 : 0);
    assert.equal(p.root.children.length, 0);
  }
});

test('设备列表刷新期间切换到预览，只更新数据，不重绘播放器', async () => {
  let finish;
  const pending = new Promise(resolve => { finish = resolve; });
  const p = page('rtsp', {loadDevices: () => pending});
  p.confirm();
  await flush();
  p.CH.router.go('preview');
  const main = p.doc.getElementById('main');
  main.innerHTML = '<video></video>';
  finish([{ID:'original', Protocol:'rtsp', TalkProtocol:'multitrans', Capabilities:{Talk:true}}]);
  await flush();
  assert.equal(main.innerHTML,'<video></video>');
  assert.equal(p.CH.store.state.devices[0].TalkProtocol,'multitrans');
});

test('ONVIF 模板支持先选厂商或先输入地址，保留自定义路径及 IPv6 端口', () => {
  const p = page(null);
  p.find('#dev-protocol').change('onvif');
  const template = p.find('#dev-onvif-template');
  const endpoint = p.find('#dev-onvif_endpoint');
  template.change('mercury');
  endpoint.change('192.0.2.10:2020');
  assert.equal(endpoint.value, 'http://192.0.2.10:2020/onvif/device_service');
  template.change('generic');
  endpoint.change('https://[2001:db8::1]:8443');
  assert.equal(endpoint.value, 'https://[2001:db8::1]:8443');
  template.change('hikvision');
  assert.equal(endpoint.value, 'https://[2001:db8::1]:8443/onvif/device_service');
  for (const address of ['http://camera.invalid/vendor/service', 'http://camera.invalid/?ch=2', 'rtsp://camera.invalid/']) {
    endpoint.change(address);
    template.change('dahua');
    assert.equal(endpoint.value, address);
  }
});
