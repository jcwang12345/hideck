package volte

import (
	"context"
	"errors"
	"strings"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/pkg/logger"
)

type VoiceBackend interface {
	SubscribeIncomingCalls(func(voicehost.IncomingCall)) func()
	SubscribeCallEvents(func(voicehost.CallEvent)) func()
	BeginCall(context.Context, voicehost.BeginCallRequest) (voicehost.CallSnapshot, error)
	ActiveCall(deviceID string) *voicehost.CallSnapshot
	AnswerIncomingCall(context.Context, voicehost.AnswerRequest) (voicehost.AnswerResult, error)
	RejectIncomingCall(voicehost.RejectRequest) error
	HangupCall(context.Context, string, string) error
	SendCallDTMF(string, string, string) error
	HoldCall(context.Context, string, string) error
	ResumeCall(context.Context, string, string) error
	SwitchCall(string, string) error
	StartCallCapture(string, string, string) error
	DeviceStatus(deviceID string) map[string]interface{}
}

type callMediaUpdater interface {
	UpdateCallMedia(string, string, string) error
}

var _ callMediaUpdater = (*Controller)(nil)

// callMediaAttacher opens an endpoint for a call that never negotiated one,
// such as a waiting call the modem activated on its own.
type callMediaAttacher interface {
	AttachCallMedia(deviceID, callID, sdp string) (string, error)
}

type Mux struct {
	Remote         VoiceBackend
	IsRemote       func(string) bool
	BeforeDial     func(context.Context, string, string) error
	VoiceUsesProxy func(string) bool
	IMS            VoiceBackend
	Native         VoiceBackend
	IsNative       func(deviceID string) bool
	Modem          VoiceBackend
	IsModem        func(deviceID string) bool
}

var ErrVoiceProxyRequired = errors.New("没有通过代理注册的通话线路")

func (m *Mux) checkVoiceProxy(deviceID string) error {
	if m.VoiceUsesProxy != nil && !m.VoiceUsesProxy(deviceID) {
		return ErrVoiceProxyRequired
	}
	return nil
}

func (m *Mux) checkCallProxy(deviceID, callID string) error {
	if m.VoiceUsesProxy != nil && (strings.HasPrefix(callID, "modemvoice-") || strings.HasPrefix(callID, "volte-")) {
		return ErrVoiceProxyRequired
	}
	return m.checkVoiceProxy(deviceID)
}

func (m *Mux) native(deviceID string) bool {
	if m == nil || m.IsNative == nil {
		return false
	}
	return m.IsNative(strings.TrimSpace(deviceID))
}

func (m *Mux) remote(deviceID string) bool {
	return m.Remote != nil && m.IsRemote != nil && m.IsRemote(deviceID)
}

func (m *Mux) pick(deviceID string) VoiceBackend {
	if m.remote(deviceID) {
		return m.Remote
	}
	if m.IsModem != nil && m.IsModem(deviceID) && m.Modem != nil {
		return m.Modem
	}
	if m.native(deviceID) && m.Native != nil {
		return m.Native
	}
	return m.IMS
}

// Existing calls retain their backend when a device's selected mode changes.
func (m *Mux) pickCall(deviceID, callID string) VoiceBackend {
	if m.remote(deviceID) {
		return m.Remote
	}
	if strings.HasPrefix(callID, "modemvoice-") && m.Modem != nil {
		return m.Modem
	}
	if strings.HasPrefix(callID, "volte-") && m.Native != nil {
		return m.Native
	}
	if m.IsModem != nil && m.IsModem(deviceID) {
		return m.IMS
	}
	return m.pick(deviceID)
}

func (m *Mux) SubscribeIncomingCalls(handler func(voicehost.IncomingCall)) func() {
	guarded := func(call voicehost.IncomingCall) {
		if err := m.checkCallProxy(call.DeviceID, call.CallID); err != nil {
			logger.Warn("来电未转发：通话代理检查失败", "device_id", call.DeviceID, "err", err,
				"native_id_prefix", strings.HasPrefix(call.CallID, "volte-") || strings.HasPrefix(call.CallID, "modemvoice-"))
			return
		}
		handler(call)
	}
	var unsubs []func()
	if m != nil && m.Remote != nil {
		unsubs = append(unsubs, m.Remote.SubscribeIncomingCalls(func(call voicehost.IncomingCall) {
			if m.IsRemote == nil || m.IsRemote(call.DeviceID) {
				guarded(call)
			}
		}))
	}
	if m != nil && m.Modem != nil {
		unsubs = append(unsubs, m.Modem.SubscribeIncomingCalls(guarded))
	}
	if m != nil && m.IMS != nil {
		unsubs = append(unsubs, m.IMS.SubscribeIncomingCalls(guarded))
	}
	if m != nil && m.Native != nil {
		unsubs = append(unsubs, m.Native.SubscribeIncomingCalls(guarded))
	}
	return func() {
		for _, u := range unsubs {
			if u != nil {
				u()
			}
		}
	}
}

