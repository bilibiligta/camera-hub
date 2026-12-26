/* 总览：家人第一眼看到的内容 + 执行器状态提示（无顶栏全局停用按钮） */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  var subscriptions = [];

  function statsHTML() {
    var s = CH.store.state;
    var inputs = 0, readers = 0;
    s.devices.forEach(function (d) {
      if (!d.Enabled || d.Protocol === 'xiaomi') return;
      inputs += d.MediaInputs || 0;
      readers += d.MediaReaders || 0;
    });
    var dayAgo = Date.now() - 86400000;
    var todayEvents = s.events.filter(function (e) { return new Date(e.Timestamp).getTime() >= dayAgo; }).length;
    var mb = s.storage.usedGB * 1024;
    var size = mb > 0 && mb < 1 ? Math.max(1, Math.round(mb * 1024)) + ' KB' : CH.ui.fmtSize(mb);
    return statTile('camera', '原生取流', inputs + ' <small>路 · ' + readers + ' 个读取端</small>') +
        statTile('bell', '近 24 小时事件', String(todayEvents) + ' <small>条</small>', '仅提醒，需人工确认') +
        '<a class="card stat-tile recording-link" href="#/recording"><div class="stat-label">' + CH.icon('play') + '本地录像</div><div class="stat-value">查看录像 →</div></a>' +
        statTile('storage', '录像目录占用', s.storage.loading ? '统计中' : s.storage.available ? size : '暂无统计',
          '录像目录下所有分片的大小，单台设备的容量上限见录像管理。');
  }

  function recentHTML() {
    return CH.store.state.events.slice(0, 5).map(CH.eventItem).join('') ||
      CH.ui.emptyState('暂无事件', '收到事件后会自动更新。', 'bell');
  }

  function render() {
    var s = CH.store.state;
    var u = CH.ui;
    var stats = '<div class="stat-grid" id="overview-stats">' + statsHTML() + '</div>';

    return '<div class="row hub-actions"><a class="button" href="#/devices">' + CH.icon('grid') + '管理设备</a>' +
      '<a class="button button-primary" href="#/preview">' + CH.icon('play') + '看实时画面</a></div>' +
      stats + '<div class="grid" id="overview-grid"><div><div class="section-title">常用设备</div>' +
      '<div class="grid grid-auto">' + s.devices.map(function (d) { return CH.deviceCard(d, true); }).join('') + '</div></div>' +
      '<aside><div class="section-title">最近提醒 <a href="#/events" class="small">查看全部 →</a></div>' +
      '<section class="card"><div class="event-feed" id="overview-recent">' + recentHTML() + '</div></section></aside></div>';
  }

  function statTile(icon, label, value, foot) {
    return '<section class="card stat-tile">' +
      '<div class="stat-label">' + CH.icon(icon) + '<span>' + label + '</span></div>' +
      '<div class="stat-value">' + value + '</div>' +
      '</section>';
  }

  function mount() {
    var recent = document.getElementById('overview-recent');
    var stats = document.getElementById('overview-stats');
    subscriptions.push(CH.store.subscribe('events', function () {
      recent.innerHTML = recentHTML();
      stats.innerHTML = statsHTML();
    }));
    subscriptions.push(CH.store.subscribe('storage', function () { stats.innerHTML = statsHTML(); }));
    subscriptions.push(CH.store.subscribe('media', function () { stats.innerHTML = statsHTML(); }));
  }

  function unmount() {
    subscriptions.forEach(function (off) { off(); });
    subscriptions = [];
  }

  CH.router.register('overview', { title: '总览', render: render, mount: mount, unmount: unmount });
})(window);
