package voice

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/internal/vowifi/events"
	"github.com/iniwex5/vowifi-go/internal/vowifi/imscore"
	"github.com/iniwex5/vowifi-go/internal/vowifi/logging"
	"github.com/iniwex5/vowifi-go/internal/vowifi/voice/callstate"
)

// SetIncomingCallHandler installs the business callback for new IMS calls.
func (a *Agent) SetIncomingCallHandler(handler func(IncomingCall)) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.incomingHandler = handler
	a.mu.Unlock()
}

// IncomingCalls returns pending inbound calls for polling consumers.
func (a *Agent) IncomingCalls() []IncomingCall {
	if a == nil {
		return nil
	}
	a.mu.RLock()
	calls := make([]*Call, 0, len(a.calls))
	for _, call := range a.calls {
		if call.CallDirection() == callstate.DirectionInbound && !call.IsTerminalState() {
			calls = append(calls, call)
		}
	}
	a.mu.RUnlock()
	result := make([]IncomingCall, 0, len(calls))
	for _, call := range calls {
		state := call.CallState()
		if state == callstate.StateRinging || state == callstate.StateEarlyMedia || state == callstate.StateConnected {
			result = append(result, call.incomingSnapshot())
		}
	}
	return result
}

// HandleInboundVoiceRequest routes real IMS dialog requests to the call owner.
func (a *Agent) HandleInboundVoiceRequest(request imscore.InboundVoiceRequest) (imscore.InboundVoiceResult, error) {
	if a == nil {
		return voiceResult(500), errors.New("voice: nil agent")
	}
	call := a.callByID(request.CallID)
	switch strings.ToUpper(strings.TrimSpace(request.Method)) {
	case "INVITE":
		return a.handleInboundInvite(request, call)
	case "BYE":
		return a.handleInboundBye(request, call)
	case "CANCEL":
		return a.handleInboundCancel(request, call)
	case "ACK":
		if call != nil {
			call.MarkACKSent()
		}
		return voiceResult(0), nil
	case "PRACK":
		if call == nil {
			return voiceResult(481), nil
		}
		call.MarkReliableProvisional(call.Timers.RSeq)
		return voiceResult(200), nil
	case "UPDATE":
		state := "unmatched"
		if call != nil {
			state = call.CallState().String()
		}
		result, err := a.handleInboundUpdate(request, call)
		logging.Info("IMS received UPDATE", "device", a.deviceID, "cseq", request.CSeq,
			"state", state, "has_sdp", isVoiceSDPContentType(request.ContentType) && len(request.Body) > 0,
			"handler_status", result.StatusCode, "handler_error", err != nil)
		return result, err
	case "REFER":
		return a.handleInboundRefer(request, call)
	case "NOTIFY":
		return a.handleInboundNotify(request, call)
	default:
		return imscore.InboundVoiceResult{}, nil
	}
}

func (a *Agent) handleInboundInvite(request imscore.InboundVoiceRequest, call *Call) (imscore.InboundVoiceResult, error) {
	if call != nil {
		if call.CallDirection() == callstate.DirectionInbound && call.CallState() == callstate.StateRinging {
			a.maybeStartInboundClient(call)
			return voiceResult(0), nil
		}
		return a.handleReinvite(request, call)
	}
	replaced, status := a.replacedCallForInvite(request)
	if status != 0 {
		return voiceResult(status), nil
	}
	if strings.TrimSpace(request.CallID) == "" || voiceHeaderURI(request.From) == "" || voiceHeaderURI(request.To) == "" {
		return voiceResult(400), nil
	}
	if !isVoiceSDPContentType(request.ContentType) {
		return voiceResult(415), nil
	}
	if request.Responder == nil && request.ServerInvite == nil {
		return voiceResult(500), errors.New("voice: inbound INVITE reply path is unavailable")
	}
	var created, waiting bool
	var err error
	call, created, waiting, err = a.reserveInboundCall(request, replaced)
	if err != nil {
		a.emitCallBusy(request)
		return voiceResult(486), nil
	}
	if !created {
		a.maybeStartInboundClient(call)
		return voiceResult(0), nil
	}
	status, err = a.beginInboundInvite(call, request)
	if status != 0 || err != nil {
		return voiceResult(status), err
	}
	if waiting {
		a.emitCallWaiting(call)
	}
	a.emitIncomingCall(call)
	a.emitCallRinging(call)
	a.notifyIncomingCall(call)
	a.maybeStartInboundClient(call)
	if replaced != nil {
		go a.terminateReplacedCall(replaced)
	}
	return voiceResult(0), nil
}

