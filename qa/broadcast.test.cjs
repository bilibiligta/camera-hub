const test=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const vm=require('node:vm');
const CH={ui:{},store:{state:{devices:[],settings:{}},PROTOCOL_LABELS:{}},router:{register(n,v){this.view=v}}};
vm.runInNewContext(fs.readFileSync('web/js/views/broadcast.js','utf8'),{window:{CH}});
test('broadcast PCM encoder emits mono 8 kHz PCMA and 200 ms packets',()=>{
 const mono=new Float32Array([0,0.999,-0.999,0]);
 const encoded=CH.Broadcast.encode({numberOfChannels:1,length:4,getChannelData:()=>mono},8000);
 assert.deepEqual(Array.from(encoded),[0xd5,0xaa,0x2a,0xd5]);
 const stereo=[new Float32Array([0.5,0.5]),new Float32Array([-0.5,-0.5])];
 const mixed=CH.Broadcast.encode({numberOfChannels:2,length:2,getChannelData:i=>stereo[i]},8000);
 assert.deepEqual(Array.from(mixed),[0xd5,0xd5]);
});
test('broadcast packets preserve G.711 frame boundaries',()=>{
 const source=new Uint8Array(1801);source.fill(0x44);
 const parts=CH.Broadcast.chunks(source);
 assert.deepEqual(Array.from(parts,p=>p.length),[1600,320]);
 assert.equal(parts.flatMap(p=>Array.from(p)).filter(x=>x===0x44).length,1801);
 assert.equal(parts[1][319],0xd5);
});


test('stereo with identical channels preserves mono gain',()=>{
 const pcm=new Float32Array([0.75,-0.75]);
 const encode=numberOfChannels=>CH.Broadcast.encode({numberOfChannels,length:2,getChannelData:()=>pcm},8000);
 assert.deepEqual(encode(2),encode(1));
});

test('broadcast submits an immediate durable task instead of streaming from the page',async()=>{
 const elements={},calls=[];
 const document={
  getElementById(id){return elements[id]??={addEventListener(event,cb){this[event]=cb}};},
  querySelectorAll(){return [{value:'a'},{value:'b'}]}
 };
 class AudioContext {
  async decodeAudioData(){return {length:160,sampleRate:8000,numberOfChannels:1,getChannelData:()=>new Float32Array(160)}}
  async close(){}
 }
 const hub={router:{register(n,v){this.view=v}},ui:{esc:String,fmtSize:String},auth:{requireAdmin:()=>true},
  store:{state:{devices:[]}},api:{
   async uploadMedia(file){return {ok:true,data:{item:{id:'stored-'+file.name}}}},
   async createBroadcastTask(payload){calls.push(payload);return {ok:true,data:{item:{id:'task-1'}}}},
   async mediaLibrary(){return {items:[]}}, async broadcastTasks(){return {items:[]}}
  }};
 vm.runInNewContext(fs.readFileSync('web/js/views/broadcast.js','utf8'),{window:{CH:hub,AudioContext},AudioContext,AbortController,document,setTimeout,clearTimeout});
 hub.router.view.mount();
 const input=elements['broadcast-files'];
 input.files=['intro.wav','body.wav'].map(name=>({name,size:10,arrayBuffer:async()=>new ArrayBuffer(10)}));input.change();
 await elements['broadcast-start'].click();
 assert.equal(calls.length,1);
 assert.deepEqual(Array.from(calls[0].device_ids),['a','b']);
 assert.deepEqual(Array.from(calls[0].media_ids),['stored-intro.wav','stored-body.wav']);
 assert.match(elements['broadcast-status'].textContent,/服务端/);
});

test('offline speech adds a clip without sending to a camera',async()=>{
 const elements={},requests=[];
 const document={getElementById(id){return elements[id]??={addEventListener(event,cb){this[event]=cb}}}};
 const hub={router:{register(n,v){this.view=v}},ui:{esc:String,fmtSize:String},auth:{requireAdmin:()=>true},
  api:{async speech(text,voice){requests.push([text,voice]);return new Blob(['audio'])}}};
 vm.runInNewContext(fs.readFileSync('web/js/views/broadcast.js','utf8'),{window:{CH:hub},AbortController,document,File:require('node:buffer').File});
 hub.router.view.mount();
 document.getElementById('broadcast-text').value='  你好  ';
 document.getElementById('broadcast-voice').value='cmn';
 await elements['broadcast-speech'].click();
 assert.deepEqual(requests,[['你好','cmn']]);
 assert.match(elements['broadcast-segments'].innerHTML,/文字广播-1.wav/);
 assert.equal(elements['broadcast-text'].value,'');
 await elements['broadcast-speech'].click();
 assert.equal(requests.length,1);
});
test('frame deadlines include HTTP latency and allow the final frame to drain',async()=>{
 let now=0;const starts=[];
 await CH.Broadcast.pacedSend([[new Uint8Array(640)]],async frame=>{
  assert.equal(frame.length,160);starts.push(now);now+=7;
 },{aborted:false},()=>now,async ms=>{now+=ms});
 assert.deepEqual(starts,[0,20,40,60]);
 assert.equal(now,80);
});
