package callquality

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/terminal"
	"gorm.io/gorm"
)

func TestTerminalTranscriptionMatchesRecordedTerminal(t *testing.T) {
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sql, err := database.DB()
	require.NoError(t, err)
	sql.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sql.Close() })
	require.NoError(t, database.AutoMigrate(&Job{}, &Rule{}, &EnterpriseAccess{}))
	require.NoError(t, database.Exec(`CREATE TABLE voice_call_records (call_id TEXT PRIMARY KEY, device_id TEXT,
		recording_name TEXT, user_id TEXT, direction TEXT, duration_seconds INTEGER)`).Error)
	schedule := NewSchedule(nil)
	clock := time.Now().UTC()
	schedule.update(t.Context(), clock, 0, 2, true)
	w := Worker{DB: database, Directory: t.TempDir(), TerminalTranscription: true, CenterOnly: true, Schedule: schedule}
	for _, item := range []struct{ callID, terminalID string }{{"first-dev", "terminal-a"}, {"second-dev", "terminal-a"}, {"prod", "terminal-b"}} {
		name := "call_" + item.callID + ".mp3"
		require.NoError(t, database.Exec(`INSERT INTO voice_call_records VALUES(?,?,?,?,?,?)`, item.callID,
			terminal.DeviceKey(item.terminalID, "wwan0"), name, "owner", "outbound", 8).Error)
		require.NoError(t, Enqueue(database, item.callID, "user:owner", "both"))
		require.NoError(t, os.WriteFile(filepath.Join(w.Directory, Sidecar(name)), []byte(item.callID), 0o600))
	}
	serve := func(node, action, token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/"+action, strings.NewReader(body))
		r.Header.Set("X-Sky-Card-Quality-Run", token)
		out := httptest.NewRecorder()
		w.ServeTerminalJob(out, r, node, action, nil)
		return out
	}
	claim := func(node string) terminalJob {
		out := serve(node, "claim", "", "")
		require.Equal(t, http.StatusOK, out.Code, out.Body.String())
		var job terminalJob
		require.NoError(t, json.Unmarshal(out.Body.Bytes(), &job))
		return job
	}
	processed, err := w.process(context.Background())
	require.NoError(t, err)
	require.False(t, processed, "the center must leave remote recordings for the appropriate terminal")
	dev, prod := claim("terminal-a"), claim("terminal-b")
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "claim", "", "").Code)
	require.Equal(t, http.StatusConflict, serve("terminal-b", "audio", dev.RunToken, "").Code)
	require.Equal(t, http.StatusConflict, serve("terminal-a", "renew", prod.RunToken, "").Code)
	require.Equal(t, "prod", serve("terminal-b", "audio", prod.RunToken, "").Body.String())
	devAudio := serve("terminal-a", "audio", dev.RunToken, "")
	require.Equal(t, "sidecar", devAudio.Header().Get("X-Sky-Card-Quality-Input"))
	require.Equal(t, "first-dev", devAudio.Body.String())
	result := `{"audio_mode":"both","duration_ms":8000,"segments":[{"id":1,"role":"agent","start_ms":50,"end_ms":2000,"text":"测试"}]}`
	require.Equal(t, http.StatusConflict, serve("terminal-b", "result", dev.RunToken, result).Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "renew", dev.RunToken, "").Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "result", dev.RunToken, result).Code)
	require.Equal(t, http.StatusConflict, serve("terminal-a", "result", dev.RunToken, result).Code)
	processed, err = w.process(context.Background())
	require.NoError(t, err)
	require.True(t, processed)
	var complete Job
	require.NoError(t, database.First(&complete, "call_id = ?", "first-dev").Error)
	require.Equal(t, Ready, complete.Status)
	require.Equal(t, "agent", complete.Segments[0].Role)
	secondDev := claim("terminal-a")
	require.Equal(t, "second-dev", serve("terminal-a", "audio", secondDev.RunToken, "").Body.String())
	require.True(t, schedule.update(t.Context(), clock.Add(time.Second), 1, 2, true))
	require.NoError(t, w.pauseTerminalLeases(t.Context(), clock))
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "claim", "", "").Code)
	renew := serve("terminal-a", "renew", secondDev.RunToken, "")
	require.Equal(t, http.StatusConflict, renew.Code)
	require.Equal(t, "paused", renew.Header().Get("X-Sky-Card-Quality-State"))
	requireQueuedWithoutAttempt(t, w, "second-dev")
	requireQueuedWithoutAttempt(t, w, "prod")

	var resumed Job
	require.NoError(t, database.First(&resumed, "call_id = ?", "second-dev").Error)
	require.Equal(t, SchedulePauseReason, resumed.Failure)
	next := schedule.Status().Next
	schedule.update(t.Context(), next, 0, 2, true)
	resumedJob := claim("terminal-a")
	require.NotEqual(t, secondDev.RunToken, resumedJob.RunToken)
	require.Equal(t, "second-dev", serve("terminal-a", "audio", resumedJob.RunToken, "").Body.String())
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "result", resumedJob.RunToken, `{"failure":"download"}`).Code)
	require.NoError(t, database.First(&resumed, "call_id = ?", "second-dev").Error)
	require.Equal(t, Queued, resumed.Status)
	require.Equal(t, "录音下载失败或不完整", resumed.Failure)
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "claim", "", "").Code)

	require.NoError(t, database.Model(&Job{}).Where("call_id = ?", "second-dev").
		Updates(map[string]any{"next_run": clock.Add(-time.Minute), "status": Processing, "attempts": 1, "run_token": secondDev.RunToken}).Error)
	require.NoError(t, w.recoverTerminalLeases(t.Context(), clock))
	var recovered Job
	require.NoError(t, database.First(&recovered, "call_id = ?", "second-dev").Error)
	require.Equal(t, Queued, recovered.Status)
	require.Equal(t, 1, recovered.Attempts)
	require.Empty(t, recovered.RunToken)
	require.Equal(t, "终端任务续租超时", recovered.Failure)
	require.True(t, recovered.NextRun.After(clock))
	require.NoError(t, database.Model(&Job{}).Where("call_id = ?", "second-dev").UpdateColumn("next_run", clock).Error)
	retried := claim("terminal-a")
	require.Equal(t, http.StatusConflict, serve("terminal-a", "result", resumedJob.RunToken, result).Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "result", retried.RunToken, result).Code)
	processed, err = w.process(t.Context())
	require.NoError(t, err)
	require.True(t, processed)
	require.NoError(t, database.First(&recovered, "call_id = ?", "second-dev").Error)
	require.Equal(t, Ready, recovered.Status)

	for _, id := range []string{"parallel1", "parallel2", "parallel3"} {
		name := id + ".mp3"
		require.NoError(t, database.Exec("INSERT INTO voice_call_records VALUES(?,?,?,?,?,?)",
			id, terminal.DeviceKey("terminal-a", "wwan0"), name, "owner", "outbound", 8).Error)
		require.NoError(t, Enqueue(database, id, "user:owner", "both"))
	}
	const twoSlots = `{"slots":2}`
	first := serve("terminal-a", "claim", "", twoSlots)
	second := serve("terminal-a", "claim", "", twoSlots)
	require.Equal(t, http.StatusOK, first.Code)
	require.Equal(t, http.StatusOK, second.Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "claim", "", twoSlots).Code)
	for _, out := range []*httptest.ResponseRecorder{first, second} {
		var lease terminalJob
		require.NoError(t, json.Unmarshal(out.Body.Bytes(), &lease))
		require.Equal(t, int(terminalLease/time.Second), lease.LeaseSeconds)
		require.Equal(t, http.StatusNoContent, serve("terminal-a", "renew", lease.RunToken, "").Code)
	}
	require.True(t, schedule.update(t.Context(), next.Add(time.Second), 1, 2, true))
	require.NoError(t, w.pauseTerminalLeases(t.Context(), next))
	requireQueuedWithoutAttempt(t, w, "parallel1")
	requireQueuedWithoutAttempt(t, w, "parallel2")
	require.Equal(t, http.StatusNoContent, serve("terminal-a", "claim", "", twoSlots).Code)
}

