#!/usr/bin/env node
// Build a clean snapshot first. Only --write may replace the bundled copies.
'use strict'
const fs = require('node:fs')
const path = require('node:path')
const { createHash } = require('node:crypto')
const { execFileSync } = require('node:child_process')
const root = path.resolve(__dirname, '..')
const addon = path.join(root, 'camera_hub')
const tools = path.join(root, '.tools')
const machines = { amd64: 62, arm64: 183 }
const targets = ['core', 'web', ...Object.keys(machines).map(a => 'bin/camera-hub-' + a)]
const legacy = new Set([
  'core/.gitignore', 'core/config.example.yaml', 'core/internal/algorithm/reminder_test.go',
  'core/internal/api/auth_test.go', 'core/internal/api/devices_test.go',
  'core/internal/api/settings_test.go', 'core/internal/control/actuator_test.go',
  'core/internal/control/egress_test.go', 'core/internal/control/safety_test.go',
  'core/internal/protocol/xiaomi_test.go',
])

function allowed(file) {
  if (/^(?:core\/go\.(?:mod|sum)|core\/third_party\/gb28181-go\/(?:go\.(?:mod|sum)|LICENSE|UPSTREAM\.md)|web\/(?:index\.html|embed\.html|camera-hub-card\.js))$/.test(file)) return true
  if (/\/(?:tests?|backups?|tmp|logs?|secrets?|credentials|config|data)\//i.test(file)) return false
  if (/\/(?:config|tokens?|credentials?|secrets?|passwords?)\.js$|_test\.(?:js|go)$/i.test(file)) return false
  return /^core\/(?:cmd|internal|third_party\/gb28181-go)\/(?:[\w-]+\/)*[\w-]+\.go$/.test(file) ||
    /^web\/(?:css\/[\w-]+\.css|js\/(?:[\w-]+\/)*[\w-]+\.js)$/.test(file)
}

function stat(file) {
  const s = fs.lstatSync(file, { throwIfNoEntry: false })
  if (s && !(s.isFile() || s.isDirectory())) throw new Error('Refusing links or special files in package paths')
  return s
}

function mkdir(dir) {
  if (!stat(dir)) fs.mkdirSync(dir, { mode: 0o700 })
  if (!stat(dir).isDirectory()) throw new Error('Expected a package directory')
  return dir
}

function read(file) {
  if (!stat(file)?.isFile()) throw new Error('Missing package file: ' + path.basename(file))
  return fs.readFileSync(file)
}

function *files(base, rel, source = false) {
  const dir = path.join(base, rel)
  if (!stat(dir)?.isDirectory()) throw new Error('Expected a package directory: ' + rel)
  for (const name of fs.readdirSync(dir).sort()) {
    const key = rel + '/' + name
    if (source && (name.startsWith('.') || /^(?:tests?|backups?|tmp|logs?|secrets?|credentials|config|data)$/i.test(name))) continue
    if (stat(path.join(base, key)).isDirectory()) {
      if (source && rel === 'core' && !['cmd', 'internal', 'third_party'].includes(name)) continue
      if (source && rel === 'web' && !['css', 'js'].includes(name)) continue
      yield *files(base, key, source)
    } else if (!source || allowed(key)) yield key
  }
}

function snapshot(stage) {
  const inputs = new Map()
  for (const dir of ['core', 'web']) {
    for (const key of files(root, dir, true)) {
      const bytes = read(path.join(root, key)).toString('utf8').replace(/\r\n/g, '\n')
      inputs.set(key, bytes)
      const dest = path.join(stage, key)
      fs.mkdirSync(path.dirname(dest), { recursive: true })
      fs.writeFileSync(dest, bytes)
    }
  }
  for (const key of ['core/go.mod', 'core/go.sum', 'core/cmd/camera-hub/main.go',
    'web/index.html', 'web/embed.html', 'web/camera-hub-card.js', 'web/js/app.js']) {
    if (!inputs.has(key)) throw new Error('Missing source: ' + key)
  }
  return inputs
}

function verifyELF(bytes, arch) {
  if (bytes.length < 64 || bytes.readUInt32BE(0) !== 0x7f454c46 ||
      bytes[4] !== 2 || bytes[5] !== 1 || bytes.readUInt16LE(18) !== machines[arch]) {
    throw new Error('Expected a Linux ELF64 binary for ' + arch)
  }
}

function verifyRelay() {
  if (!stat(addon)?.isDirectory() || !stat(path.join(addon, 'bin'))?.isDirectory()) throw new Error('Missing add-on')
  const sums = read(path.join(addon, 'go2rtc.sha256')).toString().trim().split(/\r?\n/).sort()
  const expected = []
  for (const arch of Object.keys(machines)) {
    const name = 'go2rtc-' + arch
    const bytes = read(path.join(addon, 'bin', name))
    verifyELF(bytes, arch)
    for (const marker of ['internal/multitrans.Init', 'internal/xiaomi.Init', 'api/xiaomi/motor',
      'internal/ffmpeg.Init', 'internal/webrtc.Init', 'internal/rtsp.Init']) {
      if (!bytes.includes(marker)) throw new Error(name + ' lacks ' + marker)
    }
    expected.push(createHash('sha256').update(bytes).digest('hex') + '  ' + name)
  }
  if (sums.join('\n') !== expected.sort().join('\n')) throw new Error('go2rtc checksums do not match')
}

function build(stage, inputs) {
  const cwd = path.join(stage, 'core')
  // Use only project-local caches and pre-fetched modules. Never download a toolchain.
  const requested = path.resolve(process.env.GOPATH || path.join(tools, 'go'))
  const base = mkdir(path.dirname(requested) === tools ? requested : path.join(tools, 'go'))
  const env = {
    PATH: process.env.PATH, SystemRoot: process.env.SystemRoot, PATHEXT: process.env.PATHEXT,
    HOME: base, USERPROFILE: base, APPDATA: base, LOCALAPPDATA: base,
    TMP: stage, TEMP: stage, TMPDIR: stage, GOTMPDIR: stage,
    GOENV: 'off', GOWORK: 'off', GOTOOLCHAIN: 'local', GOTELEMETRY: 'off',
    GOCACHE: mkdir(path.join(tools, 'gocache')), GOPATH: base, GOPROXY: 'off',
    GOOS: 'linux', CGO_ENABLED: '0',
  }
  const go = (...args) => execFileSync('go', args, { cwd, env, windowsHide: true, encoding: 'utf8' })
  const version = inputs.get('core/go.mod').match(/^toolchain\s+(\S+)/m)?.[1]
  if (!version || go('env', 'GOVERSION').trim() !== version) throw new Error('Required Go toolchain: ' + version)
  const notices = read(path.join(addon, 'THIRD_PARTY_LICENSES.txt')).toString()
  mkdir(path.join(stage, 'bin'))
  for (const arch of Object.keys(machines)) {
    env.GOARCH = arch
    const out = path.join(stage, 'bin', 'camera-hub-' + arch)
    go('build', '-mod=readonly', '-trimpath', '-buildvcs=false', '-ldflags=-s -w -buildid=', '-o', out, './cmd/camera-hub')
    verifyELF(read(out), arch)
    for (const bin of [out, path.join(addon, 'bin', 'go2rtc-' + arch)]) {
      for (const [, name, v] of go('version', '-m', bin).matchAll(/^\s*dep\s+(\S+)\s+(\S+)/gm)) {
        if (!notices.includes(name + '@' + v + ' / ')) throw new Error('Update third-party notices for ' + name)
      }
    }
    console.log('Verified linux/' + arch)
  }
}

function differences(stage, inputs) {
  const dirty = new Set()
  for (const dir of ['core', 'web']) {
    const seen = new Set()
    if (stat(path.join(addon, dir))) {
      for (const key of files(addon, dir)) {
        if (!inputs.has(key) && !legacy.has(key)) throw new Error('Unexpected file in add-on ' + dir + '. Move it aside before syncing.')
        seen.add(key)
        if (legacy.has(key) || read(path.join(addon, key)).toString().replace(/\r\n/g, '\n') !== inputs.get(key)) dirty.add(dir)
      }
    }
    for (const key of inputs.keys()) if (key.startsWith(dir + '/') && !seen.has(key)) dirty.add(dir)
  }
  for (const key of targets.slice(2)) {
    const dest = path.join(addon, key)
    if (!stat(dest) || !read(dest).equals(read(path.join(stage, key)))) dirty.add(key)
  }
  return [...dirty]
}

// Windows can briefly hold a directory open after a build. Keep the CLI
// synchronous and retry only lock-like errors, for at most 750 ms per move.
function renamePackageEntry(from, to) {
  for (let attempt = 0; ; attempt++) {
    try {
      return fs.renameSync(from, to)
    } catch (err) {
      if (attempt >= 4 || !['EPERM', 'EBUSY'].includes(err.code)) throw err
      Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 50 * 2 ** attempt)
    }
  }
}

