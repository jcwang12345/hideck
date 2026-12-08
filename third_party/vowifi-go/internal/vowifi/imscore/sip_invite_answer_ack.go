package imscore

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/iniwex5/vowifi-go/internal/vowifi/logging"
)

func inviteTraceID(callID string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(callID)))
	return hex.EncodeToString(digest[:6])
}

func (s *Service) traceInboundInviteAnswer(request *sip.Request, response *sip.Response) {
	logging.Info("IMS 来电 INVITE 2xx 已写入接收连接",
		"device", s.DeviceID(), "call_hash", inviteTraceID(requestCallID(request)),
		"cseq", requestCSeq(request), "status", response.StatusCode, "transport", request.Transport())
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
