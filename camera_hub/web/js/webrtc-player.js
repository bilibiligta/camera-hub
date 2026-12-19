/* WebRTC 播放器：浏览器原生 RTCPeerConnection + camera-hub SDP 信令代理。
 *
 * 架构：浏览器无法直连 go2rtc 在服务器本机的地址（127.0.0.1:1984），
 * 因此 SDP offer/answer 经本平台 /api/v1/devices/{id}/webrtc 代理转发，
 * 媒体流（RTP/ICE）仍是浏览器 ↔ go2rtc 的 WebRTC 直连。
 *
 * 采用 non-trickle：本地 offer 等 ICE 收集完成后一次性发送，answer 一次性应用，
 * 避免实现 PATCH candidate 通道。go2rtc 的 WHEP 同步端点支持此模式。
 *
 * 安全：播放器默认静音（muted + playsinline），不自动外放声音；
 * 只做视频接入，不驱动任何执行器；切换设备/离开页面时务必 dispose() 释放资源。
 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  // 单例：当前播放器实例；新开一台设备前先销毁旧的，避免多路连接叠加占用 J3455。
  var current = null;

  function el(tag, cls, text) {
    var node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  /* 创建并挂载播放器。
   * opts:
   *   container   - 承载播放器的 DOM 节点（会清空其 innerHTML）
   *   deviceId    - 设备 ID
   *   onStatus    - (state, detail) 回调，state: connecting|live|error|closed
   * 返回播放器对象 { dispose() }。 */
  function attach(opts) {
    dispose(); // 先释放上一路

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
    video.muted = true;          // 默认静音：平台安全策略，不自动外放
    video.playsInline = true;
    video.setAttribute('playsinline', '');
    video.controls = false;
    container.appendChild(video);

    var statusEl = el('div', 'player-status', '正在建立实时画面连接…');
    container.appendChild(statusEl);

    var pc = null;
    var disposed = false;
    var iceTimer = null;

    function setStatus(state, detail) {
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

    function dispose() {
      disposed = true;
      if (iceTimer) { clearTimeout(iceTimer); iceTimer = null; }
      if (pc) { try { pc.close(); } catch (e) {} pc = null; }
      stopStreams();
      if (container && statusEl && statusEl.parentNode === container) {
        // 保留 DOM，由外部重绘清理
      }
      if (current && current._video === video) current = null;
    }

    function waitIceComplete(pc, done) {
      // non-trickle：等待 ICE 收集完成（约几百 ms），设上限防止个别环境不触发事件。
      var finished = false;
      function finish() {
        if (finished) return;
        finished = true;
        if (iceTimer) { clearTimeout(iceTimer); iceTimer = null; }
        done();
      }
      if (pc.iceGatheringState === 'complete') { finish(); return; }
      pc.addEventListener('icegatheringstatechange', function () {
        if (pc.iceGatheringState === 'complete') finish();
      });
      iceTimer = setTimeout(finish, 2500); // 兜底：最多等 2.5s
    }

    try {
      pc = new global.RTCPeerConnection({ iceServers: [] });
    } catch (e) {
      setStatus('error', '创建 WebRTC 连接失败：' + (e && e.message || '未知错误'));
      return { dispose: dispose };
    }

    // 只请求接收视频；音频默认不请求（平台默认静音，避免自动外放）。
    try {
      pc.addTransceiver('video', { direction: 'recvonly' });
    } catch (e) {
      setStatus('error', '浏览器不支持设置接收视频流');
      return { dispose: dispose };
    }

    pc.ontrack = function (event) {
      if (disposed) return;
      if (!video.srcObject && event.streams && event.streams[0]) {
        video.srcObject = event.streams[0];
        setStatus('live', '');
        // 部分浏览器需要显式 play()
        var p = video.play();
        if (p && typeof p.catch === 'function') {
          p.catch(function () { /* 自动播放被拦截时，用户点击画面即可播放 */ });
        }
      }
    };

    pc.oniceconnectionstatechange = function () {
      if (disposed || !pc) return;
      var state = pc.iceConnectionState;
      if (state === 'failed') {
        setStatus('error', 'WebRTC 连接失败（可能网络不可达或 go2rtc 无法访问）');
      } else if (state === 'disconnected') {
        setStatus('error', '连接中断，正在尝试重连…');
      }
    };

    setStatus('connecting', '正在获取 SDP offer…');

    pc.createOffer().then(function (offer) {
      if (disposed) return;
      return pc.setLocalDescription(offer).then(function () {
        if (disposed) return;
        setStatus('connecting', '正在收集网络候选…');
        return new Promise(function (resolve) { waitIceComplete(pc, resolve); });
      }).then(function () {
        if (disposed) return;
        var sdp = pc.localDescription && pc.localDescription.sdp;
        if (!sdp) throw new Error('本地 SDP 为空');
        setStatus('connecting', '正在与 go2rtc 协商…');
        return CH.api.webrtcSignal(deviceId, sdp);
      }).then(function (answerSDP) {
        if (disposed) return;
        if (!answerSDP) throw new Error('go2rtc 未返回 SDP answer');
        return pc.setRemoteDescription({ type: 'answer', sdp: answerSDP });
      }).then(function () {
        if (disposed) return;
        setStatus('connecting', '已协商，等待媒体流…');
      });
    }).catch(function (err) {
      if (disposed) return;
      setStatus('error', '实时画面连接失败：' + (err && err.message || '未知错误'));
    });

    var player = { dispose: dispose, _video: video };
    current = player;
    return player;
  }

  function disposeCurrent() {
    if (current && typeof current.dispose === 'function') current.dispose();
    current = null;
  }

  CH.WebRTCPlayer = { attach: attach, dispose: disposeCurrent };
})(window);
