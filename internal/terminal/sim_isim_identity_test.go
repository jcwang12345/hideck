package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/identity"
)

func TestSIMISIMIdentityPrepareStrictCarrier(t *testing.T) {
	pinned := SIMIdentity{ICCID: "8901000000000000001F", IMSI: "310280000000001"}
	value := SIMISIMIdentity{
		IMPI: "subscriber@private.example.test", Domain: "ims.example.test",
		IMPU: []string{"sip:subscriber@ims.example.test", "tel:+12025550111"},
	}
	for _, suffix := range []string{"one", "two", "three", "four"} {
		value.IMPU = append(value.IMPU, "sip:"+strings.Repeat("u", 130)+suffix+"@ims.example.test")
	}
	requests := make(chan Request, 3)
	hub, _, start := newSIMTestHub(t, "rack-a")
	start("rack-a", func(_ context.Context, req Request) Reply {
		requests <- req
		var selected SIMIdentity
		if req.Operation != SIMISIMIdentityOperation || req.DeviceID != "slot-1" || json.Unmarshal(req.Body, &selected) != nil || selected != pinned {
			return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"identity_changed"}`)}
		}
		return simTestReply(value)
	})
	generation := waitSIMTerminal(t, hub, "rack-a", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	key := DeviceKey("rack-a", "slot-1")
	provider, err := hub.NewSIMAKAProviderGeneration(ctx, key, generation, pinned)
	if err != nil {
		t.Fatal(err)
	}
	got, err := provider.GetISIMIdentity()
	if err != nil || got.IMPI != value.IMPI || got.Domain != value.Domain || got.IMSI != pinned.IMSI || !slices.Equal(got.IMPU, value.IMPU) {
		t.Fatalf("provider did not return the bound ISIM identity: %v", err)
	}
	select {
	case request := <-requests:
		if request.TimeoutMS <= 0 || request.TimeoutMS > 10000 {
			t.Fatalf("ISIM wire deadline = %d ms", request.TimeoutMS)
		}
	case <-ctx.Done():
		t.Fatal("ISIM operation did not reach the terminal")
	}

	prepared, err := identity.PrepareStart(identity.PrepareStartInput{
		DeviceID: key, IdentityProvider: provider,
		Profile: identity.Profile{ICCID: pinned.ICCID, IMSI: pinned.IMSI, MCC: "310", MNC: "280", IMEI: "350000000000001"},
	})
	if err != nil || !prepared.IMSIdentity.Applied || prepared.IMSIdentity.IMPI != value.IMPI || prepared.IMSIdentity.IMPU != value.IMPU[0] || prepared.IMSIdentity.Domain != value.Domain || prepared.AuthPlan.IMSApp != "isim_strict" {
		t.Fatalf("strict ISIM startup did not consume the remote identity: %v", err)
	}
	select {
	case <-requests:
	case <-ctx.Done():
		t.Fatal("strict startup did not read the ISIM identity")
	}

	hub.Disconnect("rack-a", generation)
	waitSIMTerminal(t, hub, "rack-a", generation)
	if _, err := provider.GetISIMIdentity(); !errors.Is(err, ErrOffline) {
		t.Fatalf("retired ISIM provider error = %v", err)
	}
	cancel()
	if _, err := provider.GetISIMIdentity(); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ISIM provider error = %v", err)
	}
	select {
	case <-requests:
		t.Fatal("retired or canceled provider reached the terminal")
	default:
	}
}

func TestSIMISIMIdentitySanitizesErrors(t *testing.T) {
	pinned := SIMIdentity{ICCID: "8901000000000000001", IMSI: "310280000000001"}
	const privateValue = "private-isim-identity"
	hub, _, start := newSIMTestHub(t, "rack-a")
	start("rack-a", func(_ context.Context, req Request) Reply {
		switch req.DeviceID {
		case "absent":
			return Reply{Status: http.StatusUnprocessableEntity, Body: []byte(`{"code":"isim_unavailable"}`)}
		case "not-allowed":
			return Reply{Status: http.StatusForbidden, Body: []byte(`{"code":"isim_unavailable"}`)}
		case "extra-field":
			return Reply{Status: http.StatusUnprocessableEntity, Body: []byte(`{"code":"isim_unavailable","message":"` + privateValue + `"}`)}
		case "changed":
			return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"identity_changed"}`)}
		case "malformed":
			return simTestReply(SIMISIMIdentity{IMPI: privateValue + "\r\n", Domain: "ims.example.test"})
		case "oversized":
			return simTestReply(SIMISIMIdentity{IMPI: privateValue + strings.Repeat("x", maxSIMISIMIdentityReplySize)})
		}
		return Reply{Status: http.StatusNotFound}
	})
	generation := waitSIMTerminal(t, hub, "rack-a", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, test := range []struct {
		slot   string
		status int
		code   string
		want   error
	}{
		{"absent", http.StatusUnprocessableEntity, "isim_unavailable", identity.ErrISIMUnavailable},
		{"not-allowed", http.StatusForbidden, "", nil},
		{"extra-field", http.StatusUnprocessableEntity, "", nil},
		{"changed", http.StatusConflict, "identity_changed", nil},
		{"malformed", 0, "", ErrInvalidSIMISIMIdentity},
		{"oversized", 0, "", ErrInvalidSIMReply},
	} {
		t.Run(test.slot, func(t *testing.T) {
			key := DeviceKey("rack-a", test.slot)
			provider, err := hub.NewSIMAKAProviderGeneration(ctx, key, generation, pinned)
			if err != nil {
				t.Fatal(err)
			}
			got, err := provider.GetISIMIdentity()
			if err == nil || strings.Contains(err.Error(), privateValue) || !reflect.DeepEqual(got, identity.Identity{}) {
				t.Fatal("failed ISIM operation exposed its reply data")
			}
			if test.want != nil && !errors.Is(err, test.want) || test.want != identity.ErrISIMUnavailable && errors.Is(err, identity.ErrISIMUnavailable) {
				t.Fatalf("unexpected ISIM error category: %v", err)
			}
			if test.status != 0 {
				var status *SIMOperationError
				if !errors.As(err, &status) || status.Status != test.status || status.Code != test.code {
					t.Fatalf("wrong ISIM wire status: %v", err)
				}
			}
		})
	}
	if _, err := hub.ReadSIMISIMIdentityGeneration(ctx, DeviceKey("rack-a", "absent"), 0, pinned); !errors.Is(err, ErrOffline) {
		t.Fatalf("unbound ISIM identity read = %v", err)
	}
	if _, err := hub.ReadSIMISIMIdentityGeneration(ctx, DeviceKey("rack-a", "absent"), generation, SIMIdentity{}); !errors.Is(err, ErrInvalidSIMIdentity) {
		t.Fatalf("invalid pinned identity read = %v", err)
	}
}

