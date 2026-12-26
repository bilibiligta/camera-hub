# Camera Hub 的 Docker 部署

面向 Linux Docker Engine 和 Compose v2。核心构建目标为 amd64 和 arm64，部署前需核对目标架构的镜像与依赖。以下命令在 `deploy/docker/` 执行。另见 [HAOS 加载项](../../camera_hub/DOCS.md) 和[飞牛部署与自检](../../docs/NAS-HA.md)。

## 1. 选择服务

[基础编排](docker-compose.yml) 的 `camera-hub` 从仓库 `core/` 和 `web/` 构建，包含 Go 核心、FFmpeg 和 eSpeak NG。`go2rtc` 使用仓库中对应架构的程序，仅供小米接入。核心没有等待中继健康的启动依赖。首次构建需准备基础镜像、Go 模块和软件包，YAMNet 镜像还会下载并校验模型。

| [fnos.sh](fnos.sh) 模式 | 在 `docker-compose.yml` 之后叠加的文件 | 服务与用途 |
|---|---|---|
| `native` | [compose.native.yml](compose.native.yml) | 只启核心。将中继置于未启用的 `xiaomi` 配置组，并设置 `CAMERA_HUB_GO2RTC_ENABLED=false`。适合 RTSP、ONVIF、GB28181、XM |
| `base` | 无 | 核心和小米中继，支持基础移动、普通声音检测 |
| `ai` | [compose.ai.yml](compose.ai.yml) | 基础服务加 `camera-ai`，使用 CPU 运行 YAMNet。脚本省略模式时默认选此项 |
| `vision` | [compose.vision.yml](compose.vision.yml) | 基础服务加 `camera-vision`，提供 HOG 人形、可选人脸匹配和婴儿面部遮挡 |
| `full` | `compose.ai.yml`、`compose.vision.yml` | 基础服务加上述两个分析服务。没有自动启用核显或所有检测项 |
| `intel` | `compose.ai.yml`、[compose.intel.yml](compose.intel.yml) | 在 `ai` 上增加 Intel VAAPI 视频编码，需可用渲染设备、驱动和组权限 |

`vision` 和 `full` 本身仍启动小米中继。不用小米且要视觉分析时，可手动叠加 `compose.native.yml` 与 `compose.vision.yml`。如还需 YAMNet，再加 `compose.ai.yml`。不要同时启用 `xiaomi` 配置组。从旧部署切换时先用原编排停止不再使用的服务，核对运行中的容器。

两种分析服务运行时均关闭容器网络，通过共享 Unix 套接字与核心通信。视觉模型目录由 `CAMERA_HUB_MODELS_PATH` 指定，默认 `./models`，只读挂到 `/models`。准备好目录并授予 UID 10001 读取权限。人形使用 OpenCV 内置检测器，人脸和面部遮挡需另配模型。`camera-ai` 使用 `/model.tflite`，不会读取 HAOS 的啼哭 ONNX。详见[模型文件与输入输出](../../docs/ALGORITHM.md)。

## 2. 首次启动

以下步骤适用于新安装。已有用户先看第 6 节，以免误改现有配置。请先将管理端口限制在受信网络内，首次打开时将由访问者创建管理员。

```sh
# 从仓库根目录进入
cd deploy/docker
umask 077
cp -n .env.example .env
mkdir -p config record recordings
if [ ! -e config/go2rtc.yaml ]; then
  printf 'streams: {}\n' > config/go2rtc.yaml
fi
sudo chown 10001:10001 config config/go2rtc.yaml record recordings
```
核心和中继使用 UID/GID `10001:10001`。按需编辑 `.env`，相对挂载路径按基础编排文件所在目录解析。若更改路径，请在实际位置准备目录。只有启用小米中继时才需要普通文件 `go2rtc.yaml`。核心仅在缺少 `config/config.yaml` 时复制[默认模板](default.yaml)，请保留已有环境变量引用。

仅需原生设备时执行以下命令。后续检查、升级、停止与回滚沿用同一组 `-f` 参数。

