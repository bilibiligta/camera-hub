# camera-hub 架构说明

> 本文描述实际代码结构。所有路径、端点、标识符均来自本仓库；地址、凭据、设备 ID 一律以占位符表示。
> 用户语言：中文；代码标识符、路径、协议名保持英文。

---

## 1. 总体分层

```
  浏览器 / Web UI (web/)
        │  HTTP：REST /api/v1 + 静态资源
        ▼
  Go 核心 (core/cmd/camera-hub/main.go)
        │
        ├── protocol/   四协议适配器 → 源地址注册进 go2rtc
        ├── control/    安全状态机 + 云台/声音/对讲（仅人工会话）
        ├── record/     录像 + 逐设备保留策略
        ├── algorithm/  事件适配 + 提醒路由（无执行器引用）
        └── api/        REST 路由 + Hub + 鉴权 + MQTT 出站
                 │
                 ▼
         go2rtc（RTSP / WebRTC / 流分发）
                 │
       摄像头 / 外部媒体服务器 / NAS（由部署层挂载）
```

**分层原则**：Web UI 不直连摄像头；所有写操作经鉴权 REST 进入 `Hub`；`Hub` 是 REST 层与协议/控制/录像/算法之间的唯一中介。核心不实现 RTSP/RTP/SIP、SMB/NFS 协议栈，分别交给 go2rtc、外部媒体服务器与部署层挂载。

---

## 2. Go 核心（`core/`）

模块名 `camera-hub`，`go 1.21`，**仅使用 Go 标准库**（`go.mod` 无第三方依赖），以保证离线可构建。

| 包 | 职责 | 关键文件 |
|---|---|---|
| `cmd/camera-hub` | 入口：加载配置、构造发布器/Hub/鉴权、启动 HTTP、优雅退出时安全停 | `main.go` |
| `internal/model` | 统一数据模型、配置结构、YAML 解析与环境变量展开 | `model.go`、`config.go`、`yaml.go`、`errors.go` |
| `internal/protocol` | `Adapter` 接口与四协议适配器、go2rtc 客户端、转码额度 | `protocol.go`、`go2rtc.go`、`rtsp.go`、`onvif.go`、`gb28181.go`、`xiaomi.go`、`transcode.go` |
| `internal/control` | 安全状态机、控制锁、云台/声音/对讲、人工会话、出站白名单 | `safety.go`、`session.go`、`lock.go`、`ptz.go`、`audio.go`、`talk.go`、`egress.go` |
| `internal/record` | 录像器、逐设备保留策略、移动侦测录像 | `recorder.go`、`retention.go` |
| `internal/algorithm` | `Detector` 接口、ONVIF 事件适配、提醒路由、婴儿哭声插件位 | `algorithm.go`、`onvif_event.go`、`reminder.go` |
| `internal/api` | REST 路由、`Hub` 组装、鉴权、MQTT 发布 | `api.go`、`hub.go`、`auth.go`、`mqtt.go` |

启动流程（`main.go`）：`LoadConfig` → `NewPublisher` → `NewHub` → `NewAuthenticator` → `Hub.Start` → `http.Server.ListenAndServe`；收到退出信号后先 `cancel()` 后台任务，再 `hub.SafetyStop()`，保证不残留转动或拾音。命令行参数：`-config`（默认 `config.yaml`）、`-web`（Web UI 静态目录）。

**冷启动安全态**：`NewHub` 与 `NewSafetyState` 不调用任何执行器、不注册流、不联网；云台/对讲/声音/录像/自动化全部默认关闭，配置文件不提供"启动时自动启用执行器"的开关。

---

## 3. go2rtc 流分发

`Go2RTCClient` 通过本地 go2rtc REST API 管理流，核心自身不实现媒体协议栈：

| 操作 | 调用 | 说明 |
|---|---|---|
| 注册/更新流 | `POST <GO2RTC_API_URL>/api/streams?name=<DEVICE_ID>&src=<SOURCE>` | 幂等；由适配器在 `StreamURL()` 中调用 |
| 删除流 | `DELETE <GO2RTC_API_URL>/api/streams?name=<DEVICE_ID>` | 设备删除时调用，避免残留流 |
| 播放地址 | `<GO2RTC_API_URL>/webrtc/<DEVICE_ID>` | 写入 `Device.StreamURL` 供前端预览 |

`model.Device` 区分 `StreamURL`（平台侧播放地址）与协议适配器持有的原始源地址；错误信息**不得携带 `src`**（可能含账号），避免凭据进入日志。

---

## 4. 四协议适配器

统一接口 `protocol.Adapter`：`Device()` / `SourceURL(ctx)` / `StreamURL(ctx)` / `PTZ(ctx, cmd)` / `Audio(ctx, on)` / `Talk(ctx, on)` / `Events(ctx)`；工厂函数 `NewAdapter(cfg, ...)` 按 `cfg.Protocol` 分派。

