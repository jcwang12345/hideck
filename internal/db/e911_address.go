package db

import (
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// E911AddressState records whether a carrier has confirmed an emergency
// address for a SIM. The state follows the ICCID so moving the card to another
// modem does not make the UI ask for the address again.
type E911AddressState struct {
	ICCID       string    `gorm:"column:iccid;primaryKey" json:"iccid"`
	Configured  bool      `gorm:"column:configured;not null;default:false" json:"configured"`
	ConfirmedAt time.Time `gorm:"column:confirmed_at" json:"confirmed_at"`
	CreatedAt   time.Time `gorm:"column:created_at" json:"created_at"`
	UpdatedAt   time.Time `gorm:"column:updated_at" json:"updated_at"`
}

func (E911AddressState) TableName() string { return "e911_address_states" }

var ErrE911AddressStateNotFound = errors.New("e911 address state not found")

// ConfirmE911Address persists a successful carrier address-validation event.
func ConfirmE911Address(iccid string, confirmedAt time.Time) error {
	if DB == nil {
		return errors.New("db 未初始化")
	}
	iccid = CanonicalICCID(iccid)
	if iccid == "" {
		return errors.New("ICCID 为空")
	}
	if confirmedAt.IsZero() {
		confirmedAt = time.Now()
	}
	now := time.Now()
	state := E911AddressState{
		ICCID:       iccid,
		Configured:  true,
		ConfirmedAt: confirmedAt,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	return DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "iccid"}},
		DoUpdates: clause.Assignments(map[string]any{
			"configured":   true,
			"confirmed_at": confirmedAt,
			"updated_at":   now,
		}),
	}).Create(&state).Error
}

func GetE911AddressState(iccid string) (E911AddressState, error) {
	iccid = CanonicalICCID(iccid)
	if DB == nil || iccid == "" {
		return E911AddressState{}, ErrE911AddressStateNotFound
	}
	var state E911AddressState
	err := DB.Where("iccid = ?", iccid).First(&state).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return E911AddressState{}, ErrE911AddressStateNotFound
	}
	return state, err
}
