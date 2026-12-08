package phone

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/pkg/logger"
)

var calleePattern = regexp.MustCompile(`^\+?[0-9]{1,32}$`)
var dtmfPattern = regexp.MustCompile(`^[0-9*#]$`)
var errActiveCallNotFound = errors.New("phone: active call not found")

// ErrDeviceBusy is returned before the gateway is asked to dial.
var ErrDeviceBusy = errors.New("already has an active call")

const taskRingTimeout = 30 * time.Second

// ErrHoldUnavailable is returned when originating hold/resume is refused as not aligned.
var ErrHoldUnavailable = errors.New("保持未对齐，暂不可用")

func (s *Service) StartCall(request StartCallRequest) (CallView, error) {
	return s.startCall(s.ctx, request, nil)
}

func (s *Service) startCall(ctx context.Context, request StartCallRequest, prompt *outboundPrompt) (CallView, error) {
	request.DeviceID, request.Callee = strings.TrimSpace(request.DeviceID), strings.TrimSpace(request.Callee)
	destination := strings.TrimSpace(request.DialDestination)
	if destination == "" {
		destination = request.Callee
	}
	if request.DeviceID == "" || !calleePattern.MatchString(request.Callee) || !calleePattern.MatchString(destination) {
		return CallView{}, errors.New("phone: device and a valid callee are required")
	}
	var media *MediaSession
	var reservation *mediaReservation
	var err error
	if prompt == nil {
		media, reservation, err = s.reserveControlledMedia(request.Owner, request.MediaID, request.Lease)
	} else {
		media, reservation, err = s.reserveOwnedMedia(request.Owner, request.MediaID)
	}
	if err != nil {
		return CallView{}, err
	}
	defer s.releaseMediaReservation(reservation)
	request.MediaID = reservation.mediaID
	if err := s.reserveDevice(request.DeviceID); err != nil {
		return CallView{}, err
	}
	startedAt := time.Now()
	snapshot, err := s.gateway.BeginCall(ctx, voicehost.BeginCallRequest{
		DeviceID: request.DeviceID, Callee: destination, SDP: media.initialOutboundSDP(),
		CaptureBasePath: s.captureBase(request.DeviceID, startedAt),
		ExpectedICCID:   request.ExpectedICCID, ExpectedSourceNumber: request.SourceNumber,
	})
	// A backend may retain a physical call after a failed dial/cleanup. Keep
	// that call controllable while still returning the original failure.
	if err != nil && snapshot.CallID == "" {
		s.releaseDeviceReservation(request.DeviceID)
		return CallView{}, err
	}
	call := s.newOutboundCall(request, snapshot, startedAt)
	call.prompt = prompt
	if prompt != nil {
		prompt.call = call
	}
	s.mu.Lock()
	pendingMediaDrop, bindErr := s.bindMediaLocked(call.view.CallID, reservation)
	if bindErr == nil {
		s.calls[call.view.CallID] = call
		s.deviceCalls[call.view.DeviceID] = call.view.CallID
	}
	pendingEvents := s.pendingEvents[call.view.CallID]
	delete(s.pendingEvents, call.view.CallID)
	s.mu.Unlock()
	if bindErr != nil {
		s.releaseDeviceReservation(request.DeviceID)
		hangupErr := s.gateway.HangupCall(s.ctx, call.view.DeviceID, call.view.CallID)
		return CallView{}, errors.Join(bindErr, hangupErr)
	}
	// Modem backends already expose real RTP while dialing. Attach it now so
	// ringback and carrier announcements reach the browser before answer.
	if snapshot.ClientSDP != "" {
		if attachErr := media.Attach(snapshot.ClientSDP); attachErr != nil {
			err = errors.Join(err, attachErr)
			s.failMediaAttachment(call.view.CallID, attachErr)
		}
	}
	s.resumePendingMediaDrop(call.mediaID, pendingMediaDrop)
	s.persist(call.record)
	s.publish("call_started", call)
	for _, event := range pendingEvents {
		s.dispatchCallEvent(event)
	}
	if request.CallTaskSequence {
		callID, deviceID := snapshot.CallID, request.DeviceID
		s.mu.Lock()
		if !call.terminal && call.view.AnsweredAt == nil {
			call.taskRingTimer = time.AfterFunc(taskRingTimeout, func() {
				s.expireTaskRing(callID, deviceID)
			})
		}
		s.mu.Unlock()
	}
	// A fast reject can finalize and remove this call before the dial reply.
	s.mu.RLock()
	view := call.snapshot(request.Lease)
	s.mu.RUnlock()
	return view, err
}

