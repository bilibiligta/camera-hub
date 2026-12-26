# 在飞牛 NAS 部署 Camera Hub 并接入 Home Assistant

## 升级与回滚

停录并停止旧服务，备份编排文件、`.env`、配置目录（含 `events.db`）、广播媒体与任务、录像、模型及 HA 自定义集成。不要同时启动占用相同 SIP 和 RTP 端口的实例。迁移到 NAS 如需改变设备注册目标，先备份原配置并安排切换。仅更新加载项通常无需修改相机。

按 [Docker 部署指南](../deploy/docker/DEPLOY.md) 准备目录和权限。先确认 NAS 挂载有效、核心能写录像目录。广播素材与任务使用独立命名卷，也可用 `BROADCAST_PATH` 指定宿主目录。升级前先备份旧容器里录像目录同级的广播库，再按指南迁移，空卷不会自动导入旧文件。回滚时停止服务，恢复匹配的镜像、集成和配置备份，单独核对外部存储。

## 飞牛启动与自检

进入 `deploy/docker/`，明确选择模式，检查、启动和验证使用同一名称。脚本省略模式时默认 `ai`。

```sh
sh fnos.sh check native
sh fnos.sh up native
sh fnos.sh verify native
```

| 模式 | 选择依据 |
|---|---|
| `native` | 只启核心，适合 RTSP、水星 ONVIF、GB28181、XM，无需 go2rtc |
| `base` | 核心和小米中继。基础移动和普通声音在所有模式都可用 |
| `ai` | 基础服务加本机 YAMNet 啼哭分类 |
| `vision` | 基础服务加 OpenCV 视觉服务 |
| `full` | 基础服务加 YAMNet 和视觉服务 |
| `intel` | `ai` 加 VAAPI 视频编码，脚本读取渲染设备的组 ID。依赖驱动与权限，不会加速 YAMNet |

手动编排可在基础文件后叠加所需服务。以下示例只用原生媒体和视觉检测。更新、重建或查看状态时使用相同的文件组合。切换模式前先用原编排停掉不再需要的服务。

```sh
docker compose -f docker-compose.yml -f compose.native.yml -f compose.vision.yml up -d --build
```

需要小米、YAMNet 和 Intel 编码时可用 `sh fnos.sh up intel`。手动编排等效命令如下。

```sh
export RENDER_GID=$(stat -c %g /dev/dri/renderD128)
docker compose -f docker-compose.yml -f compose.ai.yml -f compose.intel.yml up -d --build
```

`check` 只解析编排。`verify` 检查配置与录像目录写权限，并按模式检查中继、分析套接字、静音分类、空白帧人形检测或合成画面编码。核显自检失败时改用 `ai` 重新构建。自检不覆盖摄像头出流、模型准确率或 J3455 多路负载。

## 预览与对讲

建议用可信 HTTPS 域名反代整个站点，保留请求路径、鉴权头、POST 和持续连接。原生实时预览和嵌入回放还需浏览器可达核心通过 ICE 协商的动态 UDP 端口。仅小米实时预览使用 `8555/TCP、UDP`。中继管理端口只允许回环访问。

也可将证书链和私钥放入配置目录并限制读取权限。在 `.env` 同时设置 `CAMERA_HUB_TLS_CERT` 与 `CAMERA_HUB_TLS_KEY`，值为容器内证书路径。HAOS 加载项使用 `/ssl/fullchain.pem` 和 `/ssl/privkey.pem`，打开 `https_enabled`。证书名称需匹配访问域名。

在实时画面打开对讲，允许电脑浏览器使用麦克风，按住说话，松开结束。网页不会自动改变预览音量。RTSP 视频可用不代表摄像机支持语音回传，部分水星设备需选 MULTITRANS。国标设备需支持对应的广播和媒体回传。

J3455 级主机先试按需连接、原码播放和低清预览，观察解码与转码负载再增加路数。小米画质先试设备默认或 subtype 0，含义取决于固件。转码码率只影响兼容预览。设备高级配置接受以下单层 YAML，保存时覆盖同名表单项。最后一行只适用于小米。

```yaml
preview_mode: balanced
transcode_h264: true
preview_bitrate: 4
xiaomi_subtype: 0
```

`demand` 按需连接，`balanced` 从打开主预览起额外保持连接 90 秒，`always` 持续拉取。常驻会增加带宽和耗电，电池设备尤其要谨慎。国标另有注册后点播选项。预录、分析或定时录像也会独立取流。

