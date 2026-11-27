package billing

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"gorm.io/gorm"
)

type storedCall struct {
	CallID     string
	RequestID  string
	UserID     string
	Direction  string
	Peer       string
	Status     string
	EndReason  string
	AnsweredAt *time.Time
	EndedAt    *time.Time
}

func (storedCall) TableName() string { return "voice_call_records" }

func TestBillingAssignmentsAndUsage(t *testing.T) {
	ctx := t.Context()
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "billing.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.Migrate(database); err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(&resourcecatalog.SubscriptionProfile{}, &resourcecatalog.PhoneNumber{},
		&resourcecatalog.NumberPool{}, &resourcecatalog.NumberPoolMember{}, &storedCall{}); err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 16, 10, 0, 0, 0, zone)
	service, err := New(database, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []identity.User{
		{ID: "u1", Username: "monthly", UsernameNormalized: "monthly", Role: identity.RoleMember},
		{ID: "u2", Username: "usage", UsernameNormalized: "usage", Role: identity.RoleMember},
	} {
		if err := database.Create(&user).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := database.Create(&resourcecatalog.NumberPool{ID: "pool", Name: "test pool", Enabled: true}).Error; err != nil {
		t.Fatal(err)
	}
	profileID := "profile"
	if err := database.Create(&resourcecatalog.SubscriptionProfile{ID: profileID, CardContainerID: "card"}).Error; err != nil {
		t.Fatal(err)
	}
	numbers := []resourcecatalog.PhoneNumber{
		{ID: "n1", E164: "+12025550101", SubscriptionProfileID: &profileID},
		{ID: "n2", E164: "+12025550102", SubscriptionProfileID: &profileID},
	}
	if err := database.Create(&numbers).Error; err != nil {
		t.Fatal(err)
	}
	for _, number := range numbers {
		if err := database.Create(&resourcecatalog.NumberPoolMember{
			ID: "member-" + number.ID, NumberPoolID: "pool", PhoneNumberID: number.ID, Enabled: true,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	assign := func(user, plan, number string) (Subscription, error) {
		return service.Assign(ctx, user, Assignment{PlanID: plan, StartsOn: "2026-11-16", Lines: []Line{{PoolID: "pool", NumberID: number}}})
	}
	if _, err := assign("u1", "monthly-number", "n1"); err != nil {
		t.Fatal(err)
	}
	if _, err := assign("u2", "monthly-usage", "n1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("exclusive line conflict = %v", err)
	}
	initial, err := assign("u2", "monthly-usage", "n2")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Capture(ctx, "u2", "pool", "n1", "bad", true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("using another subscriber's line = %v", err)
	}
	if err := service.Capture(ctx, "u2", "other-pool", "n2", "bad", true); !errors.Is(err, ErrForbidden) {
		t.Fatalf("using wrong pool = %v", err)
	}
	if err := service.Capture(ctx, "u2", "pool", "n2", "automatic", false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("managed user dialed through automatic mode: %v", err)
	}
	for _, item := range []struct{ user, id, request string }{
		{"u1", "n1", "r1"},
		{"u2", "n2", "r2"},
		{"u2", "n2", "r3"},
	} {
		if err := service.Capture(ctx, item.user, "pool", item.id, item.request, true); err != nil {
			t.Fatal(err)
		}
	}

	newPricing := initial.Pricing
	newPricing.MinuteCents = 100
	if _, err := service.SavePlan(ctx, "monthly-usage", "新价格", newPricing, true); err != nil {
		t.Fatal(err)
	}
	current, err := service.Access(ctx, "u2")
	if err != nil || current.Subscription == nil || current.Subscription.Pricing.MinuteCents != 60 {
		t.Fatalf("directory update modified existing snapshot: %+v, %v", current, err)
	}
	summaries, err := service.UserPlanSummaries(ctx)
	if err != nil || summaries["u1"].Name != "按号包月" || summaries["u1"].NumberCount != 1 ||
		summaries["u2"].Name != "按用户计时" || summaries["u2"].Pending {
		t.Fatalf("summary changed existing plan or binding: %+v, %v", summaries, err)
	}
	ended := now.Add(61 * time.Second)
	if err := service.Finalize(ctx, phone.CallRecord{
		CallID: "unlimited", RequestID: "r1", UserID: "u1", Direction: "outbound", Status: phone.StatusCompleted,
		AnsweredAt: &now, EndedAt: &ended,
	}); err != nil {
		t.Fatal(err)
	}
	metered := phone.CallRecord{
		CallID: "metered", RequestID: "r2", UserID: "u2", Direction: "outbound", Status: phone.StatusCompleted,
		AnsweredAt: &now, EndedAt: &ended,
	}
	if err := service.Finalize(ctx, metered); err != nil {
		t.Fatal(err)
	}
	duplicateEnd := now.Add(80 * time.Second)
	metered.EndedAt = &duplicateEnd
	if err := service.Finalize(ctx, metered); err != nil {
		t.Fatal(err)
	}
	if err := database.Create(&storedCall{
		CallID: "no answer", RequestID: "r3", UserID: "u2", Direction: "outbound", Status: phone.StatusDeclined,
		EndedAt: &ended,
	}).Error; err != nil {
		t.Fatal(err)
	}
	byUser := make(map[string]Invoice)
	invoices, err := service.Invoices(ctx, "2026-11", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range invoices {
		byUser[row.UserID] = row
	}
	unlimited, usage := byUser["u1"], byUser["u2"]
	if unlimited.TotalCents != 30000 || len(unlimited.Calls) != 1 || unlimited.Calls[0].ChargeCents != 0 {
		t.Fatalf("first month unlimited invoice: %+v", unlimited)
	}
	if usage.MonthlyCents != 15000 || usage.TotalCents != 15061 || len(usage.Calls) != 2 {
		t.Fatalf("first month usage invoice: %+v", usage)
	}
	charges, err := service.Charges(ctx, []string{"r2", "r3"})
	if err != nil || charges["r2"].BilledSeconds != 61 || charges["r3"].ChargeCents != 0 || charges["r3"].EndedAt == nil {
		t.Fatalf("persisted usage: %+v, %v", charges, err)
	}
	nextMonth, err := service.Invoices(ctx, "2026-12", "u2")
	if err != nil || len(nextMonth) != 1 || nextMonth[0].TotalCents != 30000 {
		t.Fatalf("full month statement: %+v, %v", nextMonth, err)
	}

	now = now.AddDate(0, 0, 4)
	replacement, err := service.Assign(ctx, "u2", Assignment{
		PlanID: "monthly-usage", StartsOn: "2026-11-20", Lines: []Line{{PoolID: "pool", NumberID: "n2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	future, err := service.Assign(ctx, "u2", Assignment{
		PlanID: "monthly-usage", StartsOn: "2026-12-01", Lines: []Line{{PoolID: "pool", NumberID: "n2"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Capture(ctx, "u2", "pool", "n2", "after-change", true); err != nil {
		t.Fatal(err)
	}
	finished := now.Add(30 * time.Second)
	if err := service.Finalize(ctx, phone.CallRecord{
		CallID: "metered-new", RequestID: "after-change", UserID: "u2", Direction: "outbound", Status: phone.StatusCompleted,
		AnsweredAt: &now, EndedAt: &finished,
	}); err != nil {
		t.Fatal(err)
	}
	statements, err := service.SubscriptionStatements(ctx, "2026-11")
	if err != nil || len(statements) != 4 {
		t.Fatalf("one row per subscription: %+v, %v", statements, err)
	}
	bySubscription := make(map[string]SubscriptionStatement)
	for _, statement := range statements {
		bySubscription[statement.ID] = statement
	}
	if old := bySubscription[initial.ID]; old.Status != "ended" || old.MonthlyCents != 4000 || old.UsageCents != 61 {
		t.Fatalf("ended subscription's month amounts: %+v", old)
	}
	if active := bySubscription[replacement.ID]; active.Status != "active" || active.MonthlyCents != 11000 || active.UsageCents != 50 || active.Pricing.MinuteCents != 100 || len(active.Lines) != 1 {
		t.Fatalf("active subscription's month amounts: %+v", active)
	}
	if pending := bySubscription[future.ID]; pending.Status != "pending" || pending.MonthlyCents != 0 || pending.UsageCents != 0 {
		t.Fatalf("pending subscription's month amounts: %+v", pending)
	}
	invoice, err := service.Invoices(ctx, "2026-11", "u2")
	if err != nil || len(invoice) != 1 || invoice[0].MonthlyCents != 15000 || invoice[0].UsageCents != 111 {
		t.Fatalf("statement amounts must agree with invoice: %+v, %v", invoice, err)
	}
}

func TestBoundedSubscriptionsPreserveChosenDates(t *testing.T) {
	ctx := t.Context()
	database, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "periods.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := identity.Migrate(database); err != nil {
		t.Fatal(err)
	}
	if err := database.AutoMigrate(&resourcecatalog.SubscriptionProfile{}, &resourcecatalog.PhoneNumber{},
		&resourcecatalog.NumberPool{}, &resourcecatalog.NumberPoolMember{}, &storedCall{}); err != nil {
		t.Fatal(err)
	}
	profileID := "profile"
	for _, row := range []any{
		&identity.User{ID: "u1", Username: "first", UsernameNormalized: "first", Role: identity.RoleMember},
		&identity.User{ID: "u2", Username: "second", UsernameNormalized: "second", Role: identity.RoleMember},
		&resourcecatalog.SubscriptionProfile{ID: profileID, CardContainerID: "card"},
		&resourcecatalog.PhoneNumber{ID: "n1", E164: "+12025550101", SubscriptionProfileID: &profileID},
		&resourcecatalog.NumberPool{ID: "pool", Name: "test pool", Enabled: true},
		&resourcecatalog.NumberPoolMember{ID: "pool-line", NumberPoolID: "pool", PhoneNumberID: "n1", Enabled: true},
	} {
		if err := database.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 11, 26, 3, 0, 0, 0, time.UTC)
	service, err := New(database, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	assign := func(user, from, until string) (Subscription, error) {
		return service.Assign(ctx, user, Assignment{PlanID: "monthly-number", StartsOn: from, EndsOn: until,
			Lines: []Line{{PoolID: "pool", NumberID: "n1"}}})
	}
	if _, err := assign("u1", "2026-11-26", "2026-11-26"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty validity interval: %v", err)
	}
	original, err := assign("u1", "2026-11-26", "2026-12-01")
	if err != nil || original.EndsOn != "2026-12-01" {
		t.Fatalf("assign bounded period: %+v, %v", original, err)
	}
	future, err := assign("u1", "2026-12-08", "2026-12-16")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := assign("u1", "2026-12-05", "2026-12-10"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("overlapping scheduled change: %v", err)
	}
	replacement, err := assign("u1", "2026-11-28", "2026-12-03")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.End(ctx, "u1", replacement.ID, "2026-11-26"); err != nil {
		t.Fatal(err)
	}
	wrong, err := assign("u1", "2026-11-28", "2026-12-05")
	if err != nil {
		t.Fatal(err)
	}
	fix := Assignment{StartsOn: "2026-11-29", EndsOn: "2026-12-05", Lines: []Line{{PoolID: "pool", NumberID: "n1"}}}
	corrected, err := service.UpdateSubscription(ctx, "u1", wrong.ID, fix)
	if err != nil || corrected.ID != wrong.ID || corrected.StartsOn != fix.StartsOn || corrected.Pricing != wrong.Pricing {
		t.Fatalf("correct unused subscription: %+v, %v", corrected, err)
	}
	var shortened Subscription
	if err := database.First(&shortened, "id = ?", original.ID).Error; err != nil || shortened.EndsOn != "2026-11-29" {
		t.Fatalf("previous authorization follows corrected start: %+v, %v", shortened, err)
	}
	conflicting := fix
	conflicting.StartsOn, conflicting.EndsOn = "2026-12-06", "2026-12-10"
	if _, err := service.UpdateSubscription(ctx, "u1", wrong.ID, conflicting); !errors.Is(err, ErrInvalid) {
		t.Fatalf("overlapping correction: %v", err)
	}
	if err := database.First(&shortened, "id = ?", original.ID).Error; err != nil || shortened.EndsOn != "2026-11-29" {
		t.Fatalf("failed correction changed previous authorization: %+v, %v", shortened, err)
	}
	if _, err := service.DeleteSubscription(ctx, "u2", wrong.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete under wrong user: %v", err)
	}
	if removed, err := service.DeleteSubscription(ctx, "u1", wrong.ID); err != nil || removed.ID != wrong.ID {
		t.Fatalf("delete incorrect subscription: %+v, %v", removed, err)
	}
	var bindings int64
	if err := database.Model(&Line{}).Where("subscription_id = ?", wrong.ID).Count(&bindings).Error; err != nil || bindings != 0 {
		t.Fatalf("deleted subscription retained %d bindings: %v", bindings, err)
	}
	if _, err := assign("u2", "2026-11-30", "2026-12-02"); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping exclusive reservation: %v", err)
	}
	if _, err := assign("u2", "2026-12-01", "2026-12-04"); err != nil {
		t.Fatalf("reuse number after its selected end: %v", err)
	}
	for _, check := range []struct{ day, subscriptionID string }{
		{"2026-11-30", original.ID}, {"2026-12-01", ""}, {"2026-12-08", future.ID}, {"2026-12-16", ""},
	} {
		now, err = time.ParseInLocation(dayLayout, check.day, service.zone)
		if err != nil {
			t.Fatal(err)
		}
		access, err := service.Access(ctx, "u1")
		if err != nil {
			t.Fatal(err)
		}
		actual := ""
		if access.Subscription != nil {
			actual = access.Subscription.ID
		}
		if actual != check.subscriptionID {
			t.Fatalf("active subscription on %s = %q, want %q", check.day, actual, check.subscriptionID)
		}
	}
	invoices, err := service.Invoices(ctx, "2026-11", "u1")
	if err != nil || len(invoices) != 1 || invoices[0].MonthlyCents != 10000 {
		t.Fatalf("month fee through the selected last day: %+v, %v", invoices, err)
	}
}

func TestBillingPerCallRoundUpAndCrashRecovery(t *testing.T) {
	start := time.Now()
	end := start.Add(61 * time.Second)
	record := phone.CallRecord{Status: phone.StatusCompleted, AnsweredAt: &start, EndedAt: &end}
	_, seconds, amount := calculateUsage(CallCharge{MinuteCents: 60, Rounding: CeilMinute}, record)
	if seconds != 120 || amount != 120 {
		t.Fatalf("round up = %d seconds and %d cents", seconds, amount)
	}
	record.EndReason = "process_restart"
	if _, billed, amount := calculateUsage(CallCharge{MinuteCents: 60}, record); billed != 0 || amount != 0 {
		t.Fatalf("restart without reliable end was charged %d seconds and %d cents", billed, amount)
	}
}
