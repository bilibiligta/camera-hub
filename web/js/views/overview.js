/* 总览：家人第一眼看到的内容 + 安全停入口 */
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
        statTile('shield', '当前安全态', safetyStopped ? '已停用' : '控制可用', safetyStopped ? '云台 / 对讲 / 录像已停' : '可在设置中逐项关闭') +
        statTile('storage', '录像占用', storagePct + '<small>%</small>', s.storage.usedGB + ' GB / ' + s.storage.quotaGB + ' GB') +
      '</div>';

    var safetyCard =
      '<section class="card card-pad">' +
        '<div class="row-between">' +
          '<div><h2 style="margin:0;font-size:16px">一键安全停</h2>' +
          '<p class="muted small" style="margin:4px 0 0">遇到异常时，任何人都能在这里立即停用控制。</p></div>' +
          (safetyStopped ? '<span class="badge badge-danger badge-dot">已停用</span>' : '<span class="badge badge-ok">控制可用</span>') +
        '</div>' +
        '<button class="button button-danger button-lg mt-4" id="overview-stop" type="button" style="width:100%">' +
          CH.icon('stop') + (safetyStopped ? '当前已安全停（再次确认可查看说明）' : '立即停用云台 / 对讲 / 录像') +
        '</button>' +
        '<button class="button mt-2" id="overview-restore" type="button" style="width:100%">' +
          CH.icon('lock') + '恢复安全默认（管理员）' +
        '</button>' +
        '<div class="mt-3">' + u.noteBox(
          '<strong>平台不是唯一访问路径：</strong>停用只影响本平台的云台、对讲和录像，' +
          '摄像头厂商客户端与本地 RTSP 仍可正常使用。', 'warn') + '</div>' +
      '</section>';

    var babyCard =
      '<section class="card card-pad mt-4">' +
        '<div class="row" style="align-items:flex-start">' +
          '<span class="modal-icon is-warn" style="width:34px;height:34px;flex:none">' + CH.icon('baby') + '</span>' +
          '<div><h2 style="margin:0;font-size:14.5px">婴儿监测 · 仅提醒</h2>' +
          '<p class="muted small" style="margin:4px 0 0">算法提醒不是安全保证，不可无人值守依赖。' +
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
      '常用设备与提醒都在这里；异常时右上角「一键安全停」随时可用。',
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
      '<div class="stat-foot">' + foot + '</div></section>';
  }

  function mount() {
    document.getElementById('overview-stop').addEventListener('click', CH.safety.stop);
    document.getElementById('overview-restore').addEventListener('click', CH.safety.restore);
    var grid = document.getElementById('overview-grid');
    if (grid && window.innerWidth < 1100) grid.style.gridTemplateColumns = '1fr';
  }

  CH.router.register('overview', { title: '总览', render: render, mount: mount });
})(window);
