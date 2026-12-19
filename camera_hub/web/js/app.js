/* 启动入口：默认连接真实后端；仅显式开关进入离线演示模式 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  CH.toggleDeviceAudio = toggleDeviceAudio;
  CH.normalizeDevice = normalizeDevice;

  function normalizeDevice(d) {
    return {
      ID: d.ID || d.id || 'device-PLACEHOLDER',
      Name: d.Name || d.name || '未命名设备',
      Protocol: d.Protocol || d.protocol || 'rtsp',
      StreamURL: d.StreamURL || d.stream_url || '',
      SubStreamURL: d.SubStreamURL || d.sub_stream_url || '',
      Enabled: d.Enabled !== false,
      // 在线状态以真实流注册结果为准：后端新增 stream_ready 字段。
      // 老版本后端无此字段时，回退用 stream_url 是否非空判断，不再无条件默认 true（假的"在线"）。
      StreamReady: d.StreamReady !== undefined ? !!d.StreamReady : !!(d.stream_ready || (d.StreamURL || d.stream_url || '')),
      StreamError: d.StreamError || d.stream_error || '',
      Online: d.StreamReady !== undefined ? !!d.StreamReady
        : (d.Online !== false && !!(d.StreamURL || d.stream_url || '')),
      Capabilities: Object.assign({ PTZ: false, Audio: false, Talk: false, Record: false, Events: false },
        normalizeCaps(d.Capabilities || d.capabilities)),
      // 静音状态从后端回读，默认静音；不依赖 localStorage 乐观更新
      AudioEnabled: !!(d.AudioEnabled || d.audio_enabled)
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

  /* 静音切换：必须落后端 /api/v1/audio，并从 GET /devices 回读状态；不做 localStorage 乐观更新。
   * 喇叭=设备输出/对讲静音；静音是安全动作，任何已鉴权用户可操作；取消静音需管理员。
   * 取消静音不会自动开麦或自动发声，对讲仍需人工按压 PTT。 */
  function toggleDeviceAudio(id) {
    var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
    if (!d) return Promise.resolve();
    var next = !d.AudioEnabled;
    if (next && !CH.auth.requireAdmin('取消静音')) return Promise.resolve();
    // 仅在此显式静音切换动作发生时按需开启音频闸门；冷启动/恢复默认后保持关闭，不自动开启。
    return CH.api.enableActuatorGates(['audio']).then(function (gateRes) {
      if (!gateRes.ok) {
        CH.ui.toast('音频控制启用失败：' + (gateRes.error || '未知错误'), 'error');
        return;
      }
      return CH.api.audio(id, next).then(function (res) {
        if (!res.ok) {
          CH.ui.toast('静音设置失败：' + (res.error || '未知错误'), 'error');
          return;
        }
        if (res.demo) {
          d.AudioEnabled = next;
          CH.store.emit('device');
          CH.ui.toast('演示模式：' + (next ? '已取消静音' : '已静音该设备'), next ? 'warn' : 'ok');
          CH.router.render();
          return;
        }
        return CH.api.loadDevices().then(function (list) {
          if (Array.isArray(list)) CH.store.state.devices = list.map(normalizeDevice);
          var after = CH.store.state.devices.find(function (x) { return x.ID === id; });
          var raw = Array.isArray(list) ? list.find(function (x) { return (x.ID || x.id) === id; }) : null;
          if (after) {
            if (raw && raw.audio_enabled !== undefined) after.AudioEnabled = !!raw.audio_enabled;
            else after.AudioEnabled = next; // 后端暂未返回该字段时按提交结果反馈，仍以接口成功为准
          }
          CH.store.emit('device');
          CH.ui.toast(next ? '已取消静音 · 对讲仍需人工按压' : '已静音该设备', next ? 'warn' : 'ok');
          CH.router.render();
        });
      });
    });
  }

  /* 后端 record.RecordingInfo: {device_id, name, size, modified_at}
   * 统一映射为界面字段，ID 直接使用后端删除所需的 <deviceId>/<file> 相对路径 */
  function normalizeRecording(r) {
    var deviceId = r.DeviceID || r.device_id || 'device-PLACEHOLDER';
    var name = r.Name || r.name || '录像文件';
    var timestamp = r.Start || r.ModifiedAt || r.modified_at || new Date().toISOString();
    return {
      ID: r.ID || deviceId + '/' + name,
      DeviceID: deviceId,
      Source: r.Source || name,
      Start: timestamp,
      End: r.End || timestamp,
      SizeMB: r.SizeMB !== undefined ? r.SizeMB : (Number(r.size || 0) / 1024 / 1024)
    };
  }

  /* 后端 Event 使用 snake_case（device_id/type/timestamp/data），前端统一为驼峰。 */
  function normalizeEvent(e) {
    var ts = e.Timestamp || e.timestamp || new Date().toISOString();
    return {
      ID: e.ID || e.id || ('event-' + ts),
      DeviceID: e.DeviceID || e.device_id || '',
      Type: e.Type || e.type || 'motion',
      Timestamp: ts,
      Data: e.Data || e.data || {}
    };
  }

  /* 后端首启拦截会返回 503，错误体为 "first run: admin credential not configured"。
   * 这不是"连接失败"，应引导用户完成首次管理员账号设置。 */
  function isFirstRunError(err) {
    if (!err) return false;
    if (Number(err.status) === 503) return true;
    var msg = String(err.message || '').toLowerCase();
    return msg.indexOf('first run') >= 0 || msg.indexOf('admin credential not configured') >= 0;
  }

  function loadFromBackend() {
    var api = CH.api;
    if (api.isDemo()) {
      CH.store.set({ demoMode: true, backendError: null }, 'change');
      CH.router.render();
      return Promise.resolve();
    }
    // 每个接口独立容错：任一慢接口（如 NAS 录像统计）超时都不拖垮整批、不误报"后端连接失败"。
    // 记录每个失败项供诊断，但只有核心设备列表失败才视为真正的连接故障。
    var softFail = function (fn, fallback, label) {
      return fn().catch(function (err) {
        console.warn('[camera-hub] 数据加载降级：' + label + ' →', err && err.message ? err.message : err);
        return fallback;
      });
    };
    // GB28181 状态单独容错：老版本后端无此接口时忽略，不影响主流程。
    api.loadGbStatus().then(function (gb) {
      if (gb && typeof gb === 'object') {
        CH.store.set({ gb28181: Object.assign({ enabled: false, devices: [] }, gb) }, 'change');
        // GB 卡片在设备页渲染，状态可能晚于主批次返回，需在此补一次重渲染。
        if (typeof CH.router.currentView === 'function' && CH.router.currentView() === 'devices') CH.router.render();
      }
    }).catch(function () { /* 后端未启用国标或老版本无此接口，忽略 */ });
    // 设备列表是核心：失败要冒泡到 catch 显示连接故障；其余接口降级为空值。
    return Promise.all([
      api.loadDevices(),
      softFail(api.loadEvents, [], '事件列表'),
      softFail(api.loadSettings, null, '设置'),
      softFail(api.loadRecordings, [], '录像列表'),
      softFail(api.loadStorage, null, '存储占用'),
      softFail(api.loadRecordPolicies, [], '录像策略'),
      softFail(api.loadSafetyStatus, null, '执行器状态'),
      softFail(api.loadEventRules, null, '事件规则'),
      softFail(api.loadAlgorithms, null, '算法配置')
    ]).then(function (res) {
      var devices = res[0], events = res[1], settings = res[2], recordings = res[3],
          storage = res[4], policies = res[5], safety = res[6], rulesResp = res[7], algoResp = res[8];
      if (Array.isArray(devices) && devices.length) {
        CH.store.state.devices = devices.map(normalizeDevice);
      }
      if (Array.isArray(events)) {
        CH.store.state.events = events.length ? events.map(normalizeEvent) : [];
      }
      if (settings && typeof settings === 'object') {
        CH.store.state.settings = Object.assign({}, CH.store.defaultSettings(), settings);
        // 后端字段 recording_path -> 前端 recordingPath
        if (settings.recording_path) CH.store.state.settings.recordingPath = settings.recording_path;
        if (settings.record && settings.record.days) CH.store.state.settings.retentionDays = settings.record.days;
        if (settings.record && settings.record.max_gb) CH.store.state.settings.storageQuotaGB = settings.record.max_gb;
        api.setBase(CH.store.state.settings.apiBase || '');
      }
      if (Array.isArray(recordings) && recordings.length) {
        CH.store.state.recordings = recordings.map(normalizeRecording);
      }
      if (storage && typeof storage === 'object') {
        var mergedStorage = Object.assign({}, CH.store.state.storage, storage);
        // 后端 StorageInfo 返回字节 {used_bytes, quota_bytes, file_count}；
        // 前端映射为 GiB（保留 1 位小数）供 recording.js 展示真实占用，不再使用演示假值。
        if (storage.used_bytes !== undefined) {
          mergedStorage.usedGB = Math.round(Number(storage.used_bytes) / (1024 * 1024 * 1024) * 10) / 10;
        }
        if (storage.quota_bytes !== undefined) {
          mergedStorage.quotaGB = Math.round(Number(storage.quota_bytes) / (1024 * 1024 * 1024) * 10) / 10;
        }
        CH.store.state.storage = mergedStorage;
      }
      if (Array.isArray(policies) && policies.length) {
        CH.store.state.recordPolicies = policies.map(function (p) {
          return {
            deviceId: p.deviceId || p.DeviceID || 'device-PLACEHOLDER',
            enabled: p.enabled !== false,
            retentionDays: Number(p.retention_days || p.retentionDays) || 14,
            quotaMB: Math.round(Number(p.max_bytes || p.quotaMB) / (1024 * 1024)) || 51200,
            usedMB: Math.round(Number(p.used_bytes || p.usedMB) / (1024 * 1024)) || 0
          };
        });
      }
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
      if (rulesResp && rulesResp.rules) {
        var merged = {};
        CH.store.EVENT_TYPES.forEach(function (t) {
          merged[t.key] = {
            enabled: !!rulesResp.rules[t.key],
            notify: !!(CH.store.state.eventRules[t.key] || {}).notify
          };
        });
        CH.store.state.eventRules = merged;
        if (typeof rulesResp.automation === 'boolean') {
          CH.store.updateSettings({ automationEnabled: rulesResp.automation });
        }
      }
      if (algoResp && typeof algoResp === 'object') {
        var algoPatch = {};
        if (typeof algoResp.enabled === 'boolean') algoPatch.algorithmEnabled = algoResp.enabled;
        if (typeof algoResp.model === 'string' && algoResp.model) algoPatch.algorithmModel = algoResp.model;
        if (typeof algoResp.confidence === 'number') algoPatch.algorithmConfidence = algoResp.confidence;
        // 事件动作恒为仅提醒：即使后端返回其他值也不采纳，前端不接受执行器动作
        algoPatch.algorithmAction = 'notify';
        CH.store.updateSettings(algoPatch);
      }
      CH.store.set({ demoMode: false, backendError: null }, 'change');
      // 执行器闸门（云台/声音采集）不在启动时自动开启：保持冷启动与"恢复安全默认"后的全关承诺。
      // 需要时由管理员显式启用（POST /api/v1/safety {key,enabled:true}），物理动作仍依赖人工按压与硬上限。
      CH.safety.renderChrome();
      CH.router.render();
    }).catch(function (err) {
      if (isFirstRunError(err)) {
        // 首启状态：不要显示成"后端连接失败"，直接弹出管理员账号设置向导
        CH.auth.markFirstRun();
        CH.store.set({ demoMode: false, backendError: null }, 'change');
        CH.ui.toast('请先设置管理员账号以完成首次启动', 'warn');
        CH.safety.renderChrome();
        CH.router.render();
        CH.auth.openModal('setup');
        return;
      }
      var message = (err && err.message) || '未知错误';
      // 设备列表是核心接口，只有它失败才到这里；带上提示便于区分超时/鉴权/连接失败。
      if (String(message).indexOf('超时') >= 0) {
        message = '设备列表请求超时（后端 5 秒内未响应）：' + message;
      }
      CH.store.set({ demoMode: false, backendError: message }, 'change');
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

  function boot() {
    CH.api.restoreDemoPreference();
    if (/[?&]demo=1(?:&|$)/.test(global.location.search || '')) CH.api.setDemo(true);
    CH.api.setBase(CH.store.state.settings.apiBase || '');
    CH.auth.bindHeaderButton();
    // 首次设置管理员账号成功后，自动重新加载后端真实数据
    CH.auth.onSetupSuccess(function () { return loadFromBackend(); });
    CH.safety.bindHeader();
    initTheme();
    initBadge();
    CH.router.bind();
    CH.router.render();
    CH.auth.restore().then(function () { return loadFromBackend(); });
  }

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})(window);
