# camera-hub 故障排查与恢复

> 本文所有地址、账号、令牌、密码、设备 ID 均以 `<...>` 占位符表示。**不要**把真实凭据写入配置、日志或工单。
> 命令中的 `<API_BASE_URL>` 指核心 REST 基址（形如 `http://<HOST>:<PORT>`），`<GO2RTC_API_URL>` 指本地 go2rtc API 基址，实际值由部署层填写。

---

## 0. 通用排查顺序（先做这四步）

1. **看日志**：Docker 用 `docker compose -f deploy/docker/docker-compose.yml logs -f camera-hub`；HAOS 在加载项 **Log** 标签页查看。核心日志应出现启动监听信息；HAOS 加载项应出现 `Starting camera-hub core`。
2. **看安全态**：`GET <API_BASE_URL>/api/v1/safety/status`。若 `safety_stopped` 为 `true`，所有执行器与录像被锁存，属预期行为（见第 8 节恢复）。
3. **看鉴权与首次启动**：首次启动必须先 `POST <API_BASE_URL>/api/v1/setup` 设置管理员令牌；业务接口在此之前返回服务不可用。未登录访问任意接口返回未授权。
4. **看 go2rtc 就绪**：`curl -fsS <GO2RTC_API_URL>/api/version`，并确认流列表接口可用。

> 三个最可能的故障点是：**网络/发现不通**、**凭据或占位符未替换**、**录像目录权限**。下面按场景展开。

---

## 1. RTSP 接入失败

| 项 | 内容 |
|---|---|
| 症状 | 设备列表正常，预览无画面；`GET /api/v1/devices/{id}/stream` 返回错误或空 `url` |
| 原因 | `rtsp_url` 仍是占位符；摄像头与宿主机网络不通；go2rtc 未注册流 |
| 检查 | 确认 `core/config.example.yaml` 复制后的 `rtsp_url` 已替换为内网地址且不含真实凭据入库；确认摄像头 RTSP 端口可达；`curl -fsS <GO2RTC_API_URL>/api/streams` 查看是否存在名为 `<DEVICE_ID>` 的流 |
| 修复 | 修正配置后重启核心；核心通过 `Go2RTCClient.EnsureStream` 调用 `POST /api/streams?name=<DEVICE_ID>&src=<SOURCE>` 重新注册。注意核心不实现 RTSP/RTP 栈，源必须由 go2rtc 消费 |

> 雄迈室内带屏云台机的云台能力未确认：默认只做流接入，`capabilities.ptz` 保持 `false`，能力探测后再启用。

---

## 2. 小米：go2rtc token / 验证码问题

| 项 | 内容 |
|---|---|
| 症状 | 小米设备无流；go2rtc 日志出现认证失败、token 失效或需要验证码 |
| 原因 | 账号/令牌由用户在 **go2rtc 侧本地配置**填入，平台不存储也不代理；令牌过期或验证码未在本地完成 |
| 检查 | 检查部署层 go2rtc 配置（`deploy/docker/config/go2rtc.yaml` 或 HAOS 加载项 `/data/camera-hub/go2rtc.yaml`，该文件仅当不存在时由 `run.sh` 生成 `streams: {}`）；确认核心配置中 `xiaomi_device_id` / `xiaomi_model` 已填占位替换值；`curl -fsS <GO2RTC_API_URL>/api/streams` 查看 `xiaomi://<DEVICE_ID>` 源是否注册成功 |
| 修复 | 在 **go2rtc 本地配置**中按厂商流程刷新 token / 完成验证码，再让核心重新注册流；平台侧无需也不应保存小米云凭据 |

**H.265 → H.264 转码**：小米原生 H.265 需转码。核心会在 `transcode_h264: true` 且全局 `transcode.enabled: true` 时，向源追加 `transcode=H264` 参数；`TranscodeLimiter` 限制并发路数（默认 1，上限 2，对应 J3455 硬转码能力）。额度用尽时回退原生编码，属正常降级，**不是故障**。

**能力限制（不是故障）**：`XiaomiAdapter` 的 `PTZ()` / `Audio()` / `Talk()` / `Events()` 均返回不支持；如需云台请使用设备厂商本地客户端。

> 隐私边界：平台不主动发起任何云端访问。设备与厂商云之间的通信属设备固有行为，详见 `README.md` 第 4.4 节。

---

## 3. ONVIF 发现失败 / 接入失败

