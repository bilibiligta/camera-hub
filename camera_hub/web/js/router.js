/* 极简哈希路由：无构建、无外部依赖 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var views = {};
  var current = '';

  function parse() {
    var hash = (global.location.hash || '').replace(/^#\/?/, '').split('?')[0];
    return views[hash] ? hash : 'overview';
  }

  // 只合并静态说明。状态、错误、表单和正在操作的控件留在原位。
  function collectHelp(main) {
    if (!main.querySelectorAll) return;
    const help = document.createElement('details');
    help.className = 'page-help';
    help.innerHTML = '<summary>使用说明</summary>';
    const seen = new Set();
    main.querySelectorAll('.page-head > div:first-child > p, .info-hint, .note-box.is-info, .setting-row .setting-text > p, p.field-hint:not([role])').forEach(node => {
      if (node.closest('dialog, [data-device-card], form') || node.querySelector('input,button,select') || node.hasAttribute('id')) return;
      const body = node.querySelector('.info-hint-bubble') || node;
      const key = body.textContent.trim();
      if (key && !seen.has(key)) {
        seen.add(key);
        const row = document.createElement('p');
        const title = node.getAttribute('aria-label') || node.closest('.setting-text')?.querySelector('strong')?.textContent;
        if (title) {
          const label = document.createElement('strong');
          label.textContent = title + '　';
          row.append(label);
        }
        row.append(...body.childNodes);
        help.append(row);
      }
      const parent = node.parentElement;
      node.remove();
      if (/^mt-\d+$/.test(parent.className) && (!parent.children.length || parent.querySelector(':scope > span.small.muted:only-child'))) parent.remove();
    });
    if (seen.size) main.append(help);
  }

  function render() {
    var auth = CH.auth && CH.auth.state;
    var locked = !auth || !auth.unlocked;
    var eventOnly = !locked && auth.role === 'event';
    var name = eventOnly ? 'events' : parse();
    var main = document.getElementById('main-content');
    var view = views[name];
    if (!main) return;
    document.documentElement.setAttribute('data-access', locked ? 'locked' : eventOnly ? 'event' : 'full');
    if (views[current] && typeof views[current].unmount === 'function') views[current].unmount();
    if (locked) {
      current = '';
      var setup = !!(auth && auth.firstRun);
      document.title = (setup ? '首次设置' : '请登录') + ' · 摄像头中心';
      main.innerHTML = '<section class="card card-pad session-gate"><h1>摄像头中心</h1>' +
        '<button type="button" class="button button-primary" id="open-session">' +
        (setup ? '首次设置管理员账号' : '登录') + '</button></section>';
      var open = document.getElementById('open-session');
      if (open) open.addEventListener('click', function () { CH.auth.openModal(setup ? 'setup' : 'login'); });
      return;
    }
    if (!view) { current = ''; main.innerHTML = ''; return; }
    const same = current === name;
    const top = same ? global.scrollY : 0;
    const panelOpen = same && main.querySelector?.('#gb-toggle')?.getAttribute('aria-expanded') === 'true';
    const helpOpen = same && main.querySelector?.('.page-help')?.open;
    current = name;
    main.innerHTML = view.render();
    document.title = (view.title || '摄像头中心') + ' · 摄像头中心';
    document.querySelectorAll('.nav-item').forEach(function (el) {
      var active = el.getAttribute('data-route') === name;
      el.classList.toggle('is-active', active);
      if (active) el.setAttribute('aria-current', 'page');
      else el.removeAttribute('aria-current');
    });
    if (typeof view.mount === 'function') {
      try { view.mount(); } catch (err) { console.error('[view mount]', name, err); }
    }
    collectHelp(main);
    if (panelOpen) main.querySelector('#gb-toggle')?.click();
    if (helpOpen && main.querySelector('.page-help')) main.querySelector('.page-help').open = true;
    global.scrollTo({ top: top || 0, behavior: 'auto' });
  }

  function register(name, view) { views[name] = view; }
  function go(name) {
    if (global.location.hash === '#/' + name) render();
    else global.location.hash = '#/' + name;
  }
  function currentView() { return current; }

  function bind() {
    global.addEventListener('hashchange', render);
    if (!global.location.hash) global.location.replace('#/overview');
  }

  CH.router = { register: register, render: render, go: go, bind: bind, currentView: currentView };
})(window);
