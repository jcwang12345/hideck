package db

import (
	"testing"
	"time"
)

func TestE911AddressStateMigratedAndConfirmedByCanonicalICCID(t *testing.T) {
	openTestDB(t)
	if !DB.Migrator().HasTable(&E911AddressState{}) {
		t.Fatal("e911_address_states 表未建")
	}

	confirmedAt := time.Date(2026, 11, 23, 9, 30, 0, 0, time.UTC)
	if err := ConfirmE911Address(" 89014103211118510720F ", confirmedAt); err != nil {
		t.Fatalf("ConfirmE911Address() error=%v", err)
	}
	state, err := GetE911AddressState("89014103211118510720")
	if err != nil {
		t.Fatalf("GetE911AddressState() error=%v", err)
	}
	if !state.Configured {
		t.Fatal("Configured=false, want true")
	}
	if !state.ConfirmedAt.Equal(confirmedAt) {
		t.Fatalf("ConfirmedAt=%s want %s", state.ConfirmedAt, confirmedAt)
	}
}

func TestGetE911AddressStateMissing(t *testing.T) {
	openTestDB(t)
	if _, err := GetE911AddressState("missing"); err != ErrE911AddressStateNotFound {
		t.Fatalf("error=%v want ErrE911AddressStateNotFound", err)
	}
}
