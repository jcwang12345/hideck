package resourcecatalog

import (
	"context"
	"strings"
	"time"

	"gorm.io/gorm"
)

// ObservedNumberLocation couples a registered or detected number with the
// SIM identity currently read from an online device. An empty Number still
// participates in duplicate ICCID detection.
type ObservedNumberLocation struct {
	DeviceID string
	ICCID    string
	Number   string
	Card     CardObservation
}

// ReconcileNumberLocations moves the location of an existing catalogued line
// only when the same ICCID and number are seen together on one live device.
// The catalogue IDs, pool memberships and billing bindings are preserved.
func (s *Service) ReconcileNumberLocations(ctx context.Context, observedAt time.Time, locations []ObservedNumberLocation) error {
	byNumber := make(map[string]ObservedNumberLocation, len(locations))
	byICCID := make(map[string]int, len(locations))
	numberCounts := make(map[string]int, len(locations))
	for _, location := range locations {
		location.ICCID = canonicalVoiceICCID(location.ICCID)
		if location.DeviceID == "" || location.ICCID == "" {
			continue
		}
		byICCID[location.ICCID]++
		if ValidE164(location.Number) {
			numberCounts[location.Number]++
			byNumber[location.Number] = location
		}
	}
	numbers := make([]string, 0, len(byNumber))
	for number, location := range byNumber {
		if numberCounts[number] == 1 && byICCID[location.ICCID] == 1 {
			numbers = append(numbers, number)
		} else {
			delete(byNumber, number)
		}
	}
	if len(numbers) == 0 {
		return nil
	}

	type binding struct {
		Number, NumberID, ProfileID, CardID, DeviceID string
		ICCID                                         string `gorm:"column:iccid"`
		EID                                           string `gorm:"column:eid"`
		Present, Active                               bool
		LastObservedAt                                time.Time
	}
	return s.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var bindings []binding
		if err := tx.Table("resource_phone_numbers AS n").
			Select(`n.e164 AS number, n.id AS number_id, p.id AS profile_id, c.id AS card_id, p.iccid, c.eid,
				c.last_device_id AS device_id, p.present, p.active, c.last_observed_at`).
			Joins("JOIN resource_subscription_profiles p ON p.id = n.subscription_profile_id").
			Joins("JOIN resource_card_containers c ON c.id = p.card_container_id").
			Where("n.e164 IN ?", numbers).Scan(&bindings).Error; err != nil {
			return err
		}
		cards := make(map[string]int, len(bindings))
		for _, bound := range bindings {
			if canonicalVoiceICCID(bound.ICCID) == byNumber[bound.Number].ICCID {
				cards[bound.CardID]++
			}
		}
		for _, bound := range bindings {
			location := byNumber[bound.Number]
			if cards[bound.CardID] != 1 || canonicalVoiceICCID(bound.ICCID) != location.ICCID ||
				bound.LastObservedAt.After(observedAt) || (location.DeviceID == bound.DeviceID && bound.Present && bound.Active) {
				continue
			}
			if eid := normalizeIdentifier(location.Card.EID); (eid != "" && bound.EID != "" && eid != bound.EID) ||
				(bound.EID != "" && location.Card.PhysicalUICCConfirmed && eid == "") {
				continue
			}
			updates := map[string]any{"last_device_id": location.DeviceID, "last_observed_at": observedAt, "updated_at": observedAt}
			// Preserve the known EID and eUICC slot when the new modem can only
			// report its current profile. Physical cards can follow the new locator.
			if bound.EID == "" && location.Card.EID == "" && strings.TrimSpace(location.Card.ISDRAID) == "" && location.Card.SlotID != "" {
				locator := stableLocatorID(location.Card.StableContainerKey, location.DeviceID, location.Card.SlotID)
				if err := bindLocator(tx, bound.CardID, locator); err != nil {
					return err
				}
				updates["last_slot_id"], updates["locator_id"] = location.Card.SlotID, locator
			}
			if err := tx.Model(&CardContainer{}).Where("id = ?", bound.CardID).Updates(updates).Error; err != nil {
				return err
			}
			if err := tx.Model(&SubscriptionProfile{}).Where("card_container_id = ? AND active = ? AND id <> ?", bound.CardID, true, bound.ProfileID).
				Updates(map[string]any{"active": false, "updated_at": observedAt}).Error; err != nil {
				return err
			}
			if err := tx.Model(&SubscriptionProfile{}).Where("id = ?", bound.ProfileID).
				Updates(map[string]any{"present": true, "active": true, "last_observed_at": observedAt, "updated_at": observedAt}).Error; err != nil {
				return err
			}
			if bound.DeviceID != location.DeviceID {
				if err := createAudit(tx, "system", "phone_number.device_location_synced", "phone_number", bound.NumberID,
					map[string]string{"previous_device_id": bound.DeviceID, "device_id": location.DeviceID}, observedAt); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
