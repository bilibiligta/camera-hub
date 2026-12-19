# QA REPORT — camera-hub Phase 3 全量终审

| 项 | 值 |
|---|---|
| 报告版本 | v1.2（最终复核：BLOCK-01 前端契约闭环） |
| 阶段 | Phase 3 交付前终审 · 最终复核 |
| 评审角色 | 质量与代码审查师 |
| 审查范围 | `core/`（28 个 Go 文件）、`web/`（16 个前端文件）、`deploy/`、`qa/SAFETY_REVIEW.md`、`docs/`、`README.md`、`PROJECT_SNAPSHOT.md` |
| 审查方式 | 逐文件人工走读 + 静态分析 + 工具链实测（Go 1.23.4 / Node / Python）+ 端点交叉核对 |
| 严重度 | 阻断＝不得交付；高＝首版必须修；中＝应修可排期；低＝建议 |
| **总体结论** | **通过交付（BLOCK-01 已消除）**：7 项安全阻断真实落地；Go 1.23.4 实测 build/test 全绿；前后端鉴权/端点/方法/字段/映射全部逐条核对一致；安全约束未破坏。仅余低优先级建议与 1 项需用户执行的真机联调 |

> **版本沿革**：v1.0 初审（构建未实测、发现 1 阻断+3 高+3 中）→ v1.1 增量复核（Go 实测通过、高危/中危修复落地关闭）→ **v1.2 最终复核（BLOCK-01 前端契约全面修复，逐条走码确认，结论改为通过交付）**。

> **v1.2 最终复核范围**：鉴权闭环（api.js/auth.js）、端点/方法/字段逐条对照、录像列表字段映射、MED-03 失败可见性、五项安全约束保持。16 个 JS `node --check` 全通过。**未发现新的不一致。**

> 本报告不含任何真实地址、账号、令牌、密码、设备 ID 真值；命令与标识符用英文。所有证据以 `文件:行号` 给出，便于逐条复核。

---

## 0. 构建真实性声明（v1.1 更新：已实测）

> 用户授权后，主理人安装便携版 Go 1.23.4（位于 `D:/Agent-data/workbuddy/HA/.tools/go`，未装系统目录、未改 PATH）。审查师用绝对路径 `D:/Agent-data/workbuddy/HA/.tools/go/bin/go.exe` 在 `core/` 独立复跑，结果与主理人一致。

| 检查项 | 命令/方式 | 结果 |
|---|---|---|
| Go 编译器 | `go version` | **go1.23.4 windows/amd64（便携版，已实测）** |
| `go build ./...` | 便携版 go，cwd=`core/` | **退出码 0，构建通过** |
| `go test ./...` | 便携版 go，cwd=`core/` | **退出码 0，全部通过**（见下） |
| 单测覆盖 | `grep "^func Test" --include="*_test.go"` | **6 个 `_test.go`、14 个用例**；algorithm/api/control/protocol 均 ok；cmd/model/record 无 test files |
| Go 静态配平 | 自写词法扫描，跳过字符串/注释，检查 `()[]{}` | 28/28 文件配平异常 0 |
| Go 未使用 import | 逐文件比对 import 别名与使用 | 疑似未使用 import 0 |
| 包依赖无环 | 依赖图 + DFS 环检测 | 无环：`protocol←control/record/algorithm←api←main` |
| 模块依赖 | `core/go.mod:4-6` | 仅标准库，`go 1.21`；`Mutex.TryLock`（1.18+）可用 |
| 前端语法 | `node --check` 全部 16 个 JS | 16/16 通过（Node v22.23.4） |
| YAML 解析 | Python `yaml.safe_load` | 4/4 通过 |
| JSON 解析 | Python `json.load` | 仓库无 JSON 交付物（node-red-flows 未产出，见 LOW-03） |

**实测输出摘录**：
```
$ go test ./...
?    camera-hub/cmd/camera-hub   [no test files]
ok   camera-hub/internal/algorithm
?    camera-hub/internal/model   [no test files]
?    camera-hub/internal/record  [no test files]
ok   camera-hub/internal/api
ok   camera-hub/internal/control
ok   camera-hub/internal/protocol
```
14 个用例：reminder_test(2)、auth_test(3)、actuator_test(2)、egress_test(2)、safety_test(3)、xiaomi_test(2)。

