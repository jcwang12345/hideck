package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/pcsc"
	"github.com/yibaiba/hideck/internal/terminal"
)

func TestNetworkTerminalVoiceRouteDirectTestIsScoped(t *testing.T) {
	deviceID := terminal.DeviceKey("sim-dev", "wwan0")
	route := terminalDeviceResource{VoiceReady: true, Runtime: &voWiFiRuntimeDTO{TunnelReady: true, IMSReady: true}}
	require.False(t, networkTerminalVoiceRouteAllowed(deviceID, route, ""))
	require.False(t, networkTerminalVoiceRouteAllowed(deviceID, route, "sim-prod1"))
	require.True(t, networkTerminalVoiceRouteAllowed(deviceID, route, "sim-prod1, sim-dev"))
	route.Runtime.IMSReady = false
	require.False(t, networkTerminalVoiceRouteAllowed(deviceID, route, "sim-dev"))
	route.Runtime.ProxyID = "us-proxy"
	require.True(t, networkTerminalVoiceRouteAllowed(deviceID, route, ""))
}

func TestTerminalColdStartShowsUnpluggedModem(t *testing.T) {
	path := writeDeviceMgmtDiscoveryConfig(t, `devices:
- id: cold-start-fixture
  device_backend: qmi
  modem_imei: "000000000000001"
`)
	require.NoError(t, config.InitGlobalManager(path))
	cfg := config.GetConfig()
	require.Len(t, cfg.Devices, 1)
	pool := device.NewPool(cfg)
	t.Cleanup(func() { _ = pool.Shutdown() })
	_, err := pool.AddWorkerFromConfig(cfg.Devices[0])
	require.ErrorContains(t, err, "未找到匹配 IMEI 的设备")
	handle := (&Server{pool: pool}).terminalDeviceHandler()
	response := handle(t.Context(), terminal.Request{Operation: "GET /devices"})
	require.Equal(t, http.StatusOK, response.Status, string(response.Body))
	var payload struct {
		Devices []struct {
			ID              string `json:"id"`
			LifecyclePhase  string `json:"lifecycle_phase"`
			PhysicalPresent *bool  `json:"physical_present"`
			Running         bool   `json:"running"`
		} `json:"devices"`
	}
	require.NoError(t, json.Unmarshal(response.Body, &payload))
	require.Len(t, payload.Devices, 1)
	modem := payload.Devices[0]
	require.Equal(t, "cold-start-fixture", modem.ID)
	require.Equal(t, "offline", modem.LifecyclePhase)
	require.NotNil(t, modem.PhysicalPresent)
	require.False(t, *modem.PhysicalPresent)
	require.False(t, modem.Running)
}

