/**
 * camera-hub-card.js — Home Assistant Lovelace 自定义卡片
 *
 * 安全边界（SEC）：
 * - 本卡片只通过 hass.callService / hass.states / hass.connection 与 HA 交互；
 * - 绝不读取、保存、拼接或发送 embed token。令牌只存在于 HA 集成的 config entry，
 *   由集成 Python 侧注入后端请求 header，前端无从接触；
 * - 云台 / 对讲都是按压式，前端不发起任何持续动作，也不做自动重试。
 */
const CH_DOMAIN = 'camera_hub';
const CH_RECORDINGS_EVENT = 'camera_hub_recordings_updated';
const CH_DEFAULT_FEATURES = ['live', 'ptz', 'talk', 'record', 'algo', 'alarm'];
const CH_PTZ = [
  ['↑', 'up'], ['↓', 'down'], ['←', 'left'],
  ['→', 'right'], ['＋', 'zoom_in'], ['－', 'zoom_out']
];

class CameraHubCard extends HTMLElement {
  constructor() {
    super();
    this._hass = null;
    this._config = null;
    this._features = [];
    this._content = null;
    this._talking = false;
    this._unsubEvents = null;
    this._recordings = [];
    this._playing = null;
  }

  set hass(hass) {
    this._hass = hass;
    if (!this._content) this._build();
    this._ensureSubscribed();
    this._update();
  }

  setConfig(config) {
    if (!config || !config.device_id) {
      throw new Error('camera-hub-card 必须配置 device_id');
    }
    this._config = config;
    this._features = Array.isArray(config.features) ? config.features : CH_DEFAULT_FEATURES;
    this._content = null;
    this._build();
    if (this._hass) this._update();
  }

  getCardSize() {
    return 6;
  }

  static getStubConfig() {
    return { device_id: 'cam-01', name: '摄像头', features: CH_DEFAULT_FEATURES.slice() };
  }

  connectedCallback() {
    this._ensureSubscribed();
  }

  disconnectedCallback() {
    this._stopTalk();
    if (this._unsubEvents) {
      try { this._unsubEvents(); } catch (err) { /* 忽略取消订阅异常 */ }
      this._unsubEvents = null;
    }
  }

  _ensureSubscribed() {
    if (this._unsubEvents || !this._hass || !this._hass.connection) return;
    this._hass.connection
      .subscribeEvents((event) => this._onRecordings(event), CH_RECORDINGS_EVENT)
      .then((unsub) => { this._unsubEvents = unsub; })
      .catch(() => { /* 订阅失败不影响其他功能 */ });
  }

  _onRecordings(event) {
    const data = event && event.data;
    if (!data || String(data.device_id) !== String(this._config.device_id)) return;
    this._recordings = Array.isArray(data.recordings) ? data.recordings : [];
    this._playing = data.playing || null;
    this._renderRecordings();
  }

  _has(feature) {
    return this._features.indexOf(feature) !== -1;
  }

