package terminalvoice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/internal/volte"
)

type testVoice struct {
	volte.VoiceBackend
	received     chan string
	incoming     chan func(voicehost.IncomingCall)
	events       chan func(voicehost.CallEvent)
	dialContexts chan [2]context.Context
	mu           sync.Mutex
	snapshot     voicehost.CallSnapshot
	offer        string
}

func (v *testVoice) SubscribeIncomingCalls(fn func(voicehost.IncomingCall)) func() {
	v.incoming <- fn
	return func() {}
}

func (v *testVoice) SubscribeCallEvents(fn func(voicehost.CallEvent)) func() {
	v.events <- fn
	v.events <- fn
	v.events <- fn
	return func() {}
}

func (v *testVoice) BeginCall(ctx context.Context, request voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	v.dialContexts <- [2]context.Context{ctx, request.RuntimeContext}
	v.received <- request.SDP
	v.mu.Lock()
	defer v.mu.Unlock()
	v.snapshot = voicehost.CallSnapshot{CallID: "outbound@ims", DeviceID: request.DeviceID, ClientSDP: v.offer, State: "calling"}
	return v.snapshot, nil
}

func (v *testVoice) ActiveCall(_ string) *voicehost.CallSnapshot {
	v.mu.Lock()
	defer v.mu.Unlock()
	snapshot := v.snapshot
	return &snapshot
}

func (v *testVoice) AnswerIncomingCall(_ context.Context, request voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	v.received <- request.SDP
	return voicehost.AnswerResult{CallID: request.CallID, OfferSDP: v.offer, State: "connected"}, nil
}

func (v *testVoice) HangupCall(_ context.Context, deviceID, callID string) error {
	fn := <-v.events
	fn(voicehost.CallEvent{Type: "CallEnded", DeviceID: deviceID, CallID: callID})
	return nil
}

func udpEndpoint(t *testing.T) *net.UDPConn {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: localhost})
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func loopbackDescription(conn *net.UDPConn) string {
	return fmt.Sprintf("v=0\r\no=- 0 0 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 0\r\na=rtpmap:0 PCMU/8000\r\n", conn.LocalAddr().(*net.UDPAddr).Port)
}

func mediaPort(t *testing.T, description string) int {
	t.Helper()
	for _, line := range strings.Split(description, "\r\n") {
		if strings.HasPrefix(line, "m=audio ") {
			port, err := strconv.Atoi(strings.Fields(line)[1])
			require.NoError(t, err)
			return port
		}
	}
	t.Fatal("missing audio port")
	return 0
}

func packetRoundTrip(t *testing.T, from, to *net.UDPConn, port int, body string) {
	t.Helper()
	_, err := from.WriteToUDP([]byte(body), &net.UDPAddr{IP: localhost, Port: port})
	require.NoError(t, err)
	var packet [64]byte
	require.NoError(t, to.SetReadDeadline(time.Now().Add(2*time.Second)))
	n, _, err := to.ReadFromUDP(packet[:])
	require.NoError(t, err)
	require.Equal(t, body, string(packet[:n]))
}

func awaitValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case data := <-ch:
		return data
	case <-time.After(3 * time.Second):
		t.Fatal("terminal did not publish event")
		var empty T
		return empty
	}
}

func TestNetworkTerminalCallBridge(t *testing.T) {
	const token = "terminal-test-key-unique-at-least-32-characters"
	sum := sha256.Sum256([]byte(token))
	hub, err := terminal.NewHub([]terminal.Credential{{ID: "rack-a", TokenSHA256: hex.EncodeToString(sum[:])}})
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	backend, local := udpEndpoint(t), udpEndpoint(t)
	v := &testVoice{received: make(chan string, 5), incoming: make(chan func(voicehost.IncomingCall), 1),
		events: make(chan func(voicehost.CallEvent), 3), dialContexts: make(chan [2]context.Context, 1), offer: loopbackDescription(backend)}
	center := New(t.Context(), hub, func(_ context.Context, req voicehost.BeginCallRequest) error {
		require.Equal(t, "test-iccid", req.ExpectedICCID)
		return nil
	})
	incoming, events := make(chan voicehost.IncomingCall, 2), make(chan voicehost.CallEvent, 5)
	center.SubscribeIncomingCalls(func(call voicehost.IncomingCall) { incoming <- call })
	center.SubscribeCallEvents(func(event voicehost.CallEvent) { events <- event })
	server := httptest.NewServer(http.HandlerFunc(hub.ServeHTTP))
	t.Cleanup(server.Close)
	keyPath := filepath.Join(t.TempDir(), "key")
	require.NoError(t, os.WriteFile(keyPath, []byte(token), 0600))
	agent, err := terminal.NewAgent("rack-a", server.URL, keyPath)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		agent.RunSession(ctx, func(ctx context.Context, session *terminal.Session) terminal.Handler {
			return Connect(ctx, session, &volte.Mux{IMS: v}, func(_ context.Context, deviceID string, iccid string) (func(), error) {
				if deviceID != "wwan0" || iccid != "test-iccid" {
					return nil, fmt.Errorf("wrong SIM")
				}
				return func() {}, nil
			}, nil)
		}, nil)
	}()
	t.Cleanup(func() { cancel(); <-exited })
	emitIncoming := awaitValue(t, v.incoming)
	require.NotZero(t, hub.ConnectionGeneration("rack-a"))
	deviceID := terminal.DeviceKey("rack-a", "wwan0")
	outbound, err := center.BeginCall(t.Context(), voicehost.BeginCallRequest{DeviceID: deviceID,
		Callee: "+12025550123", SDP: loopbackDescription(local), ExpectedICCID: "test-iccid"})
	require.NoError(t, err)
	dialContexts := awaitValue(t, v.dialContexts)
	require.NotNil(t, dialContexts[1])
	awaitValue(t, dialContexts[0].Done())
	require.NoError(t, dialContexts[1].Err())
	require.Equal(t, qualifiedCallID("rack-a", "outbound@ims"), outbound.CallID)
	require.Equal(t, deviceID, outbound.DeviceID)
	require.Equal(t, outbound.ClientSDP, center.ActiveCall(deviceID).ClientSDP)
	edgeSDP := awaitValue(t, v.received)
	packetRoundTrip(t, local, backend, mediaPort(t, outbound.ClientSDP), "center to terminal")
	packetRoundTrip(t, backend, local, mediaPort(t, edgeSDP), "terminal to center")
	require.NoError(t, center.HangupCall(t.Context(), deviceID, outbound.CallID))
	require.Equal(t, outbound.CallID, awaitValue(t, events).CallID)
	emitIncoming(voicehost.IncomingCall{DeviceID: "wwan0", CallID: "inbound@ims", OfferSDP: v.offer})
	offer := awaitValue(t, incoming)
	require.Equal(t, deviceID, offer.DeviceID)
	answer, err := center.AnswerIncomingCall(t.Context(), voicehost.AnswerRequest{
		DeviceID: deviceID, CallID: offer.CallID, SDP: loopbackDescription(local),
	})
	require.NoError(t, err)
	edgeSDP = awaitValue(t, v.received)
	packetRoundTrip(t, local, backend, mediaPort(t, answer.OfferSDP), "answer to terminal")
	packetRoundTrip(t, backend, local, mediaPort(t, edgeSDP), "answer to center")
	cancel()
	<-exited
	awaitValue(t, dialContexts[1].Done())
	event := awaitValue(t, events)
	require.Equal(t, offer.CallID, event.CallID)
	require.Equal(t, "terminal_offline", event.Reason)
}
