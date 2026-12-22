/* Local audio segments are decoded in the browser. Only A-law frames cross the authenticated talk API. */
(function (global) {
  'use strict';
  var CH=global.CH=global.CH||{},u=CH.ui;
  var speechRequest=null,job=null,files=[],recorder=null,recordChunks=[];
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
      out[j]=alaw(weighted/Math.max(Number.EPSILON,weight));
    }
    return out;
  }
  function render(){
    var devices=CH.store.state.devices.filter(function(d){return d.Enabled&&d.Capabilities?.Talk;});
    return '<section class="page-head"><div><h1>广播中心</h1><p>选择音频片段和设备，同时向所选设备按片段顺序播送。</p></div></section>'+
      '<section class="card broadcast-card"><div class="card-head"><h2>播送内容</h2></div><div class="card-pad broadcast-pad">'+
      '<label class="field">音频片段（按选择顺序播放）<input type="file" id="broadcast-files" accept="audio/*,.wav,.mp3,.m4a,.aac,.ogg,.flac" multiple></label>'+
      '<div class="row mt-3"><button class="button" type="button" id="broadcast-record">录音</button><span id="broadcast-record-status" class="muted">可录制一段即时音频并加入片段</span></div>'+
      '<label class="field mt-3">文字广播<textarea id="broadcast-text" rows="3" maxlength="200" placeholder="输入最多 200 字，由 Camera Hub 主机离线合成"></textarea></label>'+
      '<div class="row mt-3"><select id="broadcast-voice" aria-label="合成语言"><option value="cmn">普通话</option><option value="en-us">英语</option></select><button class="button" type="button" id="broadcast-speech">生成并追加语音</button><span role="status" id="speech-status"></span></div>'+
      '<div id="broadcast-segments" class="event-feed mt-3">'+segmentHTML()+'</div>'+
      '<p class="field-hint">文字发送至本机服务合成，不使用云端语音。音频在浏览器中解码。录音可直接加入片段，定时发送保持页面打开即可。</p></div></section>'+
      '<section class="card broadcast-card mt-3"><div class="card-head"><h2>接收设备</h2></div><div class="card-pad broadcast-pad">'+
      (devices.length?'<div class="form-grid broadcast-device-grid">'+devices.map(function(d){return '<label class="setting-row broadcast-device-row"><input type="checkbox" name="broadcast-device" value="'+u.esc(d.ID)+'"><strong>'+u.esc(d.Name||d.ID)+'</strong><span class="badge">'+u.esc(CH.store.PROTOCOL_LABELS[d.Protocol]||d.Protocol)+'</span></label>';}).join('')+'</div>':u.emptyState('没有可用设备','请先添加并启用支持对讲的设备。','camera'))+
      '<div class="row broadcast-actions"><label class="field-inline">发送时间 <input id="broadcast-at" type="datetime-local"></label><button class="button button-primary" type="button" id="broadcast-start"'+(devices.length?'':' disabled')+'>开始播送</button><button class="button" type="button" id="broadcast-stop" hidden>停止</button></div><div class="broadcast-status" id="broadcast-status" role="status" aria-live="polite">准备就绪</div></div></section>';
  }
  function segmentHTML(){return files.length?files.map(function(f,i){return '<div class="event-item"><span class="event-icon">'+(i+1)+'</span><div class="event-main"><strong>'+u.esc(f.name)+'</strong><div class="event-desc">'+u.fmtSize(f.size/1048576)+'</div></div><button type="button" class="button button-sm" data-remove-segment="'+i+'" aria-label="移除 '+u.esc(f.name)+'">移除</button></div>';}).join(''):'<div class="muted">尚未选择音频</div>';}
  function chunks(bytes){var list=[];for(var i=0;i<bytes.length;i+=1600){var end=Math.min(bytes.length,i+1600),part=bytes.slice(i,end);if(part.length%160){var pad=new Uint8Array(Math.ceil(part.length/160)*160);pad.fill(0xd5);pad.set(part);part=pad;}list.push(part);}return list;}
  function sleep(ms){return new Promise(function(resolve){setTimeout(resolve,ms);});}
  async function pacedSend(segments,send,signal,clock,wait){
    clock=clock||function(){return global.performance?.now()??Date.now();};
    wait=wait||sleep;
    var deadline=clock();
    for(var packets of segments)for(var packet of packets){
      for(var offset=0;offset<packet.length;offset+=160){
        if(signal.aborted)return;
        var delay=deadline-clock();
        if(delay>0)await wait(delay);
        if(signal.aborted)return;
        // HTTP time consumes part of the frame interval. A slow request does not add another 20 ms wait.
        var started=clock();
        await send(packet.slice(offset,offset+160));
        deadline=started+20;
        delay=deadline-clock();
        if(delay>0&&!signal.aborted)await wait(delay);
      }
    }
  }
  async function sendDevice(id,segments,signal,progress){
    if(signal.aborted)return;
    var device=CH.store.state.devices.find(function(d){return d.ID===id;});
    var mode=device&&device.Protocol==='gb28181'?'gb-broadcast':undefined;
    var result=await CH.api.talk(id,'start',mode,'web_ui_broadcast');
    // 设备在上一次会话刚断开时可能短暂返回 502/冲突，给启动一次短暂重试窗口。
    if(!result.ok && !(device&&device.Protocol==='gb28181')){
      await sleep(400);
      if(signal.aborted)return;
      result=await CH.api.talk(id,'start',mode,'web_ui_broadcast');
    }
    if(!result.ok&&device&&device.Protocol==='gb28181'){
      result=await CH.api.talk(id,'start','', 'web_ui_broadcast');
    }
    if(!result.ok)throw new Error(result.error||'无法建立音频通道');
    try{
      await pacedSend(segments,async function(frame){
        await CH.api.sendAudio(id,frame,signal);
        progress();
      },signal);
    }finally{
      var stopped=await CH.api.talk(id,'stop');
      if(!stopped.ok)throw new Error('未确认通道关闭');
    }
  }
  function cancel(){
    if(job)job.abort();
  }
  function waitUntil(when,signal){
    return new Promise(function(resolve){
      var timer;
      function done(){
        clearTimeout(timer);
        signal.removeEventListener('abort',done);
        resolve();
      }
      function tick(){
        var remaining=when-Date.now();
        if(remaining<=0||signal.aborted)return done();
        timer=setTimeout(tick,Math.min(remaining,2147483647));
      }
      signal.addEventListener('abort',done);
      tick();
    });
  }
  async function broadcast(){
    if(job||!CH.auth.requireAdmin('发送设备广播'))return;
    if(speechRequest){document.getElementById('broadcast-status').textContent='请等待语音生成完成';return;}
    var button=document.getElementById('broadcast-start'),status=document.getElementById('broadcast-status');
    var stop=document.getElementById('broadcast-stop');
    var ids=Array.from(document.querySelectorAll('input[name="broadcast-device"]:checked'),function(el){return el.value;});
    var playlist=files.slice();
    if(!playlist.length){status.textContent='请先选择至少一个音频片段';return;}
    if(!ids.length){status.textContent='请先选择接收设备';return;}
    if(!global.AudioContext){status.textContent='当前浏览器不支持本地音频解码';return;}
    var at=document.getElementById('broadcast-at').value;
    var when=at?new Date(at).getTime():Date.now();
    if(!Number.isFinite(when)){status.textContent='发送时间无效';return;}
    job=new AbortController();
    var signal=job.signal,context,segments=[],total=0,sent=0;
    button.disabled=true;stop.hidden=false;
    try{
      if(when>Date.now()){
        status.textContent='已计划于 '+new Date(when).toLocaleString()+' 播送，使用提交时的片段和设备';
        await waitUntil(when,signal);
        if(signal.aborted||!CH.auth.requireAdmin('发送设备广播'))return;
      }
      status.textContent='正在解码音频…';
      context=new AudioContext();
      for(var f of playlist){
        var buffer=await context.decodeAudioData(await f.arrayBuffer());
        if(signal.aborted)return;
        var packets=chunks(encode(buffer,buffer.sampleRate));
        segments.push(packets);
        total+=packets.reduce(function(sum,packet){return sum+packet.length/160;},0)*ids.length;
      }
      status.textContent='正在连接 '+ids.length+' 台设备…';
      function progress(){
        sent++;
        if(sent%5===1||sent===total)status.textContent='广播发送进度 '+Math.floor(sent*100/total)+'%';
      }
      var results=await Promise.allSettled(ids.map(function(id){
        return sendDevice(id,segments,signal,progress);
      }));
      var errors=[];
      results.forEach(function(result,i){
        if(result.status==='fulfilled')return;
        var device=CH.store.state.devices.find(function(d){return d.ID===ids[i];});
        errors.push((device?.Name||ids[i])+'（'+(result.reason?.message||'发送失败')+'）');
      });
      status.textContent='发送完成 '+(ids.length-errors.length)+'/'+ids.length+' 台'+(errors.length?'，失败设备：'+errors.join('、'):'');
    }catch(err){
      status.textContent='播送中断：'+(err.message||'音频通道异常');
    }finally{
      if(signal.aborted)status.textContent='播送已停止或计划已取消';
      if(context)await context.close().catch(function(){});
      job=null;button.disabled=false;stop.hidden=true;
    }
  }
  async function addSpeech(){
    if(speechRequest||!CH.auth.requireAdmin('生成文字广播'))return;
    var input=document.getElementById('broadcast-text'),voice=document.getElementById('broadcast-voice');
    var status=document.getElementById('speech-status'),button=document.getElementById('broadcast-speech');
    var text=input.value.trim();
    if(!text){status.textContent='请输入要播送的文字';return;}
    var request=speechRequest=new AbortController();
    button.disabled=true;status.textContent='正在本地合成…';
    try{
      var blob=await CH.api.speech(text,voice.value,request.signal);
      if(request.signal.aborted)return;
      files.push(new File([blob],'文字广播-'+(files.length+1)+'.wav',{type:'audio/wav'}));
      document.getElementById('broadcast-segments').innerHTML=segmentHTML();
      if(input.value.trim()===text)input.value='';
      status.textContent='语音已加入片段';
    }catch(err){status.textContent=err.message||'语音生成失败';}
    finally{button.disabled=false;if(speechRequest===request)speechRequest=null;}
  }
  function mount(){
    document.getElementById('broadcast-speech').addEventListener('click',addSpeech);
    var input=document.getElementById('broadcast-files'),list=document.getElementById('broadcast-segments');
    input.addEventListener('change',function(){files=files.concat(Array.from(input.files||[]));input.value="";list.innerHTML=segmentHTML();});
    list.addEventListener('click',function(e){var b=e.target.closest('[data-remove-segment]');if(!b)return;files.splice(Number(b.dataset.removeSegment),1);input.value='';list.innerHTML=segmentHTML();});
    document.getElementById('broadcast-start').addEventListener('click',broadcast);
    document.getElementById('broadcast-stop').addEventListener('click',cancel);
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
  function unmount(){cancel();if(speechRequest){speechRequest.abort();speechRequest=null;}if(recorder?.state==='recording')recorder.stop();}
  CH.Broadcast={encode:encode,chunks:chunks,pacedSend:pacedSend};
  CH.router.register('broadcast',{title:'广播中心',render:render,mount:mount,unmount:unmount});
})(window);