```sh
docker compose -f docker-compose.yml -f compose.native.yml config --quiet
docker compose -f docker-compose.yml -f compose.native.yml up -d --build
docker compose -f docker-compose.yml -f compose.native.yml ps
```

需要小米时，基础模式可直接运行以下命令。
按需编辑 `.env`。如果更改了挂载路径，请在实际路径准备目录和 `go2rtc.yaml`。第一次启动时，核心仅在缺少 `config/config.yaml` 时复制 [默认模板](default.yaml)，保留其中的环境变量引用。需要自定义配置时可编辑宿主机上的副本。

```sh
docker compose config --quiet
docker compose up -d --build
docker compose ps
```
通过宿主机内网管理端口打开 Web 界面，默认 `8080`。立即创建管理员，用户名至少 3 位，密码至少 12 位。对讲需可信 HTTPS 或浏览器本机的安全环境，并授权麦克风。反向代理保留鉴权头并支持长连接。
通过宿主机的内网地址和默认端口 `8080` 打开 Web UI，设置管理员账号和至少 12 位的密码。对讲需要 HTTPS 或 localhost 以及浏览器麦克风授权。使用 HTTPS 反向代理时仍需允许浏览器到宿主机的 WebRTC 媒体连接。

从仓库根目录执行等效命令时，显式指定环境文件可避免误读工作目录下的其他配置。

```sh
docker compose --env-file deploy/docker/.env -f deploy/docker/docker-compose.yml up -d --build
```

## 3. 网络与端口

核心和小米中继使用宿主机网络。只放行需要的受信来源。原生预览和嵌入回放使用 Pion 的 ICE 动态 UDP 端口，需浏览器与宿主机网络互通。只代理网页或开放中继端口无法保证媒体可达。

| 默认端口 | 服务 | 允许的来源 |
|---|---|---|
| 8080/TCP | Web UI 和 REST API | 受信管理网或反向代理 |
| 1984/TCP、8554/TCP | 小米中继 API 和 RTSP | 仅宿主机回环 |
| 8555/TCP、UDP | 小米 WebRTC 实时预览 | 使用小米预览的客户端 |
| 5060/UDP、TCP | GB28181 注册和信令 | 启用后，仅摄像头网段 |
| 30000–30050 | GB28181 RTP 端口池 | 启用后，按所选 UDP 或 TCP 传输放行 |
| 19850/TCP | GB28181 本地媒体源 | 启用后，仅宿主机回环 |

启用小米时，go2rtc 先加载可写的 `config/go2rtc.yaml`，再加载镜像内的[共用网络配置](../../camera_hub/relay-local.yaml)。API 和 RTSP 限制在回环，默认不使用公网 STUN。保留默认 API 路径与回环访问方式。若端口已被其他实例占用，先解决冲突再启用小米。不要公开管理接口。

`CAMERA_HUB_HTTP_ADDR` 可改为具体内网地址和端口。修改后重建容器即可，宿主机网络不需要额外设置端口映射。自定义 `config.yaml` 时，确认 `server.listen` 和 `go2rtc.api_url` 保留了相应的环境变量引用或将值同步更新。

## 4. 持久化和权限

| 宿主机选项 | 默认宿主路径 | 容器路径和用途 |
|---|---|---|
| `CONFIG_PATH` | `./config` | 核心可写挂载至 `/app/config`，go2rtc 仅挂载其中的 `go2rtc.yaml` 至 `/config/go2rtc.yaml` |
| `RECORD_PATH` | `./record` | 仅核心挂载的旧临时目录 `/record` |
| `RECORDING_PATH` | `./recordings` | 仅核心挂载到 `/data/recordings`，可用已挂载的 NAS。go2rtc 无需访问录像目录 |
| `BROADCAST_PATH` | Compose 命名卷 `broadcast-media` | 只挂载到核心的 `/data/broadcast-media`，存储广播音频、媒体索引和任务。也可填已准备好的宿主目录绝对路径 |

