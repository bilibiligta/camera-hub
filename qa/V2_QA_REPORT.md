# camera-hub V2 质量终审报告（Phase 3）

| 项目 | 内容 |
| --- | --- |
| 审查角色 | 质量与代码审查师（柯明察） |
| 审查对象 | camera-hub V2 前后端改造 |
| 权威目录 | 后端 `core/`（仓库根）、前端 `web/`（仓库根） |
| 构建工具 | `D:/Agent-data/workbuddy/HA/.tools/go/bin/go.exe`（go1.23.4 windows/amd64） |
| 审查方式 | 真实构建/测试/静态检查 + 逐文件核对，不采纳口头"已完成" |
| 结论 | **通过（非阻断）**：阻断 0 / 高 0 / 中 2 / 低 3 |

> **敏感内容约束声明**：用户已明确拒绝把 `core/internal/api/auth.go` 与 `core/internal/api/auth_test.go` 的内容分享给模型。本次终审**未打开、未读取、未 grep、未复述**这两个文件的任何内容，也未据此推断实现细节；与认证相关的结论**仅依据 `go build` / `go test` / `go vet` 的行为结果与测试项名称**得出。下方所有认证条目均遵守此约束。

---

## 一、真实构建与测试（prove it works）

在 `core/` 目录执行，全部命令退出码为 0：

| 命令 | 结果 | 说明 |
| --- | --- | --- |
| `go build ./...` | EXIT 0 | 全包编译通过，无编译错误 |
| `go vet ./...` | EXIT 0 | 静态检查通过，无告警 |
| `go test ./... -v -count=1` | EXIT 0 | 全部测试通过，无缓存复用 |

测试包结果汇总：`internal/algorithm`、`internal/api`、`internal/control`、`internal/protocol` 均 `ok`；`cmd/camera-hub`、`internal/model`、`internal/record` 无测试文件。

**认证相关测试项（仅列名称与通过状态，不涉及内容）**：

| 测试项 | 结果 |
| --- | --- |
| `TestSetupAdminAccount` | PASS |
| `TestAccountFileNoPlaintext` | PASS |
| `TestPBKDF2Deterministic` | PASS |
| `TestLoginAndSession` | PASS |
| `TestLoginUnifiedError` | PASS |
| `TestLoginLockout` | PASS |
| `TestSessionAbsoluteAndIdleTimeout`（含 `absolute` / `idle` 子项） | PASS |

**安全行为相关测试项**：`TestBabyCryReminderOnly`、`TestReminderCooldown`、`TestPTZRequiresHumanSession`、`TestTalkRequiresHumanSession`、`TestEgressRejectsNonAllowlistedAddress`、`TestEgressPlaceholderIgnored`、`TestColdStartSafetyState`、`TestSafetyStopLatches`、`TestRequireHumanSessionRejectsMissing`、`TestDeviceCRUDAndPersistence`、`TestDeviceWriteRequiresAdmin`、`TestSettingsRecordingPath`、`TestAlgorithmConfig`、`TestXiaomiTranscodeSlotReleased`、`TestTranscodeLimiterCapacity` —— 全部 PASS。

**判定**：构建与测试层面"能工作"已证实；认证实现按用户约束以行为验证为准，不评价其内容。

---

## 二、安全 8 项阻断复核

### SEC-ACT-01 执行器仅人工会话 —— 通过

- 鉴权中间件 `core/internal/api/api.go:62-76` 把已鉴权用户包装为 `HumanSession`（`:73`），自动化/算法事件路径不经过该中间件，拿不到人工会话。
- 全部执行器入口均先过 `requireAdmin`（内部调用 `RequireHumanSession`）：`api.go:289`（device PTZ）、`:322`（PTZ）、`:367/:392`（audio）、`:427/:472`（talk）、`:599`（record）、`:716`（event rules）、`:910`（safety）。
- 控制层二次校验：`control/ptz.go:47`（Move）、`:136`（Stop）、`:148`（StopAll）；`control/talk.go:56`（Start）、`:104`（Stop）；`control/audio.go:34`（Set）；`record/recorder.go:104`（Start）、`:205`（Stop）。
- `RequireHumanSession` 实现 `control/session.go:47-59`：缺失/非 admin/超过 5 分钟一律拒绝，无旁路。
- 客户端 `source` 字段被显式忽略：`api.go:304`（`_ = body.Source`）、`api.go:442`（`_ = body.Source`）。
- 算法路径结构性隔离：`algorithm/algorithm.go:1-4` 明确不持有执行器引用；`algorithm/reminder.go:12-14` 不 import 执行器类型；全仓调用点扫描显示 `.Move(`/`.Start(`/`.Set(` 等仅出现在 `api.go`、`hub.go` 安全停路径与测试中。
- **结论**：阻断项已闭环。

