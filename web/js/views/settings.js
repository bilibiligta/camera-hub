/* 设置：执行器逐项开关、管理员停用入口、对讲/通知限值、录像存储路径、账号入口 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;

  function settingRow(id, title, desc, checked, disabled, badge) {
    return '<div class="setting-row"><div class="setting-text"><strong>' + title + '</strong><p>' + desc + '</p></div>' +
      (badge ? '<span class="badge">' + badge + '</span>' : '') +
      CH.ui.switchHTML(id, '开启', checked, '', disabled) + '</div>';
  }

  function render() {
    var s = CH.store.state;
    var isAdmin = CH.auth.isAdmin();
    var stopped = CH.safety.stopped();
    var night = CH.store.isNight();
    var caps =
      '<section class="card">' +
        '<div class="card-head"><h2>执行器开关</h2>' +
          (isAdmin ? '<span class="badge badge-ok">管理员可修改</span>' : '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
        '</div>' +
        '<div class="settings-group">' +
          settingRow('set-talk', '对讲', '仅支持按住说话，松开结束，超时自动断开；不会因事件自动发起。',
            s.settings.talkEnabled && !stopped, stopped || !isAdmin, stopped ? '已停用' : '') +
          settingRow('set-record', '本地录像', '受保留期与容量上限约束；默认不录音频。',
            s.settings.recordEnabled && !stopped, stopped || !isAdmin, stopped ? '已停用' : '') +
          settingRow('set-algorithm', '算法事件', '仅产生提醒与记录，不驱动任何物理执行器。',
            s.settings.algorithmEnabled, !isAdmin, '') +
          settingRow('set-automation', '通知类自动化联动', '默认关闭。云台与对讲不接受任何自动化触发，此开关不影响该禁令。',
            s.settings.automationEnabled && !stopped, stopped || !isAdmin, '可随时禁用') +
        '</div>' +
        '<div class="card-foot">' +
          '云台已整合进实时画面，按住方向键才动作、松开即停；无独立开关，冷启动默认停用，管理员登录后按需人工操作。' +
        '</div>' +
      '</section>';

    var safety =
      '<section class="card">' +
        '<div class="card-head"><h2>安全与恢复</h2>' +
          (stopped ? '<span class="badge badge-danger badge-dot">当前：执行器已停用</span>' : '<span class="badge badge-ok">控制可用</span>') +
        '</div>' +
        '<div class="card-pad">' +
          (isAdmin ? '<div class="row">' +
            '<button class="button button-danger" type="button" id="settings-stop">' +
              CH.icon('shield') + '停用所有执行器</button>' +
            '<button class="button" type="button" id="settings-restore">' +
              CH.icon('lock') + '恢复安全默认</button>' +
          '</div>' : '<div class="lock-inline">' + CH.icon('lock') + '仅管理员可停用/恢复执行器</div>') +
          '<div class="mt-3">' + CH.ui.infoHint(
            '管理员可随时停用所有执行器；恢复安全默认仅解除停用锁存，云台与对讲仍保持停用、录像不自动开始，需逐项手动启用。', '', '执行器说明') +
            '<span class="small muted"> 执行器说明</span></div>' +
          '<div class="mt-3">' + CH.ui.infoHint(
            '<strong>平台停用不影响摄像头本地可用：</strong>厂商客户端与本地 RTSP 仍可访问，平台不是唯一路径。', 'warn', '本地可用性说明') +
            '<span class="small muted"> 本地可用性说明</span></div>' +
        '</div>' +
      '</section>';

    var storage =
      '<section class="card">' +
        '<div class="card-head"><h2>录像存储位置</h2><span class="sub">本地路径</span></div>' +
        '<div class="card-pad">' +
          '<div class="field"><label for="recording-path">录像根目录（recording_path） ' +
            CH.ui.infoHint('部署层把局域网 NAS 挂载为本地目录后在此填写本地路径；界面不保存 NAS 地址、账号或口令，录像数据不上传云端。默认路径 /data/recordings。修改后即时更新并持久化；每设备独立保留天数与容量上限见录像管理页。', '', '录像路径说明') + '</label>' +
            '<input id="recording-path" type="text" value="' + u.esc(s.settings.recordingPath) + '" placeholder="/data/recordings"' +
            (isAdmin ? '' : ' disabled') + '></div>' +
          (isAdmin ? '<div class="row mt-3"><button class="button button-primary" type="button" id="recording-path-save">' +
            CH.icon('check') + '保存存储路径</button></div>' : '') +
        '</div>' +
      '</section>';

    var limits =
      '<section class="card">' +
        '<div class="card-head"><h2>对讲与通知限值</h2><span class="sub">当前' + (night ? '夜间' : '日间') + '时段</span></div>' +
        '<div class="card-pad">' +
          '<div class="field-inline">' +
            '<div class="field"><label for="set-max-day">日间最大音量（%）</label>' +
              '<input id="set-max-day" type="number" min="10" max="80" value="' + s.settings.talkMaxDay + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
            '<div class="field"><label for="set-max-night">夜间最大音量（%）</label>' +
              '<input id="set-max-night" type="number" min="5" max="60" value="' + s.settings.talkMaxNight + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
            '<div class="field"><label for="set-timeout">对讲超时（秒）</label>' +
              '<input id="set-timeout" type="number" min="5" max="60" value="' + s.settings.talkTimeoutSec + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
          '</div>' +
          '<div class="field-inline mt-3">' +
            '<div class="field"><label for="set-cooldown">通知冷却（分钟）</label>' +
              '<input id="set-cooldown" type="number" min="1" max="60" value="' + s.settings.notifyCooldownMin + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
            '<div class="field"><label for="set-night-start">夜间开始</label>' +
              '<input id="set-night-start" type="time" value="' + s.settings.nightStart + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
            '<div class="field"><label for="set-night-end">夜间结束</label>' +
              '<input id="set-night-end" type="time" value="' + s.settings.nightEnd + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
          '</div>' +
          '<div class="mt-3">' + CH.ui.infoHint('夜间最大音量始终不高于日间上限；每台设备默认静音，需按设备单独取消静音。对讲音频默认不录制。', '', '音量与静音说明') +
            '<span class="small muted"> 音量与静音说明</span></div>' +
        '</div>' +
      '</section>';

    var auth =
      '<section class="card">' +
        '<div class="card-head"><h2>账号与接入</h2><span class="sub">用户名密码登录</span></div>' +
        '<div class="card-pad">' +
          CH.auth.firstRunHTML() +
          '<div class="field mt-3"><label for="api-base">API 基址（相对路径） ' +
            CH.ui.infoHint('留空即使用当前站点的相对路径；禁止填写任何真实地址。', '', 'API 基址说明') + '</label>' +
            '<input id="api-base" type="text" value="' + u.esc(s.settings.apiBase) + '" placeholder="/api/v1"' + (isAdmin ? '' : ' disabled') + '></div>' +
          '<div class="row mt-3">' +
            '<button class="button" type="button" id="auth-open">' + CH.icon('key') + '使用用户名密码登录</button>' +
            '<button class="button" type="button" id="auth-setup">' + CH.icon('shield') + '首次设置管理员账号</button>' +
          '</div>' +
          '<div class="setting-row mt-3" style="padding-left:0;padding-right:0">' +
            '<div class="setting-text"><strong>离线演示模式</strong>' +
              '<p>仅本机预览演示数据，不连接后端；控制指令不会下发设备。可通过 URL 参数 ?demo=1 临时开启。</p></div>' +
            CH.ui.switchHTML('demo-mode', '启用', CH.api.isDemo(), '', false) +
          '</div>' +
          '<div class="mt-3">' + CH.ui.infoHint(
            '角色分离：管理员可操作执行器与设置；仅查看 / 仅事件不可写。' +
            '账号由后端校验，会话标识仅保存在本机浏览器 localStorage，不上传云端。' +
            '音量、通知冷却、夜间时段等界面偏好仅保存在本机。', '', '账号与角色说明') +
            '<span class="small muted"> 账号与角色说明</span></div>' +
        '</div>' +
      '</section>';

    return u.pageHead('设置', '执行器开关、限值与存储位置；后端支持的设置会写入核心。') +
      '<div class="stack" style="max-width:920px">' + safety + caps + storage + limits + auth +
      '<div class="card card-foot">当前会话：' + CH.auth.roleLabel(CH.auth.state.role) +
      ' · ' + (CH.api.isDemo() ? '演示模式（未连接后端）' : CH.store.state.backendError ? '后端连接失败' : '已连接后端') +
      '</div></div>';
  }

  function saveSetting(key, value, message) {
    if (!CH.auth.requireAdmin('修改设置')) { CH.router.render(); return; }

    function apply() {
      CH.api.saveSettings(ch.keyValue(key, value)).then(function (res) {
        if (!res.ok) {
          CH.ui.toast('设置保存失败：' + (res.error || '未知错误'), 'error');
          CH.router.render();
          return;
        }
        var patch = ch.keyValue(key, value);
        CH.store.updateSettings(patch);
        if (key === 'talkMaxDay' || key === 'talkMaxNight') {
          if (CH.store.state.settings.talkMaxNight > CH.store.state.settings.talkMaxDay) {
            CH.store.updateSettings({ talkMaxNight: CH.store.state.settings.talkMaxDay });
          }
        }
        CH.ui.toast((res.localOnly && res.localOnly.length ? '仅本机界面偏好：' : '') + message, 'ok');
        CH.router.render();
      });
    }

    // 对讲开启需二次确认；实际发声仍必须人工按压 PTT
    if (key === 'talkEnabled' && value === true) {
      CH.ui.confirm({
        title: '确认开启对讲？',
        message: '开启后仍需管理员按住“按住说话”按钮才会发声，松开即结束。',
        confirmText: '确认开启',
        danger: false,
        icon: 'mic',
        tone: 'warn',
        detail: '系统不会因事件或自动化发起对讲；夜间请降低音量，设备默认静音需按设备单独取消。',
        onConfirm: function () { apply(); }
      });
      return;
    }
    apply();
  }

  function mount() {
    var switchMap = {
      'set-talk': ['talkEnabled', '对讲'],
      'set-record': ['recordEnabled', '本地录像'],
      'set-algorithm': ['algorithmEnabled', '算法事件'],
      'set-automation': ['automationEnabled', '通知类自动化联动']
    };
    Object.keys(switchMap).forEach(function (id) {
      var el = document.getElementById(id);
      if (!el) return;
      el.addEventListener('change', function () {
        saveSetting(switchMap[id][0], el.checked, switchMap[id][1] + (el.checked ? '已开启' : '已关闭'));
      });
    });

    var numMap = {
      'set-max-day': ['talkMaxDay', '日间最大音量'],
      'set-max-night': ['talkMaxNight', '夜间最大音量'],
      'set-timeout': ['talkTimeoutSec', '对讲超时'],
      'set-cooldown': ['notifyCooldownMin', '通知冷却'],
      'set-night-start': ['nightStart', '夜间开始时间'],
      'set-night-end': ['nightEnd', '夜间结束时间']
    };
    Object.keys(numMap).forEach(function (id) {
      var el = document.getElementById(id);
      if (!el) return;
      el.addEventListener('change', function () { saveSetting(numMap[id][0], el.value, numMap[id][1] + '已更新'); });
    });

    var base = document.getElementById('api-base');
    if (base) base.addEventListener('change', function () {
      var value = base.value.trim();
      if (/^https?:\/\//i.test(value)) {
        CH.ui.toast('禁止填写绝对地址，请使用相对路径', 'error');
        base.value = CH.store.state.settings.apiBase;
        return;
      }
      saveSetting('apiBase', value, 'API 基址已更新');
      CH.api.setBase(value);
    });

    var recordingPathBtn = document.getElementById('recording-path-save');
    if (recordingPathBtn) recordingPathBtn.addEventListener('click', function () {
      var value = (document.getElementById('recording-path').value || '').trim();
      if (!value) { CH.ui.toast('请填写录像根目录', 'error'); return; }
      if (!/^\//.test(value)) { CH.ui.toast('录像路径需为以 / 开头的本地绝对路径', 'error'); return; }
      saveSetting('recordingPath', value, '录像存储路径已保存');
    });

    var demo = document.getElementById('demo-mode');
    if (demo) demo.addEventListener('change', function () {
      CH.api.setDemo(demo.checked);
      CH.store.set({ demoMode: demo.checked, backendError: null }, 'change');
      CH.ui.toast(demo.checked
        ? '已开启离线演示模式：仅本机预览，控制不会下发设备'
        : '已关闭离线演示模式：下次加载将连接真实后端', demo.checked ? 'warn' : 'ok');
      CH.router.render();
    });

    var stopBtn = document.getElementById('settings-stop');
    if (stopBtn) stopBtn.addEventListener('click', CH.safety.stop);
    var restoreBtn = document.getElementById('settings-restore');
    if (restoreBtn) restoreBtn.addEventListener('click', CH.safety.restore);
    document.getElementById('auth-open').addEventListener('click', function () { CH.auth.openModal('login'); });
    document.getElementById('auth-setup').addEventListener('click', function () { CH.auth.openModal('setup'); });
  }

  var ch = {
    keyValue: function (key, value) {
      var obj = {};
      obj[key] = value;
      return obj;
    }
  };

  CH.router.register('settings', { title: '设置', render: render, mount: mount });
})(window);