  _build() {
    const root = document.createElement('ha-card');
    const show = (feature) => (this._has(feature) ? '' : ' hidden');
    const ptzButtons = CH_PTZ.map((entry) => {
      return '<button class="ch-ptz-btn" data-direction="' + entry[1] +
        '" title="' + entry[1] + '">' + entry[0] + '</button>';
    }).join('');

    root.innerHTML = [
      '<style>',
      '.ch-root{padding:12px 16px 16px;font-family:inherit}',
      '.ch-head{display:flex;align-items:center;justify-content:space-between;margin-bottom:8px}',
      '.ch-title{font-size:1.05em;font-weight:600;color:var(--primary-text-color)}',
      '.ch-status{font-size:0.85em;color:var(--secondary-text-color)}',
      '.ch-live img{width:100%;border-radius:8px;display:block;background:#000;aspect-ratio:16/9;object-fit:cover}',
      '.ch-section{margin-top:12px}',
      '.ch-label{font-size:0.8em;color:var(--secondary-text-color);margin-bottom:6px;letter-spacing:.04em}',
      '.ch-ptz{display:grid;grid-template-columns:repeat(3,1fr);gap:6px;max-width:220px;margin:0 auto}',
      '.ch-ptz-btn{padding:10px;font-size:1.1em;border-radius:8px;border:1px solid var(--divider-color);background:var(--secondary-background-color);color:var(--primary-text-color);cursor:pointer;touch-action:manipulation}',
      '.ch-ptz-btn:active{background:var(--primary-color);color:var(--text-primary-color,#fff)}',
      '.ch-talk-btn{width:100%;padding:12px;border-radius:8px;border:1px solid var(--divider-color);background:var(--secondary-background-color);color:var(--primary-text-color);cursor:pointer;touch-action:none;font-weight:600}',
      '.ch-talk-btn.active{background:var(--primary-color);color:var(--text-primary-color,#fff)}',
      '.ch-row{display:flex;gap:8px;align-items:center;flex-wrap:wrap}',
      '.ch-pill{padding:4px 10px;border-radius:999px;background:var(--secondary-background-color);color:var(--primary-text-color);font-size:0.85em}',
      '.ch-alert{color:var(--error-color,#f44336);font-weight:600}',
      '.ch-rec{display:flex;flex-direction:column;gap:4px;max-height:160px;overflow:auto}',
      '.ch-rec-item{padding:8px;border:1px solid var(--divider-color);border-radius:6px;cursor:pointer;font-size:0.9em}',
      '.ch-rec-item:hover{background:var(--secondary-background-color)}',
      '.ch-video{width:100%;margin-top:8px;border-radius:6px}',
      '.ch-play-msg{margin-top:8px;padding:8px;border-radius:6px;background:var(--secondary-background-color);color:var(--secondary-text-color);font-size:0.85em}',
      '</style>',
      '<div class="ch-root">',
      '<div class="ch-head"><span class="ch-title" data-role="title"></span><span class="ch-status" data-role="status"></span></div>',
      '<div class="ch-live" data-role="live"' + show('live') + '><img data-role="live-img" alt="Camera Hub 实时画面"/></div>',
      '<div class="ch-section" data-role="ptz"' + show('ptz') + '><div class="ch-label">云台（按压）</div><div class="ch-ptz">' + ptzButtons + '</div></div>',
      '<div class="ch-section" data-role="talk"' + show('talk') + '><div class="ch-label">对讲</div><button class="ch-talk-btn" data-action="talk">按住说话，松开结束</button></div>',
      '<div class="ch-section" data-role="record"' + show('record') + '><div class="ch-label">录像</div><div class="ch-row"><button class="ch-ptz-btn" data-action="refresh-recordings" style="max-width:140px">刷新录像</button></div><div class="ch-rec" data-role="rec-list"></div><video class="ch-video" data-role="rec-video" controls hidden></video><div class="ch-play-msg" data-role="play-msg" hidden></div></div>',
      '<div class="ch-section" data-role="algo"' + show('algo') + '><div class="ch-label">算法事件</div><div class="ch-row"><span class="ch-pill" data-role="algo-type">—</span><span class="ch-pill" data-role="algo-time"></span></div></div>',
      '<div class="ch-section" data-role="alarm"' + show('alarm') + '><div class="ch-label">告警</div><div class="ch-row"><span class="ch-alert" data-role="alarm-count"></span></div></div>',
      '</div>'
    ].join('');

    while (this.firstChild) this.removeChild(this.firstChild);
    this.appendChild(root);
    this._content = root;
    this._bindEvents();
    if (this._recordings.length) this._renderRecordings();
  }

  _bindEvents() {
    const ptzWrap = this._content.querySelector('[data-role="ptz"]');
    if (ptzWrap) {
      ptzWrap.querySelectorAll('button[data-direction]').forEach((btn) => {
        btn.addEventListener('pointerdown', (ev) => {
          ev.preventDefault();
          this._pressPtz(btn.getAttribute('data-direction'));
        });
      });
    }
    const talkBtn = this._content.querySelector('[data-action="talk"]');
    if (talkBtn) {
      talkBtn.addEventListener('pointerdown', (ev) => {
        ev.preventDefault();
        this._startTalk();
      });
      ['pointerup', 'pointercancel', 'pointerleave'].forEach((type) => {
        talkBtn.addEventListener(type, () => this._stopTalk());
      });
    }
    const refresh = this._content.querySelector('[data-action="refresh-recordings"]');
    if (refresh) refresh.addEventListener('click', () => this._refreshRecordings());
  }

  _pressPtz(direction) {
    if (!this._hass || !this._config) return;
    const duration = Math.min(2000, Math.max(50, Number(this._config.duration_ms) || 300));
    this._hass.callService(CH_DOMAIN, 'ptz', {
      device_id: this._config.device_id,
      direction: direction,
      duration_ms: duration
    }).catch(() => { /* 错误由 HA 侧记录，卡片不暴露后端内部信息 */ });
  }

  _startTalk() {
    if (this._talking || !this._hass || !this._config) return;
    this._talking = true;
    const btn = this._content && this._content.querySelector('[data-action="talk"]');
    if (btn) btn.classList.add('active');
    this._hass.callService(CH_DOMAIN, 'talk', {
      device_id: this._config.device_id, on: true
    }).catch(() => {});
  }

  _stopTalk() {
    if (!this._talking || !this._hass || !this._config) return;
    this._talking = false;
    const btn = this._content && this._content.querySelector('[data-action="talk"]');
    if (btn) btn.classList.remove('active');
    this._hass.callService(CH_DOMAIN, 'talk', {
      device_id: this._config.device_id, on: false
    }).catch(() => {});
  }

  _refreshRecordings() {
    if (!this._hass || !this._config) return;
    this._hass.callService(CH_DOMAIN, 'play_recordings', {
      device_id: this._config.device_id
    }).catch(() => {});
  }

