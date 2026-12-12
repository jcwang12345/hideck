package api

import (
	"context"

	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/terminal"
)

func (s *Server) qualityCallOccupancy(ctx context.Context) (occupied, usable int) {
	if s.phone == nil {
		return 0, 0
	}
	// Cloud SIMs carry voice on the center. A card management RPC timeout
	// must not invalidate the center's authoritative IMS and call state.
	var cloudVoice map[string][]string
	if s.cloudSIMVoiceInventory != nil {
		cloudVoice = s.cloudSIMVoiceInventory()
	}
	remote, _ := s.terminalResources.snapshotFiltered(ctx, func(status terminal.Status) bool {
		_, managed := cloudVoice[status.ID]
		return managed && (s.terminalCenterOnly || status.CloudSIM)
	})
	// An unavailable terminal contributes no unverified capacity. Active calls
	// from the server are still counted below even if their terminal did not reply.
	active := make(map[string]bool)
	for _, call := range s.phone.Active("") {
		if call.DeviceID != "" {
			active[call.DeviceID] = true
		}
	}
	cards := make(map[string]bool)
	observe := func(id, iccid string, ready, busy bool) {
		busy = busy || active[id]
		delete(active, id)
		if !ready && !busy {
			return
		}
		key := db.CanonicalICCID(iccid)
		if key == "" {
			if !busy {
				return
			}
			key = "device:" + id
		}
		cards[key] = cards[key] || busy
	}
	for id, device := range remote {
		route := s.projectCloudSIMVoice(device)
		observe(id, route.ICCID, route.Online && route.VoiceBridge && route.VoiceReady && !route.Switching, route.Online && route.Busy)
	}
	for _, ids := range cloudVoice {
		for _, id := range ids {
			if _, seen := remote[id]; seen {
				continue
			}
			state, configured := s.cloudSIMVoice(id)
			if !configured || state.Generation == 0 {
				continue
			}
			route := s.projectCloudSIMVoiceState(terminalDeviceResource{ID: id, ICCID: state.Identity.ICCID,
				IMSI: state.Identity.IMSI, Online: true}, state)
			observe(id, route.ICCID, route.VoiceReady, route.Busy)
		}
	}
	if s.pool != nil && !s.terminalCenterOnly {
		for _, worker := range s.pool.GetAllWorkers() {
			if worker == nil || !worker.GetCachedHealthy() {
				continue
			}
			id := worker.ID
			ready := s.pool.VoiceUsesProxy(id)
			busy := s.voiceGW != nil && s.voiceGW.ActiveCall(id) != nil
			if s.pool.IsNativeVoLTE(id) {
				ready = s.pool.NativeVoLTEStatus(id).Ready()
				if native := s.pool.NativeVoLTEController(); native != nil {
					busy = native.ActiveCall(id) != nil
				}
			} else if s.pool.IsModemVoice(id) {
				if modem := s.pool.ModemVoiceController(); modem != nil {
					ready, _ = modem.DeviceStatus(id)["ready"].(bool)
					busy = modem.ActiveCall(id) != nil
				}
			}
			observe(id, worker.CurrentICCID(), ready && !s.pool.IsESIMSwitching(id), busy)
		}
	}
	for _, busy := range cards {
		if busy {
			occupied++
		}
	}
	return occupied + len(active), len(cards) + len(active)
}
