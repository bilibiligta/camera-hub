/* 云台控制：仅人工按压，松开即停；单次动作有时长上限与冷却 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var activeDirection = null;
  var holdTimer = null;
  var cooldownUntil = 0;
  var tickTimer = null;
  var globalBound = false;

  var DIRECTIONS = {
    up: { cmd: 'up', label: '向上', icon: 'up' },
    down: { cmd: 'down', label: '向下', icon: 'down' },
    left: { cmd: 'left', label: '向左', icon: 'left' },
    right: { cmd: 'right', label: '向右', icon: 'right' },
    zoomIn: { cmd: 'zoom_in', label: '拉近', icon: 'plus' },
    zoomOut: { cmd: 'zoom_out', label: '拉远', icon: 'minus' }
  };

  function device() { return CH.store.selectedDevice(); }
  function gates() {
    var s = CH.store.state;
    var d = device();
    return {
      allowed: !!(d && d.Capabilities.PTZ && d.Online && d.Enabled &&
        s.settings.ptzEnabled && !s.settings.safetyStopped && CH.auth.isAdmin()),
      reason: s.settings.safetyStopped ? '一键安全停已生效，云台不可用'
        : !s.settings.ptzEnabled ? '云台默认关闭，需管理员在设置中开启'
        : !CH.auth.isAdmin() ? '需要管理员会话'
        : !d || !d.Capabilities.PTZ ? '当前设备不支持云台'
        : !d.Online || !d.Enabled ? '设备离线或已停用'
        : ''
    };
  }

  function padButton(key, cls) {
    var d = DIRECTIONS[key];
    return '<button class="pad-button ' + cls + '" type="button" data-dir="' + key + '" ' +
      'aria-label="按住' + d.label + '" title="按住' + d.label + '，松开停止">' + CH.icon(d.icon) + '</button>';
  }

  function render() {
    var s = CH.store.state;
    var u = CH.ui;
    var d = device();
    var g = gates();

    if (!d) return u.pageHead('云台控制', '暂无设备') + u.emptyState('暂无设备', '请先在设备页添加设备');

    var lockPanel =
      '<section class="card card-pad">' +
        '<div class="ptz-lock' + (s.settings.safetyStopped || !s.settings.ptzEnabled ? ' is-locked' : '') + '">' +
          '<div><strong>' + (s.settings.safetyStopped ? '安全停已生效' : s.settings.ptzEnabled ? '云台已启用' : '云台默认关闭') + '</strong>' +
          '<p>' + (g.reason || '仅人工按压时动作，松开立即停止') + '</p></div>' +
          CH.ui.switchHTML('ptz-toggle', '启用云台', s.settings.ptzEnabled && !s.settings.safetyStopped,
            '管理员操作 · 重启后默认关闭', s.settings.safetyStopped || !CH.auth.isAdmin()) +
        '</div>' +
        '<div class="mt-3">' + u.noteBox(
          '本界面<strong>不提供</strong>任何自动化、定时任务或事件联动云台的入口。算法事件只会提醒，由人确认后手动操作。',
          'warn', 'shield') + '</div>' +
      '</section>';

    var stage =
      '<section class="card">' +
        '<div class="card-head"><h2>方向控制（按压式）</h2><span class="sub">松开即停</span></div>' +
        '<div class="ptz-stage">' +
          '<div class="ptz-controls">' +
            '<div class="pad">' +
              padButton('up', 'pad-up') + padButton('left', 'pad-left') +
              '<button class="pad-button pad-center is-stop" type="button" id="pad-stop" aria-label="立即停止云台">停止</button>' +
              padButton('right', 'pad-right') + padButton('down', 'pad-down') +
            '</div>' +
            '<div class="zoom-stack">' +
              '<div class="zoom-label">变倍</div>' + padButton('zoomIn', '') + padButton('zoomOut', '') +
            '</div>' +
          '</div>' +
        '</div>' +
        '<div class="card-foot" id="ptz-status" role="status">状态：' + (g.reason || '待命 · 未执行任何动作') + '</div>' +
      '</section>';

    var limits =
      '<section class="card card-pad">' +
        '<h2 style="margin:0;font-size:15px">安全限制</h2>' +
        '<div class="mt-3">' +
          '<div class="range-row"><span class="small strong nowrap">单次动作上限</span>' +
            '<input id="ptz-max" type="range" min="200" max="1000" step="100" value="' + s.settings.ptzMaxDurationMs + '"' +
              (CH.auth.isAdmin() ? '' : ' disabled') + '>' +
            '<span class="range-value">' + s.settings.ptzMaxDurationMs + ' ms</span></div>' +
          '<p class="field-hint mt-2">最长 1000 ms（≤ 2 秒规范要求）。到达上限后自动停止，并有 ' +
            s.settings.ptzCooldownMs + ' ms 冷却间隔。</p>' +
        '</div>' +
        '<div class="mt-4">' + u.noteBox(
          '控制锁：同一时间只允许一个控制源；冲突指令由后端拒绝并记录。云台遵循设备自身物理限位，' +
          '状态时请查看设备回读。', 'info') + '</div>' +
        '<div class="mt-3">' + u.noteBox(
          '夜间静默时段不提供任何自动转动。异常时请直接使用右上角「一键安全停」。', 'warn') + '</div>' +
      '</section>';

    return u.pageHead('云台控制', '按住方向键转动，松开立即停止；不会自动转动。', u.devicePickerHTML()) +
      '<div class="ptz-layout"><div>' + lockPanel + stage + '</div><div class="ptz-side">' + limits + '</div></div>';
  }

  function setStatus(text, isAlert) {
    var el = document.getElementById('ptz-status');
    if (!el) return;
    el.innerHTML = '状态：' + CH.ui.esc(text);
    el.style.color = isAlert ? 'var(--danger)' : '';
  }

  function clearHold() {
    if (holdTimer) { clearTimeout(holdTimer); holdTimer = null; }
    document.querySelectorAll('.pad-button.is-pressed').forEach(function (b) { b.classList.remove('is-pressed'); });
    activeDirection = null;
  }

  function release(reason) {
    if (!activeDirection) return;
    var key = activeDirection;
    var d = device();
    clearHold();
    cooldownUntil = Date.now() + CH.store.state.settings.ptzCooldownMs;
    CH.store.set({ lastAction: '云台停止：' + DIRECTIONS[key].label }, 'ptz-state');
    CH.api.ptzStop(d.ID).then(function (res) {
      if (!res.ok) {
        CH.ui.toast('停止云台失败：' + (res.error || '未知错误'), 'error');
        setStatus('停止指令下发失败，请重试', true);
        return;
      }
      setStatus((res.demo ? '演示模式：' : '') + '已停止 ' + DIRECTIONS[key].label +
        '，冷却 ' + CH.store.state.settings.ptzCooldownMs + ' ms' + (reason === 'limit' ? '（到达单次上限）' : ''), reason === 'limit');
      updatePadUI();
    });
  }

  function press(key) {
    if (activeDirection) return;
    var g = gates();
    if (!g.allowed) { CH.ui.toast(g.reason, 'warn'); return; }
    if (Date.now() < cooldownUntil) {
      setStatus('冷却中，请稍候 ' + Math.ceil((cooldownUntil - Date.now()) / 1000) + ' 秒', true);
      return;
    }
    if (!CH.auth.requireAdmin('控制云台')) return;
    var cfg = DIRECTIONS[key];
    var d = device();
    var maxMs = Math.min(CH.store.state.settings.ptzMaxDurationMs, 1000);
    activeDirection = key;
    var btn = document.querySelector('[data-dir="' + key + '"]');
    if (btn) btn.classList.add('is-pressed');
    CH.store.set({ lastAction: '人工云台动作：' + cfg.label }, 'ptz-state');
    CH.api.ptz(d.ID, cfg.cmd, maxMs).then(function (res) {
      if (!res.ok) {
        CH.ui.toast('云台动作失败：' + (res.error || '未知错误'), 'error');
        release('error');
        return;
      }
      setStatus((res.demo ? '演示模式：' : '') + '正在 ' + cfg.label + ' · 最长 ' + maxMs + ' ms · 松开即停');
    });
    holdTimer = setTimeout(function () { release('limit'); }, maxMs);
  }

  function updatePadUI() {
    var g = gates();
    var cooling = Date.now() < cooldownUntil;
    document.querySelectorAll('.pad-button[data-dir]').forEach(function (btn) {
      btn.disabled = !g.allowed || cooling;
    });
    if (cooling) setStatus('冷却中 · 请稍候 ' + Math.ceil((cooldownUntil - Date.now()) / 1000) + ' 秒', true);
  }

  function bindPad() {
    document.querySelectorAll('.pad-button[data-dir]').forEach(function (btn) {
      var key = btn.getAttribute('data-dir');
      btn.addEventListener('pointerdown', function (e) {
        e.preventDefault();
        if (btn.setPointerCapture) btn.setPointerCapture(e.pointerId);
        press(key);
      });
      ['pointerup', 'pointercancel', 'pointerleave', 'lostpointercapture'].forEach(function (evt) {
        btn.addEventListener(evt, function () { release(evt); });
      });
      btn.addEventListener('keydown', function (e) {
        if ((e.key === ' ' || e.key === 'Enter') && !e.repeat) { e.preventDefault(); press(key); }
      });
      btn.addEventListener('keyup', function (e) {
        if (e.key === ' ' || e.key === 'Enter') { e.preventDefault(); release('keyup'); }
      });
      btn.addEventListener('blur', function () { release('blur'); });
    });

    var stop = document.getElementById('pad-stop');
    if (stop) stop.addEventListener('click', function () {
      release('manual');
      setStatus('已发送停止指令');
    });

    var toggle = document.getElementById('ptz-toggle');
    if (toggle) toggle.addEventListener('change', function () {
      var next = toggle.checked;
      if (!CH.auth.requireAdmin('启用云台')) { toggle.checked = false; return; }
      CH.api.saveSettings({ ptzEnabled: next }).then(function (res) {
        if (!res.ok) {
          CH.ui.toast('云台开关保存失败：' + (res.error || '未知错误'), 'error');
          CH.router.render();
          return;
        }
        CH.store.updateSettings({ ptzEnabled: next });
        CH.ui.toast((res.demo ? '演示模式：' : '') + (next ? '云台已启用，仍需人工按压才动作' : '云台已停用'), next ? 'ok' : 'warn');
        CH.router.render();
      });
    });

    var max = document.getElementById('ptz-max');
    if (max) max.addEventListener('change', function () {
      var value = Math.min(Number(max.value), 1000);
      if (!CH.auth.requireAdmin('修改安全限制')) return;
      CH.api.saveSettings({ ptzMaxDurationMs: value }).then(function (res) {
        if (!res.ok) {
          CH.ui.toast('安全限制保存失败：' + (res.error || '未知错误'), 'error');
          CH.router.render();
          return;
        }
        CH.store.updateSettings({ ptzMaxDurationMs: value });
        CH.ui.toast((res.localOnly && res.localOnly.length ? '仅本机界面偏好：' : '') +
          '单次动作上限设为 ' + value + ' ms', 'ok');
        CH.router.render();
      });
    });
  }

  function mount() {
    CH.ui.bindDevicePicker(function () { CH.router.render(); });
    bindPad();
    updatePadUI();
    if (tickTimer) clearInterval(tickTimer);
    tickTimer = setInterval(function () {
      if (CH.router.currentView() !== 'ptz') return;
      updatePadUI();
    }, 500);
    if (!globalBound) {
      globalBound = true;
      window.addEventListener('blur', function () { release('blur'); });
      document.addEventListener('visibilitychange', function () { if (document.hidden) release('hidden'); });
      CH.store.subscribe('ptz-stop', function () { release('safety-stop'); });
    }
  }

  CH.router.register('ptz', { title: '云台控制', render: render, mount: mount });
})(window);
