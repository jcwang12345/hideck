package phone

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/pion/rtp"
	"github.com/pion/webrtc/v4"
	"github.com/yibaiba/hideck/pkg/g711"
)

func TestSharedIncomingJoinsWithMixMinusAndReleasesOnlyGuest(t *testing.T) {
	ctx := t.Context()
	gateway := newFakeVoiceGateway()
	service, err := NewService(ServiceOptions{
		Gateway: gateway, WebRTCUDPAddress: ":0", ResolveICCID: func(string) string { return "test-sim" },
		SharedIncoming: func(context.Context, string, string) bool { return true },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = service.Close(context.Background()) }()
	permission := func(iccid, callee string) bool { return iccid == "test-sim" && callee == "tel:+12025550110" }
	host := AccessScope{UserID: "first", AllowIncoming: permission}
	guest := AccessScope{UserID: "second", AllowIncoming: permission}
	denied := AccessScope{UserID: "denied", AllowIncoming: func(string, string) bool { return false }}
	makePeer := func(user string) (ControlRequest, *webrtc.TrackLocalStaticRTP, <-chan *webrtc.TrackRemote) {
		t.Helper()
		browser, track, remote := newPCMUBrowserPeer(t)
		t.Cleanup(func() { _ = browser.Close() })
		answer, err := service.CreateMedia(ctx, user, completeLocalOffer(t, browser), "")
		if err != nil {
			t.Fatal(err)
		}
		if err := browser.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
			t.Fatal(err)
		}
		waitPeerConnected(t, browser)
		return ControlRequest{CallID: "shared", MediaID: answer.MediaID, Lease: answer.Lease}, track, remote
	}
	ims, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer ims.Close()
	gateway.emitIncoming(voicehost.IncomingCall{
		CallID: "shared", DeviceID: "dev-1", Caller: "+12025550111", Callee: "tel:+12025550110",
		OfferSDP: g711EndpointSDP(ims.LocalAddr().(*net.UDPAddr).Port, "PCMU", 0),
	})
	hostRequest, hostTrack, hostRemote := makePeer(host.UserID)
	guestRequest, guestTrack, guestRemote := makePeer(guest.UserID)
	if _, err := service.JoinScoped(ctx, guest, guestRequest); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("join before answer: %v", err)
	}
	if _, err := service.AnswerScoped(ctx, host, hostRequest); err != nil {
		t.Fatal(err)
	}
	readUDPRTP(t, ims) // Priming packet
	gateway.emitEvent(voicehost.CallEvent{Type: "CallAnswered", CallID: "shared", DeviceID: "dev-1", Time: time.Now()})
	invitations, err := service.ActiveScoped(guest, "")
	if err != nil || len(invitations) != 1 || invitations[0].Status != statusJoinable ||
		invitations[0].MediaID != "" || invitations[0].UserID != "" {
		t.Fatalf("join invitation: %+v, %v", invitations, err)
	}
	blocked, err := service.ActiveScoped(denied, "")
	if err != nil || len(blocked) != 0 {
		t.Fatalf("ungranted invitation: %+v, %v", blocked, err)
	}
	if _, err := service.JoinScoped(ctx, denied, guestRequest); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("ungranted join: %v", err)
	}
	joined, err := service.JoinScoped(ctx, guest, guestRequest)
	if err != nil || !joined.SharedGuest || joined.Status != StatusConnected || joined.UserID != guest.UserID || joined.ReadOnly {
		t.Fatalf("join: %+v, %v", joined, err)
	}
	select {
	case <-gateway.answerCalls:
	default:
		t.Fatal("the SIM leg was not answered")
	}
	select {
	case <-gateway.answerCalls:
		t.Fatal("join answered the SIM leg again")
	default:
	}

	primary := service.media.Get(hostRequest.MediaID)
	endpoint, err := parseRTPEndpoint(primary.PlainSDP())
	if err != nil {
		t.Fatal(err)
	}
	hostAudio, guestAudio, carrierAudio := g711.EncodeSample(700), g711.EncodeSample(1400), g711.EncodeSample(2600)
	sum := func(first, second byte) byte {
		return g711.EncodeSample(g711.DecodeSample(first) + g711.DecodeSample(second))
	}
	packet := func(seq uint16, ssrc uint32, sample byte) *rtp.Packet {
		return &rtp.Packet{Header: rtp.Header{
			Version: 2, SequenceNumber: seq, Timestamp: uint32(seq) * 160, SSRC: ssrc,
		}, Payload: repeatByte(sample, 160)}
	}
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for count := uint16(1); count <= 40; count++ {
			if err := hostTrack.WriteRTP(packet(count, 0x10, hostAudio)); err != nil {
				done <- err
				return
			}
			if err := guestTrack.WriteRTP(packet(count, 0x20, guestAudio)); err != nil {
				done <- err
				return
			}
			raw, _ := packet(count, 0x30, carrierAudio).Marshal()
			if _, err := ims.WriteToUDP(raw, endpoint.Address); err != nil {
				done <- err
				return
			}
			<-ticker.C
		}
		done <- nil
	}()
	hostDown, guestDown := waitRemoteTrack(t, hostRemote), waitRemoteTrack(t, guestRemote)
	for _, check := range []struct {
		name string
		want byte
		read func() *rtp.Packet
	}{
		{"SIM hears both users", sum(hostAudio, guestAudio), func() *rtp.Packet { return readUDPRTP(t, ims) }},
		{"first user hears caller and second user", sum(carrierAudio, guestAudio), func() *rtp.Packet { return readRemoteRTP(t, hostDown) }},
		{"second user hears caller and first user", sum(carrierAudio, hostAudio), func() *rtp.Packet { return readRemoteRTP(t, guestDown) }},
	} {
		found := false
		for i := 0; i < 39 && !found; i++ {
			p := check.read()
			found = len(p.Payload) == 160 && p.Payload[0] == check.want
		}
		if !found {
			t.Fatalf("%s: no mix-minus frame containing both other sources", check.name)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := service.HangupScoped(ctx, guest, "shared", "wrong-lease"); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("invalid guest lease: %v", err)
	}
	if err := service.HangupScoped(ctx, guest, "shared", guestRequest.Lease); err != nil {
		t.Fatal(err)
	}
	remaining, err := service.ActiveScoped(host, hostRequest.Lease)
	if err != nil || len(remaining) != 1 || remaining[0].Status != StatusConnected || remaining[0].SharedJoined {
		t.Fatalf("primary after guest leaves: %+v, %v", remaining, err)
	}
	select {
	case <-gateway.hangupCalls:
		t.Fatal("guest leave ended the SIM leg")
	default:
	}
	if err := service.HangupScoped(ctx, host, "shared", hostRequest.Lease); err != nil {
		t.Fatal(err)
	}
}