**真实构建抓到并已修复的编译错误（静态检查未发现，如实记录）**：
1. `internal/control/audio.go` 使用了 `time.Second` 但缺 `import "time"` —— 已补；复核 `audio.go:3-8` import 块确认含 `"time"`。
2. `internal/control/ptz.go` `ForceStopAll` 中循环变量 `id` 未使用 —— 已改为 `_`；复核 `ptz.go:206` 为 `for _, adapter := range adapters`。

**结论**：Go 核心已在 Go 1.23.4 实测 build/test 全绿，HIGH-02 关闭。此前的"未实测构建"结论已作废。

---

## 1. 真实性核验：7 项安全阻断逐条结论

对 `qa/SAFETY_REVIEW.md:155-164` 列出的 7 项阻断逐一打开落点文件核验，**不是只看注释/声明，而是确认存在可执行的代码路径**。

| 编号 | 结论 | 代码证据（文件:行号） | 判定说明 |
|---|---|---|---|
| SEC-ACT-01 执行器仅人工实时会话 | **通过** | `control/session.go:27-35` `WithHumanSession`、`:47-59` `RequireHumanSession`（缺失/非 admin/过期均拒）；`control/ptz.go:46-50` `Move`、`:135-138` `Stop`、`:147-150` `StopAll`；`control/talk.go:55-59` `Start`、`:103-106` `Stop`；`control/audio.go:23-26` `Set`；`record/recorder.go:86-90` `Start`；`api/api.go:61` `authRequired` 注入会话、`:78` `requireAdmin`；`api/api.go:279-307` 明确忽略客户端 `source` 字段；`algorithm/algorithm.go:2-3,18-22` Detector 接口无 PTZ/Talk 方法；`algorithm/reminder.go:52-76` `Route` 仅走 `ReminderSink` | 执行器四个入口全部强制 `RequireHumanSession`；算法包结构上不持有执行器引用；客户端自称来源被丢弃。闭环成立。 |
| SEC-ACT-02 断电/重启默认安全态 | **通过** | `control/safety.go:15-27` 五个开关全 `bool` 零值、`:40-42` `NewSafetyState` 返回空结构体、`:44-91` 所有 getter 为 `!stopLatched && enabled`；`config.example.yaml` 全文无"启动自动启用执行器"开关；`api/hub.go:56-57,68-82` 构造期不调用执行器；`cmd/camera-hub/main.go:104-106` 退出先 `SafetyStop` | 冷启动全 false；配置无法放宽。闭环成立。 |
| SEC-PRIV-01 强制鉴权/无默认口令/首启强制设置 | **通过** | `api/auth.go:37-61` 令牌仅来自配置/环境变量，无硬编码值；`:119-133` `Setup` 最少 16 位且拒绝重复设置；`:112-117` `FirstRun`；`:62-65` SHA-256 摘要；`:94-109` 落盘 `0600`、目录 `0700`；`:134-150` 常量时间比较；`api/api.go:34` setup 端点、`:61-67` FirstRun 拦截全部业务接口、`:68-71` 401；`config.example.yaml:155-158` token 为 `${ADMIN_TOKEN}` | 无默认口令，摘要落盘且权限收紧，未配置时所有业务接口 503。闭环成立。 |
| SEC-PRIV-02 数据不出本地/出站默认拒绝 | **通过**（v1.1：缺口已关闭） | `control/egress.go:16-33` 默认仅环回+RFC1918 白名单、`:66-94` 域名先解析再逐 IP 校验、任一不在白名单即拒、`:107-119` 统一 HTTP 客户端；`api/hub.go:62-66` go2rtc 注入该客户端、`:91` `NewAdapter` 注入；`protocol/protocol.go:36-41` 拒绝 nil 客户端；`protocol/go2rtc.go:35,62`、ONVIF/GB28181 均用注入客户端的 `Do`；**`api/mqtt.go:45-46,53-59,118-125` MQTT 现共用同一 egress dialer，`cmd/camera-hub/main.go:60-64` 构造注入**；全仓 grep 无 upload/cloud 上报代码路径 | HTTP 与 MQTT 出站均受白名单约束，无云端上传路径。原 HIGH-01 缺口已修复关闭。 |
| SEC-WAF-01 一键安全停 | **通过** | `control/safety.go:150-162` `StopAll` 置 `stopLatched` 并清全部开关、`:164-178` 仅管理员 `ResetToDefaults`；`api/hub.go:280-288` `SafetyStop` 强制结束进行中会话（talk/ptz/audio/record）；`api/api.go:50,849` stop 接口（任何已鉴权用户可调用）、`:51,860` restore 需 admin；`web/js/safety.js:28-54` 前端确认后调用、`web/index.html` emergency-stop 常驻按钮 | 锁存后 getter 全关，自动化无法绕过；恢复后仍全关需逐项启用（`api.go:860-864` 注释与实现）。闭环成立。 |
| SEC-WAF-02 不影响摄像头本地可用 | **通过** | `cmd/camera-hub/main.go:2-3`、`README.md:5`、`README.md:71`、`web/js/safety.js:34,105` 均明确"平台是增强层，停用/故障/断电/断网不影响厂商客户端与本地 RTSP" | 降级路径在代码注释与文档、UI 三处一致声明。闭环成立。 |
| SEC-BABY-01 婴儿仅提醒声明 | **通过** | `algorithm/reminder.go:29-32` `BabyCryReminderText` 含"请人工查看确认…非安全保证，不可无人值守依赖"、`:52-76` 仅 `Notify`；`model/model.go:41-44` `IsReminderOnly`；`web/js/views/baby.js:17-20,32-33,61,68`、`web/js/views/overview.js:46-48` 常驻免责声明；`README.md:77-81` | 文案在后端固化 + UI 常驻 + 文档三处一致；baby_cry 无执行器路径。闭环成立。 |

