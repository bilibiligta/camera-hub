/* 广播任务由服务端执行。本页仅保存尚未提交的草稿和服务端列表快照。 */
(function (global) {
  'use strict';
  const CH = global.CH = global.CH || {}, u = CH.ui;
  const extensions = ['.wav','.mp3','.m4a','.aac','.ogg','.flac','.webm'];
  const fileLimit = 10 * 1024 * 1024, itemLimit = 20;
  const labels = {pending:'待执行',scheduled:'已计划',running:'执行中',done:'已完成',failed:'失败',canceled:'已取消'};
  const el = id => document.getElementById('broadcast-' + id);
  const byId = id => document.getElementById(id);
  const esc = value => u.esc(String(value ?? ''));
  let dispose;

  // 保留对外导出的编码、分包和节奏工具。广播页面不创建对讲会话。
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
  function fileExt(name){var s=String(name||''),i=s.lastIndexOf('.');return i<0?'':s.slice(i).toLowerCase();}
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

  function fmtWhen(value, separator = ' ') {
    const d = new Date(value);
    if (!value || !Number.isFinite(d.getTime())) return '';
    const pad = n => String(n).padStart(2, '0');
    return [d.getFullYear(),pad(d.getMonth()+1),pad(d.getDate())].join('-') + separator +
      [d.getHours(),d.getMinutes(),d.getSeconds()].map(pad).join(':');
  }

  function show(dialog) {
    if (dialog.open) return;
    if (dialog.showModal) dialog.showModal();
    else dialog.setAttribute('open','');
  }

  function close(dialog) {
    if (!dialog.open) return;
    if (dialog.close) dialog.close();
    else dialog.removeAttribute('open');
  }

  function action(event, key) {
    for (let node = event.target; node; node = node.parentNode) {
      if (node.dataset?.[key] != null) return node.dataset[key];
      if (node === event.currentTarget) break;
    }
  }

  function render() {
    const devices = CH.store.state.devices.filter(d => d.Enabled && d.Capabilities?.Talk);
    const speakers = CH.store.state.devices.filter(d => d.Enabled && d.Protocol === 'onvif').map(d =>
      '<option value="' + esc(d.ID) + '">' + esc(d.Name || d.ID) + '</option>').join('');
    const targets = devices.map(d =>
      '<label><input type="checkbox" name="broadcast-device" value="' + esc(d.ID) + '">' +
      esc(d.Name || d.ID) + '<small>' + esc(CH.store.PROTOCOL_LABELS[d.Protocol] || d.Protocol) + '</small></label>'
    ).join('');
    const accept = ' accept="' + extensions.join(',') + '" multiple>';
    return '<div id="bc-root">' +
      '<section class="page-head"><div><h1>广播中心</h1></div><div class="page-head-actions">' +
        '<button id="broadcast-new" class="button button-primary">新建任务</button>' +
        '<button id="broadcast-library-open" class="button">媒体库管理</button></div></section>' +
      (speakers ? '<details class="card"><summary>设备喇叭音量</summary>' +
        '<p class="muted">选择已接入的 ONVIF 设备。保存后立即改变设备音量，也会影响之后的广播和对讲。</p>' +
        '<div class="row"><label class="field">设备<select id="broadcast-speaker">' + speakers + '</select></label>' +
        '<button class="button" id="broadcast-speaker-read">读取音量</button></div>' +
        '<div id="broadcast-speaker-controls" hidden><div class="row">' +
        '<label class="field">喇叭音量<input type="range" step="1" id="broadcast-speaker-level"></label>' +
        '<output id="broadcast-speaker-value" for="broadcast-speaker-level"></output>' +
        '<button class="button" id="broadcast-speaker-save" disabled>保存到设备</button></div></div>' +
        '<small role="status" id="broadcast-speaker-status"></small></details>' : '') +
      '<section class="card"><div class="card-head"><h2>任务记录 <small id="broadcast-count"></small></h2>' +
        '<button class="button button-sm" id="broadcast-tasks-refresh">刷新记录</button></div>' +
        '<div id="broadcast-tasks" class="bc-scroll"></div>' +
        '<div class="card-foot"><span id="broadcast-tasks-status" role="status">提交后由服务端播送，关闭页面不影响任务。</span></div>' +
      '</section>' +
      '<dialog id="bc-dialog" aria-labelledby="broadcast-title">' +
        '<div class="bc-bar"><strong id="broadcast-title">新建任务</strong><button class="button button-sm" id="broadcast-close">关闭</button></div>' +
        '<label class="field">任务名称<input id="broadcast-name" maxlength="120" placeholder="广播任务"></label>' +
        '<div class="bc-sources">' +
          '<div><strong>音频文件</strong><button class="button button-sm" id="broadcast-pick">上传音频</button>' +
            '<input type="file" hidden id="broadcast-files"' + accept +
            '<select id="broadcast-media-select" aria-label="选择媒体库音频"></select>' +
            '<button class="button button-sm" id="broadcast-media-append">引用所选音频</button>' +
            '<small>上传和录音每个文件最多 10 MB，提交时存入媒体库。</small></div>' +
          '<div><strong>在线录音</strong><button class="button button-sm" id="broadcast-record">开始录音</button>' +
            '<small id="broadcast-record-status" role="status">停止后自动加入片段。</small></div>' +
          '<div><strong>文字转语音</strong><textarea id="broadcast-text" rows="2" aria-label="广播文字" placeholder="最多 200 字，默认在片段后播读"></textarea>' +
            '<select id="broadcast-voice" aria-label="合成语言"><option value="cmn">普通话</option><option value="en-us">英语</option></select>' +
            '<button class="button button-sm" id="broadcast-speech">离线合成并加入片段</button><small id="speech-status" role="status"></small></div>' +
        '</div>' +
        '<div id="bc-queue"><div id="broadcast-segments" class="row"></div></div>' +
        '<strong>接收设备</strong><div class="bc-targets">' +
          (targets || '<small>没有已启用且支持对讲的设备。</small>') +
        '</div><div class="row broadcast-actions">' +
          '<label class="field">播报时间<input id="broadcast-at" type="datetime-local" step="1"></label>' +
          '<button class="button" id="broadcast-now">此刻</button>' +
          '<button class="button button-primary" id="broadcast-start"' + (devices.length ? '' : ' disabled') + '>开始播报</button>' +
          '<button class="button" id="broadcast-stop" hidden>取消上传</button>' +
        '</div><div id="broadcast-status" class="broadcast-status" role="status"></div>' +
      '</dialog>' +
      '<dialog class="modal" id="broadcast-library" aria-labelledby="broadcast-library-title">' +
        '<div class="bc-bar"><strong id="broadcast-library-title">媒体库管理</strong><button class="button button-sm" id="broadcast-library-close">关闭</button></div>' +
        '<label class="field">添加音频（每个文件最多 10 MB）<input type="file" id="broadcast-media-input"' + accept + '</label>' +
        '<div class="row mt-3"><button class="button button-sm" id="broadcast-media-upload">上传</button>' +
          '<button class="button button-sm" id="broadcast-media-rename">重命名</button>' +
          '<button class="button button-sm" id="broadcast-media-delete">删除所选</button></div>' +
        '<div role="status" id="broadcast-media-status"></div><small id="broadcast-media-usage"></small>' +
        '<div class="bc-scroll" id="broadcast-media-list"></div>' +
      '</dialog></div>';
  }

  function taskRow(task) {
    const id = esc(task.id);
    const stop = task.status === 'running'
      ? '<button class="button button-sm" data-task-stop="' + id + '">停止</button>'
      : ['pending','scheduled'].includes(task.status)
        ? '<button class="button button-sm" data-task-cancel="' + id + '">取消</button>' : '';
    const summary = [task.media_ids?.length ? task.media_ids.length + ' 段音频' : '', task.text ? '文字' : '', (task.device_ids || []).length + ' 台设备'].filter(Boolean).join(' · ');
    const detail = task.error ? ' · ' + esc(task.error) : '';
    return '<div class="bc-line" data-task-id="' + id + '">' +
      '<div><strong>' + esc(task.name || '广播任务') + '</strong><div class="bc-content">' + summary + '</div>' +
      '<small>' + fmtWhen(task.scheduled_at || task.created_at) + ' · 成功 ' + (Number(task.ok_devices)||0) +
      ' / 失败 ' + (Number(task.failed_devices)||0) + detail + '</small></div>' +
      '<span class="badge">' + (labels[task.status] || '未知') + '</span>' + stop +
      '<button class="button button-sm" data-task-replay="' + id + '">重发</button></div>';
  }

  function mediaRow(item) {
    const id = esc(item.id), name = esc(item.name);
    return '<div class="bc-line" data-media-id="' + id + '">' +
      '<input type="checkbox" name="broadcast-media" value="' + id + '" aria-label="选择 ' + name + '">' +
      '<div><strong>' + name + '</strong><br><small>' + esc(fmtBytes(item.size)) + ' · ' + esc(item.ext) + '</small></div>' +
      '<button class="button button-sm" data-media-add="' + id + '">引用</button>' +
      '<button class="button button-sm" data-media-del="' + id + '">删除</button></div>';
  }

  function checkFiles(files, limit) {
    for (const file of files) {
      if (!extensions.includes(fileExt(file.name))) return '不支持该音频格式，仅支持 ' + extensions.join(' ');
      if (!(file.size > 0)) return '音频为空，请重新选择';
      if (file.size > limit) return '单个音频不能超过 10 MB';
    }
    return '';
  }

  function mount() {
    const api = CH.api, editor = byId('bc-dialog'), library = el('library');
    const status = message => { el('status').textContent = message; };
    const mediaStatus = message => { el('media-status').textContent = message; };
    const taskStatus = message => { el('tasks-status').textContent = message; };
    const admin = reason => CH.auth.requireAdmin(reason);
    const on = (id, type, fn) => el(id).addEventListener(type, fn);
    const selected = name => Array.from(document.querySelectorAll('input[name="broadcast-' + name + '"]:checked'), node => node.value);
    let disposed = false, mediaVersion = 0, taskVersion = 0, pollTimer;
    let media = [], tasks = [], clips = [], maxBytes = fileLimit, instant = '';
    let speech, recording, submission, managing = false;
    const findMedia = id => media.find(item => item.id === id);

    const speaker = el('speaker'), controls = el('speaker-controls'), level = el('speaker-level');
    let speakerRequest, currentVolume;
    function resetSpeaker() {
      speakerRequest?.abort();
      speakerRequest = currentVolume = null;
      controls.hidden = true;
      el('speaker-read').disabled = false;
      el('speaker-status').textContent = '';
    }
    function showLevel() {
      el('speaker-value').textContent = level.value + '（范围 ' + level.min + ' 至 ' + level.max + '）';
      el('speaker-save').disabled = Number(level.value) === currentVolume?.level || !!speakerRequest;
    }
    async function speakerVolume(save) {
      if (disposed || speakerRequest || !speaker.value || !admin('管理设备喇叭音量')) return;
      const id = speaker.value, wanted = Number(level.value);
      if (save && (!currentVolume || currentVolume.id !== id || !Number.isInteger(wanted) ||
          wanted < currentVolume.min || wanted > currentVolume.max || wanted === currentVolume.level)) return;
      const request = speakerRequest = new AbortController();
      const info = el('speaker-status');
      el('speaker-read').disabled = el('speaker-save').disabled = level.disabled = true;
      speaker.disabled = save;
      info.textContent = save ? '正在保存并回读设备音量…' : '正在读取设备音量…';
      try {
        const data = await api.request(save ? 'PUT' : 'GET', '/api/v1/broadcast/speaker/' + encodeURIComponent(id),
          save ? {level:wanted} : undefined, {signal:request.signal, timeoutMs:12000});
        if (disposed || speakerRequest !== request || speaker.value !== id) return;
        if (![data?.min,data?.max,data?.level].every(Number.isInteger) || data.min >= data.max ||
            data.level < data.min || data.level > data.max || (save && data.level !== wanted)) throw new Error();
        currentVolume = {id,level:data.level,min:data.min,max:data.max};
        level.min = String(data.min);
        level.max = String(data.max);
        level.value = String(data.level);
        showLevel();
        controls.hidden = false;
        info.textContent = save ? '已保存，设备回读音量为 ' + data.level : '设备当前音量为 ' + data.level;
      } catch (err) {
        if (disposed || speakerRequest !== request) return;
        controls.hidden = true;
        currentVolume = null;
        info.textContent = err.status === 403 ? '安全停期间无法调节音量' :
          (!save && err.status === 400 ? '此设备未提供可调的喇叭音量' : '未能确认设备音量，请重新读取');
      } finally {
        if (!disposed && speakerRequest === request) {
          speakerRequest = null;
          speaker.disabled = el('speaker-read').disabled = level.disabled = false;
        }
      }
    }
    if (speaker) {
      on('speaker','change',resetSpeaker);
      on('speaker-level','input',showLevel);
      on('speaker-read','click',() => speakerVolume(false));
      on('speaker-save','click',() => speakerVolume(true));
    }

    function drawClips() {
      el('segments').innerHTML = clips.map((clip,i) => {
        const item = clip.file || findMedia(clip.id);
        const title = item ? item.name + ' · ' + fmtBytes(item.size) : '音频不可用，请移除或替换';
        return '<button type="button" class="button button-sm" data-remove-segment="' + i +
          '" aria-label="移除片段 ' + (i+1) + '">' + (i+1) + '. ' + esc(title) + ' ×</button>';
      }).join('');
    }

    async function loadMedia() {
      if (!api.mediaLibrary || disposed) return;
      const version = ++mediaVersion;
      try {
        const data = await api.mediaLibrary();
        if (disposed || version !== mediaVersion) return;
        media = Array.isArray(data?.items) ? data.items : [];
        maxBytes = Math.min(fileLimit, Number(data?.max_file_bytes) || fileLimit);
        el('media-list').innerHTML = media.map(mediaRow).join('') || '<div class="muted">媒体库为空</div>';
        el('media-usage').textContent = media.length + ' / 20 个 · 已用 ' + fmtBytes(data?.total_bytes) +
          (data?.limit_bytes ? ' / ' + fmtBytes(data.limit_bytes) : '');
        const picker = el('media-select'), chosen = picker.value;
        picker.innerHTML = '<option value="">选择媒体库音频</option>' + media.map(item =>
          '<option value="' + esc(item.id) + '">' + esc(item.name) + '</option>').join('');
        if (findMedia(chosen)) picker.value = chosen;
        drawClips();
      } catch {
        if (!disposed && version === mediaVersion) mediaStatus('媒体库读取失败，请重新打开。');
      }
    }

    async function loadTasks() {
      if (!api.broadcastTasks || disposed) return;
      const version = ++taskVersion;
      if (pollTimer) global.clearTimeout(pollTimer);
      try {
        const data = await api.broadcastTasks();
        if (disposed || version !== taskVersion) return;
        tasks = Array.isArray(data?.items) ? data.items : [];
        el('tasks').innerHTML = tasks.map(taskRow).join('') || '<div class="card-pad muted">暂无播送任务</div>';
        el('count').textContent = tasks.length + ' / 20';
      } catch {
        if (!disposed && version === taskVersion) taskStatus('任务记录读取失败，请刷新重试。');
      }
      if (!disposed && version === taskVersion && global.setTimeout && tasks.some(t => ['scheduled','pending','running'].includes(t.status))) {
        pollTimer = global.setTimeout(loadTasks, 3000);
      }
    }

    function now() {
      const input = el('at');
      input.value = fmtWhen(new Date(), 'T');
      instant = input.value;
      status('点击开始播报后立即执行');
    }

    function openTask(task) {
      if (submission || !admin(task ? '重发广播' : '新建广播任务')) return;
      el('title').textContent = task ? '重发任务' : '新建任务';
      el('name').value = task?.name || '';
      el('text').value = task?.text || '';
      el('voice').value = task?.voice || 'cmn';
      el('record-status').textContent = '停止后自动加入片段。';
      byId('speech-status').textContent = '';
      clips = (task?.media_ids || []).map(id => ({id}));
      let restored = 0;
      for (const input of document.querySelectorAll('input[name="broadcast-device"]')) {
        input.checked = !!task?.device_ids?.includes(input.value);
        if (input.checked) restored++;
      }
      now();
      if (task?.device_ids?.length > restored) status('部分原设备已不可用，请核对本次接收设备。');
      drawClips();
      show(editor);
    }

    function appendMedia(id) {
      if (submission) return;
      if (!findMedia(id)) { status('请从媒体库选择音频'); return; }
      clips.push({id});
      drawClips();
      status('已引用媒体库音频');
    }

    async function cancelTask(id) {
      if (!admin('停止或取消广播')) return;
      try {
        const result = await api.updateBroadcastTask(id,{status:'canceled'});
        if (disposed) return;
        taskStatus(result?.ok ? '任务已取消' : '未能取消，请检查最新任务状态。');
      } catch {
        if (!disposed) taskStatus('未确认取消，请刷新查看。');
      }
      await loadTasks();
    }

    on('new','click', () => openTask());
    on('now','click', now);
    on('at','input', () => { instant = ''; status(el('at').value ? '按所选时间播报' : '点击开始播报后立即执行'); });
    on('tasks-refresh','click',loadTasks);
    on('tasks','click',event => {
      const id = action(event,'taskStop') || action(event,'taskCancel');
      if (id) return cancelTask(id);
      const replay = action(event,'taskReplay');
      const task = replay && tasks.find(t => t.id === replay);
      if (task) openTask(task);
    });
    on('pick','click', () => el('files').click());
    on('files','change', () => {
      const input = el('files'), picked = Array.from(input.files || []);
      input.value = '';
      if (submission || !picked.length) return;
      const error = checkFiles(picked,maxBytes);
      if (error) { status(error); return; }
      clips.push(...picked.map(file => ({file})));
      drawClips();
      status('已加入音频，点击片段可移除');
    });
    on('segments','click',event => {
      const index = Number(action(event,'removeSegment'));
      if (submission || !Number.isInteger(index) || index < 0 || index >= clips.length) return;
      clips.splice(index,1);
      drawClips();
    });
    on('media-append','click', () => appendMedia(el('media-select').value));

    // 媒体管理与任务草稿共用服务端 ID，重发不下载、不重新上传。
    async function manage(operation) {
      if (managing || !admin('管理广播音频')) return;
      managing = true;
      try {
        const message = await operation();
        if (!disposed && message) mediaStatus(message);
      } catch {
        if (!disposed) mediaStatus('操作未完成，请检查媒体库后重试。');
      } finally {
        managing = false;
        await loadMedia();
      }
    }

    function uploadError(result) {
      if (!result?.status) return '网络异常或上传超时，请检查连接。';
      if (result.status === 401 || result.status === 403) return '请检查登录状态和管理员权限。';
      if (result.status === 413) return '单个音频文件不能超过 10 MB。';
      if (result.status >= 500) return '广播存储读写失败，请检查目录写权限和磁盘空间。';
      if (result.status === 400 && /最多|总容量/.test(result.error)) return '媒体库已满，请删除不再使用的音频。';
      return '请检查文件格式、大小和音频内容。';
    }

    function removeMedia(ids) {
      if (!ids.length) { mediaStatus('请先选择要删除的音频'); return; }
      if (!global.confirm('确认删除所选的 ' + ids.length + ' 个音频？删除后关联历史任务将无法直接重发。')) return;
      return manage(async () => {
        let deleted = 0, inUse = 0;
        for (const id of ids) {
          if (disposed) return;
          const result = await api.deleteMedia(id);
          if (result?.ok) deleted++;
          else if (result?.status === 409) inUse++;
        }
        return '已删除 ' + deleted + ' 个，未删除 ' + (ids.length-deleted) + ' 个' +
          (inUse ? '，其中 ' + inUse + ' 个仍被任务使用' : '');
      });
    }

    on('library-open','click', () => {
      mediaStatus('');
      show(library);
      loadMedia();
    });
    on('library-close','click', () => close(library));
    on('media-list','click',event => {
      const add = action(event,'mediaAdd'), del = action(event,'mediaDel');
      if (add && !submission && admin('引用广播音频')) {
        close(library);
        openTask();
        appendMedia(add);
      } else if (del) return removeMedia([del]);
    });
    on('media-delete','click', () => removeMedia(selected('media')));
    on('media-rename','click', () => {
      const ids = selected('media'), item = findMedia(ids[0]);
      if (ids.length !== 1 || !item) { mediaStatus('请勾选一个音频重命名'); return; }
      if (!admin('重命名广播音频')) return;
      const name = global.prompt('音频名称',item.name)?.trim();
      if (!name) return;
      if (Array.from(name).length > 120) { mediaStatus('名称最多 120 字'); return; }
      return manage(async () => (await api.renameMedia(item.id,name))?.ok ? '已重命名' : '重命名失败');
    });
    on('media-input','change', () => {
      const files = Array.from(el('media-input').files || []);
      mediaStatus(checkFiles(files,maxBytes) || '已选择 ' + files.length + ' 个音频');
    });
    on('media-upload','click', () => {
      const input = el('media-input'), files = Array.from(input.files || []);
      if (!files.length) { mediaStatus('请先选择音频文件'); return; }
      const error = checkFiles(files,maxBytes);
      if (error) { mediaStatus(error); return; }
      if (media.length + files.length > itemLimit) { mediaStatus('媒体库最多 20 个音频，请先删除旧音频'); return; }
      return manage(async () => {
        let uploaded = 0;
        for (const file of files) {
          if (disposed) return;
          mediaStatus('正在上传 ' + (uploaded+1) + ' / ' + files.length);
          const result = await api.uploadMedia(file);
          if (!result?.ok) return '已上传 ' + uploaded + ' 个，其余未上传。' + uploadError(result);
          uploaded++;
        }
        input.value = '';
        return '已上传 ' + uploaded + ' 个音频';
      });
    });

    on('speech','click',async () => {
      if (speech || submission || !admin('生成文字广播')) return;
      const input = el('text'), text = input.value.trim(), note = byId('speech-status'), button = el('speech');
      if (!text || Array.from(text).length > 200) { note.textContent = '请输入 1 至 200 字'; return; }
      const controller = speech = new AbortController();
      button.disabled = true;
      note.textContent = '正在本地合成…';
      try {
        const blob = await api.speech(text,el('voice').value,controller.signal);
        if (controller.signal.aborted) return;
        const file = new File([blob],'文字广播-' + (clips.length+1) + '.wav',{type:'audio/wav'});
        const error = checkFiles([file],maxBytes);
        if (error) { note.textContent = error; return; }
        clips.push({file});
        if (input.value.trim() === text) input.value = '';
        drawClips();
        note.textContent = '语音已加入片段';
      } catch {
        if (!controller.signal.aborted) note.textContent = '本地语音合成失败，请重试。';
      } finally {
        if (speech === controller) { speech = null; button.disabled = false; }
      }
    });

    function endRecording(session, message) {
      session.stream?.getTracks().forEach(track => track.stop());
      session.stream = null;
      if (recording !== session) return;
      recording = null;
      el('record').textContent = '开始录音';
      el('record').disabled = false;
      el('record-status').textContent = message;
    }

    on('record','click',async () => {
      const button = el('record'), note = el('record-status');
      if (submission || !admin('录制广播音频')) return;
      if (recording) {
        if (recording.recorder?.state === 'recording') {
          button.disabled = true;
          recording.recorder.stop();
        }
        return;
      }
      if (!navigator.mediaDevices?.getUserMedia || !global.MediaRecorder) {
        note.textContent = '当前浏览器不支持录音'; return;
      }
      const session = recording = {parts:[],size:0};
      button.disabled = true;
      try {
        session.stream = await navigator.mediaDevices.getUserMedia({audio:true});
        if (recording !== session) { endRecording(session,''); return; }
        const recorder = session.recorder = new global.MediaRecorder(session.stream);
        recorder.ondataavailable = event => {
          if (session !== recording || session.error || !event.data.size) return;
          session.size += event.data.size;
          if (session.size > maxBytes) {
            session.parts.length = 0;
            session.error = '录音超过 10 MB，已停止且未保存，请重新录制。';
            if (recorder.state === 'recording') recorder.stop();
            return;
          }
          session.parts.push(event.data);
        };
        recorder.onerror = () => endRecording(session,'录音失败，请重试。');
        recorder.onstop = () => {
          if (recording !== session) return;
          if (session.error || !session.size) { endRecording(session,session.error || '录音为空'); return; }
          const type = recorder.mimeType || session.parts[0].type || 'audio/webm';
          const ext = /mp4/i.test(type) ? '.m4a' : /ogg/i.test(type) ? '.ogg' : /wav/i.test(type) ? '.wav' : '.webm';
          const file = new File(session.parts,'录音-' + Date.now() + ext,{type});
          endRecording(session,'录音已加入片段');
          clips.push({file});
          drawClips();
        };
        recorder.start(1000);
        button.disabled = false;
        button.textContent = '停止录音';
        note.textContent = '录音中，每段最多 10 MB';
      } catch {
        endRecording(session,'无法录音，请检查麦克风权限。');
      }
    });

    function freezeDraft(disabled) {
      for (const id of ['name','pick','files','media-select','media-append','record','text','voice','speech','at','now','start']) {
        el(id).disabled = disabled;
      }
      for (const target of document.querySelectorAll('input[name="broadcast-device"]')) {
        target.disabled = disabled;
      }
    }

    // 本地片段逐一落库。已成功的 ID 留在草稿中，重试时只传剩余文件。
    async function submit() {
      if (submission || !admin('发送设备广播')) return;
      if (speech || recording) { status('请先完成录音或语音合成'); return; }
      const ids = selected('device');
      const text = String(el('text').value || '').trim();
      const input = el('at'), at = input.value;
      const scheduled = at && at !== instant;
      const time = scheduled ? new Date(at) : null;
      if (input.validity?.badInput || (scheduled && (!Number.isFinite(+time) || +time <= Date.now()))) {
        status('请选择未来的发送时间，或点击此刻'); return;
      }
      if (!ids.length) { status('请先选择接收设备'); return; }
      if (!clips.length && !text) { status('请添加音频或输入广播文字'); return; }
      if (Array.from(text).length > 200) { status('文字广播最多 200 字'); return; }
      if (ids.length > 50 || clips.length > 50) { status('每个任务最多 50 台设备、50 个片段'); return; }
      if (tasks.filter(t => ['running','scheduled','pending'].includes(t.status)).length >= itemLimit) {
        status('已有 20 个未结束任务，请等待完成或取消任务'); return;
      }
      if (clips.some(clip => clip.id && !findMedia(clip.id))) { status('引用音频不可用，请移除或替换后重试'); return; }
      const files = clips.filter(clip => clip.file).map(clip => clip.file);
      const error = checkFiles(files,maxBytes);
      if (error) { status(error); return; }
      if (files.length && media.length + files.length > itemLimit) {
        status('媒体库最多 20 个音频，请先释放空间或引用已有音频'); return;
      }
      const body = {
        name:String(el('name').value || '').trim() || '广播任务',
        device_ids:ids, media_ids:[], text, voice:text ? el('voice').value || 'cmn' : '',
        scheduled_at:scheduled ? time.toISOString() : ''
      };
      const job = submission = {controller:new AbortController(),creating:false};
      const stop = el('stop');
      freezeDraft(true);
      stop.hidden = !files.length;
      let uploaded = 0;
      try {
        for (const clip of clips) {
          if (clip.file) {
            status('正在保存音频 ' + (uploaded+1) + ' / ' + files.length);
            const result = await api.uploadMedia(clip.file,job.controller.signal);
            if (job.controller.signal.aborted) return;
            const item = result?.data?.item;
            if (!result?.ok || !item?.id) {
              status('上传失败，任务未创建。' + uploadError(result));
              return;
            }
            media.push({name:clip.file.name,size:clip.file.size,...item});
            clip.id = item.id;
            delete clip.file;
            uploaded++;
          }
          body.media_ids.push(clip.id);
        }
        // 提交以后服务端独立持有任务，离开页面不发送取消请求。
        stop.hidden = true;
        if (scheduled && +time <= Date.now()) { status('上传期间已过预约时间，请重新选择'); return; }
        job.creating = true;
        el('close').disabled = true;
        status('正在提交任务…');
        const result = await api.createBroadcastTask(body);
        if (disposed) return;
        if (!result?.ok || !result?.data?.item?.id) {
          status(result?.status === 409 ? '已有 20 个未结束任务，请等待完成或取消任务' :
            result?.status === 400 ? '提交失败，请检查音频、设备和播报时间' : '未确认创建，请先刷新任务记录。');
          return;
        }
        const note = scheduled ? '已计划于 ' + fmtWhen(at) + ' 播报，服务端将在到点后执行。' : '已提交服务端，关闭本页不影响播送。';
        taskStatus(note);
        status(note);
        clips = [];
        close(editor);
      } catch {
        if (!disposed && !job.controller.signal.aborted) {
          status(job.creating ? '未确认创建，请先刷新任务记录。' : '上传失败，任务未创建。');
        }
      } finally {
        if (submission === job) submission = null;
        if (!disposed) {
          stop.hidden = true;
          el('close').disabled = false;
          freezeDraft(false);
          if (files.length) loadMedia();
          if (job.creating) loadTasks();
        }
      }
    }

    function abortUpload() {
      if (submission && !submission.creating) {
        submission.controller.abort();
        status('已取消上传，任务未创建。已上传的片段保留在媒体库。');
      }
    }

    function discardDraft() {
      abortUpload();
      if (speech) { speech.abort(); speech = null; el('speech').disabled = false; }
      if (recording) {
        const session = recording;
        endRecording(session,'');
        if (session.recorder?.state === 'recording') session.recorder.stop();
      }
      clips = [];
    }

    on('start','click',submit);
    on('stop','click',abortUpload);
    on('close','click', () => { if (!submission?.creating) { discardDraft(); close(editor); } });
    // 退出登录、切换会话也会直接调用 dialog.close()，不会触发 cancel。
    editor.addEventListener('close', () => {
      if (disposed || editor.open) return;
      discardDraft();
      el('name').value = '';
      el('text').value = '';
      drawClips();
    });
    editor.addEventListener('cancel',event => {
      if (submission?.creating) event.preventDefault();
      else discardDraft();
    });
    dispose = () => {
      disposed = true;
      speakerRequest?.abort();
      if (pollTimer) global.clearTimeout(pollTimer);
      discardDraft();
      media = [];
      tasks = [];
    };
    loadMedia();
    loadTasks();
  }

  function unmount() {
    if (dispose) dispose();
    dispose = null;
  }

  CH.Broadcast = {encode,chunks,pacedSend};
  CH.router.register('broadcast',{title:'广播中心',render,mount,unmount});
})(window);
