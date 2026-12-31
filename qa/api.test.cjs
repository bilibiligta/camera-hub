const {test} = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');

function client() {
  const storage = new Map();
  const calls = [];
  let expired = 0;
  let reply = () => new Response('{}');
  const window = {
    CH: {auth: {handleUnauthorized() { expired++; }}},
    localStorage: { getItem: k => storage.get(k), setItem: (k,v) => storage.set(k,v), removeItem: k => storage.delete(k) }
  };
  vm.runInNewContext(fs.readFileSync(path.join(__dirname, '../web/js/api.js'), 'utf8'), {
    window, fetch: async (url,opts) => { calls.push({url,opts}); return reply(); },
    setTimeout, clearTimeout, AbortController
  });
  const api = window.CH.api;
  api.setToken('test-only');
  return { api, calls, respond: fn => {reply = fn;}, expired: () => expired };
}

test('model imports, password changes and recording playback remain on authenticated routes',async()=>{
  const {api,calls}=client();
  await api.loadLocalModels();
  assert.equal(calls[0].url,'/api/v1/local-models');
  assert.equal((await api.importLocalModel('../other','payload')).status,400);
  await api.importLocalModel('yunet','onnx');
  assert.equal(calls[1].opts.headers['Content-Type'],'application/octet-stream');
  assert.equal(calls[1].url,'/api/v1/local-models?role=yunet');
  await api.changePassword('old','new');
  assert.equal(calls[2].url,'/api/v1/auth/password');
  assert.deepEqual(JSON.parse(calls[2].opts.body),{current_password:'old',new_password:'new'});
  await assert.rejects(api.replaySignal('../file.mp4','sdp'));
  await api.replaySignal('cam/clip.mp4','sdp');
  assert.equal(calls[3].url,'/api/v1/recordings/cam/clip.mp4/webrtc');
  await api.replaySignal('cam/clip.mp4','sdp',undefined,8.5);
  assert.equal(calls[4].url,'/api/v1/recordings/cam/clip.mp4/webrtc?offset_ms=8500');
  for(const call of calls) assert.ok(call.opts.headers.Authorization);
});

test('all authenticated requests stay on the local API, including playback and talk',async()=>{
  const { api, calls } = client();
  for (const base of ['https://elsewhere.invalid', '//elsewhere.invalid', '/\\elsewhere.invalid', '/../escape', '/?foo', '/a%0a/']) {
    api.setBase(base);
    await api.loadDevices();
    assert.equal(calls.at(-1).url, '/api/v1/devices');
  }
  const n = calls.length;
  for (const path of ['https://elsewhere.invalid','//x','/api/v1/../x','/api/v1/%2E./x']) await assert.rejects(api.request('GET',path));
  await assert.rejects(api.mediaRequest('../x',true));
  assert.equal(calls.length,n);
  api.setBase('/proxy/hub/');
  await api.mediaRequest('test/a b.mp4',true);
  assert.equal(calls.at(-1).url, '/proxy/hub/api/v1/recordings/test/a%20b.mp4?download=1');
  await api.sendAudio('test',new Uint8Array(4));
  await api.webrtcSignal('test','sdp');
  for(const {url,opts} of calls){
    assert.equal(opts.headers.Authorization,'Bearer test-only');
    assert.equal(opts.mode,'same-origin');
    assert.equal(opts.redirect,'error');
    assert.equal(opts.cache,'no-store');
    assert.ok(!url.includes('test-only'));
  }
});

test('camera authentication and transcode failures use fixed categories without ending the user session',async()=>{
  const {api,respond,expired}=client();
  for(const code of ['device_auth','transcode_busy','untrusted']){
    respond(()=>new Response(JSON.stringify({code,error:'private_detail'}),{status:502}));
    await assert.rejects(api.webrtcSignal('hall','offer',undefined,'main',undefined,1),e=>
      e.status===502 && !e.message.includes('private_detail') && e.mediaCode===(code==='untrusted'?'':code));
  }
  assert.equal(expired(),0);
});

