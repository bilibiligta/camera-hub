# camera-hub — 多协议摄像头统一接入平台

`camera-hub` 是一套运行在**家庭内网**的摄像头增强层：以 **Go 核心 + go2rtc + Web UI** 统一接入 GB28181 / RTSP / ONVIF / 小米四类摄像头，提供流分发、云台控制、声音开关、对讲、本地录像与算法事件接口，并同时打包为 **Docker** 与 **Home Assistant OS 加载项** 两种部署形态。

> **平台是增强层，不是唯一访问路径。** 平台停用、故障、断电或断网时，摄像头本体仍可由厂商客户端或本地 RTSP 访问（对应安全约束 `SEC-WAF-02`）。
>
> **隐私铁律。** 仓库与镜像内不含任何真实地址、令牌、账号、密码或设备 ID；配置一律为占位符与 `.example`；平台不向云端或第三方上传任何画面、音频或用户数据；**不修改用户现有 HA 配置，不触碰 Supervisor**。

---

## 1. 功能清单

| 能力 | 说明 | 主要实现位置 |
|---|---|---|
| 四协议接入 | GB28181 / RTSP / ONVIF / 小米（MISS/cs2）统一为 `Device` 模型 | `core/internal/protocol/` |
| 流分发 | 由 go2rtc 提供 WebRTC / RTSP 输出；核心通过 `POST /api/streams` 动态注册流 | `core/internal/protocol/go2rtc.go` |
| 云台控制 | ONVIF PTZ；人工会话、单次动作硬上限、冷却与互斥锁 | `core/internal/control/ptz.go` |
| 声音开关 | 尽力控制（ONVIF 音频编码配置），默认关闭 | `core/internal/control/audio.go` |
| 双向对讲 | push-to-talk，会话超时自动结束，默认关闭 | `core/internal/control/talk.go` |
| 本地录像 | 按设备独立保留天数与容量配额；默认不录音频 | `core/internal/record/` |
| 算法事件接口 | ONVIF 事件适配、统一事件模型、可插拔婴儿哭声插件（默认关闭） | `core/internal/algorithm/` |
| GB28181 平台端 | 内置 SIP UAS，国标设备填本服务器信息即可直接注册；告警只提醒 | `core/internal/gb28181/` |
| 可嵌入卡片 | 嵌入令牌鉴权 + iframe / Web Component / HA 原生集成三种形态，功能可屏蔽 | `docs/EMBED_CARDS.md`、`custom_components/camera_hub/` |
| REST / MQTT | `REST /api/v1`；MQTT 仅做事件/提醒出站，不订阅命令 | `core/internal/api/` |
| 一键安全停 | 锁存式总开关，紧急情况下停用全部执行器与录像 | `core/internal/control/safety.go` |

---

## 2. 用户实际设备清单

> 仅列型号与协议，**不含任何地址、账号、密码或设备 ID**。实际凭据与标识由部署者按 `core/config.example.yaml` 的占位符本地填写。

| 设备 | 协议 | 平台侧能力（默认） | 备注 |
|---|---|---|---|
| 小米智能摄像机云台版 Pro | 小米（MISS/cs2，经带 PTZ 补丁的 go2rtc `xiaomi://` 源） | 流接入、云台、对讲 | 原生 H.265 需转 H.264；转码路数受限（J3455 约 1–2 路，默认 1 路）；云台/对讲需 go2rtc 登录小米账号后在设备表单点「登录小米账号」获取设备（按压式，机型兼容性视固件） |
| 水星室外球机 ×2 | ONVIF + RTSP | 流（主/子码流）、云台（ONVIF PTZ）、事件 | 云台走 ONVIF PTZ，预览走 RTSP；事件经 `PullMessages` 接入 |
| 赛达 SD-H680 云台机（国标版） | GB28181 | 流接入、录像 | 内置 SIP 平台端：设备填本服务器信息直接注册（默认关闭，需在加载项配置启用并设密码）；也保留外部媒体服务器 REST 点流模式 |
| 赛达 SD-H700 海螺机（国标版） | GB28181 | 流接入、录像 | 同上 |
| 雄迈室内带屏云台机 | RTSP | 流接入、录像 | 云台能力未确认：默认只做流接入，PTZ 待能力探测后再启用 |

