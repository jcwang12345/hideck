package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nyaruka/phonenumbers/v2"
	"gorm.io/gorm"
	_ "time/tzdata"
)

var ErrSMSMarketingConsent = errors.New("缺少已核实的收件人时区、地区规则或营销授权")
var ErrSMSMarketingOptOut = errors.New("收件人已退订营销短信")

type MarketingSMSWindow struct {
	ID    int    `gorm:"primaryKey" json:"-"`
	Start string `json:"start"`
	End   string `json:"end"`
}

type MarketingSMSRecipient struct {
	SenderScope string     `gorm:"primaryKey" json:"-"`
	Phone       string     `gorm:"primaryKey" json:"phone"`
	Timezone    string     `json:"timezone"`
	Region      string     `json:"region"`
	RegionStart string     `json:"region_start"`
	RegionEnd   string     `json:"region_end"`
	ConsentRef  string     `json:"consent_ref"`
	OptedOutAt  *time.Time `json:"opted_out_at,omitempty"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type MarketingSMSJob struct {
	ID              string     `gorm:"primaryKey" json:"id"`
	SenderScope     string     `gorm:"index:idx_marketing_sms_recipient,priority:1" json:"-"`
	UserID          string     `gorm:"index" json:"-"`
	Phone           string     `gorm:"index:idx_marketing_sms_recipient,priority:2" json:"-"`
	Request         []byte     `json:"-"`
	SourceICCID     string     `gorm:"column:source_iccid;index:idx_marketing_sms_source" json:"-"`
	State           string     `gorm:"index:idx_marketing_sms_due,priority:1" json:"state"`
	SendAt          time.Time  `gorm:"index:idx_marketing_sms_due,priority:2" json:"send_at"`
	ExpiresAt       time.Time  `json:"-"`
	CreatedAt       time.Time  `json:"-"`
	DispatchedAt    *time.Time `json:"-"`
	RecipientZone   string     `json:"-"`
	RecipientRegion string     `json:"-"`
	PolicyStart     string     `json:"-"`
	PolicyEnd       string     `json:"-"`
	ConsentRef      string     `json:"-"`
}

func MarketingSMSPhone(raw string) string {
	raw = strings.TrimSpace(raw)
	if rest, international := strings.CutPrefix(raw, "00"); international {
		raw = "+" + rest
	}
	number, err := phonenumbers.Parse(raw, "US")
	if err != nil || number.GetCountryCode() != 1 || !phonenumbers.IsPossibleNumber(number) {
		return ""
	}
	return phonenumbers.Format(number, phonenumbers.E164)
}

func ReadMarketingSMSWindow(database *gorm.DB) (MarketingSMSWindow, error) {
	window := MarketingSMSWindow{ID: 1, Start: "09:00", End: "20:00"}
	err := database.First(&window, 1).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return window, nil
	}
	return window, err
}

func ValidateMarketingSMSWindow(start, end string) error {
	for _, value := range []string{start, end} {
		parsed, err := time.Parse("15:04", value)
		if err != nil || parsed.Format("15:04") != value {
			return errors.New("时间格式应为 HH:MM")
		}
	}
	if start < "08:00" || end > "21:00" || start >= end {
		return errors.New("允许时段须在 08:00–21:00 内，开始时间须早于结束时间")
	}
	return nil
}

func MarketingSMSLocalTime(zone string) (*time.Location, error) {
	if !strings.HasPrefix(zone, "America/") && !strings.HasPrefix(zone, "Pacific/") {
		return nil, errors.New("请选择已核实的 IANA 收件人时区")
	}
	return time.LoadLocation(zone)
}

func (w MarketingSMSWindow) Next(now time.Time, recipient MarketingSMSRecipient) (time.Time, error) {
	if err := ValidateMarketingSMSWindow(w.Start, w.End); err != nil {
		return time.Time{}, err
	}
	if recipient.OptedOutAt != nil {
		return time.Time{}, ErrSMSMarketingOptOut
	}
	location, err := MarketingSMSLocalTime(recipient.Timezone)
	if err != nil || recipient.ConsentRef == "" || recipient.Region == "" ||
		ValidateMarketingSMSWindow(recipient.RegionStart, recipient.RegionEnd) != nil {
		return time.Time{}, ErrSMSMarketingConsent
	}
	start, end := max(w.Start, recipient.RegionStart), min(w.End, recipient.RegionEnd)
	if start >= end {
		return time.Time{}, errors.New("营销发送时段与收件人地区规则没有重叠")
	}
	local := now.In(location)
	day := local
	switch clock := local.Format("15:04"); {
	case clock >= end:
		day = local.AddDate(0, 0, 1)
	case clock >= start:
		return now.UTC(), nil
	}
	hour, _ := time.Parse("15:04", start)
	return time.Date(day.Year(), day.Month(), day.Day(), hour.Hour(), hour.Minute(), 0, 0, location).UTC(), nil
}

func FindMarketingSMSRecipient(database *gorm.DB, scope, phone string) (MarketingSMSRecipient, error) {
	var recipient MarketingSMSRecipient
	err := database.Where("sender_scope = ? AND phone = ?", scope, phone).Take(&recipient).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = ErrSMSMarketingConsent
	}
	return recipient, err
}

func RescheduleMarketingSMS(database *gorm.DB, window MarketingSMSWindow, now time.Time, scope, phone string) (int, error) {
	query := database.Select("id", "sender_scope", "phone", "send_at", "expires_at").Where("state = ?", "queued")
	if scope != "" {
		query = query.Where("sender_scope = ? AND phone = ?", scope, phone)
	}
	var changed int
	var batch []MarketingSMSJob
	result := query.FindInBatches(&batch, 100, func(tx *gorm.DB, _ int) error {
		for _, job := range batch {
			recipient, err := FindMarketingSMSRecipient(database, job.SenderScope, job.Phone)
			if err != nil && !errors.Is(err, ErrSMSMarketingConsent) {
				return err
			}
			next, scheduleErr := window.Next(now, recipient)
			updates := map[string]any{}
			switch {
			case err != nil || scheduleErr != nil:
				updates["state"] = "blocked"
				if errors.Is(scheduleErr, ErrSMSMarketingOptOut) {
					updates["state"] = "opted_out"
				}
			case !next.Before(job.ExpiresAt):
				updates["state"] = "expired"
			case !next.Equal(job.SendAt):
				updates["send_at"] = next
			default:
				continue
			}
			if _, terminal := updates["state"]; terminal {
				updates["request"] = nil
			}
			if err := tx.Model(&MarketingSMSJob{}).Where("id = ? AND state = ?", job.ID, "queued").Updates(updates).Error; err != nil {
				return err
			}
			changed++
		}
		return nil
	})
	return changed, result.Error
}

func applyMarketingSMSOptOut(tx *gorm.DB, message SMS) error {
	word := strings.ToUpper(strings.Trim(strings.TrimSpace(message.Content), ".!"))
	switch word {
	case "STOP", "QUIT", "END", "REVOKE", "OPT OUT", "CANCEL", "UNSUBSCRIBE":
	default:
		return nil
	}
	phone := MarketingSMSPhone(message.Sender)
	if message.Type != 1 || message.Incomplete || phone == "" || isSMSFallbackICCID(message.ICCID) {
		return nil
	}
	now := time.Now().UTC()
	senders := tx.Model(&MarketingSMSJob{}).Distinct("sender_scope").
		Where("phone = ? AND source_iccid = ?", phone, CanonicalICCID(message.ICCID))
	if err := tx.Model(&MarketingSMSRecipient{}).
		Where("phone = ? AND opted_out_at IS NULL AND sender_scope IN (?)", phone, senders).
		Update("opted_out_at", now).Error; err != nil {
		return fmt.Errorf("record SMS opt-out: %w", err)
	}
	return tx.Model(&MarketingSMSJob{}).Where("phone = ? AND state = ? AND sender_scope IN (?)", phone, "queued", senders).
		Updates(map[string]any{"state": "opted_out", "request": nil}).Error
}

func CheckSMSReply(ctx context.Context, id uint, phone, iccid string, scope SMSAccessScope) (bool, error) {
	if DB == nil || id == 0 || isSMSFallbackICCID(iccid) {
		return false, nil
	}
	var row SMS
	err := DB.WithContext(ctx).Where("id = ? AND type = ? AND iccid = ? AND incomplete = ?", id, 1, iccid, false).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	return err == nil && scope.AllowsSMS(row) && MarketingSMSPhone(row.Sender) == phone, err
}
