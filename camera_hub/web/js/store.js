/* 本地状态 + 演示数据（全部为占位值，不含真实设备/地址/凭据） */
(function (global) {
  'use strict';

  var EVENT_TYPES = [
    { key: 'gb28181_alarm', label: '国标告警', icon: 'bell', level: 'alert', desc: '国标设备上报告警' },
    { key: 'motion', label: '移动侦测', icon: 'motion', level: 'normal', desc: '画面出现移动变化' },
    { key: 'human', label: '人形识别', icon: 'human', level: 'alert', desc: '识别到人形轮廓' },
    { key: 'sound', label: '声音检测', icon: 'sound', level: 'normal', desc: '检测到异常音量' },
    { key: 'area_intrusion', label: '区域入侵', icon: 'intrusion', level: 'alert', desc: '进入自定义警戒区域' },
    { key: 'baby_cry', label: '婴儿哭声', icon: 'baby', level: 'alert', desc: '疑似哭声提醒' },
    { key: 'line_cross', label: '越线侦测', icon: 'line', level: 'normal', desc: '跨越自定义警戒线' },
    { key: 'loiter', label: '逗留侦测', icon: 'loiter', level: 'normal', desc: '区域内停留超时' }
  ];

  var CAP_LABELS = {
    PTZ: '云台', Audio: '声音', Talk: '对讲', Record: '录像', Events: '事件'
  };
  var PROTOCOL_LABELS = {
    gb28181: 'GB28181', rtsp: 'RTSP', onvif: 'ONVIF', xiaomi: '小米', xm: 'XM / iCSee'
  };

  function mockDevices() {
    return [
      {
        ID: 'device-YOUR_DOORBELL', Name: '入户门铃', Protocol: 'rtsp', Enabled: true, Online: true,
        StreamURL: 'rtsp://<camera-host>/<main-stream>', SubStreamURL: 'rtsp://<camera-host>/<sub-stream>',
        Capabilities: { PTZ: false, Audio: true, Talk: true, Record: true, Events: true }
      },
      {
        ID: 'device-YOUR_YARD', Name: '院内云台', Protocol: 'onvif', Enabled: true, Online: true,
        StreamURL: 'onvif://<camera-host>/<profile-main>', SubStreamURL: 'onvif://<camera-host>/<profile-sub>',
        Capabilities: { PTZ: true, Audio: true, Talk: true, Record: true, Events: true }
      },
      {
        ID: 'device-YOUR_LIVING', Name: '客厅摄像头', Protocol: 'xiaomi', Enabled: true, Online: true,
        StreamURL: '<local-stream-main>', SubStreamURL: '<local-stream-sub>',
        Capabilities: { PTZ: false, Audio: true, Talk: false, Record: true, Events: true }
      },
      {
        ID: 'device-YOUR_GATE', Name: '门口道路', Protocol: 'gb28181', Enabled: true, Online: false,
        StreamURL: 'gb28181://<platform-id>/<channel-id>', SubStreamURL: 'gb28181://<platform-id>/<channel-id-sub>',
        Capabilities: { PTZ: true, Audio: true, Talk: false, Record: true, Events: true }
      }
    ].map(function (d) {
      d.AudioEnabled = false; // 演示默认关闭声音
      return d;
    });
  }

  function mockEvents() {
    var now = Date.now();
    var rows = [
      ['human', 'device-YOUR_DOORBELL', 3, '画面中出现人形，请人工查看确认'],
      ['baby_cry', 'device-YOUR_LIVING', 12, '疑似哭声提醒，请人工查看确认'],
      ['motion', 'device-YOUR_YARD', 26, '画面出现移动变化，请人工查看确认'],
      ['area_intrusion', 'device-YOUR_YARD', 58, '警戒区域有变化，请人工查看确认'],
      ['sound', 'device-YOUR_DOORBELL', 94, '检测到异常音量，请人工查看确认'],
      ['baby_cry', 'device-YOUR_LIVING', 180, '疑似哭声提醒，请人工查看确认'],
      ['line_cross', 'device-YOUR_YARD', 240, '警戒线有变化，请人工查看确认'],
      ['motion', 'device-YOUR_LIVING', 330, '画面出现移动变化，请人工查看确认']
    ];
    return rows.map(function (r, i) {
      return {
        ID: 'event-placeholder-' + (i + 1),
        DeviceID: r[1],
        Type: r[0],
        Timestamp: new Date(now - r[2] * 60000).toISOString(),
        Data: { summary: r[3] }
      };
    });
  }

  function mockRecordings() {
    var now = Date.now();
    return [
      { ID: 'rec-placeholder-0001', DeviceID: 'device-YOUR_DOORBELL', Start: new Date(now - 3600000).toISOString(), End: new Date(now - 3500000).toISOString(), SizeMB: 86, Source: '事件录像' },
      { ID: 'rec-placeholder-0002', DeviceID: 'device-YOUR_YARD', Start: new Date(now - 7200000).toISOString(), End: new Date(now - 7000000).toISOString(), SizeMB: 142, Source: '计划录像' },
      { ID: 'rec-placeholder-0003', DeviceID: 'device-YOUR_LIVING', Start: new Date(now - 86400000).toISOString(), End: new Date(now - 86200000).toISOString(), SizeMB: 64, Source: '事件录像' },
      { ID: 'rec-placeholder-0004', DeviceID: 'device-YOUR_DOORBELL', Start: new Date(now - 172800000).toISOString(), End: new Date(now - 172780000).toISOString(), SizeMB: 91, Source: '计划录像' }
    ];
  }

  function defaultRules() {
    var rules = {};
    EVENT_TYPES.forEach(function (t) { rules[t.key] = { enabled: true, notify: t.key !== 'motion' }; });
    return rules;
  }

  const limitsKey = 'camera-hub.ptt.v1';
  function talkLimits(v) {
    const {talkTimeoutSec, talkMaxDay, talkMaxNight, nightStart, nightEnd} = v;
    if (!Number.isInteger(talkTimeoutSec) || talkTimeoutSec < 0 || talkTimeoutSec > 3600 ||
        !Number.isInteger(talkMaxDay) || talkMaxDay < 10 || talkMaxDay > 80 ||
        !Number.isInteger(talkMaxNight) || talkMaxNight < 5 || talkMaxNight > Math.min(60, talkMaxDay) ||
        ![nightStart, nightEnd].every(t => /^([01]\d|2[0-3]):[0-5]\d$/.test(t))) throw Error('invalid');
    return {talkTimeoutSec, talkMaxDay, talkMaxNight, nightStart, nightEnd};
  }
  function saveTalkLimits(values) {
    const patch = talkLimits(values);
    global.localStorage.setItem(limitsKey, JSON.stringify(patch));
    updateSettings(patch);
  }
  function defaultSettings() {
    var prefs = {};
    try { prefs = talkLimits(JSON.parse(global.localStorage.getItem(limitsKey))); } catch (_) {}
    return {
      apiBase: '',
      // RES-02：冷启动默认安全态
      ptzEnabled: false,
      talkEnabled: false,
      recordEnabled: false,
      algorithmEnabled: false,
      automationEnabled: false,
      safetyStopped: false,
      // 执行器限值
      ptzMaxDurationMs: 800,
      ptzCooldownMs: 1000,
      talkVolume: 35,
      talkMaxDay: 70,
      talkMaxNight: 40,
      audioEnabled: false,
      talkTimeoutSec: 0,
      audioRecord: false,
      // 通知与婴儿监测
      notifyCooldownMin: 5,
      nightDND: true,
      nightStart: '22:00',
      nightEnd: '07:00',
      ...prefs,
      storageQuotaGB: 256,
      retentionDays: 14,
      // 算法配置：动作恒为 notify，绝不驱动执行器
      algorithmModel: 'local-motion',
      algorithmConfidence: 0.7,
      algorithmAction: 'notify',
      // 录像存储路径：默认本地路径，部署层挂载 NAS 后可在设置页修改
      recordingPath: '/data/recordings'
    };
  }

  var listeners = {};
  var state = {
    devices: mockDevices(),
    events: mockEvents(),
    recordings: mockRecordings(),
    // 存储路径默认为本地路径：部署层把局域网 NAS 挂载为本地路径后可在设置页修改
    storage: {
      path: '/data/recordings',
      usedGB: 126.4,
      quotaGB: 256,
      retainedDays: 14,
      audioRecorded: false
    },
    // 每台设备独立录像策略：保留天数 / 容量上限（MB）/ 启用状态 / 当前占用（MB）
    recordPolicies: [
      { deviceId: 'device-YOUR_DOORBELL', enabled: true, retentionDays: 14, quotaMB: 51200, usedMB: 42300 },
      { deviceId: 'device-YOUR_YARD', enabled: true, retentionDays: 30, quotaMB: 102400, usedMB: 56800 },
      { deviceId: 'device-YOUR_LIVING', enabled: false, retentionDays: 7, quotaMB: 51200, usedMB: 18900 },
      { deviceId: 'device-YOUR_GATE', enabled: false, retentionDays: 14, quotaMB: 25600, usedMB: 8800 }
    ],
    recordPlans: [
      { deviceId: 'device-YOUR_DOORBELL', days: [1, 2, 3, 4, 5, 6, 0], start: '00:00', end: '24:00', enabled: true },
      { deviceId: 'device-YOUR_YARD', days: [1, 2, 3, 4, 5], start: '18:00', end: '08:00', enabled: true },
      { deviceId: 'device-YOUR_LIVING', days: [1, 2, 3, 4, 5, 6, 0], start: '08:00', end: '20:00', enabled: false },
      { deviceId: 'device-YOUR_GATE', days: [1, 2, 3, 4, 5, 6, 0], start: '00:00', end: '24:00', enabled: false }
    ],
    settings: defaultSettings(),
    // GB28181 平台端状态：由后端 /api/v1/gb28181/status 填充，默认未启用
    gb28181: { enabled: false, devices: [] },
    eventRules: defaultRules(),
    selectedDeviceId: 'device-YOUR_DOORBELL',
    streamProfile: 'main',
    demoMode: true,
    backendError: null,
    talkActiveDeviceId: null,
    lastAction: '尚未执行控制操作'
  };

  function subscribe(topic, fn) {
    (listeners[topic] = listeners[topic] || []).push(fn);
    return function () {
      listeners[topic] = (listeners[topic] || []).filter(function (f) { return f !== fn; });
    };
  }

  function emit(topic) {
    (listeners[topic] || []).forEach(function (fn) {
      try { fn(state); } catch (err) { console.error('[store listener]', topic, err); }
    });
  }

  function set(patch, topic) {
    Object.keys(patch).forEach(function (k) { state[k] = patch[k]; });
    emit(topic || 'change');
  }

  function updateSettings(patch) {
    var next = Object.assign({}, state.settings, patch);
    set({ settings: next }, 'settings');
  }

  function selectedDevice() {
    return state.devices.find(function (d) { return d.ID === state.selectedDeviceId; }) || state.devices[0] || null;
  }

  function isNight() {
    var now = new Date();
    var mins = now.getHours() * 60 + now.getMinutes();
    function toMin(s) {
      var p = String(s || '').split(':');
      return (parseInt(p[0], 10) || 0) * 60 + (parseInt(p[1], 10) || 0);
    }
    var a = toMin(state.settings.nightStart);
    var b = toMin(state.settings.nightEnd);
    return a > b ? (mins >= a || mins < b) : (mins >= a && mins < b);
  }

  function effectiveMaxVolume() {
    var s = state.settings;
    return isNight() ? Math.min(s.talkMaxNight, s.talkMaxDay) : s.talkMaxDay;
  }

  function eventType(key) {
    return EVENT_TYPES.find(function (t) { return t.key === key; }) || null;
  }

  global.CH = global.CH || {};
  global.CH.store = {
    state: state,
    EVENT_TYPES: EVENT_TYPES,
    CAP_LABELS: CAP_LABELS,
    PROTOCOL_LABELS: PROTOCOL_LABELS,
    defaultSettings: defaultSettings, saveTalkLimits: saveTalkLimits,
    subscribe: subscribe,
    emit: emit,
    set: set,
    updateSettings: updateSettings,
    selectedDevice: selectedDevice,
    isNight: isNight,
    effectiveMaxVolume: effectiveMaxVolume,
    eventType: eventType
  };
})(window);
