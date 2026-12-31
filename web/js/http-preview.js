/* 经同源 HTTP 获取连续 fMP4。浏览器原生 MSE 负责拆包、解码和音画同步。 */
(function (global) {
  'use strict';
  var CH = global.CH = global.CH || {};
  var sessions = new WeakMap();

  function contentType(value) {
    var codecs = (value || '').trim().replace(/^video\/mp4\s*;\s*codecs\s*=\s*/i, '')
      .replace(/^"([^"]+)"$/, '$1').split(',').map(function (codec) { return codec.trim(); });
    if (!/^avc[13]\.[0-9a-f]{6}$/i.test(codecs[0]) || codecs.length > 2 ||
        (codecs.length === 2 && !/^mp4a\.40\.\d+$/i.test(codecs[1]))) return '';
    return 'video/mp4; codecs="' + codecs.join(',') + '"';
  }

  function attach(opts) {
    var stage = opts.container, id = opts.deviceId;
    var status = opts.onStatus || function () {};
    var video = document.createElement('video');
    var controller = new AbortController();
    var source, buffer, reader, objectURL, timer, pending, closed = false, live = false;
    var bytes = 0, previous, mime = '', lastTime = -1;
    var frameRequest = null, audioRequest = 0;
    video.className = 'player-video';
    video.autoplay = true;
    video.playsInline = true;
    video.setAttribute('playsinline', '');
    video.muted = !opts.audioEnabled;

    function finish(error) {
      if (closed) return;
      closed = true;
      if (sessions.get(stage) === player) sessions.delete(stage);
      if (frameRequest !== null) video.cancelVideoFrameCallback?.(frameRequest);
      clearTimeout(timer);
      global.removeEventListener('pagehide', dispose);
      document.removeEventListener('visibilitychange', visibilityChanged);
      video.removeEventListener('playing', playing);
      video.removeEventListener('timeupdate', progressed);
      video.removeEventListener('error', mediaError);
      controller.abort();
      if (reader) reader.cancel().catch(function () {});
      if (pending) pending();
      if (source) {
        source.removeEventListener('sourceopen', open);
        source.removeEventListener('sourceclose', mediaError);
        if (buffer && source.readyState === 'open') {
          try { if (buffer.updating) buffer.abort(); } catch (_) {}
          try { source.removeSourceBuffer(buffer); } catch (_) {}
        }
      }
      video.pause();
      video.removeAttribute('src');
      video.load();
      video.remove();
      if (objectURL) URL.revokeObjectURL(objectURL);
      status(error ? 'error' : 'closed', error || '');
    }
    function dispose() { finish(); }
    function mediaError() { finish('HTTP 预览解码失败，请检查视频编码或切换连接方式'); }
    function deadline() {
      clearTimeout(timer);
      timer = setTimeout(function () {
        finish('HTTP 预览超时，请检查设备和反向代理是否缓冲视频');
      }, live ? 15000 : 25000);
    }
    function playing() {
      if (closed || live || frameRequest !== null || !video.videoWidth) return;
      live = true;
      deadline();
      status('live', '');
    }
    function presented() {
      frameRequest = null;
      if (closed) return;
      if (live) deadline();
      else playing();
    }
    function visibilityChanged() {
      if (closed || !live || document.hidden) return;
      // 回到前台时给合成器一次完整的出帧等待时间。
      deadline();
      if (frameRequest === null && typeof video.requestVideoFrameCallback === 'function') {
        frameRequest = video.requestVideoFrameCallback(presented);
      }
    }
    function progressed() {
      // 代理仍在返回字节时，解码器也可能已经停住。只用播放进度续期。
      if (closed || video.paused || video.seeking || video.currentTime <= lastTime) return;
      lastTime = video.currentTime;
      // 后台可能暂停合成回调。仅已出图且播放时钟仍前进的会话可以续期。
      if (live && document.hidden) { deadline(); return; }
      // 只在播放进度变化时抽查下一帧，避免多路预览逐帧回调和音频单独续期。
      if (typeof video.requestVideoFrameCallback === 'function') {
        if (frameRequest === null) frameRequest = video.requestVideoFrameCallback(presented);
      } else if (live) deadline();
      else if (video.readyState >= 2) playing();
    }

    // 每次只读取并追加一块。上次追加或裁剪完成前不继续读网络响应。
    function update(action) {
      return new Promise(function (resolve, reject) {
        function complete(event) {
          pending = null;
          buffer.removeEventListener('updateend', complete);
          buffer.removeEventListener('error', complete);
          buffer.removeEventListener('abort', complete);
          if (event && event.type !== 'updateend') reject(event.cause || new Error('MSE'));
          else resolve();
        }
        pending = complete;
        buffer.addEventListener('updateend', complete);
        buffer.addEventListener('error', complete);
        buffer.addEventListener('abort', complete);
        try { action(); } catch (err) { complete({type:'error',cause:err}); }
      });
    }

    async function append(data) {
      function write() { buffer.appendBuffer(data); }
      try {
        await update(write);
      } catch (err) {
        // 同步配额拒绝不会接收本块。仅裁剪已播放的历史，等待完成后原块重试一次。
        if (closed || err?.name !== 'QuotaExceededError') throw err;
        var end = video.currentTime - 8;
        var ranges = buffer.buffered;
        if (!Number.isFinite(end) || !ranges.length || end <= ranges.start(0)) throw err;
        await update(function () { buffer.remove(0, end); });
        if (!closed) await update(write);
      }
    }

    async function open() {
      if (closed || reader) return;
      var failure = 'HTTP 预览连接失败，请检查设备、登录状态和代理设置';
      try {
        var res = await CH.api.openHTTPPreview(id, opts.profile || 'main', controller.signal);
        if (closed || !res.ok || !res.body) {
          if (res.status === 503) {
            failure = res.headers?.get('X-Camera-Hub-Error') === 'transcode_busy'
              ? '兼容转码已满，请尝试子码流或稍后重试' : '预览服务暂时不可用，请检查设备或代理后重试';
          }
          if (res.body) await res.body.cancel();
          if (!closed) finish(failure);
          return;
        }
        reader = res.body.getReader();
        mime = contentType(res.headers.get('X-Camera-Hub-Codecs'));
        failure = '浏览器不支持此视频格式，或反向代理未转发编码信息';
        if (!mime || !source.constructor.isTypeSupported(mime)) { finish(failure); return; }
        buffer = source.addSourceBuffer(mime);
        failure = 'HTTP 预览中断，请重新播放';
        while (!closed) {
          var chunk = await reader.read();
          if (closed) return;
          if (chunk.done) { finish(failure); return; }
          if (!chunk.value.byteLength) continue;
          bytes += chunk.value.byteLength;
          await append(chunk.value);
          if (closed) return;
          var ranges = buffer.buffered;
          if (!ranges.length) continue;
          var last = ranges.length - 1, edge = ranges.end(last);
          if (edge - video.currentTime > 3 || video.currentTime < ranges.start(last) - 0.1) {
            video.currentTime = Math.max(ranges.start(last), edge - 0.8);
          }
          // 保留少量历史供解码器引用，避免长时间观看耗尽浏览器缓存。
          if (video.currentTime - ranges.start(0) > 16) {
            await update(function () { buffer.remove(0, video.currentTime - 8); });
          }
        }
      } catch (_) {
        if (!closed) finish(failure);
      } finally {
        if (reader) reader.releaseLock();
      }
    }

    function setAudioEnabled(enabled) {
      if (closed) return false;
      var request = ++audioRequest;
      video.muted = !enabled;
      if (enabled) video.play().catch(function () {
        if (!closed && request === audioRequest && !video.muted) {
          video.muted = true;
          CH.ui?.toast?.('浏览器阻止了声音，请重新开启监听', 'warn');
        }
      });
      return !video.muted;
    }

    async function mediaInfo() {
      if (closed || !live) return '';
      var info = ['H.264'];
      if (video.videoWidth && video.videoHeight) info.push(video.videoWidth + '×' + video.videoHeight);
      if (/mp4a/i.test(mime)) info.push('AAC');
      var now = Date.now(), frames = video.getVideoPlaybackQuality?.().totalVideoFrames;
      if (previous && now > previous.time) {
        var elapsed = now - previous.time;
        if (Number.isFinite(frames - previous.frames)) info.push(Math.round((frames - previous.frames) * 1000 / elapsed) + ' fps');
        info.push(Math.round((bytes - previous.bytes) * 8 / elapsed) + ' kbps');
      }
      previous = {time: now, frames: frames, bytes: bytes};
      return info.join(' · ');
    }

    var player = {dispose:dispose, setAudioEnabled:setAudioEnabled, mediaInfo:mediaInfo, _video:video, _deviceId:id};
    var Source = global.MediaSource || global.ManagedMediaSource;
    if (!Source || !stage || !id) {
      finish('此浏览器无法使用 HTTP 预览');
      return player;
    }
    sessions.get(stage)?.dispose();
    sessions.set(stage, player);
    status('connecting', '');
    try {
      source = new Source();
      if (Source === global.ManagedMediaSource) video.disableRemotePlayback = true;
      source.addEventListener('sourceopen', open, {once:true});
      source.addEventListener('sourceclose', mediaError);
      // 支持帧回调时等待首帧呈现。仅收到音频或播放时钟前进都不足以证明出图。
      if (typeof video.requestVideoFrameCallback === 'function') {
        frameRequest = video.requestVideoFrameCallback(presented);
      }
      video.addEventListener('playing', playing);
      video.addEventListener('timeupdate', progressed);
      video.addEventListener('error', mediaError);
      global.addEventListener('pagehide', dispose);
      document.addEventListener('visibilitychange', visibilityChanged);
      stage.replaceChildren(video);
      objectURL = URL.createObjectURL(source);
      video.src = objectURL;
      deadline();
    } catch (_) { mediaError(); }
    return player;
  }
  CH.HTTPPreview = {attach: attach};
})(window);
