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

  var modalSerial = 0;
  function openModal(options) {
    var root = document.getElementById('modal-root');
    if (!root) return function () {};
    var opts = options || {};
    var tone = opts.tone || 'danger';
    var titleId = 'modal-title-' + (++modalSerial);
    var lastFocus = document.activeElement;
    var closed = false;
    var backdrop = document.createElement('div');
    backdrop.className = 'modal-backdrop';
    backdrop.innerHTML =
      '<div class="modal" role="dialog" aria-modal="true" aria-labelledby="' + titleId + '">' +
        '<div class="modal-head">' +
          '<div class="modal-icon' + (tone === 'danger' ? '' : ' is-' + tone) + '">' + CH.icon(opts.icon || 'alert') + '</div>' +
          '<div><h2 id="' + titleId + '">' + esc(opts.title || '请确认') + '</h2>' +
          (opts.subtitle ? '<p>' + esc(opts.subtitle) + '</p>' : '') + '</div>' +
        '</div>' +
        '<div class="modal-body">' + (opts.body || '') + '</div>' +
        '<div class="modal-foot">' +
          '<button class="button" type="button" data-modal-cancel>' + esc(opts.cancelText || '取消') + '</button>' +
          '<button class="button ' + (opts.danger === false ? 'button-primary' : 'button-danger') + '" type="button" data-modal-ok>' +
            esc(opts.confirmText || '确认') + '</button>' +
        '</div>' +
      '</div>';

    var ok = backdrop.querySelector('[data-modal-ok]');
    function isTop() { return !closed && root.lastElementChild === backdrop; }
    function close() {
      if (closed) return;
      var restore = isTop();
      closed = true;
      document.removeEventListener('keydown', onKey);
      backdrop.querySelectorAll('input[type="password"]').forEach(function (field) { field.value = ''; });
      backdrop.remove();
      if (typeof opts.onClose === 'function') opts.onClose();
      if (!restore) return;
      if (root.lastElementChild) root.lastElementChild.inert = false;
      if (lastFocus && lastFocus.isConnected && typeof lastFocus.focus === 'function') lastFocus.focus();
    }
    function onKey(e) {
      if (e.key !== 'Escape' || e.defaultPrevented || !isTop()) return;
      e.preventDefault();
      close();
    }
    function failed() {
      if (closed) return;
      // 接口异常可能包含请求地址或凭据，不在弹窗和控制台透传。
      ok.disabled = false;
      toast('操作未完成，请检查连接后重试', 'error');
    }

    backdrop.querySelector('[data-modal-cancel]').addEventListener('click', close);
    ok.addEventListener('click', function () {
      if (!isTop() || ok.disabled) return;
      var result;
      try {
        result = typeof opts.onConfirm === 'function' ? opts.onConfirm(backdrop) : false;
      } catch (_) {
        failed();
        return;
      }
      if (result && typeof result.then === 'function') {
        ok.disabled = true;
        result.then(function (keep) {
          if (closed) return;
          if (keep !== true) close();
          else ok.disabled = false;
        }, failed);
        return;
      }
      if (result !== true) close();
    });
    backdrop.addEventListener('mousedown', function (e) { if (e.target === backdrop && isTop()) close(); });
    document.addEventListener('keydown', onKey);
    if (root.lastElementChild) root.lastElementChild.inert = true;
    root.appendChild(backdrop);
    if (typeof opts.onOpen === 'function') opts.onOpen(backdrop);
    setTimeout(function () {
      if (!isTop()) return;
      var first = backdrop.querySelector('input:not([disabled]):not([type="hidden"])');
      (first || ok).focus();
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
    if (!device.Enabled) return '<span class="badge">已停用</span>';
    if (device.StreamError) return '<span class="badge badge-danger">连接失败</span>' +
      infoHint(esc(device.StreamError), 'warn', '媒体连接失败');
    if (device.Protocol === 'xiaomi') return device.StreamReady ?
      '<span class="badge badge-info">中继已注册</span>' : '<span class="badge">等待中继</span>';
    if (device.StreamReady) return '<span class="badge badge-info">正在收流</span>';
    return '<span class="badge">' + (device.MediaInputs ? '等待视频' : '按需待机') + '</span>';
  }

  function mediaSummary(device) {
    if (device.Protocol === 'xiaomi') return '小米中继';
    return (device.MediaInputs || 0) + ' 路取流 · ' + (device.MediaReaders || 0) + ' 个读取端';
  }

  CH.ui = {
    mediaSummary: mediaSummary,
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