| 协议 | 原始源 | 云台 | 声音 | 对讲 | 事件 | 实现要点 |
|---|---|---|---|---|---|---|
| `rtsp` | 配置的 `rtsp_url`，由 go2rtc 消费 | 未确认，默认关闭（能力探测后启用） | 否 | 否 | 否 | 核心不实现 RTSP/RTP 栈 |
| `onvif` | `GetStreamUri` 返回的 RTSP 地址 | **支持**：`ContinuousMove` / `Stop`，ProfileToken 默认 `Profile_1` | 尽力：`SetAudioEncoderConfiguration`，实际以设备为准 | 否（ONVIF 无标准双向对讲） | **支持**：`PullMessages` 轮询，主题映射为统一事件 | WS-Security `UsernameToken` (PasswordDigest)；`Discover()` 用 UDP 组播做 WS-Discovery |
| `gb28181` | 外部媒体服务器 REST 播放接口返回的 `stream_url` / `url` | 否（SIP PTZ 由外部服务器处理） | 否 | 否 | 否 | 核心不实现 SIP 栈；请求头 `X-GB28181-Password` 传密码，不进 URL/日志 |
| `xiaomi` | go2rtc 的 `xiaomi://<DEVICE_ID>` 源 | 否 | 否 | 否 | 否 | 账号由用户在 go2rtc 本地配置；原生 H.265 需转 H.264，由 `TranscodeLimiter` 限流 |

`TranscodeLimiter` 限制同时启用的 H.265→H.264 转码路数（J3455 约 1–2 路，默认 1，配置上限 2）；额度用尽时新流回退为原生编码，避免 CPU 打满。

---

## 5. 统一数据模型（`core/internal/model/model.go`）

| 类型 | 关键字段 | 说明 |
|---|---|---|
| `Device` | `ID`、`Name`、`Protocol`、`StreamURL`、`SubStreamURL`、`Enabled`、`Capabilities` | 平台统一设备视图；协议原始源由适配器持有 |
| `Protocol` | `rtsp` / `onvif` / `gb28181` / `xiaomi` | `Valid()` 校验 |
| `Capabilities` | `PTZ`、`Audio`、`Talk`、`Record`、`Events` | 只代表平台侧能力；平台停用不影响设备本地能力 |
| `Event` | `DeviceID`、`Type`、`Timestamp`、`Data` | `Data` 只含类型/时间/占位标识，禁止原始媒体 |
| `EventType` | `motion`、`human`、`sound`、`area_intrusion`、`line_cross`、`loiter`、`baby_cry` | `IsReminderOnly()` 标记 `baby_cry` 仅提醒 |
| `RecordingPlan` | `DeviceID`、`Enabled`、`RetentionDays`、`MaxBytes`、`Audio` | 每摄像头独立保留策略 |
| `PTZCommand` | `Direction`、`DurationMS`、`Speed` | `DurationMS` 被安全上限截断，不接受无限指令 |
| `Role` | `admin` / `view` / `event` | 执行器与设置类操作仅 `admin` |

配置加载见 `config.go`：所有凭据字段只通过 `${ENV_VAR}` 从环境变量注入（`getString` 等调用 `os.ExpandEnv`）；`PTZMaxDurationMS` 硬上限为 2000ms，配置文件无法放宽。

---

## 6. REST 与 MQTT

**REST 前缀 `/api/v1`**，由 `api.Server.Handler()` 注册；除 `/api/v1/setup` 与 `/api/v1/auth/session` 外均经 `authRequired` 包装。该中间件把已鉴权用户包装成人工会话上下文 `control.WithHumanSession(...)`；自动化与算法事件路径不经过它，因此拿不到人工会话，无法驱动执行器。

