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

const CH_LAYOUTS = [1, 2, 4, 8];

function cardDevices(config) {
  const ids = Array.isArray(config.device_ids) && config.device_ids.length
    ? config.device_ids : [config.device_id];
  return [...new Set(ids.map(id => String(id ?? '').trim()).filter(Boolean))];
}

function cardLayout(config, ids) {
  return config.layout == null ? CH_LAYOUTS.find(n => n >= ids.length) : Number(config.layout);
}

function mediaSession() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2, '0')).join('');
}

class CameraHubCard extends HTMLElement {
  constructor() {
    super();
    this._features = [];
    this._recordings = [];
    this._tiles = new Map();
    this._onBlur = () => { this._stopPtz(); this._stopTalk(); };
    this._onVisibility = () => this._update();
    this._pageHide = () => { this._pageHidden = true; this._update(); };
    this._pageShow = () => { this._pageHidden = false; this._update(); };
  }

  set hass(hass) {
    if (this._hass?.connection !== hass?.connection) {
      this._unsubscribe();
      if (this._hass) this._releaseMedia();
    }
    this._hass = hass;
    this._update();
  }

  setConfig(config) {
    const ids = cardDevices(config || {});
    if (!ids.length) throw new Error('请配置 device_id 或 device_ids');
    const layout = cardLayout(config, ids);
    if (!CH_LAYOUTS.includes(layout) || ids.length > layout) {
      throw new Error('请选择可容纳全部摄像头的布局（1、2、4 或 8 路）');
    }
    this._unsubscribe();
    this._releaseMedia();
    this._tiles.clear();
    this._ids = ids;
    this._layout = layout;
    // 仅在卡片的工作副本中保存当前操作目标。原始配置和画面顺序保持不变。
    this._config = {...config, device_id:null};
    this._features = Array.isArray(config.features) ? config.features : CH_DEFAULT_FEATURES;
    this._build();
    this._update();
  }

  getCardSize() {
    return this._layout >= 4 ? 9 : 6;
  }

  static getConfigElement() {
    return document.createElement('camera-hub-card-editor');
  }

  static getStubConfig() {
    return { device_id: 'cam-01', name: '摄像头', features: CH_DEFAULT_FEATURES.slice() };
  }

  static get observedAttributes() { return ['hidden']; }

  attributeChangedCallback() { this._update(); }

  connectedCallback() {
    this._outside = this._pageHidden = false;
    window.addEventListener('blur', this._onBlur);
    window.addEventListener('pagehide', this._pageHide);
    window.addEventListener('pageshow', this._pageShow);
    document.addEventListener('visibilitychange', this._onVisibility);
    if (typeof IntersectionObserver === 'function') {
      const observer = this._observer = new IntersectionObserver(entries => {
        if (this._observer !== observer || !entries.length) return;
        this._outside = !entries[entries.length - 1].isIntersecting;
        this._update();
      });
      observer.observe(this);
    }
    this._update();
  }

  disconnectedCallback() {
    this._observer?.disconnect();
    this._observer = null;
    window.removeEventListener('blur', this._onBlur);
    window.removeEventListener('pagehide', this._pageHide);
    window.removeEventListener('pageshow', this._pageShow);
    document.removeEventListener('visibilitychange', this._onVisibility);
    this._releaseMedia();
    this._unsubscribe();
  }

  _visible() {
    return this.isConnected && !this.hidden && !document.hidden && !this._outside && !this._pageHidden;
  }

  _unsubscribe() {
    const sub = this._subscription;
    this._subscription = null;
    sub?.stop?.();
  }

  _ensureSubscribed() {
    if (!this._has('record') || this._subscription || !this._hass.connection?.subscribeEvents) return;
    const sub = this._subscription = {};
    this._hass.connection.subscribeEvents(event => {
      if (this._subscription === sub) this._onRecordings(event);
    }, CH_RECORDINGS_EVENT).then(stop => {
      if (this._subscription === sub) sub.stop = stop;
      else stop();
    }).catch(() => {
      if (this._subscription === sub) this._subscription = null;
    });
  }

  _onRecordings(event) {
    const data = event?.data;
    if (!this._canControl('record') || String(data?.device_id) !== this._config.device_id) return;
    this._recordings = Array.isArray(data.recordings)
      ? data.recordings.filter(rec => rec && (!rec.device_id || String(rec.device_id) === this._config.device_id)) : [];
    this._renderRecordings();
  }

  _canControl(feature) {
    return this._visible() && this._hass && this._config?.device_id && this._has(feature) &&
      this._granted(this._findCameraEntity(this._config.device_id), feature);
  }

  _granted(camera, feature) {
    if (this._hass.user?.is_admin === false && !['algo','alarm'].includes(feature)) return false;
    if (!camera) return !this._cameras;
    const grants = camera.attributes?.granted_features;
    // Older integrations did not expose the granted feature list.
    return grants === undefined || (Array.isArray(grants) && grants.includes(feature));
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
      '.ch-head{display:flex;align-items:center;flex-wrap:wrap;gap:4px 10px;margin-bottom:8px}',
      '.ch-title{flex:1 1 auto;min-width:0;overflow-wrap:anywhere;font-size:1.05em;font-weight:600;color:var(--primary-text-color)}',
      '.ch-status{font-size:0.85em;color:var(--secondary-text-color)}',
      '.ch-integration{margin-inline-start:auto;display:inline-flex;align-items:center;min-height:36px;padding-inline:4px;white-space:nowrap;color:var(--primary-color);font-size:0.9em;font-weight:500;text-decoration:none;border-radius:6px}',
      '.ch-integration:hover,.ch-integration:focus-visible{text-decoration:underline;text-underline-offset:3px}',
      '.ch-live video{width:100%;border-radius:8px;display:block;background:#000;aspect-ratio:16/9;object-fit:cover}',
      '.ch-root [hidden]{display:none!important}',
      '.ch-grid{display:grid;grid-template-columns:repeat(var(--cols),minmax(0,1fr));gap:6px;container-type:inline-size}',
      '.ch-grid:not(.ch-eight)>.ch-tile:last-child:nth-child(odd){grid-column:1/-1;width:100%}',
      '.ch-tile{position:relative;display:grid;place-items:center;padding:0;min-width:0;overflow:hidden;aspect-ratio:16/9;background:#18212c;color:#fff;border:2px solid transparent;border-radius:9px;cursor:pointer;font:inherit}',
      '.ch-tile[aria-pressed=true]{border-color:var(--primary-color,#03a9f4)}',
      '.ch-tile img,.ch-tile canvas,.ch-tile .ch-player,.ch-tile video{position:absolute;inset:0;width:100%;height:100%;object-fit:contain}',
      '.ch-tile .player-status,.ch-tile .ch-placeholder{position:absolute;inset:0;display:grid;place-items:center;padding:4px 4px 24px;font-size:.8em;overflow:auto;background:#18212c}',
      '.ch-tile .player-status.is-live{display:none}',
      '.ch-caption{position:absolute;bottom:0;left:0;right:0;padding:4px 6px;text-align:left;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;background:#0009;font-size:.83em}',
      '.ch-tile:fullscreen{width:100%;height:100%;border:none}',
      '.ch-toolbar{margin:8px 0}.ch-toolbar>*{font:inherit;color:inherit;border:1px solid var(--divider-color);padding:6px 9px;border-radius:8px;background:var(--secondary-background-color);cursor:pointer}',
      '.ch-toolbar [aria-pressed=true]{background:var(--primary-color);color:var(--text-primary-color,#fff)}',
      '.ch-toolbar :disabled{cursor:default;opacity:.65}',
      '.ch-stats{font-variant-numeric:tabular-nums;font-size:.88em}',
      '.ch-root{container-type:inline-size}',
      '@container (max-width:560px){.ch-grid.ch-eight{--cols:2!important}}',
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
      '<div class="ch-head"><span class="ch-title" data-role="title"></span><span class="ch-status" data-role="status"></span>',
      '<a class="ch-integration" data-role="integration" href="/config/integrations/integration/camera_hub" aria-label="管理集成 Camera Hub" hidden>管理集成</a></div>',
      '<div class="ch-grid' + (this._ids.length > 4 ? ' ch-eight' : '') + '" data-role="grid" style="--cols:' + (this._ids.length > 4 ? 4 : Math.min(2,this._ids.length)) + '"></div>',
      '<div class="ch-row ch-toolbar"><button data-action="multi" aria-pressed="false" title="开启后逐个点选画面，保留已打开的静音预览">多路同看</button><button data-action="stop-all">全部停止</button></div>',
      '<div data-role="hint" class="ch-label"></div>',
      '<div data-role="controls" hidden>',
      '<strong data-role="selected"></strong>',
      '<div class="ch-row ch-toolbar" data-role="live"' + show('live') + '>',
      '<button data-action="sound">开启声音</button><button data-action="stats">查看统计</button>',
      '<select data-action="profile" aria-label="切换码流"><option value="main">主码流</option><option value="sub">子码流</option></select>',
      '<button data-action="fullscreen">全屏</button></div>',
      '<div data-role="stats" class="ch-stats"></div><div role="status" data-role="media-error"></div>',
      '<div class="ch-section" data-role="ptz"' + show('ptz') + '><div class="ch-label">云台（按压）</div><div class="ch-ptz">' + ptzButtons + '</div></div>',
      '<div class="ch-section" data-role="talk"' + show('talk') + '><div class="ch-label">对讲</div><button class="ch-talk-btn" data-action="talk">按住说话，松开结束</button></div>',
      '<div class="ch-section" data-role="record"' + show('record') + '><div class="ch-label">录像</div><div class="ch-row"><button class="ch-ptz-btn" data-action="refresh-recordings" style="max-width:140px">刷新录像</button><button data-control="record_control" hidden></button></div><div class="ch-rec" data-role="rec-list"></div><div class="ch-live" data-role="replay"></div><button data-action="close-replay" hidden>结束回放</button><div class="ch-play-msg" data-role="play-msg" hidden></div></div>',
      '<div class="ch-section" data-role="algo"' + show('algo') + '><div class="ch-label">算法事件</div><button data-control="analysis_control" hidden></button><div class="ch-row"><span class="ch-pill" data-role="algo-type">—</span><span class="ch-pill" data-role="algo-time"></span></div></div>',
      '<div class="ch-section" data-role="alarm"' + show('alarm') + '><div class="ch-label">告警</div><div class="ch-row"><span class="ch-alert" data-role="alarm-count"></span></div></div>',
      '</div></div>'
    ].join('');

