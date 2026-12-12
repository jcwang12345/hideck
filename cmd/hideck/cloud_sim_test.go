package main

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

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/iniwex5/vowifi-go/runtimehost/identity"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/terminal"
)

const (
	cloudSIMTestTerminalID = "test-rack"
	cloudSIMTestICCID      = "894410000000A000001"
	cloudSIMTestIMSI       = "234100000000001"
)

func TestReadCloudSIMLinesCanonicalizesICCID(t *testing.T) {
	slot := terminal.DeviceKey(cloudSIMTestTerminalID, "slot-1")
	lines, err := readCloudSIMLines(strings.NewReader(`[{"device_id":"` + slot + `","iccid":" 894410000000a000001fF ","mcc":"234","mnc":"10","imei":"350000000000001"}]`))
	require.NoError(t, err)
	require.Equal(t, []cloudSIMLine{{
		DeviceID: slot, ICCID: cloudSIMTestICCID, MCC: "234", MNC: "10", IMEI: "350000000000001",
	}}, lines)
}

func TestReadCloudSIMLinesRejectsInvalidConfiguration(t *testing.T) {
	line := cloudSIMLine{DeviceID: terminal.DeviceKey(cloudSIMTestTerminalID, "slot-1"), ICCID: cloudSIMTestICCID, MCC: "234", MNC: "10"}
	duplicateSlot := line
	duplicateSlot.ICCID = "894410000000A000002"
	duplicateCard := line
	duplicateCard.DeviceID = terminal.DeviceKey("second-rack", "slot-2")
	duplicateCard.ICCID = " 894410000000a000001f "
	invalidSlot := line
	invalidSlot.DeviceID = terminal.DeviceKey(cloudSIMTestTerminalID, "..")
	invalidCarrier := line
	invalidCarrier.MNC = "1x"
	invalidIMEI := line
	invalidIMEI.IMEI = "35000000000001"
	encode := func(lines ...cloudSIMLine) string {
		data, err := json.Marshal(lines)
		require.NoError(t, err)
		return string(data)
	}
	for _, test := range []struct {
		name string
		data string
		want string
	}{
		{"duplicate slot", encode(line, duplicateSlot), "duplicate device or SIM"},
		{"duplicate card across terminals", encode(line, duplicateCard), "duplicate device or SIM"},
		{"invalid slot", encode(invalidSlot), "invalid cloud SIM line"},
		{"invalid carrier", encode(invalidCarrier), "invalid cloud SIM line"},
		{"invalid IMEI", encode(invalidIMEI), "invalid cloud SIM line"},
		{"object", `{"lines":[]}`, "JSON array"},
		{"unknown field", strings.Replace(encode(line), `"device_id"`, `"activation_code"`, 1), "JSON array"},
		{"empty array", `[]`, "nonempty"},
		{"trailing document", encode(line) + ` []`, "one nonempty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines, err := readCloudSIMLines(strings.NewReader(test.data))
			require.ErrorContains(t, err, test.want)
			require.Nil(t, lines)
		})
	}
}

func TestLoadCloudSIMRuntimeRequiresEnrolledTerminal(t *testing.T) {
	hub, _ := newCloudSIMTestHub(t)
	enrolled := cloudSIMLine{DeviceID: terminal.DeviceKey(cloudSIMTestTerminalID, "slot-1"), ICCID: cloudSIMTestICCID, MCC: "234", MNC: "10"}
	unenrolled := enrolled
	unenrolled.DeviceID = terminal.DeviceKey("unenrolled-rack", "slot-1")
	path := filepath.Join(t.TempDir(), "cloud-sim-lines.json")
	for _, test := range []struct {
		name string
		line cloudSIMLine
		ok   bool
	}{
		{"enrolled and offline", enrolled, true},
		{"unenrolled", unenrolled, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			data, err := json.Marshal([]cloudSIMLine{test.line})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, data, 0600))
			cloud, err := loadCloudSIMRuntime(path, hub)
			if test.ok {
				require.NoError(t, err)
				require.Equal(t, []cloudSIMLine{test.line}, cloud.lines)
				state, configured := cloud.state(test.line.DeviceID)
				require.True(t, configured)
				require.Zero(t, state)
				return
			}
			require.ErrorContains(t, err, "is not enrolled")
			require.Nil(t, cloud)
		})
	}
}

