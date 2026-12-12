package terminal

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSIMOperationsOverAuthenticatedTerminalConnection(t *testing.T) {
	first := SIMIdentity{ICCID: "8901000000000000001", IMSI: "310260000000001"}
	second := SIMIdentity{ICCID: "8901000000000000002F", IMSI: "310260000000002"}
	challenge := SIMAKARequest{ICCID: first.ICCID, IMSI: first.IMSI, RAND: bytes.Repeat([]byte{1}, 16), AUTN: bytes.Repeat([]byte{2}, 16), Preference: "isim_strict"}
	authResult := SIMAKAResult{RES: bytes.Repeat([]byte{3}, 8), CK: bytes.Repeat([]byte{4}, 16), IK: bytes.Repeat([]byte{5}, 16)}
	syncResult := SIMAKAResult{AUTS: bytes.Repeat([]byte{6}, 14)}
	const privateBody = `{"message":"do-not-copy-private-body"}`
	hub, server, start := newSIMTestHub(t, "rack-a", "rack-b")
	start("rack-a", func(_ context.Context, request Request) Reply {
		if request.DeviceID != "slot-1" {
			return Reply{Status: http.StatusNotFound}
		}
		switch request.Operation {
		case SIMIdentityOperation:
			return simTestReply(first)
		case SIMAKAOperation:
			var received SIMAKARequest
			if json.Unmarshal(request.Body, &received) != nil || received.Validate() != nil {
				return Reply{Status: http.StatusBadRequest}
			}
			if received.ICCID != first.ICCID || received.IMSI != first.IMSI {
				return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"identity_changed"}`)}
			}
			if !bytes.Equal(received.RAND, challenge.RAND) || !bytes.Equal(received.AUTN, challenge.AUTN) || received.Preference != challenge.Preference {
				return Reply{Status: http.StatusBadRequest}
			}
			return simTestReply(authResult)
		default:
			return Reply{Status: http.StatusNotImplemented}
		}
	})
	start("rack-b", func(_ context.Context, request Request) Reply {
		switch request.DeviceID {
		case "slot-1":
			if request.Operation == SIMIdentityOperation {
				return simTestReply(second)
			}
			return simTestReply(syncResult)
		case "invalid-result":
			return simTestReply(SIMAKAResult{RES: []byte{7}})
		case "unexpected-field":
			return Reply{Status: http.StatusOK, Body: []byte(`{"iccid":"8901000000000000002","imsi":"310260000000002","extra":"unexpected"}`)}
		case "busy":
			return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"slot_busy"}`)}
		case "auth-rejected":
			return Reply{Status: http.StatusUnprocessableEntity, Body: []byte(`{"code":"authentication_rejected"}`)}
		case "unexpected-error-code":
			return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"do-not-copy-private-body"}`)}
		case "mismatched-error-code":
			return Reply{Status: http.StatusForbidden, Body: []byte(`{"code":"slot_busy"}`)}
		case "unexpected-error-field":
			return Reply{Status: http.StatusConflict, Body: []byte(`{"code":"slot_busy","message":"do-not-copy-private-body"}`)}
		case "error-message-only":
			return Reply{Status: http.StatusConflict, Body: []byte(privateBody)}
		case "malformed-error":
			return Reply{Status: http.StatusConflict, Body: []byte(`{"code":["slot_busy","do-not-copy-private-body"]}`)}
		default:
			return Reply{Status: http.StatusNotFound}
		}
	})
	waitSIMTerminal(t, hub, "rack-a", 0)
	waitSIMTerminal(t, hub, "rack-b", 0)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+ConnectPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Sky-Card-Terminal", "rack-a")
	request.Header.Set("Authorization", "Bearer "+simTestToken("rack-b"))
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("cross-terminal token status = %d", response.StatusCode)
	}

	firstKey, secondKey := DeviceKey("rack-a", "slot-1"), DeviceKey("rack-b", "slot-1")
	for key, want := range map[string]SIMIdentity{firstKey: first, secondKey: second} {
		got, err := hub.ReadSIMIdentity(ctx, key)
		if err != nil || got != want {
			t.Fatalf("identity mismatch for %s: %v", key, err)
		}
	}
	got, err := hub.AuthenticateSIM(ctx, firstKey, challenge)
	if err != nil || !bytes.Equal(got.RES, authResult.RES) || !bytes.Equal(got.CK, authResult.CK) || !bytes.Equal(got.IK, authResult.IK) {
		t.Fatalf("AKA result mismatch: %v", err)
	}
	wrongIdentity := challenge
	wrongIdentity.ICCID = second.ICCID
	_, err = hub.AuthenticateSIM(ctx, firstKey, wrongIdentity)
	var remoteError *SIMOperationError
	if !errors.As(err, &remoteError) || remoteError.Status != http.StatusConflict || remoteError.Code != "identity_changed" {
		t.Fatalf("want identity changed conflict, got %v", err)
	}
	wrongIdentity.IMSI = second.IMSI
	got, err = hub.AuthenticateSIM(ctx, secondKey, wrongIdentity)
	if err != nil || !bytes.Equal(got.AUTS, syncResult.AUTS) || len(got.RES) != 0 || len(got.CK) != 0 || len(got.IK) != 0 {
		t.Fatalf("AKA synchronization result mismatch: %v", err)
	}

	if _, err := hub.AuthenticateSIM(ctx, DeviceKey("rack-b", "invalid-result"), wrongIdentity); !errors.Is(err, ErrInvalidSIMAKAResult) {
		t.Fatalf("invalid result error = %v", err)
	}
	if _, err := hub.ReadSIMIdentity(ctx, DeviceKey("rack-b", "unexpected-field")); !errors.Is(err, ErrInvalidSIMReply) {
		t.Fatalf("unexpected reply field error = %v", err)
	}
	if _, err := hub.ReadSIMIdentity(ctx, "slot-1"); !errors.Is(err, ErrInvalidSIMDeviceKey) {
		t.Fatalf("malformed device key error = %v", err)
	}
	if _, err := hub.ReadSIMIdentity(ctx, DeviceKey("offline-rack", "slot-1")); !errors.Is(err, ErrOffline) {
		t.Fatalf("offline terminal error = %v", err)
	}
	for _, test := range []struct {
		device string
		status int
		code   string
	}{
		{"busy", http.StatusConflict, "slot_busy"},
		{"auth-rejected", http.StatusUnprocessableEntity, "authentication_rejected"},
		{"unexpected-error-code", http.StatusConflict, ""},
		{"mismatched-error-code", http.StatusForbidden, ""},
		{"unexpected-error-field", http.StatusConflict, ""},
		{"error-message-only", http.StatusConflict, ""},
		{"malformed-error", http.StatusConflict, ""},
	} {
		t.Run(test.device, func(t *testing.T) {
			_, err := hub.AuthenticateSIM(ctx, DeviceKey("rack-b", test.device), wrongIdentity)
			var terminalError *SIMOperationError
			if !errors.As(err, &terminalError) || terminalError.Status != test.status || terminalError.Code != test.code || strings.Contains(err.Error(), "do-not-copy-private-body") {
				t.Fatalf("want sanitized %d/%q, got %v", test.status, test.code, err)
			}
		})
	}
}

func TestSIMAuthenticationIsNotReplayedAfterDisconnect(t *testing.T) {
	hub, _, start := newSIMTestHub(t, "rack-a")
	received := make(chan struct{}, 2)
	identity := SIMIdentity{ICCID: "8901000000000000001", IMSI: "310260000000001"}
	start("rack-a", func(ctx context.Context, request Request) Reply {
		if request.Operation == SIMAKAOperation {
			received <- struct{}{}
			<-ctx.Done()
			return Reply{Status: http.StatusRequestTimeout}
		}
		return simTestReply(identity)
	})
	oldGeneration := waitSIMTerminal(t, hub, "rack-a", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	deviceKey := DeviceKey("rack-a", "slot-1")
	errorsChan := make(chan error, 1)
	go func() {
		_, err := hub.AuthenticateSIM(ctx, deviceKey, SIMAKARequest{ICCID: identity.ICCID, IMSI: identity.IMSI, RAND: make([]byte, 16), AUTN: make([]byte, 16)})
		errorsChan <- err
	}()
	select {
	case <-received:
	case <-ctx.Done():
		t.Fatal("terminal did not receive the request")
	}
	hub.Disconnect("rack-a", oldGeneration)
	select {
	case err := <-errorsChan:
		if !errors.Is(err, ErrResultUnknown) {
			t.Fatalf("disconnected operation error = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("pending operation did not report disconnect")
	}

	waitSIMTerminal(t, hub, "rack-a", oldGeneration)
	if got, err := hub.ReadSIMIdentity(ctx, deviceKey); err != nil || got != identity {
		t.Fatalf("fresh operation after reconnect failed: %v", err)
	}
	select {
	case <-received:
		t.Fatal("AKA request replayed after reconnect")
	default:
	}
}

func TestSIMAuthenticationIsNotReplayedAfterControlResume(t *testing.T) {
	hub, _, start := newSIMTestHub(t, "rack-a")
	identity := SIMIdentity{ICCID: "8901000000000000001", IMSI: "310260000000001"}
	received := make(chan struct{}, 2)
	start("rack-a", func(ctx context.Context, request Request) Reply {
		if request.Operation == SIMAKAOperation {
			received <- struct{}{}
			<-ctx.Done()
			return Reply{Status: http.StatusRequestTimeout}
		}
		return simTestReply(identity)
	})
	generation := waitSIMTerminal(t, hub, "rack-a", 0)
	hub.mu.RLock()
	previousLink := hub.terminals["rack-a"].peer.session.control.Load()
	hub.mu.RUnlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	deviceKey := DeviceKey("rack-a", "slot-1")
	errorsChan := make(chan error, 1)
	go func() {
		_, err := hub.AuthenticateSIM(ctx, deviceKey, SIMAKARequest{ICCID: identity.ICCID, IMSI: identity.IMSI, RAND: make([]byte, 16), AUTN: make([]byte, 16)})
		errorsChan <- err
	}()
	select {
	case <-received:
	case <-ctx.Done():
		t.Fatal("terminal did not receive the request")
	}
	previousLink.close("test_control_interrupted", nil)
	select {
	case err := <-errorsChan:
		if !errors.Is(err, ErrResultUnknown) {
			t.Fatalf("interrupted operation error = %v", err)
		}
	case <-ctx.Done():
		t.Fatal("pending operation did not report link loss")
	}

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		hub.mu.RLock()
		peer := hub.terminals["rack-a"].peer
		resumed := false
		if peer != nil && peer.generation == generation {
			link := peer.session.control.Load()
			resumed = link != nil && link != previousLink
		}
		hub.mu.RUnlock()
		if resumed {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("terminal did not resume its original control generation")
		case <-ticker.C:
		}
	}
	if got, err := hub.ReadSIMIdentity(ctx, deviceKey); err != nil || got != identity {
		t.Fatalf("fresh operation after control resume: %v", err)
	}
	select {
	case <-received:
		t.Fatal("AKA request replayed when control resumed")
	default:
	}
}

func TestSIMAuthenticationDeadlineLeavesConnectionUsable(t *testing.T) {
	hub, _, start := newSIMTestHub(t, "rack-a")
	identity := SIMIdentity{ICCID: "8901000000000000001", IMSI: "310260000000001"}
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	start("rack-a", func(_ context.Context, request Request) Reply {
		if request.Operation == SIMAKAOperation {
			close(entered)
			<-release
			return simTestReply(SIMAKAResult{RES: make([]byte, 8), CK: make([]byte, 16), IK: make([]byte, 16)})
		}
		return simTestReply(identity)
	})
	waitSIMTerminal(t, hub, "rack-a", 0)

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	deviceKey := DeviceKey("rack-a", "slot-1")
	request := SIMAKARequest{ICCID: identity.ICCID, IMSI: identity.IMSI, RAND: make([]byte, 16), AUTN: make([]byte, 16)}
	if _, err := hub.AuthenticateSIM(ctx, deviceKey, request); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired AKA operation error = %v", err)
	}
	select {
	case <-entered:
	default:
		t.Fatal("deadline elapsed before the terminal received the request")
	}
	readContext, cancelRead := context.WithTimeout(context.Background(), time.Second)
	defer cancelRead()
	if got, err := hub.ReadSIMIdentity(readContext, deviceKey); err != nil || got != identity {
		t.Fatalf("identity read after expired AKA operation: %v", err)
	}
}

func TestDeviceListUsesSeparateSlotsFromHardware(t *testing.T) {
	hub, _, start := newSIMTestHub(t, "rack-a")
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	defer close(release)
	start("rack-a", func(ctx context.Context, request Request) Reply {
		if request.Operation == SIMIdentityOperation {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		return simTestReply(struct{}{})
	})
	waitSIMTerminal(t, hub, "rack-a", 0)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for range cap(entered) {
		go func() {
			_, _ = hub.Call(ctx, "rack-a", Request{Operation: SIMIdentityOperation})
		}()
	}
	for range cap(entered) {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("hardware requests did not fill the terminal slots")
		}
	}
	for _, op := range []string{"GET /devices", DeviceInventoryOperation} {
		reply, err := hub.Call(ctx, "rack-a", Request{Operation: op})
		if err != nil || reply.Status != http.StatusOK {
			t.Fatalf("%s while hardware slots are full: status %d, error %v", op, reply.Status, err)
		}
	}
}

func TestSIMValidationRejectsInvalidInputs(t *testing.T) {
	valid := SIMAKARequest{ICCID: "8901000000000000001F", IMSI: "310260000000001", RAND: make([]byte, 16), AUTN: make([]byte, 16)}
	for name, change := range map[string]func(*SIMAKARequest){
		"identity":   func(req *SIMAKARequest) { req.ICCID = "slot-1" },
		"imsi":       func(req *SIMAKARequest) { req.IMSI = "31026/evil" },
		"rand":       func(req *SIMAKARequest) { req.RAND = make([]byte, 15) },
		"autn":       func(req *SIMAKARequest) { req.AUTN = make([]byte, 17) },
		"preference": func(req *SIMAKARequest) { req.Preference = "invalid" },
	} {
		t.Run(name, func(t *testing.T) {
			req := valid
			change(&req)
			if !errors.Is(req.Validate(), ErrInvalidSIMAKARequest) {
				t.Fatal("invalid input accepted")
			}
		})
	}
	if (SIMAKAResult{AUTS: make([]byte, 14), RES: make([]byte, 8)}).Validate() == nil {
		t.Fatal("mixed AKA success and synchronization reply accepted")
	}
}

func newSIMTestHub(t *testing.T, ids ...string) (*Hub, *httptest.Server, func(string, Handler)) {
	t.Helper()
	credentials := make([]Credential, 0, len(ids))
	for _, id := range ids {
		digest := sha256.Sum256([]byte(simTestToken(id)))
		credentials = append(credentials, Credential{ID: id, TokenSHA256: hex.EncodeToString(digest[:])})
	}
	hub, err := NewHub(credentials)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(hub)
	t.Cleanup(server.Close)
	t.Cleanup(hub.Close)
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	return hub, server, func(id string, handler Handler) {
		t.Helper()
		tokenPath := filepath.Join(t.TempDir(), "token")
		if err := os.WriteFile(tokenPath, []byte(simTestToken(id)), 0600); err != nil {
			t.Fatal(err)
		}
		agent, err := NewAgentWithCA(id, server.URL, tokenPath, caPath)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			agent.Run(ctx, handler, nil)
		}()
		t.Cleanup(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Error("test terminal did not stop")
			}
		})
	}
}

func simTestToken(id string) string { return strings.Repeat("x", 32) + id }

func simTestReply(value any) Reply {
	body, _ := json.Marshal(value)
	return Reply{Status: http.StatusOK, Body: body}
}

func waitSIMTerminal(t *testing.T, hub *Hub, id string, previous uint64) uint64 {
	t.Helper()
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if generation := hub.ConnectionGeneration(id); generation != 0 && generation != previous {
			return generation
		}
		select {
		case <-deadline:
			t.Fatalf("terminal %s did not connect", id)
		case <-ticker.C:
		}
	}
}