func (m *Mux) SubscribeCallEvents(handler func(voicehost.CallEvent)) func() {
	var unsubs []func()
	if m != nil && m.Remote != nil {
		unsubs = append(unsubs, m.Remote.SubscribeCallEvents(func(event voicehost.CallEvent) {
			if m.IsRemote == nil || m.IsRemote(event.DeviceID) {
				handler(event)
			}
		}))
	}
	if m != nil && m.Modem != nil {
		unsubs = append(unsubs, m.Modem.SubscribeCallEvents(handler))
	}
	if m != nil && m.IMS != nil {
		unsubs = append(unsubs, m.IMS.SubscribeCallEvents(handler))
	}
	if m != nil && m.Native != nil {
		unsubs = append(unsubs, m.Native.SubscribeCallEvents(handler))
	}
	return func() {
		for _, u := range unsubs {
			if u != nil {
				u()
			}
		}
	}
}

func (m *Mux) BeginCall(ctx context.Context, request voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	if err := m.checkVoiceProxy(request.DeviceID); err != nil {
		return voicehost.CallSnapshot{}, err
	}
	if m.BeforeDial != nil && !m.remote(request.DeviceID) {
		if err := m.BeforeDial(ctx, request.DeviceID, request.Callee); err != nil {
			return voicehost.CallSnapshot{}, err
		}
	}
	if err := m.checkVoiceProxy(request.DeviceID); err != nil {
		return voicehost.CallSnapshot{}, err
	}
	return m.pick(request.DeviceID).BeginCall(ctx, request)
}

func (m *Mux) ActiveCall(deviceID string) *voicehost.CallSnapshot {
	if m.Modem != nil && !m.remote(deviceID) {
		if call := m.Modem.ActiveCall(deviceID); call != nil {
			return call
		}
	}
	return m.pick(deviceID).ActiveCall(deviceID)
}

func (m *Mux) AnswerIncomingCall(ctx context.Context, request voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	if err := m.checkCallProxy(request.DeviceID, request.CallID); err != nil {
		return voicehost.AnswerResult{}, err
	}
	return m.pickCall(request.DeviceID, request.CallID).AnswerIncomingCall(ctx, request)
}

func (m *Mux) RejectIncomingCall(request voicehost.RejectRequest) error {
	return m.pickCall(request.DeviceID, request.CallID).RejectIncomingCall(request)
}

func (m *Mux) HangupCall(ctx context.Context, deviceID, callID string) error {
	return m.pickCall(deviceID, callID).HangupCall(ctx, deviceID, callID)
}

func (m *Mux) SendCallDTMF(deviceID, callID, digit string) error {
	return m.pickCall(deviceID, callID).SendCallDTMF(deviceID, callID, digit)
}

func (m *Mux) HoldCall(ctx context.Context, deviceID, callID string) error {
	return m.pickCall(deviceID, callID).HoldCall(ctx, deviceID, callID)
}

func (m *Mux) ResumeCall(ctx context.Context, deviceID, callID string) error {
	return m.pickCall(deviceID, callID).ResumeCall(ctx, deviceID, callID)
}

func (m *Mux) SwitchCall(deviceID, callID string) error {
	return m.pickCall(deviceID, callID).SwitchCall(deviceID, callID)
}

func (m *Mux) StartCallCapture(deviceID, callID, basePath string) error {
	return m.pickCall(deviceID, callID).StartCallCapture(deviceID, callID, basePath)
}

func (m *Mux) DeviceStatus(deviceID string) map[string]interface{} {
	backend := m.pick(deviceID)
	if backend == nil {
		return map[string]interface{}{"device_id": deviceID, "ready": false}
	}
	return backend.DeviceStatus(deviceID)
}

func (m *Mux) UpdateCallMedia(deviceID, callID, sdp string) error {
	if backend, ok := m.pickCall(deviceID, callID).(callMediaUpdater); ok {
		return backend.UpdateCallMedia(deviceID, callID, sdp)
	}
	// Backends without explicit updates retain their existing media recovery path.
	return nil
}

// AttachCallMedia delegates to the backend that owns the call. Backends that
// cannot open an endpoint report an empty offer so the phone service keeps its
// existing error instead of binding audio to nothing.
func (m *Mux) AttachCallMedia(deviceID, callID, sdp string) (string, error) {
	if err := m.checkCallProxy(deviceID, callID); err != nil {
		return "", err
	}
	if backend, ok := m.pickCall(deviceID, callID).(callMediaAttacher); ok {
		return backend.AttachCallMedia(deviceID, callID, sdp)
	}
	return "", nil
}
