package callquality

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	w := Worker{DB: database, Directory: t.TempDir(), TerminalTranscription: true, CenterOnly: true}
	for _, item := range []struct{ callID, terminalID string }{{"first-dev", "sim-dev"}, {"second-dev", "sim-dev"}, {"prod", "sim-prod1"}} {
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
		w.ServeTerminalJob(out, r, node, action)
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
	dev, prod := claim("sim-dev"), claim("sim-prod1")
	require.Equal(t, http.StatusNoContent, serve("sim-dev", "claim", "", "").Code)
	require.Equal(t, http.StatusConflict, serve("sim-prod1", "audio", dev.RunToken, "").Code)
	require.Equal(t, http.StatusConflict, serve("sim-dev", "renew", prod.RunToken, "").Code)
	require.Equal(t, "prod", serve("sim-prod1", "audio", prod.RunToken, "").Body.String())
	devAudio := serve("sim-dev", "audio", dev.RunToken, "")
	require.Equal(t, "sidecar", devAudio.Header().Get("X-Sky-Card-Quality-Input"))
	require.Equal(t, "first-dev", devAudio.Body.String())
	result := `{"audio_mode":"both","duration_ms":8000,"segments":[{"id":1,"role":"agent","start_ms":50,"end_ms":2000,"text":"测试"}]}`
	require.Equal(t, http.StatusConflict, serve("sim-prod1", "result", dev.RunToken, result).Code)
	require.Equal(t, http.StatusNoContent, serve("sim-dev", "renew", dev.RunToken, "").Code)
	require.Equal(t, http.StatusNoContent, serve("sim-dev", "result", dev.RunToken, result).Code)
	require.Equal(t, http.StatusConflict, serve("sim-dev", "result", dev.RunToken, result).Code)
	processed, err = w.process(context.Background())
	require.NoError(t, err)
	require.True(t, processed)
	var complete Job
	require.NoError(t, database.First(&complete, "call_id = ?", "first-dev").Error)
	require.Equal(t, Ready, complete.Status)
	require.Equal(t, "agent", complete.Segments[0].Role)
	require.Equal(t, "second-dev", serve("sim-dev", "audio", claim("sim-dev").RunToken, "").Body.String())
}
