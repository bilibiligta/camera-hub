# camera-hub 加载项说明（Home Assistant OS）

在 Home Assistant OS / Supervisor 环境中以**加载项（Add-on）**方式运行 camera-hub 核心与 go2rtc。
所有账号、密码、令牌仅由用户在加载项配置中填写，仓库与镜像内不含任何真实值；不修改用户现有 HA 配置，不触碰 Supervisor。

---

## 1. 安装

1. 在 Home Assistant 中进入 **Settings（设置） → Devices & services（设备与服务） → Add-ons（加载项）**。
2. 点击 **Add repository（添加仓库）**，填入本项目的仓库地址（`https://github.com/bilibiligta/camera-hub`）。
3. 在列表中找到 **Camera Hub**，点击进入并安装。
4. 在 **Configuration（配置）** 标签页填写配置项（见第 2 节），留空的凭据对应功能禁用。
5. 启动加载项，在 **Log（日志）** 标签页确认出现 `Starting camera-hub core ...`。

> 加载项使用宿主机网络（`host_network: true`），因此 GB28181/ONVIF 的设备发现与 UDP 端口可直接与摄像头网段通信。

---

## 2. 配置项说明

| 配置项 | 类型 | 默认值 | 说明 |
|--------|------|--------|------|
| `mqtt_host` | str | 空 | Home Assistant MQTT broker 地址（如 `core-mosquitto`），留空则禁用 MQTT 接入 |
| `mqtt_port` | int | 1883 | MQTT 端口 |
| `mqtt_user` | str | 空 | MQTT 用户名，本地填入 |
| `mqtt_password` | str | 空 | MQTT 密码，本地填入 |
| `topic_prefix` | str | `camera_hub/` | MQTT 主题前缀 |
| `xiaomi_account` | str | 空 | 小米账号，本地填入；代码仅实现协议流程，不硬编码凭据 |
| `xiaomi_password` | str | 空 | 小米密码，本地填入 |
| `http_port` | int | 8020 | REST API `/api/v1` 与 Web UI 监听端口（可自定义；改后需同步调整 config.yaml 的 ports 声明） |
| `go2rtc_enabled` | bool | true | 是否随加载项启动 go2rtc 流媒体分发 |
| `record_path` | str | `/data/record` | go2rtc 本地临时/快照目录（位于加载项 `/data` 内，不经过 NAS） |
| `recording_path` | str | `/data/recordings` | **核心录像根路径**；默认写加载项 `/data`，用 NAS 时改为 `/share` 下的 NAS 挂载子目录（见第 9 节） |
| `log_level` | enum | info | 日志级别：trace/debug/info/warning/error |
| `gb28181_enabled` | bool | false | 是否启用 GB28181 国标服务器（SIP UAS），开启后国标设备可直接注册进本程序 |
| `gb28181_server_id` | str | `34020000002000000001` | 20 位 SIP 服务器编号（设备端填写的"平台编号"） |
| `gb28181_realm` | str | `3402000000` | SIP 摘要认证域 |
| `gb28181_password` | str | 空 | 设备注册认证密码；启用国标时必填，仅存环境变量、不落盘 |
| `gb28181_media_transport` | enum | udp | 媒体传输：udp / tcp-passive / tcp-active |
| `gb28181_port_range` | str | `30000-30050` | RTP 媒体端口池范围 |
| `gb28181_strict_auth` | bool | true | 严格认证；无密码时拒绝注册（fail-closed） |

> **小米云台与对讲**：内置 go2rtc 为带小米 PTZ 补丁的 fork（PR #2531），支持小米云台方向控制与 cs2 双向对讲。云台仍遵循"人工按压才动"原则，算法事件不会驱动。小米账号登录需在 go2rtc WebUI（`http://<HA主机>:1984`）完成一次（可能需短信/邮件验证码），之后设备即可用 `xiaomi://` 源接入；账号凭据仅存 go2rtc 本地，不经过本平台。

> **GB28181 国标服务器**：启用后本程序作为国标平台（SIP UAS）。在国标摄像头/录像机的"平台接入"页填写：SIP 服务器地址（HA 主机 IP）、端口 5060、服务器编号 `gb28181_server_id`、认证域 `gb28181_realm`、密码 `gb28181_password`，设备即可注册。注册成功的设备出现在"设备"页。国标设备仅用于视频点流，告警只提醒、不驱动执行器。启用前请确认 5060/30000-30050 端口未被占用。

