/* 鉴权：真实令牌登录，令牌仅保存在本机浏览器 localStorage，不写入源码、不上传云端 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var state = { role: 'view', unlocked: false, configured: false, firstRun: false };
  var restoring = false;
  var lastUnauthorized = 0;
  var setupSuccessHandlers = [];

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

  /* 首次设置成功后的回调：让数据加载方重新拉取真实数据 */
  function onSetupSuccess(fn) {
    if (typeof fn === 'function' && setupSuccessHandlers.indexOf(fn) < 0) setupSuccessHandlers.push(fn);
  }

  function gateHTML() {
    if (isAdmin()) {
      return '<span class="lock-inline" style="background:var(--ok-soft);color:var(--ok)">' +
        CH.icon('unlock') + '管理员已登录</span>';
    }
    return '<span class="lock-inline">' + CH.icon('lock') + '仅查看 · 写操作需管理员令牌</span>';
  }

  function firstRunHTML() {
    if (!state.firstRun && state.configured) return '';
    return '<div class="note-box is-warn">' + CH.icon('key') +
      '<span><strong>首次启动：</strong>后端尚未设置管理员令牌，请点击下方「首次设置管理员令牌」完成初始化。' +
      '令牌长度至少 16 位，服务端只保存摘要。</span></div>';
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
    CH.ui.toast('登录已失效或令牌无效，请重新输入令牌', 'error');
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
        CH.ui.toast('后端处于首次启动状态，请先设置管理员令牌', 'warn');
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
      '<div class="note-box is-warn">' + CH.icon('info') +
        '<span>令牌由后端配置或首次启动向导生成；输入后仅保存在<strong>本机浏览器 localStorage</strong>，' +
        '不会写入源码、不会上传云端。服务端校验接口：<span class="mono">/api/v1/auth/session</span>。</span></div>' +
      '<div class="field mt-4"><label for="auth-token">' + (setup ? '新管理员令牌（至少 16 位）' : '访问令牌') + '</label>' +
        '<input id="auth-token" type="password" autocomplete="current-password" placeholder="&lt;ADMIN_TOKEN_PLACEHOLDER&gt;"></div>' +
      (setup ? '<div class="field mt-3"><label for="auth-token-2">再次输入令牌</label>' +
        '<input id="auth-token-2" type="password" autocomplete="new-password" placeholder="&lt;CONFIRM_TOKEN_PLACEHOLDER&gt;"></div>' : '') +
      '<p class="field-hint mt-3" data-auth-error style="color:var(--danger);font-weight:700"></p>' +
      '<p class="field-hint mt-2">角色分离：管理员可操作执行器与设置；仅查看 / 仅事件不可写。' +
      '「一键安全停」仍需有效令牌，但任何角色的家庭成员都可使用。</p>';

    var closeFn = CH.ui.openModal({
      title: setup ? '首次设置管理员令牌' : '使用令牌登录',
      subtitle: setup ? '后端首次启动，必须设置管理员令牌' : '写操作需要管理员令牌',
      icon: 'key',
      tone: 'info',
      danger: false,
      confirmText: setup ? '设置并登录' : '登录',
      body: body,
      onConfirm: function (modal) {
        var token = (modal.querySelector('#auth-token').value || '').trim();
        var errorEl = modal.querySelector('[data-auth-error]');
        function fail(msg) {
          if (errorEl) errorEl.textContent = msg;
          return true; // 保留弹窗，便于修正
        }
        if (!token) return fail('请输入令牌');
        if (setup && token.length < 16) return fail('管理员令牌长度至少 16 位');
        if (setup) {
          var confirm = (modal.querySelector('#auth-token-2').value || '').trim();
          if (confirm !== token) return fail('两次输入的令牌不一致');
        }

        var flow = setup ? CH.api.setup(token).then(function () { return CH.api.login(token); })
                         : CH.api.login(token);
        return flow.then(function (data) {
          setSession(data);
          CH.ui.toast(setup ? '管理员令牌已设置并登录' :
            '已登录，当前角色：' + roleLabel(state.role), 'ok');
          CH.router.render();
          if (setup) {
            setupSuccessHandlers.slice().forEach(function (fn) {
              try { fn(data); } catch (e) { console.error('[auth setup handler]', e); }
            });
          }
          return false;
        }).catch(function (err) {
          if (err.status === 503) return fail('后端尚未设置管理员令牌，请改为首启设置');
          return fail('登录失败：' + err.message);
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
      CH.ui.toast('当前令牌角色为「' + roleLabel(state.role) + '」，无法' +
        (actionName || '执行此操作') + '，请换用管理员令牌', 'warn');
    } else {
      CH.ui.toast('需要管理员令牌才能' + (actionName || '执行此操作') + '，请先登录', 'warn');
    }
    openModal('login');
    return false;
  }

  function logout() {
    CH.ui.confirm({
      title: '退出登录？',
      message: '退出后云台、对讲、录像与设置操作将重新锁定；本机令牌会被清除。',
      confirmText: '退出登录',
      danger: false,
      icon: 'lock',
      tone: 'info',
      onConfirm: function () {
        clearSession();
        CH.ui.toast('已退出登录，令牌已从本机清除', 'ok');
        CH.router.render();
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
      btn.setAttribute('aria-label', isAdmin() ? '退出登录' : '使用令牌登录');
      btn.title = isAdmin() ? '管理员已登录 · 点击退出' : '使用令牌登录';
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
