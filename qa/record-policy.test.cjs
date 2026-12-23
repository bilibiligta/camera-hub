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
  return async mode=>{
    saved=undefined;
    click({target:{closest:()=>({dataset:{policy:'a'}})}});
    const values={'#policy-days':7,'#policy-quota':2,'#policy-unit':'GB','#policy-mode':mode};
    await modal.onConfirm({querySelector:key=>({checked:true,value:values[key],reportValidity:()=>true})});
    return saved;
  };
}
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
