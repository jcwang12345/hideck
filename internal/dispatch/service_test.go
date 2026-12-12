package dispatch

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func newTestService(t *testing.T, now *time.Time) (*Service, *gorm.DB) {
	t.Helper()
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "dispatch.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(database); err != nil {
		t.Fatal(err)
	}
	service, err := New(database, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	return service, database
}

func eligibleCandidate(device, card, profile, number string) Candidate {
	return Candidate{PoolID: "pool-1", DeviceID: device, CardID: card, ProfileID: profile, NumberID: number, Online: true, Enabled: true}
}

func TestNewUsesEmbeddedChinaStandardTime(t *testing.T) {
	now := time.Date(2026, 11, 20, 16, 30, 0, 0, time.UTC)
	service, _ := newTestService(t, &now)

	if got := service.businessDate(now); got != "2026-11-21" {
		t.Fatalf("business date=%q want 2026-11-21", got)
	}
	name, offset := now.In(service.location).Zone()
	if name != "Asia/Shanghai" || offset != 8*60*60 {
		t.Fatalf("zone=(%q, %d) want (Asia/Shanghai, 28800)", name, offset)
	}
}

func TestReservePrefersReadyThenLeastUsed(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	service, _ := newTestService(t, &now)
	candidates := []Candidate{
		eligibleCandidate("dev-a", "card-a", "profile-a", "num-a"),
		eligibleCandidate("dev-b", "card-b", "profile-b", "num-b"),
		eligibleCandidate("dev-c", "card-c", "profile-c", "num-c"),
	}
	candidates[0].DailyUseCount = 0
	candidates[1].AlreadyActive, candidates[1].IMSReady, candidates[1].DailyUseCount = true, true, 7
	candidates[2].AlreadyActive, candidates[2].IMSReady, candidates[2].DailyUseCount = true, true, 1
	reservation, err := service.Reserve(context.Background(), ReserveInput{UserID: "user-1", PoolID: "pool-1", Callee: "+12025550100", EnforceUserLimit: true}, candidates)
	if err != nil {
		t.Fatal(err)
	}
	if reservation.Lease.DeviceID != "dev-c" {
		t.Fatalf("device=%q want dev-c", reservation.Lease.DeviceID)
	}
}

func TestReserveHonorsPoolPriorityWithinReadinessClass(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	service, _ := newTestService(t, &now)
	high := eligibleCandidate("dev-high", "card-high", "profile-high", "num-high")
	low := eligibleCandidate("dev-low", "card-low", "profile-low", "num-low")
	high.AlreadyActive, high.IMSReady, high.Priority, high.DailyUseCount = true, true, 10, 0
	low.AlreadyActive, low.IMSReady, low.Priority, low.DailyUseCount = true, true, 1, 20
	reservation, err := service.Reserve(context.Background(), ReserveInput{UserID: "user-1", PoolID: "pool-1", Callee: "+12025550100", EnforceUserLimit: true}, []Candidate{high, low})
	if err != nil {
		t.Fatal(err)
	}
	if reservation.Lease.DeviceID != "dev-low" {
		t.Fatalf("device=%q want dev-low", reservation.Lease.DeviceID)
	}
}

func TestReserveAutomaticKeepsSelectedPoolAndUserLimit(t *testing.T) {
	now := time.Now()
	service, _ := newTestService(t, &now)
	first := eligibleCandidate("dev-a", "card-a", "profile-a", "num-a")
	first.Busy = true
	second := eligibleCandidate("dev-b", "card-b", "profile-b", "num-b")
	second.PoolID = "pool-2"
	candidates := []Candidate{first, second}
	reservation, err := service.ReserveAutomatic(t.Context(), "user-1", "+12025550100", candidates)
	if err != nil {
		t.Fatal(err)
	}
	if reservation.Request.PoolID != "pool-2" || reservation.Lease.PoolID != "pool-2" || reservation.Lease.DeviceID != "dev-b" {
		t.Fatalf("reservation did not retain the selected pool: %+v", reservation)
	}
	first.Busy = false
	if _, err := service.ReserveAutomatic(t.Context(), "user-1", "+12025550101", []Candidate{first}); !errors.Is(err, ErrActiveUserLease) {
		t.Fatalf("concurrent automatic call err=%v", err)
	}
}

