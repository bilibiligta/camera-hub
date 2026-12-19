/* 执行器安全约束：停止/恢复由设置页管理员入口触发；顶栏无全局停用/静音按钮 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  function stopped() { return !!CH.store.state.settings.safetyStopped; }

  function statusHTML() {
    var s = CH.store.state.settings;
    if (CH.store.state.backendError) {
      return '<span class="status-pill is-offline">后端未连接 · 操作未生效</span>';
    }
    var role = CH.auth.isAdmin() ? '管理员已登录' : '仅查看';
    if (s.safetyStopped) {
      return '<span class="status-pill is-stopped">执行器已停用 · 仅查看</span>';
    }
    return '<span class="status-pill">' +
      (CH.api.isDemo() ? '演示模式 · 未连接后端' : role) + '</span>';
  }

  function allActuatorsDisabled() {
    var s = CH.store.state.settings;
    return {
      ptz: s.safetyStopped || !s.ptzEnabled,
      talk: s.safetyStopped || !s.talkEnabled,
      record: s.safetyStopped || !s.recordEnabled,
      automation: s.safetyStopped || !s.automationEnabled
    };
  }

  /* 停用所有执行器：设置页管理员入口，调用后端安全停 */
  function stop() {
    if (!CH.auth.requireAdmin('停用所有执行器')) return;
    CH.ui.confirm({
      title: '停用所有执行器？',
      message: '将立即停用本平台的云台控制、对讲、声音采集和录像，并结束正在进行的对讲。',
      confirmText: '确认停用',
      subtitle: '仅管理员可操作，需要时可在设置页逐项重新启用',
      detail: '仅停用本平台控制能力，<strong>不影响摄像头本体</strong>：厂商客户端与本地 RTSP 仍可正常使用。',
      icon: 'shield',
      onConfirm: function () {
        return CH.api.safetyStop().then(function (res) {
          if (!res.ok) {
            CH.ui.toast('停用失败：' + (res.error || '未知错误'), 'error');
            return;
          }
          CH.store.emit('ptz-stop');
          CH.store.updateSettings({
            safetyStopped: true,
            ptzEnabled: false,
            talkEnabled: false,
            recordEnabled: false,
            automationEnabled: false
          });
          CH.store.set({ talkActiveDeviceId: null, lastAction: '已停用所有执行器' }, 'safety');
          CH.ui.toast(res && res.demo
            ? '演示模式：界面已切换为停用状态，指令未下发设备'
            : '已停用云台、对讲、声音采集与录像', 'warn');
          CH.router.render();
        });
      }
    });
  }

  /* 恢复安全默认：清除停用态，执行器仍保持停用，需逐项手动启用 */
  function restore() {
    if (!CH.auth.requireAdmin('恢复安全默认')) return;
    CH.ui.confirm({
      title: '恢复安全默认状态？',
      message: '将解除停用锁存，但云台、对讲、声音采集与录像仍保持停用，需要时请逐项手动启用。',
      confirmText: '恢复默认',
      danger: false,
      icon: 'lock',
      tone: 'info',
      detail: '管理员操作；恢复后任何自动化仍默认关闭，不会自动驱动云台或对讲。',
      onConfirm: function () {
        return CH.api.safetyRestore().then(function (res) {
          if (!res.ok) {
            CH.ui.toast('恢复失败：' + (res.error || '未知错误'), 'error');
            return;
          }
          CH.store.updateSettings({
            safetyStopped: false,
            ptzEnabled: false,
            talkEnabled: false,
            recordEnabled: false,
            automationEnabled: false
          });
          CH.store.set({ talkActiveDeviceId: null, lastAction: '已恢复安全默认状态' }, 'safety');
          CH.ui.toast(res && res.demo
            ? '演示模式：已恢复界面安全默认，指令未下发设备'
            : '已恢复安全默认：执行器仍停用，需逐项启用', 'ok');
          CH.router.render();
        });
      }
    });
  }

  function renderChrome() {
    var banner = document.getElementById('safety-banner');
    if (banner) {
      if (CH.store.state.backendError) {
        banner.hidden = false;
        banner.classList.remove('is-safe');
        banner.innerHTML = CH.icon('alert') +
          '<span><strong>后端连接失败：</strong>' + CH.ui.esc(CH.store.state.backendError) +
          '。写操作不会生效，请检查连接后重试。</span>';
      } else if (CH.api.isDemo()) {
        banner.hidden = false;
        banner.classList.add('is-safe');
        banner.innerHTML = CH.icon('info') +
          '<span><strong>演示模式：</strong>数据为演示用途，控制指令不会下发到真实设备。</span>';
      } else {
        banner.hidden = true;
      }
    }
    var status = document.getElementById('header-status');
    if (status) status.innerHTML = statusHTML();
  }

  function bindHeader() {
    renderChrome();
    CH.store.subscribe('auth', renderChrome);
    CH.store.subscribe('safety', renderChrome);
    CH.store.subscribe('settings', renderChrome);
    CH.store.subscribe('device', renderChrome);
    CH.store.subscribe('change', renderChrome);
  }

  CH.safety = {
    stop: stop,
    restore: restore,
    stopped: stopped,
    statusHTML: statusHTML,
    allActuatorsDisabled: allActuatorsDisabled,
    renderChrome: renderChrome,
    bindHeader: bindHeader
  };
})(window);