### SEC-ACT-02 冷启动全 false —— 通过

- `control/safety.go:40-42` `NewSafetyState()` 返回零值结构体，五个开关与 `stopLatched` 默认 false；getter 均为 `!stopLatched && enabled`（`:44-91`）。
- Audio 每设备状态 `control/audio.go:24-30` 初始化为空 map，默认静音；`Enabled()`（`:57-61`）默认 false。
- `config.example.yaml` 全文无"启动自动启用执行器"开关；`model/config.go:191-213` 默认配置不启用任何执行器。
- 构造期不调用执行器：`api/hub.go:62-64` 注释与实现一致；退出时先 `SafetyStop`（`cmd/camera-hub/main.go:110-112`）。
- 行为验证：`TestColdStartSafetyState` PASS。

### AUTH-01 / AUTH-04 / AUTH-07 —— 行为验证通过（不读内容）

- `go build ./...`、`go vet ./...`、`go test ./... -count=1` 全部 EXIT 0。
- 认证测试项齐全且全 PASS（见上表）：账号设置、无明文落盘、密码派生确定性、登录与会话、统一错误文案、登录锁定、会话绝对/空闲超时。
- **结论**：按用户约束，测试通过即视为实现有效；本报告不贴任何源码片段、不描述实现细节。

### SEC-PRIV-02 数据不出本地、无云上传路径 —— 通过

- `control/egress.go:16-33` 默认仅允许回环与 RFC1918 私网（含本地链路段），`:66-94` 出站前先解析域名再逐个校验，任一解析结果不在白名单即整体拒绝，防 DNS 绕过；`:107-119` 固定超时。
- 所有出站 HTTP 走同一客户端：`api/hub.go:68-72`（go2rtc）、`api/mqtt.go:45-46,53-59,118-125`（MQTT broker 强制使用白名单 dialer，未启用时 `NoopPublisher` 零出站，`:31-35`）。
- 全仓 `core/` 扫描未发现任何云上传/OSS/S3/公网 webhook 端点；命中的 URL 均为 ONVIF/SOAP 标准 XML 命名空间（`protocol/onvif.go:62-67,105-108,334-335`）。
- `config.example.yaml:2-3,17-19,74-76` 明示凭据仅环境变量注入、出站白名单可追加且示例为占位符。
- **结论**：阻断项已闭环。

### SEC-WAF-02 平台故障不影响本地摄像头 —— 通过（声明一致）

- 代码声明：`cmd/camera-hub/main.go:2-3`；`api/hub.go:278-279` 离线设备仍可保存配置，不影响摄像头本地可用性；`web/js/views/preview.js:139` 断网时本地流与本地录像继续。
- 文档声明：`README.md:5,71`；`docs/TROUBLESHOOTING.md:139-142`。
- UI 声明：`web/js/safety.js:40`、`web/js/views/settings.js:54`。
- 四处（代码/文档/UI/配置示例 `config.example.yaml:4`）表述一致。

### SEC-BABY-01 算法事件仅提醒 —— 通过

- 后端拒绝非 notify：`api.go:965-968` 对非法 action 返回 400；`api/hub.go:520-522` 二次校验；`model/config.go:49-50` `ValidAlgorithmAction` 仅接受 `notify`；`:38-47` `NormalizeAlgorithm` 把非法动作回退为 notify。
- 提醒链路无执行器：`algorithm/reminder.go:52-76` 事件只进 `ReminderSink`；`:30-32` 文案含"请人工查看确认""非安全保证""不可无人值守依赖"。
- UI 无执行器选项：`web/js/views/baby.js:71-73` 事件动作 `readonly` 且恒为 notify；`:28-31` 明确不会驱动云台/对讲/发声。
- 免责声明常驻：`web/js/views/baby.js:19-26`（不可关闭的 `baby-disclaimer`）、`:76-77`；`web/js/views/events.js:62-64`。
- 行为验证：`TestBabyCryReminderOnly`、`TestAlgorithmConfig` PASS。