| 方法 | 端点 | 用途 |
|---|---|---|
| POST | `/api/v1/setup` | 首次启动设置管理员令牌（无默认口令） |
| GET/POST | `/api/v1/auth/session` | 校验令牌 / 返回当前角色 |
| GET/POST | `/api/v1/devices` | 列出设备 / 新增设备（写需管理员） |
| GET/PUT/DELETE | `/api/v1/devices/{id}` | 单设备查询/更新/删除 |
| GET | `/api/v1/devices/{id}/stream?profile=main\|sub` | 获取播放地址 |
| POST | `/api/v1/devices/{id}/ptz` | 云台动作（`source` 字段被忽略） |
| POST | `/api/v1/ptz/{id}`、`/api/v1/ptz/{id}/stop`、`/api/v1/ptz/stop` | 云台动作 / 单设备停止 / 全部停止 |
| POST | `/api/v1/audio`、`/api/v1/audio/{id}` | 声音开关 |
| POST/DELETE | `/api/v1/talk`、`/api/v1/talk/{id}` | 对讲开始 / 结束（push-to-talk） |
| POST/DELETE | `/api/v1/record/{id}` | 开始 / 停止录像 |
| GET | `/api/v1/recordings` | 录像文件列表（查看历史不受安全停影响） |
| GET | `/api/v1/events` | 事件 SSE 推送（`text/event-stream`） |
| GET/POST | `/api/v1/events/rules` | 事件规则 / 自动化开关（只影响提醒与录像） |
| GET/POST | `/api/v1/settings` | 设置快照 / 更新全局录像兜底值 |
| GET | `/api/v1/safety/status` | 安全状态快照 |
| POST | `/api/v1/safety/stop` | 一键安全停（锁存） |
| POST | `/api/v1/safety/restore` | 清除安全停锁存，回到默认安全态 |
| POST | `/api/v1/safety` | 单项开关（`key`: `ptz`/`talk`/`audio`/`record`/`automation`/`reset`） |
| GET/POST | `/api/v1/algorithms` | 查询 / 启停算法（需管理员会话） |

**MQTT 仅出站**：主题前缀 `camera_hub/`，常量 `TopicEvents = "camera_hub/events/"`、`TopicReminders = "camera_hub/reminders/"`、`TopicStatus = "camera_hub/status/"`。平台**不订阅 MQTT 命令**——所有写操作必须走带鉴权的 REST，避免未鉴权 MQTT 成为执行器旁路。未启用时返回 `NoopPublisher`，保证零出站。

---

## 7. 录像路径与 NAS（部署层职责）

- Go 核心零第三方依赖，**不实现 SMB/NFS 客户端**；只写一个可配置的本地目录 `record.dir`（进程内为 `CAMERA_HUB_RECORD_PATH`）。
- 目录结构：`<dir>/<DEVICE_ID>/<timestamp>.mp4`（见 `record.ListRecordings`）。
- 每台摄像头通过 `RecordingPlan` 独立设置 `RetentionDays` 与 `MaxBytes`；`StartRetentionLoop` 每 5 分钟先按天数删除、再按容量从最旧开始循环覆盖。
- 默认不录音频（`Audio: false`）；移动侦测录像仅处理 `motion`/`human` 事件，且需自动化与录像同时启用、有冷却时间，**不调用 PTZ/Talk**。
- NAS 挂载由部署层完成：Docker 用宿主 `/etc/fstab` + compose bind mount；HAOS 加载项通过 Samba/NFS 类加载项挂到 `/share`。详见 `deploy/docker/DEPLOY.md` 第 9 节与 `deploy/haos-addon/DOCS.md` 第 9 节。

---

## 8. 算法适配器接口

详见 [ALGORITHM.md](ALGORITHM.md)。要点：

- `Detector` 接口只有 `Name()` / `Start(ctx, device, out)` / `Close()`，**没有任何 PTZ/Talk 方法**；`Registry` 默认 `enabled=false`，由人工管理员会话启用。
- `ONVIFEventDetector` 把 ONVIF 事件流转发到统一通道；`mapONVIFTopic` 映射人形/移动/声音/区域入侵/越线/逗留等主题。
- `EventRouter` 把所有事件（含 `baby_cry`）只送入 `ReminderSink`，带 30 秒限流；婴儿哭声插件 `BabyCryPlugin` 默认不加载（`BabyCrySlot`），需注册实现后才存在。
- `algorithm` 包不持有执行器引用，结构上无法驱动云台或对讲（对应 `SEC-BABY-01` / `ACT-05`）。

---

## 9. 安全结构性约束

| 机制 | 实现 | 约束 |
|---|---|---|
| 默认安全态 | `control.NewSafetyState()` | 冷启动全部执行器与录像关闭，重启不自动产生物理动作 |
| 一键安全停 | `SafetyState.StopAll()` + `Hub.SafetyStop()` | 锁存位 `stopLatched`；所有开关读取均返回关闭；强制结束对讲/云台/拾音/录像 |
| 人工会话 | `control.WithHumanSession` / `RequireHumanSession` | 执行器入口必须来自鉴权后的人工会话；忽略客户端自称的 `source` |
| 动作限位 | `SafetyConfig` + `PTZController` | 单次 ≤2000ms、冷却 1000ms、速度归一化限位、控制锁互斥 |
| 对讲超时 | `TalkMaxDuration()` | push-to-talk 30 秒硬上限，超时释放音频链路 |
| 出站白名单 | `control.NewEgressHTTPClient` | 默认仅环回与私网，白名单可追加；构造时不联网 |
| 角色分离 | `Role` + `requireAdmin` | 执行器、录制、设置、算法开关仅管理员可操作 |

> 架构与实现的最终验收，以 `qa/SAFETY_REVIEW.md` 第 9 节复核清单为准。
