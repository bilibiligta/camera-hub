/* 设备列表：真实设备 CRUD（四协议）+ 在线状态、能力标签、每设备静音 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var filter = 'all';
  var keyword = '';
  // 小米登录向导选中的设备（回填用，避免嵌套弹窗关闭后 DOM 元素失效）
  var pendingXiaomiDevice = null;

  // 协议动态字段：仅字段定义，不含任何真实地址或凭据
  var PROTOCOL_FIELDS = {
    gb28181: [
      { name: 'gb28181_device_id', label: '设备编号', placeholder: '请输入设备编号', required: true },
      { name: 'gb28181_password', label: '密码', placeholder: '留空表示不修改', type: 'password' },
      { name: 'gb28181_channel', label: '通道编号', placeholder: '请输入通道编号' },
      { name: 'media_server_url', label: '媒体服务器地址（相对路径）', placeholder: '留空表示不修改' }
    ],
    rtsp: [
      { name: 'rtsp_url', label: '主码流 URL', placeholder: '请输入 RTSP URL（部署时填写）', required: true },
      { name: 'username', label: '用户名', placeholder: '留空表示不修改' },
      { name: 'password', label: '密码', placeholder: '留空表示不修改', type: 'password' }
    ],
    onvif: [
      { name: 'onvif_endpoint', label: 'ONVIF 地址', placeholder: '请输入 ONVIF 地址（部署时填写）', required: true },
      { name: 'username', label: '用户名', placeholder: '留空表示不修改' },
      { name: 'password', label: '密码', placeholder: '留空表示不修改', type: 'password' },
      { name: 'onvif_profile', label: 'Profile', placeholder: '如 Profile1 / MainStream' }
    ],
    xiaomi: [
      { name: 'xiaomi_device_id', label: '设备地址（xiaomi://…）', placeholder: '点下方「登录小米账号」自动获取，或手动填写完整 xiaomi:// 地址', required: true },
      { name: 'xiaomi_model', label: '设备型号', placeholder: '如 chuangmi.camera.c01a01（登录后可自动填入）' }
    ]
  };

  function caps(d) {
    var list = [];
    Object.keys(d.Capabilities || {}).forEach(function (k) {
      if (d.Capabilities[k]) list.push({ key: k, label: CH.store.CAP_LABELS[k] || k });
    });
    return list;
  }

  function deviceCard(d, compact) {
    var online = d.Online && d.Enabled;
    var capList = caps(d);
    var actions =
      '<a class="button button-sm button-primary" href="#/preview" data-preview="' + CH.ui.esc(d.ID) + '">' +
        CH.icon('play') + '实时画面</a>';
    if (!compact) {
      actions += '<button class="button button-sm" type="button" data-audio="' + CH.ui.esc(d.ID) + '">' +
        CH.icon(d.AudioEnabled ? 'volume' : 'volumeOff') + (d.AudioEnabled ? '静音' : '取消静音') + '</button>' +
        '<button class="button button-sm" type="button" data-edit="' + CH.ui.esc(d.ID) + '">' +
        CH.icon('settings') + '编辑</button>' +
        '<button class="button button-sm button-danger" type="button" data-delete="' + CH.ui.esc(d.ID) + '">' +
        CH.icon('trash') + '删除</button>';
    }

    return '<article class="card device-card' + (online ? '' : ' is-offline') + '" data-device-card="' + CH.ui.esc(d.ID) + '">' +
      '<div class="device-top">' +
        '<span class="device-thumb">' + CH.icon('camera') + '</span>' +
        '<div style="min-width:0;flex:1">' +
          '<h3 class="device-name">' + CH.ui.esc(d.Name) + '</h3>' +
          '<div class="device-id">' + CH.ui.esc(d.ID) + '</div>' +
        '</div>' + CH.ui.statusBadge(d) +
      '</div>' +
      '<div class="device-meta">' +
        '<span class="badge badge-primary">' + CH.ui.esc(CH.store.PROTOCOL_LABELS[d.Protocol] || d.Protocol) + '</span>' +
        '<span class="badge">' + (d.Enabled ? '已启用' : '已停用') + '</span>' +
        '<span class="badge">' + (d.AudioEnabled ? '声音开' : '已静音') + '</span>' +
      '</div>' +
      '<div class="cap-list">' + (capList.length
        ? capList.map(function (c) { return '<span class="badge badge-info">' + c.label + '</span>'; }).join('')
        : '<span class="badge">无附加能力</span>') + '</div>' +
      (compact ? '' : '<dl class="key-value"><dt>主码流</dt><dd>' + CH.ui.esc(d.StreamURL || '未配置') + '</dd>' +
        '<dt>子码流</dt><dd>' + CH.ui.esc(d.SubStreamURL || '未配置') + '</dd></dl>') +
      '<div class="device-actions">' + actions + '</div>' +
    '</article>';
  }

  function render() {
    var s = CH.store.state;
    var protocols = ['all', 'gb28181', 'rtsp', 'onvif', 'xiaomi'];
    var labels = { all: '全部', gb28181: 'GB28181', rtsp: 'RTSP', onvif: 'ONVIF', xiaomi: '小米' };
    var chips = protocols.map(function (p) {
      return '<button class="button button-sm" type="button" data-filter="' + p + '" aria-pressed="' +
        (filter === p) + '">' + labels[p] + '</button>';
    }).join('');

    var list = s.devices.filter(function (d) {
      var matchProtocol = filter === 'all' || d.Protocol === filter;
      var matchWord = !keyword || (d.Name + ' ' + d.ID).toLowerCase().indexOf(keyword.toLowerCase()) >= 0;
      return matchProtocol && matchWord;
    });

    return CH.ui.pageHead('设备列表',
      '共 ' + s.devices.length + ' 台，覆盖 GB28181 / RTSP / ONVIF / 小米四类协议。',
      '<button class="button button-primary" type="button" id="device-add">' + CH.icon('plus') + '添加设备</button>') +
      gbServerCard() +
      '<div class="card card-pad">' +
        '<div class="row"><div class="field-inline" style="flex:1">' +
          '<div class="field" style="max-width:260px"><label for="device-search">搜索设备</label>' +
          '<input id="device-search" type="search" placeholder="按名称或 ID 搜索" value="' + CH.ui.esc(keyword) + '"></div>' +
        '</div><div class="row" id="filter-chips">' + chips + '</div></div>' +
      '</div>' +
      '<div class="section-title">设备（' + list.length + '）</div>' +
      (list.length ? '<div class="grid grid-auto">' + list.map(function (d) { return deviceCard(d, false); }).join('') + '</div>'
        : CH.ui.emptyState('没有匹配的设备', '换个协议或关键词试试，或点击「添加设备」', 'search')) +
      '<div class="mt-4">' + CH.ui.noteBox(
        '设备凭据由后端以受限权限（0600）保存在<strong>本机 /data</strong>，前端不留存、不上传云端；编辑时密码留空即保留原凭据。' +
        '所有设备<strong>默认静音</strong>，可在实时画面或此处按设备切换。', 'info') + '</div>';
  }

  /* GB28181 服务器信息卡：本程序作为国标服务器时，展示供设备端填写的注册参数。
   * 数据来自后端 /api/v1/gb28181/status，未启用或无数据时返回空字符串，不占版面。 */
  function gbServerCard() {
    var gb = CH.store.state.gb28181;
    if (!gb || !gb.enabled) return '';
    var rows = [
      ['SIP 服务器地址', gb.sip_host || '本机地址'],
      ['SIP 端口', gb.sip_port || '5060'],
      ['服务器编号', gb.server_id || '—'],
      ['认证域（Realm）', gb.realm || '—'],
      ['传输协议', gb.transport || 'UDP']
    ];
    var dl = rows.map(function (r) {
      return '<dt>' + CH.ui.esc(r[0]) + '</dt><dd class="mono">' + CH.ui.esc(r[1]) + '</dd>';
    }).join('');
    var online = Array.isArray(gb.devices) ? gb.devices.length : 0;
    return '<section class="card card-pad mt-4" id="gb-server-card">' +
      '<div class="row-between"><div><h2 style="margin:0;font-size:15px">GB28181 国标服务器</h2>' +
      '<p class="muted small" style="margin:4px 0 0">在国标摄像头/录像机里填写以下信息即可注册进本程序；已注册 ' + online + ' 台。</p></div>' +
      '<span class="badge badge-primary">已启用</span></div>' +
      '<dl class="key-value mt-3">' + dl + '</dl>' +
      '<div class="mt-2">' + CH.ui.infoHint('密码由加载项配置注入，不在此显示。国标设备仅用于视频接入与点流，告警只提醒、不驱动任何执行器。', '', '国标服务器说明') +
        '<span class="small muted"> 说明</span></div>' +
      '</section>';
  }

  /* 小米账号登录向导：账号密码 →（可选）图形验证码/二次验证 → 选择设备 → 回填地址与型号。
   * 凭据只在登录瞬间经后端转发给 go2rtc，本平台不落盘、不写日志、不回显。 */
  function openXiaomiLoginWizard() {
    var state = { account: '', region: '' };

    /* verify 阶段：go2rtc 的 apiAuth 是 switch 优先级——只要带 username/password 就会忽略
     * captcha/verify。因此本阶段只发 captcha 或 verify，绝不重发账号密码。 */
    function loginStep(verifyCtx) {
      var verify = verifyCtx || {}; // {captcha?: base64PNG, needVerify?: bool, hint?: string}
      var isVerifyPhase = !!verify.captcha || !!verify.needVerify;
      var body =
        '<div class="note-box is-warn">' + CH.icon('info') +
          '<span>账号密码仅用于本次登录，经本机后端转发给 go2rtc 换取凭据，<strong>不落盘、不上传云端</strong>。' +
          (isVerifyPhase ? '小米要求进行安全验证，请按提示完成后继续。' :
            '若小米要求短信/邮件验证或图形验证码，按提示填写后继续。') + '</span></div>' +
        (isVerifyPhase ? '' :
          '<div class="field mt-4"><label for="xm-account">小米账号</label>' +
          '<input id="xm-account" type="text" autocomplete="username" placeholder="手机号或邮箱" value="' + CH.ui.esc(state.account) + '"></div>' +
          '<div class="field mt-3"><label for="xm-password">密码</label>' +
          '<input id="xm-password" type="password" autocomplete="current-password" placeholder="小米账号密码"></div>') +
        (verify.captcha ? '<div class="field mt-3"><label for="xm-captcha">图形验证码</label>' +
          '<img src="data:image/png;base64,' + CH.ui.esc(verify.captcha) + '" alt="验证码" style="max-height:64px;border-radius:8px">' +
          '<input id="xm-captcha" type="text" placeholder="请输入上图验证码"></div>' : '') +
        (verify.needVerify ? '<div class="field mt-3"><label for="xm-verify">短信/邮件验证码</label>' +
          '<input id="xm-verify" type="text" placeholder="输入收到的验证码（verify ticket）"></div>' : '') +
        (verify.hint ? '<p class="field-hint mt-3" style="color:var(--info);font-weight:700">' + CH.ui.esc(verify.hint) + '</p>' : '') +
        '<p class="field-hint mt-3" data-xm-error style="color:var(--danger);font-weight:700"></p>';

      CH.ui.openModal({
        title: isVerifyPhase ? '小米安全验证' : '登录小米账号',
        subtitle: isVerifyPhase ? '按提示完成验证以继续登录' : '获取设备列表与播放地址',
        icon: 'key', tone: 'info', danger: false,
        confirmText: isVerifyPhase ? '提交验证' : '登录',
        body: body,
        onConfirm: function (modal) {
          var errorEl = modal.querySelector('[data-xm-error]');
          function fail(msg) { if (errorEl) errorEl.textContent = msg; return true; }
          var payload = {};
          if (isVerifyPhase) {
            // 验证阶段：只发 captcha 或 verify，绝不携带账号密码
            var captchaVal = verify.captcha ? (modal.querySelector('#xm-captcha').value || '').trim() : '';
            var verifyVal = verify.needVerify ? (modal.querySelector('#xm-verify').value || '').trim() : '';
            if (!captchaVal && !verifyVal) return fail('请填写验证码');
            if (captchaVal) payload.captcha = captchaVal;
            if (verifyVal) payload.verify = verifyVal;
          } else {
            var account = (modal.querySelector('#xm-account').value || '').trim();
            var password = modal.querySelector('#xm-password').value || '';
            if (!account) return fail('请输入小米账号');
            if (!password) return fail('请输入密码');
            state.account = account;
            payload.account = account;
            payload.password = password;
          }
          if (state.region) payload.region = state.region;
          return CH.api.xiaomiLogin(payload).then(function (res) {
            if (res.ok) { closeAndPick(); return false; }
            if (res.status === 401 && res.detail) {
              var d = res.detail;
              var hint = d.verify_phone ? ('短信已发至 ' + d.verify_phone + '。') : '';
              if (d.verify_email) hint += ('邮件已发至 ' + d.verify_email + '。');
              CH.ui.toast((hint || '需要安全验证') + '请继续', 'warn');
              // 递归重开验证步骤，携带新的验证码/验证要求
              setTimeout(function () {
                loginStep({
                  captcha: d.captcha || '',
                  needVerify: !!(d.verify_phone || d.verify_email || d.verify),
                  hint: hint
                });
              }, 0);
              return false;
            }
            return fail('登录失败：' + (res.error || '未知错误'));
          });
        }
      });
    }

    function closeAndPick() {
      // 登录成功：拉设备列表让用户选择
      CH.api.xiaomiDevices(state.region).then(function (devices) {
        if (!Array.isArray(devices) || !devices.length) {
          CH.ui.toast('登录成功但未发现设备，请确认账号下已绑定摄像头', 'warn');
          return;
        }
        var options = devices.map(function (dev, i) {
          return '<label class="check-inline" style="display:block;padding:6px 0">' +
            '<input type="radio" name="xm-device" value="' + i + '"> ' +
            CH.ui.esc(dev.name || dev.model || ('设备 ' + (i + 1))) +
            ' <span class="faint small">' + CH.ui.esc(dev.model || '') + '</span></label>';
        }).join('');
        CH.ui.openModal({
          title: '选择摄像头', subtitle: '选择后自动填入设备地址',
          icon: 'camera', tone: 'info', danger: false, confirmText: '使用此设备',
          body: '<div class="note-box">' + CH.icon('info') +
            '<span>从账号拉取到 ' + devices.length + ' 台设备。选择后会自动填入播放地址与型号，无需手动拼接。</span></div>' +
            '<div class="mt-3">' + options + '</div>',
          onConfirm: function (modal) {
            var picked = modal.querySelector('input[name="xm-device"]:checked');
            if (!picked) { CH.ui.toast('请先选择一台设备', 'warn'); return true; }
            var dev = devices[Number(picked.value)];
            var url = dev.stream_url || (dev.user_id && dev.region && dev.ip
              ? ('xiaomi://' + dev.user_id + ':' + dev.region + '@' + dev.ip + '?did=' + dev.did + '&model=' + (dev.model || ''))
              : (dev.did || ''));
            pendingXiaomiDevice = { url: url, model: dev.model || '' };
            var addrInput = document.getElementById('dev-xiaomi_device_id');
            var modelInput = document.getElementById('dev-xiaomi_model');
            if (addrInput) addrInput.value = url;
            if (modelInput && dev.model) modelInput.value = dev.model;
            // 小米云台版默认勾选云台能力，使实时画面页显示云台控制面板
            var ptzCap = document.querySelector('[name="cap-PTZ"]');
            if (ptzCap) ptzCap.checked = true;
            CH.ui.toast('已填入设备地址并勾选云台能力，请确认设备名称后保存', 'ok');
            return false;
          }
        });
      }).catch(function (err) {
        CH.ui.toast('获取设备列表失败：' + (err && err.message ? err.message : '未知错误'), 'error');
      });
    }

    loginStep(null, false);
  }

  /* ---------- 设备表单 ---------- */

  function capabilityFields(d) {
    var caps = (d && d.Capabilities) || {};
    var items = [
      ['PTZ', '云台'], ['Audio', '声音'], ['Talk', '对讲'], ['Record', '录像'], ['Events', '事件']
    ];
    return '<div class="field mt-3"><label>设备能力</label><div class="row" style="flex-wrap:wrap;gap:10px">' +
      items.map(function (it) {
        return '<label class="check-inline"><input type="checkbox" name="cap-' + it[0] + '"' +
          (caps[it[0]] ? ' checked' : '') + '> ' + it[1] + '</label>';
      }).join('') + '</div></div>';
  }

  function fieldHTML(f, value) {
    var type = f.type || 'text';
    var v = value !== undefined && value !== null ? value : '';
    return '<div class="field mt-3"><label for="dev-' + f.name + '">' + CH.ui.esc(f.label) + '</label>' +
      '<input id="dev-' + f.name + '" name="' + f.name + '" type="' + type + '" ' +
      'placeholder="' + CH.ui.esc(f.placeholder || '') + '" value="' + CH.ui.esc(v) + '"' +
      (f.required ? ' required' : '') + '></div>';
  }

  function protocolFieldsHTML(protocol, d) {
    var html = PROTOCOL_FIELDS[protocol].map(function (f) {
      // 编辑时凭据字段一律留空，不回填（后端也不返回凭据）
      var isSecret = f.type === 'password';
      return fieldHTML(f, isSecret ? '' : '');
    }).join('');
    // 小米：登录账号向导入口（登录后可自动拉取设备地址与型号）。
    if (protocol === 'xiaomi') {
      html += '<div class="mt-3"><button class="button" type="button" id="xiaomi-login-btn">' +
        CH.icon('key') + '登录小米账号并获取设备</button></div>';
    }
    return html;
  }

  function openDeviceForm(d) {
    var editing = !!d;
    var protocol = editing ? d.Protocol : 'rtsp';
    var fieldsFor = function (p) {
      return PROTOCOL_FIELDS[p].map(function (f) {
        var val = (editing && f.type !== 'password') ? (d[f.name] || '') : '';
        return fieldHTML(f, val);
      }).join('');
    };

    var protocolOptions = ['gb28181', 'rtsp', 'onvif', 'xiaomi'].map(function (p) {
      return '<option value="' + p + '"' + (protocol === p ? ' selected' : '') + '>' +
        CH.store.PROTOCOL_LABELS[p] + '</option>';
    }).join('');

    var body =
      '<div>' + CH.ui.infoHint(
        '设备凭据由后端保存在本机 /data，前端不留存；编辑时密码留空即保留原凭据。' +
        '小米设备请点「登录小米账号并获取设备」自动拉取地址与型号（登录经本机后端转发，不落盘）；也可手动填写完整 xiaomi:// 地址。', '', '设备填写说明') +
        '<span class="small muted"> 填写说明</span></div>' +
      '<div class="field mt-4"><label for="dev-name">设备名称</label>' +
        '<input id="dev-name" name="name" type="text" placeholder="给设备起个好记的名字" ' +
        'value="' + CH.ui.esc(editing ? d.Name : '') + '" required></div>' +
      '<div class="field mt-3"><label for="dev-protocol">接入协议</label>' +
        '<select id="dev-protocol" name="protocol"' + (editing ? ' disabled' : '') + '>' + protocolOptions + '</select></div>' +
      (editing ? '' : '') +
      '<div data-protocol-fields>' + fieldsFor(protocol) + '</div>' +
      capabilityFields(d) +
      '<div class="field mt-3"><label class="check-inline">' +
        '<input type="checkbox" name="enabled"' + (!editing || d.Enabled ? ' checked' : '') + '> 启用该设备</label></div>' +
      '<p class="field-hint mt-3" data-device-error style="color:var(--danger);font-weight:700"></p>';

    var closeFn = CH.ui.openModal({
      title: editing ? '编辑设备' : '添加设备',
      subtitle: editing ? '修改设备配置与能力' : '按协议填写接入信息',
      icon: 'camera',
      tone: 'info',
      danger: false,
      confirmText: editing ? '保存修改' : '添加设备',
      body: body,
      onConfirm: function (modal) {
        var name = (modal.querySelector('[name="name"]').value || '').trim();
        var enabled = modal.querySelector('[name="enabled"]').checked;
        var errorEl = modal.querySelector('[data-device-error]');
        function fail(msg) { if (errorEl) errorEl.textContent = msg; return true; }
        if (!name) return fail('请输入设备名称');

        var selectedProtocol = editing ? d.Protocol : modal.querySelector('[name="protocol"]').value;
        var payload = {
          name: name,
          protocol: selectedProtocol,
          enabled: enabled,
          capabilities: {
            PTZ: !!modal.querySelector('[name="cap-PTZ"]').checked,
            Audio: !!modal.querySelector('[name="cap-Audio"]').checked,
            Talk: !!modal.querySelector('[name="cap-Talk"]').checked,
            Record: !!modal.querySelector('[name="cap-Record"]').checked,
            Events: !!modal.querySelector('[name="cap-Events"]').checked
          }
        };
        if (editing) payload.id = d.ID;

        var fields = PROTOCOL_FIELDS[selectedProtocol] || [];
        for (var i = 0; i < fields.length; i++) {
          var f = fields[i];
          var input = modal.querySelector('[name="' + f.name + '"]');
          var v = input ? (input.value || '').trim() : '';
          if (f.required && !v && !editing) return fail('请填写' + f.label);
          if (v) payload[f.name] = v; // 留空即不下发，编辑时保留原凭据
        }
        // 小米登录向导选中的设备：若输入框未回填（弹窗重建）则用暂存值兜底
        if (selectedProtocol === 'xiaomi' && pendingXiaomiDevice) {
          if (!payload.xiaomi_device_id) payload.xiaomi_device_id = pendingXiaomiDevice.url;
          if (!payload.xiaomi_model && pendingXiaomiDevice.model) payload.xiaomi_model = pendingXiaomiDevice.model;
        }

        if (!CH.auth.requireAdmin(editing ? '修改设备' : '添加设备')) return true;
        var task = editing ? CH.api.updateDevice(d.ID, payload) : CH.api.createDevice(payload);
        return task.then(function (res) {
          if (!res.ok) return fail('保存失败：' + (res.error || '未知错误'));
          CH.ui.toast((res.demo ? '演示模式：' : '') + (editing ? '设备已更新' : '设备已添加'), 'ok');
          pendingXiaomiDevice = null;
          return reloadDevices();
        });
      }
    });

    // 协议切换时重绘协议专有字段（新建时）
    function bindXmBtn() {
      var xmBtn = document.getElementById('xiaomi-login-btn');
      if (xmBtn) xmBtn.addEventListener('click', function () { openXiaomiLoginWizard(); });
    }
    bindXmBtn();
    if (!editing) {
      var select = document.querySelector('#dev-protocol');
      if (select) select.addEventListener('change', function () {
        var wrap = document.querySelector('[data-protocol-fields]');
        if (wrap) wrap.innerHTML = protocolFieldsHTML(select.value, null);
        bindXmBtn();
      });
    }
    return closeFn;
  }

  function confirmDelete(d) {
    CH.ui.confirm({
      title: '删除设备？',
      message: '将删除设备「' + d.Name + '」' + '（' + d.ID + '），并清理该设备的录像策略与流。此操作不可恢复。',
      confirmText: '确认删除',
      icon: 'trash',
      tone: 'danger',
      detail: '删除会影响该设备的本地录像与配置；摄像头本体的厂商客户端与本地 RTSP 不受影响。',
      onConfirm: function () {
        if (!CH.auth.requireAdmin('删除设备')) return true;
        return CH.api.deleteDevice(d.ID).then(function (res) {
          if (!res.ok) { CH.ui.toast('删除失败：' + (res.error || '未知错误'), 'error'); return true; }
          CH.ui.toast((res.demo ? '演示模式：' : '') + '设备已删除', 'warn');
          return reloadDevices();
        });
      }
    });
  }

  function reloadDevices() {
    if (CH.api.isDemo()) { CH.router.render(); return Promise.resolve(null); }
    return CH.api.loadDevices().then(function (list) {
      if (Array.isArray(list)) CH.store.state.devices = list.map(CH.normalizeDevice);
      if (!CH.store.state.devices.some(function (d) { return d.ID === CH.store.state.selectedDeviceId; })) {
        CH.store.state.selectedDeviceId = CH.store.state.devices[0] ? CH.store.state.devices[0].ID : null;
      }
      CH.store.emit('device');
      CH.router.render();
      return list;
    }).catch(function (err) {
      CH.ui.toast('设备列表刷新失败：' + err.message, 'error');
      CH.router.render();
    });
  }

  function mount() {
    document.querySelectorAll('[data-filter]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        filter = btn.getAttribute('data-filter');
        CH.router.render();
      });
    });
    var search = document.getElementById('device-search');
    if (search) {
      search.addEventListener('input', function () {
        keyword = search.value;
        var cards = document.querySelectorAll('[data-device-card]');
        cards.forEach(function (card) {
          var id = card.getAttribute('data-device-card');
          var d = CH.store.state.devices.find(function (x) { return x.ID === id; });
          var show = d && (filter === 'all' || d.Protocol === filter) &&
            (!keyword || (d.Name + ' ' + d.ID).toLowerCase().indexOf(keyword.toLowerCase()) >= 0);
          card.hidden = !show;
        });
      });
    }
    document.querySelectorAll('[data-preview]').forEach(function (a) {
      a.addEventListener('click', function (e) { e.preventDefault(); selectDevice(a.getAttribute('data-preview')); });
    });
    document.querySelectorAll('[data-audio]').forEach(function (btn) {
      btn.addEventListener('click', function () { CH.toggleDeviceAudio(btn.getAttribute('data-audio')); });
    });
    document.querySelectorAll('[data-edit]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var d = CH.store.state.devices.find(function (x) { return x.ID === btn.getAttribute('data-edit'); });
        if (d) openDeviceForm(d);
      });
    });
    document.querySelectorAll('[data-delete]').forEach(function (btn) {
      btn.addEventListener('click', function () {
        var d = CH.store.state.devices.find(function (x) { return x.ID === btn.getAttribute('data-delete'); });
        if (d) confirmDelete(d);
      });
    });
    var add = document.getElementById('device-add');
    if (add) add.addEventListener('click', function () { openDeviceForm(null); });
  }

  CH.deviceCard = deviceCard;
  CH.router.register('devices', { title: '设备', render: render, mount: mount });
})(window);
