'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const script = fs.readFileSync('web/js/http-preview.js', 'utf8');
const flush = () => new Promise(resolve => setImmediate(resolve));

function setup({safari=false, codecs='avc1.42E01E, mp4a.40.2', supported=true, missing=false, request, frameCallback=false}={}) {
  const video = Object.assign(new EventTarget(), {
    setAttribute(){}, currentTime:0, videoWidth:640, videoHeight:360,
    play:async()=>{}, pause(){this.paused=true;}, load(){}, remove(){this.removed=true;},
    removeAttribute(){delete this.src;}, getVideoPlaybackQuality(){return {totalVideoFrames:1};}
  });
  if(frameCallback){
    video.requestVideoFrameCallback=cb=>{video.present=cb;return 9;};
    video.cancelVideoFrameCallback=id=>{video.cancelled=id;};
  }
  const container={replaceChildren(el){this.child=el;}};
  const calls=[], states=[], appended=[], trims=[], timers=new Map();
  let source, reader, pending, revokes=0;
  const sb = Object.assign(new EventTarget(), {
    buffered:{length:0}, updating:false,
    appendBuffer(b){assert.equal(this.updating,false); this.updating=true; appended.push(b.byteLength);},
    remove(start,end){assert.equal(this.updating,false);this.updating=true;trims.push([start,end]);},
    abort(){this.aborted=true;}, finish(){this.updating=false;this.dispatchEvent(new Event('updateend'));}
  });
  class Source extends EventTarget {
    static isTypeSupported(){return supported;}
    constructor(){super();source=this;this.readyState='open';}
    addSourceBuffer(type){this.mime=type;return sb;}
    removeSourceBuffer(b){assert.equal(b,sb);this.released=true;}
  }
  reader={
    count:0, read(){this.count++;return new Promise(resolve=>{pending=resolve;});},
    async cancel(){this.cancelled=true;pending?.({done:true});},
    releaseLock(){this.unlocked=true;}
  };
  const win=Object.assign(new EventTarget(), {
    CH:{api:{openHTTPPreview:async(...args)=>{
      calls.push(args);
      return request ? request() : {ok:true,headers:new Headers({'X-Camera-Hub-Codecs':codecs}),body:{getReader:()=>reader}};
    }}}
  });
  if(!missing)win[safari?'ManagedMediaSource':'MediaSource']=Source;
  const doc=Object.assign(new EventTarget(),{createElement:()=>video});
  vm.runInNewContext(script, {
    window:win, document:doc, AbortController,
    URL:{createObjectURL:()=> 'blob:preview',revokeObjectURL:()=>revokes++},
    setTimeout:(fn,ms)=>{timers.set(fn,ms);return fn;},clearTimeout:fn=>timers.delete(fn)
  });
  const player=win.CH.HTTPPreview.attach({container,deviceId:'cam',profile:'sub',onStatus:(...args)=>states.push(args)});
  return {video,player,source,sb,calls,states,reader,win,appended,trims,timers,doc,container,
    revokes:()=>revokes, open:async()=>{source.dispatchEvent(new Event('sourceopen'));await flush();},
    feed:async size=>{pending({value:new Uint8Array(size),done:false});await flush();}};
}

test('hidden HTTP playback tolerates suspended frame callbacks but still times out on a stalled clock',async()=>{
  const p=setup({frameCallback:true});
  await p.open();
  p.video.present();
  p.doc.hidden=true;
  p.doc.dispatchEvent(new Event('visibilitychange'));
  const initial=[...p.timers.keys()][0];
  p.video.currentTime=3;
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.ok(!p.timers.has(initial));
  const stalled=[...p.timers.keys()][0];
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.ok(p.timers.has(stalled));
  stalled();
  assert.equal(p.states.at(-1)[0],'error');
  p.doc.hidden=false;
  p.doc.dispatchEvent(new Event('visibilitychange'));
  assert.equal(p.timers.size,0);
});

test('foreground HTTP playback requires a fresh frame after a hidden interval',async()=>{
  const p=setup({frameCallback:true});
  await p.open();
  p.video.present();
  p.doc.hidden=true;
  p.doc.dispatchEvent(new Event('visibilitychange'));
  const hidden=[...p.timers.keys()][0];
  p.doc.hidden=false;
  p.doc.dispatchEvent(new Event('visibilitychange'));
  assert.ok(!p.timers.has(hidden));
  const foreground=[...p.timers.keys()][0];
  p.video.currentTime=4;
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.ok(p.timers.has(foreground));
  p.video.present();
  assert.ok(!p.timers.has(foreground));
  p.player.dispose();
});

