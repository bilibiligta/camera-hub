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

