package main

import (
	"context"
	"os/signal"
	"syscall"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/api"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/proxy/server"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/internal/terminalvoice"
	"github.com/yibaiba/hideck/internal/volte"
	"github.com/yibaiba/hideck/pkg/logger"
)

func runNetworkTerminal(agent *terminal.Agent, cfg *config.Config, pool *device.Pool, voice *voicehost.Gateway, proxyMgr *server.Manager, configPath string) {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	defer qmi.StopStartedProxy()
	logger.Info("插卡终端已启动，正在连接中心平台")
	handler := api.NewTerminalDeviceHandler(cfg, pool, voice, proxyMgr, configPath)
	gateway := &volte.Mux{IMS: voice, Native: pool.NativeVoLTEController(), IsNative: pool.IsNativeVoLTE,
		Modem: pool.ModemVoiceController(), IsModem: pool.IsModemVoice, VoiceUsesProxy: pool.VoiceUsesProxy}
	whisper := callquality.Whisper{
		Executable:  "data/call-quality/terminal-model/whisper-cli",
		Model:       "data/call-quality/terminal-model/ggml-tiny.bin",
		TempDir:     "data/call-quality/terminal-work",
		LowPriority: true,
	}
	qualityDone := make(chan struct{})
	go func() {
		defer close(qualityDone)
		callquality.RunTerminalTranscription(ctx, agent, whisper, func() bool {
			for _, device := range pool.GetAllWorkers() {
				if device != nil && voice.ActiveCall(device.ID) != nil {
					return false
				}
			}
			return true
		})
	}()
	agent.RunSession(ctx, func(ctx context.Context, session *terminal.Session) terminal.Handler {
		return terminalvoice.Connect(ctx, session, gateway, pool.GuardTerminalDial, handler)
	}, func(err error) {
		logger.Warn("插卡终端连接中断，稍后重连", "err", err)
	})
	shutdownCtx, stop := context.WithTimeout(context.Background(), 18*time.Second)
	defer stop()
	if err := proxyMgr.Shutdown(shutdownCtx); err != nil {
		logger.Warn("关闭插卡终端代理失败", "err", err)
	}
	if err := voice.Stop(); err != nil {
		logger.Error("关闭终端语音网关失败", "err", err)
	}
	if err := pool.ShutdownContext(shutdownCtx); err != nil {
		logger.Error("关闭终端设备工作器失败", "err", err)
	}
	select {
	case <-qualityDone:
	case <-shutdownCtx.Done():
	}
}