核心配置目录按需保存 `auth_users.json`、`devices.json`、`settings.json`、`settings.json.recording.json`、`embed_tokens.json`、`gb-server.json` 和 `events.db`。后者保留最新 100000 条事件元数据，内存列表最多 200 条。运行日志和操作日志仅在内存，重启前按需下载。目录须允许服务用户创建和替换文件，建议文件权限 `0600`、目录权限 `0700`。避免递归修改整个 NAS。

**升级旧版前先保留广播数据。** 旧版默认位置为容器内 `/data/broadcast-media`，更改过录像路径时检查旧录像根目录的同级 `broadcast-media/`。重建前停止旧服务，先确认旧容器仍在。已有独立挂载的部署可沿用原目录。旧数据仅在容器内的部署可执行以下命令，目标必须是新建的空目录。

```sh
mkdir -m 700 broadcast-media &&
docker compose cp camera-hub:/data/broadcast-media/. ./broadcast-media/ &&
sudo chown -R 10001:10001 ./broadcast-media
```

核对备份中已有的音频、`index.json` 和 `tasks.json`，将 `.env` 中的 `BROADCAST_PATH` 设为该目录的绝对路径后再重建。不要把旧目录直接覆盖到已有媒体库。无旧数据时留空即可使用命名卷。新版本切换录像路径不再移动广播库。保留 Compose 项目名，避免执行会同时删除卷的 `down -v`。备份时单独保存广播卷。

本地设备文件、媒体配置、`.env` 和备份可能包含敏感信息。限制读取权限，避免提交、公开或在排查时复制完整内容。仓库根目录 `.dockerignore` 仅允许构建所需的源码、前端资源、预编译媒体程序和部署模板进入构建上下文。

## 5. 验证

原生模式可用 `sh fnos.sh verify native` 检查核心目录权限。基础模式可用以下命令，使用其他模式时带上对应的编排文件。中继相关检查仅适用于启用小米的部署。

```sh
docker compose ps
docker compose exec camera-hub id
docker compose exec camera-hub sh -ec 'test -w /app/config && test -w /data/recordings && test -w /data/broadcast-media && command -v ffmpeg'
docker compose exec go2rtc sh -ec 'test -f /config/go2rtc.yaml && test -w /config/go2rtc.yaml && command -v ffmpeg'
```

打开管理页，确认首次设置后重启仍可登录、设备列表保留。逐项检查静态图、预览收帧、监听、实际语音回传、录像与告警。使用 `native` 时确认旧中继没有继续运行。服务健康检查不能替代设备验收。

## 6. 升级、回滚与备份

1. 在旧版本仍运行时确认账号、设备、设置和录像实际写入位置。若旧容器把数据写在未挂载的目录，先用 `docker compose cp` 将相应文件复制到受保护的本地备份目录，再替换容器。
2. 停录并用原编排执行 `docker compose stop`，备份原镜像版本信息、编排文件、`.env`、配置目录、广播目录和要保留的录像。NAS、模型和人脸登记目录单独备份。
3. 保留原有 `.env`、配置和挂载路径。原先只读的 `config/` 需要改成 UID 10001 可写。检查已有 `config.yaml`，将旧账号、设备、设置和令牌文件放到第 4 节约定位置，避免首启时重新创建管理员。不要用模板覆盖已有文件。
4. 用新版本执行第 2、5 节的构建和验证命令。回滚时先停止服务，恢复匹配版本的镜像或源码、配置和状态备份，再重新启动。
5. `docker compose down` 会删除容器，宿主机挂载的数据仍保留。文件式绑定挂载的 `go2rtc.yaml` 如被编辑器替换，请用 `docker compose up -d --force-recreate` 重新挂载。

## 7. 可选功能

### GB28181 平台服务

在 `.env` 设置 `CAMERA_HUB_GB28181_ENABLED=true`，填写独立的 `CAMERA_HUB_GB28181_PASSWORD` 并保留严格认证。不要复用设备管理密码。平台编号须为 20 位，设备端应填写同一编号、域、注册密钥以及宿主机可达的 IPv4 地址和 SIP 端口。多网卡环境可将 `CAMERA_HUB_GB28181_SIP_LISTEN` 设为摄像头网段对应的本机 IPv4 和端口。