func (s *Service) expireTaskRing(callID, deviceID string) {
	if s.ctx.Err() != nil {
		return
	}
	// The terminal may already know about an answer still in transit to the center.
	if live := s.gateway.ActiveCall(deviceID); live != nil && live.CallID == callID &&
		(strings.EqualFold(live.State, "connected") || strings.EqualFold(live.State, "held")) {
		return
	}
	s.mu.Lock()
	call := s.calls[callID]
	if call == nil || call.terminal || call.view.AnsweredAt != nil {
		s.mu.Unlock()
		return
	}
	call.taskRingExpired = true
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(s.ctx, 8*time.Second)
	defer cancel()
	if err := s.gateway.HangupCall(ctx, deviceID, callID); err != nil {
		s.mu.Lock()
		call.taskRingExpired = false
		s.mu.Unlock()
		logger.Warn("呼叫任务响铃超时后挂断失败", "call_id", callID, "err", err)
		return
	}
	s.finishCall(voicehost.CallEvent{Type: "CallEnded", DeviceID: deviceID, CallID: callID,
		Reason: "local_hangup", Terminator: "local", Time: time.Now()})
}

func (s *Service) newOutboundCall(
	request StartCallRequest,
	snapshot voicehost.CallSnapshot,
	startedAt time.Time,
) *activeCall {
	view := CallView{
		CallID: snapshot.CallID, DeviceID: request.DeviceID, Direction: "outbound",
		UserID: request.Owner, PoolID: request.PoolID, SourceNumber: request.SourceNumber,
		RequestID: request.RequestID, Peer: request.Callee, Status: StatusCalling,
		MediaID: request.MediaID, StartedAt: startedAt,
	}
	record := CallRecord{
		CallID: snapshot.CallID, DeviceID: request.DeviceID, ICCID: s.iccid(request.DeviceID),
		UserID: request.Owner, PoolID: request.PoolID, CardID: request.CardID,
		ProfileID: request.ProfileID, NumberID: request.NumberID, SourceNumber: request.SourceNumber,
		RequestID: request.RequestID, ResourceLeaseID: request.ResourceLeaseID,
		CallTaskItemID: request.CallTaskItemID,
		Direction:      "outbound", Peer: request.Callee, Status: StatusCalling, StartedAt: startedAt,
	}
	if endpoint, err := parseRTPEndpoint(snapshot.ClientSDP); err == nil && endpoint.Codec != "" {
		view.Codec, record.Codec = endpoint.Codec, endpoint.Codec
	}
	return &activeCall{
		view: view, record: record, owner: request.Owner, lease: request.Lease,
		mediaID: request.MediaID, recordingBase: s.captureBase(request.DeviceID, startedAt),
		terminalDone: make(chan struct{}), finalizedDone: make(chan struct{}),
	}
}

