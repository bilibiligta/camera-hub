const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');

function editor(audioRecord, schedule) {
  let modal, click, saved;
  const policy = {deviceId:'a', enabled:true, audio:true, eventRecording:false, schedule};
  const CH = {
    ui:{openModal:m=>modal=m, switchHTML:()=>'', toast:()=>{}},
    auth:{requireAdmin:()=>true},
    store:{subscribe(){}, state:{settings:{audioRecord},storage:{},devices:[{ID:'a'}],recordPolicies:[policy]}},
    // 本用例只断言提交给后端的策略载荷；getToken 返回空串让 refresh() 早退，
    // 避免把与策略编辑无关的列表加载带进来。
    normalizeRecordPolicy:p=>p,
    api:{getToken:()=>'', async saveRecordPolicy(id,patch){saved=patch; return {ok:true,data:patch}}},
    router:{register(name,view){this.view=view},render(){}}
  };
  const document={querySelector:()=>({}),getElementById:()=>({addEventListener(type,fn){if(type==='click')click=fn}})};
  vm.runInNewContext(fs.readFileSync('web/js/views/recording.js','utf8'),{window:{CH},document,clearTimeout});
  CH.router.view.mount();
  return async (mode,pre=150,post=150,segment=5)=>{
    saved=undefined;
    click({target:{closest:()=>({dataset:{policy:'a'}})}});
    const values={'#policy-days':7,'#policy-quota':2,'#policy-unit':'GB','#policy-mode':mode,
      '#policy-pre':pre,'#policy-post':post,'#policy-segment':segment};
    await modal.onConfirm({querySelector:key=>({checked:true,value:values[key],reportValidity:()=>true})});
    return saved;
  };
}
test('event recording saves a five-minute window and segment length independently', async()=>{
  const save=editor(true,null);
  const first=await save('event');
  assert.equal(first.eventPreSeconds+first.eventPostSeconds,300);
  assert.equal(first.eventWindowEnabled,true);
  assert.equal(first.recordReminders,true);
  assert.equal((await save('manual')).recordReminders,false);
  const custom=await save('event',0,80,22);
  assert.deepEqual([custom.eventPreSeconds,custom.eventPostSeconds,custom.segmentMinutes],[0,80,22]);
  assert.equal((await save('manual')).eventWindowEnabled,false);
  assert.equal(await save('event',-1,10),undefined);
  assert.equal(await save('event',10,20,61),undefined);
});
test('continuous recording preserves the previous weekday window',async()=>{
  const save=editor(true,{enabled:true,start:'21:00',end:'06:00',days:[1,3]});
  const all=await save('continuous');
  assert.equal(all.schedule.continuous,true);
  assert.equal(all.audio,true);
  const timed=await save('both');
  assert.equal(timed.schedule.continuous,false);
  assert.equal(timed.schedule.start,'21:00');
  assert.equal(timed.schedule.days.join(','),'1,3');
  assert.equal(timed.eventRecording,true);
  assert.equal(timed.quotaMB,2048);
});
test('manual and event modes cannot inherit an invented all-day schedule or revoked audio',async()=>{
  const save=editor(false,null);
  assert.equal((await save('continuous')).audio,false);
  assert.equal((await save('manual')).schedule.enabled,false);
  assert.equal((await save('event')).eventRecording,true);
  assert.equal(await save('schedule'),undefined);
});

const periods = [
  {days:[1,3], start:'08:00', end:'12:00'},
  {days:[1,6], start:'22:00', end:'02:30'}
];

