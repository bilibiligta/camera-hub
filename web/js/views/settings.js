/* 设置：执行器逐项开关、管理员停用入口、对讲设置 · 当前浏览器、录像存储路径、账号入口 */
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
          settingRow('set-record', '本地录像', '按设备的保留期和容量上限清理分片，默认不录制音频。',
            s.settings.recordEnabled && !stopped, stopped || !isAdmin, stopped ? '已停用' : '') +
          settingRow('set-automation', '自动化与定时录像', '开启后可运行<a href="#/baby">本地分析</a>、设备告警订阅与提醒。定时和事件录像还需打开本地录像。',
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
            '管理员可随时停用所有执行器；恢复安全默认仅解除停用锁存，可按住说话，录像和自动化仍关闭。', '', '执行器说明') +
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
            CH.ui.infoHint('填写录像服务器上的本地绝对路径。NAS 请先挂载为本地目录。修改后新录像将写入新目录，旧文件不会自动迁移。', '', '录像路径说明') + '</label>' +
            '<input id="recording-path" type="text" value="' + u.esc(s.settings.recordingPath) + '" placeholder="/data/recordings"' +
            (isAdmin ? '' : ' disabled') + '></div>' +
          (isAdmin ? '<div class="row mt-3"><button class="button button-primary" type="button" id="recording-path-save">' +
            CH.icon('check') + '保存存储路径</button></div>' : '') +
        '</div>' +
      '</section>';

    var limits =
      '<section class="card">' +
        '<div class="card-head"><h2>对讲设置 · 当前浏览器</h2><span class="sub" id="talk-period">当前' + (night ? '夜间' : '日间') + '时段</span></div>' +
        '<div class="card-pad">' +
          '<div class="field-inline">' +
            '<div class="field"><label for="set-max-day">日间最大音量（%）</label>' +
              '<input id="set-max-day" type="number" min="10" max="80" value="' + s.settings.talkMaxDay + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
            '<div class="field"><label for="set-max-night">夜间最大音量（%）</label>' +
              '<input id="set-max-night" type="number" min="5" max="60" value="' + s.settings.talkMaxNight + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
            '<div class="field"><label for="set-timeout">超时秒数（0 不限）</label>' +
              '<input id="set-timeout" type="number" min="0" max="3600" value="' + s.settings.talkTimeoutSec + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
          '</div>' +
          '<div class="field-inline mt-3">' +
            '<div class="field"><label for="set-night-start">夜间开始</label>' +
              '<input id="set-night-start" type="time" value="' + s.settings.nightStart + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
            '<div class="field"><label for="set-night-end">夜间结束</label>' +
              '<input id="set-night-end" type="time" value="' + s.settings.nightEnd + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
          '</div>' +
          (isAdmin ? '<button class="button button-primary mt-3" id="save-talk-limits" type="button">保存对讲设置</button> <span role="status" id="limits-result"></span>' : '') +
        '</div>' +
      '</section>';

    var grants = isAdmin ? '<section class="card"><div class="card-head"><h2>Home Assistant 接入</h2></div><div class="card-pad">' +
      '<form id="ha-issue"><label class="field">HA 主机来源 IP<input name="host" required placeholder="填写 HA 访问 NAS 时的来源地址"></label>' +
      '<label class="field">设备 ID（英文逗号分隔）<input name="devices" required></label><p>基础权限包含实时画面。按需勾选额外权限。</p>' +
      [['ptz','云台'],['talk','对讲'],['alarm','事件'],['record','录像回放'],['record_control','控制录像'],['analysis_control','暂停或恢复本地分析']].map(function(v){
        return '<label class="check-inline"><input type="checkbox" name="grant" value="' + v[0] + '"> ' + v[1] + '</label> ';
      }).join('') + '<div class="row mt-3"><button class="button" type="submit">创建接入令牌</button><button type="button" id="ha-list" class="button">管理令牌</button></div></form>' +
      '<div id="ha-grants"></div></div></section>' : '';
    var auth =
      '<section class="card">' +
        '<div class="card-head"><h2>账号与接入</h2><span class="sub">用户名密码登录</span></div>' +
        '<div class="card-pad">' +
          CH.auth.firstRunHTML() +
          '<div class="row mt-3">' +
            '<button class="button" type="button" id="auth-open">' + CH.icon('key') + '使用用户名密码登录</button>' +
            (CH.auth.state.firstRun ? '<button class="button" type="button" id="auth-setup">' + CH.icon('shield') + '首次设置管理员账号</button>' : '') +
          '</div>' +
          '<div class="setting-row mt-3" style="padding-left:0;padding-right:0">' +
            '<div class="setting-text"><strong>离线演示模式</strong>' +
              '<p>切换后将重新加载页面。演示模式展示示例数据，不向设备发送控制指令。</p></div>' +
            CH.ui.switchHTML('demo-mode', '启用', CH.api.isDemo(), '', false) +
          '</div>' +
          '<div class="mt-3">' + CH.ui.infoHint(
            '角色分离：管理员可操作执行器与设置；仅查看 / 仅事件不可写。' +
            '账号由后端校验，退出登录后清除本机会话。', '', '账号与角色说明') +
            '<span class="small muted"> 账号与角色说明</span></div>' +
        '</div>' +
      '</section>';

    var diagnostics = isAdmin ?
      '<section class="card" id="diagnostics-card">' +
        '<div class="card-head"><h2>运行日志</h2><div class="row"><button class="button" type="button" id="diagnostics-refresh">刷新</button><button class="button" type="button" id="diagnostics-clear">清空</button></div></div>' +
        '<div class="card-pad"><p class="small muted">仅保留最近 300 条本机诊断摘要，不记录账号、密码、地址、SDP 或音频内容。</p>' +
        '<div id="diagnostics-list" class="diagnostics-list"><span class="muted">正在加载…</span></div></div>' +
      '</section>' : '';

    return u.pageHead('设置', '管理执行器、录像存储位置与本机对讲限值。') +
      '<div class="stack" style="max-width:920px">' + safety + caps + (isAdmin ? '<section class="card"><div class="card-head"><h2>GB28181 服务器</h2><button class="button" id="gb-load">查看配置</button></div><div id="gb-panel"></div></section>' : '') + storage + limits + diagnostics + grants + auth +
      '<div class="card card-foot">当前会话：' + CH.auth.roleLabel(CH.auth.state.role) +
      ' · ' + (CH.api.isDemo() ? '演示模式（未连接后端）' : s.backendError ? '后端连接失败' : CH.auth.state.unlocked ? '已登录' : '尚未登录') +
      '</div></div>';
  }

  async function saveSwitch(el, key, enabled, label) {
    var token = CH.api.getToken();
    if (el.disabled || CH.safety.stopped() || !CH.auth.requireAdmin('修改设置')) return;
    el.disabled = true;
    var patch = {};
    patch[key] = enabled;
    try {
      var res = await CH.api.saveSettings(patch);
      if (token !== CH.api.getToken() || CH.safety.stopped()) return;
      if (!res.ok) throw new Error();
      CH.store.updateSettings(patch);
      el.checked = enabled;
      u.toast((res.demo ? '演示模式下' : '') + label + (enabled ? '已开启' : '已关闭'), 'ok');
    } catch (_) {
      if (token === CH.api.getToken()) u.toast(label + '保存失败，请检查连接和管理员权限', 'error');
    } finally {
      el.disabled = !CH.auth.isAdmin() || CH.safety.stopped();
    }
  }

  function bindSwitch(id, key, label) {
    var el = document.getElementById(id);
    el.addEventListener('change', function () {
      var enabled = el.checked;
      // 取消确认或保存失败时，开关仍反映已生效的值。
      el.checked = CH.store.state.settings[key] && !CH.safety.stopped();
      if (el.disabled || !CH.auth.requireAdmin('修改设置')) return;
      return saveSwitch(el, key, enabled, label);
    });
  }

  function saveLimits() {
    if (!CH.auth.requireAdmin('保存对讲设置')) return;
    const result = document.getElementById('limits-result');
    result.textContent = '';
    const patch = {};
    for (const [id,key] of Object.entries({'max-day':'talkMaxDay','max-night':'talkMaxNight',timeout:'talkTimeoutSec','night-start':'nightStart','night-end':'nightEnd'})) {
      const field = document.getElementById('set-' + id);
      field.required = true;
      if (!field.reportValidity()) return;
      patch[key] = field.type === 'number' ? Number(field.value) : field.value;
    }
    if (patch.talkMaxNight > patch.talkMaxDay) {
      result.textContent = '夜间音量不能超过日间音量';
      return;
    }
    try {
      CH.store.saveTalkLimits(patch);
      result.textContent = '已保存到当前浏览器';
      document.getElementById('talk-period').textContent = CH.store.isNight() ? '当前夜间时段' : '当前日间时段';
    } catch (_) { result.textContent = '保存失败，请检查浏览器存储权限'; }
  }

  async function savePath() {
    if (!CH.auth.requireAdmin('修改录像存储位置')) return;
    var button = document.getElementById('recording-path-save');
    var field = document.getElementById('recording-path');
    var value = field.value.trim();
    if (button.disabled) return;
    if (!/^(?:\/(?![\\/])|[a-zA-Z]:[\\/])/.test(value)) {
      u.toast('请填写录像服务器上的本地绝对路径', 'error');
      return;
    }
    var token = CH.api.getToken();
    button.disabled = field.disabled = true;
    try {
      var res = await CH.api.saveSettings({recordingPath: value});
      if (token !== CH.api.getToken()) return;
      if (!res.ok) throw new Error();
      var result = Array.isArray(res.data) ? res.data[0] : res.data;
      var saved = result && result.recording_path || value;
      var changed = CH.store.state.settings.recordingPath !== saved;
      field.value = saved;
      CH.store.updateSettings({recordingPath: saved});
      u.toast(res.demo ? '演示模式下已更新目录' : '录像存储路径已保存', 'ok');
      if (changed && !res.demo) {
        // 相同文件名在新目录可指向不同分片，切换路径时立即丢弃旧目录的列表。
        CH.store.set({storage: {available: false, loading: true}, recordings: [], recordPolicies: []}, 'storage');
        var refreshed = await CH.refreshRecordData();
        if (!refreshed && token === CH.api.getToken() && CH.store.state.settings.recordingPath === saved) {
          u.toast('未能完整读取新目录，请在录像管理页刷新', 'warn');
        }
      }
    } catch (_) {
      if (token === CH.api.getToken()) u.toast('保存录像目录失败，请检查路径、权限和连接', 'error');
    } finally {
      button.disabled = field.disabled = !CH.auth.isAdmin();
    }
  }

  function gbPanel(data, panel) {
    var f = data.form;
    function field(key, title) {
      return '<label class="field mt-3">' + title + '<input name="' + key + '" required value="' + CH.ui.esc(String(f[key])) + '"></label>';
    }
    panel.innerHTML = '<form class="settings-group"><p role="status">' + (data.running ? '运行中' : '未运行') +
      (data.override ? ' · 网页配置优先' : ' · 使用部署配置') + (data.pending ? ' · 重启 Camera Hub 后生效' : '') + '</p>' +
      '<p>注册密钥' + (data.has_key ? '已设置' : '未设置，请先在加载项或 Compose 环境中设置独立密码') + '。密钥不在网页保存或回显。</p>' +
      '<label><input type="checkbox" name="Enabled"' + (f.Enabled ? ' checked' : '') + '> 启用国标服务器</label>' +
      field('ServerID','SIP 服务器编号（20 位）') + field('Realm','认证域（10 位）') + field('Port','SIP 端口') +
      field('PortRange','RTP 端口范围，如 30000-30050') + '<label class="field mt-3">媒体传输<select name="MediaTransport">' +
      ['udp','tcp-passive','tcp-active'].map(function (v) { return '<option' + (v === f.MediaTransport ? ' selected' : '') + '>' + v + '</option>'; }).join('') +
      '</select></label><label><input type="checkbox" name="AutoPlayOnRegister"' + (f.AutoPlayOnRegister ? ' checked' : '') + '> 注册后自动点播（会持续占用带宽）</label>' +
      '<details><summary>如何接入摄像头</summary><p>在设备的平台接入页启用 GB28181。服务器地址填写运行 Camera Hub 的主机可达 IP。端口、平台编号、域和独立密码与这里及部署配置保持一致。每台设备使用唯一的 20 位设备编号，保留本地端口及通道编号。保存后在设备列表查看国标目录并添加通道。已有平台只有一个注册槽时，请先备份。</p></details>' +
      '<div class="row"><button class="button" type="submit">保存，重启后生效</button><button class="button" type="button" data-reset>恢复部署配置</button></div></form>';
    var form = panel.querySelector('form');
    async function save(value) {
      var result = await CH.api.saveGB(value);
      if (!panel.isConnected) return;
      if (!result.ok || !result.data) { CH.ui.toast(result.error || '保存失败', 'warn'); return; }
      gbPanel(result.data, panel);
    }
    form.onsubmit = function (event) {
      event.preventDefault();
      var v = Object.fromEntries(new FormData(form));
      v.Enabled = form.elements.Enabled.checked; v.AutoPlayOnRegister = form.elements.AutoPlayOnRegister.checked;
      v.Port = Number(v.Port); save(v);
    };
    form.querySelector('[data-reset]').onclick = function () { if (window.confirm('移除网页覆盖项，下次启动改用部署配置？')) save(null); };
  }

  async function loadDiagnostics() {
    var list = document.getElementById('diagnostics-list');
    if (!list) return;
    try {
      var data = await CH.api.loadDiagnostics();
      var rows = data && Array.isArray(data.entries) ? data.entries.slice().reverse() : [];
      if (!rows.length) { list.innerHTML = '<span class="muted">暂无诊断记录</span>'; return; }
      list.innerHTML = rows.map(function (row) {
        var tone = row.level === 'error' ? 'badge-danger' : row.level === 'warn' ? 'badge-warn' : 'badge-ok';
        return '<div class="diagnostic-row"><time>' + u.esc(row.time || '') + '</time><span class="badge ' + tone + '">' + u.esc(row.area || 'system') + '</span><span>' + u.esc(row.error || '') + '</span></div>';
      }).join('');
    } catch (_) {
      list.innerHTML = '<span class="muted">无法读取运行日志，请检查管理员权限</span>';
    }
  }

  function mount() {
    var issue = document.getElementById('ha-issue');
    if (issue && CH.auth.isAdmin()) {
      var area = document.getElementById('ha-grants');
      issue.onsubmit = async function (e) {
        e.preventDefault();
        var form = new FormData(issue);
        var ids = form.get('devices').split(',').map(function(v){return v.trim();}).filter(Boolean);
        if (!ids.length) return;
        var result = await CH.api.issueHA({name:'Home Assistant',features:['live'].concat(form.getAll('grant')),device_ids:ids,ip_allowlist:[form.get('host').trim()]});
        if (!area.isConnected) return;
        if (!result.ok || !result.data) { area.textContent = result.error || '创建失败'; return; }
        area.innerHTML = '<label class="field">仅本次可复制，请直接填入 HA 集成<input readonly type="password" autocomplete="off"></label><button class="button">清除</button>';
        area.querySelector('input').value = result.data.token;
        area.querySelector('input').onclick = function(){this.select();};
        area.querySelector('button').onclick = function(){area.replaceChildren();};
      };
      document.getElementById('ha-list').onclick = async function () {
        var rows = await CH.api.listHA();
        if (!area.isConnected || !Array.isArray(rows)) return;
        area.replaceChildren();
        rows.forEach(function(row){
          if (row.revoked) return;
          var b = document.createElement('button');
          b.className = 'button'; b.textContent = '撤销 ' + row.name + ' · ' + row.id;
          b.onclick = async function(){if (window.confirm('撤销后，对应客户端将失去访问权限。继续？') && (await CH.api.revokeHA(row.id)).ok) b.remove();};
          area.appendChild(b);
        });
      };
    }
    var load = document.getElementById('gb-load');
    if (load && CH.auth.isAdmin()) load.onclick = async function () {
      var panel = document.getElementById('gb-panel');
      try { var data = await CH.api.gbConfig(); if (panel.isConnected && data) gbPanel(data, panel); }
      catch (_) { CH.ui.toast('无法加载国标配置，请检查管理权限', 'warn'); }
    };
    bindSwitch('set-record', 'recordEnabled', '本地录像');
    bindSwitch('set-automation', 'automationEnabled', '自动化与定时录像');
    var diagnosticRefresh = document.getElementById('diagnostics-refresh');
    if (diagnosticRefresh) diagnosticRefresh.addEventListener('click', loadDiagnostics);
    var diagnosticClear = document.getElementById('diagnostics-clear');
    if (diagnosticClear) diagnosticClear.addEventListener('click', async function () {
      if (!CH.auth.requireAdmin('清空运行日志')) return;
      var result = await CH.api.clearDiagnostics();
      if (!result.ok) { u.toast(result.error || '清空日志失败', 'warn'); return; }
      u.toast('运行日志已清空', 'ok');
      loadDiagnostics();
    });
    loadDiagnostics();
    document.getElementById('save-talk-limits')?.addEventListener('click', saveLimits);
    var recordingPathBtn = document.getElementById('recording-path-save');
    if (recordingPathBtn) recordingPathBtn.addEventListener('click', savePath);

    var demo = document.getElementById('demo-mode');
    demo.addEventListener('change', function () {
      CH.api.setDemo(demo.checked);
      var url = new URL(global.location.href);
      url.searchParams.delete('demo');
      global.history.replaceState(null, '', url.href);
      global.location.reload();
    });

    var stopBtn = document.getElementById('settings-stop');
    if (stopBtn) stopBtn.addEventListener('click', CH.safety.stop);
    var restoreBtn = document.getElementById('settings-restore');
    if (restoreBtn) restoreBtn.addEventListener('click', CH.safety.restore);
    document.getElementById('auth-open').addEventListener('click', function () { CH.auth.openModal('login'); });
    var setup = document.getElementById('auth-setup');
    if (setup) setup.addEventListener('click', function () { CH.auth.openModal('setup'); });
  }

  CH.router.register('settings', { title: '设置', render: render, mount: mount });
})(window);
