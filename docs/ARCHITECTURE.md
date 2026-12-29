# Camera Hub 架构

[Go 核心](../core/cmd/camera-hub/main.go) 加载配置，管理鉴权、设备、录像、分析和广播任务。[Web 前端](../web/) 负责交互、WebRTC 协商与播放。Docker 构建读取 `core/` 和 `web/`，HAOS 加载项使用 `camera_hub/bin/` 与 `camera_hub/web/` 的构建副本。发布前需分别核对双架构核心、卡片与前端资源。

## 协议和媒体边界

[适配器工厂](../core/internal/protocol/protocol.go) 将前四类设备接入[核心媒体服务](../core/internal/media/)。内置国标服务启动时不传入中继注册器。仅小米接入 go2rtc，关闭它会停用小米路径。自定义适配器的媒体能力需单独核查。

| 设备 | 预览、监听、录像与分析的上游 | 控制、对讲、广播与事件 |
|---|---|---|
| RTSP | gortsplib 通过 TCP 拉取主流或已配置的子流 | 标准回传轨或 MULTITRANS 传送语音。无通用云台与设备事件 |
| ONVIF | 通过 Media 服务获取 RTSP 源，或另配 RTSP。可单独使用低清 Profile 预览 | PTZ、PullPoint 与语音回传分别协商。设备录像检索和 Replay 取决于固件 |
| GB28181 | [内置平台](../core/internal/gb28181/) 收 REGISTER、目录和心跳。点播用 INVITE 建立 RTP 会话，解复用 PS，封装 H.264/H.265 和兼容的 G.711、AAC 音轨 | 国标控制、独立 SIP 音频会话和告警。外部点流服务不提供内置 SIP 控制 |
| XM / iCSee | 视频和监听沿用 RTSP | DVRIP-Web 提供机型支持的云台、语音和告警，默认 TCP `34567`，通道 `0–255`。不提供存储卡回放 |
| 小米 | 本机 go2rtc 登记小米源，提供原流和兼容预览 | 支持机型可用云台步进和语音回传。登录、设备查询及部分建链依赖小米云，未接入云端告警 |

[依赖清单](../core/go.mod) 固定 gortsplib v5.8.0、mediacommon v2.11.0、Pion WebRTC v4.2.30 和 bbolt v1.5.1。国标依赖指向仓库内的 [gb28181-go 副本](../core/third_party/gb28181-go/)。许可见[第三方说明](../camera_hub/THIRD_PARTY_LICENSES.txt)。

## 从设备到客户端

1. [原生适配器](../core/internal/protocol/native.go) 按需打开上游，同一设备同一媒体源的读者共享连接。主流、子流、独立低清预览及设备回放可以各占一个源。无读者约 15 秒后回收空闲流。持续预览、保温、预录和分析会延长占用。
2. 浏览器将只收媒体的 SDP 提交给[核心信令接口](../core/internal/api/webrtc_proxy.go)。原生路径使用 Pion WebRTC，在受信网络内通过 ICE 协商动态 UDP 端口，未配置公网 STUN 或 TURN。小米预览由核心转发信令，浏览器连接 go2rtc 的 `8555/TCP、UDP`。中继 API 和 RTSP 仅监听主机回环，分别使用 `1984`、`8554`。网页反代只传递信令和 HTTP 请求。
3. [WebRTC 轨道选择](../core/internal/media/webrtc.go) 优先转发双方支持的编码。原生路径可按需把不兼容的视频转 H.264、音频转 Opus。`transcode_h264` 可主动请求主流兼容预览。子流不强制使用该选项。视频编码并发 `transcode.max_concurrent` 默认 1，可设 1–2。额度不足时可直放的主流尝试直放，仍需视频编码时可能返回 `transcode_busy`。
4. 原生录像、静态图和平台分析通过仅限回环的临时 RTSP 源交给 FFmpeg。小米从本地中继读原流。凭据由服务端处理，设备源不得写入前端、进程参数、日志或诊断报告。预览静音只影响本机播放。
5. 管理网页通过鉴权请求读取完成的 MP4 分片，由浏览器解码。HA 卡片和独立嵌入页经[嵌入接口](EMBED_CARDS.md)单独协商回放，核心打开文件并通过 [FFmpeg 与 Pion](../core/internal/media/convert.go) 发送。两条路径都无需给 go2rtc 挂载录像目录。ONVIF 设备端回放另由 [Replay 适配器](../core/internal/protocol/onvif_archive.go) 取流。

