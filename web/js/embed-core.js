/* camera-hub 嵌入卡片公共核心（无框架、无外部依赖）
 *
 * 安全边界（重要）：
 *  1. embed token 只从调用方（URL 参数 / Web Component 属性）读入内存变量，
 *     请求时放进 Authorization: Bearer <token>，绝不写入 localStorage/sessionStorage，
 *     页面关闭即消失，避免长期留存导致卡片链接成为长期凭据。
 *  2. 云台 / 对讲一律"人工按压式"：云台按下只发一条"有上限时长"的指令、不循环；
 *     对讲按下开启、松开/失焦/超时关闭。不存在任何自动触发、定时任务或事件联动执行器的入口。
 *  3. 后端返回 403 表示该功能被嵌入策略屏蔽：前端优雅隐藏对应功能块，不重试、不提示凭据信息。
 *
 * 本文件既能被 embed.html 直接 <script> 引入（light DOM），
 * 也能被 camera-hub-card.js 动态加载后在 Shadow DOM 内驱动渲染。
 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  var ALL_FEATURES = ['live', 'ptz', 'talk', 'record', 'algo', 'alarm'];
  var FEATURE_META = {
    live:   { label: '实时画面', icon: 'camera' },
    ptz:    { label: '云台控制', icon: 'up' },
    talk:   { label: '对讲', icon: 'mic' },
    record: { label: '录像回放', icon: 'record' },
    algo:   { label: '算法事件', icon: 'baby' },
    alarm:  { label: '告警事件', icon: 'bell' }
  };
  var EVENT_META = {
    motion:         { label: '移动侦测', icon: 'motion', level: 'normal' },
    human:          { label: '人形识别', icon: 'human', level: 'alert' },
    sound:          { label: '声音检测', icon: 'sound', level: 'normal' },
    area_intrusion: { label: '区域入侵', icon: 'intrusion', level: 'alert' },
    baby_cry:       { label: '婴儿哭声', icon: 'baby', level: 'alert' },
    line_cross:     { label: '越线侦测', icon: 'line', level: 'normal' },
    loiter:         { label: '逗留侦测', icon: 'loiter', level: 'normal' }
  };

  /* 内联图标（自包含，Shadow DOM 内无需 icons.js） */
  var PATHS = {
    camera: '<rect x="3" y="6" width="13" height="12" rx="2"/><path d="m16 10.5 5-3v9l-5-3"/><circle cx="9" cy="12" r="2.4"/>',
    play: '<path d="m8 5 11 7-11 7Z"/>',
    up: '<path d="m6 14 6-6 6 6"/>', down: '<path d="m6 10 6 6 6-6"/>',
    left: '<path d="m14 6-6 6 6 6"/>', right: '<path d="m10 6 6 6-6 6"/>',
    plus: '<path d="M12 5v14M5 12h14"/>', minus: '<path d="M5 12h14"/>',
    mic: '<rect x="9" y="3" width="6" height="11" rx="3"/><path d="M5.5 11.5a6.5 6.5 0 0 0 13 0M12 18v3M9 21h6"/>',
    record: '<circle cx="12" cy="12" r="8"/><circle cx="12" cy="12" r="3.2" fill="currentColor" stroke="none"/>',
    bell: '<path d="M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9Z"/><path d="M10 20a2 2 0 0 0 4 0"/>',
    baby: '<circle cx="12" cy="14" r="7"/><path d="M9 13h.01M15 13h.01M9.5 16.5a4 4 0 0 0 5 0M9 7a3 3 0 0 1 6 0"/>',
    info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v5M12 8h.01"/>',
    alert: '<path d="M12 4 2.5 20h19Z"/><path d="M12 10v4M12 17h.01"/>',
    folder: '<path d="M3 7h6l2 2h10v9a2 2 0 0 1-2 2H3a1 1 0 0 1-1-1V8a1 1 0 0 1 1-1Z"/>',
    image: '<rect x="3" y="4" width="18" height="16" rx="2"/><circle cx="8.5" cy="9" r="1.5"/><path d="m4 18 5-5 4 4 3-3 4 4"/>',
    motion: '<path d="M4 12h3l2-5 4 10 2-5h5"/>',
    human: '<circle cx="12" cy="5" r="2.2"/><path d="M8 21v-6l-1.5-4A2 2 0 0 1 8.4 8h7.2a2 2 0 0 1 1.9 3L16 15v6M8 15h8"/>',
    sound: '<path d="M4 9v6h4l5 4V5L8 9H4Z"/><path d="M17 10a3 3 0 0 1 0 4"/>',
    intrusion: '<path d="M4 20V8l8-4 8 4v12"/><path d="M9 20v-6h6v6M12 3v3"/>',
    line: '<path d="M3 18 21 6M6 6h.01M18 18h.01"/>',
    loiter: '<path d="M12 3v3M12 18v3M3 12h3M18 12h3"/><circle cx="12" cy="12" r="4"/>',
    check: '<path d="m5 12 4.5 4.5L19 7"/>',
    close: '<path d="M6 6l12 12M18 6 6 18"/>'
  };
  function icon(name) {
    return '<svg viewBox="0 0 24 24" aria-hidden="true">' + (PATHS[name] || PATHS.info) + '</svg>';
  }

  function esc(value) {
    return String(value == null ? '' : value)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }
  function pad(n) { return String(n).padStart(2, '0'); }
  function fmtDateTime(value) {
    var d = new Date(value);
    if (isNaN(d.getTime())) return '时间未知';
    return pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }
  function pick(obj, names) {
    if (!obj || typeof obj !== 'object') return '';
    for (var i = 0; i < names.length; i++) {
      var v = obj[names[i]];
      if (v !== undefined && v !== null && v !== '') return v;
    }
    return '';
  }
  function asList(data) {
    if (Array.isArray(data)) return data;
    if (data && typeof data === 'object') {
      var keys = ['items', 'list', 'data', 'devices', 'events', 'recordings'];
      for (var i = 0; i < keys.length; i++) {
        if (Array.isArray(data[keys[i]])) return data[keys[i]];
      }
    }
    return [];
  }

  /* ---------- 配置解析 ---------- */

  function normalizeFeatures(value) {
    if (value === undefined || value === null) return ALL_FEATURES.slice();
    var raw = Array.isArray(value) ? value : String(value).split(',');
    var out = [];
    raw.forEach(function (item) {
      var key = String(item).trim().toLowerCase();
      if (ALL_FEATURES.indexOf(key) >= 0 && out.indexOf(key) < 0) out.push(key);
    });
    return out;
  }
  function normalizeBase(value) {
    var base = typeof value === 'string' ? value.trim() : '';
    return base.replace(/\/+$/, '');
  }
  function parseConfig(raw) {
    var o = raw || {};
    var theme = ['auto', 'light', 'dark'].indexOf(o.theme) >= 0 ? o.theme : 'auto';
    return {
      // token 仅保存在这个内存对象里，不落任何持久化存储
      token: String(o.token == null ? '' : o.token),
      device: String(o.device == null ? '' : o.device),
      features: normalizeFeatures(o.features),
      theme: theme,
      base: normalizeBase(o.base)
    };
  }

  /* ---------- API 客户端（Bearer token 内存持有） ---------- */

  function apiError(message, status) {
    var err = new Error(message || '请求失败');
    err.status = status || 0;
    return err;
  }

  function createApi(cfg) {
    var prefix = cfg.base + '/api/v1/embed';

    function doRequest(url, method, body) {
      var opts = { method: method, headers: { 'Accept': 'application/json' }, credentials: 'same-origin' };
      if (cfg.token) opts.headers['Authorization'] = 'Bearer ' + cfg.token;
      if (body !== undefined) {
        opts.headers['Content-Type'] = 'application/json';
        opts.body = JSON.stringify(body);
      }
      var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
      var timer = controller ? setTimeout(function () { controller.abort(); }, 6000) : null;
      if (controller) opts.signal = controller.signal;

      return fetch(url, opts).then(function (res) {
        if (!res.ok) {
          return res.text().then(function (text) {
            var detail = '';
            try { var parsed = JSON.parse(text); detail = (parsed && parsed.error) || parsed.message || ''; } catch (e) { detail = text || ''; }
            // 403：功能被屏蔽，前端据此隐藏对应卡片块
            throw apiError(detail || ('HTTP ' + res.status), res.status);
          });
        }
        if (res.status === 204) return null;
        return res.json();
      }).catch(function (err) {
        if (err && err.name === 'AbortError') throw apiError('请求超时，请检查后端连接', 0);
        throw err;
      }).then(function (data) {
        if (timer) clearTimeout(timer);
        return data;
      }, function (err) {
        if (timer) clearTimeout(timer);
        throw err;
      });
    }
    function request(method, path, body) { return doRequest(prefix + path, method, body); }
    function enc(id) { return encodeURIComponent(String(id || '')); }
    return {
      devices: function () { return request('GET', '/devices'); },
      // 只向当前设备的嵌入信令接口发送 SDP，不使用设备或录像列表里的播放地址。
      signal: async function (id, offer, recording, profile, signal) {
        var path = '/devices/' + enc(id);
        if (recording) path += '/recordings/' + enc(recording);
        path += '/webrtc';
        if (!recording && profile === 'sub') path += '?profile=sub';
        var headers = { 'Content-Type': 'application/sdp', Accept: 'application/sdp' };
        if (cfg.token) headers.Authorization = 'Bearer ' + cfg.token;
        var controller = new AbortController();
        function cancel() { controller.abort(); }
        if (signal) signal.addEventListener('abort', cancel, { once: true });
        var timer = setTimeout(cancel, 25000);
        try {
          var response = await fetch(prefix + path, {
            method: 'POST', body: offer, headers: headers, credentials: 'same-origin',
            signal: controller.signal, redirect: 'error', referrerPolicy: 'no-referrer'
          });
          if (!response.ok) throw apiError('媒体协商失败', response.status);
          return await response.text();
        } finally {
          clearTimeout(timer);
          if (signal) signal.removeEventListener('abort', cancel);
        }
      },
      ptz: function (id, direction, durationMs) {
        return request('POST', '/devices/' + enc(id) + '/ptz', { direction: direction, duration_ms: durationMs });
      },
      // 松开即停：同一 ptz 端点发送 stop（后端做兼容映射并取消进行中的步进）
      ptzStop: function (id) {
        return request('POST', '/devices/' + enc(id) + '/ptz', { direction: 'stop' });
      },
      talk: function (id, on) { return request('POST', '/devices/' + enc(id) + '/talk', { on: !!on }); },
      recordings: function (id) { return request('GET', '/devices/' + enc(id) + '/recordings'); },
      events: function () { return request('GET', '/events'); }
    };
  }

  /* ---------- HTML 片段 ---------- */

  function infoHint(text, tone, label) {
    var cls = tone ? ' is-' + tone : '';
    return '<span class="info-hint' + cls + '" tabindex="0" role="button" aria-label="' + esc(label || '查看说明') + '">' +
      'i<span class="info-hint-bubble' + cls + '" role="tooltip">' + text + '</span></span>';
  }
  function emptyState(title, desc, iconName) {
    return '<div class="empty-state">' + icon(iconName || 'image') +
      '<strong>' + esc(title) + '</strong><span>' + esc(desc || '') + '</span></div>';
  }
  function noteBox(text, tone, iconName) {
    return '<div class="note-box' + (tone ? ' is-' + tone : '') + '">' + icon(iconName || 'info') +
      '<span>' + text + '</span></div>';
  }
  function block(feature, badge, body) {
    var meta = FEATURE_META[feature];
    return '<section class="card embed-card" data-feature="' + feature + '">' +
      '<div class="card-head"><h2>' + icon(meta.icon) + esc(meta.label) + '</h2>' + (badge || '') + '</div>' +
      '<div class="card-body" data-embed-body>' + body + '</div></section>';
  }
  function loadingBody(text) {
    return '<div class="embed-loading">' + icon('refresh') + '<span>' + esc(text || '加载中…') + '</span></div>';
  }
  function errorBody(err) {
    var status = err && err.status;
    var text = status === 401 ? '嵌入令牌无效、过期或不在白名单，请检查配置（401）'
      : status === 403 ? '该功能未授权（403）'
      : '加载失败：' + esc(err && err.message ? err.message : '未知错误');
    return noteBox(text, status === 403 ? 'warn' : 'danger', status === 403 ? 'info' : 'alert');
  }

  // 独立嵌入页复用站点的单实例播放器。直到用户点播才加载，不替换宿主页已有的 API。
  var source = global.document.currentScript && global.document.currentScript.src;
  var playerReady, activeViewer;
  function loadPlayer() {
    if (CH.WebRTCPlayer) return Promise.resolve(CH.WebRTCPlayer);
    if (!playerReady) {
      playerReady = new Promise(function (resolve, reject) {
        var script = global.document.createElement('script');
        script.src = source ? new URL('webrtc-player.js', source).href : './js/webrtc-player.js';
        script.onload = function () { if (CH.WebRTCPlayer) resolve(CH.WebRTCPlayer); else reject(); };
        script.onerror = reject;
        global.document.head.appendChild(script);
      }).catch(function () { playerReady = null; throw new Error('无法加载播放器'); });
    }
    return playerReady;
  }

  function renderLive() {
    return '<div class="row">' +
      '<button type="button" class="button" data-embed-preview>开始预览</button>' +
      '<select aria-label="选择码流" data-embed-profile><option value="main">主码流</option><option value="sub">子码流</option></select>' +
      '<button type="button" class="button" data-embed-audio hidden>开启声音</button></div>' +
      '<div data-embed-player hidden></div>';
  }

  function bindViewer(shell, api, state, setBadge, hideBlock, disposers) {
    var toggle = shell.querySelector('[data-embed-preview]');
    var audio = shell.querySelector('[data-embed-audio]');
    var profile = shell.querySelector('[data-embed-profile]');
    var replay, close;
    var current, disposed = false, outside = false;
    function stop() {
      var view = current;
      if (!view) return;
      current = null;
      if (activeViewer === view) activeViewer = null;
      view.player?.dispose();
      if (view.bridge && CH.api === view.bridge) delete CH.api;
      view.box.replaceChildren();
      view.box.hidden = true;
      if (view.recording) close.hidden = true;
      else {
        toggle.textContent = '开始预览';
        audio.hidden = true;
        audio.onclick = null;
        setBadge('live', '待机', 'info');
      }
    }
    async function play(recording) {
      if (disposed || outside || global.document.hidden || !state.deviceId) return;
      if (activeViewer) activeViewer.stop();
      var feature = recording ? 'record' : 'live';
      var box = recording ? replay : shell.querySelector('[data-embed-player]');
      var view = current = activeViewer = {stop:stop, box:box, recording:recording};
      if (recording) close.hidden = false;
      else toggle.textContent = '停止预览';
      box.hidden = false;
      box.textContent = '正在准备播放器…';
      try {
        if (CH.api) throw new Error('宿主页正在使用播放器');
        var player = await loadPlayer();
        if (current !== view) return;
        if (CH.api || global.document.hidden || shell.isConnected === false) { stop(); return; }
        view.bridge = {
          webrtcSignal: async function (id, offer, channel, quality, signal) {
            if (current !== view || id !== state.deviceId) throw new Error('播放已结束');
            try { return await api.signal(id, offer, recording, quality, signal); }
            catch (err) {
              if (current === view && err.status === 403) { stop(); hideBlock(feature); }
              throw err;
            }
          }
        };
        CH.api = view.bridge;
        player.setAudioEnabled(state.deviceId, false);
        view.player = player.attach({
          container:box, deviceId:state.deviceId, profile:recording ? undefined : profile.value,
          onStatus:function (phase) {
            if (current !== view || recording) return;
            setBadge('live', phase === 'live' ? '实时' : phase === 'error' ? '连接失败' : '连接中',
              phase === 'error' ? 'danger' : 'info');
          }
        });
        var video = box.querySelector('video');
        if (recording && video) video.controls = true;
        if (!recording && video) {
          audio.hidden = false;
          audio.textContent = '开启声音';
          audio.onclick = function () {
            if (current !== view) return;
            audio.textContent = view.player.setAudioEnabled(video.muted) ? '关闭声音' : '开启声音';
          };
        }
      } catch (_) {
        if (current !== view) return;
        stop();
        setBadge(feature, '播放器不可用', 'danger');
      }
    }
    if (toggle) {
      toggle.onclick = function () { if (current && !current.recording) stop(); else play(''); };
      profile.onchange = function () { if (current && !current.recording) play(''); };
      setBadge('live', '待机', 'info');
    }
    function bindRecordings() {
      replay = shell.querySelector('[data-embed-replay]');
      close = shell.querySelector('[data-embed-close]');
      if (close) close.onclick = stop;
      shell.querySelectorAll('[data-rec-index]').forEach(function (row) {
        function openPlayback() {
          var item = state.recordings[Number(row.getAttribute('data-rec-index'))];
          var name = pick(item, ['name', 'Name', 'id', 'ID', 'file', 'File']);
          if (name) play(String(name));
        }
        row.addEventListener('click', openPlayback);
        row.addEventListener('keydown', function (e) {
          if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); openPlayback(); }
        });
      });
    }
    function visibility() { if (global.document.hidden) stop(); }
    global.document.addEventListener('visibilitychange', visibility);
    global.addEventListener('pagehide', stop);
    var observer;
    if (typeof global.IntersectionObserver === 'function') {
      observer = new global.IntersectionObserver(function (entries) {
        outside = !entries[entries.length - 1].isIntersecting;
        if (outside) stop();
      });
      observer.observe(shell);
    }
    disposers.push(function () {
      disposed = true;
      stop();
      observer?.disconnect();
      global.document.removeEventListener('visibilitychange', visibility);
      global.removeEventListener('pagehide', stop);
    });
    return bindRecordings;
  }

  function padBtn(direction, cls, iconName, label) {
    return '<button class="pad-button ' + cls + '" type="button" data-dir="' + direction + '" ' +
      'aria-label="按住' + esc(label) + '" title="按住' + esc(label) + '，松开即停">' + icon(iconName) + '</button>';
  }
  function renderPtz() {
    return '<p class="muted small" style="margin:0 0 12px">按住方向键转动，松开即停；单次动作有上限，不会自动转动。嵌入场景<strong>没有</strong>任何自动化入口。</p>' +
      '<div class="ptz-stage"><div class="ptz-controls"><div class="pad">' +
        padBtn('up', 'pad-up', 'up', '向上') + padBtn('left', 'pad-left', 'left', '向左') +
        '<button class="pad-button pad-center is-stop" type="button" data-embed-stop aria-label="停止云台">停止</button>' +
        padBtn('right', 'pad-right', 'right', '向右') + padBtn('down', 'pad-down', 'down', '向下') +
      '</div><div class="zoom-stack"><div class="zoom-label">变倍</div>' +
        // 契约命名 zoom_in/zoom_out（后端兼容映射到平台模型 in/out）
        padBtn('zoom_in', '', 'plus', '拉近') + padBtn('zoom_out', '', 'minus', '拉远') +
      '</div></div></div>' +
      '<div class="card-foot" data-embed-ptz-status role="status">状态：待命 · 未执行任何动作</div>' +
      '<div class="mt-3">' + infoHint('按住才动、松开即停，单次最长 1000 ms；云台遵循设备物理限位。算法事件<strong>不会</strong>自动转动云台。', 'warn', '云台操作说明') +
        '<span class="small muted"> 云台操作说明</span></div>';
  }
  function renderTalk() {
    return '<p class="muted small" style="margin:0 0 12px">按住说话、松开结束；系统不会自动发起对讲，也不会因事件自动发声。</p>' +
      '<button class="ptt-button" type="button" data-embed-ptt>' + icon('mic') + '<span>按住说话（Push to Talk）</span></button>' +
      '<div class="ptt-status mt-3" data-embed-ptt-status>对讲待命 · 松开即结束</div>' +
      '<div class="mt-3">' + infoHint('对讲默认不录制；夜间请降低音量。会话关闭或页面失焦时自动结束对讲。', 'warn', '对讲说明') +
        '<span class="small muted"> 对讲说明</span></div>';
  }
  function renderRecord(state) {
    var list = state.recordings || [];
    if (!list.length) return emptyState('暂无录像', '该设备还没有可回放的录像', 'folder');
    var rows = list.slice(0, 30).map(function (r, i) {
      // 后端录像形状：{device_id, name, size, modified_at}；同时兼容 start/end 形式
      var start = pick(r, ['start', 'Start', 'start_time', 'StartTime', 'modified_at', 'ModifiedAt', 'time', 'Time']);
      var end = pick(r, ['end', 'End', 'end_time', 'EndTime']);
      var source = pick(r, ['source', 'Source', 'type', 'Type', 'name', 'Name']) || '录像';
      var size = pick(r, ['size_mb', 'SizeMB', 'sizeMB', 'size', 'Size']);
      var sizeText = size ? (Number(size) >= 1024 ? (Number(size) / 1024).toFixed(2) + ' GB' : Math.round(Number(size)) + ' MB') : '--';
      var name = pick(r, ['name', 'Name', 'id', 'ID', 'file', 'File']);
      return '<tr class="rec-row" data-rec-index="' + i + '" tabindex="0" role="button" ' +
        'aria-label="回放 ' + esc(source) + '" data-rec-name="' + esc(name) + '" title="点击回放">' +
        '<td class="nowrap mono">' + esc(fmtDateTime(start)) + '</td>' +
        '<td class="mono">' + esc(end ? fmtDateTime(end) : '—') + '</td>' +
        '<td>' + esc(source) + '</td><td class="nowrap mono">' + sizeText + '</td></tr>';
    }).join('');
    var table = '<div class="table-wrap"><table class="data-table"><thead><tr>' +
      '<th>时间</th><th>结束</th><th>来源</th><th>大小</th></tr></thead><tbody>' + rows + '</tbody></table></div>';
    return table + '<button type="button" class="button" data-embed-close hidden>结束回放</button>' +
      '<div data-embed-replay hidden></div>';
  }
  function eventItems(list) {
    return '<div class="event-feed">' + list.slice(0, 30).map(function (e) {
      var type = String(pick(e, ['type', 'Type', 'event_type', 'EventType']) || 'info');
      var meta = EVENT_META[type] || { label: type, icon: 'bell', level: 'normal' };
      var data = (e && e.data) || (e && e.Data) || {};
      var summary = pick(data, ['summary', 'Summary']) || pick(e, ['summary', 'message', 'Message', 'desc']) || meta.label;
      return '<div class="event-item' + (meta.level === 'alert' ? ' is-alert' : '') + '">' +
        '<span class="event-icon">' + icon(meta.icon) + '</span>' +
        '<div class="event-main"><div class="event-title">' + esc(meta.label) + ' · 请人工查看确认</div>' +
          '<div class="event-desc">' + esc(summary) + '</div></div>' +
        '<time class="event-time">' + esc(fmtDateTime(pick(e, ['timestamp', 'Timestamp', 'time', 'Time']))) + '</time>' +
      '</div>';
    }).join('') + '</div>';
  }
  function renderEvents(state, kind) {
    var list = (state.events || []).filter(function (e) {
      return kind !== 'alarm' || (EVENT_META[String(pick(e, ['type', 'Type', 'event_type']))] || {}).level === 'alert';
    });
    if (!list.length) return emptyState(kind === 'alarm' ? '暂无告警' : '暂无算法事件', '事件仅作提醒，均需人工查看确认', 'bell');
    return eventItems(list);
  }

  /* ---------- 挂载与交互 ---------- */

  function ptzLabel(direction) {
    return { up: '向上', down: '向下', left: '向左', right: '向右',
      zoom_in: '拉近', zoom_out: '拉远', in: '拉近', out: '拉远', stop: '停止' }[direction] || direction;
  }

  function bindPtz(shell, cfg, api, state, hideBlock, disposers) {
    var statusEl = shell.querySelector('[data-embed-ptz-status]');
    var activeButton = null;
    function setStatus(text, isAlert) {
      if (!statusEl) return;
      statusEl.textContent = '状态：' + text;
      statusEl.style.color = isAlert ? 'var(--danger)' : '';
    }
    /* 松开即停：向同一 ptz 端点发 {direction:'stop'}。
     * 失败静默处理（不影响 UI 复位）；即使 stop 失败，按压时的 1000ms 有界指令仍是兜底。 */
    function releaseAll(reason, force) {
      if (!activeButton && !force) return;
      if (activeButton) activeButton.classList.remove('is-pressed');
      activeButton = null;
      api.ptzStop(state.deviceId).catch(function () {});
      setStatus('已停止 · ' + reason);
    }

    shell.querySelectorAll('.pad-button[data-dir]').forEach(function (btn) {
      var direction = btn.getAttribute('data-dir');
      function press(e) {
        if (e && e.preventDefault) e.preventDefault();
        if (activeButton || !state.deviceId || global.document.hidden || shell.isConnected === false) return;
        if (e && (e.button > 0 || e.isPrimary === false)) return;
        activeButton = btn;
        btn.classList.add('is-pressed');
        // 只发一条有上限时长的指令，不循环、不自动持续转动
        var maxMs = 1000;
        api.ptz(state.deviceId, direction, maxMs).then(function () {
          if (activeButton !== btn) return;
          setStatus('正在' + ptzLabel(direction) + ' · 最长 ' + maxMs + ' ms · 松开即停');
        }).catch(function (err) {
          if (err && err.status === 403) { activeButton = null; hideBlock('ptz'); return; }
          if (activeButton !== btn) return;
          setStatus('指令失败：' + (err && err.message ? err.message : '未知错误'), true);
        });
      }
      function release() { if (activeButton === btn) releaseAll('松开'); }
      btn.addEventListener('pointerdown', press);
      ['pointerup', 'pointercancel', 'pointerleave', 'lostpointercapture'].forEach(function (evt) {
        btn.addEventListener(evt, release);
      });
      btn.addEventListener('keydown', function (e) { if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) press(e); });
      btn.addEventListener('keyup', function (e) { if (e.key === ' ' || e.key === 'Enter') release(); });
      btn.addEventListener('blur', release);
    });
    var stop = shell.querySelector('[data-embed-stop]');
    if (stop) stop.addEventListener('click', function () { releaseAll('已发送停止指令', true); });
    function onBlur() { releaseAll('页面失焦'); }
    function onHide() { if (global.document.hidden) releaseAll('页面隐藏'); }
    global.addEventListener('blur', onBlur);
    global.addEventListener('pagehide', onBlur);
    global.document.addEventListener('visibilitychange', onHide);
    disposers.push(function () {
      releaseAll('卸载');
      global.removeEventListener('blur', onBlur);
      global.removeEventListener('pagehide', onBlur);
      global.document.removeEventListener('visibilitychange', onHide);
    });
  }

  function bindTalk(shell, api, state, hideBlock, disposers) {
    var btn = shell.querySelector('[data-embed-ptt]');
    var statusEl = shell.querySelector('[data-embed-ptt-status]');
    var labelEl = btn && btn.querySelector('span');
    var timer = null;
    var talking = false;
    function setTalking(on, reason) {
      talking = on;
      if (btn) btn.classList.toggle('is-talking', on);
      if (labelEl) labelEl.textContent = on ? '对讲中…松开结束' : '按住说话（Push to Talk）';
      if (statusEl) {
        statusEl.classList.toggle('is-live', on);
        statusEl.textContent = on ? '对讲中 · 松开即结束'
          : '对讲已结束 · 音频链路已释放' + (reason ? '（' + reason + '）' : '');
      }
    }
    function start(e) {
      if (e && e.preventDefault) e.preventDefault();
      if (talking || !state.deviceId || global.document.hidden || shell.isConnected === false) return;
      if (e && (e.button > 0 || e.isPrimary === false)) return;
      setTalking(true);
      api.talk(state.deviceId, true).catch(function (err) {
        if (err && err.status === 403) { hideBlock('talk'); return; }
        setTalking(false, '开启失败');
      });
    }
    function stop(reason) {
      if (!talking) return;
      if (timer) { clearTimeout(timer); timer = null; }
      setTalking(false, reason);
      api.talk(state.deviceId, false).catch(function (err) {
        if (err && err.status === 403) hideBlock('talk');
      });
    }
    if (btn) {
      btn.addEventListener('pointerdown', start);
      ['pointerup', 'pointercancel', 'pointerleave', 'lostpointercapture'].forEach(function (evt) {
        btn.addEventListener(evt, function () { stop(evt); });
      });
      btn.addEventListener('keydown', function (e) { if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) start(e); });
      btn.addEventListener('keyup', function (e) { if (e.key === ' ' || e.key === 'Enter') stop('keyup'); });
      btn.addEventListener('blur', function () { stop('失焦'); });
    }
    function onBlur() { stop('页面失焦'); }
    function onHide() { if (global.document && global.document.hidden) stop('页面隐藏'); }
    global.addEventListener('blur', onBlur);
    global.addEventListener('pagehide', onBlur);
    if (global.document) global.document.addEventListener('visibilitychange', onHide);
    disposers.push(function () {
      stop('卸载');
      global.removeEventListener('pagehide', onBlur);
      global.removeEventListener('blur', onBlur);
      if (global.document) global.document.removeEventListener('visibilitychange', onHide);
    });
  }

  /* 录像行点击：优先用列表项自带的 play_url/url；否则调用 play 端点换取回放地址 */
  /* 渲染骨架 + 异步填充；返回 dispose 供 Web Component 卸载/重挂时清理 */
  function mount(root, rawConfig) {
    var cfg = parseConfig(rawConfig);
    var api = createApi(cfg);
    var disposers = [];
    var state = {
      deviceId: cfg.device,
      deviceName: cfg.device || '占位设备',
      recordings: [], events: []
    };

    root.innerHTML = '';
    // 未指定设备时显示占位文案；真实设备名由 /devices 结果回填。
    var shell = global.document.createElement('div');
    shell.className = 'embed-root';
    shell.setAttribute('data-theme', cfg.theme);
    var header = '<div class="embed-header">' +
      '<div class="row"><span class="badge badge-primary badge-dot">' + icon('camera') + ' 摄像头中心 · 嵌入卡片</span></div>' +
      '<div class="embed-device-name">' + esc(state.deviceName) + '</div>' +
      '<div class="embed-device-id mono">' + esc(state.deviceId || '自动选择第一个设备') + '</div></div>';
    var blocksHtml = cfg.features.map(function (f) {
      var initial = f === 'live' ? renderLive()
        : f === 'record' ? loadingBody('正在加载录像列表…')
        : (f === 'algo' || f === 'alarm') ? loadingBody('正在加载事件…')
        : f === 'ptz' ? renderPtz() : f === 'talk' ? renderTalk() : '';
      return block(f, '<span class="badge" data-embed-badge>已授权</span>', initial);
    }).join('');
    shell.innerHTML = header + '<div class="embed-grid">' + blocksHtml + '</div>';
    root.appendChild(shell);

    function getBlock(feature) { return shell.querySelector('[data-feature="' + feature + '"]'); }
    function hideBlock(feature) {
      var b = getBlock(feature);
      if (b && b.parentNode) b.parentNode.removeChild(b); // 403：优雅隐藏该块
    }
    function setBody(feature, html) {
      var b = getBlock(feature); if (!b) return;
      var body = b.querySelector('[data-embed-body]'); if (body) body.innerHTML = html;
    }
    function setBadge(feature, text, tone) {
      var b = getBlock(feature); if (!b) return;
      var badge = b.querySelector('[data-embed-badge]'); if (!badge) return;
      badge.className = 'badge' + (tone ? ' badge-' + tone : '');
      badge.textContent = text;
    }

    var disposed = false;
    function dispose() {
      disposed = true;
      while (disposers.length) { try { disposers.pop()(); } catch (e) { /* 忽略清理异常 */ } }
      if (root) root.innerHTML = '';
    }

    // 先加载设备（取名称/兜底 device id），再并行加载各功能数据
    var devicesReady = api.devices().then(function (data) {
      var list = asList(data);
      if (!state.deviceId && list.length) state.deviceId = pick(list[0], ['id', 'ID', 'device_id', 'DeviceID']);
      var found = list.filter(function (d) {
        return String(pick(d, ['id', 'ID', 'device_id', 'DeviceID'])) === String(state.deviceId);
      })[0];
      state.deviceName = found ? pick(found, ['name', 'Name', 'device_name']) : (state.deviceName || '占位设备');
      var nameEl = shell.querySelector('.embed-device-name');
      var idEl = shell.querySelector('.embed-device-id');
      if (nameEl) nameEl.textContent = state.deviceName;
      if (idEl) idEl.textContent = state.deviceId;
    }).catch(function (err) {
      // 设备列表不可用时仍可用显式 device 参数继续渲染其他块
      if (err && err.status !== 403) setBadge('live', '设备信息不可用', 'warn');
    });

    devicesReady.then(function () {
      if (disposed) return;

      var bindRecordings;
      if (cfg.features.includes('live') || cfg.features.includes('record')) {
        bindRecordings = bindViewer(shell, api, state, setBadge, hideBlock, disposers);
      }
      var eventsReady = null;
      function getEvents() {
        if (!eventsReady) {
          eventsReady = api.events().then(function (data) {
            var list = asList(data).filter(function (e) {
              return String(pick(e, ['device_id', 'DeviceID', 'deviceId'])) === String(state.deviceId);
            });
            state.events = list;
          });
        }
        return eventsReady;
      }

      cfg.features.forEach(function (feature) {
        if (feature === 'ptz') { bindPtz(shell, cfg, api, state, hideBlock, disposers); return; }
        if (feature === 'talk') { bindTalk(shell, api, state, hideBlock, disposers); return; }
        if (feature === 'record') {
          api.recordings(state.deviceId).then(function (data) {
            if (disposed) return;
            state.recordings = asList(data).filter(function (rec) {
              var id = pick(rec, ['device_id', 'DeviceID', 'deviceId']);
              return !id || String(id) === String(state.deviceId);
            });
            setBody('record', renderRecord(state));
            bindRecordings();
            setBadge('record', state.recordings.length + ' 条', 'info');
          }).catch(function (err) {
            if (err && err.status === 403) hideBlock('record');
            else setBody('record', errorBody(err));
          });
          return;
        }
        if (feature === 'algo' || feature === 'alarm') {
          getEvents().then(function () {
            setBody(feature, renderEvents(state, feature));
            setBadge(feature, state.events.length + ' 条', feature === 'alarm' ? 'warn' : 'info');
          }).catch(function (err) {
            if (err && err.status === 403) { hideBlock('algo'); hideBlock('alarm'); }
            else setBody(feature, errorBody(err));
          });
        }
      });
    });

    return { dispose: dispose, config: cfg };
  }

  /* Shadow DOM 样式：完整复用设计令牌的语义变量，fallback 对应 tokens.css 的值。
   * 用户也可在宿主元素上覆盖 --ch-* 变量定制外观；不硬编码业务色。 */
  var EMBED_CSS = `
.embed-root {
  --bg: var(--ch-bg, #f5f3f0);
  --surface: var(--ch-surface, #fffdfb);
  --surface-2: var(--ch-surface-2, #f9f7f4);
  --surface-3: var(--ch-surface-3, #eeece8);
  --text: var(--ch-text, #262421);
  --text-muted: var(--ch-text-muted, #6f6a63);
  --text-faint: var(--ch-text-faint, #98928a);
  --border: var(--ch-border, #e3dfd9);
  --border-strong: var(--ch-border-strong, #cdc7be);
  --primary: var(--ch-primary, #2f6b63);
  --primary-soft: var(--ch-primary-soft, #e5f0ee);
  --primary-contrast: var(--ch-primary-contrast, #ffffff);
  --danger: var(--ch-danger, #b8342b);
  --danger-soft: var(--ch-danger-soft, #fbe9e7);
  --warn: var(--ch-warn, #96600d);
  --warn-soft: var(--ch-warn-soft, #fbefd9);
  --ok: var(--ch-ok, #247349);
  --ok-soft: var(--ch-ok-soft, #e6f3ea);
  --info: var(--ch-info, #2f5f8a);
  --info-soft: var(--ch-info-soft, #e7f0f8);
  --shadow-sm: var(--ch-shadow-sm, 0 2px 8px rgba(38,36,33,.06));
  --shadow: var(--ch-shadow, 0 10px 28px rgba(38,36,33,.09));
  --ring: var(--ch-ring, 0 0 0 3px rgba(47,107,99,.22));
  --r-sm: 8px; --r-md: 12px; --r-lg: 18px; --r-pill: 999px;
  --font: var(--ch-font, system-ui, -apple-system, "Segoe UI", "PingFang SC", "Microsoft YaHei", sans-serif);
  --font-num: var(--ch-font-num, ui-monospace, SFMono-Regular, Menlo, Consolas, monospace);
  color-scheme: light;
  display: block;
  padding: 12px;
  background: var(--bg);
  color: var(--text);
  font-family: var(--font);
  font-size: 14px;
  line-height: 1.55;
}
.embed-root[data-theme="dark"] {
  color-scheme: dark;
  --bg:#151819; --surface:#202425; --surface-2:#272b2c; --surface-3:#303537;
  --text:#edeae5; --text-muted:#a9a59e; --text-faint:#7d7972;
  --border:#363b3c; --border-strong:#4a5051;
  --primary:#6ec2b5; --primary-soft:#1e3835; --primary-contrast:#10221f;
  --danger:#ff8278; --danger-soft:#3d2322; --warn:#e5b25f; --warn-soft:#3b3020;
  --ok:#71c593; --ok-soft:#1d3528; --info:#85b5e0; --info-soft:#1e2f3c;
}
@media (prefers-color-scheme: dark) {
  .embed-root[data-theme="auto"] {
    color-scheme: dark;
    --bg:#151819; --surface:#202425; --surface-2:#272b2c; --surface-3:#303537;
    --text:#edeae5; --text-muted:#a9a59e; --text-faint:#7d7972;
    --border:#363b3c; --border-strong:#4a5051;
    --primary:#6ec2b5; --primary-soft:#1e3835; --primary-contrast:#10221f;
    --danger:#ff8278; --danger-soft:#3d2322; --warn:#e5b25f; --warn-soft:#3b3020;
    --ok:#71c593; --ok-soft:#1d3528; --info:#85b5e0; --info-soft:#1e2f3c;
  }
}
.embed-root * { box-sizing: border-box; }
.embed-root svg { display:block; width:16px; height:16px; fill:none; stroke:currentColor; stroke-width:1.8; stroke-linecap:round; stroke-linejoin:round; }
.embed-header { display:grid; gap:4px; padding:4px 2px 2px; }
.embed-device-name { font-size:16px; font-weight:700; }
.embed-device-id { font-size:11.5px; color:var(--text-faint); word-break:break-all; }
.embed-grid { display:grid; gap:12px; margin-top:12px; }
.embed-card { background:var(--surface); border:1px solid var(--border); border-radius:var(--r-lg); box-shadow:var(--shadow-sm); overflow:hidden; }
.embed-card .card-head { display:flex; align-items:center; justify-content:space-between; gap:12px; padding:12px 16px; border-bottom:1px solid var(--border); }
.embed-card .card-head h2 { display:flex; align-items:center; gap:7px; margin:0; font-size:14px; font-weight:700; }
.embed-card .card-body { padding:16px; }
.embed-card .card-foot { padding:10px 16px; border-top:1px solid var(--border); color:var(--text-muted); font-size:12px; }
.badge { display:inline-flex; align-items:center; gap:5px; padding:3px 9px; border-radius:var(--r-pill); background:var(--surface-3); color:var(--text-muted); font-size:11.5px; font-weight:700; white-space:nowrap; }
.badge-dot::before { content:""; width:6px; height:6px; border-radius:50%; background:currentColor; }
.badge-ok{background:var(--ok-soft);color:var(--ok);} .badge-warn{background:var(--warn-soft);color:var(--warn);}
.badge-danger{background:var(--danger-soft);color:var(--danger);} .badge-info{background:var(--info-soft);color:var(--info);}
.badge-primary{background:var(--primary-soft);color:var(--primary);}
.muted{color:var(--text-muted);} .small{font-size:12.5px;} .mono{font-family:var(--font-num);font-size:12px;}
.mt-3{margin-top:12px;} .nowrap{white-space:nowrap;}
.embed-loading { display:flex; align-items:center; justify-content:center; gap:8px; padding:28px; color:var(--text-muted); font-size:12.5px; }
.embed-loading svg { animation: embed-spin 1.2s linear infinite; }
@keyframes embed-spin { to { transform:rotate(360deg); } }
[data-embed-player] video,[data-embed-replay] video{width:100%;display:block;background:#000;aspect-ratio:16/9;object-fit:contain;border-radius:var(--r-md);margin-top:8px}
.embed-root [hidden]{display:none!important}
.embed-root .player-status{font-size:12px;color:var(--text-muted)}

.ptz-stage { display:grid; place-items:center; padding:12px; }
.ptz-controls { display:flex; align-items:center; justify-content:center; gap:16px; flex-wrap:wrap; }
.pad { display:grid; grid-template-columns:repeat(3,56px); grid-template-rows:repeat(3,56px); gap:6px; }
.pad-button { display:grid; place-items:center; width:56px; height:56px; border:1px solid var(--border-strong); border-radius:var(--r-md); background:var(--surface-2); color:var(--text); touch-action:none; user-select:none; }
.pad-button svg { width:22px; height:22px; }
.pad-button:hover:not(:disabled){background:var(--primary-soft);color:var(--primary);}
.pad-button.is-pressed{background:var(--primary);color:var(--primary-contrast);transform:scale(.95);}
.pad-button.is-stop{border-color:var(--danger);color:var(--danger);background:var(--danger-soft);font-size:12px;font-weight:700;}
.pad-up{grid-column:2;grid-row:1;} .pad-left{grid-column:1;grid-row:2;} .pad-center{grid-column:2;grid-row:2;}
.pad-right{grid-column:3;grid-row:2;} .pad-down{grid-column:2;grid-row:3;}
.zoom-stack{display:grid;gap:8px;} .zoom-stack .pad-button{width:56px;height:56px;}
.zoom-label{text-align:center;font-size:11px;color:var(--text-muted);}
.ptt-button { display:inline-flex; align-items:center; justify-content:center; gap:8px; min-height:44px; padding:0 20px; border:1px solid var(--primary); border-radius:var(--r-md); background:var(--primary); color:var(--primary-contrast); font-weight:700; touch-action:none; user-select:none; }
.ptt-button svg { width:20px; height:20px; }
.ptt-button.is-talking { background:var(--danger); border-color:var(--danger); color:var(--primary-contrast); }
.ptt-status { display:flex; align-items:center; gap:8px; font-size:13px; font-weight:700; color:var(--text-muted); }
.ptt-status.is-live { color:var(--danger); }
.ptt-status.is-live::before { content:""; width:8px; height:8px; border-radius:50%; background:currentColor; animation:pulse-dot 1s infinite; }
@keyframes pulse-dot { 0%,100%{opacity:1;} 50%{opacity:.35;} }
.table-wrap { overflow-x:auto; }
.data-table { width:100%; border-collapse:collapse; font-size:12.5px; }
.data-table th,.data-table td { padding:10px; text-align:left; border-bottom:1px solid var(--border); }
.data-table th { color:var(--text-muted); font-size:11px; font-weight:700; white-space:nowrap; }
.rec-row { cursor:pointer; }
.rec-row:hover { background:var(--surface-2); }
.embed-playback > svg { width:16px; height:16px; color:var(--text-muted); }
.button { display:inline-flex; align-items:center; justify-content:center; min-height:32px; padding:0 11px; border:1px solid var(--border-strong); border-radius:var(--r-md); background:var(--surface); color:var(--text); font-size:12.5px; font-weight:600; text-decoration:none; }
.button:hover { background:var(--surface-3); }
.button-sm { min-height:30px; padding:0 10px; font-size:12px; }
.event-feed { display:grid; }
.event-item { display:flex; gap:10px; padding:12px 0; border-bottom:1px solid var(--border); }
.event-item:last-child{border-bottom:0;}
.event-icon { display:grid; place-items:center; width:32px; height:32px; flex:none; border-radius:10px; background:var(--surface-3); color:var(--text-muted); }
.event-item.is-alert .event-icon { background:var(--danger-soft); color:var(--danger); }
.event-main { min-width:0; flex:1; }
.event-title { font-size:13px; font-weight:700; }
.event-desc { margin-top:2px; font-size:12px; color:var(--text-muted); }
.event-time { font-family:var(--font-num); font-size:11px; color:var(--text-faint); white-space:nowrap; }
.empty-state { display:grid; place-items:center; gap:6px; padding:32px 12px; text-align:center; color:var(--text-muted); }
.empty-state svg{width:34px;height:34px;opacity:.5;}
.empty-state strong{color:var(--text);font-size:14px;}
.note-box { display:flex; gap:8px; padding:10px 12px; border-radius:var(--r-md); background:var(--info-soft); color:var(--info); font-size:12.5px; line-height:1.6; }
.note-box.is-warn{background:var(--warn-soft);color:var(--warn);} .note-box.is-danger{background:var(--danger-soft);color:var(--danger);}
.info-hint { position:relative; display:inline-flex; align-items:center; justify-content:center; width:18px; height:18px; flex:none; vertical-align:middle; border-radius:50%; border:1px solid var(--border-strong); background:var(--surface-2); color:var(--text-muted); cursor:help; font-size:12px; font-weight:700; line-height:1; }
.info-hint:hover,.info-hint:focus-visible{color:var(--primary);border-color:var(--primary);outline:none;}
.info-hint:focus-visible{box-shadow:var(--ring);}
.info-hint-bubble { position:absolute; z-index:5; bottom:calc(100% + 8px); left:50%; transform:translateX(-50%); width:max-content; max-width:280px; padding:8px 10px; border-radius:var(--r-md); background:var(--surface); border:1px solid var(--border); box-shadow:var(--shadow); color:var(--text); font-size:12px; line-height:1.6; text-align:left; white-space:normal; visibility:hidden; opacity:0; pointer-events:none; }
.info-hint.is-warn .info-hint-bubble{border-left:3px solid var(--warn);}
.info-hint:hover .info-hint-bubble,.info-hint:focus .info-hint-bubble,.info-hint:focus-within .info-hint-bubble{visibility:visible;opacity:1;}
@media (prefers-reduced-motion: reduce) {
  .embed-root *, .embed-root *::before, .embed-root *::after { animation-duration:.001ms !important; transition-duration:.001ms !important; }
}
`;

  CH.embedCore = {
    ALL_FEATURES: ALL_FEATURES,
    FEATURE_META: FEATURE_META,
    parseConfig: parseConfig,
    normalizeFeatures: normalizeFeatures,
    createApi: createApi,
    mount: mount,
    EMBED_CSS: EMBED_CSS,
    icon: icon,
    esc: esc
  };
})(window);