// Run the actual view, normalizers and REST serializer with a purely in-memory transport.
function recordingPage({schedule, recordings=[], admin=true, audio=false, warning='', poll=false}={}) {
  const handlers = {}, elements = {}, subscriptions = {}, calls = [], notices = [];
  const wire = {deviceId:'a', enabled:true, audio, audio_warning:warning, event_recording:false, segment_minutes:17,
    retention_days:7, max_bytes:2147483648, schedule};
  const page = {calls, notices, elements, subscriptions, admin, reply:(_, options) => {
    const patch = JSON.parse(options.body);
    if (!patch.retention_days) delete patch.retention_days;
    if (!patch.max_bytes) delete patch.max_bytes;
    return Response.json(Object.assign(wire, patch));
  }};
  const CH = page.CH = {
    icon:()=>'', safety:{stopped:()=>false},
    auth:{state:{unlocked:poll}, isAdmin:()=>page.admin, requireAdmin:()=>page.admin},
    ui:{esc:String, fmtDateTime:String, fmtSize:String, emptyState:()=>'', pageHead:()=>'', switchHTML:()=>'',
      openModal:m=>page.modal=m, confirm:m=>page.modal=m, toast:(msg, tone)=>notices.push({msg, tone})},
    store:{subscribe(key,fn){ subscriptions[key]=fn; return ()=>{}; },
      state:{settings:{recordEnabled:true}, storage:{}, devices:[{ID:'a', Name:'A', Enabled:true, Capabilities:{Record:true}}], recordings}},
    router:{register(name,view){this.view=view;}, render(){page.renders++;}, currentView:()=>'recording'}
  };
  elements['record-grid']={isConnected:true, addEventListener(type,fn){handlers[type]=fn;}};
  const document = {readyState:'loading', addEventListener(){}, querySelector:()=>({}),
    getElementById(id){ return elements[id] ||= {addEventListener(){}}; }};
  const window = {CH, localStorage:{getItem:()=>String(true),removeItem(){}}};
  const context = vm.createContext({window, document, setTimeout:poll ? (fn,ms)=>{
    if (ms===2500 || ms===5000) page.tick=fn;
  } : setTimeout, clearTimeout, AbortController, URL,
    fetch:async (path,options)=>{calls.push({path, method:options.method || 'GET', body:options.body && JSON.parse(options.body)});
      return page.reply(path, options);}});
  for (const file of ['api','app','views/recording']) {
    vm.runInContext(fs.readFileSync('web/js/'+file+'.js','utf8'),context);
  }
  page.policy = CH.normalizeRecordPolicy(wire);
  CH.store.state.recordPolicies=[page.policy];
  page.window=window;
  page.document=document;
  page.renders=0;
  page.click = dataset => handlers.click({target:{closest:()=>({dataset,isConnected:true})}});
  page.change = target => handlers.change({target});
  page.render = () => CH.router.view.render();
  if (poll) CH.api.setToken('fixture');
  CH.router.view.mount();
  return page;
}

test('archive start is local to the browser and checked before replacing the player',async()=>{
  const page=recordingPage(), players=[];
  page.CH.api.loadDeviceArchive=async()=>({count:1,replay_service:true,windows:[
    {index:2,from:'2026-12-25T00:00:00Z',until:'2026-12-27T23:59:59Z'}]});
  page.CH.WebRTCPlayer={attach(opts){players.push(opts);return {dispose(){opts.closed=true;}};}};
  page.click({archive:'a'});
  await new Promise(resolve=>setImmediate(resolve));
  assert.match(page.modal.body,/id="archive-start" type="datetime-local" step="1"/);
  let play;
  const button={dataset:{archiveReplay:'2'},addEventListener(_,fn){play=fn;}};
  const input={reportValidity:()=>true,value:'2026-12-26T09:15:27',valueAsNumber:Date.UTC(2026,11,26,9,15,27)};
  page.modal.onOpen({querySelectorAll:()=>[button],querySelector:key=>key==='#archive-start'?input:{}});
  await play();
  assert.equal(players[0].archiveStart,new Date(input.value).toISOString());
  assert.equal(players[0].archiveIndex,2);
  input.value='2025-01-01T10:00';input.valueAsNumber=Date.UTC(2025,0,1,10);
  await play();
  assert.equal(players.length,1);
  assert.ok(!players[0].closed);
  input.value='';
  await play();
  assert.ok(players[0].closed);
  assert.equal(players[1].archiveStart,undefined);
  page.modal.onClose();
  assert.ok(players[1].closed);
});

test('audio is a request, status polling displays and clears warnings without a library rescan',async()=>{
  const page=recordingPage({audio:true,warning:'暂时无法确认录像音轨',poll:true});
  const html=page.render();
  assert.match(html,/已请求录音/);
  assert.doesNotMatch(html,/含音频/);
  assert.match(html,/暂时无法确认录像音轨/);
  const cell={dataset:{status:'a'},querySelector:()=>null};
  page.elements['record-grid'].querySelectorAll=()=>[cell];
  for (const audio_warning of ['录像未检测到音轨',undefined]) {
    page.reply=()=>Response.json({a:{recording:true,starting:false,audio_warning}});
    page.tick();
    await new Promise(resolve=>setImmediate(resolve));
    assert.equal(page.policy.audioWarning,audio_warning || '');
    assert.equal(cell.innerHTML.includes('录像未检测到音轨'),!!audio_warning);
    assert.match(cell.innerHTML,/录像中/);
  }
  assert.deepEqual(page.calls.map(c=>c.path),Array(2).fill('/api/v1/record/status'));
});

