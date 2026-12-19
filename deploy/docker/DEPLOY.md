# camera-hub Docker 部署说明

本目录提供 **Docker 方式**运行 camera-hub：Go 核心（本仓库 `core/`）+ go2rtc 流媒体分发，可选挂载录像目录。
所有账号、密码、令牌均以 `${VAR}` 占位，**仓库内不含任何真实值**。

---

## 1. 前置条件

- Docker Engine 24+ 与 Docker Compose v2（`docker compose version` 可验证）。
- 已由 connectivity 成员产出可编译的 `core/`（含 `go.mod`、`cmd/` 主包）。
- 摄像头与宿主机网络互通；摄像头位于独立 IoT 网段（见第 7 节）。

目录结构：

```
camera-hub/
├── core/                       # Go 核心源码（由 connectivity 成员维护）
└── deploy/docker/
    ├── Dockerfile
    ├── docker-compose.yml
    ├── .env.example
    └── DEPLOY.md
```

---

## 2. 部署步骤

所有命令在**项目根目录 `camera-hub/`** 执行（构建上下文需能读到 `core/`）。

1. **准备配置文件**

   ```bash
   cd deploy/docker
   cp .env.example .env          # 然后编辑 .env，填入本地 MQTT / 小米等凭据
   mkdir -p config record
   ```

   编辑 `.env` 中的占位项；留空的凭据保持为空即可（对应功能禁用），切勿把真实凭据提交进版本库。
   建议将 `.env`、`config/`、`record/` 加入 `.gitignore`。

2. **准备 go2rtc 配置**

   在 `deploy/docker/config/go2rtc.yaml` 写入最小可用配置（流由核心通过 API 动态管理）：

   ```yaml
   streams: {}
   ```

3. **构建并启动**

   ```bash
   # 回到项目根目录
   cd ../..
   docker compose -f deploy/docker/docker-compose.yml up -d --build
   ```

   若 `core/cmd/` 主包目录名不是 `camera-hub`，在 `.env` 中把 `MAIN_PKG` 改为实际路径（例如 `./cmd/hub`）。

4. **查看状态与日志**

   ```bash
   docker compose -f deploy/docker/docker-compose.yml ps
   docker compose -f deploy/docker/docker-compose.yml logs -f camera-hub
   ```

停止/清理：`docker compose -f deploy/docker/docker-compose.yml down`（默认保留 `record/` 数据）。

---

## 3. 端口说明

采用 `network_mode: host`，容器直接复用宿主机端口，便于 GB28181/ONVIF 的 UDP 发现与设备接入。

| 端口 | 服务 | 用途 | 是否应对公网开放 |
|------|------|------|------------------|
| 8080 | camera-hub | REST API `/api/v1` + Web UI | **否**，仅内网/VPN 访问 |
| 1984 | go2rtc | HTTP API / WebRTC 信令 | **否** |
| 8554 | go2rtc | RTSP 流输出 | **否** |
| UDP 端口范围 | go2rtc/GB28181 | 媒体流与设备注册（依核心实现） | **否**，仅摄像头网段 |

> 修改核心监听端口：改 `.env` 的 `CAMERA_HUB_HTTP_ADDR`（如 `:9090`），并同步 `Dockerfile`/`compose` 的 `EXPOSE`/文档。

---

## 4. 权限说明

- 镜像运行时使用**非 root 用户** `hub`（UID/GID 10001），在 `Dockerfile` 中通过 `USER hub:hub` 强制切换。
- 配置目录 `./config` 以 `:ro` 只读挂载；录像目录 `./record` 可写。
- 若宿主机出现 permission denied，需保证挂载目录对 UID 10001 可写：

  ```bash
  chown -R 10001:10001 record
  ```

- 容器不申请 `privileged`，不挂载宿主机 `/dev`、`/proc` 等敏感路径；如需 GPU 硬件加速，应按需单独授权设备节点（见 HAOS 文档），默认关闭。

---

## 5. 验证方法

1. **镜像构建成功**

   ```bash
   docker image inspect camera-hub-core:local --format '{{.Id}}'
   ```

2. **核心健康检查**（按核心实际实现的健康端点；若无 `/healthz`，用根路径或 API 版本接口）

   ```bash
   curl -fsS http://127.0.0.1:8080/api/v1/ || echo "检查 API 是否就绪"
   ```

3. **go2rtc 就绪**

   ```bash
   curl -fsS http://127.0.0.1:1984/api/version
   ```

4. **非 root 验证**（容器内进程用户）

   ```bash
   docker compose -f deploy/docker/docker-compose.yml exec camera-hub id
   # 期望 uid=10001(hub) gid=10001(hub)
   ```

5. **YAML 语法校验**（部署前）

   ```bash
   docker compose -f deploy/docker/docker-compose.yml config --quiet && echo "compose OK"
   ```

