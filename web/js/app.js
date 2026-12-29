/* 启动入口：只连接真实后端；不再存在离线演示模式 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  CH.toggleDeviceAudio = toggleDeviceAudio;
  CH.normalizeDevice = normalizeDevice;
  CH.normalizeEvent = normalizeEvent;
  CH.normalizeRecording = normalizeRecording;
  CH.normalizeRecordPolicy = normalizeRecordPolicy;
  CH.normalizeStorage = normalizeStorage;
  CH.refreshRecordData = refreshRecordData;
  CH.applyAlgorithm = applyAlgorithm;

  function normalizeDevice(d) {
    var protocol = d.Protocol || d.protocol || 'rtsp';
    var talkProtocol = (d.TalkProtocol || d.talk_protocol) === 'multitrans' ? 'multitrans' : 'rtsp';
    var ready = d.StreamReady !== undefined ? d.StreamReady :
      (d.stream_ready !== undefined ? d.stream_ready : false);
    function count(n) { return Number.isSafeInteger(n) && n > 0 ? n : 0; }
    return {
      ID: d.ID || d.id || 'device-PLACEHOLDER',
      Name: d.Name || d.name || '未命名设备',
      Protocol: protocol,
      TalkProtocol: protocol === 'rtsp' || protocol === 'onvif' ? talkProtocol : '',
      XiaomiSubtype: d.XiaomiSubtype || d.xiaomi_subtype || '',
      PreviewMode: d.PreviewMode || d.preview_mode || '',
      PreviewBitrate: d.PreviewBitrate || d.preview_bitrate || '',
      ONVIFVideo: d.ONVIFVideo || d.onvif_video || '',
      ONVIFLowPreview: protocol === 'onvif' && !!(d.ONVIFLowPreview || d.onvif_low_preview),
      TranscodeH264: !!(d.TranscodeH264 || d.transcode_h264),
      StreamURL: d.StreamURL || d.stream_url || '',
      SubStreamURL: d.SubStreamURL || d.sub_stream_url || '',
      Enabled: d.Enabled !== false && d.enabled !== false,
      StreamReady: !!ready,
      MediaInputs: count(d.MediaInputs !== undefined ? d.MediaInputs : d.media_inputs),
      MediaReaders: count(d.MediaReaders !== undefined ? d.MediaReaders : d.media_readers),
      StreamError: d.StreamError || d.stream_error || '',
      Online: false,
      Capabilities: Object.assign({ PTZ: false, Audio: false, Talk: false, Record: false, Events: false },
        normalizeCaps(d.Capabilities || d.capabilities || {})),
      AudioEnabled: CH.WebRTCPlayer.isAudioEnabled(d.ID || d.id)
    };
  }

  function normalizeCaps(c) {
    function val(upper, lower) { return c[upper] !== undefined ? c[upper] : c[lower]; }
    return {
      PTZ: !!val('PTZ', 'ptz'),
      Audio: !!val('Audio', 'audio'),
      Talk: !!val('Talk', 'talk'),
      Record: !!val('Record', 'record'),
      Events: !!val('Events', 'events')
    };
  }

  // 本机按设备保存播放偏好，不向摄像机发送音频控制命令。
  function toggleDeviceAudio(id) {
    var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
    if (!d) return;
    d.AudioEnabled = !CH.WebRTCPlayer.isAudioEnabled(id);
    CH.WebRTCPlayer.setAudioEnabled(id, d.AudioEnabled);
    CH.router.render();
  }

  /* 后端 record.RecordingInfo: {device_id, name, size, modified_at}
   * 统一映射为界面字段，ID 直接使用后端删除所需的 <deviceId>/<file> 相对路径 */
  function normalizeRecording(r) {
    var deviceId = r.DeviceID || r.device_id || 'device-PLACEHOLDER';
    var name = r.Name || r.name || '录像文件';
    var timestamp = r.Start || r.ModifiedAt || r.modified_at || '';
    return {
      ID: r.ID || deviceId + '/' + name,
      DeviceID: deviceId,
      Source: r.Source || name,
      Start: timestamp,
      End: r.End || timestamp,
      SizeMB: r.SizeMB !== undefined ? r.SizeMB : (Number(r.size || r.Size || 0) / 1048576)
    };
  }

  function normalizeRecordPolicy(p) {
    return {
      deviceId: p.device_id || p.deviceId || p.DeviceID,
      enabled: !!p.enabled, profile: p.profile === 'sub' ? 'sub' : 'main', schedule: p.schedule, recording: !!p.recording, starting: !!p.starting,
      kind: p.kind, error: p.error, audio: !!p.audio, audioWarning: p.audio_warning || '',
      eventRecording: p.event_recording !== false,
      eventWindowEnabled: !!p.event_window_enabled, eventPreSeconds: p.event_pre_seconds ?? 150,
      recordReminders: p.record_reminders === true,
      eventPostSeconds: p.event_post_seconds ?? 150, segmentMinutes: p.segment_minutes || 5,
      buffering: !!p.buffering, bufferedSeconds: p.buffered_seconds || 0, eventPending: !!p.event_pending,
      partialWindow: !!p.partial_window,
      retentionDays: Number(p.retention_days || p.retentionDays) || CH.store.state.settings.retentionDays,
      quotaMB: p.max_bytes !== undefined ? Number(p.max_bytes) / 1048576 : Number(p.quotaMB || 0),
      usedMB: p.used_bytes !== undefined ? Number(p.used_bytes) / 1048576 : Number(p.usedMB || 0)
    };
  }

  // 目录统计包含所有分片。quota_bytes 是默认策略额度，并非整个磁盘容量。
  function normalizeStorage(raw) {
    if (!raw || !Number.isFinite(raw.used_bytes) || raw.used_bytes < 0) return {available: false};
    var post = Number.isFinite(raw.post_bytes) && raw.post_bytes <= raw.used_bytes ? Math.max(0, raw.post_bytes) : 0;
    var orphan = Number.isFinite(raw.orphan_post_bytes) && raw.orphan_post_bytes <= post ? Math.max(0, raw.orphan_post_bytes) : 0;
    return {
      available: true, usedGB: raw.used_bytes / 1073741824,
      postMB: post / 1048576, orphanPostMB: orphan / 1048576,
      quotaGB: Number(raw.quota_bytes || 0) / 1073741824, fileCount: Number(raw.file_count || 0),
      path: CH.store.state.settings.recordingPath
    };
  }

  var recordRevision = 0;
  function loadRecordData() {
    var api = CH.api;
    return Promise.allSettled([api.loadRecordings(), api.loadRecordPolicies(), api.loadStorage()]);
  }

  function applyRecordData(data) {
    var s = CH.store.state;
    if (Array.isArray(data[0].value)) s.recordings = data[0].value.map(normalizeRecording);
    if (Array.isArray(data[1].value)) s.recordPolicies = data[1].value.map(normalizeRecordPolicy);
    var storage = normalizeStorage(data[2].value);
    storage.listUnavailable = !Array.isArray(data[0].value);
    storage.policiesUnavailable = !Array.isArray(data[1].value);
    CH.store.set({storage: storage}, 'storage');
    return storage.available && !storage.listUnavailable && !storage.policiesUnavailable;
  }

  async function refreshRecordData() {
    var api = CH.api, token = api.getToken(), path = CH.store.state.settings.recordingPath;
    if (!token || !CH.auth.state.unlocked || CH.auth.state.role === 'event') return false;
    var revision = ++recordRevision;
    var data = await loadRecordData();
    if (revision !== recordRevision || token !== api.getToken() || path !== CH.store.state.settings.recordingPath) return false;
    return applyRecordData(data);
  }

  function applyAlgorithm(config) {
    if (!config) { CH.store.updateSettings({algorithmUnavailable: true}); return; }
    var patch = {algorithmUnavailable: false, algorithmAction: 'notify'};
    if (typeof config.enabled === 'boolean') patch.algorithmEnabled = config.enabled;
    if (typeof config.model === 'string') patch.algorithmModel = config.model;
    if (Number.isFinite(config.confidence)) patch.algorithmConfidence = config.confidence;
    patch.algorithmDevices = config.devices || "";
    patch.algorithmTargets = config.targets || null;
    patch.algorithmPaused = config.paused || '';
    patch.nativeObserved = config.native_observed || {};
    patch.localScheduled = config.local_scheduled || {};
    patch.visionAvailable = config.vision_available || {};
    patch.visionConfigured = !!config.vision_configured;
    patch.cryAvailable = !!config.cry_available;
    patch.eventSubscriptions = config.subscriptions || {};
    patch.eventSubscriptionErrors = config.subscription_errors || {};
    patch.eventSubscriptionEpochs = config.subscription_epochs || {};
    patch.eventTopics = config.event_topics || {};
    patch.algorithmScheduled = Number.isInteger(config.scheduled) ? config.scheduled : null;
    CH.store.updateSettings(patch);
  }

  /* 后端 Event 使用 snake_case（device_id/type/timestamp/data），前端统一为驼峰。 */
  function normalizeEvent(e) {
    var ts = e.Timestamp || e.timestamp || '';
    return {
      ID: e.ID || e.id || ('event-' + ts),
      DeviceID: e.DeviceID || e.device_id || '',
      Type: e.Type || e.type || '设备事件',
      Timestamp: ts,
      Data: e.Data || e.data || {}
    };
  }

  /* 后端首启拦截会返回 503，错误体为 "first run: admin credential not configured"。
   * 这不是"连接失败"，应引导用户完成首次管理员账号设置。 */
  function isFirstRunError(err) {
    if (!err) return false;
    var msg = String(err.message || '').toLowerCase();
    return Number(err.status) === 503 && /first run|admin (account|credential) not configured/.test(msg);
  }

  function loadFromBackend() {
    var api = CH.api;
    var token = api.getToken();
    if (!token) return Promise.resolve();
    if (CH.auth.state.role === 'event') {
      return api.loadEvents().then(function (events) {
        if (token !== api.getToken()) return;
        CH.store.set({events: events.map(normalizeEvent).reverse()}, 'events');
        if (CH.router.currentView() !== 'events') CH.router.go('events');
        else CH.router.render();
      }).catch(function () { CH.ui.toast('事件列表刷新失败', 'warn'); });
    }
    // 每个接口独立容错：任一慢接口（如 NAS 录像统计）超时都不拖垮整批、不误报"后端连接失败"。
    // 记录每个失败项供诊断，但只有核心设备列表失败才视为真正的连接故障。
    var softFail = function (fn, fallback, label) {
      return fn().catch(function () {
        console.warn('[camera-hub] 数据加载失败，保留后备值', label);
        return fallback;
      });
    };
    // GB28181 状态单独容错：老版本后端无此接口时忽略，不影响主流程。
    api.loadGbStatus().then(function (gb) {
      if (token !== api.getToken()) return;
      if (gb && typeof gb === 'object') {
        CH.store.set({ gb28181: Object.assign({ enabled: false, devices: [] }, gb) }, 'change');
        // GB 卡片在设备页渲染，状态可能晚于主批次返回，需在此补一次重渲染。
        if (CH.router.currentView() === 'devices' && !editing()) CH.router.render();
      }
    }).catch(function () { /* 后端未启用国标或老版本无此接口，忽略 */ });
    // NAS 遍历可能耗时十几秒。先并行发请求，设备和设置就绪后即可使用预览。
    var revision = ++recordRevision;
    var records = loadRecordData();
    return Promise.all([
      api.loadDevices(),
      softFail(api.loadEvents, [], '事件列表'),
      softFail(api.loadSettings, null, '设置'),
      softFail(api.loadSafetyStatus, null, '执行器状态'),
      softFail(api.loadEventRules, null, '事件规则'),
      softFail(api.loadAlgorithms, null, '算法配置')
    ]).then(function (res) {
      if (token !== api.getToken()) return;
      var devices = res[0], events = res[1], settings = res[2],
          safety = res[3], rulesResp = res[4], algoResp = res[5];
      if (Array.isArray(devices)) {
        CH.store.state.devices = devices.map(normalizeDevice);
        var selected = CH.store.selectedDevice();
        CH.store.state.selectedDeviceId = selected ? selected.ID : null;
      }
      if (Array.isArray(events)) {
        CH.store.state.events = events.length ? events.map(normalizeEvent).reverse() : [];
      }
      if (settings && typeof settings === 'object') {
        CH.store.state.settings = CH.store.defaultSettings();
        // 后端字段 recording_path -> 前端 recordingPath
        if (settings.recording_path) CH.store.state.settings.recordingPath = settings.recording_path;
        if (settings.record) CH.store.state.settings.audioRecord = !!settings.record.audio;
        if (settings.record && settings.record.days) CH.store.state.settings.retentionDays = settings.record.days;
        if (settings.record && settings.record.max_gb) CH.store.state.settings.storageQuotaGB = settings.record.max_gb;
        api.setBase(CH.store.state.settings.apiBase || '');
      }
      if (revision === recordRevision) {
        CH.store.state.storage = {available: false, loading: true};
        records.then(function (data) {
          if (token === api.getToken() && revision === recordRevision) applyRecordData(data);
        });
      }
      if (!safety && settings) safety = settings.safety;
      if (safety && typeof safety === 'object') {
        CH.store.updateSettings({
          ptzEnabled: !!safety.ptz_enabled,
          talkEnabled: !!safety.talk_enabled,
          audioEnabled: !!safety.audio_enabled,
          recordEnabled: !!safety.record_enabled,
          automationEnabled: !!safety.automation_enabled,
          safetyStopped: !!safety.safety_stopped
        });
      }
      CH.store.state.rulesUnavailable = !(rulesResp && rulesResp.rules);
      if (!CH.store.state.rulesUnavailable) {
        var merged = {};
        CH.store.EVENT_TYPES.forEach(function (t) {
          merged[t.key] = {enabled: rulesResp.rules[t.key] !== false};
        });
        CH.store.state.eventRules = merged;
        if (typeof rulesResp.automation === 'boolean') {
          CH.store.updateSettings({ automationEnabled: rulesResp.automation });
        }
      }
      applyAlgorithm(algoResp || (settings && settings.algorithms));
      CH.store.set({ backendError: null }, 'change');
      // 执行器闸门（云台/声音采集）不在启动时自动开启：保持冷启动与"恢复安全默认"后的全关承诺。
      // 需要时由管理员显式启用（POST /api/v1/safety {key,enabled:true}），物理动作仍依赖人工按压与硬上限。
      CH.safety.renderChrome();
      CH.router.render();
    }).catch(function (err) {
      if (token !== api.getToken()) return;
      if (isFirstRunError(err)) {
        // 首启状态：不要显示成"后端连接失败"，直接弹出管理员账号设置向导
        CH.auth.markFirstRun();
        CH.store.set({ backendError: null }, 'change');
        CH.ui.toast('请先设置管理员账号以完成首次启动', 'warn');
        CH.safety.renderChrome();
        CH.router.render();
        CH.auth.openModal('setup');
        return;
      }
      var message = String(err && err.message).indexOf('超时') >= 0 ?
        '设备列表请求超时，请检查后端连接' : '无法读取设备列表，请检查连接和登录状态';
      CH.store.set({ backendError: message }, 'change');
      CH.ui.toast('后端连接或鉴权失败：' + message, 'error');
      CH.safety.renderChrome();
      CH.router.render();
    });
  }

  function initTheme() {
    var root = document.documentElement;
    var btn = document.getElementById('theme-toggle');
    var stored = null;
    try { stored = global.localStorage.getItem('camera-hub-theme'); } catch (e) { stored = null; }
    var theme = ['auto', 'light', 'dark'].indexOf(stored) >= 0 ? stored : 'auto';
    root.setAttribute('data-theme', theme);
    function render() {
      var effective = theme;
      if (theme === 'auto') {
        effective = global.matchMedia && global.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
      }
      btn.innerHTML = CH.icon(effective === 'dark' ? 'sun' : 'moon');
      btn.title = '深浅色：' + (theme === 'auto' ? '跟随系统' : theme === 'dark' ? '深色' : '浅色') + '（点击切换）';
    }
    render();
    btn.addEventListener('click', function () {
      theme = theme === 'auto' ? 'light' : theme === 'light' ? 'dark' : 'auto';
      root.setAttribute('data-theme', theme);
      try { global.localStorage.setItem('camera-hub-theme', theme); } catch (e) { /* 忽略本地存储限制 */ }
      render();
    });
  }

  function initBadge() {
    var badge = document.getElementById('event-badge');
    function render() {
      var dayAgo = Date.now() - 86400000;
      var count = CH.store.state.events.filter(function (e) {
        var t = CH.store.eventType(e.Type);
        return t && t.level === 'alert' && new Date(e.Timestamp).getTime() >= dayAgo;
      }).length;
      badge.textContent = String(count);
      badge.hidden = count === 0;
    }
    render();
    CH.store.subscribe('events', render);
    CH.store.subscribe('change', render);
  }

  function editing() {
    return !!document.querySelector('dialog[open], #modal-root > *, input:focus, select:focus, textarea:focus');
  }

  // 轮询只更新相应列表，不重绘输入控件或播放器。不同接口相互独立。
  var updating = false;
  async function poll() {
    var api = CH.api, token = api.getToken();
    if (updating || document.hidden || !token || !CH.auth.state.unlocked) return;
    updating = true;
    var page = CH.router.currentView();
    function current() { return token === api.getToken(); }
    var tasks = [api.loadEvents().then(function (events) {
      if (!current() || !Array.isArray(events)) return;
      var next = events.map(normalizeEvent).reverse();
      if (JSON.stringify(next) !== JSON.stringify(CH.store.state.events)) {
        CH.store.set({events: next}, 'events');
      }
    })];
    // 读取现有连接计数，不调用预览入口，也不替换用户正在编辑的表单。
    if (CH.auth.state.role !== 'event' && (page === 'overview' || page === 'devices') && !editing()) {
      tasks.push(api.loadDevices().then(function (rows) {
        if (!current() || !Array.isArray(rows) || CH.router.currentView() !== page || editing()) return;
        var devices = new Map(CH.store.state.devices.map(function (d) { return [d.ID, d]; }));
        var changed = false;
        rows.forEach(function (row) {
          var next = normalizeDevice(row), d = devices.get(next.ID);
          if (!d || d.Protocol !== next.Protocol) return;
          ['StreamReady', 'StreamError', 'MediaInputs', 'MediaReaders'].forEach(function (key) {
            if (d[key] !== next[key]) { d[key] = next[key]; changed = true; }
          });
        });
        if (!changed) return;
        CH.store.set({devices: CH.store.state.devices}, 'media');
        document.querySelectorAll('[data-device-card]').forEach(function (card) {
          var d = devices.get(card.getAttribute('data-device-card'));
          if (!d) return;
          var badge = card.querySelector('[data-stream-status]');
          var counts = card.querySelector('[data-stream-counts]');
          if (badge) badge.innerHTML = CH.ui.statusBadge(d);
          if (counts) counts.textContent = CH.ui.mediaSummary(d);
          card.classList.toggle('is-offline', !d.Enabled || !!d.StreamError);
        });
      }));
    }
    if (CH.auth.state.role !== 'event' && page === 'devices' && CH.store.state.gb28181.enabled && !editing()) {
      tasks.push(api.loadGbStatus().then(function (gb) {
        if (!current() || !gb || CH.router.currentView() !== page || editing()) return;
        if (JSON.stringify(gb) !== JSON.stringify(CH.store.state.gb28181)) {
          const before = CH.store.state.gb28181;
          CH.store.state.gb28181 = gb;
          // 心跳时间变化不替换设备列表，也不打断搜索、选择与滚动。
          const visible = v => JSON.stringify(v, (k, x) => /heartbeat|last_seen|registered_at|updated_at/i.test(k) ? undefined : x);
          if (visible(before) !== visible(gb)) CH.router.render();
        }
      }));
    }
    if (CH.auth.state.role !== 'event' && page === 'events') {
      tasks.push(api.loadAlgorithms().then(function (data) {
        if (!current() || CH.router.currentView() !== page || !data) return;
        var coverage = {eventSubscriptions:data.subscriptions || {},eventTopics:data.event_topics || {},
          eventSubscriptionErrors:data.subscription_errors || {},eventSubscriptionEpochs:data.subscription_epochs || {}};
        if (Object.keys(coverage).some(key => JSON.stringify(coverage[key]) !== JSON.stringify(CH.store.state.settings[key] || {}))) {
          CH.store.updateSettings(coverage);
        }
      }));
    }
    if (CH.auth.state.role !== 'event' && page === 'baby') {
      var settings = CH.store.state.settings;
      tasks.push(Promise.all([api.loadAlgorithms(), api.loadSafetyStatus()]).then(function (data) {
        if (!current() || CH.router.currentView() !== page || CH.store.state.settings !== settings) return;
        var algorithm = data[0], safety = data[1];
        if (!algorithm || !safety) return;
        var patch = {};
        if (safety.safety_stopped !== settings.safetyStopped) patch.safetyStopped = !!safety.safety_stopped;
        if (safety.automation_enabled !== settings.automationEnabled) patch.automationEnabled = !!safety.automation_enabled;
        if (algorithm.scheduled !== settings.algorithmScheduled) patch.algorithmScheduled = algorithm.scheduled;
        var coverage = {eventSubscriptions: algorithm.subscriptions || {}, eventTopics: algorithm.event_topics || {},
          eventSubscriptionErrors:algorithm.subscription_errors || {},eventSubscriptionEpochs:algorithm.subscription_epochs || {},
          nativeObserved: algorithm.native_observed || {}, localScheduled: algorithm.local_scheduled || {},
          algorithmPaused: algorithm.paused || '', cryAvailable: !!algorithm.cry_available,
          visionConfigured: !!algorithm.vision_configured, visionAvailable: algorithm.vision_available || {}};
        Object.keys(coverage).forEach(function (key) {
          if (JSON.stringify(settings[key]) !== JSON.stringify(coverage[key])) patch[key] = coverage[key];
        });
        if (Object.keys(patch).length) CH.store.updateSettings(patch);
      }));
    }
    try { await Promise.allSettled(tasks); }
    finally { updating = false; }
  }

  function boot() {
    CH.api.setBase(CH.store.state.settings.apiBase || '');
    // 首帧先清空为安全空态：本地存储不可信，只有后端真实会话数据才能填充。
    CH.store.set({devices: [], events: [], recordings: [], recordPolicies: [], recordPlans: [],
      selectedDeviceId: null, storage: {available: false}, rulesUnavailable: true}, 'change');
    CH.store.updateSettings({algorithmUnavailable: true});
    CH.auth.bindHeaderButton();
    // 首次设置与后续登录成功后均刷新后端数据
    CH.auth.onSetupSuccess(function () { return loadFromBackend(); });
    CH.safety.bindHeader();
    initTheme();
    initBadge();
    CH.router.bind();
    CH.router.render();
    CH.auth.restore().then(function (ok) { if (ok) return loadFromBackend(); });
    global.setInterval(poll, 5000);
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})(window);
