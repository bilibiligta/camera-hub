/* 鉴权：用户名 + 密码登录；会话标识由后端签发，仅保存在本机浏览器 localStorage */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var state = { role: 'view', unlocked: false, configured: false, firstRun: false };
  var dialog = null;
  var revision = 0;
  var restoreVersion = 0;
  var setupSuccessHandlers = [];

  var AUTH_ERROR = '用户名或密码错误'; // 统一文案，不区分用户名不存在 / 密码错误 / 锁定

  var ROLE_LABELS = {
    admin: '管理员', view: '仅查看', viewer: '仅查看',
    event: '仅事件', events: '仅事件'
  };

  function normalizeRole(role) {
    if (role === 'admin') return 'admin';
    if (role === 'event' || role === 'events') return 'event';
    return 'view';
  }

  function roleLabel(role) { return ROLE_LABELS[role] || '仅查看'; }
  function isAdmin() { return state.unlocked && state.role === 'admin'; }
  function emit() { CH.store.emit('auth'); }

  function onSetupSuccess(fn) {
    if (typeof fn === 'function' && setupSuccessHandlers.indexOf(fn) < 0) setupSuccessHandlers.push(fn);
  }

  function gateHTML() {
    if (isAdmin()) {
      return '<span class="lock-inline" style="background:var(--ok-soft);color:var(--ok)">' +
        CH.icon('unlock') + '管理员已登录</span>';
    }
    return '<span class="lock-inline">' + CH.icon('lock') +
      (state.unlocked ? roleLabel(state.role) : '尚未登录') + ' · 写操作需管理员登录</span>';
  }

  function firstRunHTML() {
    if (!state.firstRun) return '';
    return '<div>' + CH.ui.infoHint(
      '<strong>首次启动：</strong>后端尚未设置管理员账号，请点击下方「首次设置管理员账号」完成初始化。' +
      '用户名至少 3 位，密码至少 12 位且不能与用户名相同，服务端只保存摘要。', 'warn', '首次启动说明') +
      '<span class="small muted"> 首次启动 · 点击查看说明</span></div>';
  }

  // 同时比较会话和本页版本，避免较早的校验、登录或退出覆盖新的身份。
  function snapshot() {
    return { token: CH.api.getToken(), revision: revision };
  }

  function current(ticket) {
    return !CH.api.isDemo() && revision === ticket.revision && CH.api.getToken() === ticket.token;
  }

  function reload() {
    var ticket = snapshot();
    setupSuccessHandlers.slice().forEach(async function (fn) {
      if (!current(ticket)) return;
      try { await fn({authenticated: true, role: state.role}); }
      catch (_) { if (current(ticket)) CH.ui.toast('登录成功，数据刷新失败，请重新加载页面', 'warn'); }
    });
  }

  function discardView() {
    ++revision;
    state.unlocked = false;
    state.role = 'view';
    // 停止预览和控制，关闭播放、设备表单与确认框，避免换账号后仍能看到旧内容。
    CH.store.emit('ptz-stop');
    CH.WebRTCPlayer.reset();
    if (dialog) dialog.close();
    document.querySelectorAll('dialog[open]').forEach(function (el) { el.close(); });
    Array.from(document.querySelectorAll('#modal-root [data-modal-cancel]')).reverse()
      .forEach(function (btn) { btn.click(); });
    CH.store.set({
      devices: [], events: [], recordings: [], recordPolicies: [], recordPlans: [],
      eventRules: {}, rulesUnavailable: true, gb28181: {enabled: false, devices: []},
      settings: Object.assign(CH.store.defaultSettings(), {algorithmUnavailable: true}),
      selectedDeviceId: null, streamProfile: 'main', talkActiveDeviceId: null,
      storage: {available: false}, backendError: null, lastAction: '尚未执行控制操作'
    }, 'change');
  }

  function setSession(data) {
    state.role = normalizeRole(data.role);
    state.unlocked = true;
    state.configured = true;
    state.firstRun = false;
    emit();
  }

  function clearSession(firstRun) {
    discardView();
    CH.api.clearToken();
    state.firstRun = !!firstRun;
    state.configured = !firstRun;
    emit();
    CH.router.render();
  }

  function markFirstRun() {
    if (CH.api.isDemo() || state.firstRun) return;
    clearSession(true);
  }

  function isFirstRun(err) {
    return err && err.status === 503 && /first run|admin (account|credential) not configured/i.test(err.message);
  }

  function handleUnauthorized() {
    if (CH.api.isDemo() || state.firstRun) return;
    if (!state.unlocked && !CH.api.getToken()) {
      if (!dialog) openModal('login');
      return;
    }
    var signingOut = dialog && dialog.mode === 'logout';
    clearSession(false);
    if (signingOut) return;
    CH.ui.toast('登录已失效，请重新登录', 'warn');
    openModal('login');
  }

  async function restore() {
    if (CH.api.isDemo() || dialog) return false;
    var request = ++restoreVersion, ticket = snapshot();
    function valid() { return request === restoreVersion && current(ticket); }
    try {
      var data = await CH.api.session();
      if (!valid()) return false;
      if (data && data.authenticated === true && ticket.token) {
        if (state.unlocked && normalizeRole(data.role) !== state.role) discardView();
        setSession(data);
        return true;
      }
    } catch (err) {
      if (!valid()) return false;
      if (isFirstRun(err)) {
        markFirstRun();
        openModal('setup');
        return false;
      }
      if (err.status !== 401) {
        CH.ui.toast('无法校验会话，请检查服务连接后重试', 'warn');
        return false;
      }
    }
    clearSession(false);
    openModal('login');
    return false;
  }

  // 登录、首启和退出共享一个弹窗。关闭时取消未完成的登录，响应返回后仍须复核身份。
  function showDialog(mode, options) {
    ++restoreVersion;
    var active = {mode: mode, ticket: snapshot(), controller: new AbortController()};
    options.onOpen = function (el) { el.setAttribute('data-auth-modal', mode); };
    options.onClose = function () {
      active.controller.abort();
      if (dialog === active) dialog = null;
    };
    dialog = active;
    active.close = CH.ui.openModal(options);
    return active.close;
  }

  function openModal(mode) {
    if (dialog) return dialog.close;
    if (CH.api.isDemo()) {
      CH.ui.toast('请先退出离线演示模式并重新加载页面', 'warn');
      return;
    }
    var setup = state.firstRun || (mode === 'setup' && !state.configured);
    var body =
      '<div>' + CH.ui.infoHint(
        '登录后，会话标识保存在此浏览器。共享设备用完后请退出登录。' +
        '仅管理员可修改设置、控制云台或发起对讲。', 'warn', '登录说明') +
        '<span class="small muted"> 登录与角色说明</span></div>' +
      '<div class="field mt-4"><label for="auth-username">用户名</label>' +
        '<input id="auth-username" type="text" autocomplete="username" placeholder="请输入用户名"></div>' +
      '<div class="field mt-3"><label for="auth-password">' + (setup ? '设置密码（至少 12 位）' : '密码') + '</label>' +
        '<input id="auth-password" type="password" autocomplete="' + (setup ? 'new-password' : 'current-password') +
        '" placeholder="' + (setup ? '至少 12 位，不能与用户名相同' : '请输入密码') + '"></div>' +
      (setup ? '<div class="field mt-3"><label for="auth-password-2">确认密码</label>' +
        '<input id="auth-password-2" type="password" autocomplete="new-password" placeholder="再次输入密码"></div>' : '') +
      '<p class="field-hint mt-3" data-auth-error role="alert" style="color:var(--danger);font-weight:700"></p>';

    return showDialog(setup ? 'setup' : 'login', {
      title: setup ? '首次设置管理员账号' : '使用用户名密码登录',
      subtitle: setup ? '请创建管理员账号' : '登录后按账号权限访问',
      icon: 'key', tone: 'info', danger: false,
      confirmText: setup ? '设置并登录' : '登录',
      body: body,
      onConfirm: async function (modal) {
        var active = dialog;
        function valid() { return active === dialog && current(active.ticket); }
        if (!valid()) return false;
        var username = modal.querySelector('#auth-username').value.trim();
        var password = modal.querySelector('#auth-password').value;
        var errorEl = modal.querySelector('[data-auth-error]');
        function fail(msg) { errorEl.textContent = msg; return true; }
        errorEl.textContent = '';
        if (!username) return fail('请输入用户名');
        if (!password) return fail('请输入密码');
        if (setup && username.length < 3) return fail('用户名长度至少 3 位');
        if (setup && password.length < 12) return fail('密码长度至少 12 位');
        if (setup && password === username) return fail('密码不能与用户名相同');
        if (setup && modal.querySelector('#auth-password-2').value !== password) return fail('两次输入的密码不一致');

        var signal = active.controller.signal;
        var created = false;
        var data;
        try {
          if (setup) {
            await CH.api.setup(username, password, signal);
            if (!valid()) return false;
            created = true;
            state.configured = true;
            state.firstRun = false;
            emit();
          }
          data = await CH.api.login(username, password, signal);
          if (!valid()) return false;
          if (!data || data.authenticated !== true || typeof data.token !== 'string' || !data.token.trim()) {
            throw new Error('Invalid session');
          }
        } catch (err) {
          if (!valid()) return false;
          if (isFirstRun(err) && !setup) {
            markFirstRun();
            openModal('setup');
            return false;
          }
          if (created || (setup && err.status === 403)) {
            state.configured = true;
            state.firstRun = false;
            active.close();
            emit();
            CH.router.render();
            CH.ui.toast('管理员账号已设置，请直接登录', 'warn');
            openModal('login');
            return false;
          }
          if (err.status === 429) return fail('尝试次数过多，请稍后再试');
          if (setup) {
            if (/保存账号文件失败/.test(err.message)) return fail('无法保存账号，请检查配置目录是否可写');
            if (/密码过弱/.test(err.message)) return fail('请更换更强的密码');
            return fail('设置失败，请检查账号要求和服务连接');
          }
          return fail(err.status === 401 || err.status === 403 ? AUTH_ERROR : '登录失败，请检查服务连接后重试');
        }

        discardView();
        CH.api.setToken(data.token);
        if (CH.api.getToken() !== data.token) {
          if (CH.api.getToken() === active.ticket.token) CH.api.clearToken();
          CH.ui.toast('无法保存会话，请允许本站使用浏览器存储后重试', 'error');
          emit();
          CH.router.render();
          return false;
        }
        setSession(data);
        CH.ui.toast(setup ? '管理员账号已设置并登录' : '已登录，当前角色为' + roleLabel(state.role), 'ok');
        CH.router.render();
        reload();
        return false;
      }
    });
  }

  function requireAdmin(actionName) {
    if (isAdmin()) return true;
    CH.ui.toast('需要管理员账号才能' + (actionName || '执行此操作') + '，请先登录', 'warn');
    openModal('login');
    return false;
  }

  function logout() {
    if (dialog || !state.unlocked || CH.api.isDemo()) return;
    return showDialog('logout', {
      title: '退出登录？',
      body: '<p>将结束本机预览和控制，并清除本机会话与页面数据。</p>',
      confirmText: '退出登录', danger: false, icon: 'lock', tone: 'info',
      onConfirm: async function () {
        var ticket = dialog.ticket;
        if (!current(ticket)) return;
        var res;
        try { res = await CH.api.logout(); } catch (_) { /* 离线时仍需清除本机会话 */ }
        if (!current(ticket)) return;
        clearSession(false);
        if (res && (res.ok || res.status === 401)) CH.ui.toast('已退出登录', 'ok');
        else CH.ui.toast('本机会话已清除，未能确认服务端退出状态', 'warn');
      }
    });
  }

  function bindHeaderButton() {
    var btn = document.getElementById('auth-button');
    if (!btn) return;
    function render() {
      var action = state.firstRun ? '首次设置管理员账号' : '使用用户名密码登录';
      btn.innerHTML = CH.icon(state.unlocked ? 'unlock' : 'lock');
      btn.classList.toggle('is-unlocked', state.unlocked);
      btn.classList.toggle('is-locked', !state.unlocked);
      btn.setAttribute('aria-label', state.unlocked ? '退出登录' : action);
      btn.title = state.unlocked ? roleLabel(state.role) + '已登录 · 点击退出' : action;
    }
    render();
    btn.addEventListener('click', function () {
      if (state.unlocked) logout();
      else openModal('login');
    });
    CH.store.subscribe('auth', render);
  }

  // 另一个标签页退出或切换账号后，先清空旧页面，再校验共享存储中的新身份。
  global.addEventListener('storage', function (event) {
    if (CH.api.isDemo() || (event.key !== null && event.key !== 'camera-hub-session')) return;
    if ((event.newValue || '') !== CH.api.getToken()) return;
    discardView();
    emit();
    CH.router.render();
    if (CH.api.getToken()) restore().then(function (ok) { if (ok) reload(); });
  });

  CH.auth = {
    state: state,
    ROLE_LABELS: ROLE_LABELS,
    normalizeRole: normalizeRole,
    roleLabel: roleLabel,
    isAdmin: isAdmin,
    gateHTML: gateHTML,
    firstRunHTML: firstRunHTML,
    openModal: openModal,
    markFirstRun: markFirstRun,
    onSetupSuccess: onSetupSuccess,
    requireAdmin: requireAdmin,
    logout: logout,
    restore: restore,
    handleUnauthorized: handleUnauthorized,
    bindHeaderButton: bindHeaderButton
  };
})(window);
