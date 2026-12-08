package voice

import (
	"strings"

	"github.com/iniwex5/vowifi-go/internal/vowifi/imscore"
	"github.com/iniwex5/vowifi-go/internal/vowifi/logging"
	"github.com/iniwex5/vowifi-go/internal/vowifi/voice/callstate"
)

// handleInboundEarlyUpdate is called with inboundDecisionMu held. A reliable
// provisional SDP answer completes the initial offer/answer even while the
// INVITE itself is still in progress (RFC 3311 sections 5.1 and 5.2).
func (a *Agent) handleInboundEarlyUpdate(request imscore.InboundVoiceRequest, call *Call) (imscore.InboundVoiceResult, error) {
	switch call.CallState() {
	case callstate.StateEarlyMedia, callstate.StatePreconditionWait, callstate.StateRinging:
	default:
		return voiceResult(491), nil
	}
	if call.CallDirection() != callstate.DirectionOutbound || call.HasLocalCancelSent() {
		return voiceResult(491), nil
	}
	dialog := call.voiceDialogSnapshot()
	if dialog.localTag == "" || dialog.remoteTag == "" ||
		voiceHeaderTag(request.To) != dialog.localTag || voiceHeaderTag(request.From) != dialog.remoteTag {
		return voiceResult(481), nil
	}
	if len(request.Body) == 0 {
		return a.respondSessionTimerOK(request, call)
	}
	call.mu.RLock()
	answered := call.earlyAnswerTag == dialog.remoteTag
	call.mu.RUnlock()
	if !answered || call.earlyOfferPending {
		return voiceResult(491), nil
	}
	if request.Responder == nil || !isVoiceSDPContentType(request.ContentType) {
		return voiceResult(488), nil
	}
	clientSDP, localSDP := call.localSDPs()
	offer := string(request.Body)
	answer := buildEarlyUpdateAnswer(localSDP, offer, call.localHoldValue())
	if answer == "" {
		return voiceResult(488), nil
	}
	if err := a.updateRemoteMedia(call, imscore.SIPResponse{
		Headers: map[string]string{"Content-Type": request.ContentType}, Body: request.Body,
	}); err != nil {
		return voiceResult(488), nil
	}
	if err := request.Responder.Respond(a.voiceSDPResponse(call, 200, answer)); err != nil {
		return voiceResult(0), err
	}
	call.setLocalSDP(clientSDP, answer)
	a.applyCallPreconditions(call, offer)
	logging.Info("IMS 接通前 UPDATE 已应答", "device", a.deviceID, "cseq", request.CSeq, "status", 200)
	return voiceResult(0), nil
}

func buildEarlyUpdateAnswer(localSDP, offer string, localHold bool) string {
	selected := commonAudioPayloads(localSDP, offer)
	if len(selected) == 0 {
		return ""
	}
	filtered := filterLocalAudioPayloads(localSDP, selected, remotePayloadAttributes(offer, selected))
	direction := negotiateAnswerDirection(sdpMediaDirection(offer), localHold)
	answer := rewriteSDPDirection(bumpSDPOriginVersion(filtered), direction)
	offerQoS := sdpHasPreconditions(offer)
	remoteQoS := sdpQoSCurrent(offer, "local")
	switch remoteQoS {
	case "send", "recv", "sendrecv":
	default:
		remoteQoS = "none"
	}
	var result strings.Builder
	for _, line := range splitSDPTextLines(answer) {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "a=curr:qos") || strings.HasPrefix(lower, "a=des:qos") ||
			strings.HasPrefix(lower, "a=conf:qos") {
			if !offerQoS || strings.HasPrefix(lower, "a=conf:qos") {
				continue
			}
			if strings.HasPrefix(lower, "a=curr:qos remote ") {
				line = "a=curr:qos remote " + remoteQoS
			}
		}
		result.WriteString(line)
		result.WriteString("\r\n")
	}
	return result.String()
}
