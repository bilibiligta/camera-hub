/* 总览：家人第一眼看到的内容 + 执行器状态提示（无顶栏全局停用按钮） */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  function render() {
    var s = CH.store.state;
    var u = CH.ui;
    var safetyStopped = CH.safety.stopped();
    var online = s.devices.filter(function (d) { return d.Online && d.Enabled; }).length;
    var dayAgo = Date.now() - 86400000;
    var todayEvents = s.events.filter(function (e) { return new Date(e.Timestamp).getTime() >= dayAgo; }).length;
    var storagePct = Math.round(s.storage.usedGB / s.storage.quotaGB * 100);

    var stats =
      '<div class="stat-grid">' +
        statTile('camera', '在线设备', online + ' <small>/ ' + s.devices.length + ' 台</small>', '四类协议统一接入') +
        statTile('bell', '近 24 小时事件', String(todayEvents) + ' <small>条</small>', '仅提醒，需人工确认') +
        statTile('shield', '执行器状态', safetyStopped ? '已停用' : '人工可控', safetyStopped ? '可在设置页恢复' : '云台按住才动 · 对讲按压发声') +
        statTile('storage', '录像占用', storagePct + '<small>%</small>', s.storage.usedGB + ' GB / ' + s.storage.quotaGB + ' GB') +
      '</div>';

    var safetyCard =
      '<section class="card card-pad">' +
        '<div class="row-between">' +
          '<div><h2 style="margin:0;font-size:16px">执行器使用说明</h2>' +
          '<p class="muted small" style="margin:4px 0 0">云台按住才动、松开即停；对讲按住说话、松开结束。</p></div>' +
          (safetyStopped ? '<span class="badge badge-danger badge-dot">已停用</span>' : '<span class="badge badge-ok">人工可控</span>') +
        '</div>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '算法事件<strong>只会提醒</strong>，不会自动转动云台或发起对讲。' +
          '如需停用全部执行器，请到 设置页（管理员）。', '', '执行器说明') +
          '<span class="small muted"> 执行器说明</span></div>' +
        '<div class="mt-3">' + CH.ui.infoHint(
          '<strong>平台不是唯一访问路径：</strong>厂商客户端与本地 RTSP 始终可正常使用，平台停用不影响摄像头本体。', 'warn', '访问路径说明') +
          '<span class="small muted"> 访问路径说明</span></div>' +
      '</section>';

    var babyCard =
      '<section class="card card-pad mt-4">' +
        '<div class="row" style="align-items:flex-start">' +
          '<span class="modal-icon is-warn" style="width:34px;height:34px;flex:none">' + CH.icon('baby') + '</span>' +
          '<div><h2 style="margin:0;font-size:14.5px">婴儿监测 · 仅提醒 ' +
          CH.ui.infoHint('算法提醒不是安全保证，不可无人值守依赖。所有提醒请人工查看确认。', 'warn', '婴儿监测安全说明') +
          '</h2>' +
          '<p class="muted small" style="margin:4px 0 0">' +
          '<a href="#/baby" style="color:var(--primary);font-weight:700">查看声明与设置 →</a></p></div>' +
        '</div>' +
      '</section>';

    var recent = s.events.slice(0, 5).map(function (e) {
      var t = CH.store.eventType(e.Type);
      return '<div class="event-item">' +
        '<span class="event-icon">' + CH.icon(t ? t.icon : 'bell') + '</span>' +
        '<div class="event-main"><div class="event-title">' + (t ? t.label : e.Type) + '</div>' +
        '<div class="event-desc">请人工查看确认 · ' + u.esc(deviceName(e.DeviceID)) + '</div></div>' +
        '<time class="event-time">' + u.fmtDateTime(e.Timestamp) + '</time></div>';
    }).join('');

    var layout =
      '<div class="grid" style="grid-template-columns:minmax(0,1fr) 320px;align-items:start" id="overview-grid">' +
        '<div>' + stats +
          '<div class="section-title">常用设备</div>' +
          '<div class="grid grid-auto">' + s.devices.map(function (d) { return CH.deviceCard(d, true); }).join('') + '</div>' +
          '<div class="section-title">最近提醒</div>' +
          '<section class="card"><div class="event-feed">' + recent + '</div></section>' +
        '</div>' +
        '<div>' + safetyCard + babyCard + '</div>' +
      '</div>';

    return u.pageHead('家里的事，一眼看清',
      '常用设备与提醒都在这里；云台按住才动、松开即停，算法只提醒不动作。',
      '<a class="button" href="#/devices">' + CH.icon('grid') + '管理设备</a>' +
      '<a class="button button-primary" href="#/preview">' + CH.icon('play') + '看实时画面</a>') + layout;
  }

  function deviceName(id) {
    var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
    return d ? d.Name : '占位设备';
  }

  function statTile(icon, label, value, foot) {
    return '<section class="card stat-tile">' +
      '<div class="stat-label">' + CH.icon(icon) + '<span>' + label + '</span></div>' +
      '<div class="stat-value">' + value + '</div>' +
      '<div class="stat-foot">' + CH.ui.infoHint(foot, '', label + ' 说明') + '</div></section>';
  }

  function mount() {
    var grid = document.getElementById('overview-grid');
    if (grid && window.innerWidth < 1100) grid.style.gridTemplateColumns = '1fr';
  }

  CH.router.register('overview', { title: '总览', render: render, mount: mount });
})(window);
