package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	enginelogger "github.com/iniwex5/vowifi-go/engine/logger"
	"github.com/iniwex5/vowifi-go/runtimehost/carrier"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/api"
	"github.com/yibaiba/hideck/internal/audiotranscode"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/mbn"
	"github.com/yibaiba/hideck/internal/netprobe"
	"github.com/yibaiba/hideck/internal/notify"
	"github.com/yibaiba/hideck/internal/openwrt"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/internal/phone"
	proxyserver "github.com/yibaiba/hideck/internal/proxy/server"
	"github.com/yibaiba/hideck/internal/proxy/traffic"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/internal/terminalvoice"
	"github.com/yibaiba/hideck/internal/upstreamproxy"
	"github.com/yibaiba/hideck/internal/volte"
	"github.com/yibaiba/hideck/internal/webdavarchive"
	"go.uber.org/zap"

	"github.com/yibaiba/hideck/internal/web"
	"github.com/yibaiba/hideck/pkg/logger"
)

func main() {
	const voiceRecordingDirectory = "data/recordings/voice"
	// Parse flags
	var configPath string
	var backendOnly, terminalCenterOnly bool
	var checkMP3Encoder bool
	var terminalRegistry, terminalID, terminalCenter, terminalTokenFile string
	var terminalCenterCA, terminalCenterDNS, terminalSIMDevices, cloudSIMLinesPath string
	flag.StringVar(&configPath, "c", "config/config.yaml", "config file path")
	flag.BoolVar(&backendOnly, "backend-only", false, "run as backend-only (disable embedded web UI)")
	flag.BoolVar(&checkMP3Encoder, "check-mp3-encoder", false, "verify the native MP3 recording encoder and exit")
	flag.StringVar(&terminalRegistry, "terminal-registry", "", "enable network terminals with the local JSON registry")
	flag.BoolVar(&terminalCenterOnly, "terminal-center-only", false, "manage remote SIM terminals without local modem support")
	flag.StringVar(&terminalID, "terminal-id", "", "run as the named network terminal")
	flag.StringVar(&terminalCenter, "terminal-center", "", "HTTPS origin of the central server")
	flag.StringVar(&terminalTokenFile, "terminal-token-file", "", "file containing this terminal's access token")
	flag.StringVar(&terminalCenterCA, "terminal-center-ca-file", "", "PEM CA certificate for private terminal center HTTPS")
	flag.StringVar(&terminalCenterDNS, "terminal-center-dns", "", "optional terminal-only DNS server at IP:port")
	flag.StringVar(&terminalSIMDevices, "terminal-sim-devices", "", "local device IDs permitted to serve remote SIM authentication, or * for a dedicated card-only terminal")
	flag.StringVar(&cloudSIMLinesPath, "cloud-sim-lines", "", "JSON file enabling cloud VoWiFi for enrolled terminals and supplying known SIM carrier settings")
	flag.Parse()
	if terminalCenterOnly && terminalRegistry == "" {
		log.Fatal("-terminal-center-only requires -terminal-registry")
	}
	if cloudSIMLinesPath != "" && terminalRegistry == "" {
		log.Fatal("-cloud-sim-lines requires -terminal-registry")
	}
	if checkMP3Encoder {
		if err := audiotranscode.New().CheckMP3Encoder(); err != nil {
			log.Fatalf("MP3 encoder check failed: %v", err)
		}
		log.Print("MP3 encoder check passed")
		return
	}

	var terminalHub *terminal.Hub
	var terminalAgent *terminal.Agent
	var cloudSIM *cloudSIMRuntime
	var remoteSIMDeviceIDs []string
	if terminalID != "" || terminalCenter != "" || terminalTokenFile != "" || terminalCenterCA != "" || terminalCenterDNS != "" || terminalSIMDevices != "" {
		if terminalRegistry != "" || terminalID == "" || terminalCenter == "" || terminalTokenFile == "" {
			log.Fatal("terminal agent requires -terminal-id, -terminal-center and -terminal-token-file")
		}
		var err error
		remoteSIMDeviceIDs, err = parseTerminalSIMDevices(terminalSIMDevices)
		if err != nil {
			log.Fatalf("invalid -terminal-sim-devices: %v", err)
		}
		agent, err := terminal.NewAgentWithCenterDNS(terminalID, terminalCenter, terminalTokenFile, terminalCenterCA, terminalCenterDNS)
		if err != nil {
			log.Fatalf("初始化插卡终端失败: %v", err)
		}
		terminalAgent = agent
	} else if terminalRegistry != "" {
		hub, err := terminal.LoadHub(terminalRegistry)
		if err != nil {
			log.Fatalf("读取插卡终端注册表失败: %v", err)
		}
		terminalHub = hub
		if cloudSIMLinesPath != "" {
			cloudSIM, err = loadCloudSIMRuntime(cloudSIMLinesPath, hub)
			if err != nil {
				log.Fatalf("加载云端 SIM 线路失败: %v", err)
			}
		}
	}

	// 1. 加载配置
	if err := config.InitGlobalManager(configPath); err != nil {
		log.Fatalf("初始化配置管理器失败: %v", err)
	}
	cfg := config.GetConfig()

	// 2. 初始化日志
	logger.Setup(logger.LogConfig{
		Debug:    cfg.Server.Debug,
		Filename: "logs/app.log",
	})
	// 将内置 slog 重定向到已就绪的系统日志框架
	slog.SetDefault(slog.New(logger.NewSlogHandler(logger.ZapLogger())))
	// The SWu/IKE engine logs to stderr on its own, so its lines never reached
	// logs/app.log. Route it through the same console, file and SSE outputs.
	// pkg/logger adds one caller skip for its own wrappers and the engine
	// wrappers add theirs, so take one back to report the real caller.
	enginelogger.Set(logger.ZapLogger().WithOptions(zap.AddCallerSkip(-1)))
	logger.Info("sky-card平台 模组管理器启动中...")

	go func() {
		disclaimer := `
======================================================================
【sky-card平台 免责与使用声明】
1. 本软件仅供个人技术测试与研究交流，严禁任何商业用途。
2. 严禁将本软件用于任何非法或违规场景。
3. 本软件涉及底层通信操作，因测试产生的硬件、资费或网络风险由用户自行承担。
4. 作者不对使用本软件造成的任何直接或间接损失负责。
======================================================================`
		logger.Warn(disclaimer)
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			logger.Warn(disclaimer)
		}
	}()

	loadResult, err := carrier.LoadCarrierOverridesResult("")
	if err != nil {
		carrier.ClearCarrierOverrides()
		logger.Warn("加载 carrier_overrides 失败，回退内置运营商配置",
			"path", loadResult.Path,
			"err", err)
	} else if loadResult.Missing {
		//logger.Info("carrier_overrides 文件不存在，使用内置运营商配置", "path", loadResult.Path)
	} else {
		logger.Info("carrier_overrides 已加载", "path", loadResult.Path, "entries", loadResult.Count)
	}

	// 3. 初始化数据库
	dbPath := "data/hideck.db"
	if err := db.Init(dbPath); err != nil {
		log.Fatalf("初始化数据库失败: %v", err)
	}
	dbResolvedPath := dbPath
	if absPath, err := filepath.Abs(dbPath); err == nil {
		dbResolvedPath = absPath
	}
	logger.Info("数据库已初始化", "path", dbPath, "resolved_path", dbResolvedPath)
	countryResult := upstreamproxy.InitCountryTable(context.Background(), upstreamproxy.CountryTableOptions{
		CachePath: upstreamproxy.DefaultCountryTableCachePath,
	})
	if countryResult.Err != nil {
		logger.Warn("MCC/MNC 国家表不可用，VoWiFi 国家代理规则将按未知国家直连",
			"path", countryResult.CachePath,
			"source_url", countryResult.SourceURL,
			"source", countryResult.Source,
			"err", countryResult.Err)
	} else {
		logger.Info("MCC/MNC 国家表已加载",
			"path", countryResult.CachePath,
			"source", countryResult.Source,
			"rows", countryResult.RowCount,
			"countries", countryResult.Countries)
	}
	go func() {
		need, err := db.NeedBackfillSMSContacts()
		if err != nil {
			logger.Error("短信联系人回填检查失败", "err", err)
			return
		}
		if !need {
			return
		}
		logger.Info("开始短信联系人回填")
		if err := db.BackfillSMSPeerAndContacts(1000); err != nil {
			logger.Error("短信联系人回填失败", "err", err)
			return
		}
		logger.Info("短信联系人回填完成")
	}()

	// 4. 初始化设备池

	dynamicInterfaceMapper := openwrt.NewMapper(cfg.System.OpenWRTDynamicInterfaces)
	pool := device.NewPoolWithDynamicInterfaceMapper(cfg, dynamicInterfaceMapper)
	if len(remoteSIMDeviceIDs) > 0 {
		if err := pool.ReserveTerminalSIMDevices(remoteSIMDeviceIDs); err != nil {
			log.Fatalf("配置云端 SIM 专用槽位失败: %v", err)
		}
	}
	mbnService := mbn.New(mbn.Options{Context: pool.Context(), Store: mbn.NewDatabaseStore(db.DB), Files: mbn.DiskFiles{Directory: "data/mbn"}, Gateway: device.MBNGateway{Pool: pool, Probe: func(ctx context.Context, iface, target string) error {
		return netprobe.New(netprobe.Config{Interface: iface, Timeout: 15 * time.Second}).Check(ctx, target)
	}}})
	if err := mbnService.Recover(pool.Context()); err != nil {
		log.Fatalf("恢复 MBN 操作记录失败: %v", err)
	}
	pool.SetMBNService(mbnService)
	outboundPolicy := cfg.OutboundLimits
	// The center evaluates US marketing by recipient. The transport limiter
	// continues tracking usage independently of message purpose and timezone.
	outboundPolicy.SMSQuietHours = nil
	outboundLimiter, err := outbound.New(db.NewOutboundUsageStore(db.DB), outboundPolicy, time.Now)
	if err != nil {
		log.Fatalf("初始化外发限流失败: %v", err)
	}
	pool.SetOutboundLimiter(outboundLimiter)
	if cfg.Server.SMSRateLimitDisabled {
		logger.Warn("server.sms_rate_limit_disabled 已废弃；短信与外呼现在使用 outbound_limits 配置")
	}

	pool.SetPolicyResolver(db.CardPolicyResolver{})

	// 6. 初始化代理实例管理器
	proxyMgr := proxyserver.NewManager()
	logger.Info("代理实例管理器已初始化")

	// 7. 初始化语音网关
	// voiceGW 始终创建，用于管理 VoWiFi Agent（SimulateCall 等）。
	var notifyMgr *notify.Manager
	audioTranscoder := audiotranscode.New()
	voiceGW := voicehost.NewGateway()
	voiceGW.SetPCAPDirectory(voiceRecordingDirectory)
	voiceGW.SetAudioTranscoder(audioTranscoder)
	pool.SetVoiceGateway(voiceGW)
	notificationStateStore := notify.NewFileRuntimeStateStore(
		filepath.Join(filepath.Dir(configPath), "notification-state.json"),
	)
	notificationManagerOptions := notify.ManagerOptions{
		StateStore: notificationStateStore, DeferCommandReceiverStart: true,
	}

	if err := voiceGW.Start(context.Background()); err != nil {
		logger.Error("语音网关启动失败", "err", err)
	} else if terminalAgent == nil {
		logger.Info("语音网关已启动")

		// 通知管理器初始化
		var err error
		notifyMgr, err = notify.NewManagerWithOptions(cfg, pool, notificationManagerOptions)
		if err != nil {
			logger.Warn("通知管理器初始化异常", "err", err)
		} else {
			pool.SetNotifier(notifyMgr)
			voiceGW.SetNotifier(notifyMgr)
		}

	}

	// 5. 启动工作器 (代理, 短信, 健康检查)
	if !terminalCenterOnly {
		_ = pool.StartAll()
	}
	if terminalAgent != nil {
		runNetworkTerminal(terminalAgent, cfg, pool, voiceGW, proxyMgr, configPath, remoteSIMDeviceIDs)
		return
	}

	trafficSampler := traffic.New(traffic.Options{Pool: pool, Mgr: proxyMgr})
	trafficSampler.Start()
	realtimeTraffic := traffic.NewRealtimeManager(traffic.RealtimeOptions{Pool: pool})

	// 7. 启动 API 服务器
	// 准备静态文件系统
	var staticFS http.FileSystem
	if backendOnly {
		logger.Info("启用纯后端模式（未挂载前端静态资源）")
	} else {
		distFS, err := web.GetFS()
		if err != nil {
			log.Fatalf("无法加载嵌入的 Web 文件: %v", err)
		}
		staticFS = http.FS(distFS)
	}

	// 通知管理器如果在上方未初始化，在这里兜底（防止 VoiceGW 未配置/启动的场景）
	if notifyMgr == nil {
		var err error
		notifyMgr, err = notify.NewManagerWithOptions(cfg, pool, notificationManagerOptions)
		if err != nil {
			logger.Warn("通知管理器初始化异常", "err", err)
		} else {
			pool.SetNotifier(notifyMgr)
			if voiceGW != nil {
				voiceGW.SetNotifier(notifyMgr)
			}
		}
	}
	var callResultNotifier phone.ResultNotifier
	if notifyMgr != nil {
		callResultNotifier = notifyMgr
	}
	apiServer := api.New(cfg, pool, staticFS, proxyMgr, voiceGW, notifyMgr, configPath, terminalHub)
	apiServer.SetTerminalCenterOnly(terminalCenterOnly)
	if cloudSIM != nil {
		cloudSIM.pool = pool
		apiServer.SetCloudSIMVoiceState(cloudSIM.state)
		apiServer.SetCloudSIMVoiceInventory(cloudSIM.voiceInventory)
		apiServer.SetCloudSIMSMSSender(cloudSIM.sendSMS)
	}
	marketingSMSCtx, stopMarketingSMS := context.WithCancel(context.Background())
	defer stopMarketingSMS()
	go apiServer.RunMarketingSMS(marketingSMSCtx)
	phoneGateway := &volte.Mux{
		BeforeDial: func(ctx context.Context, deviceID, number string) error {
			if apiServer.IsCloudSIMVoiceDevice(deviceID) {
				return nil
			}
			return pool.AuthorizeOutboundCall(ctx, deviceID, number)
		},
		VoiceUsesProxy: apiServer.VoiceUsesProxy,
		IMS:            cloudSIMVoiceGateway{Gateway: voiceGW, server: apiServer},
		Native:         pool.NativeVoLTEController(),
		IsNative:       pool.IsNativeVoLTE,
		Modem:          pool.ModemVoiceController(),
		IsModem:        pool.IsModemVoice,
	}
	if terminalHub != nil {
		streamCtx, stopStream := context.WithCancel(context.Background())
		defer stopStream()
		go apiServer.RunNetworkTerminalSMS(streamCtx)
		phoneGateway.Remote = terminalvoice.New(streamCtx, terminalHub, apiServer.AuthorizeNetworkTerminalCall)
		phoneGateway.IsRemote = func(deviceID string) bool {
			return apiServer.NetworkTerminalDevice(deviceID) && !apiServer.IsCloudSIMVoiceDevice(deviceID)
		}
		if address := os.Getenv("SKY_CARD_TERMINAL_MEDIA_LISTEN"); address != "" {
			addr, err := terminalHub.ListenMedia(address, os.Getenv("SKY_CARD_TERMINAL_MEDIA_PUBLIC_PORT"),
				os.Getenv("SKY_CARD_TERMINAL_MEDIA_TLS_CERT"), os.Getenv("SKY_CARD_TERMINAL_MEDIA_TLS_KEY"))
			if err != nil {
				logger.Warn("插卡终端 UDP 媒体监听未启动，使用 WSS", "err", err)
			} else {
				logger.Info("插卡终端 UDP 媒体监听已启动", "address", addr.String())
			}
		}
	}
	qualityWhisper := callquality.LocalWhisper()
	phoneService, err := phone.NewService(phone.ServiceOptions{
		QualityScope: func(ctx context.Context, userID string) (string, bool) {
			if terminalHub == nil && !qualityWhisper.Available() {
				return "", false
			}
			return callquality.AuthorizedCapture(db.DB, ctx, userID)
		},
		Gateway: phoneGateway, Store: db.NewVoiceCallStore(db.DB), Transcoder: audioTranscoder,
		PromptDecoder: audioTranscoder,
		Notifier:      callResultNotifier, RecordingDir: voiceRecordingDirectory,
		WebRTCUDPAddress: cfg.Server.WebRTCUDPAddress, WebRTCPublicHost: cfg.Server.WebRTCPublicHost,
		WebRTCPublicPort: cfg.Server.WebRTCPublicPort,
		ICEServers:       cfg.Server.ICEServers,
		RealtimeCodecs:   availableRealtimeCodecs(audioTranscoder),
		NewRealtimeCodec: func(codec, fmtp string) (phone.RealtimeCodec, error) {
			return audioTranscoder.NewRealtimeCodec(codec, fmtp)
		},
		ResolveICCID:       apiServer.ResolveVoiceICCID,
		ResolvePhoneRegion: apiServer.ResolveVoicePhoneRegion,
		SharedIncoming:     apiServer.SharedIncomingEnabled,
		// T-Mobile 310240 accepted AMR-WB in testing but delivered only
		// comfort-noise frames to the caller. G.711 restored both directions.
		PreferG711Inbound: func(deviceID string) bool {
			if apiServer.NetworkTerminalDevice(deviceID) {
				return apiServer.PreferNetworkTerminalG711(deviceID)
			}
			worker := pool.GetWorker(deviceID)
			return worker != nil && pool.IsVoWiFiActive(deviceID) && strings.HasPrefix(worker.GetCachedIMSI(), "310240")
		},
		AutoAnswer: phone.AutoAnswerConfig{
			AudioPath: cfg.System.AutoAnswer.AudioFile,
			Devices:   phoneAutoAnswerDevices(cfg.System.AutoAnswer.Devices),
		},
	})
	if err != nil {
		log.Fatalf("初始化电话媒体服务失败: %v", err)
	}

	archiveManager, err := webdavarchive.NewManager(webdavarchive.ManagerOptions{
		Store: webdavarchive.NewDatabaseStore(db.DB), RecordingDir: voiceRecordingDirectory,
		Config: archiveRuntimeConfig(cfg.Archive),
	})
	if err != nil {
		log.Fatalf("初始化 WebDAV 归档服务失败: %v", err)
	}
	archiveManager.Start(context.Background())
	apiServer.SetArchiveManager(archiveManager)
	if notifyMgr != nil {
		notifyMgr.StartCommandReceivers()
	}
	apiServer.SetVoiceRecordingDirectory(voiceRecordingDirectory)
	apiServer.SetPhoneService(phoneService)
	api.StartLocalCallQuality(apiServer, voiceRecordingDirectory, qualityWhisper)
	apiServer.StartScheduledProfileSwitches()
	go apiServer.RunNumberLocationSync()
	api.StartAIVoice(apiServer, voiceRecordingDirectory)
	apiServer.SetRealtimeTraffic(realtimeTraffic)

	if !terminalCenterOnly {
		syncProxyConfigs := func(reason, deviceID string) {
			if err := apiServer.SyncProxyConfigs(); err != nil {
				logger.Warn("同步代理配置失败", "reason", reason, "device_id", deviceID, "err", err)
				return
			}
			logger.Debug("代理配置已同步", "reason", reason, "device_id", deviceID)
		}
		pool.OnDataConnected(func(deviceID string) {
			syncProxyConfigs("qmi_data_connected", deviceID)
		})

		go func() {
			time.Sleep(500 * time.Millisecond)
			syncProxyConfigs("startup", "")
		}()
	}

	apiErrCh := make(chan error, 1)
	go func() {
		if err := apiServer.Run(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			apiErrCh <- err
		}
	}()
	cloudSIMCtx, stopCloudSIM := context.WithCancel(context.Background())
	defer stopCloudSIM()
	cloudSIMDone := make(chan struct{})
	go func() {
		defer close(cloudSIMDone)
		if cloudSIM != nil {
			cloudSIM.run(cloudSIMCtx, voiceGW)
		}
	}()

	logger.Info("所有服务已启动")

	quit := make(chan os.Signal, 2)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)

	// 8. 等待关闭信号
	var sig os.Signal
	select {
	case sig = <-quit:
		logger.Info("收到关闭信号", "signal", sig.String())
	case err := <-apiErrCh:
		logger.Error("API 服务器失败", "err", err)
	}
	logger.Info("正在优雅关闭所有服务...")

	// 9. 优雅关闭
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 18*time.Second)
	defer shutdownCancel()

	done := make(chan struct{})
	go func() {
		stopCloudSIM()
		select {
		case <-cloudSIMDone:
		case <-shutdownCtx.Done():
		}
		if err := apiServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("关闭 API 服务器时出错", "err", err)
		}

		if notifyMgr != nil {
			notifyMgr.Close()
		}

		trafficSampler.Stop()

		if err := proxyMgr.Shutdown(shutdownCtx); err != nil {
			logger.Error("关闭代理实例时出错", "err", err)
		}

		// 关闭语音网关
		if voiceGW != nil {
			if err := voiceGW.Stop(); err != nil {
				logger.Error("关闭语音网关时出错", "err", err)
			}
		}

		if err := pool.ShutdownContext(shutdownCtx); err != nil {
			logger.Error("关闭工作器池时出错", "err", err)
		}
		qmi.StopStartedProxy()
		close(done)
	}()

	select {
	case <-done:
	case <-quit:
	case <-time.After(20 * time.Second):
		logger.Warn("关闭超时，强制退出")
	}

	logger.Info("再见!")
}

