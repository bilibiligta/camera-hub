# camera-hub 的 Docker 部署

此方案面向 Linux 上的 Docker Engine 与 Compose v2，使用宿主机网络，支持 amd64 和 arm64。以下命令除非另有说明，均在 `deploy/docker/` 执行。Home Assistant 加载项的安装步骤见 [加载项文档](../../camera_hub/DOCS.md)。

飞牛用户可在准备目录后使用[哭声识别和核显自检脚本](../../docs/NAS-HA.md)。

## 1. 组件与前提

- `camera-hub-core:local` 从仓库的 `core/` 编译，使用 Go 1.26.6，内含 `web/` 和 FFmpeg。核心负责 Web UI、REST API、设备管理、录像、算法和可选的 GB28181 平台服务。
- `camera-hub-go2rtc:local` 使用仓库中的 `camera_hub/bin/go2rtc-amd64` 或 `go2rtc-arm64`，内含 FFmpeg。该版本与加载项共用，保留项目依赖的媒体和设备控制能力。
- 首次构建需要访问基础镜像仓库、Go 模块源和 Alpine 软件源。两个运行容器都使用 UID/GID `10001:10001`。相对挂载路径以 Compose 文件所在目录为准。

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

按需编辑 `.env`。如果更改了挂载路径，请在实际路径准备目录和 `go2rtc.yaml`。第一次启动时，核心仅在缺少 `config/config.yaml` 时复制 [默认模板](default.yaml)，保留其中的环境变量引用。需要自定义配置时可编辑宿主机上的副本。

```sh
docker compose config --quiet
docker compose up -d --build
docker compose ps
```

通过宿主机的内网地址和默认端口 `8080` 打开 Web UI，设置管理员账号和至少 12 位的密码。对讲需要 HTTPS 或 localhost 以及浏览器麦克风授权。使用 HTTPS 反向代理时仍需允许浏览器到宿主机的 WebRTC 媒体连接。

从仓库根目录执行等效命令时，显式指定环境文件可避免误读工作目录下的其他配置。

```sh
docker compose --env-file deploy/docker/.env -f deploy/docker/docker-compose.yml up -d --build
```

## 3. 网络与端口

两项服务均使用 `network_mode: host`。先检查端口占用，尤其是宿主机已有其他 go2rtc 实例时。宿主机防火墙应只放行需要的来源。

| 默认端口 | 服务 | 允许的来源 |
|---|---|---|
| 8080/TCP | Web UI 和 REST API | 受信管理网或反向代理 |
| 1984/TCP、8554/TCP | go2rtc API 和 RTSP | 仅宿主机回环 |
| 8555/TCP、UDP | WebRTC 媒体 | 使用预览的客户端 |
| 5060/UDP、TCP | GB28181 注册和信令 | 启用后，仅摄像头网段 |
| 30000–30050 | GB28181 RTP 端口池 | 启用后，按所选 UDP 或 TCP 传输放行 |
| 19850/TCP | GB28181 本地媒体源 | 启用后，仅宿主机回环 |

go2rtc 先加载可写的 `config/go2rtc.yaml`，再加载镜像内的 [共用网络配置](../../camera_hub/relay-local.yaml)。后者将 API 和 RTSP 限定到 `127.0.0.1`，WebRTC 监听 `:8555`，默认不使用公网 STUN。保留 go2rtc 默认 API 路径和回环访问方式，避免自定义认证或路径导致健康检查失败。请勿把管理端口映射到公网。

`CAMERA_HUB_HTTP_ADDR` 可改为具体内网地址和端口。修改后重建容器即可，宿主机网络不需要额外设置端口映射。自定义 `config.yaml` 时，确认 `server.listen` 和 `go2rtc.api_url` 保留了相应的环境变量引用或将值同步更新。

## 4. 持久化和权限

| 宿主机选项 | 默认宿主路径 | 容器路径和用途 |
|---|---|---|
| `CONFIG_PATH` | `./config` | 核心可写挂载至 `/app/config`，go2rtc 仅挂载其中的 `go2rtc.yaml` 至 `/config/go2rtc.yaml` |
| `RECORD_PATH` | `./record` | 两个容器保留原有 `/record` 临时目录 |
| `RECORDING_PATH` | `./recordings` | 核心录像目录 `/data/recordings`，支持宿主机已挂载的 NAS |

核心启动参数将 `auth_users.json`、`devices.json`、`settings.json` 和 `embed_tokens.json` 固定在配置目录。录像计划文件 `settings.json.recording.json` 与设置文件同目录。上述文件按需创建。配置目录需要允许容器用户创建、替换文件。保留原有 `go2rtc.yaml` 时也需允许该用户读写，建议文件权限为 `0600`、目录权限为 `0700`。不要对整块 NAS 递归修改属主。

本地设备文件、媒体配置、`.env` 和备份可能包含敏感信息。限制读取权限，避免提交、公开或在排查时复制完整内容。仓库根目录 `.dockerignore` 仅允许构建所需的源码、前端资源、预编译媒体程序和部署模板进入构建上下文。

## 5. 验证

```sh
docker compose ps
docker compose exec camera-hub id
docker compose exec go2rtc id
docker compose exec camera-hub sh -ec 'test -w /app/config && test -w /data/recordings && command -v ffmpeg'
docker compose exec go2rtc sh -ec 'test -f /config/go2rtc.yaml && test -w /config/go2rtc.yaml && command -v ffmpeg'
curl -fsS -o /dev/null http://127.0.0.1:1984/api/streams
curl -fsS -o /dev/null http://127.0.0.1:8080/
```