// Keep the original files, including legacy tests, under the private staging directory.
function publish(stage, keys) {
  const backup = mkdir(path.join(stage, 'previous'))
  mkdir(path.join(backup, 'bin'))
  const undo = []
  try {
    for (const key of keys) {
      if (!targets.includes(key)) throw new Error('Unexpected publication target')
      const dest = path.join(addon, key)
      const prior = path.join(backup, key)
      const next = path.join(stage, key)
      if (stat(dest)) {
        renamePackageEntry(dest, prior)
        undo.push([prior, dest])
      }
      renamePackageEntry(next, dest)
      undo.push([dest, next])
    }
  } catch (error) {
    for (const [from, to] of undo.reverse()) renamePackageEntry(from, to)
    throw error
  }
}

function main([mode = '--check', ...other]) {
  if (other.length || !['--write', '--dry-run', '--check'].includes(mode)) throw new Error('Use --check, --dry-run or --write')
  verifyRelay()
  const stage = fs.mkdtempSync(path.join(mkdir(tools), 'haos-'))
  try {
    const inputs = snapshot(stage)
    build(stage, inputs)
    const dirty = differences(stage, inputs)
    if (!dirty.length) return console.log('HAOS package matches the sources')
    console.log('Out of date: ' + dirty.join(', '))
    if (mode === '--check') process.exitCode = 1
    if (mode === '--write') {
      publish(stage, dirty)
      console.log('Updated package. Original files: ' + path.relative(root, path.join(stage, 'previous')))
    }
  } finally {
    if (!fs.existsSync(path.join(stage, 'previous'))) fs.rmSync(stage, { recursive: true, force: true })
    else console.log('Retained staging directory: ' + path.relative(root, stage))
  }
}
if (require.main === module) main(process.argv.slice(2))
module.exports = { allowed, verifyELF, verifyRelay, snapshot, differences, publish }