| 项 | 内容 |
|---|---|
| 症状 | `Discover()` 返回空列表；或配置 `onvif_endpoint` 后 `GetStreamUri` 报错、`PTZ` 无反应 |
| 原因 | WS-Discovery 依赖 UDP 组播；容器未用 host 网络；跨网段；`onvif_profile` 与实际 ProfileToken 不符；用户名密码错误 |
| 检查 | 1) 确认使用宿主机网络：Docker compose 为 `network_mode: host`，HAOS 加载项为 `host_network: true`；2) 防火墙放行 UDP 3702 与 WS-Discovery 组播（组播地址见 `core/internal/protocol/onvif.go` 的 `Discover()` 常量）；3) 摄像头与宿主机在同一 IoT 网段；4) 若跨网段，跳过发现，直接在 `onvif_endpoint` 填入设备服务地址；5) `onvif_profile` 默认 `Profile_1`，请与设备实际值核对 |
| 修复 | 修正网络/防火墙或改用单播 endpoint；凭据只从 `${ENV_VAR}` 注入；修正后重新注册流 |

**事件不产生**：`Events()` 每 5 秒用 `PullMessages` 轮询，且算法默认关闭。需在 Web UI/REST 启用算法与自动化后才有事件；主题映射见 `docs/ALGORITHM.md`。

**声音开关无效**：ONVIF 标准没有统一"声音开关"，`Audio()` 通过 `SetAudioEncoderConfiguration` 尽力控制，不同厂商对 `Bitrate=0` 解释不同；可靠静音请优先使用设备厂商本地方式。

---

## 4. GB28181 注册 / 点流失败

| 项 | 内容 |
|---|---|
| 症状 | 设备无流；媒体服务器返回错误码；点流拿不到 `stream_url` |
| 原因 | 平台**不实现 SIP/GB28181 信令栈**，注册、INVITE、点流由外部媒体服务器（如 ZLMediaKit）完成；核心只调用其 REST 播放接口。故"注册失败"应到媒体服务器侧排查 |
| 检查 | 1) 外部媒体服务器的 SIP 注册状态与设备编号/通道是否一致；2) `media_server_url` 与 `media_server_play_path`（默认 `/api/play`）是否正确；3) `gb28181_channel` / `gb28181_device_id` 是否已替换占位符；4) 密码由 `${GB28181_PASSWORD_*}` 注入，经请求头 `X-GB28181-Password` 传递，不进 URL/日志；5) 出站白名单 `egress_allowlist` 是否放行媒体服务器地址；6) 响应是否含 `stream_url` 或 `url` 字段 |
| 修复 | 在媒体服务器侧恢复注册/点流；修正核心配置中的地址与通道后重启；核心会把返回的源注册进 go2rtc |

> 云台、对讲、事件在 GB28181 适配器中也返回不支持（由外部 SIP 服务器处理，平台默认关闭）。

---

## 5. 录像写不进 NAS / 权限错误

| 项 | 内容 |
|---|---|
| 症状 | 录像目录无文件；日志出现 `permission denied`；核心录像线程短时卡住 |
| 原因 | 核心进程用户与 NAS 导出目录属主不匹配；宿主未挂载共享；路径变量语义混淆 |
| 检查 | 1) 宿主 `findmnt -T <HOST_MOUNT_DIR>` 确认 NAS 已挂载；2) 容器内以核心用户做写测试（见下）；3) 区分 `RECORDING_PATH`（宿主目录）与 `CAMERA_HUB_RECORD_PATH`（进程内路径，容器中为 `/data/recordings`）；4) 确认 `core/config.example.yaml` 的 `record.dir` 与部署传入路径一致 |
| 修复 | Docker：核心用户 UID/GID **10001**，在 NAS 服务器端把导出目录属主设为 `10001:10001`（或 `all_squash,anonuid=10001,anongid=10001`）；HAOS：核心用户 UID/GID **1000**，在 Samba/NFS 加载项侧保证对 `/share/recordings` 可写。**不要**试图在容器内 `chown` NFS 挂载根来"修权限" |

```bash
# Docker：以核心用户（UID 10001）做写测试
docker compose -f deploy/docker/docker-compose.yml exec camera-hub \
  sh -c 'touch /data/recordings/.write_test && rm -f /data/recordings/.write_test && echo WRITE_OK'

# 确认核心收到的是 NAS 路径（期望 /data/recordings）
docker compose -f deploy/docker/docker-compose.yml exec camera-hub printenv CAMERA_HUB_RECORD_PATH
```

看到 `WRITE_OK` 且录像根目录下出现以 `<DEVICE_ID>` 命名的子目录，即为写入成功。

