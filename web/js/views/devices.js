/* 设备列表：真实设备 CRUD（五协议）+ 在线状态、能力标签、每设备静音 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var filter = 'all';
  var keyword = '';

  // 常见厂商的 ONVIF 服务路径模板。端口和账号仍由用户确认，模板只填地址。
  var ONVIF_TEMPLATES = [
    ['generic', '通用（IP:端口）', ''],
    ['hikvision', '海康威视', '/onvif/device_service'],
    ['dahua', '大华', '/onvif/device_service'],
    ['mercury', '水星/TP-Link', '/onvif/device_service'],
    ['uniview', '宇视', '/onvif/device_service']
  ];

  // 协议动态字段：仅字段定义，不含任何真实地址或凭据
  var PROTOCOL_FIELDS = {
    gb28181: [
      { name: 'gb28181_device_id', label: '设备编号', placeholder: '请输入设备编号', required: true },
      { name: 'gb28181_password', label: '外部媒体服务器密码（可选）', placeholder: '内置平台注册无需填写', type: 'password' },
      { name: 'gb28181_channel', label: '通道编号', placeholder: '请填写设备上报的通道编号', required: true },
      { name: 'media_server_url', label: '外部媒体服务器（可选）', placeholder: '留空使用内置国标服务器' }
    ],
    rtsp: [
      { name: 'rtsp_url', label: '主码流 URL', placeholder: '请输入 RTSP URL（部署时填写）', required: true },
      { name: 'sub_stream_url', label: 'RTSP 子码流地址（可选）', placeholder: '留空保留原值' },
      { name: 'username', label: '用户名', placeholder: '留空表示不修改' },
      { name: 'password', label: '设备密码', placeholder: '编辑时留空保留原密码', type: 'password' }
    ],
    xm: [
      { name: 'rtsp_url', label: 'RTSP 视频地址', placeholder: '输入相机提供的完整 RTSP 地址', required: true },
      { name: 'sub_stream_url', label: 'RTSP 子码流地址（可选）', placeholder: '留空保留原值' },
      { name: 'username', label: '本地用户名', placeholder: '留空保留原值' },
      { name: 'password', label: '本地密码', type: 'password', placeholder: '留空保留原值' },
      { name: 'xm_endpoint', label: 'DVRIP 地址（可选）', placeholder: '默认使用 RTSP 主机和端口 34567' },
      { name: 'xm_channel', label: 'DVRIP 通道（从 0 开始）', type: 'number', placeholder: '默认 0' }
    ],
    onvif: [
      { name: 'onvif_endpoint', label: 'ONVIF 地址', placeholder: 'IP、IP:端口 或完整的设备服务地址', required: true },
      { name: 'rtsp_url', label: '独立 RTSP 主码流（可选）', placeholder: '可含独立 RTSP 凭据，不使用 ONVIF 密码' },
      { name: 'sub_stream_url', label: 'RTSP 子码流地址（可选）', placeholder: '留空保留原值' },
      { name: 'username', label: '用户名', placeholder: '留空表示不修改' },
      { name: 'password', label: '设备密码', placeholder: '编辑时留空保留原密码', type: 'password' },
      { name: 'onvif_profile', label: '主码流 Profile（可选）', placeholder: '留空自动选择，也可填写设备的 Profile 标识' }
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

  function canChooseTalk(protocol) {
    return protocol === 'rtsp' || protocol === 'onvif';
  }

  function talkName(d) {
    if (!d.Capabilities || !d.Capabilities.Talk) return '未启用';
    return d.TalkProtocol === 'multitrans' ? 'MULTITRANS' : '标准 RTSP 回传';
  }

  function deviceCard(d, compact) {
    var online = d.Enabled && !d.StreamError;
    d.AudioEnabled = CH.WebRTCPlayer.isAudioEnabled(d.ID);
    var capList = caps(d);
    var actions =
      '<a class="button button-sm button-primary" href="#/preview" data-preview="' + CH.ui.esc(d.ID) + '">' +
        CH.icon('play') + '实时画面</a>';
    if (!compact) {
      actions += '<button class="button button-sm" type="button" data-audio="' + CH.ui.esc(d.ID) + '">' +
        CH.icon(d.AudioEnabled ? 'volume' : 'volumeOff') + (d.AudioEnabled ? '关闭预览声音' : '开启预览声音') + '</button>' +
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
        '<span class="badge">' + (d.AudioEnabled ? '本机播放声音' : '本机静音') + '</span>' +
      '</div>' +
      '<div class="cap-list">' + (capList.length
        ? capList.map(function (c) { return '<span class="badge badge-info">' + c.label + '</span>'; }).join('')
        : '<span class="badge">无附加能力</span>') + '</div>' +
      (compact ? '' : '<dl class="key-value"><dt>主码流</dt><dd>' + (d.StreamReady ? '已注册' : '按需连接') + '</dd>' +
        '<dt>子码流</dt><dd>' + (d.SubStreamURL ? '已配置' : '未配置') + '</dd>' +
        (canChooseTalk(d.Protocol) ? '<dt>对讲方式</dt><dd>' + talkName(d) + '</dd>' : '') + '</dl>') +
      '<div class="device-actions">' + actions + '</div>' +
    '</article>';
  }

  function render() {
    var s = CH.store.state;
    var protocols = ['all', 'gb28181', 'rtsp', 'onvif', 'xiaomi', 'xm'];
    var labels = { all: '全部', gb28181: 'GB28181', rtsp: 'RTSP', onvif: 'ONVIF', xiaomi: '小米', xm: 'XM / iCSee' };
    var chips = protocols.map(function (p) {
      return '<button class="button button-sm" type="button" data-filter="' + p + '" aria-pressed="' +
        (filter === p) + '">' + labels[p] + '</button>';
    }).join('');

    var list = s.devices.filter(function (d) {
      var matchProtocol = filter === 'all' || d.Protocol === filter;
      var matchWord = !keyword || (d.Name + ' ' + d.ID).toLowerCase().indexOf(keyword.toLowerCase()) >= 0;
      return matchProtocol && matchWord;
    });

    return '<div class="card device-tools">' +
      '<button class="button button-primary" type="button" id="device-add">' + CH.icon('plus') + '添加设备</button>' +
      (s.gb28181?.enabled ? '<button class="button" type="button" id="gb-toggle" aria-controls="gb-server-card" aria-expanded="false">国标设备 · ' + Number(s.gb28181.device_count || 0) + ' ▾</button>' :
        '<a class="button" href="#/settings">国标设置</a>') +
      '<input id="device-search" type="search" aria-label="搜索设备" placeholder="搜索名称或 ID" value="' + CH.ui.esc(keyword) + '">' +
      '<div class="row" id="filter-chips">' + chips + '</div></div>' + gbServerCard() +
      '<div class="section-title">设备（' + list.length + '）</div>' +
      (list.length ? '<div class="grid grid-auto">' + list.map(function (d) { return deviceCard(d, false); }).join('') + '</div>'
        : CH.ui.emptyState('没有匹配的设备', '换个协议或关键词试试，或点击「添加设备」', 'search')) +
      '<div class="mt-4">' + CH.ui.noteBox(
        '设备配置以受限权限（0600）保存在<strong>本机 /data</strong>，编辑时接入字段留空保留原值。小米账号登录和设备发现需要连接小米云。' +
        '所有设备<strong>默认静音</strong>，可在实时画面或此处按设备切换。', 'info') + '</div>';
  }

  /* GB28181 服务器信息卡：本程序作为国标服务器时，展示供设备端填写的注册参数。
   * 数据来自后端 /api/v1/gb28181/status，未启用或无数据时返回空字符串，不占版面。 */
  function gbServerCard() {
    var gb = CH.store.state.gb28181;
    if (!gb || !gb.enabled) return '';
    var rows = [
      ['SIP 服务器地址', gb.sip_host && !['0.0.0.0','::'].includes(gb.sip_host) ? gb.sip_host : '请填写 HAOS 局域网地址'],
      ['SIP 端口', gb.sip_port || '5060'],
      ['服务器编号', gb.server_id || '—'],
      ['认证域（Realm）', gb.realm || '—'],
      ['SIP 传输', 'UDP / TCP'], ['媒体传输', gb.transport || 'UDP']
    ];
    var dl = rows.map(function (r) {
      return '<dt>' + CH.ui.esc(r[0]) + '</dt><dd class="mono">' + CH.ui.esc(r[1]) + '</dd>';
    }).join('');
    var online = gb.device_count || 0;
    var channels = (gb.devices || []).map(function (dev) {
      return '<div class="gb-unit"><strong>' + CH.ui.esc(dev.name || dev.id) + (dev.status === 'online' ? ' · 在线' : ' · 离线') + '</strong>' +
        (dev.channels || []).map(function (ch) {
          return '<button type="button" class="button button-sm" data-gb-channel="' + CH.ui.esc(ch.id) + '"' +
            (dev.status === 'online' && CH.auth.isAdmin() ? '' : ' disabled') + '>预览 ' + CH.ui.esc(ch.name || ch.id) + '</button>' +
            (CH.auth.isAdmin() ? '<button type="button" class="button button-sm" data-gb-add="' + CH.ui.esc(ch.id) +
             '" data-gb-parent="' + CH.ui.esc(dev.id) + '" data-gb-title="' + CH.ui.esc(ch.name || dev.name || ch.id) +
             '">加入设备列表</button>' : '');
        }).join('') + '</div>';
    }).join('');
    return '<section class="card card-pad mt-4" id="gb-server-card" hidden>' +
      '<div class="row-between"><div><h2 style="margin:0;font-size:15px">GB28181 国标服务器</h2>' +
      '<p class="muted small" style="margin:4px 0 0">在国标摄像头/录像机里填写以下信息即可注册进本程序；已注册 ' + online + ' 台。</p></div>' +
      '<span class="badge badge-primary">已启用</span></div>' +
      '<div class="gb-columns"><dl class="key-value">' + dl + '</dl><div class="gb-units">' + channels + '</div></div>' +
      '<dialog id="gb-dialog"><div class="row"><button class="button" type="button" data-gb-close>关闭预览</button><button class="button" type="button" data-gb-sound>开启预览声音</button></div><div class="player-stage"></div></dialog>' +
      '<div class="mt-2">' + CH.ui.infoHint('密码由加载项配置注入，不在此显示。选择已注册通道加入设备列表后可进行录像、云台和对讲。告警只产生提醒。', '', '国标服务器说明') +
        '<span class="small muted"> 说明</span></div>' +
      '</section>';
  }

  // 向导只维护当前这一次登录。保留原表单及编辑目标，取消后忽略所有迟到响应。
  function openXiaomiLoginWizard(form, button) {
    if (button.disabled || !CH.auth.requireAdmin('登录小米账号')) return;
    if (CH.api.isDemo()) return CH.ui.toast('演示模式不登录小米账号', 'warn');
    var controller = typeof AbortController === 'function' ? new AbortController() : null;
    var signal = controller ? controller.signal : undefined;
    var closed = false;
    var stage = 'account';
    var region = '';
    var devices = [];
    var regions = [
      ['', '中国大陆'], ['de', '欧洲（de）'], ['sg', '新加坡（sg）'], ['us', '美国（us）'],
      ['tw', '台湾（tw）'], ['ru', '俄罗斯（ru）'], ['in', '印度（in）'], ['i2', '印度（i2）']
    ];
    var accountFields =
      '<div class="note-box is-warn">' + CH.icon('info') +
        '<span>登录和查询设备会连接小米云。登录令牌由本机 go2rtc 管理，设备表单不会保存账号密码。</span></div>' +
      '<div class="field mt-3"><label for="xm-region">米家地区</label><select id="xm-region">' +
        regions.map(function (r) { return '<option value="' + r[0] + '">' + r[1] + '</option>'; }).join('') + '</select></div>' +
      '<div class="field mt-3"><label for="xm-account">小米账号</label>' +
        '<input id="xm-account" type="text" autocomplete="off" placeholder="手机号或邮箱"></div>' +
      '<div class="field mt-3"><label for="xm-password">密码</label>' +
        '<input id="xm-password" type="password" autocomplete="off" placeholder="小米账号密码"></div>';

    function active() {
      return !closed && form.isConnected && form.querySelector('#dev-protocol').value === 'xiaomi';
    }
    function step(modal, next, title, action, fields) {
      stage = next;
      modal.querySelector('h2').textContent = title;
      modal.querySelector('[data-modal-ok]').textContent = action;
      modal.querySelector('[data-xm-panel]').innerHTML = fields;
      var first = modal.querySelector('[data-xm-panel] input');
      if (first) first.focus();
    }
    function challenge(modal, detail) {
      // go2rtc 每次只接收一种验证材料，不重复发送账号和密码。
      if (detail.captcha) {
        step(modal, 'captcha', '小米安全验证', '提交验证码',
          '<div class="field"><label for="xm-captcha">图形验证码</label>' +
          '<img src="data:image/png;base64,' + CH.ui.esc(detail.captcha) + '" alt="验证码" style="max-height:64px">' +
          '<input id="xm-captcha" autocomplete="off" type="text"></div>');
      } else {
        var label = detail.verify_phone ? '短信验证码' : detail.verify_email ? '邮件验证码' : '短信或邮件验证码';
        step(modal, 'verify', '小米安全验证', '提交验证码',
          '<div class="field"><label for="xm-verify">' + label + '</label>' +
          '<input id="xm-verify" autocomplete="one-time-code" type="text"></div>');
      }
    }
    function validSource(dev) {
      if (!dev || typeof dev.stream_url !== 'string') return false;
      try {
        var url = new URL(dev.stream_url);
        return url.protocol === 'xiaomi:' && !!url.hostname && !url.hash && !!url.searchParams.get('did');
      } catch (_) {
        return false;
      }
    }
    function pick(modal, fail) {
      var selected = modal.querySelector('input[name="xm-device"]:checked');
      var dev = selected && devices[Number(selected.value)];
      if (!dev) return fail('请先选择一台摄像头');
      form.querySelector('#dev-xiaomi_device_id').value = dev.stream_url;
      form.querySelector('#dev-xiaomi_model').value = dev.model || '';
      var name = form.querySelector('#dev-name');
      if (!name.value.trim()) name.value = dev.name || dev.model || '小米摄像头';
      form.querySelector('[data-device-error]').textContent = '';
      CH.ui.toast('已填入设备地址和型号，请确认后保存', 'ok');
      return false;
    }

    button.disabled = true;
    CH.ui.openModal({
      title: '登录小米账号', icon: 'key', tone: 'info', danger: false, confirmText: '登录',
      body: '<div data-xm-panel>' + accountFields + '</div>' +
        '<p role="alert" class="field-hint mt-3" data-xm-error style="color:var(--danger)"></p>',
      onClose: function () {
        closed = true;
        if (controller) controller.abort();
        devices = [];
        button.disabled = false;
      },
      onConfirm: async function (modal) {
        if (!active()) return false;
        var error = modal.querySelector('[data-xm-error]');
        error.textContent = '';
        function fail(message) { error.textContent = message; return true; }
        if (stage === 'pick') return pick(modal, fail);
        try {
          if (stage !== 'list') {
            var payload = {};
            if (stage === 'account') {
              region = modal.querySelector('#xm-region').value;
              payload.account = modal.querySelector('#xm-account').value.trim();
              var password = modal.querySelector('#xm-password');
              if (!payload.account || !password.value) return fail('请输入账号和密码');
              payload.password = password.value;
              password.value = '';
            } else {
              var code = modal.querySelector('#xm-' + stage);
              payload[stage] = code.value.trim();
              if (!payload[stage]) return fail('请填写验证码');
              code.value = '';
            }
            payload.region = region;
            var res = await CH.api.xiaomiLogin(payload, signal);
            if (!active()) return false;
            if (!res.ok) {
              var d = res.detail || {};
              if (res.status !== 401 || !(d.captcha || d.verify_phone || d.verify_email || d.verify)) {
                return fail('登录失败，请检查账号、验证码或网络后重试');
              }
              challenge(modal, d);
              return true;
            }
          }
          step(modal, 'list', '选择摄像头', '重新获取设备', '<p role="status">正在获取摄像头列表…</p>');
          var list = await CH.api.xiaomiDevices(region, signal);
          if (!active()) return false;
          devices = Array.isArray(list) ? list.filter(validSource) : [];
          if (!devices.length) {
            step(modal, 'list', '选择摄像头', '重新获取设备', '<p>未找到可接入的摄像头，请确认米家地区和绑定设备。</p>');
            return true;
          }
          var fields = devices.map(function (dev, i) {
            return '<label class="check-inline" style="display:block;padding:6px 0">' +
              '<input type="radio" name="xm-device" value="' + i + '"> ' +
              CH.ui.esc(dev.name || ('摄像头 ' + (i + 1))) +
              ' <span class="faint small">' + CH.ui.esc(dev.model || '') + '</span></label>';
          }).join('');
          step(modal, 'pick', '选择摄像头', '使用此设备', fields);
          return true;
        } catch (_) {
          if (!active()) return false;
          if (stage === 'list') {
            step(modal, 'list', '选择摄像头', '重新获取设备', '<p>获取设备列表失败，请检查网络后重试。</p>');
            return true;
          }
          return fail('小米登录请求失败，请检查网络后重试');
        }
      }
    });
  }

  /* ---------- 设备表单 ---------- */

  function capabilityFields(d) {
    var caps = (d && d.Capabilities) || {Record: true, Audio: true};
    var items = [
      ['PTZ', '云台'], ['Audio', '声音'], ['Talk', '对讲'], ['Record', '录像'], ['Events', '事件']
    ];
    return '<div class="field mt-3"><label>设备能力</label><div class="row" style="flex-wrap:wrap;gap:10px">' +
      items.map(function (it) {
        return '<label class="check-inline"><input type="checkbox" name="cap-' + it[0] + '"' +
          (caps[it[0]] ? ' checked' : '') + '> ' + it[1] + '</label>';
      }).join('') + '</div></div>';
  }

  function talkFields(protocol, d) {
    if (!canChooseTalk(protocol)) return '';
    var multitrans = d && d.TalkProtocol === 'multitrans';
    return '<div class="field mt-3"><label for="dev-talk_protocol">对讲方式</label>' +
      '<select id="dev-talk_protocol" name="talk_protocol" aria-describedby="dev-talk-help">' +
      '<option value="rtsp"' + (multitrans ? '' : ' selected') + '>标准 RTSP 回传（默认）</option>' +
      '<option value="multitrans"' + (multitrans ? ' selected' : '') + '>MULTITRANS（部分水星、TP-Link 国行机型）</option>' +
      '</select><p id="dev-talk-help" class="field-hint">勾选「对讲」后可选。MULTITRANS 仅支持局域网内的 rtsp:// 私网地址，使用同一台摄像头的 RTSP 端口和本地账号密码。</p></div>';
  }

  function fieldHTML(f, editing) {
    var type = f.type || 'text';
    var placeholder = editing ? '留空保留原值' : f.placeholder || '';
    return '<div class="field mt-3"><label for="dev-' + f.name + '">' + CH.ui.esc(f.label) + '</label>' +
      '<input id="dev-' + f.name + '" name="' + f.name + '" type="' + type + '" ' +
      'autocomplete="off" placeholder="' + CH.ui.esc(placeholder) + '"' +
      (f.name === 'xm_channel' ? ' min="0" max="255" step="1"' : '') +
      (f.required && !editing ? ' required' : '') + '></div>';
  }

  function choice(name, label, values, selected) {
    return '<div class="field mt-3"><label for="dev-' + name + '">' + label + '</label><select id="dev-' + name + '" name="' + name + '">' +
      values.map(function (entry) { return '<option value="' + entry[0] + '"' + (selected === entry[0] ? ' selected' : '') + '>' + entry[1] + '</option>'; }).join('') + '</select></div>';
  }

  function protocolFieldsHTML(protocol, d) {
    var html = PROTOCOL_FIELDS[protocol].map(function (f) {
      // 编辑时凭据字段一律留空，不回填（后端也不返回凭据）
      return fieldHTML(f, !!d);
    }).join('');
    if (protocol === 'onvif') {
      html = '<button type="button" id="find-onvif" class="button">发现局域网 ONVIF 设备</button><div data-found aria-live="polite"></div>' +
        '<div class="field mt-3"><label for="dev-onvif-template">厂商地址模板</label><select id="dev-onvif-template" name="onvif_template">' +
        ONVIF_TEMPLATES.map(function (entry) { return '<option value="' + entry[0] + '">' + entry[1] + '</option>'; }).join('') +
        '</select><p class="field-hint">模板只补全常见服务路径，不会猜测设备端口。异地组网设备请手动填写可路由地址。</p></div>' +
        '<details class="mt-3"><summary>厂商地址与异地接入</summary><p class="field-hint">海康、大华可先填 IP，默认路径 /onvif/device_service。水星、TP-Link 请核对设备设置里的 ONVIF 端口，填写 IP:端口。端口以实际型号为准。跨网段或异地组网收不到组播时请填写可路由的地址。ONVIF 账号可能需单独启用。</p></details>' +
        choice('onvif_video', '视频来源', [['auto','由 ONVIF 获取'],['rtsp','独立 RTSP 地址，保留 ONVIF 控制和事件']], d && d.ONVIFVideo) + html;
      html += '<label class="check-inline mt-3"><input name="onvif_low_preview"  type="checkbox" aria-describedby="dev-low-preview-help"' +
        (d && d.ONVIFLowPreview ? ' checked' : '') + '> 低清预览，录像和本地检测使用主码流</label>' +
        '<p id="dev-low-preview-help" class="field-hint">开启后，自动选择同一通道中分辨率最低的画面预览，最高的画面用于录像和检测。指定的主码流 Profile 优先，填入 @low 会使录像和检测也使用低清。</p>';
    }
    if (protocol === 'xm') html += '<p class="field-hint">预览和录像使用 RTSP。云台、对讲和设备事件需相机支持本地 DVRIP 服务。</p>';
    if (protocol !== 'gb28181') html += choice('preview_mode','连接策略', [['demand','按需连接'],['balanced','均衡 · 打开后保持原始视频连接 90 秒'],['always','常驻 · 持续占用相机和网络带宽']], d && d.PreviewMode);
    html += choice('preview_bitrate', '兼容转码目标码率（不改变原始画质）', [['auto','自动']].concat([1,2,3,4,5,6,7,8].map(function (n) { return [String(n),n + ' Mbps']; })), d && d.PreviewBitrate);
    if (protocol === 'xiaomi') html += choice('xiaomi_subtype','小米原生画质（不同机型定义不同）',
      [['','沿用当前配置或地址参数'],['auto','设备默认']].concat([0,1,2,3,4,5].map(function (n) { return [String(n),'subtype ' + n]; })), d && d.XiaomiSubtype);
    html += '<details class="mt-3"><summary>高级配置 · YAML</summary><p class="field-hint">仅编辑当前设备的预览参数，每行一个键值。留空使用上方表单。不会读取或导出账号密码。</p>' +
      '<textarea rows="4" data-advanced placeholder="preview_bitrate: 4&#10;transcode_h264: true"></textarea></details>';
    var transcode = d ? d.TranscodeH264 : protocol === 'xiaomi';
    html += '<label class="check-inline mt-3"><input name="transcode_h264" type="checkbox"' +
      (transcode ? ' checked' : '') + '> 主码流兼容预览（H.264 + Opus）</label>' +
      '<p class="field-hint">浏览器无法播放 H.265 视频或 AAC 音频时，可启用本机转码。仅影响主码流预览，会增加处理器负载。</p>';
    if (protocol === 'xiaomi') {
      html += '<div class="mt-3"><button class="button" type="button" id="xiaomi-login-btn">' +
        CH.icon('key') + '登录小米账号并获取设备</button></div>';
    }
    return html;
  }

  function openDeviceForm(d) {
    var editing = !!d;
    var token = CH.api.getToken();
    var protocol = editing ? d.Protocol : 'rtsp';
    var protocolOptions = ['gb28181', 'rtsp', 'onvif', 'xiaomi', 'xm'].map(function (p) {
      return '<option value="' + p + '"' + (protocol === p ? ' selected' : '') + '>' +
        CH.store.PROTOCOL_LABELS[p] + '</option>';
    }).join('');

    var body =
      '<div>' + CH.ui.infoHint(
        '设备凭据由后端保存在本机 /data，前端不留存；编辑时密码留空即保留原凭据。' +
        '小米设备请点「登录小米账号并获取设备」自动拉取地址与型号（登录经本机 go2rtc 连接小米云）；也可手动填写完整 xiaomi:// 地址。', '', '设备填写说明') +
        '<span class="small muted"> 填写说明</span></div>' +
      '<div class="field mt-4"><label for="dev-name">设备名称</label>' +
        '<input id="dev-name" name="name" type="text" placeholder="给设备起个好记的名字" ' +
        'value="' + CH.ui.esc(editing ? d.Name : '') + '" required></div>' +
      '<div class="field mt-3"><label for="dev-protocol">接入协议</label>' +
        '<select id="dev-protocol" name="protocol"' + (editing ? ' disabled' : '') + '>' + protocolOptions + '</select></div>' +
      '<div data-protocol-fields>' + protocolFieldsHTML(protocol, d) + '</div>' +
      capabilityFields(d) +
      '<div data-talk-fields>' + talkFields(protocol, d) + '</div>' +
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
      onOpen: function (modal) {
        var talk = modal.querySelector('[name="cap-Talk"]');
        function updateTalk() {
          var field = modal.querySelector('[name="talk_protocol"]');
          if (field) field.disabled = !talk.checked;
        }
        talk.addEventListener('change', updateTalk);
        updateTalk();
        function bindWizard() {
          var find = modal.querySelector('#find-onvif');
          if (find) find.addEventListener('click', async function () {
            var out = modal.querySelector('[data-found]');
            find.disabled = true;
            out.textContent = '正在等待设备响应…';
            try {
              var result = await CH.api.discoverONVIF();
              if (!find.isConnected) return;
              if (!result.ok || !result.data) throw new Error();
              var rows = result.data.addresses;
              out.textContent = rows.length ? '选择地址填入表单，确认设备后再输入凭据。' : '未收到响应，请手动输入 IP 或设备服务地址。';
              rows.forEach(function (addr) {
                var b = document.createElement('button');
                b.type = 'button'; b.className = 'button'; b.textContent = addr;
                b.onclick = function () { modal.querySelector('#dev-onvif_endpoint').value = addr; };
                out.appendChild(b);
              });
            } catch (_) { out.textContent = '发现失败，请检查权限与组播网络，或手动输入。'; }
            finally { find.disabled = false; }
          });
          var button = modal.querySelector('#xiaomi-login-btn');
          if (button) button.addEventListener('click', function () { openXiaomiLoginWizard(modal, button); });
          var template = modal.querySelector('#dev-onvif-template');
          var endpoint = modal.querySelector('#dev-onvif_endpoint');
          if (template && endpoint && (!template.dataset || !template.dataset.bound)) {
            if (template.dataset) template.dataset.bound = '1';
            function completeEndpoint() {
              var value = (endpoint.value || '').trim();
              var entry = ONVIF_TEMPLATES.find(function (item) { return item[0] === template.value; });
              if (!value || !entry || !entry[2]) return;
              try {
                var parsed = new URL(value.indexOf('://') < 0 ? 'http://' + value : value);
                if (!/^https?:$/.test(parsed.protocol) || parsed.username || parsed.password ||
                    parsed.search || parsed.hash || parsed.pathname !== '/') return;
                endpoint.value = parsed.origin + entry[2];
              } catch (_) {}
            }
            template.addEventListener('change', completeEndpoint);
            endpoint.addEventListener('change', completeEndpoint);
          }
        }
        bindWizard();
        if (editing) return;
        var select = modal.querySelector('#dev-protocol');
        select.addEventListener('change', function () {
          // 只保留当前协议字段，防止切换协议时把上一个设备的凭据一并提交。
          modal.querySelector('[data-protocol-fields]').innerHTML = protocolFieldsHTML(select.value, null);
          modal.querySelector('[data-talk-fields]').innerHTML = talkFields(select.value, null);
          modal.querySelector('[data-device-error]').textContent = '';
          ['PTZ', 'Talk', 'Events'].forEach(function (cap) {
            modal.querySelector('[name="cap-' + cap + '"]').checked =
              ['onvif', 'xm', 'gb28181'].includes(select.value) || (select.value === 'xiaomi' && cap !== 'Events');
          });
          updateTalk();
          bindWizard();
        });
      },
      onConfirm: function (modal) {
        var name = (modal.querySelector('[name="name"]').value || '').trim();
        var enabled = modal.querySelector('[name="enabled"]').checked;
        var errorEl = modal.querySelector('[data-device-error]');
        function fail(msg) { if (errorEl) errorEl.textContent = msg; return true; }
        errorEl.textContent = '';
        if (!name) return fail('请输入设备名称');

        var selectedProtocol = editing ? d.Protocol : modal.querySelector('[name="protocol"]').value;
        var payload = {
          name: name,
          protocol: selectedProtocol,
          enabled: enabled,
          transcode_h264: modal.querySelector('[name="transcode_h264"]').checked,
          capabilities: {
            ptz: !!modal.querySelector('[name="cap-PTZ"]').checked,
            audio: !!modal.querySelector('[name="cap-Audio"]').checked,
            talk: !!modal.querySelector('[name="cap-Talk"]').checked,
            record: !!modal.querySelector('[name="cap-Record"]').checked,
            events: !!modal.querySelector('[name="cap-Events"]').checked
          }
        };
        if (editing) payload.id = d.ID;
        ['preview_mode','preview_bitrate','xiaomi_subtype','onvif_video'].forEach(function (key) {
          var field = modal.querySelector('#dev-' + key);
          var previous = d && d[{preview_mode:'PreviewMode',preview_bitrate:'PreviewBitrate',xiaomi_subtype:'XiaomiSubtype',onvif_video:'ONVIFVideo'}[key]];
          if (field && field.value && (field.value !== 'demand' || previous) && (field.value !== 'auto' || previous || key === 'xiaomi_subtype')) payload[key] = field.value;
        });
        if (selectedProtocol === 'onvif') {
          payload.onvif_low_preview = modal.querySelector('[name="onvif_low_preview"]').checked;
        }
        var advanced = modal.querySelector('[data-advanced]');
        if (advanced && advanced.value) {
          var lines = advanced.value.split(/\r?\n/);
          var seenKeys = new Set();
          for (var n = 0; n < lines.length; n++) {
            var line = lines[n].trim();
            if (!line || line.startsWith('#')) continue;
            var pair = /^([a-z_]+):\s*([a-z0-9]+)$/.exec(line);
            if (!pair || seenKeys.has(pair[1])) return fail('高级配置第 ' + (n+1) + ' 行格式错误或键重复');
            var key = pair[1], value = pair[2];
            seenKeys.add(key);
            if (key === 'transcode_h264' && /^(true|false)$/.test(value)) payload[key] = value === 'true';
            else if ((key === 'preview_bitrate' && /^(auto|[1-8])$/.test(value)) ||
              (key === 'preview_mode' && selectedProtocol !== 'gb28181' && /^(demand|balanced|always)$/.test(value)) ||
              (key === 'xiaomi_subtype' && selectedProtocol === 'xiaomi' && /^(auto|[0-5])$/.test(value)) ||
              (key === 'onvif_video' && selectedProtocol === 'onvif' && /^(auto|rtsp)$/.test(value))) payload[key] = value;
            else return fail('高级配置第 ' + (n+1) + ' 行参数不支持');
          }
        }
        if (canChooseTalk(selectedProtocol) && payload.capabilities.talk) {
          var method = modal.querySelector('[name="talk_protocol"]').value;
          if (method !== 'rtsp' && method !== 'multitrans') return fail('请选择对讲方式');
          payload.talk_protocol = method;
        }

        var fields = PROTOCOL_FIELDS[selectedProtocol] || [];
        for (var i = 0; i < fields.length; i++) {
          var f = fields[i];
          var input = modal.querySelector('[name="' + f.name + '"]');
          var v = input ? (f.type === 'password' ? input.value : (input.value || '').trim()) : '';
          if (f.required && !v && !editing) return fail('请填写' + f.label);
          if (f.name === 'xm_channel' && ((input && input.validity && input.validity.badInput) ||
              (v && (!Number.isInteger(Number(v)) || Number(v) < 0 || Number(v) > 255)))) {
            return fail('通道请输入 0 到 255 的整数');
          }
          if (v) payload[f.name] = f.name === 'xm_channel' ? Number(v) : v; // 留空即不下发，编辑时保留原凭据
        }

        if (token !== CH.api.getToken()) {
          CH.ui.toast('登录已变更，请重新打开设备表单', 'warn');
          return false;
        }
        if (!CH.auth.requireAdmin(editing ? '修改设备' : '添加设备')) return true;
        var task = editing ? CH.api.updateDevice(d.ID, payload) : CH.api.createDevice(payload);
        return task.then(function (res) {
          if (token !== CH.api.getToken()) return false;
          if (!res.ok) {
            if (res.status === 409) return fail('设备标识已存在，请检查设备列表');
            if (payload.talk_protocol === 'multitrans' && (res.status === 400 || res.status === 422)) {
              return fail('请检查设备地址与本地账号。MULTITRANS 需要使用同一台摄像头的私网 RTSP 地址和端口。');
            }
            if (res.status === 400) return fail('请检查接入协议、设备地址和通道设置');
            if (res.status === 403 || res.status === 401) return fail('请使用管理员账号登录后重试');
            return fail('未能确认保存结果，请刷新设备列表后重试');
          }
          CH.ui.toast((res.demo ? '演示模式：' : '') + (editing ? '设备已更新' : '设备已添加'), 'ok');
          return reloadDevices();
        });
      }
    });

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
          if (!res.ok) { CH.ui.toast('删除失败，请检查连接和管理员权限', 'error'); return true; }
          CH.ui.toast((res.demo ? '演示模式：' : '') + '设备已删除', 'warn');
          return reloadDevices();
        });
      }
    });
  }

  function reloadDevices() {
    if (CH.api.isDemo()) { CH.router.render(); return Promise.resolve(null); }
    var token = CH.api.getToken();
    return CH.api.loadDevices().then(function (list) {
      if (token !== CH.api.getToken()) return;
      if (Array.isArray(list)) CH.store.state.devices = list.map(CH.normalizeDevice);
      if (!CH.store.state.devices.some(function (d) { return d.ID === CH.store.state.selectedDeviceId; })) {
        CH.store.state.selectedDeviceId = CH.store.state.devices[0] ? CH.store.state.devices[0].ID : null;
      }
      CH.store.emit('device');
      if (CH.router.currentView() === 'devices') CH.router.render();
      return list;
    }).catch(function () {
      if (token !== CH.api.getToken() || CH.router.currentView() !== 'devices') return;
      CH.ui.toast('设备列表刷新失败，请检查连接后重试', 'error');
      CH.router.render();
    });
  }

  function mount() {
    var toggle = document.getElementById('gb-toggle');
    if (toggle) toggle.onclick = function () {
      var card = document.getElementById('gb-server-card');
      card.hidden = !card.hidden;
      toggle.setAttribute('aria-expanded', String(!card.hidden));
    };
    document.querySelectorAll('[data-gb-add]').forEach(function (btn) {
      btn.onclick = async function () {
        if (btn.disabled || !CH.auth.requireAdmin('添加国标设备')) return;
        btn.disabled = true;
        try {
          var res = await CH.api.createDevice({id: 'gb-' + btn.dataset.gbAdd, name: btn.dataset.gbTitle, enabled: true,
            protocol: 'gb28181', gb28181_device_id: btn.dataset.gbParent, gb28181_channel: btn.dataset.gbAdd,
            transcode_h264: false, capabilities: {audio: true, ptz: true, talk: true, events: true, record: true}});
          if (!res.ok) return CH.ui.toast(res.status === 409 ? '该通道已加入设备列表' : '添加国标通道失败，请检查平台配置', 'error');
          CH.ui.toast('国标通道已加入设备列表', 'ok');
          await reloadDevices();
        } catch (_) {
          CH.ui.toast('添加国标通道失败，请检查连接后重试', 'error');
        } finally {
          btn.disabled = false;
        }
      };
    });
    var dialog = document.getElementById('gb-dialog');
    if (dialog) {
      dialog.querySelector('button').onclick = function () { dialog.close(); };
      document.querySelectorAll('[data-gb-channel]').forEach(function (btn) {
        btn.onclick = function () {
          var id = btn.dataset.gbChannel;
          dialog.showModal();
          var player = CH.WebRTCPlayer.attach({container: dialog.querySelector('.player-stage'), deviceId: 'gb28181-' + id, gbChannel: id});
          var sound = dialog.querySelector('[data-gb-sound]');
          function paintSound() { sound.textContent = CH.WebRTCPlayer.isAudioEnabled('gb28181-' + id) ? '关闭预览声音' : '开启预览声音'; }
          sound.onclick = function () {
            CH.WebRTCPlayer.setAudioEnabled('gb28181-' + id, !CH.WebRTCPlayer.isAudioEnabled('gb28181-' + id));
            paintSound();
          };
          paintSound();
          var observer = new MutationObserver(function () { if (!dialog.isConnected) cleanup(); });
          function cleanup() { observer.disconnect(); sound.onclick = null; player.dispose(); dialog.removeEventListener('close', cleanup); }
          observer.observe(document.body, {childList:true,subtree:true});
          dialog.addEventListener('close', cleanup);
        };
      });
    }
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

  // 总览与设备页共用设备卡，切换页面前先选中对应设备。
  document.addEventListener('click', function (event) {
    var link = event.target.closest && event.target.closest('a[data-preview]');
    if (!link || event.defaultPrevented || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return;
    event.preventDefault();
    CH.store.set({ selectedDeviceId: link.getAttribute('data-preview'), streamProfile: 'main', talkActiveDeviceId: null }, 'device');
    CH.router.go('preview');
  });

  CH.deviceCard = deviceCard;
  CH.router.register('devices', { title: '设备', render: render, mount: mount });
})(window);
