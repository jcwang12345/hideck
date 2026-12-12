package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
	"golang.org/x/sync/singleflight"
)

const terminalResourceInventoryOperation = terminal.DeviceInventoryOperation
const terminalInventoryTTL = 8 * time.Second
const networkTerminalDirectVoiceEnv = "SKY_CARD_DIRECT_VOWIFI_TEST_TERMINALS"

type terminalDeviceResource struct {
	ID             string                            `json:"id"`
	Name           string                            `json:"name"`
	ICCID          string                            `json:"iccid"`
	IMSI           string                            `json:"imsi"`
	Number         string                            `json:"number"`
	Online         bool                              `json:"online"`
	Switching      bool                              `json:"switching"`
	VoiceBridge    bool                              `json:"voice_bridge"`
	PreferG711     bool                              `json:"prefer_g711"`
	VoiceReady     bool                              `json:"voice_ready"`
	Registering    bool                              `json:"registering"`
	Faulted        bool                              `json:"faulted"`
	Busy           bool                              `json:"busy"`
	PhoneMode      string                            `json:"phone_mode"`
	VoWiFiEnabled  bool                              `json:"vowifi_enabled"`
	VoWiFiActive   bool                              `json:"vowifi_active"`
	Backend        string                            `json:"backend"`
	Operator       string                            `json:"operator"`
	Interface      string                            `json:"interface"`
	Runtime        *voWiFiRuntimeDTO                 `json:"vowifi_runtime,omitempty"`
	Network        bool                              `json:"network_connected"`
	ProfileNumbers map[string]string                 `json:"profile_numbers,omitempty"`
	Cards          []resourcecatalog.CardObservation `json:"cards"`
}

type terminalInventorySnapshot struct {
	generation uint64
	readAt     time.Time
	devices    map[string]terminalDeviceResource
}

type terminalResourceCache struct {
	hub         *terminal.Hub
	mu          sync.RWMutex
	byTerminal  map[string]terminalInventorySnapshot
	refresh     singleflight.Group
	deviceLists terminalDeviceLists
}

func newTerminalResourceCache(hub *terminal.Hub) *terminalResourceCache {
	return &terminalResourceCache{hub: hub, byTerminal: make(map[string]terminalInventorySnapshot)}
}

func (c *terminalResourceCache) read(ctx context.Context, terminalID string) map[string]terminalDeviceResource {
	if c == nil {
		return nil
	}
	generation := c.hub.ConnectionGeneration(terminalID)
	if generation == 0 {
		return nil
	}
	c.mu.RLock()
	entry := c.byTerminal[terminalID]
	c.mu.RUnlock()
	if entry.generation == generation && time.Since(entry.readAt) < terminalInventoryTTL {
		return entry.devices
	}
	result := c.refresh.DoChan(terminalID, func() (any, error) {
		call, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		reply, err := c.hub.Call(call, terminalID, terminal.Request{Operation: terminalResourceInventoryOperation})
		if err != nil {
			return nil, err
		}
		var devices []terminalDeviceResource
		if reply.Status != http.StatusOK || json.Unmarshal(reply.Body, &devices) != nil || len(devices) > 128 {
			return nil, errors.New("invalid terminal resource inventory")
		}
		indexed := make(map[string]terminalDeviceResource, len(devices))
		for _, d := range devices {
			key := terminal.DeviceKey(terminalID, d.ID)
			if _, _, ok := terminal.ParseDeviceKey(key); !ok || indexed[key].ID != "" {
				return nil, errors.New("invalid or duplicate terminal device")
			}
			d.ID = key
			for i := range d.Cards {
				d.Cards[i].DeviceID = key
				d.Cards[i].StableContainerKey = cachedCardLocator(key, d.Cards[i].SlotID)
			}
			indexed[key] = d
		}
		if generation != c.hub.ConnectionGeneration(terminalID) {
			return nil, terminal.ErrOffline
		}
		c.mu.Lock()
		c.byTerminal[terminalID] = terminalInventorySnapshot{generation: generation, readAt: time.Now(), devices: indexed}
		c.mu.Unlock()
		return indexed, nil
	})
	select {
	case <-ctx.Done():
		return nil
	case refresh := <-result:
		if refresh.Err != nil || generation != c.hub.ConnectionGeneration(terminalID) {
			return nil
		}
		return refresh.Val.(map[string]terminalDeviceResource)
	}
}

