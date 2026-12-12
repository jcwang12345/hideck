package api

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost"
	"github.com/iniwex5/vowifi-go/runtimehost/messaging"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/modem"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

var errCloudSIMFixedProfile = errors.New("云端 VoWiFi 线路只支持当前启用的 SIM Profile")
var errCloudSIMVoiceUnavailable = errors.New("云端 VoWiFi 线路未就绪或 SIM 已变更")

// CloudSIMVoiceState binds the cloud runtime to its original terminal and SIM.
type CloudSIMVoiceState struct {
	Runtime    runtimehost.State
	Identity   terminal.SIMIdentity
	Generation uint64
	Number     string
}

// SetCloudSIMVoiceState configures cloud-backed phone routing before serving.
// The callback reports configured=true even when the line is offline.
func (s *Server) SetCloudSIMVoiceState(state func(string) (CloudSIMVoiceState, bool)) {
	s.cloudSIMVoiceState = state
}

func (s *Server) SetCloudSIMVoiceInventory(inventory func() map[string][]string) {
	s.cloudSIMVoiceInventory = inventory
}

type CloudSIMSMSSender func(context.Context, string, uint64, terminal.SIMIdentity, string, string, smscodec.SubmitOptions) (messaging.SendOutcome, error)

func (s *Server) SetCloudSIMSMSSender(send CloudSIMSMSSender) {
	s.cloudSIMSMSSend = send
}

func (s *Server) IsCloudSIMVoiceDevice(deviceID string) bool {
	_, ok := s.cloudSIMVoice(deviceID)
	return ok
}

func (s *Server) cloudSIMVoice(deviceID string) (CloudSIMVoiceState, bool) {
	if s == nil || s.cloudSIMVoiceState == nil || !s.NetworkTerminalDevice(deviceID) {
		return CloudSIMVoiceState{}, false
	}
	return s.cloudSIMVoiceState(deviceID)
}

func (s *Server) projectCloudSIMVoice(route terminalDeviceResource) terminalDeviceResource {
	state, configured := s.cloudSIMVoice(route.ID)
	if !configured {
		return route
	}
	return s.projectCloudSIMVoiceState(route, state)
}

// projectCloudSIMDeviceView keeps terminal hardware fields in the management
// response while showing the cloud runtime for the same reported SIM.
func (s *Server) projectCloudSIMDeviceView(id string, generation uint64, view map[string]json.RawMessage, detail bool, inventory map[string]terminalDeviceResource) {
	state, configured := s.cloudSIMVoice(id)
	if !configured {
		return
	}

	var reported struct {
		ICCID string `json:"iccid"`
		IMSI  string `json:"imsi"`
	}
	var present, online *bool
	_ = json.Unmarshal(view["modem"], &reported)
	_ = json.Unmarshal(view["physical_present"], &present)
	_ = json.Unmarshal(view["control_online"], &online)
	route := terminalDeviceResource{ID: id}
	if generation != 0 && generation == state.Generation && sameICCID(reported.ICCID, state.Identity.ICCID) &&
		(reported.IMSI == "" || reported.IMSI == state.Identity.IMSI) &&
		(present == nil || *present) && (online == nil || *online) {
		if current, ok := inventory[id]; ok {
			route = current
		}
	}
	projected := s.projectCloudSIMVoiceState(route, state)
	view["phone_mode"], _ = json.Marshal(projected.PhoneMode)
	view["vowifi_enabled"], _ = json.Marshal(projected.VoWiFiEnabled)
	view["vowifi_active"], _ = json.Marshal(projected.VoWiFiActive)
	delete(view, "vowifi_health")
	delete(view, "vowifi_runtime")
	if projected.Runtime != nil {
		view["vowifi_runtime"], _ = json.Marshal(projected.Runtime)
	}
	if detail && projected.Number != "" {
		view["local_phone"], _ = json.Marshal(projected.Number)
	}
}

