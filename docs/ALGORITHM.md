# camera-hub 算法接口说明

> 本文描述 `core/internal/algorithm/` 的实际接口与事件路由。所有标识符均来自代码；文档不含任何地址、凭据或真实设备 ID。
>
> **免责声明（先读）**：算法事件**仅为提醒，不是安全保证，不是医疗或监护设备，不可无人值守依赖**。算法存在漏报与误报：没有提醒不代表没有情况。任何提醒都**请人工查看确认**。提醒**不会**驱动云台转动，**不会**自动发起对讲或自动发声安抚。

---

## 1. 设计原则

`algorithm` 包在结构上无法驱动执行器：

- `Detector` 接口只有 `Name()` / `Start(ctx, device, out)` / `Close()`，**没有任何 PTZ / Talk 方法**。
- 本包不持有 `protocol.Adapter` 或执行器引用；`EventRouter` 只把事件送入 `ReminderSink`。
- `Registry` 默认 `enabled=false`，必须由人工管理员会话通过 `SetEnabled` 启用；自动化总开关与一键安全停仍可随时关闭。
- 事件数据 `Event.Data` 只含类型、时间与占位标识，**禁止携带原始媒体**。

对应安全约束：`SEC-BABY-01`、`SEC-BABY-02`、`BABY-01`~`BABY-04`、`ACT-05`。

---

## 2. 事件类型（`core/internal/model/model.go`）

| `EventType` | 中文含义 | 主要来源 | 是否仅提醒 |
|---|---|---|---|
| `motion` | 移动侦测 | ONVIF `MotionAlarm` 主题 | 否（另可触发本地录像） |
| `human` | 人形检测 | ONVIF `human` 主题 | 否（另可触发本地录像） |
| `sound` | 声音检测 | ONVIF `DetectedSound` / `AudioSource` 主题 | 是 |
| `area_intrusion` | 区域入侵 | ONVIF `FieldDetector` / `area` 主题 | 是 |
| `line_cross` | 越线 | ONVIF `LineDetector` / `line` 主题 | 是 |
| `loiter` | 逗留 | ONVIF `loiter` 主题 | 是 |
| `baby_cry` | 疑似婴儿哭声 | 可插拔插件（默认不加载） | **是**：`IsReminderOnly()` 返回 `true`，强制使用专用提醒文案 |

`Event` 结构：`DeviceID`、`Type`、`Timestamp`、`Data`。`EventRouter` 按 `<DeviceID>|<Type>` 做 30 秒限流（`CooldownWindow()`），避免通知轰炸。

---

## 3. ONVIF 事件适配（`onvif_event.go`）

`ONVIFEventDetector` 把 ONVIF 适配器的事件流转发到统一通道：

- `Name()` 返回 `"onvif_events"`。
- `Start()` 调用 `adapter.Events(ctx)`，把收到的事件写入 `out chan<- model.Event`；通道积压时丢弃，避免阻塞事件源。
- `Close()` 由 `ctx` 取消事件协程，无需额外资源。
- 注册条件（`hub.go`）：设备 `Protocol` 为 `onvif` 且 `Capabilities.Events` 为 `true` 时，构造并注册 `ONVIFEventDetector`。
- 底层 `ONVIFAdapter.Events()` 每 5 秒调用一次 `PullMessages`（`PT5S`、`MessageLimit 50`），由 `mapONVIFTopic` 把主题映射为上表事件类型；`Event.Data` 仅存 `topic` 字符串。

> 事件不产生？确认设备 `capabilities.events` 为 `true`，且算法与自动化均已启用（算法默认关闭）。

---

## 4. 提醒路由（`reminder.go`）

`EventRouter` 是事件的唯一出口，**没有执行器调用路径**：

1. `Route(ctx, event)` 先按 `<DeviceID>|<Type>` 限流（30 秒窗口）。
2. 按事件类型生成文案；`baby_cry` 强制使用 `BabyCryReminderText()`。
3. 调用 `ReminderSink.Notify(ctx, Reminder)` 输出。`Reminder` 含 `DeviceID`、`Type`、`Text`、`Timestamp`，**不含执行器命令、不含媒体**。

内置实现：

- `LogReminderSink`：仅写本地日志，不访问网络、不携带媒体数据。
- `mqttReminderSink`（`hub.go`）：把提醒发布到 `TopicReminders + DeviceID`（`camera_hub/reminders/`）；MQTT 未启用时为 `NoopPublisher`，零出站。

提醒文案（均含"请人工查看确认"，无确定性措辞）：

