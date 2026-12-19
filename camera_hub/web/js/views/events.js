/* 事件中心：事件流 + 每类事件开关 + 限流/免打扰状态 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var typeFilter = 'all';

  function render() {
    var s = CH.store.state;
    var u = CH.ui;
    var isAdmin = CH.auth.isAdmin();
    var stopped = CH.safety.stopped();
    var filtered = s.events.filter(function (e) { return typeFilter === 'all' || e.Type === typeFilter; });

    var chips = '<button class="button button-sm" type="button" data-type="all" aria-pressed="' + (typeFilter === 'all') + '">全部</button>' +
      CH.store.EVENT_TYPES.map(function (t) {
        return '<button class="button button-sm" type="button" data-type="' + t.key + '" aria-pressed="' +
          (typeFilter === t.key) + '">' + t.label + '</button>';
      }).join('');

    var feed = filtered.length ? filtered.map(function (e) {
      var t = CH.store.eventType(e.Type) || { label: e.Type, icon: 'bell', level: 'normal' };
      var device = s.devices.find(function (d) { return d.ID === e.DeviceID; });
      return '<div class="event-item' + (t.level === 'alert' ? ' is-alert' : '') + '">' +
        '<span class="event-icon">' + CH.icon(t.icon) + '</span>' +
        '<div class="event-main">' +
          '<div class="event-title">' + t.label + ' · 请人工查看确认</div>' +
          '<div class="event-desc">' + u.esc(device ? device.Name : '占位设备') + ' · ' +
            u.esc((e.Data && e.Data.summary) || t.desc) + '</div>' +
        '</div>' +
        '<time class="event-time">' + u.fmtDateTime(e.Timestamp) + '</time>' +
      '</div>';
    }).join('') : u.emptyState('没有匹配的事件', '换个类型筛选看看', 'bell');

    var rules = CH.store.EVENT_TYPES.map(function (t) {
      var rule = s.eventRules[t.key] || { enabled: true, notify: true };
      return '<div class="event-rule">' +
        '<span class="event-rule-name">' + CH.icon(t.icon) + t.label + '</span>' +
        CH.ui.switchHTML('rule-' + t.key, '开启', rule.enabled && !stopped,
          rule.notify ? '记录并推送提醒' : '仅记录，不推送', !isAdmin || stopped) +
      '</div>';
    }).join('');

    var settingsCard =
      '<section class="card">' +
        '<div class="card-head"><h2>事件类型开关</h2>' +
          (isAdmin ? '<span class="badge badge-ok">管理员</span>' : '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
        '</div>' +
        '<div class="card-pad" style="padding-top:8px"><div class="event-rule-list">' + rules + '</div></div>' +
        '<div class="card-foot">' +
          '通知冷却 ' + s.settings.notifyCooldownMin + ' 分钟 · ' +
          (s.settings.nightDND ? '夜间免打扰 ' + s.settings.nightStart + '–' + s.settings.nightEnd : '夜间免打扰关闭') +
        '</div>' +
      '</section>';

    var headActions = CH.ui.infoHint(
      '事件仅作提醒，均需人工查看确认；不会自动驱动云台或对讲。' +
      '算法事件<strong>不会</strong>自动转动云台、<strong>不会</strong>自动发起对讲或发声；如需操作请人工确认后手动进行。',
      'warn', '事件安全说明') +
      '<a class="button" href="#/baby">' + CH.icon('baby') + '婴儿监测说明</a>';
    return u.pageHead('事件中心', '', headActions) +
      '<div class="event-layout"><div>' +
        '<div class="row" style="margin-bottom:12px">' + chips + '</div>' +
        '<section class="card"><div class="event-feed">' + feed + '</div></section>' +
      '</div><div>' +
        '<div>' + CH.ui.infoHint(
          '通知已合并限流；夜间免打扰期间事件仍记录在本地，可在事件中查看。', '', '通知说明') +
          '<span class="small muted"> 通知说明</span></div>' +
        '<div class="mt-4">' + settingsCard + '</div>' +
      '</div></div>';
  }

  function mount() {
    document.querySelectorAll('[data-type]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        typeFilter = btn.getAttribute('data-type');
        CH.router.render();
      });
    });
    document.querySelectorAll('[id^="rule-"]').forEach(function (sw) {
      sw.addEventListener('change', function () {
        if (!CH.auth.requireAdmin('修改事件开关')) { sw.checked = !sw.checked; return; }
        var key = sw.id.replace(/^rule-/, '');
        var rules = Object.assign({}, CH.store.state.eventRules);
        rules[key] = Object.assign({}, rules[key] || {}, { enabled: sw.checked });
        CH.api.saveEventRules(rules).then(function (res) {
          if (!res.ok) {
            CH.ui.toast('事件规则保存失败：' + (res.error || '未知错误'), 'error');
            CH.router.render();
            return;
          }
          CH.store.set({ eventRules: rules }, 'events');
          CH.ui.toast((res.demo ? '演示模式：' : '') + (sw.checked ? '事件已开启' : '事件已关闭'), sw.checked ? 'ok' : 'warn');
          CH.router.render();
        });
      });
    });
  }

  CH.router.register('events', { title: '事件中心', render: render, mount: mount });
})(window);
