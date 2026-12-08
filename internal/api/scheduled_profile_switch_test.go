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
	"sync/atomic"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/terminal"
	"gorm.io/gorm"
)

func TestScheduledProfileSwitchWaitsWithoutBlockingOtherDevices(t *testing.T) {
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "switches.db")))
	require.NoError(t, err)
	require.NoError(t, database.AutoMigrate(&db.ScheduledProfileSwitch{}))
	scheduler := &profileSwitchScheduler{database: database}
	now := time.Now().UTC().Add(time.Hour)
	items := []db.ScheduledProfileSwitch{
		{ID: "first", DeviceID: "dev-a", BatchID: "batch", Status: profileSwitchPending, ScheduledAt: now, NextAttemptAt: now},
		{ID: "other", DeviceID: "dev-b", BatchID: "batch", Status: profileSwitchPending, ScheduledAt: now, NextAttemptAt: now},
		{ID: "later", DeviceID: "dev-a", BatchID: "later", Status: profileSwitchPending, ScheduledAt: now.Add(time.Second), NextAttemptAt: now.Add(time.Second)},
	}
	require.NoError(t, database.Create(&items).Error)
	before, err := scheduler.claim(t.Context(), now.Add(-time.Second))
	require.NoError(t, err)
	require.Empty(t, before.ID)

	first, err := scheduler.claim(t.Context(), now)
	require.NoError(t, err)
	require.Equal(t, "first", first.ID)
	require.NoError(t, scheduler.finish(first.ID, profileSwitchWaiting, "等待通话结束"))
	require.NoError(t, database.Model(&db.ScheduledProfileSwitch{}).Where("id = ?", first.ID).
		Update("next_attempt_at", now.Add(20*time.Second)).Error)

	other, err := scheduler.claim(t.Context(), now.Add(2*time.Second))
	require.NoError(t, err)
	require.Equal(t, "other", other.ID)
	require.NoError(t, scheduler.finish(other.ID, profileSwitchDone, "目标档案已启用"))
	blocked, err := scheduler.claim(t.Context(), now.Add(3*time.Second))
	require.NoError(t, err)
	require.Empty(t, blocked.ID)

	retry, err := scheduler.claim(t.Context(), now.Add(20*time.Second))
	require.NoError(t, err)
	require.Equal(t, first.ID, retry.ID)
	require.NoError(t, scheduler.finish(retry.ID, profileSwitchDone, "目标档案已启用"))
	later, err := scheduler.claim(t.Context(), now.Add(20*time.Second))
	require.NoError(t, err)
	require.Equal(t, "later", later.ID)

	require.NoError(t, scheduler.recover(t.Context(), now.Add(21*time.Second)))
	recovered, err := scheduler.claim(t.Context(), now.Add(21*time.Second))
	require.NoError(t, err)
	require.Equal(t, later.ID, recovered.ID)
}

func TestScheduledProfileSwitchWaitsForTerminalCallThenRequestsSwitch(t *testing.T) {
	env := newResourceAPITest(t)
	s := env.server
	s.pool = device.NewPool(&config.Config{})
	s.scheduledProfileSwitches = &profileSwitchScheduler{database: env.db}
	const node = "test-terminal"
	token := strings.Repeat("b", 40)
	digest := sha256.Sum256([]byte(token))
	hub, err := terminal.NewHub([]terminal.Credential{{ID: node, Name: node, TokenSHA256: hex.EncodeToString(digest[:])}})
	require.NoError(t, err)
	s.SetNetworkTerminals(hub)
	server := httptest.NewServer(hub)
	defer server.Close()

	tokenPath := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(tokenPath, []byte(token), 0600))
	agent, err := terminal.NewAgent(node, server.URL, tokenPath)
	require.NoError(t, err)
	var busy atomic.Bool
	busy.Store(true)
	var switches atomic.Int32
	requests := make(chan terminal.Request, 1)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		agent.Run(ctx, func(_ context.Context, request terminal.Request) terminal.Reply {
			switch request.Operation {
			case terminalResourceInventoryOperation:
				body, _ := json.Marshal([]terminalDeviceResource{{
					ID: "wwan0", ICCID: "8901000000000000001", Online: true, Busy: busy.Load(), VoiceBridge: true,
				}})
				return terminal.Reply{Status: http.StatusOK, Body: body}
			case terminalScheduledProfileSwitch:
				switches.Add(1)
				requests <- request
				return terminal.Reply{Status: http.StatusOK}
			default:
				return terminal.Reply{Status: http.StatusNotFound}
			}
		}, nil)
	}()
	defer func() { cancel(); hub.Close(); <-done }()
	require.Eventually(t, func() bool { return hub.ConnectionGeneration(node) != 0 }, 3*time.Second, 10*time.Millisecond)
	task := db.ScheduledProfileSwitch{CreatedBy: env.admin.ID, DeviceID: terminal.DeviceKey(node, "wwan0"),
		ICCID: "8901000000000000002", AID: "a000000001", EID: "89010000000000000000000000000001"}
	status, _ := s.executeScheduledProfileSwitch(t.Context(), task)
	require.Equal(t, profileSwitchWaiting, status)
	require.Zero(t, switches.Load())

	busy.Store(false)
	s.terminalResources.mu.Lock()
	delete(s.terminalResources.byTerminal, node)
	s.terminalResources.mu.Unlock()
	status, _ = s.executeScheduledProfileSwitch(t.Context(), task)
	require.Equal(t, profileSwitchDone, status)
	require.EqualValues(t, 1, switches.Load())
	request := <-requests
	require.Equal(t, "wwan0", request.DeviceID)
	require.Equal(t, task.ICCID, request.Params["iccid"])
	require.Equal(t, task.EID, request.Params["eid"])
	leases, err := s.dispatcher.ActiveLeases(t.Context())
	require.NoError(t, err)
	require.Empty(t, leases)
}