func (c *terminalResourceCache) all(ctx context.Context) map[string]terminalDeviceResource {
	devices, _ := c.snapshot(ctx)
	return devices
}

// snapshot reports whether every connected terminal supplied an inventory.
// Routing may use partial results, but moving bindings requires a full view.
func (c *terminalResourceCache) snapshot(ctx context.Context) (map[string]terminalDeviceResource, bool) {
	return c.snapshotFiltered(ctx, nil)
}

func (c *terminalResourceCache) snapshotFiltered(ctx context.Context, skip func(terminal.Status) bool) (map[string]terminalDeviceResource, bool) {
	result := make(map[string]terminalDeviceResource)
	if c == nil {
		return result, true
	}
	complete := true
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, status := range c.hub.List() {
		if !status.Online || (skip != nil && skip(status)) {
			continue
		}
		wg.Go(func() {
			devices := c.read(ctx, status.ID)
			mu.Lock()
			defer mu.Unlock()
			if devices == nil {
				complete = false
				return
			}
			for id, d := range devices {
				result[id] = d
			}
		})
	}
	wg.Wait()
	return result, complete
}

func (s *Server) terminalDeviceResource(ctx context.Context, deviceID string) (terminalDeviceResource, bool) {
	terminalID, _, ok := terminal.ParseDeviceKey(deviceID)
	if !ok || s.terminalResources == nil {
		return terminalDeviceResource{}, false
	}
	d, ok := s.terminalResources.read(ctx, terminalID)[deviceID]
	return d, ok
}

