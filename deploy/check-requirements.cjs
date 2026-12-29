'use strict'

// Only public, redacted requirements and digests travel with the repository.
// Never print or normalize the private source bytes.
const fs = require('node:fs')
const path = require('node:path')
const { createHash } = require('node:crypto')
const digest = content => createHash('sha256').update(content).digest('hex')
const originalFiles = [
  { path: 'docs/local-requirements/original.txt', hash: '48ec7260645454295a97b5a7691f878d736b6214e915e22d1c4c1ee2103b7074' },
  { path: 'docs/local-requirements/2026-12-25.txt', hash: '489f0c3cb71486038504f51594b650b77fe36eab687164d3f19985d858299f57' },
  { path: 'docs/local-requirements/2026-12-27-original.txt', hash: '8d01541fcf9a6f792aa93ecd86c282861b3ed6965ae62a1d840a45aeffeb3c7d' },
  { path: 'docs/local-requirements/2026-12-27.txt', hash: '42ae925e14ba3b37a627c57d36405058f92e1b9286646386131d8c982a6f8ab7' },
  { path: 'docs/local-requirements/2026-12-27-gb.txt', hash: 'f7cf7b24a29447fc78054847e2f0a19bc708121818f2b92b2f32de474c40fec8' },
  { path: 'docs/local-requirements/2026-12-28.txt', hash: 'de0df7d1316d76ac2892de5543a43bae7cf5ce24f2a4b13c447362782b519194' }
]
const product = 'docs/PRODUCT_REQUIREMENTS.md'
const history = 'docs/REQUIREMENTS_HISTORY.md'
const baseDigest = '0e0a549f3c31dbb5baaccf349033db33de16b46b7f6be6fb43a7c951895adf61'
const firstSeven = '3cee6ac08661dbcbe2f35852e1f72892d8ac1641a910e6b5518c94b9760dd6ec'

function readFile(name) {
  try { return fs.readFileSync(path.resolve(__dirname, '..', name)) } catch (err) {
    if (err.code === 'ENOENT') return null
    throw new Error('无法读取 ' + name)
  }
}

function check(read = readFile, local = false) {
  function requireMatch(ok, name) {
    if (!ok) throw new Error(name + ' 缺失或与留存记录不符。请核对原始来源及 Git 历史，保留当前内容。')
  }
  const contents = name => (read(name) || '').toString().replace(/\r\n/g, '\n')
  const base = contents(product)
  requireMatch(digest(base) === baseDigest, product)
  const covered = base.split('## 附件覆盖索引')[1]
  let lines = 0
  for (const [, start, end] of covered.matchAll(/^\| (\d+)(?:–(\d+))? /gm)) {
    requireMatch(+start === lines + 1 && +(end || start) >= +start, product)
    lines = +(end || start)
  }
  requireMatch(lines === 63, product)
  const log = contents(history)
  const revisions = log.split('\n').filter(row => row.startsWith('| U'))
  requireMatch(digest(revisions.slice(0, 7).join('\n')) === firstSeven, history)
  requireMatch(digest(revisions.slice(0, 13).join('\n')) === 'd2a1e21ee86afed18a546a16caa7c472c8802d71b6418a5c847c202b7ab6553b', history)
  requireMatch(revisions[13]?.includes('GB28181') && revisions[13].includes('ONVIF'), history)
  revisions.forEach((row, index) => requireMatch(row.startsWith('| U' + String(index + 1).padStart(2, '0') + ' '), history))
  const instructions = contents('AGENTS.md')
  for (const marker of [product, history, 'node deploy/check-requirements.cjs --local', '上下文压缩', '并行']) {
    requireMatch(instructions.includes(marker), 'AGENTS.md')
  }
  let privateCount = 0
  for (const file of originalFiles) {
    requireMatch(log.includes(file.hash), history)
    const data = read(file.path)
    if (!data && !local) continue
    requireMatch(data && digest(data) === file.hash, file.path)
    privateCount++
  }
  requireMatch(privateCount === 0 || privateCount === originalFiles.length, 'docs/local-requirements/')
  return { lines, revisions: revisions.length, privateCount }
}

module.exports = { check, originalFiles }
if (require.main === module) {
  try {
    if (process.argv.slice(2).some(arg => arg !== '--local')) throw new Error('用法 node deploy/check-requirements.cjs [--local]')
    const result = check(undefined, process.argv.includes('--local'))
    const localStatus = result.privateCount ? '本机原文和补充校验一致' : '未提供本机原文，仅核验脱敏基准'
    console.log('需求校验通过，覆盖 ' + result.lines + ' 行，' + result.revisions + ' 条修订，' + localStatus)
  } catch (err) {
    console.error(err.message)
    process.exitCode = 1
  }
}
