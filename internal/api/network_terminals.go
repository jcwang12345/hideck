package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/data/repo"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/proxy/server"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
)

const maxTerminalBody = 256 << 10
const localCardsDisabledMessage = "中心服务器仅管理插卡终端，请选择远端终端"

func operationRequiresTerminal(path, method string) bool {
	return (path == "/devices" && method != http.MethodGet) ||
		strings.HasPrefix(path, "/devices/") || strings.HasPrefix(path, "/proxy-instances/")
}

type terminalRoute struct {
	method  string
	path    string
	handler func(*Server, *gin.Context)
}

// Only device operations that can complete as a JSON request are forwarded.
// Keep the terminal's in-process router restricted to the same operations.
var terminalDeviceRoutes = []terminalRoute{
	{http.MethodGet, "/devices/:device_id/ut/simservs", (*Server).handleUtGet},
	{http.MethodPut, "/devices/:device_id/ut/simservs", (*Server).handleUtPut},
	{http.MethodGet, "/cards/:iccid/policy", (*Server).handleGetCardPolicy},
	{http.MethodPut, "/cards/:iccid/policy", (*Server).handlePutCardPolicy},
	{http.MethodGet, "/upstream-proxies", (*Server).handleListUpstreamProxies},
	{http.MethodPost, "/upstream-proxies", (*Server).handleCreateUpstreamProxy},
	{http.MethodPut, "/upstream-proxies/:proxy_id", (*Server).handleUpdateUpstreamProxy},
	{http.MethodDelete, "/upstream-proxies/:proxy_id", (*Server).handleDeleteUpstreamProxy},
	{http.MethodPost, "/upstream-proxies/:proxy_id/actions/probe", (*Server).handleProbeUpstreamProxy},
	{http.MethodGet, "/upstream-proxy-countries", (*Server).handleListUpstreamProxyCountries},
	{http.MethodGet, "/upstream-proxy-country-rules", (*Server).handleListUpstreamProxyCountryRules},
	{http.MethodPut, "/upstream-proxy-country-rules/:country_code", (*Server).handleUpsertUpstreamProxyCountryRule},
	{http.MethodDelete, "/upstream-proxy-country-rules/:country_code", (*Server).handleDeleteUpstreamProxyCountryRule},
	{http.MethodGet, "/proxy-instances/overview", (*Server).handleProxyOverview},
	{http.MethodPut, "/proxy-instances/config", (*Server).handleProxyUpdateConfig},
	{http.MethodGet, "/proxy-instances/:instance_id", (*Server).handleProxyInstanceGet},
	{http.MethodPost, "/proxy-instances/:instance_id/actions/start", (*Server).handleProxyInstanceStart},
	{http.MethodPost, "/proxy-instances/:instance_id/actions/stop", (*Server).handleProxyInstanceStop},
	{http.MethodPost, "/proxy-instances/:instance_id/actions/restart", (*Server).handleProxyInstanceRestart},
	{http.MethodGet, "/devices", (*Server).handleDeviceMgmtList},
	{http.MethodPost, "/devices", (*Server).handleDeviceMgmtAddDevice},
	{http.MethodGet, "/devices/discovered", (*Server).handleDeviceMgmtDiscovered},
	{http.MethodPost, "/devices/actions/rescan", (*Server).handleDeviceRescan},
	{http.MethodGet, "/devices/:device_id/status", (*Server).handleStatusDetail},
	{http.MethodGet, "/devices/:device_id/overview", (*Server).handleDeviceMgmtOverviewLite},
	{http.MethodGet, "/devices/:device_id/config", (*Server).handleDeviceMgmtGetDeviceConfig},
	{http.MethodPut, "/devices/:device_id", (*Server).handleDeviceMgmtUpdateDevice},
	{http.MethodDelete, "/devices/:device_id", (*Server).handleDeviceMgmtDeleteDevice},
	{http.MethodPost, "/devices/:device_id/actions/refresh", (*Server).handleDeviceMgmtRefreshInfo},
	{http.MethodPost, "/devices/:device_id/actions/retry-sim-pin", (*Server).handleDeviceMgmtRetryPCSCPIN},
	{http.MethodPost, "/devices/:device_id/actions/reboot", (*Server).handleDeviceMgmtReboot},
	{http.MethodPost, "/devices/:device_id/actions/at", (*Server).handleDeviceMgmtExecuteAT},
	{http.MethodPost, "/devices/:device_id/actions/ussd", (*Server).handleDeviceMgmtExecuteUSSD},
	{http.MethodPost, "/devices/:device_id/actions/ussd/continue", (*Server).handleDeviceMgmtContinueUSSD},
	{http.MethodPost, "/devices/:device_id/actions/ussd/cancel", (*Server).handleDeviceMgmtCancelUSSD},
	{http.MethodPatch, "/devices/:device_id/usbnet-mode", (*Server).handleDeviceMgmtSetUSBNetMode},
	{http.MethodPatch, "/devices/:device_id/flight-mode", (*Server).handleDeviceMgmtSetFlightMode},
	{http.MethodPatch, "/devices/:device_id/network", (*Server).handleDeviceNetworkPatch},
	{http.MethodPatch, "/devices/:device_id/vowifi", (*Server).handleDeviceVoWiFiPatch},
	{http.MethodPost, "/devices/:device_id/vowifi/actions/reconnect", (*Server).handleDeviceMgmtReconnectVoWiFi},
	{http.MethodGet, "/devices/:device_id/operator_selection", (*Server).handleDeviceMgmtGetOperatorSelection},
	{http.MethodGet, "/devices/:device_id/operator_selection/scan", (*Server).handleDeviceMgmtOperatorScan},
	{http.MethodPost, "/devices/:device_id/operator_selection", (*Server).handleDeviceMgmtSetOperatorSelection},
	{http.MethodGet, "/devices/:device_id/esim", (*Server).handleEsimGetOverview},
	{http.MethodGet, "/devices/:device_id/esim/profiles", (*Server).handleEsimListProfiles},
	{http.MethodGet, "/devices/:device_id/esim/notifications", (*Server).handleEsimListNotifications},
	{http.MethodGet, "/devices/:device_id/esim/eids", (*Server).handleEsimGetEID},
	{http.MethodGet, "/devices/:device_id/esim/chip-info", (*Server).handleEsimGetChipInfo},
	{http.MethodPost, "/devices/:device_id/esim/actions/disable", (*Server).handleEsimDisableProfile},
	{http.MethodPost, "/devices/:device_id/esim/actions/switch", (*Server).handleEsimSwitchProfile},
	{http.MethodPost, "/devices/:device_id/esim/notifications/:sequence/actions/retry", (*Server).handleEsimRetryNotification},
	{http.MethodPatch, "/devices/:device_id/esim/profiles/:iccid", (*Server).handleEsimRenameProfile},
	{http.MethodDelete, "/devices/:device_id/esim/profiles/:iccid", (*Server).handleEsimDeleteProfile},
	{http.MethodPost, "/devices/:device_id/esim/profiles/:iccid/actions/recover-lebara-identity", (*Server).handleEsimRecoverLebaraIdentity},
}

