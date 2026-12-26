const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const src = fs.readFileSync('web/js/router.js','utf8');

function browser() {
  const calls = [], state = {unlocked:false,role:'view'};
  const main = {innerHTML:''};
  const doc = {title:'', documentElement:{setAttribute(name,val){this[name]=val;}},
    getElementById(id) { return id==='main-content'?main:null; },querySelectorAll:()=>[]};
  const window={location:{hash:'#/broadcast'},scrollTo(){},CH:{auth:{state,openModal:()=>{}}}};
  vm.runInNewContext(src,{window,document:doc});
  for(const page of ['overview','events','broadcast'])window.CH.router.register(page,{
    title:page,render(){calls.push('render '+page);return 'protected '+page;},
    mount(){calls.push('mount '+page);},unmount(){calls.push('unmount '+page);}
  });
  return {calls,state,main,doc,window,router:window.CH.router};
}

test('登录前不渲染或挂载请求数据的业务页，退出后立即释放旧视图',()=>{
  const b=browser();
  b.router.render();
  assert.deepEqual(b.calls,[]);
  assert.match(b.main.innerHTML,/登录/);
  b.state.unlocked=true;
  b.router.render();
  assert.deepEqual(b.calls,['render broadcast','mount broadcast']);
  b.state.unlocked=false;
  b.router.render();
  b.router.render();
  assert.deepEqual(b.calls,['render broadcast','mount broadcast','unmount broadcast']);
  assert.doesNotMatch(b.main.innerHTML,/protected/);
  b.state.firstRun=true;
  b.router.render();
  assert.match(b.main.innerHTML,/设置管理员/);
});

test('仅事件账号无法通过切换地址挂载其他模块，保留事件页直接登录',()=>{
  const b=browser();
  b.state.unlocked=true;
  b.state.role='event';
  b.router.render();
  assert.equal(b.router.currentView(),'events');
  assert.deepEqual(b.calls,['render events','mount events']);
  b.window.location.hash='#/events';
  b.state.unlocked=false;
  b.router.render();
  b.state.unlocked=true;
  b.router.go('events');
  assert.equal(b.router.currentView(),'events');
  assert.equal(b.calls.at(-1),'mount events');
});
