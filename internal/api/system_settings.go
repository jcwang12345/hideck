package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/pkg/logger"

	"github.com/gin-gonic/gin"
)

type systemSettingsPayload struct {
	OpenWRTDynamicInterfaces bool `json:"openwrt_dynamic_interfaces"`
}

func (s *Server) handleGetSystemSettings(c *gin.Context) {
	enabled := false
	if s.pool != nil {
		enabled = s.pool.OpenWRTDynamicInterfacesEnabled()
	} else if s.fullCfg != nil {
		s.systemConfigMu.RLock()
		enabled = s.fullCfg.System.OpenWRTDynamicInterfaces
		s.systemConfigMu.RUnlock()
	}
	c.JSON(http.StatusOK, systemSettingsPayload{OpenWRTDynamicInterfaces: enabled})
}

func (s *Server) handleUpdateSystemSettings(c *gin.Context) {
	var request systemSettingsPayload
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "参数错误"})
		return
	}
	if s.pool == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "设备池未初始化"})
		return
	}

	previous := s.pool.OpenWRTDynamicInterfacesEnabled()
	if err := s.pool.ConfigureOpenWRTDynamicInterfaces(c.Request.Context(), request.OpenWRTDynamicInterfaces); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": err.Error()})
		return
	}
	system := config.SystemConfig{}
	if s.fullCfg != nil {
		s.systemConfigMu.RLock()
		system = s.fullCfg.System
		s.systemConfigMu.RUnlock()
	}
	system.OpenWRTDynamicInterfaces = request.OpenWRTDynamicInterfaces
	if err := config.UpdateSystemInFile(s.configPath, system); err != nil {
		rollbackErr := rollbackOpenWRTSetting(s, previous)
		logger.Error("写入 OpenWrt 动态接口映射配置失败", "err", err, "rollback_err", rollbackErr)
		message := "写入配置文件失败: " + err.Error()
		if rollbackErr != nil {
			message += "; 运行时回滚失败: " + rollbackErr.Error()
		}
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": message})
		return
	}
	if s.fullCfg != nil {
		s.systemConfigMu.Lock()
		s.fullCfg.System = system
		s.systemConfigMu.Unlock()
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "applied": true})
}

func rollbackOpenWRTSetting(s *Server, enabled bool) error {
	if s == nil || s.pool == nil {
		return errors.New("设备池未初始化")
	}
	return s.pool.ConfigureOpenWRTDynamicInterfaces(context.Background(), enabled)
}

type outboundCallLimitSettings struct {
	PerDay   int    `json:"per_day"`
	Timezone string `json:"timezone"`
}

func (s *Server) handleGetOutboundCallLimit(c *gin.Context) {
	if s.pool == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": device.ErrOutboundLimiterUnavailable.Error()})
		return
	}
	limit, err := s.pool.CallNumberDailyLimit()
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, outboundCallLimitSettings{PerDay: limit.PerDay, Timezone: limit.Zone})
}

func (s *Server) handleUpdateOutboundCallLimit(c *gin.Context) {
	var request struct {
		PerDay int `json:"per_day"`
	}
	if err := c.ShouldBindJSON(&request); err != nil || request.PerDay < 1 || request.PerDay > outbound.MaxCallNumberDailyLimit {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": fmt.Sprintf("每日外呼上限必须是 1 至 %d 的整数", outbound.MaxCallNumberDailyLimit)})
		return
	}
	if s.pool == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": device.ErrOutboundLimiterUnavailable.Error()})
		return
	}
	limit, err := s.pool.SaveCallNumberDailyLimit(request.PerDay, func(limit outbound.CallNumberDaily) error {
		return config.UpdateCallNumberDailyLimitInFile(s.configPath, limit)
	})
	if errors.Is(err, device.ErrOutboundLimiterUnavailable) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": err.Error()})
		return
	}
	if err != nil {
		logger.Error("保存每号每日外呼上限失败", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "保存每日外呼上限失败，请检查服务端配置文件"})
		return
	}
	c.JSON(http.StatusOK, outboundCallLimitSettings{PerDay: limit.PerDay, Timezone: limit.Zone})
}