function scheduleModal(rows, enabled=true) {
  return {
    querySelector: key=>{assert.equal(key,'#schedule-enabled');return {checked:enabled};},
    querySelectorAll: key=>{
      assert.equal(key,'[data-period]');
      return rows.map(p=>({
        querySelector: field=>({value:p[field==='[data-start]'?'start':'end'], reportValidity:()=>true}),
        querySelectorAll: ()=>p.days.map(value=>({value:String(value)}))
      }));
    }
  };
}

test('weekly editor expands legacy data, saves independent weekdays via REST and reads server values',async()=>{
  const page=recordingPage({schedule:{enabled:true,...periods[0]}});
  page.click({schedule:'a'});
  assert.match(page.modal.body,/data-add-period/);
  assert.match(page.modal.body,/value="08:00"/);
  assert.equal((page.modal.body.match(/data-remove-period/g)||[]).length,1);
  await page.modal.onConfirm(scheduleModal(periods));
  assert.equal(page.calls[0].method,'PUT');
  assert.equal(page.calls[0].path,'/api/v1/record/policies/a');
  assert.deepEqual(page.calls[0].body.schedule,{enabled:true,continuous:false,periods});
  assert.equal(page.calls[0].body.segment_minutes,undefined);
  assert.equal(page.policy.segmentMinutes,17);
  assert.deepEqual(page.policy.schedule.periods,periods);
  assert.match(page.render(),/08:00.*22:00.*次日 02:30/);
  page.click({schedule:'a'});
  assert.equal((page.modal.body.match(/data-remove-period/g)||[]).length,2);
  await page.modal.onConfirm(scheduleModal([periods[1]],false));
  assert.deepEqual(page.calls[1].body.schedule,{enabled:false,continuous:false,...periods[1]});
});

test('weekly editor keeps the old policy on validation, server and read-back failures',async()=>{
  const original={enabled:true,...periods[0]};
  const page=recordingPage({schedule:original});
  page.click({schedule:'a'});
  for (const bad of [[],[periods[0],{...periods[1],days:[]}],[{...periods[0],end:'24:00'}]]) {
    assert.equal(await page.modal.onConfirm(scheduleModal(bad)),true);
    assert.equal(page.calls.length,0);
  }
  page.reply=()=>Response.json({error:'第 2 个时段无效'},{status:400});
  assert.equal(await page.modal.onConfirm(scheduleModal(periods)),true);
  assert.match(page.notices.at(-1).msg,/第 2 个时段/);
  page.reply=()=>Response.json({deviceId:'a',schedule:original});
  assert.equal(await page.modal.onConfirm(scheduleModal(periods)),true);
  assert.equal(page.renders,0);
  assert.deepEqual(page.policy.schedule,original);
});

test('continuous, manual and event switches retain all weekly periods and minute boundaries',async()=>{
  const save=editor(true,{enabled:true,periods});
  for(const [mode,minutes] of [['continuous',1],['manual',60],['event',30],['both',1],['schedule',60]]) {
    const patch=await save(mode,150,150,minutes);
    assert.deepEqual(JSON.parse(JSON.stringify(patch.schedule.periods)),periods);
    assert.equal(patch.schedule.continuous,mode==='continuous');
    assert.equal(patch.schedule.enabled,!['manual','event'].includes(mode));
    assert.equal(patch.segmentMinutes,minutes);
  }
  for (const minutes of [0,61,1.5,'']) assert.equal(await save('manual',150,150,minutes),undefined);
});

function clips(n=3) {
  return Array.from({length:n},(_,i)=>{
    const name='20261219_1200'+String(i).padStart(2,'0')+'.mp4';
    const device=i===1?'b':'a';
    return {ID:device+'/'+name, Source:name, DeviceID:device, SizeMB:1, Start:'2026-12-19T12:00:00'};
  });
}
function archivePage(options={}) {
  const recordings=options.recordings || clips();
  const page=recordingPage({recordings,...options});
  page.refreshes=0;
  page.CH.refreshRecordData=async()=>{ page.refreshes++;return true; };
  page.CH.store.updateSettings=()=>{};
  page.CH.api.loadSafetyStatus=async()=>({});
  page.select=id=>page.change({dataset:{selectRecording:id},checked:true});
  page.render();
  return page;
}

