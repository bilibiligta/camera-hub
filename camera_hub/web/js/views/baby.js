/* 平台分析。服务端返回的检测事件与外部哭声提醒分开展示。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;
  var subscriptions = [];
  var MODELS = [
    { key: 'local-motion', label: '移动侦测', event: 'motion' },
    { key: 'local-human', label: '人形侦测', event: 'human', vision: true },
    { key: 'local-cry', label: '婴儿啼哭', event: 'baby_cry', audio: true },
    { key: 'local-face', label: '人脸识别', event: 'face_recognized', vision: true },
    { key: 'local-baby-cover', label: '婴儿面部遮挡', event: 'baby_face_covered', vision: true },
    { key: 'local-sound', label: '声音检测', event: 'sound', audio: true }
  ];

  function devices() {
    return CH.store.state.devices.filter(function (d) { return d.Enabled; });
  }

  // 旧配置在首次保存前按原范围展示。初次启用时不替用户勾选任何设备。
  function selected(settings, device, model) {
    if (settings.algorithmTargets) return settings.algorithmTargets[device.ID]?.includes?.(model.key) || false;
    var ids = (settings.algorithmDevices || '').split(',').filter(Boolean);
    if (ids.length ? !ids.includes(device.ID) : !settings.algorithmEnabled || model.key === 'local-cry') return false;
    return (settings.algorithmModel || '').split(',').includes(model.key);
  }

  function labels(kinds) {
    return (kinds || []).map(function (kind) { return CH.store.eventType(kind)?.label || kind; }).join('、');
  }

  function percent(settings) {
    return Math.max(1, Math.min(100, Math.round((Number(settings.algorithmConfidence) || 0.7) * 100)));
  }

  function report(d) {
    var s = CH.store.state.settings, id = d.ID;
    var phase = {idle:'未订阅', connecting:'连接中', subscribed:'已订阅', retrying:'等待重试'}[s.eventSubscriptions?.[id]];
    var parts = [];
    if (phase) parts.push(phase);
    else if (d.Protocol === 'gb28181') parts.push('国标平台接收告警');
    else if (!d.Capabilities?.Events) parts.push('未启用设备告警');
    else parts.push('订阅状态未知');
    if (s.eventSubscriptionErrors?.[id]) parts.push(s.eventSubscriptionErrors[id]);
    var epoch = s.eventSubscriptionEpochs?.[id];
    if (Number.isInteger(epoch) && epoch > 0) parts.push('本次连接已重订 ' + epoch + ' 次');
    var topics = s.eventTopics?.[id], actual = s.nativeObserved?.[id];
    if (Array.isArray(topics) && topics.length) parts.push('设备声明 ' + labels(topics));
    if (Array.isArray(actual) && actual.length) parts.push('原生已收到 ' + labels(actual));
    var runtime = s.algorithmRuntime?.[id];
    if ((s.algorithmPaused || '').split(',').includes(id)) parts.push('HA 已暂停平台分析');
    else if (!runtime) {
      var active = MODELS.filter(function (m) { return s.localScheduled?.[id]?.includes?.(m.key); });
      if (active.length) parts.push('平台已调度 ' + active.map(function (m) { return m.label; }).join('、'));
    }
    var labelsByState = {paused:'暂停', stopped:'全局停止', native:'原生覆盖', unavailable:'模型未就绪',
      scheduled:'已调度待取样', running:'本地检测中', idle:'未调度'};
    if (runtime) {
      Object.keys(labelsByState).forEach(function (state) {
        var names = MODELS.filter(m => runtime[m.key]?.status === state).map(m => m.label);
        if (names.length) parts.push(labelsByState[state] + ' ' + names.join('、'));
      });
    }
    if (!d.Capabilities?.Audio) parts.push('未启用音频');
    return u.esc(parts.join(' · '));
  }

  function resultList() {
    var events = CH.store.state.events;
    var local = events.filter(CH.localDetection);
    var cries = events.filter(function (e) { return e.Type === 'baby_cry' && !CH.localDetection(e); });
    return '<section class="card"><div class="card-head"><h2>平台检测结果</h2><span class="sub">' +
      local.length + ' 条</span></div><div class="event-feed">' +
      (local.length ? local.map(CH.eventItem).join('') :
        u.emptyState('暂无平台检测结果', '检测达到阈值后，告警会在这里显示。', 'bell')) +
      '</div></section>' +
      (cries.length ? '<section class="card mt-4"><div class="card-head"><h2>外部哭声提醒</h2></div>' +
        '<div class="event-feed">' + cries.map(CH.eventItem).join('') + '</div></section>' : '');
  }

  function statusHTML() {
    var s = CH.store.state.settings;
    var jobs = s.algorithmScheduled;
    var rows = Object.values(s.localScheduled || {}).filter(function (v) { return Array.isArray(v) && v.length; });
    var total = rows.reduce(function (n, v) { return n + v.length; }, 0);
    var status = '平台分析已关闭';
    if (s.algorithmUnavailable) status = '未能读取算法配置，请重新加载页面';
    else if (CH.safety.stopped()) status = '平台已停用，检测暂停';
    else if (s.algorithmEnabled) status = rows.length + ' 台设备 · 已调度 ' + total + ' 项平台分析';
    return '<strong>' + status + '</strong>' +
      (Number.isInteger(jobs) && jobs >= 0 ? '<div class="field-hint">已调度 ' + jobs + ' 个任务，含设备告警订阅。调度数不代表成功解码数。</div>' : '');
  }

  function missingModel(s, m) {
    if (m.key === 'local-human') return !s.visionConfigured && !s.visionAvailable?.[m.key];
    return m.vision ? !s.visionAvailable?.[m.key] : m.key === 'local-cry' && !s.cryAvailable;
  }

  function cameraHTML(d, index, s, disabled) {
    var name = u.esc(d.Name || d.ID);
    var controls = MODELS.map(function (m) {
      var unavailable = m.audio && !d.Capabilities?.Audio;
      var checked = !unavailable && selected(s, d, m);
      var missing = missingModel(s, m);
      return '<label class="analysis-choice"><input type="checkbox" id="algo-' + index + '-' + m.key +
        '" data-camera="' + u.esc(d.ID) + '" aria-label="' + name + ' ' + m.label + '"' +
        (checked ? ' checked' : '') + (disabled || unavailable || missing && !checked ? ' disabled' : '') + '> ' + m.label + '</label>';
    }).join('');
    return '<div class="analysis-camera" role="group" aria-label="' + name + '"><strong>' + name + '</strong>' +
      '<div class="analysis-coverage" id="algo-report-' + index + '">' + report(d) + '</div>' +
      '<div class="analysis-options">' + controls + '</div></div>';
  }

  function render() {
    var s = CH.store.state.settings;
    var admin = CH.auth.isAdmin(), disabled = !admin || s.algorithmUnavailable;
    var pct = percent(s);
    var cameras = devices().map(function (d, i) { return cameraHTML(d, i, s, disabled); }).join('');
    var head = '<a class="button" href="#/events">' + CH.icon('list') + '查看全部事件</a>';
    var config = '<section class="card"><div class="card-head"><h2>按设备选择平台检测</h2>' +
      (admin ? '<button type="button" id="model-manage" class="button button-sm">模型管理</button>' :
        '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
      '</div><div class="card-pad"><div class="analysis-status" id="algo-status" role="status">' + statusHTML() + '</div>' +
      '<div class="setting-row" style="padding-left:0;padding-right:0"><div class="setting-text"><strong>启用平台分析</strong>' +
      '<p id="algo-priority">只勾选设备缺少的检测项。ONVIF、XM 收到同类告警后暂停对应分析。国标通道在有效订阅内收到移动告警后暂停同通道的移动检测。</p></div>' +
      u.switchHTML('algo-enabled', '启用', s.algorithmEnabled, '', disabled) + '</div>' +
      '<p id="algo-service" class="field-hint mt-3">' + serviceStatus() + '</p>' +
      '<div class="analysis-list" tabindex="0" aria-label="各摄像头检测项">' +
      (cameras || u.emptyState('暂无启用的设备', '请先在设备列表添加并启用摄像头。', 'camera')) + '</div>' +
      '<div class="volume-row mt-4"><div class="row-between"><label class="small strong" for="algo-confidence">触发阈值</label>' +
      '<span class="mono" id="algo-confidence-value">' + pct + '%</span></div>' +
      '<input id="algo-confidence" type="range" min="1" max="100" step="1" value="' + pct + '"' +
      (disabled ? ' disabled' : '') + '></div>' +
      '<p class="field-hint">阈值越高，越不容易触发。设备原生告警不受此阈值影响。</p>' +
      '<div class="analysis-actions"><span class="sub" id="algo-action">仅提醒 · 不控制设备</span>' +
      (admin ? '<button class="button button-primary" type="button" id="algo-save"' +
        (disabled ? ' disabled' : '') + '>' + CH.icon('check') + '保存算法配置</button>' : '') +
      '</div></div></section>';
    return u.pageHead('平台分析', '优先接收设备告警，仅对所选项目使用本机算力。', head) +
      '<div class="analysis-layout">' + config + '<div><div id="algo-results">' + resultList() + '</div>' +
      '<section class="card card-pad mt-4"><strong>请人工查看确认</strong>' +
      '<p>声音强度不能识别哭声，模型也可能误报或漏报。提醒仅作辅助，非安全保证，不可无人值守依赖。</p>' +
      '<p>检测不会启动云台、对讲或广播。移动录像由独立的录像策略控制。</p></section></div></div>';
  }

  function serviceStatus() {
    var s = CH.store.state.settings;
    var human = s.visionAvailable?.['local-human'] ? '内置人形侦测已就绪。'
      : s.visionConfigured ? '内置人形侦测可勾选，视觉服务暂未响应，就绪后自动运行。'
      : '人形侦测无需下载模型。请开启加载项 local_ai 或运行 Docker 视觉服务。';
    var missing = MODELS.filter(m => m.key !== 'local-human' && missingModel(s, m)).map(m => m.label);
    return human + (missing.length ? '可选功能未就绪：' + missing.join('、') + '。' : '');
  }

  function syncChoices(previous) {
    var s = CH.store.state.settings;
    var save = document.getElementById('algo-save');
    devices().forEach(function (d, i) {
      MODELS.forEach(function (m) {
        var field = document.getElementById('algo-' + i + '-' + m.key);
        if (!field || field.getAttribute('data-camera') !== d.ID) return;
        var unavailable = m.audio && !d.Capabilities?.Audio;
        if (previous && !unavailable && field.checked === selected(previous, d, m)) field.checked = selected(s, d, m);
        if (save && !save.disabled && !s.algorithmUnavailable && CH.auth.isAdmin()) {
          field.disabled = !!(unavailable || missingModel(s, m) && !field.checked);
        }
      });
    });
  }

  async function saveAlgo() {
    if (!CH.auth.requireAdmin('修改算法配置')) return;
    var button = document.getElementById('algo-save');
    if (button.disabled || CH.store.state.settings.algorithmUnavailable) return;
    var enabled = document.getElementById('algo-enabled');
    var slider = document.getElementById('algo-confidence');
    var fields = [button, enabled, slider];
    var targets = Object.create(null), selectedModels = new Set(), stale = false;
    devices().forEach(function (d, i) {
      var names = [];
      MODELS.forEach(function (model) {
        var field = document.getElementById('algo-' + i + '-' + model.key);
        if (!field || field.getAttribute('data-camera') !== d.ID) { stale = true; return; }
        if (field.disabled) return;
        fields.push(field);
        if (field.checked) { names.push(model.key); selectedModels.add(model.key); }
      });
      if (names.length) targets[d.ID] = names;
    });
    var settings = CH.store.state.settings;
    var visibleIds = new Set(devices().map(d => d.ID));
    if (stale || Object.keys(settings.algorithmTargets || {}).some(id => !visibleIds.has(id))) {
      u.toast('设备列表已改变，请刷新页面以免覆盖其他设备的配置', 'warn');
      return;
    }
    if (enabled.checked && !selectedModels.size && !settings.algorithmRevision) { u.toast('请选择需要平台分析的设备和检测项', 'warn'); return; }
    var models = MODELS.map(function (m) { return m.key; }).filter(function (key) { return selectedModels.has(key); });
    var config = {enabled: enabled.checked, model: models.join(','), targets: targets, confidence: Number(slider.value) / 100, action: 'notify'};
    if (settings.algorithmRevision) config.revision = settings.algorithmRevision;
    var token = CH.api.getToken();
    fields.forEach(function (el) { el.disabled = true; });
    try {
      var res = await CH.api.saveAlgorithm(config);
      if (token !== CH.api.getToken()) return;
      if (res.status === 409) {
        var before = CH.store.state.settings;
        var latest = await CH.api.loadAlgorithms();
        if (token !== CH.api.getToken()) return;
        if (latest && CH.store.state.settings === before) CH.applyAlgorithm(latest);
        u.toast('其他端已修改配置，已保留本页编辑，请核对后再次保存', 'warn');
        return;
      }
      if (!res.ok) { u.toast(res.error || '算法配置保存失败', 'error'); return; }
      CH.applyAlgorithm(Object.assign({}, config, res.data));
      u.toast(config.enabled ? '算法配置已保存' : '平台分析已关闭', 'ok');
    } catch (_) {
      if (token === CH.api.getToken()) u.toast('算法配置保存失败，请检查连接和管理员权限', 'error');
    } finally {
      fields.forEach(function (el) { el.disabled = !CH.auth.isAdmin(); });
      if (token === CH.api.getToken() && button === document.getElementById('algo-save')) syncChoices();
    }
  }

  var closeModels;
  function manageModels() {
    if (!CH.auth.requireAdmin('管理本地模型')) return;
    var token = CH.api.getToken(), controller = new AbortController(), busy = false, serial = 0;
    var active = () => !controller.signal.aborted && CH.auth.isAdmin() && token === CH.api.getToken();
    closeModels = u.openModal({
      title:'模型管理', subtitle:'导入本机文件，按设备选择检测项', icon:'check', danger:false,
      body:'<p class="field-hint"><a href="#/settings">前往设置中的人脸样本库录入或删除样本</a>。移动和普通声音无需模型。人形使用内置 HOG。仅导入可信 ONNX 文件，导入成功后重启服务加载。原文件不会被覆盖。</p>' +
        '<div data-model-list></div><p role="status" data-model-status>正在读取模型…</p>',
      cancelText:'关闭', confirmText:'刷新状态',
      onClose:function(){controller.abort();closeModels=null;},
      onConfirm:async function(modal){if (!busy) await refresh(modal);return true;},
      onOpen:function(modal){refresh(modal);}
    });
    async function refresh(modal, message) {
      var version = ++serial, list = modal.querySelector('[data-model-list]'), status = modal.querySelector('[data-model-status]');
      try {
        var response = await CH.api.loadLocalModels();
        if (!active() || version !== serial) return;
        var items = response.items;
        list.innerHTML = items.map(function(m,i){
          var label = m.ready ? '已就绪' : m.installed ? '已安装，待加载或配置' : '未安装';
          var remote = {yunet:'face_detection_yunet',sface:'face_recognition_sface'}[m.role];
          return '<section class="model-entry"><div class="row-between"><strong>'+u.esc(m.name)+'</strong><small>'+label+'</small></div>'+
            '<p class="field-hint">'+u.esc(m.detail)+'</p><code>'+u.esc(m.filename)+'</code>' +
            '<div class="row">'+(remote ? '<a class="button button-sm" target="_blank" rel="noopener noreferrer" href="https://github.com/opencv/opencv_zoo/tree/main/models/'+remote+'">官方模型下载</a>' : '')+
            (response.enabled && !m.installed ? '<input type="file" accept=".onnx" aria-label="选择'+u.esc(m.name)+'文件" data-model-file="'+i+'"><button type="button" class="button button-sm" data-model-import="'+i+'">校验并导入</button>' : '')+'</div></section>';
        }).join('');
        status.textContent = message || (response.enabled ? '文件仅保存到本地模型目录。' : '模型目录不可用。请启用本地 AI 并检查目录权限。');
        list.querySelectorAll('[data-model-import]').forEach(function(btn){
          btn.addEventListener('click',async function(){
            if (busy || !active()) return;
            var i = Number(btn.dataset.modelImport), m = items[i], file = list.querySelector('[data-model-file="'+i+'"]').files[0];
            if (!file || !/\.onnx$/i.test(file.name) || !file.size || file.size > m.max_bytes) {
              status.textContent = '请选择有效的 ONNX 文件，大小不超过 '+(m.max_bytes>>20)+' MB。'; return;
            }
            busy = true; btn.disabled = true; status.textContent = '正在上传并校验模型…';
            try {
              var r = await CH.api.importLocalModel(m.role,file,controller.signal);
              if (!active()) return;
              if (r.ok) await refresh(modal,'已导入，重启服务后请刷新检查就绪状态。');
              else status.textContent = r.error || '模型导入失败。';
            } catch (_) { if (active()) status.textContent = '导入失败，请检查网络和目录权限。'; }
            finally {busy=false;btn.disabled=false;}
          });
        });
      } catch (_) { if (active() && version === serial) status.textContent = '读取失败，请刷新重试。'; }
    }
  }

  function mount() {
    document.getElementById('model-manage')?.addEventListener('click', manageModels);
    var slider = document.getElementById('algo-confidence');
    slider.addEventListener('input', function () {
      document.getElementById('algo-confidence-value').textContent = slider.value + '%';
    });
    var save = document.getElementById('algo-save');
    if (save) save.addEventListener('click', saveAlgo);
    var results = document.getElementById('algo-results');
    var status = document.getElementById('algo-status');
    subscriptions.push(CH.store.subscribe('events', function () { results.innerHTML = resultList(); }));
    var baseline = CH.store.state.settings;
    subscriptions.push(CH.store.subscribe('settings', function () {
      // 仅更新与上次服务端快照一致的控件，保留本页尚未保存的编辑。
      var s = CH.store.state.settings, previous = baseline;
      baseline = s;
      var enabled = document.getElementById('algo-enabled');
      if (enabled.checked === previous.algorithmEnabled) enabled.checked = !!s.algorithmEnabled;
      if (Number(slider.value) === percent(previous) && percent(s) !== percent(previous)) {
        slider.value = String(percent(s));
        document.getElementById('algo-confidence-value').textContent = slider.value + '%';
      } else if (percent(s) !== percent(previous) && Number(slider.value) !== percent(s)) {
        u.toast('其他端已修改阈值，本页保留你的编辑，请核对后保存', 'warn');
      }
      status.innerHTML = statusHTML();
      document.getElementById('algo-service').textContent = serviceStatus();
      devices().forEach(function (d, i) {
        var el = document.getElementById('algo-report-' + i);
        if (el) el.innerHTML = report(d);
      });
      syncChoices(previous);
    }));
  }

  function unmount() {
    if (closeModels) closeModels();
    subscriptions.forEach(function (off) { off(); });
    subscriptions = [];
  }

  CH.router.register('baby', { title: '平台分析', render: render, mount: mount, unmount: unmount });
})(window);
