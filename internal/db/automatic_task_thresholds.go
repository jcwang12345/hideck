package db

import (
	"time"

	"github.com/yibaiba/hideck/internal/automation"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type thresholdRunSource struct {
	TaskID     uint64
	DeviceID   string
	TriggerKey string
	DisabledAt time.Time
}

func claimThresholdRuns(tx *gorm.DB, now time.Time, limit int) ([]automation.Run, error) {
	var enabled int64
	if err := tx.Model(&AutomaticTaskRecord{}).Where("enabled = ? AND trigger_type = ?", true, automation.TriggerRemoteDecline).Count(&enabled).Error; err != nil || enabled == 0 {
		return nil, err
	}
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return nil, err
	}
	var sources []thresholdRunSource
	const triggerKey = "('number:' || outcome.number_id || ':' || stats.business_date)"
	query := tx.Table("card_daily_stats AS stats").
		Select("tasks.id AS task_id, tasks.device_id, stats.disabled_at, "+triggerKey+" AS trigger_key").
		Joins("JOIN call_outcomes AS outcome ON outcome.id = stats.threshold_outcome_id").
		Joins("JOIN resource_leases AS lease ON lease.id = outcome.lease_id").
		Joins("JOIN automatic_tasks AS tasks ON tasks.trigger_pool_id = lease.pool_id").
		Where("stats.business_date = ? AND stats.disabled_reason = ?", now.In(zone).Format("2006-01-02"), automation.TriggerRemoteDecline).
		Where("outcome.consecutive_declines > 0 AND outcome.number_id <> ''").
		Where("tasks.enabled = ? AND tasks.trigger_type = ? AND julianday(stats.disabled_at) >= julianday(tasks.trigger_since) AND julianday(stats.disabled_at) <= julianday(?)", true, automation.TriggerRemoteDecline, now.UTC()).
		Where("EXISTS (SELECT 1 FROM resource_dispatch_policies AS policy WHERE policy.number_pool_id = lease.pool_id AND policy.enabled = ?)", true).
		Where("NOT EXISTS (SELECT 1 FROM automatic_task_runs AS runs WHERE runs.task_id = tasks.id AND runs.trigger_key = " + triggerKey + ")").
		Order("stats.disabled_at ASC, tasks.id ASC")
	if limit > 0 {
		query = query.Limit(limit)
	}
	if err := query.Scan(&sources).Error; err != nil {
		return nil, err
	}
	runs := make([]automation.Run, 0, len(sources))
	for _, source := range sources {
		record := AutomaticTaskRunRecord{
			TaskID: source.TaskID, DeviceID: source.DeviceID, TriggerKey: &source.TriggerKey,
			ScheduledAt: source.DisabledAt, Status: automation.RunStatusQueued, CreatedAt: now, UpdatedAt: now,
		}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&record)
		if result.Error != nil {
			return nil, result.Error
		}
		if result.RowsAffected == 0 {
			continue
		}
		if err := updateAutomaticTaskStatus(tx, record.TaskID, automation.RunStatusQueued, "", now); err != nil {
			return nil, err
		}
		runs = append(runs, runRecordToRun(record))
	}
	return runs, nil
}
