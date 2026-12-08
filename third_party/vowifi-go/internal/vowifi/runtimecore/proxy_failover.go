package runtimecore

import (
	"context"
	"errors"
	"net"
	"syscall"

	"github.com/iniwex5/vowifi-go/engine/swu"
	"github.com/iniwex5/vowifi-go/internal/vowifi/logging"
)

var ErrProxyUnavailable = errors.New("runtimecore: no working proxy for voice")

var errVoiceTunnelDown = errors.New("runtimecore: voice tunnel lost")

func advanceVoiceProxy(req *RuntimeStartRequest, current *int, err error) {
	if len(req.ProxyCandidates) < 2 || !voiceProxyPathFailed(err) {
		return
	}
	previous := req.Proxy.ID
	*current = (*current + 1) % len(req.ProxyCandidates)
	req.Proxy = &req.ProxyCandidates[*current]
	logging.Info("切换通话前置代理", "device", req.DeviceID, "previous_proxy_id", previous, "proxy_id", req.Proxy.ID)
}

func voiceProxyPathFailed(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, swu.ErrFreshRuntimeRequired) {
		return false
	}
	var redirect *ErrRedirect
	if errors.As(err, &redirect) {
		return false
	}
	var network net.Error
	return errors.Is(err, ErrProxyUnavailable) || errors.Is(err, swu.ErrProxyTransport) ||
		errors.Is(err, errVoiceTunnelDown) || errors.Is(err, swu.ErrEPDGInitialResponseTimeout) ||
		errors.Is(err, swu.ErrTaskTimeout) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, syscall.EHOSTUNREACH) || (errors.As(err, &network) && network.Timeout())
}