**边界/错误路径抽查（任务第 5 项）**：

| 场景 | 结论 | 证据 |
|---|---|---|
| 鉴权失败 | 通过 | `api/api.go:66-70` 401；`:98-121` `statusForError` 映射已实现（401/403/404/409/429/503） |
| 安全停后执行器调用 | 通过 | `control/safety.go:45-91` getter 均含 `!stopLatched`；`api/api.go:533-536`（写录像策略）、`:676-679`（事件规则）显式拒绝 |
| 容量配额与目录权限 | 通过 | `record/recorder.go:131-136` 目录 `0700`+`Chmod`、`:152-154` 默认 `-an` 不录音、`:111-113` 录音需配置开关；`record/retention.go:92-146` 按天数+容量双重清理 |
| 对讲超时释放 | 通过 | `control/talk.go:87-99` 超时定时器、`:122-143` `stopInternal` 显式 `Talk(false)` 释放并归还控制锁 |
| 小米转码额度用尽 | 通过（v1.1：HIGH-03 已修） | `protocol/xiaomi.go:61-67` 额度不足回退原生编码；`:90-99` `Close()` 归还额度并复位；`protocol/protocol.go:30-34` `Closer` 接口；`api/hub.go:274-278,394-399` 设备删除与 Hub 关闭时调用 `Close()`；单测 `protocol/xiaomi_test.go:14,55` 覆盖 |
| 录像单条删除 | 通过（v1.1：端点已补） | `api/api.go:44` 注册 `/api/v1/recordings/`、`:666-698` `handleRecordingDelete`（管理员校验 + `../` 路径穿越防护 + 目录拒绝） |
| 控制锁互斥 | 通过 | `control/lock.go:11-19` `TryLock` 冲突即拒，PTZ/Talk 共享同一锁（`api/hub.go:25,83-85`） |

---

## 2. 凭据与隐私审计（任务第 4 项）

全仓扫描真实 IP、账号、密码、令牌、MAC、设备 ID 真值：

| 检查项 | 结论 | 证据 |
|---|---|---|
| 源码无真实凭据/令牌 | **通过** | `core/**/*.go`、`web/**/*.js` 中关键字命中均为变量名、占位符解析或注释；无真实值 |
| 配置文件全占位符 | **通过** | `core/config.example.yaml:1-173` 全部 `<...>` 或 `${ENV_VAR}`；`deploy/docker/.env.example` 全空值/占位；`deploy/haos-addon/config.yaml:47,50,63,66` 密码为空/类型声明；无 `config.yaml`/`.env` 真值文件入库 |
| 无云端上传代码路径 | **通过** | grep `upload/http.Post/cloud/telemetry/https://` 仅命中注释与 ONVIF 规范说明（`protocol/onvif.go:234`）；无外传媒体实现 |
| 日志/事件脱敏 | **通过** | `protocol/go2rtc.go:14,34-46` 错误信息不含 `src`；`record/recorder.go:159-161` ffmpeg stdout/stderr 丢弃；`model/model.go:78-84` Event.Data 不含媒体 |
| 小米凭据边界 | 通过 | `protocol/xiaomi.go:12-14,52-56` 账号由本地 go2rtc 配置，平台不存储不代理 |
| 隐私铁律例外 | 已知残余 | 与 `qa/SAFETY_REVIEW.md:166-169` 一致，属用户知情确认项，非缺陷 |

