/* 一键安全停：最高优先级，无需鉴权，任何人在本机都可使用 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  function stopped() { return !!CH.store.state.settings.safetyStopped; }

  function statusHTML() {
    var s = CH.store.state.settings;
    if (s.safetyStopped) {
      return '<span class="status-pill is-stopped">安全态：已停用</span>';
    }
    if (CH.store.state.backendError) {
      return '<span class="status-pill is-offline">后端未连接 · 操作未生效</span>';
    }
    return '<span class="status-pill">' +
      (CH.api.isDemo() ? '演示模式 · 未连接后端' : '安全态：' + (CH.auth.isAdmin() ? '管理员已登录' : '仅查看')) + '</span>';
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

  function stop() {
    CH.ui.confirm({
      title: '确认一键安全停？',
      message: '将立即停用本平台的云台控制、对讲和录像，并结束正在进行的对讲。',
      confirmText: '确认停用',
      subtitle: '无需技术知识，2 次点击即可完成',
      detail: '仅停用本平台控制能力，<strong>不影响摄像头本体</strong>：厂商客户端与本地 RTSP 仍可正常使用。',
      icon: 'shield',
      onConfirm: function () {
        return CH.api.safetyStop().then(function (res) {
          if (!res.ok) {
            CH.ui.toast('安全停下发失败：' + (res.error || '未知错误'), 'error');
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
          CH.store.set({ talkActiveDeviceId: null, lastAction: '一键安全停已执行' }, 'safety');
          CH.ui.toast(res && res.demo
            ? '演示模式：界面已切换到安全态，指令未下发设备'
            : '已停用云台、对讲与录像，当前为安全态', 'warn');
          CH.router.render();
        });
      }
    });
  }

  function restore() {
    if (!CH.auth.requireAdmin('恢复控制')) return;
    CH.ui.confirm({
      title: '恢复安全默认状态？',
      message: '将解除安全停，但云台与对讲仍保持停用，录像也不会自动开始。需要时请逐项手动启用。',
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
            : '已恢复安全默认：云台/对讲仍停用，录像保持关闭', 'ok');
          CH.router.render();
        });
      }
    });
  }

  function renderChrome() {
    var btn = document.getElementById('emergency-stop');
    if (btn) {
      var stoppedNow = stopped();
      btn.classList.toggle('is-stopped', stoppedNow);
      btn.innerHTML = CH.icon('stop') + '<span>' + (stoppedNow ? '已安全停' : '一键安全停') + '</span>';
      btn.setAttribute('aria-label', stoppedNow
        ? '当前已安全停，云台对讲录像均已停用'
        : '一键安全停：停用云台、对讲、录像');
    }

    var status = document.getElementById('header-status');
    if (status) status.innerHTML = statusHTML();

    var banner = document.getElementById('safety-banner');
    if (banner) {
      if (CH.store.state.backendError) {
        banner.hidden = false;
        banner.classList.remove('is-safe');
        banner.innerHTML = CH.icon('alert') +
          '<span><strong>后端连接失败：</strong>' + CH.ui.esc(CH.store.state.backendError) +
          '。当前显示的为占位数据，写操作不会生效；请检查地址与令牌。</span>';
      } else if (stoppedNow) {
        banner.hidden = false;
        banner.classList.remove('is-safe');
        banner.innerHTML = CH.icon('shield') +
          '<span><strong>当前为安全态：</strong>云台、对讲、录像已全部停用。摄像头本机的厂商客户端与本地 RTSP 不受影响。</span>';
      } else if (CH.api.isDemo()) {
        banner.hidden = false;
        banner.classList.add('is-safe');
        banner.innerHTML = CH.icon('info') +
          '<span><strong>演示模式：</strong>数据为占位演示，控制指令不会下发到真实设备。</span>';
      } else {
        banner.hidden = true;
      }
    }
  }

  function bindHeader() {
    var btn = document.getElementById('emergency-stop');
    if (btn) btn.addEventListener('click', stop);
    renderChrome();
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