### M-02 静音落后端 —— 通过

- 后端状态：`control/audio.go:15-21` 每设备状态 map（默认 false）、`Set()` `:32-54` 更新状态、`Enabled()` `:56-61` 回读；`api/hub.go:216,231` 把 `audio_enabled` 注入 GET /devices 视图；`model/model.go:66-68` 定义该字段。
- 前端调用：`web/js/api.js:317` `audio(id,on)` 调 `POST /api/v1/audio`（`device_id`/`on`），`:282` 提供 `loadDevices` 回读通道。
- 回读而非乐观更新：`web/js/app.js:40-70` 成功后重新 `loadDevices()`，`:62` 以 `raw.audio_enabled` 为准；`:21-22` 默认静音。
- UI 入口：`web/js/views/preview.js:55-60,358-363`、`web/js/views/devices.js:49-50,297-299`。
- **结论**：非 localStorage 装饰，闭环成立。

### SEC-CRED-01 凭据 0600/0700、不写日志、API 掩码、写入需 admin —— 通过

- 权限：`api/devices_store.go:123-136` 父目录 `MkdirAll(...,0700)`、临时文件 `WriteFile(...,0600)`、末尾 `Chmod(...,0600)`；`api/settings_store.go:66-79` 同样 0700/0600。
- 不写日志：`devices_store.go` / `settings_store.go` 全文无日志调用；`api/hub.go:25-27` 注释明确凭据不上传、不写日志。
- API 掩码：`Hub.Devices()`（`api/hub.go:210-220`）/`Device()`（`:223-233`）返回 `model.Device`（`model/model.go:58-69`），该视图**不含任何密码/凭据字段**；编辑表单凭据留空保留原值（`api/hub.go:320-343`、`web/js/views/devices.js:141-143`）。
- 写入需 admin：`api.go:170,227,244`（设备 CRUD）、`:756`（settings）、`:951`（algorithms）、`:910`（safety）、`:682`（录像删除）均 `requireAdmin`； Hub 层再次校验（`api/hub.go:257,308,362,488,517`）。
- 行为验证：`TestDeviceWriteRequiresAdmin`、`TestAccountFileNoPlaintext` PASS。

---

## 三、前后端端点一致性交叉核对

前端来源 `web/js/api.js:13-48`，后端来源 `core/internal/api/api.go:32-57`。

| 端点 | 前端（方法/字段） | 后端（方法/字段） | 结论 |
| --- | --- | --- | --- |
| `/setup` | POST `username,password`（api.js:155-157） | POST `username,password`（api.go:137-159） | 一致 |
| `/auth/session` | GET 会话查询 / POST `username,password,token`（:146-171） | GET 返回 `authenticated,role,user_id` / POST 返回 `authenticated,role,token,user_id`（:783-819） | 一致 |
| `/auth/logout` | POST（:159-162） | POST（:822-832） | 一致 |
| `/devices` | GET / POST（:278,289） | GET / POST（:165-190） | 一致 |
| `/devices/{id}` | PUT / DELETE（:290-291） | GET / PUT / DELETE（:192-256） | 一致（前端未用 GET 单项，非缺陷） |
| `/devices/{id}/stream` | GET `?profile=`（:19-21） | GET `profile=main\|sub`（:259-284） | 一致 |
| `/devices/{id}/ptz` | POST `direction,duration_ms,speed,source`（:306-314） | POST `direction,duration,duration_ms,speed,source`（:288-315） | 一致 |
| `/ptz/{id}/stop`、`/ptz/stop` | POST（:315-316） | POST（:333-349） | 一致 |
| `/audio`、`/audio/{id}` | POST `device_id,on`（:317,387-418） | POST `device_id\|id,on`（:386-418） | 一致 |
| `/talk`、`/talk/{id}` | POST `device_id,on,source`（:318-321） | POST/DELETE（:420-493） | 一致 |
| `/recordings` | GET / DELETE 逐段编码路径（:29-33,281,342-345） | GET / DELETE + 路径穿越防护（:661-707） | 一致 |
| `/record/policies` | GET / PUT `{id}`（:283,335-341） | GET / PUT `{id}`（:524-539,614-622） | 一致 |
| `/record/storage` | GET，UI 读 `usedGB/quotaGB`（:282） | GET，返回 `used_bytes/quota_bytes/file_count`（retention.go:61-65） | **字段不一致，见中-01** |
| `/record/plans/{id}` | PUT（:328-334） | GET/POST/PUT（:581-596,623-627） | 一致（星期时段仅本机偏好，UI 已明示 recording.js:249-250） |
| `/algorithms` | GET / POST `enabled,model,confidence,action=notify`（:253-260,286） | GET / POST 同名字段 + 非 notify 400（:946-983） | 一致 |
| `/settings` | GET / POST `record.days,record.max_gb,recording_path`（:182-222,280） | GET / POST 同名字段（:751-779） | 一致 |
| `/events`、`/events/rules` | GET(SSE) / GET+POST `rules,automation`（:279,285,324-327） | GET(SSE) / GET+POST（:834-865,709-749） | 一致 |
| `/safety` | POST `key,enabled`（:174-180,190,293-302） | POST `key,enabled`（:905-944） | 一致 |
| `/safety/status` | GET（:284） | GET（:867-873） | 一致 |
| `/safety/stop` | POST（:304） | POST，任意已鉴权用户可调用（:875-885） | 一致 |
| `/safety/restore` | POST（:305） | POST，需 admin（:887-903） | 一致 |

