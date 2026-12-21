/* 本地分析。服务端返回的检测事件与外部哭声提醒分开展示。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;
  var subscriptions = [];
  var MODELS = [
    { key: 'local-motion', label: '移动侦测 · 灰度帧差' },
    { key: 'local-sound', label: '声音检测 · 音量变化' }
  ];

  function resultList() {
    var events = CH.store.state.events;
    var local = events.filter(CH.localDetection);
    var cries = events.filter(function (e) { return e.Type === 'baby_cry'; });
    return '<section class="card"><div class="card-head"><h2>本地检测结果</h2><span class="sub">' +
      local.length + ' 条</span></div><div class="event-feed">' +
      (local.length ? local.map(CH.eventItem).join('') :
        u.emptyState('暂无本地检测结果', '检测得分达到阈值后，移动或声音事件会在这里显示。', 'bell')) +
      '</div></section>' +
      (cries.length ? '<section class="card mt-4"><div class="card-head"><h2>外部哭声提醒</h2></div>' +
        '<div class="event-feed">' + cries.map(CH.eventItem).join('') + '</div></section>' : '');
  }

  function statusHTML() {
    var s = CH.store.state, settings = s.settings;
    var model = MODELS.find(function (m) { return m.key === settings.algorithmModel; });
    var status = '本地分析已关闭';
    if (settings.algorithmUnavailable) status = '未能读取算法配置，请重新加载页面';
    else if (settings.algorithmEnabled) {
      if (CH.safety.stopped()) status = '平台已停用，检测暂停';
      else if (!settings.automationEnabled) status = '已启用检测，需在设置中开启自动化';
      else if (!model) status = '请选择支持的检测方式';
      else {
        var count = s.devices.filter(function (d) {
          return d.Enabled && (model.key === 'local-motion' || d.Capabilities.Audio);
        }).length;
        status = model.label + ' · ' + count + ' 台设备符合条件';
      }
    }
    var jobs = settings.algorithmScheduled;
    return '<div class="setting-text"><strong>' + status + '</strong>' +
      (Number.isInteger(jobs) && jobs >= 0 ? '<p>已调度 ' + jobs + ' 个任务，含设备告警订阅。任务数不代表成功解码的设备数。</p>' : '') +
      '</div>';
  }

  function render() {
    var s = CH.store.state.settings;
    var admin = CH.auth.isAdmin();
    var disabled = !admin || s.algorithmUnavailable;
    var options = MODELS.map(function (m) {
      return '<option value="' + m.key + '"' + (m.key === s.algorithmModel ? ' selected' : '') + '>' + m.label + '</option>';
    }).join('');
    var pct = Math.max(1, Math.min(100, Math.round((Number(s.algorithmConfidence) || 0.7) * 100)));
    var head = '<a class="button" href="#/events">' + CH.icon('list') + '查看全部事件</a>';
    var config = '<section class="card"><div class="card-head"><h2>算法配置</h2>' +
      (admin ? '<a class="button button-sm" href="#/settings">自动化设置</a>' :
        '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
      '</div><div class="card-pad">' +
      '<div id="algo-status" role="status">' + statusHTML() + '</div>' +
      '<div class="setting-row" style="padding-left:0;padding-right:0">' +
      '<div class="setting-text"><strong>启用本地分析</strong><p>移动侦测分析已启用的设备。声音检测还要求设备已勾选声音能力并提供音轨。</p></div>' +
      u.switchHTML('algo-enabled', '启用', s.algorithmEnabled, '', disabled) + '</div>' +
      '<div class="field mt-3"><label for="algo-model">检测方式</label>' +
      '<select id="algo-model"' + (disabled ? ' disabled' : '') + '>' + options + '</select></div>' +
      '<div class="volume-row mt-4"><div class="row-between"><label class="small strong" for="algo-confidence">触发阈值</label>' +
      '<span class="mono" id="algo-confidence-value">' + pct + '%</span></div>' +
      '<input id="algo-confidence" type="range" min="1" max="100" step="1" value="' + pct + '"' +
      (disabled ? ' disabled' : '') + '></div>' +
      '<p class="field-hint">得分反映画面变化或声音强度。阈值越高，越不容易触发。同一设备同类检测间隔至少 30 秒。</p>' +
      '<div class="field mt-4"><label for="algo-action">事件动作</label>' +
      '<input id="algo-action" type="text" value="仅提醒（notify）" readonly></div>' +
      (admin ? '<div class="row mt-4"><button class="button button-primary" type="button" id="algo-save"' +
        (disabled ? ' disabled' : '') + '>' + CH.icon('check') + '保存算法配置</button></div>' : '') +
      '</div></section>';
    return u.pageHead('本地分析', '本地按帧差或音量检测，不保存分析用的音视频。', head) +
      '<div class="event-layout"><div id="algo-results">' + resultList() + '</div><div>' + config +
      '<section class="card card-pad mt-4"><strong>仅提醒 · 非安全保证 · 不可无人值守依赖。</strong>' +
      '<p>声音检测无法识别哭声。外部哭声提醒可能误报或漏报，请人工查看确认，定期主动检查。</p>' +
      '<p>检测不会自动转动云台、发起对讲或发声。开启录像和移动提醒规则后，移动事件可触发联动录像。</p></section></div></div>';
  }

  async function saveAlgo() {
    if (!CH.auth.requireAdmin('修改算法配置')) return;
    var button = document.getElementById('algo-save');
    if (button.disabled || CH.store.state.settings.algorithmUnavailable) return;
    var enabled = document.getElementById('algo-enabled');
    var model = document.getElementById('algo-model');
    var slider = document.getElementById('algo-confidence');
    var fields = [button, enabled, model, slider];
    var config = {enabled: enabled.checked, model: model.value, confidence: Number(slider.value) / 100, action: 'notify'};
    var token = CH.api.getToken();
    fields.forEach(function (el) { el.disabled = true; });
    try {
      var res = await CH.api.saveAlgorithm(config);
      if (token !== CH.api.getToken()) return;
      if (!res.ok) throw new Error();
      CH.applyAlgorithm(Object.assign({}, config, res.data));
      u.toast((res.demo ? '演示模式下' : '') + (config.enabled ? '算法配置已保存' : '本地分析已关闭'), 'ok');
    } catch (_) {
      if (token === CH.api.getToken()) u.toast('算法配置保存失败，请检查连接和管理员权限', 'error');
    } finally {
      fields.forEach(function (el) { el.disabled = !CH.auth.isAdmin(); });
    }
  }

  function mount() {
    var slider = document.getElementById('algo-confidence');
    slider.addEventListener('input', function () {
      document.getElementById('algo-confidence-value').textContent = slider.value + '%';
    });
    var save = document.getElementById('algo-save');
    if (save) save.addEventListener('click', saveAlgo);
    var results = document.getElementById('algo-results');
    var status = document.getElementById('algo-status');
    subscriptions.push(CH.store.subscribe('events', function () { results.innerHTML = resultList(); }));
    subscriptions.push(CH.store.subscribe('settings', function () { status.innerHTML = statusHTML(); }));
  }

  function unmount() {
    subscriptions.forEach(function (off) { off(); });
    subscriptions = [];
  }

  CH.router.register('baby', { title: '本地分析', render: render, mount: mount, unmount: unmount });
})(window);