test('when supported, only a presented video frame confirms live playback', async()=>{
  const p=setup({frameCallback:true});
  await p.open();
  p.video.readyState=4;
  p.video.dispatchEvent(new Event('playing'));
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.equal(p.states.at(-1)[0],'connecting');
  p.video.present();
  assert.equal(p.states.at(-1)[0],'live');
  p.player.dispose();
});

test('same-stage replacement closes its own reader and stale frame, leaving other stages alone',async()=>{
  const p=setup({frameCallback:true});
  await p.open();
  const second=setup(), third=setup();
  p.doc.createElement=()=>second.video;
  const other=p.win.CH.HTTPPreview.attach({container:second.container,deviceId:'other'});
  assert.ok(!p.calls[0][2].aborted);
  p.doc.createElement=()=>third.video;
  const replacement=p.win.CH.HTTPPreview.attach({container:p.container,deviceId:'new'});
  await flush();
  assert.ok(p.reader.cancelled && p.reader.unlocked && p.calls[0][2].aborted);
  assert.equal(p.video.cancelled,9);
  p.video.present();
  assert.equal(p.states.at(-1)[0],'closed');
  assert.ok(!second.video.removed && !third.video.removed);
  other.dispose();replacement.dispose();second.player.dispose();third.player.dispose();
});

test('a late rejection from an old play request cannot mute the next successful request',async()=>{
  const p=setup();
  let reject;
  p.video.play=()=>new Promise((_,fail)=>{reject=fail;});
  p.player.setAudioEnabled(true);
  p.player.setAudioEnabled(false);
  p.video.play=async()=>{};
  p.player.setAudioEnabled(true);
  reject(new Error('late'));
  await flush();
  assert.equal(p.video.muted,false);
  p.player.dispose();
});

test('serializes arbitrary HTTP chunks, catches up and trims before reading more',async()=>{
  const p=setup();
  await p.open();
  assert.deepEqual(p.calls[0].slice(0,2),['cam','sub']);
  assert.equal(p.source.mime,'video/mp4; codecs="avc1.42E01E,mp4a.40.2"');
  assert.equal(p.video.muted,true);
  await p.feed(9);
  assert.equal(p.reader.count,1);
  p.sb.finish();await flush();
  assert.equal(p.reader.count,2);
  assert.deepEqual(p.states.map(s=>s[0]),['connecting']);
  p.sb.buffered={length:1,start:()=>0,end:()=>23};
  await p.feed(77);
  p.sb.finish();await flush();
  assert.equal(p.reader.count,2);
  assert.ok(p.video.currentTime>22 && p.video.currentTime<23);
  assert.equal(p.trims.length,1);
  p.sb.finish();await flush();
  assert.equal(p.reader.count,3);
  p.video.dispatchEvent(new Event('playing'));
  assert.equal(p.states.at(-1)[0],'live');
  assert.match(await p.player.mediaInfo(),/H.264 · 640×360 · AAC/);
  assert.equal(p.player.setAudioEnabled(true),true);
  assert.equal(p.video.muted,false);
  p.player.dispose();p.player.dispose();await flush();
  assert.ok(p.reader.cancelled && p.reader.unlocked && p.calls[0][2].aborted);
  assert.ok(p.source.released && p.video.removed && p.video.paused);
  assert.equal(p.revokes(),1);
  assert.equal(p.timers.size,0);
  assert.equal(p.states.at(-1)[0],'closed');
});

test('MSE quota pressure trims played history and retries the same chunk once before reading more',async()=>{
  const p=setup();
  await p.open();
  p.video.currentTime=12;
  p.sb.buffered={length:1,start:()=>0,end:()=>13};
  const append=p.sb.appendBuffer;
  const attempts=[];
  p.sb.appendBuffer=function(chunk){
    attempts.push(chunk);
    if(attempts.length===1)throw new DOMException('full','QuotaExceededError');
    append.call(this,chunk);
  };
  await p.feed(64);
  assert.deepEqual(p.trims,[[0,4]]);
  assert.equal(p.reader.count,1);
  assert.equal(attempts.length,1);
  p.sb.finish();await flush();
  assert.equal(attempts.length,2);
  assert.equal(attempts[0],attempts[1]);
  assert.equal(p.reader.count,1);
  p.sb.finish();await flush();
  assert.equal(p.reader.count,2);
  assert.ok(!p.reader.cancelled);
  p.player.dispose();
});