**其他注意**：NFS `hard mount` 断网时可能阻塞，`timeo`/`retrans` 已限制重试时长；更看重"不卡主服务"可改 `soft`（可能丢失该段录像）。NAS 录像**不在 HA 快照/本地 tar 备份范围内**，需由 NAS 自身快照/RAID/异地备份负责。逐设备保留天数与容量上限由核心管理，请确保 NAS 空间充足。

---

## 6. Web UI 打不开

| 项 | 内容 |
|---|---|
| 症状 | 浏览器无法访问管理界面；返回 404 / 未授权；页面空白 |
| 原因 | 核心 HTTP 服务未监听；静态目录参数 `-web` 指向错误；端口被占用；首次未设置管理员令牌 |
| 检查 | 1) 确认核心日志显示已启动监听；2) 检查进程启动参数 `-web` 是否指向包含 `index.html` 的目录（当前仓库静态资源在 `web/` 根目录，而 `main.go` 默认值为 `../web/dist`，部署时需按实际目录调整）；3) `ss -lntup` 检查端口是否被占用；4) `GET <API_BASE_URL>/api/v1/safety/status` 验证 API 是否可达；5) 首次启动先完成 `POST /api/v1/setup` |
| 修复 | 修正 `-web` 路径或端口；确认管理端口只监听内网/VPN，未对公网映射。静态处理器 `handleStatic` 会拒绝 `/api/` 路径，这是预期行为 |

> 未连接后端时 Web UI 会进入演示模式，界面显示占位数据、控制指令不会下发到设备；这不是故障。

---

## 7. 安全停后如何恢复

**一键安全停**是锁存状态：置位后所有开关读取都返回关闭，只能由管理员显式清除。

1. 在 Web UI 点击 **「恢复安全默认」**（管理员），或调用：
   ```bash
   curl -fsS -X POST -H "Authorization: Bearer <ADMIN_TOKEN>" \
     <API_BASE_URL>/api/v1/safety/restore
   ```
2. 该操作**只清除安全停锁存**，回到冷启动默认安全态：云台、对讲、声音、录像、自动化**仍全部关闭**。
3. 按需逐项手动启用（均需管理员会话）：
   ```bash
   # key 可取 ptz / talk / audio / record / automation
   curl -fsS -X POST -H "Authorization: Bearer <ADMIN_TOKEN>" \
     -H 'Content-Type: application/json' \
     -d '{"key":"ptz","enabled":true}' \
     <API_BASE_URL>/api/v1/safety
   ```
4. 用 `GET <API_BASE_URL>/api/v1/safety/status` 确认 `safety_stopped` 为 `false` 且各开关状态符合预期。
5. 录像不会因恢复而自动开始；对讲需人工实时发起；自动化即便启用也**只产生提醒**，不会驱动云台或对讲。

> 紧急情况下可再次执行 `POST /api/v1/safety/stop`（Web UI 设置页的「停用所有执行器」，仅管理员可见）。该操作不影响摄像头本体的厂商客户端与本地 RTSP。

---

## 8. 断电 / 断网 / 重启后的行为

- 冷启动默认安全态：云台静止、扬声器无声、无残留拾音，UI 显示安全态。
- 断网：本地流与本地录像继续；云台/对讲链路不可用时明确标记"不可用"，不重放积压指令；网络恢复后需人工确认再启用执行器。
- 算法/传感器失效：事件失败不影响执行器安全默认态；误报不得触发任何物理动作。
- NAS 断开：录像写入可能失败或阻塞，核心应仅记录日志、不影响主服务与流分发；链路恢复后新录像自动续写，中断期间是否补录取决于 go2rtc 缓冲策略。

---

## 9. 升级失败与回滚

**铁律：任何镜像升级、配置迁移或加载项变更前，先确认存在"当天"的完整备份，否则不操作。**

- **Docker**：备份 `docker-compose.yml`、`.env`、`config/`、`record/`；升级后跑 `DEPLOY.md` 第 5 节验证；失败则 `down` → 恢复备份 → `up -d --build`。
- **HAOS**：升级前通过 Home Assistant 快照备份系统或单独备份加载项 `/data`；先在备用环境做恢复演练；失败则停止加载项、恢复快照后重启。
- 回滚后务必重跑安全态与流接入验证，确认没有残留的执行器启用状态。

---

## 10. 仍无法解决

请记录以下内容再求助（**打码所有地址与凭据**）：核心与 go2rtc 日志片段、安全态快照、设备协议与型号、部署方式（Docker / HAOS）、已尝试的检查步骤。不要提交含真实账号、令牌或设备 ID 的原始配置文件。