    while (this.firstChild) this.removeChild(this.firstChild);
    this.appendChild(root);
    this._content = root;
    const grid = root.querySelector('[data-role="grid"]');
    for (const id of this._ids) {
      const button = document.createElement('button');
      button.className = 'ch-tile';
      button.type = 'button';
      button.setAttribute('data-action','select');
      button.setAttribute('aria-pressed','false');
      const placeholder = document.createElement('span');
      placeholder.className = 'ch-placeholder';
      button.appendChild(placeholder);
      let image, still;
      if (this._has('live')) {
        image = document.createElement('img');
        image.alt = '';
        image.loading = 'lazy';
        image.referrerPolicy = 'no-referrer';
        image.hidden = true;
        image.onerror = () => { image.hidden = true; };
        still = document.createElement('canvas');
        still.hidden = true;
        button.append(image, still);
      }
      const playerBox = document.createElement('span');
      playerBox.className = 'ch-player';
      const caption = document.createElement('span');
      caption.className = 'ch-caption';
      caption.setAttribute('data-role','caption');
      button.append(playerBox, caption);
      grid.appendChild(button);
      this._tiles.set(id, {button, image, still, placeholder, playerBox, caption, profile:'main'});
      button.onclick = () => {
        if (root === this._content && this._visible() && this._hass) this._select(id);
      };
    }
    this._bindEvents();
  }

  _action(name) {
    return this._content.querySelector('[data-action="' + name + '"]');
  }

  _bindEvents() {
    const multi = this._action('multi');
    multi.hidden = this._ids.length < 2 || !this._has('live');
    multi.onclick = () => {
      if (multi.hidden) return;
      this._multi = !this._multi;
      if (!this._multi) {
        for (const [id, tile] of this._tiles) if (id !== this._config.device_id) this._closeTile(tile);
      }
      this._update();
    };
    this._action('stop-all').onclick = () => { this._releaseMedia(); this._update(); };
    this._action('sound').onclick = () => {
      if (!this._canControl('live') || !this._livePlayer) return;
      this._sound = this._livePlayer.setAudioEnabled?.(!this._sound);
      this._action('sound').textContent = this._sound ? '关闭声音' : '开启声音';
    };
    this._action('stats').onclick = async () => {
      const player = this._livePlayer;
      if (!player?.mediaInfo) return;
      const info = await player.mediaInfo().catch(() => '');
      if (player === this._livePlayer) this._setText('[data-role="stats"]', info || '暂无统计，请在出图后重试');
    };
    this._action('fullscreen').onclick = async () => {
      const tile = this._tiles.get(this._config.device_id);
      if (!tile || !this._livePlayer) return;
      try {
        if (tile.button.requestFullscreen) await tile.button.requestFullscreen();
        else tile.playerBox.querySelector('video').webkitEnterFullscreen();
      } catch {
        if (tile === this._tiles.get(this._config.device_id)) this._setText('[data-role="media-error"]','当前浏览器无法全屏');
      }
    };
    const profile = this._action('profile');
    profile.onchange = () => {
      const tile = this._tiles.get(this._config.device_id);
      if (!tile || !this._livePlayer || profile.disabled || !['main','sub'].includes(profile.value) || profile.value === tile.profile) return;
      this._stopTalk();
      this._closeTile(tile);
      tile.profile = profile.value;
      this._connectMedia();
      this._update();
    };
    const ptzWrap = this._content.querySelector('[data-role="ptz"]');
    if (ptzWrap) {
      ptzWrap.querySelectorAll('button[data-direction]').forEach((btn) => {
        btn.addEventListener('pointerdown', (ev) => {
          ev.preventDefault();
          if (ev.button !== 0 || ev.isPrimary === false) return;
          btn.setPointerCapture?.(ev.pointerId);
          this._pressPtz(btn.getAttribute('data-direction'), ev.pointerId);
        });
        ['pointerup','pointercancel','lostpointercapture','pointerleave'].forEach(type=>{
          btn.addEventListener(type,ev=>this._stopPtz(ev.pointerId));
        });
      });
    }
    const talkBtn = this._content.querySelector('[data-action="talk"]');
    if (talkBtn) {
      talkBtn.addEventListener('pointerdown', (ev) => {
        ev.preventDefault();
        if (ev.button !== 0 || !ev.isPrimary) return;
        talkBtn.setPointerCapture?.(ev.pointerId);
        this._startTalk();
      });
      ['pointerup', 'pointercancel', 'pointerleave', 'lostpointercapture'].forEach((type) => {
        talkBtn.addEventListener(type, () => this._stopTalk());
      });
    }
    const refresh = this._content.querySelector('[data-action="refresh-recordings"]');
    if (refresh) refresh.addEventListener('click', () => this._refreshRecordings());
  }

  _stopPtz(pointerId) {
    const active = this._ptzAction;
    if (!active || (pointerId !== undefined && active.pointerId !== pointerId)) return;
    this._ptzAction = null;
    clearTimeout(active.timer);
    active.hass.callService(CH_DOMAIN, 'ptz', {
      device_id: active.device, direction: 'stop', duration_ms: 50
    }).catch(() => {});
  }

  _pressPtz(direction, pointerId) {
    if (!this._canControl('ptz') || this._content.querySelector('[data-role="ptz"]').hidden) return;
    this._stopPtz();
    const duration = Math.min(2000, Math.max(50, Number(this._config.duration_ms) || 300));
    const active = this._ptzAction = {hass:this._hass, device:this._config.device_id, pointerId};
    active.timer = setTimeout(() => {
      if (this._ptzAction === active) this._ptzAction = null;
    }, duration);
    this._hass.callService(CH_DOMAIN, 'ptz', {
      device_id: this._config.device_id,
      direction: direction,
      duration_ms: duration
    }).catch(() => { /* 错误由 HA 侧记录，卡片不暴露后端内部信息 */ });
  }

  _closeTile(tile) {
    if (!tile?.media) return;
    // 原生设备可能没有可用的 HA 单帧图。只在关闭已有预览时保存一帧，不额外取流。
    const video = tile.playerBox.querySelector('video');
    if (this._visible() && tile.still && video?.readyState >= 2 && video.videoWidth && video.videoHeight) {
      const ratio = Math.min(1, 400 / video.videoWidth, 300 / video.videoHeight);
      const still = tile.still;
      still.width = Math.max(1, Math.round(video.videoWidth * ratio));
      still.height = Math.max(1, Math.round(video.videoHeight * ratio));
      try {
        still.getContext('2d').drawImage(video,0,0,still.width,still.height);
        still.hidden = false;
      } catch { still.hidden = true; }
    }
    if (document.fullscreenElement === tile.button) document.exitFullscreen?.().catch(() => {});
    tile.media.WebRTCPlayer.dispose();
    tile.playerBox.replaceChildren();
    tile.media = tile.player = null;
    tile.phase = '';
    tile.profile = 'main';
  }

  _closeReplay() {
    this._replay?.dispose();
    this._replay = null;
    if (!this._content || !this._tiles.size) return;
    this._content.querySelector('[data-role="replay"]').replaceChildren();
    this._action('close-replay').hidden = true;
  }

  _clearSelection() {
    this._stopPtz();
    this._stopTalk();
    this._closeReplay();
    this._livePlayer?.setAudioEnabled?.(false);
    this._media = this._livePlayer = null;
    this._recordings = [];
    if (this._config) this._config.device_id = null;
    if (!this._tiles.size) return;
    this._sound = false;
    this._action('sound').textContent = '开启声音';
    this._content.querySelector('[data-role="controls"]').hidden = true;
    this._setText('[data-role="stats"]','');
    this._setText('[data-role="media-error"]','');
    this._renderRecordings();
  }

  _releaseMedia() {
    this._clearSelection();
    for (const tile of this._tiles.values()) {
      this._closeTile(tile);
      tile.button.setAttribute('aria-pressed','false');
    }
    this._multi = false;
  }

  _select(id) {
    const previous = this._config.device_id;
    this._clearSelection();
    if (previous && (!this._multi || previous === id)) this._closeTile(this._tiles.get(previous));
    if (previous !== id) {
      this._config.device_id = id;
      this._connectMedia();
    }
    this._update();
  }

  _connectMedia() {
    const device = this._config?.device_id;
    if (!device || !this._visible() || !this._hass || !this._content) return;
    const tile = this._tiles.get(device);
    if (tile?.media) {
      this._media = tile.media;
      this._livePlayer = tile.player;
      return;
    }
    const camera = this._findCameraEntity(device);
    if (this._hass.user?.is_admin === false || (tile && !this._available(camera))) return;
    if (!this._canControl('live') && !this._canControl('talk')) return;
    const session = mediaSession();
    // 松手后迟到的启动确认仍需用原连接和原会话停止。
    const hass = this._hass;
    const call = (action, payload = '', extra) => hass.callWS({
      type: 'camera_hub/media', device_id: device, action, session, payload, ...extra
    });
    const media = this._media = createCardMedia({
      ui: { toast: msg => {
        if (this._media === media) this._setText('[data-role="media-error"]', msg);
      } },
      api: {
        // 旧集成的命令 schema 拒绝额外字段。默认码流继续沿用原始 offer。
        webrtcSignal: (_, offer, channel, profile) => call('offer', offer, profile === 'sub' ? {profile} : {}),
        talk: async (_, action) => {
          try { await call(action); return {ok:true}; }
          catch (err) { return {ok:false, status:err.code ? 403 : 0, error:'对讲请求失败，请检查设备和授权'}; }
        },
        sendAudio: (_, packet) => call('audio', btoa(String.fromCharCode(...packet)))
      }
    });
    if (!tile) return;
    tile.media = media;
    if (!this._canControl('live')) return;
    this._sound = false;
    this._action('sound').textContent = '开启声音';
    this._setText('[data-role="stats"]','');
    this._livePlayer = tile.player = media.WebRTCPlayer.attach({
      container:tile.playerBox, deviceId:device, profile:tile.profile,
      autoRecover:true,
      onStatus:phase => {
        if (tile.media !== media || phase === 'closed' || phase === tile.phase) return;
        tile.phase = phase;
        if (tile.player) this._updateStatus();
      }
    });
  }

  _startTalk() {
    if (this._talking || !this._media || !this._canControl('talk') || this._content.querySelector('[data-role="talk"]')?.hidden) return;
    const btn = this._content.querySelector('[data-action="talk"]');
    const fail = message => {
      if (this._talking !== handle) return;
      this._stopTalk();
      this._setText('[data-role="media-error"]', message);
    };
    this._setText('[data-role="media-error"]', '');
    this._livePlayer?.cancelTalkCheck?.();
    const handle = this._media.Talk.open(this._config.device_id, this._config.talk_volume ?? 50, fail);
    this._talking = handle;
    btn.classList.add('active');
    const timeout = Number(this._config.talk_timeout ?? 0);
    if (Number.isInteger(timeout) && timeout > 0 && timeout <= 3600) {
      this._talkTimer = setTimeout(() => this._stopTalk(), timeout * 1000);
    }
    handle.start().catch(err => fail(err.message));
  }

  _stopTalk() {
    clearTimeout(this._talkTimer);
    if (this._talking) {
      this._talking.close();
      this._livePlayer?.checkAfterTalk?.();
    }
    this._talking = false;
    this._content?.querySelector('[data-action="talk"]')?.classList.remove('active');
  }

  _refreshRecordings() {
    if (!this._canControl('record')) return;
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
        if (this._recordings[idx] !== rec) return;
        this._playRecording(String(rec.name || rec.id || label));
      });
      list.appendChild(item);
    });
  }

  _playRecording(recording) {
    if (!this._canControl('record') || this._hass.user?.is_admin === false) return;
    const device = this._config.device_id;
    const tile = this._tiles.get(device);
    this._stopTalk();
    this._closeReplay();
    this._closeTile(tile);
    this._media = this._livePlayer = null;
    this._setText('[data-role="stats"]','');
    const container = this._content.querySelector('[data-role="replay"]');
    const close = this._action('close-replay');
    const session = mediaSession();
    const media = createCardMedia({api:{
      webrtcSignal: (_, payload) => this._hass.callWS({
        type:'camera_hub/media', action:'offer', device_id:device, payload, session, recording
      })
    }});
    this._replay = media.WebRTCPlayer.attach({container, deviceId:device});
    const video = container.querySelector('video');
    if (video) video.controls = true;
    close.hidden = false;
    close.onclick = () => {
      if (!this._replay || this._config.device_id !== device) return;
      this._clearSelection();
      this._update();
    };
    this._update();
  }

  _updateSwitches() {
    for (const button of this._content.querySelectorAll('[data-control]')) {
      const kind = button.dataset.control;
      const entity = Object.values(this._hass.states || {}).find(s =>
        s.entity_id?.startsWith('switch.') && s.attributes.camera_hub_kind === kind &&
        s.attributes.device_id === this._config.device_id);
      const feature = kind === 'record_control' ? 'record' : 'algo';
      button.hidden = !this._canControl(feature) || !this._granted(this._findCameraEntity(this._config.device_id), kind) ||
        !entity || !['on','off'].includes(entity.state);
      if (button.hidden) { button.onclick = null; continue; }
      const on = entity.state === 'on';
      button.textContent = (on ? '停止' : '开启') + (kind === 'record_control' ? '录像' : '平台分析');
      button.onclick = () => {
        if (!this._canControl(feature) || !this._granted(this._findCameraEntity(this._config.device_id), kind) ||
            entity.attributes.device_id !== this._config.device_id) return;
        this._hass.callService('switch', on ? 'turn_off' : 'turn_on', {entity_id:entity.entity_id})
          .catch(() => {
            if (entity.attributes.device_id === this._config.device_id) this._setText('[data-role="media-error"]','操作失败，请检查总开关与授权');
          });
      };
    }
  }

  _findCameraEntity(device) {
    return this._cameras?.get(device);
  }

  _findHubSensor(kind) {
    if (!this._hass) return null;
    const states = this._hass.states || {};
    for (const id of Object.keys(states)) {
      if (id.indexOf('sensor.') !== 0) continue;
      const state = states[id];
      if (state.attributes?.camera_hub_kind === kind &&
          String(state.attributes.device_id) === String(this._config.device_id)) return state;
    }
    return null;
  }

  _setText(selector, text) {
    const el = this._content && this._content.querySelector(selector);
    if (el && el.textContent !== String(text)) el.textContent = String(text);
  }

  _available(camera) {
    return camera && camera.state !== 'unavailable' && camera.attributes.online !== false &&
      camera.attributes.enabled !== false;
  }

  _updateStatus() {
    let live = 0, opening = 0, active = 0;
    for (const [id,tile] of this._tiles) {
      const selected = id === this._config.device_id;
      const phase = tile.phase;
      if (phase === 'live') live++;
      if (phase === 'connecting') opening++;
      if (tile.player) active++;
      const status = !tile.available ? '不可用' : phase === 'live' ? '实时' : phase === 'error' ? '连接失败'
        : phase === 'connecting' ? '连接中' : selected && this._replay ? '回放中' : '';
      const caption = (selected ? '✓ ' : '') + tile.name + (status ? ' · ' + status : '');
      if (tile.caption.textContent !== caption) tile.caption.textContent = caption;
    }
    this._action('stop-all').hidden = !active || !this._multi;
    this._setText('[data-role="status"]',live ? live + ' 路实时' : opening ? '连接中' : this._replay ? '录像回放' : '');
  }

  _updateTile(id, tile, camera) {
    const available = !!this._available(camera);
    const selected = id === this._config.device_id;
    const live = this._granted(camera, 'live');
    if ((tile.media && (!available || (tile.player ? !live : !this._granted(camera,'talk')))) ||
        (selected && this._replay && (!available || !this._granted(camera,'record')))) {
      if (selected) this._clearSelection();
      this._closeTile(tile);
    }
    const attrs = camera?.attributes || {};
    tile.name = attrs.friendly_name || id;
    tile.button.setAttribute('aria-pressed', String(id === this._config.device_id));
    tile.available = available;
    if (!live && tile.image) {
      if (tile.pictureEntity) tile.image.removeAttribute('src');
      tile.pictureEntity = null;
      tile.image.hidden = true;
      if (!tile.still.hidden) tile.still.width = 0;
      tile.still.hidden = true;
    }
    tile.placeholder.textContent = !available ? '设备不可用' : tile.image ? '暂无静态图' : '点击选择';

    // 只加载 HA 为该实体提供的单帧图片。避免因状态刷新、临时签名轮换或图片失败反复抓图。
    if (!live || !tile.image || !available || tile.player || !tile.still.hidden || tile.pictureEntity === camera.entity_id) return;
    const picture = attrs.entity_picture;
    if (typeof picture !== 'string' || picture.split('?')[0] !== '/api/camera_proxy/' + camera.entity_id) return;
    tile.pictureEntity = camera.entity_id;
    tile.image.hidden = false;
    tile.image.src = picture;
  }

  _update() {
    if (!this._content || !this._config) return;
    const integration = this._content.querySelector('[data-role="integration"]');
    const hideIntegration = this._hass?.user?.is_admin !== true;
    if (integration.hidden !== hideIntegration) integration.hidden = hideIntegration;
    if (!this._visible() || !this._hass) {
      this._releaseMedia();
      this._unsubscribe();
      return;
    }
    // HA 的状态集可能很大。每次更新只为当前布局中的摄像头建一次索引。
    this._cameras = new Map();
    const states = this._hass.states || {};
    for (const id of Object.keys(states)) {
      if (!id.startsWith('camera.')) continue;
      const state = states[id];
      const device = String(state.attributes?.device_id);
      if (this._tiles.has(device)) this._cameras.set(device, {entity_id:id, state:state.state, attributes:state.attributes});
    }
    for (const [id,tile] of this._tiles) {
      this._updateTile(id, tile, this._findCameraEntity(id));
    }
    const cameras = [...this._cameras.values()];
    if (cameras.some(camera => this._granted(camera,'record'))) this._ensureSubscribed();
    else this._unsubscribe();
    const liveCount = this._has('live') ? cameras.filter(camera => this._granted(camera,'live')).length : 0;
    this._action('multi').hidden = liveCount < 2;
    if (!liveCount) this._multi = false;
    this._action('multi').setAttribute('aria-pressed',String(!!this._multi));
    this._updateStatus();
    this._setText('[data-role="title"]',this._config.name || (this._ids.length === 1 ? this._tiles.get(this._ids[0]).name : '摄像头'));
    const target = this._tiles.get(this._config.device_id);
    this._setText('[data-role="hint"]', this._multi && liveCount > 1 ? '点选画面加入同看，声音和控制跟随选中画面。再点一次关闭该路。'
      : target ? '再点选中画面可取消选择' : liveCount ? '点击画面开始预览并显示控制区' : '点击选择设备');
    this._content.querySelector('[data-role="controls"]').hidden = !target;
    if (!target) return;
    const camera = this._findCameraEntity(this._config.device_id);
    const attrs = camera?.attributes || {};
    const supports = key => !Array.isArray(attrs.capabilities) || attrs.capabilities.includes(key);
    this._setText('[data-role="selected"]',target.name);
    if (this._hass.user?.is_admin === false && ['live','talk','record'].some(f => this._has(f))) {
      this._setText('[data-role="media-error"]','当前集成仅允许管理员使用实时音视频和回放');
    }
    if ((!supports('talk') || !this._canControl('talk')) && this._talking) this._stopTalk();
    if (!supports('ptz') || !this._available(camera) || !this._canControl('ptz')) this._stopPtz();
    if (!supports('audio') && this._sound) {
      this._livePlayer?.setAudioEnabled?.(false);
      this._sound = false;
      this._action('sound').textContent = '开启声音';
    }
    this._updateSwitches();
    for (const feature of ['record','algo','alarm']) {
      this._content.querySelector('[data-role="'+feature+'"]').hidden = !this._canControl(feature);
    }
    if (!this._canControl('record') && this._recordings.length) {
      this._recordings = [];
      this._renderRecordings();
    }
    this._content.querySelector('[data-role="ptz"]').hidden = !this._canControl('ptz') || !this._available(camera) || !supports('ptz');
    this._content.querySelector('[data-role="talk"]').hidden = !this._canControl('talk') || !this._media || !supports('talk');
    this._content.querySelector('[data-role="live"]').hidden = !this._livePlayer;
    this._action('sound').disabled = !supports('audio');
    const profile = this._action('profile');
    profile.value = target.profile;
    profile.disabled = !Array.isArray(attrs.stream_profiles) || !attrs.stream_profiles.includes('sub');
    profile.title = profile.disabled ? '当前集成或设备未提供子码流切换' : '切换码流';

    const last = this._findHubSensor('device_last_event');
    const lastAttrs = last && last.state !== 'unavailable' ? (last.attributes || {}) : {};
    const detail = lastAttrs.last_event || {};
    const alive = last && last.state && last.state !== 'unknown' && last.state !== 'unavailable';
    this._setText('[data-role="algo-type"]', this._canControl('algo') ? (alive ? last.state : (detail.type || '—')) : '');
    this._setText('[data-role="algo-time"]', this._canControl('algo') ? (detail.timestamp || '') : '');
    const count = Number(lastAttrs.event_count || 0);
    this._setText('[data-role="alarm-count"]', this._canControl('alarm') && count > 0 ? (count + ' 条近期事件') : '');
  }
}

