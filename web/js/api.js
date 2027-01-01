/* REST 客户端：始终连接真实后端，不存在离线演示模式
 * 所有地址均为相对路径，源码不含任何真实地址、会话标识或凭据。
 * V2：认证改为用户名/密码（会话标识由后端签发），新增设备 CRUD / 算法配置 / 录像路径。
 */
(function (global) {
  'use strict';

  var PREFIX = '/api/v1';
  var SESSION_KEY = 'camera-hub-session';
  var LEGACY_TOKEN_KEY = 'camera-hub-token'; // 仅用于迁移旧会话标识，界面文案已统一为"会话"
  var LEGACY_DEMO_KEY = 'camera-hub-demo'; // 旧版本遗留的演示开关键，启动时一次性清除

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
    broadcastMedia: PREFIX + '/broadcast/media',
    broadcastMediaItem: function (id) { return PREFIX + '/broadcast/media/' + encodeURIComponent(id); },
    broadcastTasks: PREFIX + '/broadcast/tasks',
    broadcastTask: function (id) { return PREFIX + '/broadcast/tasks/' + encodeURIComponent(id); },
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
    diagnostics: PREFIX + '/diagnostics',
    xiaomiLogin: PREFIX + '/xiaomi/login',
    xiaomiDevices: PREFIX + '/xiaomi/devices',
    webrtc: function (id) { return PREFIX + '/devices/' + encodeURIComponent(id) + '/webrtc'; }
  };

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
    var prefix = typeof value === 'string' ? value.trim().replace(/\/$/, '') : '';
    // 仅接收同源目录前缀，旧设置有误时保持默认 API。
    base = /^\/[A-Za-z0-9_~-]+(?:\/[A-Za-z0-9_~-]+)*$/.test(prefix) ? prefix : '';
  }

  function apiURL(path) {
    if (typeof path !== 'string' || !path.startsWith(PREFIX + '/') ||
        /[\\#\x00-\x1f]/.test(path) || /(?:^|\/)(?:\.|%2e){1,2}(?:\/|$)/i.test(path.split('?')[0])) {
      throw apiError('无效的本地接口地址', 0);
    }
    return base + path;
  }

  /* 旧版本可能残留演示开关，升级后一次性清除，避免界面停在假数据上 */
  function purgeLegacyDemo() {
    storageRemove(LEGACY_DEMO_KEY);
  }

  function apiError(message, status) {
    var err = new Error(message || '请求失败');
    err.status = status || 0;
    return err;
  }

  function request(method, path, body, options) {
    var url;
    try { url = apiURL(path); } catch (err) { return Promise.reject(err); }
    var opts = { method: method, mode: 'same-origin', redirect: 'error', cache: 'no-store', headers: { 'Accept': options && options.audio ? 'audio/wav' : 'application/json' }, credentials: 'same-origin' };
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
    var caller = options && options.signal;
    function cancel() { controller.abort(); }
    if (controller) {
      opts.signal = controller.signal;
      if (caller && caller.aborted) cancel();
      else if (caller) caller.addEventListener('abort', cancel, {once:true});
    } else if (caller) opts.signal = caller;

    return fetch(url, opts)
      .then(function (res) {
        if (res.status === 401 && token === getToken() && !(options && options.skipAuthChallenge) &&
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
        if (options && options.audio) return res.blob();
        return res.json();
      })
      .catch(function (err) {
        if (err && err.name === 'AbortError') throw apiError('请求超时，请检查后端连接', 0);
        throw err;
      })
      .finally(function () {
        if (timer) clearTimeout(timer);
        if (controller && caller) caller.removeEventListener('abort', cancel);
      });
  }

  function read(path, options) {
    return request('GET', path, undefined, options);
  }

  function write(method, path, body, payload, options) {
    return request(method, path, body, options).then(function (data) {
      return { ok: true, data: data };
    }).catch(function (err) {
      return { ok: false, error: err.message, status: err.status || 0, data: payload || null };
    });
  }

  /* WebRTC SDP 信令代理：发送原始 SDP offer（application/sdp），返回原始 SDP answer。
   * 不能复用 request()，因为后者强制 JSON 序列化与 JSON 解析；这里需要纯文本交换。
   * 浏览器仅向同源 Camera Hub 接口提交信令，由后端选择设备媒体路径。 */
  async function webrtcSignal(id, sdp, gbChannel, profile, caller, archiveIndex, archiveStart) {
    if (archiveIndex !== undefined && (gbChannel || !Number.isInteger(archiveIndex) || archiveIndex < 1 || archiveIndex > 8)) {
      throw apiError('无效的设备录像通道', 400);
    }
    var startQuery = '';
    if (archiveStart !== undefined) {
      if (archiveIndex === undefined || typeof archiveStart !== 'string' || !Number.isFinite(Date.parse(archiveStart)) ||
          new Date(archiveStart).toISOString() !== archiveStart) throw apiError('无效的设备录像起点', 400);
      startQuery = '&start=' + encodeURIComponent(archiveStart);
    }
    var url = apiURL(archiveIndex !== undefined ? PREFIX + '/devices/' + encodeURIComponent(id) + '/archive-play?index=' + archiveIndex + startQuery
      : gbChannel ? PREFIX + '/gb28181/channels/' + encodeURIComponent(gbChannel) + '/webrtc'
      : ENDPOINTS.webrtc(id) + (profile === 'sub' ? '?profile=sub' : ''));
    return postSDP(url, sdp, caller);
  }

  async function openHTTPPreview(id, profile, signal) {
    var token = getToken();
    if (!token) throw apiError('请先登录', 401);
    if (!/^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,95}$/.test(id) || !['main','sub'].includes(profile)) throw apiError('设备或码流无效',400);
    var response = await fetch(apiURL(PREFIX + '/devices/' + encodeURIComponent(id) + '/http-preview?profile=' + profile), {
      headers: {Authorization:'Bearer ' + token,Accept:'video/mp4'}, signal:signal,
      credentials:'same-origin',mode:'same-origin',redirect:'error',cache:'no-store'
    });
    if (response.status === 401 && token === getToken()) global.CH.auth?.handleUnauthorized?.();
    if (token !== getToken()) {
      await response.body?.cancel();
      throw apiError('登录状态已变化',401);
    }
    return response;
  }

  async function replaySignal(recordingId, sdp, caller, offset) {
    if (typeof recordingId !== 'string' || !/^[A-Za-z0-9_-]+\/[A-Za-z0-9_.-]+\.mp4$/i.test(recordingId) || recordingId.includes('..')) {
      throw apiError('无效的录像文件', 400);
    }
    var seek = Number.isFinite(offset) && offset > 0 ? '?offset_ms=' + Math.floor(offset * 1000) : '';
    return postSDP(apiURL(ENDPOINTS.recordingsDelete(recordingId) + '/webrtc' + seek), sdp, caller);
  }

  async function postSDP(url, sdp, caller) {
    var opts = {
      method: 'POST',
      headers: { 'Content-Type': 'application/sdp', 'Accept': 'application/sdp' },
      credentials: 'same-origin',
      mode: 'same-origin', redirect: 'error', cache: 'no-store',
      body: sdp
    };
    var token = getToken();
    if (token) opts.headers['Authorization'] = 'Bearer ' + token;
    var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    var timedOut = false;
    function cancel() { controller.abort(); }
    // 冷启动时流注册和中继协商可能需要较长时间。切页或关流应立即取消请求。
    var timer = controller ? setTimeout(function () { timedOut = true; cancel(); }, 25000) : null;
    if (controller) {
      opts.signal = controller.signal;
      if (caller && caller.aborted) cancel();
      else if (caller) caller.addEventListener('abort', cancel, {once:true});
    } else if (caller) opts.signal = caller;
    try {
      var res = await fetch(url, opts);
      if (res.status === 401 && token === getToken() && global.CH && global.CH.auth && typeof global.CH.auth.handleUnauthorized === 'function') {
        global.CH.auth.handleUnauthorized();
      }
      var text = await res.text();
      if (!res.ok) {
        var failure = apiError('WebRTC 信令失败 HTTP ' + res.status, res.status);
        failure.mediaCode = '';
        try {
          var code = JSON.parse(text).code;
          if (['device_auth','transcode_busy','media_format'].includes(code)) failure.mediaCode = code;
        } catch (_) { /* 不展示设备返回的文本。 */ }
        throw failure;
      }
      return text;
    } catch (err) {
      if (timedOut && err && err.name === 'AbortError') {
        var timeout = apiError('WebRTC 信令超时', 0);
        timeout.name = 'TimeoutError';
        throw timeout;
      }
      throw err;
    } finally {
      if (timer) clearTimeout(timer);
      if (controller && caller) caller.removeEventListener('abort', cancel);
    }
  }

  /* 登录：用户名 + 密码；会话标识由后端返回，仅保存在本机浏览器 */
  function login(username, password, signal) {
    return request('POST', ENDPOINTS.authSession, { username: username, password: password }, { skipAuthChallenge: true, signal: signal });
  }

  function setup(username, password, signal) {
    return request('POST', ENDPOINTS.setup, { username: username, password: password }, { skipAuthChallenge: true, signal: signal });
  }

  function logout() {
    return write('POST', ENDPOINTS.authLogout, {}, null, { skipAuthChallenge: true });
  }

  function session() {
    return request('GET', ENDPOINTS.authSession, undefined, {skipAuthChallenge:true});
  }

  function eventMediaPath(e, kind) {
    return PREFIX + '/event-media?kind=' + kind + '&device_id=' + encodeURIComponent(e.DeviceID) +
      '&type=' + encodeURIComponent(e.Type) + '&at=' + encodeURIComponent(e.Timestamp);
  }

  async function eventImage(e, signal, fromArchive) {
    var token = getToken();
    if (!token) throw apiError('请先登录', 401);
    var res = await fetch(apiURL(eventMediaPath(e, fromArchive ? 'frame' : 'image')), {
      headers: {Authorization: 'Bearer ' + token}, mode: 'same-origin', credentials: 'same-origin',
      cache: 'no-store', redirect: 'error', signal: signal
    });
    if (res.status === 401 && token === getToken()) global.CH.auth.handleUnauthorized();
    if (!res.ok || token !== getToken() || res.headers.get('Content-Type') !== 'image/jpeg') {
      throw apiError('没有该时刻的截图', res.status);
    }
    return res.blob();
  }

  async function mediaRequest(id, download, signal) {
    var token = getToken();
    if (!token) throw apiError('请先登录', 401);
    var path = ENDPOINTS.recordingsDelete(id) + (download ? '?download=1' : '');
    var res = await fetch(apiURL(path), {
      headers: { Authorization: 'Bearer ' + token }, credentials: 'same-origin', cache: 'no-store',
      mode: 'same-origin', redirect: 'error', signal: signal
    });
    if (token !== getToken()) {
      if (res.body) await res.body.cancel();
      throw apiError('登录已变更', 401);
    }
    if (res.status === 401) global.CH.auth.handleUnauthorized();
    if (!res.ok) throw apiError(res.status === 404 ? '找不到录像，可能已按策略清理' : '无法读取录像', res.status);
    return res;
  }

  /* 广播媒体库的音频是二进制，且必须带会话标识读取。
   * 不能复用 request()：后者强制 JSON 解析，也不适合大块音频体。
   * 整段音频会读进内存交给解码器，因此设 15 秒上限，避免弱网时页面一直挂着。 */
  function broadcastMediaBlob(id, signal) {
    var token = getToken();
    if (!token) return Promise.reject(apiError('请先登录', 401));
    var url;
    try { url = apiURL(ENDPOINTS.broadcastMediaItem(id)); } catch (err) { return Promise.reject(err); }
    var opts = {
      headers: { Authorization: 'Bearer ' + token },
      credentials: 'same-origin', cache: 'no-store', mode: 'same-origin', redirect: 'error'
    };
    var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    var timer = controller ? setTimeout(function () { controller.abort(); }, 15000) : null;
    function cancel() { controller.abort(); }
    if (controller) {
      opts.signal = controller.signal;
      if (signal && signal.aborted) cancel();
      else if (signal) signal.addEventListener('abort', cancel, { once: true });
    } else if (signal) opts.signal = signal;
    return fetch(url, opts)
      .then(function (res) {
        // 会话在下载途中失效时按未授权处理，避免把错误内容当音频解码。
        if (res.status === 401 && token === getToken() && global.CH && global.CH.auth &&
            typeof global.CH.auth.handleUnauthorized === 'function') {
          global.CH.auth.handleUnauthorized();
        }
        if (!res.ok) {
          throw apiError(res.status === 404 ? '音频已从媒体库移除' : '无法读取媒体库音频', res.status);
        }
        return res.blob();
      })
      .catch(function (err) {
        if (err && err.name === 'AbortError') throw apiError('读取媒体库音频超时', 0);
        throw err;
      })
      .finally(function () {
        if (timer) clearTimeout(timer);
        if (controller && signal) signal.removeEventListener('abort', cancel);
      });
  }

  /* 上传走 multipart：boundary 必须由浏览器自己生成，所以不能复用 request() 的 JSON 分支，
   * 也不能手动设 Content-Type。失败一律转成 {ok:false,error,status}，页面只负责显示中文原因。 */
  function uploadMedia(file, signal) {
    return uploadBinary(file, signal, ENDPOINTS.broadcastMedia, false);
  }

  function importLocalModel(role, file, signal) {
    if (!['yunet','sface','cover','cry'].includes(role)) return Promise.resolve({ok:false, status:400, error:'未知模型类型'});
    return uploadBinary(file, signal, PREFIX + '/local-models?role=' + role, true);
  }

  function enrollFace(name, photo, signal) {
    var form = new FormData();
    form.append('name', name);
    form.append('photo', photo, photo.type === 'image/png' ? 'photo.png' : 'photo.jpg');
    return uploadBinary(form, signal, PREFIX + '/face-gallery', false);
  }

  function uploadBinary(file, signal, endpoint, model) {
    var token = getToken();
    if (!token) return Promise.resolve({ ok: false, error: '请先登录', status: 401 });
    var url;
    try { url = apiURL(endpoint); } catch (err) {
      return Promise.resolve({ ok: false, error: err.message, status: 0 });
    }
    // FormData 是宿主全局（与 fetch/AbortController 同级），不挂在 window 上，不能写 global.FormData。
    var form = model || file instanceof FormData ? file : new FormData();
    if (!model && form !== file) form.append('file', file, (file && file.name) || 'audio');
    var opts = {
      method: 'POST', body: form,
      headers: { Accept: 'application/json', Authorization: 'Bearer ' + token },
      credentials: 'same-origin', cache: 'no-store', mode: 'same-origin', redirect: 'error'
    };
    if (model) opts.headers['Content-Type'] = 'application/octet-stream';
    var controller = typeof AbortController !== 'undefined' ? new AbortController() : null;
    var timer = controller ? setTimeout(function () { controller.abort(); }, model ? 180000 : 60000) : null;
    function cancel() { controller.abort(); }
    if (controller) {
      opts.signal = controller.signal;
      if (signal && signal.aborted) cancel();
      else if (signal) signal.addEventListener('abort', cancel, { once: true });
    } else if (signal) opts.signal = signal;
    return fetch(url, opts)
      .then(function (res) {
        if (res.status === 401 && token === getToken() && global.CH && global.CH.auth &&
            typeof global.CH.auth.handleUnauthorized === 'function') {
          global.CH.auth.handleUnauthorized();
        }
        return res.text().then(function (text) {
          var parsed = null;
          try { parsed = JSON.parse(text); } catch (e) { parsed = null; }
          if (!res.ok) {
            return {
              ok: false,
              error: (parsed && parsed.error) || ('上传失败 HTTP ' + res.status),
              status: res.status
            };
          }
          if (!parsed || typeof parsed !== 'object') {
            return { ok: false, error: '上传结果无法解析', status: res.status };
          }
          return { ok: true, data: parsed };
        });
      })
      .catch(function (err) {
        var message = err && err.name === 'AbortError' ? '上传超时或已取消' : ((err && err.message) || '上传失败');
        return { ok: false, error: message, status: 0 };
      })
      .finally(function () {
        if (timer) clearTimeout(timer);
        if (controller && signal) signal.removeEventListener('abort', cancel);
      });
  }

  /* 前端内部设置键映射到后端能力；其余键仅为本机界面偏好 */
  var SAFETY_KEYS = {
    ptzEnabled: 'ptz',
    audioEnabled: 'audio',
    recordEnabled: 'record',
    automationEnabled: 'automation'
  };

  function saveSettings(patch) {
    var calls = [];
    var localOnly = [];
    var recording = {};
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
            model: s.algorithmModel || 'local-motion',
            devices: s.algorithmDevices || undefined,
            targets: s.algorithmTargets || undefined,
            revision: s.algorithmRevision || undefined,
            confidence: Number(s.algorithmConfidence) || 0.7,
            action: 'notify'
          })
        });
      } else if (key === 'recordingPath') {
        recording.recording_path = String(value || '/data/recordings');
      } else if (key === 'retentionDays' || key === 'storageQuotaGB') {
        if (!recording.record) recording.record = {};
        recording.record[key === 'retentionDays' ? 'days' : 'max_gb'] = Number(value);
      } else {
        localOnly.push(key);
      }
    });

    if (Object.keys(recording).length) {
      calls.push({ key: 'record', promise: write('POST', ENDPOINTS.settings, recording) });
    }
    if (!calls.length) {
      return Promise.resolve({ ok: true, localOnly: localOnly, data: null });
    }
    return Promise.all(calls.map(function (c) { return c.promise; })).then(function (results) {
      var failed = results.filter(function (r) { return !r.ok; });
      return {
        ok: failed.length === 0,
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
      model: config.model || (config.targets ? '' : 'local-motion'),
      devices: config.devices || undefined,
      targets: config.targets,
      revision: config.revision || undefined,
      confidence: Math.max(0, Math.min(1, Number(config.confidence) || 0)),
      action: 'notify'
    });
  }

  function api() {
    return {
      ENDPOINTS: ENDPOINTS,
      setBase: setBase,
      getToken: getToken,
      setToken: setToken,
      clearToken: clearToken,
      request: request,
      webrtcSignal: webrtcSignal,
      openHTTPPreview: openHTTPPreview,
      replaySignal: replaySignal,
      changePassword: function(currentPassword, newPassword) {
        return write('POST', PREFIX + '/auth/password', {current_password:currentPassword,new_password:newPassword}, null, {skipAuthChallenge:true});
      },
      mediaRequest: mediaRequest,
      login: login,
      setup: setup,
      logout: logout,
      session: session,

      loadDevices: function () { return read(ENDPOINTS.devices); },
      /* 事件历史快照：普通 JSON 接口，页面初始化用；/events 是 SSE 长连接，不可用于一次性加载 */
      loadEvents: function () { return read(ENDPOINTS.eventList); },
      eventImage: eventImage,
      eventRecording: function(e, signal) { return read(eventMediaPath(e, 'recording'), {signal:signal}); },
      loadEventHistory: function (filters) {
        var query = ['history=1'];
        ['device_id','type','source','start','end','before'].forEach(function (name) {
          if (filters[name]) query.push(name + '=' + encodeURIComponent(filters[name]));
        });
        return read(ENDPOINTS.eventList + '?' + query.join('&'));
      },
      loadSettings: function () { return read(ENDPOINTS.settings); },
      loadDeviceArchive: function (id) {
        return read(PREFIX + '/devices/' + encodeURIComponent(id) + '/archive', {timeoutMs:15000});
      },
      replayDeviceArchive: function (id, index) {
        return read(PREFIX + '/devices/' + encodeURIComponent(id) + '/archive-play?index=' + encodeURIComponent(index), {timeoutMs:20000});
      },
      loadRecordings: function (filters) {
        var query = [];
        filters = filters || {};
        if (filters.deviceId) query.push('device_id=' + encodeURIComponent(filters.deviceId));
        if (filters.from) query.push('from=' + encodeURIComponent(filters.from));
        if (filters.to) query.push('to=' + encodeURIComponent(filters.to));
        return read(ENDPOINTS.recordings + (query.length ? '?' + query.join('&') : ''));
      },
      // 存储统计需遍历录像目录（可能在 NAS 上），放宽到 15 秒
      loadStorage: function () { return read(ENDPOINTS.recordStorage, { timeoutMs: 15000 }); },
      loadRecordPolicies: function () { return read(ENDPOINTS.recordPolicies, { timeoutMs: 15000 }); },
      loadSafetyStatus: function () { return read(ENDPOINTS.safetyStatus); },
      loadEventRules: function () { return read(ENDPOINTS.eventRules); },
      loadAlgorithms: function () { return read(ENDPOINTS.algorithms); },
      loadLocalModels: function () { return read(PREFIX + '/local-models'); },
      importLocalModel: importLocalModel,
      enrollFace: enrollFace,
      loadGbStatus: function () { return read(ENDPOINTS.gbStatus); },
      loadGbDevices: function () { return read(ENDPOINTS.gbDevices); },
      loadDiagnostics: function () { return read(ENDPOINTS.diagnostics); },
      clearDiagnostics: function () { return write('DELETE', ENDPOINTS.diagnostics); },

      /* 小米账号登录：直接用 request 以保留 401 携带的验证码/二次验证信息。
       * 成功 resolve；需要验证时 reject 的 err.status=401 且 err.detail 含 captcha/verify_phone 等。 */
      xiaomiLogin: function (payload, signal) {
        // skipAuthChallenge：401 表示"需要验证码/二次验证"，不是本平台会话失效
        return request('POST', ENDPOINTS.xiaomiLogin, payload, { skipAuthChallenge: true, signal:signal, timeoutMs:25000 }).then(function (data) {
          return { ok: true, data: data };
        }).catch(function (err) {
          var detail = err && err.detail ? err.detail : null;
          return { ok: false, status: err.status || 0, needCaptcha: err.status === 401, detail: detail, error: err.message };
        });
      },
      issueHA: function (body) { return write('POST', PREFIX + '/embed/tokens', body); },
      revokeHA: function (id) { return write('DELETE', PREFIX + '/embed/tokens/' + encodeURIComponent(id)); },
      listHA: function () { return read(PREFIX + '/embed/tokens'); },
      gbConfig: function () { return read(PREFIX + '/gb28181/config'); },
      saveGB: function (data) { return write(data ? 'PUT' : 'DELETE', PREFIX + '/gb28181/config', data); },
      discoverONVIF: function (target) { var path = PREFIX + '/onvif/discover'; if (target) path += '?target=' + encodeURIComponent(target); return write('POST', path, {}, null, {timeoutMs: 7000}); },
      xiaomiDevices: function (region, signal) {
        var q = region ? ('?region=' + encodeURIComponent(region)) : '';
        return read(ENDPOINTS.xiaomiDevices + q, {signal:signal, timeoutMs:25000});
      },

      /* 设备 CRUD */
      createDevice: function (config) { return write('POST', ENDPOINTS.devices, config, null, {timeoutMs: 25000}); },
      updateDevice: function (id, config) { return write('PUT', ENDPOINTS.device(id), config, null, {timeoutMs: 25000}); },
      deleteDevice: function (id) { return write('DELETE', ENDPOINTS.device(id)); },

      /* 仅在用户显式执行需要该执行器的动作时按需开启对应闸门（cold start 全关，不在启动时自动开）。
       * keys 省略时开启 ptz+audio；安全停锁存时后端拒绝，不重试。 */
      enableActuatorGates: function (keys) {
        var list = Array.isArray(keys) && keys.length ? keys : ['ptz', 'audio'];
        return Promise.all(list.map(function (key) {
          return write('POST', ENDPOINTS.safety, { key: key, enabled: true });
        })).then(function (results) {
          return { ok: results.every(function (r) { return r.ok; }) };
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
      talk: function (id, on, mode, source) {
        var start = on === true || on === 'start' || on === 'on';
        return write('POST', ENDPOINTS.talk, { device_id: id, on: start, mode: mode || undefined, source: source || 'web_ui_manual' }, null, {timeoutMs: 12000});
      },
      speech: function (text, voice, signal) {
        if (!getToken()) return Promise.reject(apiError('请先登录真实设备平台', 401));
        return request('POST', PREFIX + '/broadcast/speech', {text: text, voice: voice}, {audio: true, timeoutMs: 16000, signal: signal});
      },

      /* 广播媒体库：列表只读本地索引，10 秒足够；写操作统一走 write 助手，失败不抛异常。 */
      mediaLibrary: function () { return read(ENDPOINTS.broadcastMedia, { timeoutMs: 10000 }); },
      uploadMedia: uploadMedia,
      renameMedia: function (id, name) { return write('PATCH', ENDPOINTS.broadcastMediaItem(id), { name: name }); },
      deleteMedia: function (id) { return write('DELETE', ENDPOINTS.broadcastMediaItem(id)); },
      mediaBlob: broadcastMediaBlob,

      /* 广播任务记录：即时和定时均由服务端执行，前端只查询或取消。 */
      broadcastTasks: function () { return read(ENDPOINTS.broadcastTasks, { timeoutMs: 10000 }); },
      createBroadcastTask: function (payload, signal) {
        return write('POST', ENDPOINTS.broadcastTasks, payload, null, { timeoutMs: 15000, signal: signal });
      },
      updateBroadcastTask: function (id, patch, signal) {
        return write('PATCH', ENDPOINTS.broadcastTask(id), patch, null, { timeoutMs: 15000, signal: signal });
      },
      deleteBroadcastTask: function (id) { return write('DELETE', ENDPOINTS.broadcastTask(id)); },

      sendAudio: async function (id, frame, signal) {
        var token = getToken();
        if (!token) throw apiError('请先登录', 401);
        var response = await fetch(apiURL(ENDPOINTS.talkById(id) + '/audio'), {
          mode: 'same-origin', redirect: 'error', cache: 'no-store',
          method: 'POST', credentials: 'same-origin', signal: signal, body: frame,
          headers: {'Content-Type': 'audio/PCMA', Authorization: 'Bearer ' + token}
        });
        if (response.status === 401 && token === getToken()) global.CH.auth.handleUnauthorized();
        if (!response.ok) throw new Error('对讲音频传输已中断');
      },
      saveSettings: saveSettings,
      saveAlgorithm: saveAlgorithm,
      saveEventRules: function (rules) {
        // 保存规则不应覆盖其他登录会话刚修改的自动化开关。
        return write('POST', ENDPOINTS.eventRules, { rules: toBoolRules(rules) });
      },
      startRecording: function (id, options) { options = options || {}; return write('POST', ENDPOINTS.record(id), { audio: !!options.audio, profile: options.profile || '' }, null, { timeoutMs: 20000 }); },
      stopRecording: function (id) { return write('DELETE', ENDPOINTS.record(id), undefined, null, { timeoutMs: 12000 }); },
      saveRecordPlan: function (id, plan) {
        return write('PUT', ENDPOINTS.recordPlan(id), {
          schedule: plan
        });
      },
      saveRecordPolicy: function (id, policy) {
        return write('PUT', ENDPOINTS.recordPolicy(id), {
          enabled: policy.enabled === undefined ? undefined : !!policy.enabled,
          profile: policy.profile,
          audio: policy.audio,
          event_recording: policy.eventRecording,
          record_reminders: policy.recordReminders,
          event_window_enabled: policy.eventWindowEnabled,
          event_pre_seconds: policy.eventPreSeconds,
          event_post_seconds: policy.eventPostSeconds,
          segment_minutes: policy.segmentMinutes,
          schedule: policy.schedule,
          retention_days: Number(policy.retentionDays) || 0,
          max_bytes: (Number(policy.quotaMB) || 0) * 1024 * 1024
        });
      },
      deleteRecording: function (id) {
        return write('DELETE', ENDPOINTS.recordingsDelete(id));
      }
    };
  }

  global.CH = global.CH || {};
  purgeLegacyDemo();
  global.CH.api = api();
})(window);
