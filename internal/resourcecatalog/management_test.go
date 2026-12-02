package resourcecatalog

import (
	"context"
	"testing"
)

func TestDetectedNumberInventoryFollowsActiveSIM(t *testing.T) {
	service := newTestService(t)
	ctx := t.Context()
	card, err := service.SyncObservation(ctx, CardObservation{
		StableContainerKey: "reader/slot", DeviceID: "reader-device", CardPresent: true, PhysicalUICCConfirmed: true,
		ProfilesComplete: true, Profiles: []ProfileObservation{{ICCID: "8901001", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	profileID := card.Profiles[0].ID
	sync := func(e164 string) {
		t.Helper()
		if err := service.SyncDetectedPhoneNumbers(ctx, map[string]string{profileID: e164}); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []PhoneNumber {
		t.Helper()
		numbers, err := service.ListPhoneNumbers(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return numbers
	}

	sync("+12025550101")
	old := list()
	if len(old) != 1 || old[0].SubscriptionProfileID == nil || *old[0].SubscriptionProfileID != profileID {
		t.Fatalf("detected inventory = %+v", old)
	}
	sync("+12025550101")
	if again := list(); len(again) != 1 || again[0].ID != old[0].ID {
		t.Fatalf("reconcile replaced an existing number: %+v", again)
	}
	sync("+12025550102")
	numbers := list()
	if len(numbers) != 2 {
		t.Fatalf("inventory after MSISDN change = %+v", numbers)
	}
	for _, number := range numbers {
		if number.E164 == "+12025550102" {
			dial, err := service.ResolveCurrentVoiceResource(ctx, "reader-device", "8901001", "", number.E164)
			if err != nil || dial.Number.ID != number.ID {
				t.Fatalf("direct dial did not choose the detected number: %+v (%v)", dial, err)
			}
			incoming, err := service.IncomingNumberID(ctx, "8901001", "", number.E164)
			if err != nil || incoming != number.ID {
				t.Fatalf("incoming number after change = %q (%v)", incoming, err)
			}
			if err := service.DeletePhoneNumber(ctx, "admin", number.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	sync("+12025550102")
	if after := list(); len(after) != 1 || after[0].ID != old[0].ID {
		t.Fatalf("deleted number was restored automatically: %+v", after)
	}
}

func TestNumberPoolManagementAndUserVisibility(t *testing.T) {
	service := newTestService(t)
	ctx := context.Background()
	pool, err := service.CreateNumberPool(ctx, "admin", CreateNumberPoolInput{Name: "US primary"})
	if err != nil {
		t.Fatal(err)
	}
	card, err := service.SyncObservation(ctx, CardObservation{
		StableContainerKey: "reader/slot", CardPresent: true, PhysicalUICCConfirmed: true,
		ProfilesComplete: true, Profiles: []ProfileObservation{{ICCID: "8901001", Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	number, err := service.UpsertPhoneNumber(ctx, "admin", PhoneNumberInput{SubscriptionProfileID: card.Profiles[0].ID, E164: "+12025550123", Label: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReplacePoolMembers(ctx, "admin", pool.ID, []PoolMemberInput{{PhoneNumberID: number.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReplacePoolUsers(ctx, "admin", pool.ID, []PoolUserInput{{UserID: "member-1"}}); err != nil {
		t.Fatal(err)
	}
	memberPools, err := service.ListNumberPools(ctx, "member-1", false)
	if err != nil || len(memberPools) != 1 || len(memberPools[0].Members) != 1 {
		t.Fatalf("member pools=%+v err=%v", memberPools, err)
	}
	if memberPools[0].Members[0].Card == nil || memberPools[0].Members[0].Card.ID != card.ID {
		t.Fatalf("member card=%+v", memberPools[0].Members[0].Card)
	}
	otherPools, err := service.ListNumberPools(ctx, "member-2", false)
	if err != nil || len(otherPools) != 0 {
		t.Fatalf("other pools=%+v err=%v", otherPools, err)
	}
	adminPools, err := service.ListNumberPools(ctx, "admin", true)
	if err != nil || len(adminPools) != 1 || len(adminPools[0].Users) != 1 {
		t.Fatalf("admin pools=%+v err=%v", adminPools, err)
	}
}

func TestReplacePoolMembersIsAtomicAndAudited(t *testing.T) {
	service := newTestService(t)
	ctx := context.Background()
	pool, err := service.CreateNumberPool(ctx, "admin", CreateNumberPoolInput{Name: "pool"})
	if err != nil {
		t.Fatal(err)
	}
	number, err := service.UpsertPhoneNumber(ctx, "admin", PhoneNumberInput{E164: "+12025550124"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReplacePoolMembers(ctx, "admin", pool.ID, []PoolMemberInput{{PhoneNumberID: number.ID}, {PhoneNumberID: "missing"}}); err == nil {
		t.Fatal("ReplacePoolMembers accepted missing number")
	}
	view, err := service.GetNumberPool(ctx, pool.ID, "admin", true)
	if err != nil || len(view.Members) != 0 {
		t.Fatalf("members=%+v err=%v", view.Members, err)
	}
	if _, err := service.ReplacePoolMembers(ctx, "admin", pool.ID, []PoolMemberInput{{PhoneNumberID: number.ID}}); err != nil {
		t.Fatal(err)
	}
	events, err := service.ListAuditEvents(ctx, 20)
	if err != nil || len(events) < 3 {
		t.Fatalf("events=%+v err=%v", events, err)
	}
}

func TestIncomingNumberAccessRequiresMatchingLiveProfileAndGrant(t *testing.T) {
	service := newTestService(t)
	ctx := t.Context()
	const iccid, imsi = "89010001", "310260100000001"
	card, err := service.SyncObservation(ctx, CardObservation{
		StableContainerKey: "reader/slot", CardPresent: true, PhysicalUICCConfirmed: true,
		ProfilesComplete: true, Profiles: []ProfileObservation{{ICCID: iccid, IMSI: imsi, Active: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := service.CreateNumberPool(ctx, "admin", CreateNumberPoolInput{Name: "Inbound"})
	if err != nil {
		t.Fatal(err)
	}
	add := func(value string) PhoneNumber {
		t.Helper()
		number, err := service.UpsertPhoneNumber(ctx, "admin", PhoneNumberInput{
			SubscriptionProfileID: card.Profiles[0].ID, E164: value,
		})
		if err != nil {
			t.Fatal(err)
		}
		return number
	}
	number := add("+12025550123")
	if _, err := service.ReplacePoolMembers(ctx, "admin", pool.ID, []PoolMemberInput{{PhoneNumberID: number.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReplacePoolUsers(ctx, "admin", pool.ID, []PoolUserInput{{UserID: "member"}}); err != nil {
		t.Fatal(err)
	}
	check := func(user, card, destination string, want bool) {
		t.Helper()
		got, err := service.CanReceiveIncoming(ctx, user, card, destination, "")
		if err != nil || got != want {
			t.Fatalf("incoming access for %s/%s: allowed=%v err=%v want=%v", user, destination, got, err, want)
		}
	}
	check("member", iccid, "sip:%2B12025550123@ims.invalid;user=phone", true)
	check("member", iccid, "tel:2025550123", true)
	check("member", iccid, imsi+"@ims.invalid", true)
	check("member", iccid, "tel:+12025550124", false)
	check("other", iccid, "tel:+12025550123", false)
	check("member", "wrong-card", "tel:+12025550123", false)
	add("+12025550124")
	check("member", iccid, imsi+"@ims.invalid", false)
	check("member", iccid, "", false)
	check("member", iccid, "tel:+12025550123", true)
	if _, err := service.ReplacePoolUsers(ctx, "admin", pool.ID, nil); err != nil {
		t.Fatal(err)
	}
	check("member", iccid, "tel:+12025550123", false)
}

func TestPhoneNumberRequiresE164AndPolicyJSON(t *testing.T) {
	service := newTestService(t)
	ctx := context.Background()
	if _, err := service.UpsertPhoneNumber(ctx, "admin", PhoneNumberInput{E164: "2025550123"}); err == nil {
		t.Fatal("accepted non-E164 number")
	}
	pool, err := service.CreateNumberPool(ctx, "admin", CreateNumberPoolInput{Name: "pool"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.UpsertDispatchPolicy(ctx, "admin", DispatchPolicyInput{NumberPoolID: pool.ID, Name: "default", ConfigJSON: "{"}); err == nil {
		t.Fatal("accepted invalid JSON")
	}
	if _, err := service.UpsertDispatchPolicy(ctx, "admin", DispatchPolicyInput{NumberPoolID: pool.ID, Name: "default", ConfigJSON: `{"decline_threshold":3}`}); err != nil {
		t.Fatal(err)
	}
}
