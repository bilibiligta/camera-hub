/* 婴儿监测：不可关闭的免责声明 + 仅提醒事件 + 限流/夜间免打扰 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  function render() {
    var s = CH.store.state;
    var u = CH.ui;
    var isAdmin = CH.auth.isAdmin();
    var alerts = s.events.filter(function (e) { return e.Type === 'baby_cry'; });
    var dnd = s.settings.nightDND;

    var disclaimer =
      '<section class="baby-disclaimer" role="note">' +
        CH.icon('alert') +
        '<div><h2>仅提醒 · 非安全保证 · 不可无人值守依赖</h2>' +
        '<p>哭声识别属于算法辅助提醒，<strong>不是安全保证，也不是医疗或监护设备</strong>。' +
        '算法存在漏报与误报：没有提醒不代表没有情况，请按家庭看护习惯定期人工查看。' +
        '任何提醒都<strong>请人工查看确认</strong>，不要把提醒当作孩子已经得到照顾。</p></div>' +
      '</section>';

    var noActuator =
      '<div class="note-box is-warn">' + CH.icon('shield') +
        '<span>本页提醒<strong>不会</strong>驱动云台转动，<strong>不会</strong>自动发起对讲或自动发声安抚。' +
        '如需操作，必须由人手动完成。</span></div>';

    var feed = alerts.length ? alerts.map(function (e) {
      return '<div class="event-item">' +
        '<span class="event-icon">' + CH.icon('baby') + '</span>' +
        '<div class="event-main">' +
          '<div class="event-title">疑似哭声提醒 · 请人工查看确认</div>' +
          '<div class="event-desc">' + u.esc(deviceName(e.DeviceID)) + ' · 仅提醒，非诊断结论</div>' +
        '</div>' +
        '<time class="event-time">' + u.fmtDateTime(e.Timestamp) + '</time>' +
      '</div>';
    }).join('') : u.emptyState('暂无哭声提醒', '没有提醒不代表没有情况，请定期人工查看', 'baby');

    var rateSettings =
      '<section class="card">' +
        '<div class="card-head"><h2>提醒设置</h2>' +
          (isAdmin ? '<span class="badge badge-ok">管理员可修改</span>' : '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
        '</div>' +
        '<div class="settings-group">' +
          '<div class="setting-row"><div class="setting-text"><strong>哭声识别</strong>' +
            '<p>关闭后不再产生该类提醒；不影响画面查看与本地录像。</p></div>' +
            CH.ui.switchHTML('baby-algo', '启用识别', s.settings.algorithmEnabled && s.eventRules.baby_cry.enabled,
              '', !isAdmin || !s.settings.algorithmEnabled) +
          '</div>' +
          '<div class="setting-row"><div class="setting-text"><strong>通知冷却时间</strong>' +
            '<p>同一类提醒在冷却期内合并，避免通知轰炸。</p></div>' +
            '<div class="field-inline"><input id="baby-cooldown" type="number" min="1" max="60" step="1" value="' +
              s.settings.notifyCooldownMin + '" style="width:86px"' + (isAdmin ? '' : ' disabled') + '>' +
              '<span class="small muted">分钟</span></div>' +
          '</div>' +
          '<div class="setting-row"><div class="setting-text"><strong>夜间免打扰</strong>' +
            '<p>' + s.settings.nightStart + '–' + s.settings.nightEnd + ' 暂停推送通知；事件仍记录在事件中，需人工查看。</p></div>' +
            CH.ui.switchHTML('baby-dnd', '启用免打扰', dnd, '', !isAdmin) +
          '</div>' +
          '<div class="setting-row"><div class="setting-text"><strong>提醒发送时固定话术</strong>' +
            '<p>所有提醒均包含「请人工查看确认」，不出现确定性结论。</p></div>' +
            '<span class="badge badge-primary">已启用</span>' +
          '</div>' +
        '</div>' +
      '</section>';

    return u.pageHead('婴儿监测',
      '算法提醒仅作辅助，请人工查看确认。',
      '<a class="button" href="#/events">' + CH.icon('list') + '查看全部事件</a>') +
      disclaimer + noActuator +
      '<div class="event-layout"><div>' +
        '<div class="section-title">哭声提醒（' + alerts.length + '）</div>' +
        '<section class="card"><div class="event-feed">' + feed + '</div></section>' +
      '</div><div>' +
        '<div class="baby-reminder">' + CH.icon('bell') + '通知已限流' +
        (dnd ? ' · 夜间免打扰中' : '') + '</div>' +
        '<div class="mt-4">' + rateSettings + '</div>' +
      '</div></div>';
  }

  function deviceName(id) {
    var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
    return d ? d.Name : '占位设备';
  }

  function save(patch, message) {
    if (!CH.auth.requireAdmin('修改提醒设置')) {
      CH.router.render();
      return;
    }
    CH.api.saveSettings(patch).then(function (res) {
      if (!res.ok) {
        CH.ui.toast('提醒设置保存失败：' + (res.error || '未知错误'), 'error');
        CH.router.render();
        return;
      }
      CH.store.updateSettings(patch);
      CH.ui.toast((res.localOnly && res.localOnly.length ? '仅本机界面偏好：' : '') + message, 'ok');
      CH.router.render();
    });
  }

  function mount() {
    var algo = document.getElementById('baby-algo');
    if (algo) algo.addEventListener('change', function () {
      var rules = Object.assign({}, CH.store.state.eventRules);
      rules.baby_cry = Object.assign({}, rules.baby_cry, { enabled: algo.checked });
      CH.api.saveEventRules(rules).then(function (res) {
        if (!res.ok) {
          CH.ui.toast('提醒设置保存失败：' + (res.error || '未知错误'), 'error');
          CH.router.render();
          return;
        }
        CH.store.set({ eventRules: rules }, 'events');
        CH.ui.toast((res.demo ? '演示模式：' : '') + (algo.checked ? '哭声提醒已开启' : '哭声提醒已关闭'), 'warn');
        CH.router.render();
      });
    });

    var dnd = document.getElementById('baby-dnd');
    if (dnd) dnd.addEventListener('change', function () { save({ nightDND: dnd.checked }, '夜间免打扰已更新'); });

    var cooldown = document.getElementById('baby-cooldown');
    if (cooldown) cooldown.addEventListener('change', function () {
      var value = Math.max(1, Math.min(60, Number(cooldown.value) || 5));
      save({ notifyCooldownMin: value }, '通知冷却设为 ' + value + ' 分钟');
    });
  }

  CH.router.register('baby', { title: '婴儿监测', render: render, mount: mount });
})(window);
