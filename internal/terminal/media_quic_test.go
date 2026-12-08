package terminal

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTerminalMediaQUICAndControlFallback(t *testing.T) {
	const id = "sim-test"
	const token = "test-terminal-token-with-at-least-32-bytes"
	const key = "0123456789abcdef0123456789abcdef"
	digest := sha256.Sum256([]byte(token))
	hub, err := NewHub([]Credential{{ID: id, TokenSHA256: hex.EncodeToString(digest[:])}})
	if err != nil {
		t.Fatal(err)
	}
	fromTerminal := make(chan string, 4)
	fromCenter := make(chan string, 4)
	events := make(chan string, 4)
	hub.SetStreamHandlers(func(_ string, _ uint64, event Event) { events <- event.Kind }, func(terminalID string, _ uint64, mediaKey string, data []byte) {
		fromTerminal <- terminalID + "/" + mediaKey + "/" + string(data)
	}, nil)
	allowResume := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(controlResumeHeader) == "1" {
			select {
			case <-allowResume:
			case <-r.Context().Done():
				return
			}
		}
		hub.ServeHTTP(w, r)
	}))
	defer server.Close()
	defer hub.Close()
	address, err := hub.listenMedia("127.0.0.1:0", "", &tls.Config{
		Certificates: server.TLS.Certificates, MinVersion: tls.VersionTLS13, NextProtos: []string{mediaProtocol}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caFile, tokenFile := filepath.Join(dir, "ca.pem"), filepath.Join(dir, "token")
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(caFile, cert, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tokenFile, []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	agent, err := NewAgentWithCA(id, server.URL, tokenFile, caFile)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	linked := make(chan *Session, 1)
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- agent.runConnection(ctx, func(_ context.Context, s *Session) Handler {
			s.SetPacketHandler(func(mediaKey string, data []byte) { fromCenter <- mediaKey + "/" + string(data) })
			linked <- s
			return func(_ context.Context, _ Request) Reply { return Reply{Status: http.StatusNoContent} }
		})
	}()
	select {
	case <-ctx.Done():
		t.Fatal("control session did not connect")
	case err := <-agentDone:
		t.Fatalf("control session failed: %v", err)
	case session := <-linked:
		waitForMediaState(t, ctx, func() bool { return session.media.Load() != nil })
		generation := hub.ConnectionGeneration(id)
		if err := hub.SendPacket(id, generation, key, []byte("down")); err != nil {
			t.Fatal(err)
		}
		if err := session.SendPacket(key, []byte("up")); err != nil {
			t.Fatal(err)
		}
		assertMedia(t, ctx, fromCenter, key+"/down")
		assertMedia(t, ctx, fromTerminal, id+"/"+key+"/up")
		if err := session.Publish(Event{Kind: "already_delivered"}); err != nil {
			t.Fatal(err)
		}
		assertMedia(t, ctx, events, "already_delivered")
		hub.mu.RLock()
		center := hub.terminals[id].peer.session
		hub.mu.RUnlock()
		originalMedia := center.media.Load()
		originalLink := center.control.Load()
		originalLink.close("test_interruption", nil)
		waitForMediaState(t, ctx, func() bool { return center.control.Load() == nil && session.control.Load() == nil })
		if _, err := hub.Call(ctx, id, Request{Operation: "test-control"}); !errors.Is(err, ErrOffline) {
			t.Fatalf("expected unavailable control during interruption: %v", err)
		}
		if err := session.Publish(Event{Kind: "lifecycle_while_offline"}); err != nil {
			t.Fatal(err)
		}
		if err := hub.SendPacket(id, generation, key, []byte("during-control-outage")); err != nil {
			t.Fatal(err)
		}
		assertMedia(t, ctx, fromCenter, key+"/during-control-outage")
		close(allowResume)
		waitForMediaState(t, ctx, func() bool {
			return hub.ConnectionGeneration(id) == generation && center.control.Load() != originalLink
		})
		if center.media.Load() != originalMedia {
			t.Fatal("control recovery replaced the media lane")
		}
		assertMedia(t, ctx, events, "lifecycle_while_offline")

		untrustedConfig := agent.tls.Clone()
		untrustedConfig.ServerName = "127.0.0.1"
		untrustedConfig.NextProtos = []string{mediaProtocol}
		bad := make([]byte, mediaTicketSize)
		if conn, err := dialMedia(ctx, address.String(), untrustedConfig, bad); err == nil {
			_ = conn.CloseWithError(0, "test")
			t.Fatal("unauthorized connection bound a media lane")
		}

		center.closeMedia()
		waitForMediaState(t, ctx, func() bool { return session.media.Load() == nil })
		center.control.Load().beat.Store(center.mediaLost.Load() + 1)
		if err := hub.SendPacket(id, generation, key, []byte("fallback")); err != nil {
			t.Fatal(err)
		}
		assertMedia(t, ctx, fromCenter, key+"/fallback")
		reply, err := hub.Call(ctx, id, Request{Operation: "test-control"})
		if err != nil || reply.Status != http.StatusNoContent {
			t.Fatalf("control session changed during UDP failure: %v, status=%d", err, reply.Status)
		}
	}
}

func waitForMediaState(t *testing.T, ctx context.Context, ready func() bool) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-ctx.Done():
			t.Fatal("media status did not change")
		case <-ticker.C:
		}
	}
}

func assertMedia(t *testing.T, ctx context.Context, packets <-chan string, expected string) {
	t.Helper()
	select {
	case value := <-packets:
		if value != expected {
			t.Fatalf("media was misrouted: %q", value)
		}
	case <-ctx.Done():
		t.Fatal("media packet did not arrive")
	}
}
