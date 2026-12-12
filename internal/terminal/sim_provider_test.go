package terminal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	enginesim "github.com/iniwex5/vowifi-go/engine/sim"
)

func TestSIMAKAProviderRoutesSessionChallenges(t *testing.T) {
	identity := SIMIdentity{ICCID: "8901000000000000001F", IMSI: "310260000000001"}
	authenticated := SIMAKAResult{RES: bytes.Repeat([]byte{3}, 8), CK: bytes.Repeat([]byte{4}, 16), IK: bytes.Repeat([]byte{5}, 16)}
	auts := bytes.Repeat([]byte{6}, 14)
	const privateReplyText = "private-challenge-details"
	requests := make(chan SIMAKARequest, 10)
	hub, _, start := newSIMTestHub(t, "rack-a")
	start("rack-a", func(_ context.Context, request Request) Reply {
		if request.DeviceID != "slot-1" {
			return Reply{Status: http.StatusNotFound}
		}
		switch request.Operation {
		case SIMIdentityOperation:
			return simTestReply(identity)
		case SIMAKAOperation:
			var received SIMAKARequest
			if json.Unmarshal(request.Body, &received) != nil || received.Validate() != nil {
				return Reply{Status: http.StatusBadRequest}
			}
			requests <- received
			switch received.RAND[0] {
			case 1:
				return simTestReply(authenticated)
			case 2:
				return simTestReply(SIMAKAResult{AUTS: auts})
			case 3:
				return Reply{Status: http.StatusUnprocessableEntity, Body: []byte(`{"code":"authentication_rejected"}`)}
			case 4:
				return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"slot_busy"}`)}
			case 5:
				return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"identity_changed"}`)}
			case 6:
				return Reply{Status: http.StatusUnprocessableEntity, Body: []byte(`{"code":"` + privateReplyText + `"}`)}
			}
		}
		return Reply{Status: http.StatusBadRequest}
	})
	generation := waitSIMTerminal(t, hub, "rack-a", 0)
	key := DeviceKey("rack-a", "slot-1")
	sessionCtx, cancelSession := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelSession()
	readCtx, cancelRead := context.WithTimeout(sessionCtx, time.Second)
	boundIdentity, err := hub.ReadSIMIdentityGeneration(readCtx, key, generation)
	cancelRead()
	if err != nil || boundIdentity != identity {
		t.Fatalf("generation-bound identity read failed: %v", err)
	}
	provider, err := hub.NewSIMAKAProviderGeneration(sessionCtx, key, generation, boundIdentity)
	if err != nil {
		t.Fatal(err)
	}

	autn := bytes.Repeat([]byte{9}, 16)
	validRAND := bytes.Repeat([]byte{1}, 16)
	got, err := provider.CalculateAKA(validRAND, autn)
	if err != nil || !bytes.Equal(got.RES, authenticated.RES) || !bytes.Equal(got.CK, authenticated.CK) || !bytes.Equal(got.IK, authenticated.IK) || len(got.AUTS) != 0 {
		t.Fatalf("USIM AKA response mismatch: %v", err)
	}
	checkRequest := func(t *testing.T, rand []byte, preference string) {
		t.Helper()
		select {
		case request := <-requests:
			if request.ICCID != identity.ICCID || request.IMSI != identity.IMSI {
				t.Fatal("AKA request did not bind the expected identity")
			}
			if !bytes.Equal(request.RAND, rand) || !bytes.Equal(request.AUTN, autn) || request.Preference != preference {
				t.Fatal("AKA request changed the challenge or application preference")
			}
		default:
			t.Fatal("AKA request did not reach the terminal")
		}
	}
	checkRequest(t, validRAND, "usim")

	syncRAND := bytes.Repeat([]byte{2}, 16)
	got, err = provider.CalculateISIMAKA(syncRAND, autn)
	if !errors.Is(err, enginesim.ErrSyncFailure) || !bytes.Equal(got.AUTS, auts) || len(got.RES)+len(got.CK)+len(got.IK) != 0 {
		t.Fatalf("ISIM AKA did not return the AUTS resynchronization result: %v", err)
	}
	checkRequest(t, syncRAND, "isim_strict")

	for _, test := range []struct {
		name   string
		marker byte
		status int
		code   string
		want   error
	}{
		{"card rejection", 3, http.StatusUnprocessableEntity, "authentication_rejected", enginesim.ErrAuthFailure},
		{"busy slot", 4, http.StatusConflict, "slot_busy", enginesim.ErrAPDUBusy},
		{"changed identity", 5, http.StatusConflict, "identity_changed", nil},
		{"unrecognized rejection", 6, http.StatusUnprocessableEntity, "", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			rand := bytes.Repeat([]byte{test.marker}, 16)
			result, err := provider.CalculateAKAWithPreference(rand, autn, "auto")
			var status *SIMOperationError
			if !errors.As(err, &status) || status.Status != test.status || status.Code != test.code || strings.Contains(err.Error(), privateReplyText) {
				t.Fatalf("unexpected sanitized AKA error: %v", err)
			}
			if test.want != nil && !errors.Is(err, test.want) {
				t.Fatalf("AKA error %v does not match %v", err, test.want)
			}
			if test.want == nil && (errors.Is(err, enginesim.ErrAPDUBusy) || errors.Is(err, enginesim.ErrAuthFailure)) {
				t.Fatalf("AKA error mapped to an incorrect engine category: %v", err)
			}
			if len(result.RES)+len(result.CK)+len(result.IK)+len(result.AUTS) != 0 {
				t.Fatal("failed AKA returned authentication material")
			}
			checkRequest(t, rand, "auto")
		})
	}

	cancelSession()
	if _, err := provider.CalculateAKA(validRAND, autn); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled session AKA = %v", err)
	}
	select {
	case <-requests:
		t.Fatal("canceled session reached the terminal")
	default:
	}
}

