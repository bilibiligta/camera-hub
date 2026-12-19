/* 启动入口：默认连接真实后端；仅显式开关进入离线演示模式 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  function normalizeDevice(d) {
    return {
      ID: d.ID || d.id || 'device-PLACEHOLDER',
      Name: d.Name || d.name || '占位设备',
      Protocol: d.Protocol || d.protocol || 'rtsp',
      StreamURL: d.StreamURL || '<stream-main-placeholder>',
      SubStreamURL: d.SubStreamURL || '<stream-sub-placeholder>',
      Enabled: d.Enabled !== false,
      Online: d.Online !== false,
      Capabilities: Object.assign({ PTZ: false, Audio: false, Talk: false, Record: false, Events: false }, d.Capabilities || {}),
      AudioEnabled: false
    };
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

  /* 后端首启拦截会返回 503，错误体为 "first run: admin credential not configured"。
   * 这不是"连接失败"，应引导用户完成首次管理员令牌设置。 */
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
    return Promise.all([
      api.loadDevices(),
      api.loadEvents(),
      api.loadSettings(),
      api.loadRecordings(),
      api.loadStorage(),
      api.loadRecordPolicies(),
      api.loadSafetyStatus(),
      api.loadEventRules(),
      api.loadAlgorithms()
    ]).then(function (res) {
      var devices = res[0], events = res[1], settings = res[2], recordings = res[3],
          storage = res[4], policies = res[5], safety = res[6], rulesResp = res[7], algoResp = res[8];
      if (Array.isArray(devices) && devices.length) {
        CH.store.state.devices = devices.map(normalizeDevice);
      }
      if (Array.isArray(events) && events.length) CH.store.state.events = events;
      if (settings && typeof settings === 'object') {
        CH.store.state.settings = Object.assign({}, CH.store.defaultSettings(), settings);
        api.setBase(CH.store.state.settings.apiBase || '');
      }
      if (Array.isArray(recordings) && recordings.length) {
        CH.store.state.recordings = recordings.map(normalizeRecording);
      }
      if (storage && typeof storage === 'object') {
        CH.store.state.storage = Object.assign({}, CH.store.state.storage, storage);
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
      if (algoResp && typeof algoResp.enabled === 'boolean') {
        CH.store.updateSettings({ algorithmEnabled: algoResp.enabled });
      }
      CH.store.set({ demoMode: false, backendError: null }, 'change');
      CH.safety.renderChrome();
      CH.router.render();
    }).catch(function (err) {
      if (isFirstRunError(err)) {
        // 首启状态：不要显示成"后端连接失败/占位数据"，直接弹出管理员令牌设置向导
        CH.auth.markFirstRun();
        CH.store.set({ demoMode: false, backendError: null }, 'change');
        CH.ui.toast('请先设置管理员令牌以完成首次启动', 'warn');
        CH.safety.renderChrome();
        CH.router.render();
        CH.auth.openModal('setup');
        return;
      }
      var message = (err && err.message) || '未知错误';
      CH.store.set({ demoMode: false, backendError: message }, 'change');
      CH.ui.toast('后端连接或鉴权失败：' + message + '（当前显示占位数据，操作未生效）', 'error');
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

  function initMute() {
    var btn = document.getElementById('mute-toggle');
    function render() {
      var muted = CH.store.state.settings.muted;
      btn.innerHTML = CH.icon(muted ? 'volumeOff' : 'volume');
      btn.setAttribute('aria-pressed', muted ? 'true' : 'false');
      btn.setAttribute('aria-label', muted ? '解除静音' : '一键静音');
      btn.title = muted ? '当前已静音 · 点击解除' : '一键静音（常驻）';
      btn.style.color = muted ? 'var(--danger)' : '';
    }
    render();
    btn.addEventListener('click', function () {
      var next = !CH.store.state.settings.muted;
      CH.store.updateSettings({ muted: next });
      CH.ui.toast(next ? '已一键静音，对讲与外放均已静音' : '已解除静音，请留意音量上限', next ? 'warn' : 'ok');
      render();
      CH.router.render();
    });
    CH.store.subscribe('settings', render);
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
    // 首次设置管理员令牌成功后，自动重新加载后端真实数据
    CH.auth.onSetupSuccess(function () { return loadFromBackend(); });
    CH.safety.bindHeader();
    initTheme();
    initMute();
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
