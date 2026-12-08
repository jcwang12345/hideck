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
	Draft      = "draft"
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

	SceneClassReminder = "class_reminder"
)

var (
	ErrInvalid              = errors.New("AI 语音外呼参数无效")
	ErrInvalidBatchDate     = errors.New("外呼日期无效，请使用 YYYY-MM-DD")
	ErrInvalidClassReminder = errors.New("上课提醒需要填写课程名称和有效的上课时间")
	ErrConflict             = errors.New("批次已存在，提交内容与原批次不一致")
	identifier              = regexp.MustCompile(`^[A-Za-z0-9_.:@-]{1,100}$`)
	e164Pattern             = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)
)

type Integration struct {
	EnterpriseID string `gorm:"primaryKey" json:"enterprise_id"`
	Digest       string `gorm:"uniqueIndex;not null" json:"-"`
	Organization string `json:"organization"`
	Callback     string `json:"callback"`
}

func (Integration) TableName() string { return "ai_voice_integrations" }

type Batch struct {
	ID                string     `gorm:"primaryKey" json:"id"`
	EnterpriseID      string     `gorm:"uniqueIndex:idx_ai_voice_batch;not null" json:"enterprise_id"`
	ExternalID        string     `gorm:"uniqueIndex:idx_ai_voice_batch;not null" json:"external_id"`
	BatchDate         string     `json:"batch_date"`
	Title             string     `json:"title,omitempty"`
	UserID            string     `json:"user_id,omitempty"`
	Username          string     `json:"username,omitempty"`
	CreatedBy         string     `json:"created_by,omitempty"`
	ContactAuthorized bool       `json:"contact_authorized,omitempty"`
	Fingerprint       string     `json:"-"`
	Organization      string     `json:"organization"`
	Callback          string     `json:"callback"`
	PoolID            string     `json:"-"`
	ApprovedBy        string     `json:"-"`
	TimeZone          string     `json:"-"`
	From              string     `json:"-"`
	Until             string     `json:"-"`
	RetryLimit        int        `json:"-"`
	Parallelism       int        `json:"-"`
	ApprovedAt        *time.Time `json:"approved_at,omitempty"`
	StartsAt          *time.Time `json:"starts_at,omitempty"`
	StoppedAt         *time.Time `json:"stopped_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
}

func (Batch) TableName() string { return "ai_voice_batches" }

func (b Batch) EffectiveDate() string {
	if b.BatchDate != "" {
		return b.BatchDate
	}
	return b.CreatedAt.In(beijingTime).Format(time.DateOnly)
}

type Recipient struct {
	ID            string     `gorm:"primaryKey" json:"id"`
	BatchID       string     `gorm:"index;not null" json:"-"`
	ExternalID    string     `json:"external_id"`
	Phone         string     `json:"-"`
	Private       []byte     `json:"-"`
	Scene         string     `json:"scene"`
	CourseName    string     `json:"course_name,omitempty"`
	ClassStartsAt *time.Time `json:"class_starts_at,omitempty"`
	ConsentRef    string     `json:"-"`
	Status        string     `gorm:"index;not null" json:"status"`
	Script        string     `json:"script,omitempty"`
	Failure       string     `json:"reason,omitempty"`
	CallID        string     `json:"call_id,omitempty"`
	Answered      bool       `json:"answered"`
	Attempts      int        `json:"attempts"`
	NextRun       time.Time  `gorm:"index" json:"-"`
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
	UserID     string     `json:"user_id,omitempty"`
	BatchDate  string     `json:"batch_date,omitempty"`
	StartsAt   *time.Time `json:"starts_at,omitempty"`
	Items      []Customer `json:"items"`
}

type Customer struct {
	ExternalID      string     `json:"external_id"`
	Phone           string     `json:"phone"`
	Name            string     `json:"name"`
	Condition       string     `json:"condition"`
	HealthCondition string     `json:"health_condition,omitempty"`
	Scene           string     `json:"scene"`
	CourseName      string     `json:"course_name,omitempty"`
	ClassStartsAt   *time.Time `json:"class_starts_at,omitempty"`
	ConsentRef      string     `json:"consent_ref"`
}

type Schedule struct {
	StartsAt *time.Time `json:"starts_at"`
}

func (s Schedule) StartTime(now time.Time) (time.Time, error) {
	if s.StartsAt == nil || !s.StartsAt.After(now) {
		return time.Time{}, errors.New("请选择尚未到达的开始时间")
	}
	return s.StartsAt.UTC(), nil
}

func (b Batch) CanDial(now time.Time) bool {
	if b.ApprovedAt == nil || b.StoppedAt != nil || (b.StartsAt != nil && now.Before(*b.StartsAt)) {
		return false
	}
	// An earlier approval authorized dialing only in its original time window.
	if b.PoolID != "" {
		zone, err := time.LoadLocation(b.TimeZone)
		if err != nil {
			return false
		}
		local := now.In(zone).Format("15:04")
		return b.From <= local && local < b.Until
	}
	return true
}

func (b Batch) WrapScript(body string) string {
	return b.scriptIntro() + body + b.scriptOutro()
}

func (b Batch) ScriptBody(script string) string {
	return strings.TrimSuffix(strings.TrimPrefix(script, b.scriptIntro()), b.scriptOutro())
}

func (b Batch) scriptIntro() string {
	return "您好，这里是" + b.Organization + "的自动语音服务。"
}

func (b Batch) scriptOutro() string {
	return "如需了解详情，请拨打官方电话" + b.Callback + "。"
}

func ScenePrompt(scene string) string {
	switch scene {
	case "appointment":
		return "general appointment reminder"
	case "follow_up":
		return "general follow-up reminder"
	case "service":
		return "general service reminder"
	case SceneClassReminder:
		return "class reminder"
	default:
		return ""
	}
}

var beijingTime = time.FixedZone("Beijing", 8*60*60)

func ClassTimeForSpeech(start time.Time) string {
	return "北京时间" + start.In(beijingTime).Format("2006年1月2日15点04分")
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

func (input *Input) Normalize(contactAuthorized bool) error {
	input.ExternalID = strings.TrimSpace(input.ExternalID)
	input.UserID = strings.TrimSpace(input.UserID)
	input.BatchDate = strings.TrimSpace(input.BatchDate)
	if input.BatchDate != "" {
		date, err := time.Parse(time.DateOnly, input.BatchDate)
		if err != nil || date.Year() < 1 || date.Format(time.DateOnly) != input.BatchDate {
			return ErrInvalidBatchDate
		}
	}
	if !identifier.MatchString(input.ExternalID) || (input.UserID != "" && !identifier.MatchString(input.UserID)) ||
		len(input.Items) == 0 || len(input.Items) > MaxRows {
		return ErrInvalid
	}
	if input.StartsAt != nil {
		if input.StartsAt.IsZero() {
			return ErrInvalid
		}
		start := input.StartsAt.UTC()
		input.StartsAt = &start
	}
	ids := make(map[string]bool, len(input.Items))
	phones := make(map[string]bool, len(input.Items))
	for i := range input.Items {
		item := &input.Items[i]
		item.ExternalID = strings.TrimSpace(item.ExternalID)
		item.ConsentRef = strings.TrimSpace(item.ConsentRef)
		item.Name = strings.TrimSpace(item.Name)
		item.Condition = strings.TrimSpace(item.Condition)
		item.HealthCondition = strings.TrimSpace(item.HealthCondition)
		item.CourseName = strings.TrimSpace(item.CourseName)
		var valid bool
		item.Phone, valid = Phone(item.Phone)
		validConsent := identifier.MatchString(item.ConsentRef) || (contactAuthorized && item.ConsentRef == "")
		if !valid || !identifier.MatchString(item.ExternalID) || !validConsent ||
			ScenePrompt(item.Scene) == "" || !Text(item.Name, 80) || !Text(item.Condition, 1000) || !Text(item.HealthCondition, 1000) ||
			ids[item.ExternalID] || phones[item.Phone] {
			return ErrInvalid
		}
		if item.Scene == SceneClassReminder {
			if item.CourseName == "" || !Text(item.CourseName, 60) || item.ClassStartsAt == nil || item.ClassStartsAt.IsZero() {
				return ErrInvalidClassReminder
			}
			start := item.ClassStartsAt.UTC().Truncate(time.Minute)
			item.ClassStartsAt = &start
		} else if item.CourseName != "" || item.ClassStartsAt != nil {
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
