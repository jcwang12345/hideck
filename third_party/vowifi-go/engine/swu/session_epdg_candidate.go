package swu

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/iniwex5/vowifi-go/engine/ikev2"
	"go.uber.org/zap"
)

func (s *Session) selectEPDGTransportEndpoint(ctx context.Context, endpoint string) (string, error) {
	s.epdgCandidate = nil
	if s.cfg.EPDGCandidates == nil {
		return endpoint, nil
	}
	// Direct sockets already cycle their DNS candidates until a peer responds.
	// Keep that transport policy intact; SOCKS5 otherwise pins the first IP.
	if s.cfg.TransportFactory == nil && strings.TrimSpace(configuredProxyAddress(s.cfg)) == "" {
		return endpoint, nil
	}
	attempt, err := s.cfg.EPDGCandidates.selectCandidate(ctx, epdgCandidateScope{
		endpoint: endpoint, dnsServer: s.cfg.DNSServer, deviceID: s.cfg.DeviceID,
		imsi: s.cfg.IMSI, apn: strings.TrimSpace(s.cfg.APN), proxyAddr: configuredProxyAddress(s.cfg),
	})
	if err != nil {
		return "", err
	}
	s.epdgCandidate = attempt
	s.Logger.Info("IKE ePDG candidate selected", zap.String("epdg", attempt.address.String()),
		zap.Int("candidates", attempt.count), zap.Int("round", attempt.round))
	return attempt.address.String(), nil
}

func (s *Session) finishEPDGCandidate(cause error) {
	attempt := s.epdgCandidate
	if attempt == nil {
		return
	}
	s.epdgCandidate = nil
	// Attribute the response to the actual transport, not a re-resolved name.
	if !s.remoteIP.Equal(attempt.address.IP) {
		return
	}
	if s.cfg.EPDGCandidates.complete(attempt, cause) {
		s.Logger.Warn("IKE ePDG candidate failed; next runtime retry will reselect from DNS",
			zap.String("epdg", attempt.address.String()),
			zap.Int("candidates", attempt.count), zap.Int("round", attempt.round), zap.Error(cause))
	}
}

func (s *Session) receiveFirstIKESAInitResponse(ctx context.Context) (*ikev2.IKEPacket, error) {
	if s.epdgCandidate == nil || s.epdgCandidate.count < 2 {
		return s.receiveIKE(ctx)
	}
	waitCtx, cancel := context.WithTimeout(ctx, epdgInitialResponseTimeout)
	defer cancel()
	response, err := s.receiveIKE(waitCtx)
	if ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTaskTimeout)) {
		return nil, fmt.Errorf("%w: %v", ErrEPDGInitialResponseTimeout, err)
	}
	return response, err
}
