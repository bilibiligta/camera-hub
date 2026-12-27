'use strict'
const assert = require('node:assert/strict')
const { test } = require('node:test')
const fs = require('node:fs')
const path = require('node:path')
const { check, originalFiles } = require('../deploy/check-requirements.cjs')
const read = name => fs.readFileSync(path.resolve(__dirname, '..', name))
const publicOnly = name => name.startsWith('docs/local-requirements/') ? null : read(name)

test('requirements baseline and all 63 lines remain indexed across platforms', () => {
  const result = check(name => {
    const data = publicOnly(name)
    return data && Buffer.from(data.toString().replace(/\r?\n/g, '\r\n'))
  })
  assert.equal(result.lines, 63)
  assert.equal(result.privateCount, 0)
  assert.equal(result.revisions >= 13, true)
  assert.throws(() => check(name => name === 'docs/REQUIREMENTS_HISTORY.md'
    ? Buffer.from(read(name).toString().replace('U12 ·', 'U12 !')) : publicOnly(name)), /REQUIREMENTS_HISTORY/)
  assert.match(read('.gitignore').toString(), /^\/docs\/local-requirements\/\r?$/m)
})

test('private evidence is required on the source machine and never echoed on error', () => {
  assert.throws(() => check(publicOnly, true), /original.txt/)
  const changed = name => name === originalFiles[0].path ? Buffer.from('private sample') : publicOnly(name)
  assert.throws(() => check(changed), err => /original.txt/.test(err.message) && !err.message.includes('private sample'))
})

test('changed product text, missing history or damaged recovery instructions fail', () => {
  for (const name of ['docs/PRODUCT_REQUIREMENTS.md', 'docs/REQUIREMENTS_HISTORY.md', 'AGENTS.md']) {
    assert.throws(() => check(file => file === name ? Buffer.from('modified') : publicOnly(file)), new RegExp(name))
  }
})

test('local source files are checked when present, without requiring them in CI', () => {
  const available = originalFiles.filter(file => fs.existsSync(path.resolve(__dirname, '..', file.path)))
  assert.equal(check(undefined, available.length > 0).privateCount, available.length)
})
