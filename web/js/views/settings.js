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

    var caps = '';

    var safety =
      '<section class="card">' +
        '<div class="card-head"><h2>安全与恢复</h2>' +
          (stopped ? '<span class="badge badge-danger badge-dot">当前：执行器已停用</span>' : '<span class="badge badge-ok">控制可用</span>') +
        '</div>' +
        '<div class="card-pad">' +
          (isAdmin ? '<div class="row">' +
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
        '<div class="card-head"><h2>对讲设置 · 当前浏览器</h2></div>' +
        '<div class="card-pad">' +

          '<div class="field-inline">' +
            '<div class="field"><label for="set-timeout">超时秒数（0 不限）</label>' +
              '<input id="set-timeout" type="number" min="0" max="3600" value="' + s.settings.talkTimeoutSec + '"' + (isAdmin ? '' : ' disabled') + '></div>' +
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
        '<div class="card-head"><h2>运行日志</h2><div class="row"><button class="button" type="button" id="diagnostics-refresh">刷新</button><button class="button" type="button" id="diagnostics-export">导出</button><button class="button" type="button" id="diagnostics-clear">清空</button></div></div>' +
        '<div class="card-pad"><p class="small muted">仅保留最近 300 条本机诊断摘要，不记录账号、密码、地址、SDP 或音频内容。</p>' +
        '<div id="diagnostics-list" class="diagnostics-list"><span class="muted">正在加载…</span></div></div>' +
      '</section>' : '';

    return u.pageHead('设置', '管理执行器、录像存储位置与本机对讲限值。') +
      '<div class="stack" style="max-width:920px">' + safety + caps + (isAdmin ? '<section class="card"><div class="card-head"><h2>GB28181 服务器</h2><button class="button" id="gb-load">查看配置</button></div><div id="gb-panel"></div></section>' : '') + storage + limits + diagnostics + grants + auth +
      (isAdmin ? '<section class="card"><div class="card-head"><h2>配置备份</h2></div><div class="card-pad"><p class="small muted">导出文件不包含密码、令牌或其他敏感凭据。导入后敏感凭据保持不变。</p><div class="row"><button class="button" type="button" id="config-export">导出配置</button><button class="button" type="button" id="config-import">导入配置</button><input id="config-import-file" type="file" accept="application/json" hidden></div></div></section>' : '') +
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
    var result=document.getElementById('limits-result'); result.textContent='';
    var raw = document.getElementById('set-timeout').value.trim();
    var timeout = Number(raw);
    if (!raw || !Number.isInteger(timeout) || timeout < 0 || timeout > 3600) { result.textContent = '请填写 0 到 3600 的整数'; return; }
    var patch = {talkTimeoutSec: timeout};
    try {
      CH.store.saveTalkLimits(patch);
      result.textContent = '已保存到当前浏览器';
    } catch (_) {
      CH.store.updateSettings(patch);
      result.textContent = '当前页面已生效，浏览器未允许保存';
    }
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
        area.innerHTML = '<label class="field">仅本次可复制，请直接填入 HA 集成<input readonly type="text" autocomplete="off"></label><div class="row"><button class="button" type="button" id="ha-copy-token">复制令牌</button><button class="button" type="button" id="ha-clear-token">清除</button></div>';
        area.querySelector('input').value = result.data.token;
        area.querySelector('input').onclick = function(){this.select();};
        area.querySelector('#ha-copy-token').onclick = async function(){ try { await navigator.clipboard.writeText(result.data.token); u.toast('令牌已复制', 'ok'); } catch (_) { var input=area.querySelector('input'); input.focus(); input.select(); document.execCommand('copy'); u.toast('令牌已复制', 'ok'); } };
        area.querySelector('#ha-clear-token').onclick = function(){area.replaceChildren();};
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
    var diagnosticRefresh = document.getElementById('diagnostics-refresh');
    if (diagnosticRefresh) diagnosticRefresh.addEventListener('click', loadDiagnostics);
    var diagnosticExport = document.getElementById('diagnostics-export');
    if (diagnosticExport) diagnosticExport.addEventListener('click', async function () {
      if (!CH.auth.requireAdmin('导出运行日志')) return;
      try {
        var data = await CH.api.loadDiagnostics();
        var blob = new Blob([JSON.stringify(data || {entries: []}, null, 2)], {type: 'application/json'});
        var link = document.createElement('a'); link.href = URL.createObjectURL(blob);
        link.download = 'camera-hub-diagnostics-' + new Date().toISOString().replace(/[:.]/g, '-') + '.json';
        link.click(); URL.revokeObjectURL(link.href); u.toast('诊断日志已导出', 'ok');
      } catch (_) { u.toast('导出诊断日志失败', 'warn'); }
    });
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

    var restoreBtn = document.getElementById('settings-restore');
    if (restoreBtn) restoreBtn.addEventListener('click', CH.safety.restore);
    var exportBtn = document.getElementById('config-export'); var importBtn = document.getElementById('config-import'); var importFile = document.getElementById('config-import-file');
    if (exportBtn) exportBtn.onclick = function () { var safeDevices = CH.store.state.devices.map(function(d){ return {id:d.ID,name:d.Name,protocol:d.Protocol,enabled:d.Enabled,stream_url:d.StreamURL,sub_stream_url:d.SubStreamURL,talk_protocol:d.TalkProtocol,capabilities:d.Capabilities}; }); var payload={format:'camera-hub-config',version:1,exported_at:new Date().toISOString(),settings:{talkTimeoutSec:s.settings.talkTimeoutSec,nightDND:s.settings.nightDND,nightStart:s.settings.nightStart,nightEnd:s.settings.nightEnd,recordingPath:s.settings.recordingPath,retentionDays:s.settings.retentionDays,storageQuotaGB:s.settings.storageQuotaGB},devices:safeDevices}; var blob=new Blob([JSON.stringify(payload,null,2)],{type:'application/json'}); var a=document.createElement('a'); a.href=URL.createObjectURL(blob); a.download='camera-hub-config.json'; a.click(); URL.revokeObjectURL(a.href); };
    if (importBtn && importFile) { importBtn.onclick=function(){importFile.click();}; importFile.onchange=async function(){var file=importFile.files&&importFile.files[0]; if(!file)return; try{var data=JSON.parse(await file.text()); if(data.format!=='camera-hub-config'||data.version!==1)throw Error('格式不支持'); if(data.settings){var r=await CH.api.saveSettings(data.settings); if(!r.ok)throw Error(r.error||'设置保存失败'); CH.store.updateSettings(data.settings);} var current=CH.store.state.devices||[]; var imported=Array.isArray(data.devices)?data.devices:[]; var updated=0; for(var i=0;i<imported.length;i++){var item=imported[i]||{}; var id=String(item.id||'').trim(); if(!id||!current.some(function(d){return d.ID===id;}))continue; var patch={name:item.name,protocol:item.protocol,enabled:item.enabled,stream_url:item.stream_url||'',sub_stream_url:item.sub_stream_url||'',talk_protocol:item.talk_protocol||'',capabilities:item.capabilities||{}}; var result=await CH.api.updateDevice(id,patch); if(!result.ok)throw Error(result.error||('设备 '+id+' 保存失败')); updated++;} u.toast('配置已导入，已更新 '+updated+' 台设备，敏感凭据保持不变','ok'); await CH.store.loadDevices(); CH.router.render();}catch(e){u.toast('配置导入失败：'+e.message,'error');}finally{importFile.value='';}}; }
    document.getElementById('auth-open').addEventListener('click', function () { CH.auth.openModal('login'); });
    var setup = document.getElementById('auth-setup');
    if (setup) setup.addEventListener('click', function () { CH.auth.openModal('setup'); });
  }

  CH.router.register('settings', { title: '设置', render: render, mount: mount });
})(window);

