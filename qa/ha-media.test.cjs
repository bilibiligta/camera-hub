const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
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
