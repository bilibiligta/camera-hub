/* 录像管理：总开关、每设备独立策略、录像计划、回放列表、存储占用 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;
  var DAY_LABELS = ['日', '一', '二', '三', '四', '五', '六'];

  function policyFor(id) {
    var s = CH.store.state;
    var p = s.recordPolicies.find(function (x) { return x.deviceId === id; });
    if (!p) {
      p = { deviceId: id, enabled: false, retentionDays: 14, quotaMB: 51200, usedMB: 0 };
      s.recordPolicies.push(p);
    }
    return p;
  }

  function quotaInputValue(mb) {
    return mb >= 1024 && mb % 1024 === 0 ? { value: mb / 1024, unit: 'GB' } : { value: mb, unit: 'MB' };
  }

  function unitMultiplier(unit) { return unit === 'GB' ? 1024 : 1; }

  function usageClass(pct) { return pct >= 90 ? ' is-danger' : pct >= 75 ? ' is-warn' : ''; }

  function render() {
    var s = CH.store.state;
    var isAdmin = CH.auth.isAdmin();
    var stopped = CH.safety.stopped();
    var locked = stopped || !isAdmin;
    s.devices.forEach(function (d) { policyFor(d.ID); });

    var totalQuotaMB = s.recordPolicies.reduce(function (sum, p) { return sum + p.quotaMB; }, 0);
    var totalUsedMB = s.recordPolicies.reduce(function (sum, p) { return sum + p.usedMB; }, 0);
    var totalPct = Math.round(totalUsedMB / (totalQuotaMB || 1) * 100);

    var policyRows = s.devices.map(function (d) {
      var p = policyFor(d.ID);
      var q = quotaInputValue(p.quotaMB);
      var pct = Math.round(p.usedMB / (p.quotaMB || 1) * 100);
      var id = u.esc(d.ID);
      return '<tr>' +
        '<td><strong>' + u.esc(d.Name) + '</strong><div class="field-hint">' + id + '</div></td>' +
        '<td>' + u.switchHTML('policy-enabled-' + id, '启用', p.enabled && !stopped, '', locked) + '</td>' +
        '<td><div class="field-inline"><input class="policy-input" type="number" min="1" max="365" step="1" ' +
          'value="' + p.retentionDays + '" data-policy-days="' + id + '" aria-label="' + u.esc(d.Name) + ' 保留天数"' +
          (locked ? ' disabled' : '') + '><span class="small muted">天</span></div></td>' +
        '<td><div class="field-inline">' +
          '<input class="policy-input" type="number" min="1" max="10240" step="1" value="' + q.value + '" ' +
            'data-policy-quota="' + id + '" aria-label="' + u.esc(d.Name) + ' 容量上限"' + (locked ? ' disabled' : '') + '>' +
          '<select class="policy-unit" data-policy-unit="' + id + '" aria-label="' + u.esc(d.Name) + ' 容量单位"' +
            (locked ? ' disabled' : '') + '>' +
            '<option value="MB"' + (q.unit === 'MB' ? ' selected' : '') + '>MB</option>' +
            '<option value="GB"' + (q.unit === 'GB' ? ' selected' : '') + '>GB</option>' +
          '</select></div></td>' +
        '<td>' +
          '<div class="small mono nowrap">' + u.fmtSize(p.usedMB) + ' / ' + u.fmtSize(p.quotaMB) + '</div>' +
          '<div class="progress' + usageClass(pct) + '" style="margin-top:6px"><span style="width:' + Math.min(pct, 100) + '%"></span></div>' +
          '<div class="field-hint">' + pct + '% · ' + (p.enabled ? '策略启用' : '策略停用') + '</div>' +
        '</td>' +
      '</tr>';
    }).join('');

    var policyCard =
      '<section class="card">' +
        '<div class="card-head"><h2>每台设备录像策略</h2>' +
          '<span class="sub">保留天数 / 容量上限 / 启用状态独立配置</span></div>' +
        '<div class="table-wrap"><table class="data-table">' +
          '<thead><tr><th>设备</th><th>启用</th><th>保留天数</th><th>容量上限</th><th>当前占用</th></tr></thead>' +
          '<tbody>' + policyRows + '</tbody>' +
        '</table></div>' +
        '<div class="card-foot">' +
          (stopped ? '执行器已停用：所有设备录像策略暂停，配置仍可查看。'
            : isAdmin ? '修改后自动保存；超限按设备独立上限循环覆盖，不会挤占其他设备配额。'
            : '仅查看：策略修改需管理员解锁。') +
        '</div>' +
      '</section>';

    var statusCard =
      '<section class="card card-pad">' +
        '<div class="row-between"><h2 style="margin:0;font-size:15px">录像总开关</h2>' +
          (stopped || !s.settings.recordEnabled ? '<span class="badge badge-warn">已关闭</span>' : '<span class="badge badge-ok">运行中</span>') +
        '</div>' +
        '<div class="mt-3">' + u.switchHTML('record-master', '允许录像',
          s.settings.recordEnabled && !stopped, '管理员操作 · 停用优先', stopped || !isAdmin) + '</div>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '默认不录制音频。对讲音频与画面分开管理，开启音频录制需单独授权与显著提示；当前状态：<strong>不录制音频</strong>。',
          'warn', '音频录制说明') +
          '<span class="small muted"> 音频录制说明</span></div>' +
      '</section>';

    var storageCard =
      '<section class="card card-pad storage-card">' +
        '<h2 style="margin:0;font-size:15px">存储空间占用</h2>' +
        '<div class="storage-value">' + u.fmtSize(totalUsedMB) +
          ' <small class="muted" style="font-size:13px">/ 策略合计 ' + u.fmtSize(totalQuotaMB) + '</small></div>' +
        '<div class="progress' + usageClass(totalPct) + '"><span style="width:' + Math.min(totalPct, 100) + '%"></span></div>' +
        '<div class="storage-bar-labels"><span>合计已用 ' + totalPct + '%</span><span>' + s.recordPolicies.length + ' 台设备独立配额</span></div>' +
        '<dl class="key-value mt-3">' +
          '<dt>存储路径</dt><dd class="mono">' + u.esc(s.settings.recordingPath) + '</dd>' +
          '<dt>挂载方式</dt><dd>部署层挂载本地目录</dd>' +
          '<dt>后端汇总</dt><dd>' + s.storage.usedGB + ' GB / ' + s.storage.quotaGB + ' GB</dd>' +
          '<dt>音频留存</dt><dd>默认关闭</dd>' +
        '</dl>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '存储路径可在设置页修改；由部署层把局域网 NAS 挂载为本地目录后填写本地路径，界面不保存 NAS 地址、账号或口令，录像数据不上传云端。', '', '存储说明') +
          '<span class="small muted"> 存储说明</span></div>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '每台设备按自己的保留天数与容量上限循环覆盖；删除需显式确认。', 'warn', '保留策略说明') +
          '<span class="small muted"> 保留策略说明</span></div>' +
      '</section>';

    var plans = s.recordPlans.map(function (p) {
      var d = s.devices.find(function (x) { return x.ID === p.deviceId; });
      var pills = DAY_LABELS.map(function (label, idx) {
        return '<button class="day-pill" type="button" data-plan="' + u.esc(p.deviceId) + '" data-day="' + idx + '" ' +
          'aria-pressed="' + (p.days.indexOf(idx) >= 0) + '"' + (isAdmin ? '' : ' disabled') + '>' + label + '</button>';
      }).join('');
      return '<div class="plan-row">' +
        '<div><strong>' + u.esc(d ? d.Name : '占位设备') + '</strong>' +
          '<div class="field-hint">' + u.esc(p.start) + ' – ' + u.esc(p.end) + '</div></div>' +
        '<div class="day-pills">' + pills + '</div>' +
        u.switchHTML('plan-' + u.esc(p.deviceId), '启用', p.enabled, '', !isAdmin) +
      '</div>';
    }).join('');

    var planCard =
      '<section class="card">' +
        '<div class="card-head"><h2>录像计划</h2><span class="sub">按设备设置星期与时段</span></div>' +
        '<div class="card-pad" style="padding-top:4px">' + plans + '</div>' +
      '</section>';

    var rows = s.recordings.map(function (r) {
      var d = s.devices.find(function (x) { return x.ID === r.DeviceID; });
      return '<div class="event-item">' +
        '<span class="replay-thumb">' + CH.icon('play') + '</span>' +
        '<div class="event-main">' +
          '<div class="event-title">' + u.esc(d ? d.Name : '占位设备') + ' · ' + u.esc(r.Source) + '</div>' +
          '<div class="event-desc">' + u.fmtDateTime(r.Start) + ' – ' + u.fmtTime(r.End) + ' · ' + u.fmtSize(r.SizeMB) + '</div>' +
          '<div class="row mt-2">' +
            '<button class="button button-sm" type="button" data-replay="' + u.esc(r.ID) + '">' + CH.icon('play') + '回放</button>' +
            '<button class="button button-sm" type="button" data-download="' + u.esc(r.ID) + '">' + CH.icon('download') + '导出</button>' +
            '<button class="button button-sm" type="button" data-delete="' + u.esc(r.ID) + '"' + (isAdmin ? '' : ' disabled') + '>' +
              CH.icon('trash') + '删除</button>' +
          '</div>' +
        '</div>' +
      '</div>';
    }).join('');

    return u.pageHead('录像管理',
      '每台设备独立策略；存储路径为本地挂载目录，数据不上传云端。') +
      '<div class="grid" style="grid-template-columns:minmax(0,1fr) 300px;align-items:start" id="record-grid">' +
        '<div>' + policyCard +
          '<div class="section-title">录像计划</div>' + planCard +
          '<div class="section-title">回放列表</div>' +
          '<section class="card"><div class="event-feed">' + rows + '</div></section>' +
        '</div>' +
        '<div>' + statusCard + '<div class="mt-4">' + storageCard + '</div></div>' +
      '</div>';
  }

  function savePolicy(id, patch, message) {
    if (!CH.auth.requireAdmin('修改录像策略')) { CH.router.render(); return; }
    var p = policyFor(id);
    CH.api.saveRecordPolicy(id, Object.assign({}, p, patch)).then(function (res) {
      if (!res.ok) {
        CH.ui.toast('录像策略保存失败：' + (res.error || '未知错误'), 'error');
        return;
      }
      Object.assign(p, patch);
      CH.store.emit('records');
      CH.ui.toast((res.demo ? '演示模式：' : '') + message, 'ok');
      CH.router.render();
    });
  }

  function mount() {
    var grid = document.getElementById('record-grid');
    if (grid && window.innerWidth < 1100) grid.style.gridTemplateColumns = '1fr';

    var master = document.getElementById('record-master');
    if (master) master.addEventListener('change', function () {
      var next = master.checked;
      if (!CH.auth.requireAdmin('修改录像开关')) { master.checked = !next; return; }
      CH.api.saveSettings({ recordEnabled: next }).then(function (res) {
        if (!res.ok) {
          CH.ui.toast('录像总开关保存失败：' + (res.error || '未知错误'), 'error');
          CH.router.render();
          return;
        }
        CH.store.updateSettings({ recordEnabled: next });
        CH.ui.toast((res.demo ? '演示模式：' : '') + (next ? '录像已启用' : '录像已停用'), next ? 'ok' : 'warn');
        CH.router.render();
      });
    });

    document.querySelectorAll('[data-policy-days]').forEach(function (input) {
      input.addEventListener('change', function () {
        var id = input.getAttribute('data-policy-days');
        var days = Math.max(1, Math.min(365, Number(input.value) || 14));
        savePolicy(id, { retentionDays: days }, '保留天数设为 ' + days + ' 天');
      });
    });

    document.querySelectorAll('[data-policy-quota]').forEach(function (input) {
      input.addEventListener('change', function () {
        var id = input.getAttribute('data-policy-quota');
        var unit = document.querySelector('[data-policy-unit="' + id + '"]');
        var mult = unitMultiplier(unit ? unit.value : 'MB');
        var quotaMB = Math.max(1, Math.round((Number(input.value) || 1) * mult));
        savePolicy(id, { quotaMB: quotaMB }, '容量上限设为 ' + u.fmtSize(quotaMB));
      });
    });

    document.querySelectorAll('[data-policy-unit]').forEach(function (select) {
      select.addEventListener('change', function () {
        var id = select.getAttribute('data-policy-unit');
        var input = document.querySelector('[data-policy-quota="' + id + '"]');
        var p = policyFor(id);
        var newMult = unitMultiplier(select.value);
        if (input) input.value = Math.max(1, Math.round(p.quotaMB / newMult));
        savePolicy(id, { quotaMB: p.quotaMB }, '容量单位切换为 ' + select.value);
      });
    });

    document.querySelectorAll('[id^="policy-enabled-"]').forEach(function (sw) {
      sw.addEventListener('change', function () {
        var id = sw.id.replace(/^policy-enabled-/, '');
        if (!CH.auth.requireAdmin('修改设备录像策略')) { sw.checked = !sw.checked; return; }
        savePolicy(id, { enabled: sw.checked }, sw.checked ? '该设备录像策略已启用' : '该设备录像策略已停用');
      });
    });

    document.querySelectorAll('[data-plan]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        if (!CH.auth.requireAdmin('修改录像计划')) return;
        var id = btn.getAttribute('data-plan');
        var day = Number(btn.getAttribute('data-day'));
        var plan = CH.store.state.recordPlans.find(function (p) { return p.deviceId === id; });
        var days = plan.days.slice();
        var idx = days.indexOf(day);
        if (idx >= 0) days.splice(idx, 1); else days.push(day);
        CH.api.saveRecordPlan(id, Object.assign({}, plan, { days: days })).then(function (res) {
          if (!res.ok) {
            CH.ui.toast('录像计划保存失败：' + (res.error || '未知错误'), 'error');
            return;
          }
          plan.days = days;
          CH.store.emit('records');
          CH.ui.toast((res.demo ? '演示模式：' : '') +
            '设备策略已更新；星期时段仅为本机界面偏好，后端暂不保存', 'ok');
          CH.router.render();
        });
      });
    });

    document.querySelectorAll('[id^="plan-"]').forEach(function (sw) {
      if (!sw.id.startsWith('plan-')) return;
      sw.addEventListener('change', function () {
        if (!CH.auth.requireAdmin('修改录像计划')) { sw.checked = !sw.checked; return; }
        var id = sw.id.replace(/^plan-/, '');
        var plan = CH.store.state.recordPlans.find(function (p) { return p.deviceId === id; });
        CH.api.saveRecordPlan(id, Object.assign({}, plan, { enabled: sw.checked })).then(function (res) {
          if (!res.ok) {
            CH.ui.toast('录像计划保存失败：' + (res.error || '未知错误'), 'error');
            CH.router.render();
            return;
          }
          plan.enabled = sw.checked;
          CH.store.emit('records');
          CH.ui.toast((res.demo ? '演示模式：' : '') + (sw.checked ? '计划已启用' : '计划已停用'), 'warn');
          CH.router.render();
        });
      });
    });

    document.querySelectorAll('[data-replay]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        CH.ui.toast('回放播放器占位：后端提供本地录像地址后在此处加载，不访问外部服务', 'warn');
      });
    });
    document.querySelectorAll('[data-download]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        CH.ui.toast('导出占位：仅从本机录像目录导出，不上传任何数据', 'warn');
      });
    });
    document.querySelectorAll('[data-delete]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        if (!CH.auth.requireAdmin('删除录像')) return;
        var id = btn.getAttribute('data-delete');
        CH.ui.confirm({
          title: '删除这段录像？',
          message: '删除后无法恢复，请确认不再需要这段本地录像。',
          confirmText: '确认删除',
          onConfirm: function () {
            return CH.api.deleteRecording(id).then(function (res) {
              if (!res.ok) {
                CH.ui.toast('删除失败：' + (res.error || '未知错误'), 'error');
                return;
              }
              CH.store.state.recordings = CH.store.state.recordings.filter(function (r) { return r.ID !== id; });
              CH.store.emit('records');
              CH.ui.toast(res.demo ? '演示模式：界面已移除该条记录' : '录像已删除', 'warn');
              CH.router.render();
            });
          }
        });
      });
    });
  }

  CH.router.register('recording', { title: '录像管理', render: render, mount: mount });
})(window);