func (s *Server) terminalResourceInventory(req terminal.Request) terminal.Reply {
	if s.pool == nil || req.DeviceID != "" || req.Query != "" || len(req.Params) != 0 || len(req.Body) != 0 {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	index, err := db.GetLearnedSIMPhoneNumberIndex()
	if err != nil {
		return terminal.Reply{Status: http.StatusServiceUnavailable}
	}
	devices := make([]terminalDeviceResource, 0)
	for _, w := range s.pool.GetAllWorkers() {
		if w == nil {
			continue
		}
		row := terminalDeviceResource{
			ID: w.ID, Name: strings.TrimSpace(w.Config.Name), Online: w.GetCachedHealthy(),
			Switching: s.pool.IsESIMSwitching(w.ID), ICCID: db.CanonicalICCID(w.CurrentICCID()), IMSI: strings.TrimSpace(w.GetCachedIMSI()),
		}
		if row.Name == "" {
			row.Name = w.ID
		}
		row.VoiceBridge = true
		row.PhoneMode, row.Backend = w.Config.PhoneMode, w.Config.DeviceBackend
		row.VoWiFiEnabled, row.VoWiFiActive = w.Config.VoWiFiEnabled, s.pool.IsVoWiFiActive(w.ID)
		row.Operator = device.DisplayOperatorName(w.GetCachedDeviceStatus(), row.VoWiFiActive)
		row.Runtime, row.Interface, row.Network = s.getVoWiFiRuntimeDTO(w.ID), w.Config.Interface, w.NetworkConnected()
		if row.PhoneMode == "" {
			row.PhoneMode = "wifi"
		}
		row.PreferG711 = s.pool.IsVoWiFiActive(w.ID) && strings.HasPrefix(row.IMSI, "310240")
		row.Number = learnedProfileNumber(index, row.ICCID, row.IMSI)
		row.Cards = cachedCardObservations(w, time.Now().UTC())
		row.ProfileNumbers = make(map[string]string)
		for _, card := range row.Cards {
			for _, profile := range card.Profiles {
				if number := learnedProfileNumber(index, profile.ICCID, profile.IMSI); number != "" {
					row.ProfileNumbers[db.CanonicalICCID(profile.ICCID)] = number
				}
			}
		}
		state, ok := s.pool.GetVoWiFiRuntimeState(w.ID)
		row.VoiceReady = s.pool.VoiceUsesProxy(w.ID)
		row.Registering = ok && !row.VoiceReady && (state.IMSState == "registering" || state.Phase == "registering")
		row.Faulted = ok && !row.VoiceReady && strings.TrimSpace(state.LastError) != "" && (state.IMSState == "failed" || state.SessionState == "error")
		row.Busy = (s.voiceGW != nil && s.voiceGW.ActiveCall(w.ID) != nil) ||
			(s.pool.IsNativeVoLTE(w.ID) && s.pool.NativeVoLTEController().ActiveCall(w.ID) != nil) ||
			(s.pool.IsModemVoice(w.ID) && s.pool.ModemVoiceController().ActiveCall(w.ID) != nil)
		devices = append(devices, row)
	}
	body, err := json.Marshal(devices)
	if err != nil || len(body) > maxTerminalBody {
		return terminal.Reply{Status: http.StatusInternalServerError}
	}
	return terminal.Reply{Status: http.StatusOK, Body: body}
}

func cachedCardObservations(worker *device.Worker, observedAt time.Time) []resourcecatalog.CardObservation {
	status := worker.GetCachedDeviceStatus()
	currentICCID := strings.TrimSpace(worker.CurrentICCID())
	currentIMSI := strings.TrimSpace(worker.GetCachedIMSI())
	physical := false
	if worker.EsimMgr != nil {
		groups := worker.EsimMgr.CachedProfileGroups()
		_, physical = worker.EsimMgr.CachedCardTypeEvidence()
		if len(groups) > 0 {
			result := make([]resourcecatalog.CardObservation, 0, len(groups))
			for _, group := range groups {
				slot := strings.TrimSpace(group.AIDHex)
				observation := resourcecatalog.CardObservation{
					StableContainerKey: cachedCardLocator(worker.ID, slot), DeviceID: worker.ID, SlotID: slot,
					CardPresent: true, EID: group.EID, ISDRAID: group.AIDHex,
					Profiles: make([]resourcecatalog.ProfileObservation, 0, len(group.Profiles)), ProfilesComplete: true, ObservedAt: observedAt,
				}
				for _, profile := range group.Profiles {
					active := profile.State == 1
					imsi := ""
					if currentICCID != "" {
						active = sameCardIdentity(profile.ICCID, currentICCID)
					}
					if sameCardIdentity(profile.ICCID, currentICCID) {
						imsi = currentIMSI
					}
					observation.Profiles = append(observation.Profiles, resourcecatalog.ProfileObservation{
						ICCID: profile.ICCID, AID: group.AIDHex, IMSI: imsi, Name: profile.Name,
						ServiceProviderName: profile.ServiceProviderName, Active: active,
					})
				}
				result = append(result, observation)
			}
			return result
		}
	}
	if !status.SimInserted && currentICCID == "" {
		return nil
	}
	observation := resourcecatalog.CardObservation{
		StableContainerKey: cachedCardLocator(worker.ID, "primary"), DeviceID: worker.ID, SlotID: "primary",
		CardPresent: true, PhysicalUICCConfirmed: physical, ObservedAt: observedAt,
	}
	if currentICCID != "" || currentIMSI != "" {
		observation.Profiles = []resourcecatalog.ProfileObservation{{ICCID: currentICCID, IMSI: currentIMSI, Active: true}}
		observation.ProfilesComplete = true
	}
	return []resourcecatalog.CardObservation{observation}
}

// Dial authorization uses the profile captured in the central dispatch lease.
func (s *Server) AuthorizeNetworkTerminalCall(ctx context.Context, req voicehost.BeginCallRequest) error {
	d, ok := s.terminalDeviceResource(ctx, req.DeviceID)
	if !ok || s.IsCloudSIMVoiceDevice(req.DeviceID) || !s.networkTerminalDialMatches(ctx, req, d) {
		return errors.New("远端设备未就绪或 SIM 号码已变化，请重新选择线路")
	}
	return s.pool.AuthorizeTerminalCall(ctx, req.Callee, d.ICCID, d.Number)
}

func (s *Server) networkTerminalDialMatches(ctx context.Context, req voicehost.BeginCallRequest, route terminalDeviceResource) bool {
	return route.Online && route.VoiceBridge && !route.Switching &&
		sameICCID(req.ExpectedICCID, route.ICCID) && route.Number != "" && route.Number == req.ExpectedSourceNumber &&
		s.uniqueNetworkTerminalSIM(ctx, req.DeviceID, route.ICCID)
}

func (s *Server) NetworkTerminalDevice(deviceID string) bool {
	_, _, ok := terminal.ParseDeviceKey(deviceID)
	if !ok || s.networkTerminals == nil {
		return false
	}
	return s.pool == nil || s.pool.GetWorker(deviceID) == nil
}

func (s *Server) ResolveVoiceICCID(deviceID string) string {
	if d, ok := s.terminalDeviceResource(context.Background(), deviceID); ok && s.NetworkTerminalDevice(deviceID) {
		return d.ICCID
	}
	return s.pool.CurrentICCIDForDevice(deviceID)
}

func (s *Server) ResolveVoicePhoneRegion(ctx context.Context, deviceID string) string {
	if state, configured := s.cloudSIMVoice(deviceID); configured {
		if region := device.PhoneNumberRegionForIMSI(state.Identity.IMSI); region != "" {
			return region
		}
	}
	if s.NetworkTerminalDevice(deviceID) {
		ctx, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		remote, _ := s.terminalDeviceResource(ctx, deviceID)
		return device.PhoneNumberRegionForIMSI(remote.IMSI)
	}
	return s.phoneNumberRegion(deviceID)
}

func (s *Server) PreferNetworkTerminalG711(deviceID string) bool {
	d, ok := s.terminalDeviceResource(context.Background(), deviceID)
	return ok && s.projectCloudSIMVoice(d).PreferG711
}

func (s *Server) VoiceUsesProxy(deviceID string) bool {
	if s.NetworkTerminalDevice(deviceID) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		route, ok := s.terminalDeviceResource(ctx, deviceID)
		if !ok {
			return false
		}
		if state, configured := s.cloudSIMVoice(deviceID); configured {
			return s.projectCloudSIMVoiceState(route, state).VoiceReady
		}
		return networkTerminalVoiceRouteAllowed(deviceID, route, os.Getenv(networkTerminalDirectVoiceEnv))
	}
	return s.pool.VoiceUsesProxy(deviceID)
}

