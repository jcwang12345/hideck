package api

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

type thresholdDryRun func(context.Context, automation.Task) (string, error)

func (run thresholdDryRun) Execute(ctx context.Context, task automation.Task, _ func(string) error) (string, error) {
	return run(ctx, task)
}

func TestThresholdTaskExecutesOnSelectedDeviceAndEnforcesNumberQuota(t *testing.T) {
	openTestDB(t)
	ctx := t.Context()
	dispatcher, err := dispatch.New(db.DB, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const poolID, cardID, deviceID = "qa-pool", "qa-card", "wwan2"
	const source, executorSource, destination = "+12025550142", "+12025550143", "+12025550144"
	const triggerSIM, executorSIM = "8900010000000000001", "8900010000000000002"
	pool := resourcecatalog.NumberPool{ID: poolID, Name: "QA number pool", Enabled: true}
	if err := db.DB.Create(&pool).Error; err != nil {
		t.Fatal(err)
	}
	policy := resourcecatalog.DispatchPolicy{
		ID: "qa-policy", NumberPoolID: poolID, Name: "QA threshold",
		Strategy: "active_registered_least_used", ConfigJSON: `{"rejection_threshold":2}`, Enabled: true,
	}
	if err := db.DB.Create(&policy).Error; err != nil {
		t.Fatal(err)
	}
	server := &Server{dispatcher: dispatcher, resourceCatalog: resourcecatalog.NewService(db.DB)}
	if got := server.dispatchRemoteDeclineThreshold(ctx, poolID); got != 2 {
		t.Fatalf("pool rejection threshold = %d, want 2", got)
	}

	tz, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	budgetTime := time.Date(2026, 11, 25, 23, 59, 0, 0, tz)
	config := outbound.Config{CallNumberDaily: &outbound.CallNumberDaily{PerDay: 4, Zone: tz.String()}}
	quota, err := outbound.New(db.NewOutboundUsageStore(db.DB), config, func() time.Time { return budgetTime })
	if err != nil {
		t.Fatal(err)
	}
	schedulerErrs := make(chan error, 16)
	scheduler := automation.NewService(db.NewAutomaticTaskStore(db.DB), thresholdDryRun(func(ctx context.Context, task automation.Task) (string, error) {
		if task.DeviceID != deviceID || task.ProfileICCID != executorSIM ||
			task.TaskType != automation.TaskTypeCall || task.Environment != automation.EnvironmentVoWiFi ||
			task.Payload.Phone != destination {
			return "", fmt.Errorf("unexpected execution target: %+v", task)
		}
		if err := quota.Consume(ctx, outbound.Request{ICCID: executorSIM, SourceNumber: executorSource, Kind: outbound.Call, Units: 1}); err != nil {
			return "", err
		}
		return "simulated VoWiFi execution", nil
	}), automation.Options{
		PollInterval: 50 * time.Millisecond,
		OnError: func(err error) {
			select {
			case schedulerErrs <- err:
			default:
			}
		},
	})
	task, err := scheduler.SaveTask(ctx, automation.Task{
		Name: "QA threshold task", Enabled: true, DeviceID: deviceID, ProfileICCID: executorSIM,
		TaskType: automation.TaskTypeCall, Environment: automation.EnvironmentVoWiFi,
		Trigger: automation.TriggerRemoteDecline, TriggerPoolID: poolID,
		Payload: automation.Payload{Phone: destination, HoldSeconds: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := scheduler.Stop(stopCtx); err != nil {
			t.Error(err)
		}
	})

	const numberA, numberB = "qa-number-a", "qa-number-b"
	reserve := func(numberID string) (dispatch.Reservation, error) {
		return dispatcher.Reserve(ctx, dispatch.ReserveInput{UserID: "qa-user", PoolID: poolID, Callee: destination}, []dispatch.Candidate{{
			PoolID: poolID, DeviceID: "qa-source-device", CardID: cardID, ProfileID: "qa-profile", NumberID: numberID,
			Online: true, Enabled: true, IMSReady: true, AlreadyActive: true,
		}})
	}
	finishCall := func(callID, numberID, status string, sipCode int) phone.CallRecord {
		t.Helper()
		reservation, err := reserve(numberID)
		if err != nil {
			t.Fatal(err)
		}
		ended := time.Now().In(tz)
		record := phone.CallRecord{
			CallID: callID, UserID: "qa-user", PoolID: poolID, CardID: cardID, ProfileID: "qa-profile", NumberID: numberID,
			RequestID: reservation.Request.ID, ResourceLeaseID: reservation.Lease.ID,
			Status: status, SIPCode: sipCode, Terminator: "remote", EndedAt: &ended,
		}
		server.handleDispatchTerminalCall(record)
		return record
	}
	assertRunCount := func(want int64) {
		t.Helper()
		_, total, err := scheduler.ListRuns(ctx, task.ID, 10, 0)
		if err != nil || total != want {
			t.Fatalf("task runs: got %d, want %d, error %v", total, want, err)
		}
	}

	finishCall("qa-reject-a1", numberA, phone.StatusDeclined, 603)
	finishCall("qa-reject-b1", numberB, phone.StatusDeclined, 603)
	time.Sleep(150 * time.Millisecond)
	assertRunCount(0)
	t.Log("two_numbers_one_rejection_each task_runs=0")
	finishCall("qa-connected-a", numberA, phone.StatusCompleted, 200)
	finishCall("qa-reject-a2", numberA, phone.StatusDeclined, 603)
	time.Sleep(150 * time.Millisecond)
	assertRunCount(0)
	t.Log("same_number_rejection_interrupted_by_completed_call task_runs=0")
	finishCall("qa-busy-b", numberB, phone.StatusBusy, 486)
	second := finishCall("qa-reject-a3", numberA, phone.StatusDeclined, 607)
	deadline := time.Now().Add(5 * time.Second)
	for {
		select {
		case err := <-schedulerErrs:
			t.Fatal(err)
		default:
		}
		runs, total, err := scheduler.ListRuns(ctx, task.ID, 10, 0)
		if err != nil || total > 1 {
			t.Fatalf("task produced %d records: %v", total, err)
		}
		if len(runs) == 1 && runs[0].FinishedAt != nil {
			run := runs[0]
			if run.Status != automation.RunStatusSuccess || run.DeviceID != deviceID || run.Attempts != 1 ||
				run.Output != "simulated VoWiFi execution" || run.StartedAt == nil {
				t.Fatalf("unexpected task result: %+v", run)
			}
			t.Logf("consecutive_rejections=2 task_id=%d run_id=%d device=%s status=%s attempts=%d simulated=true",
				task.ID, run.ID, run.DeviceID, run.Status, run.Attempts)
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("scheduler did not run task: %+v", runs)
		}
		time.Sleep(20 * time.Millisecond)
	}
	server.handleDispatchTerminalCall(second)
	time.Sleep(150 * time.Millisecond)
	assertRunCount(1)
	if disabled, stat, err := dispatcher.CardDisabledToday(ctx, cardID); err != nil || !disabled || stat.RemoteDeclineCount != 4 {
		t.Fatalf("trigger card disabled=%v, rejections=%d, error=%v", disabled, stat.RemoteDeclineCount, err)
	}
	if _, err := reserve(numberA); !errors.Is(err, dispatch.ErrNoResource) {
		t.Fatalf("trigger card dispatch: got %v, want no resource", err)
	}
	t.Log("duplicate_rejection task_runs=1 trigger_card_disabled=true")
	if err := scheduler.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	consume := func(iccid, number string) error {
		return quota.Consume(ctx, outbound.Request{ICCID: iccid, SourceNumber: number, Kind: outbound.Call, Units: 1})
	}
	for attempt := 1; attempt <= 4; attempt++ {
		if err := consume(triggerSIM, source); err != nil {
			t.Fatalf("attempt %d should pass: %v", attempt, err)
		}
	}
	assertLimited := func(n string, err error) {
		t.Helper()
		var limited *outbound.LimitedError
		if !errors.As(err, &limited) || limited.Reason != "source_number_daily" || limited.RetryAfter != time.Minute {
			t.Fatalf("%s should hit daily quota: %v", n, err)
		}
	}
	assertLimited("fifth attempt", consume(triggerSIM, source))
	assertLimited("same source with changed ICCID", consume(executorSIM, source))
	for attempt := 2; attempt <= 4; attempt++ {
		if err := consume(executorSIM, executorSource); err != nil {
			t.Fatalf("executor number attempt %d should pass: %v", attempt, err)
		}
	}
	assertLimited("executor number after charging automatic task", consume(executorSIM, executorSource))
	t.Log("quota=4 attempts_1_to_4=allowed attempt_5=blocked same_number_new_sim=blocked independent_number=allowed automatic_task_attempt=charged")
	budgetTime = budgetTime.Add(time.Minute)
	if err := consume(triggerSIM, source); err != nil {
		t.Fatalf("quota did not reset at Shanghai midnight: %v", err)
	}
	t.Log("quota_reset_at_shanghai_midnight=true")
}
