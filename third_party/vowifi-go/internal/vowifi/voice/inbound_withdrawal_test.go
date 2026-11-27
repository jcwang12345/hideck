package voice

import (
	"reflect"
	"testing"
)

func TestInboundWithdrawalCauses(t *testing.T) {
	for _, test := range []struct {
		input string
		want  []string
	}{
		{`SIP;cause=200;text="Call completed elsewhere", Q.850;cause=16`, []string{"SIP/200", "Q.850/16"}},
		{`SIP;cause=408,Q.850;cause=19`, []string{"SIP/408", "Q.850/19"}},
		{`SIP;cause=777, Q.850;cause=987; text="private"`, nil},
		{`X-Unknown;cause=200`, nil},
	} {
		if got := inboundWithdrawalCauses(test.input); !reflect.DeepEqual(got, test.want) {
			t.Errorf("causes from %q: got %v, want %v", test.input, got, test.want)
		}
	}
}

func TestRemoteByeFailure(t *testing.T) {
	code, reason := remoteByeFailure(`SIP;cause=503;text="PT: SIP SDP Protocol Error."`)
	if code != 503 || reason != "SIP SDP Protocol Error" {
		t.Fatalf("remote failure = %d %q", code, reason)
	}
	for _, normal := range []string{"", `Q.850;cause=16;text="Normal call clearing"`, `SIP;cause=200`} {
		if code, _ := remoteByeFailure(normal); code != 0 {
			t.Errorf("normal BYE %q interpreted as failure %d", normal, code)
		}
	}
}
