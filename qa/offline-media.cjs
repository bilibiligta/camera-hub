/* 可选的离线媒体集成验证。只启动环回地址，关闭公网 ICE。
 * 在项目 .tools/record-integration 下准备 camera-hub、go2rtc 和 rtc 接收程序 client。
 * 编译接收程序时从本地 go2rtc 源码目录运行
 * go build -mod=readonly -o <项目>/.tools/record-integration/client <项目>/qa/rtc-receiver.go
 * 在 .tools/ffmpeg 下放置 ffmpeg、ffprobe。Windows 的四个程序及接收程序需有 .exe 后缀。
 * 在项目根目录运行 node qa/offline-media.cjs，要求 Node.js 20+ 且本机 8554 端口空闲。
 * 测试只使用独立临时目录和生成的输入，不需要任何真机凭据。
 */
const {spawn,spawnSync}=require('node:child_process')
const assert=require('node:assert/strict')
const fs=require('node:fs')
const path=require('node:path')
const crypto=require('node:crypto')
const net=require('node:net')
const root=path.resolve(__dirname, '../.tools/record-integration')
const suffix=process.platform==='win32'?'.exe':''
const binName=(base,name)=>path.join(base,name+suffix)
const run=fs.mkdtempSync(path.join(root,'test-'))
const bin=path.resolve(root,'../ffmpeg')
const env={...process.env,PATH:bin+path.delimiter+process.env.PATH,TEMP:run,TMP:run}
for (const n of Object.keys(env)) if (/^CAMERA_HUB_|^FFREPORT$/i.test(n)) delete env[n]
const children=[]
const delay=ms=>new Promise(r=>setTimeout(r,ms))
let base,token
async function slot(port=0) {
 return await new Promise((ok,fail)=>{
   const server=net.createServer()
   server.once('error',fail)
   server.listen({host:'127.0.0.1',port},()=>{const n=server.address().port;server.close(()=>ok(n))})
 })
}
function start(file,args){
 if (!fs.existsSync(file)) throw new Error('缺少测试程序 '+path.basename(file))
 const child=spawn(file,args,{windowsHide:true,cwd:run,env,stdio:['ignore','pipe','pipe']})
 children.push(child)
 child.out=''
 for(const io of [child.stdout,child.stderr]) io.on('data',b=>child.out=(child.out+b).slice(-1300))
 return child
}
async function check(fn,ms=12000){
 const end=Date.now()+ms
 while(Date.now()<end){
   let good
   try{good=await fn()}catch{}
   if(good)return good
   await delay(300)
 }
 throw new Error('timed out waiting for '+String(fn).slice(0,110))
}
async function api(method,url,data){
 const res=await fetch(base+url,{method,headers:{'Content-Type':'application/json',...(token?{Authorization:'Bearer '+token}:{})},body:data&&JSON.stringify(data),signal:AbortSignal.timeout(22000)})
 const value=await res.json()
 if(!res.ok) throw new Error(method+' '+url+' HTTP '+res.status+' '+value.error)
 return value
}
async function test(){
 const rtsp=await slot(8554), web=await slot(), relay=await slot()
 base='http://127.0.0.1:'+web+'/api/v1'
 const relayBase='http://127.0.0.1:'+relay
 const rtspSource='rtsp://127.0.0.1:'+rtsp+'/synthetic?video&audio'
 fs.writeFileSync(path.join(run,'relay.yaml'),[
 'app:', '  modules: [api, ws, rtsp, webrtc, mp4, http]',
 'api:', '  listen: "127.0.0.1:'+relay+'"',
 'rtsp:', '  listen: "127.0.0.1:'+rtsp+'"',
 'webrtc:', '  listen: ""', '  ice_servers: []', '  filters:', '    loopback: true', '    ips: ["127.0.0.1"]', '    networks: ["udp4"]',
 'streams:', '  synthetic: []', ''
 ].join('\n'))
 fs.writeFileSync(path.join(run,'hub.yaml'),[
 'server:', '  listen: "127.0.0.1:'+web+'"','  write_timeout_ms: 30000',
 'go2rtc:','  enabled: true','  api_url: "'+relayBase+'"',
 'record:','  dir: "recordings"','  audio: false','  days: 1','  max_gb: 1','  segment_seconds: 2','  motion_record_seconds: 3',
 'auth:', '  user_file: "auth.json"','  pbkdf2_iterations: 10000',
 'devices_file: "devices.json"','settings_file: "settings.json"','embed_token_file: "embed.json"', ''
 ].join('\n'))
 start(binName(root,'go2rtc'),['-c','relay.yaml'])
 await check(async()=> (await fetch(relayBase+'/api/streams')).ok)
 start(binName(bin,'ffmpeg'),['-nostdin','-hide_banner','-loglevel','error','-re','-f','lavfi','-i','testsrc2=size=320x240:rate=20','-f','lavfi','-i','sine=frequency=440:sample_rate=8000','-c:v','libx264','-preset','ultrafast','-tune','zerolatency','-profile:v','baseline','-g','20','-pix_fmt','yuv420p','-c:a','pcm_mulaw','-ar','8000','-ac','1','-rtsp_transport','tcp','-f','rtsp',rtspSource])
 await check(async()=> (await (await fetch(relayBase+'/api/streams')).json()).synthetic.producers?.length)
 start(binName(root,'camera-hub'),['-config','hub.yaml','-web',path.resolve(root,'../../web')])
 await check(async()=> (await fetch(base+'/devices')).status===503)
 const user={username:'offline-test',password:crypto.randomBytes(25).toString('hex')}
 await api('POST','/setup',user)
 token=(await api('POST','/auth/session',user)).token
 assert(token)
 const id='synthetic-hub'
 await api('POST','/devices',{id,name:'Generated test camera',protocol:'rtsp',rtsp_url:rtspSource,preview_mode:'always',enabled:true,capabilities:{record:true,audio:true,events:true}})
 const devices=await api('GET','/devices')
 assert.equal(devices.length,1)
 assert.equal(devices[0].stream_ready,true,devices[0].stream_error)
 await check(async()=> (await (await fetch(relayBase+'/api/streams')).json())[id]?.consumers?.length)
 console.log('PASS account, device registration, RTSP source and warm video consumer')
 const mute=spawnSync(process.execPath,[path.resolve(root,'../../qa/player.test.cjs')],{cwd:run,env,windowsHide:true,encoding:'utf8'})
 assert.equal(mute.status,0,mute.stderr)
 console.log('PASS muted-by-default and local unmute (mock player)')
 const handshake=spawnSync(binName(root,'client'),[String(web)],{cwd:run,env,windowsHide:true,encoding:'utf8',timeout:50000,input:token})
 assert.equal(handshake.status,0,handshake.stderr)
 assert.match(handshake.stdout,/video\/H264/i)
 assert.match(handshake.stdout,/audio\/PCMU/i)
 console.log('PASS WebRTC via hub SDP and real audio/video packets',handshake.stdout.trim().replaceAll('\n',' / '))
 await api('POST','/safety',{key:'record',enabled:true})
 await api('POST','/record/'+id,{audio:false})
 assert.equal((await api('GET','/record/status'))[id].recording,true)
 await delay(3600)
 await api('DELETE','/record/'+id)
 assert.equal((await api('GET','/record/status'))[id].recording,false)
 const files=await api('GET','/recordings')
 assert(files.length>=2,'expected at least two MP4 segments')
 for(const f of files){
   assert.equal(f.device_id,id)
   const url=base+'/recordings/'+id+'/'+f.name
   assert.equal((await fetch(url)).status,401)
   const partial=await fetch(url,{headers:{Authorization:'Bearer '+token,Range:'bytes=0-15'}})
   assert.equal(partial.status,206)
   assert.equal((await partial.arrayBuffer()).byteLength,16)
   const full=await fetch(url+'?download=1',{headers:{Authorization:'Bearer '+token}})
   assert.match(full.headers.get('content-disposition'),/^attachment/i)
   const media=Buffer.from(await full.arrayBuffer())
   assert.equal(media.length,f.size)
   const out=spawnSync(binName(bin,'ffprobe'),['-v','error','-show_entries','stream=codec_type','-of','csv=p=0','-i','pipe:0'],{cwd:run,env,windowsHide:true,encoding:'utf8',input:media})
   assert.equal(out.stdout.trim(),'video')
   const decode=spawnSync(binName(bin,'ffmpeg'),['-v','error','-xerror','-i','pipe:0','-f','null','-'],{cwd:run,env,windowsHide:true,encoding:'utf8',input:media})
   assert.equal(decode.status,0,decode.stderr)
 }
 console.log('PASS recording, stop, authenticated Range, download, muted MP4 decode',files.length)
 await api('POST','/safety',{key:'automation',enabled:true})
 await api('POST','/algorithms',{enabled:true,model:'local-motion',confidence:0.01,action:'notify'})
 await check(async()=> (await api('GET','/events/list')).some(e=>e.device_id===id&&e.type==='motion'),25000)
 console.log('PASS motion event')
 await check(async()=> (await api('GET','/record/status'))[id]?.kind==='motion',10000)
 await check(async()=> !(await api('GET','/record/status'))[id]?.kind,20000)
 console.log('PASS motion-triggered record + timeout')
 await api('POST','/algorithms',{enabled:true,model:'local-sound',confidence:0.01,action:'notify'})
 await check(async()=> (await api('GET','/events/list')).some(e=>e.device_id===id&&e.type==='sound'),25000)
 console.log('PASS sound event')
 await api('POST','/algorithms',{enabled:false,model:'local-sound',confidence:0.01,action:'notify'})
 await api('PUT','/record/plans/'+id,{schedule:{days:[0,1,2,3,4,5,6],enabled:true,start:'00:00',end:'00:00'}})
 await check(async()=> (await api('GET','/record/status'))[id].recording,21000)
 assert.equal((await api('GET','/record/status'))[id].kind,'schedule')
 await api('POST','/safety',{key:'record',enabled:false})
 assert.equal((await api('GET','/record/status'))[id].recording,false)
 console.log('PASS scheduled recording and global stop')
}
test().catch(e=>{
 console.error(e.message,e.stack.split('\n').slice(1,4).join('\n'))
 for(const child of children) console.error(path.basename(child.spawnfile),child.exitCode,child.out)
 process.exitCode=1
}).finally(async()=>{
 if(token)await api('POST','/safety/stop',{}).catch(()=>{})
 for(const child of children.reverse()){
   if(child.exitCode!==null||child.signalCode!==null)continue
   const stopped=new Promise(done=>child.once('exit',done))
   child.kill()
   await stopped
 }
 // 仅清理本次 mkdtemp 创建的目录，避免累计媒体和临时账号数据。
 const completed=fs.realpathSync(run)
 if(path.dirname(completed)===fs.realpathSync(root)&&/^test-[A-Za-z0-9]{6}$/.test(path.basename(completed))) {
   fs.rmSync(completed,{recursive:true,maxRetries:4,retryDelay:250})
 }
})