---

## 四、凭据与隐私审计

| 审计项 | 结果 |
| --- | --- |
| 真实 IP / 公网地址 | 未发现真实公网地址。命中项仅为回环地址（本地服务默认监听与自检命令）、RFC1918 私网段（出站白名单默认值）、RFC 5737 文档示例地址（`control/egress_test.go:15`，用于验证拒绝路径）。 |
| MAC 地址 | 未发现（全仓正则扫描无命中）。 |
| 真实账号 / 密码 / 令牌 | 未发现。示例中 `mqtt_password`/`xiaomi_password` 的 `str` 命中来自 HAOS 加载项 `schema` 的**类型声明**（`deploy/haos-addon/config.yaml:58-69`），`options` 段全为空值（`:42-56`），不是凭据真值。 |
| 设备 ID 真值 | 未发现。演示数据统一为 `device-YOUR_*` 占位（`web/js/store.js:22-48`）。 |
| `config.example.yaml` | 全文占位符/默认值，凭据用 `${ENV_VAR}`（`:47`），无真实值。 |
| 云端上传路径 | 无。出站统一受白名单约束（本节 SEC-PRIV-02）。 |
| 忽略规则 | 根 `.gitignore` 排除 `.env`/`config.yaml`；新增 `core/.gitignore` 排除 `devices.json`/`settings.json`/`auth_users.json` 及临时文件，避免凭据入库。 |
| auth 两文件元数据级检查 | 遵守约束，未读取内容；仅以构建/测试行为验证，报告不涉及其值。 |

---

## 五、功能完整性抽查

| 抽查项 | 证据 | 结论 |
| --- | --- | --- |
| 设备 CRUD 端到端 | 表单 `web/js/views/devices.js:147-236` → `CH.api.createDevice/updateDevice/deleteDevice`（api.js:289-291）→ `Hub.AddDevice/UpdateDevice/DeleteDevice`（hub.go:256-387）→ `deviceStore.save`（devices_store.go:113-137）→ `reloadDevices()` GET 回显（devices.js:257-271） | 通过 |
| 云台整合进 preview、独立页删除 | `web/js/views/preview.js:74-100` 内嵌云台面板；`index.html:43-77` 无 ptz 导航；`git status` 显示 `D web/js/views/ptz.js` | 通过 |
| 算法配置仅 notify | baby.js:71-73 readonly；api.js:253-259 恒定 notify；api.go:965-968 拒绝非 notify | 通过 |
| `recording_path` 可配置 | settings.js:58-71,208-214；api.js:201-211；api.go:765-775；hub.go:487-512 即时 SetDir + 持久化 | 通过 |
| 顶栏无安全停/静音按钮 | `index.html:34-37` 仅主题切换与登录入口；安全停/恢复仅管理员在设置页（settings.js:39-56,226-229） | 通过 |
| 用户名密码登录 | `auth.js:106-178` 用户名/密码弹窗与统一错误文案；`api.js:145-171`；后端 setup/session/logout 路由齐备 | 通过 |

---

## 六、问题清单（按严重度）

### 阻断 / 高：**无**

8 项安全阻断均已核实落地，构建与测试全绿。无"阻断交付"项。

### 中-01　`/record/storage` 后端字段与前端读取字段不一致，存储占用显示演示假值