更改监听地址后按实际地址检查。两个进程应使用 UID 10001。Compose 等待 go2rtc 健康检查成功后再启动核心。上述命令验证服务响应和权限，设备接入后还需检查实际画面、浏览器静音开关、手动录像及回放。完成首次设置后再次启动容器，确认仍能用已设账号登录且设备列表保留。

## 6. 升级、回滚与备份

1. 在旧版本仍运行时确认账号、设备、设置和录像实际写入位置。若旧容器把数据写在未挂载的目录，先用 `docker compose cp` 将相应文件复制到受保护的本地备份目录，再替换容器。
2. 停止录制并执行 `docker compose stop`，备份原镜像版本信息、编排文件、`.env`、配置和需要保留的录像。NAS 数据单独备份。
3. 保留原有 `.env`、配置和挂载路径。原先只读的 `config/` 需要改成 UID 10001 可写。检查已有 `config.yaml`，将旧账号、设备、设置和令牌文件放到第 4 节约定位置，避免首启时重新创建管理员。不要用模板覆盖已有文件。
4. 用新版本执行第 2、5 节的构建和验证命令。回滚时先停止服务，恢复匹配版本的镜像或源码、配置和状态备份，再重新启动。
5. `docker compose down` 会删除容器，宿主机挂载的数据仍保留。文件式绑定挂载的 `go2rtc.yaml` 如被编辑器替换，请用 `docker compose up -d --force-recreate` 重新挂载。

## 7. 可选功能

### GB28181 平台服务

在 `.env` 设置 `CAMERA_HUB_GB28181_ENABLED=true`，填写独立的 `CAMERA_HUB_GB28181_PASSWORD` 并保留严格认证。不要复用设备管理密码。平台编号须为 20 位，设备端应填写同一编号、域、注册密钥以及宿主机可达的 IPv4 地址和 SIP 端口。多网卡环境可将 `CAMERA_HUB_GB28181_SIP_LISTEN` 设为摄像头网段对应的本机 IPv4 和端口。

`CAMERA_HUB_GB28181_MEDIA_TRANSPORT` 支持 `udp`、`tcp-passive` 和 `tcp-active`，默认 `udp`。自动点流默认关闭，需要时设置 `CAMERA_HUB_GB28181_AUTO_PLAY_ON_REGISTER=true`。环境变量优先于 `config.yaml` 中的对应字段。要沿用文件设置，请移除相应的环境变量行。

执行 `docker compose up -d` 应用环境变量，在管理界面确认国标服务运行、设备注册和目录上线，再选择通道预览。密钥为空、端口冲突或配置无效时国标服务会拒绝启动，其他协议仍可独立工作。

### MQTT 与小米

默认关闭 MQTT。使用默认配置模板时，将 `CAMERA_HUB_MQTT_ENABLED` 设为 `true` 并填写内网代理主机、端口和相应凭据。当前核心使用固定的 `camera_hub/` 主题前缀，仅向代理发布事件、提醒和安全停用状态，不订阅控制命令。保留旧的 `CAMERA_HUB_TOPIC_PREFIX` 和小米相关变量以兼容原有部署。小米登录由管理界面发起，模板里的账号和密码可留空。

## 8. 故障排查

| 现象 | 检查项 |
|---|---|
| 构建缺少文件 | 使用完整仓库，确认两个架构对应的 go2rtc 文件和共用网络配置存在，构建上下文为仓库根目录 |
| 提示绑定源文件不存在 | 在实际 `CONFIG_PATH` 中创建普通文件 `go2rtc.yaml`，内容可为 `streams: {}` |
| go2rtc 不健康 | 检查 1984、8554、8555 的占用和用户配置中的 API 认证、路径，按第 5 节检查回环服务 |
| 管理员无法保存或重启后丢失 | 核对配置目录的挂载路径、UID、可写权限和旧文件位置 |
| 有页面但无法播放 | 核对浏览器到宿主机 8555 的连通性、设备在线状态和媒体编码 |
| 国标无法注册 | 核对 SIP 监听地址和端口、认证密钥、平台编号和域，确认设备能到达宿主机 |
| 录像未写入 NAS | 确认宿主机挂载来源和 UID 10001 权限，检查 Web 设置中的容器内录像路径 |

## 9. 录像到 NAS

先将 NAS 的 NFS 或 SMB 共享挂载至宿主机，再将其绝对路径填入 `RECORDING_PATH`。旧版宿主机挂载脚本的 `NAS_*` 变量仍保留，Compose 本身只使用已挂载的路径。SMB 凭据应由宿主机受限的凭据文件管理。

以下示例假定挂载点为 `/mnt/nas/cameras`。先确认文件系统来源和类型确为目标共享。若共享未挂载，直接启动容器可能把录像写入宿主机本地磁盘。

```sh
findmnt --mountpoint /mnt/nas/cameras
# 确认挂载后，在 .env 设置 RECORDING_PATH=/mnt/nas/cameras
docker compose up -d --force-recreate camera-hub
docker compose exec camera-hub sh -ec 'test -w /data/recordings'
```

NAS 端应允许 UID/GID 10001 写入。保留容器内录像路径 `/data/recordings`。实际录制一段并在共享上核对文件和回放结果。NFS 硬挂载在网络故障时可能持续重试并阻塞写入，恢复后检查录像分片和剩余容量。请勿将 NAS 账户或密码填入镜像构建参数。
