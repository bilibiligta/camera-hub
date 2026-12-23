/* 事件中心与本地分析共用同一份后端事件快照。更新列表时保留筛选和编辑状态。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;
  var typeFilter = 'all', deviceFilter = '', sourceFilter = '';
  var unsubscribe, unsubscribeStatus;

  function localDetection(e) {
    var detector = e.Data && e.Data.detector;
    return (detector === 'local-cry' && e.Type === 'baby_cry') || (detector === 'local-motion' && e.Type === 'motion') ||
      (detector === 'local-sound' && e.Type === 'sound');
  }

  function describe(e, type) {
    var data = e.Data || {};
    var parts = [];
    if (localDetection(e)) {
      parts.push(e.Type === 'baby_cry' ? '本地哭声分类 · 请人工查看确认' : e.Type === 'motion' ? '本地灰度帧差' : '本地音量检测');
      if (Number.isFinite(data.score) && data.score >= 0 && data.score <= 1) {
        parts.push('检测得分 ' + Math.round(data.score * 100) + '%');
      }
    } else if (e.Type === 'baby_cry') {
      parts.push(data.source==='local-model'?'本地 YAMNet 分类，供人工复核':'外部哭声提醒，非安全保证，不可无人值守依赖');
    } else {
      if (e.Type === 'gb28181_alarm') {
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

  function eventItem(e) {
    var t = CH.store.eventType(e.Type) || {label: e.Type, icon: 'bell'};
    var device = CH.store.state.devices.find(function (d) { return d.ID === e.DeviceID; });
    var title = e.Type === 'baby_cry' ? '疑似哭声提醒' : t.label;
    return '<div class="event-item' + (t.level === 'alert' ? ' is-alert' : '') + '">' +
      '<span class="event-icon">' + CH.icon(t.icon) + '</span>' +
      '<div class="event-main"><div class="event-title">' + u.esc(title) + ' · 请人工查看确认</div>' +
      '<div class="event-desc">' + u.esc(device ? device.Name : e.DeviceID || '未关联设备') + ' · ' +
      u.esc(describe(e, t)) + '</div></div>' +
      '<time class="event-time">' + u.fmtDateTime(e.Timestamp) + '</time></div>';
  }

  CH.localDetection = localDetection;
  CH.eventItem = eventItem;

  // 来源语义：设备原生上报 = 设备自己推上来的告警；平台本地分析 = 本程序按画面/声音自行判断后的提醒。
  var ORIGIN_LABELS = {native: '设备原生上报', local: '平台本地分析', unknown: '来源未标注'};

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
      var phase = {idle:'未订阅', connecting:'连接中', subscribed:'已订阅', retrying:'重试中'}[status];
      var parts = [];
      if (native.size) parts.push('设备原生 ' + Array.from(native).join('、'));
      if (local.size) parts.push('本地分析 ' + Array.from(local).join('、'));
      var text = parts.length ? '已收到 ' + parts.join('；')
        : device.Capabilities?.Events ? '已订阅，近期无上报' : '近期无上报';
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
      '</select></div>';
  }

  function feed() {
    var events = CH.store.state.events.filter(function (e) { return (typeFilter === 'all' || e.Type === typeFilter) &&
      (!deviceFilter || e.DeviceID === deviceFilter) && (!sourceFilter || origin(e) === sourceFilter); });
    return events.length ? events.map(eventItem).join('') : u.emptyState('没有匹配的事件', '新事件会自动出现在这里', 'bell');
  }

  function refresh() {
    var el = document.getElementById('events-feed');
    if (el) el.innerHTML = feed();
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
          t.key === 'motion' || t.key === 'human' ? '同时允许联动录像' : '', !isAdmin || stopped || s.rulesUnavailable) +
        '</div>';
    }).join('');
    var eventOnly = CH.auth.state.role === 'event';
    var status = s.rulesUnavailable ? '提醒规则加载失败，请重新加载页面。'
      : stopped ? '已停用，恢复安全默认后可修改规则。'
      : s.settings.automationEnabled ? '自动化已开启。' : '自动化已关闭。请在录像管理中开启自动化联动，设备订阅与提醒规则才会生效。';
    var settingsCard = eventOnly ? '<section class="card card-pad">当前账号仅可查看事件。</section>' :
      '<section class="card"><div class="card-head"><h2>提醒规则</h2>' +
        (isAdmin ? '<span class="badge badge-ok">管理员</span>' : '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
      '</div><div class="card-pad" style="padding-top:8px"><div class="event-rule-list">' + rules + '</div></div>' +
      '<div class="card-foot">' + status + '关闭规则后仍可查看收到的事件。同设备、同通道、同来源的同类提醒间隔至少 30 秒。移动和人形联动录像还需启用本地录像及对应设备的录像策略。</div></section>';
    var actions = u.infoHint('收到事件后请人工查看确认，平台不会自动转动云台或发起对讲。', 'warn', '事件安全说明') +
      (isAdmin && !s.settings.automationEnabled ? '<a class="button" href="#/recording">前往开启自动化联动</a>' : '') +
      (eventOnly ? '' : '<a class="button" href="#/baby">' + CH.icon('baby') + '本地分析</a>');
    return u.pageHead('事件中心', '', actions) +
      '<div class="event-layout"><div>' + filters(s) + '<div class="row" style="margin-bottom:12px;flex-wrap:wrap">' + chips + '</div>' +
      '<section class="card"><div class="event-feed" id="events-feed">' + feed() + '</div></section>' +
      '</div><div>' + (eventOnly || !s.devices.length ? '' :
        '<details class="card card-pad mb-3"><summary>近期设备上报</summary><p class="field-hint">设备原生上报指设备自己推送上来的告警；平台本地分析指本程序按画面或声音自行判断后生成的提醒（如移动侦测、声音侦测），两者来源不同但都会在左侧事件流中出现。设备声明来自 ONVIF 事件主题，不代表检测已开启。</p><div id="events-observed">' + observed() + '</div></details>') + settingsCard + '</div></div>';
  }

  function mount() {
    unsubscribe = CH.store.subscribe('events', refresh);
    unsubscribeStatus = CH.store.subscribe('settings', refresh);
    var deviceSelect = document.getElementById('events-device');
    var sourceSelect = document.getElementById('events-source');
    if (deviceSelect) deviceSelect.addEventListener('change', function () { deviceFilter = deviceSelect.value; refresh(); });
    if (sourceSelect) sourceSelect.addEventListener('change', function () { sourceFilter = sourceSelect.value; refresh(); });
    var buttons = document.querySelectorAll('[data-type]');
    buttons.forEach(function (btn) {
      btn.addEventListener('click', function () {
        typeFilter = btn.getAttribute('data-type');
        buttons.forEach(function (item) { item.setAttribute('aria-pressed', String(btn === item)); });
        refresh();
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
          u.toast((res.demo ? '演示模式下' : '') + (sw.checked ? '已开启提醒' : '已关闭提醒'), 'ok');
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
    if (unsubscribe) unsubscribe();
    if (unsubscribeStatus) unsubscribeStatus();
    unsubscribeStatus = unsubscribe = null;
  }

  CH.router.register('events', { title: '事件中心', render: render, mount: mount, unmount: unmount });
})(window);
