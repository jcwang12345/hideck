package imscore

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imsheaders"
	"github.com/iniwex5/vowifi-go/internal/vowifi/logging"
)

func inviteTraceID(callID string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(callID)))
	return hex.EncodeToString(digest[:6])
}

func (s *Service) traceInboundInviteAnswer(request *sip.Request, response *sip.Response) {
	fields := []any{
		"device", s.DeviceID(), "call_hash", inviteTraceID(requestCallID(request)),
		"cseq", requestCSeq(request), "status", response.StatusCode, "transport", request.Transport(),
		"record_routes", len(request.GetHeaders("Record-Route")),
	}
	if contact := response.Contact(); contact != nil {
		fields = append(fields, "contact", sipACKTarget(contact.Address), "invite_target", sipACKTarget(request.Recipient),
			"same_contact_address", strings.EqualFold(contact.Address.Host, request.Recipient.Host) && contact.Address.Port == request.Recipient.Port)
	}
	logging.Info("IMS 来电 INVITE 2xx 已写入接收连接", fields...)
}

func (s *Service) traceDialogACK(request *sip.Request, handle *imscoreDialogHandle) {
	handle.mu.Lock()
	target := *handle.remoteTarget.Clone()
	initial := requestCSeq(handle.inviteRequest)
	handle.mu.Unlock()
	routes := make([]string, 0)
	for _, header := range request.GetHeaders("Route") {
		if uri, ok := imsheaders.ParseRouteURI(header.Value()); ok {
			routes = append(routes, sipACKTarget(uri))
		}
	}
	logging.Info("IMS 发出 INVITE 2xx ACK", "device", s.DeviceID(), "call_hash", inviteTraceID(requestCallID(request)),
		"cseq", requestCSeq(request), "initial_cseq", initial, "transport", request.Transport(),
		"request_target", sipACKTarget(request.Recipient), "dialog_target", sipACKTarget(target),
		"routes", routes)
}

func sipACKTarget(uri sip.Uri) string {
	return inviteTraceID(uri.String())
}

func (s *Service) uses310280InitialACKProfile() bool {
	return s.cfg != nil && strings.HasPrefix(s.cfg.IMSI, "310280")
}

// The initial 2xx ACK can reuse the protected TCP flow that delivered
// the matching final response while it still belongs to this registration.
func (s *Service) initialACKSender(peer net.Conn, fallback func(string) error) func(string) error {
	if peer == nil {
		return fallback
	}
	if _, datagram := peer.(*protectedUDPPeer); datagram {
		return fallback
	}
	s.mu.RLock()
	current := s.currentDownlinkPeerLocked(peer)
	role := "registration"
	if peer != s.registrationTCP {
		role = "accepted_protected"
	}
	s.mu.RUnlock()
	if !current {
		return fallback
	}
	logging.Info("IMS ACK reuses protected final response flow", "device", s.DeviceID(), "flow", role)
	return func(wire string) error {
		s.mu.RLock()
		current := s.currentDownlinkPeerLocked(peer)
		s.mu.RUnlock()
		if !current && fallback != nil {
			return fallback(wire)
		}
		return s.writeSIPStream(peer, wire)
	}
}

func initialTCPACK(dialog *imscoreDialogHandle, request *sip.Request) bool {
	return dialog.client != nil && dialog.confirmed &&
		request.IsAck() && strings.EqualFold(request.Transport(), "TCP") && request.CSeq() != nil &&
		dialog.inviteRequest != nil && dialog.inviteRequest.CSeq() != nil &&
		dialog.inviteRequest.CSeq().SeqNo == request.CSeq().SeqNo
}

// The 310280 interconnect can absorb the terminating leg's 2xx retries
// before they reach our originating leg. An ACK has no response of its
// own. Briefly replay the first ACK on its original protected SIP flow.
func (s *Service) scheduleInitialInviteACKReplay(
	dialog *imscoreDialogHandle, request *sip.Request, sender func(string) error, wire string,
) {
	if !s.uses310280InitialACKProfile() {
		return
	}
	dialog.mu.Lock()
	if dialog.closed || dialog.initialACKReplayScheduled || !initialTCPACK(dialog, request) {
		dialog.mu.Unlock()
		return
	}
	seq := request.CSeq().SeqNo
	dialog.initialACKReplayScheduled = true
	callHash := inviteTraceID(dialog.callID)
	dialog.mu.Unlock()
	// The last attempt uses a new hop-by-hop branch so a proxy that
	// remembers the first ACK can process this copy independently. The
	// dialog, CSeq, remote target and route set are carried over unchanged.
	retry := request.Clone()
	if via := retry.Via(); via != nil {
		via.Params.Remove("branch")
		via.Params.Add("branch", sip.RFC3261BranchMagicCookie+newBranch())
	}
	go s.replayInitialInviteACK(dialog, seq, callHash, sender, [2]string{wire, retry.String()})
}

func (s *Service) replayInitialInviteACK(
	dialog *imscoreDialogHandle, seq uint32, callHash string, sender func(string) error, copies [2]string,
) {
	timer := time.NewTimer(500 * time.Millisecond)
	defer timer.Stop()
	for index, wire := range copies {
		select {
		case <-s.stop:
			return
		case <-timer.C:
		}
		dialog.mu.Lock()
		closed := dialog.closed || dialog.localInviteCSeq != seq
		dialog.mu.Unlock()
		if closed || !s.IsRegistered() {
			return
		}
		if err := sender(wire); err != nil {
			logging.WarnRate("ims-initial-invite-ack-replay", "IMS 接通 ACK 补发失败",
				"device", s.DeviceID(), "call_hash", callHash)
			return
		}
		logging.Info("IMS 接通 ACK 已补发", "device", s.DeviceID(),
			"call_hash", callHash, "cseq", seq, "attempt", index+1, "new_via_branch", index == 1)
		if index == 0 {
			timer.Reset(time.Second)
		}
	}
}

// Retransmit the accepted INVITE response at the UAS, independent of the
// transport on the first hop (RFC 3261 section 13.3.1.4). The server transaction
// retains the exact response for duplicate INVITEs until Timer L expires.
func (s *Service) retransmitInviteAnswer(dialog *imscoreDialogHandle, transaction *serverSIPTransaction) {
	interval := transaction.timers.t1
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-dialog.confirmedCh:
			return
		case <-transaction.Done():
			if waitingForInviteACK(dialog) && transaction.Err() == nil {
				logging.WarnRate("invite-answer-ack-timeout", "IMS 来电 INVITE 2xx 等待 ACK 超时", "device", s.DeviceID(), "call_hash", inviteTraceID(dialog.callID))
			}
			return
		case <-timer.C:
			if !waitingForInviteACK(dialog) || s.dialogs().load(dialog.id) != dialog {
				return
			}
			if err := transaction.replay(transaction.reply); err != nil {
				logging.WarnRate("invite-answer-retransmit-failure", "IMS 来电 INVITE 2xx 重发失败", "device", s.DeviceID(), "call_hash", inviteTraceID(dialog.callID), "err", err)
				return
			}
			if interval == transaction.timers.t1 {
				logging.Info("IMS 来电未收到 ACK，已重发 INVITE 2xx", "device", s.DeviceID(), "call_hash", inviteTraceID(dialog.callID))
			}
			interval = nextServerRetransmit(interval, transaction.timers.t2)
			timer.Reset(interval)
		}
	}
}

func waitingForInviteACK(dialog *imscoreDialogHandle) bool {
	dialog.mu.Lock()
	defer dialog.mu.Unlock()
	return !dialog.confirmed && !dialog.closed
}
