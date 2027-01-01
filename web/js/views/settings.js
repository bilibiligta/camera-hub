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
            '管理员可随时停用所有执行器；恢复后允许联动和手动对讲，录像仍须单独开启。', '', '执行器说明') +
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
      [['ptz','云台'],['talk','对讲'],['alarm','事件'],['record','录像回放'],['record_control','控制录像'],['analysis_control','暂停或恢复平台分析']].map(function(v){
        return '<label class="check-inline"><input type="checkbox" name="grant" value="' + v[0] + '"> ' + v[1] + '</label> ';
      }).join('') +
      '<div class="mt-3"><label class="check-inline"><input type="checkbox" name="grant" value="status" aria-describedby="ha-status-help"> 平台状态（只读）</label>' +
      '<p class="field-hint" id="ha-status-help">允许 HA 读取系统负载、存储使用情况、安全开关状态和授权设备汇总。此项不授予控制权限。</p></div>' +
      '<div class="row mt-3"><button class="button" type="submit">创建接入令牌</button><button type="button" id="ha-list" class="button">管理令牌</button></div></form>' +
      '<div id="ha-grants"></div></div></section>' : '';
    var auth =
      '<section class="card">' +
        '<div class="card-head"><h2>账号与接入</h2><span class="sub">用户名密码登录</span></div>' +
        '<div class="card-pad">' +
          CH.auth.firstRunHTML() +
          '<div class="row mt-3">' +
            '<button class="button" type="button" id="auth-open">' + CH.icon('key') + '使用用户名密码登录</button>' +
            (isAdmin ? '<button class="button" type="button" id="change-password">修改平台密码</button>' : '') +
            (CH.auth.state.firstRun ? '<button class="button" type="button" id="auth-setup">' + CH.icon('shield') + '首次设置管理员账号</button>' : '') +
          '</div>' +
          '<div class="mt-3">' + CH.ui.infoHint(
            '角色分离：管理员可操作执行器与设置；仅查看 / 仅事件不可写。' +
            '账号由后端校验，退出登录后清除本机会话。', '', '账号与角色说明') +
            '<span class="small muted"> 账号与角色说明</span></div>' +
        '</div>' +
      '</section>';

    var diagnostics = isAdmin ?
      '<section class="card" id="diagnostics-card">' +
        '<div class="card-head"><h2>日志</h2><select id="diagnostics-category" aria-label="日志类别">' +
          '<option value="runtime">开发者日志（运行日志）</option><option value="operations">操作日志</option></select></div>' +
        '<p id="diagnostics-description" class="small muted" aria-live="polite"></p>' +
        '<div class="card-pad"><div class="row">' +
          '<label>从 <input id="diagnostics-start" type="datetime-local" step="1"></label>' +
          '<label>至 <input id="diagnostics-end" type="datetime-local" step="1"></label>' +
          '<button class="button" type="button" id="diagnostics-refresh">筛选 / 刷新</button></div>' +
          '<p class="small muted">按本地时间筛选，包含起止秒。留空表示不限。只保留脱敏摘要，重启后日志和限额会重置。</p>' +
          '<div class="row"><span class="small muted" role="status" id="diagnostics-usage"></span>' +
            '<button class="button" type="button" id="diagnostics-export" disabled>下载结果</button>' +
            '<button class="button" type="button" id="diagnostics-clear" disabled>删除结果</button></div>' +
          '<div id="diagnostics-list" class="diagnostics-list"></div>' +
          '<details class="mt-3"><summary>本类日志容量</summary><div class="row mt-3">' +
            '<label>上限（KiB） <input id="diagnostics-limit" type="number" min="1" max="64" step="1" disabled></label>' +
            '<button class="button" type="button" id="diagnostics-save-limit" disabled>保存上限</button></div>' +
            '<p class="small muted">每类可设 1–64 KiB，按记录的 JSON 字节计。容量或条数达到上限时移除最早的记录。</p>' +
          '</details></div>' +
      '</section>' : '';

    var gallery = isAdmin ? '<section id="face-gallery" class="card">' +
      '<div class="card-head"><h2>人脸样本库</h2><button type="button" class="button" id="face-open">管理样本</button></div>' +
      '<div class="card-pad"><p class="small muted">仅录入已获授权的单人正面照。平台仅保存名称和特征向量，不保留上传的原图。请妥善保管主机备份。</p>' +
      '<div id="face-panel" hidden><p id="face-models"></p>' +
      '<form id="face-form" autocomplete="off"><div class="field-inline">' +
      '<label class="field">名称<input type="text" required id="face-name" placeholder="最多 32 字"></label>' +
      '<label class="field">照片<input id="face-photo" type="file" required accept="image/jpeg,image/png,.jpg,.jpeg,.png"></label>' +
      '</div><div class="row"><button type="submit" id="face-add" class="button button-primary" disabled>录入样本</button>' +
      '<small class="muted">JPEG 或 PNG，每张不超过 8 MiB 和 838 万像素</small></div></form>' +
      '<div class="mt-3" id="face-list"></div></div><p id="face-status" class="small muted" role="status"></p></div></section>' : '';
    return u.pageHead('设置', '管理执行器、录像存储位置与本机对讲限值。') +
      '<div class="stack" style="max-width:920px">' + safety + caps + (isAdmin ? '<section class="card"><div class="card-head"><h2>GB28181 服务器</h2><button class="button" id="gb-load">查看配置</button></div><div id="gb-panel"></div></section>' : '') + storage + limits + diagnostics + grants + auth +
      gallery + (isAdmin ? '<section class="card"><div class="card-head"><h2>配置备份</h2></div><div class="card-pad">' +
        '<p class="small muted">备份本机偏好、录像参数、设备预览与对讲选项、逐台检测项和阈值。设备按列表顺序编号，请另记对应关系，妥善保管含录像时段的文件。</p>' +
        '<p class="small muted">' + backupHelp + '</p>' +
        '<div class="row"><button class="button" type="button" id="config-export">导出配置</button>' +
        '<button class="button" type="button" id="config-import">导入配置</button>' +
        '<input id="config-import-file" type="file" accept="application/json,.json" hidden></div>' +
        '<div id="config-mapping" class="small muted" role="status"></div></div></section>' : '') +
      '<div class="card card-foot">当前会话：' + CH.auth.roleLabel(CH.auth.state.role) +
      ' · ' + (s.backendError ? '后端连接失败' : CH.auth.state.unlocked ? '已登录' : '尚未登录') +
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
      u.toast(label + (enabled ? '已开启' : '已关闭'), 'ok');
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
      u.toast('录像存储路径已保存', 'ok');
      if (changed) {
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

  function mountDiagnostics() {
    function field(name) { return document.getElementById('diagnostics-' + name); }
    var list = field('list');
    if (!list || !CH.auth.isAdmin()) return;
    var category = field('category'), start = field('start'), end = field('end');
    var usage = field('usage'), download = field('export'), clear = field('clear');
    var limit = field('limit'), save = field('save-limit');
    if (!CH.api || !CH.api.ENDPOINTS || !CH.api.ENDPOINTS.diagnostics || typeof CH.api.request !== 'function') {
      usage.textContent = '日志接口不可用，请更新页面后重试。';
      field('refresh').disabled = true;
      return;
    }
    var endpoint = CH.api.ENDPOINTS.diagnostics + '?';
    var revision = 0, page = null;

    function label() { return category.value === 'operations' ? '操作日志' : '开发者日志'; }
    var areas = {session:'账号',device:'设备',preview:'预览',playback:'回放',talk:'对讲',broadcast:'广播',logs:'日志管理'};
    var levels = {info:'信息',warn:'警告',error:'错误'};
    function query() {
      var params = new URLSearchParams({category: category.value});
      for (var input of [start, end]) {
        if (input.validity && (input.validity.badInput || input.validity.valid === false)) return null;
        if (!input.value) continue;
        var stamp = new Date(input.value);
        if (isNaN(stamp.getTime())) return null;
        params.set(input === start ? 'start' : 'end', stamp.toISOString());
      }
      if (params.has('start') && params.has('end') && params.get('start') > params.get('end')) return null;
      return params.toString();
    }
    function active(id) {
      return id === revision && list.isConnected && CH.auth.isAdmin();
    }
    function invalidate(message) {
      revision++;
      page = null;
      download.disabled = clear.disabled = save.disabled = limit.disabled = true;
      limit.value = '';
      usage.textContent = message;
      list.innerHTML = '';
    }
    // Older servers return only entries and ignore filters. Never render,
    // download or delete when we cannot verify support for scoped requests.
    function records(data) {
      if (!data || data.category !== category.value || !Array.isArray(data.entries) ||
          typeof data.through !== 'string' || !/^\d+$/.test(data.through) ||
          (data.entries.length && data.through === '0') || !Number.isInteger(data.limit_bytes) ||
          !Number.isInteger(data.used_bytes) || !Number.isInteger(data.total) || !Number.isInteger(data.max_entries)) {
        throw Error('日志格式不兼容');
      }
      return data.entries.map(function (row) {
        if (typeof row.time !== 'string' || typeof row.area !== 'string' || typeof row.level !== 'string' ||
            typeof (data.category === 'operations' ? row.action : row.error) !== 'string') {
          throw Error('日志记录格式不兼容');
        }
        var item = {time: row.time, area: row.area, level: row.level};
        if (data.category === 'operations') item.action = row.action;
        else {
          item.error = row.error;
          if (row.duration_ms != null || row.result != null) {
            if (!Number.isSafeInteger(row.duration_ms) || row.duration_ms < 0 || typeof row.result !== 'string') {
              throw Error('诊断字段不兼容');
            }
            item.result = row.result;
            item.duration_ms = row.duration_ms;
          }
        }
        return item;
      });
    }
    async function refresh() {
      if (!CH.auth.isAdmin()) return;
      field('description').textContent = category.value === 'operations'
        ? '查看登录、设备上下线、观看、对讲和广播等操作。发起观看不代表浏览器已出图。'
        : '按模块和级别排查故障。预览与语音通道记录处理阶段、结果和耗时，不包含设备地址或原始报文。';
      var filter = query();
      if (!filter) { invalidate('请检查起止时间，结束时间不能早于开始时间。'); return; }
      invalidate('正在读取…');
      var id = revision;
      try {
        var data = await CH.api.request('GET', endpoint + filter);
        if (!active(id) || filter !== query()) return;
        var rows = records(data);
        list.innerHTML = rows.reverse().map(function (row) {
          var tone = row.level === 'error' ? 'badge-danger' : row.level === 'warn' ? 'badge-warn' : 'badge-ok';
          var time = new Date(row.time).toLocaleString('zh-CN', {hour12: false});
          var prefix = '<div class="diagnostic-row"><time>' + u.esc(time) + '</time>';
          if (data.category === 'operations') {
            return prefix + '<span class="badge">' + u.esc(areas[row.area] || '操作') + '</span><span>' + u.esc(row.action) + '</span></div>';
          }
          var result = row.duration_ms == null ? '' : ' · ' + u.esc(row.result) + ' · ' + row.duration_ms + ' ms';
          return prefix + '<span class="badge ' + tone + '">' + u.esc(levels[row.level] || '信息') +
            '</span><span><code>' + u.esc(row.area) + '</code> · ' + u.esc(row.error) + result + '</span></div>';
        }).join('') || '<span class="muted">暂无符合条件的记录</span>';
        page = {filter: filter, through: data.through, count: rows.length, kib: data.limit_bytes / 1024};
        usage.textContent = '匹配 ' + rows.length + ' 条 · 本类 ' + data.total + ' / ' + data.max_entries + ' 条 · ' +
          (data.used_bytes / 1024).toFixed(2) + ' / ' + page.kib + ' KiB';
        limit.value = page.kib;
        save.disabled = limit.disabled = false;
        download.disabled = clear.disabled = !rows.length;
      } catch (_) {
        if (active(id)) invalidate('无法读取日志，请检查管理员权限和服务版本。');
      }
    }
    function selected() {
      if (!page || !active(revision) || page.filter !== query()) return null;
      return page.filter + '&through=' + page.through;
    }
    download.addEventListener('click', async function () {
      var scope = selected(), id = revision;
      if (!scope || !page.count || !CH.auth.requireAdmin('下载日志')) return;
      download.disabled = true;
      try {
        var data = await CH.api.request('GET', endpoint + scope + '&download=1');
        if (!active(id) || scope !== selected()) return;
        var rows = records(data);
        if (data.through !== page.through || rows.length !== page.count) { u.toast('记录已变化，请刷新后下载', 'warn'); return; }
        var blob = new Blob([JSON.stringify({category: data.category, entries: rows}, null, 2)], {type: 'application/json'});
        var link = document.createElement('a');
        link.download = 'camera-hub-' + data.category + '-' + new Date().toISOString().replace(/[:.]/g, '-') + '.json';
        link.href = URL.createObjectURL(blob);
        try { link.click(); } finally { URL.revokeObjectURL(link.href); }
      } catch (_) {
        if (active(id)) u.toast('下载日志失败', 'warn');
      } finally {
        if (active(id)) download.disabled = false;
      }
    });
    async function change(method, params) {
      invalidate('正在更新…');
      var id = revision;
      try {
        var result = await CH.api.request(method, endpoint + params);
        if (active(id)) u.toast(method === 'DELETE' ? '已删除 ' + result.removed + ' 条记录' : '已保存容量上限', 'ok');
      } catch (_) {
        if (active(id)) u.toast('日志更新失败，请刷新重试', 'warn');
      }
      if (active(id)) await refresh();
    }
    clear.addEventListener('click', function () {
      var scope = selected();
      if (!scope || !page.count || !CH.auth.requireAdmin('删除日志')) return;
      var range = (start.value || '最早') + ' 至 ' + (end.value || '最新');
      if (window.confirm('删除' + label() + '中当前匹配的 ' + page.count + ' 条记录？\n' + range + '，删除后无法恢复。')) {
        return change('DELETE', scope);
      }
    });
    save.addEventListener('click', function () {
      if (!selected() || !CH.auth.requireAdmin('调整日志容量')) return;
      var n = Number(limit.value);
      if (!Number.isInteger(n) || n < 1 || n > 64) { u.toast('请输入 1 到 64 的整数', 'warn'); return; }
      if (n < page.kib && !window.confirm('缩小' + label() + '容量可能删除本类最早的记录，包括筛选范围外的记录。继续？')) return;
      return change('PATCH', 'category=' + category.value + '&limit_kib=' + n);
    });
    [start, end].forEach(function (input) {
      input.addEventListener('input', function () { invalidate('请刷新筛选结果'); });
      input.addEventListener('change', refresh);
    });
    category.addEventListener('change', refresh);
    field('refresh').addEventListener('click', refresh);
    refresh();
  }

  function changePassword() {
    if (!CH.auth.requireAdmin('修改平台密码')) return;
    var session = CH.api.getToken();
    function current() { return session && CH.auth.isAdmin() && CH.api.getToken() === session; }
    u.openModal({
      title: '修改平台密码', icon: 'key', tone: 'info', danger: false,
      subtitle: '修改后，此账号在所有浏览器中退出登录。摄像头密码和 HA 授权保持不变。',
      confirmText: '修改并重新登录',
      body: '<label class="field">原密码<input id="password-current" type="password" autocomplete="current-password"></label>' +
        '<label class="field mt-3">新密码<input id="password-next" type="password" autocomplete="new-password" placeholder="至少 12 个字符"></label>' +
        '<label class="field mt-3">确认新密码<input id="password-repeat" type="password" autocomplete="new-password"></label>' +
        '<p id="password-error" role="alert" class="mt-3"></p>',
      onConfirm: async function (modal) {
        if (!current()) return false;
        var old = modal.querySelector('#password-current');
        var next = modal.querySelector('#password-next').value;
        var error = modal.querySelector('#password-error');
        function fail(message) { error.textContent = message; return true; }
        if (!old.value) return fail('请输入原密码');
        if (Array.from(next).length < 12) return fail('新密码至少 12 个字符');
        if (next === old.value) return fail('新密码不能与原密码相同');
        if (next !== modal.querySelector('#password-repeat').value) return fail('两次输入的新密码不一致');
        error.textContent = '';
        var result = await CH.api.changePassword(old.value, next);
        if (!current()) return false;
        if (result.ok) {
          CH.auth.passwordChanged();
          return false;
        }
        old.value = '';
        if (result.status === 401) {
          CH.auth.handleUnauthorized();
          return false;
        }
        if (result.status === 400) return fail('请检查原密码是否正确');
        if (result.status === 422) return fail('请使用更强的新密码，避免用户名、常用密码或重复字符');
        if (result.status === 429) return fail('尝试次数过多，请在 5 分钟后重试');
        if (result.status === 500) return fail('保存失败，请检查平台账号文件是否可写');
        return fail('未确认修改结果，请检查网络和登录状态');
      }
    });
  }

  var closeGallery;
  function mountGallery() {
    function field(key) { return document.getElementById('face-' + key); }
    var open = field('open');
    if (!open || !CH.auth.isAdmin()) return;
    var panel = field('panel'), list = field('list'), status = field('status');
    var name = field('name'), photo = field('photo'), add = field('add');
    var path = '/api/v1/face-gallery', token, pending, entries = [], ready = false, disposed = false;
    function active() {
      return !disposed && open.isConnected && CH.auth.isAdmin() && token && token === CH.api.getToken();
    }
    function lock(value) {
      open.disabled = value;
      name.disabled = photo.disabled = add.disabled = value || !ready || entries.length >= 32;
      list.querySelectorAll('button').forEach(function (button) { button.disabled = value; });
    }
    function clearInput() { name.value = ''; photo.value = ''; }
    closeGallery = function () {
      disposed = true;
      if (pending) pending.abort();
      entries = [];
      clearInput();
      list.replaceChildren();
      panel.hidden = true;
    };
    function draw(data) {
      if (!Array.isArray(data?.entries) || !data.models || data.entries.some(function (entry) {
        return !entry || typeof entry.id !== 'string' || !entry.id || typeof entry.name !== 'string';
      })) throw new Error();
      entries = data.entries;
      ready = data.ready === true;
      var models = [['yunet','人脸检测'],['sface','人脸识别'],['cry','啼哭'],['cover','面部遮挡']];
      field('models').textContent = models.map(function (item) {
        return item[1] + (data.models[item[0]] === true ? '已安装' : '未安装');
      }).join(' · ');
      list.replaceChildren();
      entries.forEach(function (entry, index) {
        var row = document.createElement('div'), label = document.createElement('span'), remove = document.createElement('button');
        row.className = 'setting-row';
        label.textContent = (index + 1) + '. ' + entry.name;
        remove.type = 'button';
        remove.className = 'button button-sm';
        remove.textContent = '删除';
        remove.setAttribute('aria-label', '删除样本 ' + entry.name);
        remove.onclick = function () {
          if (!active() || pending || !entries.includes(entry)) return;
          if (global.confirm('确定删除“' + entry.name + '”的这张样本？删除后无法恢复。')) return run('delete', entry.id);
        };
        row.append(label, remove);
        list.append(row);
      });
      panel.hidden = false;
      open.textContent = '刷新样本';
    }
    async function run(op, id) {
      if (pending || !active()) return;
      pending = new AbortController();
      lock(true);
      var changed = false;
      status.textContent = op === 'read' ? '正在读取样本…' : op === 'add' ? '正在录入样本…' : '正在删除样本…';
      try {
        if (op === 'add') {
          var result = await CH.api.enrollFace(name.value.trim(), photo.files[0], pending.signal);
          if (!result?.ok) throw result;
          changed = true;
        } else if (op === 'delete') {
          await CH.api.request('DELETE', path + '?id=' + encodeURIComponent(id), undefined, {signal:pending.signal});
          changed = true;
        }
        if (!active()) return;
        if (changed) clearInput();
        var data = await CH.api.request('GET', path, undefined, {signal:pending.signal});
        if (!active()) return;
        draw(data);
        status.textContent = (changed ? (op === 'add' ? '已录入。' : '已删除。') : '') +
          '已录入 ' + entries.length + ' / 32 张。' +
          (!ready ? '请先在「平台分析」的「模型管理」中检查 YuNet 和 SFace 模型。' :
            entries.length >= 32 ? '已达上限，请先删除不需要的样本。' : '');
      } catch (err) {
        if (!active()) return;
        if (changed || op === 'read') {
          ready = false;
          entries = [];
          list.replaceChildren();
          panel.hidden = true;
        }
        var known = ['已达到 32 张登记上限','请上传恰好有一张清晰正脸的照片','请先安装 YuNet 和 SFace 模型',
          '登记项不存在','人脸库无法安全读写，请检查存储权限'];
        var reason = err?.error || err?.detail?.error;
        status.textContent = changed ? '操作已完成，但列表刷新失败，请重新读取。' :
          err?.status === 503 ? '本地分析服务未就绪，请启用本地 AI。若仍在运行旧版服务，请升级并重启。' :
          err?.status === 422 && known.includes(reason) ? reason :
          err?.status === 413 ? '照片超过 8 MiB。' :
          err?.status === 409 ? '样本库正在更新，请稍后重试。' :
          op === 'add' && err?.status === 400 ? '录入失败，请检查名称和照片，确保照片中只有一张清晰的人脸。' :
          '无法确认样本状态，请刷新后重试。';
      } finally {
        pending = null;
        if (active()) lock(false);
      }
    }
    open.onclick = function () {
      if (pending || disposed || !CH.auth.requireAdmin('管理人脸样本')) return;
      token = CH.api.getToken();
      return run('read');
    };
    field('form').onsubmit = function (event) {
      event.preventDefault();
      if (!active() || pending || !ready || entries.length >= 32) return;
      var file = photo.files[0];
      if (!/^[\p{Script=Han}A-Za-z0-9 _-]{1,32}$/u.test(name.value.trim())) {
        status.textContent = '名称限 1–32 字，可用中英文、数字、空格、下划线或连字符。';
        return;
      }
      if (!file || !['image/jpeg','image/png'].includes(file.type) || !file.size || file.size > 8 * 1024 * 1024) {
        status.textContent = '请选择不超过 8 MiB 的 JPEG 或 PNG 照片。';
        return;
      }
      return run('add');
    };
  }

  function mount() {
    mountGallery();
    document.getElementById('change-password')?.addEventListener('click', changePassword);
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
          var statusGranted = Array.isArray(row.features) && row.features.includes('status');
          b.className = 'button';
          b.textContent = '撤销 ' + row.name + ' · ' + row.id + (statusGranted ? ' · 平台状态只读' : ' · 平台状态未授权');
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
    mountDiagnostics();

    document.getElementById('save-talk-limits')?.addEventListener('click', saveLimits);
    var recordingPathBtn = document.getElementById('recording-path-save');
    if (recordingPathBtn) recordingPathBtn.addEventListener('click', savePath);

    var restoreBtn = document.getElementById('settings-restore');
    if (restoreBtn) restoreBtn.addEventListener('click', CH.safety.restore);
    mountBackup();
    document.getElementById('auth-open').addEventListener('click', function () { CH.auth.openModal('login'); });
    var setup = document.getElementById('auth-setup');
    if (setup) setup.addEventListener('click', function () { CH.auth.openModal('setup'); });
  }

  // 配置备份。v2 使用文件内的顺序编号，避免将设备名称、国标通道号或其他自由文本写入文件。
  var backupHelp = '已有地址和凭据保持不变。迁移时请先添加设备，重新填写设备名称、账号、密码、主子流地址、服务地址、通道和录像目录，重新授权小米及 HA，另行配置本地模型和样本。';
  var backupLimit = 1024 * 1024;
  var backupModels = ['local-motion', 'local-human', 'local-cry', 'local-face', 'local-baby-cover', 'local-sound'];
  var backupProtocols = ['rtsp', 'onvif', 'gb28181', 'xm', 'xiaomi'];

  function checkBackup(valid) {
    if (!valid) throw new Error('无效的配置备份');
  }

  function backupObject(value) {
    return !!value && typeof value === 'object' && !Array.isArray(value);
  }

  function backupKeys(value, keys) {
    checkBackup(backupObject(value) && Object.keys(value).every(function (key) { return keys.includes(key); }));
  }

  function backupInteger(min, max) {
    return function (n) { return Number.isSafeInteger(n) && n >= min && n <= max; };
  }

  function backupTime(value) {
    return typeof value === 'string' && /^(?:[01]\d|2[0-3]):[0-5]\d$/.test(value);
  }

  function backupBool(value) { return typeof value === 'boolean'; }
  function backupConfidence(n) { return Number.isFinite(n) && n > 0 && n <= 1; }
  function backupID(id) {
    return typeof id === 'string' && /^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,95}$/.test(id) &&
      !['__proto__', 'prototype', 'constructor'].includes(id);
  }

  // 同一张白名单用于导出投影和导入校验。导入遇到未知键或不合法的值，整份拒绝。
  function backupFields(source, rules, strict) {
    var out = {};
    if (strict) backupKeys(source, Object.keys(rules));
    Object.keys(rules).forEach(function (key) {
      if (!Object.prototype.hasOwnProperty.call(source, key)) return;
      if (rules[key](source[key])) out[key] = source[key];
      else checkBackup(!strict);
    });
    return out;
  }

  var backupPrefs = {
    talkTimeoutSec: backupInteger(0, 3600), talkVolume: backupInteger(0, 300),
    nightDND: backupBool, nightStart: backupTime, nightEnd: backupTime,
    retentionDays: backupInteger(1, 365), storageQuotaGB: backupInteger(1, Math.floor(Number.MAX_SAFE_INTEGER / 1073741824))
  };
  var backupRecording = {
    retentionDays: backupInteger(1, 365), quotaMB: backupInteger(1, Math.floor(Number.MAX_SAFE_INTEGER / 1048576)),
    segmentMinutes: backupInteger(1, 60), eventPreSeconds: backupInteger(0, 3600), eventPostSeconds: backupInteger(1, 3600),
    profile: function (v) { return v === 'main' || v === 'sub'; }
  };

  function backupOptions(protocol) {
    var rules = {
      preview_bitrate: function (v) { return typeof v === 'string' && /^(auto|[1-8])$/.test(v); },
      transcode_h264: backupBool
    };
    if (protocol !== 'gb28181') rules.preview_mode = function (v) { return v === 'demand' || v === 'balanced'; };
    if (protocol === 'rtsp' || protocol === 'onvif') {
      rules.talk_protocol = function (v) { return v === 'rtsp' || v === 'multitrans'; };
    }
    if (protocol === 'onvif') rules.onvif_low_preview = backupBool;
    if (protocol === 'xiaomi') rules.xiaomi_subtype = function (v) { return typeof v === 'string' && /^(auto|[0-5])$/.test(v); };
    return rules;
  }

  function backupPeriods(rows, strict) {
    checkBackup(Array.isArray(rows) && rows.length > 0 && rows.length <= 128);
    return rows.map(function (p) {
      if (strict) backupKeys(p, ['days', 'start', 'end']);
      checkBackup(backupTime(p.start) && backupTime(p.end) && Array.isArray(p.days) && p.days.length > 0 &&
        p.days.length <= 7 && p.days.every(backupInteger(0, 6)) && new Set(p.days).size === p.days.length);
      return {days: p.days.slice(), start: p.start, end: p.end};
    });
  }

  function validBackupModels(names) {
    return Array.isArray(names) && names.length > 0 && names.length <= backupModels.length &&
      names.every(function (name) { return backupModels.includes(name); }) && new Set(names).size === names.length;
  }

  function makeBackup(state) {
    var s = state.settings || {}, policies = new Map((state.recordPolicies || []).map(function (p) { return [p.deviceId, p]; }));
    var data = {format: 'camera-hub-config', version: 2, exported_at: new Date().toISOString(),
      settings: backupFields(s, backupPrefs), devices: []};
    if (!s.algorithmUnavailable && backupConfidence(s.algorithmConfidence)) data.algorithms = {confidence: s.algorithmConfidence};
    (state.devices || []).forEach(function (d) {
      checkBackup(backupProtocols.includes(d.Protocol));
      var row = {protocol: d.Protocol, options: backupFields({
        preview_mode: d.PreviewMode, preview_bitrate: d.PreviewBitrate, transcode_h264: d.TranscodeH264,
        talk_protocol: d.TalkProtocol, onvif_low_preview: d.ONVIFLowPreview, xiaomi_subtype: d.XiaomiSubtype
      }, backupOptions(d.Protocol))};
      var p = policies.get(d.ID);
      if (p) {
        row.recording = backupFields(p, backupRecording);
        var schedule = p.schedule || {};
        var periods = schedule.periods || (schedule.days?.length ? [schedule] : []);
        if (periods.length) row.recording.periods = backupPeriods(periods, false);
      }
      // 不复制模型输入、设备清单或全局模型字符串。旧配置只接受明确点选的设备。
      var names = s.algorithmTargets?.[d.ID];
      if (!s.algorithmTargets && typeof s.algorithmDevices === 'string' && s.algorithmDevices.split(',').includes(d.ID) &&
          typeof s.algorithmModel === 'string') names = s.algorithmModel.split(',');
      if (!s.algorithmUnavailable && Array.isArray(names)) {
        var models = backupModels.filter(function (name) { return names.includes(name); });
        if (models.length) row.models = models;
      }
      data.devices.push(row);
    });
    return data;
  }

  // 旧格式只迁移已知偏好和回传协议。设备标识仅用于匹配，不显示或回写文件中的任何自由文本。
  function legacyBackup(data) {
    backupKeys(data, ['format', 'version', 'exported_at', 'settings', 'devices']);
    var settings = data.settings, ids = new Set();
    backupKeys(settings, Object.keys(backupPrefs).concat('recordingPath'));
    if ('recordingPath' in settings) checkBackup(typeof settings.recordingPath === 'string');
    delete settings.recordingPath;
    return {version: 1, settings: backupFields(settings, backupPrefs, true), devices: data.devices.map(function (d) {
      backupKeys(d, ['id', 'name', 'protocol', 'enabled', 'stream_url', 'sub_stream_url', 'talk_protocol', 'capabilities']);
      checkBackup(backupID(d.id) && !ids.has(d.id) && backupProtocols.includes(d.protocol));
      ids.add(d.id);
      ['name', 'stream_url', 'sub_stream_url', 'talk_protocol'].forEach(function (k) {
        if (k in d) checkBackup(typeof d[k] === 'string');
      });
      if ('enabled' in d) checkBackup(backupBool(d.enabled));
      if ('capabilities' in d) {
        backupKeys(d.capabilities, ['PTZ', 'Audio', 'Talk', 'Record', 'Events', 'ptz', 'audio', 'talk', 'record', 'events']);
        checkBackup(Object.values(d.capabilities).every(backupBool));
      }
      var options = d.talk_protocol ? {talk_protocol: d.talk_protocol} : {};
      return {match: d.id, protocol: d.protocol, options: backupFields(options, backupOptions(d.protocol), true)};
    })};
  }

  function readBackup(data) {
    backupKeys(data, ['format', 'version', 'exported_at', 'settings', 'devices', 'algorithms']);
    checkBackup(data.format === 'camera-hub-config' && Array.isArray(data.devices) && data.devices.length <= 256);
    if ('exported_at' in data) checkBackup(typeof data.exported_at === 'string' &&
      /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(data.exported_at) && new Date(data.exported_at).toISOString() === data.exported_at);
    if (data.version === 1) return legacyBackup(data);
    checkBackup(data.version === 2);
    backupFields(data.settings, backupPrefs, true);
    if ('algorithms' in data) {
      backupKeys(data.algorithms, ['confidence']);
      checkBackup(backupConfidence(data.algorithms.confidence));
    }
    data.devices.forEach(function (d) {
      backupKeys(d, ['protocol', 'options', 'recording', 'models']);
      checkBackup(backupProtocols.includes(d.protocol));
      backupFields(d.options, backupOptions(d.protocol), true);
      if ('recording' in d) {
        var r = d.recording;
        backupKeys(r, Object.keys(backupRecording).concat('periods'));
        if ('periods' in r) backupPeriods(r.periods, true);
        Object.keys(r).forEach(function (k) { if (k !== 'periods') checkBackup(backupRecording[k](r[k])); });
      }
      if ('models' in d) checkBackup(validBackupModels(d.models));
    });
    return data;
  }

  var backupLabels = {
    retentionDays: '保留天数', storageQuotaGB: '容量 GB', talkVolume: '对讲音量 %', talkTimeoutSec: '对讲超时秒数',
    nightDND: '夜间偏好（仅本页）', nightStart: '夜间开始', nightEnd: '夜间结束', confidence: '全局检测阈值',
    preview_mode: '连接策略', preview_bitrate: '预览码率', talk_protocol: '回传协议', xiaomi_subtype: '小米画质',
    transcode_h264: '兼容转码', onvif_low_preview: '低清预览', profile: '录像码流', segmentMinutes: '分段分钟数',
    eventPreSeconds: '预录秒数', eventPostSeconds: '延录秒数', quotaMB: '容量 MB'
  };

  function describeBackup(values) {
    return Object.keys(values).map(function (key) {
      var value = values[key];
      return backupLabels[key] + ' ' + (backupBool(value) ? (value ? '开' : '关') : value);
    }).join('，');
  }

  function previewBackup(data, current) {
    function choice(id, label) {
      return '<div><label class="check-inline"><input type="checkbox" id="backup-' + id + '">' + u.esc(label) + '</label></div>';
    }
    var html = '<p>' + backupHelp + '</p><p>仅勾选需要恢复的项目。不会添加或删除设备，也不会启用设备、执行器、自动录像、录音或平台分析。</p>';
    if (data.version === 1) html += '<p>旧版文件可能含敏感信息。仅匹配原设备，忽略名称、地址、目录、能力和启用状态。</p>';
    if (Object.keys(data.settings).length) html += choice('settings', describeBackup(data.settings));
    if (data.algorithms) html += choice('confidence', describeBackup(data.algorithms));
    html += '<p class="small muted">缩短保留时间或降低容量会清理旧录像。更新设备可能中断预览、对讲和录像并重新连接，兼容转码会增加负载。时段仅写入停用的计划。请先关闭平台分析再合并检测项。</p>';
    data.devices.forEach(function (d, i) {
      var candidates = '';
      current.forEach(function (device, j) {
        if (d.protocol !== device.Protocol || (d.match && d.match !== device.ID)) return;
        candidates += '<option value="' + j + '">本机 #' + (j + 1) + ' · ' + u.esc(device.Name) + '</option>';
      });
      html += '<fieldset class="mt-3"><legend>备份 #' + (i + 1) + ' · ' + d.protocol.toUpperCase() + '</legend>' +
        '<label class="field">目标设备<select id="backup-target-' + i + '"><option value="">' +
        (candidates ? '跳过此设备' : '无匹配设备，请先手动添加') + '</option>' + candidates + '</select></label>';
      if (Object.keys(d.options).length) html += choice('options-' + i, describeBackup(d.options));
      if (d.recording) {
        var policy = backupFields(d.recording, backupRecording);
        if (Object.keys(policy).length) html += choice('recording-' + i, describeBackup(policy));
        if (d.recording.periods) html += choice('periods-' + i, '替换停用的录像时段（0 为周日）' +
          d.recording.periods.map(function (p) { return '周 ' + p.days.join('、') + ' ' + p.start + '–' + p.end; }).join('，'));
      }
      if (d.models) html += choice('models-' + i, '追加检测项 ' + d.models.join('、'));
      html += '</fieldset>';
    });
    return html;
  }

  function backupSelection(modal, data, current) {
    function chosen(key) { return !!modal.querySelector('#backup-' + key)?.checked; }
    var seen = new Set(), rows = [];
    data.devices.forEach(function (d, i) {
      var index = modal.querySelector('#backup-target-' + i).value;
      if (index === '') return;
      var device = current[index];
      checkBackup(/^(0|[1-9]\d*)$/.test(index) && device && backupID(device.ID) && !seen.has(device.ID) &&
        d.protocol === device.Protocol && (!d.match || d.match === device.ID));
      seen.add(device.ID);
      var row = {device: device, label: '备份 #' + (i + 1) + ' → 本机 #' + (Number(index) + 1)};
      if (chosen('options-' + i) && Object.keys(d.options).length) row.options = d.options;
      if (d.recording) {
        var policy = chosen('recording-' + i) ? backupFields(d.recording, backupRecording) : {};
        if (d.recording.periods && chosen('periods-' + i)) policy.schedule = {enabled: false, periods: d.recording.periods};
        if (Object.keys(policy).length) row.policy = policy;
      }
      if (d.models && chosen('models-' + i)) row.models = d.models;
      if (row.options || row.policy || row.models) rows.push(row);
    });
    return {rows: rows, settings: chosen('settings') ? data.settings : {},
      confidence: chosen('confidence') ? data.algorithms?.confidence : undefined};
  }

  // PUT 会覆盖这些非指针字段。必须取自最新服务端快照，不能用文件或本地默认值补齐。
  function deviceBackupPatch(d, options) {
    var capabilities = {};
    checkBackup(backupBool(d.enabled) && backupBool(d.transcode_h264));
    ['ptz', 'audio', 'talk', 'record', 'events'].forEach(function (key) {
      checkBackup(backupBool(d.capabilities?.[key]));
      capabilities[key] = d.capabilities[key];
    });
    return Object.assign({protocol: d.protocol, enabled: d.enabled, transcode_h264: d.transcode_h264, capabilities: capabilities}, options);
  }

  function algorithmBackupPatch(current, selection, devices) {
    checkBackup(current?.enabled === false && backupConfidence(current.confidence) && current.action === 'notify');
    var targets = Object.create(null);
    function add(id, names) {
      var d = devices.find(function (item) { return item.id === id; });
      checkBackup(backupID(id) && d?.enabled === true && validBackupModels(names));
      checkBackup(d.capabilities?.audio === true || !names.some(function (m) { return m === 'local-cry' || m === 'local-sound'; }));
      targets[id] = Array.from(new Set((targets[id] || []).concat(names)));
    }
    var config = {enabled: false, action: 'notify', confidence: selection.confidence ?? current.confidence};
    if (current.targets != null) {
      checkBackup(backupObject(current.targets));
      Object.keys(current.targets).forEach(function (id) { add(id, current.targets[id]); });
    } else {
      // 保留旧版明确指定的设备。禁止把空设备列表展开到所有设备。
      var models = current.model ? current.model.split(',') : [];
      checkBackup(!models.length || validBackupModels(models));
      if (!selection.rows.some(function (row) { return row.models; })) {
        config.model = models.join(',');
        config.devices = current.devices;
        checkBackup(models.length && (!config.devices || config.devices.split(',').every(backupID)));
        return config;
      }
      if (current.devices) current.devices.split(',').forEach(function (id) { add(id, models); });
    }
    selection.rows.forEach(function (row) { if (row.models) add(row.device.ID, row.models); });
    config.targets = targets;
    return config;
  }

  async function restoreBackup(selection, active) {
    var api = CH.api, store = CH.store, rows = selection.rows, completed = 0, started = false;
    var stage = '读取当前配置';
    function guard() { checkBackup(active() && !CH.safety.stopped()); }
    function saved(result) {
      guard();
      checkBackup(result?.ok === true);
      completed++;
      return result.data;
    }
    try {
      guard();
      var prefs = selection.settings, globalRecord = {}, talk = {}, local = {};
      Object.keys(prefs).forEach(function (key) {
        if (key === 'retentionDays' || key === 'storageQuotaGB') globalRecord[key] = prefs[key];
        else if (key === 'talkVolume' || key === 'talkTimeoutSec') talk[key] = prefs[key];
        else local[key] = prefs[key];
      });
      var withRecord = Object.keys(globalRecord).length > 0;
      var withModels = selection.confidence !== undefined || rows.some(function (row) { return row.models; });
      var withPolicies = rows.some(function (row) { return row.options || row.policy; });
      if (!Object.keys(prefs).length && !rows.length && !withModels) {
        u.toast('请勾选恢复项目，并为设备选择目标', 'warn');
        return true;
      }
      // 写入前完成整批匹配和校验。服务端未提供跨接口事务，失败即停，不自动回滚其他管理员的操作。
      var [devices, policies, settings, algorithms] = await Promise.all([
        rows.length || withModels ? api.loadDevices() : [], withPolicies ? api.loadRecordPolicies() : [],
        withRecord ? api.loadSettings() : null, withModels ? api.loadAlgorithms() : null
      ]);
      guard();
      checkBackup(Array.isArray(devices) && Array.isArray(policies));
      var summary = [], risks = [];
      if (withRecord) {
        checkBackup(settings?.record && Number.isSafeInteger(settings.record.days) && Number.isSafeInteger(settings.record.max_gb));
        if (globalRecord.retentionDays < settings.record.days || globalRecord.storageQuotaGB < settings.record.max_gb) {
          risks.push('全局默认限制将降低，影响所有沿用默认限制的设备');
        }
      }
      if (Object.keys(prefs).length) summary.push('平台与本机 ' + describeBackup(prefs));
      stage = '核对目标设备及录像计划';
      rows.forEach(function (row) {
        var d = devices.find(function (item) { return item.id === row.device.ID; });
        checkBackup(d && d.protocol === row.device.Protocol && d.name === row.device.Name);
        var p = policies.find(function (item) { return item.deviceId === d.id; });
        var parts = [];
        if (row.options && Object.keys(row.options).some(function (key) { return row.options[key] !== d[key]; })) {
          checkBackup(p && !p.recording && !p.starting && !p.event_pending);
          row.patch = deviceBackupPatch(d, row.options);
          parts.push('更新设备并重新连接');
        }
        if (row.policy) {
          var policy = row.policy;
          checkBackup(p && (policy.profile !== 'sub' || !!d.sub_stream_url));
          checkBackup(!policy.schedule || p.schedule?.enabled === false);
          checkBackup(!(p.enabled && p.event_recording && p.event_window_enabled && !p.event_pre_seconds && policy.eventPreSeconds > 0));
          checkBackup(Number.isSafeInteger(p.retention_days) && Number.isSafeInteger(p.max_bytes));
          if (policy.retentionDays < p.retention_days || policy.quotaMB * 1048576 < p.max_bytes) risks.push(row.label + ' 的保留限制将降低');
          parts.push(describeBackup(backupFields(policy, backupRecording)));
          if (policy.schedule) parts.push('替换停用的时段');
        }
        if (row.models) parts.push('追加检测项 ' + row.models.join('、'));
        if (parts.length) summary.push(row.label + ' ' + parts.filter(Boolean).join('，'));
      });
      stage = '核对平台分析开关和设备能力';
      var algo = withModels && algorithmBackupPatch(algorithms, selection, devices);
      if (selection.confidence !== undefined) summary.push('全局检测阈值 ' + selection.confidence);
      if (!summary.length) { u.toast('所选设备选项与当前配置相同', 'ok'); return; }
      if (risks.length) summary.unshift(risks.join('，') + '，下一次清理可能永久删除旧录像。');
      if (!window.confirm(summary.join('\n') + '\n将逐项写入，失败时已保存的项目仍生效。确认恢复？')) return true;
      guard();
      started = true;
      if (withRecord) {
        stage = '保存全局录像限制';
        var response = saved(await api.saveSettings(globalRecord));
        var record = response?.[0]?.record;
        checkBackup(record && (globalRecord.retentionDays === undefined || record.days === globalRecord.retentionDays) &&
          (globalRecord.storageQuotaGB === undefined || record.max_gb === globalRecord.storageQuotaGB));
        store.updateSettings(globalRecord);
      }
      for (var row of rows) {
        var id = row.device.ID;
        if (row.patch) {
          stage = row.label + ' 更新设备';
          guard();
          saved(await api.updateDevice(id, row.patch));
        }
        if (row.policy) {
          stage = row.label + ' 保存录像计划';
          guard();
          var result = saved(await api.saveRecordPolicy(id, row.policy));
          checkBackup(result?.deviceId === id);
          var updated = CH.normalizeRecordPolicy(result);
          checkBackup(Object.keys(row.policy).every(function (key) {
            return key === 'schedule' ? updated.schedule?.enabled === false &&
              JSON.stringify(updated.schedule.periods) === JSON.stringify(row.policy.schedule.periods) : updated[key] === row.policy[key];
          }));
          store.set({recordPolicies: store.state.recordPolicies.map(function (p) { return p.deviceId === id ? updated : p; })}, 'storage');
        }
      }
      if (algo) {
        stage = '保存平台分析';
        guard();
        var config = saved(await api.saveAlgorithm(algo));
        checkBackup(config?.enabled === false && config.action === 'notify' && config.confidence === algo.confidence);
        CH.applyAlgorithm(config);
      }
      stage = '保存本机偏好';
      guard();
      if (Object.keys(talk).length) {
        store.saveTalkLimits(talk);
        completed++;
        var timeout = document.getElementById('set-timeout');
        if (timeout) timeout.value = store.state.settings.talkTimeoutSec;
      }
      if (Object.keys(local).length) { store.updateSettings(local); completed++; }
      if (rows.some(function (row) { return row.patch; })) {
        stage = '刷新设备列表';
        var list = await api.loadDevices();
        guard();
        checkBackup(Array.isArray(list));
        store.set({devices: list.map(CH.normalizeDevice)}, 'device');
      }
      u.toast('已恢复所选项目，地址和凭据保持不变。请手动核对录像与分析开关。', 'ok');
    } catch (_) {
      u.toast(stage + '未完成。' + (started ? '已收到 ' + completed + ' 项成功响应，请刷新核对，未继续写入。' :
        '未写入。请检查权限、设备状态、子码流、录像计划和平台分析开关。'), 'error');
    }
  }

  function mountBackup() {
    var download = document.getElementById('config-export');
    var choose = document.getElementById('config-import');
    var input = document.getElementById('config-import-file');
    if (download) download.onclick = function () {
      if (!CH.auth.isAdmin() || download.isConnected === false) return;
      try {
        var state = CH.store.state;
        if (state.storage?.loading || state.storage?.policiesUnavailable || state.backendError) {
          u.toast('数据尚未就绪，请刷新并等待录像策略加载完成', 'warn');
          return;
        }
        var data = readBackup(makeBackup(state));
        var blob = new Blob([JSON.stringify(data, null, 2)], {type: 'application/json'});
        checkBackup(!(blob.size > backupLimit));
        var link = document.createElement('a');
        link.href = URL.createObjectURL(blob);
        link.download = 'camera-hub-config.json';
        try { link.click(); } finally { URL.revokeObjectURL(link.href); }
        var mapping = document.getElementById('config-mapping');
        if (mapping) mapping.textContent = '仅在本页显示编号对应关系，请另记。' +
          (state.devices || []).map(function (d, i) { return '#' + (i + 1) + ' ' + d.Name; }).join('，') +
          '。常驻连接、录像与分析开关和设备能力需手动核对。';
      } catch (_) { u.toast('无法生成备份，请检查配置格式和大小', 'error'); }
    };
    if (!choose || !input) return;
    choose.onclick = function () {
      if (CH.auth.isAdmin() && !choose.disabled) input.click();
    };
    input.onchange = async function () {
      var file = input.files?.[0];
      input.value = '';
      if (!file || choose.disabled || !CH.auth.isAdmin()) return;
      var session = CH.api.getToken();
      function active() {
        return !!session && input.isConnected && CH.auth.isAdmin() && session === CH.api.getToken();
      }
      choose.disabled = true;
      try {
        checkBackup(active() && backupInteger(1, backupLimit)(file.size));
        var raw = await file.text();
        checkBackup(active() && raw.length <= backupLimit);
        var data = readBackup(JSON.parse(raw));
        var current = CH.store.state.devices.slice();
        u.openModal({
          title: '预览配置备份', confirmText: '核对所选项目', danger: false, tone: 'info',
          body: previewBackup(data, current),
          onConfirm: async function (modal) {
            if (!active()) return;
            var selection;
            try { selection = backupSelection(modal, data, current); }
            catch (_) { u.toast('目标设备无效或重复，请重新选择', 'error'); return true; }
            return restoreBackup(selection, function () { return active() && modal.isConnected; });
          }
        });
      } catch (_) { u.toast('无法导入，请选择不超过 1 MiB 且字段有效的 Camera Hub 配置备份', 'error'); }
      finally { choose.disabled = false; }
    };
  }

  CH.router.register('settings', { title: '设置', render: render, mount: mount, unmount: function () {
    if (closeGallery) closeGallery();
    closeGallery = null;
  } });
})(window);
