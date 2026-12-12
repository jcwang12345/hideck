package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/iniwex5/vowifi-go/runtimehost/messaging"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

type cloudSIMQuotaRecorder struct{ requests []outbound.Request }

func (r *cloudSIMQuotaRecorder) Consume(_ context.Context, req outbound.Request) error {
	r.requests = append(r.requests, req)
	return nil
}

func TestCloudSIMVoiceUsesCloudRegistrationAndVerifiesLiveProfile(t *testing.T) {
	const terminalID = "cloud-voice-test"
	const unavailableTerminal = "slow-card-reader"
	const sourceNumber = "+12025550171"
	first := terminal.SIMIdentity{ICCID: "8901000000000000071", IMSI: "310240000000171"}
	second := terminal.SIMIdentity{ICCID: "8901000000000000072", IMSI: "310260000000172"}
	localID, otherID := "reader-a", "reader-b"
	key := terminal.DeviceKey(terminalID, localID)
	otherKey := terminal.DeviceKey(terminalID, otherID)
	token := strings.Repeat("a", 40)
	digest := sha256.Sum256([]byte(token))
	slowToken := strings.Repeat("b", 40)
	slowDigest := sha256.Sum256([]byte(slowToken))
	hub, err := terminal.NewHub([]terminal.Credential{
		{ID: terminalID, Name: terminalID, TokenSHA256: hex.EncodeToString(digest[:])},
		{ID: unavailableTerminal, Name: unavailableTerminal, TokenSHA256: hex.EncodeToString(slowDigest[:])},
	})
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	httpServer := httptest.NewTLSServer(hub)
	t.Cleanup(httpServer.Close)
	directory := t.TempDir()
	tokenFile := filepath.Join(directory, "terminal.token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(token), 0600))
	caFile := filepath.Join(directory, "test-ca.pem")
	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: httpServer.Certificate().Raw})
	require.NoError(t, os.WriteFile(caFile, certificate, 0600))
	agent, err := terminal.NewAgentWithCA(terminalID, httpServer.URL, tokenFile, caFile)
	require.NoError(t, err)
	agentCtx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var card atomic.Pointer[terminal.SIMIdentity]
	card.Store(&first)
	var liveReads atomic.Int32
	var secondLiveReads atomic.Int32
	var localVoiceRequests atomic.Int32
	var inventoryReads atomic.Int32
	remoteRuntime := &voWiFiRuntimeDTO{DeviceID: localID, IMSReady: true, TunnelReady: true, ProxyID: "terminal-proxy"}
	inventory, err := json.Marshal([]terminalDeviceResource{
		{ID: localID, ICCID: first.ICCID, IMSI: first.IMSI, Online: true, VoiceBridge: true, VoiceReady: true, Runtime: remoteRuntime},
		{ID: otherID, ICCID: second.ICCID, IMSI: second.IMSI, Number: "+12025550172", Online: true, VoiceBridge: true},
	})
	require.NoError(t, err)
	go agent.Run(agentCtx, func(_ context.Context, req terminal.Request) terminal.Reply {
		switch req.Operation {
		case terminalResourceInventoryOperation:
			inventoryReads.Add(1)
			return terminal.Reply{Status: http.StatusOK, Body: inventory}
		case terminal.SIMIdentityOperation:
			if req.DeviceID == localID {
				switch liveReads.Add(1) {
				case 1:
					return terminal.Reply{Status: http.StatusConflict, Body: json.RawMessage(`{"code":"slot_busy"}`)}
				case 2:
					return terminal.Reply{Status: http.StatusServiceUnavailable, Body: json.RawMessage(`{"code":"device_unavailable"}`)}
				}
				body, _ := json.Marshal(card.Load())
				return terminal.Reply{Status: http.StatusOK, Body: body}
			}
			if req.DeviceID == otherID {
				secondLiveReads.Add(1)
				body, _ := json.Marshal(second)
				return terminal.Reply{Status: http.StatusOK, Body: body}
			}
		default:
			localVoiceRequests.Add(1)
		}
		return terminal.Reply{Status: http.StatusNotFound}
	}, nil)
	require.Eventually(t, func() bool { return hub.ConnectionGeneration(terminalID) != 0 }, 3*time.Second, 10*time.Millisecond)

	pool := device.NewPool(&config.Config{})
	t.Cleanup(func() { _ = pool.Shutdown() })
	quota := &cloudSIMQuotaRecorder{}
	pool.SetOutboundLimiter(quota)
	s := &Server{pool: pool}
	s.SetNetworkTerminals(hub)
	gen := hub.ConnectionGeneration(terminalID)
	state := CloudSIMVoiceState{Generation: gen, Identity: first, Number: sourceNumber}
	otherState := CloudSIMVoiceState{Generation: gen, Identity: second, Runtime: runtimehost.State{
		DeviceID: otherKey, Phase: "ims_ready", TunnelReady: true, IMSReady: true, ProxyID: "other-cloud-proxy",
	}}
	s.SetCloudSIMVoiceState(func(deviceID string) (CloudSIMVoiceState, bool) {
		switch deviceID {
		case key:
			return state, true
		case otherKey:
			return otherState, true
		default:
			return CloudSIMVoiceState{}, false
		}
	})

	ctx, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	route, exists := s.routingDevice(ctx, key)
	require.True(t, exists)
	require.True(t, s.IsCloudSIMVoiceDevice(key))
	require.False(t, s.IsCloudSIMVoiceDevice(terminal.DeviceKey(terminalID, "unconfigured")))
	require.True(t, route.VoWiFiEnabled)
	require.False(t, route.VoiceReady, "must not inherit the terminal's registered voice state")
	require.Empty(t, route.Number)
	require.False(t, s.VoiceUsesProxy(key))

	state.Runtime = runtimehost.State{DeviceID: key, Phase: "ready", TunnelReady: true, IMSReady: true, ProxyID: "cloud-proxy"}
	route, _ = s.routingDevice(ctx, key)
	require.True(t, route.VoiceReady)
	require.Equal(t, sourceNumber, route.Number)
	require.Equal(t, sourceNumber, s.currentDeviceNumber(ctx, db.SIMPhoneNumberIndex{},
		resourcecatalog.CardContainerDTO{LastDeviceID: key},
		resourcecatalog.SubscriptionProfileDTO{ICCID: first.ICCID, IMSI: first.IMSI, Present: true, Active: true}))
	require.Equal(t, "cloud-proxy", route.Runtime.ProxyID)
	slowTokenFile := filepath.Join(directory, "slow-terminal.token")
	require.NoError(t, os.WriteFile(slowTokenFile, []byte(slowToken), 0600))
	slowAgent, err := terminal.NewAgentWithCA(unavailableTerminal, httpServer.URL, slowTokenFile, caFile)
	require.NoError(t, err)
	go slowAgent.Run(agentCtx, func(context.Context, terminal.Request) terminal.Reply {
		return terminal.Reply{Status: http.StatusGatewayTimeout}
	}, nil)
	require.Eventually(t, func() bool { return hub.ConnectionGeneration(unavailableTerminal) != 0 }, 3*time.Second, 10*time.Millisecond)
	s.SetCloudSIMVoiceInventory(func() map[string][]string { return map[string][]string{terminalID: {key, otherKey}} })
	s.SetTerminalCenterOnly(true)
	s.phone = &phone.Service{}
	s.terminalResources = newTerminalResourceCache(hub)
	previousReads := inventoryReads.Load()
	occupied, usable := s.qualityCallOccupancy(ctx)
	require.Zero(t, occupied)
	require.Equal(t, 2, usable)
	require.Equal(t, previousReads, inventoryReads.Load(), "the quality gate must not send a device inventory RPC for cloud voice")
	s.phone = nil
	s.SetTerminalCenterOnly(false)
	require.True(t, s.PreferNetworkTerminalG711(key))
	require.NoError(t, s.ensureCallRegistrationReady(ctx, key))
	require.ErrorIs(t, s.switchDispatchProfileAndWait(ctx, key, second.ICCID, ""), errCloudSIMFixedProfile)
	require.ErrorIs(t, s.restoreDispatchProfile(key, first.ICCID), errCloudSIMFixedProfile)
	require.Zero(t, localVoiceRequests.Load())

	selection := smsSendSelection{remoteID: key, expectedICCID: first.ICCID, expectedIMSI: first.IMSI}
	smsRoute, conflict := s.verifyTerminalSMS(ctx, selection)
	require.Nil(t, conflict)
	require.Equal(t, sourceNumber, smsRoute.Number, "SMS uses the cloud number when the reader did not report one")
	_, err = s.sendTerminalSMS(ctx, selection, "2025550170", "test message", smscodec.SubmitOptions{})
	require.ErrorIs(t, err, messaging.ErrSMSNotReady)
	require.Zero(t, localVoiceRequests.Load(), "cloud lines must never fall back to the terminal SMS sender")
	s.SetCloudSIMSMSSender(func(_ context.Context, id string, generation uint64, expected terminal.SIMIdentity, to, text string, _ smscodec.SubmitOptions) (messaging.SendOutcome, error) {
		require.Equal(t, key, id)
		require.Equal(t, gen, generation)
		require.Equal(t, first, expected)
		require.Equal(t, "+12025550170", to)
		require.Equal(t, "test message", text)
		return messaging.SendOutcome{MessageID: "test-cloud-delivery", PartsTotal: 1, DeliveryState: "acked"}, nil
	})
	sms, err := s.sendTerminalSMS(ctx, selection, "2025550170", "test message", smscodec.SubmitOptions{})
	require.NoError(t, err)
	require.Equal(t, "test-cloud-delivery", sms.MessageID)
	require.Equal(t, 2, sms.Status)
	require.Zero(t, localVoiceRequests.Load())

	request := voicehost.BeginCallRequest{DeviceID: key, Callee: "+12025550170", ExpectedICCID: first.ICCID, ExpectedSourceNumber: sourceNumber}
	require.Error(t, s.AuthorizeNetworkTerminalCall(ctx, request))
	require.NoError(t, s.AuthorizeCloudSIMVoiceDial(ctx, request))
	require.Len(t, quota.requests, 1)
	require.Equal(t, sourceNumber, quota.requests[0].SourceNumber)
	require.Equal(t, int32(3), liveReads.Load(), "retry transient reads before consuming quota")

	mismatched := request
	mismatched.ExpectedSourceNumber = "+12025550172"
	require.ErrorIs(t, s.AuthorizeCloudSIMVoiceDial(ctx, mismatched), errCloudSIMVoiceUnavailable)
	require.Equal(t, int32(3), liveReads.Load())
	card.Store(&second)
	require.ErrorIs(t, s.AuthorizeCloudSIMVoiceDial(ctx, request), errCloudSIMVoiceUnavailable)
	require.Equal(t, int32(4), liveReads.Load(), "the inventory cache must not substitute for a live read")
	require.Len(t, quota.requests, 1)

	state.Generation = gen + 1
	require.False(t, s.VoiceUsesProxy(key))
	require.ErrorIs(t, s.AuthorizeCloudSIMVoiceDial(ctx, request), errCloudSIMVoiceUnavailable)
	require.True(t, s.VoiceUsesProxy(otherKey))
	require.NoError(t, s.AuthorizeCloudSIMVoiceDial(ctx, voicehost.BeginCallRequest{
		DeviceID: otherKey, Callee: request.Callee, ExpectedICCID: second.ICCID, ExpectedSourceNumber: "+12025550172",
	}))
	require.Equal(t, int32(1), secondLiveReads.Load())
	require.Len(t, quota.requests, 2)
	require.Equal(t, second.ICCID, quota.requests[1].ICCID)
	state.Generation = gen
	state.Runtime.ProxyID = ""
	t.Setenv("SKY_CARD_DIRECT_VOWIFI_TEST_TERMINALS", "elsewhere")
	require.False(t, s.VoiceUsesProxy(key))
	t.Setenv("SKY_CARD_DIRECT_VOWIFI_TEST_TERMINALS", terminalID)
	require.True(t, s.VoiceUsesProxy(key))
	state.Runtime.IMSReady = false
	require.False(t, s.VoiceUsesProxy(key))
}
