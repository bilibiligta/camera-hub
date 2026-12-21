# Camera Hub 加载项升级说明

正式加载项位于 [camera_hub](../../camera_hub/)。此目录保留旧文档以便追溯，旧版 `DOCS.md` 不再用于安装。当前安装方法、端口与配置请看 [加载项说明](../../camera_hub/DOCS.md)。

## 已安装的用户

1. 先在 Home Assistant 创建并确认加载项备份。单独备份外接存储、NAS 录像和其他未纳入 Home Assistant 备份的目录。
2. 从原仓库安装的用户请刷新商店，在原有 Camera Hub 页面执行更新。仓库和 `camera_hub` 标识保持不变。无需卸载加载项、删除存储或重新创建账号。
3. 手工安装的用户应保留原来的安装来源和工作目录，使用 `camera_hub/` 内的加载项文件更新原副本。保留原有配置和数据挂载，勿用源码目录覆盖 `/data`，勿同时安装两个相同标识的副本。
4. 首次启动后核对原有账号、设备、录像目录和国标设置。若出现首次创建管理员的页面且原先已有账号，请先停止加载项并检查原来的 `/data/camera-hub` 挂载和备份。

## 维护者同步步骤

在仓库根目录使用 Node.js 20 或更新版本和 `core/go.mod` 指定的 Go 工具链。先按 `core/go.sum` 在项目内的 `.tools/go/pkg/mod` 准备依赖缓存。也可以将 `GOPATH` 指到 `.tools/` 下已有的一级缓存目录。同步脚本离线运行，不下载依赖、提交或推送代码。

```sh
node --test qa/deploy.test.cjs
node deploy/sync-haos.cjs --dry-run
node deploy/sync-haos.cjs --write
node deploy/sync-haos.cjs --check
```

预览和检查都会交叉构建 Linux amd64 与 arm64 核心。检查发现差异时返回非零退出码。只有 `--write` 会替换加载项中的核心源码副本、前端副本和核心二进制，原文件移至 `.tools/haos-*/previous/`。旧副本中的测试和示例只保留在备份里。发现未知目标文件或符号链接时请检查本地改动。维护期间避免并行写入这些目录。

配套的 go2rtc 源码归档来自 `bcamarneiro/go2rtc` 的 `93d516d696d26b4376517897654f28b3f4e75d40`。仓库中的预编译文件没有内嵌版本提交号，实际分发文件以 [SHA-256 清单](../../camera_hub/go2rtc.sha256) 为准。更新它们时应重新核验多路转发、小米云台、RTSP、FFmpeg 和 WebRTC 支持，并更新[第三方声明](../../camera_hub/THIRD_PARTY_LICENSES.txt)。
