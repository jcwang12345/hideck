package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/iniwex5/vowifi-go/engine/swu"
	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/iniwex5/vowifi-go/runtimehost/carrier"
	"github.com/iniwex5/vowifi-go/runtimehost/identity"
	"github.com/iniwex5/vowifi-go/runtimehost/messaging"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/api"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

type cloudSIMLine struct {
	DeviceID string `json:"device_id"`
	ICCID    string `json:"iccid"`
	MCC      string `json:"mcc"`
	MNC      string `json:"mnc"`
	IMEI     string `json:"imei,omitempty"`
}

type cloudSIMRuntime struct {
	hub      *terminal.Hub
	pool     *device.Pool
	lines    []cloudSIMLine
	profiles map[string]cloudSIMLine
	lineIDs  map[string]struct{}
	mu       sync.RWMutex
	sessions map[string]cloudSIMSession
	claims   cloudSIMClaims
	retries  *runtimehost.SubscriptionRetries
}

type cloudSIMSession struct {
	identity   terminal.SIMIdentity
	generation uint64
	instance   *runtimehost.Instance
}

type cloudSIMStartSchedule struct {
	mu   sync.Mutex
	next time.Time
}

func (s *cloudSIMStartSchedule) reserve(now time.Time) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	start := now
	if s.next.After(start) {
		start = s.next
	}
	s.next = start.Add(time.Second)
	return start
}

var (
	errCloudSIMCardChanged = errors.New("active SIM changed during the cloud session")
	errCloudSIMInUse       = errors.New("cloud SIM registration is still owned by another slot")
	errCloudSIMUnhealthy   = errors.New("cloud VoWiFi registration ended")
	errCloudSIMStop        = errors.New("cloud VoWiFi stop failed")
)

func loadCloudSIMRuntime(path string, hub *terminal.Hub) (*cloudSIMRuntime, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	lines, err := readCloudSIMLines(f)
	if err != nil {
		return nil, err
	}
	registered := make(map[string]bool)
	for _, info := range hub.List() {
		registered[info.ID] = true
	}
	ids := make(map[string]struct{}, len(lines))
	profiles := make(map[string]cloudSIMLine, len(lines))
	for _, line := range lines {
		terminalID, _, _ := terminal.ParseDeviceKey(line.DeviceID)
		if !registered[terminalID] {
			return nil, fmt.Errorf("cloud SIM terminal %q is not enrolled", terminalID)
		}
		ids[line.DeviceID] = struct{}{}
		profiles[line.ICCID] = line
	}
	return &cloudSIMRuntime{
		hub: hub, lines: lines, profiles: profiles, lineIDs: ids, sessions: make(map[string]cloudSIMSession),
		retries: runtimehost.NewSubscriptionRetries(),
	}, nil
}

func readCloudSIMLines(r io.Reader) ([]cloudSIMLine, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var lines []cloudSIMLine
	if err := dec.Decode(&lines); err != nil {
		return nil, errors.New("cloud SIM lines must be a JSON array of slot and carrier records")
	}
	if err := dec.Decode(new(any)); err != io.EOF || len(lines) == 0 {
		return nil, errors.New("expected one nonempty cloud SIM lines array")
	}
	devices, cards := make(map[string]bool), make(map[string]bool)
	for i := range lines {
		line := &lines[i]
		_, localID, ok := terminal.ParseDeviceKey(line.DeviceID)
		line.ICCID = db.CanonicalICCID(line.ICCID)
		card := terminal.SIMIdentity{ICCID: line.ICCID, IMSI: "00000"}
		if !ok || localID == "." || localID == ".." || card.Validate() != nil ||
			!cloudSIMDigits(line.MCC, 3, 3) || !cloudSIMDigits(line.MNC, 2, 3) ||
			(line.IMEI != "" && !cloudSIMDigits(line.IMEI, 15, 15)) {
			return nil, fmt.Errorf("invalid cloud SIM line at index %d", i)
		}
		if devices[line.DeviceID] || cards[line.ICCID] {
			return nil, fmt.Errorf("duplicate device or SIM at cloud SIM line index %d", i)
		}
		devices[line.DeviceID], cards[line.ICCID] = true, true
	}
	return lines, nil
}

