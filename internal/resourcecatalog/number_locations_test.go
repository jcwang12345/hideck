package resourcecatalog

import (
	"context"
	"testing"
	"time"
)

func TestReconcileNumberLocationPreservesEUICCAndBindings(t *testing.T) {
	service := newTestService(t)
	ctx := context.Background()
	started := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	const iccid = "8901000000000000071"
	const spareICCID = "8901000000000000072"
	const number = "+12025550171"
	const oldDevice = "terminal-a~wwan6"
	const newDevice = "terminal-b~wwan8"
	const aid = "A0000005591010FFFFFFFF8900000100"
	card, err := service.SyncObservation(ctx, CardObservation{
		DeviceID: oldDevice, SlotID: aid, ISDRAID: aid, EID: "89049032000001000000113509931071",
		CardPresent: true, ProfilesComplete: true, ObservedAt: started,
		Profiles: []ProfileObservation{{ICCID: iccid, Active: true}, {ICCID: spareICCID, Name: "Spare"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	profile := profilesByICCID(card.Profiles)[iccid]
	line, err := service.ImportDeviceNumber(ctx, "admin", PhoneNumberInput{SubscriptionProfileID: profile.ID, E164: number})
	if err != nil {
		t.Fatal(err)
	}
	seen := CardObservation{DeviceID: newDevice, SlotID: "primary", CardPresent: true, ProfilesComplete: true,
		ObservedAt: started.Add(time.Minute), Profiles: []ProfileObservation{{ICCID: iccid + "F", Active: true}}}
	// Reproduce the temporary primary-slot row created before the move was reconciled.
	if _, err := service.SyncObservation(ctx, seen); err != nil {
		t.Fatal(err)
	}
	location := ObservedNumberLocation{DeviceID: newDevice, ICCID: iccid + "F", Number: number, Card: seen}
	if err := service.ReconcileNumberLocations(ctx, seen.ObservedAt, []ObservedNumberLocation{location}); err != nil {
		t.Fatal(err)
	}
	resolved, err := service.ResolveCurrentVoiceResource(ctx, newDevice, iccid, line.ID, number)
	if err != nil || resolved.Card.ID != card.ID || resolved.Profile.ID != profile.ID || resolved.Number.ID != line.ID {
		t.Fatalf("new location could not use the original binding: %+v, %v", resolved, err)
	}
	refreshed, err := service.SyncObservation(ctx, seen)
	if err != nil || refreshed.ID != card.ID || refreshed.LastDeviceID != newDevice ||
		refreshed.LastSlotID != aid || profilesByICCID(refreshed.Profiles)[spareICCID].Name != "Spare" {
		t.Fatalf("primary-slot refresh lost the stable eUICC identity: %+v, %v", refreshed, err)
	}
	if _, err := service.ResolveCurrentVoiceResource(ctx, oldDevice, iccid, line.ID, number); err != ErrNotFound {
		t.Fatalf("old device retained the moved number: %v", err)
	}
	if err := service.ReconcileNumberLocations(ctx, started, []ObservedNumberLocation{{DeviceID: oldDevice, ICCID: iccid, Number: number}}); err != nil {
		t.Fatal(err)
	}
	if final, err := service.Get(ctx, card.ID); err != nil || final.LastDeviceID != newDevice {
		t.Fatalf("stale snapshot rolled the location back: %+v, %v", final, err)
	}
	spareNumber, err := service.UpsertPhoneNumber(ctx, "admin", PhoneNumberInput{
		SubscriptionProfileID: profilesByICCID(card.Profiles)[spareICCID].ID, E164: "+12025550172",
	})
	if err != nil {
		t.Fatal(err)
	}
	seen.Profiles = []ProfileObservation{{ICCID: spareICCID, Active: true}}
	if err := service.ReconcileNumberLocations(ctx, started.Add(2*time.Minute), []ObservedNumberLocation{{
		DeviceID: newDevice, ICCID: spareICCID, Number: spareNumber.E164, Card: seen,
	}}); err != nil {
		t.Fatal(err)
	}
	updated, err := service.Get(ctx, card.ID)
	profiles := profilesByICCID(updated.Profiles)
	if err != nil || profiles[iccid].Active || !profiles[iccid].Present || !profiles[spareICCID].Active {
		t.Fatalf("profile change did not preserve both eSIM profiles: %+v, %v", updated, err)
	}
}

func TestReconcileNumberLocationRejectsReplacedAndDuplicateSIM(t *testing.T) {
	service := newTestService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	const iccid = "8901000000000000071"
	const replacement = "8901000000000000072"
	const number = "+12025550171"
	card, err := service.SyncObservation(ctx, CardObservation{DeviceID: "old", SlotID: "primary", CardPresent: true,
		PhysicalUICCConfirmed: true, ProfilesComplete: true, ObservedAt: now,
		Profiles: []ProfileObservation{{ICCID: iccid, Active: true}}})
	if err != nil {
		t.Fatal(err)
	}
	line, err := service.ImportDeviceNumber(ctx, "admin", PhoneNumberInput{SubscriptionProfileID: card.Profiles[0].ID, E164: number})
	if err != nil {
		t.Fatal(err)
	}
	wrong := ObservedNumberLocation{DeviceID: "old", ICCID: replacement, Number: number}
	valid := ObservedNumberLocation{DeviceID: "new", ICCID: iccid, Number: number,
		Card: CardObservation{SlotID: "primary", PhysicalUICCConfirmed: true}}
	duplicate := ObservedNumberLocation{DeviceID: "other", ICCID: iccid + "F"}
	for _, snapshot := range [][]ObservedNumberLocation{{wrong}, {valid, duplicate}, {valid, wrong}} {
		if err := service.ReconcileNumberLocations(ctx, now.Add(time.Minute), snapshot); err != nil {
			t.Fatal(err)
		}
		if unchanged, err := service.Get(ctx, card.ID); err != nil || unchanged.LastDeviceID != "old" {
			t.Fatalf("ambiguous or replaced SIM moved the original binding: %+v, %v", unchanged, err)
		}
	}
	if err := service.ReconcileNumberLocations(ctx, now.Add(time.Minute), []ObservedNumberLocation{valid}); err != nil {
		t.Fatal(err)
	}
	observed, err := service.SyncObservation(ctx, CardObservation{DeviceID: "new", SlotID: "primary", CardPresent: true,
		PhysicalUICCConfirmed: true, ProfilesComplete: true, ObservedAt: now.Add(time.Minute),
		Profiles: []ProfileObservation{{ICCID: iccid, Active: true}}})
	if err != nil || observed.ID != card.ID {
		t.Fatalf("moved physical SIM got a new card identity: %+v, %v", observed, err)
	}
	if resolved, err := service.ResolveCurrentVoiceResource(ctx, "new", iccid, line.ID, number); err != nil || resolved.Number.ID != line.ID {
		t.Fatalf("moved physical SIM lost its number: %+v, %v", resolved, err)
	}
}
