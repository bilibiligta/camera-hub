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

  function render() {
    var name = parse();
    var main = document.getElementById('main-content');
    var view = views[name];
    if (!main || !view) return;
    if (views[current] && typeof views[current].unmount === 'function') views[current].unmount();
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
    global.scrollTo({ top: 0, behavior: 'auto' });
  }

  function register(name, view) { views[name] = view; }
  function go(name) { global.location.hash = '#/' + name; }
  function currentView() { return current; }

  function bind() {
    global.addEventListener('hashchange', render);
    if (!global.location.hash) global.location.replace('#/overview');
  }

  CH.router = { register: register, render: render, go: go, bind: bind, currentView: currentView };
})(window);