func cloudSIMDigits(value string, minLength, maxLength int) bool {
	if len(value) < minLength || len(value) > maxLength {
		return false
	}
	return strings.IndexFunc(value, func(r rune) bool { return r < '0' || r > '9' }) < 0
}

func (r *cloudSIMRuntime) state(deviceID string) (api.CloudSIMVoiceState, bool) {
	r.mu.RLock()
	_, configured := r.lineIDs[deviceID]
	session := r.sessions[deviceID]
	r.mu.RUnlock()
	if !configured {
		return api.CloudSIMVoiceState{}, false
	}
	terminalID, _, _ := terminal.ParseDeviceKey(deviceID)
	if session.instance == nil || session.generation == 0 || r.hub.ConnectionGeneration(terminalID) != session.generation {
		return api.CloudSIMVoiceState{}, true
	}
	state := api.CloudSIMVoiceState{
		Runtime: session.instance.State(), Identity: session.identity, Generation: session.generation,
	}
	if service := session.instance.Service(); service != nil && state.Runtime.IMSReady {
		registration := service.StatusSnapshot()
		if registration.IsRegistered() {
			state.Number = db.NormalizePhoneContactNumberWithRegion(registration.AssociatedMSISDN, device.PhoneNumberRegionForIMSI(session.identity.IMSI))
		}
	}
	return state, true
}

func (r *cloudSIMRuntime) voiceInventory() map[string][]string {
	byTerminal := make(map[string][]string)
	for _, line := range r.lines {
		id, _, _ := terminal.ParseDeviceKey(line.DeviceID)
		byTerminal[id] = nil
	}
	for _, status := range r.hub.List() {
		if status.CloudSIM {
			byTerminal[status.ID] = nil
		}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for id := range r.sessions {
		terminalID, _, _ := terminal.ParseDeviceKey(id)
		byTerminal[terminalID] = append(byTerminal[terminalID], id)
	}
	return byTerminal
}

func (r *cloudSIMRuntime) run(ctx context.Context, voice *voicehost.Gateway) {
	runtimehost.SetLogger(slog.Default())
	var workers sync.WaitGroup
	terminals := make(map[string][]string)
	for _, enrolled := range r.hub.List() {
		if enrolled.CloudSIM {
			terminals[enrolled.ID] = nil
		}
	}
	for _, line := range r.lines {
		terminalID, localID, _ := terminal.ParseDeviceKey(line.DeviceID)
		terminals[terminalID] = append(terminals[terminalID], localID)
	}
	for terminalID, slots := range terminals {
		workers.Go(func() {
			r.runTerminal(ctx, voice, terminalID, slots)
		})
	}
	workers.Wait()
}

func (r *cloudSIMRuntime) runTerminal(ctx context.Context, voice *voicehost.Gateway, terminalID string, initial []string) {
	type worker struct {
		cancel   context.CancelFunc
		done     chan struct{}
		retiring bool
	}
	var group sync.WaitGroup
	defer group.Wait()
	schedule := &cloudSIMStartSchedule{}
	workers := make(map[string]worker)
	slots := initial
	for ctx.Err() == nil {
		generation := r.hub.ConnectionGeneration(terminalID)
		if generation != 0 {
			reported, err := r.hub.SIMSlots(ctx, terminalID, generation)
			var failure *terminal.SIMOperationError
			switch {
			case err == nil:
				slots = reported
			case errors.As(err, &failure) && failure.Status == http.StatusBadRequest:
				// Old clients do not implement sim.slots.
				slots = initial
			}
		}
		desired := make(map[string]bool, len(slots))
		for _, slot := range slots {
			desired[terminal.DeviceKey(terminalID, slot)] = true
		}
		for id, w := range workers {
			if !desired[id] && !w.retiring {
				w.cancel()
				w.retiring = true
				workers[id] = w
			}
			select {
			case <-w.done:
				if w.retiring {
					delete(workers, id)
				}
			default:
			}
		}
		r.mu.Lock()
		for id := range r.lineIDs {
			owner, _, _ := terminal.ParseDeviceKey(id)
			if owner == terminalID && !desired[id] {
				delete(r.lineIDs, id)
			}
		}
		for id := range desired {
			r.lineIDs[id] = struct{}{}
		}
		r.mu.Unlock()
		for _, slot := range slots {
			id := terminal.DeviceKey(terminalID, slot)
			if _, exists := workers[id]; exists {
				continue
			}
			slotCtx, cancel := context.WithCancel(ctx)
			w := worker{cancel: cancel, done: make(chan struct{})}
			workers[id] = w
			group.Go(func() {
				defer close(w.done)
				defer cancel()
				r.runLine(slotCtx, voice, id, terminalID, schedule)
			})
		}
		if !waitCloudSIM(ctx, 6*time.Second) {
			return
		}
	}
}

func (r *cloudSIMRuntime) resolveProfile(ctx context.Context, id string, generation uint64, card terminal.SIMIdentity) (identity.Profile, error) {
	return resolveCloudSIMProfile(id, card, r.profiles, func() (terminal.SIMProfile, error) {
		return r.hub.ReadSIMProfile(ctx, id, generation, card)
	})
}

func resolveCloudSIMProfile(id string, card terminal.SIMIdentity, known map[string]cloudSIMLine, read func() (terminal.SIMProfile, error)) (identity.Profile, error) {
	iccid := db.CanonicalICCID(card.ICCID)
	profile := identity.Profile{ICCID: iccid, IMSI: card.IMSI}
	if hint, ok := known[iccid]; ok && strings.HasPrefix(card.IMSI, hint.MCC+hint.MNC) {
		profile.MCC, profile.MNC = hint.MCC, hint.MNC
		if hint.DeviceID == id {
			profile.IMEI = hint.IMEI
		}
		return profile, nil
	}
	live, err := read()
	if err != nil {
		var failure *terminal.SIMOperationError
		if errors.As(err, &failure) && failure.Code == "identity_changed" {
			return identity.Profile{}, errCloudSIMCardChanged
		}
		return identity.Profile{}, err
	}
	if !sameCloudSIMIdentity(card, live.SIMIdentity) {
		return identity.Profile{}, errCloudSIMCardChanged
	}
	profile.MCC, profile.MNC = live.MCC, live.MNC
	return profile, nil
}

// cloudSIMClaims spans all terminals, from startup through teardown. Reserve
// both identities so a duplicated subscription cannot start on two devices.
type cloudSIMClaims struct {
	mu    sync.Mutex
	cards map[string]bool
	imsis map[string]bool
}

func (c *cloudSIMClaims) acquire(card terminal.SIMIdentity) (release func(), ok bool) {
	iccid := db.CanonicalICCID(card.ICCID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cards[iccid] || c.imsis[card.IMSI] {
		return nil, false
	}
	if c.cards == nil {
		c.cards, c.imsis = make(map[string]bool), make(map[string]bool)
	}
	c.cards[iccid], c.imsis[card.IMSI] = true, true
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.cards, iccid)
		delete(c.imsis, card.IMSI)
	}, true
}

