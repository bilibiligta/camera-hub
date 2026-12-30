const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const { File } = require('node:buffer');

function gallery(admin = true) {
  const state = { admin, confirm: false, ready: true, entries: [], calls: [] };
  const nodes = new Map(), storage = new Map();
  function node(tag) {
    return {
      tag, children: [], value: '', files: [], isConnected: true, hidden: true,
      addEventListener() {}, setAttribute() {},
      append(...items) { this.children.push(...items); },
      replaceChildren() { this.children = []; },
      querySelectorAll() { return this.children.map(row => row.children[1]); }
    };
  }
  const CH = {
    auth: { state: {}, isAdmin: () => state.admin, requireAdmin: () => state.admin,
      firstRunHTML: () => '', roleLabel: () => '' },
    router: { register(key, view) { this.view = view; } },
    safety: { stopped: () => false }, icon: () => '',
    store: { state: { settings: {} } },
    ui: { esc: String, infoHint: () => '', pageHead: () => '' }
  };
  const context = vm.createContext({
    window: { CH, confirm: () => state.confirm, localStorage: {
      getItem: key => storage.get(key), setItem: (key, value) => storage.set(key, value),
      removeItem: key => storage.delete(key)
    } },
    document: { getElementById: id => nodes.get(id), createElement: node },
    setTimeout, clearTimeout, AbortController, FormData,
    async fetch(path, options) {
      state.calls.push({path, ...options});
      if (state.respond) return state.respond(path, options);
      if (options.method === 'POST') state.entries.push({id:'id/a+b', name:options.body.get('name')});
      if (options.method === 'DELETE') state.entries = [];
      return Response.json({models:{yunet:true,sface:state.ready,cover:false,cry:false},
        entries:state.entries, ready:state.ready});
    }
  });
  for (const file of ['api','views/settings']) {
    vm.runInContext(fs.readFileSync('web/js/' + file + '.js','utf8'), context);
  }
  CH.api.setToken('fixture');
  const view = CH.router.view;
  const html = view.render();
  for (const [,id] of html.matchAll(/id="(face-[\w-]+|auth-open)"/g)) nodes.set(id,node(id));
  view.mount();
  const el = key => nodes.get('face-' + key);
  const submit = () => el('form').onsubmit({preventDefault() {}});
  return {CH, state, view, html, el, submit};
}

test('人脸库仅管理员主动加载，上传使用认证、固定文件名，删除须确认并刷新', async () => {
  assert.doesNotMatch(gallery(false).html, /face-gallery/);
  const {state, el, submit, html} = gallery();
  assert.match(html,/face-gallery/);
  assert.equal(state.calls.length,0);
  await el('open').onclick();
  el('name').value = ' 示例-1 ';
  el('photo').files = [new File(['synthetic'],'not-for-upload.png',{type:'image/png'})];
  await submit();
  assert.deepEqual(state.calls.map(c => c.method),['GET','POST','GET']);
  const post = state.calls[1];
  assert.equal(post.path,'/api/v1/face-gallery');
  assert.equal(post.headers['Content-Type'],undefined);
  assert.deepEqual([...post.body.keys()],['name','photo']);
  assert.equal(post.body.get('name'),'示例-1');
  assert.equal(post.body.get('photo').name,'photo.png');
  assert.equal(el('name').value,'');
  const row = el('list').children[0];
  assert.equal(row.children[0].textContent,'1. 示例-1');
  assert.deepEqual(row.children.map(item => item.tag),['span','button']);
  await row.children[1].onclick();
  assert.equal(state.calls.length,3);
  state.confirm = true;
  await row.children[1].onclick();
  assert.equal(state.calls[3].path,'/api/v1/face-gallery?id=id%2Fa%2Bb');
  assert.equal(state.calls[3].method,'DELETE');
  assert.equal(state.calls[4].method,'GET');
  assert.equal(el('list').children.length,0);
  for (const req of state.calls) {
    assert.equal(req.headers.Authorization,'Bearer fixture');
    assert.equal(req.mode,'same-origin');
    assert.equal(req.redirect,'error');
    assert.equal(req.cache,'no-store');
  }
});

test('不可用、满额、名称或照片无效时不提交，仍允许管理已有样本', async () => {
  const {state, el, submit} = gallery();
  state.ready = false;
  state.entries = [{name:'<img onerror=alert(1)>',id:'synthetic'}];
  await el('open').onclick();
  assert.equal(el('add').disabled,true);
  assert.equal(el('list').children[0].children[0].textContent,'1. <img onerror=alert(1)>');
  assert.equal(el('list').children[0].children[1].disabled,false);
  state.ready = true;
  state.entries = Array.from({length:32},(_,i) => ({name:'样本',id:String(i)}));
  await el('open').onclick();
  assert.equal(el('add').disabled,true);
  state.entries = [];
  await el('open').onclick();
  assert.equal(el('add').disabled,false);
  for (const [name,type,size] of [['x'.repeat(33),'image/png',4],['x/','image/jpeg',4],
    ['a','image/svg+xml',4],['a','image/jpeg',0],['a','image/png',8*1024*1024+1]]) {
    el('name').value = name;
    el('photo').files = [{type,size}];
    await submit();
  }
  assert.equal(state.calls.length,3);
});

test('离开页面取消请求，旧会话响应和服务端错误详情都不展示', async () => {
  const {state,el,view} = gallery();
  state.respond = () => Response.json({error:'private-marker'},{status:502});
  await el('open').onclick();
  assert.doesNotMatch(el('status').textContent,/private-marker/);
  let release;
  state.respond = () => new Promise(resolve => { release = resolve; });
  const pending = el('open').onclick();
  await el('open').onclick();
  assert.equal(state.calls.length,2);
  view.unmount();
  assert.equal(state.calls[1].signal.aborted,true);
  release(Response.json({ready:true,models:{},entries:[{id:'1',name:'private-marker'}]}));
  await pending;
  assert.equal(el('list').children.length,0);
  assert.equal(el('panel').hidden,true);
});