**隐私结论：通过。** 未发现任何真实凭据或数据外传路径。

---

## 3. 端点一致性核对（任务第 3 项）——问题集中区

交叉核对 `web/js/api.js:10-34` 的前端约定与 `core/internal/api/api.go:32-55` 的后端路由注册（v1.1 行号已按修复后代码校正）。

### 3.1 team-lead 特别点名的三个端点：均存在 ✅

| 端点 | 前端定义 | 后端实现 |
|---|---|---|
| `/safety/stop` | `web/js/api.js:31` | `api/api.go:49` 注册 → `:849` `handleSafetyStop` ✅ |
| `/safety/restore` | `web/js/api.js:32` | `api/api.go:50` 注册 → `:860` `handleSafetyRestore` ✅ |
| `/record/policies` | `web/js/api.js:25` | `api/api.go:42` 注册 → `:516` `handleRecordPolicies` dispatch ✅ |

### 3.2 v1.0 不一致项最终核对（v1.2：全部关闭）

前端 `web/js/api.js` 已重写：`:47` 默认 `demo=false`（演示需显式 `?demo=1`，见 `app.js:182`），`:83-116` `request()` 统一注入令牌与错误处理，`:123-132` `write()` 真实失败返回 `ok:false`+`error`+`status`（不再伪装成功）。以下逐条走码确认后端一一对应：

| v1.0 项 | 前端最终实现（文件:行号） | 后端实际（文件:行号） | v1.2 结论 |
|---|---|---|---|
| 阻断：无鉴权头 / 占位鉴权 | `api.js:8-9,60-62` token 存 localStorage；`:85-86` 注入 `Authorization: Bearer`；`:97-100` 401 调 `CH.auth.handleUnauthorized`；`auth.js:129-140` 真实调 `setup/login`、`POST /auth/session`；`:48-53,55-63` 清令牌+重新登录 | `api.go:34,48` setup/auth-session 端点；`:61-67` 其余接口 authRequired；`auth.go:134-150` Bearer 校验 | ✅ 已闭环 |
| 高：ptzStop 路径 | `api.js:20,249` `POST /ptz/{id}/stop`、`:21,250` `/ptz/stop` | `api.go:37` 路由、`:308-352` `handlePTZ`（`stop` 分支） | ✅ 对齐 |
| 高：audio 路径/字段 | `api.js:22,251` `POST /audio` body `{device_id,on}` | `api.go:39` 路由、`:378-412` `handleAudioAlias` 读 `device_id`/`on` | ✅ 对齐 |
| 高：talk 路径/字段 | `api.js:24,252-255` `POST /talk` body `{device_id,on,source}` | `api.go:41` 路由、`:413-461` `handleTalkAlias` 读 `device_id`/`action`/`on` | ✅ 对齐 |
| 高：ptz body 字段 | `api.js:19,240-248` `POST /devices/{id}/ptz` body `{direction,duration_ms,speed,source}`（`zoom_in/out`→`in/out`） | `api.go:36,279-307` `handleDevicePTZ` 读 `direction`/`duration`/`duration_ms`/`speed` | ✅ 对齐 |
| 高：settings 方法 | `api.js:177` `POST /settings` body `{record:{days,max_gb}}`；`:163-202` 按能力拆分到 safety/algorithms | `api.go:47,742-772` `handleSettings` GET/POST 读 `record.days`/`record.max_gb` | ✅ 对齐 |
| 高：events/rules 方法 | `api.js:257-260` `POST /events/rules` body `{rules,automation}`；`:204-211` 规则转 bool map | `api.go:46,701-741` `handleEventRules` GET/POST 读 `rules`/`automation` | ✅ 对齐 |
| 中：录像删除端点 | `api.js:27-30,275-278` `DELETE /recordings/<deviceId>/<file>`（逐段编码）；`app.js:23-35` ID=`device_id+'/'+name` | `api.go:44,668-698` `handleRecordingDelete`（管理员校验 + 路径穿越防护） | ✅ 对齐 |
| 低：字段映射 | `app.js:71-80` 读后端 `retention_days`/`max_bytes`/`used_bytes` 并换算 MB；`:82-90` 读 `ptz_enabled` 等 | `api.go:495-515` `policyView` 输出同名字段；`control/safety.go:30-37` 快照同名字段 | ✅ 对齐 |
| 低：`/health` 死配置 | 已移除 `health` 端点定义 | — | ✅ 已清理 |

