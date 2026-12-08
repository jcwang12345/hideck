package db

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type TerminalSMSCursor struct {
	TerminalID string `gorm:"primaryKey"`
	LastID     uint
}

func ListTerminalIncomingSMS(ctx context.Context, after uint, limit int) ([]SMS, error) {
	var rows []SMS
	err := DB.WithContext(ctx).Where("type = ? AND id > ? AND iccid <> '' AND imsi <> ''", smsTypeIncoming, after).
		Order("id ASC").Limit(limit).Find(&rows).Error
	return rows, err
}

func ReadTerminalSMSCursor(ctx context.Context, terminalID string) (uint, error) {
	var cursor TerminalSMSCursor
	err := DB.WithContext(ctx).First(&cursor, "terminal_id = ?", terminalID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = nil
	}
	return cursor.LastID, err
}

func ImportTerminalIncomingSMS(ctx context.Context, terminalID string, rows []SMS) error {
	if len(rows) == 0 {
		return nil
	}
	smsPublicationMu.Lock()
	defer smsPublicationMu.Unlock()
	var saved []SMS
	err := DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cursor := TerminalSMSCursor{TerminalID: terminalID}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&cursor).Error; err != nil {
			return err
		}
		if err := tx.First(&cursor, "terminal_id = ?", terminalID).Error; err != nil {
			return err
		}
		for _, row := range rows {
			if row.ID <= cursor.LastID {
				continue
			}
			cursor.LastID = row.ID
			row.ID, row.Status, row.FragmentSessionKey = 0, smsStatusUnread, ""
			row.ICCID, row.IMSI = CanonicalICCID(row.ICCID), strings.TrimSpace(row.IMSI)
			if row.Type != smsTypeIncoming || row.ICCID == "" || row.IMSI == "" {
				return ErrSMSIdentityUnknown
			}
			if err := validateSMSIdentityMapping(tx, SMSIdentity{ICCID: row.ICCID, IMSI: row.IMSI}); err != nil {
				return err
			}
			row.Peer = normalizeSMSPeer(row.Type, row.Sender, row.Recipient)
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
			if err := applyMarketingSMSOptOut(tx, row); err != nil {
				return err
			}
			if row.Peer != "" {
				if err := upsertSMSContactFromSMS(tx, &row); err != nil {
					return err
				}
			}
			saved = append(saved, row)
		}
		return tx.Save(&cursor).Error
	})
	if err == nil {
		for _, row := range saved {
			publishIncomingSMS(row)
		}
	}
	return err
}
