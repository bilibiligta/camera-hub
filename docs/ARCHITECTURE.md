# Camera Hub 架构

## 运行组件

| 组件 | 职责 |
|---|---|
| [Web 前端](../web/) | 登录、设备表单、接收 WebRTC 媒体、控制会话、录像与事件页面 |
| [Go 核心](../core/cmd/camera-hub/main.go) | 加载配置、启动 HTTP 服务、管理设备与权限、调度录像和本地分析、按需启用 SIP 平台 |
| [协议适配器](../core/internal/protocol/) | 解析设备源，提供协议支持的控制与事件接口 |
| 媒体后端 | 内置协议的浏览器预览使用 go2rtc。内置国标无声录像可直读本机 MPEG-TS，带声音录像通过中继解包 G.711。厂商适配器可实现 PreviewSignaler 独立协商 |
| FFmpeg | 为兼容预览转码、录制 MP4、解码本地检测所需的采样数据 |

[Go 模块](../core/go.mod) 指定 Go 1.26.6 工具链，内置国标服务依赖 `github.com/mickeyzzc/gb28181-go`。Docker 从 `core/` 构建并使用 `web/`。加载项使用 `camera_hub/bin/` 和 `camera_hub/web/`，发布时需同步两种架构的二进制与前端资源。

## 从设备到播放器

1. [Hub](../core/internal/api/hub.go) 为设备创建适配器。启动时预注册普通设备的原始流，国标按需点播。注册成功只说明中继接受了源，仍需等待解码帧。
2. 协议适配器通过统一媒体后端登记媒体源。当前内置后端是 [go2rtc](../core/internal/protocol/go2rtc.go)，但适配器接口保留原生 RTSP/RTP 后端扩展点。媒体源可能包含凭据，不应记录请求 URL、查询参数或原始响应。设备配置和小米登录状态另行持久化。
3. 浏览器向 `POST /api/v1/devices/{id}/webrtc` 发送只接收媒体的 SDP。核心校验会话、设备和媒体方向。实现 PreviewSignaler 的适配器自行处理 SDP，其余设备将信令转交 go2rtc。媒体通过 `8555/TCP、UDP` 在浏览器与 go2rtc 间传输。[网络配置](../camera_hub/relay-local.yaml) 默认将中继 API 和 RTSP 绑定在 `127.0.0.1` 的 `1984` 和 `8554`。
4. `profile=main` 默认使用主码流。五种协议均可通过 `transcode_h264` 选择独立的 H.264 + Opus 兼容预览流。新建小米设备时表单默认勾选。`transcode.max_concurrent` 默认 1，可设 1–2。额度已满时先尝试回收空闲流，无可用额度则回退原流。`profile=sub` 使用单独填写的 RTSP 子码流。预览转码与切换不改变录像、分析、云台和对讲通道。
5. ONVIF 的 `onvif_low_preview` 独立选择同一视频源的低分辨率 Profile，保留主流供录像和检测。RTSP 与 ONVIF 默认 `talk_protocol=rtsp`，可选择 `multitrans`，仅在对讲期间向本机中继登记临时回传流。
6. 网页按设备在页面内存中维护静音状态。预览开声无需下发设备指令，也不打开浏览器麦克风。对讲由独立的人工会话传输，可选超时。

## 协议差异

| 来源 | 取流和设备交互 |
|---|---|
| RTSP | 解析主码流 URL 和可选认证字段。优先保留原生 RTSP 源，浏览器不兼容或需要回传时才使用媒体中继。无通用 PTZ 和设备事件 |
| ONVIF | 从设备服务查询 Media、PTZ、Events 地址，按给定 Profile 或 `GetProfiles` 结果获取 RTSP URI。服务和流地址受同主机检查。使用 `ContinuousMove`、`Stop` 和 PullPoint 事件订阅，对讲使用媒体回传轨或 MULTITRANS |
| GB28181 | [内置平台](../core/internal/gb28181/) 接收 SIP REGISTER、目录、心跳和告警。点播时发 INVITE，接收 RTP 并保留国标媒体会话，浏览器播放或转码时才交给媒体后端。支持 H.264、H.265 及兼容的 G.711、AAC 音轨。云台走国标控制，对讲另建 SIP 音频会话 |
| 小米 | 登录向导经本机 go2rtc 访问小米云，支持图形验证码及二次验证。原始 `xiaomi://` 会话供取流、录像及兼容机型的云台步进、音频回传复用。未订阅小米云告警 |
| XM / iCSee | 复用 RTSP 媒体源。另用本地 DVRIP-Web 会话实现云台、对讲及支持的告警。默认使用 RTSP 主机的 TCP `34567`，通道编号 `0–255`。固件需提供对应服务，无相机存储卡检索与回放 |