test('recorded audio is available on manual playback without autoplay', async()=>{
  const page=archivePage(), events={}, button={}, status={};
  const video={hidden:true,play(){assert.fail('must wait for user playback');},pause(){},removeAttribute(){},load(){}};
  const stage={}, compat={}, sound={}, attached=[], audio=[];
  page.CH.WebRTCPlayer={attach(opts){
    attached.push(opts);
    return {dispose(){opts.closed=true;},setAudioEnabled(value){audio.push(value);return value;}};
  }};
  const dialog={style:{},setAttribute(){},querySelector:key=>({button,p:status,video,
    '[data-stage]':stage,'[data-compatible]':compat,'[data-sound]':sound})[key],
    addEventListener:(type,fn)=>{events[type]=fn;}, showModal(){this.open=true;},
    close(){this.open=false;events.close();}, remove(){}};
  page.document.body={appendChild(){}};
  page.document.createElement=()=>dialog;
  page.window.addEventListener=page.window.removeEventListener=()=>{};
  page.CH.api.mediaRequest=async()=>new Response(new Uint8Array([1]),{headers:{'Content-Type':'video/mp4'}});
  page.click({replay:clips()[0].ID});
  await new Promise(resolve=>setImmediate(resolve));
  try {
    assert.match(dialog.innerHTML,/<video [^>]*controls[^>]*playsinline/);
    assert.doesNotMatch(dialog.innerHTML,/\b(?:muted|autoplay)\b/);
    assert.equal(video.hidden,false);
    assert.ok(video.src);
    video.onerror();
    assert.match(status.textContent,/兼容播放/);
    assert.equal(attached.length,0);
    compat.onclick();
    assert.equal(attached[0].recordingId,clips()[0].ID);
    assert.equal(attached[0].deviceId,'recording:a');
    assert.equal(attached[0].autoRecover,false);
    assert.equal(video.hidden,true);
    attached[0].onStatus('error');
    compat.onclick();
    assert.equal(attached[0].closed,true);
    attached[1].onStatus('live');
    assert.equal(sound.hidden,false);
    sound.onclick();
    assert.equal(audio.at(-1),true);
  } finally {dialog.close();}
  assert.equal(attached[1].closed,true);
  assert.equal(audio.at(-1),false);
  assert.equal(attached[0].recordingOffset,undefined);
  compat.disabled=false;
  page.CH.replayEvent(clips()[0].ID, 8.5);
  await new Promise(resolve=>setImmediate(resolve));
  try {
    video.duration=20;
    video.onloadedmetadata();
    assert.equal(video.currentTime,8.5);
    compat.onclick();
    assert.equal(attached[2].recordingOffset,8.5);
    assert.equal(attached[2].recordingId,clips()[0].ID);
  } finally { dialog.close(); }
});

test('recording keeps its own master switch without exposing an automation switch',()=>{
  const page=recordingPage(), switches=[];
  page.CH.ui.switchHTML=id=>{switches.push(id);return '';};
  const html=page.render();
  assert.ok(switches.includes('record-master'));
  assert.ok(!switches.includes('record-auto'));
  assert.doesNotMatch(html,/开启录像和自动化|自动化联动/);
  page.click({policy:'a'});
  assert.match(page.modal.body,/时段内只按计划录制/);
  assert.match(page.modal.body,/最长 30 分钟/);
});

test('only the current filtered page can be selected, stale rows and invalid IDs never reach the API',async()=>{
  const records=clips(32);
  records[0].ID='a/../bad.mp4';
  records[1].ID='a/'+records[1].Source;
  const page=archivePage({recordings:records});
  page.click({selectPage:''});
  assert.match(page.render(),/已选 28/);
  page.click({page:'1'});
  assert.match(page.render(),/已选 0/);
  page.click({selectPage:''});
  assert.match(page.render(),/已选 2/);
  page.elements['archive-device']={value:'b'};
  page.click({archiveFilter:''});
  assert.match(page.render(),/已选 0/);
  for (const id of [records[0].ID,records[1].ID,records[2].ID,'a/missing.mp4']) {
    page.click({delete:id});
    page.click({download:id});
  }
  assert.equal(page.calls.length,0);
  assert.equal(page.modal,undefined);
});