---

## 3. 快速开始（两种部署方式）

> **接入 Home Assistant / 其它程序**：想把摄像头画面、云台、对讲、录像回放、算法与告警做成可嵌入卡片，见 [docs/EMBED_CARDS.md](docs/EMBED_CARDS.md)——支持 HA 原生集成（配置一次令牌即可）、iframe 页与 Web Component 三种形态，功能可按需屏蔽。

两种方式的完整前置条件、步骤、端口与备份铁律，请直接阅读对应文档：

- **Docker（推荐在通用 Linux / HA Container 上使用）**：[deploy/docker/DEPLOY.md](deploy/docker/DEPLOY.md)
  - 编排：`deploy/docker/docker-compose.yml`；环境变量模板：`deploy/docker/.env.example`（复制为 `.env` 后本地填写）。
  - 录像到 NAS：宿主用 `/etc/fstab` 挂载共享，compose 将其 bind mount 到容器固定路径。详见 `DEPLOY.md` 第 9 节。
- **HAOS 加载项（Home Assistant OS / Supervisor）**：[deploy/haos-addon/DOCS.md](deploy/haos-addon/DOCS.md)
  - 清单：`deploy/haos-addon/config.yaml`；启动脚本：`deploy/haos-addon/run.sh`；构建：`deploy/haos-addon/build.yaml`。
  - 录像到 NAS：加载项自身不能 `mount`，需借助 Samba/NFS 类加载项挂到 `/share`，再把 `recording_path` 指向该子目录。详见 `DOCS.md` 第 9 节。

**录像路径关键变量对照**（全部为占位符，无真实值）：

| 层 | 变量 / 配置项 | 含义 |
|---|---|---|
| 核心 | `record.dir`（`core/config.example.yaml`） | 核心只认一个本地录像根目录，不实现 SMB/NFS 客户端 |
| 部署（Docker/HAOS） | `CAMERA_HUB_RECORD_PATH` | 传给核心进程的录像根路径；compose 中固定为容器内 `/data/recordings` |
| Docker 宿主 | `RECORDING_PATH` | 宿主侧 NAS 挂载目录，由 compose bind mount 到上述容器路径 |
| HAOS 加载项 | `recording_path` | 加载项配置项，默认 `/data/recordings`，用 NAS 时改为 `/share` 下的子目录 |

> 变量名相近但含义不同：`RECORDING_PATH` 是**宿主目录**，`CAMERA_HUB_RECORD_PATH` 是**进程内路径**。二者通过部署层的 bind mount 关联。

---

## 4. 安全重要提示

### 4.1 一键安全停（家人无需技术知识）

Web UI 首页常驻 **「一键安全停」**，对应 `POST /api/v1/safety/stop`。执行后：云台、对讲、声音、录像、自动化**全部停用并锁存**，同时强制结束进行中的对讲、云台动作、拾音与录像会话。恢复需管理员调用 `POST /api/v1/safety/restore`，且恢复后所有执行器**仍保持关闭**，必须逐项手动启用。详见 [docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md)。

> 安全停只停用本平台的控制能力，**不影响摄像头本体**：厂商客户端与本地 RTSP 仍可正常使用。

### 4.2 执行器仅人工操作

云台、对讲、声音开关**只接受鉴权后的人工管理员会话**；请求体中的 `source` 字段一律被忽略。算法事件、MQTT、自动化规则都不能驱动云台或对讲——算法包不持有任何执行器引用。相关约束见 `SEC-ACT-01`、`SEC-ACT-06`、`ACT-05`、`ACT-06`。

### 4.3 婴儿监测：仅提醒，非安全保证

> **仅提醒 · 非安全保证 · 不可无人值守依赖。** 哭声识别属于算法辅助提醒，不是安全保证，也不是医疗或监护设备。算法存在漏报与误报：没有提醒不代表没有情况。任何提醒都**请人工查看确认**，不要把提醒当作孩子已经得到照顾。提醒不会驱动云台转动，也不会自动发起对讲或自动发声安抚。

