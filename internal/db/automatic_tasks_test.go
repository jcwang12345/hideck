package db

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

func TestThresholdTaskQueuesOnlyAfterMatchingSecondDecline(t *testing.T) {
	checkThresholdTaskClaim(t, 2, []thresholdCallStep{
		{dispatch.OutcomeRemoteDeclined, 1},
		{dispatch.OutcomeRemoteDeclined, 2},
	})
}

func TestThresholdTaskRequiresFourConsecutiveDeclines(t *testing.T) {
	fourDeclines := []thresholdCallStep{
		{dispatch.OutcomeRemoteDeclined, 1},
		{dispatch.OutcomeRemoteDeclined, 2},
		{dispatch.OutcomeRemoteDeclined, 3},
		{dispatch.OutcomeRemoteDeclined, 4},
	}
	t.Run("four_consecutive_declines", func(t *testing.T) {
		checkThresholdTaskClaim(t, 4, fourDeclines)
	})
	t.Run("answered_call_resets_three_declines", func(t *testing.T) {
		steps := append([]thresholdCallStep{}, fourDeclines[:3]...)
		steps = append(steps, thresholdCallStep{dispatch.OutcomeCompleted, 0})
		checkThresholdTaskClaim(t, 4, append(steps, fourDeclines...))
	})
}

type thresholdCallStep struct {
	kind   dispatch.OutcomeKind
	streak int
}