  _renderRecordings() {
    const list = this._content && this._content.querySelector('[data-role="rec-list"]');
    if (!list) return;
    list.innerHTML = '';
    // 后端录像字段为 {device_id, name, size, modified_at}，无 id/url/title/filename
    const sizeText = (bytes) => {
      const n = Number(bytes);
      if (!isFinite(n) || n <= 0) return '';
      if (n < 1024) return n + ' B';
      if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
      return (n / 1024 / 1024).toFixed(1) + ' MB';
    };
    this._recordings.forEach((rec, idx) => {
      const item = document.createElement('div');
      item.className = 'ch-rec-item';
      const label = rec.name || rec.title || rec.filename || rec.id || ('录像 ' + (idx + 1));
      const when = rec.modified_at || rec.timestamp || rec.time || '';
      const size = sizeText(rec.size);
      item.textContent = String(label) + (size ? ' · ' + size : '') + (when ? ' · ' + when : '');
      item.addEventListener('click', () => {
        // 由 HA 后端用 embed token 换取可播放 url 并广播；卡片不接触令牌。
        this._hass.callService(CH_DOMAIN, 'play_recordings', {
          device_id: this._config.device_id,
          recording_id: String(rec.name || rec.id || label)
        }).catch(() => {});
        this._showPlayMsg('正在准备回放…');
      });
      list.appendChild(item);
    });
    if (this._playing) {
      const url = this._playing.url || this._playing.playback_url || this._playing.path;
      if (url) this._playRecording(url);
      else this._showPlayMsg('回放暂不可用（后端未就绪或未授权）');
    }
  }

  _showPlayMsg(text) {
    const msg = this._content && this._content.querySelector('[data-role="play-msg"]');
    const video = this._content && this._content.querySelector('[data-role="rec-video"]');
    if (!msg) return;
    if (video) video.hidden = true;
    msg.textContent = String(text);
    msg.hidden = false;
  }

  _playRecording(url) {
    const video = this._content && this._content.querySelector('[data-role="rec-video"]');
    const msg = this._content && this._content.querySelector('[data-role="play-msg"]');
    if (!video) return;
    if (msg) msg.hidden = true;
    video.hidden = false;
    if (video.getAttribute('src') !== url) video.setAttribute('src', url);
    const play = video.play();
    if (play && typeof play.catch === 'function') play.catch(() => { /* 浏览器可能阻止自动播放 */ });
  }

  _findCameraEntity() {
    if (!this._hass || !this._config) return null;
    const target = String(this._config.device_id);
    const states = this._hass.states || {};
    for (const id of Object.keys(states)) {
      if (id.indexOf('camera.') !== 0) continue;
      const state = states[id];
      if (state.attributes && String(state.attributes.device_id) === target) {
        return { entity_id: id, attributes: state.attributes };
      }
    }
    return null;
  }

  _findHubSensor(kind) {
    if (!this._hass) return null;
    const states = this._hass.states || {};
    for (const id of Object.keys(states)) {
      if (id.indexOf('sensor.') !== 0) continue;
      const state = states[id];
      if (state.attributes && state.attributes.camera_hub_kind === kind) return state;
    }
    return null;
  }

  _setText(selector, text) {
    const el = this._content && this._content.querySelector(selector);
    if (el && el.textContent !== String(text)) el.textContent = String(text);
  }

  _update() {
    if (!this._hass || !this._content || !this._config) return;
    this._setText('[data-role="title"]', this._config.name || this._config.device_id);

    const camera = this._findCameraEntity();
    const attrs = camera ? camera.attributes : {};
    const online = camera ? attrs.online !== false : false;
    this._setText('[data-role="status"]', online ? '● 在线' : '○ 离线');

    const img = this._content.querySelector('[data-role="live-img"]');
    if (img && camera) {
      // access_token 是 HA 摄像头实体的临时令牌（非 embed token），用于 /api/camera_proxy 标准代理
      const token = attrs.access_token || '';
      const src = '/api/camera_proxy/' + camera.entity_id +
        (token ? '?token=' + encodeURIComponent(token) : '');
      if (img.getAttribute('src') !== src) img.setAttribute('src', src);
    }

    const last = this._findHubSensor('last_event');
    const lastAttrs = last ? (last.attributes || {}) : {};
    const detail = lastAttrs.last_event || {};
    const alive = last && last.state && last.state !== 'unknown' && last.state !== 'unavailable';
    this._setText('[data-role="algo-type"]', alive ? last.state : (detail.type || '—'));
    this._setText('[data-role="algo-time"]', detail.timestamp || '');
    const count = Number(lastAttrs.event_count || 0);
    this._setText('[data-role="alarm-count"]', count > 0 ? (count + ' 条待关注事件') : '');
  }
}

if (!customElements.get('camera-hub-card')) {
  customElements.define('camera-hub-card', CameraHubCard);
}