test('archive negotiation stays on authenticated camera route and rejects untrusted archive indices',async()=>{
  const {api,calls}=client();
  await api.webrtcSignal('hall','offer',undefined,'main',undefined,3);
  assert.equal(calls[0].url,'/api/v1/devices/hall/archive-play?index=3');
  assert.equal(calls[0].opts.method,'POST');
  for(const invalid of [0,9,'1&src=other',-1,1.5]){
    await assert.rejects(api.webrtcSignal('hall','offer',undefined,'main',undefined,invalid));
  }
  assert.equal(calls.length,1);
});

test('stale media or logout response cannot end a newer session',async()=>{
  const {api,respond,expired} = client();
  const delays = [];
  respond(()=> new Promise(resolve=>delays.push(resolve)));
  const pending = [api.mediaRequest('test/a.mp4'), api.logout(), api.session(), api.loadEvents(), api.sendAudio('test',new Uint8Array(8))];
  api.setToken('new-session');
  delays.forEach(resolve=>resolve(new Response('{}',{status:401})));
  await Promise.allSettled(pending);
  assert.equal(expired(),0);
  assert.equal(api.getToken(),'new-session');
  respond(()=>new Response('{}',{status:401}));
  await assert.rejects(api.mediaRequest('test/a.mp4'));
  assert.equal(expired(),1);
});

test('login returns the session to the active dialog without storing it',async()=>{
  const {api,respond} = client();
  respond(()=>new Response(JSON.stringify({token:'new-session'})));
  assert.equal((await api.login('example','example')).token,'new-session');
  assert.equal(api.getToken(),'test-only');
});

test('algorithm requests always preserve explicit camera assignments, including an empty selection', async () => {
  const {api,calls} = client();
  for (const targets of [{first:['local-motion'], second:['local-sound']}, {}]) {
    await api.saveAlgorithm({enabled: !!Object.keys(targets).length, targets, confidence: .73});
    assert.deepEqual(JSON.parse(calls.at(-1).opts.body).targets, targets);
  }
});

test('partial recording edits send the chosen time window without resetting the stream profile', async()=>{
  const {api,calls}=client();
  await api.saveRecordPolicy('hall',{eventRecording:true, eventWindowEnabled:true, eventPreSeconds:0, eventPostSeconds:300, segmentMinutes:10});
  const value=JSON.parse(calls.at(-1).opts.body);
  assert.deepEqual([value.event_recording, value.event_window_enabled, value.event_pre_seconds, value.event_post_seconds, value.segment_minutes],
    [true,true,0,300,10]);
  assert.equal(value.profile,undefined);
});

test('recording changes use one partial update and preserve unrelated settings',async()=>{
  const {api,calls}=client();
  await api.saveSettings({recordingPath:'/share/test'});
  assert.deepEqual(JSON.parse(calls[0].opts.body),{recording_path:'/share/test'});
  await api.saveSettings({storageQuotaGB:24,retentionDays:6,recordingPath:'/share/archive'});
  assert.equal(calls.length,2);
  assert.deepEqual(JSON.parse(calls[1].opts.body),{recording_path:'/share/archive',record:{days:6,max_gb:24}});
});

test('告警录像取帧只传事件定位参数且不使用浏览器缓存', async () => {
  const {api,calls,respond}=client();
  const e={DeviceID:'cam',Type:'motion',Timestamp:'2026-01-01T08:00:00+08:00'};
  respond(()=>new Response(new Uint8Array([1]),{headers:{'Content-Type':'image/jpeg'}}));
  await api.eventImage(e,undefined,true);
  assert.equal(calls[0].url,'/api/v1/event-media?kind=frame&device_id=cam&type=motion&at=2026-01-01T08%3A00%3A00%2B08%3A00');
  assert.equal(calls[0].opts.cache,'no-store');
  assert.equal(calls[0].opts.redirect,'error');
  assert.ok(calls[0].opts.headers.Authorization);
  respond(()=>new Response('no',{status:429}));
  await assert.rejects(api.eventImage(e,undefined,true),e=>e.status===429);
});
