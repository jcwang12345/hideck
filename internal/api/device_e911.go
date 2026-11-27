package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/e911"
	"github.com/yibaiba/hideck/pkg/logger"
)

func e911ErrorStatus(err error) int {
	switch {
	case errors.Is(err, e911.ErrNotSupported), errors.Is(err, e911.ErrProviderUnavailable):
		return http.StatusBadRequest
	case errors.Is(err, e911.ErrIdentityUnavailable):
		return http.StatusConflict
	case errors.Is(err, e911.ErrChallengeIncomplete):
		return http.StatusNotImplemented
	case errors.Is(err, e911.ErrCarrierWebsheetAbsent):
		return http.StatusBadGateway
	case e911ErrorIsTimeout(err):
		return http.StatusGatewayTimeout
	default:
		return e911StageError(err).status
	}
}

func e911ErrorCode(err error) string {
	switch {
	case errors.Is(err, e911.ErrNotSupported):
		return "e911_not_supported"
	case errors.Is(err, e911.ErrIdentityUnavailable):
		return "e911_identity_unavailable"
	case errors.Is(err, e911.ErrProviderUnavailable):
		return "e911_provider_unavailable"
	case errors.Is(err, e911.ErrChallengeIncomplete):
		return "e911_challenge_not_implemented"
	case errors.Is(err, e911.ErrCarrierWebsheetAbsent):
		return "e911_websheet_unavailable"
	case e911ErrorIsTimeout(err):
		return "e911_network_timeout"
	default:
		return e911StageError(err).code
	}
}

func e911ErrorMessage(err error) string {
	switch {
	case errors.Is(err, e911.ErrNotSupported):
		return "当前 SIM 或设备不支持 E911 地址设置"
	case errors.Is(err, e911.ErrIdentityUnavailable):
		return "SIM 或设备身份信息不完整，请稍后重试"
	case errors.Is(err, e911.ErrProviderUnavailable):
		return "当前运营商暂不支持 E911 地址设置"
	case errors.Is(err, e911.ErrChallengeIncomplete):
		return "E911 认证尚未完成，请检查 SIM 卡认证能力"
	case errors.Is(err, e911.ErrCarrierWebsheetAbsent):
		return "运营商未返回 E911 地址设置页面"
	case e911ErrorIsTimeout(err):
		return "连接运营商 E911 服务超时，请检查前置代理或网络连接后重试"
	default:
		return e911StageError(err).message
	}
}

type e911StageResponse struct {
	status  int
	code    string
	message string
}

func e911StageError(err error) e911StageResponse {
	var failure *e911.StartFailure
	if errors.As(err, &failure) {
		switch failure.Stage {
		case e911.StageRoute:
			return e911StageResponse{http.StatusInternalServerError, "e911_route_failed", "E911 专用代理配置异常，请检查代理路由"}
		case e911.StageCarrierRequest:
			return e911StageResponse{http.StatusBadGateway, "e911_carrier_connection_failed", "无法连接运营商 E911 授权服务"}
		case e911.StageCarrierHTTP:
			return e911StageResponse{http.StatusBadGateway, "e911_carrier_http_error", fmt.Sprintf("运营商 E911 授权服务返回 HTTP %d", failure.CarrierStatus)}
		case e911.StageCarrierResponse:
			return e911StageResponse{http.StatusBadGateway, "e911_carrier_response_invalid", "无法处理运营商返回的 E911 授权响应"}
		case e911.StageSIMAuth:
			return e911StageResponse{http.StatusBadGateway, "e911_sim_auth_failed", "SIM 无法完成 E911 授权鉴权"}
		case e911.StageChallenge:
			return e911StageResponse{http.StatusBadGateway, "e911_challenge_invalid", "E911 授权挑战校验失败"}
		case e911.StageWebsheet:
			return e911StageResponse{http.StatusInternalServerError, "e911_websheet_start_failed", "未能创建 E911 地址设置会话"}
		}
	}
	return e911StageResponse{http.StatusInternalServerError, "e911_start_failed", "E911 地址设置启动失败，请稍后重试"}
}

func e911ErrorIsTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var networkError net.Error
	return errors.As(err, &networkError) && networkError.Timeout()
}

func (s *Server) handleDeviceE911Websheet(c *gin.Context) {
	principal, ok := CurrentPrincipal(c)
	if !ok {
		abortAuthorization(c, http.StatusUnauthorized, "unauthorized", "未授权")
		return
	}
	coord := &e911.Coordinator{
		OwnerUserID: principal.UserID,
		Pool:        s.pool,
		Websheets:   s.websheets,
	}
	deviceID := deviceIDParam(c)
	info, err := coord.StartWebsheet(c.Request.Context(), deviceID)
	if err != nil {
		status, code := e911ErrorStatus(err), e911ErrorCode(err)
		var failure *e911.StartFailure
		if errors.As(err, &failure) {
			logger.Warn("E911 地址设置启动失败", "device", deviceID, "code", code,
				"stage", string(failure.Stage), "carrier_status", failure.CarrierStatus,
				"requests", failure.Requests, "sim_result", failure.SIMResult)
		}
		c.JSON(status, gin.H{"status": "error", "code": code, "message": e911ErrorMessage(err)})
		return
	}
	c.JSON(http.StatusCreated, info)
}