func archiveRuntimeConfig(value config.ArchiveConfig) webdavarchive.RuntimeConfig {
	return webdavarchive.RuntimeConfig{
		Enabled: value.Enabled, Endpoint: value.Endpoint, Username: value.Username,
		Password: value.Password, BasePath: value.BasePath,
		Interval: time.Duration(value.IntervalHours) * time.Hour, RetentionDays: value.RetentionDays,
		AutoCleanup: value.AutoCleanup, IncludeSMS: value.IncludeSMS,
		IncludeCalls: value.IncludeCalls, IncludeRecordings: value.IncludeRecordings,
	}
}

func phoneAutoAnswerDevices(devices map[string]config.AutoAnswerDeviceConfig) map[string]phone.AutoAnswerDeviceConfig {
	result := make(map[string]phone.AutoAnswerDeviceConfig, len(devices))
	for deviceID, deviceConfig := range devices {
		result[deviceID] = phone.AutoAnswerDeviceConfig{
			Enabled: deviceConfig.Enabled, Delay: time.Duration(deviceConfig.DelaySeconds) * time.Second,
		}
	}
	return result
}

func availableRealtimeCodecs(transcoder *audiotranscode.Transcoder) []string {
	available := make([]string, 0, 2)
	for _, codec := range []string{"AMR-WB", "AMR", "EVS"} {
		if err := transcoder.ValidateRealtimeCodec(codec); err != nil {
			logger.Warn("实时语音编解码器不可用", "codec", codec, "err", err)
			continue
		}
		available = append(available, codec)
	}
	return available
}