test('single and bulk deletion require confirmation, only confirmed successes leave the list',async()=>{
  const recordings=clips();
  const page=archivePage({recordings});
  page.reply=(path)=>path.includes('/b/') ? Response.json({error:'正在录制'},{status:409}) :
    path.endsWith(recordings[2].Source) ? Promise.reject(new Error('offline')) : Response.json({status:'deleted'});
  page.click({selectPage:''});
  page.click({batchDelete:''});
  assert.match(page.modal.message,/3/);
  assert.equal(page.calls.length,0);
  await page.modal.onConfirm();
  assert.equal(page.calls.length,3);
  assert.ok(page.calls.every(c=>c.method==='DELETE'));
  assert.deepEqual(page.CH.store.state.recordings,recordings.slice(1));
  assert.equal(page.refreshes,1);
  assert.match(page.notices.at(-1).msg,/已删除 1.*失败 1.*结果未知 1/);
  assert.match(page.render(),/已选 2/);
  page.reply=()=>Response.json({status:'deleted'});
  page.click({delete:recordings[1].ID});
  assert.match(page.modal.title,/删除/);
  assert.equal(page.calls.length,3);
  await page.modal.onConfirm();
  assert.equal(page.calls.length,4);
  assert.deepEqual(page.CH.store.state.recordings,[recordings[2]]);
});

test('delete checks administrator and current directory again after confirmation',async()=>{
  const recordings=clips();
  const page=archivePage({recordings,admin:false});
  assert.match(page.render(),/data-delete="[^"]+" disabled/);
  page.click({delete:recordings[0].ID});
  page.click({selectPage:''});
  page.click({batchDelete:''});
  assert.equal(page.modal,undefined);
  page.admin=true;
  page.click({batchDelete:''});
  page.admin=false;
  await page.modal.onConfirm();
  page.admin=true;
  page.click({delete:recordings[0].ID});
  page.CH.store.state.settings.recordingPath='changed';
  await page.modal.onConfirm();
  assert.equal(page.calls.length,0);
  assert.equal(page.CH.store.state.recordings.length,3);
});

test('batch deletion cannot continue after logout or run twice during a pending request',async()=>{
  const page=archivePage();
  let resolve;
  page.reply=()=>new Promise(done=>resolve=done);
  page.click({selectPage:''});
  page.click({batchDelete:''});
  const pending=page.modal.onConfirm();
  await page.modal.onConfirm();
  assert.equal(page.calls.length,1);
  page.subscriptions.auth();
  resolve(Response.json({status:'deleted'}));
  await pending;
  assert.equal(page.calls.length,1);
  assert.equal(page.CH.store.state.recordings.length,3);
  assert.match(page.render(),/已选 0/);
});

test('single download streams to a chosen file, bulk download confirms once and keeps only failed rows',async()=>{
  const recordings=clips();
  const page=archivePage({recordings,admin:false});
  const writes=[];
  const handle={createWritable:async()=>new WritableStream({write(bytes){writes.push(bytes.length);}})};
  page.window.showSaveFilePicker=async ({suggestedName})=>{ assert.equal(suggestedName,recordings[0].Source);return handle; };
  page.reply=path=>path.includes('/b/')?new Response('',{status:404}):new Response('fixture',{headers:{'Content-Type':'video/mp4'}});
  await page.click({download:recordings[0].ID});
  assert.deepEqual(writes,[7]);
  assert.equal(page.calls.length,1);
  const created=[];
  page.window.showDirectoryPicker=async()=>({getFileHandle:async(name,options)=>{
    if(!options?.create) throw new DOMException('missing','NotFoundError');
    created.push(name);
    return handle;
  }});
  page.click({selectPage:''});
  page.click({batchDownload:''});
  assert.match(page.modal.message,/3/);
  assert.equal(page.calls.length,1);
  await page.modal.onConfirm();
  assert.equal(page.calls.length,4);
  assert.ok(page.calls.every(c=>c.method==='GET' && c.path.endsWith('?download=1')));
  assert.equal(created.length,2);
  assert.deepEqual(writes,[7,7,7]);
  assert.match(page.notices.at(-1).msg,/已保存 2.*失败 1/);
  assert.match(page.render(),/已选 1/);
  assert.equal(page.CH.store.state.recordings.length,3);
});

test('batch download never overwrites existing files and cancel leaves selections intact',async()=>{
  const page=archivePage();
  page.click({selectPage:''});
  page.click({batchDownload:''});
  page.window.showDirectoryPicker=async()=>{throw new DOMException('cancel','AbortError');};
  await page.modal.onConfirm();
  assert.equal(page.calls.length,0);
  assert.match(page.render(),/已选 3/);
  let writes=0;
  page.window.showDirectoryPicker=async()=>({getFileHandle:async()=>({createWritable(){writes++;}})});
  page.click({batchDownload:''});
  await page.modal.onConfirm();
  assert.equal(writes,0);
  assert.match(page.notices.at(-1).msg,/失败 3/);
  assert.match(page.render(),/已选 3/);
});

