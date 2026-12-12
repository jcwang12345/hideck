package callquality

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestQualitySchedulePausesAtHalfAndOnlyReopensOnCheck(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 10, 8, 0, 0, 0, time.UTC)
	s := NewSchedule(nil)
	s.update(ctx, now, 3, 8, true)
	work, stop := s.workContext(ctx)
	defer stop()
	require.NotNil(t, work)
	require.Equal(t, "running", s.Status().State)
	require.Equal(t, now.Add(30*time.Minute), s.Status().Next)
	require.True(t, s.update(ctx, now.Add(5*time.Second), 4, 8, true))
	select {
	case <-work.Done():
	case <-time.After(time.Second):
		t.Fatal("reaching 50% did not cancel active work")
	}
	require.Equal(t, "busy", s.Status().State)
	s.update(ctx, now.Add(time.Minute), 3, 8, true)
	require.Equal(t, "waiting", s.Status().State)
	s.update(ctx, now.Add(30*time.Minute), 3, 8, false)
	require.Equal(t, "idle", s.Status().State)
	s.update(ctx, now.Add(31*time.Minute), 3, 8, true)
	require.Equal(t, "waiting", s.Status().State)
	s.update(ctx, now.Add(time.Hour), 3, 8, true)
	require.Equal(t, "running", s.Status().State)
	s.update(ctx, now.Add(time.Hour+time.Second), 0, 0, true)
	require.Equal(t, "unavailable", s.Status().State)
}

func requireQueuedWithoutAttempt(t *testing.T, w Worker, callID string) {
	t.Helper()
	var job Job
	require.NoError(t, w.DB.First(&job, "call_id = ?", callID).Error)
	require.Equal(t, Queued, job.Status)
	require.Empty(t, job.RunToken)
	require.Zero(t, job.Attempts)
}

func TestQualityScheduleWaitsForInitialInventory(t *testing.T) {
	s := NewSchedule(nil)
	now := time.Date(2026, 12, 10, 8, 9, 0, 0, time.UTC)
	s.update(t.Context(), now, 0, 0, true)
	work, stop := s.workContext(context.Background())
	defer stop()
	require.Nil(t, work)
	require.True(t, s.Status().Next.IsZero())
	s.update(t.Context(), now.Add(time.Second), 0, 1, true)
	require.Equal(t, "running", s.Status().State)
}
