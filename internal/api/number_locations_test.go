package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
)

func TestNumberPoolFollowsTerminalSIMWithoutAnEIDRead(t *testing.T) {
	test := newResourceAPITest(t)
	s := test.server
	s.pool = device.NewPool(&config.Config{})
	s.SetTerminalCenterOnly(true)
	const node = "test-terminal"
	const iccid = "8901000000000000071"
	const source = "+601174307571"
	oldDevice := terminal.DeviceKey(node, "wwan6")
	newDevice := terminal.DeviceKey(node, "wwan8")
	card, err := s.resourceCatalog.SyncObservation(t.Context(), resourcecatalog.CardObservation{
		DeviceID: oldDevice, SlotID: "A0000005591010FFFFFFFF8900000100", EID: "89049032000001000000113509931071",
		CardPresent: true, Profiles: []resourcecatalog.ProfileObservation{{ICCID: iccid, Active: true}},
	})
	require.NoError(t, err)
	line, err := s.resourceCatalog.ImportDeviceNumber(t.Context(), test.admin.ID,
		resourcecatalog.PhoneNumberInput{SubscriptionProfileID: card.Profiles[0].ID, E164: source})
	require.NoError(t, err)

	token := strings.Repeat("b", 40)
	digest := sha256.Sum256([]byte(token))
	hub, err := terminal.NewHub([]terminal.Credential{{ID: node, Name: node, TokenSHA256: hex.EncodeToString(digest[:])}})
	require.NoError(t, err)
	s.SetNetworkTerminals(hub)
	server := httptest.NewServer(hub)
	defer server.Close()
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte(token), 0600))
	agent, err := terminal.NewAgent(node, server.URL, path)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		agent.Run(ctx, func(_ context.Context, request terminal.Request) terminal.Reply {
			if request.Operation != terminalResourceInventoryOperation {
				return terminal.Reply{Status: http.StatusNotFound}
			}
			body, _ := json.Marshal([]terminalDeviceResource{
				{ID: "wwan6", Online: true, ICCID: "8901000000000000099", VoiceBridge: true},
				{ID: "wwan8", Online: true, ICCID: iccid + "F", Number: source, VoiceBridge: true, VoiceReady: true,
					Cards: []resourcecatalog.CardObservation{{SlotID: "primary", CardPresent: true, ProfilesComplete: true,
						Profiles: []resourcecatalog.ProfileObservation{{ICCID: iccid, Active: true}}}}},
			})
			return terminal.Reply{Status: http.StatusOK, Body: body}
		}, nil)
	}()
	defer func() { cancel(); hub.Close(); <-done }()
	require.Eventually(t, func() bool { return hub.ConnectionGeneration(node) != 0 }, 3*time.Second, 10*time.Millisecond)
	require.NoError(t, s.reconcileLiveNumberLocations(t.Context()))

	s.phone = &phone.Service{}
	ready, err := s.aiVoiceLines(t.Context())
	require.NoError(t, err)
	require.Len(t, ready, 1, "a registered number without a pool is callable")
	require.Equal(t, line.ID, ready[0].resource.Number.ID)
	require.Equal(t, newDevice, ready[0].candidate.DeviceID)
	require.Equal(t, "MY", ready[0].country)
	require.Equal(t, dispatch.DirectPoolPrefix+"ai-voice", ready[0].candidate.PoolID)
	pool, err := s.resourceCatalog.CreateNumberPool(t.Context(), test.admin.ID, resourcecatalog.CreateNumberPoolInput{Name: "Malaysia"})
	require.NoError(t, err)
	_, err = s.resourceCatalog.ReplacePoolMembers(t.Context(), test.admin.ID, pool.ID, []resourcecatalog.PoolMemberInput{{PhoneNumberID: line.ID}})
	require.NoError(t, err)

	view, err := s.resourceCatalog.GetNumberPool(t.Context(), pool.ID, test.admin.ID, true)
	require.NoError(t, err)
	candidates, err := s.buildDispatchCandidates(t.Context(), false, view)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, newDevice, candidates[0].DeviceID)
	require.Equal(t, line.ID, candidates[0].NumberID)
	require.Equal(t, card.ID, candidates[0].CardID)
	require.True(t, candidates[0].AlreadyActive && candidates[0].IMSReady)
}
