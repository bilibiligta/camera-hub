# GB28181 局域网注册验收

`TestLANRegistration` 在验收电脑上临时启动 camera-hub 的国标服务。摄像机主动注册，程序只对指定设备点播一条通道。默认跳过，运行普通测试不会启动真机验收。

验收覆盖设备注册、实际目录、点播、RTP 接收，以及从本机 MPEG-TS 媒体源解出至少 3 帧视频。FFmpeg 分别统计视频和音频帧数，解码后直接丢弃，不写文件。该结果不能证明浏览器播放、扬声器实际出声、云台、对讲、录像或告警功能可用。

## 准备

1. 使用可信的局域网。确认设备端的原国标配置可以恢复，尤其是管理页不回显的旧密钥。修改已启用的注册目的地会影响原平台。可优先使用空闲的国标配置槽。
2. 为这次验收准备独立的临时注册密钥。请勿复用设备网页的登录密码，勿将任何真实参数写入代码、命令行、截图、工单或测试报告。
3. 选择能从摄像头访问的本机私网 IPv4，确认到设备的本机路由使用该地址。选择未占用的 SIP 和 RTP 端口。SIP 在该本机地址同时监听 UDP 和 TCP，媒体仅选一种传输。测试不会修改防火墙或做端口转发。
4. 准备与 `core/go.mod` 匹配的 Go 和本机 FFmpeg。以下 PowerShell 示例从仓库根目录开始。Go 依赖已在本机准备好时，可以离线编译。

```powershell
$work = New-Item -ItemType Directory -Force -Path .tools/gbtmp
$env:GOTMPDIR = $work.FullName
$env:GOCACHE = [System.IO.Path]::GetFullPath((Join-Path $PWD '.tools/gocache'))
$env:GOPROXY = 'off'
go -C core test -mod=readonly -c -o ../.tools/gbtmp/gb-lan.test.exe ./internal/gb28181
if ($LASTEXITCODE -ne 0) { throw '编译失败' }
& ./.tools/gbtmp/gb-lan.test.exe '-test.run=^TestLANRegistration$' '-test.timeout=12m' '-test.v'
```

最后一条命令应显示 `SKIP`。仅在专用测试进程中设置以下变量，不给编译器注入设备参数。

## 输入

变量使用统一前缀 `CAMERA_HUB_TEST_GB_`。例如，启用开关的完整名称为 `CAMERA_HUB_TEST_GB_ENABLE`。

| 后缀 | 用途 | 要求或默认值 |
| --- | --- | --- |
| `ENABLE` | 开启真机验收 | 仅 `1` 生效 |
| `LOCAL_IP` | 本机 SIP 监听地址 | 必填，网卡上的私网 IPv4，须与到摄像头的出口一致 |
| `DEVICE_IP` | 登记预期的摄像头信令来源 | 必填，与本机不同的私网 IPv4 |
| `DEVICE_ID` | 允许注册的唯一设备编号 | 必填，20 位数字 |
| `PASSWORD` | 设备与测试平台共用的一次性国标注册密钥 | 必填，仅经进程环境传入 |
| `CHANNEL_ID` | 要点播的通道 | 建议指定 20 位数字。留空时只接受当前目录中唯一的有效通道 |
| `SERVER_ID` | SIP 平台编号 | 20 位数字，默认采用 `model.NormalizeGB28181` 的测试平台编号 |
| `REALM` | SIP 认证域 | 10 位数字，默认采用同一函数的认证域 |
| `SIP_PORT` | 信令端口 | 默认 `15060` |
| `RTP_PORT` | 单个媒体接收端口 | 默认 `31000`，须与 SIP 不同。两个端口均应在 1024 至 65535 之间 |
| `MEDIA` | 媒体接收模式 | 默认 `udp`，也可填 `tcp-passive` 让摄像头主动建立媒体连接 |
| `TIMEOUT` | 整次验收的等待上限 | 默认 `3m`，可填 `10s` 至 `10m`。给外层测试超时预留清理时间 |
| `REQUIRE_AUDIO` | 是否必须解码到音频帧 | 设为 `1` 时无音频会判为失败，默认仅报告帧数 |
| `FFMPEG` | FFmpeg 可执行文件路径 | 默认使用 PATH 里的 `ffmpeg`，建议指定可信的本地可执行文件 |

平台通过摘要认证和设备编号白名单控制注册。验收程序在注册后核对 SIP 来源，点播前复核来源和路由。来源检查属于验收条件，不能替代网络访问控制。请单独设置 `CAMERA_HUB_GO2RTC_TEST_BIN` 指向配套的本机 go2rtc。测试通过回环地址把 MPEG-TS 交给中继，由 FFmpeg 解码临时 RTSP 流，避免直接读取 TS 时漏掉 G.711 音频。