func TestSIMAKAProviderRejectsReplacedTerminalGeneration(t *testing.T) {
	identity := SIMIdentity{ICCID: "8901000000000000001", IMSI: "310260000000001"}
	hub, _, start := newSIMTestHub(t, "rack-a")
	requests := make(chan struct{}, 1)
	start("rack-a", func(_ context.Context, request Request) Reply {
		if request.Operation == SIMAKAOperation {
			requests <- struct{}{}
			return simTestReply(SIMAKAResult{RES: make([]byte, 8), CK: make([]byte, 16), IK: make([]byte, 16)})
		}
		return simTestReply(identity)
	})
	previous := waitSIMTerminal(t, hub, "rack-a", 0)
	key := DeviceKey("rack-a", "slot-1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	provider, err := hub.NewSIMAKAProvider(ctx, key, identity)
	if err != nil {
		t.Fatal(err)
	}
	hub.Disconnect("rack-a", previous)
	current := waitSIMTerminal(t, hub, "rack-a", previous)
	if _, err := provider.CalculateAKA(make([]byte, 16), make([]byte, 16)); !errors.Is(err, ErrOffline) {
		t.Fatalf("retired generation AKA = %v", err)
	}
	if _, err := hub.ReadSIMIdentityGeneration(ctx, key, previous); !errors.Is(err, ErrOffline) {
		t.Fatalf("retired generation read = %v", err)
	}
	if _, err := hub.NewSIMAKAProviderGeneration(ctx, key, previous, identity); !errors.Is(err, ErrOffline) {
		t.Fatalf("retired generation provider = %v", err)
	}
	if got, err := hub.ReadSIMIdentityGeneration(ctx, key, current); err != nil || got != identity {
		t.Fatalf("new generation read failed: %v", err)
	}
	select {
	case <-requests:
		t.Fatal("retired generation relayed a challenge to its replacement")
	default:
	}
}
