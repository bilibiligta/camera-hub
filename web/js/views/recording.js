/* 本地录像管理。录像开关和预览播放器的静音状态相互独立。 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var u = CH.ui;
  var weekdays = ['日', '一', '二', '三', '四', '五', '六'];
  var page = 0;
  var pageSize = 30;
  var pollTimer;
  var unsubscribe;
  var missingPolicies = '';
  var currentPlayback;
  var archivePlayer;
  function stopArchive() {
    if (archivePlayer) archivePlayer.dispose();
    archivePlayer = null;
  }
  var selected = new Set();
  var visible = new Map();
  var archiveJob;
  var archiveVersion = 0;
  var selectionPath;
  var archiveNotice = '';
  var archiveErrors = new Map();

  function resetSelection() {
    selected.clear();
    archiveErrors.clear();
    archiveNotice = '';
    archiveVersion++;
  }
  var archiveFilter = {deviceId:'', from:'', to:''};
  CH.store.subscribe('auth', function () {
    stopArchive();
    if (currentPlayback) currentPlayback.close();
    page = 0;
    archiveFilter = {deviceId:'', from:'', to:''};
    resetSelection();
    visible.clear();
    if (archiveJob) archiveJob.abort();
    archiveJob = null;
  });

  function policyFor(id) {
    return CH.store.state.recordPolicies.find(function (p) { return p.deviceId === id; });
  }

  function fmtSize(mb) {
    return mb > 0 && mb < 1 ? Math.max(1, Math.round(mb * 1024)) + ' KB' : u.fmtSize(mb);
  }

  function scheduleFor(p) {
    var s = p.schedule || {};
    var rows = Array.isArray(s.periods) && s.periods.length ? s.periods : (s.start || s.end || s.days?.length ? [s] : []);
    return { enabled: !!s.enabled, continuous: !!s.continuous, periods: rows.map(function (row) {
      return { days: (row.days || []).slice(), start: row.start, end: row.end };
    }) };
  }

  function schedulePayload(plan) {
    var out = { enabled: plan.enabled, continuous: plan.continuous };
    if (plan.periods.length === 1) Object.assign(out, plan.periods[0]);
    else if (plan.periods.length) out.periods = plan.periods;
    return out;
  }

  var modeLabels = {manual:'仅手动', event:'事件录像', continuous:'持续录像', schedule:'定时录像', both:'定时及事件'};
  function recordingMode(p) {
    if (p.schedule?.continuous) return 'continuous';
    if (!p.schedule?.enabled) return p.eventRecording === false ? 'manual' : 'event';
    return p.eventRecording === false ? 'schedule' : 'both';
  }

  function scheduleLabel(s) {
    if (s.continuous) return '全天持续录像';
    if (!s.enabled) return '未开启定时录像';
    return s.periods.map(function (row) {
      var days = row.days.length === 7 ? '每天' : '周' + row.days.map(function (n) { return weekdays[n]; }).join('、');
      return u.esc(days + ' ' + row.start + ' – ' + (row.end <= row.start ? '次日 ' : '') + row.end);
    }).join('<br>');
  }

  function button(key, value, label, disabled, style) {
    return '<button type="button" class="button button-sm ' + (style || '') + '" data-' + key + '="' +
      u.esc(value) + '"' + (disabled ? ' disabled' : '') + '>' + label + '</button>';
  }

  function stateCell(device, p, locked) {
    var active = p.recording || p.starting;
    var enabled = CH.store.state.settings.recordEnabled && p.enabled && device.Enabled && device.Capabilities.Record;
    var detail = !device.Enabled ? '设备已停用' : !device.Capabilities.Record ? '设备未启用录像能力'
      : !p.enabled ? '策略已停用' : !CH.store.state.settings.recordEnabled ? '录像总开关已关闭'
      : p.error || '待机';
    if (active) {
      var kind = ({ manual: '手动', motion: '事件', schedule: recordingMode(p) === 'continuous' ? '持续' : '定时' })[p.kind] || '';
      detail = p.starting ? '正在等待首帧' : kind + '录像中';
    } else if (p.buffering) {
      detail = '预录 ' + Number(p.bufferedSeconds || 0) + ' / ' + Number(p.eventPreSeconds) + ' 秒' +
        (p.eventPending ? ' · 延录中' : '') + (p.partialWindow ? ' · 上次预录不足' : '');
    }
    return button('capture', device.ID, active ? '停止录像' : '开始录像', locked || (!active && !enabled),
      active ? 'button-danger' : 'button-primary') +
      '<div class="field-hint" role="status">' + u.esc(detail) + '</div>' +
      (p.audioWarning ? '<div class="field-hint" role="status">' + u.esc(p.audioWarning) + '</div>' : '');
  }

  function renderDevice(device, locked) {
    var p = policyFor(device.ID);
    var title = '<td><strong>' + u.esc(device.Name) + '</strong><div class="field-hint">' +
      u.esc(device.ID) + '</div>' +
      (device.Protocol === 'onvif' ? button('archive',device.ID,'设备存储',!CH.auth.isAdmin()) : '') + '</td>';
    if (!p) return '<tr>' + title + '<td colspan="3">暂未加载录像策略，请刷新</td></tr>';
    var pct = p.quotaMB > 0 ? Math.round(100 * p.usedMB / p.quotaMB) : 0;
    return '<tr>' + title + '<td data-status="' + u.esc(device.ID) + '">' + stateCell(device, p, locked) + '</td>' +
      '<td><div class="record-summary"><div class="small nowrap">' + fmtSize(p.usedMB) + ' / ' + (p.quotaMB ? fmtSize(p.quotaMB) : '未设置') + '</div>' +
        '<div class="progress' + (pct >= 90 ? ' is-danger' : pct >= 75 ? ' is-warn' : '') + '" style="margin-top:6px">' +
        '<span style="width:' + Math.min(100, pct) + '%"></span></div>' +
        '<div class="field-hint">' + modeLabels[recordingMode(p)] + ' · ' + Number(p.segmentMinutes || 5) + ' 分钟分段 · ' + p.retentionDays + ' 天 · ' + (p.audio ? '已请求录音' : '仅视频') + ' · ' + (p.profile === 'sub' ? '子码流' : '主码流') + '</div>' +
        (p.eventRecording && p.eventWindowEnabled ? '<div class="field-hint">事件前 ' + Number(p.eventPreSeconds) + ' 秒 · 事件后 ' +
          Number(p.eventPostSeconds) + ' 秒</div>' : p.eventRecording ? '<div class="field-hint">仅录事后 · 未开启预录</div>' : '') + '</div>' +
        button('policy', device.ID, '录像策略', locked) + '</td>' +
      '<td><div class="small record-times' + (p.schedule?.enabled ? '' : ' inactive') + '">' + scheduleLabel(scheduleFor(p)) + '</div>' +
        button('schedule', device.ID, '设置时段', locked) + '</td></tr>';
  }

  // 只接受本页后端列出的成品分片。文件名与 record.segmentName 保持一致。
  function validClip(r) {
    var id = r.DeviceID;
    if (typeof id !== 'string' || !id || id !== id.trim() || /^\.|\.$|[\\/:\x00-\x1f]/.test(id)) return false;
    return typeof r.ID === 'string' && r.ID.startsWith(id + '/') &&
      /^\d{8}_\d{6}(?:_[A-Za-z2-7]{12}_\d{6,})?\.mp4$/.test(r.ID.slice(id.length + 1));
  }

  function archiveActions() {
    var busy = !!archiveJob;
    return button('select-page', '', selected.size === visible.size ? '取消全选' : '全选本页', busy || !visible.size) +
      '<span class="small" role="status">本页已选 ' + selected.size + ' 段</span>' +
      button('batch-download', '', '批量下载', busy || !selected.size) +
      button('batch-delete', '', '批量删除', busy || !selected.size || !CH.auth.isAdmin(), 'button-danger');
  }

  function drawArchive() {
    var el = document.getElementById('record-archive');
    if (el) el.innerHTML = archiveHTML();
  }

  function archiveHTML() {
    var s = CH.store.state;
    visible.clear();
    if (selectionPath !== s.settings.recordingPath || s.storage.listUnavailable || s.storage.loading) {
      resetSelection();
      selectionPath = s.settings.recordingPath;
    }
    if (s.storage.loading) return '<div class="card-pad" role="status">正在读取录像目录…</div>';
    if (s.storage.listUnavailable) return '<div class="card-pad" role="status">未能读取录像列表，请检查目录并刷新。</div>';
    var filtered = s.recordings.filter(function (r) {
      if (archiveFilter.deviceId && r.DeviceID !== archiveFilter.deviceId) return false;
      if (archiveFilter.from && new Date(r.Start || 0) < new Date(archiveFilter.from + 'T00:00:00')) return false;
      if (archiveFilter.to && new Date(r.Start || 0) > new Date(archiveFilter.to + 'T23:59:59.999')) return false;
      return true;
    });
    var pages = Math.max(1, Math.ceil(filtered.length / pageSize));
    page = Math.max(0, Math.min(page, pages - 1));
    var current = filtered.slice(page * pageSize, (page + 1) * pageSize);
    current.forEach(function (r) { if (validClip(r)) visible.set(r.ID, r); });
    selected.forEach(function (id) { if (!visible.has(id)) selected.delete(id); });
    var rows = current.map(function (r) {
      var disabled = !!archiveJob || !visible.has(r.ID);
      var device = s.devices.find(function (d) { return d.ID === r.DeviceID; });
      return '<div class="event-item"><input type="checkbox" aria-label="选择录像 ' + u.esc(r.Source) +
        '" data-select-recording="' + u.esc(r.ID) + '"' + (selected.has(r.ID) ? ' checked' : '') +
        (disabled ? ' disabled' : '') + '><div class="event-main">' +
        '<div class="event-title">' + u.esc(device ? device.Name : r.DeviceID) + ' · ' +
          u.esc(u.fmtDateTime(r.End || r.Start)) + ' · ' + fmtSize(r.SizeMB) + '</div>' +
        '<div class="event-desc" style="overflow-wrap:anywhere">' + u.esc(r.Source) + '</div>' +
        (archiveErrors.has(r.ID) ? '<div role="alert">' + u.esc(archiveErrors.get(r.ID)) + '</div>' : '') +
        '<div class="row mt-2">' + button('replay', r.ID, CH.icon('play') + '回放', disabled) +
          button('download', r.ID, CH.icon('download') + '下载', disabled) +
          button('delete', r.ID, CH.icon('trash') + '删除', disabled || !CH.auth.isAdmin()) +
        '</div></div></div>';
    }).join('');

    var options = '<select id="archive-device"><option value="">全部设备</option>' + s.devices.map(function(d){return '<option value="'+u.esc(d.ID)+'"'+(archiveFilter.deviceId===d.ID?' selected':'')+'>'+u.esc(d.Name)+'</option>';}).join('') + '</select>' +
      '<input id="archive-from" type="date" value="'+u.esc(archiveFilter.from)+'"><input id="archive-to" type="date" value="'+u.esc(archiveFilter.to)+'">';
    return '<div class="card-head"><h2>已完成的录像</h2><span class="sub">' + filtered.length + ' / ' + s.recordings.length + ' 个分片</span></div>' +
      '<div class="row" style="padding:10px;gap:8px">' + options + button('archive-filter', '', '筛选', !!archiveJob) + '</div>' +
      (rows ? '<div class="row" style="padding:0 10px 10px" id="record-actions">' + archiveActions() + '</div>' : '') +
      '<div class="small" style="padding:0 10px" role="status" id="archive-result">' + u.esc(archiveNotice) + '</div>' +
      '<div class="event-feed">' + (rows || u.emptyState('暂无录像', '停止录制或完成一个分片后，刷新即可查看。', 'play')) + '</div>' +
      (pages > 1 ? '<div class="card-foot row-between">' + button('page', page - 1, '上一页', !!archiveJob || !page) +
        (page + 1) + ' / ' + pages + button('page', page + 1, '下一页', !!archiveJob || page + 1 === pages) + '</div>' : '');
  }

  function deviceTableHTML() {
    var s = CH.store.state;
    if (s.storage.loading) return '<div class="card-pad" role="status">正在读取录像策略…</div>';
    if (s.storage.policiesUnavailable) return '<div class="card-pad" role="status">未能读取录像策略，请检查连接并刷新。</div>';
    var locked = CH.safety.stopped() || !CH.auth.isAdmin();
    var rows = s.devices.map(function (d) { return renderDevice(d, locked); }).join('');
    return rows ? '<div class="table-wrap"><table class="data-table record-table"><thead><tr><th>设备</th><th>手动录像</th>' +
      '<th>占用 / 上限</th><th>定时录像</th></tr></thead><tbody>' + rows + '</tbody></table></div>'
      : u.emptyState('暂无设备', '请先添加支持录像的摄像头。', 'camera');
  }

  function storageHTML() {
    var s = CH.store.state;
    var used = s.storage.loading ? '统计中' : s.storage.available ? fmtSize(s.storage.usedGB * 1024) : '暂无统计';
    var hasAudio = s.recordPolicies.some(function (p) { return p.enabled && p.audio; });
    var audio = s.storage.loading || s.storage.policiesUnavailable ? '' :
      hasAudio ? '部分录像策略已允许录音。' : '当前设备策略默认只保存视频。';
    var parts = '';
    if (!s.storage.loading && s.storage.available && s.storage.postMB > 0) {
      parts = '<div class="field-hint">总占用包含待归档原片 ' + fmtSize(s.storage.postMB) + '。';
      if (s.storage.orphanPostMB > 0) {
        parts += '其中遗留原片 ' + fmtSize(s.storage.orphanPostMB) + '，已超过 24 小时且未在写入。系统会保留这些文件。';
      }
      parts += '</div>';
    }
    return '<h2 style="margin:0;font-size:15px">录像目录总占用</h2>' +
      '<div class="storage-value">' + used + '</div>' +
      parts +
      '<div class="small mono" style="overflow-wrap:anywhere">' + u.esc(s.settings.recordingPath) + '</div>' +
      '<div class="field-hint">' + audio + '录像目录可在设置中修改。</div>';
  }

  function render() {
    var s = CH.store.state;
    var stopped = CH.safety.stopped();
    var locked = stopped || !CH.auth.isAdmin();
    return u.pageHead('录像管理', '录像保存在本地。预览的声音开关只改变当前播放器的音量。', button('refresh', '', '刷新')) +
      '<div class="event-layout" id="record-grid">' +
        '<div><section class="card"><div class="card-head"><h2>设备录像</h2></div>' +
          '<div id="record-devices">' + deviceTableHTML() + '</div>' +
          '<div class="card-foot">达到保留天数或容量上限后，系统将按设备清理最早的分片。正在写入的分片会保留。</div>' +
        '</section><section class="card mt-4" id="record-archive">' + archiveHTML() + '</section></div>' +
        '<aside><section class="card card-pad">' +
          u.switchHTML('record-master', '允许录像', s.settings.recordEnabled && !stopped, '关闭后立即结束所有录像', locked) +
          '<div class="field-hint mt-3">' + (stopped ? '已安全停用。' : '定时录像按服务器当地时间运行。') + '</div>' +
        '</section><section class="card card-pad storage-card mt-4" id="record-storage">' +
          storageHTML() + '</section></aside></div>';
  }

  function refresh() {
    var token = CH.api.getToken();
    if (!token || CH.auth.state.role === 'event') return Promise.resolve();
    var path = CH.store.state.settings.recordingPath;
    return Promise.allSettled([CH.refreshRecordData(), CH.api.loadSafetyStatus()]).then(function (data) {
      if (token !== CH.api.getToken() || path !== CH.store.state.settings.recordingPath ||
          CH.router.currentView() !== 'recording') return;
      var safety = data[1].value;
      if (safety) {
        CH.store.updateSettings({ recordEnabled: !!safety.record_enabled, automationEnabled: !!safety.automation_enabled,
          safetyStopped: !!safety.safety_stopped });
      }
      if (!data[0].value || !safety) {
        u.toast('部分录像信息未能刷新，请检查后端连接和存储目录', 'error');
      }
      CH.router.render();
    });
  }

  async function showArchive(btn, id) {
    if (!CH.auth.requireAdmin('查看设备存储')) return;
    btn.disabled = true;
    btn.textContent = '读取中…';
    function stamp(value) { return value ? u.esc(new Date(value).toLocaleString()) : '未知'; }
    function range(item) { return stamp(item.from) + ' 至 ' + stamp(item.until); }
    try {
      var index = await CH.api.loadDeviceArchive(id);
      if (!btn.isConnected || !CH.auth.isAdmin()) return;
      var body = index.count ? '<p>设备报告 ' + Number(index.count) + ' 个录像通道</p>' : '<p>设备未返回录像。</p>';
      if (index.from || index.until) body += '<p>总范围 ' + range(index) + '</p>';
      if (index.replay_service && index.windows?.length) {
        body += '<label class="field mt-2">回放起点（本地时间，留空由设备决定）' +
          '<input id="archive-start" type="datetime-local" step="1"></label>';
      }
      (index.windows || []).forEach(function (item) {
        body += '<div class="row-between mt-2"><span>通道 ' + Number(item.index) + ' · ' + range(item) + '</span>' +
          (index.replay_service ? '<button type="button" class="button button-sm" data-archive-replay="' + Number(item.index) + '">播放</button>' : '') + '</div>';
      });
      if (index.count > 8) body += '<p>最多展示前 8 个通道。</p>';
      body += '<p class="field-hint">时间按浏览器时区显示，范围内可能有空档。设备存储可能是 SD 卡或录像机。' +
        (index.replay_service ? '设备声明支持回放，尚未验证播放。' : '设备未声明回放服务。') + '</p>';
      u.openModal({title:'设备存储',subtitle:CH.store.state.devices.find(function(d){return d.ID===id;})?.Name,
        tone:'info', icon:'camera', body:body + '<div id="archive-stage" hidden class="player-stage mt-3" style="aspect-ratio:16/9;position:relative"></div>',
        danger:false, confirmText:'关闭', onClose:stopArchive, onOpen:function(modal){
          modal.querySelectorAll('[data-archive-replay]').forEach(function(play){
            play.addEventListener('click', async function(){
              var input = modal.querySelector('#archive-start');
              if (!input.reportValidity()) return;
              var channel = Number(play.dataset.archiveReplay);
              var start;
              if (input.value) {
                var at = new Date(input.value);
                var item = index.windows.find(function(w){ return w.index === channel; });
                if (!Number.isFinite(+at) || +at - at.getTimezoneOffset()*60000 !== input.valueAsNumber) {
                  u.toast('本地时间无效，请重新选择','warn');
                  return;
                }
                if (!item || +at < Date.parse(item.from || index.from) || +at > Date.parse(item.until || index.until)) {
                  u.toast('所选时间超出该通道的录像范围','warn');
                  return;
                }
                start = at.toISOString();
              }
              play.disabled=true; play.textContent='连接中…';
              try {
                stopArchive();
                var stage = modal.querySelector('#archive-stage');
                stage.hidden = false;
                archivePlayer = CH.WebRTCPlayer.attach({container:stage, deviceId:id,
                  archiveIndex:channel, archiveStart:start, autoRecover:false});
              } catch (_) { u.toast('设备存储回放失败，请检查 ONVIF Replay 服务','warn'); }
              finally { play.disabled=false; play.textContent='播放'; }
            });
          });
        }});
    } catch (err) {
      u.toast(err.status === 400 ? '设备未提供可用的 ONVIF 录像查询服务' : '设备存储读取失败，请检查连接和录像查询权限', 'warn');
    } finally { btn.disabled=false; btn.textContent='设备存储'; }
  }

  async function savePolicy(id, p, patch) {
    var session = CH.api.getToken();
    var res = await CH.api.saveRecordPolicy(id, patch);
    if (session !== CH.api.getToken() || policyFor(id) !== p) return;
    if (!res.ok) { u.toast('保存失败，' + res.error, 'error'); return true; }
    var next = res.data && CH.normalizeRecordPolicy(res.data);
    if (!next || (next.deviceId && next.deviceId !== id) ||
        (patch.schedule && (!next.schedule || JSON.stringify(scheduleFor(next)) !== JSON.stringify(scheduleFor(patch)))) ||
        (patch.segmentMinutes !== undefined && next.segmentMinutes !== patch.segmentMinutes)) {
      u.toast('服务器返回的录像设置与提交内容不一致，请刷新后核对', 'error');
      return true;
    }
    Object.assign(p, next);
    CH.router.render();
  }

  function editPolicy(d, p) {
    if (!CH.auth.requireAdmin('修改录像策略')) return;
    var canRecordAudio = !!CH.store.state.settings.audioRecord;
    var mode = recordingMode(p);
    var gb = p.quotaMB >= 1024 && p.quotaMB % 1024 === 0;
    u.openModal({
      title: '录像策略', subtitle: d.Name, tone: 'info', icon: 'camera', danger: false, confirmText: '保存',
      body: u.switchHTML('policy-enabled', '启用该设备录像', p.enabled, '关闭后停止该设备的所有录像') +
        '<label class="field mt-3">录像方式<select id="policy-mode">' +
        Object.keys(modeLabels).map(function (key) {
          return '<option value="' + key + '"' + (key === mode ? ' selected' : '') + '>' + modeLabels[key] + '</option>';
        }).join('') + '</select></label>' +
        '<p class="field-hint">持续录像优先。选择定时及事件时，时段内只按计划录制，时段外由事件触发。连续告警每段最长 30 分钟。预录持续取流，填 0 可关闭。</p>' +
        '<div class="record-pair mt-3"><label class="field">事件前（秒）<input id="policy-pre" type="number" min="0" max="3600" required value="' +
          Number(p.eventPreSeconds ?? 150) + '"></label><label class="field">事件后（秒）<input id="policy-post" type="number" min="1" max="3600" required value="' +
          Number(p.eventPostSeconds ?? 150) + '"></label></div>' +
        '<p class="field-hint">默认前后合计 5 分钟。刚启动或断流时，预录可能不足。</p>' +
        u.switchHTML('policy-reminders', '婴儿提醒与国标告警也保存录像', !!p.recordReminders,
          '仅在事件录像模式生效。国标分类告警需同时开启国标告警和对应类别规则。不会操作云台、对讲或广播。', false) +
        '<label class="field mt-3">普通录像分段（分钟，下次启动录像生效）<input id="policy-segment" type="number" min="1" max="60" step="1" required value="' +
          Number(p.segmentMinutes || 5) + '"></label>' +
        u.switchHTML('policy-audio', '录制声音', canRecordAudio && p.audio,
          canRecordAudio ? '新录像生效，摄像头需提供音轨' : '请先启用加载项 record_audio 或 Docker 的 record.audio', !canRecordAudio) +
        '<label class="field mt-3">录像码流<select id="policy-profile"><option value="main"' + (p.profile !== 'sub' ? ' selected' : '') + '>主码流</option>' +
          (d.SubStreamURL ? '<option value="sub"' + (p.profile === 'sub' ? ' selected' : '') + '>子码流</option>' : '') + '</select></label>' +
        '<label class="field mt-3">保留天数<input type="number" min="1" max="365" required id="policy-days" value="' +
          Number(p.retentionDays) + '"></label>' +
        '<div class="record-pair record-quota mt-3"><label class="field">容量上限 <input type="number" min="1" required id="policy-quota" value="' +
          (gb ? p.quotaMB / 1024 : p.quotaMB) + '"></label>' +
          '<label class="field">单位<select id="policy-unit" aria-label="容量单位"><option' + (!gb ? ' selected' : '') + '>MB</option>' +
          '<option' + (gb ? ' selected' : '') + '>GB</option></select></label></div>' +
        '<p class="field-hint">缩短保留时间或调低配额后，超出的旧录像会在下一次清理时删除。</p>',
      onConfirm: function (modal) {
        var days = modal.querySelector('#policy-days');
        var quota = modal.querySelector('#policy-quota');
        var mb = Number(quota.value) * (modal.querySelector('#policy-unit').value === 'GB' ? 1024 : 1);
        if (!days.reportValidity() || !quota.reportValidity() || !modal.querySelector('#policy-pre').reportValidity() ||
            !modal.querySelector('#policy-post').reportValidity() || !modal.querySelector('#policy-segment').reportValidity()) return true;
        if (!Number.isSafeInteger(mb * 1048576)) { u.toast('容量超出支持范围', 'error'); return true; }
        var patch = { enabled: modal.querySelector('#policy-enabled').checked, retentionDays: Number(days.value), quotaMB: mb };
        patch.profile = modal.querySelector('#policy-profile').value;
        var selectedMode = modal.querySelector('#policy-mode').value;
        if (canRecordAudio) patch.audio = modal.querySelector('#policy-audio').checked;
        else if (p.audio) patch.audio = false;
        patch.eventRecording = selectedMode === 'event' || selectedMode === 'both';
        patch.eventWindowEnabled = patch.eventRecording;
        patch.recordReminders = patch.eventRecording && modal.querySelector('#policy-reminders').checked;
        patch.eventPreSeconds = Number(modal.querySelector('#policy-pre').value);
        patch.eventPostSeconds = Number(modal.querySelector('#policy-post').value);
        patch.segmentMinutes = Number(modal.querySelector('#policy-segment').value);
        if (!Number.isInteger(patch.eventPreSeconds) || patch.eventPreSeconds < 0 || patch.eventPreSeconds > 3600 ||
            !Number.isInteger(patch.eventPostSeconds) || patch.eventPostSeconds < 1 || patch.eventPostSeconds > 3600 ||
            !Number.isInteger(patch.segmentMinutes) || patch.segmentMinutes < 1 || patch.segmentMinutes > 60) {
          u.toast('请检查事件前后时长和分段分钟数', 'warn'); return true;
        }
        if (selectedMode !== mode) {
          var schedule = scheduleFor(p);
          schedule.continuous = selectedMode === 'continuous';
          schedule.enabled = schedule.continuous || selectedMode === 'schedule' || selectedMode === 'both';
          if (schedule.enabled && !schedule.continuous && !schedule.periods.length) {
            u.toast('请先用设置时段保存日期和时间', 'warn');
            return true;
          }
          patch.schedule = schedulePayload(schedule);
        }
        return savePolicy(d.ID, p, patch);
      }
    });
  }

  function periodHTML(row, index) {
    var days = weekdays.map(function (label, i) {
      return '<label class="nowrap"><input type="checkbox" name="weekday" value="' + i + '"' +
        (row.days.includes(i) ? ' checked' : '') + '>周' + label + '</label>';
    }).join('');
    return '<fieldset class="mt-3" data-period style="min-width:0;border:1px solid var(--border)">' +
      '<legend>时段 <span data-number>' + (index + 1) + '</span></legend><div class="day-pills">' + days + '</div>' +
      '<div class="row mt-2"><label>开始 <input type="time" required data-start value="' + u.esc(row.start) + '"></label>' +
      '<label>结束 <input type="time" required data-end value="' + u.esc(row.end) + '"></label>' +
      button('remove-period', '', '移除') + '</div></fieldset>';
  }

  function editSchedule(d, p) {
    if (!CH.auth.requireAdmin('修改录像时段')) return;
    var plan = scheduleFor(p);
    var blank = {days: [], start: '', end: ''};
    u.openModal({
      title: '定时录像', subtitle: d.Name, tone: 'info', icon: 'camera', danger: false, confirmText: '保存时段',
      body: u.switchHTML('schedule-enabled', '启用定时录像', plan.enabled && !plan.continuous) +
        (plan.continuous ? '<p class="field-hint">启用定时录像将替代持续录像。关闭时只保存时段。</p>' : '') +
        '<p class="field-hint">按服务器当地时间，勾选开始日。结束早于开始会跨到次日，时间相同表示 24 小时。重叠时段只录一次。</p>' +
        '<div data-periods>' + (plan.periods.length ? plan.periods : [blank]).map(periodHTML).join('') + '</div>' +
        '<div class="mt-3">' + button('add-period', '', '添加时段') + '</div>',
      onOpen: function (modal) {
        var list = modal.querySelector('[data-periods]');
        modal.querySelector('[data-add-period]').addEventListener('click', function () {
          list.insertAdjacentHTML('beforeend', periodHTML(blank, list.children.length));
          list.lastElementChild.querySelector('input').focus();
        });
        list.addEventListener('click', function (event) {
          var remove = event.target.closest('[data-remove-period]');
          if (!remove) return;
          remove.closest('[data-period]').remove();
          list.querySelectorAll('[data-number]').forEach(function (el, i) { el.textContent = i + 1; });
        });
      },
      onConfirm: function (modal) {
        var timed = modal.querySelector('#schedule-enabled').checked;
        var rows = modal.querySelectorAll('[data-period]');
        if (timed && !rows.length) { u.toast('请添加至少一个录像时段', 'warn'); return true; }
        var periods = [];
        var clock = /^([01]\d|2[0-3]):[0-5]\d$/;
        for (var i = 0; i < rows.length; i++) {
          var start = rows[i].querySelector('[data-start]'), end = rows[i].querySelector('[data-end]');
          var days = Array.from(rows[i].querySelectorAll('[name=weekday]:checked'), function (input) { return Number(input.value); });
          if (!days.length || days.length !== new Set(days).size || days.some(function (n) { return !Number.isInteger(n) || n < 0 || n > 6; }) ||
              !start.reportValidity() || !end.reportValidity() || !clock.test(start.value) || !clock.test(end.value)) {
            u.toast('请检查第 ' + (i + 1) + ' 个时段的星期和起止时间', 'warn');
            return true;
          }
          periods.push({ days: days, start: start.value, end: end.value });
        }
        var schedule = schedulePayload({enabled: timed || plan.continuous, continuous: plan.continuous && !timed, periods: periods});
        // saveRecordPolicy 完整传递 schedule，旧 saveRecordPlan 仅序列化单时段。
        return savePolicy(d.ID, p, {schedule: schedule});
      }
    });
  }

  function capture(btn, d, p) {
    if (!CH.auth.requireAdmin('控制录像')) return;
    var stopping = p.recording || p.starting;
    btn.disabled = true;
    btn.dataset.busy = 'true';
    btn.textContent = stopping ? '正在停止…' : '等待首帧…';
    var call = stopping ? CH.api.stopRecording : CH.api.startRecording;
    call(d.ID, stopping ? undefined : { audio: !!p.audio, profile: p.profile || 'main' }).then(function (res) {
      if (!res.ok) u.toast('录像操作失败，' + res.error, 'error');
      else u.toast(stopping ? (p.kind === 'schedule' && recordingMode(p) === 'continuous' ? '已暂停至服务器次日零点' : '已结束录像') : '已收到首帧，开始保存录像', 'ok');
      return refresh();
    }).finally(function () { delete btn.dataset.busy; btn.disabled = false; });
  }

  // 媒体只通过带认证头的请求读取，地址和下载文件名中都不含会话信息。
  function mediaRequest(id, download, signal) {
    return CH.api.mediaRequest(id, download, signal);
  }

  CH.replayEvent = replay;
  function replay(id, offset) {
    if (currentPlayback) currentPlayback.close();
    var dialog = document.createElement('dialog');
    dialog.className = 'card card-pad';
    dialog.setAttribute('aria-label', '本地录像回放');
    dialog.style.cssText = 'width:min(820px,94vw);max-height:90vh;color:inherit;margin:auto;overflow:auto';
    dialog.innerHTML = '<div class="row-between"><strong>本地录像回放</strong>' +
      '<button class="button" type="button">关闭</button></div>' +
      '<p role="status">正在加载录像…</p><video hidden controls playsinline preload="metadata" style="width:100%;max-height:68vh"></video>' +
      '<div hidden data-stage class="player-stage" style="aspect-ratio:16/9;position:relative"></div>' +
      '<div class="row mt-2"><button type="button" class="button button-sm" data-compatible>兼容播放</button>' +
      '<button type="button" class="button button-sm" data-sound hidden>开启声音</button></div>';
    var video = dialog.querySelector('video'), text = dialog.querySelector('p');
    var controller = new AbortController();
    var objectURL, player;
    var stage = dialog.querySelector('[data-stage]'), compat = dialog.querySelector('[data-compatible]');
    var sound = dialog.querySelector('[data-sound]');
    function releaseFile() {
      controller.abort();
      video.onplaying = video.onerror = video.onloadedmetadata = null;
      video.pause();
      video.removeAttribute('src');
      video.load();
      video.hidden = true;
      if (objectURL) URL.revokeObjectURL(objectURL);
      objectURL = null;
    }
    function releasePlayer() {
      if (player) {
        player.setAudioEnabled?.(false);
        player.dispose();
        player = null;
      }
      sound.hidden = true;
      sound.textContent = '开启声音';
    }
    var listening = false;
    sound.onclick = function () {
      if (!player?.setAudioEnabled) return;
      listening = player.setAudioEnabled(!listening);
      sound.textContent = listening ? '关闭声音' : '开启声音';
    };
    compat.onclick = function () {
      if (!dialog.open || compat.disabled) return;
      releaseFile();
      releasePlayer();
      listening = false;
      stage.hidden = false;
      compat.disabled = true;
      text.textContent = '正在连接兼容回放…';
      function failed() {
        text.textContent = '兼容回放失败，请稍后重试或下载原文件。';
        compat.disabled = false;
        compat.textContent = '重试兼容播放';
        sound.hidden = true;
      }
      try {
        player = CH.WebRTCPlayer.attach({container:stage, recordingId:id, recordingOffset:offset,
          deviceId:'recording:' + id.split('/')[0], autoRecover:false,
          onStatus:function (state) {
            if (!dialog.open) return;
            if (state === 'error') failed();
            if (state === 'live') {
              text.textContent = offset > 0 ? '兼容播放中，已定位到告警附近的关键帧' : '兼容播放中';
              sound.hidden = false;
            }
          }});
      } catch (_) { failed(); }
    };
    var close = function () { dialog.close(); };
    dialog.querySelector('button').onclick = close;
    global.addEventListener('hashchange', close);
    dialog.addEventListener('close', function () {
      global.removeEventListener('hashchange', close);
      releaseFile();
      releasePlayer();
      dialog.remove();
      if (currentPlayback === dialog) currentPlayback = null;
    }, { once: true });
    document.body.appendChild(dialog);
    currentPlayback = dialog;
    dialog.showModal();
    mediaRequest(id, false, controller.signal).then(function (res) { return res.blob(); }).then(function (blob) {
      if (!dialog.open || controller.signal.aborted) return;
      text.textContent = '点击播放，含音轨的录像将播放声音。';
      video.onplaying = function () { text.textContent = ''; };
      video.hidden = false;
      objectURL = URL.createObjectURL(blob);
      video.onerror = function () { text.textContent = '浏览器无法解码原文件，请选择兼容播放。'; };
      if (Number.isFinite(offset) && offset >= 0) {
        video.onloadedmetadata = function () {
          video.currentTime = Math.max(0, Math.min(offset, video.duration - 0.1));
          text.textContent = '已定位到告警时刻附近，点击播放。';
        };
      }
      video.src = objectURL;
    }).catch(function (err) {
      if (!controller.signal.aborted && err.name !== 'AbortError') text.textContent = err.message || '录像加载失败';
    });
    return dialog;
  }

  async function saveClip(id, index, target, signal) {
    var name = id.split('/')[1];
    var handle = target.file;
    if (target.batch) name = (index + 1) + '-' + name;
    if (target.directory) {
      // 已存在的同名文件必须保留，只有明确不存在时才允许创建。
      try {
        await target.directory.getFileHandle(name);
        throw new Error('exists');
      } catch (err) {
        if (err.name !== 'NotFoundError') throw err;
      }
    }
    signal.throwIfAborted();
    var res = await mediaRequest(id, true, signal);
    try {
      signal.throwIfAborted();
      if (!res.body || res.status !== 200 || !/^video\/mp4(?:;|$)/i.test(res.headers.get('Content-Type')) ||
          res.headers.get('Content-Length') === '0') throw new Error('invalid media');
      if (target.directory) handle = await target.directory.getFileHandle(name, {create:true});
      if (handle) {
        await res.body.pipeTo(await handle.createWritable(), {signal:signal});
        return;
      }
      var blob = await res.blob();
      if (!blob.size) throw new Error('empty media');
      signal.throwIfAborted();
      var url = URL.createObjectURL(blob);
      var link = document.createElement('a');
      link.href = url; link.download = name;
      document.body.appendChild(link);
      try { link.click(); }
      finally {
        link.remove();
        setTimeout(function () { URL.revokeObjectURL(url); }, 1000);
      }
    } finally {
      if (res.body && !res.bodyUsed) await res.body.cancel().catch(function () {});
    }
  }

  function clipError(err) {
    if (err.message === 'exists') return '目标目录已有同名文件，未覆盖';
    if (err.status === 404) return '录像已不存在，请刷新';
    if (err.status === 409) return '分片仍在录制';
    if (err.status === 401 || err.status === 403) return '没有操作权限';
    return '操作失败，请检查连接和存储权限';
  }

  function manageClips(deleting, single) {
    if (archiveJob || (deleting && !CH.auth.requireAdmin('删除录像'))) return;
    var ids = single ? [single] : Array.from(selected);
    var version = archiveVersion;
    var listing = CH.store.state.recordings;
    var session = CH.api.getToken();
    function current() {
      return session && session === CH.api.getToken() && version === archiveVersion &&
        CH.router.currentView() === 'recording' && selectionPath === CH.store.state.settings.recordingPath &&
        listing === CH.store.state.recordings &&
        !CH.store.state.storage.listUnavailable && !CH.store.state.storage.loading &&
        (!deleting || CH.auth.isAdmin());
    }
    function valid(id) {
      var row = visible.get(id);
      return row && row.ID === id && validClip(row) && listing.includes(row) && (single === id || selected.has(id));
    }
    if (!ids.length || !current() || !ids.every(valid)) {
      u.toast('请在当前页重新选择有效录像', 'warn');
      return;
    }

    async function execute(dialog) {
      if (archiveJob) return;
      if (!current() || !ids.every(valid)) { u.toast('权限或列表已改变，请重新选择', 'warn'); return; }
      var job = archiveJob = new AbortController();
      var target = {batch: !single};
      var done = new Set(), failed = 0, unknown = 0;
      archiveNotice = deleting ? '正在删除…' : '正在准备下载…';
      archiveErrors.clear();
      drawArchive();
      try {
        if (!deleting) {
          if (single && global.showSaveFilePicker) {
            target.file = await global.showSaveFilePicker({suggestedName: single.split('/')[1]});
          } else if (!single && global.showDirectoryPicker) {
            target.directory = await global.showDirectoryPicker({mode:'readwrite'});
          }
        }
        // 顺序处理，避免并发读取大分片。身份或目录变化后不能发送下一条请求。
        for (var i = 0; i < ids.length; i++) {
          var id = ids[i];
          if (job.signal.aborted || dialog?.isConnected === false || !current() || !valid(id)) break;
          var progress = dialog?.querySelector?.('[data-modal-ok]') || document.getElementById('archive-result');
          if (progress) progress.textContent = (deleting ? '正在删除 ' : '正在下载 ') + (i + 1) + ' / ' + ids.length;
          try {
            if (deleting) {
              var res = await CH.api.deleteRecording(id);
              if (!res.ok || res.data?.status !== 'deleted') throw res;
            } else {
              await saveClip(id, i, target, job.signal);
            }
            done.add(id);
          } catch (err) {
            if (job.signal.aborted) return;
            if (deleting && !err.status) {
              unknown++;
              archiveErrors.set(id, '删除结果未知，请刷新核对');
            } else {
              failed++;
              archiveErrors.set(id, clipError(err));
            }
            if (err.status === 401 || err.status === 403) break;
          }
        }
        if (job.signal.aborted) return;
        var skipped = ids.length - done.size - failed - unknown;
        if (current()) {
          done.forEach(function (id) { selected.delete(id); });
          if (deleting && done.size) CH.store.state.recordings = listing.filter(function (r) { return !done.has(r.ID); });
        }
        var browser = !deleting && !target.file && !target.directory;
        archiveNotice = (deleting ? '已删除 ' : browser ? '已提交浏览器下载 ' : '已保存 ') + done.size +
          ' 段，失败 ' + failed + ' 段' + (unknown ? '，结果未知 ' + unknown + ' 段，请刷新核对' : '') +
          (skipped ? '，未执行 ' + skipped + ' 段' : '') + (browser && done.size ? '。请核对浏览器下载列表' : '');
        u.toast(archiveNotice, done.size === ids.length ? 'ok' : 'warn');
      } catch (err) {
        if (job.signal.aborted) return;
        archiveNotice = '';
        if (err.name !== 'AbortError') u.toast('无法打开保存位置，请检查浏览器权限', 'error');
        return;
      } finally {
        if (archiveJob === job) {
          archiveJob = null;
          drawArchive();
        }
      }
      if (deleting && (done.size || unknown)) return refresh();
    }

    if (!deleting && single) return execute();
    u.confirm({
      title: deleting ? (single ? '删除这段录像？' : '批量删除录像？') : '批量下载录像？',
      message: (single ? '将永久删除 ' + single.split('/')[1] + '。' :
        (deleting ? '将永久删除已选的 ' : '将依次下载已选的 ') + ids.length + ' 段录像。') +
        (deleting ? '删除后无法恢复。' : global.showDirectoryPicker ? '请选择保存目录，同名文件将跳过。' : '浏览器可能要求允许多文件下载。'),
      danger: deleting, tone: deleting ? 'danger' : 'info', confirmText: deleting ? '确认删除' : '开始下载',
      onConfirm: execute
    });
  }

  // 轮询仅读取状态，不在每次刷新时遍历 NAS 或打断编辑。
  function poll(grid) {
    if (!grid.isConnected) return;
    CH.api.request('GET', '/api/v1/record/status').then(function (statuses) {
      if (!grid.isConnected) return;
      grid.querySelectorAll('[data-status]').forEach(function (cell) {
        var id = cell.dataset.status;
        var p = policyFor(id), status = statuses[id];
        var device = CH.store.state.devices.find(function (d) { return d.ID === id; });
        if (!p || !status || !device || cell.querySelector('[data-busy]')) return;
        var next = { recording: status.recording, starting: status.starting, kind: status.kind, error: status.error,
          audioWarning: status.audio_warning || '', buffering: !!status.buffering, bufferedSeconds: status.buffered_seconds || 0,
          eventPending: !!status.event_pending, partialWindow: !!status.partial_window };
        if (Object.keys(next).every(function (key) { return p[key] === next[key]; })) return;
        Object.assign(p, next);
        cell.innerHTML = stateCell(device, p, CH.safety.stopped() || !CH.auth.isAdmin());
      });
    }).catch(function () { /* 刷新按钮可重试加载。 */ }).finally(function () {
      if (grid.isConnected) pollTimer = setTimeout(function () { poll(grid); }, 5000);
    });
  }

  function bindSwitch(id, key) {
    var el = document.getElementById(id);
    el.addEventListener('change', function () {
      if (!CH.auth.requireAdmin('修改录像开关')) { el.checked = !el.checked; return; }
      var patch = {}; patch[key] = el.checked;
      el.disabled = true;
      CH.api.saveSettings(patch).then(function (res) {
        if (!res.ok) { u.toast('开关保存失败，' + res.error, 'error'); CH.router.render(); return; }
        CH.store.updateSettings(patch);
        return refresh();
      }).finally(function () { el.disabled = false; });
    });
  }

  function mount() {
    var grid = document.getElementById('record-grid');
    document.querySelector('[data-refresh]').onclick = refresh;
    bindSwitch('record-master', 'recordEnabled');
    clearTimeout(pollTimer);
    if (CH.store.state.storage.loading) {
      unsubscribe = CH.store.subscribe('storage', function () {
        if (!grid.isConnected || CH.store.state.storage.loading) return;
        unsubscribe();
        unsubscribe = null;
        document.getElementById('record-devices').innerHTML = deviceTableHTML();
        document.getElementById('record-archive').innerHTML = archiveHTML();
        document.getElementById('record-storage').innerHTML = storageHTML();
      });
    }
    if (CH.api.getToken() && CH.auth.state.unlocked && CH.auth.state.role !== 'event') {
      pollTimer = setTimeout(function () { poll(grid); }, 2500);
      var missing = CH.store.state.storage.loading ? '' : CH.store.state.devices.filter(function (d) { return !policyFor(d.ID); })
        .map(function (d) { return d.ID; }).sort().join(',');
      if (missing && missing !== missingPolicies) refresh();
      missingPolicies = missing;
    }
    grid.addEventListener('change', function (event) {
      var id = event.target.dataset.selectRecording;
      if (archiveJob || !visible.has(id)) return;
      if (event.target.checked) selected.add(id);
      else selected.delete(id);
      document.getElementById('record-actions').innerHTML = archiveActions();
    });
    grid.addEventListener('click', function (event) {
      var btn = event.target.closest('button');
      if (!btn || btn.disabled) return;
      var data = btn.dataset;
      if (data.selectPage !== undefined) {
        if (archiveJob) return;
        selected = selected.size === visible.size ? new Set() : new Set(visible.keys());
        drawArchive();
      } else if (data.page !== undefined) {
        if (archiveJob) return;
        resetSelection();
        page = Number(data.page);
        drawArchive();
      } else if (data.archive) showArchive(btn, data.archive);
      else if (data.archiveFilter !== undefined) {
        if (archiveJob) return;
        var from = (document.getElementById('archive-from') || {}).value || '';
        var to = (document.getElementById('archive-to') || {}).value || '';
        if (from && to && from > to) { u.toast('开始日期不能晚于结束日期', 'warn'); return; }
        archiveFilter = {deviceId: (document.getElementById('archive-device') || {}).value || '', from:from, to:to};
        resetSelection();
        page = 0;
        drawArchive();
      }
      else if (data.replay && visible.has(data.replay)) replay(data.replay);
      else if (data.download) return manageClips(false, data.download);
      else if (data.delete) return manageClips(true, data.delete);
      else if (data.batchDownload !== undefined) return manageClips(false);
      else if (data.batchDelete !== undefined) return manageClips(true);
      else {
        var id = data.capture || data.schedule || data.policy;
        var device = CH.store.state.devices.find(function (d) { return d.ID === id; });
        var p = policyFor(id);
        if (!device || !p) return;
        if (data.capture) capture(btn, device, p);
        if (data.policy) editPolicy(device, p);
        if (data.schedule) editSchedule(device, p);
      }
    });
  }

  function unmount() {
    stopArchive();
    clearTimeout(pollTimer);
    if (unsubscribe) unsubscribe();
    unsubscribe = null;
  }

  CH.router.register('recording', { title: '录像管理', render: render, mount: mount, unmount: unmount });
})(window);
