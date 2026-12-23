/* 本地分析。服务端返回的检测事件与外部哭声提醒分开展示。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;
  var subscriptions = [];
  var MODELS = [
    { key: 'local-motion', label: '移动侦测 · 灰度帧差' },
    { key: 'local-cry', label: '婴儿哭声 · 本地 YAMNet' },
    { key: 'local-sound', label: '声音检测 · 音量变化' }
  ];

  function selectedModels(settings) {
    var values = String(settings.algorithmModel || '').split(',').map(function (v) { return v.trim(); }).filter(Boolean);
    return MODELS.filter(function (model) { return values.indexOf(model.key) >= 0; }).map(function (model) { return model.key; });
  }

  function resultList() {
    var events = CH.store.state.events;
    var local = events.filter(CH.localDetection);
    var cries = events.filter(function (e) { return e.Type === 'baby_cry' && !CH.localDetection(e); });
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
    var models = selectedModels(settings);
    var labels = MODELS.filter(function (m) { return models.indexOf(m.key) >= 0; }).map(function (m) { return m.label; });
    var status = '本地分析已关闭';
    if (settings.algorithmUnavailable) status = '未能读取算法配置，请重新加载页面';
    else if (settings.algorithmEnabled) {
      if (CH.safety.stopped()) status = '平台已停用，检测暂停';
      else if (!settings.automationEnabled) status = '已启用检测，需在录像管理中开启自动化联动';
      else if (models.indexOf('local-cry') >= 0 && !settings.cryAvailable) status = '本地哭声服务不可用，请检查 camera-ai';
      else if (!models.length) status = '请选择支持的检测方式';
      else {
        var count = s.devices.filter(function (d) {
          return (!settings.algorithmDevices || settings.algorithmDevices.split(',').includes(d.ID)) && d.Enabled &&
            (models.indexOf('local-sound') < 0 && models.indexOf('local-cry') < 0 || d.Capabilities.Audio);
        }).length;
        status = labels.join('、') + ' · ' + count + ' 台设备并行分析';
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
    var pct = Math.max(1, Math.min(100, Math.round((Number(s.algorithmConfidence) || 0.7) * 100)));
    var selected = (s.algorithmDevices || '').split(',');
    var cameras = CH.store.state.devices.filter(function(d){return d.Enabled;}).map(function(d){
      return '<label><input type="checkbox" name="analysis-camera" value="' + u.esc(d.ID) + '"' + (selected.includes(d.ID) ? ' checked' : '') + (disabled ? ' disabled' : '') + '> ' + u.esc(d.Name || d.ID) + (d.Capabilities?.Audio ? '' : '（未启用音频）') + '</label>';
    }).join(' ');
    var head = '<a class="button" href="#/events">' + CH.icon('list') + '查看全部事件</a>';
    var config = '<section class="card"><div class="card-head"><h2>算法配置</h2>' +
      (admin ? '<a class="button button-sm" href="#/recording">自动化联动</a>' :
        '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
      '</div><div class="card-pad">' +
      '<div id="algo-status" role="status">' + statusHTML() + '</div>' +
      '<div class="setting-row" style="padding-left:0;padding-right:0">' +
      '<div class="setting-text"><strong>启用本地分析</strong><p>移动侦测分析已启用的设备。声音检测还要求设备已勾选声音能力并提供音轨。</p></div>' +
      u.switchHTML('algo-enabled', '启用', s.algorithmEnabled, '', disabled) + '</div>' +
      '<div class="field mt-3"><label for="algo-model">检测方式（可多选并行）</label>' +
      '<select id="algo-model" multiple size="3" aria-describedby="algo-model-help"' + (disabled ? ' disabled' : '') + '>' +
      MODELS.map(function (m) { return '<option value="' + m.key + '"' + (selectedModels(s).indexOf(m.key) >= 0 ? ' selected' : '') + '>' + m.label + '</option>'; }).join('') +
      '</select><p id="algo-model-help" class="field-hint">移动、声音和哭声检测可同时运行。设备原生的人形、区域入侵、越线和逗留事件由设备订阅独立接入。</p></div>' +
      '<div class="field mt-3">分析设备（哭声检测必选，其余留空表示全部）<div>' + cameras + '</div></div>' +
      '<p class="field-hint">哭声分类需要 NAS 启用 camera-ai，仅处理所选设备的音轨。' + (s.cryAvailable ? '本地服务可连接。' : '本地服务未连接，请检查 camera-ai 容器健康状态。') + '</p>' +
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
      '<p>声音检测无法识别哭声。本地分类和外部哭声提醒可能误报或漏报，请人工查看确认，定期主动检查。</p>' +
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
    var models = [];
    if (model.options) {
      Array.from(model.options).forEach(function (option) { if (option.selected) models.push(option.value); });
    }
    if (!models.length && model.value) models = String(model.value).split(',').map(function (v) { return v.trim(); }).filter(Boolean);
    models = MODELS.map(function (m) { return m.key; }).filter(function (key) { return models.indexOf(key) >= 0; });
    if (!models.length) models = ['local-motion'];
    var config = {enabled: enabled.checked, model: models.join(','), confidence: Number(slider.value) / 100, action: 'notify'};
    var ids = document.querySelectorAll ? Array.from(document.querySelectorAll('input[name="analysis-camera"]:checked'), function(el){return el.value;}) : [];
    if (config.enabled && models.some(function (name) { return name === 'local-cry' || name === 'local-sound'; }) && ids.some(function(id) {
      return !CH.store.state.devices.find(function(d){return d.ID === id;})?.Capabilities?.Audio;
    })) { u.toast('请取消勾选未启用音频的设备，或先在设备设置中开启音频能力', 'warn'); return; }
    if (ids.length) config.devices = ids.join(',');
    if (config.enabled && models.indexOf('local-cry') >= 0 && !ids.length) { u.toast('哭声检测请选择有音轨的设备', 'warn'); return; }
    var token = CH.api.getToken();
    fields.forEach(function (el) { el.disabled = true; });
    try {
      var res = await CH.api.saveAlgorithm(config);
      if (token !== CH.api.getToken()) return;
      if (!res.ok) { u.toast(res.error || '算法配置保存失败', 'error'); return; }
      CH.applyAlgorithm(Object.assign({}, config, res.data));
      u.toast(config.enabled ? '算法配置已保存' : '本地分析已关闭', 'ok');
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