class CameraHubCardEditor extends HTMLElement {
  setConfig(config) {
    this._config = {...config};
    this._render();
  }
  set hass(value) {
    this._hass = value;
    const devices = Object.entries(value.states || {}).filter(([id, state]) =>
      id.startsWith('camera.') && state.attributes?.device_id && state.attributes?.protocol &&
      Array.isArray(state.attributes.capabilities)).map(([, state]) =>
        [String(state.attributes.device_id), state.attributes.friendly_name || state.attributes.device_id]);
    const key = JSON.stringify(devices);
    if (key === this._key) return;
    this._key = key;
    this._devices = devices;
    this._render();
  }
  _change(key, value) {
    this._config = {...this._config, [key]:value};
    this.dispatchEvent(new CustomEvent('config-changed', {detail:{config:this._config}, bubbles:true, composed:true}));
  }
  _render() {
    if (!this._config) return;
    const cfg = this._config;
    this.replaceChildren();
    const field = (label, control) => {
      const row = document.createElement('label');
      row.style.cssText = 'display:flex;align-items:center;justify-content:space-between;gap:12px;margin:12px 0';
      row.append(label, control);
      this.append(row);
    };
    const devices = this._devices || [];
    const ids = cardDevices(cfg);
    const layout = cardLayout(cfg, ids);
    const save = (list, size) => {
      const next = {...this._config, device_id:list[0], layout:size};
      if (size === 1) delete next.device_ids;
      else next.device_ids = list;
      this._config = next;
      this._render();
      this.dispatchEvent(new CustomEvent('config-changed',{detail:{config:next},bubbles:true,composed:true}));
    };
    for (let i = 0; i < layout; i++) {
      const selector = document.createElement('select');
      selector.setAttribute?.('data-field','device-' + (i+1));
      selector.append(new Option('选择已接入的摄像头',''));
      for (const [id,name] of devices) {
        if (!ids.includes(id) || id === ids[i]) selector.append(new Option(name,id));
      }
      if (ids[i] && !devices.some(([id]) => id === ids[i])) selector.append(new Option(ids[i],ids[i]));
      selector.value = ids[i] || '';
      selector.onchange = () => {
        const list = ids.slice();
        list[i] = selector.value;
        const selected = list.filter(Boolean);
        if (selected.length) save(selected,layout);
        else selector.value = ids[i] || '';
      };
      field(layout === 1 ? '摄像头' : '摄像头 ' + (i+1),selector);
    }
    const sizes = document.createElement('select');
    sizes.setAttribute?.('data-field','layout');
    for (const size of CH_LAYOUTS) sizes.append(new Option(size + ' 路',String(size)));
    sizes.value = String(layout);
    sizes.onchange = () => save(ids.slice(0,Number(sizes.value)),Number(sizes.value));
    field('画面布局',sizes);
    for (const [key,label,def,max] of [['name','显示名称',''],['talk_volume','对讲音量 (%)',50],['talk_timeout','对讲秒数 (0 不限)',0,3600]]) {
      const input = document.createElement('input');
      const numeric = typeof def === 'number';
      input.type = numeric ? 'number' : 'text';
      if (numeric) { input.min = 0; if (max !== undefined) input.max = max; input.required = true; }
      input.value = cfg[key] ?? def;
      input.onchange = () => { if (input.reportValidity()) this._change(key,numeric ? Number(input.value) : input.value); };
      field(label,input);
    }
    const labels = ['实时画面','云台','语音对讲','录像','算法','告警'];
    CH_DEFAULT_FEATURES.forEach((feature,i) => {
      const box = document.createElement('input');
      box.type = 'checkbox';
      box.checked = (cfg.features || CH_DEFAULT_FEATURES).includes(feature);
      box.onchange = () => {
        const current = new Set(this._config.features || CH_DEFAULT_FEATURES);
        if (box.checked) current.add(feature); else current.delete(feature);
        this._change('features',Array.from(current));
      };
      field(labels[i],box);
    });
  }
}
if (!customElements.get('camera-hub-card-editor')) customElements.define('camera-hub-card-editor',CameraHubCardEditor);
window.customCards = window.customCards || [];
if (!window.customCards.some(card => card.type === 'camera-hub-card')) {
  window.customCards.push({type:'camera-hub-card',name:'Camera Hub',description:'选择摄像头和需要的控制项',preview:false});
}