| 事件 | 文案 |
|---|---|
| `motion` | 检测到画面变动，请人工查看确认。 |
| `human` | 检测到疑似人形，请人工查看确认。 |
| `sound` | 检测到异常声音，请人工查看确认。 |
| `area_intrusion` | 检测到区域入侵，请人工查看确认。 |
| `line_cross` | 检测到越线，请人工查看确认。 |
| `loiter` | 检测到逗留，请人工查看确认。 |
| `baby_cry` | 检测到疑似婴儿哭声，请人工查看确认。本提醒仅为辅助提示，非安全保证，不可无人值守依赖。 |

事件经 `Hub.eventLoop` 同时：向 SSE 订阅者推送（`GET /api/v1/events`）、发布到 `camera_hub/events/`、交给 `EventRouter` 生成提醒。`motion`/`human` 另可触发移动侦测录像（`MotionRecordSupervisor`），但**不调用 PTZ/Talk**。

---

## 5. 婴儿哭声可插拔插件接口（默认关闭）

### 5.1 接口定义

```go
// Detector 是算法适配器统一接口；无任何 PTZ/Talk 方法。
type Detector interface {
    Name() string
    Start(ctx context.Context, device *model.Device, out chan<- model.Event) error
    Close() error
}

// BabyCryPlugin 在 Detector 基础上要求提供合规提醒文案。
type BabyCryPlugin interface {
    Detector
    ReminderText() string // 必须包含"请人工查看确认"，不得使用"安全/正常"等确定性措辞
}
```

### 5.2 默认状态

- `BabyCrySlot`：内置的插件加载位，`Name()` 返回 `"baby_cry_slot"`；`Start()` 返回 `ErrUnsupported`，**不产生任何事件**。
- `Registry.LoadPlugins(ctx, dir)`：仅扫描插件描述，**不自动加载二进制、不自动启用**；当前版本返回空列表并提示"未加载任何婴儿哭声模型，默认关闭"——避免引入未经验证的第三方代码。
- `Registry.RegisterBabyCryPlugin(plugin)`：注册一个实现 `BabyCryPlugin` 的适配器；未注册时该能力不存在。

### 5.3 接入步骤（供后续扩展）

1. 实现 `BabyCryPlugin`：`Start()` 只向 `out` 写入 `Event{Type: model.EventBabyCry, ...}`；`ReminderText()` 返回含"请人工查看确认"的文案。
2. 注册：`registry.RegisterBabyCryPlugin(plugin)`。
3. 由人工管理员会话启用算法：`POST /api/v1/algorithms` 请求体 `{"enabled":true}`；查询当前状态用 `GET /api/v1/algorithms`。
4. 若需逐设备控制提醒，用 `POST /api/v1/events/rules` 调整 `rules`（例如 `baby_cry`）与 `automation` 开关；规则**只影响提醒与录像，永不驱动执行器**。
5. 启用后仍受一键安全停与自动化总开关约束；任一关闭即停止事件产生。

---

## 6. 免责声明（不可关闭）

> **仅提醒 · 非安全保证 · 不可无人值守依赖。**
>
> 哭声识别属于算法辅助提醒，**不是安全保证，也不是医疗或监护设备**。算法存在漏报与误报：没有提醒不代表没有情况，请按家庭看护习惯定期人工查看。任何提醒都**请人工查看确认**，不要把提醒当作孩子已经得到照顾。
>
> 本页提醒**不会**驱动云台转动，**不会**自动发起对讲或自动发声安抚。如需操作，必须由人手动完成。

该声明在 Web UI 婴儿监测页（`web/js/views/baby.js`）常驻展示，并固化在后端 `BabyCryReminderText()` 中。提醒文案只包含类型、时间与占位设备标识，不含原始画面或音频。

---

## 7. 验证要点（交付前）

1. 冷启动未启用算法时，`GET /api/v1/algorithms` 返回 `enabled:false`，无事件产生。
2. 注入 `motion`/`human` 事件：只生成提醒/可选本地录像，云台与对讲无动作。
3. 注入 `baby_cry` 事件：文案与 `BabyCryReminderText()` 一致，含免责声明，无执行器动作。
4. 高频事件下 30 秒限流生效，无通知轰炸。
5. 启用一键安全停后，即使算法开关为开，也不再产生事件/提醒。
6. 事件与提醒的 MQTT 主题分别为 `camera_hub/events/<DEVICE_ID>` 与 `camera_hub/reminders/<DEVICE_ID>`；MQTT 未启用时无出站。

> 最终验收以 `qa/SAFETY_REVIEW.md` 第 9 节复核清单为准。
