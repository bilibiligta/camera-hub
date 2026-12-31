/* 事件中心与平台分析共用同一份后端事件快照。更新列表时保留筛选和编辑状态。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;
  var typeFilter = 'all', deviceFilter = '', sourceFilter = '';
  var unsubscribe, unsubscribeStatus;
  var historyRows = null, cursor = '', previous = [], requestId = 0;
  var mediaRows = [], observer, mediaAbort, shown, replayRequest = 0;
  var images = new Map();

  function localDetection(e) {
    var detector = e.Data && e.Data.detector;
    return (detector === 'local-cry' && e.Type === 'baby_cry') || (detector === 'local-motion' && e.Type === 'motion') ||
      (detector === 'local-human' && e.Type === 'human') || (detector === 'local-face' && e.Type === 'face_recognized') ||
      (detector === 'local-baby-cover' && e.Type === 'baby_face_covered') ||
      (detector === 'local-sound' && e.Type === 'sound');
  }

  function describe(e, type) {
    var data = e.Data || {};
    var parts = [];
    if (localDetection(e)) {
      parts.push({baby_cry:'平台哭声分类 · 请人工查看确认', motion:'平台灰度帧差', sound:'平台音量检测',
        human:'平台人形侦测', face_recognized:'平台人脸匹配', baby_face_covered:'平台婴儿面部遮挡检测'}[e.Type]);
      if (Number.isFinite(data.score) && data.score >= 0 && data.score <= 1) {
        parts.push('检测得分 ' + Math.round(data.score * 100) + '%');
      }
    } else if (e.Type === 'baby_cry') {
      parts.push(data.source==='local-model'?'平台 YAMNet 分类，供人工复核':'外部哭声提醒，非安全保证，不可无人值守依赖');
    } else {
      if (e.Type === 'gb28181_alarm' || data.source === 'gb28181') {
        parts.push('国标设备上报');
        if (data.channel_id) parts.push('通道 ' + data.channel_id);
        if (data.priority) parts.push('优先级 ' + data.priority);
        if (data.method) parts.push('告警方式 ' + data.method);
      } else if (data.source === 'onvif') {
        parts.push('ONVIF 设备上报');
        if (Number.isInteger(data.channel) && data.channel >= 0) parts.push('通道 ' + data.channel);
      } else if (data.source === 'xm') {
        parts.push('XM 设备上报');
        if (Number.isInteger(data.channel) && data.channel >= 0) parts.push('通道 ' + data.channel);
      }
      var message = data.summary || data.message;
      if (typeof message === 'string' && message) parts.push(message.slice(0, 240));
      else if (!parts.length) parts.push(type.desc || '设备事件');
    }
    return parts.join(' · ');
  }

  function eventItem(e, index, interactive) {
    var t = CH.store.eventType(e.Type) || {label: e.Type, icon: 'bell'};
    var device = CH.store.state.devices.find(function (d) { return d.ID === e.DeviceID; });
    var title = e.Type === 'baby_cry' ? '疑似哭声提醒' : e.Type === 'baby_face_covered' ? '疑似婴儿面部遮挡' : t.label;
    var media = interactive === true && e.DeviceID && e.Timestamp && CH.auth.state.role !== 'event';
    return '<div class="event-item' + (t.level === 'alert' ? ' is-alert' : '') + (media ? ' event-media" data-event-row="' + index : '') + '">' +
      (media ? '<button class="event-shot" type="button" disabled title="暂无该时刻截图" aria-label="放大告警截图">' + CH.icon(t.icon) + '</button>' :
        '<span class="event-icon">' + CH.icon(t.icon) + '</span>') +
      '<div class="event-main"><div class="event-title">' + u.esc(title) + ' · 请人工查看确认</div>' +
      '<div class="event-desc">' + u.esc(device ? device.Name : e.DeviceID || '未关联设备') + ' · ' +
      u.esc(describe(e, t)) + '</div></div>' +
      '<time class="event-time">' + u.fmtDateTime(e.Timestamp) + '</time>' +
      (media ? '<button type="button" class="event-replay" title="回放告警时段" aria-label="回放告警时段">' + CH.icon('play') + '</button>' : '') + '</div>';
  }

  CH.localDetection = localDetection;
  CH.eventItem = eventItem;

  // 来源语义：设备原生上报 = 设备自己推上来的告警；平台分析 = 本程序按画面/声音自行判断后的提醒。
  var ORIGIN_LABELS = {native: '设备原生上报', local: '平台分析', unknown: '来源未标注'};

  function origin(e) {
    if (localDetection(e) || e.Data?.source === 'local-model') return 'local';
    if (e.Type === 'gb28181_alarm' || e.Data?.source) return 'native';
    return 'unknown';
  }

  function observed() {
    var state = CH.store.state;
    return state.devices.map(function (device) {
      var native = new Set(), local = new Set();
      state.events.forEach(function (e) {
        if (e.DeviceID !== device.ID) return;
        var kind = origin(e);
        var label = CH.store.eventType(e.Type)?.label || e.Type;
        if (kind === 'native') native.add(label);
        else if (kind === 'local') local.add(label);
      });
      var topics = (state.settings.eventTopics || {})[device.ID];
      var declared = Array.isArray(topics) ? topics.map(function (kind) { return CH.store.eventType(kind)?.label; }).filter(Boolean) : [];
      var status = (state.settings.eventSubscriptions || {})[device.ID];
      var phase = {idle:'未订阅', connecting:'连接中', subscribed:'已订阅', retrying:'等待重试'}[status];
      if (phase && state.settings.eventSubscriptionErrors?.[device.ID]) phase += ' · ' + state.settings.eventSubscriptionErrors[device.ID];
      var epoch = state.settings.eventSubscriptionEpochs?.[device.ID];
      if (phase && Number.isInteger(epoch) && epoch > 0) phase += ' · 本次连接已重订 ' + epoch + ' 次';
      var parts = [];
      if (native.size) parts.push('设备原生 ' + Array.from(native).join('、'));
      if (local.size) parts.push('平台分析 ' + Array.from(local).join('、'));
      var text = parts.length ? '已收到 ' + parts.join('；')
        : '近期无上报';
      return '<div class="event-rule"><strong>' + u.esc(device.Name) + '</strong><span>' + u.esc((phase ? phase + ' · ' : '') + (declared.length ? '设备声明 ' + declared.join('、') + ' · ' : '') + text) + '</span></div>';
    }).join('');
  }

  function filters(state) {
    if (!state.devices.some(function (d) { return d.ID === deviceFilter; })) deviceFilter = '';
    function option(value, label, selected) {
      return '<option value="' + u.esc(value) + '"' + (selected === value ? ' selected' : '') + '>' + u.esc(label) + '</option>';
    }
    return '<div class="row" style="flex-wrap:wrap;margin-bottom:12px">' +
      (state.devices.length ? '<select id="events-device" aria-label="按设备筛选" style="width:auto;max-width:100%">' +
        option('', '全部设备', deviceFilter) + state.devices.map(function (d) { return option(d.ID, d.Name, deviceFilter); }).join('') + '</select>' : '') +
      '<select id="events-source" aria-label="按来源筛选" style="width:auto">' +
        [['','全部来源'],['native',ORIGIN_LABELS.native],['local',ORIGIN_LABELS.local],['unknown',ORIGIN_LABELS.unknown]].map(function (v) { return option(v[0], v[1], sourceFilter); }).join('') +
      '</select></div>' +
      '<div class="row event-time-range">' +
        '<label>从 <input id="events-start" type="datetime-local" step="1"></label>' +
        '<label>至 <input id="events-end" type="datetime-local" step="1"></label>' +
        '<button class="button button-sm" type="button" id="events-search">查询历史</button>' +
        '<button class="button button-sm" type="button" id="events-live">返回实时</button>' +
      '</div>' +
      '<div class="row event-time-range"><span class="small muted" role="status" id="events-summary">实时 · 最近 200 条</span>' +
        '<button type="button" class="button button-sm" id="events-newer" hidden>上一页</button>' +
        '<button type="button" class="button button-sm" id="events-older" hidden>下一页</button></div>';
  }

  function feed() {
    var events = historyRows !== null ? historyRows : CH.store.state.events.filter(function (e) { return (typeFilter === 'all' || e.Type === typeFilter) &&
      (!deviceFilter || e.DeviceID === deviceFilter) && (!sourceFilter || origin(e) === sourceFilter); });
    mediaRows = events;
    return events.length ? events.map(function(e,i){ return eventItem(e,i,true); }).join('') : u.emptyState('没有匹配的事件', historyRows === null ? '新事件会自动出现在这里' : '请调整时间或筛选条件', 'bell');
  }

  function loadShot(row) {
    var e = mediaRows[row.dataset.eventRow], token = CH.api.getToken();
    if (!e || !mediaAbort || !token || !row.isConnected) return;
    var signal = mediaAbort.signal, key = JSON.stringify([e.DeviceID, e.Type, e.Timestamp]);
    var item = images.get(key);
    if (!item) {
      item = {};
      images.set(key, item);
      if (images.size > 48) {
        var oldest = images.keys().next().value;
        if (images.get(oldest).url) URL.revokeObjectURL(images.get(oldest).url);
        images.delete(oldest);
      }
      item.ready = CH.api.eventImage(e, signal).then(function(blob) {
        if (!signal.aborted && token === CH.api.getToken() && images.get(key) === item) item.url = URL.createObjectURL(blob);
      }).catch(function(err) {
        item.missing = err.status === 404 && Date.now() - Date.parse(e.Timestamp) < 7 * 86400000;
        // The event can arrive over SSE before its frame has been committed.
        if (err.status === 404 && Math.abs(Date.now() - Date.parse(e.Timestamp)) < 6000) {
          setTimeout(function() {
            if (signal.aborted || token !== CH.api.getToken() || images.get(key) !== item) return;
            images.delete(key);
            observeShots();
          }, 2000);
        }
      });
    }
    item.ready.then(function() {
      if (!row.isConnected || signal.aborted || token !== CH.api.getToken() || images.get(key) !== item) return;
      if (!item.url) {
        if (item.missing) {
          var missing = row.querySelector('.event-shot');
          missing.textContent = '录像取帧';
          missing.title = '无告警截图，点击从已完成的录像提取';
          missing.setAttribute('aria-label', missing.title);
          missing.disabled = false;
        }
        return;
      }
      var button = row.querySelector('.event-shot');
      var img = document.createElement('img');
      img.src = item.url;
      img.alt = item.archive ? '告警时段录像画面' : '告警截图';
      button.replaceChildren(img);
      button.disabled = false;
      button.title = '点击放大';
    });
  }

  function observeShots() {
    if (!mediaAbort) return;
    if (observer) observer.disconnect();
    var rows = document.querySelectorAll('#events-feed [data-event-row]');
    rows.forEach(function(row,i) {
      if (observer) observer.observe(row);
      else if (i < 10) loadShot(row);
    });
  }

  async function eventClick(ev) {
    var row = ev.target.closest('[data-event-row]');
    if (!row || !mediaAbort) return;
    var e = mediaRows[row.dataset.eventRow], token = CH.api.getToken(), signal = mediaAbort.signal;
    if (!e || !token) return;
    var id = ++replayRequest;
    if (ev.target.closest('.event-shot')) {
      var image = row.querySelector('img');
      if (!image) {
        var key = JSON.stringify([e.DeviceID, e.Type, e.Timestamp]);
        var item = images.get(key), button = row.querySelector('.event-shot');
        if (!item?.missing || item.loading) return;
        item.loading = true;
        button.textContent = '读取中…';
        try {
          var blob = await CH.api.eventImage(e, signal, true);
          if (!row.isConnected || signal.aborted || token !== CH.api.getToken() || images.get(key) !== item) return;
          item.url = URL.createObjectURL(blob);
          item.missing = false;
          item.archive = true;
          image = document.createElement('img');
          image.src = item.url;
          image.alt = '告警时段录像画面';
          button.replaceChildren(image);
          button.title = '放大录像画面';
          button.setAttribute('aria-label', button.title);
          if (id !== replayRequest) return;
        } catch (err) {
          if (!signal.aborted && id === replayRequest && token === CH.api.getToken()) {
            u.toast(err.status === 429 ? '正在读取其他录像，请稍后重试。' : '暂时无法取帧，请确认该时段的录像已完成且未清理。', 'warn');
          }
          return;
        } finally {
          item.loading = false;
          if (!item.url && row.isConnected) button.textContent = '录像取帧';
        }
      }
      var dialog = document.createElement('dialog');
      dialog.className = 'card card-pad event-zoom';
      dialog.innerHTML = '<div class="row-between"><strong>告警截图</strong><button class="button" type="button">关闭</button></div>';
      dialog.querySelector('strong').textContent = (image.alt || '告警截图') + ' · ' + u.fmtDateTime(e.Timestamp);
      dialog.appendChild(image.cloneNode());
      dialog.querySelector('button').onclick = function() { dialog.close(); };
      dialog.onclose = function() { dialog.remove(); };
      document.body.appendChild(dialog);
      dialog.showModal();
      shown = dialog;
      return;
    }
    var current = function(){return !signal.aborted && id === replayRequest && token === CH.api.getToken();};
    try {
      var match = await CH.api.eventRecording(e,signal);
      if (current()) shown = CH.replayEvent(e.DeviceID + '/' + match.name, match.offset);
    } catch (err) {
      if (current()) u.toast(err.status === 404 ? '暂无该时段录像，可能仍在录制、未开启或已清理。' : '无法读取关联录像', 'warn');
    }
  }

  function liveEvents(clearRange) {
    requestId++;
    historyRows = null; cursor = ''; previous = [];
    if (clearRange) {
      document.getElementById('events-start').value = '';
      document.getElementById('events-end').value = '';
    }
    document.getElementById('events-summary').textContent = '实时 · 最近 200 条';
    document.getElementById('events-newer').hidden = document.getElementById('events-older').hidden = true;
    document.getElementById('events-search').disabled = false;
    refresh();
  }

  async function historySearch(stack) {
    var start = document.getElementById('events-start').value;
    var end = document.getElementById('events-end').value;
    var from = start && new Date(start), to = end && new Date(end);
    if ((from && isNaN(+from)) || (to && isNaN(+to)) || (from && to && from > to)) {
      u.toast('请检查时间范围，结束时间不能早于开始时间', 'warn');
      return;
    }
    var id = ++requestId, token = CH.api.getToken();
    var current = function () { return id === requestId && token === CH.api.getToken() && CH.router.currentView() === 'events'; };
    var submit = document.getElementById('events-search');
    var older = document.getElementById('events-older'), newer = document.getElementById('events-newer');
    var summary = document.getElementById('events-summary');
    submit.disabled = older.disabled = newer.disabled = true;
    summary.textContent = '正在查询本机历史…';
    try {
      var result = await CH.api.loadEventHistory({
        device_id: deviceFilter, source: sourceFilter, type: typeFilter === 'all' ? '' : typeFilter,
        start: from && from.toISOString(), end: to && to.toISOString(), before: stack[stack.length - 1]
      });
      if (!current()) return;
      if (!result || !Array.isArray(result.events)) throw new Error();
      historyRows = result.events.map(CH.normalizeEvent);
      cursor = result.next || ''; previous = stack;
      older.hidden = !cursor; newer.hidden = !previous.length;
      summary.textContent = '历史 · 第 ' + (previous.length + 1) + ' 页 · ' + historyRows.length + ' 条';
      refresh();
    } catch (_) {
      if (current()) {
        liveEvents(false);
        u.toast('本机事件历史暂时不可用，已返回实时列表', 'warn');
      }
    } finally {
      if (current()) submit.disabled = older.disabled = newer.disabled = false;
    }
  }

  function refresh() {
    var el = document.getElementById('events-feed');
    if (el) { el.innerHTML = feed(); observeShots(); }
    var reports = document.getElementById('events-observed');
    if (reports) reports.innerHTML = observed();
  }

  function render() {
    var s = CH.store.state;
    var isAdmin = CH.auth.isAdmin();
    var stopped = CH.safety.stopped();
    var types = [{key: 'all', label: '全部'}].concat(CH.store.EVENT_TYPES);
    var chips = types.map(function (t) {
      return '<button class="button button-sm" type="button" data-type="' + t.key + '" aria-pressed="' +
        (typeFilter === t.key) + '">' + t.label + '</button>';
    }).join('');
    var rules = CH.store.EVENT_TYPES.map(function (t) {
      var rule = s.eventRules[t.key] || { enabled: true };
      return '<div class="event-rule"><span class="event-rule-name">' + CH.icon(t.icon) + t.label + '</span>' +
        u.switchHTML('rule-' + t.key, '允许提醒', rule.enabled,
          ['baby_cry','baby_face_covered','gb28181_alarm'].includes(t.key) ? '默认仅提醒，可在录像策略单独授权' : '按设备策略联动录像', !isAdmin || stopped || s.rulesUnavailable) +
        '</div>';
    }).join('');
    var eventOnly = CH.auth.state.role === 'event';
    var status = s.rulesUnavailable ? '提醒规则加载失败，请重新加载页面。'
      : stopped ? '已停用，恢复安全默认后可修改规则。'
      : '按已启用的事件规则联动。';
    var settingsCard = eventOnly ? '<section class="card card-pad">当前账号仅可查看事件。</section>' :
      '<section class="card"><div class="card-head"><h2>提醒规则</h2>' +
        (isAdmin ? '<span class="badge badge-ok">管理员</span>' : '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
      '</div><div class="card-pad" style="padding-top:8px"><div class="event-rule-list">' + rules + '</div></div>' +
      '<div class="card-foot">' + status + '关闭规则后仍可查看收到的事件。同设备、同通道、同来源的同类提醒间隔至少 30 秒。移动和人形联动录像还需启用本地录像及对应设备的录像策略。</div></section>';
    var actions = u.infoHint('收到事件后请人工查看确认，平台不会自动转动云台或发起对讲。', 'warn', '事件安全说明') +
      (eventOnly ? '' : '<a class="button" href="#/baby">' + CH.icon('baby') + '平台分析</a>');
    return u.pageHead('事件中心', '', actions) +
      '<div class="event-layout"><div>' + filters(s) + '<div class="row" style="margin-bottom:12px;flex-wrap:wrap">' + chips + '</div>' +
      '<section class="card"><div class="event-feed" id="events-feed">' + feed() + '</div></section>' +
      '</div><div>' + (eventOnly || !s.devices.length ? '' :
        '<details class="card card-pad mb-3"><summary>近期设备上报</summary><p class="field-hint">设备原生上报指设备自己推送上来的告警；平台分析指本程序按画面或声音自行判断后生成的提醒（如移动侦测、声音侦测），两者来源不同但都会在左侧事件流中出现。设备声明来自 ONVIF 事件主题，不代表检测已开启。</p><div id="events-observed">' + observed() + '</div></details>') + settingsCard + '</div></div>';
  }

  function mount() {
    if (CH.auth.state.role !== 'event' && CH.api.eventImage) {
      mediaAbort = new AbortController();
      if (global.IntersectionObserver) observer = new global.IntersectionObserver(function(entries) {
        entries.forEach(function(entry) { if (entry.isIntersecting) loadShot(entry.target); });
      });
      document.getElementById('events-feed').addEventListener('click', eventClick);
      observeShots();
    }
    unsubscribe = CH.store.subscribe('events', refresh);
    unsubscribeStatus = CH.store.subscribe('settings', refresh);
    var deviceSelect = document.getElementById('events-device');
    var sourceSelect = document.getElementById('events-source');
    function changeFilter() {
      if (historyRows !== null || document.getElementById('events-search').disabled) return historySearch([]);
      refresh();
    }
    if (deviceSelect) deviceSelect.addEventListener('change', function () { deviceFilter = deviceSelect.value; changeFilter(); });
    if (sourceSelect) sourceSelect.addEventListener('change', function () { sourceFilter = sourceSelect.value; changeFilter(); });
    document.getElementById('events-search').addEventListener('click', function () { return historySearch([]); });
    document.getElementById('events-older').addEventListener('click', function () { if (cursor) return historySearch(previous.concat(cursor)); });
    document.getElementById('events-newer').addEventListener('click', function () { if (previous.length) return historySearch(previous.slice(0, -1)); });
    document.getElementById('events-live').addEventListener('click', function () { liveEvents(true); });
    ['events-start', 'events-end'].forEach(function (name) {
      document.getElementById(name).addEventListener('change', function () { liveEvents(false); });
    });
    var buttons = document.querySelectorAll('[data-type]');
    buttons.forEach(function (btn) {
      btn.addEventListener('click', function () {
        typeFilter = btn.getAttribute('data-type');
        buttons.forEach(function (item) { item.setAttribute('aria-pressed', String(btn === item)); });
        changeFilter();
      });
    });
    var switches = document.querySelectorAll('[id^="rule-"]');
    switches.forEach(function (sw) {
      sw.addEventListener('change', async function () {
        var key = sw.id.replace(/^rule-/, '');
        var current = CH.store.state.eventRules;
        if (sw.disabled || CH.safety.stopped() || !CH.auth.requireAdmin('修改提醒规则')) {
          sw.checked = !current[key] || current[key].enabled;
          return;
        }
        var token = CH.api.getToken();
        var rules = Object.assign({}, current);
        rules[key] = { enabled: sw.checked };
        // 后端接收整份规则。串行保存，避免两个并行请求互相覆盖。
        switches.forEach(function (item) { item.disabled = true; });
        try {
          var res = await CH.api.saveEventRules(rules);
          if (token !== CH.api.getToken()) return;
          if (!res.ok) throw new Error();
          CH.store.state.eventRules = rules;
          u.toast(sw.checked ? '已开启提醒' : '已关闭提醒', 'ok');
        } catch (_) {
          if (token !== CH.api.getToken()) return;
          sw.checked = !current[key] || current[key].enabled;
          u.toast('提醒规则保存失败，请检查连接和管理员权限', 'error');
        } finally {
          switches.forEach(function (item) { item.disabled = CH.safety.stopped() || !CH.auth.isAdmin(); });
        }
      });
    });
  }

  function unmount() {
    if (mediaAbort) mediaAbort.abort();
    if (observer) observer.disconnect();
    if (shown && shown.open) shown.close();
    images.forEach(function(item){ if (item.url) URL.revokeObjectURL(item.url); });
    images.clear();
    mediaRows = [];
    mediaAbort = observer = shown = null;
    requestId++;
    historyRows = null; cursor = ''; previous = [];
    if (unsubscribe) unsubscribe();
    if (unsubscribeStatus) unsubscribeStatus();
    unsubscribeStatus = unsubscribe = null;
  }

  CH.router.register('events', { title: '事件中心', render: render, mount: mount, unmount: unmount });
})(window);
