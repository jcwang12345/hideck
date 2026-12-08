package db

import "time"

type ScheduledProfileSwitch struct {
	ID            string     `gorm:"primaryKey" json:"id"`
	BatchID       string     `gorm:"index;not null" json:"batch_id"`
	CreatedBy     string     `json:"-"`
	DeviceID      string     `gorm:"index;not null" json:"device_id"`
	DeviceName    string     `json:"device_name"`
	ICCID         string     `json:"-"`
	AID           string     `json:"-"`
	EID           string     `json:"-"`
	ProfileLabel  string     `json:"profile_label"`
	ScheduledAt   time.Time  `gorm:"not null" json:"scheduled_at"`
	NextAttemptAt time.Time  `gorm:"index:idx_scheduled_profile_switch_due,priority:2" json:"-"`
	Status        string     `gorm:"index:idx_scheduled_profile_switch_due,priority:1;not null" json:"status"`
	Message       string     `json:"message,omitempty"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}