func networkTerminalVoiceRouteAllowed(deviceID string, route terminalDeviceResource, directTestTerminals string) bool {
	if !route.VoiceReady || route.Runtime == nil {
		return false
	}
	if route.Runtime.ProxyID != "" {
		return true
	}
	terminalID, _, ok := terminal.ParseDeviceKey(deviceID)
	if !ok || !route.Runtime.TunnelReady || !route.Runtime.IMSReady {
		return false
	}
	for allowed := range strings.SplitSeq(directTestTerminals, ",") {
		if strings.TrimSpace(allowed) == terminalID {
			return true
		}
	}
	return false
}

func (s *Server) routingDevice(ctx context.Context, deviceID string) (terminalDeviceResource, bool) {
	if s.NetworkTerminalDevice(deviceID) {
		route, ok := s.terminalDeviceResource(ctx, deviceID)
		return s.projectCloudSIMVoice(route), ok
	}
	worker := s.pool.GetWorker(deviceID)
	if worker == nil {
		return terminalDeviceResource{}, false
	}
	state, hasState := s.pool.GetVoWiFiRuntimeState(deviceID)
	voiceReady := s.pool.VoiceUsesProxy(deviceID)
	return terminalDeviceResource{
		ICCID: worker.CurrentICCID(), IMSI: worker.GetCachedIMSI(), Online: worker.GetCachedHealthy(),
		VoiceReady: voiceReady, Switching: s.pool.IsESIMSwitching(deviceID), VoiceBridge: true,
		Registering: hasState && !voiceReady && (state.IMSState == "registering" || state.Phase == "registering"),
		Faulted:     hasState && !voiceReady && strings.TrimSpace(state.LastError) != "" && (state.IMSState == "failed" || state.SessionState == "error"),
		Busy:        s.voiceGW != nil && s.voiceGW.ActiveCall(deviceID) != nil,
	}, true
}