func (r *cloudSIMRuntime) runLine(ctx context.Context, voice *voicehost.Gateway, deviceID, terminalID string, schedule *cloudSIMStartSchedule) {
	for ctx.Err() == nil {
		generation := r.hub.ConnectionGeneration(terminalID)
		if generation == 0 {
			if !waitCloudSIM(ctx, 2*time.Second) {
				return
			}
			continue
		}
		// Pace registration attempts on each terminal, including after reconnect.
		if !waitCloudSIM(ctx, time.Until(schedule.reserve(time.Now()))) {
			return
		}
		if !r.hub.HasGeneration(terminalID, generation) {
			continue
		}
		err := r.runSession(ctx, voice, deviceID, terminalID, generation)
		if ctx.Err() != nil {
			return
		}
		if err != nil && !errors.Is(err, errCloudSIMInUse) {
			logger.Warn("云端 VoWiFi 线路已退出", "device", deviceID, "reason", err)
		}
		delay := 15 * time.Second
		if errors.Is(err, errCloudSIMCardChanged) || errors.Is(err, errCloudSIMInUse) {
			delay = 2 * time.Second
		}
		if errors.Is(err, errCloudSIMStop) || !waitCloudSIM(ctx, delay) {
			return
		}
	}
}

func (r *cloudSIMRuntime) runSession(ctx context.Context, voice *voicehost.Gateway, deviceID, terminalID string, generation uint64) (retErr error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	card, err := r.hub.ReadSIMIdentityGeneration(ctx, deviceID, generation)
	if err != nil {
		return err
	}
	profile, err := r.resolveProfile(ctx, deviceID, generation, card)
	if err != nil {
		return err
	}
	if carrier.IsVoWiFiBlockedMCC(profile.MCC) {
		return errors.New("cloud SIM carrier is blocked by policy")
	}
	release, ok := r.claims.acquire(card)
	if !ok {
		return errCloudSIMInUse
	}
	defer func() {
		if !errors.Is(retErr, errCloudSIMStop) {
			release()
		}
	}()
	provider, err := r.hub.NewSIMAKAProviderGeneration(ctx, deviceID, generation, card)
	if err != nil {
		return err
	}
	if r.pool != nil {
		smsCtx, stopSMSC := context.WithTimeout(ctx, 9*time.Second)
		center, smsErr := r.hub.ReadSIMSMSC(smsCtx, deviceID, generation, card)
		var failure *terminal.SIMOperationError
		if errors.As(smsErr, &failure) && failure.Code == "slot_busy" && waitCloudSIM(smsCtx, 250*time.Millisecond) {
			center, smsErr = r.hub.ReadSIMSMSC(smsCtx, deviceID, generation, card)
		}
		stopSMSC()
		if ctx.Err() != nil || !r.hub.HasGeneration(terminalID, generation) {
			return terminal.ErrOffline
		}
		if errors.As(smsErr, &failure) && failure.Code == "identity_changed" {
			return errCloudSIMCardChanged
		}
		if smsErr == nil {
			profile.SMSC = center.Address
		}
		logger.Info("云端 VoWiFi 读取卡内短信中心", "device", deviceID, "available", profile.SMSC != "", "err", smsErr)
	}
	prepared, err := identity.PrepareStart(identity.PrepareStartInput{
		DeviceID: deviceID, Profile: profile, IdentityProvider: provider,
	})
	if err != nil {
		var operation *terminal.SIMOperationError
		if errors.As(err, &operation) {
			return fmt.Errorf("cloud SIM ISIM identity read failed with terminal status %d", operation.Status)
		}
		if errors.Is(err, identity.ErrISIMUnavailable) {
			return errors.New("cloud SIM carrier requires an ISIM identity that the card did not provide")
		}
		return errors.New("cloud SIM identity could not prepare a carrier profile")
	}
	traceID := runtimehost.NewTraceID()
	proxies, err := device.ResolveCloudSIMVoiceProxies(ctx, deviceID, terminalID, profile.ICCID, profile.MCC, traceID)
	if err != nil {
		return errors.New("cloud SIM voice proxy policy is unavailable")
	}
	request := runtimehost.StartRequest{
		Mode: runtimehost.StartModeReader, DeviceID: deviceID, TraceID: traceID,
		Profile: profile, Prepared: &prepared, NetworkMode: "wifi", VoiceGateway: voice,
		SIM: runtimehost.NewReaderSIMAdapter(provider), Dataplane: runtimehost.DataplanePolicy{Mode: swu.DataplaneModeUserspace},
		ProxyCandidates: proxies, SubscriptionRetries: r.retries,
		ShouldRun: func() bool { return ctx.Err() == nil && r.hub.HasGeneration(terminalID, generation) },
	}
	if r.pool != nil {
		request.DeliveryStore, request.Dispatch = r.pool.VoWiFiMessaging()
	}
	inst, err := runtimehost.Start(ctx, request)
	if inst != nil {
		defer func() {
			r.mu.Lock()
			delete(r.sessions, deviceID)
			r.mu.Unlock()
			cancel()
			stopCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if inst.Stop(stopCtx) != nil {
				retErr = errCloudSIMStop
			}
		}()
	}
	if err != nil || inst == nil {
		return errors.New("cloud VoWiFi runtime could not start")
	}
	r.mu.Lock()
	r.sessions[deviceID] = cloudSIMSession{identity: card, generation: generation, instance: inst}
	r.mu.Unlock()
	ticks := time.NewTicker(12 * time.Second)
	defer ticks.Stop()
	busyReadCount := 0
	voiceReady := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticks.C:
			if !r.hub.HasGeneration(terminalID, generation) {
				return terminal.ErrOffline
			}
			state := inst.State()
			ready := state.TunnelReady && state.IMSReady
			if ready && !voiceReady {
				logger.Info("云端 VoWiFi IMS 注册已就绪", "device", deviceID)
			}
			voiceReady = ready
			if state.SessionState == "error" && state.LastError != "" {
				return errCloudSIMUnhealthy
			}
			if r.hub.ConnectionGeneration(terminalID) != generation {
				continue
			}
			err := verifyCloudSIMIdentity(ctx, card, func() (terminal.SIMIdentity, error) {
				return r.hub.ReadSIMIdentityGeneration(ctx, deviceID, generation)
			})
			if err != nil {
				var operation *terminal.SIMOperationError
				if errors.As(err, &operation) && operation.Code == "slot_busy" && busyReadCount < 2 {
					// An IMS refresh can briefly hold this slot while checking
					// the same pinned card. Keep the media path during the check.
					busyReadCount++
					continue
				}
				return err
			}
			busyReadCount = 0
		}
	}
}