func TestSIMISIMIdentityValidation(t *testing.T) {
	valid := SIMISIMIdentity{IMPI: "user@ims.example.test", IMPU: []string{"sip:user@ims.example.test"}, Domain: "ims.example.test"}
	for _, test := range []struct {
		name   string
		change func(*SIMISIMIdentity)
	}{
		{"empty IMPI", func(value *SIMISIMIdentity) { value.IMPI = "" }},
		{"oversized IMPI", func(value *SIMISIMIdentity) { value.IMPI = strings.Repeat("a", 256) }},
		{"embedded control", func(value *SIMISIMIdentity) { value.IMPI = "user\r\n@ims.example.test" }},
		{"no IMPU", func(value *SIMISIMIdentity) { value.IMPU = nil }},
		{"too many IMPU records", func(value *SIMISIMIdentity) { value.IMPU = slices.Repeat(value.IMPU, 17) }},
		{"unexpected IMPU scheme", func(value *SIMISIMIdentity) { value.IMPU = []string{"https://ims.example.test"} }},
		{"empty public identity", func(value *SIMISIMIdentity) { value.IMPU = []string{"sip:"} }},
		{"invalid DNS label", func(value *SIMISIMIdentity) { value.Domain = "ims..example.test" }},
		{"oversized DNS label", func(value *SIMISIMIdentity) { value.Domain = strings.Repeat("d", 64) + ".test" }},
		{"no domain fallback", func(value *SIMISIMIdentity) {
			value.IMPI, value.IMPU, value.Domain = "user", []string{"tel:+12025550111"}, ""
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := valid
			test.change(&value)
			if err := value.Validate(); !errors.Is(err, ErrInvalidSIMISIMIdentity) {
				t.Fatalf("invalid ISIM identity returned %v", err)
			}
		})
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("complete ISIM identity returned %v", err)
	}
	valid.Domain = ""
	if err := valid.Validate(); err != nil {
		t.Fatalf("ISIM identity with a URI realm returned %v", err)
	}
}
