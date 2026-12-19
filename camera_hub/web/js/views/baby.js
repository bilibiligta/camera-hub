/* 婴儿监测：不可关闭的免责声明 + 仅提醒事件 + 算法配置（启用/模型/置信度/仅提醒动作） */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  var MODELS = [
    { key: 'baby-cry-basic', label: '哭声识别 · 基础模型' },
    { key: 'baby-cry-enhanced', label: '哭声识别 · 增强模型（预留）' }
  ];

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

    var modelOptions = MODELS.map(function (m) {
      return '<option value="' + m.key + '"' + (m.key === s.settings.algorithmModel ? ' selected' : '') + '>' +
        m.label + '</option>';
    }).join('');
    var confidencePct = Math.round((Number(s.settings.algorithmConfidence) || 0) * 100);

    var algoConfig =
      '<section class="card">' +
        '<div class="card-head"><h2>算法配置</h2>' +
          (isAdmin ? '<span class="badge badge-ok">管理员可修改</span>' : '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
        '</div>' +
        '<div class="card-pad">' +
          '<div class="setting-row" style="padding-left:0;padding-right:0">' +
            '<div class="setting-text"><strong>启用哭声识别</strong>' +
              '<p>关闭后不再产生该类提醒；不影响画面查看与本地录像。</p></div>' +
            CH.ui.switchHTML('algo-enabled', '启用', s.settings.algorithmEnabled, '', !isAdmin) +
          '</div>' +
          '<div class="field mt-3"><label for="algo-model">识别模型</label>' +
            '<select id="algo-model"' + (isAdmin ? '' : ' disabled') + '>' + modelOptions + '</select>' +
            '<span class="field-hint">预留下拉，可插拔模型；增强模型为占位项，实际以本地部署为准。</span></div>' +
          '<div class="volume-row mt-4">' +
            '<div class="row-between"><label class="small strong" for="algo-confidence">置信度阈值</label>' +
            '<span class="mono" id="algo-confidence-value">' + confidencePct + '%</span></div>' +
            '<input id="algo-confidence" type="range" min="30" max="95" step="5" value="' + confidencePct + '"' +
              (isAdmin ? '' : ' disabled') + '>' +
            '<span class="field-hint">阈值越高越保守（漏报可能增加）；所有提醒仍需人工确认。</span>' +
          '</div>' +
          '<div class="field mt-4"><label for="algo-action">事件动作</label>' +
            '<input id="algo-action" type="text" value="仅提醒（notify）" readonly>' +
            '<span class="field-hint">算法事件<strong>只能提醒</strong>，不提供云台、对讲、发声等执行器动作选项；由人确认后手动操作。</span></div>' +
          (isAdmin ? '<div class="row mt-4"><button class="button button-primary" type="button" id="algo-save">' +
            CH.icon('check') + '保存算法配置</button></div>' : '') +
          '<div class="mt-3">' + u.noteBox(
            '<strong>仅提醒 · 非安全保证 · 不可无人值守依赖。</strong>算法配置不提供任何执行器动作，注入的事件只产生提醒。', 'warn') + '</div>' +
        '</div>' +
      '</section>';

    var rateSettings =
      '<section class="card">' +
        '<div class="card-head"><h2>提醒设置</h2>' +
          (isAdmin ? '<span class="badge badge-ok">管理员可修改</span>' : '<span class="lock-inline">' + CH.icon('lock') + '仅查看</span>') +
        '</div>' +
        '<div class="settings-group">' +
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
        '<div class="mt-4">' + algoConfig + '</div>' +
        '<div class="mt-4">' + rateSettings + '</div>' +
      '</div></div>';
  }

  function deviceName(id) {
    var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
    return d ? d.Name : '未关联设备';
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

  function saveAlgo() {
    if (!CH.auth.requireAdmin('修改算法配置')) return;
    var enabled = document.getElementById('algo-enabled').checked;
    var model = document.getElementById('algo-model').value;
    var confidence = (Number(document.getElementById('algo-confidence').value) || 70) / 100;
    CH.api.saveAlgorithm({ enabled: enabled, model: model, confidence: confidence, action: 'notify' })
      .then(function (res) {
        if (!res.ok) { CH.ui.toast('算法配置保存失败：' + (res.error || '未知错误'), 'error'); return; }
        CH.store.updateSettings({
          algorithmEnabled: enabled,
          algorithmModel: model,
          algorithmConfidence: confidence,
          algorithmAction: 'notify'
        });
        CH.ui.toast((res.demo ? '演示模式：' : '') +
          (enabled ? '算法配置已保存（仅提醒）' : '算法已停用'), enabled ? 'ok' : 'warn');
        CH.router.render();
      });
  }

  function mount() {
    var slider = document.getElementById('algo-confidence');
    if (slider) slider.addEventListener('input', function () {
      var el = document.getElementById('algo-confidence-value');
      if (el) el.textContent = slider.value + '%';
    });

    var saveBtn = document.getElementById('algo-save');
    if (saveBtn) saveBtn.addEventListener('click', saveAlgo);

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
