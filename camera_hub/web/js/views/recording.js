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
  var activeDownloads = new Set();
  var archiveFilter = {deviceId:'', from:'', to:''};
  CH.store.subscribe('auth', function () {
    if (currentPlayback) currentPlayback.close();
    activeDownloads.forEach(function (controller) { controller.abort(); });
    activeDownloads.clear();
  });

  function policyFor(id) {
    return CH.store.state.recordPolicies.find(function (p) { return p.deviceId === id; });
  }

  function fmtSize(mb) {
    return mb > 0 && mb < 1 ? Math.max(1, Math.round(mb * 1024)) + ' KB' : u.fmtSize(mb);
  }

  function scheduleFor(p) {
    var s = p.schedule || {};
    return {
      continuous: !!s.continuous, enabled: !!s.enabled, days: Array.isArray(s.days) ? s.days.slice() : [1, 2, 3, 4, 5, 6, 0],
      start: s.start || '00:00', end: s.end || '00:00'
    };
  }

  var modeLabels = {manual:'仅手动', event:'事件录像', continuous:'持续录像', schedule:'定时录像', both:'定时及事件'};
  function recordingMode(p) {
    var plan = scheduleFor(p);
    if (plan.continuous) return 'continuous';
    if (!plan.enabled) return p.eventRecording === false ? 'manual' : 'event';
    if (p.eventRecording !== false) return 'both';
    return plan.days.length === 7 && plan.start === plan.end ? 'continuous' : 'schedule';
  }

  function scheduleLabel(s) {
    if (s.continuous) return '全天持续录像';
    if (!s.enabled) return '未开启定时录像';
    var days = s.days.length === 7 ? '每天' : '周' + s.days.map(function (n) { return weekdays[n]; }).join('、');
    return days + ' ' + s.start + ' – ' + (s.end <= s.start ? '次日 ' : '') + s.end;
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
    }
    return button('capture', device.ID, active ? '停止录像' : '开始录像', locked || (!active && !enabled),
      active ? 'button-danger' : 'button-primary') +
      '<div class="field-hint" role="status">' + u.esc(detail) + '</div>';
  }

  function renderDevice(device, locked) {
    var p = policyFor(device.ID);
    var title = '<td><strong>' + u.esc(device.Name) + '</strong><div class="field-hint">' +
      u.esc(device.ID) + '</div>' +
      (device.Protocol === 'onvif' ? button('archive',device.ID,'设备存储',!CH.auth.isAdmin()) : '') + '</td>';
    if (!p) return '<tr>' + title + '<td colspan="3">暂未加载录像策略，请刷新</td></tr>';
    var pct = p.quotaMB > 0 ? Math.round(100 * p.usedMB / p.quotaMB) : 0;
    return '<tr>' + title + '<td data-status="' + u.esc(device.ID) + '">' + stateCell(device, p, locked) + '</td>' +
      '<td><div class="small nowrap">' + fmtSize(p.usedMB) + ' / ' + (p.quotaMB ? fmtSize(p.quotaMB) : '未设置') + '</div>' +
        '<div class="progress' + (pct >= 90 ? ' is-danger' : pct >= 75 ? ' is-warn' : '') + '" style="margin-top:6px">' +
        '<span style="width:' + Math.min(100, pct) + '%"></span></div>' +
        '<div class="field-hint">' + modeLabels[recordingMode(p)] + ' · ' + p.retentionDays + ' 天 · ' + (p.audio ? '含音频' : '仅视频') + ' · ' + (p.profile === 'sub' ? '子码流' : '主码流') + '</div>' +
        button('policy', device.ID, '录像策略', locked) + '</td>' +
      '<td><div class="small">' + u.esc(scheduleLabel(scheduleFor(p))) + '</div>' +
        button('schedule', device.ID, '设置时段', locked) + '</td></tr>';
  }

  function archiveHTML() {
    var s = CH.store.state;
    if (s.storage.loading) return '<div class="card-pad" role="status">正在读取录像目录…</div>';
    if (s.storage.listUnavailable) return '<div class="card-pad" role="status">未能读取录像列表，请检查目录并刷新。</div>';
    var filtered = s.recordings.filter(function (r) {
      if (archiveFilter.deviceId && r.DeviceID !== archiveFilter.deviceId) return false;
      if (archiveFilter.from && new Date(r.Start || 0) < new Date(archiveFilter.from + 'T00:00:00')) return false;
      if (archiveFilter.to && new Date(r.Start || 0) > new Date(archiveFilter.to + 'T23:59:59')) return false;
      return true;
    });
    var pages = Math.max(1, Math.ceil(filtered.length / pageSize));
    page = Math.max(0, Math.min(page, pages - 1));
    var rows = filtered.slice(page * pageSize, (page + 1) * pageSize).map(function (r) {
      var device = s.devices.find(function (d) { return d.ID === r.DeviceID; });
      return '<div class="event-item"><div class="event-main">' +
        '<div class="event-title">' + u.esc(device ? device.Name : r.DeviceID) + ' · ' +
          u.esc(u.fmtDateTime(r.End || r.Start)) + ' · ' + fmtSize(r.SizeMB) + '</div>' +
        '<div class="event-desc" style="overflow-wrap:anywhere">' + u.esc(r.Source) + '</div>' +
        '<div class="row mt-2">' + button('replay', r.ID, CH.icon('play') + '回放', false) +
          button('download', r.ID, CH.icon('download') + '导出', false) +
          button('delete', r.ID, CH.icon('trash') + '删除', !CH.auth.isAdmin()) +
        '</div></div></div>';
    }).join('');
    var options = '<select id="archive-device"><option value="">全部设备</option>' + s.devices.map(function(d){return '<option value="'+u.esc(d.ID)+'"'+(archiveFilter.deviceId===d.ID?' selected':'')+'>'+u.esc(d.Name)+'</option>';}).join('') + '</select>' +
      '<input id="archive-from" type="date" value="'+u.esc(archiveFilter.from)+'"><input id="archive-to" type="date" value="'+u.esc(archiveFilter.to)+'">';
    return '<div class="card-head"><h2>已完成的录像</h2><span class="sub">' + filtered.length + ' / ' + s.recordings.length + ' 个分片</span></div><div class="row" style="padding:10px;gap:8px">'+options+'<button class="button button-sm" data-archive-filter>筛选</button></div>' +
      '<div class="event-feed">' + (rows || u.emptyState('暂无录像', '停止录制或完成一个分片后，刷新即可查看。', 'play')) + '</div>' +
      (pages > 1 ? '<div class="card-foot row-between">' + button('page', page - 1, '上一页', !page) +
        (page + 1) + ' / ' + pages + button('page', page + 1, '下一页', page + 1 === pages) + '</div>' : '');
  }

  function deviceTableHTML() {
    var s = CH.store.state;
    if (s.storage.loading) return '<div class="card-pad" role="status">正在读取录像策略…</div>';
    if (s.storage.policiesUnavailable) return '<div class="card-pad" role="status">未能读取录像策略，请检查连接并刷新。</div>';
    var locked = CH.safety.stopped() || !CH.auth.isAdmin();
    var rows = s.devices.map(function (d) { return renderDevice(d, locked); }).join('');
    return rows ? '<div class="table-wrap"><table class="data-table"><thead><tr><th>设备</th><th>手动录像</th>' +
      '<th>占用 / 上限</th><th>定时录像</th></tr></thead><tbody>' + rows + '</tbody></table></div>'
      : u.emptyState('暂无设备', '请先添加支持录像的摄像头。', 'camera');
  }

  function storageHTML() {
    var s = CH.store.state;
    var used = s.storage.loading ? '统计中' : s.storage.available ? fmtSize(s.storage.usedGB * 1024) : '暂无统计';
    var hasAudio = s.recordPolicies.some(function (p) { return p.enabled && p.audio; });
    var audio = s.storage.loading || s.storage.policiesUnavailable ? '' :
      hasAudio ? '部分录像策略已允许录音。' : '当前设备策略默认只保存视频。';
    return '<h2 style="margin:0;font-size:15px">录像目录总占用</h2>' +
      '<div class="storage-value">' + used + '</div>' +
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
          '<div class="mt-3">' + u.switchHTML('record-auto', '自动化联动', s.settings.automationEnabled && !stopped,
            '全局开关，影响提醒、定时和事件录像', locked) + '</div>' +
          '<div class="field-hint mt-3">' + (stopped ? '已安全停用。' : '定时录像按服务器当地时间运行，需同时开启录像和自动化。') + '</div>' +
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
      (index.windows || []).forEach(function (item) {
        body += '<div class="row-between mt-2"><span>通道 ' + Number(item.index) + ' · ' + range(item) + '</span>' +
          (index.replay_service ? '<button type="button" class="button button-sm" data-archive-replay="' + Number(item.index) + '">播放</button>' : '') + '</div>';
      });
      if (index.count > 8) body += '<p>最多展示前 8 个通道。</p>';
      body += '<p class="field-hint">时间按浏览器时区显示，范围内可能有空档。设备存储可能是 SD 卡或录像机。' +
        (index.replay_service ? '设备声明支持回放，尚未验证播放。' : '设备未声明回放服务。') + '</p>';
      u.openModal({title:'设备存储',subtitle:CH.store.state.devices.find(function(d){return d.ID===id;})?.Name,
        tone:'info', icon:'camera', body:body, danger:false, confirmText:'关闭', onOpen:function(modal){
          modal.querySelectorAll('[data-archive-replay]').forEach(function(play){
            play.addEventListener('click', async function(){
              play.disabled=true; play.textContent='连接中…';
              try {
                var result=await CH.api.replayDeviceArchive(id, play.dataset.archiveReplay);
                if(result && result.url) window.open(result.url, '_blank', 'noopener,noreferrer');
                else u.toast('设备未返回可播放地址','warn');
              } catch (_) { u.toast('设备存储回放失败，请检查 ONVIF Replay 服务','warn'); }
              finally { play.disabled=false; play.textContent='播放'; }
            });
          });
        }});
    } catch (err) {
      u.toast(err.status === 400 ? '设备未提供可用的 ONVIF 录像查询服务' : '设备存储读取失败，请检查连接和录像查询权限', 'warn');
    } finally { btn.disabled=false; btn.textContent='设备存储'; }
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
        '<p class="field-hint">自动录像需开启自动化联动。事件录像响应移动和人形提醒。定时模式请先在设置时段中安排日期和时间。</p>' +
        u.switchHTML('policy-audio', '录制声音', canRecordAudio && p.audio,
          canRecordAudio ? '新录像生效，摄像头需提供音轨' : '请先启用加载项 record_audio 或 Docker 的 record.audio', !canRecordAudio) +
        '<label class="field mt-3">录像码流<select id="policy-profile"><option value="main"' + (p.profile !== 'sub' ? ' selected' : '') + '>主码流</option>' +
          (d.SubStreamURL ? '<option value="sub"' + (p.profile === 'sub' ? ' selected' : '') + '>子码流</option>' : '') + '</select></label>' +
        '<label class="field mt-3">保留天数<input type="number" min="1" max="365" required id="policy-days" value="' +
          Number(p.retentionDays) + '"></label>' +
        '<div class="field-inline mt-3"><label>容量上限 <input type="number" min="1" required id="policy-quota" value="' +
          (gb ? p.quotaMB / 1024 : p.quotaMB) + '"></label>' +
          '<select id="policy-unit" aria-label="容量单位"><option' + (!gb ? ' selected' : '') + '>MB</option>' +
          '<option' + (gb ? ' selected' : '') + '>GB</option></select></div>' +
        '<p class="field-hint">缩短保留时间或调低配额后，超出的旧录像会在下一次清理时删除。</p>',
      onConfirm: function (modal) {
        var days = modal.querySelector('#policy-days');
        var quota = modal.querySelector('#policy-quota');
        var mb = Number(quota.value) * (modal.querySelector('#policy-unit').value === 'GB' ? 1024 : 1);
        if (!days.reportValidity() || !quota.reportValidity()) return true;
        if (!Number.isSafeInteger(mb * 1048576)) { u.toast('容量超出支持范围', 'error'); return true; }
        var patch = { enabled: modal.querySelector('#policy-enabled').checked, retentionDays: Number(days.value), quotaMB: mb };
        patch.profile = modal.querySelector('#policy-profile').value;
        var selectedMode = modal.querySelector('#policy-mode').value;
        if (canRecordAudio) patch.audio = modal.querySelector('#policy-audio').checked;
        else if (p.audio) patch.audio = false;
        patch.eventRecording = selectedMode === 'event' || selectedMode === 'both';
        if (selectedMode !== mode) {
          var schedule = scheduleFor(p);
          if (selectedMode === 'continuous') {
            schedule = {enabled:true,continuous:true,days:p.schedule?.days || [],start:p.schedule?.start || '',end:p.schedule?.end || ''};
          } else {
            schedule.continuous = false;
            schedule.enabled = selectedMode === 'schedule' || selectedMode === 'both';
            if (!schedule.enabled && !p.schedule?.days?.length) schedule = {enabled:false};
            if (schedule.enabled && (!p.schedule?.days?.length || !p.schedule.start || !p.schedule.end)) {
              u.toast('请先用设置时段保存日期和时间', 'warn');
              return true;
            }
          }
          patch.schedule = schedule;
        }
        return CH.api.saveRecordPolicy(d.ID, patch).then(function (res) {
          if (!res.ok) { u.toast('保存失败，' + res.error, 'error'); return true; }
          Object.assign(p, CH.normalizeRecordPolicy(res.data));
          CH.router.render();
        });
      }
    });
  }

  function editSchedule(d, p) {
    if (!CH.auth.requireAdmin('修改录像时段')) return;
    var plan = scheduleFor(p);
    var days = weekdays.map(function (label, i) {
      return '<label class="nowrap"><input type="checkbox" name="weekday" value="' + i + '"' +
        (plan.days.indexOf(i) !== -1 ? ' checked' : '') + '>周' + label + '</label>';
    }).join('');
    u.openModal({
      title: '定时录像', subtitle: d.Name, tone: 'info', icon: 'camera', danger: false, confirmText: '保存时段',
      body: u.switchHTML('schedule-enabled', '启用定时录像', plan.enabled && !plan.continuous) +
        (plan.continuous ? '<p class="field-hint">启用定时录像将替代持续录像。关闭时只保存时段。</p>' : '') +
        '<div class="day-pills mt-3">' + days + '</div>' +
        '<div class="row mt-3"><label>开始 <input type="time" required id="schedule-start" value="' + u.esc(plan.start) + '"></label>' +
        '<label>结束 <input type="time" required id="schedule-end" value="' + u.esc(plan.end) + '"></label></div>' +
        '<p class="field-hint">按录像服务器当地时间。结束早于开始会跨到次日，两个时间相同表示连续录制 24 小时。</p>',
      onConfirm: function (modal) {
        var start = modal.querySelector('#schedule-start'), end = modal.querySelector('#schedule-end');
        if (!start.reportValidity() || !end.reportValidity()) return true;
        var timed = modal.querySelector('#schedule-enabled').checked;
        plan.continuous = plan.continuous && !timed;
        plan.enabled = timed || plan.continuous;
        plan.days = Array.from(modal.querySelectorAll('[name=weekday]:checked'), function (input) { return Number(input.value); });
        plan.start = start.value; plan.end = end.value;
        if (plan.enabled && !plan.days.length) { u.toast('请选择至少一天', 'warn'); return true; }
        return CH.api.saveRecordPlan(d.ID, plan).then(function (res) {
          if (!res.ok) { u.toast('保存时段失败，' + res.error, 'error'); return true; }
          p.schedule = plan;
          CH.router.render();
        });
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

  function replay(id) {
    if (currentPlayback) currentPlayback.close();
    var dialog = document.createElement('dialog');
    dialog.className = 'card card-pad';
    dialog.setAttribute('aria-label', '本地录像回放');
    dialog.style.cssText = 'width:min(820px,94vw);max-height:90vh;color:inherit;margin:auto;overflow:auto';
    dialog.innerHTML = '<div class="row-between"><strong>本地录像回放</strong>' +
      '<button class="button" type="button">关闭</button></div>' +
      '<p role="status">正在加载录像…</p><video hidden controls playsinline muted style="width:100%;max-height:68vh"></video>';
    var video = dialog.querySelector('video'), text = dialog.querySelector('p');
    var controller = new AbortController();
    var objectURL;
    var close = function () { dialog.close(); };
    dialog.querySelector('button').onclick = close;
    global.addEventListener('hashchange', close);
    dialog.addEventListener('close', function () {
      global.removeEventListener('hashchange', close);
      controller.abort();
      video.pause();
      video.removeAttribute('src');
      video.load();
      if (objectURL) URL.revokeObjectURL(objectURL);
      dialog.remove();
      if (currentPlayback === dialog) currentPlayback = null;
    }, { once: true });
    document.body.appendChild(dialog);
    currentPlayback = dialog;
    dialog.showModal();
    mediaRequest(id, false, controller.signal).then(function (res) { return res.blob(); }).then(function (blob) {
      if (!dialog.open) return;
      text.textContent = '';
      video.hidden = false;
      objectURL = URL.createObjectURL(blob);
      video.onerror = function () { text.textContent = '此浏览器无法解码该分片，请导出后使用本地播放器打开。'; };
      video.src = objectURL;
      video.play().catch(function () { /* 浏览器可能要求用户点击播放。 */ });
    }).catch(function (err) {
      if (err.name !== 'AbortError') text.textContent = err.message || '录像加载失败';
    });
  }

  async function download(btn, id) {
    btn.disabled = true;
    var name = id.split('/').pop();
    var controller = new AbortController();
    activeDownloads.add(controller);
    try {
      var handle = global.showSaveFilePicker ? await global.showSaveFilePicker({ suggestedName: name }) : null;
      if (controller.signal.aborted) return;
      var res = await mediaRequest(id, true, controller.signal);
      if (handle && res.body) {
        await res.body.pipeTo(await handle.createWritable(), { signal: controller.signal });
      } else {
        var url = URL.createObjectURL(await res.blob());
        var link = document.createElement('a');
        link.href = url; link.download = name;
        document.body.appendChild(link); link.click(); link.remove();
        setTimeout(function () { URL.revokeObjectURL(url); }, 30000);
      }
    } catch (err) {
      if (err.name !== 'AbortError') u.toast('导出失败，请检查录像和本地存储权限', 'error');
    } finally { activeDownloads.delete(controller); btn.disabled = false; }
  }

  function removeRecording(id) {
    if (!CH.auth.requireAdmin('删除录像')) return;
    u.confirm({ title: '删除这段录像？', message: '删除后无法恢复，请确认不再需要这段本地录像。',
      confirmText: '确认删除', onConfirm: function () {
        return CH.api.deleteRecording(id).then(function (res) {
          if (!res.ok) { u.toast('删除失败，' + res.error, 'error'); return; }
          CH.store.state.recordings = CH.store.state.recordings.filter(function (r) { return r.ID !== id; });
          return refresh();
        });
      }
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
        if (p.recording === status.recording && p.starting === status.starting && p.error === status.error && p.kind === status.kind) return;
        Object.assign(p, { recording: status.recording, starting: status.starting, kind: status.kind, error: status.error });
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
    bindSwitch('record-auto', 'automationEnabled');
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
    grid.addEventListener('click', function (event) {
      var btn = event.target.closest('button');
      if (!btn || btn.disabled) return;
      var data = btn.dataset;
      if (data.page !== undefined) {
        page = Number(data.page);
        document.getElementById('record-archive').innerHTML = archiveHTML();
      } else if (data.archive) showArchive(btn, data.archive);
      else if (data.archiveFilter !== undefined) {
        archiveFilter.deviceId = (document.getElementById('archive-device') || {}).value || '';
        archiveFilter.from = (document.getElementById('archive-from') || {}).value || '';
        archiveFilter.to = (document.getElementById('archive-to') || {}).value || '';
        page = 0; document.getElementById('record-archive').innerHTML = archiveHTML();
      }
      else if (data.replay) replay(data.replay);
      else if (data.download) download(btn, data.download);
      else if (data.delete) removeRecording(data.delete);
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
    clearTimeout(pollTimer);
    if (unsubscribe) unsubscribe();
    unsubscribe = null;
  }

  CH.router.register('recording', { title: '录像管理', render: render, mount: mount, unmount: unmount });
})(window);
