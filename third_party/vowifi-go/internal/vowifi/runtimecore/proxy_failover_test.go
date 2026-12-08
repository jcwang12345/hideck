package runtimecore

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/iniwex5/vowifi-go/engine/swu"
)

func TestVoiceProxyFailoverKeepsDomesticFirstAndNeverUsesDirect(t *testing.T) {
	var attempts []string
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxies := []ProxyConfig{
		{ID: "home-first", Addr: "127.0.0.1:1080", Enabled: true},
		{ID: "home-backup", Addr: "127.0.0.1:1081", Enabled: true},
		{ID: "foreign", Addr: "127.0.0.1:1082", Enabled: true},
	}
	req := RuntimeStartRequest{Proxy: &proxies[0], ProxyCandidates: proxies}
	proxyIndex := 0
	for _, err := range []error{ErrProxyUnavailable, swu.ErrEPDGInitialResponseTimeout, errVoiceTunnelDown, ErrProxyUnavailable} {
		attempts = append(attempts, req.Proxy.ID)
		advanceVoiceProxy(&req, &proxyIndex, err)
	}
	if want := []string{"home-first", "home-backup", "foreign", "home-first"}; !reflect.DeepEqual(attempts, want) {
		t.Fatalf("connections attempted via %v, want %v", attempts, want)
	}
	if _, err := (Runtime{}).Start(ctx, RuntimeStartRequest{DeviceID: "fixture", ProxyCandidates: []ProxyConfig{}}); !errors.Is(err, ErrProxyUnavailable) {
		t.Fatalf("empty proxy policy: got %v", err)
	}
}

func TestVoiceProxyRetainsRouteForCarrierErrors(t *testing.T) {
	for _, err := range []error{errors.New("IMS authentication rejected"), &ErrRedirect{}, swu.ErrFreshRuntimeRequired, context.Canceled} {
		if voiceProxyPathFailed(err) {
			t.Errorf("rotated relay on %v", err)
		}
	}
}

func TestVoiceProxyFailoverPreservesIMSNetworkTimeout(t *testing.T) {
	ctx := context.Background()
	networkTimeout := InterruptOutcome{Kind: "ims_reconnect", Cause: context.DeadlineExceeded}
	if !voiceProxyPathFailed(interruptionError(ctx, networkTimeout, nil)) {
		t.Fatal("IMS network timeout did not trigger proxy failover")
	}
	authError := InterruptOutcome{Kind: "ims_reconnect", Cause: errors.New("IMS authentication rejected")}
	if voiceProxyPathFailed(interruptionError(ctx, authError, nil)) {
		t.Fatal("IMS authentication failure triggered proxy failover")
	}
}