test('MSE quota retry is bounded, skips unsafe trims and respects disposal',async()=>{
  for(const mode of ['full','short','dispose','other']){
    const p=setup();
    await p.open();
    p.video.currentTime=mode==='short'?7:12;
    p.sb.buffered={length:1,start:()=>0,end:()=>13};
    let attempts=0;
    p.sb.appendBuffer=()=>{
      attempts++;
      throw new DOMException('synthetic-marker',mode==='other'?'InvalidStateError':'QuotaExceededError');
    };
    await p.feed(64);
    if(mode==='dispose')p.player.dispose();
    p.sb.finish();await flush();
    assert.equal(attempts,mode==='full'?2:1,mode);
    assert.equal(p.trims.length,mode==='short'||mode==='other'?0:1,mode);
    assert.equal(p.reader.count,1);
    assert.ok(p.reader.cancelled && p.reader.unlocked && p.source.released);
    assert.equal(p.states.at(-1)[0],mode==='dispose'?'closed':'error');
    assert.doesNotMatch(JSON.stringify(p.states),/synthetic-marker/);
  }
});

test('Safari managed media and pagehide during append release pending work',async()=>{
  const p=setup({safari:true,codecs:'video/mp4; codecs="avc1.640028"'});
  await p.open();
  assert.equal(p.video.disableRemotePlayback,true);
  assert.equal(p.source.mime,'video/mp4; codecs="avc1.640028"');
  await p.feed(512);
  p.win.dispatchEvent(new Event('pagehide'));
  await flush();
  assert.ok(p.sb.aborted && p.source.released && p.reader.cancelled && p.reader.unlocked);
  p.sb.finish();await flush();
  assert.equal(p.reader.count,1);
  assert.deepEqual(p.states.map(s=>s[0]),['connecting','closed']);
});

test('unsupported MSE, missing codec metadata and decoder errors fail safely',async()=>{
  const unsupported=setup({missing:true});
  assert.equal(unsupported.states[0][0],'error');
  assert.equal(unsupported.calls.length,0);
  for(const options of [{supported:false},{codecs:''},{codecs:'avc1.640028,unknown'}]){
    const p=setup(options);await p.open();
    assert.equal(p.states.at(-1)[0],'error');
    assert.ok(p.reader.cancelled && p.reader.unlocked);
    assert.equal(p.source.mime,undefined);
  }
  const p=setup();await p.open();await p.feed(8);
  p.sb.dispatchEvent(new Event('error'));await flush();
  assert.equal(p.states.at(-1)[0],'error');
  assert.ok(p.reader.cancelled && p.reader.unlocked);
});

test('late headers after dispose cannot open a decoder or leave an unread body',async()=>{
  let resolve, cancelled=false;
  const p=setup({request:()=>new Promise(r=>{resolve=r;})});
  await p.open();p.player.dispose();
  resolve({ok:true,body:{cancel:async()=>{cancelled=true;}}});
  await flush();
  assert.ok(cancelled && p.calls[0][2].aborted);
  assert.equal(p.source.mime,undefined);
  assert.equal(p.states.at(-1)[0],'closed');
});

test('a stalled proxy is aborted and transport errors are not reflected to the UI',async()=>{
  const p=setup();await p.open();
  [...p.timers.keys()][0]();await flush();
  assert.ok(p.reader.cancelled && p.reader.unlocked && p.calls[0][2].aborted);
  assert.equal(p.states.at(-1)[0],'error');
  const denied=setup({request:()=>{throw new Error('private detail');}});
  await denied.open();
  assert.equal(denied.states.at(-1)[0],'error');
  assert.doesNotMatch(JSON.stringify(denied.states),/private detail/);
});

test('buffered bytes cannot hide frozen video and network EOF is terminal',async()=>{
  const p=setup();await p.open();
  p.video.dispatchEvent(new Event('playing'));
  const before=[...p.timers.keys()][0];
  p.video.currentTime=1;
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.ok(!p.timers.has(before));
  const current=[...p.timers.keys()][0];
  p.sb.buffered={length:1,start:()=>0,end:()=>1.5};
  await p.feed(64);p.sb.finish();await flush();
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.ok(p.timers.has(current));
  current();await flush();
  assert.equal(p.states.at(-1)[0],'error');
  const ended=setup();await ended.open();
  await ended.reader.cancel();await flush();
  assert.equal(ended.states.at(-1)[0],'error');
  assert.ok(ended.source.released && ended.reader.unlocked);
});

test('audio clock alone cannot keep a frozen HTTP video alive after its first frame', async()=>{
  const p=setup({frameCallback:true});
  await p.open();
  p.video.present();
  const first=[...p.timers.keys()][0];
  p.video.currentTime=1;
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.ok(p.timers.has(first));
  p.video.present();
  assert.ok(!p.timers.has(first));
  const timeout=[...p.timers.keys()][0];
  p.video.currentTime=2;
  p.video.dispatchEvent(new Event('timeupdate'));
  assert.ok(p.timers.has(timeout));
  timeout();
  await flush();
  assert.equal(p.video.cancelled,9);
  assert.ok(p.reader.cancelled && p.reader.unlocked);
  assert.equal(p.states.at(-1)[0],'error');
});
