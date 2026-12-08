package voice

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/internal/vowifi/logging"
	"github.com/iniwex5/vowifi-go/internal/vowifi/voice/callstate"
)

func (a *Agent) queuePreconditionStatusUpdate(call *Call, remoteSDP string) {
	if a == nil || call == nil || strings.TrimSpace(remoteSDP) == "" {
		return
	}
	a.runCallTask(call, "precondition_update", func() {
		ctx, cancel := context.WithTimeout(call.Ctx, voiceHangupTimeout)
		defer cancel()
		if err := a.sendPreconditionStatusUpdate(ctx, call, remoteSDP); err != nil {
			a.logPreconditionUpdateError(call, false, err)
		}
	})
}

func (a *Agent) logPreconditionUpdateError(call *Call, retry bool, err error) {
	logging.WarnRate(fmt.Sprintf("ims-precondition-update:%s:%t", call.CallID(), retry), 10*time.Second,
		"IMS precondition UPDATE failed; INVITE can still complete",
		"device", a.deviceID, "retry", retry, "connected", call.IsConnected(), "err", err)
}

func (a *Agent) sendPreconditionStatusUpdate(
	ctx context.Context,
	call *Call,
	remoteSDP string,
) error {
	if a == nil || call == nil || strings.TrimSpace(remoteSDP) == "" {
		return nil
	}
	if !call.claimPreconditionStatusUpdate() {
		return nil
	}
	statusSDP, err := buildPreconditionStatusSDP(call.imsLocalSDPValue(), remoteSDP)
	if err != nil {
		return err
	}
	return a.sendPreconditionStatusOffer(ctx, call, statusSDP, false)
}

func (a *Agent) sendPreconditionStatusOffer(ctx context.Context, call *Call, statusSDP string, retry bool) error {
	call.inboundDecisionMu.Lock()
	dialog := call.IMSDialog()
	request := buildIMSPreconditionUpdate(a, call, statusSDP)
	call.earlyOfferPending = true
	call.inboundDecisionMu.Unlock()
	response, err := a.sendCallDialogRequest(ctx, call, request)
	call.inboundDecisionMu.Lock()
	defer call.inboundDecisionMu.Unlock()
	call.earlyOfferPending = false
	if err != nil {
		return fmt.Errorf("voice: precondition UPDATE failed: %w", err)
	}
	logging.Info("IMS precondition UPDATE response", "device", a.deviceID,
		"cseq", voiceResponseHeader(response.Headers, "CSeq"), "status", response.StatusCode, "retry", retry)
	if response.StatusCode == 491 && !retry && dialog != nil {
		// This is the originating dialog. RFC 3311 section 5.3 specifies one
		// retry, with a new transaction, after 2.1–4 s for the Call-ID owner.
		delay := time.Duration(210+rand.IntN(191)) * 10 * time.Millisecond
		logging.Info("IMS precondition UPDATE retry scheduled", "device", a.deviceID, "delay_ms", delay.Milliseconds())
		go func() {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-call.Ctx.Done():
				return
			case <-timer.C:
			}
			a.runCallTask(call, "precondition_update_retry", func() {
				switch call.CallState() {
				case callstate.StateCalling, callstate.StateRinging, callstate.StateEarlyMedia, callstate.StatePreconditionWait:
				default:
					return
				}
				if call.IsACKSent() || call.HasLocalCancelSent() || call.IMSDialog() != dialog {
					return
				}
				ctx, cancel := context.WithTimeout(call.Ctx, voiceHangupTimeout)
				defer cancel()
				if err := a.sendPreconditionStatusOffer(ctx, call, statusSDP, true); err != nil {
					a.logPreconditionUpdateError(call, true, err)
				}
			})
		}()
		return nil
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("voice: precondition UPDATE rejected: %d %s", response.StatusCode, response.Reason)
	}
	if !isVoiceSDPContentType(voiceResponseHeader(response.Headers, "Content-Type")) || len(response.Body) == 0 {
		return errors.New("voice: precondition UPDATE response has no application/sdp answer")
	}
	if call.IMSDialog() != dialog || call.IsConnected() || call.IsTerminalState() {
		return nil
	}
	if err := a.updateRemoteMedia(call, response); err != nil {
		return fmt.Errorf("voice: precondition UPDATE answer: %w", err)
	}
	clientSDP, _ := call.localSDPs()
	call.setLocalSDP(clientSDP, statusSDP)
	a.applyCallPreconditions(call, string(response.Body))
	logging.Info("IMS precondition UPDATE succeeded", "device", a.deviceID, "status", response.StatusCode)
	return nil
}
