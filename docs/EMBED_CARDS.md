# 可嵌入摄像头卡片：接入 Home Assistant 与其它程序

本文档说明如何把 camera-hub 的摄像头能力（实时画面、云台、对讲、录像回放、算法、告警）封装成卡片，供 Home Assistant 或其它前端程序调用，并**按需屏蔽功能**。

> 平台是增强层：本卡片能力失效时，摄像头本体的厂商客户端与本地 RTSP 仍可用。

---

## 0. 一句话选择

| 你的场景 | 用哪个形态 | 令牌谁保管 | 是否每次输入 |
|---|---|---|---|
| **Home Assistant**（推荐） | HA 原生集成 `custom_components/camera_hub` | HA 的 config entry | ❌ 配置一次，终身免输 |
| HA 内想自定义卡片 | 集成自带的 Lovelace 卡片 `www/camera-hub-card.js` | HA 后端 | ❌ 不接触令牌 |
| 脱离 HA 的独立页面 | iframe 页 `web/embed.html` | 调用方自己（URL 参数） | ⚠️ 配置一次 |
| 任意前端框架 | Web Component `web/camera-hub-card.js` | 调用方自己（属性） | ⚠️ 配置一次 |

**关键结论**：只要卡片跑在 HA 里，走"配置一次、直接调用"——令牌只在"添加集成"时填一次，存在 HA 后端，前端卡片通过 HA 的实体/服务调用，全程不碰令牌。只有脱离 HA 独立嵌入时，才由调用方自己保管令牌。

---

## 1. 先在 camera-hub 生成嵌入令牌

无论哪种形态，都需要一个**嵌入令牌**（embed token）。它与管理员密码是两套凭据：嵌入令牌只能访问受限的 `/api/v1/embed/` 接口，且只开放你勾选的功能。

**生成方式**（管理员会话）：

```bash
# 创建令牌：勾选你允许外部程序使用的功能
curl -X POST http://<HA主机>:8020/api/v1/embed/tokens \
  -H 'Authorization: Bearer <管理员会话token>' \
  -H 'Content-Type: application/json' \
  -d '{
    "name": "HA 集成用",
    "features": ["live","ptz","talk","record","algo","alarm"],
    "ip_allowlist": ["192.168.1.0/24"],
    "device_ids": []
  }'
```

- `features`：允许的功能，可选 `live`（实时画面/设备列表）、`ptz`（云台）、`talk`（对讲）、`record`（录像列表+回放）、`algo`（算法事件）、`alarm`（告警事件）
- `ip_allowlist`：来源 IP 白名单（支持 CIDR）。**HA 集成场景下填 HA 主机的 IP**（请求由 HA 后端发出）。若 HA 经反向代理访问，填代理 IP（后端刻意不信任 `X-Forwarded-For`，防伪造绕过）
- `device_ids`：留空 `[]` 表示允许全部设备；填 ID 列表则只允许这些设备
- 返回的**明文令牌只显示这一次**，请立即复制保存。令牌只存 sha256+盐摘要（文件 0600），之后无法再取回明文

> ⚠️ **必须一次性勾选全部需要的 features**：后端 `/devices` 接口需要 `live`、`/events` 需要 `algo` 或 `alarm`。若令牌没勾 `live`，HA 配置页验证连接会失败（403）。

管理接口：
- `GET /api/v1/embed/tokens` — 令牌列表（不含明文/摘要）
- `DELETE /api/v1/embed/tokens/{id}` — 撤销令牌（立即生效）

---

## 2. 形态一：Home Assistant 原生集成（推荐）

### 2.1 安装

把本仓库的 `custom_components/camera_hub/` 目录复制到 HA 配置目录：

```
<config>/custom_components/camera_hub/
```

或用 HACS：添加自定义仓库 → 分类选 Integration → 搜索 Camera Hub → 安装。重启 HA。

### 2.2 配置（一次）

**设置 → 设备与服务 → 添加集成 → 搜索 "Camera Hub"**：

- **Host**：camera-hub 根地址，如 `http://192.168.1.10:8020`
- **Embed token**：第 1 节生成的明文令牌
- **Scan interval**：轮询间隔（分钟，默认 10）

提交时 HA 会请求 `/api/v1/embed/devices` 验证地址与令牌。成功后令牌存入 config entry，前端不再接触。

### 2.3 得到的实体与服务

- **Camera 实体**：每台设备一个 `camera.<name>`，实时画面走 WebRTC
- **Sensor 实体**：最近事件、事件总数
- **Button 实体**：对讲开/关、云台六方向（按压式，单次 300ms）
- **服务**：
  - `camera_hub.ptz`（device_id, direction, duration_ms）
  - `camera_hub.talk`（device_id, on）
  - `camera_hub.play_recordings`（device_id, recording_id）

### 2.4 在仪表盘加卡片

集成自带 Lovelace 卡片 `<config>/custom_components/camera_hub/www/camera-hub-card.js`：

1. HA → 设置 → 仪表盘 → 资源 → 添加资源：
   - URL：`/local/camera-hub-card.js`（把 `www/camera-hub-card.js` 复制到 `<config>/www/`）
   - 类型：JavaScript 模块
2. 编辑仪表盘 → 添加卡片 → 手动 → 自定义 `camera-hub-card`：

