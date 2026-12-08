package terminalvoice

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/internal/volte"
	"github.com/yibaiba/hideck/pkg/logger"
)

type centerCall struct {
	terminalID string
	generation uint64
	deviceID   string
	key        string
	callID     string
	relay      *relay
}

type streamEvent struct {
	id         string
	generation uint64
	event      terminal.Event
}

type Gateway struct {
	hub      *terminal.Hub
	route    func(context.Context, voicehost.BeginCallRequest) error
	mu       sync.Mutex
	byKey    map[string]*centerCall
	byCall   map[string]*centerCall
	incoming func(voicehost.IncomingCall)
	events   func(voicehost.CallEvent)
	queue    chan streamEvent
}

var _ volte.VoiceBackend = (*Gateway)(nil)

// Route checks the active card and authorizes the outbound attempt at the center.
func New(ctx context.Context, hub *terminal.Hub, route func(context.Context, voicehost.BeginCallRequest) error) *Gateway {
	g := &Gateway{
		hub: hub, route: route, byKey: make(map[string]*centerCall),
		byCall: make(map[string]*centerCall), queue: make(chan streamEvent, 256),
	}
	hub.SetStreamHandlers(func(id string, gen uint64, event terminal.Event) {
		select {
		case g.queue <- streamEvent{id, gen, event}:
		default:
			hub.Disconnect(id, gen)
		}
	}, g.receive, g.offline)
	go func() {
		for {
			select {
			case event := <-g.queue:
				g.onEvent(event)
			case <-ctx.Done():
				return
			}
		}
	}()
	return g
}

func (g *Gateway) SubscribeIncomingCalls(fn func(voicehost.IncomingCall)) func() {
	g.mu.Lock()
	g.incoming = fn
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.incoming = nil
	}
}

func (g *Gateway) SubscribeCallEvents(fn func(voicehost.CallEvent)) func() {
	g.mu.Lock()
	g.events = fn
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.events = nil
	}
}

func (g *Gateway) newCall(id string, gen uint64, deviceID, key string) (*centerCall, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !terminal.ValidMediaKey(key) || g.byKey[key] != nil || gen == 0 || gen != g.hub.ConnectionGeneration(id) {
		return nil, errors.New("terminal media unavailable")
	}
	r, err := newRelay(func(packet []byte) error { return g.hub.SendPacket(id, gen, key, packet) })
	if err != nil {
		return nil, err
	}
	call := &centerCall{terminalID: id, generation: gen, deviceID: deviceID, key: key, relay: r}
	g.byKey[key] = call
	return call, nil
}

func (g *Gateway) bind(call *centerCall, callID string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byKey[call.key] != call || g.byCall[callID] != nil {
		return false
	}
	call.callID = callID
	g.byCall[callID] = call
	return true
}

func (g *Gateway) forgetLocked(call *centerCall) {
	if g.byCall[call.callID] == call {
		delete(g.byCall, call.callID)
	}
	if g.byKey[call.key] == call {
		delete(g.byKey, call.key)
	}
	call.relay.close()
}

func (g *Gateway) forget(call *centerCall) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.forgetLocked(call)
}

func (g *Gateway) receive(id string, gen uint64, key string, packet []byte) {
	g.mu.Lock()
	call := g.byKey[key]
	g.mu.Unlock()
	if call != nil && call.terminalID == id && call.generation == gen {
		call.relay.receive(packet)
	}
}

func (g *Gateway) offline(id string, gen uint64) {
	g.mu.Lock()
	handler := g.events
	var closed []voicehost.CallEvent
	for _, call := range g.byKey {
		if call.terminalID == id && call.generation == gen {
			if call.callID != "" {
				closed = append(closed, voicehost.CallEvent{Type: "CallFailed", DeviceID: call.deviceID, CallID: call.callID, Reason: "terminal_offline", Time: time.Now()})
			}
			g.forgetLocked(call)
		}
	}
	g.mu.Unlock()
	if handler != nil {
		for _, event := range closed {
			handler(event)
		}
	}
}

