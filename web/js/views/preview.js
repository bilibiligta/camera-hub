/* 实时预览：WebRTC 占位播放器 + 主/子码流 + 人工按压对讲（PTT） */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var talkTimer = null;
  var globalBound = false;
  var talkConfirmed = false;

  function render() {
    var s = CH.store.state;
    var d = CH.store.selectedDevice();
    var u = CH.ui;
    if (!d) return u.pageHead('实时画面', '暂无设备') + u.emptyState('暂无设备', '请先在设备页添加设备');

    var stopped = CH.safety.stopped();
    var night = CH.store.isNight();
    var maxVol = CH.store.effectiveMaxVolume();
    var talkOn = s.settings.talkEnabled && !stopped;
    var muted = s.settings.muted;
    var canTalk = d.Capabilities.Talk && d.Online && d.Enabled && talkOn && !muted && !stopped;
    var talking = s.talkActiveDeviceId === d.ID;
    var streamURL = s.streamProfile === 'sub' ? d.SubStreamURL : d.StreamURL;

    var player =
      '<section class="card" style="overflow:hidden">' +
        '<div class="player-shell">' +
          '<div class="player-placeholder">' + CH.icon('camera') +
            '<strong>WebRTC 播放器占位</strong>' +
            '<p>对接 go2rtc 的 WebRTC 播放组件在此挂载。未连接后端或 go2rtc 时显示占位画面，不会向外部服务器发起请求。</p>' +
            '<code class="mono" style="color:#b7bcbd">' + u.esc(streamURL) + '</code>' +
          '</div>' +
          '<div class="player-hud">' +
            '<span class="badge">' + u.esc(d.Name) + '</span>' +
            '<span class="badge">' + (s.streamProfile === 'sub' ? '子码流' : '主码流') + '</span>' +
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

    var talkPanel =
      '<section class="card card-pad">' +
        '<div class="row-between"><h2 style="margin:0;font-size:15px">对讲（人工按压）</h2>' +
          (talkOn ? '<span class="badge badge-ok">' + (muted ? '已静音' : '待命') + '</span>' : '<span class="badge badge-warn">对讲已关闭</span>') +
        '</div>' +
        '<p class="muted small" style="margin:8px 0 0">按住说话、松开结束；系统不会自动发起对讲，也不会因事件自动发声。</p>' +
        '<button class="ptt-button mt-3" id="ptt-button" type="button" ' + (canTalk || talking ? '' : 'disabled') + '>' +
          CH.icon('mic') + '<span>' + (talking ? '对讲中…松开结束' : '按住说话（Push to Talk）') + '</span>' +
        '</button>' +
        '<div class="ptt-status' + (talking ? ' is-live' : '') + ' mt-3">' +
          (talking ? '对讲中 · 松开即结束，最长 ' + s.settings.talkTimeoutSec + ' 秒' : '对讲已结束 · 音频链路已释放') +
        '</div>' +
        '<div class="volume-row mt-4">' +
          '<div class="row-between"><label class="small strong" for="talk-volume">对讲音量</label>' +
          '<span class="mono">' + s.settings.talkVolume + '% / 上限 ' + maxVol + '%</span></div>' +
          '<input id="talk-volume" type="range" min="0" max="' + maxVol + '" value="' + Math.min(s.settings.talkVolume, maxVol) + '"' +
            (CH.auth.isAdmin() ? '' : ' disabled') + '>' +
          '<span class="field-hint">默认静音；音量有上限，夜间自动收紧上限。对讲音频默认不录制。</span>' +
        '</div>' +
        (night ? '<div class="mt-4">' + u.noteBox(
          '<strong>夜间时段（' + s.settings.nightStart + '–' + s.settings.nightEnd + '）：</strong>最大音量已限制为 ' +
          s.settings.talkMaxNight + '%，请尽量降低音量，避免打扰家人。', 'warn') + '</div>' : '') +
        (muted ? '<div class="mt-3">' + u.noteBox('当前为<strong>一键静音</strong>状态；需先解除静音才能对讲。', 'warn', 'volumeOff') + '</div>' : '') +
        (talkOn ? '' : '<div class="mt-3">' + u.noteBox(
          '对讲默认关闭。管理员可在 <a href="#/settings" style="color:inherit;font-weight:700">设置页</a> 手动开启。', 'info') + '</div>') +
      '</section>';

    var infoPanel =
      '<section class="card card-pad">' +
        '<h2 style="margin:0;font-size:15px">画面信息</h2>' +
        '<dl class="key-value mt-3">' +
          '<dt>设备</dt><dd>' + u.esc(d.Name) + '</dd>' +
          '<dt>协议</dt><dd>' + u.esc(CH.store.PROTOCOL_LABELS[d.Protocol]) + '</dd>' +
          '<dt>状态</dt><dd>' + (d.Online && d.Enabled ? '在线' : '离线 / 已停用') + '</dd>' +
          '<dt>声音</dt><dd>' + (d.AudioEnabled ? '已开启' : '已关闭') + '</dd>' +
          '<dt>码流</dt><dd>' + (s.streamProfile === 'sub' ? '子码流' : '主码流') + '</dd>' +
        '</dl>' +
        '<div class="mt-4">' + u.noteBox(
          '断网或平台故障时，本地流与本地录像继续工作；云台与对讲会明确标记为不可用，且不重放积压指令。', 'info') + '</div>' +
      '</section>';

    return u.pageHead('实时画面', '人工查看画面；对讲需按住按钮，松开即结束。',
      u.devicePickerHTML()) +
      '<div class="preview-layout"><div>' + player + '</div>' +
      '<div class="stream-panel">' + talkPanel + infoPanel + '</div></div>';
  }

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
    var d = CH.store.selectedDevice();
    return !!(d && d.Capabilities.Talk && d.Online && d.Enabled &&
      s.settings.talkEnabled && !s.settings.safetyStopped && !s.settings.muted && CH.auth.isAdmin());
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
    if (s.settings.muted) {
      CH.ui.toast('当前为静音状态，请先解除静音', 'warn');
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

  function mount() {
    CH.ui.bindDevicePicker(function () { CH.router.render(); });

    document.querySelectorAll('#stream-switch button').forEach(function (btn) {
      btn.addEventListener('click', function () {
        CH.store.set({ streamProfile: btn.getAttribute('data-profile') }, 'stream');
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

    if (!globalBound) {
      globalBound = true;
      window.addEventListener('blur', function () { stopTalk('blur'); });
      document.addEventListener('visibilitychange', function () {
        if (document.hidden) stopTalk('hidden');
      });
      CH.store.subscribe('ptz-stop', function () { stopTalk('safety-stop'); });
    }
  }

  CH.router.register('preview', { title: '实时画面', render: render, mount: mount });
})(window);