func (s *Server) projectCloudSIMVoiceState(route terminalDeviceResource, state CloudSIMVoiceState) terminalDeviceResource {
	route.PhoneMode = "wifi"
	route.VoiceBridge = true
	route.VoWiFiEnabled = true
	route.VoWiFiActive, route.VoiceReady, route.PreferG711 = false, false, false
	route.Registering, route.Faulted = false, false
	route.Busy = s.voiceGW != nil && s.voiceGW.ActiveCall(route.ID) != nil
	route.Runtime = nil
	terminalID, _, _ := terminal.ParseDeviceKey(route.ID)
	if !route.Online || route.Switching || state.Generation == 0 || s.networkTerminals.ConnectionGeneration(terminalID) != state.Generation {
		return route
	}

	runtime := state.Runtime
	if state.Identity.Validate() != nil || db.CanonicalICCID(state.Identity.ICCID) != db.CanonicalICCID(route.ICCID) ||
		state.Identity.IMSI != route.IMSI {
		return route
	}
	if runtime.IMSReady && resourcecatalog.ValidE164(state.Number) {
		route.Number = state.Number
	}
	if runtime.DeviceID == "" {
		runtime.DeviceID = route.ID
	}
	route.Runtime = runtimeStateSnapshotToDTO(runtime, modem.DeviceStatus{ICCID: state.Identity.ICCID, IMSI: state.Identity.IMSI})
	route.VoWiFiActive = runtime.TunnelReady
	if route.Runtime != nil {
		route.VoiceReady = runtime.TunnelReady && runtime.IMSReady
		route.VoiceReady = networkTerminalVoiceRouteAllowed(route.ID, route, os.Getenv(networkTerminalDirectVoiceEnv))
	}
	route.PreferG711 = route.VoiceReady && strings.HasPrefix(route.IMSI, "310240")
	route.Registering = !route.VoiceReady && (runtime.IMSState == "registering" || runtime.Phase == "registering")
	route.Faulted = !route.VoiceReady && strings.TrimSpace(runtime.LastError) != "" && (runtime.IMSState == "failed" || runtime.SessionState == "error")
	return route
}

// AuthorizeCloudSIMVoiceDial verifies the live SIM still owns the cloud IMS
// registration before charging the shared outbound quota.
func (s *Server) AuthorizeCloudSIMVoiceDial(ctx context.Context, req voicehost.BeginCallRequest) error {
	state, configured := s.cloudSIMVoice(req.DeviceID)
	if !configured || s.pool == nil {
		return errCloudSIMVoiceUnavailable
	}
	route, ok := s.terminalDeviceResource(ctx, req.DeviceID)
	if !ok {
		return errCloudSIMVoiceUnavailable
	}
	projected := s.projectCloudSIMVoiceState(route, state)
	if !projected.VoiceReady || !s.networkTerminalDialMatches(ctx, req, projected) {
		return errCloudSIMVoiceUnavailable
	}
	live, err := s.readCloudSIMDialIdentity(ctx, req.DeviceID, state.Generation)
	if err != nil || db.CanonicalICCID(live.ICCID) != db.CanonicalICCID(state.Identity.ICCID) || live.IMSI != state.Identity.IMSI {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			var operation *terminal.SIMOperationError
			code := ""
			if errors.As(err, &operation) {
				code = operation.Code
			}
			logger.Warn("云端外呼实时读卡失败", "device", req.DeviceID, "code", code, "err", err)
		}
		return errCloudSIMVoiceUnavailable
	}
	current, configured := s.cloudSIMVoice(req.DeviceID)
	if !configured || current.Identity != state.Identity || current.Generation != state.Generation {
		return errCloudSIMVoiceUnavailable
	}
	finalRoute := s.projectCloudSIMVoiceState(route, current)
	if !finalRoute.VoiceReady || finalRoute.Number != projected.Number {
		return errCloudSIMVoiceUnavailable
	}
	return s.pool.AuthorizeTerminalCall(ctx, req.Callee, finalRoute.ICCID, finalRoute.Number)
}

func (s *Server) readCloudSIMDialIdentity(ctx context.Context, deviceID string, generation uint64) (terminal.SIMIdentity, error) {
	card, err := s.networkTerminals.ReadSIMIdentityGeneration(ctx, deviceID, generation)
	for _, delay := range []time.Duration{150 * time.Millisecond, 350 * time.Millisecond, 700 * time.Millisecond} {
		var operation *terminal.SIMOperationError
		retry := errors.Is(err, terminal.ErrBusy)
		if errors.As(err, &operation) {
			switch operation.Code {
			case "slot_busy", "device_unavailable", "operation_timeout":
				retry = true
			}
		}
		if !retry {
			break
		}
		// Retry transient modem reads on the original terminal generation before
		// checking identity or charging quota.
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return terminal.SIMIdentity{}, ctx.Err()
		case <-timer.C:
		}
		card, err = s.networkTerminals.ReadSIMIdentityGeneration(ctx, deviceID, generation)
	}
	return card, err
}

func (s *Server) waitCloudSIMVoiceReady(ctx context.Context, deviceID string) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		route, ok := s.routingDevice(ctx, deviceID)
		if !ok || !route.Online || route.Switching || route.Faulted {
			return errCloudSIMVoiceUnavailable
		}
		if route.VoiceReady {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}
