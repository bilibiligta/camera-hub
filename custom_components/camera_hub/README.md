# Camera Hub — Home Assistant 原生集成

把 camera-hub 的多协议摄像头接入 Home Assistant：在「设置 → 设备与服务 → 添加集成」里**配置一次**认证，之后前端卡片直接调用摄像头能力，无需每次输入令牌。

## 安全边界（先看这里）

- **嵌入令牌（embed token）只在配置流程里填一次**，存入 HA 的 config entry，由 HA 后端保管。
- 前端 Lovelace 卡片**不接触令牌**：它只通过 `hass.callService` / `hass.states` 与 HA 交互，令牌由集成 Python 侧注入到对 camera-hub 的请求 header。
- **云台 / 对讲是按压式执行器**：方向走白名单、时长上限 2000ms，仅供人工操作；自动化与算法事件不得驱动（后端会二次校验）。功能被后端屏蔽时返回 403，集成优雅降级为空数据，不崩溃、不重试。
- 集成只依赖 HA 自带的 `aiohttp`，无额外 pip 依赖。

## 前置条件

1. camera-hub 后端已启动，且已提供受限接口 `/api/v1/embed/`（功能由嵌入令牌的授权范围决定）。
2. **先在 camera-hub Web 界面生成嵌入令牌（embed token）**。没有令牌无法完成本集成配置。生成时请一次性勾选全部功能（live / ptz / talk / record / alarm / algo）：后端按功能门控，`GET /devices` 需要 `live`、`GET /events` 需要 `alarm` 或 `algo`，缺哪项对应数据会返回 403（集成会降级为空，不报错）。
3. Home Assistant 2024.8+（使用 `action` 服务术语与 config entry 现代 API）。

> 字段兼容说明：后端设备模型不维护"在线状态"，只有 `enabled`；集成以 `enabled` 作为可用性判据。录像元数据为 `{device_id, name, size, modified_at}`，无内嵌回放 URL——卡片点击录像项会广播 `play_recordings` 服务事件，具体回放地址由后端/前端另行提供。

## 安装

### 方式 A：手动复制

把 `custom_components/camera_hub/` 整个目录复制到 HA 配置目录下的 `custom_components/camera_hub/`，然后重启 Home Assistant。

### 方式 B：HACS 自定义仓库

1. HACS → 集成 → 右上角菜单 → 自定义仓库，添加本仓库，类别选「集成」。
2. 在 HACS 中搜索并安装「Camera Hub」，重启 Home Assistant。

> 仓库根有 `hacs.json`（本目录内也保留了一份供分发参考）。若你把仓库作为 HACS 自定义仓库使用，请确保 `hacs.json` 位于仓库根目录。

## 配置集成

1. 进入「设置 → 设备与服务 → 添加集成」，搜索 **Camera Hub**。
2. 填写：
   - **Camera Hub 地址**：如 `http://10.0.0.5:8020`（不要带 `/api` 后缀）。
   - **嵌入令牌**：在 camera-hub Web 界面生成的 embed token。
   - **扫描间隔（分钟）**：可选，默认 10 分钟；范围 1–1440。
3. 提交后，集成会发一次只读 `GET /api/v1/embed/devices` 验证连接与令牌：
   - 连不上 → 提示「无法连接」；令牌无效/403 → 提示「令牌无效或权限不足」。
4. 成功后会创建集成实例，并生成以下实体。

### 生成的实体

| 平台 | 实体 | 说明 |
| --- | --- | --- |
| camera | 每台设备一个摄像头 | 实时画面；流地址来自 `/embed/devices/{id}/stream` |
| sensor | 最近事件 | state 为最近事件类型，属性含详情与最近 10 条 |
| sensor | 事件总数 | 当前轮询窗口内事件条数 |
| binary_sensor | 疑似婴儿哭声 | 本地或外部哭声事件在当前轮询窗口内存在时开启，仅作人工复核提醒 |
| button | 对讲开 / 对讲关 | 按压式：按住开、松开关 |
| button | 云台上/下/左/右/放大/缩小 | 按压式，单次 300ms，上限 2000ms |

## 加载 Lovelace 卡片

集成自带卡片 `www/camera-hub-card.js`。集成加载时仅注册卡片脚本。更新加载项不会更新自定义集成。安装或更新集成并重启 HA 后，按以下步骤添加资源。

1. 进入「设置 → 仪表板 → 资源 → 添加资源」。
2. URL 填：`/camera_hub/camera-hub-card.js`
3. 资源类型选：**JavaScript 模块**。

4. 在仪表板添加卡片时搜索 Camera Hub，选择摄像头、显示功能和对讲参数。已有旧资源时请避免重复加载。每台摄像头的最近告警来自独立传感器，告警数量仅统计当前事件窗口。

### 卡片配置示例

```yaml
type: custom:camera-hub-card
device_id: cam-01          # camera-hub 中的设备 ID
name: 客厅摄像头
talk_volume: 50           # 麦克风增益百分比
talk_timeout: 0           # 秒，0 不限
duration_ms: 300           # 云台按压时长，50-2000ms
features:                  # 按需渲染，缺省为全部
  - live                   # 实时画面
  - ptz                    # 云台方向按钮
  - talk                   # 对讲（按住说话）
  - record                 # 录像列表与播放
  - algo                   # 算法事件
  - alarm                  # 告警计数
```