6. **网络隔离自检**

   ```bash
   ss -lntup | grep -E ':8080|:1984|:8554'
   # 确认只监听内网/回环，未绑定公网 0.0.0.0 对外部暴露管理端口
   ```

---

## 6. 升级、回滚与备份（变更前必须先备份）

**铁律：任何镜像升级、配置迁移或加载项变更之前，先确认存在“当天”的完整备份，否则不操作。**

1. **备份**（升级/迁移前执行）

   ```bash
   # 备份编排与环境变量（.env 含凭据，妥善离线保存）
   cp deploy/docker/docker-compose.yml deploy/docker/docker-compose.yml.bak
   cp deploy/docker/.env deploy/docker/.env.bak

   # 备份配置与录像
   tar czf camera-hub-backup-$(date +%F).tar.gz \
     -C deploy/docker config record
   ```

2. **升级**：修改镜像 tag 或 `.env` 后 `docker compose ... up -d --build`，随后跑第 5 节验证。

3. **回滚**：恢复备份文件后

   ```bash
   docker compose -f deploy/docker/docker-compose.yml down
   cp deploy/docker/docker-compose.yml.bak deploy/docker/docker-compose.yml
   cp deploy/docker/.env.bak deploy/docker/.env
   tar xzf camera-hub-backup-<日期>.tar.gz -C deploy/docker
   docker compose -f deploy/docker/docker-compose.yml up -d --build
   ```

4. **恢复演练**：在备用环境用上述备份做一次完整恢复验证，确认录像与配置可读，再执行真实变更。

---

## 7. 网络隔离与安全建议

- **摄像头网段独立**：将摄像头划入独立 IoT VLAN/网段，与办公/个人主网分离；仅放行核心与 go2rtc 所需的 RTSP(554)、ONVIF、GB28181 端口，默认禁止 IoT 网段主动访问主网。
- **管理端口不上公网**：8080/1984/8554 仅在内网监听，或通过 VPN / 反向代理 + 认证访问；**不要**在路由器做管理端口的公网映射。
- **防火墙最小放行**：只从需要的网段访问核心 API；MQTT 走内网地址，不暴露到公网。
- **凭据本地化**：小米账号、MQTT 密码等只在 `.env` 本地填入，不提交、不上云、不写入镜像层。
- **远程访问**：优先使用 VPN 或受管隧道，而非端口转发直连管理界面。
- **固件与镜像**：摄像头固件与基础镜像定期更新，更新前同样遵循第 6 节备份铁律。

---

## 8. 故障排查

| 现象 | 排查方向 |
|------|----------|
| 核心起不来 | 看 `logs camera-hub`；检查 `MAIN_PKG` 是否匹配 `core/cmd/` 目录名 |
| 拉流失败 | 确认摄像头网段可达、`go2rtc.yaml` 正确、`curl 127.0.0.1:1984/api/version` |
| 挂载目录权限错误 | 按第 4 节 `chown 10001:10001` |
| 端口冲突 | `ss -lntup` 检查 8080/1984/8554 是否被占用，调整 `.env` 端口 |
| 设备发现不到 | 检查 host 网络、防火墙 UDP 放行、摄像头与宿主机是否同 IoT 网段 |
| 录像目录写不进 NAS | 见第 9 节：确认宿主已挂载、`RECORDING_PATH` 指向正确、NAS 端允许 UID 10001 写入 |
| NAS 断网后录像卡住 | 见第 9 节“网络断开时的行为”：调整 `timeo`/`retrans` 或改用 soft mount |

---

## 9. 录像到 NAS（局域网 NAS 存储）

### 9.1 设计说明

- **Go 核心零第三方依赖，不实现 SMB/NFS 客户端。** NAS 挂载完全由**部署层**完成：宿主把 NAS 共享挂成一个本地目录，compose 再把它 bind mount 到容器固定路径 `/data/recordings`。
- 核心只认一个可配置本地路径：环境变量 `CAMERA_HUB_RECORD_PATH=/data/recordings`，往里写录像，**不感知底层是不是 NAS**。
- **每台摄像头独立配置保留天数 / 容量上限**：由核心在其录像根路径下按设备 ID 建子目录并按配置执行清理策略（属核心配置范畴，见 `core/config.example.yaml`）。部署层只提供根路径与挂载，不实现清理逻辑。
- go2rtc 的 `/record` 是本地临时/快照目录，与 NAS 录像相互独立。

### 9.2 挂载步骤（选 NFS，写清一种）

以下示例均为**占位符**（`<...>`），无真实值。

1. **在 NAS 服务器端导出共享**：把给录像用的目录导出给本宿主机，并允许 UID/GID `10001`（核心进程用户）写入。推荐在服务器端把该目录属主设为 `10001:10001`，避免用 `no_root_squash`。

2. **在宿主安装客户端并建挂载点**：

   ```bash
   sudo apt-get install -y nfs-common      # Debian/Ubuntu
   sudo mkdir -p <HOST_MOUNT_DIR>          # 例如 /mnt/nas/cameras
   ```

