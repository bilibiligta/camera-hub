/* 本地状态（初始为空，全部由后端真实会话数据填充） */
(function (global) {
  'use strict';

  var EVENT_TYPES = [
    { key: 'gb28181_alarm', label: '国标告警', icon: 'bell', level: 'alert', desc: '国标设备上报告警' },
    { key: 'motion', label: '移动侦测', icon: 'motion', level: 'normal', desc: '画面出现移动变化' },
    { key: 'human', label: '人形识别', icon: 'human', level: 'alert', desc: '识别到人形轮廓' },
    { key: 'sound', label: '声音检测', icon: 'sound', level: 'normal', desc: '检测到异常音量' },
    { key: 'area_intrusion', label: '区域入侵', icon: 'intrusion', level: 'alert', desc: '进入自定义警戒区域' },
    { key: 'video_tamper', label: '视频遮挡', icon: 'camera', level: 'alert', desc: '设备报告镜头或画面可能被遮挡' },
    { key: 'face_recognized', label: '人脸识别', icon: 'bell', level: 'normal', desc: '与本地登记样本相似' },
    { key: 'baby_face_covered', label: '婴儿面部遮挡', icon: 'baby', level: 'alert', desc: '疑似婴儿面部遮挡，请人工确认' },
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

  function defaultRules() {
    var rules = {};
    EVENT_TYPES.forEach(function (t) { rules[t.key] = { enabled: true, notify: t.key !== 'motion' }; });
    return rules;
  }

  const limitsKey = 'camera-hub.ptt.v1';
  function talkLimits(v) {
    const {talkTimeoutSec, talkVolume = 35} = v;
    if (!Number.isInteger(talkTimeoutSec) || talkTimeoutSec < 0 || talkTimeoutSec > 3600 ||
        !Number.isInteger(talkVolume) || talkVolume < 0) throw Error('invalid');
    return {talkTimeoutSec, talkVolume};
  }
  function saveTalkLimits(values) {
    const patch = talkLimits(Object.assign({}, state.settings, values));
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
      talkEnabled: true,
      recordEnabled: false,
      algorithmEnabled: false,
      automationEnabled: false,
      safetyStopped: false,
      // 执行器限值
      ptzMaxDurationMs: 800,
      ptzCooldownMs: 1000,
      talkVolume: 35,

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
    // 初始为空：必须由持令牌的真实会话填充，未登录不得出现任何设备/事件/录像
    devices: [],
    events: [],
    recordings: [],
    // 存储路径默认为本地路径：部署层把局域网 NAS 挂载为本地路径后可在设置页修改
    storage: {
      path: '/data/recordings',
      usedGB: 0,
      quotaGB: 256,
      retainedDays: 14,
      audioRecorded: false
    },
    // 每台设备独立录像策略与时段：由后端按真实设备下发，初始为空
    recordPolicies: [],
    recordPlans: [],
    settings: defaultSettings(),
    // GB28181 平台端状态：由后端 /api/v1/gb28181/status 填充，默认未启用
    gb28181: { enabled: false, devices: [] },
    eventRules: defaultRules(),
    selectedDeviceId: null,
    streamProfile: 'main',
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

    eventType: eventType
  };
})(window);
