'use strict'
const assert = require('node:assert/strict')
const { test } = require('node:test')
const fs = require('node:fs')
const path = require('node:path')
const sync = require('../deploy/sync-haos.cjs')
const root = path.resolve(__dirname, '..')
const read = file => fs.readFileSync(path.join(root, file), 'utf8').replace(/\r\n/g, '\n')

function fixture(t) {
  const tools = path.join(root, '.tools')
  if (!fs.existsSync(tools)) fs.mkdirSync(tools)
  assert.ok(fs.lstatSync(tools).isDirectory())
  const dir = fs.mkdtempSync(path.join(tools, 'test-deploy-'))
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }))
  const write = (name, text) => {
    const dest = path.join(dir, name)
    fs.mkdirSync(path.dirname(dest), { recursive: true })
    fs.writeFileSync(dest, text)
  }
  write('deploy/sync-haos.cjs', read('deploy/sync-haos.cjs'))
  for (const key of ['core/go.mod', 'core/go.sum', 'core/cmd/camera-hub/main.go',
    'web/index.html', 'web/embed.html', 'web/camera-hub-card.js', 'web/js/app.js']) write(key, 'new')
  for (const arch of ['amd64', 'arm64']) {
    write('camera_hub/bin/camera-hub-' + arch, 'old')
    write('.tools/haos-stage/bin/camera-hub-' + arch, 'new')
  }
  write('camera_hub/core/config.example.yaml', 'old')
  write('camera_hub/core/internal/api/auth_test.go', 'old')
  write('camera_hub/web/index.html', 'old')
  write('camera_hub/config.yaml', 'unchanged')
  const stage = path.join(dir, '.tools/haos-stage')
  return {
    dir, stage, write, api: require(path.join(dir, 'deploy/sync-haos.cjs')),
    get: key => fs.readFileSync(path.join(dir, key), 'utf8'),
  }
}

test('sync selects production sources only', () => {
  for (const name of ['core/go.mod', 'core/go.sum', 'core/internal/gb28181/bridge.go',
    'web/js/talk-worklet.js', 'web/js/views/preview.js', 'web/css/tokens.css', 'web/embed.html']) {
    assert.ok(sync.allowed(name), name)
  }
  for (const name of ['core/settings.json', 'core/config.yaml', 'core/internal/record/retention_test.go',
    'core/internal/.backup/main.go', 'core/internal/backup/main.go', 'web/injected.html',
    'web/js/secret.js', 'web/js/tokens.js', 'web/js/.hidden/app.js', 'web/js/app.test.js',
    'web/js/../credentials.js', 'web/js/config/auth.js', 'web/js/views/baby.js.bak',
    'web/js/tmp/debug.js', 'web/js/config.js', 'web/js/auth.log', 'web/js/recordings.mp4',
    'web/embed-demo.html']) {
    assert.equal(sync.allowed(name), false, name)
  }
})

test('a simulated package upgrade retains originals and skips local state', t => {
  const {stage, write, get, api} = fixture(t)
  write('core/internal/api/config.yaml', 'private')
  write('core/internal/api/private_test.go', 'test')
  write('web/js/credentials.js', 'private')
  const input = api.snapshot(stage)
  assert.ok(![...input.keys()].some(k => /private|credentials|yaml/.test(k)))
  const dirty = api.differences(stage, input)
  assert.deepEqual(dirty, ['core', 'web', 'bin/camera-hub-amd64', 'bin/camera-hub-arm64'])
  api.publish(stage, dirty)
  assert.equal(get('camera_hub/bin/camera-hub-arm64'), 'new')
  assert.equal(get('camera_hub/core/go.mod'), 'new')
  assert.equal(get('camera_hub/config.yaml'), 'unchanged')
  assert.equal(get('.tools/haos-stage/previous/web/index.html'), 'old')
  assert.equal(get('.tools/haos-stage/previous/core/internal/api/auth_test.go'), 'old')
  assert.equal(get('.tools/haos-stage/previous/bin/camera-hub-amd64'), 'old')
  for (const arch of ['amd64', 'arm64']) write('.tools/haos-check/bin/camera-hub-' + arch, 'new')
  assert.deepEqual(api.differences(path.join(stage, '..', 'haos-check'), input), [])
})

test('unexpected target files halt publication, and an incomplete swap rolls back', t => {
  const {stage, write, get, api} = fixture(t)
  const input = api.snapshot(stage)
  const dirty = api.differences(stage, input)
  write('camera_hub/web/settings.json', 'private')
  assert.throws(() => api.differences(stage, input), /Unexpected file/)
  fs.unlinkSync(path.join(stage, 'bin/camera-hub-arm64'))
  assert.throws(() => api.publish(stage, dirty), /ENOENT/)
  assert.equal(get('camera_hub/web/settings.json'), 'private')
  assert.equal(get('camera_hub/core/config.example.yaml'), 'old')
  assert.equal(get('camera_hub/bin/camera-hub-amd64'), 'old')
  assert.equal(get('camera_hub/bin/camera-hub-arm64'), 'old')
})

