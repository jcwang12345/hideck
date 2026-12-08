package terminalvoice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/internal/volte"
	"github.com/yibaiba/hideck/pkg/logger"
)

type edgeCall struct {
	key, deviceID string
	relay         *relay
}

type edge struct {
	session *terminal.Session
	gateway *volte.Mux
	mu      sync.Mutex
	keys    map[string]*edgeCall
	calls   map[string]*edgeCall
}

func Connect(sessionCtx context.Context, session *terminal.Session, gateway *volte.Mux, guard func(context.Context, string, string) (func(), error), next terminal.Handler) terminal.Handler {
	e := &edge{session: session, gateway: gateway, keys: make(map[string]*edgeCall), calls: make(map[string]*edgeCall)}
	session.SetPacketHandler(func(key string, packet []byte) {
		e.mu.Lock()
		call := e.keys[key]
		e.mu.Unlock()
		if call != nil {
			call.relay.receive(packet)
		}
	})
	unsubscribeIncoming := gateway.SubscribeIncomingCalls(e.incoming)
	unsubscribeEvents := gateway.SubscribeCallEvents(e.lifecycle)
	context.AfterFunc(sessionCtx, func() {
		unsubscribeIncoming()
		unsubscribeEvents()
		e.mu.Lock()
		calls := e.calls
		for _, call := range e.keys {
			call.relay.close()
		}
		e.keys, e.calls = nil, nil
		e.mu.Unlock()
		for id, call := range calls {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = e.gateway.HangupCall(cleanup, call.deviceID, id)
			cancel()
		}
	})
	return func(ctx context.Context, request terminal.Request) terminal.Reply {
		if request.Operation != operation {
			return next(ctx, request)
		}
		var cmd command
		if request.DeviceID == "" || len(request.Body) > 32768 || json.Unmarshal(request.Body, &cmd) != nil {
			return reply(nil, errors.New("invalid voice request"))
		}
		if cmd.Action == "begin" {
			release, err := guard(ctx, request.DeviceID, cmd.ICCID)
			if err != nil {
				return reply(nil, err)
			}
			defer release()
			return e.begin(ctx, sessionCtx, request.DeviceID, cmd)
		}
		return e.control(ctx, request.DeviceID, cmd)
	}
}

func (e *edge) makeCall(key, deviceID string) (*edgeCall, error) {
	if !terminal.ValidMediaKey(key) {
		return nil, errors.New("invalid terminal media key")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.keys == nil || e.keys[key] != nil || len(e.keys) >= 128 {
		return nil, errors.New("terminal media unavailable")
	}
	media, err := newRelay(func(packet []byte) error { return e.session.SendPacket(key, packet) })
	if err != nil {
		return nil, err
	}
	call := &edgeCall{key: key, deviceID: deviceID, relay: media}
	e.keys[key] = call
	return call, nil
}

func (e *edge) forget(callID string, call *edgeCall) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.calls[callID] == call {
		delete(e.calls, callID)
	}
	delete(e.keys, call.key)
	call.relay.close()
}

func (e *edge) bind(id string, call *edgeCall) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.calls == nil || e.calls[id] != nil {
		return false
	}
	e.calls[id] = call
	return true
}

func (e *edge) lookup(id string) *edgeCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls[id]
}

func (e *edge) begin(ctx, sessionCtx context.Context, deviceID string, cmd command) terminal.Reply {
	call, err := e.makeCall(cmd.Key, deviceID)
	if err != nil {
		return reply(nil, err)
	}
	sdp, err := call.relay.describe(cmd.SDP, false)
	if err != nil || sdp == "" {
		e.forget("", call)
		return reply(nil, errors.New("invalid outgoing media"))
	}
	snapshot, err := e.gateway.BeginCall(ctx, voicehost.BeginCallRequest{
		DeviceID: deviceID, Callee: cmd.Callee, SDP: sdp, RuntimeContext: sessionCtx,
	})
	if err != nil {
		e.forget("", call)
		return reply(nil, err)
	}
	if err := ctx.Err(); err != nil {
		e.forget("", call)
		cleanupCtx, cancel := context.WithTimeout(sessionCtx, 3*time.Second)
		defer cancel()
		_ = e.gateway.HangupCall(cleanupCtx, deviceID, snapshot.CallID)
		return reply(nil, err)
	}
	if !e.bind(snapshot.CallID, call) {
		e.forget("", call)
		_ = e.gateway.HangupCall(ctx, deviceID, snapshot.CallID)
		return reply(nil, errors.New("terminal connection changed"))
	}
	if err := e.updateSnapshot(call, &snapshot); err != nil {
		e.forget(snapshot.CallID, call)
		_ = e.gateway.HangupCall(ctx, deviceID, snapshot.CallID)
		return reply(nil, err)
	}
	return reply(snapshot, nil)
}