3. **写入 `/etc/fstab`**（占位示例，`<HOST_MOUNT_DIR>` 与 `.env` 的 `RECORDING_PATH` 取同一个宿主目录）：

   ```fstab
   # <file system>                 <mount point>      <type>  <options>                                              <dump> <pass>
   <NAS_HOST>:/<EXPORT_PATH>       <HOST_MOUNT_DIR>   nfs4    defaults,_netdev,nofail,x-systemd.automount,timeo=30,retrans=3  0  0
   ```

   - `_netdev`：等网络就绪后再挂载；`nofail`：NAS 不可用时宿主照常启动；`x-systemd.automount`：按需挂载。
   - `timeo` / `retrans`：限制断网重试时长，避免核心写入长时间阻塞。

4. **应用并验证挂载**：

   ```bash
   sudo mount -a
   findmnt -T <HOST_MOUNT_DIR>      # 确认来源为 NAS、目标为本地挂载点
   ```

5. **在 `.env` 里设 `RECORDING_PATH` 为同一个宿主目录**：

   ```env
   RECORDING_PATH=<HOST_MOUNT_DIR>
   ```

6. **重启编排使挂载生效**：

   ```bash
   docker compose -f deploy/docker/docker-compose.yml up -d --force-recreate camera-hub
   ```

> **改用 SMB/CIFS（可选，与 NFS 二选一）**：把 fstab 首列改为 `//<NAS_HOST>/<SHARE>`、类型改为 `cifs`，并把凭据放到仅 root 可读的占位文件（如 `/etc/camera-hub-nas.creds`，内容 `username=<NAS_USER>` / `password=<NAS_PASSWORD>`，均占位），选项加 `credentials=/etc/camera-hub-nas.creds,vers=3.0,iocharset=utf8,_netdev,nofail`。凭据文件不入库、不外发。

### 9.3 权限（核心进程 UID 10001）

- 镜像以非 root 用户 `hub`（UID/GID **10001**）运行；它写 `/data/recordings` 时，底层就是宿主挂载目录里的 `10001` 身份。
- NFS 采用服务器端 UID 映射：确保 NAS 导出目录对 UID/GID `10001` 可写（推荐属主设为 `10001:10001`）。若必须做身份 squash，可用 `all_squash,anonuid=10001,anongid=10001`（按实际 NAS 系统调整），不要依赖 root 权限。
- 不要在容器里 `chown` NFS 挂载根来“修权限”——应到 NAS 服务器端调整属主/导出选项。

### 9.4 验证方法

```bash
# 1) 宿主：确认 NAS 已挂载到 RECORDING_PATH 对应目录
findmnt -T "${RECORDING_PATH}"

# 2) 容器：以核心用户（UID 10001）做写测试
docker compose -f deploy/docker/docker-compose.yml exec camera-hub \
  sh -c 'touch /data/recordings/.write_test && rm -f /data/recordings/.write_test && echo WRITE_OK'

# 3) 观察录像是否落到 NAS：查看是否出现以设备 ID 命名的子目录
ls -lah "${RECORDING_PATH}"

# 4) 确认核心收到的是 NAS 路径
docker compose -f deploy/docker/docker-compose.yml exec camera-hub printenv CAMERA_HUB_RECORD_PATH
# 期望 /data/recordings
```

出现 `WRITE_OK` 且能看到设备子目录，即表示核心录像已写入 NAS。

### 9.5 网络断开时的行为与注意事项

- **NFS 默认 hard mount**：网络中断时写操作会重试并可能**阻塞**，核心录像线程可能短时卡住；链路恢复后自动续写。已通过 `timeo`/`retrans` 限制阻塞时长；若业务上更看重“不卡主服务”，可改用 `soft`（超时返回错误、可能丢失该段录像）。
- **核心侧预期**：录像写入失败应只影响录像本身并记录日志，不应导致核心主服务或流分发崩溃（具体实现由 core 成员负责）。
- **开机/断网恢复**：`_netdev` + `nofail` + `x-systemd.automount` 保证 NAS 未就绪时宿主与容器仍能启动；网络恢复后按需挂载，新录像自动继续写入 NAS。中断期间的录像是否补录取决于核心与 go2rtc 的缓冲策略。
- **容量与保留天数**：逐设备策略由核心配置管理；请确保 NAS 共享有足够空间，并为核心保留清理策略留出余量，避免 NAS 写满影响其他服务。
- **备份策略调整**：NAS 录像不再位于本地 `./record`，第 6 节的 `tar` 备份只覆盖配置与本地目录；**NAS 录像应由 NAS 自身的快照/RAID/异地备份负责**，不要误以为本地 tar 已包含录像。
- **网络隔离**：NAS 与管理网/摄像头网之间按最小放行原则配置，录像共享仅对本宿主机开放，不暴露到公网。
