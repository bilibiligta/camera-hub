# Camera Hub 项目记忆

本文件用于新会话和协作 Agent 快速恢复项目上下文。完整需求/缺陷请查看 `docs/REQUIREMENTS.md`。每次出现有效环境或工作流变化时同步更新。不要记录任何秘密值。

## 当前项目

- 用户要求的工作区：`D:\Agent-data\codex\camera_hub`。
- GitHub：`bilibiligta/camera-hub`，工作分支 `main`。
- 迁移来源：`D:\Agent-data\workbuddy\ha\camera-hub`，迁移时工作树干净，提交为 `bb8361a retry transient broadcast sessions`（v1.7.28）。已将项目文件与 Git 历史复制到新工作区。
- 源项目 `.tools/` 约 4 GB，包含本机工具、缓存、临时 staging 和日志，已按 `.gitignore` 排除。Go 构建工具链仍位于源工作区父目录下的用户本机工具区。目标中原有的 `新建 文本文档.txt` 未更动。
- 当前版本基线 v1.7.28。用户授权直接推送 `main`、发版、验证并同步 HAOS。

## 本机 Go 工具链

在 PowerShell 当前构建进程设置，不写入仓库配置：

```powershell
$tools = 'D:\Agent-data\workbuddy\ha\.tools'
$env:Path = "$tools\go126\golang.org\toolchain@v0.0.1-go1.26.6.windows-amd64\bin;$env:Path"
$env:GOPATH = "$tools\go"
$env:GOCACHE = "$tools\gocache"
$env:GOTOOLCHAIN = 'local'
```

Go module 位于 `core/`。Go 测试应从该目录运行。HAOS 同步脚本从仓库根目录运行：

```powershell
node deploy/sync-haos.cjs --write
node deploy/sync-haos.cjs --check
```

## GitHub 推送失败时的本地代理流程

1. 先检查 `git status`、远端和错误内容，确认是网络超时/连接错误，而不是认证或权限问题。认证错误应使用本机 Git Credential Manager / 已登录 GitHub CLI 的现有状态，不索取或回显令牌。
2. 用户已授权使用电脑已有代理链路。检查本机当前 Git 代理配置和进程环境中是否已有代理配置，仅查看是否存在，不要在终端输出、截图、日志、文档或聊天中打印代理 URL 中可能包含的用户名/密码。
3. 通过当前进程安全复用已有代理设置进行 `git push origin main` 或 tag push。优先使用现有系统代理/本机代理端口和本机配置，不在项目内持久写入 `http.proxy`。
4. 若首次直连失败但无可识别的既有代理配置，等待短暂网络恢复后重试。不得猜测代理端口、安装代理、改动系统全局代理或发送凭据。
5. 推送成功后验证远端 `main`、版本 tag 和 GitHub Release。

## 多 Agent 分工

- 主 Agent：拆分范围、维护文档、整合 diff、集成测试、版本、同步、发布。
- `gb`：GB28181 注册、SIP、RTP、对讲/广播。
- `onvif`：ONVIF 发现、设备服务、PTZ、事件、录像与模板。
- `record`：录像与回放、HA 实体/卡片、婴儿哭声/姿态和部署相关任务。
- Agent 可并发审查独立模块，但共享工作树。先约定修改文件范围，禁止同文件并发编辑。发布只由主 Agent 操作。

## 当前重要工作状态

- 已发布 v1.7.27：G.711 广播以 20ms 节奏发送；GB 广播模式优先并回退；广播版面收紧。广播 5 项测试通过。国标 Go 测试当时因网络下载依赖失败。
- 已发布 v1.7.28：非 GB 广播启动遇到短暂失败时重试一次。广播 5 项测试通过，HAOS amd64/arm64 parity 通过。
- 新对话应优先调查 GB 广播 SIP 400 的具体请求/响应原因，以及录音/文件音频丢字、TTS 韵律和小米多次广播后断连。问题明细以 `docs/REQUIREMENTS.md` 为准。
- 用户要求节省 token，汇报保持精简，只报告有意义进展、阻塞、发布和需用户操作的事项。

## 绝不能做

- 不在任何文档、测试夹具、提交、日志或聊天内写入用户设备密码、账户令牌、HA 凭据、流地址凭据、代理用户名/密码。
- 不读取或修改 Camera Hub 之外的用户文件。构建所需工具链仅按上文路径调用。
- 不把“代码已写”描述为“实机已验证”。不伪造设备测试、HA 更新或 Release 状态。
