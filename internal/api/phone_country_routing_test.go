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

func TestCountryRoutingUsesOnlyBoundNumbersAcrossPools(t *testing.T) {
	lines := []billing.Line{
		{PoolID: "first-us-pool", NumberID: "us-1", Number: "+12025550101"},
		{PoolID: "second-us-pool", NumberID: "us-2", Number: "+12135550102"},
		{PoolID: "malaysia", NumberID: "my-1", Number: "+60123456789"},
	}
	if ids, err := authorizedCountryNumbers(lines, "US", ""); err != nil || !reflect.DeepEqual(ids, []string{"us-1", "us-2"}) {
		t.Fatalf("US candidates = %v, %v", ids, err)
	}
	if ids, err := authorizedCountryNumbers(lines, "MY", ""); err != nil || !reflect.DeepEqual(ids, []string{"my-1"}) {
		t.Fatalf("MY candidates = %v, %v", ids, err)
	}
	if _, err := authorizedCountryNumbers(lines, "MY", "us-1"); dispatchErrorCode(err) != "caller_country_mismatch" {
		t.Fatalf("manual caller from wrong region = %v", err)
	}
	if _, err := authorizedCountryNumbers(lines, "CA", ""); dispatchErrorCode(err) != "destination_country_unbound" {
		t.Fatalf("unbound shared-calling-code region = %v", err)
	}
}