func (s *Service) Answer(ctx context.Context, request ControlRequest) (CallView, error) {
	call, media, reservation, err := s.claimIncoming(request)
	if err != nil {
		return CallView{}, err
	}
	defer s.releaseIncomingClaim(call)
	defer s.releaseMediaReservation(reservation)
	if call.sharedIncoming && media.receiveOnly {
		return CallView{}, errors.New("共享接听需要启用麦克风")
	}
	s.mu.RLock()
	incomingSDP, deviceID, callID := call.incomingSDP, call.view.DeviceID, call.view.CallID
	s.mu.RUnlock()
	// A modem-voice call never exchanges SDP: CLCC reports a line index, not an
	// offer, so a waiting call has nothing to attach before it is answered. The
	// backend opens the endpoint while answering and hands it back below.
	if incomingSDP != "" || !strings.HasPrefix(callID, "modemvoice-") {
		if err := s.attachInboundMedia(media, deviceID, incomingSDP); err != nil {
			rejectErr := s.gateway.RejectIncomingCall(voicehost.RejectRequest{
				DeviceID: deviceID, CallID: callID, StatusCode: 488,
			})
			return CallView{}, errors.Join(err, rejectErr)
		}
	}
	answer, err := s.gateway.AnswerIncomingCall(ctx, voicehost.AnswerRequest{
		DeviceID: deviceID, CallID: callID, SDP: media.PlainSDP(),
	})
	if err != nil {
		return CallView{}, err
	}
	if incomingSDP == "" || (answer.OfferSDP != "" && answer.OfferSDP != incomingSDP) {
		if err := s.attachInboundMedia(media, deviceID, answer.OfferSDP); err != nil {
			hangupErr := s.gateway.HangupCall(ctx, deviceID, callID)
			return CallView{}, errors.Join(err, hangupErr)
		}
	}
	if err := s.assignControl(call.view.CallID, reservation); err != nil {
		hangupErr := s.gateway.HangupCall(ctx, deviceID, callID)
		return CallView{}, errors.Join(err, hangupErr)
	}
	s.startMixedRecording(call, media)
	s.publish("call_claimed", call)
	return s.callView(callID, request.Lease), nil
}

func (s *Service) attachInboundMedia(media *MediaSession, deviceID, remoteSDP string) error {
	return media.attach(remoteSDP, s.preferG711Inbound != nil && s.preferG711Inbound(deviceID))
}

func (s *Service) Reject(request ControlRequest) error {
	call, _, reservation, err := s.claimIncomingWithMedia(request, true)
	if err != nil {
		return err
	}
	defer s.releaseIncomingClaim(call)
	defer s.releaseMediaReservation(reservation)
	var pendingMediaDrop bool
	s.mu.Lock()
	if current := s.calls[request.CallID]; current != call || call.terminal {
		s.mu.Unlock()
		return errActiveCallNotFound
	}
	// A reject with no media left is still a reject: the call is dropped at the
	// modem, nothing needs an audio path.
	if reservation != nil {
		pendingMediaDrop, err = s.bindMediaLocked(request.CallID, reservation)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		call.owner, call.lease, call.mediaID = request.Owner, request.Lease, reservation.mediaID
		call.view.MediaID = reservation.mediaID
	}
	previousUserID := call.view.UserID
	call.userRejected = true
	if previousUserID == "" {
		call.view.UserID = request.Owner
		call.record.UserID = request.Owner
	}
	deviceID := call.view.DeviceID
	mediaID := call.mediaID
	s.mu.Unlock()
	s.resumePendingMediaDrop(mediaID, pendingMediaDrop)
	if err := s.gateway.RejectIncomingCall(voicehost.RejectRequest{
		DeviceID: deviceID, CallID: request.CallID, StatusCode: 486,
	}); err != nil {
		s.mu.Lock()
		if s.calls[request.CallID] == call && !call.terminal {
			call.userRejected = false
			call.view.UserID, call.record.UserID = previousUserID, previousUserID
		}
		s.mu.Unlock()
		return err
	}
	s.finishCall(voicehost.CallEvent{
		Type: "CallCanceled", DeviceID: deviceID, CallID: request.CallID,
		Reason: "local_reject", Time: time.Now(),
	})
	return nil
}

