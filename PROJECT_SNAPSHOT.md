# Project Snapshot — camera-hub

多协议摄像头统一接入平台。所有成员共享本快照，实体 ID / 接口名只写一次，全员引用。用户语言：中文；代码标识符、路径、协议名英文。

## 目标
一套 Go 核心 + Web UI，接入 GB28181 / RTSP / ONVIF / 小米四类摄像头，提供流分发、云台控制、声音开关、对讲、本地录像、算法适配器接口；同时打包为 Docker 镜像与 HAOS 加载项。

## 隐私铁律（不可违反）
- 不含任何地址、账号、令牌、密码、设备 ID 的真实值；配置文件一律用占位符与 `.example` 后缀。
- 不上传任何用户数据到云端或第三方服务器。
- 小米协议由用户本地填入账号，代码只实现协议流程，不硬编码凭据。
- 不修改用户现有 HA 配置、不触碰 Supervisor。

## 统一数据模型（core/internal/model）
- `Device`: `ID`, `Name`, `Protocol` (gb28181|rtsp|onvif|xiaomi), `StreamURL`, `SubStreamURL`, `Enabled`, `Capabilities`
- `Capabilities`: `PTZ`, `Audio`, `Talk`, `Record`, `Events`
- `Event`: `DeviceID`, `Type` (motion|human|sound|area_intrusion|line_cross|loiter|baby_cry), `Timestamp`, `Data`
- REST 前缀 `/api/v1`，MQTT 主题前缀 `camera_hub/`

## 模块归属（Phase 2，各成员只写自己目录，不越界）
- `core/internal/protocol/*`, `core/internal/control/*`, `core/internal/record/*`, `core/internal/algorithm/*`, `core/internal/api/*`, `core/cmd/*`, `core/config.example.yaml`, `core/go.mod` → `member-connectivity-developer`
- `web/*`（含 `package.json`, `src/*`） → `member-dashboard-designer`
- `deploy/docker/*`, `deploy/haos-addon/*` → `member-infra-network`
- `qa/QA_REPORT.md` → `member-quality-inspector`（Phase 3）
- `README.md`, `docs/*` → `member-docs-researcher`（Phase 4）

## 硬性验收
- Go 代码可 `go build ./...`；YAML 可被解析；Docker/HAOS 配置字段完整。
- 每份交付带验证步骤；不引入需要云端账号的可选依赖。
- 成员产出回传主理人中转，成员之间不直连。

## 用户实际设备清单（用户提供，仅型号与协议，无地址/凭据）
- 小米智能摄像机云台版 Pro：MISS/cs2 私有协议，经 go2rtc 接入；原生为 H.265，需转码为 H.264（用户确认 go2rtc 可转）。数量未明确，按至少 1 台设计；J3455 硬转码上限 1–2 路，故小米转码路数需限额。
- 水星室外球机 ×2：支持 ONVIF + RTSP（云台走 ONVIF PTZ，预览用主/子码流）。
- 赛达 SD-H680 云台机（国标版）×1：GB28181。
- 赛达 SD-H700 海螺机（国标版）×1：GB28181。
- 雄迈室内带屏云台机 ×1：RTSP（云台控制能力未确认，默认只做流接入，PTZ 作为可选/能力探测后启用）。

## 录像策略需求（用户明确）
- 存储路径可配置：程序运行在 HA 主机，但录像要能写到局域网 NAS。设计决策：Go 核心不实现 SMB/NFS 客户端（保持零第三方依赖），由部署层把 NAS 挂载为本地目录（Docker volume / HAOS 加载项路径 / fstab），核心只写"可配置本地路径"。
- 保留策略按摄像头独立配置：每设备单独设置保留天数与磁盘容量配额，不做全局统一值。
- 安全约束叠加：默认不录音频（SEC/PRIV-04）；录像目录权限受限；容量到阈值自动覆盖旧文件。

## 状态
- Phase 0 路由完成（DEEP，中文）
- Phase 1 安全预检：命中`电机/执行器`（云台控制）→ 已派 `member-safety-reviewer` 做家庭可用性 + 人工兜底预检
- Phase 2 构建中