func TestMemberLeastRecentlyUsedPreviewAndReservation(t *testing.T) {
	now := time.Now()
	service, _ := newTestService(t, &now)
	candidates := []Candidate{
		eligibleCandidate("dev-a", "card-a", "profile-a", "num-a"),
		eligibleCandidate("dev-b", "card-b", "profile-b", "num-b"),
		eligibleCandidate("dev-c", "card-c", "profile-c", "num-c"),
	}
	for i := range candidates {
		candidates[i].AlreadyActive, candidates[i].IMSReady = true, true
		candidates[i].Priority = 5 - i
	}
	candidates[1].PoolID = "pool-2"
	for i, expected := range []string{"num-a", "num-c", "num-b", "num-a", "num-c"} {
		now = now.Add(time.Second)
		candidates[1].Busy = i == 1
		next, err := service.NextLeastRecentlyUsedNumber(t.Context(), "member", candidates)
		if err != nil || next != expected {
			t.Fatalf("preview step %d = %q, %v; want %q", i, next, err, expected)
		}
		reservation, err := service.ReserveLeastRecentlyUsed(t.Context(), "member", "+12025550100", candidates)
		if err != nil || reservation.Lease.NumberID != expected {
			t.Fatalf("reserve step %d = %+v, %v; want %q", i, reservation, err, expected)
		}
		if _, err := service.ReserveLeastRecentlyUsed(t.Context(), "member", "+12025550100", candidates); !errors.Is(err, ErrActiveUserLease) {
			t.Fatalf("second reservation err=%v", err)
		}
		if err := service.BindCall(t.Context(), reservation.Lease.ID, "call-"+reservation.Request.ID); err != nil {
			t.Fatal(err)
		}
		if err := service.Release(t.Context(), reservation.Lease.ID, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	next, err := service.NextLeastRecentlyUsedNumber(t.Context(), "another member", candidates[1:])
	if err != nil || next != "num-b" {
		t.Fatalf("new member preview = %q, %v", next, err)
	}
}

func TestLeastRecentlyUsedPrefersActualCallEndAndKeepsHistoryPerMember(t *testing.T) {
	base := time.Date(2026, 12, 10, 16, 0, 0, 0, time.UTC)
	now := base.Add(-2 * time.Hour)
	service, _ := newTestService(t, &now)
	candidates := []Candidate{
		eligibleCandidate("dev-a", "card-a", "profile-a", "num-a"),
		eligibleCandidate("dev-b", "card-b", "profile-b", "num-b"),
		eligibleCandidate("dev-c", "card-c", "profile-c", "num-c"),
		eligibleCandidate("dev-d", "card-d", "profile-d", "num-d"),
	}
	ctx := t.Context()
	for _, candidate := range candidates[:2] {
		reservation, err := service.ReserveLeastRecentlyUsed(ctx, "member", "+12025550100", []Candidate{candidate})
		if err != nil {
			t.Fatal(err)
		}
		if err := service.BindCall(ctx, reservation.Lease.ID, "call-"+candidate.NumberID); err != nil {
			t.Fatal(err)
		}
		if err := service.Release(ctx, reservation.Lease.ID, "", ""); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
	}
	for _, outcome := range []OutcomeInput{
		{CallID: "call-num-a", UserID: "member", NumberID: "num-a", Kind: OutcomeCompleted, ObservedAt: base.Add(-time.Minute).In(time.FixedZone("CST", 8*3600))},
		{CallID: "fast-reject", UserID: "member", NumberID: "num-c", Kind: OutcomeBusy, ObservedAt: base.Add(-20 * time.Minute)},
		{CallID: "another-users-call", UserID: "another member", NumberID: "num-d", Kind: OutcomeCompleted, ObservedAt: base},
	} {
		if _, _, _, err := service.RecordOutcome(ctx, outcome); err != nil {
			t.Fatal(err)
		}
	}
	undialed, err := service.ReserveLeastRecentlyUsed(ctx, "member", "+12025550100", candidates[3:])
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Release(ctx, undialed.Lease.ID, "ims_not_ready", "registration failed before dialing"); err != nil {
		t.Fatal(err)
	}
	for _, expected := range []int{3, 1, 2, 0} {
		next, err := service.NextLeastRecentlyUsedNumber(ctx, "member", candidates)
		if err != nil || next != candidates[expected].NumberID {
			t.Fatalf("next = %q, %v; want %q", next, err, candidates[expected].NumberID)
		}
		candidates[expected].Busy = true
	}
}

func TestCountryLeastRecentlyUsedKeepsSeparateHistoryAndLeases(t *testing.T) {
	now := time.Now()
	service, database := newTestService(t, &now)
	sqlDB, err := database.DB()
	if err != nil {
		t.Fatal(err)
	}
	// Production serializes SQLite writes using a single connection.
	sqlDB.SetMaxOpenConns(1)
	ctx := t.Context()
	us := []Candidate{
		eligibleCandidate("device-us-1", "card-us-1", "profile-us-1", "num-us-1"),
		eligibleCandidate("device-us-2", "card-us-2", "profile-us-2", "num-us-2"),
	}
	my := []Candidate{eligibleCandidate("device-my-1", "card-my-1", "profile-my-1", "num-my-1")}
	my[0].PoolID = "malaysia"
	for _, step := range []struct {
		candidates []Candidate
		callee     string
		want       string
	}{
		{us, "+12025550100", "num-us-1"}, {my, "+60123456789", "num-my-1"}, {us, "+12025550100", "num-us-2"},
	} {
		now = now.Add(time.Second)
		reservation, err := service.ReserveLeastRecentlyUsed(ctx, "member", step.callee, step.candidates)
		if err != nil || reservation.Lease.NumberID != step.want {
			t.Fatalf("selected %q, %v; want %q", reservation.Lease.NumberID, err, step.want)
		}
		if err := service.BindCall(ctx, reservation.Lease.ID, "call-"+reservation.Request.ID); err != nil {
			t.Fatal(err)
		}
		if err := service.Release(ctx, reservation.Lease.ID, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	type attempt struct {
		number string
		err    error
	}
	start := make(chan struct{})
	results := make(chan attempt, 2)
	for _, user := range []string{"first", "second"} {
		go func() {
			<-start
			reservation, err := service.ReserveLeastRecentlyUsed(ctx, user, "+12025550100", us)
			results <- attempt{reservation.Lease.NumberID, err}
		}()
	}
	close(start)
	reserved := make(map[string]bool)
	for range 2 {
		result := <-results
		if result.err != nil || reserved[result.number] {
			t.Fatalf("concurrent reservation = %q, %v", result.number, result.err)
		}
		reserved[result.number] = true
	}
	if _, err := service.ReserveLeastRecentlyUsed(ctx, "third", "+12025550100", us); !errors.Is(err, ErrNoResource) {
		t.Fatalf("third request with both lines occupied = %v", err)
	}
}

func TestReserveEnforcesDeviceAndUserLease(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	service, _ := newTestService(t, &now)
	candidate := eligibleCandidate("dev-a", "card-a", "profile-a", "num-a")
	first, err := service.Reserve(context.Background(), ReserveInput{UserID: "user-1", PoolID: "pool-1", Callee: "100", EnforceUserLimit: true}, []Candidate{candidate})
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Reserve(context.Background(), ReserveInput{UserID: "user-2", PoolID: "pool-1", Callee: "101", EnforceUserLimit: true}, []Candidate{candidate})
	if !errors.Is(err, ErrNoResource) {
		t.Fatalf("device conflict err=%v", err)
	}
	other := eligibleCandidate("dev-b", "card-b", "profile-b", "num-b")
	_, err = service.Reserve(context.Background(), ReserveInput{UserID: "user-1", PoolID: "pool-1", Callee: "102", EnforceUserLimit: true}, []Candidate{other})
	if !errors.Is(err, ErrActiveUserLease) {
		t.Fatalf("user conflict err=%v", err)
	}
	if err := service.Release(context.Background(), first.Lease.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Reserve(context.Background(), ReserveInput{UserID: "user-1", PoolID: "pool-1", Callee: "103", EnforceUserLimit: true}, []Candidate{other}); err != nil {
		t.Fatal(err)
	}
}

func TestMaintenanceLeaseBlocksCallsAndCompletesOnRelease(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	service, database := newTestService(t, &now)
	maintenance, err := service.ReserveMaintenance(context.Background(), MaintenanceInput{
		UserID: "admin", Operation: "profile_switch", DeviceID: "dev-a", CardID: "card-a", ProfileID: "profile-b",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = service.Reserve(context.Background(), ReserveInput{
		UserID: "user-1", PoolID: "pool-1", Callee: "100", EnforceUserLimit: true,
	}, []Candidate{eligibleCandidate("dev-a", "card-a", "profile-a", "num-a")})
	if !errors.Is(err, ErrNoResource) {
		t.Fatalf("call during maintenance err=%v", err)
	}
	if err := service.Release(context.Background(), maintenance.Lease.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	var request CallRequest
	if err := database.First(&request, "id = ?", maintenance.Request.ID).Error; err != nil {
		t.Fatal(err)
	}
	if request.State != RequestCompleted {
		t.Fatalf("maintenance request state=%q want completed", request.State)
	}
	if _, err := service.Reserve(context.Background(), ReserveInput{
		UserID: "user-1", PoolID: "pool-1", Callee: "101", EnforceUserLimit: true,
	}, []Candidate{eligibleCandidate("dev-a", "card-a", "profile-a", "num-a")}); err != nil {
		t.Fatal(err)
	}
}

func TestLeaseTransitionUsesCAS(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	service, _ := newTestService(t, &now)
	reservation, err := service.Reserve(context.Background(), ReserveInput{UserID: "user-1", PoolID: "pool-1", Callee: "100", EnforceUserLimit: true}, []Candidate{eligibleCandidate("dev-a", "card-a", "profile-a", "num-a")})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := service.Transition(context.Background(), reservation.Lease.ID, 1, LeaseReady)
	if err != nil || lease.Version != 2 {
		t.Fatalf("transition lease=%+v err=%v", lease, err)
	}
	if _, err := service.Transition(context.Background(), reservation.Lease.ID, 1, LeaseDialing); !errors.Is(err, ErrLeaseConflict) {
		t.Fatalf("stale transition err=%v", err)
	}
	if _, err := service.Transition(context.Background(), reservation.Lease.ID, 2, LeaseConnected); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("invalid transition err=%v", err)
	}
}

func TestRemoteDeclineIsIdempotentAndDisablesThirdTime(t *testing.T) {
	now := time.Date(2026, 11, 20, 23, 30, 0, 0, time.FixedZone("CST", 8*3600))
	service, _ := newTestService(t, &now)
	for index, callID := range []string{"call-1", "call-2", "call-3"} {
		outcome, stat, inserted, err := service.RecordOutcome(context.Background(), OutcomeInput{CallID: callID, CardID: "card-a", NumberID: "num-a", Kind: OutcomeRemoteDeclined, SIPCode: 603, Terminator: "remote", ObservedAt: now})
		if err != nil || !inserted || !outcome.Counted || stat.RemoteDeclineCount != index+1 {
			t.Fatalf("index=%d outcome=%+v stat=%+v inserted=%v err=%v", index, outcome, stat, inserted, err)
		}
	}
	disabled, stat, err := service.CardDisabledToday(context.Background(), "card-a")
	if err != nil || !disabled || stat.RemoteDeclineCount != 3 {
		t.Fatalf("disabled=%v stat=%+v err=%v", disabled, stat, err)
	}
	_, duplicate, inserted, err := func() (CallOutcome, CardDailyStat, bool, error) {
		return service.RecordOutcome(context.Background(), OutcomeInput{CallID: "call-3", CardID: "card-a", NumberID: "num-a", Kind: OutcomeRemoteDeclined, SIPCode: 603, Terminator: "remote", ObservedAt: now})
	}()
	if err != nil || inserted || duplicate.RemoteDeclineCount != 0 {
		t.Fatalf("duplicate stat=%+v inserted=%v err=%v", duplicate, inserted, err)
	}
	var persisted CardDailyStat
	if err := service.db.First(&persisted, "card_id = ? AND business_date = ?", "card-a", "2026-11-20").Error; err != nil || persisted.RemoteDeclineCount != 3 {
		t.Fatalf("persisted=%+v err=%v", persisted, err)
	}
}

func TestBusyNoAnswerAndNextDayDoNotStayDisabled(t *testing.T) {
	now := time.Date(2026, 11, 20, 23, 59, 0, 0, time.FixedZone("CST", 8*3600))
	service, _ := newTestService(t, &now)
	for _, input := range []OutcomeInput{
		{CallID: "busy", CardID: "card-a", Kind: OutcomeBusy, SIPCode: 486, ObservedAt: now},
		{CallID: "no-answer", CardID: "card-a", Kind: OutcomeNoAnswer, SIPCode: 408, ObservedAt: now},
	} {
		outcome, _, _, err := service.RecordOutcome(context.Background(), input)
		if err != nil || outcome.Counted {
			t.Fatalf("outcome=%+v err=%v", outcome, err)
		}
	}
	for _, id := range []string{"decline-1", "decline-2", "decline-3"} {
		if _, _, _, err := service.RecordOutcome(context.Background(), OutcomeInput{CallID: id, CardID: "card-a", NumberID: "num-a", Kind: OutcomeRemoteDeclined, SIPCode: 607, Terminator: "remote", ObservedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(2 * time.Minute)
	disabled, _, err := service.CardDisabledToday(context.Background(), "card-a")
	if err != nil || disabled {
		t.Fatalf("next day disabled=%v err=%v", disabled, err)
	}
}

func TestNormalizeVoiceOutcomeOnlyCountsExplicitRemoteDecline(t *testing.T) {
	tests := []struct {
		kind       string
		code       int
		terminator string
		want       OutcomeKind
	}{
		{"declined", 603, "remote", OutcomeRemoteDeclined},
		{"declined", 607, "remote", OutcomeRemoteDeclined},
		{"busy", 486, "remote", OutcomeBusy},
		{"declined", 603, "local", OutcomeUnknownFailed},
		{"declined", 486, "remote", OutcomeUnknownFailed},
	}
	for _, test := range tests {
		if got := NormalizeVoiceOutcome(test.kind, test.code, test.terminator, false); got != test.want {
			t.Fatalf("kind=%s code=%d terminator=%s got=%s want=%s", test.kind, test.code, test.terminator, got, test.want)
		}
	}
}

func TestReleaseMarksFailedRequestAndDailyUsageCountsAllOutcomes(t *testing.T) {
	now := time.Date(2026, 11, 20, 9, 0, 0, 0, time.FixedZone("CST", 8*3600))
	service, database := newTestService(t, &now)
	reservation, err := service.Reserve(context.Background(), ReserveInput{UserID: "user-1", PoolID: "pool-1", Callee: "100", EnforceUserLimit: true}, []Candidate{eligibleCandidate("dev-a", "card-a", "profile-a", "num-a")})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Release(context.Background(), reservation.Lease.ID, "ims_not_ready", "timeout"); err != nil {
		t.Fatal(err)
	}
	var request CallRequest
	if err := database.First(&request, "id = ?", reservation.Request.ID).Error; err != nil {
		t.Fatal(err)
	}
	if request.State != RequestFailed || request.FailureCode != "ims_not_ready" {
		t.Fatalf("request=%+v", request)
	}
	for _, input := range []OutcomeInput{
		{CallID: "completed", CardID: "card-a", NumberID: "num-a", Kind: OutcomeCompleted, ObservedAt: now.Add(-time.Minute)},
		{CallID: "busy", CardID: "card-a", NumberID: "num-a", Kind: OutcomeBusy, ObservedAt: now},
		{CallID: "older", CardID: "card-b", NumberID: "num-b", Kind: OutcomeCompleted, ObservedAt: now.Add(-time.Hour)},
	} {
		if _, _, _, err := service.RecordOutcome(context.Background(), input); err != nil {
			t.Fatal(err)
		}
	}
	counts, err := service.DailyUsageCounts(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if counts["card-a"] != 2 || counts["card-b"] != 1 {
		t.Fatalf("daily usage=%v", counts)
	}
	lastUsed, err := service.LastUsedTimes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !lastUsed["num-a"].Equal(now) || !lastUsed["num-b"].Equal(now.Add(-time.Hour)) {
		t.Fatalf("last used=%v", lastUsed)
	}
}