**一致性结论（v1.2）**：前端鉴权为真实令牌流程，全部写操作端点、HTTP 方法、请求体字段名、响应映射与后端逐条一致。**BLOCK-01 已消除。** 16 个 JS `node --check` 全通过。唯一待办是真机端到端联调（需用户执行，见第 5 节）。

---

## 4. 分级问题清单

### 阻断（阻断交付）—— 无

- **BLOCK-01｜Web UI 与核心 REST 未联调通 —— ✅ 已关闭（v1.2 最终复核）**
  - 原 v1.0/v1.1 证据（无 Authorization 头、占位鉴权、端点/方法/字段不匹配）已全部消失。
  - 复核落地：`web/js/api.js:47` 默认真实模式、`:85-86` 注入 Bearer 令牌、`:97-100` 401 统一挑战；`web/js/auth.js:129-140` 真实 `setup/login`、`:48-63` 清令牌+重新登录；端点/方法/字段/映射逐条对齐后端（见 3.2 节核对表）。
  - 结论：阻断项清零，不再阻断交付。

### 高（v1.1：全部已修复关闭）

- **HIGH-01｜MQTT 出站绕过 egress 白名单 —— ✅ 已关闭**
  - 原证据：`api/mqtt.go` 曾用 `net.DialTimeout` 直连 broker。
  - 复核落地：`api/mqtt.go:45-46` `MQTTPublisher.dialer` 字段、`:53-59` `NewPublisher` 强制要求非 nil dialer（否则报错拒绝构造）、`:118-125` `connect()` 走 `p.dialer(...)`；`cmd/camera-hub/main.go:60-64` 由 `control.NewEgressDialer` 构造并注入，与 HTTP 共用同一白名单。
  - 测试佐证：`control/egress_test.go:10,22` 覆盖非白名单拒绝与占位符忽略。
- **HIGH-02｜未实测构建、无自动化测试 —— ✅ 已关闭**
  - 复核落地：Go 1.23.4 实测 `go build ./...`（exit 0）、`go test ./...`（exit 0）；6 个 `_test.go` / 14 用例。两个真实编译错误（audio.go 缺 `time` import、ptz.go 循环变量未用）已修复并经构建验证。详见第 0 节。
- **HIGH-03｜小米转码额度只增不减 —— ✅ 已关闭**
  - 原证据：额度占用后无归还路径。
  - 复核落地：`protocol/xiaomi.go:24` 新增 `mu sync.Mutex`、`:63-71` `StreamURL` 加锁占用、`:90-99` `Close()` 归还额度并复位 `reservedSlot`；`protocol/protocol.go:30-34` 新增 `Closer` 接口；`api/hub.go:274-278` `DeleteDevice` 与 `:394-399` `Close()` 均对适配器调用 `closer.Close()`。
  - 测试佐证：`protocol/xiaomi_test.go:14` `TestXiaomiTranscodeSlotReleased`、`:55` `TestTranscodeLimiterCapacity`。

### 中（v1.1：后端侧三项已修复关闭）

- **MED-01｜录像保留循环未按设备 Enabled/录像开关过滤 —— ✅ 已关闭**
  - 复核落地：`record/retention.go:158-160` 新增 `!safety.RecordEnabled()` 时 `continue`、`:163-165` 新增 `!plan.Enabled` 时 `continue`。
- **MED-02｜`token_file` 占位符无回退 —— ✅ 已关闭**
  - 复核落地：`api/auth.go:42-46` 对空值或 `<` 前缀回退到 `auth_tokens.json`；单测 `api/auth_test.go:35` `TestTokenFilePlaceholderFallback` 覆盖。
