/* 广播中心：音频来源（本地文件 / 媒体库 / 录音 / 文字）→ 目标设备与定时 → 任务记录。
 * 音频在浏览器里解码并打包成 A-law 帧，本机服务只负责把帧送到设备；
 * 媒体库音频取回后同样转成 File 追加到片段，复用同一套解码/发送链路，不另开发送路径。 */
(function (global) {
  'use strict';
  var CH=global.CH=global.CH||{},u=CH.ui;
  var speechRequest=null,job=null,files=[],fileMeta=[],recorder=null,recordChunks=[];

  /* 媒体库与任务记录的真实状态在后端：这里只保存最近一次拉取结果，
     任何写操作成功后都重新拉取，避免用本地推断覆盖服务端状态。 */
  var media={items:[],totalBytes:0,limitBytes:0,maxFileBytes:0,loaded:false};
  var tasks={items:[],loaded:false};
  var taskPatchQueue=Promise.resolve(); // 任务状态上报串行化，保证后端看到的状态顺序与本页一致
  var taskNote='';                      // 任务创建失败的提示，播送结束时附在状态栏，不阻断播送
  var addingMedia={};                   // 正在取回的媒体 id，防止同一行被连点
  var uploading=false;

  var MEDIA_EXTS=['.wav','.mp3','.m4a','.aac','.ogg','.flac','.webm'];
  var MEDIA_MIME={'.wav':'audio/wav','.mp3':'audio/mpeg','.m4a':'audio/mp4','.aac':'audio/aac','.ogg':'audio/ogg','.flac':'audio/flac','.webm':'audio/webm'};
  var DEFAULT_MAX_FILE_BYTES=10*1024*1024; // 后端未告知上限时的兜底值，与服务端默认一致
  var TASK_LABELS={pending:'待执行',scheduled:'已计划',running:'执行中',done:'已完成',failed:'失败',canceled:'已取消'};
  var TASK_CANCELABLE={pending:true,scheduled:true};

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

  /* 容量文案单独实现：u.fmtSize 以 MB 为单位且对小于 1MB 的值取整，会显示成“0 MB”。
   * 音频文件大多是几百 KB，这里直接用字节数格式化。 */
  function fmtBytes(bytes){
    var n=Number(bytes)||0;
    if(n>=1073741824)return (n/1073741824).toFixed(2)+' GB';
    if(n>=1048576){var mb=n/1048576;return (mb>=100?Math.round(mb):mb.toFixed(1))+' MB';}
    if(n>=1024)return Math.round(n/1024)+' KB';
    return n+' B';
  }
  function fmtWhen(value){
    if(!value)return '';
    // ui 模块在精简测试桩里可能没有 fmtDateTime，这里兜一层，避免渲染直接抛错。
    if(u&&typeof u.fmtDateTime==='function')return u.fmtDateTime(value);
    var d=new Date(value);
    return isNaN(d.getTime())?'时间未知':d.toLocaleString();
  }
  function fileExt(name){var s=String(name||''),i=s.lastIndexOf('.');return i<0?'':s.slice(i).toLowerCase();}
  function maxFileBytes(){return media.maxFileBytes>0?media.maxFileBytes:DEFAULT_MAX_FILE_BYTES;}
  function maxFileMB(){return Math.round(maxFileBytes()/1048576);}
  function findMedia(id){
    for(var i=0;i<media.items.length;i++)if(media.items[i]&&media.items[i].id===id)return media.items[i];
    return null;
  }
  function mediaStatus(text){
    var el=document.getElementById('broadcast-media-status');
    if(el)el.textContent=text;
  }
  function taskStatus(text){
    var el=document.getElementById('broadcast-tasks-status');
    if(el)el.textContent=text;
  }
  /* 事件委托取动作按钮：真实浏览器有 closest/getAttribute，精简测试桩没有，
     这里沿 parentNode 逐层找属性，两种 DOM 形态都能命中。 */
  function actionTarget(node,attr){
    var key=attr.replace(/^data-/,'').replace(/-([a-z])/g,function(_,c){return c.toUpperCase();});
    for(var el=node;el;el=el.parentNode){
      if(typeof el.getAttribute==='function'){
        var value=el.getAttribute(attr);
        if(value)return {node:el,value:value};
      }
      if(el.dataset&&el.dataset[key])return {node:el,value:el.dataset[key]};
    }
    return null;
  }

  function segmentHTML(){return files.length?files.map(function(f,i){return '<div class="event-item"><span class="event-icon">'+(i+1)+'</span><div class="event-main"><strong>'+u.esc(f.name)+'</strong><div class="event-desc">'+u.fmtSize(f.size/1048576)+(fileMeta[i]&&fileMeta[i].mediaId?' · 媒体库':'')+'</div></div><button type="button" class="button button-sm" data-remove-segment="'+i+'" aria-label="移除 '+u.esc(f.name)+'">移除</button></div>';}).join(''):'<div class="muted">尚未选择音频</div>';}

  function mediaListHTML(){
    if(!media.items.length)return '<div class="muted">媒体库为空</div><div class="event-desc">先上传音频文件，之后可随时加入播送队列。</div>';
    return media.items.map(function(item){
      var id=String(item&&item.id||''),ext=String(item&&item.ext||'').toLowerCase();
      var name=String(item&&item.name||'未命名音频');
      return '<div class="event-item" data-media-id="'+u.esc(id)+'">'+
        '<span class="event-icon">'+u.esc(ext?ext.slice(1):'--')+'</span>'+
        '<div class="event-main"><strong>'+u.esc(name)+'</strong><div class="event-desc">'+u.esc(fmtBytes(item&&item.size))+' · '+u.esc(ext||'未知格式')+' · '+u.esc(fmtWhen(item&&item.created_at))+'</div></div>'+
        '<button type="button" class="button button-sm" data-media-add="'+u.esc(id)+'" aria-label="加入播送队列 '+u.esc(name)+'">加入队列</button>'+
        '<button type="button" class="button button-sm" data-media-del="'+u.esc(id)+'" aria-label="删除 '+u.esc(name)+'">删除</button>'+
        '</div>';
    }).join('');
  }
  function taskListHTML(){
    if(!tasks.items.length)return '<div class="muted">暂无播送任务</div><div class="event-desc">开始播送后这里会记录每次任务的结果。</div>';
    return tasks.items.map(function(task){
      var id=String(task&&task.id||'');
      var label=TASK_LABELS[task&&task.status]||String(task&&task.status||'未知');
      var when=task&&task.scheduled_at?(' · 定时 '+fmtWhen(task.scheduled_at)):'';
      var ok=Number(task&&task.ok_devices)||0,fail=Number(task&&task.failed_devices)||0;
      var detail=(task&&task.error)?(' · '+task.error):'';
      return '<div class="event-item" data-task-id="'+u.esc(id)+'">'+
        '<div class="event-main"><strong>'+u.esc(task&&task.name||'播送任务')+'</strong>'+
        '<div class="event-desc">'+u.esc(fmtWhen(task&&task.created_at))+when+' · 成功 '+ok+' / 失败 '+fail+u.esc(detail)+'</div></div>'+
        '<span class="badge">'+u.esc(label)+'</span>'+
        (TASK_CANCELABLE[task&&task.status]?'<button type="button" class="button button-sm" data-task-cancel="'+u.esc(id)+'">取消</button>':'')+
        '</div>';
    }).join('');
  }

  function mediaCard(){
    return '<section class="card broadcast-card mt-3"><div class="card-head"><h2>音频媒体库</h2>'+
      '<span class="muted" id="broadcast-media-usage">容量读取中…</span></div><div class="card-pad broadcast-pad">'+
      '<label class="field">上传音频（支持 '+MEDIA_EXTS.join(' ')+'，单文件不超过 <span id="broadcast-media-limit">'+maxFileMB()+' MB</span>）'+
      '<input type="file" id="broadcast-media-input" accept="audio/*,'+MEDIA_EXTS.join(',')+'" multiple></label>'+
      '<div class="row mt-3"><button class="button" type="button" id="broadcast-media-upload">上传到媒体库</button>'+
      '<span role="status" id="broadcast-media-status">选择音频文件后点击上传</span></div>'+
      '<div id="broadcast-media-list" class="event-feed mt-3">'+mediaListHTML()+'</div>'+
      '<p class="field-hint">上传的音频保存在本机服务，不经过云端。加入队列后会取回本地解码，与手动选择的片段完全同路。</p>'+
      '</div></section>';
  }
  function tasksCard(){
    return '<section class="card broadcast-card mt-3"><div class="card-head"><h2>播送任务记录</h2>'+
      '<button class="button button-sm" type="button" id="broadcast-tasks-refresh">刷新记录</button></div><div class="card-pad broadcast-pad">'+
      '<div id="broadcast-tasks-status" class="muted" role="status"></div>'+
      '<div id="broadcast-tasks" class="event-feed mt-3">'+taskListHTML()+'</div>'+
      '<p class="field-hint">定时播送由服务端在到点后执行，关闭本页不影响；执行进度可点击「刷新记录」查看。</p>'+
      '</div></section>';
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
      '<p class="field-hint">文字发送至本机服务合成，不使用云端语音。音频在浏览器中解码。录音可直接加入片段；设置未来的发送时间即为定时播送，由服务端到点执行。</p></div></section>'+
      mediaCard()+
      '<section class="card broadcast-card mt-3"><div class="card-head"><h2>接收设备</h2></div><div class="card-pad broadcast-pad">'+
      (devices.length?'<div class="form-grid broadcast-device-grid">'+devices.map(function(d){return '<label class="setting-row broadcast-device-row"><input type="checkbox" name="broadcast-device" value="'+u.esc(d.ID)+'"><strong>'+u.esc(d.Name||d.ID)+'</strong><span class="badge">'+u.esc(CH.store.PROTOCOL_LABELS[d.Protocol]||d.Protocol)+'</span></label>';}).join('')+'</div>':u.emptyState('没有可用设备','请先添加并启用支持对讲的设备。','camera'))+
      '<div class="row broadcast-actions"><label class="field-inline">发送时间 <input id="broadcast-at" type="datetime-local"></label><button class="button button-primary" type="button" id="broadcast-start"'+(devices.length?'':' disabled')+'>开始播送</button><button class="button" type="button" id="broadcast-stop" hidden>停止</button></div><div class="broadcast-status" id="broadcast-status" role="status" aria-live="polite">准备就绪</div></div></section>'+
      tasksCard();
  }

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

  /* 前端先拦掉不合规文件：后端有同样的校验，但先给原因可以少一次往返，
   * 也避免把 10MB 的无效文件白传一遍。 */
  function validatePicked(list){
    var limit=maxFileBytes(),accepted=[],problems=[];
    list.forEach(function(file){
      var name=(file&&file.name)||'未命名文件';
      var ext=fileExt(name);
      if(MEDIA_EXTS.indexOf(ext)<0){problems.push('不接受 '+name+'：仅支持 '+MEDIA_EXTS.join(' '));return;}
      if((Number(file&&file.size)||0)>limit){problems.push(name+' 超过单文件上限 '+maxFileMB()+' MB');return;}
      accepted.push(file);
    });
    return {accepted:accepted,problems:problems};
  }
  function pickedFiles(){
    var input=document.getElementById('broadcast-media-input');
    return Array.from((input&&input.files)||[]);
  }

  /* change 只做校验和提示，不自动上传：音频可能有几百 MB 流量，上传必须由用户点按钮发起。 */
  function onMediaPicked(){
    var picked=pickedFiles();
    if(!picked.length){mediaStatus('请先选择音频文件');return;}
    var check=validatePicked(picked);
    if(check.problems.length){mediaStatus(check.problems.join('；'));return;}
    mediaStatus('已选择 '+check.accepted.length+' 个文件，可点击上传');
  }

  function uploadPicked(){
    if(uploading)return Promise.resolve();
    if(!CH.api||typeof CH.api.uploadMedia!=='function'){mediaStatus('当前版本不支持上传到媒体库');return Promise.resolve();}
    if(!allowAdmin('上传音频到媒体库'))return Promise.resolve();
    var picked=pickedFiles();
    if(!picked.length){mediaStatus('请先选择音频文件');return Promise.resolve();}
    var check=validatePicked(picked);
    if(check.problems.length){mediaStatus(check.problems.join('；'));return Promise.resolve();}
    var button=document.getElementById('broadcast-media-upload');
    var input=document.getElementById('broadcast-media-input');
    uploading=true;if(button)button.disabled=true;
    var done=0,failed=[];
    // 串行上传：并发太多会让浏览器和服务端同时占用大量内存，进度也不好读。
    var chain=Promise.resolve();
    check.accepted.forEach(function(file,index){
      chain=chain.then(function(){
        mediaStatus('正在上传 '+(index+1)+'/'+check.accepted.length+'：'+((file&&file.name)||'音频'));
        return CH.api.uploadMedia(file).then(function(result){
          if(result&&result.ok)done++;
          else failed.push(((file&&file.name)||'未命名文件')+'：'+((result&&result.error)||'上传失败'));
        });
      });
    });
    return chain.then(function(){
      uploading=false;if(button)button.disabled=false;
      if(input)input.value='';
      mediaStatus(failed.length?('上传完成 '+done+' 个，失败 '+failed.length+' 个：'+failed.join('；')):('已上传 '+done+' 个音频到媒体库'));
      return loadMedia();
    });
  }

  /* 媒体库条目加入播送队列：取回 Blob 后包装成 File 追加进 files，
     与手动选择的片段共用 segmentHTML/解码/发送，不新增发送路径。 */
  function addMediaToQueue(id){
    if(!id)return Promise.resolve();
    if(!CH.api||typeof CH.api.mediaBlob!=='function'){mediaStatus('当前版本不支持从媒体库取回音频');return Promise.resolve();}
    if(addingMedia[id])return Promise.resolve();
    var item=findMedia(id);
    if(!item){mediaStatus('媒体库中找不到该音频，请刷新后重试');return Promise.resolve();}
    addingMedia[id]=true;
    var name=String(item.name||('媒体库音频'+String(item.ext||'.wav')));
    var type=MEDIA_MIME[String(item.ext||'').toLowerCase()]||'audio/wav';
    mediaStatus('正在取回音频：'+name);
    return CH.api.mediaBlob(id).then(function(blob){
      files.push(new File([blob],name,{type:(blob&&blob.type)||type}));
      fileMeta.push({mediaId:id,name:name});
      var list=document.getElementById('broadcast-segments');
      if(list)list.innerHTML=segmentHTML();
      mediaStatus('已加入播送队列：'+name);
    }).catch(function(err){
      mediaStatus('取回音频失败：'+((err&&err.message)||'网络异常'));
    }).finally(function(){
      addingMedia[id]=false;
    });
  }

  function removeMedia(id){
    if(!id)return Promise.resolve();
    if(!CH.api||typeof CH.api.deleteMedia!=='function'){mediaStatus('当前版本不支持删除媒体库音频');return Promise.resolve();}
    if(!allowAdmin('删除媒体库音频'))return Promise.resolve();
    var item=findMedia(id);
    var label=(item&&item.name)||id;
    // 删除不可撤销，让用户在浏览器确认框里再确认一次。
    if(typeof global.confirm==='function'&&!global.confirm('确定从媒体库删除「'+label+'」？删除后无法恢复。'))return Promise.resolve();
    mediaStatus('正在删除：'+label);
    return CH.api.deleteMedia(id).then(function(result){
      if(result&&result.ok){mediaStatus('已删除：'+label);return loadMedia();}
      var reason=(result&&result.status===409)?'该音频正被播送任务引用，请先取消任务':'删除失败：'+((result&&result.error)||'未知原因');
      mediaStatus(reason);
    });
  }

  function loadMedia(){
    if(!CH.api||typeof CH.api.mediaLibrary!=='function')return Promise.resolve();
    var usage=document.getElementById('broadcast-media-usage');
    // Promise.resolve 包一层：个别环境/测试桩可能同步返回，避免 .then 直接抛。
    return Promise.resolve(CH.api.mediaLibrary()).then(function(data){
      media.items=Array.isArray(data&&data.items)?data.items:[];
      media.totalBytes=Number(data&&data.total_bytes)||0;
      media.limitBytes=Number(data&&data.limit_bytes)||0;
      media.maxFileBytes=Number(data&&data.max_file_bytes)||0;
      media.loaded=true;
      var list=document.getElementById('broadcast-media-list');
      if(list)list.innerHTML=mediaListHTML();
      var limit=document.getElementById('broadcast-media-limit');
      if(limit)limit.textContent=maxFileMB()+' MB';
      if(usage){
        usage.textContent=media.limitBytes>0
          ?('已用 '+fmtBytes(media.totalBytes)+' / '+fmtBytes(media.limitBytes))
          :('已用 '+fmtBytes(media.totalBytes));
      }
    }).catch(function(err){
      // 读不到容量不影响播送，只把原因留在状态栏。
      if(usage)usage.textContent='容量读取失败';
      mediaStatus('读取媒体库失败：'+((err&&err.message)||'网络异常'));
    });
  }

  function loadTasks(){
    if(!CH.api||typeof CH.api.broadcastTasks!=='function')return Promise.resolve();
    return Promise.resolve(CH.api.broadcastTasks()).then(function(data){
      tasks.items=Array.isArray(data&&data.items)?data.items:[];
      tasks.loaded=true;
      var list=document.getElementById('broadcast-tasks');
      if(list)list.innerHTML=taskListHTML();
    }).catch(function(err){
      var list=document.getElementById('broadcast-tasks');
      if(list)list.innerHTML='<div class="muted">任务记录读取失败，可点击刷新重试。</div>';
      taskStatus('读取任务记录失败：'+((err&&err.message)||'网络异常'));
    });
  }

  function cancelTask(id){
    if(!id)return Promise.resolve();
    if(!CH.api||typeof CH.api.updateBroadcastTask!=='function'){taskStatus('当前版本不支持取消任务');return Promise.resolve();}
    if(!allowAdmin('取消播送任务'))return Promise.resolve();
    taskStatus('正在取消任务…');
    return CH.api.updateBroadcastTask(id,{status:'canceled'}).then(function(result){
      if(result&&result.ok){
        // 取消走服务端：定时任务是否执行由服务端状态决定，和当前页面是否打开无关。
        taskStatus('任务已取消');
        return loadTasks();
      }
      // 运行中的任务后端会回 409：给出可操作的原因，而不是原始状态码。
      taskStatus((result&&result.status===409)?'任务正在播送，请先在上方停止播送':'取消失败：'+((result&&result.error)||'未知原因'));
    });
  }

  /* 精简测试桩可能没有鉴权模块；真实页面一定有，所以缺失时不要因为探测而拒绝操作。 */
  function allowAdmin(reason){
    if(!CH.auth||typeof CH.auth.requireAdmin!=='function')return true;
    return !!CH.auth.requireAdmin(reason);
  }

  /* 任务创建是旁路：失败只记录提示，绝不阻断播送，因为用户真正等的是设备出声。 */
  function createTask(ids,mediaIds,text,voice,when,scheduled){
    if(!CH.api||typeof CH.api.createBroadcastTask!=='function')return Promise.resolve(null);
    var payload={
      name:(scheduled?'定时广播 ':'广播 ')+fmtWhen(new Date().toISOString()),
      scheduled_at:scheduled?new Date(when).toISOString():'',
      device_ids:ids,
      media_ids:mediaIds,
      text:text||'',
      voice:text?(voice||''):''
    };
    return CH.api.createBroadcastTask(payload).then(function(result){
      if(result&&result.ok&&result.data&&result.data.item)return result.data.item.id;
      taskNote='（任务记录未创建：'+((result&&result.error)||'服务端拒绝')+'）';
      return null;
    }).catch(function(err){
      taskNote='（任务记录未创建：'+((err&&err.message)||'网络异常')+'）';
      return null;
    });
  }

  /* 任务状态上报串行排队：播送过程中每台设备完成都会上报一次，
   * 队列保证后端收到的 ok/failed 计数不会倒退。 */
  function patchTask(id,patch){
    if(!id||!CH.api||typeof CH.api.updateBroadcastTask!=='function')return Promise.resolve(null);
    function apply(){
      return CH.api.updateBroadcastTask(id,patch).then(function(result){
        return result;
      }).catch(function(){
        // 状态机拒绝（例如任务已被取消）不需要打扰用户：刷新任务记录即可看到真实状态。
        return null;
      });
    }
    taskPatchQueue=taskPatchQueue.then(apply,apply);
    return taskPatchQueue;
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
    // 定时与否在此一次定死：后面只按这条判断走一个分支，不再根据等待期间变化的时钟改道。
    var scheduled=when>Date.now();
    // 任务记录里只需要本次用到的媒体库 id；本地选择的文件没有 id，不上报。
    var mediaIds=fileMeta.filter(function(m){return m&&m.mediaId;}).map(function(m){return m.mediaId;});
    var textInput=document.getElementById('broadcast-text'),voiceInput=document.getElementById('broadcast-voice');
    var textValue=textInput?Array.from(String(textInput.value||'')).slice(0,200).join('').trim():'';
    var voiceValue=voiceInput?String(voiceInput.value||'cmn'):'cmn';
    taskNote='';
    job=new AbortController();
    var signal=job.signal,context,segments=[],total=0,sent=0;
    var taskId=null,okCount=0,failCount=0,ended=false;
    button.disabled=true;stop.hidden=false;
    try{
      // 建任务排在解码之前：定时任务要立刻出现在记录里，用户才能确认“已经排上了”。
      taskId=await createTask(ids,mediaIds,textValue,voiceValue,when,scheduled);
      if(scheduled){
        // 定时播送交给服务端执行器：建出 scheduled 任务后本页就结束，不等时钟、不解码、不发帧。
        // 也绝不能在这里 PATCH running——执行器只认领 scheduled 任务，抢标会让任务永远没人执行。
        ended=true;
        if(taskId){
          status.textContent='已计划于 '+new Date(when).toLocaleString()+' 播送，由服务端在到点后执行，关闭本页不影响';
          loadTasks();
        }else{
          status.textContent='定时播送未创建'+(taskNote||'（当前版本不支持创建播送任务）');
        }
        return;
      }
      // Immediate jobs are also executed by the server. This keeps broadcasting
      // alive when the page is hidden or the user navigates elsewhere.
      ended=true;
      if(taskId){
        status.textContent='已提交，服务端正在播送，关闭本页不影响';
        loadTasks();
      }else{
        status.textContent='播送任务未创建'+(taskNote||'');
      }
      return;
      if(taskId){
        patchTask(taskId,{status:'running',ok_devices:0,failed_devices:0});
        loadTasks();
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
      // 每台设备一结束就回报一次进度，任务记录里能实时看到成功/失败台数。
      var results=await Promise.allSettled(ids.map(function(id){
        return sendDevice(id,segments,signal,progress).then(function(){
          okCount++;
          patchTask(taskId,{status:'running',ok_devices:okCount,failed_devices:failCount});
        },function(err){
          failCount++;
          patchTask(taskId,{status:'running',ok_devices:okCount,failed_devices:failCount});
          throw err;
        });
      }));
      var errors=[];
      results.forEach(function(result,i){
        if(result.status==='fulfilled')return;
        var device=CH.store.state.devices.find(function(d){return d.ID===ids[i];});
        errors.push((device?.Name||ids[i])+'（'+(result.reason?.message||'发送失败')+'）');
      });
      status.textContent='发送完成 '+(ids.length-errors.length)+'/'+ids.length+' 台'+(errors.length?'，失败设备：'+errors.join('、'):'')+taskNote;
      if(taskId&&!ended){
        // 全部失败才算 failed；部分成功仍记为 done，失败详情留在 error 与计数里。
        var finalStatus=failCount>0&&okCount===0?'failed':'done';
        ended=true;
        patchTask(taskId,{status:finalStatus,ok_devices:okCount,failed_devices:failCount,error:errors.join('；')}).then(function(){loadTasks();});
      }
    }catch(err){
      var message=(err&&err.message)||'音频通道异常';
      if(taskId&&!ended){
        ended=true;
        patchTask(taskId,{status:signal.aborted?'canceled':'failed',ok_devices:okCount,failed_devices:failCount,error:signal.aborted?'':message}).then(function(){loadTasks();});
      }
      status.textContent='播送中断：'+message;
    }finally{
      // 提前 return（例如中途停止）不会进 catch，这里补报一次，任务不会永远停在执行中。
      if(taskId&&!ended){
        ended=true;
        patchTask(taskId,{status:signal.aborted?'canceled':'failed',ok_devices:okCount,failed_devices:failCount,error:signal.aborted?'':'播送中断'}).then(function(){loadTasks();});
      }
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
      fileMeta.push({mediaId:null});
      document.getElementById('broadcast-segments').innerHTML=segmentHTML();
      if(input.value.trim()===text)input.value='';
      status.textContent='语音已加入片段';
    }catch(err){status.textContent=err.message||'语音生成失败';}
    finally{button.disabled=false;if(speechRequest===request)speechRequest=null;}
  }

  function mount(){
    document.getElementById('broadcast-speech').addEventListener('click',addSpeech);
    var input=document.getElementById('broadcast-files'),list=document.getElementById('broadcast-segments');
    input.addEventListener('change',function(){
      var picked=Array.from(input.files||[]);
      files=files.concat(picked);
      // fileMeta 与 files 必须一一对应，否则移除片段后媒体 id 会错位。
      fileMeta=fileMeta.concat(picked.map(function(){return {mediaId:null};}));
      input.value="";list.innerHTML=segmentHTML();
    });
    list.addEventListener('click',function(e){
      var b=e.target.closest('[data-remove-segment]');if(!b)return;
      var index=Number(b.dataset.removeSegment);
      files.splice(index,1);fileMeta.splice(index,1);
      input.value='';list.innerHTML=segmentHTML();
    });
    document.getElementById('broadcast-start').addEventListener('click',broadcast);
    document.getElementById('broadcast-stop').addEventListener('click',cancel);
    document.getElementById('broadcast-record').addEventListener('click',toggleRecord);

    // 以下元素只在完整页面渲染后存在；精简测试桩下 getElementById 会返回空对象，因此逐个判空。
    var mediaInput=document.getElementById('broadcast-media-input');
    if(mediaInput)mediaInput.addEventListener('change',onMediaPicked);
    var uploadButton=document.getElementById('broadcast-media-upload');
    if(uploadButton)uploadButton.addEventListener('click',function(){return uploadPicked();});
    var mediaList=document.getElementById('broadcast-media-list');
    if(mediaList)mediaList.addEventListener('click',function(e){
      var target=e&&e.target;
      var add=actionTarget(target,'data-media-add');
      if(add)return addMediaToQueue(add.value);
      var del=actionTarget(target,'data-media-del');
      if(del)return removeMedia(del.value);
    });
    var refresh=document.getElementById('broadcast-tasks-refresh');
    if(refresh)refresh.addEventListener('click',function(){return loadTasks();});
    var taskList=document.getElementById('broadcast-tasks');
    if(taskList)taskList.addEventListener('click',function(e){
      var btn=actionTarget(e&&e.target,'data-task-cancel');
      if(btn)return cancelTask(btn.value);
    });

    // 能力探测：精简测试桩的 hub.api 没有媒体库/任务方法，这里静默跳过，保证页面仍能挂载。
    if(CH.api&&typeof CH.api.mediaLibrary==='function')loadMedia();
    if(CH.api&&typeof CH.api.broadcastTasks==='function')loadTasks();
  }

  async function toggleRecord(){
    var button=document.getElementById('broadcast-record'),status=document.getElementById('broadcast-record-status');
    if(recorder){recorder.stop();button.textContent='录音';return;}
    if(!navigator.mediaDevices||!navigator.mediaDevices.getUserMedia||!global.MediaRecorder){status.textContent='当前浏览器不支持录音';return;}
    try{
      var stream=await navigator.mediaDevices.getUserMedia({audio:true});
      recordChunks=[];recorder=new MediaRecorder(stream);
      recorder.ondataavailable=function(e){if(e.data.size)recordChunks.push(e.data);};
      recorder.onstop=function(){stream.getTracks().forEach(function(t){t.stop();});var blob=new Blob(recordChunks,{type:recorder.mimeType||'audio/webm'});files.push(new File([blob],'录音-'+new Date().toISOString().replace(/[:.]/g,'-')+'.webm',{type:blob.type}));fileMeta.push({mediaId:null});var list=document.getElementById('broadcast-segments');if(list)list.innerHTML=segmentHTML();status.textContent='录音已加入片段';recorder=null;};
      recorder.start();button.textContent='停止录音';status.textContent='正在录音…';
    }catch(err){status.textContent='无法访问麦克风：'+(err.message||'权限被拒绝');recorder=null;}
  }
  function unmount(){cancel();if(speechRequest){speechRequest.abort();speechRequest=null;}if(recorder?.state==='recording')recorder.stop();}
  CH.Broadcast={encode:encode,chunks:chunks,pacedSend:pacedSend};
  CH.router.register('broadcast',{title:'广播中心',render:render,mount:mount,unmount:unmount});
})(window);
