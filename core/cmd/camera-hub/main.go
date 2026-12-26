// camera-hub 主程序。
// 定位说明：本平台是摄像头本地能力的增强层，不是唯一访问路径。
// 平台停用、故障、断电或断网时，摄像头仍可由厂商客户端 / 本地 RTSP 访问（SEC-WAF-02）。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"camera-hub/internal/api"
	"camera-hub/internal/control"
	"camera-hub/internal/gb28181"
	"camera-hub/internal/model"
)

// resolveStaticDir 定位 Web UI 静态目录。优先使用显式参数；否则从常见启动目录
// （仓库根、core/、core/cmd/camera-hub/）逐级探测实际存在的 web/index.html。
func resolveStaticDir(explicit string) string {
	if explicit != "" {
		return explicit
	}
	candidates := []string{
		"web",
		"../web",
		"../../web",
		"../../../web",
		"../web/dist",
		"../../web/dist",
		"../../../web/dist",
	}
	for _, candidate := range candidates {
		info, err := os.Stat(filepath.Join(candidate, "index.html"))
		if err == nil && !info.IsDir() {
			return candidate
		}
	}
	return "" // 未找到时 API 仍可用，静态页面返回 404
}

func main() {
	configPath := flag.String("config", "config.yaml", "配置文件路径")
	// 默认留空并自动探测：仓库静态资源在根目录 web/（无 dist 子目录），
	// 且从仓库根或 core/cmd/camera-hub 启动时的相对路径不同，自动探测保证开箱可用。
	staticDir := flag.String("web", "", "Web UI 静态资源目录（留空则自动探测仓库 web/ 目录）")
	// 持久化文件绝对路径：命令行优先于配置文件，供 HAOS 加载项强制把状态写入 /data，
	// 避免相对路径在非 root 用户的工作目录下不可写（会导致首启设置失败）。
	userFile := flag.String("user-file", "", "账号文件路径（覆盖配置 auth.user_file）")
	devicesFile := flag.String("devices-file", "", "设备文件路径（覆盖配置 devices_file）")
	settingsFile := flag.String("settings-file", "", "设置文件路径（覆盖配置 settings_file）")
	// 嵌入令牌文件路径：命令行优先于配置，默认 /data/camera-hub/embed_tokens.json。
	// 令牌只存摘要、0600 落盘，绝不回显明文；HA 集成配置页填写的令牌由 HA 后端保管。
	embedTokenFile := flag.String("embed-token-file", "", "嵌入令牌文件路径（覆盖配置 embed_token_file）")
	broadcastDir := flag.String("broadcast-dir", "", "独立广播数据目录，留空沿用录像目录同级位置")
	flag.Parse()
	webDir := resolveStaticDir(*staticDir)

	cfg, err := model.LoadConfig(*configPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	if strings.TrimSpace(*userFile) != "" {
		cfg.Auth.UserFile = strings.TrimSpace(*userFile)
	}
	if strings.TrimSpace(*devicesFile) != "" {
		cfg.DevicesFile = strings.TrimSpace(*devicesFile)
	}
	if strings.TrimSpace(*settingsFile) != "" {
		cfg.SettingsFile = strings.TrimSpace(*settingsFile)
	}
	if strings.TrimSpace(*embedTokenFile) != "" {
		cfg.EmbedTokenFile = strings.TrimSpace(*embedTokenFile)
	}
	cfg.BroadcastDir = strings.TrimSpace(*broadcastDir)
	// MQTT 与 HTTP 出站共用同一套白名单 dialer，杜绝任何绕过。
	egressDialer, err := control.NewEgressDialer(cfg.Safety.EgressAllowlist)
	if err != nil {
		log.Fatalf("初始化出站白名单失败: %v", err)
	}
	publisher, err := api.NewPublisher(cfg.MQTT, egressDialer)
	if err != nil {
		log.Fatalf("初始化事件发布器失败: %v", err)
	}
	hub, err := api.NewHub(cfg, publisher)
	if err != nil {
		log.Fatalf("初始化设备中枢失败: %v", err)
	}
	auth, err := api.NewAuthenticator(cfg.Auth)
	if err != nil {
		log.Fatalf("初始化鉴权失败: %v", err)
	}
	if auth.FirstRun() {
		log.Printf("首次启动：请通过 POST /api/v1/setup 设置管理员账号（用户名+密码，密码至少 12 位）后再使用业务接口")
	}
	// 嵌入令牌管理器：只加载摘要，不输出任何令牌内容到日志。
	// 初始化失败直接退出，避免"令牌功能静默不可用"或降级为无鉴权放行。
	embedTokens, err := api.NewEmbedTokenManager(cfg.EmbedTokenFile)
	if err != nil {
		log.Fatalf("初始化嵌入令牌管理器失败: %v", err)
	}
	log.Printf("嵌入令牌文件: %s（仅存摘要，权限 0600）", cfg.EmbedTokenFile)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 国标平台端（SIP UAS）默认关闭；启动失败只影响国标能力，不影响 RTSP/ONVIF 等主流程。
	// 安全约束：国标服务只做视频接入与点流，告警只转提醒，不驱动任何执行器。
	apiServer := api.NewServer(hub, auth, webDir)
	// 定时广播执行器：进程内特权路径，只有到点的 scheduled 任务会被认领；
	// 不对外暴露新接口，也不放宽任何 HTTP 鉴权。生命周期跟随进程 ctx。
	apiServer.StartBroadcastExecutor(ctx)
	cfg.GB28181, err = apiServer.LoadGBPreferences(filepath.Join(filepath.Dir(cfg.SettingsFile), "gb-server.json"), cfg.GB28181)
	if err != nil {
		log.Print("国标网页配置无效，暂停注册服务，请在设置页恢复部署配置")
	}
	var gbService *gb28181.Service
	if cfg.GB28181.Enabled {
		gbService, err = gb28181.NewService(cfg.GB28181, nil, hub)
		if err != nil {
			log.Printf("初始化 GB28181 服务失败: %v", err)
			gbService = nil
		} else if err := gbService.Start(ctx); err != nil {
			log.Printf("启动 GB28181 服务失败: %v", err)
			gbService = nil
		} else {
			log.Printf("GB28181 平台端已启动，SIP %s，本地视频源 %s", cfg.GB28181.SIPListen, cfg.GB28181.StreamSourceListen)
		}
	}
	apiServer.SetEmbedTokens(embedTokens)
	if gbService != nil {
		apiServer.SetGB28181(gbService)
	}

	hub.Start(ctx)
	server := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           apiServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       time.Duration(cfg.Server.ReadTimeoutMS) * time.Millisecond,
		WriteTimeout:      max(25*time.Second, time.Duration(cfg.Server.WriteTimeoutMS)*time.Millisecond),
		IdleTimeout:       60 * time.Second,
	}

	serverErrors := make(chan error, 1)
	go func() {
		cert, key := os.Getenv("CAMERA_HUB_TLS_CERT"), os.Getenv("CAMERA_HUB_TLS_KEY")
		if cert != "" || key != "" {
			if cert == "" || key == "" {
				serverErrors <- fmt.Errorf("HTTPS 必须同时配置证书和私钥")
				return
			}
			serverErrors <- server.ListenAndServeTLS(cert, key)
			return
		}
		serverErrors <- server.ListenAndServe()
	}()
	log.Printf("camera-hub 已启动，监听 %s，Web UI 静态目录 %s", cfg.Server.Listen, webDir)

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	select {
	case <-signals:
		log.Printf("收到退出信号，进入安全默认态")
	case err := <-serverErrors:
		if err != nil && err != http.ErrServerClosed {
			log.Printf("HTTP 服务异常退出: %v", err)
		}
	}

	// 退出时先取消后台任务并一键安全停，确保不残留转动或拾音。
	hub.SafetyStop()
	cancel()
	if gbService != nil {
		if err := gbService.Stop(); err != nil {
			log.Printf("关闭 GB28181 服务失败: %v", err)
		}
	}
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("关闭 HTTP 服务失败: %v", err)
	}
	if err := hub.Close(); err != nil {
		log.Printf("释放资源失败: %v", err)
	}
	fmt.Println("camera-hub 已安全退出")
}
