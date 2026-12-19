/* 鉴权：用户名 + 密码登录；会话标识由后端签发，仅保存在本机浏览器 localStorage */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var state = { role: 'view', unlocked: false, configured: false, firstRun: false };
  var restoring = false;
  var lastUnauthorized = 0;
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

  /* 后端返回 503 首启状态时标记向导态；供非鉴权路径（如数据加载）复用 */
  function markFirstRun() {
    state.firstRun = true;
    state.configured = false;
    emit();
  }

  function onSetupSuccess(fn) {
    if (typeof fn === 'function' && setupSuccessHandlers.indexOf(fn) < 0) setupSuccessHandlers.push(fn);
  }

  function gateHTML() {
    if (isAdmin()) {
      return '<span class="lock-inline" style="background:var(--ok-soft);color:var(--ok)">' +
        CH.icon('unlock') + '管理员已登录</span>';
    }
    return '<span class="lock-inline">' + CH.icon('lock') + '仅查看 · 写操作需管理员登录</span>';
  }

  function firstRunHTML() {
    if (!state.firstRun && state.configured) return '';
    return '<div>' + CH.ui.infoHint(
      '<strong>首次启动：</strong>后端尚未设置管理员账号，请点击下方「首次设置管理员账号」完成初始化。' +
      '用户名不可为空，密码至少 12 位且不能与用户名相同，服务端只保存摘要。', 'warn', '首次启动说明') +
      '<span class="small muted"> 首次启动 · 点击查看说明</span></div>';
  }

  function setSession(data) {
    state.role = normalizeRole(data && data.role);
    state.unlocked = !!(data && data.authenticated);
    state.configured = true;
    state.firstRun = false;
    emit();
  }

  function clearSession() {
    state.role = 'view';
    state.unlocked = false;
    CH.api.clearToken();
    emit();
  }

  function handleUnauthorized() {
    if (restoring) return;
    var now = Date.now();
    if (now - lastUnauthorized < 1500) return;
    lastUnauthorized = now;
    clearSession();
    CH.ui.toast('登录已失效，请重新输入用户名和密码', 'error');
    openModal('login');
  }

  function restore() {
    restoring = true;
    if (CH.api.isDemo()) {
      restoring = false;
      return Promise.resolve(false);
    }
    return CH.api.session().then(function (data) {
      if (data && data.authenticated) {
        setSession(data);
        return true;
      }
      return false;
    }).catch(function (err) {
      if (err.status === 503) {
        markFirstRun();
        CH.ui.toast('后端处于首次启动状态，请先设置管理员账号', 'warn');
        openModal('setup');
      } else if (err.status === 401) {
        clearSession();
        openModal('login');
      } else {
        CH.ui.toast('会话校验失败：' + err.message, 'warn');
      }
      return false;
    }).finally(function () { restoring = false; });
  }

  function openModal(mode) {
    var setup = mode === 'setup';
    // restore() 与数据加载可能同时识别出首启状态，避免重复叠加两个设置弹窗
    if (setup && document.querySelector('[data-auth-modal="setup"]')) return function () {};
    var body =
      '<div>' + CH.ui.infoHint(
        '账号由后端首次启动向导设置；登录成功后会话标识由后端签发，仅保存在本机浏览器 localStorage，' +
        '不会写入源码、不会上传云端。角色分离：管理员可操作执行器与设置；仅查看 / 仅事件不可写。' +
        '执行器仅在人工按压时动作，算法事件只提醒、不驱动任何物理动作。', 'warn', '登录说明') +
        '<span class="small muted"> 登录与角色说明</span></div>' +
      '<div class="field mt-4"><label for="auth-username">用户名</label>' +
        '<input id="auth-username" type="text" autocomplete="username" placeholder="请输入用户名"></div>' +
      '<div class="field mt-3"><label for="auth-password">' + (setup ? '设置密码（至少 12 位）' : '密码') + '</label>' +
        '<input id="auth-password" type="password" autocomplete="' + (setup ? 'new-password' : 'current-password') +
        '" placeholder="' + (setup ? '至少 12 位，不能与用户名相同' : '请输入密码') + '"></div>' +
      (setup ? '<div class="field mt-3"><label for="auth-password-2">确认密码</label>' +
        '<input id="auth-password-2" type="password" autocomplete="new-password" placeholder="再次输入密码"></div>' : '') +
      '<p class="field-hint mt-3" data-auth-error style="color:var(--danger);font-weight:700"></p>';

    var closeFn = CH.ui.openModal({
      title: setup ? '首次设置管理员账号' : '使用用户名密码登录',
      subtitle: setup ? '后端首次启动，必须设置管理员账号' : '写操作需要管理员登录',
      icon: 'key',
      tone: 'info',
      danger: false,
      confirmText: setup ? '设置并登录' : '登录',
      body: body,
      onConfirm: function (modal) {
        var username = (modal.querySelector('#auth-username').value || '').trim();
        var password = modal.querySelector('#auth-password').value || '';
        var errorEl = modal.querySelector('[data-auth-error]');
        function fail(msg) {
          if (errorEl) errorEl.textContent = msg;
          return true; // 保留弹窗，便于修正
        }
        if (!username) return fail('请输入用户名');
        if (!password) return fail('请输入密码');
        if (setup && password.length < 12) return fail('密码长度至少 12 位');
        if (setup && password === username) return fail('密码不能与用户名相同');
        if (setup) {
          var confirm = modal.querySelector('#auth-password-2').value || '';
          if (confirm !== password) return fail('两次输入的密码不一致');
        }

        var flow = setup
          ? CH.api.setup(username, password)
              .catch(function (err) {
                // 首启设置阶段尚无账号可枚举，后端返回的是校验/落盘真实原因，
                // 包装后单独抛出，避免被登录阶段的统一文案吞掉。
                var wrapped = new Error('setup failed');
                wrapped.setupError = err;
                throw wrapped;
              })
              .then(function () { return CH.api.login(username, password); })
          : CH.api.login(username, password);
        return flow.then(function (data) {
          setSession(data);
          CH.ui.toast(setup ? '管理员账号已设置并登录' :
            '已登录，当前角色：' + roleLabel(state.role), 'ok');
          CH.router.render();
          if (setup) {
            setupSuccessHandlers.slice().forEach(function (fn) {
              try { fn(data); } catch (e) { console.error('[auth setup handler]', e); }
            });
          }
          return false;
        }).catch(function (err) {
          if (err && err.setupError) {
            var se = err.setupError;
            if (se.status === 503) return fail('后端尚未设置管理员账号，请改为首启设置');
            if (se.status === 429) return fail('尝试次数过多，请 5 分钟后再试');
            return fail('设置失败：' + (se.message || AUTH_ERROR));
          }
          if (err.status === 503) return fail('后端尚未设置管理员账号，请改为首启设置');
          if (err.status === 429) return fail('尝试次数过多，请 5 分钟后再试');
          return fail(AUTH_ERROR); // 登录阶段统一文案，不区分用户名不存在/密码错误/锁定
        });
      }
    });
    // 标记首启弹窗，供去重判断；关闭时元素随之移除，标记自动失效
    if (setup) {
      var backdrops = document.querySelectorAll('.modal-backdrop');
      var active = backdrops[backdrops.length - 1];
      if (active) active.setAttribute('data-auth-modal', 'setup');
    }
    return closeFn;
  }

  function requireAdmin(actionName) {
    if (isAdmin()) return true;
    if (CH.api.getToken()) {
      CH.ui.toast('当前账号角色为「' + roleLabel(state.role) + '」，无法' +
        (actionName || '执行此操作') + '，请换用管理员账号登录', 'warn');
    } else {
      CH.ui.toast('需要管理员账号才能' + (actionName || '执行此操作') + '，请先登录', 'warn');
    }
    openModal('login');
    return false;
  }

  function logout() {
    CH.ui.confirm({
      title: '退出登录？',
      message: '退出后云台、对讲、录像与设置操作将重新锁定；本机会话标识会被清除。',
      confirmText: '退出登录',
      danger: false,
      icon: 'lock',
      tone: 'info',
      onConfirm: function () {
        return CH.api.logout().then(function (res) {
          clearSession();
          CH.ui.toast(res && !res.ok
            ? '本机会话已清除（服务端会话可能已失效）'
            : '已退出登录，本机会话已清除', 'ok');
          CH.router.render();
        });
      }
    });
  }

  function bindHeaderButton() {
    var btn = document.getElementById('auth-button');
    if (!btn) return;
    function render() {
      btn.innerHTML = CH.icon(isAdmin() ? 'unlock' : 'lock');
      btn.classList.toggle('is-unlocked', isAdmin());
      btn.classList.toggle('is-locked', !isAdmin());
      btn.setAttribute('aria-label', isAdmin() ? '退出登录' : '使用用户名密码登录');
      btn.title = isAdmin() ? '管理员已登录 · 点击退出' : '使用用户名密码登录';
    }
    render();
    btn.addEventListener('click', function () {
      if (isAdmin()) logout();
      else openModal('login');
    });
    CH.store.subscribe('auth', render);
  }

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
