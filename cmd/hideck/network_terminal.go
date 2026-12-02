package main

import (
	"context"
	"os/signal"
	"syscall"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/api"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
)

func runNetworkTerminal(agent *terminal.Agent, cfg *config.Config, pool *device.Pool, voice *voicehost.Gateway, configPath string) {
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()
	defer qmi.StopStartedProxy()
	logger.Info("插卡终端已启动，正在连接中心平台")
	agent.Run(ctx, api.NewTerminalDeviceHandler(cfg, pool, voice, configPath), func(err error) {
		logger.Warn("插卡终端连接中断，稍后重连", "err", err)
	})
	shutdownCtx, stop := context.WithTimeout(context.Background(), 18*time.Second)
	defer stop()
	if err := voice.Stop(); err != nil {
		logger.Error("关闭终端语音网关失败", "err", err)
	}
	if err := pool.ShutdownContext(shutdownCtx); err != nil {
		logger.Error("关闭终端设备工作器失败", "err", err)
	}
}