func (r *cloudSIMRuntime) sendSMS(ctx context.Context, deviceID string, generation uint64, expected terminal.SIMIdentity, to, text string, opts smscodec.SubmitOptions) (messaging.SendOutcome, error) {
	r.mu.RLock()
	session := r.sessions[deviceID]
	r.mu.RUnlock()
	if r.pool == nil || session.instance == nil || generation == 0 || session.generation != generation {
		return messaging.SendOutcome{}, messaging.ErrSMSNotReady
	}
	if !sameCloudSIMIdentity(session.identity, expected) {
		return messaging.SendOutcome{}, device.ErrSMSSelectorMismatch
	}
	state := session.instance.State()
	if !state.TunnelReady || !state.IMSReady || !state.SMSMOReady {
		return messaging.SendOutcome{}, messaging.ErrSMSNotReady
	}
	live, err := r.hub.ReadSIMIdentityGeneration(ctx, deviceID, generation)
	if err != nil {
		return messaging.SendOutcome{}, err
	}
	if !sameCloudSIMIdentity(live, expected) {
		return messaging.SendOutcome{}, device.ErrSMSSelectorMismatch
	}
	if err := r.pool.AuthorizeTerminalSMS(ctx, live.ICCID, to, text, opts); err != nil {
		return messaging.SendOutcome{}, err
	}
	r.mu.RLock()
	current := r.sessions[deviceID]
	r.mu.RUnlock()
	terminalID, _, _ := terminal.ParseDeviceKey(deviceID)
	if current != session || !r.hub.HasGeneration(terminalID, generation) {
		return messaging.SendOutcome{}, messaging.ErrSMSNotReady
	}
	return session.instance.SendSMSWithOptions(ctx, to, text, messaging.SendOptions{Encoding: string(opts.Encoding)})
}