卡片通过 `hass.states` 找到 `device_id` 匹配的摄像头实体与事件传感器，实时画面走 HA 的 `/api/camera_proxy/` 标准代理（其中的 `access_token` 是 HA 摄像头临时令牌，**不是 embed token**）。

### 实时画面说明

- 若后端返回的是 **RTSP / HTTP-FLV** 地址：HA 的 `stream` 集成会自动转成 HLS。
- 若返回的是 **go2rtc WebRTC / MSE** 地址：建议安装 go2rtc 集成以获得 WebRTC 播放；否则可能只有快照/无画面。
- 快照为尽力而为：集成会尝试从流中抓帧，失败时不影响实体可用性。

### 部署依赖（录像回放）

录像回放复用 go2rtc WebRTC 机制：**go2rtc 进程必须能访问录像目录**（同一文件系统或同一 volume）。HAOS 下若 go2rtc 看不到 camera-hub 的 `/data/recordings`，`play` 接口会返回 502，需要在部署层挂载共享目录——这是录像回放唯一的环境依赖。实时画面不受此影响。

## 服务（可在自动化/脚本/开发者工具调用）

> 云台与对讲**仅限人工触发**。虽然 HA 允许在自动化里调用任意服务，但后端会校验操作来源，算法/自动化驱动的执行器动作会被拒绝。

```yaml
# 云台按压（方向白名单 + 时长上限）
action: camera_hub.ptz
data:
  device_id: cam-01
  direction: up          # up/down/left/right/zoom_in/zoom_out
  duration_ms: 300       # 50-2000

# 对讲开 / 关（配对使用，按住开、松开关）
action: camera_hub.talk
data:
  device_id: cam-01
  on: true

# 读取录像列表并把待播放地址广播给前端卡片
action: camera_hub.play_recordings
data:
  device_id: cam-01
  recording_id: ""       # 可选，留空选第一条
```

`play_recordings` 会先读取录像列表，然后**由 HA 后端用嵌入令牌调用** `GET /embed/devices/{id}/recordings/{name}/play` 换取可播放地址（go2rtc WebRTC URL），把 url 放进 `playing.url` 一起广播。卡片订阅 `camera_hub_recordings_updated` 事件拿到 `{device_id, recordings, playing}`，直接用 `playing.url` 播放。载荷**不含令牌**——令牌始终留在 HA 后端，不进浏览器 URL/历史。

后端 400/502/503（文件名非法 / go2rtc 注册流失败 / go2rtc 未配置）或 403（未授权）时，集成优雅降级：事件仍广播录像列表但不带 url，卡片显示「回放暂不可用」占位。

## 真机验证步骤

1. 确认后端 `/api/v1/embed/devices` 用 embed token 可返回设备列表。
2. 安装集成并重启 HA → 添加集成，填地址与令牌 → 应成功创建实例。
3. 检查 `Developers Tools → States`：出现 `camera.*`、`sensor.camera_hub_*`、`binary_sensor.camera_hub_baby_cry` 和 `button.camera_hub_*` 实体。
4. 打开摄像头实体，确认能出画面（或至少快照）。
5. 把卡片加到仪表板，确认按 features 渲染。
6. 点云台按钮 → 后端收到一次带 `direction`/`duration_ms` 的 POST。
7. 按住/松开对讲按钮 → 后端收到两次 `on:true/false` 的 POST。
8. 点「刷新录像」→ 卡片出现录像列表。
9. 用无效令牌配置 → 应提示「令牌无效或权限不足」，不产生实体。
10. 屏蔽某功能（后端返回 403）→ 对应数据降级为空，集成仍可用，日志有 warning。

## 故障排查

- **添加集成提示无法连接**：检查地址是否带错 `/api` 后缀、端口与网络可达性。
- **提示令牌无效**：确认令牌在 camera-hub Web 里生成且未过期、授权范围包含 `devices`。
- **没有画面**：检查 `/embed/devices/{id}/stream` 返回的 URL 类型；WebRTC 场景请装 go2rtc 集成。
- **云台/对讲无反应**：确认后端未屏蔽该功能（403）、执行器人工闸门已按后端要求开启。

## 目录结构

```
custom_components/camera_hub/
├── __init__.py          # 入口：客户端/协调器/服务注册/卸载
├── manifest.json        # 集成元数据（domain=camera_hub, version=1.1.0）
├── const.py             # 常量、端点、安全限制
├── api.py               # aiohttp API 客户端（令牌注入/超时/403 降级）
├── config_flow.py       # 配置流程（含 options）
├── camera.py            # 摄像头实体
├── sensor.py            # 事件传感器
├── binary_sensor.py     # 婴儿哭声辅助提醒
├── button.py            # 对讲/云台按压按钮
├── services.yaml        # 服务定义
├── strings.json         # 字符串
├── translations/zh.json # 中文翻译
├── www/camera-hub-card.js # Lovelace 卡片
├── hacs.json            # HACS 配置
└── README.md            # 本文档
```