- 位置：后端 `core/internal/record/retention.go:61-65` 返回 `used_bytes` / `quota_bytes` / `file_count`；前端 `web/js/app.js:132-134` 仅做 `Object.assign` 未做字段映射；`web/js/views/recording.js:102` 读取 `s.storage.usedGB` / `s.storage.quotaGB`；`web/js/store.js:130-136` 这两个字段的演示默认值为 `126.4` / `256`。
- 现象：连接真实后端后，"后端汇总"仍显示演示值 `126.4 GB / 256 GB`，真实占用与配额被追加的 `used_bytes`/`quota_bytes` 覆盖不到，用户被误导。
- 修复建议：在 `web/js/app.js` 的 storage 映射处补 `usedGB = used_bytes/1024/1024/1024`、`quotaGB = quota_bytes/1024/1024/1024`（或前端直接改读 `used_bytes`/`quota_bytes` 并调整 `recording.js:102`），并补一条字段一致性测试。

### 中-02　"恢复安全默认"后管理员刷新页面会静默重新打开云台/声音闸门

- 位置：`web/js/app.js:179-183` 在 `isAdmin() && !safetyStopped` 时调用 `api.enableActuatorGates()`；`web/js/api.js:293-302` 对 `/safety` 发 `key=ptz` 与 `key=audio` 的 `enabled:true`；后端 `core/internal/api/hub.go:889-903` 的 `ResetToDefaults` 明确把所有开关置 false，`web/js/safety.js:83-89` 也向用户提示"执行器仍停用，需逐项手动启用"。
- 现象：`/safety/restore` 后若管理员会话仍在并刷新页面，`ptz` / `audio` 闸门被自动重新置 true，与"恢复后仍保持停用、需逐项启用"的承诺不一致。物理动作仍需人工按压、设备静音状态也不会自动打开，故不构成越权动作，但削弱了安全恢复的可预期性。
- 修复建议：后端持久化"恢复后未显式启用"标记，或前端仅在首启/首次登录后打开闸门（一次性），并在 restore 后不再调用 `enableActuatorGates`；或把 ptz/audio 开关补回设置页由管理员显式启用。

### 低-01　设备页文案声称凭据"加密保存"，实际为明文 JSON + 0600

- 位置：`web/js/views/devices.js:107`、`:164` 写"由后端加密保存在本机 /data"；实际 `core/internal/api/devices_store.go:119-136` 为 `json.MarshalIndent` 明文写入（权限 0600/0700）。
- 建议：文案改为"以 0600 权限保存在本机 /data"，或后端真正引入静态加密；避免安全承诺失真。

### 低-02　故障排查文档仍指向已移除的首页"一键安全停"

- 位置：`docs/TROUBLESHOOTING.md:135` 写"Web UI 首页「一键安全停」"；实际按钮仅存在于设置页（`web/js/views/settings.js:46-49`），`index.html:34-37` 顶栏无此按钮。
- 建议：更新为"设置页 → 安全与恢复 → 停用所有执行器"。

### 低-03　仓库内存在未跟踪的旧版 `camera_hub/` 副本

- 位置：`git status` 显示 `?? camera_hub/`，其中 `camera_hub/core/internal/...` 为旧版代码（如 `model/config.go` 行号与权威 `core/` 不一致，默认监听字段位置不同）。
- 说明：按主理人约定根目录 `core/`、`web/` 为权威，该副本不参与本次交付；但因同类源码并存，存在误用旧版打包的风险。
- 建议：交付前确认打包脚本只引用根目录 `core/`、`web/`，并清理或归档该未跟踪目录。

---

## 七、复核闭环与结论

- 已复核项：SEC-ACT-01、SEC-ACT-02、AUTH-01/04/07（行为验证）、SEC-PRIV-02、SEC-WAF-02、SEC-BABY-01、M-02、SEC-CRED-01 —— **8/8 通过**。
- 构建/测试/vet —— **全绿**，无静默失败。
- 端点一致性 —— 21 类路由中 20 类方法与字段一致，1 类（`/record/storage`）字段不一致（中-01）。
- 未闭环阻断项：**无**。中/低项均为可用性与文案一致性问题，不影响安全阻断项成立。
- **最终意见：V2 可以交付（非阻断）**；建议在下个迭代优先处理中-01、中-02，再顺手清理三条低优先级项。
