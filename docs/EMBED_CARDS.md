# 嵌入卡片与受限接口

在 Home Assistant 中使用[自定义集成与仪表板卡片](../custom_components/camera_hub/README.md)。集成在 HA 后端保管令牌。独立网页可使用下面的嵌入页或 Web Component，但浏览器能接触调用方提供的令牌，只适用于受信页面。

## 创建和限制授权

1. 管理员进入 Camera Hub「设置 → Home Assistant 接入」。填写核心实际看到的 HA 来源 IP 和设备 ID 列表，多台用英文逗号分隔。经反向代理时填直接连接核心的代理来源，并在代理限制访问。核心不信任转发头中的客户端地址。
2. 网页默认授予 `live`，其余功能按需勾选。创建后只显示一次明文，直接填入 HA 集成配置，然后清除显示。平台保存加盐摘要。请保护 HA 配置和备份，切勿将令牌写入卡片 YAML、命令行、截图或日志。
3. 在「管理令牌」撤销不用的授权。撤销后新请求会被拒绝，已有会话请另行关闭。更换令牌时先核对设备范围、静态图和所需操作。

程序管理令牌使用管理员登录会话。`GET` 和 `POST /api/v1/embed/tokens` 分别列出和创建授权，`DELETE /api/v1/embed/tokens/{id}` 撤销。创建参数为 `name`、`features`、`ip_allowlist`、`device_ids` 和可选的 `ttl_seconds`。来源白名单必填，支持 IP 或 CIDR。API 的空设备列表代表所有设备，建议显式列出。未指定正有效期时授权长期有效。

## HA 的媒体通道

- 复制 `custom_components/camera_hub/`，重启 HA 并添加集成。平台根地址无需 `/api` 后缀，连接验证需要 `live`。在仪表板添加 JavaScript 模块资源 `/camera_hub/camera-hub-card.js`。更新加载项后仍需独立更新集成。
- 单路填 `device_id`，多路填 `device_ids`，`layout` 可选 1、2、4、8。空闲格按需显示 HA 相机静态图，点选才建立实时连接。「多路同看」允许逐路打开，其他格保持静音，共用控制区只操作当前设备。
- [相机实体](../custom_components/camera_hub/camera.py) 通过后端请求 JPEG。核心[静态图缓存](../core/internal/api/embed_snapshot.go)按设备和适配器合并并发抓图，最多同时生成两张，成功结果在内存保留约 1 分钟。抓图仍需短暂读取主流并解码一帧，不建立 WebRTC 会话。静态图可能滞后。
- 卡片的 `camera_hub/media` WebSocket 命令要求 HA 管理员且设备已配置。HA 后端转交 SDP 和对讲音频，浏览器通过 WebRTC 接收实时媒体。原生设备使用核心的 ICE 连接，小米实时预览另需 go2rtc。
- `camera_hub.play_recordings` 刷新平台录像列表。`camera_hub_recordings_updated` 只带 `device_id`、`recordings`、`playing` 的元数据，不含播放地址、令牌或音频。点选文件后，卡片用文件名发起新的授权协商。核心直接读取已完成的 MP4，所有设备的录像回放都无需让 go2rtc 访问录像目录。

## 独立嵌入

[嵌入页](../web/embed.html) 的查询参数和 [Web Component](../web/camera-hub-card.js) 的属性同名。独立页面加载 `/camera-hub-card.js`，使用 `camera-hub-card` 元素。保留同目录下的 `js/embed-core.js` 和 `js/webrtc-player.js`。HA 卡片使用不同脚本，两者不要在同一页面重复注册。

| 参数或属性 | 用途 |
|---|---|
| `device` | Camera Hub 设备 ID，省略时尝试使用首台获授权设备 |
| `features` | 用逗号分隔 `live`、`ptz`、`talk`、`record`、`algo`、`alarm`。省略显示全部，空串不显示功能块 |
| `theme` | `auto`、`light` 或 `dark` |
| `base` | API 根地址，同源部署留空。只允许受信目标 |
| `token` | 独立调用方提供的嵌入令牌。查询参数可能留在浏览历史、代理日志和来源信息中，组件属性也可被页面脚本读取 |

优先让受信后端保管长期令牌。不要把长期凭据放进 iframe 地址。独立页面的 `features` 只控制显示，服务器仍校验权限。点选实时画面或录像会触发 WebRTC 协商。[独立页面的对讲按钮](../web/js/embed-core.js)当前只发送会话开关，完整的麦克风音频上行请使用平台预览或 HA 卡片。

## API 速查

以下路径相对 `/api/v1/embed`。请求通过 `Authorization` 头使用 Bearer 认证。401 请查令牌、有效期和来源，403 请查设备范围和功能授权。接口以路径中的设备 ID 为准，列表按授权范围过滤。

| 方法和路径 | 权限 | 数据与用途 |
|---|---|---|
| `GET /devices` | `live` | 授权设备与能力。媒体入口字段不可用作 HA 连续流源 |
| `GET /devices/{id}/snapshot` | `live` | 主码流单帧 JPEG |
| `GET /devices/{id}/stream` | `live` | 预览入口信息，仍需认证并协商媒体 |
| `POST /devices/{id}/webrtc` | `live` | 提交只接收媒体的 SDP，返回 SDP 应答。`profile` 可为 `main` 或 `sub` |
| `POST /devices/{id}/ptz` | `ptz` | 方向、`duration_ms` 或 `stop`。按压 50–2000 毫秒 |
| `POST /devices/{id}/talk` | `talk` | 开关可用布尔字段 `on`。发送音频需同一 `session` 下的 `start`、`audio`、`stop` |
| `GET /devices/{id}/recordings` | `record` | 录像元数据，可能包含相对入口。HA 事件另行筛选字段 |
| `GET /devices/{id}/recordings/{name}/play` | `record` | 返回回放协商入口，不能直接作为播放器媒体源 |
| `POST /devices/{id}/recordings/{name}/webrtc` | `record` | 重新校验设备和文件，协商平台录像回放 |
| `GET /events` | `alarm` 或 `algo` | 最近事件窗口内获授权的记录，最多 200 条 |
| `GET / PUT /devices/{id}/record_control` | `record_control` | 读取录像状态或启停录像，需满足核心策略 |
| `GET / PUT /devices/{id}/analysis_control` | `analysis_control` | 读取、暂停或恢复已为该设备选中的分析任务 |

两个控制接口写入时使用布尔字段 `enabled`。查看录像或事件不会授予控制权限。安全停用和设备能力限制仍然生效。请分别验证授权范围、静态图、实时画面、实际出声、松开停止和录像回放。接口细节见[嵌入处理器](../core/internal/api/embed_api.go)与[控制处理器](../core/internal/api/embed_control.go)。