func TestCloudSIMStatePinsAuthenticatedTerminalGeneration(t *testing.T) {
	hub, token := newCloudSIMTestHub(t)
	key := terminal.DeviceKey(cloudSIMTestTerminalID, "slot-1")
	card := terminal.SIMIdentity{ICCID: cloudSIMTestICCID, IMSI: cloudSIMTestIMSI}
	cardReply, err := json.Marshal(card)
	require.NoError(t, err)
	cloud := &cloudSIMRuntime{
		hub: hub, lineIDs: map[string]struct{}{key: {}}, sessions: make(map[string]cloudSIMSession),
	}
	state, configured := cloud.state(terminal.DeviceKey(cloudSIMTestTerminalID, "unconfigured-slot"))
	require.False(t, configured)
	require.Zero(t, state)
	state, configured = cloud.state(key)
	require.True(t, configured)
	require.Zero(t, state)

	server := httptest.NewServer(hub)
	t.Cleanup(server.Close)
	tokenFile := filepath.Join(t.TempDir(), "terminal.token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(token), 0600))
	agent, err := terminal.NewAgent(cloudSIMTestTerminalID, server.URL, tokenFile)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		agent.Run(ctx, func(_ context.Context, req terminal.Request) terminal.Reply {
			if req.Operation == terminal.SIMIdentityOperation && req.DeviceID == "slot-1" {
				return terminal.Reply{Status: http.StatusOK, Body: cardReply}
			}
			return terminal.Reply{Status: http.StatusNotFound}
		}, nil)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("synthetic terminal did not stop")
		}
	})
	require.Eventually(t, func() bool { return hub.ConnectionGeneration(cloudSIMTestTerminalID) != 0 }, 4*time.Second, 10*time.Millisecond)
	generation := hub.ConnectionGeneration(cloudSIMTestTerminalID)
	cloud.sessions[key] = cloudSIMSession{identity: card, generation: generation, instance: new(runtimehost.Instance)}
	state, configured = cloud.state(key)
	require.True(t, configured)
	require.Equal(t, generation, state.Generation)
	require.Equal(t, card, state.Identity)

	hub.Disconnect(cloudSIMTestTerminalID, generation)
	require.Eventually(t, func() bool {
		current := hub.ConnectionGeneration(cloudSIMTestTerminalID)
		return current != 0 && current != generation
	}, 4*time.Second, 10*time.Millisecond)
	state, configured = cloud.state(key)
	require.True(t, configured)
	require.Zero(t, state)
}

