package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
	"golang.org/x/sync/errgroup"
)

const (
	railWithPhone = "1"
	railIMEIOnly  = "imei"
)

func railIMEI(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if (len(value) == 14 || len(value) == 15) && strings.Trim(value, "0123456789") == "" {
			return value
		}
	}
	return ""
}

func (s *Server) addTerminalRailIdentities(ctx context.Context, terminalID string, body []byte, withPhone bool) []byte {
	var payload map[string]json.RawMessage
	var devices []map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil || json.Unmarshal(payload["devices"], &devices) != nil || len(devices) == 0 {
		return body
	}

	// Older agents omit the configured IMEI for an unplugged modem. Allow a
	// short lookup without delaying the device list when an agent is busy.
	ctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	var group errgroup.Group
	group.SetLimit(6)
	phones := make([]string, len(devices))
	if withPhone {
		group.Go(func() error {
			inventory := s.terminalResources.read(ctx, terminalID)
			if len(inventory) == 0 {
				return nil
			}
			index, _ := db.GetLearnedSIMPhoneNumberIndex()
			for i, row := range devices {
				var id string
				var modem deviceMgmtListModem
				var present, controlOnline *bool
				_ = json.Unmarshal(row["id"], &id)
				_ = json.Unmarshal(row["modem"], &modem)
				_ = json.Unmarshal(row["physical_present"], &present)
				_ = json.Unmarshal(row["control_online"], &controlOnline)
				d := inventory[id]
				if (present != nil && !*present) || (controlOnline != nil && !*controlOnline) ||
					!d.Online || d.Switching || !sameICCID(d.ICCID, modem.ICCID) {
					continue
				}
				phone := d.Number
				if !resourcecatalog.ValidE164(phone) {
					phone = learnedProfileNumber(index, modem.ICCID, d.IMSI)
				}
				phones[i] = phone
			}
			return nil
		})
	}
	imeis := make([]string, len(devices))
	for i, row := range devices {
		var modem deviceMgmtListModem
		var id, reportedIMEI string
		_ = json.Unmarshal(row["local_device_id"], &id)
		_ = json.Unmarshal(row["modem"], &modem)
		_ = json.Unmarshal(row["rail_imei"], &reportedIMEI)
		imeis[i] = railIMEI(modem.IMEI, reportedIMEI)
		if imeis[i] != "" || id == "" || ctx.Err() != nil {
			continue
		}
		group.Go(func() error {
			reply, err := s.networkTerminals.Call(ctx, terminalID, terminal.Request{
				Operation: "GET /devices/:device_id/config", DeviceID: id,
			})
			if err == nil && reply.Status == http.StatusOK {
				var configured struct {
					Config struct {
						IMEI string `json:"modem_imei"`
					} `json:"config"`
				}
				if json.Unmarshal(reply.Body, &configured) == nil {
					imeis[i] = railIMEI(configured.Config.IMEI)
				}
			}
			return nil
		})
	}
	_ = group.Wait()
	for i, imei := range imeis {
		if imei != "" {
			devices[i]["rail_imei"], _ = json.Marshal(imei)
		}
		delete(devices[i], "rail_phone")
		if phones[i] != "" {
			devices[i]["rail_phone"], _ = json.Marshal(phones[i])
		}
	}
	payload["devices"], _ = json.Marshal(devices)
	updated, _ := json.Marshal(payload)
	return updated
}