if (!customElements.get('camera-hub-card')) {
  customElements.define('camera-hub-card', CameraHubCard);
}

// Generated by deploy/sync-card.cjs
function createCardMedia(CH) {
const window = {CH, RTCPeerConnection: globalThis.RTCPeerConnection, MediaStream: globalThis.MediaStream, isSecureContext: globalThis.isSecureContext, AudioWorkletNode: globalThis.AudioWorkletNode, AudioContext: globalThis.AudioContext};
/* WebRTC 播放器：浏览器原生 RTCPeerConnection + camera-hub SDP 信令代理。
 *
 * 后端按协议选择原生媒体服务或小米中继。ICE 候选收集完成后一次交换 SDP。
 *
 * 安全：播放器默认静音（muted + playsinline），不自动外放声音；
 * 只做视频接入，不驱动任何执行器；切换设备/离开页面时务必 dispose() 释放资源。
 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  // 单例：当前播放器实例；新开一台设备前先销毁旧的，避免多路连接叠加占用 J3455。
  var current = null;
  // 预览静音状态属于本地播放器偏好，不代表打开或关闭摄像头的麦克风。
  var audioEnabledByDevice = Object.create(null);

  function el(tag, cls, text) {
    var node = document.createElement(tag);
    if (cls) node.className = cls;
    if (text !== undefined) node.textContent = text;
    return node;
  }

  // 仅用于信令请求，浏览器创建 offer 或处理 SDP 失败不属于网络错误。
  function temporarySignalError(err) {
    if (!err) return false;
    var code = Number(err.status || 0);
    if (code) {
      // 代理会把中继拒绝的 HTTP 4xx 包装为 502，重新提交同一请求无效。
      return code >= 500 && code < 600 &&
        !/(?:go2rtc WebRTC 信令返回状态码\s*4\d\d\b|unauthorized|invalid username or password|disabled by safety policy)/i.test(err.message);
    }
    // fetch 的网络错误是 TypeError。api.js 把自己的超时转换为 status 0，
    // 但无效 URL 也使用 0，不能把所有无状态码的错误都当成超时。
    return err.name === 'TypeError' || err.name === 'NetworkError' || err.name === 'TimeoutError' ||
      err.message === 'WebRTC 信令超时';
  }

  /* 创建并挂载播放器。
   * opts:
   *   container   - 承载播放器的 DOM 节点（会清空其 innerHTML）
   *   deviceId    - 设备 ID
   *   onStatus    - (state, detail) 回调，state: connecting|live|error|closed
   * 返回播放器对象 { dispose() }。 */
  function attach(opts) {
    disposeCurrent(); // 先释放上一路

    var container = opts.container;
    var deviceId = opts.deviceId;
    var onStatus = opts.onStatus || function () {};
    if (!container || !deviceId) {
      onStatus('error', '播放器参数不完整');
      return { dispose: function () {} };
    }

    if (typeof global.RTCPeerConnection !== 'function') {
      container.innerHTML = '';
      container.appendChild(el('div', 'player-error',
        '当前浏览器不支持 WebRTC，无法播放实时画面。请使用较新的 Chrome / Edge / Firefox。'));
      onStatus('error', '浏览器不支持 WebRTC');
      return { dispose: function () {} };
    }

    container.innerHTML = '';
    var video = el('video', 'player-video');
    video.autoplay = true;
    var audioEnabled = Object.prototype.hasOwnProperty.call(audioEnabledByDevice, deviceId)
      ? audioEnabledByDevice[deviceId] : false;
    video.muted = !audioEnabled; // 默认静音：用户主动开启后才在本机播放声音
    video.playsInline = true;
    video.setAttribute('playsinline', '');
    video.controls = false;
    container.appendChild(video);

    var statusEl = el('div', 'player-status', '正在建立实时画面连接…');
    container.appendChild(statusEl);

    var pc = null;
    var disposed = false;
    var token = CH.api.getToken && CH.api.getToken();
    var signalController = null;
    var retryTimer = null;
    var retries = 0;
    var stableSince = null;
    var deferredRetry = false;
    var ratio = 0;
    var everPlayed = false;
    var playBlocked = false;
    var negotiated = false;
    var interrupted = false;
    var iceTimer = null;
    var frameTimer = null;
    var frameCallback = null;
    var watchGeneration = 0;
    var videoTrack = null;
    var frameSeen = false;
    var lastFrameAt = 0;
    var lastState = '', lastDetail = '';
    var useFrameCallback = typeof video.requestVideoFrameCallback === 'function';

    function cancelRetry() {
      clearTimeout(retryTimer);
      retryTimer = null;
    }

    function stillSelected() {
      if (disposed || current !== player || video.isConnected === false || container.isConnected === false) return false;
      if (CH.api.getToken && (!token || token !== CH.api.getToken())) return false;
      var state = CH.store && CH.store.state;
      if (!state) return true;
      if (opts.gbChannel) return !state.gb28181 || state.gb28181.enabled;
      if (opts.archiveIndex || opts.recordingId) return true;
      if (state.selectedDeviceId && state.selectedDeviceId !== deviceId) return false;
      if (opts.profile && state.streamProfile && opts.profile !== state.streamProfile) return false;
      return state.devices.some(function (d) { return d.ID === deviceId && d.Enabled; });
    }

    // 实时会话断流后逐步退避，持续播放 30 秒才恢复重试额度。
    function scheduleRetry() {
      if (playBlocked || !stillSelected()) return false;
      if (opts.autoRecover ? retries >= 5 : retries || everPlayed) return false;
      if (retryTimer !== null) return true;
      stableSince = null;
      if (document.hidden) return deferredRetry = !!opts.autoRecover;
      retryTimer = setTimeout(function () {
        retryTimer = null;
        if (disposed || playBlocked) return;
        if (!stillSelected()) { dispose(); return; }
        if (document.hidden) {
          deferredRetry = !!opts.autoRecover;
          if (!deferredRetry) setStatus('error', '连接失败，请重新连接');
          return;
        }
        retries++;
        closePeer();
        connect();
      }, 1500 * Math.pow(2, retries));
      return true;
    }

    function canWatch() {
      return !disposed && negotiated && !document.hidden && !interrupted &&
        (!videoTrack || videoTrack.readyState !== 'ended');
    }

    function stopWatching() {
      watchGeneration++;
      clearTimeout(frameTimer);
      frameTimer = null;
      if (frameCallback !== null && video.cancelVideoFrameCallback) {
        video.cancelVideoFrameCallback(frameCallback);
      }
      frameCallback = null;
    }

    // 对讲结束后仅缩短一次卡帧检测窗口。收到新帧即取消，复用原有退避与鉴权判断。
    var talkCheckAt = null;
    function onFrame() {
      if (!canWatch() || !videoTrack || video.paused || !video.videoWidth || !video.videoHeight) return;
      talkCheckAt = null;
      lastFrameAt = Date.now();
      if (!everPlayed || retryTimer !== null) cancelRetry();
      everPlayed = true;
      playBlocked = deferredRetry = false;
      if (stableSince === null) stableSince = lastFrameAt;
      if (lastFrameAt - stableSince >= 30000) retries = 0;
      var nextRatio = video.videoWidth / video.videoHeight;
      if (ratio !== nextRatio && container.parentElement && container.parentElement.style) {
        ratio = nextRatio;
        container.parentElement.style.setProperty('--camera-ratio', String(ratio));
      }
      frameSeen = true;
      if (lastState !== 'live') setStatus('live', '');
    }

    // 部分浏览器没有逐帧回调。音轨也能推进 currentTime，只检查视频帧数。
    function frameCount() {
      if (video.getVideoPlaybackQuality) {
        var quality = video.getVideoPlaybackQuality();
        if (Number.isFinite(quality.totalVideoFrames)) {
          return quality.totalVideoFrames - (quality.droppedVideoFrames || 0);
        }
      }
      return video.webkitDecodedFrameCount;
    }

    function watchFrames() {
      stopWatching();
      if (!canWatch()) return;
      if (talkCheckAt !== null) talkCheckAt = Date.now();
      var generation = watchGeneration;
      var previous = useFrameCallback ? undefined : frameCount();
      var sampling = false;
      lastFrameAt = Date.now();
      function active() { return generation === watchGeneration && canWatch(); }
      function rendered() {
        if (!active()) return;
        onFrame();
        if (active()) frameCallback = video.requestVideoFrameCallback(rendered);
      }
      function observe(count) {
        if (!active() || !Number.isFinite(count)) return;
        if (count > previous) onFrame();
        previous = count;
      }
      function sample() {
        var count = frameCount();
        if (Number.isFinite(count)) { observe(count); return; }
        if (!pc.getStats || !videoTrack || sampling) return;
        sampling = true;
        pc.getStats(videoTrack).then(function (stats) {
          if (!active()) return;
          stats.forEach(function (report) {
            if (report.type === 'inbound-rtp' && (report.kind || report.mediaType) === 'video') {
              observe(report.framesDecoded);
            }
          });
        }).catch(function () {}).then(function () { sampling = false; });
      }
      function check() {
        if (!active()) return;
        if (!useFrameCallback) sample();
        if (lastState !== 'error' && retryTimer === null && (Date.now() - lastFrameAt >= (frameSeen ? 12000 : 20000) ||
            (talkCheckAt !== null && Date.now() - talkCheckAt >= 2500))) {
          if (scheduleRetry()) setStatus('connecting', frameSeen ? '画面中断，正在重连…' : '首帧超时，正在重试一次…');
          else setStatus('error', frameSeen ? '视频画面已停止更新，请重新连接'
            : '未收到可播放的视频帧，请检查网络与视频编码，或尝试 H.264 子码流');
        }
        if (active()) frameTimer = setTimeout(check, 1000);
      }
      if (useFrameCallback) frameCallback = video.requestVideoFrameCallback(rendered);
      else sample();
      frameTimer = setTimeout(check, 1000);
    }

    function visibilityChanged() {
      if (disposed) return;
      if (document.hidden) { stableSince = null; stopWatching(); return; }
      if (deferredRetry) { deferredRetry = false; if (scheduleRetry()) return; }
      if (interrupted) { connectionChanged(); return; }
      if (!canWatch()) return;
      if (frameSeen) setStatus('connecting', '等待视频画面恢复…');
      watchFrames();
    }

    function bindVideoTrack(track) {
      if (videoTrack === track) return;
      if (videoTrack) {
        videoTrack.onended = null;
        if (video.srcObject.removeTrack) video.srcObject.removeTrack(videoTrack);
        videoTrack.stop();
      }
      videoTrack = track;
      frameSeen = false;
      track.onended = function () {
        if (disposed || videoTrack !== track) return;
        cancelRetry();
        stopWatching();
        if (opts.autoRecover && scheduleRetry()) setStatus('connecting', '视频轨已结束，正在重连…');
        else setStatus('error', '视频轨已结束，请重新连接');
      };
      if (track.readyState === 'ended') { track.onended(); return; }
      if (interrupted) { connectionChanged(); return; }
      setStatus('connecting', '等待视频首帧…');
      watchFrames();
    }

    // 旧浏览器的首次 loadeddata / playing 可报告首帧，旧的宽高不能证明恢复。
    video.onplaying = video.onloadeddata = function () {
      if (!useFrameCallback && !frameSeen) onFrame();
    };
    video.onclick = function () {
      var peer = pc;
      if (video.srcObject) video.play().catch(function () {
        if (disposed || pc !== peer) return;
        playBlocked = true;
        cancelRetry();
        setStatus('error', '浏览器阻止了播放，请先静音再重试');
      });
    };

    function setStatus(state, detail) {
      if (disposed || (lastState === state && lastDetail === detail)) return;
      lastState = state;
      lastDetail = detail;
      statusEl.textContent = detail || '';
      statusEl.className = 'player-status' + (state === 'error' ? ' is-error' : '') +
        (state === 'live' ? ' is-live' : '');
      onStatus(state, detail);
    }

    function stopStreams() {
      try {
        var tracks = video.srcObject ? video.srcObject.getTracks() : [];
        tracks.forEach(function (t) { try { t.stop(); } catch (e) {} });
      } catch (e) {}
      try { video.srcObject = null; } catch (e) {}
    }

    function closePeer() {
      previousVideo = null;
      talkCheckAt = null;
      if (signalController) { signalController.abort(); signalController = null; }
      stopWatching();
      if (videoTrack) videoTrack.onended = null;
      videoTrack = null;
      stableSince = null;
      frameSeen = negotiated = interrupted = playBlocked = false;
      clearTimeout(iceTimer);
      iceTimer = null;
      if (pc) {
        pc.ontrack = pc.oniceconnectionstatechange = null;
        try { pc.close(); } catch (e) {}
        pc = null;
      }
      stopStreams();
    }

    function dispose() {
      if (disposed) return;
      disposed = true;
      cancelRetry();
      document.removeEventListener('visibilitychange', visibilityChanged);
      video.onplaying = video.onloadeddata = video.onclick = null;
      closePeer();
      if (current && current._video === video) current = null;
      onStatus('closed', '');
    }

    function waitIceComplete(pc, done, active) {
      // non-trickle：等待 ICE 收集完成（约几百 ms），设上限防止个别环境不触发事件。
      var finished = false;
      function finish() {
        if (finished || !active()) return;
        finished = true;
        if (iceTimer) { clearTimeout(iceTimer); iceTimer = null; }
        done();
      }
      if (pc.iceGatheringState === 'complete') { finish(); return; }
      pc.addEventListener('icegatheringstatechange', function () {
        if (pc.iceGatheringState === 'complete') finish();
      });
      // 单次交换 SDP 不能补发后到的 IPv6 或其他网卡候选。首连与重试都等收集结束。
      iceTimer = setTimeout(finish, 2500);
      pc.addEventListener('icecandidate', function (event) {
        if (event && event.candidate === null) finish();
      });
    }

    function connectionChanged() {
      if (disposed || !pc) return;
      var state = pc.iceConnectionState;
      var ended = videoTrack && videoTrack.readyState === 'ended';
      var connected = state === 'connected' || state === 'completed';
      if (state === 'failed' || state === 'disconnected' || (interrupted && !connected)) {
        interrupted = true;
        stopWatching();
        if (document.hidden || ended || !negotiated) return;
        if (scheduleRetry()) setStatus('connecting', '网络连接中断，正在重试一次…');
        else setStatus('error', state === 'failed'
          ? 'WebRTC 连接失败，请检查网络或重新连接' : '连接中断，等待网络恢复或手动重连');
      } else if (interrupted && connected) {
        interrupted = false;
        if (ended) return;
        cancelRetry();
        if (!document.hidden) setStatus('connecting', '等待视频画面恢复…');
        watchFrames();
      }
    }

    async function connect() {
      var peer;
      try {
        peer = pc = new global.RTCPeerConnection({iceServers: []});
        peer.addTransceiver('video', {direction: 'recvonly'});
        peer.addTransceiver('audio', {direction: 'recvonly'});
      } catch (_) {
        closePeer();
        setStatus('error', '浏览器无法创建 WebRTC 音视频接收连接');
        return;
      }

      function active() { return !disposed && peer === pc; }
      peer.oniceconnectionstatechange = function () { if (active()) connectionChanged(); };
      peer.ontrack = function (event) {
        if (!active()) return;
        if (event.track && global.MediaStream) {
          if (!video.srcObject) video.srcObject = new global.MediaStream();
          if (!video.srcObject.getTracks().includes(event.track)) video.srcObject.addTrack(event.track);
        } else if (!video.srcObject && event.streams && event.streams[0]) {
          video.srcObject = event.streams[0];
        }
        if (!video.srcObject) return;
        var track = event.track || video.srcObject.getTracks().find(function (t) { return t.kind === 'video'; });
        if (track && track.kind === 'video') bindVideoTrack(track);
        var p = video.play();
        if (p && typeof p.catch === 'function') {
          p.catch(function (err) {
            if (!active() || frameSeen || lastState !== 'connecting' || (err && err.name === 'AbortError')) return;
            playBlocked = true;
            cancelRetry();
            setStatus('connecting', '请点击画面开始播放');
          });
        }
      };

      var signaling = false;
      try {
        setStatus('connecting', '正在获取 SDP offer…');
        var offer = await peer.createOffer();
        if (!active()) return;
        await peer.setLocalDescription(offer);
        if (!active()) return;
        setStatus('connecting', '正在收集网络候选…');
        await new Promise(function (resolve) { waitIceComplete(peer, resolve, active); });
        if (!active()) return;
        if (retries && !stillSelected()) { dispose(); return; }
        var sdp = peer.localDescription && peer.localDescription.sdp;
        if (!sdp) throw new Error('本地 SDP 为空');
        setStatus('connecting', '正在协商音视频…');
        if (!active()) return;
        signalController = typeof AbortController === 'function' ? new AbortController() : null;
        var pending = opts.recordingId
          ? CH.api.replaySignal(opts.recordingId, sdp, signalController && signalController.signal, opts.recordingOffset)
          : CH.api.webrtcSignal(deviceId, sdp, opts.gbChannel, opts.profile, signalController && signalController.signal, opts.archiveIndex, opts.archiveStart);
        signaling = true;
        var answerSDP = await pending;
        signaling = false;
        if (!active()) return;
        signalController = null;
        if (retries && !stillSelected()) { dispose(); return; }
        if (!answerSDP) throw new Error('媒体服务未返回 SDP answer');
        await peer.setRemoteDescription({type: 'answer', sdp: answerSDP});
        if (!active()) return;
        negotiated = true;
        if (interrupted) { connectionChanged(); return; }
        if (!video.srcObject) setStatus('connecting', '已协商，等待媒体流…');
        watchFrames();
      } catch (err) {
        if (!active()) return;
        closePeer();
        if (signaling && err && ['device_auth','transcode_busy','media_format'].includes(err.mediaCode)) {
          setStatus('error', {
            device_auth:'摄像头认证失败，请检查设备账号和权限',
            transcode_busy:'兼容转码已满，请尝试子码流或稍后重试',
            media_format:'设备媒体格式无法播放，请检查编码设置'
          }[err.mediaCode]);
          return;
        }
        if (signaling && opts.recordingId) {
          setStatus('error', '录像回放失败，请检查文件和编码');
          return;
        }
        if (signaling && opts.archiveIndex) {
          setStatus('error', opts.archiveStart && err?.status === 404 ? '所选时刻没有可用录像，请更换时间'
            : opts.archiveStart && err?.status === 400 ? '设备不支持此回放起点，请更换时间或留空'
            : '设备录像回放失败，请检查录像服务和编码');
          return;
        }
        if (signaling && temporarySignalError(err) && scheduleRetry()) {
          setStatus('connecting', '实时画面连接失败，正在重试一次…');
          return;
        }
        // 仅展示固定说明和 HTTP 状态，避免把上游响应或设备信息放到画面上。
        var status = signaling && err && Number(err.status);
        var code = Number.isInteger(status) && status >= 400 && status < 600 ? '（HTTP ' + status + '）' : '';
        setStatus('error', signaling ? '实时画面连接失败' + code + '，请检查设备与网络后重试'
          : '实时画面协商失败，请检查浏览器支持和视频编码');
      }
    }

    var previousVideo;
    async function mediaInfo() {
      var peer = pc;
      if (!peer || !peer.getStats || disposed || !negotiated) return '';
      var reports = await peer.getStats();
      if (disposed || peer !== pc) return '';
      var lines = [], audio = '';
      reports.forEach(function (r) {
        if (r.type !== 'inbound-rtp') return;
        var codec = reports.get(r.codecId);
        var name = codec && codec.mimeType ? codec.mimeType.split('/').pop() : '';
        if ((r.kind || r.mediaType) === 'audio') {
          if (r.bytesReceived > 0) audio = name || '已接收';
          return;
        }
        if ((r.kind || r.mediaType) !== 'video' || !r.bytesReceived) return;
        if (name) lines.push(name);
        if (video.videoWidth) lines.push(video.videoWidth + '×' + video.videoHeight);
        var prev = previousVideo;
        previousVideo = r;
        var ms = prev && r.timestamp - prev.timestamp;
        var fps = r.framesPerSecond;
        if (prev && prev.id === r.id && ms > 0 && r.bytesReceived >= prev.bytesReceived) {
          lines.push(Math.round(8 * (r.bytesReceived - prev.bytesReceived) / ms) + ' kbps');
          if (!Number.isFinite(fps)) fps = (r.framesDecoded - prev.framesDecoded) * 1000 / ms;
        }
        if (Number.isFinite(fps) && fps >= 0) lines.push(Math.round(fps) + ' fps');
      });
      lines.push('音频 ' + (audio || '未收到'));
      return lines.join(' · ');
    }

    var player = {
      mediaInfo: mediaInfo,
      dispose: dispose,
      checkAfterTalk: function () {
        if (opts.autoRecover && !disposed && frameSeen && !playBlocked) talkCheckAt = Date.now();
      },
      cancelTalkCheck: function () { talkCheckAt = null; },
      _video: video,
      _deviceId: deviceId,
      setAudioEnabled: function (enabled) {
        if (disposed) return false;
        audioEnabled = !!enabled;
        audioEnabledByDevice[deviceId] = audioEnabled;
        video.muted = !audioEnabled;
        var peer = pc;
        if (audioEnabled && video.srcObject) video.play().catch(function () {
          if (disposed || peer !== pc) return;
          playBlocked = true;
          cancelRetry();
          setStatus('error', '播放被阻止，请重新开启声音');
        });
        return audioEnabled;
      }
    };
    current = player;
    document.addEventListener('visibilitychange', visibilityChanged);
    connect();
    return player;
  }

  function disposeCurrent() {
    if (current && typeof current.dispose === 'function') current.dispose();
    current = null;
  }

  function setAudioEnabled(deviceId, enabled) {
    audioEnabledByDevice[deviceId] = !!enabled;
    if (current && current._deviceId === deviceId) current.setAudioEnabled(enabled);
    return !!enabled;
  }

  function isAudioEnabled(deviceId) {
    return !!audioEnabledByDevice[deviceId];
  }

  CH.WebRTCPlayer = {
    attach: attach,
    dispose: disposeCurrent,
    reset: function () { disposeCurrent(); audioEnabledByDevice = Object.create(null); },
    setAudioEnabled: setAudioEnabled,
    isAudioEnabled: isAudioEnabled
  };
})(window);