func (s *Service) Hangup(ctx context.Context, owner, callID, lease string) error {
	call, err := s.controlledCall(owner, callID, lease)
	if err != nil {
		if errors.Is(err, errActiveCallNotFound) {
			return nil
		}
		return err
	}
	s.mu.RLock()
	deviceID, resolvedCallID := call.view.DeviceID, call.view.CallID
	s.mu.RUnlock()
	if err := s.gateway.HangupCall(ctx, deviceID, resolvedCallID); err != nil {
		return err
	}
	// Native lookup can succeed the HTTP hangup without emitting CallEnded.
	s.finishCall(voicehost.CallEvent{
		Type: "CallEnded", DeviceID: deviceID, CallID: resolvedCallID,
		Reason: "local_hangup", Time: time.Now(),
	})
	return nil
}

func (s *Service) DTMF(owner, callID, lease, digit string) error {
	if !dtmfPattern.MatchString(digit) {
		return errors.New("phone: DTMF must be one of 0-9, * or #")
	}
	call, err := s.controlledCall(owner, callID, lease)
	if err != nil {
		return err
	}
	s.mu.RLock()
	status, deviceID, resolvedCallID := call.view.Status, call.view.DeviceID, call.view.CallID
	s.mu.RUnlock()
	if status != StatusConnected {
		return errors.New("phone: DTMF requires a connected call")
	}
	return s.gateway.SendCallDTMF(deviceID, resolvedCallID, digit)
}

func (s *Service) Hold(ctx context.Context, owner, callID, lease string) error {
	return s.setCallHold(ctx, owner, callID, lease, true)
}

func (s *Service) Resume(ctx context.Context, owner, callID, lease string) error {
	return s.setCallHold(ctx, owner, callID, lease, false)
}

func (s *Service) Switch(owner, callID, lease string) error {
	call, err := s.controlledCall(owner, callID, lease)
	if err != nil {
		return err
	}
	s.mu.RLock()
	deviceID, resolvedCallID := call.view.DeviceID, call.view.CallID
	s.mu.RUnlock()
	return s.gateway.SwitchCall(deviceID, resolvedCallID)
}