func (a *Agent) emitCallBusy(request imscore.InboundVoiceRequest) {
	a.emit(events.EventCallBusy{
		DevID: a.deviceID, CallID: request.CallID,
		Caller: voiceHeaderURI(request.From), Callee: voiceHeaderURI(request.To),
		Time: time.Now(),
	})
}

func (a *Agent) beginInboundInvite(call *Call, request imscore.InboundVoiceRequest) (int, error) {
	call.inboundDecisionMu.Lock()
	defer call.inboundDecisionMu.Unlock()
	call.SetStartTime(time.Now())
	call.setInboundRequest(request.Responder)
	call.setServerInvite(request.ServerInvite, request.Request)
	if call.ClientCallID() == "" {
		call.SetClientCallID(call.CallID() + "-" + voiceHex(16))
	}
	call.applyInboundSessionTimer(request.Supported, request.SessionExpires, request.MinSE)
	if request.ServerInvite != nil {
		if _, err := a.rejectStoredServerInvite(call, 100); err != nil {
			a.releaseInboundCall(call, err, false)
			return 0, err
		}
	}
	if err := a.prepareInboundVoiceDialog(call, request); err != nil {
		a.releaseInboundCall(call, err, false)
		return 500, err
	}
	if err := a.prepareInboundMedia(call, string(request.Body)); err != nil {
		a.releaseInboundCall(call, err, false)
		return 488, nil
	}
	call.storeHistoryInfo(parseHistoryInfoHeader(request.HistoryInfo, request.Request))
	if err := a.respondInboundProvisional(call, 180); err != nil {
		a.releaseInboundCall(call, err, false)
		return 0, err
	}
	require := joinedRequestHeaders(request.Request, "Require")
	logging.Info("IMS 来电已发送响铃响应",
		"device", a.deviceID,
		"status", 180,
		"require_100rel", sipHeaderHasToken(require, "100rel"),
		"supports_100rel", sipHeaderHasToken(request.Supported, "100rel"),
		"require_precondition", sipHeaderHasToken(require, "precondition"),
	)
	call.markInboundPrepared()
	if call.waitingIndication {
		a.startTUECWTimer(call)
	} else {
		a.startInboundNoAnswerTimer(call)
	}
	return 0, nil
}

func (a *Agent) respondInboundProvisional(call *Call, status int) error {
	if call == nil {
		return errInboundCallUnavailable
	}
	return a.sendStatusResponseResult(status, imscore.SIPStatusText(status), call)
}

func (a *Agent) handleInboundCancel(request imscore.InboundVoiceRequest, call *Call) (imscore.InboundVoiceResult, error) {
	if call == nil {
		return voiceResult(481), nil
	}
	call.inboundDecisionMu.Lock()
	defer call.inboundDecisionMu.Unlock()
	call.stopTUECWTimer()
	if !inboundAlerting(call.CallState()) {
		return voiceResult(481), nil
	}
	a.logInboundWithdrawal(request)
	var cancelErr error
	if request.Responder != nil {
		cancelErr = request.Responder.Respond(imscore.InboundVoiceResponse{
			StatusCode: 200, ToTag: call.inboundLocalTagValue(),
		})
	}
	inviteErr := a.rejectAlertingInvite(call, 487)
	clientErr := a.sendClientCancel(call)
	a.releaseInboundCall(call, errors.New("voice: call canceled by IMS"), true)
	return voiceResult(0), errors.Join(cancelErr, inviteErr, clientErr)
}

var withdrawalCause = regexp.MustCompile(`(?i)(?:^|,)\s*(SIP|Q\.850)\s*;\s*cause\s*=\s*(\d{1,3})\b`)
var sipFailureAtStart = regexp.MustCompile(`(?i)^\s*SIP\s*;\s*cause\s*=\s*([456]\d\d)\s*(?:[;,]|$)`)

func remoteByeFailure(reason string) (int, string) {
	match := sipFailureAtStart.FindStringSubmatch(reason)
	if len(match) != 2 {
		return 0, ""
	}
	status, _ := strconv.Atoi(match[1])
	if status == 503 && strings.Contains(strings.ToLower(reason), "sip sdp protocol error") {
		return status, "SIP SDP Protocol Error"
	}
	return status, imscore.SIPStatusText(status)
}

func inboundWithdrawalCauses(reason string) []string {
	var causes []string
	for _, match := range withdrawalCause.FindAllStringSubmatch(reason, -1) {
		protocol := strings.ToUpper(match[1])
		code, _ := strconv.Atoi(match[2])
		if (protocol == "SIP" && code >= 100 && code <= 699) || (protocol == "Q.850" && code <= 127) {
			causes = append(causes, protocol+"/"+match[2])
		}
	}
	return causes
}

