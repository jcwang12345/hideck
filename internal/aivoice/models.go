package aivoice

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/nyaruka/phonenumbers/v2"
	"github.com/yibaiba/hideck/internal/calltasks"
)

const (
	Preparing  = "preparing"
	Generating = "generating"
	Review     = "review"
	Queued     = "queued"
	Dialing    = "dialing"
	Played     = "played"
	Failed     = "failed"
	Canceled   = "canceled"
	Stopped    = "stopped"
	MaxRows    = 100
)

var (
	ErrInvalid  = errors.New("AI 语音外呼参数无效")
	ErrConflict = errors.New("批次已存在，提交内容与原批次不一致")
	timeOfDay   = regexp.MustCompile(`^(?:[01][0-9]|2[0-3]):[0-5][0-9]$`)
	identifier  = regexp.MustCompile(`^[A-Za-z0-9_.:@-]{1,100}$`)
	e164Pattern = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)
)

type Integration struct {
	EnterpriseID string `gorm:"primaryKey" json:"enterprise_id"`
	Digest       string `gorm:"uniqueIndex;not null" json:"-"`
	Organization string `json:"organization"`
	Callback     string `json:"callback"`
}

func (Integration) TableName() string { return "ai_voice_integrations" }

type Batch struct {
	ID           string     `gorm:"primaryKey" json:"id"`
	EnterpriseID string     `gorm:"uniqueIndex:idx_ai_voice_batch;not null" json:"enterprise_id"`
	ExternalID   string     `gorm:"uniqueIndex:idx_ai_voice_batch;not null" json:"external_id"`
	Fingerprint  string     `json:"-"`
	Organization string     `json:"organization"`
	Callback     string     `json:"callback"`
	PoolID       string     `json:"pool_id"`
	ApprovedBy   string     `json:"-"`
	TimeZone     string     `json:"time_zone"`
	From         string     `json:"from"`
	Until        string     `json:"until"`
	RetryLimit   int        `json:"retry_limit"`
	Parallelism  int        `json:"parallelism"`
	ApprovedAt   *time.Time `json:"approved_at,omitempty"`
	StoppedAt    *time.Time `json:"stopped_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

func (Batch) TableName() string { return "ai_voice_batches" }

type Recipient struct {
	ID         string    `gorm:"primaryKey" json:"id"`
	BatchID    string    `gorm:"index;not null" json:"-"`
	ExternalID string    `json:"external_id"`
	Phone      string    `json:"-"`
	Private    []byte    `json:"-"`
	Scene      string    `json:"scene"`
	ConsentRef string    `json:"-"`
	Status     string    `gorm:"index;not null" json:"status"`
	Script     string    `json:"script,omitempty"`
	Failure    string    `json:"reason,omitempty"`
	CallID     string    `json:"call_id,omitempty"`
	Answered   bool      `json:"answered"`
	Attempts   int       `json:"attempts"`
	NextRun    time.Time `gorm:"index" json:"-"`
}

func (Recipient) TableName() string { return "ai_voice_recipients" }

type Suppression struct {
	EnterpriseID string `gorm:"primaryKey"`
	Phone        string `gorm:"primaryKey"`
	CreatedAt    time.Time
}

func (Suppression) TableName() string { return "ai_voice_suppressions" }

type Input struct {
	ExternalID string     `json:"external_id"`
	Items      []Customer `json:"items"`
}

type Customer struct {
	ExternalID string `json:"external_id"`
	Phone      string `json:"phone"`
	Name       string `json:"name"`
	Condition  string `json:"condition"`
	Scene      string `json:"scene"`
	ConsentRef string `json:"consent_ref"`
}

type Schedule struct {
	PoolID      string `json:"pool_id"`
	TimeZone    string `json:"time_zone"`
	From        string `json:"from"`
	Until       string `json:"until"`
	RetryLimit  int    `json:"retry_limit"`
	Parallelism int    `json:"parallelism"`
}

func (s Schedule) Validate() error {
	if _, err := time.LoadLocation(s.TimeZone); err != nil || s.TimeZone == "" || s.TimeZone == "Local" ||
		s.PoolID == "" || !timeOfDay.MatchString(s.From) || !timeOfDay.MatchString(s.Until) || s.From >= s.Until ||
		s.RetryLimit < 0 || s.RetryLimit > 1 || s.Parallelism < 1 || s.Parallelism > 2 {
		return ErrInvalid
	}
	return nil
}

func (b Batch) CanDial(now time.Time) bool {
	zone, err := time.LoadLocation(b.TimeZone)
	if err != nil {
		return false
	}
	local := now.In(zone).Format("15:04")
	return b.ApprovedAt != nil && b.StoppedAt == nil && b.From <= local && local < b.Until
}

func ScenePrompt(scene string) string {
	switch scene {
	case "appointment":
		return "general appointment reminder"
	case "follow_up":
		return "general follow-up reminder"
	case "service":
		return "general service reminder"
	default:
		return ""
	}
}

func Phone(value string) (string, bool) {
	value = calltasks.NormalizePhone(value)
	if !e164Pattern.MatchString(value) {
		return "", false
	}
	p, err := phonenumbers.Parse(value, "")
	if err != nil || !phonenumbers.IsValidNumber(p) {
		return "", false
	}
	return phonenumbers.Format(p, phonenumbers.E164), true
}

func Text(value string, limit int) bool {
	return len([]rune(value)) <= limit && !strings.ContainsFunc(value, unicode.IsControl)
}

func (input *Input) Normalize() error {
	input.ExternalID = strings.TrimSpace(input.ExternalID)
	if !identifier.MatchString(input.ExternalID) || len(input.Items) == 0 || len(input.Items) > MaxRows {
		return ErrInvalid
	}
	ids := make(map[string]bool, len(input.Items))
	phones := make(map[string]bool, len(input.Items))
	for i := range input.Items {
		item := &input.Items[i]
		item.ExternalID = strings.TrimSpace(item.ExternalID)
		item.ConsentRef = strings.TrimSpace(item.ConsentRef)
		item.Name = strings.TrimSpace(item.Name)
		item.Condition = strings.TrimSpace(item.Condition)
		var valid bool
		item.Phone, valid = Phone(item.Phone)
		if !valid || !identifier.MatchString(item.ExternalID) || !identifier.MatchString(item.ConsentRef) ||
			ScenePrompt(item.Scene) == "" || !Text(item.Name, 80) || !Text(item.Condition, 1000) ||
			ids[item.ExternalID] || phones[item.Phone] {
			return ErrInvalid
		}
		ids[item.ExternalID], phones[item.Phone] = true, true
	}
	return nil
}

func Digest(value []byte) string {
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}
