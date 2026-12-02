package db

import (
	"context"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/phone"
	"gorm.io/gorm"
)

type VoiceCallSearch struct {
	Resource, ResourceID, PoolID, Caller string
	StartedFrom, StartedTo               time.Time
	Limit, Offset                        int
}

func VoiceCallResourceColumn(resource string) string {
	switch resource {
	case "device":
		return "device_id"
	case "card":
		return "card_id"
	case "profile":
		return "profile_id"
	case "number":
		return "number_id"
	default:
		return ""
	}
}

// Prefer the caller recorded at call time when a number resource has changed.
const voiceCallNumber = "COALESCE(NULLIF(v.source_number, ''), n.e164, '')"
const voiceCallNumberJoin = "LEFT JOIN resource_phone_numbers AS n ON n.id = v.number_id"
const voiceCallCaller = "CASE WHEN v.direction = 'inbound' THEN COALESCE(v.peer, '') ELSE " + voiceCallNumber + " END"

func (store *VoiceCallStore) ownedCalls(ctx context.Context, userID string) *gorm.DB {
	return store.database.WithContext(ctx).Table("voice_call_records AS v").
		Where("v.user_id = ? AND v.user_id <> ''", strings.TrimSpace(userID))
}

func (store *VoiceCallStore) SearchByUser(ctx context.Context, userID string, search VoiceCallSearch) ([]phone.CallRecord, bool, error) {
	query := store.ownedCalls(ctx, userID)
	if column := VoiceCallResourceColumn(search.Resource); column != "" {
		query = query.Where("v."+column+" = ?", search.ResourceID)
	}
	if search.PoolID != "" {
		query = query.Where("v.pool_id = ?", search.PoolID)
	}
	if search.Caller != "" {
		query = query.Joins(voiceCallNumberJoin).Where(voiceCallCaller+" = ?", search.Caller)
	}
	if !search.StartedFrom.IsZero() {
		query = query.Where("julianday(v.started_at) >= julianday(?)", search.StartedFrom.Format(time.RFC3339Nano))
	}
	if !search.StartedTo.IsZero() {
		query = query.Where("julianday(v.started_at) < julianday(?)", search.StartedTo.Format(time.RFC3339Nano))
	}
	var models []VoiceCallRecord
	if err := query.Select("v.*").Order("julianday(v.started_at) DESC, v.id DESC").
		Limit(search.Limit + 1).Offset(search.Offset).Find(&models).Error; err != nil {
		return nil, false, err
	}
	hasMore := len(models) > search.Limit
	if hasMore {
		models = models[:search.Limit]
	}
	records := make([]phone.CallRecord, 0, len(models))
	for _, model := range models {
		records = append(records, voiceCallRecordToDomain(model))
	}
	return records, hasMore, nil
}

type VoiceCallFilterValues struct {
	DeviceID, CardID, ProfileID, ProfileName, NumberID, LocalNumber, PoolID, PoolName, Caller string
}

func (store *VoiceCallStore) FilterValuesByUser(ctx context.Context, userID string) ([]VoiceCallFilterValues, error) {
	var rows []VoiceCallFilterValues
	err := store.ownedCalls(ctx, userID).Joins(voiceCallNumberJoin).
		Joins("LEFT JOIN resource_number_pools AS p ON p.id = v.pool_id").
		Joins("LEFT JOIN resource_subscription_profiles AS sp ON sp.id = v.profile_id").
		Select("DISTINCT v.device_id, v.card_id, v.profile_id, sp.name AS profile_name, v.number_id, " +
			voiceCallNumber + " AS local_number, v.pool_id, p.name AS pool_name, " +
			voiceCallCaller + " AS caller").
		Order("v.device_id, local_number, v.number_id").Scan(&rows).Error
	return rows, err
}
