/* WebRTC 播放器：浏览器原生 RTCPeerConnection + camera-hub SDP 信令代理。
 *
 * 后端按协议选择原生媒体服务或小米中继。ICE 候选收集完成后一次交换 SDP。
 *
 * 安全：播放器默认静音（muted + playsinline），不自动外放声音；
 * 只做视频接入，不驱动任何执行器；切换设备/离开页面时务必 dispose() 释放资源。
 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  // 单例：当前播放器实例；新开一台设备前先销毁旧的，避免多路连接叠加占用 J3455。
  var current = null;
  // 预览静音状态属于本地播放器偏好，不代表打开或关闭摄像头的麦克风。
  var audioEnabledByDevice = Object.create(null);

  function el(tag, cls, text) {
    var node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  // 仅用于信令请求，浏览器创建 offer 或处理 SDP 失败不属于网络错误。
  function temporarySignalError(err) {
    if (!err) return false;
    var code = Number(err.status || 0);
    if (code) {
      // 代理会把中继拒绝的 HTTP 4xx 包装为 502，重新提交同一请求无效。
      return code >= 500 && code < 600 &&
        !/(?:go2rtc WebRTC 信令返回状态码\s*4\d\d\b|unauthorized|invalid username or password|disabled by safety policy)/i.test(err.message);
    }
    // fetch 的网络错误是 TypeError。api.js 把自己的超时转换为 status 0，
    // 但无效 URL 也使用 0，不能把所有无状态码的错误都当成超时。
    return err.name === 'TypeError' || err.name === 'NetworkError' || err.name === 'TimeoutError' ||
      err.message === 'WebRTC 信令超时';
  }

  /* 创建并挂载播放器。
   * opts:
   *   container   - 承载播放器的 DOM 节点（会清空其 innerHTML）
   *   deviceId    - 设备 ID
   *   onStatus    - (state, detail) 回调，state: connecting|live|error|closed
   * 返回播放器对象 { dispose() }。 */
  function attach(opts) {
    disposeCurrent(); // 先释放上一路

    var container = opts.container;
    var deviceId = opts.deviceId;
    var onStatus = opts.onStatus || function () {};
    if (!container || !deviceId) {
      onStatus('error', '播放器参数不完整');
      return { dispose: function () {} };
    }

    if (typeof global.RTCPeerConnection !== 'function') {
      container.innerHTML = '';
      container.appendChild(el('div', 'player-error',
        '当前浏览器不支持 WebRTC，无法播放实时画面。请使用较新的 Chrome / Edge / Firefox。'));
      onStatus('error', '浏览器不支持 WebRTC');
      return { dispose: function () {} };
    }

    container.innerHTML = '';
    var video = el('video', 'player-video');
    video.autoplay = true;
    var audioEnabled = Object.prototype.hasOwnProperty.call(audioEnabledByDevice, deviceId)
      ? audioEnabledByDevice[deviceId] : false;
    video.muted = !audioEnabled; // 默认静音：用户主动开启后才在本机播放声音
    video.playsInline = true;
    video.setAttribute('playsinline', '');
    video.controls = false;
    container.appendChild(video);

    var statusEl = el('div', 'player-status', '正在建立实时画面连接…');
    container.appendChild(statusEl);

    var pc = null;
    var disposed = false;
    var token = CH.api.getToken && CH.api.getToken();
    var signalController = null;
    var retryTimer = null;
    var retries = 0;
    var stableSince = null;
    var deferredRetry = false;
    var ratio = 0;
    var everPlayed = false;
    var playBlocked = false;
    var negotiated = false;
    var interrupted = false;
    var iceTimer = null;
    var frameTimer = null;
    var frameCallback = null;
    var watchGeneration = 0;
    var videoTrack = null;
    var frameSeen = false;
    var lastFrameAt = 0;
    var lastState = '', lastDetail = '';
    var useFrameCallback = typeof video.requestVideoFrameCallback === 'function';

    function cancelRetry() {
      clearTimeout(retryTimer);
      retryTimer = null;
    }

    function stillSelected() {
      if (disposed || current !== player || video.isConnected === false || container.isConnected === false) return false;
      if (CH.api.getToken && (!token || token !== CH.api.getToken())) return false;
      var state = CH.store && CH.store.state;
      if (!state) return true;
      if (opts.gbChannel) return !state.gb28181 || state.gb28181.enabled;
      if (opts.archiveIndex || opts.recordingId) return true;
      if (state.selectedDeviceId && state.selectedDeviceId !== deviceId) return false;
      if (opts.profile && state.streamProfile && opts.profile !== state.streamProfile) return false;
      return state.devices.some(function (d) { return d.ID === deviceId && d.Enabled; });
    }

    // 实时会话断流后逐步退避，持续播放 30 秒才恢复重试额度。
    function scheduleRetry() {
      if (playBlocked || !stillSelected()) return false;
      if (opts.autoRecover ? retries >= 5 : retries || everPlayed) return false;
      if (retryTimer !== null) return true;
      stableSince = null;
      if (document.hidden) return deferredRetry = !!opts.autoRecover;
      retryTimer = setTimeout(function () {
        retryTimer = null;
        if (disposed || playBlocked) return;
        if (!stillSelected()) { dispose(); return; }
        if (document.hidden) {
          deferredRetry = !!opts.autoRecover;
          if (!deferredRetry) setStatus('error', '连接失败，请重新连接');
          return;
        }
        retries++;
        closePeer();
        connect();
      }, 1500 * Math.pow(2, retries));
      return true;
    }

    function canWatch() {
      return !disposed && negotiated && !document.hidden && !interrupted &&
        (!videoTrack || videoTrack.readyState !== 'ended');
    }

    function stopWatching() {
      watchGeneration++;
      clearTimeout(frameTimer);
      frameTimer = null;
      if (frameCallback !== null && video.cancelVideoFrameCallback) {
        video.cancelVideoFrameCallback(frameCallback);
      }
      frameCallback = null;
    }

    // 对讲结束后仅缩短一次卡帧检测窗口。收到新帧即取消，复用原有退避与鉴权判断。
    var talkCheckAt = null;
    function onFrame() {
      if (!canWatch() || !videoTrack || video.paused || !video.videoWidth || !video.videoHeight) return;
      talkCheckAt = null;
      lastFrameAt = Date.now();
      if (!everPlayed || retryTimer !== null) cancelRetry();
      everPlayed = true;
      playBlocked = deferredRetry = false;
      if (stableSince === null) stableSince = lastFrameAt;
      if (lastFrameAt - stableSince >= 30000) retries = 0;
      var nextRatio = video.videoWidth / video.videoHeight;
      if (ratio !== nextRatio && container.parentElement && container.parentElement.style) {
        ratio = nextRatio;
        container.parentElement.style.setProperty('--camera-ratio', String(ratio));
      }
      frameSeen = true;
      if (lastState !== 'live') setStatus('live', '');
    }

    // 部分浏览器没有逐帧回调。音轨也能推进 currentTime，只检查视频帧数。
    function frameCount() {
      if (video.getVideoPlaybackQuality) {
        var quality = video.getVideoPlaybackQuality();
        if (Number.isFinite(quality.totalVideoFrames)) {
          return quality.totalVideoFrames - (quality.droppedVideoFrames || 0);
        }
      }
      return video.webkitDecodedFrameCount;
    }

    function watchFrames() {
      stopWatching();
      if (!canWatch()) return;
      if (talkCheckAt !== null) talkCheckAt = Date.now();
      var generation = watchGeneration;
      var previous = useFrameCallback ? undefined : frameCount();
      var sampling = false;
      lastFrameAt = Date.now();
      function active() { return generation === watchGeneration && canWatch(); }
      function rendered() {
        if (!active()) return;
        onFrame();
        if (active()) frameCallback = video.requestVideoFrameCallback(rendered);
      }
      function observe(count) {
        if (!active() || !Number.isFinite(count)) return;
        if (count > previous) onFrame();
        previous = count;
      }
      function sample() {
        var count = frameCount();
        if (Number.isFinite(count)) { observe(count); return; }
        if (!pc.getStats || !videoTrack || sampling) return;
        sampling = true;
        pc.getStats(videoTrack).then(function (stats) {
          if (!active()) return;
          stats.forEach(function (report) {
            if (report.type === 'inbound-rtp' && (report.kind || report.mediaType) === 'video') {
              observe(report.framesDecoded);
            }
          });
        }).catch(function () {}).then(function () { sampling = false; });
      }
      function check() {
        if (!active()) return;
        if (!useFrameCallback) sample();
        if (lastState !== 'error' && retryTimer === null && (Date.now() - lastFrameAt >= (frameSeen ? 12000 : 20000) ||
            (talkCheckAt !== null && Date.now() - talkCheckAt >= 2500))) {
          if (scheduleRetry()) setStatus('connecting', frameSeen ? '画面中断，正在重连…' : '首帧超时，正在重试一次…');
          else setStatus('error', frameSeen ? '视频画面已停止更新，请重新连接'
            : '未收到可播放的视频帧，请检查网络与视频编码，或尝试 H.264 子码流');
        }
        if (active()) frameTimer = setTimeout(check, 1000);
      }
      if (useFrameCallback) frameCallback = video.requestVideoFrameCallback(rendered);
      else sample();
      frameTimer = setTimeout(check, 1000);
    }

    function visibilityChanged() {
      if (disposed) return;
      if (document.hidden) { stableSince = null; stopWatching(); return; }
      if (deferredRetry) { deferredRetry = false; if (scheduleRetry()) return; }
      if (interrupted) { connectionChanged(); return; }
      if (!canWatch()) return;
      if (frameSeen) setStatus('connecting', '等待视频画面恢复…');
      watchFrames();
    }

    function bindVideoTrack(track) {
      if (videoTrack === track) return;
      if (videoTrack) {
        videoTrack.onended = null;
        if (video.srcObject.removeTrack) video.srcObject.removeTrack(videoTrack);
        videoTrack.stop();
      }
      videoTrack = track;
      frameSeen = false;
      track.onended = function () {
        if (disposed || videoTrack !== track) return;
        cancelRetry();
        stopWatching();
        if (opts.autoRecover && scheduleRetry()) setStatus('connecting', '视频轨已结束，正在重连…');
        else setStatus('error', '视频轨已结束，请重新连接');
      };
      if (track.readyState === 'ended') { track.onended(); return; }
      if (interrupted) { connectionChanged(); return; }
      setStatus('connecting', '等待视频首帧…');
      watchFrames();
    }

    // 旧浏览器的首次 loadeddata / playing 可报告首帧，旧的宽高不能证明恢复。
    video.onplaying = video.onloadeddata = function () {
      if (!useFrameCallback && !frameSeen) onFrame();
    };
    video.onclick = function () {
      var peer = pc;
      if (video.srcObject) video.play().catch(function () {
        if (disposed || pc !== peer) return;
        playBlocked = true;
        cancelRetry();
        setStatus('error', '浏览器阻止了播放，请先静音再重试');
      });
    };

    function setStatus(state, detail) {
      if (disposed || (lastState === state && lastDetail === detail)) return;
      lastState = state;
      lastDetail = detail;
      statusEl.textContent = detail || '';
      statusEl.className = 'player-status' + (state === 'error' ? ' is-error' : '') +
        (state === 'live' ? ' is-live' : '');
      onStatus(state, detail);
    }

    function stopStreams() {
      try {
        var tracks = video.srcObject ? video.srcObject.getTracks() : [];
        tracks.forEach(function (t) { try { t.stop(); } catch (e) {} });
      } catch (e) {}
      try { video.srcObject = null; } catch (e) {}
    }

    function closePeer() {
      previousVideo = null;
      talkCheckAt = null;
      if (signalController) { signalController.abort(); signalController = null; }
      stopWatching();
      if (videoTrack) videoTrack.onended = null;
      videoTrack = null;
      stableSince = null;
      frameSeen = negotiated = interrupted = playBlocked = false;
      clearTimeout(iceTimer);
      iceTimer = null;
      if (pc) {
        pc.ontrack = pc.oniceconnectionstatechange = null;
        try { pc.close(); } catch (e) {}
        pc = null;
      }
      stopStreams();
    }

    function dispose() {
      if (disposed) return;
      disposed = true;
      cancelRetry();
      document.removeEventListener('visibilitychange', visibilityChanged);
      video.onplaying = video.onloadeddata = video.onclick = null;
      closePeer();
      if (current && current._video === video) current = null;
      onStatus('closed', '');
    }

    function waitIceComplete(pc, done, active) {
      // non-trickle：等待 ICE 收集完成（约几百 ms），设上限防止个别环境不触发事件。
      var finished = false;
      function finish() {
        if (finished || !active()) return;
        finished = true;
        if (iceTimer) { clearTimeout(iceTimer); iceTimer = null; }
        done();
      }
      if (pc.iceGatheringState === 'complete') { finish(); return; }
      pc.addEventListener('icegatheringstatechange', function () {
        if (pc.iceGatheringState === 'complete') finish();
      });
      // 首次协商已有本地候选时给其他网卡留短暂收集时间。重试仍使用完整预算。
      var early = false;
      function candidateReady() {
        if (!active() || finished || early || retries > 0 || !pc.localDescription ||
            !/^a=candidate:.* typ host\b/m.test(pc.localDescription.sdp)) return;
        early = true;
        clearTimeout(iceTimer);
        iceTimer = setTimeout(finish, 300);
      }
      iceTimer = setTimeout(finish, 2500);
      pc.addEventListener('icecandidate', candidateReady);
      candidateReady(); // 兜底：最多等 2.5s
    }

    function connectionChanged() {
      if (disposed || !pc) return;
      var state = pc.iceConnectionState;
      var ended = videoTrack && videoTrack.readyState === 'ended';
      var connected = state === 'connected' || state === 'completed';
      if (state === 'failed' || state === 'disconnected' || (interrupted && !connected)) {
        interrupted = true;
        stopWatching();
        if (document.hidden || ended || !negotiated) return;
        if (scheduleRetry()) setStatus('connecting', '网络连接中断，正在重试一次…');
        else setStatus('error', state === 'failed'
          ? 'WebRTC 连接失败，请检查网络或重新连接' : '连接中断，等待网络恢复或手动重连');
      } else if (interrupted && connected) {
        interrupted = false;
        if (ended) return;
        cancelRetry();
        if (!document.hidden) setStatus('connecting', '等待视频画面恢复…');
        watchFrames();
      }
    }

    async function connect() {
      var peer;
      try {
        peer = pc = new global.RTCPeerConnection({iceServers: []});
        peer.addTransceiver('video', {direction: 'recvonly'});
        peer.addTransceiver('audio', {direction: 'recvonly'});
      } catch (_) {
        closePeer();
        setStatus('error', '浏览器无法创建 WebRTC 音视频接收连接');
        return;
      }

      function active() { return !disposed && peer === pc; }
      peer.oniceconnectionstatechange = function () { if (active()) connectionChanged(); };
      peer.ontrack = function (event) {
        if (!active()) return;
        if (event.track && global.MediaStream) {
          if (!video.srcObject) video.srcObject = new global.MediaStream();
          if (!video.srcObject.getTracks().includes(event.track)) video.srcObject.addTrack(event.track);
        } else if (!video.srcObject && event.streams && event.streams[0]) {
          video.srcObject = event.streams[0];
        }
        if (!video.srcObject) return;
        var track = event.track || video.srcObject.getTracks().find(function (t) { return t.kind === 'video'; });
        if (track && track.kind === 'video') bindVideoTrack(track);
        var p = video.play();
        if (p && typeof p.catch === 'function') {
          p.catch(function (err) {
            if (!active() || frameSeen || lastState !== 'connecting' || (err && err.name === 'AbortError')) return;
            playBlocked = true;
            cancelRetry();
            setStatus('connecting', '请点击画面开始播放');
          });
        }
      };

      var signaling = false;
      try {
        setStatus('connecting', '正在获取 SDP offer…');
        var offer = await peer.createOffer();
        if (!active()) return;
        await peer.setLocalDescription(offer);
        if (!active()) return;
        setStatus('connecting', '正在收集网络候选…');
        await new Promise(function (resolve) { waitIceComplete(peer, resolve, active); });
        if (!active()) return;
        if (retries && !stillSelected()) { dispose(); return; }
        var sdp = peer.localDescription && peer.localDescription.sdp;
        if (!sdp) throw new Error('本地 SDP 为空');
        setStatus('connecting', '正在协商音视频…');
        if (!active()) return;
        signalController = typeof AbortController === 'function' ? new AbortController() : null;
        var pending = opts.recordingId
          ? CH.api.replaySignal(opts.recordingId, sdp, signalController && signalController.signal)
          : CH.api.webrtcSignal(deviceId, sdp, opts.gbChannel, opts.profile, signalController && signalController.signal, opts.archiveIndex, opts.archiveStart);
        signaling = true;
        var answerSDP = await pending;
        signaling = false;
        if (!active()) return;
        signalController = null;
        if (retries && !stillSelected()) { dispose(); return; }
        if (!answerSDP) throw new Error('媒体服务未返回 SDP answer');
        await peer.setRemoteDescription({type: 'answer', sdp: answerSDP});
        if (!active()) return;
        negotiated = true;
        if (interrupted) { connectionChanged(); return; }
        if (!video.srcObject) setStatus('connecting', '已协商，等待媒体流…');
        watchFrames();
      } catch (err) {
        if (!active()) return;
        closePeer();
        if (signaling && err && ['device_auth','transcode_busy','media_format'].includes(err.mediaCode)) {
          setStatus('error', {
            device_auth:'摄像头认证失败，请检查设备账号和权限',
            transcode_busy:'兼容转码已满，请尝试子码流或稍后重试',
            media_format:'设备媒体格式无法播放，请检查编码设置'
          }[err.mediaCode]);
          return;
        }
        if (signaling && opts.recordingId) {
          setStatus('error', '录像回放失败，请检查文件和编码');
          return;
        }
        if (signaling && opts.archiveIndex) {
          setStatus('error', opts.archiveStart && err?.status === 404 ? '所选时刻没有可用录像，请更换时间'
            : opts.archiveStart && err?.status === 400 ? '设备不支持此回放起点，请更换时间或留空'
            : '设备录像回放失败，请检查录像服务和编码');
          return;
        }
        if (signaling && temporarySignalError(err) && scheduleRetry()) {
          setStatus('connecting', '实时画面连接失败，正在重试一次…');
          return;
        }
        // 仅展示固定说明和 HTTP 状态，避免把上游响应或设备信息放到画面上。
        var status = signaling && err && Number(err.status);
        var code = Number.isInteger(status) && status >= 400 && status < 600 ? '（HTTP ' + status + '）' : '';
        setStatus('error', signaling ? '实时画面连接失败' + code + '，请检查设备与网络后重试'
          : '实时画面协商失败，请检查浏览器支持和视频编码');
      }
    }

    var previousVideo;
    async function mediaInfo() {
      var peer = pc;
      if (!peer || !peer.getStats || disposed || !negotiated) return '';
      var reports = await peer.getStats();
      if (disposed || peer !== pc) return '';
      var lines = [], audio = '';
      reports.forEach(function (r) {
        if (r.type !== 'inbound-rtp') return;
        var codec = reports.get(r.codecId);
        var name = codec && codec.mimeType ? codec.mimeType.split('/').pop() : '';
        if ((r.kind || r.mediaType) === 'audio') {
          if (r.bytesReceived > 0) audio = name || '已接收';
          return;
        }
        if ((r.kind || r.mediaType) !== 'video' || !r.bytesReceived) return;
        if (name) lines.push(name);
        if (video.videoWidth) lines.push(video.videoWidth + '×' + video.videoHeight);
        var prev = previousVideo;
        previousVideo = r;
        var ms = prev && r.timestamp - prev.timestamp;
        var fps = r.framesPerSecond;
        if (prev && prev.id === r.id && ms > 0 && r.bytesReceived >= prev.bytesReceived) {
          lines.push(Math.round(8 * (r.bytesReceived - prev.bytesReceived) / ms) + ' kbps');
          if (!Number.isFinite(fps)) fps = (r.framesDecoded - prev.framesDecoded) * 1000 / ms;
        }
        if (Number.isFinite(fps) && fps >= 0) lines.push(Math.round(fps) + ' fps');
      });
      lines.push('音频 ' + (audio || '未收到'));
      return lines.join(' · ');
    }

    var player = {
      mediaInfo: mediaInfo,
      dispose: dispose,
      checkAfterTalk: function () {
        if (opts.autoRecover && !disposed && frameSeen && !playBlocked) talkCheckAt = Date.now();
      },
      cancelTalkCheck: function () { talkCheckAt = null; },
      _video: video,
      _deviceId: deviceId,
      setAudioEnabled: function (enabled) {
        if (disposed) return false;
        audioEnabled = !!enabled;
        audioEnabledByDevice[deviceId] = audioEnabled;
        video.muted = !audioEnabled;
        var peer = pc;
        if (audioEnabled && video.srcObject) video.play().catch(function () {
          if (disposed || peer !== pc) return;
          playBlocked = true;
          cancelRetry();
          setStatus('error', '播放被阻止，请重新开启声音');
        });
        return audioEnabled;
      }
    };
    current = player;
    document.addEventListener('visibilitychange', visibilityChanged);
    connect();
    return player;
  }

  function disposeCurrent() {
    if (current && typeof current.dispose === 'function') current.dispose();
    current = null;
  }

  function setAudioEnabled(deviceId, enabled) {
    audioEnabledByDevice[deviceId] = !!enabled;
    if (current && current._deviceId === deviceId) current.setAudioEnabled(enabled);
    return !!enabled;
  }

  function isAudioEnabled(deviceId) {
    return !!audioEnabledByDevice[deviceId];
  }

  CH.WebRTCPlayer = {
    attach: attach,
    dispose: disposeCurrent,
    reset: function () { disposeCurrent(); audioEnabledByDevice = Object.create(null); },
    setAudioEnabled: setAudioEnabled,
    isAudioEnabled: isAudioEnabled
  };
})(window);