```yaml
type: custom:camera-hub-card
device: device-YOUR_YARD
features:
  - live
  - ptz
  - talk
  - record
  - algo
  - alarm
```

卡片只渲染 `features` 里列出的功能块；未列出的不出现。它只通过 HA 的 `hass.callService` / `hass.states` 交互，**不接触令牌**。

---

## 3. 形态二：iframe 独立嵌入页

脱离 HA 的页面（或尚未装 HA 集成时）可直接用 iframe：

```html
<iframe
  src="http://192.168.1.10:8020/embed.html?token=<embed-token>&device=device-YOUR_YARD&features=live,ptz,talk,record,algo,alarm&theme=auto"
  style="width:100%;min-height:620px;border:0">
</iframe>
```

**URL 参数**：

| 参数 | 说明 |
|---|---|
| `token` | 嵌入令牌（明文）。独立嵌入时由调用方保管 |
| `device` | 设备 ID |
| `features` | 逗号分隔的功能列表；省略=全部，空串=不渲染任何块 |
| `theme` | `auto` / `light` / `dark` |
| `base` | API 基址，默认相对路径 |

> v1.7.31 起移除 `demo` 参数：嵌入页一律请求真实后端，未连接时显示错误态而不是占位数据。

> ⚠️ token 走 URL 会留在浏览器历史/Referer。**在 HA 里请用形态一**，不要直接在 HA 的 iframe 卡片里带 token——HA 集成会由后端代理注入令牌，规避这个问题。

---

## 4. 形态三：Web Component（任意前端）

在任意前端页面引入一个 JS，即可用自定义标签：

```html
<script src="http://192.168.1.10:8020/camera-hub-card.js"></script>

<camera-hub-card
  device="device-YOUR_YARD"
  features="live,ptz,talk,record"
  token="<embed-token>"
  theme="auto">
</camera-hub-card>
```

**属性**：`device`、`features`、`token`、`base`、`theme`，语义与 iframe 参数一致。卡片用 Shadow DOM 封装样式，不污染宿主页面；支持 `--ch-*` CSS 变量覆盖主题。

> v1.7.31 起移除 `demo` 属性与 `web/embed-demo.html` 演示页：组件只连真实后端。

---

## 5. 受限 API 接口（供自定义程序直接调用）

所有 `/api/v1/embed/` 接口用 `Authorization: Bearer <embed-token>` 鉴权，功能被屏蔽返回 403、令牌/IP 无效返回 401：

| 方法 | 路径 | 需要的功能 | 返回 |
|---|---|---|---|
| GET | `/embed/devices` | `live` | 设备数组（含 id/name/protocol/stream_url/capabilities） |
| GET | `/embed/devices/{id}/stream` | `live` | `{url, profile}`（go2rtc WebRTC 地址） |
| POST | `/embed/devices/{id}/ptz` | `ptz` | body `{direction, duration_ms}`；direction 支持 up/down/left/right/zoom_in/zoom_out/stop |
| POST | `/embed/devices/{id}/talk` | `talk` | body `{on}` 或 `{action:"start"\|"stop"}` |
| GET | `/embed/devices/{id}/recordings` | `record` | 录像数组（含 play_url 相对路径） |
| GET | `/embed/devices/{id}/recordings/{name}/play` | `record` | `{url, profile:"record", ...}`（可播放的 WebRTC 地址） |
| GET | `/embed/events` | `algo` 或 `alarm` | 事件数组 |

**执行器安全**：云台/对讲虽由 embed token 鉴权，但仍复用 core 的 `SafetyState`——一键安全停、时长硬上限（50~2000ms）、按压式语义都不可绕过。算法事件永不驱动执行器。

**录像回放的环境依赖**：`/play` 会把本地 MP4 注册成 go2rtc 流，**要求 go2rtc 进程能访问录像目录**（同一文件系统或同一 volume）。HAOS 下若 go2rtc 看不到 camera-hub 的 `/data/recordings`，需部署层挂载共享目录；否则 `/play` 返回 502。

---

## 6. 安全边界汇总

- 嵌入令牌只存 sha256+盐摘要（文件 0600），明文仅创建时回显一次
- 来源 IP 只取 TCP 对端，不信任代理头（防伪造绕过）
- 功能门控：每个接口检查对应 feature，未授权功能返回 403
- 设备范围：令牌可限定 device_ids，越权返回 403
- 令牌不进 URL（HA 场景）、不进 localStorage、不进日志、不回显到前端
- 录像回放有路径穿越防护（禁 `..` 与路径分隔符，校验仍在录像根目录内）
- 执行器按压式 + 硬上限 + 安全停不可绕过

---

## 7. 真机验证清单（HA 集成部分需在 HA 环境完成）

1. 生成全 features 的 embed token，IP 白名单填 HA 主机 IP
2. 复制 `custom_components/camera_hub/` 到 HA 配置目录，重启 HA
3. 添加集成，填地址+令牌，验证通过
4. 仪表盘加载 `camera-hub-card.js`，添加卡片
5. 看实时画面是否出图
6. 按压云台方向键 + 松开，确认转动与即停
7. 对讲按住/松开，确认音频链路
8. 点录像项，确认回放地址可播（注意 go2rtc 需能访问录像目录）
9. 看告警/算法事件 sensor 是否更新
10. 撤销令牌，确认所有功能立即失效（403 降级）