func TestNetworkTerminalDeviceManagement(t *testing.T) {
	s, login := newIdentityAPITestServer(t)
	admin, _ := loginIdentityAPI(t, login, "admin", "CorrectHorse9!")
	user, err := s.identityService.CreateUser(t.Context(), "terminal-member", "MemberPassword9!", identity.RoleMember)
	require.NoError(t, err)
	member, _ := loginIdentityAPI(t, login, user.Username, "MemberPassword9!")
	path := writeDeviceMgmtDiscoveryConfig(t, "devices: []\n")
	require.NoError(t, config.InitGlobalManager(path))
	s.pool = device.NewPool(config.GetConfig())

	ids := []string{"rack-a", "rack-b"}
	keys := []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}
	enrolled := make([]terminal.Credential, len(ids))
	for index, id := range ids {
		digest := sha256.Sum256([]byte(keys[index]))
		enrolled[index] = terminal.Credential{ID: id, Name: "Terminal " + id, TokenSHA256: hex.EncodeToString(digest[:])}
	}
	inactive := s.newRouter()
	inactiveReply := performIdentityRequest(inactive, http.MethodPost, "/api/devices?terminal_id=rack-b", admin, `{"config":{"id":"wwan0"}}`)
	require.Equal(t, http.StatusServiceUnavailable, inactiveReply.Code)
	require.Empty(t, config.ListDevices())
	local := performIdentityRequest(inactive, http.MethodGet, "/api/devices", admin, "")
	require.Equal(t, http.StatusOK, local.Code)
	require.JSONEq(t, `{"devices":[],"device_limit":30}`, local.Body.String())

	hub, err := terminal.NewHub(enrolled)
	require.NoError(t, err)
	s.SetNetworkTerminals(hub)
	s.SetTerminalCenterOnly(true)
	router := s.newRouter()
	server := httptest.NewServer(router)
	defer server.Close()

	var lock sync.Mutex
	added := map[string]bool{}
	listBusy := map[string]bool{}
	start := func(index int) (stop context.CancelFunc, done <-chan struct{}) {
		id := ids[index]
		tokenFile := filepath.Join(t.TempDir(), "terminal.token")
		require.NoError(t, os.WriteFile(tokenFile, []byte(keys[index]), 0600))
		agent, err := terminal.NewAgent(id, server.URL, tokenFile)
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		finished := make(chan struct{})
		go func() {
			defer close(finished)
			agent.Run(ctx, func(rpcCtx context.Context, request terminal.Request) terminal.Reply {
				lock.Lock()
				defer lock.Unlock()
				switch request.Operation {
				case "GET /devices":
					if listBusy[id] {
						return terminal.Reply{Status: http.StatusServiceUnavailable, Body: []byte(`{"code":"terminal_busy"}`)}
					}
					if request.Query != "" {
						return terminal.Reply{Status: 400}
					}
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"devices":[
						{"id":"wwan0","name":%q,"modem":{"imei":"354000012345678","iccid":"8901000000000000071F"}},
						{"id":"replacement","modem":{"imei":"355000012345678","iccid":"8901000000000000072"}},
						{"id":"missing","physical_present":false,"modem":{"iccid":"8901000000000000071"}},
						{"id":"switching","modem":{"imei":"355000012345679","iccid":"8901000000000000071"}}
						],"device_limit":30}`, id))}
				case "GET /devices/:device_id/config":
					if request.DeviceID == "missing" {
						return terminal.Reply{Status: 200, Body: []byte(`{"config":{"modem_imei":"355100012345670"}}`)}
					}
					return terminal.Reply{Status: 404}
				case terminalResourceInventoryOperation:
					return terminal.Reply{Status: 200, Body: []byte(`[
						{"id":"wwan0","online":true,"iccid":"8901000000000000071","imsi":"310240123456789","number":"+12025550171"},
						{"id":"replacement","online":true,"iccid":"8901000000000000071","number":"+12025550171"},
						{"id":"missing","online":true,"iccid":"8901000000000000071","number":"+12025550171"},
						{"id":"switching","online":true,"switching":true,"iccid":"8901000000000000071","number":"+12025550171"}
					]`)}
				case "GET /devices/:device_id/overview":
					iccid := "8901000000000000071"
					if request.Query == "stale=1" {
						iccid = "8901000000000000072"
					}
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"devices":[{"id":%q,"name":%q,"modem":{"iccid":%q},"vowifi_active":false}]}`, request.DeviceID, id, iccid))}
				case "GET /devices/discovered":
					if request.Query != "with_imei=1" {
						return terminal.Reply{Status: 400}
					}
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"devices":[{"control_path":%q,"configured":%t}]}`, "/dev/"+id, added[id]))}
				case "POST /devices":
					added[id] = json.Valid(request.Body)
					return terminal.Reply{Status: 200, Body: []byte(`{"started":true}`)}
				case terminalESIMDownload:
					if request.DeviceID != "wwan0" || !request.Progress {
						return terminal.Reply{Status: 400}
					}
					_ = terminal.SendProgress(rpcCtx, json.RawMessage(`{"step":"progress","msg":"install","pct":65}`))
					return terminal.Reply{Status: 200, Body: []byte(`{"step":"done","pct":100}`)}
				case "GET /devices/:device_id/esim":
					return terminal.Reply{Status: 500, Body: []byte(`{"error":"未发现任何 eUICC: open logical channel: QMI 服务未就绪: UIM"}`)}
				case "GET /upstream-proxies":
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`[{"id":%q}]`, id))}
				case "POST /devices/:device_id/actions/at":
					if request.DeviceID != "wwan0" {
						return terminal.Reply{Status: 404}
					}
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"response":%q}`, id))}
				default:
					return terminal.Reply{Status: 501}
				}
			}, nil)
		}()
		t.Cleanup(func() { cancel(); <-finished })
		return cancel, finished
	}
	stopA, doneA := start(0)
	_, _ = start(1)
	require.Eventually(t, func() bool {
		statuses := hub.List()
		return statuses[0].Online && statuses[1].Online
	}, 3*time.Second, 10*time.Millisecond)
	cloudID := terminal.DeviceKey("rack-a", "wwan0")
	cloudGeneration := hub.ConnectionGeneration("rack-a")
	s.SetCloudSIMVoiceState(func(id string) (CloudSIMVoiceState, bool) {
		return CloudSIMVoiceState{
			Generation: cloudGeneration,
			Identity:   terminal.SIMIdentity{ICCID: "8901000000000000071", IMSI: "310240123456789"},
			Number:     "+12025550211",
			Runtime: runtimehost.State{DeviceID: cloudID, Phase: "ready", ProxyID: "center-egress",
				SIMReady: true, AccessReady: true, TunnelReady: true, IMSReady: true},
		}, id == cloudID
	})

	request := func(method, path, token, body string, status int) string {
		t.Helper()
		res := performIdentityRequest(router, method, path, token, body)
		require.Equal(t, status, res.Code, "%s %s: %s", method, path, res.Body.String())
		return res.Body.String()
	}

	list := request(http.MethodGet, "/api/terminals", admin, "", 200)
	require.Contains(t, list, "rack-a")
	require.Contains(t, list, "rack-b")
	require.Contains(t, list, `"local_cards_enabled":false`)
	lock.Lock()
	listBusy["rack-a"] = true
	lock.Unlock()
	request(http.MethodGet, "/api/devices?terminal_id=rack-a", admin, "", http.StatusServiceUnavailable)
	lock.Lock()
	delete(listBusy, "rack-a")
	lock.Unlock()
	request(http.MethodGet, "/api/devices?terminal_id=rack-a", admin, "", http.StatusOK)
	lock.Lock()
	listBusy["rack-a"] = true
	lock.Unlock()
	stale := performIdentityRequest(router, http.MethodGet, "/api/devices?terminal_id=rack-a&rail=1", admin, "")
	require.Equal(t, http.StatusOK, stale.Code, stale.Body.String())
	require.Equal(t, "true", stale.Header().Get("X-Device-Inventory-Stale"))
	require.Contains(t, stale.Body.String(), cloudID)
	require.Contains(t, stale.Body.String(), `"control_online":false`)
	require.NotContains(t, stale.Body.String(), `"vowifi_runtime"`)
	lock.Lock()
	delete(listBusy, "rack-a")
	lock.Unlock()
	esimPending := request(http.MethodGet, "/api/devices/"+cloudID+"/esim", admin, "", http.StatusServiceUnavailable)
	require.Contains(t, esimPending, esimUIMNotReadyCode)
	require.NotContains(t, esimPending, "未发现任何 eUICC")
	request(http.MethodGet, "/api/terminals", "", "", 401)
	badAgent := httptest.NewRequest(http.MethodGet, terminal.ConnectPath, nil)
	badAgent.Header.Set("X-Sky-Card-Terminal", "rack-a")
	badAgent.Header.Set("Authorization", "Bearer "+keys[1])
	badResponse := httptest.NewRecorder()
	router.ServeHTTP(badResponse, badAgent)
	require.Equal(t, http.StatusUnauthorized, badResponse.Code)
	request(http.MethodGet, "/api/devices?terminal_id=rack-a", member, "", 403)
	request(http.MethodGet, "/api/devices?terminal_id=rack-a&rail=1", member, "", 403)
	emptyInventory := request(http.MethodGet, "/api/devices", admin, "", 200)
	require.JSONEq(t, `{"devices":[],"device_limit":0}`, emptyInventory)
	for _, operation := range []struct{ method, path string }{
		{http.MethodGet, "/api/devices/discovered?terminal_id=local"},
		{http.MethodPost, "/api/devices/actions/rescan"},
		{http.MethodPost, "/api/devices"},
		{http.MethodPost, "/api/devices/wwan0/actions/at"},
		{http.MethodGet, "/api/proxy-instances/overview"},
	} {
		body := request(operation.method, operation.path, admin, "", http.StatusForbidden)
		require.Contains(t, body, "local_cards_disabled")
	}
	for _, id := range ids {
		key := terminal.DeviceKey(id, "wwan0")
		inventory := request(http.MethodGet, "/api/devices?terminal_id="+id, admin, "", 200)
		require.Contains(t, inventory, key)
		require.Contains(t, inventory, `"device_limit":30`)
		require.Contains(t, inventory, `"local_device_id":"wwan0"`)
		require.NotContains(t, inventory, `"rail_imei"`)
		var rail struct{ Devices []deviceMgmtListItem }
		require.NoError(t, json.Unmarshal([]byte(request(http.MethodGet, "/api/devices?terminal_id="+id+"&rail=1", admin, "", 200)), &rail))
		require.Len(t, rail.Devices, 4)
		require.Equal(t, "354000012345678", rail.Devices[0].RailIMEI)
		if key == cloudID {
			require.Equal(t, "+12025550211", rail.Devices[0].RailPhone)
			require.True(t, rail.Devices[0].VoWiFiActive)
			require.NotNil(t, rail.Devices[0].VoWiFiRuntime)
			require.True(t, rail.Devices[0].VoWiFiRuntime.IMSReady)
		} else {
			require.Equal(t, "+12025550171", rail.Devices[0].RailPhone)
			require.Nil(t, rail.Devices[0].VoWiFiRuntime)
		}
		require.Empty(t, rail.Devices[1].RailPhone, "ICCID changed")
		require.Equal(t, "355100012345670", rail.Devices[2].RailIMEI)
		require.Empty(t, rail.Devices[2].RailPhone, "device absent")
		require.Empty(t, rail.Devices[3].RailPhone, "SIM switching")
		identities := request(http.MethodGet, "/api/devices?terminal_id="+id+"&rail=imei", admin, "", 200)
		require.Contains(t, identities, `"rail_imei":"355100012345670"`)
		require.NotContains(t, identities, `"rail_phone"`)
		detail := request(http.MethodGet, "/api/devices/"+key+"/overview", admin, "", 200)
		require.Contains(t, detail, key)
		if key == cloudID {
			require.Contains(t, detail, `"vowifi_active":true`)
			require.Contains(t, detail, `"ims_ready":true`)
			require.Contains(t, detail, `"local_phone":"+12025550211"`)
			stale := request(http.MethodGet, "/api/devices/"+key+"/overview?stale=1", admin, "", 200)
			require.Contains(t, stale, `"vowifi_active":false`)
			require.NotContains(t, stale, `"local_phone"`)
		}
		result := request(http.MethodPost, "/api/devices/"+key+"/actions/at", admin, `{"cmd":"AT"}`, 200)
		require.JSONEq(t, fmt.Sprintf(`{"response":%q}`, id), result)
		proxies := request(http.MethodGet, "/api/upstream-proxies?terminal_id="+id, admin, "", 200)
		require.JSONEq(t, fmt.Sprintf(`[{"id":%q}]`, id), proxies)
		stream := request(http.MethodGet, "/api/devices/"+key+"/esim/actions/download", admin, "", 200)
		require.Contains(t, stream, `data: {"step":"progress","msg":"install","pct":65}`)
		require.Contains(t, stream, `data: {"step":"done","pct":100}`)
	}
	request(http.MethodPost, "/api/devices?terminal_id=rack-b", admin, `{"config":{"id":"wwan2"}}`, 200)
	for index, id := range ids {
		body := request(http.MethodGet, "/api/devices/discovered?terminal_id="+id+"&with_imei=1", admin, "", 200)
		require.Contains(t, body, fmt.Sprintf(`"control_path":"/dev/%s"`, id))
		require.Contains(t, body, fmt.Sprintf(`"configured":%t`, index == 1))
	}
	request(http.MethodPost, "/api/devices/"+terminal.DeviceKey("rack-a", "wwan0")+"/vowifi/calls", admin, `{}`, 400)

	stopA()
	<-doneA
	require.Eventually(t, func() bool { return !hub.List()[0].Online }, 3*time.Second, 10*time.Millisecond)
	request(http.MethodGet, "/api/devices?terminal_id=rack-a", admin, "", 503)
	request(http.MethodGet, "/api/devices?terminal_id=rack-b", admin, "", 200)
	_, _ = start(0)
	require.Eventually(t, func() bool { return hub.List()[0].Online }, 3*time.Second, 10*time.Millisecond)
	listAfterReconnect := request(http.MethodGet, "/api/devices?terminal_id=rack-a", admin, "", 200)
	require.Contains(t, listAfterReconnect, `"vowifi_active":false`)
	require.NotContains(t, listAfterReconnect, `"vowifi_runtime"`)
}

