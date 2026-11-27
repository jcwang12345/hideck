package resourcecatalog

import (
	"errors"
	"testing"
)

func TestOutboundDestinationCallingCodes(t *testing.T) {
	number := PhoneNumber{E164: "+12025550100", AllowedCallingCodes: []string{"+1", "+852"}}
	for _, tt := range []struct {
		name, callee, region, want string
		wantErr                    error
	}{
		{name: "international", callee: "+12025550199", want: "+12025550199"},
		{name: "shared country code", callee: "+14165550199", want: "+14165550199"},
		{name: "local form", callee: "2025550199", want: "+12025550199"},
		{name: "international prefix", callee: "0085223456789", want: "+85223456789"},
		{name: "different country", callee: "+442079460100", wantErr: ErrDestinationNotAllowed},
		{name: "SIM region takes precedence", callee: "02079460100", region: "GB", wantErr: ErrDestinationNotAllowed},
		{name: "different country from Hong Kong", callee: "+861012345678", wantErr: ErrDestinationNotAllowed},
		{name: "missing local area code", callee: "5550199", wantErr: ErrDestinationUnknown},
		{name: "invalid international number", callee: "+1", wantErr: ErrDestinationUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := number.OutboundDestination(tt.callee, tt.region)
			if got != tt.want || !errors.Is(err, tt.wantErr) {
				t.Fatalf("destination = %q, %v, want %q, %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
	number.AllowedCallingCodes = nil
	if got, err := number.OutboundDestination("*123#", ""); got != "*123#" || err != nil {
		t.Fatalf("unrestricted destination = %q, %v", got, err)
	}
}
