/* Local audio segments are decoded in the browser. Only A-law frames cross the authenticated talk API. */
(function (global) {
  'use strict';
  var CH=global.CH=global.CH||{},u=CH.ui;
  var active=new Map(),files=[],recorder=null,recordChunks=[],scheduleTimer=null;
  function alaw(sample){
    var x=Math.max(-32768,Math.min(32767,Math.round(sample*32768)));
    var mask=x<0?0x55:0xd5;
    if(x<0)x=-x-1;
    var exponent=Math.max(0,24-Math.clz32(x));
    return ((exponent<<4)|((x>>Math.max(4,exponent+3))&15))^mask;
  }
  function encode(buffer,rate){
    var channels=Array.from({length:buffer.numberOfChannels},function(_,i){return buffer.getChannelData(i);});
    var frames=Math.ceil(buffer.length*8000/rate),out=new Uint8Array(frames);
    for(var j=0;j<frames;j++){
      var start=j*rate/8000,end=(j+1)*rate/8000,weighted=0,weight=0;
      for(var c=0;c<channels.length;c++){
        var data=channels[c];
        for(var i=Math.floor(start);i<Math.min(data.length,Math.ceil(end));i++){
          var w=Math.max(0,Math.min(end,i+1)-Math.max(start,i));
          weighted+=data[i]*w;weight+=w;
        }
      }
      out[j]=alaw(weighted/Math.max(1,weight)/channels.length);
    }
    return out;
  }
  function render(){
    var devices=CH.store.state.devices.filter(function(d){return d.Enabled&&d.Capabilities?.Talk;});
    return '<section class="page-head"><div><h1>广播中心</h1><p>选择音频片段和设备，按顺序向每台设备播送。</p></div></section>'+
      '<section class="card"><div class="card-head"><h2>播送内容</h2></div><div class="card-pad">'+
      '<label class="field">音频片段（按选择顺序播放）<input type="file" id="broadcast-files" accept="audio/*,.wav,.mp3,.m4a,.aac,.ogg,.flac" multiple></label>'+
      '<div class="row mt-3"><button class="button" type="button" id="broadcast-record">录音</button><span id="broadcast-record-status" class="muted">可录制一段即时音频并加入片段</span></div>'+ 
      '<div id="broadcast-segments" class="event-feed mt-3">'+segmentHTML()+'</div>'+
      '<p class="field-hint">片段只在本机浏览器解码，平台仅接收认证后的 G.711 音频帧。录音可直接加入片段，定时发送保持页面打开即可。</p></div></section>'+ 
      '<section class="card mt-4"><div class="card-head"><h2>接收设备</h2></div><div class="card-pad">'+
      (devices.length?'<div class="form-grid">'+devices.map(function(d){return '<label class="setting-row"><input type="checkbox" name="broadcast-device" value="'+u.esc(d.ID)+'"><strong>'+u.esc(d.Name||d.ID)+'</strong><span class="badge">'+u.esc(CH.store.PROTOCOL_LABELS[d.Protocol]||d.Protocol)+'</span></label>';}).join('')+'</div>':u.emptyState('没有可用设备','请先添加并启用支持对讲的设备。','camera'))+
      '<div class="row mt-4"><label class="field-inline">发送时间 <input id="broadcast-at" type="datetime-local"></label><button class="button button-primary" type="button" id="broadcast-start"'+(devices.length?'':' disabled')+'>开始播送</button><button class="button" type="button" id="broadcast-stop" hidden>停止</button></div><div class="mt-2" id="broadcast-status" role="status" aria-live="polite">准备就绪</div></div></section>';
  }
  function segmentHTML(){return files.length?files.map(function(f,i){return '<div class="event-item"><span class="event-icon">'+(i+1)+'</span><div class="event-main"><strong>'+u.esc(f.name)+'</strong><div class="event-desc">'+u.fmtSize(f.size/1048576)+'</div></div><button type="button" class="button button-sm" data-remove-segment="'+i+'" aria-label="移除 '+u.esc(f.name)+'">移除</button></div>';}).join(''):'<div class="muted">尚未选择音频</div>';}
  async function halt(id,state){
    state.controller.abort();
    if(state.started)await CH.api.talk(id,'stop');
    active.delete(id);
  }
  function chunks(bytes){var list=[];for(var i=0;i<bytes.length;i+=1600){var end=Math.min(bytes.length,i+1600),part=bytes.slice(i,end);if(part.length%160){var pad=new Uint8Array(Math.ceil(part.length/160)*160);pad.fill(0xd5);pad.set(part);part=pad;}list.push(part);}return list;}
  async function sendDevice(id,name,decoded,status){
    var state={controller:new AbortController(),started:false};active.set(id,state);
    var result=await CH.api.talk(id,'start',undefined,'web_ui_broadcast');
    if(!result.ok)throw new Error(name+' 建立音频通道失败：'+result.error);
    state.started=true;
    for(var s=0;s<decoded.length&&!state.controller.signal.aborted;s++){
      var packets=chunks(decoded[s]);
      for(var p=0;p<packets.length;p++){
        if(state.controller.signal.aborted)throw new DOMException('stopped','AbortError');
        await CH.api.sendAudio(id,packets[p],state.controller.signal);
        if(p%20===0)status(name+'：第 '+(s+1)+'/'+decoded.length+' 段，'+Math.min(100,Math.round((p+1)/packets.length*100))+'%');
      }
    }
    await CH.api.talk(id,'stop');state.started=false;active.delete(id);
  }
  async function broadcast(){
    var button=document.getElementById('broadcast-start'),status=document.getElementById('broadcast-status');
    var stop=document.getElementById('broadcast-stop');
    if(!CH.auth.requireAdmin('发送设备广播'))return;
    var ids=Array.from(document.querySelectorAll('input[name="broadcast-device"]:checked'),function(el){return el.value;});
    if(!files.length){status.textContent='请先选择至少一个音频片段';return;}
    if(!ids.length){status.textContent='请先选择接收设备';return;}
    if(!global.AudioContext){status.textContent='当前浏览器不支持本地音频解码';return;}
    var at=document.getElementById('broadcast-at').value;
    var when=at?new Date(at).getTime():Date.now();
    if(when>Date.now()+500){
      if(scheduleTimer)clearTimeout(scheduleTimer);
      var delay=when-Date.now();
      status.textContent='已计划于 '+new Date(when).toLocaleString()+' 播送';
      button.disabled=true;stop.hidden=false;
      scheduleTimer=setTimeout(function(){scheduleTimer=null;button.disabled=false;broadcast();},delay);
      return;
    }
    button.disabled=true;stop.hidden=false;
    var context=new AudioContext(),decoded=[];
    try{
      for(var f of files){var buffer=await context.decodeAudioData(await f.arrayBuffer());decoded.push(encode(buffer,context.sampleRate));}
      for(var i=0;i<ids.length;i++){
        var device=CH.store.state.devices.find(function(d){return d.ID===ids[i];});
        if(!device)continue;
        await sendDevice(device.ID,device.Name||device.ID,decoded,function(text){status.textContent=(i+1)+'/'+ids.length+' 台 · '+text;});
      }
      status.textContent='播送完成，共 '+ids.length+' 台设备';
    }catch(err){
      status.textContent=err.name==='AbortError'?'播送已停止':'播送中断：'+(err.message||'音频通道异常');
    }finally{
      for(var [id,state] of Array.from(active))await halt(id,state);
      await context.close().catch(function(){});button.disabled=false;stop.hidden=true;
    }
  }
  function mount(){
    var input=document.getElementById('broadcast-files'),list=document.getElementById('broadcast-segments');
    input.addEventListener('change',function(){files=Array.from(input.files||[]);list.innerHTML=segmentHTML();});
    list.addEventListener('click',function(e){var b=e.target.closest('[data-remove-segment]');if(!b)return;files.splice(Number(b.dataset.removeSegment),1);input.value='';list.innerHTML=segmentHTML();});
    document.getElementById('broadcast-start').addEventListener('click',broadcast);
    document.getElementById('broadcast-stop').addEventListener('click',function(){if(scheduleTimer){clearTimeout(scheduleTimer);scheduleTimer=null;var status=document.getElementById('broadcast-status');if(status)status.textContent='已取消计划';var start=document.getElementById('broadcast-start');if(start)start.disabled=false;}for(var [id,state] of active)halt(id,state);});
    document.getElementById('broadcast-record').addEventListener('click',toggleRecord);
  }
  async function toggleRecord(){
    var button=document.getElementById('broadcast-record'),status=document.getElementById('broadcast-record-status');
    if(recorder){recorder.stop();button.textContent='录音';return;}
    if(!navigator.mediaDevices||!navigator.mediaDevices.getUserMedia||!global.MediaRecorder){status.textContent='当前浏览器不支持录音';return;}
    try{
      var stream=await navigator.mediaDevices.getUserMedia({audio:true});
      recordChunks=[];recorder=new MediaRecorder(stream);
      recorder.ondataavailable=function(e){if(e.data.size)recordChunks.push(e.data);};
      recorder.onstop=function(){stream.getTracks().forEach(function(t){t.stop();});var blob=new Blob(recordChunks,{type:recorder.mimeType||'audio/webm'});files.push(new File([blob],'录音-'+new Date().toISOString().replace(/[:.]/g,'-')+'.webm',{type:blob.type}));var list=document.getElementById('broadcast-segments');if(list)list.innerHTML=segmentHTML();status.textContent='录音已加入片段';recorder=null;};
      recorder.start();button.textContent='停止录音';status.textContent='正在录音…';
    }catch(err){status.textContent='无法访问麦克风：'+(err.message||'权限被拒绝');recorder=null;}
  }
  function unmount(){for(var [id,state] of active)halt(id,state);if(scheduleTimer)clearTimeout(scheduleTimer);if(recorder)recorder.stop();}
  CH.Broadcast={encode:encode,chunks:chunks};
  CH.router.register('broadcast',{title:'广播中心',render:render,mount:mount,unmount:unmount});
})(window);
