/* WebRTC 预览与本机播放声音。PTZ、对讲仅在人工按压期间有效。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  var preview = null;
  var held = null;
  var talkSession = null;
  var ptzTarget = null;
  var stopping = new Map();
  var cooldowns = new Map();

  var DIRECTIONS = {
    up: { cmd: 'up', label: '向上', icon: 'up' },
    down: { cmd: 'down', label: '向下', icon: 'down' },
    left: { cmd: 'left', label: '向左', icon: 'left' },
    right: { cmd: 'right', label: '向右', icon: 'right' },
    zoomIn: { cmd: 'zoom_in', label: '拉近', icon: 'plus' },
    zoomOut: { cmd: 'zoom_out', label: '拉远', icon: 'minus' }
  };

  function device() { return CH.store.selectedDevice(); }

  function render() {
    var s = CH.store.state;
    var d = device();
    var u = CH.ui;
    if (!d) return u.pageHead('实时画面', '暂无设备') + u.emptyState('暂无设备', '请先在设备页添加设备');

    var stopped = CH.safety.stopped();
    var night = CH.store.isNight();
    if (!d.SubStreamURL) s.streamProfile = 'main';
    var previewAudioEnabled = CH.WebRTCPlayer && CH.WebRTCPlayer.isAudioEnabled(d.ID);

    // 真实流不可用时显示明确原因；可用时挂载 WebRTC 播放器（见 mount）。
    var streamUsable = d.Enabled;
    var stage = streamUsable
      ? '<div class="player-stage" id="player-stage"></div>'
      : '<div class="player-placeholder">' + CH.icon('camera') +
          '<strong>设备已停用</strong>' +
          '<p>' + u.esc(d.StreamError || '流尚未注册成功，请检查设备地址与 go2rtc 连接后重试。') + '</p>' +
        '</div>';

    var player =
      '<section class="card" style="overflow:hidden">' +
        '<div class="player-shell">' +
          stage +
          '<div class="player-stats" id="preview-stats" hidden></div>' +
          '<div class="player-bar">' +
            '<div class="segmented" id="stream-switch" aria-label="码流切换">' +
              '<button type="button" data-profile="main" aria-pressed="' + (s.streamProfile === 'main') + '">主码流</button>' +
              '<button type="button" data-profile="sub" ' + (d.SubStreamURL ? '' : 'disabled title="尚未配置子码流"') + ' aria-pressed="' + (s.streamProfile === 'sub') + '">子码流</button>' +
            '</div>' +
            '<button type="button" class="button" id="preview-toggle" ' + (streamUsable ? '' : 'disabled ') + '>停止播放</button>' +
            '<button class="player-audio-btn" type="button" data-audio-toggle="' + u.esc(d.ID) + '" aria-pressed="' + !!previewAudioEnabled + '" ' + (streamUsable ? '' : 'disabled ') + ' aria-label="' + (previewAudioEnabled ? '关闭预览声音' : '开启预览声音') + '" title="' + (previewAudioEnabled ? '关闭预览声音' : '开启预览声音') + '">' + CH.icon(previewAudioEnabled ? 'volume' : 'volumeOff') + '<span>' + (previewAudioEnabled ? '声音开' : '静音') + '</span></button>' +
            '<button type="button" class="button" id="preview-retry" hidden>重新连接</button>' +
            '<button type="button" class="button" id="preview-info" aria-expanded="false" aria-controls="preview-stats">统计</button>' +
            '<span class="spacer"></span>' +
            '<span class="badge player-meta">' + u.esc(d.Name) + ' · ' + (s.streamProfile === 'sub' ? '子码流' : '主码流') + ' · ' + u.esc(CH.store.PROTOCOL_LABELS[d.Protocol]) + '</span>' +
            '<button type="button" class="button" id="preview-fullscreen" aria-label="进入全屏" title="进入全屏">全屏</button>' +
          '</div>' +
        '</div>' +
      '</section>';

    var g = ptzGates();
    var ptzPanel =
      '<section class="card card-pad" id="ptz-panel">' +
        '<div class="row-between"><h2 style="margin:0;font-size:15px">云台</h2>' +
          '<span class="badge" id="ptz-gate"></span>'  +
        '</div>' +
        '<div class="ptz-stage">' +
          '<div class="ptz-controls">' +
            '<div class="pad">' +
              ptzPadButton('up', 'pad-up') + ptzPadButton('left', 'pad-left') +
              '<button class="pad-button pad-center is-stop" type="button" id="pad-stop" aria-label="立即停止云台">停止</button>' +
              ptzPadButton('right', 'pad-right') + ptzPadButton('down', 'pad-down') +
            '</div>' +
            '<div class="zoom-stack">' +
              '<div class="zoom-label">变倍</div>' + ptzPadButton('zoomIn', '') + ptzPadButton('zoomOut', '') +
            '</div>' +
          '</div>' +
        '</div>' +
        '<div class="card-foot" id="ptz-status" role="status">状态：' + (g.reason || '待命 · 未执行任何动作') + '</div>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '本界面<strong>不提供</strong>任何自动化、定时任务或事件联动云台的入口。算法事件只会提醒，由人确认后手动操作。' +
          '按住才动、松开即停，单次最长 ' + holdLimit() + ' ms，冷却 ' + s.settings.ptzCooldownMs + ' ms。',
          'warn', '云台操作说明') +
          '<span class="small muted"> 云台操作说明</span></div>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '控制锁：同一时间只允许一个控制源；冲突指令由后端拒绝并记录。云台遵循设备自身物理限位，状态时请查看设备回读。',
          '', '控制锁说明') +
          '<span class="small muted"> 控制锁说明</span></div>' +
      '</section>';

    var mode = d.Protocol === 'gb28181' ? '<option value="auto">自动（单通道优先广播）</option><option value="">SIP 直连</option><option value="gb-broadcast">语音广播（单通道）</option>' :
      d.Protocol === 'onvif' && d.TalkProtocol !== 'multitrans' ? '<option value="auto">自动（标准或独立连接）</option><option value="">标准回传</option><option value="rtsp-separate">独立 RTSP 连接</option>' : '';
    var talkPanel =
      '<section class="card card-pad">' +
        '<div class="row-between"><h2 style="margin:0;font-size:15px">对讲</h2>' +
          (mode ? '<select id="talk-mode" aria-label="对讲方式">' + mode + '</select>' : '') +
          '<span id="talk-badge" class="badge">等待画面</span>' +
        '</div>' +
        '<button class="ptt-button mt-3" id="ptt-button" type="button" disabled>' +
          CH.icon('mic') + '<span>按住说话</span>' +
        '</button>' +
        '<div class="ptt-status mt-3">麦克风未启用</div>' +
        '<div class="volume-row mt-4"><div class="row-between"><label class="small strong" for="talk-volume">对讲音量</label><span class="mono" id="talk-volume-label">' + s.settings.talkVolume + '%</span></div><input id="talk-volume" type="number" min="0" step="1" value="' + s.settings.talkVolume + '"' + (CH.auth.isAdmin() ? '' : ' disabled') + '></div>' +
        (stopped ? '<div class="mt-3">' + CH.ui.infoHint(
          '当前已通过安全停用暂停对讲，恢复后可按住说话。', '', '对讲状态说明') +
          '<span class="small muted"> 对讲状态说明</span></div>' : '') +
      '</section>';

    return '<div class="live-view"><div class="live-picker">' + u.devicePickerHTML() + '</div>' +
      player + '<div class="live-controls">' + ptzPanel + talkPanel + '</div></div>';
  }

  // 只有当前挂载的播放器已解码画面时，才允许控制对应的设备。
  function current(view) {
    var d = device();
    return !!(view && preview === view && d && d.ID === view.id);
  }

  function isLive() {
    return current(preview) && preview.state === 'live' && device().Online && device().Enabled && !document.hidden;
  }

  // 按住期间只接受发起操作的那根手指、鼠标或按键的松开事件。
  function releaseInput(event) {
    if (!held) return;
    if (event.type === 'keyup') {
      if (held.key !== event.key) return;
    } else if (held.key || event.pointerId !== held.pointerId) return;
    held.release(event.type);
  }

  function bindHold(btn, start, release) {
    function press(e, key) {
      if (held || btn.disabled || document.hidden) return;
      e.preventDefault();
      held = { button: btn, key: key, pointerId: e.pointerId, release: release };
      if (!start()) { held = null; return; }
      if (!key && btn.setPointerCapture) {
        // 个别浏览器拒绝捕获时，仍由窗口的 pointerup/cancel 兜底。
        try { btn.setPointerCapture(e.pointerId); } catch (_) {}
      }
    }
    btn.addEventListener('pointerdown', function (e) {
      if (e.button === 0 && e.isPrimary !== false) press(e, '');
    });
    btn.addEventListener('keydown', function (e) {
      if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) press(e, e.key);
    });
    ['pointerup', 'pointercancel', 'pointerleave', 'lostpointercapture', 'keyup'].forEach(function (type) {
      btn.addEventListener(type, function (e) {
        if (held && held.button === btn) releaseInput(e);
      });
    });
    btn.addEventListener('blur', function () {
      if (held && held.button === btn) release('blur');
    });
  }

  function stopControls(reason) {
    stopTalk(reason);
    ptzRelease(reason);
  }

  /* ---------- 对讲（PTT） ---------- */

  function talkGate() {
    var d = device();
    if (!d || !d.Capabilities.Talk) return '当前设备不支持对讲';
    if (CH.safety.stopped()) return '对讲已通过安全停用';
    if (!CH.auth.isAdmin()) return '需要管理员会话';
    if (!isLive()) return '等待可用画面';
    if (!talkSession && stopping.has(d.ID)) return '正在停止云台';
    return '';
  }

  function updateTalkUI() {
    if (!preview) return;
    var btn = document.getElementById('ptt-button');
    var status = document.querySelector('.ptt-status');
    var badge = document.getElementById('talk-badge');
    var mode = document.getElementById('talk-mode');
    if (mode) mode.disabled = !!talkSession;
    var reason = talkGate();
    var live = talkSession && talkSession.live;
    if (btn) {
      btn.classList.toggle('is-talking', !!live);
      btn.disabled = !!reason || !!ptzTarget;
      var label = btn.querySelector('span');
      if (label) label.textContent = live ? '对讲中…松开结束' : (talkSession ? '正在连接…松开取消' : '按住说话');
    }
    if (badge) {
      badge.className = reason ? 'badge badge-warn' : 'badge badge-ok';
      badge.textContent = reason || (live ? '对讲中' : talkSession ? '正在连接' : '待命');
    }
    if (status) {
      status.classList.toggle('is-live', !!live);
      status.textContent = live ? '对讲中 · 松开即结束' + (talkSession.seconds ? '，最长 ' + talkSession.seconds + ' 秒' : '')
        : talkSession ? '正在连接麦克风与设备，请保持按压'
        : reason || '麦克风未启用';
    }
  }

  function stopTalk(reason) {
    var session = talkSession;
    if (!session) return;
    held = talkSession = null;
    clearTimeout(session.timer);
    session.handle.close();
    CH.store.set({ talkActiveDeviceId: null, lastAction: '对讲已结束' }, 'talk');
    updateTalkUI();
    ptzUpdatePadUI();
    if (current(session.view) && session.view.player === session.player && session.player) session.player.checkAfterTalk?.();
    if (reason === 'timeout') CH.ui.toast('已到时间上限，对讲已停止', 'ok');
  }

  function startTalk() {
    if (talkSession || ptzTarget || talkGate() || !CH.auth.requireAdmin('发起对讲')) return false;
    var view = preview;
    var settings = CH.store.state.settings;
    var session = { view: view, player: view.player, seconds: Number(settings.talkTimeoutSec) || 0 };
    function failed(message) {
      if (talkSession !== session) return;
      stopTalk('error');
      CH.ui.toast(message, 'error');
    }
    try {
      session.handle = CH.Talk.open(view.id, settings.talkVolume, failed, document.getElementById('talk-mode')?.value);
    } catch (_) {
      CH.ui.toast('无法创建对讲，请检查浏览器和麦克风权限', 'error');
      return false;
    }
    session.player?.cancelTalkCheck?.();
    talkSession = session;
    updateTalkUI();
    ptzUpdatePadUI();
    session.handle.start().then(function (live) {
      if (talkSession !== session) return;
      if (!live || !current(view) || talkGate()) { stopTalk('cancel'); return; }
      session.live = true;
      if (session.seconds > 0) session.timer = setTimeout(function () {
        if (talkSession === session) stopTalk('timeout');
      }, session.seconds * 1000);
      CH.store.set({ talkActiveDeviceId: view.id, lastAction: '人工发起对讲' }, 'talk');
      updateTalkUI();
    }).catch(function (err) {
      failed('对讲发起失败：' + (err.message || '请检查麦克风权限'));
    });
    return true;
  }

  /* ---------- 云台（按压式） ---------- */

  function holdLimit() {
    return Math.min(1000, Math.max(1, Number(CH.store.state.settings.ptzMaxDurationMs) || 800));
  }

  function ptzGates() {
    var d = device();
    var reason = CH.safety.stopped() ? '执行器已停用，云台不可用'
      : !CH.auth.isAdmin() ? '需要管理员会话，且仅人工按压时才动作'
      : !d || !d.Capabilities.PTZ ? '当前设备不支持云台'
      : !isLive() ? '等待可用画面'
      : talkSession ? '请先结束对讲' : '';
    return { allowed: !reason, reason: reason };
  }

  function ptzPadButton(key, cls) {
    var d = DIRECTIONS[key];
    return '<button class="pad-button ' + cls + '" type="button" data-dir="' + key + '" disabled ' +
      'aria-label="按住' + d.label + '" title="按住' + d.label + '，松开停止">' + CH.icon(d.icon) + '</button>';
  }

  function ptzSetStatus(text, isAlert) {
    var el = document.getElementById('ptz-status');
    if (!el) return;
    el.textContent = '状态：' + text;
    el.style.color = isAlert ? 'var(--danger)' : '';
  }

  async function sendStop(id) {
    try { return (await CH.api.ptzStop(id)).ok; } catch (_) { return false; }
  }

  function rejectedMove(res) {
    // 网络超时和上游故障无法证明命令未送达。
    return res.status >= 400 && res.status < 500 && res.status !== 408;
  }

  // 停止接口按设备生效。快速松手先立即发送停止，若移动请求还在途中，
  // 等它被接受后再补发一次。两次都结束前不允许对同一设备再次移动。
  async function stopTarget(target) {
    var id = target.view.id;
    if (stopping.has(id)) return;
    stopping.set(id, target);
    ptzUpdatePadUI();
    updateTalkUI();
    var immediate = sendStop(id);
    var followup;
    if (target.move && !target.settled) {
      var res = await target.move;
      if (!rejectedMove(res)) followup = sendStop(id);
    }
    var stopped = await immediate;
    if (followup) stopped = await followup;
    stopping.delete(id);
    if (!stopped) CH.ui.toast('无法确认云台已停止，请检查原设备并重试停止', 'error');
    if (current(target.view)) target.view.ptzError = stopped ? '' : '停止指令下发失败，请重试';
    ptzUpdatePadUI();
    updateTalkUI();
  }

  function ptzRelease(reason) {
    var target = ptzTarget;
    if (!target) return;
    held = ptzTarget = null;
    clearTimeout(target.timer);
    target.button.classList.remove('is-pressed');
    if (target.move) {
      var cooldown = Math.max(0, Number(CH.store.state.settings.ptzCooldownMs) || 0);
      cooldowns.set(target.view.id, Date.now() + cooldown);
      CH.store.set({ lastAction: '云台停止：' + target.cfg.label }, 'ptz-state');
      stopTarget(target);
    } else if (reason === 'manual') {
      stopTarget(target);
    }
    ptzUpdatePadUI();
    updateTalkUI();
  }

  async function move(target) {
    // 仅人工按压可开启云台控制。等待授权时松手、失焦、换设备均使请求失效。
    try {
      var gate = await CH.api.enableActuatorGates(['ptz']);
      if (ptzTarget !== target) return;
      var remaining = target.deadline - Date.now();
      if (!current(target.view) || !ptzGates().allowed || remaining <= 0) { ptzRelease('cancel'); return; }
      if (!gate.ok) throw new Error('云台启用失败');
      target.move = CH.api.ptz(target.view.id, target.cfg.cmd, Math.min(holdLimit(), remaining))
        .catch(function () { return { ok: false, status: 0 }; });
      var res = await target.move;
      target.settled = true;
      if (ptzTarget !== target) return;
      if (!res.ok) {
        // 明确拒绝时没有启动本次动作，不能打断别人的控制。
        if (rejectedMove(res)) target.move = null;
        throw new Error('云台动作失败');
      }
      if (!current(target.view) || !ptzGates().allowed) { ptzRelease('cancel'); return; }
      ptzSetStatus('正在' + target.cfg.label + '，松开即停');
    } catch (_) {
      if (ptzTarget !== target) return;
      target.view.ptzError = '云台动作失败，请检查设备或稍后再试';
      CH.ui.toast(target.view.ptzError, 'error');
      ptzRelease('error');
    }
  }

  function ptzPress(btn) {
    var view = preview;
    var cfg = DIRECTIONS[btn.dataset.dir];
    if (!cfg || ptzTarget || !ptzGates().allowed || stopping.has(view.id) ||
        Date.now() < cooldowns.get(view.id) || !CH.auth.requireAdmin('控制云台')) return false;
    var ms = holdLimit();
    var target = ptzTarget = { view: view, cfg: cfg, button: btn, deadline: Date.now() + ms };
    target.timer = setTimeout(function () { if (ptzTarget === target) ptzRelease('limit'); }, ms);
    view.ptzError = '';
    btn.classList.add('is-pressed');
    CH.store.set({ lastAction: '人工云台动作：' + cfg.label }, 'ptz-state');
    ptzSetStatus('正在请求' + cfg.label + '，松开即停');
    updateTalkUI();
    move(target);
    return true;
  }

  function ptzUpdatePadUI() {
    if (!preview) return;
    var g = ptzGates();
    var id = preview.id;
    var pending = stopping.has(id);
    var ms = (cooldowns.get(id) || 0) - Date.now();
    clearTimeout(preview.cooldownTimer);
    if (ms > 0) preview.cooldownTimer = setTimeout(ptzUpdatePadUI, Math.min(ms, 1000));
    else cooldowns.delete(id);
    var gate = document.getElementById('ptz-gate');
    if (gate) {
      gate.textContent = g.allowed ? '人工可控' : g.reason;
      gate.className = g.allowed ? 'badge badge-ok' : 'badge badge-warn';
    }
    document.querySelectorAll('.pad-button[data-dir]').forEach(function (btn) {
      var zoom = (btn.dataset.dir || '').startsWith('zoom');
      btn.disabled = !g.allowed || pending || ms > 0 || (zoom && device() && device().Protocol === 'xiaomi');
    });
    var stop = document.getElementById('pad-stop');
    if (stop) stop.disabled = !current(preview) || !device().Capabilities.PTZ || !CH.auth.isAdmin() || pending;
    if (ptzTarget) return;
    if (pending) ptzSetStatus('正在停止云台…');
    else if (preview.ptzError) ptzSetStatus(preview.ptzError, true);
    else if (ms > 0) ptzSetStatus('已停止，冷却中 · 请稍候 ' + Math.ceil(ms / 1000) + ' 秒');
    else ptzSetStatus(g.reason || '待命');
  }

  /* ---------- 播放器及页面生命周期 ---------- */

  function refreshControls() {
    if (!preview) return;
    if (talkSession && talkGate()) stopTalk('state');
    if (ptzTarget && !ptzGates().allowed) ptzRelease('state');
    updateTalkUI();
    ptzUpdatePadUI();
  }

  function playerStatus(view, state) {
    if (!current(view)) return;
    view.state = state;
    var d = device();
    d.Online = state === 'live';
    if (d.Online && view.profile === 'main') {
      d.StreamReady = true;
      d.StreamError = '';
    }
    var label = document.getElementById('preview-state');
    var retry = document.getElementById('preview-retry');
    var failed = state === 'error' || state === 'closed';
    if (label) label.textContent = d.Online ? '正在播放' : (failed ? '画面不可用' : '正在连接');
    if (retry) retry.hidden = !failed;
    refreshControls();
  }

  function bindVolume(view) {
    var vol = document.getElementById('talk-volume'); if (!vol) return;
    function adjust(save) {
      if (!current(view) || !CH.auth.isAdmin()) return;
      var value = Math.max(0, Math.round(Number(vol.value) || 0));
      var label = document.getElementById('talk-volume-label');
      if (label) label.textContent = value + '%';
      if (talkSession?.view === view) talkSession.handle.setVolume?.(value);
      if (save) {
        try { CH.store.saveTalkLimits({talkVolume: value}); }
        catch (_) { CH.store.updateSettings({talkVolume: value}); }
      }
    }
    vol.addEventListener('input', function () { adjust(false); });
    vol.addEventListener('change', function () { adjust(true); });
  }

  function mount() {
    if (preview) unmount();
    var d = device();
    if (!d) return;
    d.Online = false;
    var view = preview = {
      id: d.ID, device: d, profile: CH.store.state.streamProfile, state: 'connecting',
      savingVolume: false, subscriptions: [], userStopped: false
    };
    CH.ui.bindDevicePicker(function () {
      if (preview !== view) return;
      stopControls('device');
      CH.router.render();
    });
    document.querySelectorAll('#stream-switch button').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var profile = btn.getAttribute('data-profile');
        if (!current(view) || btn.disabled || profile === view.profile) return;
        CH.store.set({ streamProfile: profile }, 'stream');
        CH.router.render();
      });
    });
    var retry = document.getElementById('preview-retry');
    if (retry) retry.addEventListener('click', function () {
      if (current(view) && !retry.hidden) CH.router.render();
    });

    bindVolume(view);
    var info = document.getElementById('preview-info');
    var stats = document.getElementById('preview-stats');
    if (info && stats) info.addEventListener('click', function () {
      stats.hidden = !stats.hidden;
      info.setAttribute('aria-expanded', String(!stats.hidden));
      clearTimeout(view.statsTimer);
      var generation = view.statsGeneration = (view.statsGeneration || 0) + 1;
      if (stats.hidden) return;
      stats.textContent = '采样中…';
      async function refresh() {
        var player = view.player, result = '';
        if (!document.hidden && player && view.state === 'live') {
          try { result = await player.mediaInfo(); } catch (_) {}
        }
        if (!current(view) || stats.hidden || view.statsGeneration !== generation) return;
        stats.textContent = player === view.player && result || '暂无媒体统计';
        view.statsTimer = setTimeout(refresh, 1500);
      }
      refresh();
    });
    var playToggle = document.getElementById('preview-toggle');
    if (playToggle) playToggle.addEventListener('click', function () {
      if (!current(view)) return;
      if (view.player) { view.userStopped = true; view.player.dispose(); view.player = null; view.state = 'closed'; playToggle.textContent = '开始播放'; playerStatus(view, 'closed'); return; }
      var stage = document.getElementById('player-stage');
      if (!stage || !CH.WebRTCPlayer || !CH.WebRTCPlayer.attach) return;
      view.userStopped = false;
      playToggle.textContent = '停止播放'; view.state = 'connecting';
      view.player = CH.WebRTCPlayer.attach({container:stage, deviceId:view.id, autoRecover:d.Protocol === 'xiaomi' || d.Protocol === 'gb28181', profile:view.profile, onStatus:function(state){playerStatus(view,state);}});
    });

    var fullscreen = document.getElementById('preview-fullscreen');
    function updateFullscreenButton() {
      if (!fullscreen) return;
      var active = !!document.fullscreenElement;
      fullscreen.textContent = active ? '退出全屏' : '全屏';
      fullscreen.setAttribute('aria-label', active ? '退出全屏' : '进入全屏');
      fullscreen.title = active ? '退出全屏' : '进入全屏';
    }
    if (fullscreen) fullscreen.addEventListener('click', async function () {
      var shell = document.querySelector('.player-shell');
      if (!shell) return;
      try {
        if (document.fullscreenElement) await document.exitFullscreen();
        else if (shell.requestFullscreen) await shell.requestFullscreen();
        else CH.ui.toast('当前浏览器不支持全屏', 'warn');
      } catch (_) { CH.ui.toast('当前浏览器不支持全屏', 'warn'); }
      updateFullscreenButton();
    });
    view.fullscreenHandler = updateFullscreenButton;
    document.addEventListener('fullscreenchange', updateFullscreenButton);
    updateFullscreenButton();

    // 本机播放音量与对讲、录像和摄像头麦克风互相独立。
    document.querySelectorAll('[data-audio-toggle]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        if (!current(view) || btn.disabled || !CH.WebRTCPlayer) return;
        var enabled = !CH.WebRTCPlayer.isAudioEnabled(view.id);
        CH.WebRTCPlayer.setAudioEnabled(view.id, enabled);
        device().AudioEnabled = enabled;
        btn.title = enabled ? '关闭预览声音' : '开启预览声音';
        btn.setAttribute('aria-label', btn.title);
        btn.setAttribute('aria-pressed', String(enabled));
        btn.innerHTML = CH.icon(enabled ? 'volume' : 'volumeOff') +
          '<span>' + (enabled ? '预览声音开' : '预览静音') + '</span>';
        var info = document.getElementById('local-audio-state');
        if (info) info.textContent = enabled ? '本机声音已开启' : '本机静音（默认）';
      });
    });

    document.querySelectorAll('.pad-button[data-dir]').forEach(function (btn) {
      bindHold(btn, function () { return current(view) && ptzPress(btn); }, ptzRelease);
    });
    var stop = document.getElementById('pad-stop');
    if (stop) stop.addEventListener('click', function () {
      if (!current(view) || stop.disabled || !CH.auth.requireAdmin('停止云台')) return;
      if (ptzTarget) ptzRelease('manual');
      else stopTarget({ view: view });
    });
    var ptt = document.getElementById('ptt-button');
    if (ptt) bindHold(ptt, function () { return current(view) && startTalk(); }, stopTalk);
    ['auth', 'settings', 'device', 'safety', 'change'].forEach(function (event) {
      view.subscriptions.push(CH.store.subscribe(event, refreshControls));
    });
    refreshControls();
    var stage = document.getElementById('player-stage');
    if (!d.Enabled || !stage) return;
    if (!CH.WebRTCPlayer || !CH.WebRTCPlayer.attach) { playerStatus(view, 'error'); return; }
    view.player = CH.WebRTCPlayer.attach({
      container: stage,
      deviceId: view.id,
      autoRecover: d.Protocol === 'xiaomi' || d.Protocol === 'gb28181',
      profile: view.profile,
      onStatus: function (state) { playerStatus(view, state); }
    });
  }

  function unmount() {
    var view = preview;
    if (!view) return;
    preview = null;
    view.device.Online = false;
    view.subscriptions.forEach(function (unsubscribe) { unsubscribe(); });
    clearTimeout(view.cooldownTimer);

    clearTimeout(view.statsTimer);
    if (view.fullscreenHandler && document.removeEventListener) document.removeEventListener('fullscreenchange', view.fullscreenHandler);
    stopControls('navigation');
    if (view.player) view.player.dispose();
  }

  // 路由重绘由 unmount 清理。页面进入浏览器往返缓存也要释放媒体连接。
  ['pointerup', 'pointercancel', 'keyup'].forEach(function (type) {
    global.addEventListener(type, releaseInput);
  });
  global.addEventListener('blur', function () { stopControls('blur'); });
  global.addEventListener('pagehide', unmount);
  global.addEventListener('pageshow', function (e) {
    if (e.persisted && CH.router.currentView() === 'preview') CH.router.render();
  });
  document.addEventListener('visibilitychange', function () {
    if (document.hidden) stopControls('hidden');
    refreshControls();
  });
  CH.store.subscribe('ptz-stop', function () {
    stopControls('safety-stop');
  });

  CH.router.register('preview', { title: '实时画面', render: render, mount: mount, unmount: unmount });
})(window);