该文案在 Web UI 婴儿监测页常驻展示，并固化在 `BabyCryReminderText()` 中。详见 [docs/ALGORITHM.md](docs/ALGORITHM.md)。

### 4.4 小米协议的隐私边界

- **平台侧不外传**：小米账号/令牌由用户在本地 go2rtc 配置中填入；平台不存储、不代理、不外传任何小米云凭据，也不主动发起云端访问。
- **设备固有行为**：摄像头与厂商云之间的通信属于设备本身的行为，**平台无法完全保证**。若你要求"绝对不出本地"，应将小米协议限制为纯本地可控能力，或暂不启用小米设备接入。

---

## 5. 目录结构

```
camera-hub/
├── PROJECT_SNAPSHOT.md          # 项目快照：目标、隐私铁律、统一模型、设备清单
├── README.md                    # 本文件（项目根说明）
├── core/                        # Go 核心（仅标准库，go 1.21）
│   ├── cmd/camera-hub/main.go   # 入口：加载配置、组装 Hub、HTTP 服务、安全退出
│   ├── config.example.yaml      # 配置示例，全部占位符，凭据走 ${ENV_VAR}
│   ├── go.mod
│   └── internal/
│       ├── model/               # 统一数据模型与配置解析
│       ├── protocol/            # 四协议适配器 + go2rtc 客户端 + 转码额度
│       ├── control/             # 安全状态机、云台/声音/对讲、会话与出站白名单
│       ├── record/              # 录像、逐设备保留策略、移动侦测录像
│       ├── algorithm/           # 算法适配器接口、ONVIF 事件、提醒路由
│       └── api/                 # REST 路由、Hub、鉴权、MQTT 发布
├── web/                         # Web 管理界面（静态资源，由核心托管）
│   ├── index.html
│   ├── js/                      # 路由、API、安全停、各功能视图
│   └── css/
├── deploy/
│   ├── docker/                  # Dockerfile、compose、.env.example、DEPLOY.md
│   └── haos-addon/              # config.yaml、build.yaml、run.sh、DOCS.md
├── docs/
│   ├── ARCHITECTURE.md          # 架构说明
│   ├── TROUBLESHOOTING.md       # 故障排查与恢复
│   └── ALGORITHM.md             # 算法接口说明
├── qa/SAFETY_REVIEW.md          # 家庭安全与可用性预检（阻断项与验收条件）
└── integrations/                # 预留目录（当前为空）
```

---

## 6. 验证步骤概览

| 验证目标 | 位置 |
|---|---|
| Docker 镜像、健康检查、go2rtc 就绪、非 root、compose 语法、网络隔离 | `deploy/docker/DEPLOY.md` 第 5 节 |
| HAOS 加载项日志、API、go2rtc、非 root、YAML 解析 | `deploy/haos-addon/DOCS.md` 第 7 节 |
| 录像写入 NAS 与权限 | `deploy/docker/DEPLOY.md` 第 9.4 节 / `deploy/haos-addon/DOCS.md` 第 9.4 节 |
| 升级前备份、回滚与恢复演练 | `deploy/docker/DEPLOY.md` 第 6 节 / `deploy/haos-addon/DOCS.md` 第 8 节 |
| Go 核心构建与单元验证 | 见 `core/README` 或最终交付说明（当前 `core/` 未附独立 README，以最终交付说明为准） |
| 算法事件与提醒行为 | `docs/ALGORITHM.md` |

---

## 7. 文档索引

- 架构：[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)
- 故障排查：[docs/TROUBLESHOOTING.md](docs/TROUBLESHOOTING.md)
- 算法接口：[docs/ALGORITHM.md](docs/ALGORITHM.md)
- 安全预检：[qa/SAFETY_REVIEW.md](qa/SAFETY_REVIEW.md)
- Docker 部署：[deploy/docker/DEPLOY.md](deploy/docker/DEPLOY.md)
- HAOS 加载项：[deploy/haos-addon/DOCS.md](deploy/haos-addon/DOCS.md)