var terminalRouteByOperation = func() map[string]terminalRoute {
	routes := make(map[string]terminalRoute, len(terminalDeviceRoutes))
	for _, route := range terminalDeviceRoutes {
		routes[route.method+" "+route.path] = route
	}
	return routes
}()

func (s *Server) SetNetworkTerminals(hub *terminal.Hub) {
	s.networkTerminals = hub
	if s.notifyMgr != nil {
		if hub == nil {
			s.notifyMgr.CommandService().SetTerminalHandler(nil)
		} else {
			s.notifyMgr.CommandService().SetTerminalHandler(s.runTerminalCommand)
		}
	}
	if hub != nil {
		s.terminalResources = newTerminalResourceCache(hub)
	} else {
		s.terminalResources = nil
	}
}

func (s *Server) SetTerminalCenterOnly(enabled bool) {
	s.terminalCenterOnly = enabled
}

func (s *Server) listNetworkTerminals(c *gin.Context) {
	terminals := []terminal.Status{}
	if s.networkTerminals != nil {
		terminals = s.networkTerminals.List()
	}
	c.JSON(http.StatusOK, gin.H{"terminals": terminals, "local_cards_enabled": !s.terminalCenterOnly})
}

func (s *Server) networkTerminalMiddleware(c *gin.Context) {
	path := strings.TrimPrefix(c.FullPath(), "/api")
	// Only a device collection uses a terminal selection from the query.
	var terminalID, localID string
	switch path {
	case "/devices", "/devices/discovered", "/devices/actions/rescan", "/cards/:iccid/policy":
		terminalID = c.Query("terminal_id")
	default:
		if strings.HasPrefix(path, "/proxy-instances/") || strings.HasPrefix(path, "/upstream-prox") {
			terminalID = strings.TrimSpace(c.Query("terminal_id"))
		}
		if strings.HasPrefix(path, "/devices/:device_id") {
			id := c.Param("device_id")
			if candidate, local, ok := terminal.ParseDeviceKey(id); ok {
				if existing, _ := config.GetDeviceByID(id); s.terminalCenterOnly || existing == nil {
					terminalID, localID = candidate, local
				}
			}
		}
	}
	if terminalID == "" || terminalID == "local" {
		if s.terminalCenterOnly && operationRequiresTerminal(path, c.Request.Method) {
			abortAuthorization(c, http.StatusForbidden, "local_cards_disabled", localCardsDisabledMessage)
			return
		}
		c.Next()
		return
	}
	principal, ok := CurrentPrincipal(c)
	if !ok || !principal.HasRole(identity.RoleAdmin) {
		abortAuthorization(c, http.StatusForbidden, "forbidden", "只有管理员可以管理网络终端")
		return
	}
	if s.networkTerminals == nil {
		c.Abort()
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "terminals_disabled", "message": "网络终端接入尚未启用"})
		return
	}
	switch path {
	case "/devices/:device_id/esim/actions/download":
		s.forwardTerminalProgress(c, terminalID, localID, terminalESIMDownload)
		return
	case "/devices/:device_id/operator_selection/scan/stream":
		s.forwardTerminalProgress(c, terminalID, localID, terminalOperatorScan)
		return
	case "/devices/:device_id/esim/actions/decode-activation", "/devices/:device_id/vowifi/calls", "/devices/:device_id/balance-queries", "/devices/:device_id/manual-balance":
		c.Next()
		return
	}
	c.Abort()
	operation := c.Request.Method + " " + path
	if _, supported := terminalRouteByOperation[operation]; !supported {
		c.JSON(http.StatusNotImplemented, gin.H{"code": "terminal_operation_unavailable", "message": "此操作暂未接入网络终端"})
		return
	}
	request := terminal.Request{Operation: operation, DeviceID: localID}
	for _, parameter := range c.Params {
		if parameter.Key != "device_id" {
			if request.Params == nil {
				request.Params = make(map[string]string)
			}
			request.Params[parameter.Key] = parameter.Value
		}
	}
	query := c.Request.URL.Query()
	query.Del("terminal_id")
	rail := ""
	if operation == "GET /devices" {
		rail = query.Get("rail")
		query.Del("rail")
	}
	request.Query = query.Encode()
	if c.Request.Body != nil {
		body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxTerminalBody))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				c.JSON(http.StatusRequestEntityTooLarge, gin.H{"message": "终端请求内容过大"})
			} else {
				c.JSON(http.StatusBadRequest, gin.H{"message": "无法读取终端请求"})
			}
			return
		}
		body = bytes.TrimSpace(body)
		if len(body) > 0 && !json.Valid(body) {
			c.JSON(http.StatusBadRequest, gin.H{"message": "终端请求必须使用 JSON"})
			return
		}
		request.Body = body
	}

	ctx := c.Request.Context()
	if c.Request.Method == http.MethodGet && path == "/devices" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
	}
	generation := s.networkTerminals.ConnectionGeneration(terminalID)
	var reply terminal.Reply
	var stale bool
	var err error
	if operation == "GET /devices" {
		reply, stale, err = s.terminalResources.readDeviceList(ctx, terminalID, generation, request)
	} else {
		reply, err = s.networkTerminals.Call(ctx, terminalID, request)
	}
	if err != nil {
		status := http.StatusServiceUnavailable
		code := "terminal_offline"
		message := "插卡终端不在线，请检查终端连接"
		switch {
		case errors.Is(err, terminal.ErrBusy):
			code, message = "terminal_busy", "插卡终端正忙，请稍后重试"
		case errors.Is(err, context.DeadlineExceeded):
			status, code, message = http.StatusGatewayTimeout, "terminal_timeout", "等待终端响应超时，请刷新设备状态"
		case !errors.Is(err, terminal.ErrOffline):
			status, code, message = http.StatusBadGateway, "terminal_error", "无法与插卡终端通信"
		}
		c.JSON(status, gin.H{"code": code, "message": message})
		return
	}
	if reply.Status < 200 || reply.Status > 599 || (len(reply.Body) != 0 && !json.Valid(reply.Body)) {
		c.JSON(http.StatusBadGateway, gin.H{"message": "终端返回无效响应"})
		return
	}
	if operation == "GET /devices/:device_id/esim" && reply.Status == http.StatusInternalServerError {
		// Older agents include the transport error in their generic scan failure.
		var legacy struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(reply.Body, &legacy) == nil && strings.HasSuffix(strings.TrimSpace(legacy.Error), "QMI 服务未就绪: UIM") {
			respondEsimUIMNotReady(c)
			return
		}
	}
	if reply.Status == http.StatusOK && c.Request.Method == http.MethodGet {
		switch path {
		case "/devices", "/devices/:device_id/overview", "/devices/:device_id/status":
			var project func(string, map[string]json.RawMessage)
			var inventory map[string]terminalDeviceResource
			if !stale && path != "/devices/:device_id/status" && (s.cloudSIMVoiceState != nil || rail == railWithPhone) {
				inventoryCtx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
				inventory = s.terminalResources.read(inventoryCtx, terminalID)
				cancel()
			}
			if stale {
				c.Header("X-Device-Inventory-Stale", "true")
				project = func(_ string, device map[string]json.RawMessage) {
					for _, field := range []string{"control_online", "healthy", "vowifi_active", "network_connected"} {
						device[field] = json.RawMessage("false")
					}
					for _, field := range []string{"vowifi_health", "vowifi_runtime", "rail_phone"} {
						delete(device, field)
					}
				}
			} else if path != "/devices/:device_id/status" && s.cloudSIMVoiceState != nil {
				project = func(id string, device map[string]json.RawMessage) {
					s.projectCloudSIMDeviceView(id, generation, device, path == "/devices/:device_id/overview", inventory)
				}
			}
			body, err := mapTerminalDeviceIDs(reply.Body, terminalID, path == "/devices/:device_id/status", project)
			if err != nil {
				c.JSON(http.StatusBadGateway, gin.H{"message": "无法读取终端设备状态"})
				return
			}
			if !stale && (rail == railWithPhone || rail == railIMEIOnly) {
				body = s.addTerminalRailIdentities(ctx, terminalID, body, inventory, rail == railWithPhone)
			}
			reply.Body = body
		}
	}
	c.Data(reply.Status, "application/json; charset=utf-8", reply.Body)
}