func (g *Gateway) onEvent(msg streamEvent) {
	if !g.hub.HasGeneration(msg.id, msg.generation) {
		return
	}
	switch msg.event.Kind {
	case incomingKind:
		var incoming offer
		if json.Unmarshal(msg.event.Data, &incoming) != nil || incoming.Call.DeviceID == "" || incoming.Call.CallID == "" {
			return
		}
		deviceID := terminal.DeviceKey(msg.id, incoming.Call.DeviceID)
		callID := qualifiedCallID(msg.id, incoming.Call.CallID)
		g.mu.Lock()
		call, handler := g.byCall[callID], g.incoming
		g.mu.Unlock()
		if handler == nil {
			logger.Warn("中心来电处理器暂不可用", "device_id", deviceID)
			return
		}
		if call == nil {
			var err error
			call, err = g.newCall(msg.id, msg.generation, deviceID, incoming.Key)
			if err != nil {
				logger.Warn("中心来电无法创建媒体会话", "device_id", deviceID, "err", err)
				return
			}
			if !g.bind(call, callID) {
				g.forget(call)
				return
			}
		}
		if call.deviceID != deviceID || call.key != incoming.Key || call.generation != msg.generation {
			return
		}
		sdp, err := call.relay.describe(incoming.Call.OfferSDP, false)
		if err != nil {
			logger.Warn("中心来电媒体描述未通过校验", "device_id", deviceID, "err", err)
			return
		}
		incoming.Call.DeviceID, incoming.Call.CallID, incoming.Call.OfferSDP = deviceID, callID, sdp
		handler(incoming.Call)
	case lifecycleKind:
		var event voicehost.CallEvent
		if json.Unmarshal(msg.event.Data, &event) != nil || event.CallID == "" || event.DeviceID == "" {
			return
		}
		event.DeviceID = terminal.DeviceKey(msg.id, event.DeviceID)
		event.CallID = qualifiedCallID(msg.id, event.CallID)
		event.PCAPPath, event.AudioPath, event.RecordingError = "", "", ""
		g.mu.Lock()
		handler, call := g.events, g.byCall[event.CallID]
		g.mu.Unlock()
		if handler != nil {
			handler(event)
		}
		if ended(event.Type) && call != nil && call.generation == msg.generation {
			g.forget(call)
		}
	}
}

func (g *Gateway) rpc(ctx context.Context, id string, gen uint64, deviceID string, cmd command, result any) error {
	body, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	reply, err := g.hub.CallGeneration(ctx, id, gen, terminal.Request{Operation: operation, DeviceID: deviceID, Body: body})
	if err != nil {
		return err
	}
	if reply.Status != http.StatusOK {
		return errors.New("远端插卡终端未能完成电话操作")
	}
	if result != nil {
		return json.Unmarshal(reply.Body, result)
	}
	return nil
}

func (g *Gateway) BeginCall(ctx context.Context, req voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	var result voicehost.CallSnapshot
	id, deviceID, ok := terminal.ParseDeviceKey(req.DeviceID)
	if !ok {
		return result, terminal.ErrOffline
	}
	gen := g.hub.ConnectionGeneration(id)
	if gen == 0 {
		return result, terminal.ErrOffline
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return result, err
	}
	call, err := g.newCall(id, gen, req.DeviceID, hex.EncodeToString(random[:]))
	if err != nil {
		return result, err
	}
	if _, err = call.relay.describe(req.SDP, true); err != nil || req.SDP == "" {
		g.forget(call)
		return result, errors.New("invalid center RTP description")
	}
	err = g.route(ctx, req)
	if err == nil {
		err = g.rpc(ctx, id, gen, deviceID, command{Action: "begin", Key: call.key, SDP: req.SDP, Callee: req.Callee, ICCID: req.ExpectedICCID}, &result)
	}
	if err != nil {
		g.forget(call)
		return voicehost.CallSnapshot{}, err
	}
	remoteCallID := result.CallID
	result.CallID = qualifiedCallID(id, remoteCallID)
	result.DeviceID = req.DeviceID
	result.ClientSDP, err = call.relay.describe(result.ClientSDP, false)
	if err != nil || remoteCallID == "" || !g.bind(call, result.CallID) {
		g.forget(call)
		return voicehost.CallSnapshot{}, errors.New("invalid terminal call response")
	}
	return result, nil
}

