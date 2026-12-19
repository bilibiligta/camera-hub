/* camera-hub-card —— 可嵌入任意页面的自包含 Web Component
 *
 * 用法：
 *   <script src="/camera-hub-card.js"></script>
 *   <camera-hub-card device="device-YOUR_YARD" features="live,ptz,talk,record,algo,alarm"
 *                    theme="auto" base="" token=""></camera-hub-card>
 *
 * 属性：device / features / token / base / theme / demo
 *   - token：嵌入令牌。仅作为属性读入内存，请求时放进 Authorization 头，
 *             绝不写 localStorage/sessionStorage，也不在页面任何位置回显。
 *             HA 内请改用集成卡片（令牌由 HA 后端保管并代理注入，不经 URL/属性）；
 *             本组件用于脱离 HA 的独立嵌入，此时才需要传 token。
 *   - features：live,ptz,talk,record,algo,alarm 逗号分隔；省略=全部，空串=无。
 *   - demo：出现该属性（或值 1/true）时纯占位演示，不发网络请求。
 *
 * 自包含策略：Shadow DOM 内注入全部样式（EMBED_CSS 复用设计令牌，支持 --ch-* 覆盖）。
 * 渲染逻辑复用 js/embed-core.js：页面已有 CH.embedCore 就直接用；否则按本文件自身
 * URL 推导同站点的 js/embed-core.js 并动态加载，因此只需保证两个文件按目录结构部署。
 *
 * 注意：这是"脱离 HA 的独立嵌入"形态，与 HA 集成里的 www/camera-hub-card.js 互不引用、各自独立。
 * 安全边界：云台/对讲均为人工按压式、单次有上限、不做自动动作；后端 403 的功能块会被隐藏。
 */
(function (global) {
  'use strict';

  var doc = global.document;
  var SELF_SRC = '';
  try { SELF_SRC = (doc.currentScript && doc.currentScript.src) || ''; } catch (e) { SELF_SRC = ''; }

  function coreUrl() {
    if (!SELF_SRC) return './js/embed-core.js';
    return SELF_SRC.replace(/camera-hub-card\.js(?:[?#].*)?$/, 'js/embed-core.js');
  }

  var corePromise = null;
  function ensureCore() {
    if (global.CH && global.CH.embedCore) return Promise.resolve(global.CH.embedCore);
    if (corePromise) return corePromise;
    corePromise = new Promise(function (resolve, reject) {
      var url = coreUrl();
      var script = doc.createElement('script');
      script.src = url;
      script.onload = function () {
        if (global.CH && global.CH.embedCore) {
          resolve(global.CH.embedCore);
        } else {
          corePromise = null;
          reject(new Error('embed-core.js 已加载但未暴露 CH.embedCore'));
        }
      };
      script.onerror = function () {
        corePromise = null;
        reject(new Error('无法加载 ' + url));
      };
      (doc.head || doc.body).appendChild(script);
    });
    return corePromise;
  }

  class CameraHubCard extends global.HTMLElement {
    constructor() {
      super();
      var shadow = this.attachShadow({ mode: 'open' });
      var style = doc.createElement('style');
      var mountPoint = doc.createElement('div');
      mountPoint.className = 'wc-mount';
      shadow.appendChild(style);
      shadow.appendChild(mountPoint);
      this._style = style;
      this._mountPoint = mountPoint;
      this._instance = null;
      this._seq = 0;
    }

    connectedCallback() { this._render(); }

    disconnectedCallback() {
      this._seq++; // 使进行中的异步挂载失效
      this._disposeInstance();
    }

    attributeChangedCallback() { this._render(); }

    _disposeInstance() {
      if (this._instance) {
        try { this._instance.dispose(); } catch (e) { /* 忽略清理异常 */ }
        this._instance = null;
      }
    }

    _render() {
      var self = this;
      var seq = ++this._seq;
      ensureCore().then(function (core) {
        if (seq !== self._seq || !self.isConnected) return;
        if (!self._style.textContent) self._style.textContent = core.EMBED_CSS;
        self._disposeInstance();
        var featuresValue = self.getAttribute('features');
        var demoValue = self.getAttribute('demo');
        self._instance = core.mount(self._mountPoint, {
          token: self.getAttribute('token') || '',
          device: self.getAttribute('device') || '',
          features: featuresValue === null ? undefined : featuresValue,
          theme: self.getAttribute('theme') || 'auto',
          base: self.getAttribute('base') || '',
          demo: demoValue !== null && (demoValue === '' || demoValue === '1' || demoValue === 'true')
        });
      }).catch(function (err) {
        if (seq !== self._seq || !self.isConnected) return;
        self._mountPoint.innerHTML = '<div style="padding:16px;border:1px solid var(--ch-border,#e3dfd9);' +
          'border-radius:12px;color:var(--ch-text-muted,#6f6a63);font:13px/1.6 system-ui,sans-serif">' +
          '嵌入核心加载失败：' + String(err && err.message ? err.message : err) + '</div>';
      });
    }
  }

  CameraHubCard.observedAttributes = ['device', 'features', 'token', 'base', 'theme', 'demo'];

  global.CameraHubCard = CameraHubCard;
  if (global.customElements && !global.customElements.get('camera-hub-card')) {
    global.customElements.define('camera-hub-card', CameraHubCard);
  }
})(window);
