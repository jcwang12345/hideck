package voice

import (
	"testing"

	"github.com/emiago/sipgo/sip"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imsdialog"
)

func TestInboundResponseContactUsesRegisteredDialogTarget(t *testing.T) {
	registered := &sip.ContactHeader{Address: sip.Uri{
		Scheme: "sip", User: "registered", Host: "2001:db8::1", Port: 5064,
		UriParams: sip.NewParams(),
	}, Params: sip.NewParams()}
	registered.Address.UriParams.Add("transport", "tcp")
	registered.Params.Add("+sip.instance", "instance-id")
	registration := imsdialog.Context{
		CachedContactHdr: registered,
		CachedPANIHdr:    sip.NewHeader("P-Access-Network-Info", "IEEE-802.11"),
	}
	for _, status := range []int{180, 200} {
		response := sip.NewResponse(status, "")
		response.AppendHeader(&sip.ContactHeader{Address: sip.Uri{
			Scheme: "sip", User: "legacy", Host: "2001:db8::1", Port: 5062,
		}})
		setInboundResponseRegistrationHeaders(response, registration, nil, "")
		contact := response.Contact()
		if count := len(response.GetHeaders("Contact")); count != 1 {
			t.Fatalf("%d response has %d Contact headers", status, count)
		}
		if contact == nil || contact.Address.User != "registered" || contact.Address.Port != 5064 {
			t.Fatalf("%d response did not use the registered Contact: %v", status, contact)
		}
		if transport, _ := contact.Address.UriParams.Get("transport"); transport != "tcp" || !contact.Params.Has("audio") {
			t.Fatalf("%d response lost the transport or audio feature: %v", status, contact)
		}
		if contact.Params.Has("+sip.instance") {
			t.Fatalf("%d response retained a REGISTER parameter: %v", status, contact)
		}
		if header := response.GetHeader("P-Access-Network-Info"); header == nil || header.Value() != "IEEE-802.11" {
			t.Fatalf("%d response missing the registered access network", status)
		}
	}
	if registered.Params.Has("audio") || !registered.Params.Has("+sip.instance") {
		t.Fatal("response features mutated the cached contact")
	}
}

func TestInboundResponsePrefersVerifiedListeningSocketOverGRUU(t *testing.T) {
	registration := imsdialog.Context{
		CachedContactHdr: &sip.ContactHeader{Address: sip.Uri{Scheme: "sip", User: "public", Host: "ims.example"}},
		ContactID:        "registered",
		LocalPortC:       5062,
		LocalPortS:       5064,
		Transport:        "TCP",
	}
	for _, tc := range []struct {
		host     string
		port     int
		wantHost string
		wantPort int
	}{
		{"2001:db8::1", 5064, "2001:db8::1", 5064},
		{"2001:db8::1", 5062, "ims.example", 0},
		{"2001:db8::2", 5064, "ims.example", 0},
	} {
		invite := sip.NewRequest(sip.INVITE, sip.Uri{Scheme: "sip", Host: tc.host, Port: tc.port})
		response := sip.NewResponse(200, "OK")
		setInboundResponseRegistrationHeaders(response, registration, invite, "2001:db8::1")
		contact := response.Contact().Address
		if contact.Host != tc.wantHost || contact.Port != tc.wantPort {
			t.Errorf("for %s:%d: Contact is %s", tc.host, tc.port, contact.String())
		}
		if tc.wantPort != 0 {
			if transport, _ := contact.UriParams.Get("transport"); transport != "tcp" || contact.User != "registered" {
				t.Errorf("Contact failed to retain the registered identity and transport: %s", contact.String())
			}
		}
	}
}
