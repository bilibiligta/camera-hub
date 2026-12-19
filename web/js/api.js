/* REST 客户端：默认连接真实后端，显式开关才进入离线演示模式
 * 所有地址均为相对路径，源码不含任何真实地址、令牌或凭据。
 */
(function (global) {
  'use strict';

  var PREFIX = '/api/v1';
  var TOKEN_KEY = 'camera-hub-token';
  var DEMO_KEY = 'camera-hub-demo';

  var ENDPOINTS = {
    setup: PREFIX + '/setup',
    authSession: PREFIX + '/auth/session',
    devices: PREFIX + '/devices',
    device: function (id) { return PREFIX + '/devices/' + encodeURIComponent(id); },
    stream: function (id, profile) {
      return PREFIX + '/devices/' + encodeURIComponent(id) + '/stream?profile=' + encodeURIComponent(profile);
    },
    ptz: function (id) { return PREFIX + '/devices/' + encodeURIComponent(id) + '/ptz'; },
    ptzStop: function (id) { return PREFIX + '/ptz/' + encodeURIComponent(id) + '/stop'; },
    ptzStopAll: PREFIX + '/ptz/stop',
    audio: PREFIX + '/audio',
    audioById: function (id) { return PREFIX + '/audio/' + encodeURIComponent(id); },
    talk: PREFIX + '/talk',
    talkById: function (id) { return PREFIX + '/talk/' + encodeURIComponent(id); },
    recordings: PREFIX + '/recordings',
    recordingsDelete: function (id) {
      // id 为完整相对路径 <deviceId>/<file>，逐段编码以保留路径分隔符
      return PREFIX + '/recordings/' + String(id).split('/').map(encodeURIComponent).join('/');
    },
    recordPlans: PREFIX + '/record/plans',
    recordPlan: function (id) { return PREFIX + '/record/plans/' + encodeURIComponent(id); },
    recordPolicies: PREFIX + '/record/policies',
    recordPolicy: function (id) { return PREFIX + '/record/policies/' + encodeURIComponent(id); },
    recordStorage: PREFIX + '/record/storage',
    record: function (id) { return PREFIX + '/record/' + encodeURIComponent(id); },
    events: PREFIX + '/events',
    eventRules: PREFIX + '/events/rules',
    settings: PREFIX + '/settings',
    safety: PREFIX + '/safety',
    safetyStatus: PREFIX + '/safety/status',
    safetyStop: PREFIX + '/safety/stop',
    safetyRestore: PREFIX + '/safety/restore',
    algorithms: PREFIX + '/algorithms'
  };

  var demo = false;
  var base = '';

  function storageGet(key) {
    try { return global.localStorage.getItem(key) || ''; } catch (e) { return ''; }
  }
  function storageSet(key, value) {
    try { global.localStorage.setItem(key, value); } catch (e) { /* 浏览器禁用存储时忽略 */ }
  }
  function storageRemove(key) {
    try { global.localStorage.removeItem(key); } catch (e) { /* 忽略 */ }
  }

  function getToken() { return storageGet(TOKEN_KEY); }
  function setToken(token) { storageSet(TOKEN_KEY, token || ''); }
  function clearToken() { storageRemove(TOKEN_KEY); }

  function setBase(value) {
    base = typeof value === 'string' ? value.trim().replace(/\/$/, '') : '';
  }

  function setDemo(value) {
    demo = !!value;
    if (demo) storageSet(DEMO_KEY, '1'); else storageRemove(DEMO_KEY);
  }

  function restoreDemoPreference() {
    setDemo(storageGet(DEMO_KEY) === '1');
  }

  function apiError(message, status) {
    var err = new Error(message || '请求失败');
    err.status = status || 0;
    return err;
  }

  function request(method, path, body, options) {
    var opts = { method: method, headers: { 'Accept': 'application/json' }, credentials: 'same-origin' };
    var token = getToken();
    if (token) opts.headers['Authorization'] = 'Bearer ' + token;
    if (body !== undefined) {
      opts.headers['Content-Type'] = 'application/json';
      opts.body = JSON.stringify(body);
    }
    var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    var timer = controller ? setTimeout(function () { controller.abort(); }, 5000) : null;
    if (controller) opts.signal = controller.signal;

    return fetch(base + path, opts)
      .then(function (res) {
        if (res.status === 401 && !(options && options.skipAuthChallenge) &&
            global.CH && global.CH.auth && typeof global.CH.auth.handleUnauthorized === 'function') {
          global.CH.auth.handleUnauthorized();
        }
        if (!res.ok) {
          return res.text().then(function (text) {
            var detail = '';
            try { detail = (JSON.parse(text) || {}).error || ''; } catch (e) { detail = text || ''; }
            throw apiError(detail || ('HTTP ' + res.status), res.status);
          });
        }
        if (res.status === 204) return null;
        return res.json();
      })
      .catch(function (err) {
        if (err && err.name === 'AbortError') throw apiError('请求超时，请检查后端连接', 0);
        throw err;
      })
      .finally(function () { if (timer) clearTimeout(timer); });
  }

  function read(path) {
    if (demo) return Promise.resolve(null);
    return request('GET', path);
  }

  function write(method, path, body, payload) {
    if (demo) {
      return Promise.resolve({ ok: true, demo: true, data: payload || null });
    }
    return request(method, path, body).then(function (data) {
      return { ok: true, demo: false, data: data };
    }).catch(function (err) {
      return { ok: false, demo: false, error: err.message, status: err.status || 0, data: payload || null };
    });
  }

  function login(token) {
    return request('POST', ENDPOINTS.authSession, { token: token }, { skipAuthChallenge: true })
      .then(function (data) {
        setToken(token);
        return data;
      });
  }

  function setup(token) {
    return request('POST', ENDPOINTS.setup, { token: token }, { skipAuthChallenge: true });
  }

  function session() {
    if (demo) return Promise.resolve({ authenticated: false, role: 'view', demo: true });
    if (!getToken()) return Promise.resolve(null);
    return request('GET', ENDPOINTS.authSession).catch(function (err) {
      if (err.status === 401) clearToken();
      throw err;
    });
  }

  /* 前端内部设置键映射到后端能力；其余键仅为本机界面偏好 */
  var SAFETY_KEYS = {
    ptzEnabled: 'ptz',
    talkEnabled: 'talk',
    recordEnabled: 'record',
    automationEnabled: 'automation'
  };

  function saveSettings(patch) {
    var calls = [];
    var localOnly = [];
    var s = global.CH && global.CH.store ? global.CH.store.state.settings : {};

    Object.keys(patch).forEach(function (key) {
      var value = patch[key];
      if (SAFETY_KEYS[key]) {
        calls.push({ key: key, promise: write('POST', ENDPOINTS.safety, { key: SAFETY_KEYS[key], enabled: !!value }) });
      } else if (key === 'algorithmEnabled') {
        calls.push({ key: key, promise: write('POST', ENDPOINTS.algorithms, { enabled: !!value }) });
      } else if (key === 'retentionDays' || key === 'storageQuotaGB') {
        calls.push({
          key: key,
          promise: write('POST', ENDPOINTS.settings, {
            record: {
              days: key === 'retentionDays' ? Number(value) : (s.retentionDays || 14),
              max_gb: key === 'storageQuotaGB' ? Number(value) : (s.storageQuotaGB || 256)
            }
          })
        });
      } else {
        localOnly.push(key);
      }
    });

    if (!calls.length) {
      return Promise.resolve({ ok: true, demo: demo, localOnly: localOnly, data: null });
    }
    return Promise.all(calls.map(function (c) { return c.promise; })).then(function (results) {
      var failed = results.filter(function (r) { return !r.ok; });
      return {
        ok: failed.length === 0,
        demo: !!results.find(function (r) { return r.demo; }),
        localOnly: localOnly,
        data: results.map(function (r) { return r.data; }),
        error: failed.length ? failed.map(function (r) { return r.error; }).join('；') : ''
      };
    });
  }

  function toBoolRules(rules) {
    var out = {};
    Object.keys(rules || {}).forEach(function (k) {
      var v = rules[k];
      out[k] = typeof v === 'object' && v !== null ? !!v.enabled : !!v;
    });
    return out;
  }

  function api() {
    return {
      ENDPOINTS: ENDPOINTS,
      setBase: setBase,
      isDemo: function () { return demo; },
      setDemo: setDemo,
      restoreDemoPreference: restoreDemoPreference,
      getToken: getToken,
      setToken: setToken,
      clearToken: clearToken,
      request: request,
      login: login,
      setup: setup,
      session: session,

      loadDevices: function () { return read(ENDPOINTS.devices); },
      loadEvents: function () { return read(ENDPOINTS.events); },
      loadSettings: function () { return read(ENDPOINTS.settings); },
      loadRecordings: function () { return read(ENDPOINTS.recordings); },
      loadStorage: function () { return read(ENDPOINTS.recordStorage); },
      loadRecordPolicies: function () { return read(ENDPOINTS.recordPolicies); },
      loadSafetyStatus: function () { return read(ENDPOINTS.safetyStatus); },
      loadEventRules: function () { return read(ENDPOINTS.eventRules); },
      loadAlgorithms: function () { return read(ENDPOINTS.algorithms); },

      safetyStop: function () { return write('POST', ENDPOINTS.safetyStop, { reason: 'web_ui_one_tap' }); },
      safetyRestore: function () { return write('POST', ENDPOINTS.safetyRestore, {}); },
      ptz: function (id, command, durationMs, speed) {
        var map = { zoom_in: 'in', zoom_out: 'out' };
        return write('POST', ENDPOINTS.ptz(id), {
          direction: map[command] || command,
          duration_ms: durationMs,
          speed: speed || 0,
          source: 'web_ui_manual'
        });
      },
      ptzStop: function (id) { return write('POST', ENDPOINTS.ptzStop(id), {}); },
      ptzStopAll: function () { return write('POST', ENDPOINTS.ptzStopAll, {}); },
      audio: function (id, on) { return write('POST', ENDPOINTS.audio, { device_id: id, on: !!on }); },
      talk: function (id, on) {
        var start = on === true || on === 'start' || on === 'on';
        return write('POST', ENDPOINTS.talk, { device_id: id, on: start, source: 'web_ui_manual' });
      },
      saveSettings: saveSettings,
      saveEventRules: function (rules) {
        var automation = global.CH && global.CH.store ? global.CH.store.state.settings.automationEnabled : false;
        return write('POST', ENDPOINTS.eventRules, { rules: toBoolRules(rules), automation: !!automation });
      },
      saveRecordPlan: function (id, plan) {
        return write('PUT', ENDPOINTS.recordPlan(id), {
          enabled: !!plan.enabled,
          retention_days: Number(plan.retentionDays) || 7,
          max_bytes: (Number(plan.quotaMB) || 51200) * 1024 * 1024
        });
      },
      saveRecordPolicy: function (id, policy) {
        return write('PUT', ENDPOINTS.recordPolicy(id), {
          enabled: policy.enabled === undefined ? undefined : !!policy.enabled,
          retention_days: Number(policy.retentionDays) || 0,
          max_bytes: (Number(policy.quotaMB) || 0) * 1024 * 1024
        });
      },
      deleteRecording: function (id) {
        if (demo) return Promise.resolve({ ok: true, demo: true, data: null });
        return write('DELETE', ENDPOINTS.recordingsDelete(id));
      }
    };
  }

  global.CH = global.CH || {};
  global.CH.api = api();
})(window);