`CAMERA_HUB_GB28181_MEDIA_TRANSPORT` 支持 `udp`、`tcp-passive` 和 `tcp-active`，默认 `udp`。自动点流默认关闭，需要时设置 `CAMERA_HUB_GB28181_AUTO_PLAY_ON_REGISTER=true`。环境变量优先于 `config.yaml` 中的对应字段。要沿用文件设置，请移除相应的环境变量行。

使用原编排执行 `docker compose up -d` 应用环境变量。已在网页保存的 `gb-server.json` 优先，必要时先在网页恢复部署配置并重启。核对国标服务运行、设备注册和目录上线，再选择通道预览。密钥为空、端口冲突或配置无效时应先查国标服务启动状态。

### 录像策略

Docker 默认关闭录音。要录制声音，在持久化 `config.yaml` 将 `record.audio` 设为 `true`，重启核心后在设备策略勾选「录制声音」。源必须有有效音轨。手动录像需启用设备策略与「允许录像」，自动录像还需「自动化联动」。重启后按需重新开启。

持续录像可设 1–60 分钟分段，定时录像可选每周多天、每天多个时段。保存「事件录像」或「定时及事件」后默认预录与延录各 150 秒。预录持续写缓存，旧策略需显式保存新窗口。婴儿提醒和国标通用告警另需勾选保存录像。详见[联动规则](../../docs/ALGORITHM.md)。

### MQTT 与小米

默认关闭 MQTT。使用默认配置模板时，将 `CAMERA_HUB_MQTT_ENABLED` 设为 `true` 并填写内网代理主机、端口和相应凭据。当前核心使用固定的 `camera_hub/` 主题前缀，仅向代理发布事件、提醒和安全停用状态，不订阅控制命令。保留旧的 `CAMERA_HUB_TOPIC_PREFIX` 和小米相关变量以兼容原有部署。小米登录由管理界面发起，模板里的账号和密码可留空。

## 8. 故障排查

| 现象 | 检查项 |
|---|---|
| 构建缺少文件 | 使用完整仓库，以仓库根目录为构建上下文。构建中继时确认对应架构的程序与共用网络配置存在 |
| 提示绑定源文件不存在 | 启用中继时在实际 `CONFIG_PATH` 中准备普通文件 `go2rtc.yaml`，首次内容可为 `streams: {}` |
| 小米中继不健康 | 检查 1984、8554、8555 的占用、API 认证和路径。其他四类设备独立排查 |
| 管理员无法保存或重启后丢失 | 核对配置目录的挂载路径、UID、可写权限和旧文件位置 |
| 有页面但无法播放 | 核对设备出流、编码、ICE 路由与转码额度。小米另查 8555 |
| 国标无法注册 | 核对 SIP 监听地址和端口、认证密钥、平台编号和域，确认设备能到达宿主机 |
| 录像未写入 NAS | 确认宿主机挂载来源和 UID 10001 权限，检查 Web 设置中的容器内录像路径 |

## 9. 录像到 NAS

先将 NAS 的 NFS 或 SMB 共享挂载至宿主机，再将其绝对路径填入 `RECORDING_PATH`。旧版宿主机挂载脚本的 `NAS_*` 变量仍保留，Compose 本身只使用已挂载的路径。SMB 凭据应由宿主机受限的凭据文件管理。

用 `<NAS 挂载目录>` 的实际路径替换占位符。先确认文件系统来源和类型，避免共享断开后误写宿主机本地磁盘。以下为基础模式命令。

```sh
findmnt --mountpoint "<NAS 挂载目录>"
# 确认挂载后，在 .env 将 RECORDING_PATH 设为该挂载目录下的录像专用路径
docker compose up -d --force-recreate camera-hub
docker compose exec camera-hub sh -ec 'test -w /data/recordings'
```

NAS 端允许 UID/GID 10001 写入。Web 设置保存的路径优先，应使用容器内路径 `/data/recordings`。更改挂载不会迁移旧文件。录制一段并在共享端核对文件和回放。NFS 硬挂载在网络故障时可能持续重试并阻塞写入，恢复后检查分片和剩余容量。不要将 NAS 凭据填入镜像构建参数。