// Retain the original SDP in the control reply. The center substitutes its own
// loopback port, and the edge relay uses the original port on the edge host.
func (e *edge) updateSnapshot(call *edgeCall, snapshot *voicehost.CallSnapshot) error {
	_, err := call.relay.describe(snapshot.ClientSDP, true)
	return err
}

func (e *edge) control(ctx context.Context, deviceID string, cmd command) terminal.Reply {
	if cmd.Action == "active" {
		snapshot := e.gateway.ActiveCall(deviceID)
		if snapshot == nil {
			return reply(nil, nil)
		}
		call := e.lookup(snapshot.CallID)
		if call == nil || call.deviceID != deviceID {
			return reply(nil, nil)
		}
		return reply(snapshot, e.updateSnapshot(call, snapshot))
	}
	call := e.lookup(cmd.CallID)
	if call == nil || call.deviceID != deviceID || (cmd.Key != "" && cmd.Key != call.key) {
		return reply(nil, errors.New("call unavailable"))
	}
	switch cmd.Action {
	case "answer", "attach", "update":
		sdp, err := call.relay.describe(cmd.SDP, false)
		if err != nil || sdp == "" {
			return reply(nil, errors.New("invalid incoming media"))
		}
		switch cmd.Action {
		case "answer":
			result, err := e.gateway.AnswerIncomingCall(ctx, voicehost.AnswerRequest{DeviceID: deviceID, CallID: cmd.CallID, SDP: sdp})
			if err == nil {
				_, err = call.relay.describe(result.OfferSDP, true)
			}
			return reply(result, err)
		case "attach":
			result, err := e.gateway.AttachCallMedia(deviceID, cmd.CallID, sdp)
			if err == nil {
				_, err = call.relay.describe(result, true)
			}
			return reply(result, err)
		default:
			return reply(nil, e.gateway.UpdateCallMedia(deviceID, cmd.CallID, sdp))
		}
	case "reject":
		return reply(nil, e.gateway.RejectIncomingCall(voicehost.RejectRequest{DeviceID: deviceID, CallID: cmd.CallID, StatusCode: cmd.Status}))
	case "hangup":
		return reply(nil, e.gateway.HangupCall(ctx, deviceID, cmd.CallID))
	case "dtmf":
		return reply(nil, e.gateway.SendCallDTMF(deviceID, cmd.CallID, cmd.Digit))
	case "hold":
		return reply(nil, e.gateway.HoldCall(ctx, deviceID, cmd.CallID))
	case "resume":
		return reply(nil, e.gateway.ResumeCall(ctx, deviceID, cmd.CallID))
	case "switch":
		return reply(nil, e.gateway.SwitchCall(deviceID, cmd.CallID))
	default:
		return reply(nil, errors.New("unsupported voice operation"))
	}
}

func (e *edge) incoming(incoming voicehost.IncomingCall) {
	call := e.lookup(incoming.CallID)
	if call == nil {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			logger.Warn("终端来电无法分配媒体标识", "device_id", incoming.DeviceID, "err", err)
			return
		}
		var err error
		call, err = e.makeCall(hex.EncodeToString(random[:]), incoming.DeviceID)
		if err != nil {
			logger.Warn("终端来电无法创建媒体会话", "device_id", incoming.DeviceID, "err", err)
			return
		}
		if !e.bind(incoming.CallID, call) {
			e.forget("", call)
			return
		}
	}
	if _, err := call.relay.describe(incoming.OfferSDP, true); err != nil {
		logger.Warn("终端来电媒体描述未通过校验", "device_id", incoming.DeviceID, "err", err,
			"audio_sections", strings.Count(incoming.OfferSDP, "m=audio "),
			"media_sections", strings.Count(incoming.OfferSDP, "\nm="),
			"feedback_profile", strings.Contains(incoming.OfferSDP, "RTP/AVPF"))
		return
	}
	if err := e.publish(incomingKind, offer{Key: call.key, Call: incoming}); err != nil {
		logger.Warn("终端来电事件上报失败", "device_id", incoming.DeviceID, "err", err)
		return
	}
	logger.Info("终端来电事件已上报", "device_id", incoming.DeviceID)
}

func (e *edge) lifecycle(event voicehost.CallEvent) {
	event.PCAPPath, event.AudioPath, event.RecordingError = "", "", ""
	if strings.TrimSpace(event.CallID) != "" {
		_ = e.publish(lifecycleKind, event)
	}
	if ended(event.Type) {
		// A backend can publish a failed call before BeginCall returns.
		time.AfterFunc(2*time.Second, func() {
			if call := e.lookup(event.CallID); call != nil {
				e.forget(event.CallID, call)
			}
		})
	}
}

func (e *edge) publish(kind string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return e.session.Publish(terminal.Event{Kind: kind, Data: data})
}
