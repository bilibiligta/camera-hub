# 在飞牛 NAS 部署 Camera Hub 并接入 Home Assistant

## 升级与回滚

先备份项目的配置目录及 HA 自定义集成，保留原录像目录。已有国标服务器正在运行时不要再开第二个相同端口的实例。迁移到 NAS 会改变服务器地址，需要安排时间切换相机注册目标。仅更新加载项时无需更改现有摄像机配置。

按 [Docker 部署指南](../deploy/docker/DEPLOY.md) 准备目录，在 deploy/docker 中执行。基础安装只运行 Camera Hub 和 go2rtc。

```sh
docker compose -f docker-compose.yml up -d --build
```

如需本地婴儿哭声分类，改用以下组合。升级、重启和查看日志时沿用相同的文件组合。

```sh
docker compose -f docker-compose.yml -f compose.ai.yml up -d --build
```

可选 Intel 核显仅加速 H.264 兼容预览。在宿主机执行以下命令。没有渲染设备或驱动不兼容时移除最后一个 Compose 文件，重新构建并启动。

```sh
export RENDER_GID=$(stat -c %g /dev/dri/renderD128)
docker compose -f docker-compose.yml -f compose.ai.yml -f compose.intel.yml up -d --build
```

## 飞牛一键启动和自检

在准备好目录后，也可在 `deploy/docker` 运行以下命令。三步分别检查 Compose 配置、构建启动、验证运行状态。使用相同的模式名称，基础模式为 `base`，带本地哭声识别为 `ai`，额外启用 Intel 预览编码为 `intel`。

```sh
sh fnos.sh check intel
sh fnos.sh up intel
sh fnos.sh verify intel
```

服务启动后再运行自检。自检检查挂载目录写权限和中继响应，使用静音样本验证哭声模型，并在 Intel 模式下用合成画面测试硬件编码。核显测试失败时用 ai 模式重新构建。哭声模型使用 CPU，每分钟由容器健康检查发送一次静音样本，不采集摄像头声音。单独的 AI 服务故障不会阻止主服务启动。

## 预览与对讲

建议在飞牛反向代理使用受信任的 HTTPS 域名，代理整个站点，允许 POST 并保留原路径。浏览器需能直达 NAS 的 WebRTC 8555 TCP/UDP。不要公开中继管理端口。也可在配置目录放入证书链和私钥，给容器用户只读权限，在 .env 同时指定 CAMERA_HUB_TLS_CERT=/app/config/fullchain.pem 和 CAMERA_HUB_TLS_KEY=/app/config/privkey.pem。HAOS 加载项使用 /ssl 下同名证书文件并打开 https_enabled。证书必须与访问域名匹配。

在实时画面打开对讲，允许电脑浏览器使用麦克风，按住说话，松开结束。网页不会自动改变预览音量。RTSP 视频可用不代表摄像机支持语音回传，部分水星设备需选 MULTITRANS。国标设备需支持对应的广播和媒体回传。

编辑设备可调整小米原生画质。先试设备默认和 subtype 0，其他数字的含义取决于固件。转码码率只对启用了 H.264 兼容预览的设备生效。高级配置接受以下单层 YAML 子集，保存时覆盖同名表单项。最后一行限小米使用。

```yaml
preview_mode: balanced
transcode_h264: true
preview_bitrate: 4
xiaomi_subtype: 0
```

demand 按需连接，balanced 从打开主预览起额外保持原始视频连接 90 秒，always 持续拉取。常驻会增加带宽和耗电，不建议电池摄像头使用。国标使用独立的注册后点播选项。

## 广播中心

网页广播中心可选择多个音频文件作为顺序片段，并选择支持对讲的摄像头。文件在浏览器本地解码，平台只收到分段 A-law 音频帧，不上传整份原始音频。也可以用浏览器麦克风录制一段片段，或填写未来时间让页面保持打开后自动开始播送。当前每次只向一台摄像头播放完全部片段，再继续下一台。开始前确认摄像头支持音频回传。长播送不受按住说话时长限制，5 秒没有收到音频后后端会自动释放设备。文字转语音仍未接入。播放器页面关闭、网络中断或设备协议限制都可能提前结束播送。

## ONVIF 与国标

在添加设备中选择 ONVIF，点击发现。WS-Discovery 从服务器网卡发起。异地路由、Tailscale 或 ZeroTier 可能不转发组播。跨网段请手填 IP、IP:端口或完整的 http://相机地址:端口/onvif/device_service，确认 NAS 路由与防火墙允许访问。使用非默认网段时在 safety.egress_allowlist 中保留原有必要地址并补充指定设备的 /32。视频来源选独立 RTSP 时，主、子码流均需自行提供 RTSP 凭据，ONVIF 账号用于控制及订阅事件。

1. 部署时设置 CAMERA_HUB_GB28181_PASSWORD，加载项对应 gb28181_password。使用独立的 SIP 注册密码。
2. 打开「设置 → GB28181 服务器 → 查看配置」。已正常注册时无需保存。修改后网页值优先，保存在设置目录的 gb-server.json，下一次启动生效。恢复部署配置会移除覆盖文件，重启后恢复原参数。
3. 设备端选择 GB28181 平台接入，填写 NAS 可达地址、SIP 端口（默认 5060）、20 位服务器编号、10 位域和相同的密码。设备编号应唯一，保留设备通道编号。若设备只能注册一个平台，先备份原配置。
4. 按配置放行 SIP 和 RTP 端口（默认 30000–30050），确保媒体传输方式匹配。到设备列表选择已注册通道并添加。能注册但无画面时先核对 RTP 路由和媒体传输方式。

## 本地分析与 HA

在录像管理启用自动化联动，再进入本地分析，选择婴儿哭声、勾选有音轨的设备并保存。先用一台校准，之后逐步增加到两三台。YAMNet 每次分析约 0.975 秒的单声道音频。构建时下载并核对模型，运行时分类容器禁用网络，仅使用共享 Unix 套接字。音频不写入分析文件。停用分类容器时预览与录像可继续使用。设备事件订阅独立于本地分类，同设备同通道的常见同类事件在 3 秒内合并。分类可能误报或漏报，请人工确认，不能依赖它判断孩子是否安全。

把 custom_components/camera_hub 复制到 HA 配置目录下同名位置并重启 HA。网页「设置 → Home Assistant 接入」填写 HA 来源 IP 和设备 ID，按需授予权限。将令牌直接填入 HA 集成，不要放进卡片。回放权限与录像控制权限分开，分析开关只能暂停或恢复已经在平台选中的设备。平台重启后需重新开启相应总开关。

将集成 www 下的 camera-hub-card.js 复制到 HA 配置目录的 www，添加 JavaScript 模块资源 /local/camera-hub-card.js?v=1.3.0。使用 HTTPS 打开 HA，媒体通道需要管理员身份。

```yaml
type: custom:camera-hub-card
device_id: cam-01
features: [live, ptz, talk, record, algo, alarm]
```

当前回放针对平台录像。设备 SD 卡、离床和姿态识别尚未提供。出现兼容性问题时可恢复旧版集成、旧版镜像与之前备份的配置。
