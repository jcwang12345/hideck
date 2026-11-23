package api

import (
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/db"
)

func TestOverviewE911AddressStateReflectsCarrierConfirmation(t *testing.T) {
	openTestDB(t)
	const iccid = "89014103211118510720F"

	configured, confirmedAt := overviewE911AddressState(iccid)
	if configured || confirmedAt != nil {
		t.Fatalf("initial state=(%v, %v), want false/nil", configured, confirmedAt)
	}

	want := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	if err := db.ConfirmE911Address(iccid, want); err != nil {
		t.Fatal(err)
	}
	configured, confirmedAt = overviewE911AddressState("89014103211118510720")
	if !configured || confirmedAt == nil || !confirmedAt.Equal(want) {
		t.Fatalf("confirmed state=(%v, %v), want true/%v", configured, confirmedAt, want)
	}
}