国标默认关闭。启用时设置独立 SIP 密码、20 位平台编号和非空域，保留严格认证。默认信令端口 `5060`、RTP 池 `30000–30050`、本机回环媒体源 `19850`。部署步骤见 [HAOS](../camera_hub/DOCS.md) 与 [Docker](../deploy/docker/DEPLOY.md)。

## 会话和任务

- 普通 API 使用登录会话。管理员管理设备、设置和控制，查看角色只读，事件角色限事件列表与 SSE。嵌入接口另校验令牌、来源、设备范围及功能。安全停用后须由管理员恢复，重启后录像默认关闭，事件联动常开。
- 云台按压后松开即停，默认单次上限 2 秒、冷却 1 秒。人工对讲默认无固定时长上限，可在设置中调整。浏览器采集麦克风后发送 8 kHz 单声道 G.711 A-law 帧。仅开启会话不产生音频。
- [广播执行器](../core/internal/api/broadcast_exec.go) 在服务端执行已提交的即时和定时任务。网页关闭不影响已受理任务。设备忙、服务停机或媒体不可用仍可能导致失败。任务状态和终端实际出声需分别核验。
- [分析调度器](../core/internal/algorithm/scheduler.go) 按设备和类型优先接收原生告警，仅补选缺项。规则控制提醒和事件录像。事件不会触发云台、对讲或广播。MQTT 默认关闭，启用后按 `camera_hub/` 下的事件、提醒和安全状态主题发布，不订阅控制命令。

## 录像与持久化

[录像器](../core/internal/record/) 按设备管理任务，复制原视频到 MP4。普通分段默认 5 分钟，可设 1–60 分钟，切点受关键帧影响。默认不录音。启用录音且源有音轨时尝试编码为 AAC。每周可设多时段，重叠时不重复录制。

[事件窗口](../core/internal/record/event_window.go) 默认预录与延录各 150 秒。预录使用设备目录内的滚动分片缓存，已有录像或定时计划正在覆盖时不另开预录。旧策略需显式保存新窗口。额外提醒类录像需单独授权，详见[触发条件](ALGORITHM.md)。

默认按设备保留 7 天、20 GiB。录像总开关和设备策略开启时每 5 分钟检查过期或超额分片，先删最旧文件，跳过写入中的录像。配置目录在 HAOS 为 `/data/camera-hub/`，Docker 为 `/app/config/`。默认录像根目录 `/data/recordings`，NAS 由宿主机挂载。

| 内容 | 存储和恢复行为 |
|---|---|
| 核心及小米配置 | `config.yaml`、`go2rtc.yaml`。部署脚本保留已有文件，小米登录状态可能存于后者 |
| 账号与设备 | `auth_users.json`、`embed_tokens.json`、`devices.json`。设备文件存在时优先于静态配置，可能含明文凭据 |
| 设置与策略 | `settings.json` 保存目录、规则及检测配置，`settings.json.recording.json` 保存设备录像策略与计划。网页国标配置另存 `gb-server.json` |
| 广播 | Docker 通过 `-broadcast-dir` 使用独立的 `/data/broadcast-media` 挂载。HAOS 和未指定该参数的部署沿用录像根目录同级的 `broadcast-media/`。备份音频、`index.json` 和 `tasks.json` |
| 事件 | `events.db` 保存最新 100000 条元数据。启动时恢复最近 200 条到内存，不重发联动。`GET /api/v1/events/list` 读快照，`history=1` 分页查历史，`GET /api/v1/events` 订阅增量 |
| 诊断 | 「设置」内运行日志与操作日志仅在内存。每类最多 300 条，默认 32 KiB，可调 1–64 KiB。超限移除最旧记录，重启清空并恢复默认限额 |

以上描述对应源码路径。禁用中继后的各协议实机验收、HAOS 升级和低功耗并发测试需按[真机清单](REAL_DEVICE_TODO.md)单独记录。
