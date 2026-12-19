/* 独立嵌入页 bootstrap：从 URL 读取参数并挂载公共核心
 *
 * URL 参数：
 *   token    嵌入令牌 —— 仅读入内存变量，随请求放进 Authorization: Bearer <token>，
 *            绝不写 localStorage/sessionStorage；若由 HA 后端代理注入令牌，可省略。
 *   device   设备 ID；省略时自动取设备列表第一个
 *   features live,ptz,talk,record,algo,alarm 逗号分隔；省略=全部，空串=无
 *   theme    auto（默认）/ light / dark
 *   base     API 基址，默认相对路径（同源部署时留空）
 *   demo     值为 1 时进入纯占位演示，不发任何网络请求
 *
 * 使用场景：本独立页用于脱离 HA 的嵌入场景；HA 内请使用集成卡片（令牌由 HA 后端保管并代理注入，
 * 不经过 URL），两者互不引用。独立嵌入时 token 走 URL 会留在浏览器历史，属于已知取舍。
 */
(function (global) {
  'use strict';

  function boot() {
    var host = global.CH && global.CH.embedCore;
    var root = global.document.getElementById('embed-root');
    if (!root) return;
    if (!host) {
      root.innerHTML = '<div class="embed-fatal">嵌入脚本未加载：请确认 js/embed-core.js 与 embed.html 在同一站点下可访问。</div>';
      return;
    }

    var q = new URLSearchParams(global.location.search);
    var theme = q.get('theme') || 'auto';
    if (['auto', 'light', 'dark'].indexOf(theme) < 0) theme = 'auto';
    // 页面级主题同样只落在内存/DOM 属性，不写本地存储
    global.document.documentElement.setAttribute('data-theme', theme);

    var featuresValue = q.get('features'); // null = 全部；'' = 不渲染任何功能块
    host.mount(root, {
      token: q.get('token') || '',
      device: q.get('device') || '',
      features: featuresValue === null ? undefined : featuresValue,
      theme: theme,
      base: q.get('base') || '',
      demo: q.get('demo') === '1'
    });
  }

  if (global.document.readyState === 'loading') {
    global.document.addEventListener('DOMContentLoaded', boot);
  } else {
    boot();
  }
})(window);