test('adding and removing rows keeps existing inputs and renumbers the surviving periods',()=>{
  const page=recordingPage({schedule:{enabled:true,...periods[0]}});
  page.click({schedule:'a'});
  let add, remove, focused=false;
  const numbers=[{textContent:1}];
  const list={
    children:numbers,
    addEventListener(type,fn){remove=fn;},
    insertAdjacentHTML(position,html){
      assert.equal(position,'beforeend');
      assert.match(html,/data-number>2/);
      assert.equal((html.match(/name="weekday"/g)||[]).length,7);
      numbers.push({textContent:2});
    },
    lastElementChild:{querySelector:()=>({focus(){focused=true;}})},
    querySelectorAll:()=>numbers
  };
  page.modal.onOpen({querySelector:selector=>selector==='[data-periods]'?list:{addEventListener(type,fn){add=fn;}}});
  add();
  assert.equal(focused,true);
  remove({target:{closest:()=>({closest:()=>({remove(){numbers.shift();}})})}});
  assert.deepEqual(numbers,[{textContent:1}]);
});

test('policy form serializes the segment field together with preserved weekly periods',async()=>{
  const page=recordingPage({schedule:{enabled:true,periods}});
  const values={'#policy-days':'7','#policy-quota':'2','#policy-unit':'GB','#policy-mode':'continuous',
    '#policy-pre':'150','#policy-post':'150','#policy-segment':'60','#policy-profile':'main'};
  page.click({policy:'a'});
  await page.modal.onConfirm({querySelector:key=>({checked:true,value:values[key],reportValidity:()=>true})});
  assert.equal(page.calls[0].body.segment_minutes,60);
  assert.deepEqual(page.calls[0].body.schedule,{enabled:true,continuous:true,periods});
  assert.equal(page.policy.segmentMinutes,60);
  page.click({schedule:'a'});
  await page.modal.onConfirm(scheduleModal(periods,false));
  assert.deepEqual(page.calls[1].body.schedule,{enabled:true,continuous:true,periods});
});

test('checkbox selection is unique and a closed confirmation stops remaining deletes',async()=>{
  const recordings=clips();
  const page=archivePage({recordings});
  page.select(recordings[0].ID);
  page.select(recordings[0].ID);
  page.select(recordings[1].ID);
  page.select(recordings[2].ID);
  page.change({dataset:{selectRecording:recordings[1].ID},checked:false});
  assert.match(page.render(),/已选 2/);
  const dialog={isConnected:true};
  page.reply=()=>{dialog.isConnected=false;return Response.json({status:'deleted'});};
  page.click({batchDelete:''});
  await page.modal.onConfirm(dialog);
  assert.equal(page.calls.length,1);
  assert.match(page.notices.at(-1).msg,/已删除 1.*未执行 1/);
  assert.deepEqual(page.CH.store.state.recordings,recordings.slice(1));
});

test('browser download reports only dispatched files and rejects unexpected media',async()=>{
  const page=archivePage();
  const clicked=[];
  page.document.body={appendChild(){}};
  page.document.createElement=()=>({click(){clicked.push(this.download);},remove(){}});
  page.reply=(path)=>path.includes('/b/') ? Response.json({message:'unavailable'}) :
    new Response('fixture',{headers:{'Content-Type':'video/mp4'}});
  page.click({selectPage:''});
  page.click({batchDownload:''});
  await page.modal.onConfirm();
  assert.equal(clicked.length,2);
  assert.match(page.notices.at(-1).msg,/已提交浏览器下载 2.*失败 1.*核对/);
  assert.match(page.render(),/已选 1/);
});

test('delayed policy success cannot revive a policy after the user session ends',async()=>{
  const page=recordingPage();
  let resolve;
  page.reply=()=>new Promise(done=>{resolve=done;});
  page.click({schedule:'a'});
  const pending=page.modal.onConfirm(scheduleModal(periods));
  page.subscriptions.auth();
  page.CH.store.state.recordPolicies=[];
  resolve(Response.json({deviceId:'a',schedule:{enabled:true,periods}}));
  await pending;
  assert.equal(page.renders,0);
  assert.equal(page.policy.schedule,undefined);
});
