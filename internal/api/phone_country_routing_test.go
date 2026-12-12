package api

import (
	"reflect"
	"testing"

	"github.com/yibaiba/hideck/internal/billing"
)

func TestCountryDialDestination(t *testing.T) {
	for _, test := range []struct{ input, choice, destination, region, code string }{
		{"+12025550165", "", "+12025550165", "US", ""},
		{"+14165550123", "", "+14165550123", "CA", ""},
		{"0060123456789", "", "+60123456789", "MY", ""},
		{"0123456789", "MY", "+60123456789", "MY", ""},
		{"0123456789", "", "", "", "destination_region_required"},
		{"+18005550123", "", "", "", "destination_region_required"},
		{"+18005550123", "US", "+18005550123", "US", ""},
		{"+14165550123", "US", "", "", "invalid_destination"},
	} {
		t.Run(test.input+test.choice, func(t *testing.T) {
			destination, region, err := resolveDialCountry(test.input, test.choice)
			var code string
			if err != nil {
				code = dispatchErrorCode(err)
			}
			if destination != test.destination || region != test.region || code != test.code {
				t.Fatalf("destination = %q, region = %q, err = %v (%q)", destination, region, err, code)
			}
		})
	}
}

func TestNANPDialDestination(t *testing.T) {
	for _, test := range []struct{ input, destination, code string }{
		{"+12025550123", "+12025550123", ""},
		{"+14165550123", "+14165550123", ""},
		{"+17875550123", "+17875550123", ""},
		{"+18765550123", "+18765550123", ""},
		{"+18005550123", "+18005550123", ""},
		{"0012425550123", "+12425550123", ""},
		{"2425550123", "+12425550123", ""},
		{"+442079460123", "", "destination_not_allowed"},
		{"00447911123456", "", "destination_not_allowed"},
		{"5550123", "", "invalid_destination"},
		{"+1242555012", "", "invalid_destination"},
	} {
		t.Run(test.input, func(t *testing.T) {
			destination, err := resolveNANPDestination(test.input)
			var code string
			if err != nil {
				code = dispatchErrorCode(err)
			}
			if destination != test.destination || code != test.code {
				t.Fatalf("destination = %q, err = %v (%q)", destination, err, code)
			}
		})
	}
	lines := []billing.Line{
		{NumberID: "us", Number: "+12025550123"},
		{NumberID: "pr", Number: "+17875550123"},
		{NumberID: "gb", Number: "+442079460123"},
	}
	if ids := nanpNumberIDs(lines); !reflect.DeepEqual(ids, []string{"us", "pr"}) {
		t.Fatalf("eligible +1 lines = %v", ids)
	}
}

func TestCountryRoutingUsesOnlyBoundNumbersAcrossPools(t *testing.T) {
	lines := []billing.Line{
		{PoolID: "first-us-pool", NumberID: "us-1", Number: "+12025550101"},
		{PoolID: "second-us-pool", NumberID: "us-2", Number: "+12135550102"},
		{PoolID: "malaysia", NumberID: "my-1", Number: "+60123456789"},
	}
	if ids, err := authorizedCountryNumbers(lines, "US", "", false); err != nil || !reflect.DeepEqual(ids, []string{"us-1", "us-2"}) {
		t.Fatalf("US candidates = %v, %v", ids, err)
	}
	if ids, err := authorizedCountryNumbers(lines, "MY", "", true); err != nil || !reflect.DeepEqual(ids, []string{"my-1"}) {
		t.Fatalf("MY candidates = %v, %v", ids, err)
	}
	if _, err := authorizedCountryNumbers(lines, "MY", "us-1", true); dispatchErrorCode(err) != "caller_country_mismatch" {
		t.Fatalf("manual caller from wrong region = %v", err)
	}
	if _, err := authorizedCountryNumbers(lines, "CA", "", false); dispatchErrorCode(err) != "destination_country_unbound" {
		t.Fatalf("unbound shared-calling-code region = %v", err)
	}
	if ids, err := authorizedCountryNumbers(lines, "CA", "us-1", true); err != nil || !reflect.DeepEqual(ids, []string{"us-1", "us-2"}) {
		t.Fatalf("authorized Canadian fallback = %v, %v", ids, err)
	}
	if _, err := authorizedCountryNumbers(lines, "JM", "", true); dispatchErrorCode(err) != "destination_country_unbound" {
		t.Fatalf("Canada fallback opened a different +1 region: %v", err)
	}
	lines = append(lines, billing.Line{PoolID: "canada", NumberID: "ca-1", Number: "+14165550123"})
	if ids, err := authorizedCountryNumbers(lines, "CA", "", true); err != nil || !reflect.DeepEqual(ids, []string{"ca-1"}) {
		t.Fatalf("bound Canadian lines should take precedence: %v, %v", ids, err)
	}
}