func TestTerminalAdapterUsesExistingDiscovery(t *testing.T) {
	path := writeDeviceMgmtDiscoveryConfig(t, "devices: []\n")
	require.NoError(t, config.InitGlobalManager(path))
	restoreDiscoveryStubs(t)
	discoverQMIForMgmtFn = func() ([]device.QMIDevice, error) { return nil, nil }
	discoverCompatibleModemsFromQMIFn = func([]device.QMIDevice) ([]device.CompatibleModem, error) { return nil, nil }
	discoverPCSCReadersForMgmtFn = func(context.Context) ([]pcsc.Reader, error) {
		return []pcsc.Reader{{Name: "Test Reader", USBPath: "/sys/bus/usb/devices/1-2", CardPresent: true}}, nil
	}

	cfg := config.GetConfig()
	handler := NewTerminalDeviceHandler(cfg, device.NewPool(cfg), nil, nil, path)
	reply := handler(t.Context(), terminal.Request{Operation: "GET /devices/discovered", Query: "with_imei=1"})
	require.Equal(t, 200, reply.Status, "%s", reply.Body)
	require.Contains(t, string(reply.Body), "Test Reader")
	reply = handler(t.Context(), terminal.Request{Operation: "GET /devices/:device_id/config", DeviceID: "discovered/.."})
	require.Equal(t, 400, reply.Status)
	reply = handler(t.Context(), terminal.Request{Operation: "POST /system/uninstall"})
	require.Equal(t, 400, reply.Status)
}
