/* REST 客户端：默认连接真实后端，显式开关才进入离线演示模式
 * 所有地址均为相对路径，源码不含任何真实地址、会话标识或凭据。
 * V2：认证改为用户名/密码（会话标识由后端签发），新增设备 CRUD / 算法配置 / 录像路径。
 */
(function (global) {
  'use strict';

  var PREFIX = '/api/v1';
  var SESSION_KEY = 'camera-hub-session';
  var LEGACY_TOKEN_KEY = 'camera-hub-token'; // 仅用于迁移旧会话标识，界面文案已统一为"会话"
  var DEMO_KEY = 'camera-hub-demo';

  var ENDPOINTS = {
    setup: PREFIX + '/setup',
    authSession: PREFIX + '/auth/session',
    authLogout: PREFIX + '/auth/logout',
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
    eventList: PREFIX + '/events/list',
    eventRules: PREFIX + '/events/rules',
    settings: PREFIX + '/settings',
    safety: PREFIX + '/safety',
    safetyStatus: PREFIX + '/safety/status',
    safetyStop: PREFIX + '/safety/stop',
    safetyRestore: PREFIX + '/safety/restore',
    algorithms: PREFIX + '/algorithms',
    gbDevices: PREFIX + '/gb28181/devices',
    gbStatus: PREFIX + '/gb28181/status',
    xiaomiLogin: PREFIX + '/xiaomi/login',
    xiaomiDevices: PREFIX + '/xiaomi/devices',
    deviceDiagnose: function (id) { return PREFIX + '/devices/' + encodeURIComponent(id) + '/diagnose'; },
    webrtc: function (id) { return PREFIX + '/devices/' + encodeURIComponent(id) + '/webrtc'; }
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

  function getToken() {
    var value = storageGet(SESSION_KEY);
    if (!value) {
      // 兼容旧版本已保存的会话标识：迁移后清除旧键
      var legacy = storageGet(LEGACY_TOKEN_KEY);
      if (legacy) { storageSet(SESSION_KEY, legacy); storageRemove(LEGACY_TOKEN_KEY); value = legacy; }
    }
    return value;
  }
  function setToken(token) { storageSet(SESSION_KEY, token || ''); }
  function clearToken() { storageRemove(SESSION_KEY); storageRemove(LEGACY_TOKEN_KEY); }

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
    // 默认 5 秒；存储统计类接口（NAS 目录遍历）可放宽到 15 秒，由 options.timeoutMs 指定。
    var timeoutMs = (options && options.timeoutMs) || 5000;
    var timer = controller ? setTimeout(function () { controller.abort(); }, timeoutMs) : null;
    if (controller) opts.signal = controller.signal;

    return fetch(base + path, opts)
      .then(function (res) {
        if (res.status === 401 && !(options && options.skipAuthChallenge) &&
            global.CH && global.CH.auth && typeof global.CH.auth.handleUnauthorized === 'function') {
          global.CH.auth.handleUnauthorized();
        }
        if (!res.ok) {
          return res.text().then(function (text) {
            var parsed = null;
            try { parsed = JSON.parse(text); } catch (e) { parsed = null; }
            var detail = (parsed && parsed.error) || (typeof parsed === 'string' ? parsed : '') || text || '';
            var err = apiError(detail || ('HTTP ' + res.status), res.status);
            // 保留完整 JSON 对象供特殊流程使用（如小米验证码：{captcha, verify_phone, ...}）
            if (parsed && typeof parsed === 'object') err.detail = parsed;
            throw err;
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

  function read(path, options) {
    if (demo) return Promise.resolve(null);
    return request('GET', path, undefined, options);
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

  /* WebRTC SDP 信令代理：发送原始 SDP offer（application/sdp），返回原始 SDP answer。
   * 不能复用 request()，因为后者强制 JSON 序列化与 JSON 解析；这里需要纯文本交换。
   * 地址始终是同源相对路径，由 camera-hub 后端转发到本机 go2rtc，浏览器无需直连服务器内网地址。 */
  function webrtcSignal(id, sdp) {
    if (demo) {
      return Promise.reject(apiError('演示模式不支持实时画面', 0));
    }
    var opts = {
      method: 'POST',
      headers: { 'Content-Type': 'application/sdp', 'Accept': 'application/sdp' },
      credentials: 'same-origin',
      body: sdp
    };
    var token = getToken();
    if (token) opts.headers['Authorization'] = 'Bearer ' + token;
    var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    var timer = controller ? setTimeout(function () { controller.abort(); }, 15000) : null;
    if (controller) opts.signal = controller.signal;
    return fetch(base + ENDPOINTS.webrtc(id), opts)
      .then(function (res) {
        if (res.status === 401 && global.CH && global.CH.auth && typeof global.CH.auth.handleUnauthorized === 'function') {
          global.CH.auth.handleUnauthorized();
        }
        if (!res.ok) {
          return res.text().then(function (text) {
            throw apiError(text || ('WebRTC 信令失败 HTTP ' + res.status), res.status);
          });
        }
        return res.text();
      })
      .catch(function (err) {
        if (err && err.name === 'AbortError') throw apiError('WebRTC 信令超时', 0);
        throw err;
      })
      .finally(function () { if (timer) clearTimeout(timer); });
  }

  /* 登录：用户名 + 密码；会话标识由后端返回，仅保存在本机浏览器 */
  function login(username, password) {
    return request('POST', ENDPOINTS.authSession, { username: username, password: password }, { skipAuthChallenge: true })
      .then(function (data) {
        if (data && data.token) setToken(data.token);
        return data;
      });
  }

  /* 首次设置管理员账号：用户名 + 密码（≥12 位） */
  function setup(username, password) {
    return request('POST', ENDPOINTS.setup, { username: username, password: password }, { skipAuthChallenge: true });
  }

  function logout() {
    var call = write('POST', ENDPOINTS.authLogout, {});
    return call.then(function (res) { clearToken(); return res; });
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
    audioEnabled: 'audio',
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
        calls.push({
          key: key,
          promise: write('POST', ENDPOINTS.algorithms, {
            enabled: !!value,
            model: s.algorithmModel || 'baby-cry-basic',
            confidence: Number(s.algorithmConfidence) || 0.7,
            action: 'notify'
          })
        });
      } else if (key === 'recordingPath') {
        calls.push({
          key: key,
          promise: write('POST', ENDPOINTS.settings, {
            record: {
              days: s.retentionDays || 14,
              max_gb: s.storageQuotaGB || 256
            },
            recording_path: String(value || '/data/recordings')
          })
        });
      } else if (key === 'retentionDays' || key === 'storageQuotaGB') {
        calls.push({
          key: key,
          promise: write('POST', ENDPOINTS.settings, {
            record: {
              days: key === 'retentionDays' ? Number(value) : (s.retentionDays || 14),
              max_gb: key === 'storageQuotaGB' ? Number(value) : (s.storageQuotaGB || 256)
            },
            recording_path: s.recordingPath || '/data/recordings'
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

  /* 算法配置：事件动作恒为 notify，绝不接受执行器动作 */
  function saveAlgorithm(config) {
    return write('POST', ENDPOINTS.algorithms, {
      enabled: !!config.enabled,
      model: config.model || 'baby-cry-basic',
      confidence: Math.max(0, Math.min(1, Number(config.confidence) || 0)),
      action: 'notify'
    });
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
      webrtcSignal: webrtcSignal,
      login: login,
      setup: setup,
      logout: logout,
      session: session,

      loadDevices: function () { return read(ENDPOINTS.devices); },
      /* 事件历史快照：普通 JSON 接口，页面初始化用；/events 是 SSE 长连接，不可用于一次性加载 */
      loadEvents: function () { return read(ENDPOINTS.eventList); },
      loadSettings: function () { return read(ENDPOINTS.settings); },
      loadRecordings: function () { return read(ENDPOINTS.recordings); },
      // 存储统计需遍历录像目录（可能在 NAS 上），放宽到 15 秒
      loadStorage: function () { return read(ENDPOINTS.recordStorage, { timeoutMs: 15000 }); },
      loadRecordPolicies: function () { return read(ENDPOINTS.recordPolicies, { timeoutMs: 15000 }); },
      loadSafetyStatus: function () { return read(ENDPOINTS.safetyStatus); },
      loadEventRules: function () { return read(ENDPOINTS.eventRules); },
      loadAlgorithms: function () { return read(ENDPOINTS.algorithms); },
      loadGbStatus: function () { return read(ENDPOINTS.gbStatus); },
      loadGbDevices: function () { return read(ENDPOINTS.gbDevices); },
      diagnoseDevice: function (id) { return write('POST', ENDPOINTS.deviceDiagnose(id)); },

      /* 小米账号登录：直接用 request 以保留 401 携带的验证码/二次验证信息。
       * 成功 resolve；需要验证时 reject 的 err.status=401 且 err.detail 含 captcha/verify_phone 等。 */
      xiaomiLogin: function (payload) {
        // skipAuthChallenge：401 表示"需要验证码/二次验证"，不是本平台会话失效
        return request('POST', ENDPOINTS.xiaomiLogin, payload, { skipAuthChallenge: true }).then(function (data) {
          return { ok: true, data: data };
        }).catch(function (err) {
          var detail = err && err.detail ? err.detail : null;
          return { ok: false, status: err.status || 0, needCaptcha: err.status === 401, detail: detail, error: err.message };
        });
      },
      xiaomiDevices: function (region) {
        var q = region ? ('?region=' + encodeURIComponent(region)) : '';
        return read(ENDPOINTS.xiaomiDevices + q);
      },

      /* 设备 CRUD */
      createDevice: function (config) { return write('POST', ENDPOINTS.devices, config); },
      updateDevice: function (id, config) { return write('PUT', ENDPOINTS.device(id), config); },
      deleteDevice: function (id) { return write('DELETE', ENDPOINTS.device(id)); },

      /* 仅在用户显式执行需要该执行器的动作时按需开启对应闸门（cold start 全关，不在启动时自动开）。
       * keys 省略时开启 ptz+audio；安全停锁存时后端拒绝，不重试。 */
      enableActuatorGates: function (keys) {
        if (demo) return Promise.resolve({ ok: true, demo: true });
        var list = Array.isArray(keys) && keys.length ? keys : ['ptz', 'audio'];
        return Promise.all(list.map(function (key) {
          return write('POST', ENDPOINTS.safety, { key: key, enabled: true });
        })).then(function (results) {
          return { ok: results.every(function (r) { return r.ok; }), demo: false };
        });
      },

      safetyStop: function () { return write('POST', ENDPOINTS.safetyStop, { reason: 'web_ui_admin_disable' }); },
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
      saveAlgorithm: saveAlgorithm,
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
