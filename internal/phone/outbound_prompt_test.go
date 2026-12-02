package phone

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/pion/rtp"
)

func TestOutboundPromptWaitsForAnswerAndReportsPlayback(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		name := "played"
		if interrupted {
			name = "remote hangup"
		}
		t.Run(name, func(t *testing.T) {
			gateway := newFakeVoiceGateway()
			service := newPhoneTestService(t, gateway, newMemoryCallStore(), time.Second)
			relay, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer relay.Close()
			snapshot := gateway.beginSnapshot
			snapshot.ClientSDP = g711EndpointSDP(relay.LocalAddr().(*net.UDPAddr).Port, "PCMU", 0)
			gateway.beginSnapshot = snapshot
			gateway.activeSnapshots["dev-1"] = snapshot
			ready := make(chan struct{})
			type completion struct {
				PromptResult
				error
			}
			done := make(chan completion, 1)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			pcm := make([]int16, 20*browserSamplesPerFrame)
			for i := range pcm {
				pcm[i] = 4096
			}
			go func() {
				result, err := service.PlayOutboundPrompt(ctx, StartCallRequest{Owner: "admin", DeviceID: "dev-1", Callee: "+12025550123"}, pcm, browserClockRate, func(string) error {
					close(ready)
					return nil
				})
				done <- completion{result, err}
			}()
			select {
			case <-ready:
			case <-ctx.Done():
				t.Fatal("no registered outbound call")
			}
			_ = relay.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			packet := make([]byte, 2048)
			for {
				n, _, err := relay.ReadFromUDP(packet)
				if err != nil {
					break
				}
				var frame rtp.Packet
				if err := frame.Unmarshal(packet[:n]); err != nil {
					t.Fatal(err)
				}
				for _, sample := range frame.Payload {
					if sample != 0xFF {
						t.Fatal("prompt RTP arrived before answer")
					}
				}
			}
			gateway.emitEvent(voicehost.CallEvent{Type: "CallAnswered", DeviceID: "dev-1", CallID: snapshot.CallID})
			_ = relay.SetReadDeadline(time.Now().Add(time.Second))
			var promptSequence uint16
			for promptSequence == 0 {
				n, _, err := relay.ReadFromUDP(packet)
				if err != nil {
					t.Fatalf("no prompt RTP after answer: %v", err)
				}
				var frame rtp.Packet
				if err := frame.Unmarshal(packet[:n]); err != nil {
					t.Fatal(err)
				}
				if len(frame.Payload) != 0 && frame.Payload[0] != 0xFF {
					promptSequence = frame.SequenceNumber
				}
			}
			if interrupted {
				gateway.emitEvent(voicehost.CallEvent{Type: "CallEnded", DeviceID: "dev-1", CallID: snapshot.CallID, Reason: "remote_bye", OutcomeKind: "completed"})
			}
			select {
			case result := <-done:
				if result.error != nil || !result.Answered || result.Played == interrupted {
					t.Fatalf("unexpected result: %+v", result)
				}
			case <-ctx.Done():
				t.Fatal("no outbound prompt result")
			}
		})
	}
}