/* 只在人工按压期间采集音频。用户松手时同步停止媒体轨，晚到的授权不得恢复采集。 */
(function (global) {
  'use strict';
  var CH = global.CH = global.CH || {};
  // 同一设备的停止接口按设备 ID 生效，必须等旧请求完成才能再次连接。
  var stopping = new Map();

  function open(id, volume, failure, mode) {
    var closed = false, started = false, requested = false;
    var context, mic, processor, gain, starting, sending = false;
    var abort = new AbortController();
    var queue = [];

    async function stopDevice() {
      try {
        var res = await CH.api.talk(id, 'stop');
        if (res.ok) return;
      } catch (_) {}
      CH.ui.toast('本机已停止采集，请检查设备端对讲状态', 'warn');
    }

    function close() {
      if (closed) return;
      closed = true;
      abort.abort();
      queue.length = 0;
      if (mic) mic.getTracks().forEach(function (track) { track.onended = null; track.stop(); });
      if (processor) {
        processor.port.onmessage = null;
        processor.onprocessorerror = null;
        processor.disconnect();
      }
      if (context) context.close().catch(function () {});
      if (requested) {
        var done = Promise.allSettled([starting, stopDevice()]);
        stopping.set(id, done);
        done.then(function () {
          if (stopping.get(id) === done) stopping.delete(id);
        });
      }
    }

    async function send() {
      if (sending || closed || !started) return;
      sending = true;
      try {
        while (queue.length && !closed) {
          var packet = new Uint8Array(320 * queue.length);
          queue.splice(0).forEach(function (f, i) { packet.set(f, i * 320); });
          await CH.api.sendAudio(id, packet, abort.signal);
        }
      } catch (_) {
        if (!closed) { close(); failure('音频发送失败，已停止对讲'); }
      } finally { sending = false; }
    }

    function start() {
      if (closed) return Promise.resolve(false);
      if (!starting) starting = connect().catch(function (err) {
        if (closed) return false;
        close();
        throw err;
      });
      return starting;
    }

    async function connect() {
      if (!global.isSecureContext) throw new Error('当前页面不安全。请用受信任的 HTTPS 地址打开，远程电脑上的 localhost 指向电脑本身。');
      var policy = document.permissionsPolicy || document.featurePolicy;
      if (policy && policy.allowsFeature && !policy.allowsFeature('microphone')) throw new Error('嵌入页未获麦克风权限，请在新标签页打开 Camera Hub 的 HTTPS 地址');
      if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) throw new Error('浏览器未提供麦克风接口，请检查系统隐私设置');
      if (!global.AudioWorkletNode || !global.AudioContext) throw new Error('浏览器不支持音频处理，请使用支持 AudioWorklet 的浏览器');
      context = new AudioContext();
      await context.resume();
      if (closed) return false;
      try { const url = URL.createObjectURL(new Blob(["// AudioWorklet 在浏览器本地将单声道麦克风转换为 8 kHz G.711 A-law。\n// 对积分窗口求均值，保留跨块的小数部分，兼容 44.1/48 kHz 输入。\nfunction alaw(sample) {\n  var x = Math.max(-32768, Math.min(32767, Math.round(sample * 32768)));\n  var mask = x < 0 ? 0x55 : 0xd5;\n  if (x < 0) x = -x - 1;\n  var exponent = Math.max(0, 24 - Math.clz32(x));\n  return ((exponent << 4) | ((x >> Math.max(4, exponent + 3)) & 15)) ^ mask;\n}\n\nclass CameraTalkProcessor extends AudioWorkletProcessor {\n  constructor() {\n    super();\n    this.width = sampleRate / 8000;\n    this.left = this.width;\n    this.sum = 0;\n    this.frame = new Uint8Array(320);\n    this.offset = 0;\n  }\n  process(inputs) {\n    var channel = inputs[0] && inputs[0][0];\n    if (!channel) return true;\n    for (var x of channel) {\n      var weight = 1;\n      while (weight > 0) {\n        var part = Math.min(weight, this.left);\n        this.sum += x * part;\n        weight -= part;\n        this.left -= part;\n        if (this.left < 1e-8) {\n          this.frame[this.offset++] = alaw(this.sum / this.width);\n          this.sum = 0;\n          this.left = this.width;\n          if (this.offset === this.frame.length) {\n            this.port.postMessage(this.frame, [this.frame.buffer]);\n            this.frame = new Uint8Array(320);\n            this.offset = 0;\n          }\n        }\n      }\n    }\n    return true;\n  }\n}\nregisterProcessor('camera-talk', CameraTalkProcessor);\n"], {type:"text/javascript"})); try { await context.audioWorklet.addModule(url); } finally { URL.revokeObjectURL(url); } }
      catch (_) { throw new Error('麦克风处理模块加载失败，请检查反向代理的静态资源路径'); }
      if (closed) return false;
      while (stopping.has(id)) {
        await stopping.get(id);
        if (closed) return false;
      }
      try { mic = await navigator.mediaDevices.getUserMedia({
        audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true }, video: false
      }); } catch (err) {
        var reasons = { NotAllowedError: '麦克风权限被拒绝，请检查网站和操作系统的麦克风权限', NotFoundError: '未找到麦克风，请连接音频输入设备', NotReadableError: '无法读取麦克风，请检查设备占用或驱动', SecurityError: '当前页面的安全策略禁止麦克风' };
        if (Object.hasOwn(reasons, err.name)) throw new Error(reasons[err.name]);
        throw err;
      }
      if (closed) { mic.getTracks().forEach(function (t) { t.stop(); }); return false; }
      mic.getAudioTracks()[0].onended = function () {
        if (!closed) { close(); failure('麦克风已断开'); }
      };
      gain = context.createGain();
      setVolume(volume);
      processor = new AudioWorkletNode(context, 'camera-talk', {numberOfInputs: 1, numberOfOutputs: 0});
      processor.onprocessorerror = function () {
        if (!closed) { close(); failure('麦克风音频处理已中断'); }
      };
      processor.port.onmessage = function (event) {
        if (!started || closed) return;
        // 只保留最近 200 ms，网络变慢时不回放旧语音。
        if (queue.length >= 5) queue.shift();
        queue.push(event.data);
        send();
      };
      requested = true;
      var res = await CH.api.talk(id, 'start', mode);
      if (closed) {
        if (res.ok) await stopDevice();
        return false;
      }
      if (!res.ok) {
        // 明确拒绝时不打断已存在的会话。网络超时则仍尝试释放设备。
        requested = res.status === 0;
        throw new Error(res.error || '设备未接受对讲');
      }
      started = true;
      context.createMediaStreamSource(mic).connect(gain).connect(processor);
      return true;
    }
    function setVolume(value) {
      if (closed || !Number.isFinite(value)) return;
      volume = Math.max(0, value);
      if (gain) gain.gain.value = volume / 100;
    }
    return { start: start, close: close, setVolume: setVolume };
  }
  CH.Talk = { open: open };
})(window);

return CH;
}
