/* 实时预览：WebRTC 播放器占位 + 主/子码流 + 每设备喇叭静音 + 云台(按压式) + 人工按压对讲(PTT)
 * 云台已整合进本页实时画面下方；独立云台页已删除。执行器仅人工按压动作，松开/超时即停。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  var talkTimer = null;
  var talkGlobalBound = false;
  var talkConfirmed = false;

  // 云台按压状态
  var ptzActiveDirection = null;
  var ptzHoldTimer = null;
  var ptzCooldownUntil = 0;
  var ptzTickTimer = null;
  var ptzGlobalBound = false;
  var playerGlobalBound = false;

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
    var maxVol = CH.store.effectiveMaxVolume();
    var talkOn = s.settings.talkEnabled && !stopped;
    var canTalk = d.Capabilities.Talk && d.Online && d.Enabled && talkOn && !stopped;
    var talking = s.talkActiveDeviceId === d.ID;
    var streamURL = s.streamProfile === 'sub' ? d.SubStreamURL : d.StreamURL;
    var previewAudioEnabled = CH.WebRTCPlayer && CH.WebRTCPlayer.isAudioEnabled(d.ID);

    // 真实流不可用时显示明确原因；可用时挂载 WebRTC 播放器（见 mount）。
    var streamUsable = !!(d.StreamReady || streamURL);
    var stage = streamUsable
      ? '<div class="player-stage" id="player-stage"></div>'
      : '<div class="player-placeholder">' + CH.icon('camera') +
          '<strong>暂无可用视频流</strong>' +
          '<p>' + u.esc(d.StreamError || '流尚未注册成功，请检查设备地址与 go2rtc 连接后重试。') + '</p>' +
        '</div>';

    var player =
      '<section class="card" style="overflow:hidden">' +
        '<div class="player-shell">' +
          stage +
          '<div class="player-hud">' +
            '<span class="badge">' + u.esc(d.Name) + '</span>' +
            '<span class="badge">' + (s.streamProfile === 'sub' ? '子码流' : '主码流') + '</span>' +
            '<button class="player-audio-btn" type="button" data-audio-toggle="' + u.esc(d.ID) + '" ' +
              'aria-label="' + (previewAudioEnabled ? '关闭预览声音' : '开启预览声音') + '" ' +
              'title="' + (previewAudioEnabled ? '关闭此浏览器的预览声音' : '开启此浏览器的预览声音') + '">' +
              CH.icon(previewAudioEnabled ? 'volume' : 'volumeOff') +
              '<span>' + (previewAudioEnabled ? '预览声音开' : '预览静音') + '</span>' +
            '</button>' +
          '</div>' +
          '<div class="player-bar">' +
            '<div class="segmented" id="stream-switch" aria-label="码流切换">' +
              '<button type="button" data-profile="main" aria-pressed="' + (s.streamProfile === 'main') + '">主码流</button>' +
              '<button type="button" data-profile="sub" aria-pressed="' + (s.streamProfile === 'sub') + '">子码流</button>' +
            '</div>' +
            '<span class="spacer"></span>' +
            '<span class="badge">' + u.esc(CH.store.PROTOCOL_LABELS[d.Protocol]) + '</span>' +
          '</div>' +
        '</div>' +
      '</section>';

    var g = ptzGates();
    var ptzPanel =
      '<section class="card card-pad" id="ptz-panel">' +
        '<div class="row-between"><h2 style="margin:0;font-size:15px">云台控制（按压式）</h2>' +
          (g.allowed ? '<span class="badge badge-ok">人工可控</span>' : '<span class="badge badge-warn">当前不可控</span>') +
        '</div>' +
        '<p class="muted small" style="margin:8px 0 0">按住方向键转动，松开立即停止；单次动作有上限，到达后自动停止并进入冷却。不会自动转动。</p>' +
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
          '按住才动、松开即停，单次最长 ' + s.settings.ptzMaxDurationMs + ' ms，冷却 ' + s.settings.ptzCooldownMs + ' ms。',
          'warn', '云台操作说明') +
          '<span class="small muted"> 云台操作说明</span></div>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '控制锁：同一时间只允许一个控制源；冲突指令由后端拒绝并记录。云台遵循设备自身物理限位，状态时请查看设备回读。',
          '', '控制锁说明') +
          '<span class="small muted"> 控制锁说明</span></div>' +
      '</section>';

    var talkPanel =
      '<section class="card card-pad">' +
        '<div class="row-between"><h2 style="margin:0;font-size:15px">对讲（人工按压）</h2>' +
          (talkOn ? '<span class="badge badge-ok">待命</span>' : '<span class="badge badge-warn">对讲已关闭</span>') +
        '</div>' +
        '<p class="muted small" style="margin:8px 0 0">按住说话、松开结束；系统不会自动发起对讲，也不会因事件自动发声。</p>' +
        '<button class="ptt-button mt-3" id="ptt-button" type="button" ' + (canTalk || talking ? '' : 'disabled') + '>' +
          CH.icon('mic') + '<span>' + (talking ? '对讲中…松开结束' : '按住说话（Push to Talk）') + '</span>' +
        '</button>' +
        '<div class="ptt-status' + (talking ? ' is-live' : '') + ' mt-3">' +
          (talking ? '对讲中 · 松开即结束，最长 ' + s.settings.talkTimeoutSec + ' 秒' : '对讲已结束 · 音频链路已释放') +
        '</div>' +
        '<div class="volume-row mt-4">' +
          '<div class="row-between"><label class="small strong" for="talk-volume">对讲音量 ' +
          CH.ui.infoHint('默认静音；音量有上限，夜间自动收紧上限。对讲音频默认不录制，仍未解除静音时不会外放。', '', '对讲音量说明') +
          '</label>' +
          '<span class="mono">' + s.settings.talkVolume + '% / 上限 ' + maxVol + '%</span></div>' +
          '<input id="talk-volume" type="range" min="0" max="' + maxVol + '" value="' + Math.min(s.settings.talkVolume, maxVol) + '"' +
            (CH.auth.isAdmin() ? '' : ' disabled') + '>' +
        '</div>' +
        (night ? '<div class="mt-4">' + CH.ui.infoHint(
          '<strong>夜间时段（' + s.settings.nightStart + '–' + s.settings.nightEnd + '）：</strong>最大音量已限制为 ' +
          s.settings.talkMaxNight + '%，请尽量降低音量，避免打扰家人。', 'warn', '夜间音量说明') +
          '<span class="small muted"> 夜间音量说明</span></div>' : '') +
        (talkOn ? '' : '<div class="mt-3">' + CH.ui.infoHint(
          '对讲当前已关闭。管理员可在设置页手动开启。', '', '对讲状态说明') +
          '<span class="small muted"> 对讲状态说明</span></div>') +
      '</section>';

    var infoPanel =
      '<section class="card card-pad">' +
        '<h2 style="margin:0;font-size:15px">画面信息</h2>' +
        '<dl class="key-value mt-3">' +
          '<dt>设备</dt><dd>' + u.esc(d.Name) + '</dd>' +
          '<dt>协议</dt><dd>' + u.esc(CH.store.PROTOCOL_LABELS[d.Protocol]) + '</dd>' +
          '<dt>状态</dt><dd>' + (d.Online && d.Enabled ? '在线' : '离线 / 已停用') + '</dd>' +
          '<dt>预览声音</dt><dd>' + (previewAudioEnabled ? '本机播放中' : '本机静音（默认）') + '</dd>' +
          '<dt>码流</dt><dd>' + (s.streamProfile === 'sub' ? '子码流' : '主码流') + '</dd>' +
        '</dl>' +
        '<div class="mt-4">' + CH.ui.infoHint(
          '断网或平台故障时，本地流与本地录像继续工作；云台与对讲会明确标记为不可用，且不重放积压指令。', '', '故障行为说明') +
          '<span class="small muted"> 故障行为说明</span></div>' +
      '</section>';

    return u.pageHead('实时画面', '',
      CH.ui.infoHint('人工查看画面；云台按住才动、松开即停；对讲需按住按钮，松开即结束。', '', '画面操作说明') +
      u.devicePickerHTML()) +
      '<div class="preview-layout"><div>' + player + '<div class="mt-4">' + ptzPanel + '</div></div>' +
      '<div class="stream-panel">' + talkPanel + infoPanel + '</div></div>';
  }

  /* ---------- 对讲（PTT） ---------- */

  /* 只更新对讲控件，不整页重绘，避免按压过程中按钮被替换导致松手事件丢失 */
  function updateTalkUI() {
    var btn = document.getElementById('ptt-button');
    var status = document.querySelector('.ptt-status');
    var talking = !!CH.store.state.talkActiveDeviceId;
    if (btn) {
      btn.classList.toggle('is-talking', talking);
      btn.disabled = !talking && !canTalkNow();
      var label = btn.querySelector('span');
      if (label) label.textContent = talking ? '对讲中…松开结束' : '按住说话（Push to Talk）';
    }
    if (status) {
      status.classList.toggle('is-live', talking);
      status.textContent = talking
        ? '对讲中 · 松开即结束，最长 ' + CH.store.state.settings.talkTimeoutSec + ' 秒'
        : '对讲已结束 · 音频链路已释放';
    }
  }

  function canTalkNow() {
    var s = CH.store.state;
    var d = device();
    return !!(d && d.Capabilities.Talk && d.Online && d.Enabled &&
      s.settings.talkEnabled && !s.settings.safetyStopped && CH.auth.isAdmin());
  }

  function stopTalk(reason) {
    if (!CH.store.state.talkActiveDeviceId) return;
    var id = CH.store.state.talkActiveDeviceId;
    if (talkTimer) { clearTimeout(talkTimer); talkTimer = null; }
    CH.api.talk(id, 'stop').then(function (res) {
      if (!res.ok) {
        CH.ui.toast('结束对讲失败：' + (res.error || '未知错误') + '，请检查后端连接', 'error');
        return;
      }
      CH.store.set({ talkActiveDeviceId: null, lastAction: '对讲已结束' }, 'talk');
      CH.ui.toast((res.demo ? '演示模式：' : '') + '对讲已结束，音频链路已释放' +
        (reason === 'timeout' ? '（超时自动结束）' : ''), 'ok');
      updateTalkUI();
    });
  }

  function startTalk(id) {
    if (CH.store.state.talkActiveDeviceId) return;
    if (!CH.auth.requireAdmin('发起对讲')) return;
    var s = CH.store.state;
    if (s.settings.safetyStopped || !s.settings.talkEnabled) {
      CH.ui.toast('对讲当前已停用，请先在设置中开启', 'warn');
      return;
    }
    if (!talkConfirmed) {
      CH.ui.confirm({
        title: '确认发起对讲？',
        message: '对讲仅在你按住按钮时发声，松开立即结束；不会自动发起。',
        confirmText: '我已了解，继续',
        danger: false,
        icon: 'mic',
        tone: 'warn',
        detail: '确认后请再次按住“按住说话”按钮开始。夜间请降低音量，避免打扰家人。',
        onConfirm: function () {
          talkConfirmed = true;
          CH.ui.toast('已确认对讲提示，请再次按住按钮开始', 'ok');
        }
      });
      return;
    }
    CH.store.set({ talkActiveDeviceId: id, lastAction: '人工发起对讲' }, 'talk');
    CH.api.talk(id, 'start').then(function (res) {
      if (!res.ok) {
        CH.store.set({ talkActiveDeviceId: null }, 'talk');
        CH.ui.toast('对讲发起失败：' + (res.error || '未知错误'), 'error');
        updateTalkUI();
        return;
      }
      CH.ui.toast(res.demo ? '演示模式：对讲按下中，未下发设备' : '对讲已开始，松开结束', 'warn');
      updateTalkUI();
    });
    talkTimer = setTimeout(function () { stopTalk('timeout'); }, s.settings.talkTimeoutSec * 1000);
  }

  /* ---------- 云台（按压式） ---------- */

  function ptzGates() {
    var s = CH.store.state;
    var d = device();
    return {
      allowed: !!(d && d.Capabilities.PTZ && d.Online && d.Enabled &&
        !s.settings.safetyStopped && CH.auth.isAdmin()),
      reason: s.settings.safetyStopped ? '执行器已停用，云台不可用'
        : !CH.auth.isAdmin() ? '需要管理员会话，且仅人工按压时才动作'
        : !d || !d.Capabilities.PTZ ? '当前设备不支持云台'
        : !d.Online || !d.Enabled ? '设备离线或已停用'
        : ''
    };
  }

  function ptzPadButton(key, cls) {
    var d = DIRECTIONS[key];
    return '<button class="pad-button ' + cls + '" type="button" data-dir="' + key + '" ' +
      'aria-label="按住' + d.label + '" title="按住' + d.label + '，松开停止">' + CH.icon(d.icon) + '</button>';
  }

  function ptzSetStatus(text, isAlert) {
    var el = document.getElementById('ptz-status');
    if (!el) return;
    el.innerHTML = '状态：' + CH.ui.esc(text);
    el.style.color = isAlert ? 'var(--danger)' : '';
  }

  function ptzClearHold() {
    if (ptzHoldTimer) { clearTimeout(ptzHoldTimer); ptzHoldTimer = null; }
    document.querySelectorAll('.pad-button.is-pressed').forEach(function (b) { b.classList.remove('is-pressed'); });
    ptzActiveDirection = null;
  }

  function ptzRelease(reason) {
    if (!ptzActiveDirection) return;
    var key = ptzActiveDirection;
    var d = device();
    ptzClearHold();
    ptzCooldownUntil = Date.now() + CH.store.state.settings.ptzCooldownMs;
    CH.store.set({ lastAction: '云台停止：' + DIRECTIONS[key].label }, 'ptz-state');
    CH.api.ptzStop(d.ID).then(function (res) {
      if (!res.ok) {
        CH.ui.toast('停止云台失败：' + (res.error || '未知错误'), 'error');
        ptzSetStatus('停止指令下发失败，请重试', true);
        return;
      }
      ptzSetStatus((res.demo ? '演示模式：' : '') + '已停止 ' + DIRECTIONS[key].label +
        '，冷却 ' + CH.store.state.settings.ptzCooldownMs + ' ms' + (reason === 'limit' ? '（到达单次上限）' : ''), reason === 'limit');
      ptzUpdatePadUI();
    });
  }

  function ptzPress(key) {
    if (ptzActiveDirection) return;
    var g = ptzGates();
    if (!g.allowed) { CH.ui.toast(g.reason, 'warn'); return; }
    if (Date.now() < ptzCooldownUntil) {
      ptzSetStatus('冷却中，请稍候 ' + Math.ceil((ptzCooldownUntil - Date.now()) / 1000) + ' 秒', true);
      return;
    }
    if (!CH.auth.requireAdmin('控制云台')) return;
    var cfg = DIRECTIONS[key];
    var d = device();
    var maxMs = Math.min(CH.store.state.settings.ptzMaxDurationMs, 1000);
    ptzActiveDirection = key;
    var btn = document.querySelector('[data-dir="' + key + '"]');
    if (btn) btn.classList.add('is-pressed');
    CH.store.set({ lastAction: '人工云台动作：' + cfg.label }, 'ptz-state');
    // 仅在此显式按压动作发生时按需开启云台闸门；冷启动/恢复默认后闸门保持关闭，
    // 不自动开启，也不存在任何自动化触发入口。安全停锁存时后端拒绝，不重试。
    CH.api.enableActuatorGates(['ptz']).then(function (gateRes) {
      if (!gateRes.ok) {
        CH.ui.toast('云台启用失败：' + (gateRes.error || '未知错误'), 'error');
        ptzRelease('error');
        return;
      }
      return CH.api.ptz(d.ID, cfg.cmd, maxMs).then(function (res) {
        if (!res.ok) {
          CH.ui.toast('云台动作失败：' + (res.error || '未知错误'), 'error');
          ptzRelease('error');
          return;
        }
        ptzSetStatus((res.demo ? '演示模式：' : '') + '正在 ' + cfg.label + ' · 最长 ' + maxMs + ' ms · 松开即停');
      });
    });
    ptzHoldTimer = setTimeout(function () { ptzRelease('limit'); }, maxMs);
  }

  function ptzUpdatePadUI() {
    var g = ptzGates();
    var cooling = Date.now() < ptzCooldownUntil;
    document.querySelectorAll('.pad-button[data-dir]').forEach(function (btn) {
      btn.disabled = !g.allowed || cooling;
    });
    if (cooling) ptzSetStatus('冷却中 · 请稍候 ' + Math.ceil((ptzCooldownUntil - Date.now()) / 1000) + ' 秒', true);
  }

  function ptzBindPad() {
    document.querySelectorAll('.pad-button[data-dir]').forEach(function (btn) {
      var key = btn.getAttribute('data-dir');
      btn.addEventListener('pointerdown', function (e) {
        e.preventDefault();
        if (btn.setPointerCapture) btn.setPointerCapture(e.pointerId);
        ptzPress(key);
      });
      ['pointerup', 'pointercancel', 'pointerleave', 'lostpointercapture'].forEach(function (evt) {
        btn.addEventListener(evt, function () { ptzRelease(evt); });
      });
      btn.addEventListener('keydown', function (e) {
        if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) { e.preventDefault(); ptzPress(key); }
      });
      btn.addEventListener('keyup', function (e) {
        if (e.key === ' ' || e.key === 'Enter') { e.preventDefault(); ptzRelease('keyup'); }
      });
      btn.addEventListener('blur', function () { ptzRelease('blur'); });
    });
    var stop = document.getElementById('pad-stop');
    if (stop) stop.addEventListener('click', function () {
      ptzRelease('manual');
      ptzSetStatus('已发送停止指令');
    });
  }

  /* ---------- mount ---------- */

  function mount() {
    // 切换设备/码流或重绘本页时，先释放上一路 WebRTC，避免多路连接占用资源。
    if (CH.WebRTCPlayer && typeof CH.WebRTCPlayer.dispose === 'function') CH.WebRTCPlayer.dispose();

    // 挂载实时画面播放器（仅当流可用）。
    var stageEl = document.getElementById('player-stage');
    if (stageEl && CH.WebRTCPlayer && typeof CH.WebRTCPlayer.attach === 'function') {
      var selected = device();
      CH.WebRTCPlayer.attach({
        container: stageEl,
        deviceId: selected ? selected.ID : '',
        onStatus: function (state, detail) {
          // 仅更新状态条文案；不整页重绘，避免播放器被重建。
        }
      });
    }

    // 离开实时画面页时释放播放器连接（全局一次绑定）。
    if (!playerGlobalBound) {
      playerGlobalBound = true;
      global.addEventListener('hashchange', function () {
        var hash = (global.location.hash || '').replace(/^#\/?/, '').split('?')[0];
        if (hash !== 'preview' && CH.WebRTCPlayer && typeof CH.WebRTCPlayer.dispose === 'function') {
          CH.WebRTCPlayer.dispose();
        }
      });
    }

    CH.ui.bindDevicePicker(function () { CH.router.render(); });

    document.querySelectorAll('#stream-switch button').forEach(function (btn) {
      btn.addEventListener('click', function () {
        CH.store.set({ streamProfile: btn.getAttribute('data-profile') }, 'stream');
        CH.router.render();
      });
    });

    // 本地预览静音：只修改当前浏览器 video.muted，不触碰设备或后端音频控制。
    document.querySelectorAll('[data-audio-toggle]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var id = btn.getAttribute('data-audio-toggle');
        var enabled = !CH.WebRTCPlayer.isAudioEnabled(id);
        CH.WebRTCPlayer.setAudioEnabled(id, enabled);
        CH.router.render();
      });
    });

    var ptt = document.getElementById('ptt-button');
    if (ptt) {
      var id = CH.store.state.selectedDeviceId;
      ptt.addEventListener('pointerdown', function (e) {
        e.preventDefault();
        ptt.setPointerCapture && ptt.setPointerCapture(e.pointerId);
        startTalk(id);
      });
      ['pointerup', 'pointercancel', 'pointerleave', 'lostpointercapture'].forEach(function (evt) {
        ptt.addEventListener(evt, function () { stopTalk(evt); });
      });
      ptt.addEventListener('keydown', function (e) {
        if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) { e.preventDefault(); startTalk(id); }
      });
      ptt.addEventListener('keyup', function (e) {
        if (e.key === ' ' || e.key === 'Enter') { e.preventDefault(); stopTalk('keyup'); }
      });
      ptt.addEventListener('blur', function () { stopTalk('blur'); });
    }

    var vol = document.getElementById('talk-volume');
    if (vol) {
      vol.addEventListener('change', function () {
        var value = Math.min(Number(vol.value), CH.store.effectiveMaxVolume());
        CH.api.saveSettings({ talkVolume: value }).then(function (res) {
          if (!res.ok) {
            CH.ui.toast('音量设置失败：' + (res.error || '未知错误'), 'error');
            CH.router.render();
            return;
          }
          CH.store.updateSettings({ talkVolume: value });
          CH.ui.toast((res.localOnly && res.localOnly.length ? '仅本机界面偏好：' : '') +
            '对讲音量设为 ' + value + '%', 'ok');
          CH.router.render();
        });
      });
    }

    // 云台面板绑定
    ptzBindPad();
    ptzUpdatePadUI();
    if (ptzTickTimer) clearInterval(ptzTickTimer);
    ptzTickTimer = setInterval(function () {
      if (CH.router.currentView() !== 'preview') return;
      ptzUpdatePadUI();
    }, 500);

    if (!talkGlobalBound) {
      talkGlobalBound = true;
      window.addEventListener('blur', function () { stopTalk('blur'); });
      document.addEventListener('visibilitychange', function () {
        if (document.hidden) stopTalk('hidden');
      });
      CH.store.subscribe('ptz-stop', function () { stopTalk('safety-stop'); });
    }
    if (!ptzGlobalBound) {
      ptzGlobalBound = true;
      window.addEventListener('blur', function () { ptzRelease('blur'); });
      document.addEventListener('visibilitychange', function () { if (document.hidden) ptzRelease('hidden'); });
      CH.store.subscribe('ptz-stop', function () { ptzRelease('safety-stop'); });
    }
  }

  CH.router.register('preview', { title: '实时画面', render: render, mount: mount });
})(window);