func checkThresholdTaskClaim(t *testing.T, threshold int, steps []thresholdCallStep) {
	t.Helper()
	openTestDB(t)
	ctx := t.Context()
	now := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Hour)
	dispatcher, err := dispatch.New(DB, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := DB.AutoMigrate(&resourcecatalog.DispatchPolicy{}); err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&resourcecatalog.NumberPool{ID: "pool-a", Name: "Test pool", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Create(&resourcecatalog.DispatchPolicy{
		ID: "test-policy", NumberPoolID: "pool-a", Name: "test", Strategy: "least_used", Enabled: true,
		ConfigJSON: fmt.Sprintf(`{"rejection_threshold":%d}`, threshold),
	}).Error; err != nil {
		t.Fatal(err)
	}
	store := NewAutomaticTaskStore(DB)
	task, err := store.SaveTask(ctx, automation.Task{
		Name: "health", Enabled: true, DeviceID: "other-device", ProfileICCID: "8901",
		TaskType: automation.TaskTypePublicIP, Environment: automation.EnvironmentCellular,
		Trigger: automation.TriggerRemoteDecline, TriggerPoolID: "pool-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.QueueRun(ctx, task.ID, now); !errors.Is(err, automation.ErrInvalidTask) {
		t.Fatalf("manual trigger: %v", err)
	}
	var finalRun automation.Run
	for index, step := range steps {
		reservation, err := dispatcher.Reserve(ctx, dispatch.ReserveInput{UserID: "test", PoolID: "pool-a", Callee: "+15551230000"}, []dispatch.Candidate{{
			PoolID: "pool-a", DeviceID: "source-device", CardID: "card-a", ProfileID: "profile-a", NumberID: "number-a", Online: true, Enabled: true, IMSReady: true, AlreadyActive: true,
		}})
		if err != nil {
			t.Fatal(err)
		}
		outcome, stat, inserted, err := dispatcher.RecordOutcome(ctx, dispatch.OutcomeInput{
			CallID: fmt.Sprintf("call-%d", index+1), CardID: "card-a", LeaseID: reservation.Lease.ID,
			RequestID: reservation.Request.ID, NumberID: reservation.Lease.NumberID, Kind: step.kind,
			Threshold: threshold, ObservedAt: now,
		})
		if err != nil || !inserted || outcome.ConsecutiveDeclines != step.streak {
			t.Fatalf("call %d: consecutive declines = %d, want %d; inserted=%v, err=%v", index+1, outcome.ConsecutiveDeclines, step.streak, inserted, err)
		}
		runs, err := store.ClaimDueRuns(ctx, now.Add(time.Second), 10)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("call %d: %s, consecutive declines=%d, queued tasks=%d", index+1, step.kind, step.streak, len(runs))
		if step.streak < threshold {
			if len(runs) != 0 || stat.DisabledAt != nil {
				t.Fatalf("call %d below threshold: runs=%+v disabled=%v", index+1, runs, stat.DisabledAt != nil)
			}
			continue
		}
		if stat.DisabledAt == nil || len(runs) != 1 || runs[0].TaskID != task.ID || runs[0].DeviceID != "other-device" {
			t.Fatalf("call %d at threshold: runs=%+v disabled=%v", index+1, runs, stat.DisabledAt != nil)
		}
		finalRun = runs[0]
	}
	restarted := NewAutomaticTaskStore(DB)
	if again, err := restarted.ClaimDueRuns(ctx, now.Add(2*time.Second), 10); err != nil || len(again) != 0 {
		t.Fatalf("duplicate threshold run: %+v, %v", again, err)
	}
	if recovered, err := restarted.RecoverRuns(ctx, now.Add(2*time.Second)); err != nil || len(recovered) != 1 || recovered[0].ID != finalRun.ID {
		t.Fatalf("threshold run not recovered: %+v, %v", recovered, err)
	}
}

func TestAutomaticTaskStoreClaimsDueTaskOnce(t *testing.T) {
	openTestDB(t)
	store := NewAutomaticTaskStore(DB)
	now := time.Date(2026, 8, 13, 12, 0, 0, 0, time.UTC)
	task, err := store.SaveTask(context.Background(), automation.Task{
		Name: "daily", Enabled: true, DeviceID: "wwan0", ProfileICCID: "8901",
		TaskType: automation.TaskTypePublicIP, Environment: automation.EnvironmentCellular,
		IntervalDays: 1, StartDate: "2026-08-01", RunTime: "09:00", Timezone: "UTC",
		NextRunAt: now.Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	runs, err := store.ClaimDueRuns(context.Background(), now, 10)
	if err != nil {
		t.Fatalf("ClaimDueRuns: %v", err)
	}
	if len(runs) != 1 || runs[0].TaskID != task.ID {
		t.Fatalf("runs = %+v", runs)
	}
	again, err := store.ClaimDueRuns(context.Background(), now, 10)
	if err != nil || len(again) != 0 {
		t.Fatalf("second claim = %+v, %v", again, err)
	}
	updated, err := store.GetTask(context.Background(), task.ID)
	if err != nil || !updated.NextRunAt.After(now) {
		t.Fatalf("next run was not advanced: %+v, %v", updated, err)
	}
}

func TestAutomaticTaskStoreRecoversInterruptedRuns(t *testing.T) {
	openTestDB(t)
	store := NewAutomaticTaskStore(DB)
	task, err := store.SaveTask(context.Background(), automation.Task{
		Name: "sms", DeviceID: "wwan0", ProfileICCID: "8901",
		TaskType: automation.TaskTypeSMS, Environment: automation.EnvironmentVoWiFi,
		IntervalDays: 1, StartDate: "2026-08-13", RunTime: "09:00", Timezone: "UTC",
		Payload: automation.Payload{Phone: "85075", Message: "INFO"}, NextRunAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	running, err := store.QueueRun(context.Background(), task.ID, time.Now())
	if err != nil {
		t.Fatalf("QueueRun: %v", err)
	}
	running.Status = automation.RunStatusRunning
	if err := store.UpdateRun(context.Background(), running); err != nil {
		t.Fatalf("UpdateRun: %v", err)
	}
	if _, err := store.RecoverRuns(context.Background(), time.Now()); err != nil {
		t.Fatalf("RecoverRuns: %v", err)
	}
	runs, _, err := store.ListRuns(context.Background(), task.ID, 10, 0)
	if err != nil || len(runs) != 1 || runs[0].Status != automation.RunStatusFailed {
		t.Fatalf("recovered runs = %+v, %v", runs, err)
	}
}

func TestAutomaticTaskStoreRejectsDeleteWhileRunQueued(t *testing.T) {
	openTestDB(t)
	store := NewAutomaticTaskStore(DB)
	task, err := store.SaveTask(context.Background(), automation.Task{
		Name: "ip", DeviceID: "wwan0", ProfileICCID: "8901",
		TaskType: automation.TaskTypePublicIP, Environment: automation.EnvironmentCellular,
		IntervalDays: 1, StartDate: "2026-08-13", RunTime: "09:00", Timezone: "UTC",
		NextRunAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatalf("SaveTask: %v", err)
	}
	if _, err := store.QueueRun(context.Background(), task.ID, time.Now()); err != nil {
		t.Fatalf("QueueRun: %v", err)
	}
	if err := store.DeleteTask(context.Background(), task.ID); !errors.Is(err, automation.ErrTaskBusy) {
		t.Fatalf("DeleteTask error = %v, want ErrTaskBusy", err)
	}
}