func TestCloudSIMProfileFollowsCardAcrossSlotsAndCarriers(t *testing.T) {
	origin := terminal.DeviceKey(cloudSIMTestTerminalID, "slot-1")
	destination := terminal.DeviceKey("second-rack", "slot-3")
	known := map[string]cloudSIMLine{
		cloudSIMTestICCID: {DeviceID: origin, ICCID: cloudSIMTestICCID, MCC: "234", MNC: "10", IMEI: "350000000000001"},
	}
	moved := terminal.SIMIdentity{ICCID: cloudSIMTestICCID + "f", IMSI: cloudSIMTestIMSI}
	profile, err := resolveCloudSIMProfile(destination, moved, known, func() (terminal.SIMProfile, error) {
		t.Fatal("known card needs no additional carrier read")
		return terminal.SIMProfile{}, nil
	})
	require.NoError(t, err)
	require.Equal(t, cloudSIMTestICCID, profile.ICCID)
	require.Equal(t, "23410", profile.MCC+profile.MNC)
	require.Empty(t, profile.IMEI)

	replacement := terminal.SIMIdentity{ICCID: "8901240000000000002", IMSI: "310240000000002"}
	profile, err = resolveCloudSIMProfile(destination, replacement, known, func() (terminal.SIMProfile, error) {
		return terminal.SIMProfile{SIMIdentity: replacement, MCC: "310", MNC: "240"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, replacement.ICCID, profile.ICCID)
	require.Equal(t, "310240", profile.MCC+profile.MNC)

	_, err = resolveCloudSIMProfile(destination, replacement, known, func() (terminal.SIMProfile, error) {
		return terminal.SIMProfile{SIMIdentity: moved, MCC: "234", MNC: "10"}, nil
	})
	require.ErrorIs(t, err, errCloudSIMCardChanged)

	replacement.ICCID = moved.ICCID
	profile, err = resolveCloudSIMProfile(destination, replacement, known, func() (terminal.SIMProfile, error) {
		return terminal.SIMProfile{SIMIdentity: replacement, MCC: "310", MNC: "240"}, nil
	})
	require.NoError(t, err)
	require.Equal(t, "310240", profile.MCC+profile.MNC)
}

func TestCloudSIMClaimPreventsOverlapUntilOtherSlotStops(t *testing.T) {
	var claims cloudSIMClaims
	first := terminal.SIMIdentity{ICCID: cloudSIMTestICCID, IMSI: cloudSIMTestIMSI}
	release, ok := claims.acquire(first)
	require.True(t, ok)
	_, ok = claims.acquire(terminal.SIMIdentity{ICCID: first.ICCID + "F", IMSI: "310240000000002"})
	require.False(t, ok)
	_, ok = claims.acquire(terminal.SIMIdentity{ICCID: "8901240000000000002", IMSI: first.IMSI})
	require.False(t, ok)
	release()
	releaseMoved, ok := claims.acquire(first)
	require.True(t, ok)
	releaseMoved()
}

func TestCloudSIMFollowsAuthenticatedTerminalSlotInventory(t *testing.T) {
	hub, token := newCloudSIMTestHub(t)
	original := terminal.DeviceKey(cloudSIMTestTerminalID, "old-slot")
	moved := terminal.DeviceKey(cloudSIMTestTerminalID, "new-slot")
	cloud := &cloudSIMRuntime{
		hub: hub, lineIDs: map[string]struct{}{original: {}}, sessions: make(map[string]cloudSIMSession),
	}
	server := httptest.NewServer(hub)
	defer server.Close()
	tokenFile := filepath.Join(t.TempDir(), "terminal.token")
	require.NoError(t, os.WriteFile(tokenFile, []byte(token), 0600))
	agent, err := terminal.NewAgent(cloudSIMTestTerminalID, server.URL, tokenFile)
	require.NoError(t, err)
	requested := make(chan string, 4)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go agent.Run(ctx, func(_ context.Context, req terminal.Request) terminal.Reply {
		switch req.Operation {
		case terminal.SIMSlotsOperation:
			return terminal.Reply{Status: http.StatusOK, Body: json.RawMessage(`["new-slot"]`)}
		case terminal.SIMIdentityOperation:
			select {
			case requested <- req.DeviceID:
			default:
			}
			return terminal.Reply{Status: http.StatusNotFound}
		}
		return terminal.Reply{Status: http.StatusBadRequest}
	}, nil)
	require.Eventually(t, func() bool { return hub.ConnectionGeneration(cloudSIMTestTerminalID) != 0 }, 4*time.Second, 10*time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		cloud.runTerminal(ctx, nil, cloudSIMTestTerminalID, []string{"old-slot"})
	}()
	defer func() {
		cancel()
		<-done
	}()
	select {
	case slot := <-requested:
		require.Equal(t, "new-slot", slot)
	case <-time.After(2 * time.Second):
		t.Fatal("cloud did not read the newly exported slot")
	}
	_, configured := cloud.state(original)
	require.False(t, configured)
	_, configured = cloud.state(moved)
	require.True(t, configured)
}

func TestCloudSIMPrepareDerivedCarrierWithCardIdentity(t *testing.T) {
	configured := cloudSIMLine{DeviceID: terminal.DeviceKey(cloudSIMTestTerminalID, "slot-1"), ICCID: cloudSIMTestICCID, MCC: "234", MNC: "10"}
	prepared, err := identity.PrepareStart(identity.PrepareStartInput{
		DeviceID: configured.DeviceID,
		Profile:  identity.Profile{ICCID: configured.ICCID, IMSI: cloudSIMTestIMSI, MCC: configured.MCC, MNC: configured.MNC},
	})
	require.NoError(t, err)
	require.Equal(t, configured.ICCID, prepared.Profile.ICCID)
	require.Equal(t, cloudSIMTestIMSI, prepared.Profile.IMSI)
	require.Equal(t, identity.IMSIdentitySourceDerived, prepared.EffectiveCarrier.IMSIdentitySource)
	require.Equal(t, "usim", prepared.AuthPlan.EPDGApp)
	require.NotEmpty(t, prepared.EPDGAddr)
	require.NotEmpty(t, prepared.Profile.IMEI)
	require.False(t, prepared.IMSIdentity.Applied)
}

func TestCloudSIMPacesRegistrationPerTerminal(t *testing.T) {
	var first, second cloudSIMStartSchedule
	now := time.Now()
	require.Equal(t, now, first.reserve(now))
	require.Equal(t, now.Add(time.Second), first.reserve(now))
	require.Equal(t, now, second.reserve(now))
	require.Equal(t, now.Add(5*time.Second), first.reserve(now.Add(5*time.Second)))
}

func TestCloudSIMRetriesOnlyUncertainIdentityReads(t *testing.T) {
	pinned := terminal.SIMIdentity{ICCID: cloudSIMTestICCID, IMSI: cloudSIMTestIMSI}
	unavailable := &terminal.SIMOperationError{Status: http.StatusServiceUnavailable, Code: "device_unavailable"}
	radioOn := &terminal.SIMOperationError{Status: http.StatusConflict, Code: "radio_not_off"}
	t.Run("temporary error then original card", func(t *testing.T) {
		reads := 0
		err := verifyCloudSIMIdentity(t.Context(), pinned, func() (terminal.SIMIdentity, error) {
			reads++
			if reads == 1 {
				return terminal.SIMIdentity{}, unavailable
			}
			return pinned, nil
		})
		require.NoError(t, err)
		require.Equal(t, 2, reads)
	})
	t.Run("unavailable remains terminal after a single retry", func(t *testing.T) {
		reads := 0
		err := verifyCloudSIMIdentity(t.Context(), pinned, func() (terminal.SIMIdentity, error) {
			reads++
			return terminal.SIMIdentity{}, unavailable
		})
		require.ErrorIs(t, err, unavailable)
		require.Equal(t, 2, reads)
	})
	t.Run("known radio state and changed card stop immediately", func(t *testing.T) {
		reads := 0
		err := verifyCloudSIMIdentity(t.Context(), pinned, func() (terminal.SIMIdentity, error) {
			reads++
			return terminal.SIMIdentity{}, radioOn
		})
		require.ErrorIs(t, err, radioOn)
		require.Equal(t, 1, reads)
		err = verifyCloudSIMIdentity(t.Context(), pinned, func() (terminal.SIMIdentity, error) {
			reads++
			return terminal.SIMIdentity{ICCID: pinned.ICCID, IMSI: "234100000000002"}, nil
		})
		require.ErrorIs(t, err, errCloudSIMCardChanged)
		require.Equal(t, 2, reads)
	})
}

func newCloudSIMTestHub(t *testing.T) (*terminal.Hub, string) {
	t.Helper()
	token := strings.Repeat("s", 40)
	digest := sha256.Sum256([]byte(token))
	hub, err := terminal.NewHub([]terminal.Credential{{ID: cloudSIMTestTerminalID, TokenSHA256: hex.EncodeToString(digest[:])}})
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	return hub, token
}