---

## 3. 端口与访问

| 端口 | 服务 | 用途 |
|------|------|------|
| 8020 | camera-hub | REST API `/api/v1` + Web UI（默认，可在配置页修改） |
| 1984 | go2rtc | HTTP API / WebRTC 信令 |
| 8554 | go2rtc | RTSP 流输出 |
| 5060/tcp+udp | GB28181 | SIP 注册端口（仅 `gb28181_enabled=true` 时监听） |
| 30000-30050/udp | GB28181 | RTP 媒体端口池（按 `gb28181_port_range` 配置） |

- 以上端口使用宿主机网络直接监听。
- **不要**在路由器上把这些端口映射到公网；仅在内网或 VPN 内访问管理界面。
- 摄像头应位于独立 IoT 网段，与主网分离（见第 6 节）。

---

## 4. 权限与硬件访问

- 启动脚本以**非 root 用户 `abc`（UID 1000）**运行核心与 go2rtc，遵循最小权限原则。
- 加载项不申请 Home Assistant API / Supervisor API 权限。
- 配置与默认录像写入加载项自身的 `/data` 目录，不改动 HA 的 `/config`；启用 NAS 时通过 `map: - share` 访问由 Samba/NFS 加载项挂载到 `/share` 的目录。
- **GPU 硬件加速（可选）**：若算法适配器需要 GPU 解码/推理，在加载项页面的 **Hardware acceleration（硬件加速）** 中按需开启，使 `/dev/dri` 设备节点可见；默认关闭，是否使用取决于算法实现。

---

## 5. 构建与二进制准备

`build.yaml` 以 `ghcr.nju.edu.cn/home-assistant/base:3.24`（南京大学 ghcr 加速源）为基础镜像。预编译二进制随仓库分发在 `bin/`：

```
bin/camera-hub-amd64      # GOARCH=amd64 交叉编译 core/cmd
bin/camera-hub-arm64      # GOARCH=arm64 交叉编译 core/cmd
bin/go2rtc-amd64
bin/go2rtc-arm64
```

Go 核心交叉编译示例（在项目根目录执行，产物不含任何凭据）：

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64   go build -trimpath -o camera_hub/bin/camera-hub-amd64   ./core/cmd/camera-hub
CGO_ENABLED=0 GOOS=linux GOARCH=arm64   go build -trimpath -o camera_hub/bin/camera-hub-arm64 ./core/cmd/camera-hub
```

> 若 `core/cmd/` 主包名不同，替换上述路径。镜像 Dockerfile 需将 `bin/` 拷贝到 `/opt/camera-hub/bin/` 并赋予可执行权限；本加载项通过 Supervisor 按 `build.yaml` 构建。

---

## 6. 网络隔离与安全建议

- **摄像头网段独立**：摄像头划入独立 IoT VLAN/网段，与办公/个人主网分离；仅放行核心与 go2rtc 所需端口，默认禁止 IoT 网段主动访问主网。
- **管理端口不上公网**：8020/1984/8554 仅内网监听，远程访问优先 VPN 或受管隧道。
- **凭据本地化**：所有账号密码只在加载项配置中填写，不写进镜像层、不提交版本库、不上传云端。
- **最小权限**：如无必要不要开启硬件加速或额外设备映射。

---

## 7. 验证方法

1. 加载项日志出现 `Starting camera-hub core ...`，无 `Missing binary` / `Unsupported architecture` 错误。
2. 在 HA 主机上验证核心 API：`curl -fsS http://127.0.0.1:8020/api/v1/`（按核心实际端点）。
3. 验证 go2rtc：`curl -fsS http://127.0.0.1:1984/api/version`。
4. 非 root 验证：进入加载项容器执行 `id`，期望 `uid=1000(abc)`。
5. YAML 语法校验：`config.yaml` / `build.yaml` 可被 YAML 解析器解析。
6. NAS 录像验证：`recording_path` 指向的目录下出现以设备 ID 命名的子目录且可写（见第 9 节）。

---

