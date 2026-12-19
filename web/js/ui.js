/* 通用 UI 工具：转义、格式化、弹窗、提示、设备选择器 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};

  function esc(value) {
    return String(value == null ? '' : value)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }

  function pad(n) { return String(n).padStart(2, '0'); }

  function fmtTime(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return '--:--';
    return pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function fmtDateTime(iso) {
    var d = new Date(iso);
    if (isNaN(d.getTime())) return '时间未知';
    return pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes());
  }

  function fmtSize(mb) {
    return mb >= 1024 ? (mb / 1024).toFixed(2) + ' GB' : Math.round(mb) + ' MB';
  }

  function toast(message, type) {
    var root = document.getElementById('toast-root');
    if (!root) return;
    var el = document.createElement('div');
    el.className = 'toast' + (type ? ' is-' + type : '');
    el.setAttribute('role', type === 'error' ? 'alert' : 'status');
    el.innerHTML = CH.icon(type === 'error' ? 'alert' : type === 'warn' ? 'info' : 'check') +
      '<span>' + esc(message) + '</span>';
    root.appendChild(el);
    setTimeout(function () {
      el.style.opacity = '0';
      el.style.transition = 'opacity .2s ease';
      setTimeout(function () { el.remove(); }, 220);
    }, 3600);
  }

  function openModal(options) {
    var root = document.getElementById('modal-root');
    if (!root) return function () {};
    var opts = options || {};
    var tone = opts.tone || 'danger';
    var backdrop = document.createElement('div');
    backdrop.className = 'modal-backdrop';
    backdrop.innerHTML =
      '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="modal-title">' +
        '<div class="modal-head">' +
          '<div class="modal-icon' + (tone === 'danger' ? '' : ' is-' + tone) + '">' + CH.icon(opts.icon || 'alert') + '</div>' +
          '<div><h2 id="modal-title">' + esc(opts.title || '请确认') + '</h2>' +
          (opts.subtitle ? '<p>' + esc(opts.subtitle) + '</p>' : '') + '</div>' +
        '</div>' +
        '<div class="modal-body">' + (opts.body || '') + '</div>' +
        '<div class="modal-foot">' +
          '<button class="button" type="button" data-modal-cancel>' + esc(opts.cancelText || '取消') + '</button>' +
          '<button class="button ' + (opts.danger === false ? 'button-primary' : 'button-danger') + '" type="button" data-modal-ok>' +
            esc(opts.confirmText || '确认') + '</button>' +
        '</div>' +
      '</div>';

    function close() {
      document.removeEventListener('keydown', onKey);
      backdrop.remove();
      if (lastFocus && typeof lastFocus.focus === 'function') lastFocus.focus();
    }
    function onKey(e) { if (e.key === 'Escape') close(); }
    var lastFocus = document.activeElement;

    backdrop.querySelector('[data-modal-cancel]').addEventListener('click', close);
    backdrop.querySelector('[data-modal-ok]').addEventListener('click', function () {
      var result = typeof opts.onConfirm === 'function' ? opts.onConfirm(backdrop) : false;
      if (result && typeof result.then === 'function') {
        result.then(function (keep) { if (keep !== true) close(); })
              .catch(function (err) {
                console.error('[modal]', err);
                CH.toast('操作失败：' + (err && err.message ? err.message : '未知错误'), 'error');
              });
        return;
      }
      if (result !== true) close();
    });
    backdrop.addEventListener('mousedown', function (e) { if (e.target === backdrop) close(); });
    document.addEventListener('keydown', onKey);
    root.appendChild(backdrop);
    setTimeout(function () {
      var first = backdrop.querySelector('[data-modal-ok]');
      if (first) first.focus();
    }, 0);
    return close;
  }

  function confirm(options) {
    var opts = options || {};
    return openModal({
      title: opts.title,
      subtitle: opts.subtitle,
      icon: opts.icon || 'alert',
      tone: opts.tone || 'danger',
      danger: opts.danger !== false,
      confirmText: opts.confirmText,
      cancelText: opts.cancelText,
      body: '<p style="margin:0">' + esc(opts.message || '') + '</p>' +
        (opts.detail ? '<div class="mt-3">' + infoHint(opts.detail, 'warn', '补充说明') +
          '<span class="small muted"> 补充说明</span></div>' : ''),
      onConfirm: opts.onConfirm
    });
  }

  function noteBox(text, tone, icon) {
    return '<div class="note-box' + (tone ? ' is-' + tone : '') + '">' +
      CH.icon(icon || 'info') + '<span>' + text + '</span></div>';
  }

  /* 信息按钮：默认只显示一个 ⓘ 图标，hover/focus 时才展开气泡，不占布局。
   * text 允许 HTML（各视图传入的是静态安全文案）。tone 可选 warn/danger/ok。 */
  function infoHint(text, tone, label) {
    var cls = tone ? ' is-' + tone : '';
    var aria = label ? esc(label) : '查看说明';
    return '<span class="info-hint' + cls + '" tabindex="0" role="button" aria-label="' + aria + '">' +
      'i<span class="info-hint-bubble' + cls + '" role="tooltip">' + text + '</span></span>';
  }

  function emptyState(title, desc, icon) {
    return '<div class="empty-state">' + CH.icon(icon || 'image') +
      '<strong>' + esc(title) + '</strong><span>' + esc(desc || '') + '</span></div>';
  }

  function pageHead(title, desc, actions) {
    return '<div class="page-head"><div><h1>' + esc(title) + '</h1><p>' + esc(desc) + '</p></div>' +
      (actions ? '<div class="page-head-actions">' + actions + '</div>' : '') + '</div>';
  }

  function devicePickerHTML(label) {
    var devices = CH.store.state.devices;
    var options = devices.map(function (d) {
      return '<option value="' + esc(d.ID) + '"' + (d.ID === CH.store.state.selectedDeviceId ? ' selected' : '') + '>' +
        esc(d.Name) + ' · ' + esc(CH.store.PROTOCOL_LABELS[d.Protocol] || d.Protocol) + '</option>';
    }).join('');
    return '<div class="device-picker">' + CH.icon('camera') +
      '<label class="faint small nowrap" for="device-picker-select">' + esc(label || '当前设备') + '</label>' +
      '<select id="device-picker-select" aria-label="选择设备">' + options + '</select></div>';
  }

  function bindDevicePicker(onChange) {
    var sel = document.getElementById('device-picker-select');
    if (!sel) return;
    sel.addEventListener('change', function () {
      CH.store.set({ selectedDeviceId: sel.value, talkActiveDeviceId: null }, 'device');
      if (typeof onChange === 'function') onChange(sel.value);
    });
  }

  function switchHTML(id, label, checked, note, disabled) {
    return '<label class="switch" for="' + esc(id) + '">' +
      '<input type="checkbox" id="' + esc(id) + '"' + (checked ? ' checked' : '') + (disabled ? ' disabled' : '') + '>' +
      '<span class="switch-track" aria-hidden="true"></span>' +
      '<span class="switch-label">' + esc(label) + (note ? '<span class="switch-note">' + esc(note) + '</span>' : '') + '</span>' +
      '</label>';
  }

  function statusBadge(device) {
    if (!device.Online || !device.Enabled) {
      // 离线时把流注册失败原因挂到信息按钮 hover 显示，避免用户只看到笼统的"离线"。
      var reason = device.StreamError
        ? '流未就绪：' + esc(device.StreamError) + '。请检查设备地址与 go2rtc 连接。'
        : '流尚未注册成功或设备已停用。';
      return '<span class="badge badge-danger badge-dot">离线</span>' + infoHint(reason, 'warn', '离线原因');
    }
    return '<span class="badge badge-ok badge-dot">在线</span>';
  }

  CH.ui = {
    esc: esc,
    fmtTime: fmtTime,
    fmtDateTime: fmtDateTime,
    fmtSize: fmtSize,
    toast: toast,
    openModal: openModal,
    confirm: confirm,
    noteBox: noteBox,
    infoHint: infoHint,
    emptyState: emptyState,
    pageHead: pageHead,
    devicePickerHTML: devicePickerHTML,
    bindDevicePicker: bindDevicePicker,
    switchHTML: switchHTML,
    statusBadge: statusBadge
  };
})(window);