国标服务默认关闭。启用时必须设置独立 SIP 密码、20 位数字的平台编号和非空域。保留严格认证，限制注册来源。默认信令端口为 `5060`，RTP 池为 `30000–30050`，本机媒体源仅监听回环 `19850`。部署方式和设备注册流程见[加载项文档](../camera_hub/DOCS.md)与 [Docker 文档](../deploy/docker/DEPLOY.md)。

## 会话与控制

- 首次设置后，普通 API 用 `Authorization` 中的 Bearer 会话鉴权。`admin` 可管理设备、控制和写入设置，`view` 用于查看，`event` 仅可读取事件列表和事件流。嵌入接口使用[单独令牌](EMBED_CARDS.md)。
- 管理员在实时画面按压云台时启用控制，松开时发送停止。默认单次动作上限 2 秒，冷却 1 秒。对讲需进入安全浏览器环境并授权麦克风，默认会话上限 30 秒。控制器限制同一设备的并发控制。
- `POST /api/v1/talk/{id}` 启动对讲，`POST /api/v1/talk/{id}/audio` 上传 8 kHz 单声道 G.711 A-law 音频，`DELETE /api/v1/talk/{id}` 结束。适配器按设备能力处理回传。
- 安全停用状态会阻止控制、录像和自动化。重启后需在录像管理重新开启录像与自动化联动。手动对讲需管理员主动按压。预览静音由浏览器独立管理。事件不调用云台和对讲。
- MQTT 默认关闭。开启时使用受信内网代理，按 QoS 0 发布 `camera_hub/events/{id}`、`camera_hub/reminders/{id}`，安全停用时发布 `camera_hub/status/`。无 MQTT 控制命令订阅。

## 录像、分析和持久化

[录像器](../core/internal/record/) 针对同一设备同时只运行一个任务。需要认证的源通过本地中继交给 FFmpeg。收到首帧后报告启动成功。默认按 300 秒分段并复制原视频，实际切分受关键帧影响。录音默认关闭，核心 `record.audio` 允许且录制请求或设备策略启用时才尝试将音轨转为 AAC。

录像按设备子目录保存，保留期和容量按设备执行，缺省为 7 天和 20 GiB。录像总开关和相应策略开启时，每 5 分钟清理过期或超额的旧分片，跳过当前正在写入的文件。NAS 由宿主机负责挂载。[本地分析与事件](ALGORITHM.md) 独立读取原始中继，检测过程只处理内存数据。符合规则的移动或人员事件可由录像服务录制。

| 状态 | 存储位置与优先级 |
|---|---|
| 核心、媒体配置 | `config.yaml`、`go2rtc.yaml`。首次启动补齐缺失文件。小米登录令牌可能保存在后者 |
| 平台账号、嵌入令牌 | `auth_users.json`、`embed_tokens.json`。网页会话标识保存在浏览器 `localStorage` |
| 设备 | `devices.json` 存在时优先于静态设备配置。可能包含明文设备凭据 |
| 设置与计划 | `settings.json` 持久化录像位置、检测设置与规则等，录像计划保存在 `settings.json.recording.json` |
| 最近事件 | 内存最多 200 条，重启清空。`GET /api/v1/events/list` 提供快照，`GET /api/v1/events` 提供 SSE 增量 |

加载项配置目录为 `/data/camera-hub/`，Docker 核心配置目录为 `/app/config/`。默认录像根目录是 `/data/recordings`。配置、部署选项、登录令牌和备份都应限制读取权限。使用小米协议前请确认允许访问小米云。