- **MED-03｜前端写失败伪装成功 —— ✅ 已关闭（v1.2）**
  - 复核落地：`web/js/api.js:123-132` `write()` 真实模式失败返回 `{ok:false, demo:false, error, status}`；`:163-202` `saveSettings` 汇总失败项并置 `ok:false`。
  - 调用点核验：safety.js:41,75、ptz.js:125,153,203,219、preview.js:126,167,214、devices.js:131、events.js:85、baby.js:92,109、recording.js:165,185,243,263,296、settings.js:120 均检查 `res.ok` 并向用户提示；`app.js:110-116` 后端连接失败提示"操作未生效"且不再静默切演示。
- **MED-04｜录像单条删除端点缺失 —— ✅ 已关闭（v1.1 新增复核项，v1.2 前端对接复核）**
  - 复核落地：`api/api.go:44` 注册 `/api/v1/recordings/`、`:668-698` `handleRecordingDelete` 含管理员校验、`:683-687` 路径穿越防护、`:688-696` 拒绝目录并删除；前端 `api.js:27-30,275-278` 逐段编码路径、`app.js:23-35` ID 映射为 `<deviceId>/<file>`，`recording.js:295-304` 检查 `res.ok`。

### 低（建议，不阻断）

- **LOW-01**：`web/js/api.js` 原 `/health` 死配置已在 v1.2 前端重写中移除 —— ✅ 已清理。
- **LOW-02**：`core/internal/model/yaml.go:9-12` 自研 YAML 子集解析器不支持锚点/块标量等；`config.example.yaml` 已规避，但用户扩展配置时易踩坑，建议在 README 注明支持的语法子集。
- **LOW-03**：`PROJECT_SNAPSHOT.md:22` 提及 `web/` 含 `package.json`，实际 `web/` 无 `package.json`、无 `node-red-flows/` 交付物；若非计划内则建议更新快照以免误导。

---

## 5. 最终验证清单与结论（v1.2）

| 项 | 最终状态 |
|---|---|
| 7 项安全阻断 | 逐条打开代码确认真实落地，非声明式；安全层面可放行 |
| 凭据/隐私 | 通过，无真值、无外传路径 |
| 构建 | 已实测（Go 1.23.4）：`go build ./...` 与 `go test ./...` 全绿，14 用例通过 |
| HIGH-01/02/03、MED-01/02/03/04 | 全部复核真实落地并关闭（逐文件打开确认，非仅看声明） |
| 鉴权闭环 | 通过：真实令牌 setup/login、Bearer 注入、401 挑战、localStorage、清令牌重登 |
| 端点/方法/字段/映射一致性 | 通过：ptz/ptzStop/audio/talk/settings/events-rules/录像删除逐条对齐后端 |
| 安全约束保持 | 通过：一键安全停、默认静音、按压式云台、PTT 对讲、婴儿免责声明均在 |
| 前端语法 | 16 个 JS `node --check` 全通过 |
| **是否阻断交付** | **否 —— 通过交付（BLOCK-01 已消除）** |

**最终验证清单（已完成，审查师侧）**：
1. ✅ `go build ./...`（exit 0）、`go test ./...`（exit 0，14 用例）
2. ✅ 7 项安全阻断代码路径逐条核验
3. ✅ 全仓凭据/IP/MAC/令牌真值扫描、配置占位符、无云端外传
4. ✅ 6 项高危/中危修复 + 录像删除端点逐文件复核
5. ✅ BLOCK-01：鉴权闭环、端点/方法/字段逐条对照、录像映射、MED-03 失败可见性
6. ✅ 五项安全约束前端保持、16 个 JS 语法校验

**仍需用户执行的最后一步（审查师无法代替）**：
- **真机端到端联调**：在部署环境启动核心 + Web UI，用 README 验证步骤实测一次完整链路：首启设置管理员令牌 → 登录 → 加载设备列表 → 云台单次动作（按压/松开）→ 对讲麦克按压/松开 → 一键安全停/恢复 → 录像启停与单条删除。此步依赖真实摄像头与网络环境，属用户验收项，不影响本次"通过交付"的代码质量结论。
- 真机联调中若发现与本报告契约不符的现象，请回传具体接口与响应，审查师复开 BLOCK。

**遗留低优先级建议**：LOW-02（YAML 子集在 README 注明）、LOW-03（快照与 web 目录产物对齐），不阻断交付，可后续迭代。

本报告只做审查与上报，未修改任何代码或配置（本轮仅更新 `qa/QA_REPORT.md`）。
