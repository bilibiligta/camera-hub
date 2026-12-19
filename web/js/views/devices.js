/* 设备列表：四类协议、在线状态、能力标签 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var filter = 'all';
  var keyword = '';

  function caps(d) {
    var list = [];
    Object.keys(d.Capabilities || {}).forEach(function (k) {
      if (d.Capabilities[k]) list.push({ key: k, label: CH.store.CAP_LABELS[k] || k });
    });
    return list;
  }

  function deviceCard(d, compact) {
    var online = d.Online && d.Enabled;
    var capList = caps(d);
    var actions =
      '<a class="button button-sm button-primary" href="#/preview" data-preview="' + CH.ui.esc(d.ID) + '">' +
        CH.icon('play') + '实时画面</a>';
    if (d.Capabilities.PTZ) {
      actions += '<a class="button button-sm" href="#/ptz" data-ptz="' + CH.ui.esc(d.ID) + '">' +
        CH.icon('up') + '云台</a>';
    }
    if (d.Capabilities.Talk) {
      actions += '<a class="button button-sm" href="#/preview" data-talk="' + CH.ui.esc(d.ID) + '">' +
        CH.icon('mic') + '对讲</a>';
    }
    if (!compact) {
      actions += '<button class="button button-sm" type="button" data-audio="' + CH.ui.esc(d.ID) + '">' +
        CH.icon(d.AudioEnabled ? 'volume' : 'volumeOff') + (d.AudioEnabled ? '关闭声音' : '打开声音') + '</button>';
    }

    return '<article class="card device-card' + (online ? '' : ' is-offline') + '" data-device-card="' + CH.ui.esc(d.ID) + '">' +
      '<div class="device-top">' +
        '<span class="device-thumb">' + CH.icon('camera') + '</span>' +
        '<div style="min-width:0;flex:1">' +
          '<h3 class="device-name">' + CH.ui.esc(d.Name) + '</h3>' +
          '<div class="device-id">' + CH.ui.esc(d.ID) + '</div>' +
        '</div>' + CH.ui.statusBadge(d) +
      '</div>' +
      '<div class="device-meta">' +
        '<span class="badge badge-primary">' + CH.ui.esc(CH.store.PROTOCOL_LABELS[d.Protocol] || d.Protocol) + '</span>' +
        '<span class="badge">' + (d.Enabled ? '已启用' : '已停用') + '</span>' +
      '</div>' +
      '<div class="cap-list">' + (capList.length
        ? capList.map(function (c) { return '<span class="badge badge-info">' + c.label + '</span>'; }).join('')
        : '<span class="badge">无附加能力</span>') + '</div>' +
      (compact ? '' : '<dl class="key-value"><dt>主码流</dt><dd>' + CH.ui.esc(d.StreamURL) + '</dd>' +
        '<dt>子码流</dt><dd>' + CH.ui.esc(d.SubStreamURL) + '</dd></dl>') +
      '<div class="device-actions">' + actions + '</div>' +
    '</article>';
  }

  function render() {
    var s = CH.store.state;
    var protocols = ['all', 'gb28181', 'rtsp', 'onvif', 'xiaomi'];
    var labels = { all: '全部', gb28181: 'GB28181', rtsp: 'RTSP', onvif: 'ONVIF', xiaomi: '小米' };
    var chips = protocols.map(function (p) {
      return '<button class="button button-sm" type="button" data-filter="' + p + '" aria-pressed="' +
        (filter === p) + '">' + labels[p] + '</button>';
    }).join('');

    var list = s.devices.filter(function (d) {
      var matchProtocol = filter === 'all' || d.Protocol === filter;
      var matchWord = !keyword || (d.Name + ' ' + d.ID).toLowerCase().indexOf(keyword.toLowerCase()) >= 0;
      return matchProtocol && matchWord;
    });

    return CH.ui.pageHead('设备列表',
      '共 ' + s.devices.length + ' 台，覆盖 GB28181 / RTSP / ONVIF / 小米四类协议。',
      '<span class="badge badge-ok badge-dot">' + s.devices.filter(function (d) { return d.Online; }).length + ' 台在线</span>') +
      '<div class="card card-pad">' +
        '<div class="row"><div class="field-inline" style="flex:1">' +
          '<div class="field" style="max-width:260px"><label for="device-search">搜索设备</label>' +
          '<input id="device-search" type="search" placeholder="按名称或占位 ID 搜索" value="' + CH.ui.esc(keyword) + '"></div>' +
        '</div><div class="row" id="filter-chips">' + chips + '</div></div>' +
      '</div>' +
      '<div class="section-title">设备（' + list.length + '）</div>' +
      (list.length ? '<div class="grid grid-auto">' + list.map(function (d) { return deviceCard(d, false); }).join('') + '</div>'
        : CH.ui.emptyState('没有匹配的设备', '换个协议或关键词试试', 'search')) +
      '<div class="mt-4">' + CH.ui.noteBox(
        '所有设备 ID 与流地址均为<strong>占位符</strong>；接入真实设备时请在后端配置中替换，本界面不保存任何地址或凭据。', 'info') + '</div>';
  }

  function selectDevice(id, target) {
    CH.store.set({ selectedDeviceId: id, talkActiveDeviceId: null }, 'device');
    if (target === 'ptz') CH.router.go('ptz');
    else CH.router.go('preview');
  }

  function mount() {
    document.querySelectorAll('[data-filter]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        filter = btn.getAttribute('data-filter');
        CH.router.render();
      });
    });
    var search = document.getElementById('device-search');
    if (search) {
      search.addEventListener('input', function () {
        keyword = search.value;
        var cards = document.querySelectorAll('[data-device-card]');
        cards.forEach(function (card) {
          var id = card.getAttribute('data-device-card');
          var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
          var show = d && (filter === 'all' || d.Protocol === filter) &&
            (!keyword || (d.Name + ' ' + d.ID).toLowerCase().indexOf(keyword.toLowerCase()) >= 0);
          card.hidden = !show;
        });
      });
    }
    document.querySelectorAll('[data-preview]').forEach(function (a) {
      a.addEventListener('click', function (e) { e.preventDefault(); selectDevice(a.getAttribute('data-preview'), 'preview'); });
    });
    document.querySelectorAll('[data-ptz]').forEach(function (a) {
      a.addEventListener('click', function (e) { e.preventDefault(); selectDevice(a.getAttribute('data-ptz'), 'ptz'); });
    });
    document.querySelectorAll('[data-talk]').forEach(function (a) {
      a.addEventListener('click', function (e) { e.preventDefault(); selectDevice(a.getAttribute('data-talk'), 'preview'); });
    });
    document.querySelectorAll('[data-audio]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var id = btn.getAttribute('data-audio');
        if (!CH.auth.requireAdmin('切换设备声音')) return;
        var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
        var next = !d.AudioEnabled;
        CH.api.audio(id, next).then(function (res) {
          if (!res.ok) {
            CH.ui.toast('声音设置失败：' + (res.error || '未知错误'), 'error');
            return;
          }
          d.AudioEnabled = next;
          CH.store.emit('device');
          CH.ui.toast((res.demo ? '演示模式：' : '') + (next ? '已打开声音' : '已关闭声音'), next ? 'ok' : 'warn');
          CH.router.render();
        });
      });
    });
  }

  CH.deviceCard = deviceCard;
  CH.router.register('devices', { title: '设备', render: render, mount: mount });
})(window);