func (g *Gateway) ActiveCall(fullDeviceID string) *voicehost.CallSnapshot {
	id, deviceID, ok := terminal.ParseDeviceKey(fullDeviceID)
	if !ok {
		return nil
	}
	gen := g.hub.ConnectionGeneration(id)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var result *voicehost.CallSnapshot
	if gen == 0 || g.rpc(ctx, id, gen, deviceID, command{Action: "active"}, &result) != nil || result == nil {
		return nil
	}
	result.CallID = qualifiedCallID(id, result.CallID)
	result.DeviceID = fullDeviceID
	g.mu.Lock()
	call := g.byCall[result.CallID]
	g.mu.Unlock()
	if call == nil || call.deviceID != fullDeviceID || call.generation != gen {
		return nil
	}
	sdp, err := call.relay.describe(result.ClientSDP, false)
	if err != nil {
		return nil
	}
	result.ClientSDP = sdp
	return result
}

func (g *Gateway) control(ctx context.Context, fullDeviceID, callID string, cmd command, result any) (*centerCall, error) {
	id, deviceID, ok := terminal.ParseDeviceKey(fullDeviceID)
	if !ok {
		return nil, terminal.ErrOffline
	}
	raw, err := localCallID(id, callID)
	if err != nil {
		return nil, err
	}
	g.mu.Lock()
	call := g.byCall[callID]
	g.mu.Unlock()
	if call == nil || call.deviceID != fullDeviceID {
		return nil, errors.New("terminal call unavailable")
	}
	cmd.CallID, cmd.Key = raw, call.key
	if _, err := call.relay.describe(cmd.SDP, true); err != nil {
		return nil, err
	}
	return call, g.rpc(ctx, id, call.generation, deviceID, cmd, result)
}

func (g *Gateway) AnswerIncomingCall(ctx context.Context, req voicehost.AnswerRequest) (voicehost.AnswerResult, error) {
	var result voicehost.AnswerResult
	call, err := g.control(ctx, req.DeviceID, req.CallID, command{Action: "answer", SDP: req.SDP}, &result)
	if err == nil {
		result.CallID = req.CallID
		result.OfferSDP, err = call.relay.describe(result.OfferSDP, false)
	}
	return result, err
}

func (g *Gateway) RejectIncomingCall(req voicehost.RejectRequest) error {
	return g.quick(req.DeviceID, req.CallID, command{Action: "reject", Status: req.StatusCode})
}

func (g *Gateway) HangupCall(ctx context.Context, deviceID, callID string) error {
	_, err := g.control(ctx, deviceID, callID, command{Action: "hangup"}, nil)
	return err
}

func (g *Gateway) HoldCall(ctx context.Context, deviceID, callID string) error {
	_, err := g.control(ctx, deviceID, callID, command{Action: "hold"}, nil)
	return err
}

func (g *Gateway) ResumeCall(ctx context.Context, deviceID, callID string) error {
	_, err := g.control(ctx, deviceID, callID, command{Action: "resume"}, nil)
	return err
}

func (g *Gateway) SendCallDTMF(deviceID, callID, digit string) error {
	return g.quick(deviceID, callID, command{Action: "dtmf", Digit: digit})
}

func (g *Gateway) SwitchCall(deviceID, callID string) error {
	return g.quick(deviceID, callID, command{Action: "switch"})
}

func (g *Gateway) UpdateCallMedia(deviceID, callID, sdp string) error {
	return g.quick(deviceID, callID, command{Action: "update", SDP: sdp})
}

func (g *Gateway) AttachCallMedia(deviceID, callID, sdp string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	var result string
	call, err := g.control(ctx, deviceID, callID, command{Action: "attach", SDP: sdp}, &result)
	if err != nil {
		return "", err
	}
	return call.relay.describe(result, false)
}

func (g *Gateway) quick(deviceID, callID string, cmd command) error {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_, err := g.control(ctx, deviceID, callID, cmd, nil)
	return err
}

// The central phone service owns mixed recordings; edge file paths are private.
func (g *Gateway) StartCallCapture(_, _, _ string) error { return errors.ErrUnsupported }

func (g *Gateway) DeviceStatus(deviceID string) map[string]interface{} {
	return map[string]interface{}{"device_id": deviceID, "active_call": g.ActiveCall(deviceID)}
}