## 8. 升级、回滚与备份

**铁律：任何升级、配置变更或迁移前，先确认存在“当天”的完整备份，否则不操作。**

- 升级前通过 Home Assistant 的 **快照（Snapshot）** 备份系统，或单独备份加载项 `/data` 目录（配置与录像）。
- 先在备用环境做一次恢复演练，确认 `/data` 中配置与录像可读，再执行真实升级。
- 回滚时停止加载项，恢复对应快照/备份后重新启动，并跑第 7 节验证。

---

## 9. 录像到 NAS（HAOS 下的限制与做法）

### 9.1 HAOS 的限制

- Go 核心零第三方依赖，**不实现 SMB/NFS 客户端**；它只写一个可配置的本地路径 `CAMERA_HUB_RECORD_PATH`。
- **HAOS 加载项自身不能直接 `mount` NFS/SMB**：没有 mount 权限、不能改 `/etc/fstab`，也不能挂载任意宿主路径到容器。因此**不能**照搬 Docker 方案里的 fstab 做法。
- 加载项的 `map:` 只能映射 Supervisor 预定义的共享目录（`config`/`ssl`/`share`/`media`/`addons`/`backup`），不能映射任意宿主目录。

### 9.2 可行路径（推荐）

借助 HA 生态里的网络存储加载项，把 NAS 挂到共享目录，再由本加载项访问：

1. 安装并配置一个 **Samba Share / NFS 类加载项**（如社区 Samba Share 或 NFS 加载项），把 NAS 录像共享挂载到 `/share/recordings`，并确保对核心用户可写。
2. 本加载项 `config.yaml` 已内置 `map: - share`，无需改动，即可访问 `/share`。
3. 在本加载项配置页把 `recording_path` 设为 **`/share/recordings`**。
4. 重启本加载项；`run.sh` 会把该路径作为 `CAMERA_HUB_RECORD_PATH` 传给核心。

> 若 HA 实际运行在通用 Linux 的 **HA Container**（非 HAOS），可改用 Docker 方案的宿主 `/etc/fstab` 挂载，再把目录放入 `/share` 或 `/media` 供本加载项 `map` 访问。

### 9.3 权限

- HAOS 下核心以非 root 用户 `abc`（**UID/GID 1000**）运行，写 `/share/recordings` 时身份是 `1000`。
- **Samba**：在 Samba 加载项里为录像共享配置可写的凭据（占位、本地填入），把挂载用户映射到对 NAS 目录有写权限的账号。
- **NFS**：确保 NAS 导出目录对 UID/GID `1000` 可写（属主设为 `1000:1000`，或用 `all_squash,anonuid=1000,anongid=1000`）。
- `run.sh` 会对 `recording_path` 尝试 `chown`，对 `/share` 挂载点可能被拒绝而忽略；**请在 NAS 端保证权限**，不要依赖容器内的 chown。

### 9.4 验证方法

1. 在 Samba/NFS 加载项侧确认 `/share/recordings` 已挂载且可写（在该加载项内 `touch /share/recordings/.write_test`）。
2. 本加载项日志出现 `Starting camera-hub core ...` 且无 `Missing binary` / 权限报错。
3. 在 `/share/recordings` 下看到以设备 ID 命名的子目录，说明录像已写入 NAS。
4. 可在终端加载项中确认核心收到的路径（按核心实现，如查看进程环境变量 `CAMERA_HUB_RECORD_PATH` 应为 `/share/recordings`）。

### 9.5 注意事项

- **网络断开**：Samba/NFS 共享断开时录像写入可能失败或阻塞；核心应仅记录日志、不影响主服务与流分发。链路恢复后新录像自动续写，中断期间是否补录取决于核心与 go2rtc 的缓冲策略。
- **容量与保留天数**：每台摄像头独立的保留天数/容量上限由核心配置管理；请确保 NAS 共享空间充足。
- **备份**：NAS 上的录像**不在 HA 快照范围内**，应由 NAS 自身的快照/RAID/异地备份负责；HA 快照只覆盖加载项 `/data` 等本地数据。
- **安全**：录像共享仅对 HA 主机开放，不暴露到公网；凭据只在网络存储加载项中本地填写，不写进本加载项镜像或版本库。
