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

	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/pcsc"
	"github.com/yibaiba/hideck/internal/terminal"
)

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

	hub, err := terminal.NewHub(enrolled)
	require.NoError(t, err)
	s.SetNetworkTerminals(hub)
	router := s.newRouter()
	server := httptest.NewServer(router)
	defer server.Close()

	var lock sync.Mutex
	added := map[string]bool{}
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
			agent.Run(ctx, func(_ context.Context, request terminal.Request) terminal.Reply {
				lock.Lock()
				defer lock.Unlock()
				switch request.Operation {
				case "GET /devices":
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"devices":[{"id":"wwan0","name":%q}],"device_limit":20}`, id))}
				case "GET /devices/:device_id/overview":
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"devices":[{"id":%q,"name":%q}]}`, request.DeviceID, id))}
				case "GET /devices/discovered":
					if request.Query != "with_imei=1" {
						return terminal.Reply{Status: 400}
					}
					return terminal.Reply{Status: 200, Body: []byte(fmt.Sprintf(`{"devices":[{"control_path":%q,"configured":%t}]}`, "/dev/"+id, added[id]))}
				case "POST /devices":
					added[id] = json.Valid(request.Body)
					return terminal.Reply{Status: 200, Body: []byte(`{"started":true}`)}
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

	request := func(method, path, token, body string, status int) string {
		t.Helper()
		res := performIdentityRequest(router, method, path, token, body)
		require.Equal(t, status, res.Code, "%s %s: %s", method, path, res.Body.String())
		return res.Body.String()
	}

	list := request(http.MethodGet, "/api/terminals", admin, "", 200)
	require.Contains(t, list, "rack-a")
	require.Contains(t, list, "rack-b")
	request(http.MethodGet, "/api/terminals", "", "", 401)
	badAgent := httptest.NewRequest(http.MethodGet, terminal.ConnectPath, nil)
	badAgent.Header.Set("X-Sky-Card-Terminal", "rack-a")
	badAgent.Header.Set("Authorization", "Bearer "+keys[1])
	badResponse := httptest.NewRecorder()
	router.ServeHTTP(badResponse, badAgent)
	require.Equal(t, http.StatusUnauthorized, badResponse.Code)
	request(http.MethodGet, "/api/devices?terminal_id=rack-a", member, "", 403)
	local := request(http.MethodGet, "/api/devices", admin, "", 200)
	require.JSONEq(t, `{"devices":[],"device_limit":20}`, local)
	for _, id := range ids {
		key := terminal.DeviceKey(id, "wwan0")
		inventory := request(http.MethodGet, "/api/devices?terminal_id="+id, admin, "", 200)
		require.Contains(t, inventory, key)
		require.Contains(t, inventory, `"local_device_id":"wwan0"`)
		detail := request(http.MethodGet, "/api/devices/"+key+"/overview", admin, "", 200)
		require.Contains(t, detail, key)
		result := request(http.MethodPost, "/api/devices/"+key+"/actions/at", admin, `{"cmd":"AT"}`, 200)
		require.JSONEq(t, fmt.Sprintf(`{"response":%q}`, id), result)
	}
	request(http.MethodPost, "/api/devices?terminal_id=rack-b", admin, `{"config":{"id":"wwan2"}}`, 200)
	for index, id := range ids {
		body := request(http.MethodGet, "/api/devices/discovered?terminal_id="+id+"&with_imei=1", admin, "", 200)
		require.Contains(t, body, fmt.Sprintf(`"control_path":"/dev/%s"`, id))
		require.Contains(t, body, fmt.Sprintf(`"configured":%t`, index == 1))
	}
	request(http.MethodPost, "/api/devices/"+terminal.DeviceKey("rack-a", "wwan0")+"/vowifi/calls", admin, `{}`, 501)

	stopA()
	<-doneA
	require.Eventually(t, func() bool { return !hub.List()[0].Online }, 3*time.Second, 10*time.Millisecond)
	request(http.MethodGet, "/api/devices?terminal_id=rack-a", admin, "", 503)
	request(http.MethodGet, "/api/devices?terminal_id=rack-b", admin, "", 200)
	_, _ = start(0)
	require.Eventually(t, func() bool { return hub.List()[0].Online }, 3*time.Second, 10*time.Millisecond)
	request(http.MethodGet, "/api/devices?terminal_id=rack-a", admin, "", 200)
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
	handler := NewTerminalDeviceHandler(cfg, device.NewPool(cfg), nil, path)
	reply := handler(t.Context(), terminal.Request{Operation: "GET /devices/discovered", Query: "with_imei=1"})
	require.Equal(t, 200, reply.Status, "%s", reply.Body)
	require.Contains(t, string(reply.Body), "Test Reader")
	reply = handler(t.Context(), terminal.Request{Operation: "GET /devices/:device_id/config", DeviceID: "discovered/.."})
	require.Equal(t, 400, reply.Status)
	reply = handler(t.Context(), terminal.Request{Operation: "POST /system/uninstall"})
	require.Equal(t, 400, reply.Status)
}