func sameCloudSIMIdentity(a, b terminal.SIMIdentity) bool {
	return db.CanonicalICCID(a.ICCID) == db.CanonicalICCID(b.ICCID) && a.IMSI == b.IMSI
}

func verifyCloudSIMIdentity(ctx context.Context, expected terminal.SIMIdentity, read func() (terminal.SIMIdentity, error)) error {
	live, err := read()
	var operation *terminal.SIMOperationError
	// A single failed modem read can precede recovery. Read again within this
	// check without releasing the live call or trusting a changed card or RF mode.
	retry := errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &operation) && (operation.Code == "device_unavailable" || operation.Code == "operation_timeout"))
	if retry && waitCloudSIM(ctx, 750*time.Millisecond) {
		live, err = read()
	}
	if err != nil {
		return err
	}
	if !sameCloudSIMIdentity(live, expected) {
		return errCloudSIMCardChanged
	}
	return nil
}

func waitCloudSIM(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

type cloudSIMVoiceGateway struct {
	*voicehost.Gateway
	server *api.Server
}

func (g cloudSIMVoiceGateway) BeginCall(ctx context.Context, req voicehost.BeginCallRequest) (voicehost.CallSnapshot, error) {
	if g.server.IsCloudSIMVoiceDevice(req.DeviceID) {
		if err := g.server.AuthorizeCloudSIMVoiceDial(ctx, req); err != nil {
			return voicehost.CallSnapshot{}, err
		}
	}
	return g.Gateway.BeginCall(ctx, req)
}