test('HAOS publish retries transient locks during swap and rollback, with a limit', t => {
  const {stage, get, api} = fixture(t)
  const dirty = api.differences(stage, api.snapshot(stage))
  const rename = fs.renameSync
  let initial = 0, locked = 0, restore = 0
  const fail = code => { throw Object.assign(new Error(code), {code}) }
  t.mock.method(fs, 'renameSync', (from, to) => {
    if (to === path.join(stage, 'previous/core') && ++initial === 1) fail('EPERM')
    if (from === path.join(stage, 'web')) { locked++; fail('EBUSY') }
    if (from === path.join(stage, 'previous/core') && ++restore === 1) fail('EBUSY')
    return rename(from, to)
  })
  assert.throws(() => api.publish(stage, dirty), {code: 'EBUSY'})
  assert.equal(initial, 2)
  assert.equal(restore, 2)
  assert.equal(locked, 5)
  assert.equal(get('camera_hub/core/config.example.yaml'), 'old')
  assert.equal(get('camera_hub/web/index.html'), 'old')
  assert.equal(get('.tools/haos-stage/web/index.html'), 'new')
})

test('source and destination directory links cannot escape the package', t => {
  const {dir, stage, api} = fixture(t)
  const input = api.snapshot(stage)
  const link = dest => fs.symlinkSync(path.join(dir, 'core'), path.join(dir, dest), 'junction')
  link('camera_hub/web/link')
  assert.throws(() => api.differences(stage, input), /links or special/)
  link('web/js/link')
  assert.throws(() => api.snapshot(stage), /links or special/)
})

test('both bundled relay binaries match their declared architecture, features and checksum', () => {
  sync.verifyRelay()
  assert.throws(() => sync.verifyELF(Buffer.alloc(64), 'amd64'), /ELF64/)
  const amd = fs.readFileSync(path.join(root, 'camera_hub/bin/go2rtc-amd64')).subarray(0, 64)
  assert.throws(() => sync.verifyELF(amd, 'arm64'), /ELF64/)
})

test('Docker isolates broadcast data from the recording mount and the relay', () => {
  const [relay, core] = read('deploy/docker/docker-compose.yml').split('\n  camera-hub:\n')
  assert.doesNotMatch(relay, /BROADCAST_PATH|broadcast-media/)
  assert.ok(core.includes('${BROADCAST_PATH:-broadcast-media}:/data/broadcast-media'))
  assert.match(core, /^volumes:\n  broadcast-media:/m)
  assert.match(read('deploy/docker/Dockerfile'), /chown hub:hub \/data\/broadcast-media/)
  assert.match(read('deploy/docker/start-core.sh'), /-broadcast-dir \/data\/broadcast-media/)
  assert.match(read('deploy/docker/fnos.sh'), /test -w \/data\/broadcast-media/)
})

test('HAOS boots without Supervisor API access or the optional AI dependency set', () => {
  const run = read('camera_hub/run.sh')
  const image = read('camera_hub/Dockerfile')
  assert.match(image, /^ARG BUILD_FROM=\S+/m)
  assert.doesNotMatch(image,/py3-opencv|py3-numpy/)
  assert.match(run,/\/data\/options\.json/)
  assert.doesNotMatch(run,/bashio::|with-contenv bashio/)
  assert.match(run,/read_option 'local_ai' 'false'[\s\S]+apk add --no-cache python3 py3-opencv py3-numpy/)
  assert.match(read('camera_hub/config.yaml'),/local_ai: "bool\?"/)
  assert.ok(read('camera_hub/.dockerignore').includes('!vision/worker.py'))
})

test('HAOS uses one manifest and the Xiaomi relay cannot read recordings or block core startup', () => {
  assert.ok(!fs.existsSync(path.join(root, 'deploy/haos-addon/config.yaml')))
  const config = read('camera_hub/config.yaml')
  assert.match(config, /^slug: "camera_hub"$/m)
  assert.match(config, /^init: false$/m)
  const run = read('camera_hub/run.sh')
  assert.match(run, /CONF_DIR="\/data\/camera-hub"/)
  for (const file of ['go2rtc.yaml', 'config.yaml']) assert.ok(run.includes('if [ ! -f "$' + '{CONF_DIR}/' + file + '" ]; then'))
  assert.doesNotMatch(run, /chown\s+-R/)
  const [relay, core] = read('deploy/docker/docker-compose.yml').split('\n  camera-hub:\n')
  assert.doesNotMatch(relay, /RECORDING_PATH|RECORD_PATH|:\/record\b|\/data\/recordings/)
  assert.doesNotMatch(core, /depends_on:\s+go2rtc:/)
  assert.match(core, /RECORDING_PATH.*:\/data\/recordings"/)
  assert.match(read('camera_hub/relay-local.yaml'), /listen: "127\.0\.0\.1:1984"/)
  for (const [prefix, dockerfile] of [['', 'deploy/docker/Dockerfile'], ['camera_hub/', 'camera_hub/Dockerfile']]) {
    const rules = read(prefix + '.dockerignore').split('\n').filter(s => s && !s.startsWith('#'))
    assert.equal(rules[0], '**')
    assert.ok(rules.includes('!web/js/**/*.js'))
    assert.ok(rules.includes('**/.*/**'))
    assert.ok(rules.includes('**/*.test.js'))
    assert.ok(rules.includes('**/credentials.js'))
    assert.ok(!rules.some(r => r.startsWith('!') && /(?:^|\/)(?:config\.yaml|devices\.json|.*\.(?:log|mp4))$/.test(r)))
    const context = prefix ? '' : 'camera_hub/'
    for (const file of ['go2rtc.sha256', 'THIRD_PARTY_LICENSES.txt', 'relay-local.yaml']) {
      assert.ok(rules.includes('!' + context + file))
    }
    assert.match(read(dockerfile), /sha256sum -c -/)
    assert.match(read(dockerfile), /COPY .*THIRD_PARTY_LICENSES\.txt/)
  }
})