## 广播中心

1. 在「广播中心 → 新建任务」命名并选择支持对讲的设备。可上传音频、引用媒体库、浏览器录音，或用 eSpeak NG 离线合成普通话和英语。单个文件和录音上限 10 MB，文字最多 200 字。提交时本地片段会存入服务端媒体库。
2. 选择精确到秒的时间，或点「此刻」再「开始播报」。确认服务端受理后可关闭网页。单任务最多选择 50 台设备、50 个片段，同时播送最多 4 台，执行时限 300 秒。停机或繁忙导致错过执行窗口的任务不会无限补播。
3. 在「任务记录」核对各任务结果，点击「重发」可调整设备和时间。任务记录与媒体库各限 20 条。删除素材可能使旧任务无法重发。现场核对实际出声、尾音完整性和停止后的预览恢复。

## ONVIF 与国标

添加 ONVIF 设备时点击发现。WS-Discovery 从服务器网卡发起，跨网段或异地组网可能收不到组播。可填设备主机、端口或完整设备服务地址，检查 NAS 路由和防火墙。需要扩展 `safety.egress_allowlist` 时仅放行必要设备。选择独立 RTSP 视频源时，分别配置主、子流认证，ONVIF 账号用于控制和订阅。

1. 在 `.env` 开启 `CAMERA_HUB_GB28181_ENABLED`，设置独立的 `CAMERA_HUB_GB28181_PASSWORD`。加载项对应 `gb28181_enabled` 与 `gb28181_password`。保留严格认证。
2. 在「设置 → GB28181 服务器」核对配置。已正常注册时无需保存。网页配置保存在 `gb-server.json`，重启后优先使用。恢复部署配置会移除覆盖，重启后生效。
3. 在设备端填写服务器可达地址、SIP 端口（默认 5060）、20 位服务器编号、匹配的域和注册密码。设备编号应唯一，保留设备通道编号。
4. 按所选传输方式放行 SIP 和 RTP 端口，默认 RTP 池 30000–30050。到设备列表选择已注册的在线通道并添加。能注册却无画面时分别检查 INVITE、RTP 和视频关键帧。

## 录像、事件与本地分析

在「录像管理」启用设备策略和「允许录像」，定时和事件任务还需「自动化联动」。按服务器当地时间添加多个每周时段。普通录像按 1–60 分钟切分。需要声音时先启用 `record.audio` 并重启，再在设备策略中勾选「录制声音」。在 NAS 上检查已完成分片、实际音轨和同步。

保存事件策略后默认预录和延录各 150 秒。预录会持续占用网络并在录像目录写入缓存，可填 0 关闭。啼哭、婴儿面部遮挡和国标通用告警默认只提醒，录像需另行勾选。事件中心的 `events.db` 保留最新 100000 条元数据，实时窗口最多 200 条。操作日志和运行日志在内存中，重启前按需下载。

先按设备和类型核对实际原生告警，再为缺项勾选本地检测。`CAMERA_HUB_MODELS_PATH` 默认 `./models`，只读挂入视觉服务。YAMNet 构建时下载并校验，运行时和视觉服务分别通过本地套接字传输采样。人脸和婴儿面部遮挡需自行准备文件，详见[模型与检测限制](ALGORITHM.md)。提醒需人工确认。

## Home Assistant

复制 `custom_components/camera_hub/` 到 HA 配置目录下的同名位置，重启 HA。进入平台「设置 → Home Assistant 接入」，限定 HA 实际来源和设备 ID。将令牌直接填入集成配置。录像查看、录像控制及本地分析控制分别授权。重启平台后按需恢复录像和自动化。

按[集成指南](../custom_components/camera_hub/README.md)添加 JavaScript 模块资源 `/camera_hub/camera-hub-card.js`。单路用 `device_id`，以下为双路示例。

```yaml
type: custom:camera-hub-card
layout: 2
device_ids: ["<设备 ID 一>", "<设备 ID 二>"]
features: [live, ptz, talk, record, algo, alarm]
```

卡片空闲时使用静态图，支持 1、2、4、8 格。「多路同看」下逐路点选，控制区跟随当前画面。卡片媒体通道要求 HA 管理员。录像事件只传元数据，选中平台录像后单独协商回放，无需让 go2rtc 读取 NAS 录像。设备端存储卡回放请在平台检查 ONVIF Replay 支持。