func (a *Agent) logInboundWithdrawal(request imscore.InboundVoiceRequest) {
	reason := joinedRequestHeaders(request.Request, "Reason")
	logging.Info("IMS 来电撤回",
		"device", a.deviceID,
		"method", strings.ToUpper(strings.TrimSpace(request.Method)),
		"reason_present", reason != "",
		"causes", inboundWithdrawalCauses(reason),
	)
}

func (a *Agent) handleInboundUpdate(request imscore.InboundVoiceRequest, call *Call) (imscore.InboundVoiceResult, error) {
	if call == nil {
		return voiceResult(481), nil
	}
	call.inboundDecisionMu.Lock()
	defer call.inboundDecisionMu.Unlock()
	if call.CallState() != callstate.StateConnected {
		return a.handleInboundEarlyUpdate(request, call)
	}
	if len(request.Body) > 0 {
		a.applyCallPreconditions(call, string(request.Body))
		return a.handleReinviteLocked(request, call)
	}
	call.applyVoiceSessionExpires(request.SessionExpires)
	err := a.applyIMSUpdate(call)
	a.startVoiceSessionTimer(call)
	result, respondErr := a.respondSessionTimerOK(request, call)
	return result, errors.Join(err, respondErr)
}

func (a *Agent) handleReinvite(request imscore.InboundVoiceRequest, call *Call) (imscore.InboundVoiceResult, error) {
	call.inboundDecisionMu.Lock()
	defer call.inboundDecisionMu.Unlock()
	return a.handleReinviteLocked(request, call)
}

func (a *Agent) handleReinviteLocked(request imscore.InboundVoiceRequest, call *Call) (imscore.InboundVoiceResult, error) {
	if call.CallState() != callstate.StateConnected {
		return voiceResult(491), nil
	}
	call.applyVoiceSessionExpires(request.SessionExpires)
	if len(request.Body) == 0 {
		err := a.applyIMSUpdate(call)
		a.startVoiceSessionTimer(call)
		result, respondErr := a.respondSessionTimerOK(request, call)
		return result, errors.Join(err, respondErr)
	}
	if request.Responder == nil || !isVoiceSDPContentType(request.ContentType) {
		return voiceResult(488), nil
	}
	relay := call.RTPRelay()
	clientAnswer, imsAnswer := call.localSDPs()
	if relay == nil || clientAnswer == "" || imsAnswer == "" {
		return voiceResult(488), nil
	}
	if err := validateSDPMediaEndpoint(request.Body, "IMS re-INVITE"); err != nil {
		return voiceResult(488), nil
	}
	rewritten, err := ProcessIncomingIMSSDP(call, request.Body, clientRelayIP)
	if err != nil {
		return voiceResult(488), nil
	}
	answerDir := negotiateAnswerDirection(sdpMediaDirection(string(request.Body)), call.localHoldValue())
	rewritten = []byte(rewriteSDPDirection(string(rewritten), answerDir))
	imsAnswer = rewriteSDPDirection(
		bumpSDPOriginVersion(advertiseEstablishedSessionQoS(imsAnswer)),
		answerDir,
	)
	call.setRemoteHold(remoteHoldFromDirection(sdpMediaDirection(string(request.Body))))
	call.setLocalSDP(clientAnswer, imsAnswer)
	call.setRemoteSDP(string(request.Body), string(rewritten))
	a.applyCallMediaDirection(call)
	if err := request.Responder.Respond(a.voiceSDPResponse(call, 200, imsAnswer)); err != nil {
		return voiceResult(0), err
	}
	if err := a.applyIMSUpdate(call); err != nil {
		return voiceResult(0), err
	}
	a.startVoiceSessionTimer(call)
	a.emitCallMediaUpdated(call)
	a.notifyIncomingCall(call)
	return voiceResult(0), nil
}

func (a *Agent) respondSessionTimerOK(request imscore.InboundVoiceRequest, call *Call) (imscore.InboundVoiceResult, error) {
	if request.Responder == nil {
		return voiceResult(200), nil
	}
	response := imscore.InboundVoiceResponse{StatusCode: 200}
	if expires := formatSessionExpiresHeader(call); expires != "" {
		response.SessionExpires = expires
	}
	if err := request.Responder.Respond(response); err != nil {
		return voiceResult(0), err
	}
	return voiceResult(0), nil
}

func isVoiceSDPContentType(value string) bool {
	mediaType, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(value)), ";")
	return strings.TrimSpace(mediaType) == "application/sdp"
}