func TestTerminalMixedRecordingRetriesWithMP3(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"call.mp3": "mp3", "call.wav": "wav", "call_quality.wav": "stereo"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600))
	}
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer root.Close()
	for _, item := range []struct {
		mode     string
		attempts int
		kind     string
	}{{"mixed", 1, "wav"}, {"mixed", 2, "mp3"}, {"both", 2, "sidecar"}} {
		file, kind, err := terminalRecordingInput(root, terminalJob{RecordingName: "call.mp3", AudioMode: item.mode, Attempts: item.attempts})
		require.NoError(t, err)
		require.Equal(t, item.kind, kind)
		require.NoError(t, file.Close())
	}
}

func TestTerminalTranscriptionSharedGroup(t *testing.T) {
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sql, err := database.DB()
	require.NoError(t, err)
	sql.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sql.Close() })
	require.NoError(t, database.AutoMigrate(&Job{}, &EnterpriseAccess{}))
	require.NoError(t, database.Exec(`CREATE TABLE voice_call_records (call_id TEXT PRIMARY KEY, device_id TEXT,
		recording_name TEXT, user_id TEXT, duration_seconds INTEGER)`).Error)
	worker := Worker{DB: database, Directory: t.TempDir(), TerminalTranscription: true, CenterOnly: true}
	now := time.Now().UTC()
	var entries []terminal.Credential
	for _, id := range []string{"terminal-a", "terminal-c", "terminal-d", "outside"} {
		group := "office"
		if id == "outside" {
			group = ""
		}
		entries = append(entries, terminal.Credential{ID: id, QualityGroup: group, TokenSHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(id)))})
	}
	hub, err := terminal.NewHub(entries)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	devOnline := true
	serve := func(id, op, token, body string, withGroup bool) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/"+op, strings.NewReader(body))
		request.Header.Set("X-Sky-Card-Quality-Run", token)
		out := httptest.NewRecorder()
		var peers []terminal.QualityPeer
		if withGroup {
			peers = hub.QualityPeers(id)
			for i := range peers {
				peers[i].Online = peers[i].ID != "terminal-a" || devOnline
			}
		}
		worker.ServeTerminalJob(out, request, id, op, peers)
		return out
	}
	seed := func(id, origin, scope string, created time.Time) {
		t.Helper()
		name := "call_" + id + ".mp3"
		require.NoError(t, database.Exec(`INSERT INTO voice_call_records VALUES (?,?,?,?,?)`,
			id, terminal.DeviceKey(origin, "wwan0"), name, "owner", 8).Error)
		require.NoError(t, database.Create(&Job{CallID: id, EnterpriseID: scope, Status: Queued,
			AudioMode: "both", CreatedAt: created, NextRun: created}).Error)
		require.NoError(t, os.WriteFile(filepath.Join(worker.Directory, Sidecar(name)), []byte(id), 0o600))
	}
	claim := func(id, callID string) string {
		t.Helper()
		out := serve(id, "claim", "", "", true)
		require.Equal(t, http.StatusOK, out.Code, out.Body.String())
		var lease terminalJob
		require.NoError(t, json.Unmarshal(out.Body.Bytes(), &lease))
		var job Job
		require.NoError(t, database.First(&job, "call_id = ?", callID).Error)
		require.Equal(t, id, job.TerminalWorkerID)
		require.Equal(t, lease.RunToken, job.RunToken)
		return lease.RunToken
	}
	const success = `{"audio_mode":"both","duration_ms":8000,"segments":[{"id":1,"role":"agent","start_ms":50,"end_ms":2000,"text":"测试"}]}`

	seed("fresh-dev", "terminal-a", "user:owner", now)
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "claim", "", "", true).Code)
	seed("aged-dev", "terminal-a", "user:owner", now.Add(-localTranscriptionWait-time.Second))
	seed("restricted", "terminal-a", "enterprise-without-consent", now.Add(-time.Hour))
	seed("prod2-own", "terminal-c", "user:owner", now)
	require.Equal(t, http.StatusNoContent, serve("outside", "claim", "", "", true).Code)
	local := claim("terminal-c", "prod2-own")
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "claim", "", "", true).Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "result", local, success, true).Code)

	shared := claim("terminal-c", "aged-dev")
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "claim", "", "", true).Code)
	require.Equal(t, http.StatusConflict, serve("terminal-a", "audio", shared, "", true).Code)
	require.Equal(t, http.StatusConflict, serve("terminal-d", "renew", shared, "", true).Code)
	require.Equal(t, http.StatusConflict, serve("terminal-c", "audio", shared, "", false).Code)
	require.Equal(t, "aged-dev", serve("terminal-c", "audio", shared, "", true).Body.String())
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "renew", shared, "", true).Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "result", shared, `{"failure":"download"}`, true).Code)
	require.NoError(t, database.Model(&Job{}).Where("call_id = ?", "aged-dev").UpdateColumn("next_run", now).Error)
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "claim", "", "", true).Code)
	reassigned := claim("terminal-d", "aged-dev")
	require.Equal(t, http.StatusConflict, serve("terminal-c", "result", shared, success, true).Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-d", "result", reassigned, success, true).Code)

	devOnline = false
	offline := claim("terminal-c", "fresh-dev")
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "result", offline, success, true).Code)
	require.Equal(t, http.StatusNoContent, serve("terminal-c", "claim", "", "", true).Code)
}