func mapTerminalDeviceIDs(body []byte, terminalID string, single bool, project func(string, map[string]json.RawMessage)) ([]byte, error) {
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, err
	}
	setID := func(device map[string]json.RawMessage) error {
		var id string
		if err := json.Unmarshal(device["id"], &id); err != nil {
			return err
		}
		key := terminal.DeviceKey(terminalID, id)
		if _, _, ok := terminal.ParseDeviceKey(key); !ok {
			return errors.New("invalid device ID from terminal")
		}
		device["id"], _ = json.Marshal(key)
		device["terminal_id"], _ = json.Marshal(terminalID)
		device["local_device_id"], _ = json.Marshal(id)
		if project != nil {
			project(key, device)
		}
		return nil
	}
	if single {
		if err := setID(payload); err != nil {
			return nil, err
		}
	} else {
		var devices []map[string]json.RawMessage
		if err := json.Unmarshal(payload["devices"], &devices); err != nil {
			return nil, err
		}
		for _, device := range devices {
			if err := setID(device); err != nil {
				return nil, err
			}
		}
		payload["devices"], _ = json.Marshal(devices)
	}
	return json.Marshal(payload)
}

func NewTerminalDeviceHandler(cfg *config.Config, pool *device.Pool, voice *voicehost.Gateway, proxyMgr *server.Manager, configPath string, remoteSIMDeviceIDs ...string) terminal.Handler {
	s := &Server{
		cfg: cfg.Server, fullCfg: cfg, pool: pool, voiceGW: voice, configPath: configPath,
		cardPolicies: databaseCardPolicyStore{}, proxyRepo: repo.NewDBRepo(), proxyMgr: proxyMgr,
	}
	s.backendSwitch = newDeviceBackendSwitchService(pool, configPath)
	if proxyMgr != nil {
		syncConfig := func() {
			if err := s.SyncProxyConfigs(); err != nil {
				logger.Warn("插卡终端代理配置同步失败", "err", err)
			}
		}
		pool.OnDataConnected(func(string) { syncConfig() })
		syncConfig()
	}
	return s.terminalDeviceHandler(remoteSIMDeviceIDs...)
}