func (s *Service) setCallHold(ctx context.Context, owner, callID, lease string, hold bool) error {
	call, err := s.controlledCall(owner, callID, lease)
	if err != nil {
		return err
	}
	call.mediaRefresh.Lock()
	defer call.mediaRefresh.Unlock()
	s.mu.RLock()
	status, deviceID, resolvedCallID := call.view.Status, call.view.DeviceID, call.view.CallID
	shared := call.sharedGuest != nil
	s.mu.RUnlock()
	if shared {
		return ErrHoldUnavailable
	}
	if status != StatusConnected {
		return errors.New("phone: hold requires a connected call")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if hold {
		err = s.gateway.HoldCall(ctx, deviceID, resolvedCallID)
	} else {
		err = s.gateway.ResumeCall(ctx, deviceID, resolvedCallID)
	}
	if err != nil {
		return mapHoldError(err)
	}
	s.mu.Lock()
	if current := s.calls[resolvedCallID]; current != nil && !current.terminal {
		current.view.Held = hold
	}
	s.mu.Unlock()
	return nil
}

func (s *Service) claimIncoming(request ControlRequest) (*activeCall, *MediaSession, *mediaReservation, error) {
	return s.claimIncomingWithMedia(request, false)
}

// claimIncomingWithMedia claims a pending inbound call. When allowMissingMedia
// is set, a browser whose own media session was already released (the previous
// call ended and took it with it) can still reject the waiting call: rejecting
// needs no audio path, only the right to hang it up.
func (s *Service) claimIncomingWithMedia(request ControlRequest, allowMissingMedia bool) (*activeCall, *MediaSession, *mediaReservation, error) {
	media, reservation, err := s.reserveControlledMedia(request.Owner, request.MediaID, request.Lease)
	if err != nil {
		if !allowMissingMedia {
			return nil, nil, nil, err
		}
		return s.claimIncomingWithoutMedia(request, err)
	}
	call, err := s.markIncomingClaim(request)
	if err != nil {
		s.releaseMediaReservation(reservation)
		return nil, nil, nil, err
	}
	return call, media, reservation, nil
}

func (s *Service) markIncomingClaim(request ControlRequest) (*activeCall, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call := s.calls[request.CallID]
	if call == nil || call.terminal || !isPendingIncoming(call.view) || call.controlPending {
		return nil, ErrAccessDenied
	}
	if call.lease != "" && (!secureEqual(call.lease, request.Lease) || call.owner != request.Owner) {
		return nil, ErrAccessDenied
	}
	call.controlPending = true
	if call.autoAnswerTimer != nil {
		call.autoAnswerTimer.Stop()
		call.autoAnswerTimer = nil
	}
	return call, nil
}

// claimIncomingWithoutMedia handles the reject path when the caller's media is
// gone. It only applies to a call that no browser has bound yet; otherwise the
// original lease error stands and nobody can silently take over a controlled
// call.
func (s *Service) claimIncomingWithoutMedia(request ControlRequest, cause error) (*activeCall, *MediaSession, *mediaReservation, error) {
	s.mu.Lock()
	call := s.calls[request.CallID]
	if call == nil || call.terminal || !isPendingIncoming(call.view) || call.controlPending {
		s.mu.Unlock()
		return nil, nil, nil, ErrAccessDenied
	}
	if call.lease != "" {
		s.mu.Unlock()
		return nil, nil, nil, cause
	}
	call.controlPending = true
	if call.autoAnswerTimer != nil {
		call.autoAnswerTimer.Stop()
		call.autoAnswerTimer = nil
	}
	s.mu.Unlock()
	return call, nil, nil, nil
}

func (s *Service) releaseIncomingClaim(call *activeCall) {
	if call == nil {
		return
	}
	s.mu.Lock()
	if current := s.calls[call.view.CallID]; current == call {
		call.controlPending = false
	}
	s.mu.Unlock()
}

func (s *Service) controlledCall(owner, callID, lease string) (*activeCall, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	call := s.calls[strings.TrimSpace(callID)]
	if call == nil || call.terminal {
		return nil, errActiveCallNotFound
	}
	if call.owner != owner || !secureEqual(call.lease, lease) {
		// An unbound call (a ringing inbound call, or a waiting call the modem
		// accepted on its own) has no lease to compare against. Requiring one
		// turns "hang up the waiting call" into a permanent 403.
		if !call.unbound() {
			return nil, errors.New("phone: control lease does not own this call")
		}
	}
	return call, nil
}

func (s *Service) reserveDevice(deviceID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.deviceCalls[deviceID]; busy {
		return fmt.Errorf("phone: device %s %w", deviceID, ErrDeviceBusy)
	}
	s.deviceCalls[deviceID] = ""
	return nil
}

func (s *Service) releaseDeviceReservation(deviceID string) {
	s.mu.Lock()
	if s.deviceCalls[deviceID] == "" {
		delete(s.deviceCalls, deviceID)
	}
	s.mu.Unlock()
}

func (s *Service) assignControl(callID string, reservation *mediaReservation) error {
	s.mu.Lock()
	call := s.calls[callID]
	if call == nil || call.terminal {
		s.mu.Unlock()
		return errActiveCallNotFound
	}
	pendingMediaDrop, err := s.bindMediaLocked(callID, reservation)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	call.owner, call.lease, call.mediaID = reservation.media.Owner, reservation.media.Lease, reservation.mediaID
	if call.view.UserID == "" {
		call.view.UserID = reservation.media.Owner
		call.record.UserID = reservation.media.Owner
	}
	call.view.MediaID = reservation.mediaID
	s.mu.Unlock()
	s.resumePendingMediaDrop(reservation.mediaID, pendingMediaDrop)
	return nil
}

func mapHoldError(err error) error {
	if errors.Is(err, voicehost.ErrHoldNotAligned) {
		return ErrHoldUnavailable
	}
	return err
}

func (s *Service) iccid(deviceID string) string {
	if s.resolveICCID == nil {
		return ""
	}
	return strings.TrimSpace(s.resolveICCID(deviceID))
}
