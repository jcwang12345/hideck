package db

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTerminalInboxReplayIsScopedAndIdempotent(t *testing.T) {
	openTestDB(t)
	rows := []SMS{{ID: 7, ICCID: "test-remote-iccid", IMSI: "test-remote-imsi", Sender: "+12025550123",
		LocalPhone: "+12025550120", Content: "test incoming message", Type: 1, Timestamp: time.Now()}}
	require.NoError(t, ImportTerminalIncomingSMS(t.Context(), "rack-a", rows))
	require.NoError(t, ImportTerminalIncomingSMS(t.Context(), "rack-a", rows))
	cursor, err := ReadTerminalSMSCursor(t.Context(), "rack-a")
	require.NoError(t, err)
	require.EqualValues(t, 7, cursor)
	var saved []SMS
	require.NoError(t, DB.Find(&saved).Error)
	require.Len(t, saved, 1)
	require.Equal(t, rows[0].Content, saved[0].Content)
	require.NotEqual(t, rows[0].ID, saved[0].ID)
	scope := NewSMSAccessScope([]SMSAccessIdentity{{ICCID: "test-remote-iccid", LocalPhone: rows[0].LocalPhone}})
	require.True(t, scope.AllowsSMS(saved[0]))
	require.False(t, NewSMSAccessScope(nil).AllowsSMS(saved[0]))
}
