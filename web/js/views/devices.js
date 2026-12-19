/* 设备列表：真实设备 CRUD（四协议）+ 在线状态、能力标签、每设备静音 */
(function (global) {
  'use strict';

  var CH = global.CH = global.CH || {};
  var filter = 'all';
  var keyword = '';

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
      { name: 'xiaomi_device_id', label: '设备本地标识', placeholder: '请输入设备本地标识', required: true },
      { name: 'xiaomi_model', label: '设备型号', placeholder: '如 云台版 / 标准版' }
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

  function selectDevice(id) {
    CH.store.set({ selectedDeviceId: id, talkActiveDeviceId: null }, 'device');
    CH.router.go('preview');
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
    return PROTOCOL_FIELDS[protocol].map(function (f) {
      // 编辑时凭据字段一律留空，不回填（后端也不返回凭据）
      var isSecret = f.type === 'password';
      return fieldHTML(f, isSecret ? '' : '');
    }).join('');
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
        '小米设备由用户本地的 <strong>go2rtc 账号</strong>方式接入，请在“设备本地标识”填写 go2rtc 中的流标识。', '', '设备填写说明') +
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

        if (!CH.auth.requireAdmin(editing ? '修改设备' : '添加设备')) return true;
        var task = editing ? CH.api.updateDevice(d.ID, payload) : CH.api.createDevice(payload);
        return task.then(function (res) {
          if (!res.ok) return fail('保存失败：' + (res.error || '未知错误'));
          CH.ui.toast((res.demo ? '演示模式：' : '') + (editing ? '设备已更新' : '设备已添加'), 'ok');
          return reloadDevices();
        });
      }
    });

    // 协议切换时重绘协议专有字段（新建时）
    if (!editing) {
      var select = document.querySelector('#dev-protocol');
      if (select) select.addEventListener('change', function () {
        var wrap = document.querySelector('[data-protocol-fields]');
        if (wrap) wrap.innerHTML = protocolFieldsHTML(select.value, null);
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
