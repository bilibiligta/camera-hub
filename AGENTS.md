# 项目协作说明

## 工作区与权限

- 以当前项目根目录为工作区。本机记忆文件不提交，新会话应先检查此文件、`git status`、`docs/PROJECT_MEMORY.md` 和 `docs/REQUIREMENTS.md`。
- 只读写 Camera Hub 项目和本文件明确提到的 Go 工具链/代理配置。不得整理、删除或改动其他电脑文件。
- `.tools/`、构建缓存、测试日志和临时 HAOS staging 不提交，迁移时保留离线模块缓存。它们可从源代码重建。用户已有非项目文件保持原样。
- 不在对话、提交信息、日志或文档中展示设备密码、令牌、私有地址凭据或流 URL。文档中只记路径、流程和变量名，不写秘密值。

## 多 Agent 并发协作

- 主 Agent 负责拆分任务、确定文件边界、合并验证、版本管理和 GitHub 发布。
- GB28181 Agent 负责 `core/internal/gb28181/` 与 `core/third_party/gb28181-go/` 的 GB 分析和测试。
- ONVIF Agent 负责 ONVIF 适配器、发现、事件、录像与设备地址兼容性相关代码。
- Recording/HA Agent 负责录像、HA 集成、实体、卡片及婴儿本地分析任务。
- 单次任务先声明文件范围。并行 Agent 不得同时修改同一文件。跨范围修改先告知主 Agent，避免覆盖。
- Agent 先给主 Agent 可复核的发现和测试结果。主 Agent 统一核对 `git diff`，运行集成回归并负责提交/发布。
- 任何 Agent 开始时先检查 Git 状态和文档，发现已有未提交改动时不得重置、覆盖或 stash 用户改动。

## 构建与发布

- Go 1.26.6 工具链位置见本地 docs/PROJECT_MEMORY.md。
- `deploy/sync-haos.cjs` 固定使用当前仓库 `.tools/go` 和 `.tools/gocache` 离线构建，需先设置上面的 Go `PATH`。当前工作区已迁入必需 Go module cache，且 `--check` 通过。直接运行 Go 测试时，`GOPATH` 可设置为当前仓库 `.tools/go`，`GOCACHE` 可设置为当前仓库 `.tools/gocache`，并设 `GOTOOLCHAIN=local`。设置应限于当前构建进程。
- 修改 Go、前端或加载项时，按需运行测试，并用 `node deploy/sync-haos.cjs --write` 同步 HAOS，再用 `node deploy/sync-haos.cjs --check` 验证双架构与资源一致性。
- 用户已授权直接更新 `main`，发布 GitHub Release，并同步 HAOS。发布前检查工作树和差异，确认版本号/变更日志/HAOS 副本一致。发布后核验 `main`、tag 和非草稿 Release。
- GitHub push 直连失败时，按 `docs/PROJECT_MEMORY.md` 使用用户电脑已有本地代理链路重试。代理凭据仅可通过本机已有安全配置读取，禁止写入仓库或输出到日志。

## 真机操作

- 用户允许在其测试摄像机上进行验证，并要求测试结束恢复改动前的设置。保存恢复快照后才可改摄像机配置，结束后恢复并核对。
- 读取应用/设备日志无需额外确认。会改变配置、固件或数据的动作须按用户授权范围操作。
- 浏览器仅使用 Codex 内置浏览器。测试失败需记录明确错误层级，区分 SIP 信令、RTP、设备能力和浏览器问题。

## 记忆维护

- 对话新增/修订需求、已验证结果、阻塞和发布记录时，更新 `docs/REQUIREMENTS.md` 或 `docs/PROJECT_MEMORY.md`。
- 需求文档只将已通过的代码/自动化验证称为“已实现”。设备、HAOS 和部署实测情况单独标注。
