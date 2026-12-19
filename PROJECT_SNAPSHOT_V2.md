# Project Snapshot V2 — camera-hub 产品重构

用户语言：中文；代码标识符、路径、端点英文。所有产出落盘，不含任何真实凭据/地址。

## 背景
V1 已在 HAOS 加载项跑通，但用户反馈产品形态问题，需重构。用户已明确决策：
- 认证：改为**用户名密码标准登录**（不是令牌、不是去掉认证）
- 一键安全停：去掉，但**保留"执行器仅人工操作"底层约束**（自动化/算法事件绝不可驱动云台/对讲）
- 设备凭据：本地存储（HA 加载项 /data），确认可以
- 其余按清单做

## 源码权威位置（重要）
- **后端 Go 权威源码**：`D:/Agent-data/workbuddy/HA/camera-hub/core/`（根目录 core/）
- **前端权威源码**：`D:/Agent-data/workbuddy/HA/camera-hub/web/`（根目录 web/）
- `camera_hub/core/` 与 `camera_hub/web/` 是构建上下文副本，**主理人最终同步**；成员只改权威目录，不碰 camera_hub/ 副本
- 预编译二进制 `camera_hub/bin/` 由主理人在成员改完后端后重新交叉编译

## V2 改造清单（用户 6 点诉求）
1. **设备 CRUD**：后端新增 POST/PUT/DELETE `/api/v1/devices`；前端设备页加"添加/编辑/删除"表单，支持四类协议（gb28181/rtsp/onvif/xiaomi）字段；凭据本地存 /data，不上传。去掉"占位符"提示与演示设备，改为真实设备列表。
2. **云台整合进预览**：把 ptz 面板移到 preview 页实时画面下方；删除独立云台页；去掉"默认关闭云台"开关（保留按压式、时长上限、冷却等安全约束）。
3. **婴儿监测/算法配置**：算法页增加配置项——启用/禁用、模型选择（预留可插拔）、置信度阈值、事件动作（仅提醒）；明确"仅提醒非安全保证"。
4. **录像存储位置可配**：设置页增加 recording_path 可修改（配合已有 per-device 保留天数/容量策略），保存到后端配置。
5. **去掉一键安全停/一键静音按钮**：顶栏移除这两个按钮；设备默认静音；preview 页每设备喇叭图标切换静音。保留底层执行器人工约束（SEC-ACT-01）。
6. **认证改用户名密码**：后端 auth.go 从令牌改为用户名+密码哈希存储（bcrypt 或 SHA256+salt，零第三方依赖优先）；API /setup 改为设管理员账号（用户名+密码），/auth/session 改为用户名密码校验；前端登录弹窗改用户名密码字段；去掉"校验码/令牌"说法。

## 安全闸门
- 命中执行器（云台/对讲）。用户已确认去掉一键安全停，但保留底层人工约束。
- Phase 1 派 member-safety-reviewer 重新评估：去掉 UI 安全停后的风险与缓解（按压式、时长上限、默认静音、仅人工、无算法驱动）。

## 模块归属（成员只写自己目录）
- `core/` → member-connectivity-developer（后端 API + 认证 + 配置模型）
- `web/` → member-dashboard-designer（全部前端改造）
- `qa/V2_SAFETY_REVIEW.md` → member-safety-reviewer
- `qa/V2_QA_REPORT.md` → member-quality-inspector（终审）
- `docs/`、`README.md` → member-docs-researcher（更新说明）
- 二进制重编译 + GitHub 同步 + 加载项版本 bump → 主理人

## 验收
- Go 代码 `go build ./...` + `go test ./...` 通过（用便携 Go 实测）
- 前端 JS node --check 通过
- 前后端端点一致、无凭据泄露
- 用户重装加载项后可：添加自己的设备、预览页看画面+云台、配置算法/存储、用户名密码登录、无安全停/静音按钮
