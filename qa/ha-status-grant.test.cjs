const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');

function form(admin = true) {
  const nodes = new Map(), storage = new Map(), grants = new Map(), calls = [];
  const node = () => ({
    isConnected:true, children:[], addEventListener() {},
    appendChild(child) { this.children.push(child); },
    replaceChildren() { this.children = []; }
  });
  const CH = {
    auth: {state:{}, isAdmin:() => admin, firstRunHTML:() => '', roleLabel:() => ''},
    router: {register(key, view) { this.view = view; }},
    safety: {stopped:() => false}, icon:() => '',
    store: {state:{settings:{}}}, ui: {esc:String, infoHint:() => '', pageHead:() => ''}
  };
  const context = vm.createContext({
    window:{CH, localStorage:{
      getItem:k => storage.get(k), setItem:(k, v) => storage.set(k, v), removeItem:k => storage.delete(k)
    }},
    document:{getElementById:id => nodes.get(id), createElement:node},
    setTimeout, clearTimeout, AbortController,
    FormData: class {
      get(key) { return {devices:'one, two', host:'192.0.2.1'}[key]; }
      getAll(key) { return key === 'grant' ? [...grants.keys()].filter(k => grants.get(k)) : []; }
    },
    async fetch(url, options) {
      calls.push({url, method:options.method, body:options.body && JSON.parse(options.body)});
      if (options.method === 'POST') return Response.json({error:'test-only'}, {status:400});
      return Response.json([
        {name:'Old', id:'old', features:['live']}, {name:'New', id:'new', features:['live','status']},
        {name:'Disabled', id:'disabled', revoked:true, features:['status']}
      ]);
    }
  });
  for (const file of ['api', 'views/settings']) {
    vm.runInContext(fs.readFileSync(path.join(__dirname, '../web/js', file + '.js'), 'utf8'), context);
  }
  CH.api.setToken('fixture');
  const html = CH.router.view.render();
  for (const [,id] of html.matchAll(/id="(ha-[\w-]+|auth-open)"/g)) nodes.set(id, node());
  for (const [tag, feature] of html.matchAll(/<input type="checkbox" name="grant" value="([^"]+)"[^>]*>/g)) {
    assert.ok(!grants.has(feature));
    grants.set(feature, /\bchecked\b/.test(tag));
  }
  CH.router.view.mount();
  const submit = () => nodes.get('ha-issue').onsubmit({preventDefault() {}});
  return {nodes, html, grants, calls, submit};
}

test('平台状态默认不勾选，独立授权不引入任何控制权限', async () => {
  const {grants, html, calls, submit} = form();
  assert.equal(grants.get('status'), false);
  assert.match(html, /平台状态（只读）/);
  for (const label of ['系统负载','存储','安全开关状态','授权设备汇总']) assert.ok(html.includes(label));
  await submit();
  assert.deepEqual(calls[0].body.features, ['live']);
  grants.set('status', true);
  await submit();
  assert.equal(calls[1].url, '/api/v1/embed/tokens');
  assert.deepEqual(calls[1].body.features, ['live', 'status']);
  assert.deepEqual(calls[1].body.ip_allowlist, ['192.0.2.1']);
  assert.deepEqual(calls[1].body.device_ids, ['one', 'two']);
  const existing = ['ptz','talk','alarm','record','record_control','analysis_control'];
  grants.set('status', false);
  for (const key of existing) {
    assert.ok(grants.has(key));
    grants.set(key, true);
  }
  await submit();
  assert.deepEqual(calls[2].body.features, ['live', ...existing]);
});

test('管理令牌明确区分已授权和未授权状态，普通用户无入口', async () => {
  const {nodes} = form();
  await nodes.get('ha-list').onclick();
  const rows = nodes.get('ha-grants').children.map(n => n.textContent);
  assert.equal(rows.length, 2);
  assert.match(rows[0], /平台状态未授权/);
  assert.match(rows[1], /平台状态只读/);
  const viewer = form(false);
  assert.equal(viewer.grants.size, 0);
  assert.equal(viewer.nodes.has('ha-issue'), false);
});
