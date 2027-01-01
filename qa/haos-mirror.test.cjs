const test = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const os = require('node:os')
const {spawnSync} = require('node:child_process')
const docker = fs.readFileSync(path.join(__dirname,'../camera_hub/Dockerfile'),'utf8').replace(/\\\r?\n/g,' ')
const block = docker.slice(docker.indexOf('install_deps()'),docker.indexOf('mkdir -p /data;')).replace('repos=/etc/apk/repositories','repos=./repositories')
const sh = process.platform === 'win32' ? path.join(process.env.ProgramFiles,'Git','bin','bash.exe') : 'sh'
for (const [okAt,host] of [[1,'dl-cdn.alpinelinux.org'],[2,'mirrors.ustc.edu.cn'],[3,'mirrors.tuna.tsinghua.edu.cn'],[4,null],[0,'custom.invalid']]) {
  test('HAOS signed APK source fallback '+okAt, t=>{
    assert.ok(block.startsWith('install_deps()'))
    assert.doesNotMatch(block,/allow-untrusted|no-check-certificate|http:\/\//)
    const dir=fs.mkdtempSync(path.join(os.tmpdir(),'apk-fixture-'))
    t.after(()=>fs.rmSync(dir,{recursive:true,force:true}))
    const repo=path.join(dir,'repositories')
    const contents=domain=>['main','community'].map(k=>'https://'+domain+'/alpine/v3.24/'+k+'\n').join('')+'# keep\n'
    fs.writeFileSync(repo,contents(okAt===0?host:'dl-cdn.alpinelinux.org'))
    const r=spawnSync(sh,['-ec','n=0; apk() { n=$((n+1)); echo attempt; test "$n" = '+okAt+'; }; '+block],{cwd:dir,encoding:'utf8'})
    assert.equal(r.status,okAt>=1&&okAt<=3?0:1)
    assert.equal((r.stdout.match(/attempt/g)||[]).length,Math.max(1,Math.min(okAt,3)))
    if(host) assert.equal(fs.readFileSync(repo,'utf8'),contents(host))
  })
}
