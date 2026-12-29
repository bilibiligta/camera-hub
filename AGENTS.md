# 项目协作说明

## 工作区与权限

- 先看 `docs/REQUIREMENTS.md` 顶部及 U15–U18。平台分析区别于设备原生上报。联动常开，持续优先，定时窗内优先，窗外按事件，长事件单段最多 30 分钟，默认事件录像前后合计 5 分钟。白天可按授权真机测试，夜间限制仍有效。

- 每次启动和压缩恢复必须核对 `docs/REQUIREMENTS.md` 顶部的 2026-12-27 确认项、需求历史 U08 起的修订及本机同日原件。以 v1.7.30 的已知可用对讲和多设备预览为回归基线，逐项对比实际链路。未经用户修订不得移除旧能力。夜间只有在保存设备快照并能确认设备音量很低时才可实机发声，否则只做无声检查。测试后恢复并核对。精简输出和重复验证，保留有效证据。

- 主 Agent 和每一个子 Agent 在新会话、交接或上下文压缩后，先在仓库根目录运行 `node deploy/check-requirements.cjs --local`，然后重新读 `docs/REQUIREMENTS_HISTORY.md`、本机 `docs/local-requirements/` 的原附件和全部补充原话。迁移环境如无私有资料，以不带 `--local` 的命令核验脱敏基准，明确记录缺失，不能宣称已核对原话。原话不得推送、打包或写入日志。不得把摘要、开发默认值或历史实现改写成用户的要求。

- 以当前项目根目录为工作区。本机记忆文件不提交。每次新会话、交接或上下文压缩后，先重新读取本文件，运行 `git status --short --branch`、`git log -1 --oneline --decorate`，再读 `docs/PRODUCT_REQUIREMENTS.md`、`docs/REQUIREMENTS.md`、`docs/DEVELOPMENT_PROGRESS.md`、`docs/REAL_DEVICE_TODO.md` 及本机已有的 `docs/PROJECT_MEMORY.md`。以工作树、代码和验证记录核对进展，不能从历史摘要或版本号推断验收通过。
- 用户最近一次明确表述优先。新要求只替换冲突条款，保留其他目标和未完成项。基准见 `docs/PRODUCT_REQUIREMENTS.md`。每次调整先核对按设备、按事件优先使用原生告警的资源约束、录像默认前后合计 5 分钟，以及本地算法范围。婴儿姿态识别已取消。
- 2026-12-25 补充要求适用于所有 Agent。先找成熟开源项目并核对原始源码、许可证、维护和低功耗部署成本。能复用的优先用依赖或按许可证移植，记录版本、出处、改动与验证，不重复编写已有的协议栈、编解码器或模型运行时。只有确有缺口才自行实现必要的适配。
- go2rtc 仅保留在合适的设备路径（当前为小米）。RTSP、水星 ONVIF、GB28181、雄迈 XM 须验证禁用 go2rtc 时预览、监听、对讲、广播、录像、回放、本地分析和 HA 的实际媒体路径。首选路由字段或界面标签不能证明已解耦。不得把设备凭据传入客户端、进程参数或日志。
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
- 必须实际并行开展开发和测试。每轮记录分工、同时执行的证据、改动或发现、独立复测和下一项。任务受理、启动、失败命令、模拟角色或同时运行几个测试都不算完成协作。协作故障要说明，核实退出原因再重派。单个模块阻塞或发完一个版本，继续其余工作。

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
- 保留首份 `docs/PRODUCT_REQUIREMENTS.md` 与原话。后续明确修订只追加到 `docs/REQUIREMENTS_HISTORY.md`，注明来源、冲突及替代范围，更新 `docs/REQUIREMENTS.md` 的当前口径。交接前在 `docs/DEVELOPMENT_PROGRESS.md` 记录已核实范围、可继续的工作与阻塞。版本发布后校对版本、文档和可复核的测试证据。历史快照只用于追溯。
- 需求文档只将已通过的代码/自动化验证称为“已实现”。设备、HAOS 和部署实测情况单独标注。