func (s *Server) terminalDeviceHandler(remoteSIMDeviceIDs ...string) terminal.Handler {
	handleRemoteSIM := newTerminalSIMHandler(s.pool, remoteSIMDeviceIDs)
	if len(remoteSIMDeviceIDs) == 1 && remoteSIMDeviceIDs[0] == "*" {
		handleRemoteSIM = terminalSIMHandler(s.pool, s.pool.IsTerminalSIMReserved)
	}
	router := gin.New()
	router.RedirectTrailingSlash = false
	// A failed hardware handler should return an error to the center without
	// writing the request (which may contain identifiers or APDU data) to logs.
	router.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) {
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"message": "终端设备操作发生内部错误"})
	}))
	router.Use(s.mbnMutationMiddleware())
	for _, route := range terminalDeviceRoutes {
		router.Handle(route.method, route.path, func(c *gin.Context) { route.handler(s, c) })
	}
	return func(ctx context.Context, request terminal.Request) terminal.Reply {
		if request.Operation == terminalResourceInventoryOperation {
			return s.terminalResourceInventory(request)
		}
		switch request.Operation {
		case terminal.SIMSlotsOperation:
			if request.DeviceID != "" || len(request.Body) != 0 || request.Query != "" || len(request.Params) != 0 || request.Progress {
				return terminalSIMFailure(http.StatusBadRequest, "invalid_request")
			}
			return terminalSIMSuccess(s.pool.TerminalSIMSlots())
		case terminal.SIMIdentityOperation, terminal.SIMProfileOperation, terminal.SIMISIMIdentityOperation, terminal.SIMAKAOperation, terminal.SIMSMSCOperation:
			return handleRemoteSIM(ctx, request)
		case terminalESIMDownload, terminalOperatorScan:
			return s.terminalProgress(ctx, request)
		case terminalRotateOperation:
			return s.handleTerminalRotate(ctx, request)
		case terminalBalanceTransport:
			return s.handleTerminalBalance(ctx, request)
		case terminalVoiceTimedCall:
			return s.handleTerminalTimedCall(ctx, request)
		case terminalAutomationRun:
			return s.handleTerminalAutomation(ctx, request)
		case terminalSMSSubmit:
			return s.handleTerminalSMSSubmit(ctx, request)
		case terminalSMSInbox:
			return s.handleTerminalSMSInbox(ctx, request)
		case terminalVoiceSwitch, terminalVoiceReady, terminalVoiceRestore:
			return s.handleTerminalVoicePreparation(ctx, request)
		case terminalScheduledProfileSwitch:
			return s.handleTerminalScheduledProfileSwitch(ctx, request)
		}
		badRequest := terminal.Reply{Status: http.StatusBadRequest, Body: []byte(`{"message":"无效的终端设备请求"}`)}
		route, ok := terminalRouteByOperation[request.Operation]
		if !ok || len(request.Body) > maxTerminalBody {
			return badRequest
		}
		segments := strings.Split(route.path, "/")
		for index, segment := range segments {
			if !strings.HasPrefix(segment, ":") {
				continue
			}
			key := strings.TrimPrefix(segment, ":")
			value := request.Params[key]
			if key == "device_id" {
				value = request.DeviceID
			}
			if value == "" || value == "." || value == ".." || strings.ContainsAny(value, "/\\\x00") {
				return badRequest
			}
			segments[index] = value
		}
		target := &url.URL{Path: strings.Join(segments, "/"), RawQuery: request.Query}
		httpRequest, err := http.NewRequestWithContext(ctx, route.method, target.String(), bytes.NewReader(request.Body))
		if err != nil {
			return badRequest
		}
		httpRequest.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httpRequest)
		result := terminal.Reply{Status: recorder.Code, Body: recorder.Body.Bytes()}
		if len(result.Body) > 1<<20 || (len(result.Body) != 0 && !json.Valid(result.Body)) {
			return terminal.Reply{Status: http.StatusBadGateway, Body: []byte(`{"message":"终端返回无效响应"}`)}
		}
		return result
	}
}