func (s *Server) learnedRoutingNumber(ctx context.Context, iccid string) (string, error) {
	number, err := db.GetLearnedPhoneNumberByICCID(iccid)
	if err != nil || number != "" || strings.TrimSpace(iccid) == "" {
		return number, err
	}
	for _, d := range s.terminalResources.all(ctx) {
		if d.Online && sameICCID(iccid, d.ICCID) {
			if number != "" {
				return "", nil
			}
			number = d.Number
		}
	}
	return number, nil
}

const terminalVoiceSwitch = "business.profile.switch"
const terminalVoiceReady = "business.voice.ready"
const terminalVoiceRestore = "business.profile.restore"

func (s *Server) terminalVoicePreparation(ctx context.Context, deviceID, operation, iccid, aid string) error {
	terminalID, localID, ok := terminal.ParseDeviceKey(deviceID)
	if !ok {
		return terminal.ErrOffline
	}
	reply, err := s.networkTerminals.Call(ctx, terminalID, terminal.Request{
		Operation: operation, DeviceID: localID, Params: map[string]string{"iccid": iccid, "aid": aid},
	})
	s.terminalResources.mu.Lock()
	delete(s.terminalResources.byTerminal, terminalID)
	s.terminalResources.mu.Unlock()
	if err != nil {
		return err
	}
	if reply.Status != http.StatusOK {
		return errors.New("远端终端未能完成切卡或语音注册")
	}
	return nil
}

func (s *Server) handleTerminalVoicePreparation(ctx context.Context, request terminal.Request) terminal.Reply {
	if s.pool == nil || s.pool.GetWorker(request.DeviceID) == nil {
		return terminal.Reply{Status: http.StatusNotFound}
	}
	var err error
	switch request.Operation {
	case terminalVoiceSwitch:
		err = s.pool.SwitchESIMProfileAndWait(ctx, request.DeviceID, request.Params["iccid"], request.Params["aid"])
	case terminalVoiceRestore:
		err = s.pool.SwitchESIMProfileAndWait(ctx, request.DeviceID, request.Params["iccid"], "")
		if err == nil {
			err = s.ensureCallRegistrationReady(ctx, request.DeviceID)
		}
	case terminalVoiceReady:
		err = s.ensureCallRegistrationReady(ctx, request.DeviceID)
	}
	if err != nil {
		return terminal.Reply{Status: http.StatusConflict}
	}
	return terminal.Reply{Status: http.StatusOK}
}

func (s *Server) uniqueNetworkTerminalSIM(ctx context.Context, deviceID, iccid string) bool {
	for _, worker := range s.pool.GetAllWorkers() {
		if worker != nil && worker.GetCachedHealthy() && sameICCID(worker.CurrentICCID(), iccid) {
			return false
		}
	}
	devices := s.terminalResources.all(ctx)
	if current, ok := devices[deviceID]; !ok || !current.Online || !sameICCID(current.ICCID, iccid) {
		return false
	}
	for id, d := range devices {
		if id != deviceID && d.Online && sameICCID(d.ICCID, iccid) {
			return false
		}
	}
	return true
}

// listNetworkTerminalDevices supplies cross-terminal business device pickers.
func (s *Server) listNetworkTerminalDevices(c *gin.Context) {
	items := make([]gin.H, 0)
	for id, remote := range s.terminalResources.all(c.Request.Context()) {
		remote = s.projectCloudSIMVoice(remote)
		if !remote.Online || !remote.VoiceBridge {
			continue
		}
		node, local, _ := terminal.ParseDeviceKey(id)
		items = append(items, gin.H{
			"id": id, "terminal_id": node, "local_device_id": local, "name": node + " / " + remote.Name,
			"healthy": true, "running": true, "network_connected": remote.Network,
			"phone_mode": remote.PhoneMode, "vowifi_active": remote.VoWiFiActive, "vowifi_enabled": remote.VoWiFiEnabled,
			"vowifi_runtime": remote.Runtime, "modem": gin.H{"iccid": remote.ICCID, "operator": remote.Operator},
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i]["id"].(string) < items[j]["id"].(string) })
	c.JSON(http.StatusOK, gin.H{"devices": items})
}
