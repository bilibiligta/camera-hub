const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
test('HA config flow manifest parses directly as UTF-8 without BOM', () => {
  const manifest = JSON.parse(fs.readFileSync(path.join(__dirname, '../custom_components/camera_hub/manifest.json'), 'utf8'));
  assert.equal(manifest.domain, 'camera_hub');
  assert.equal(manifest.config_flow, true);
});
const turn = require('node:timers/promises').setImmediate;
test('HA card sends actual microphone frames and stops on release without changing playback', async () => {
  let Card, processor, stopped = false;
  const sent = [];
  const track = {stop(){stopped=true;}};
  const listeners = {addEventListener(){},removeEventListener(){}};
  const context = {
    window:listeners,document:listeners, HTMLElement:class{}, crypto:require('node:crypto').webcrypto,
    customElements:{get(){},define(_,cls){Card=cls;}},
    AbortController,URL,Blob,btoa,setTimeout,clearTimeout,isSecureContext:true,
    navigator:{mediaDevices:{getUserMedia:async()=>({getTracks:()=>[track],getAudioTracks:()=>[track]})}},
    AudioContext:class {
      audioWorklet={addModule:async url=>assert.match(url,/^blob:/)};
      async resume(){} async close(){}
      createGain(){return {gain:{},connect(){}};}
      createMediaStreamSource(){return {connect:g=>g};}
    },
    AudioWorkletNode:class {constructor(){processor=this;} port={};disconnect(){}}
  };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname,'../custom_components/camera_hub/www/camera-hub-card.js'),'utf8'),context);
  const c = new Card();
  c._content={querySelector:()=>({classList:{add(){},remove(){}}})};
  c.isConnected=true;
  c._config={device_id:'cam'};
  c._features=['talk'];
  c._sound=true;
  c._hass={callWS:async msg=>sent.push(msg)};
  c._connectMedia();
  c._startTalk();
  await turn();
  try {
    processor.port.onmessage({data:new Uint8Array(320)});
    await turn();
  } finally {c._releaseMedia();}
  assert.deepEqual(sent.map(m=>m.action),['start','audio','stop']);
  assert.equal(new Set(sent.map(m=>m.session)).size,1);
  assert.equal(Buffer.from(sent[1].payload,'base64').length,320);
  assert.ok(stopped && c._sound);
});

test('HA 可视化编辑器按实际相机选择设备，卡片只读同设备告警', () => {
  const registry = {};
  class Element {
    children=[]; style={};
    append(...args){this.children.push(...args);}
    replaceChildren(){this.children=[];}
    dispatchEvent(e){this.change=e;}
    reportValidity(){return true;}
  }
  const ctx={
    window:{}, HTMLElement:Element,
    CustomEvent:class {constructor(type,options){this.type=type; Object.assign(this,options);}},
    Option:class {constructor(text,value){Object.assign(this,{text,value});}},
    customElements:{get:n=>registry[n],define:(n,c)=>{registry[n]=c;}},
    document:{createElement:n=>new (registry[n]||Element)()}
  };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname,'../custom_components/camera_hub/www/camera-hub-card.js'),'utf8'),ctx);
  const Card=registry['camera-hub-card'];
  const editor=Card.getConfigElement();
  const hass={states:{
    'camera.front':{attributes:{device_id:'front',friendly_name:'前门',protocol:'onvif',capabilities:[]}},
    'sensor.yard':{attributes:{camera_hub_kind:'device_last_event',device_id:'yard'},state:'motion'},
    'sensor.front':{attributes:{camera_hub_kind:'device_last_event',device_id:'front'},state:'human'}
  }};
  editor.hass=hass;
  editor.setConfig({device_id:'yard',duration_ms:250});
  const talkVolume = editor.children.find(row => row.children[0] === '对讲音量 (%)').children[1];
  assert.equal(talkVolume.type,'number');
  assert.equal(talkVolume.max,undefined);
  talkVolume.value='250'; talkVolume.onchange();
  assert.equal(editor.change.detail.config.talk_volume,250);
  const select=editor.children[0].children[1];
  assert.equal(select.children[1].text,'前门');
  select.value='front'; select.onchange();
  assert.equal(editor.change.type,'config-changed');
  assert.equal(editor.change.detail.config.device_id,'front');
  assert.equal(editor.change.detail.config.duration_ms,250);
  const card=new Card();
  card._config=editor.change.detail.config;card._hass=hass;
  assert.equal(card._findHubSensor('device_last_event').state,'human');
  delete hass.states['sensor.front'];
  assert.equal(card._findHubSensor('device_last_event'),null);
});