## 运行一次

以下示例在独立子进程中设置参数。敏感输入使用隐藏提示，不写入终端历史。可选项留空使用上表默认值。若已有程序在内存中准备好临时参数，可直接通过子进程环境传入。

```powershell
$start = [System.Diagnostics.ProcessStartInfo]::new()
$start.FileName = (Resolve-Path -LiteralPath .tools/gbtmp/gb-lan.test.exe).Path
$start.UseShellExecute = $false
$start.Arguments = '-test.run=^TestLANRegistration$ -test.timeout=12m -test.v'
$prefix = 'CAMERA_HUB_TEST_GB_'
try {
    foreach ($key in 'LOCAL_IP','DEVICE_IP','DEVICE_ID','CHANNEL_ID','SERVER_ID','REALM','PASSWORD') {
        $inputValue = Read-Host -Prompt $key -AsSecureString
        try {
            $start.EnvironmentVariables[$prefix + $key] = [System.Net.NetworkCredential]::new('', $inputValue).Password
        } finally {
            $inputValue.Dispose()
        }
    }
    $start.EnvironmentVariables['CAMERA_HUB_GO2RTC_TEST_BIN'] = (Resolve-Path -LiteralPath .tools/record-integration/go2rtc.exe).Path
    $start.EnvironmentVariables[$prefix + 'FFMPEG'] = (Resolve-Path -LiteralPath .tools/ffmpeg/ffmpeg.exe).Path
    $start.EnvironmentVariables[$prefix + 'ENABLE'] = '1'
    $process = [System.Diagnostics.Process]::Start($start)
    $process.WaitForExit()
    if ($process.ExitCode -ne 0) { throw '验收未通过，检查最后完成的阶段' }
} finally {
    $start.EnvironmentVariables.Clear()
    if ($process) { $process.Dispose() }
}
```

1. 看到“监听就绪”后，在摄像头管理页将临时国标平台指向 `LOCAL_IP` 和 `SIP_PORT`。平台编号、认证域、设备编号、密钥和传输方式与验收输入保持一致。启用该配置并保存。
2. 观察下表中的阶段。如果设备已有多个通道或分批上报目录，应预先指定 `CHANNEL_ID`。设备编号可以与通道相同，但必须收到实际目录。
3. 等待“释放完成”。中途终止可在测试进程接收控制台信号的情况下按 Ctrl+C。不要强制结束进程，以免跳过 SIP 会话清理。
4. 不论通过与否，都在管理页移除临时注册配置或恢复原配置。确认原启用状态和注册目的地已恢复。测试程序只释放本机服务，无法恢复管理页设置。

## 判读

| 最后完成的阶段 | 代表的结果 | 下一步检查 |
| --- | --- | --- |
| 监听就绪 | 本机 SIP 和环回媒体源已经启动 | 注册目的地、信令可达性、设备编号、认证域与临时密钥 |
| 注册成功 | 指定设备通过认证，且 SIP 来源匹配 | 摄像头是否响应目录查询，以及目标通道是否在目录中 |
| 目录已确认 | 已获得匹配的真实通道。自动生成的占位通道不计入结果 | 点播应答和媒体端口占用 |
| 点播会话已建立 | 已创建国标播放会话 | 摄像头是否向指定端口发送匹配的 RTP 传输 |
| 已收到 RTP | 媒体接收器已收到数据包 | PS 封装、关键帧和 H.264 或 H.265 解码 |
| 视频解码通过 | FFmpeg 已实际解码至少 3 帧，媒体已丢弃 | 确认释放完成且测试未失败或跳过 |

## 本机回归

在未开启真机验收时，以下命令仅使用本机模拟摄像头和合成视频，覆盖配置拒绝、占位通道识别、同号真实目录、通道选择、空流拒绝、纯视频与音视频双轨解码。

```powershell
$env:CAMERA_HUB_GO2RTC_TEST_BIN = (Resolve-Path -LiteralPath .tools/record-integration/go2rtc.exe).Path
$env:CAMERA_HUB_TEST_GB_FFMPEG = (Resolve-Path -LiteralPath .tools/ffmpeg/ffmpeg.exe).Path
& ./.tools/gbtmp/gb-lan.test.exe '-test.run=^TestLAN(SettingsGuards|CatalogProofLoopback|DecoderLoopback)$' '-test.v'
```
