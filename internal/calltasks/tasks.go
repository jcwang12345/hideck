package calltasks

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/yibaiba/hideck/internal/identity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const MaxRows = 1000

var (
	ErrInvalid       = errors.New("呼叫任务参数无效")
	ErrDenied        = errors.New("无权访问该用户的呼叫任务")
	ErrKey           = errors.New("导入密钥无效或已撤销")
	ErrConflict      = errors.New("该日期的标识已绑定另一个手机号")
	ErrAlreadyDialed = errors.New("该号码已经呼叫，请刷新任务列表")
	numberPattern    = regexp.MustCompile(`^\+?[0-9]{3,15}$`)
)

type Item struct {
	ID           string     `gorm:"primaryKey" json:"id"`
	UserID       string     `gorm:"not null;uniqueIndex:idx_call_task_external,priority:1" json:"user_id"`
	EnterpriseID string     `gorm:"not null;default:'';uniqueIndex:idx_call_task_external,priority:2" json:"-"`
	Date         string     `gorm:"not null;uniqueIndex:idx_call_task_external,priority:3" json:"date"`
	ExternalID   string     `gorm:"not null;uniqueIndex:idx_call_task_external,priority:4" json:"external_id"`
	Phone        string     `gorm:"not null" json:"phone"`
	AttemptedAt  *time.Time `json:"attempted_at,omitempty"`
	CallID       string     `json:"call_id,omitempty"`
	Result       string     `gorm:"not null;default:''" json:"result,omitempty"`
	Note         string     `gorm:"not null;default:''" json:"note,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

func (Item) TableName() string { return "call_task_items" }

type ImportKey struct {
	UserID         string `gorm:"primaryKey"`
	EnterpriseID   string `gorm:"not null;default:''"`
	SessionVersion uint64 `gorm:"not null"`
	Digest         string `gorm:"not null;uniqueIndex"`
}

func (ImportKey) TableName() string { return "call_task_import_keys" }

type Row struct {
	ExternalID string `json:"external_id"`
	Phone      string `json:"phone"`
}

type ImportResult struct {
	Date     string `json:"date"`
	Created  int    `json:"created"`
	Existing int    `json:"existing"`
}

func ParseDate(date string) (string, error) {
	if date == "" {
		return time.Now().In(time.FixedZone("Asia/Shanghai", 8*3600)).Format(time.DateOnly), nil
	}
	if _, err := time.Parse(time.DateOnly, date); err != nil {
		return "", fmt.Errorf("%w，日期格式应为 YYYY-MM-DD", ErrInvalid)
	}
	return date, nil
}

func NormalizePhone(phone string) string {
	return strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(phone))
}

// target checks current tenant membership inside the same transaction as the operation.
func target(tx *gorm.DB, actor identity.Principal, id string) (identity.User, error) {
	var user identity.User
	if id == "" || actor.UserID == "" || (id != actor.UserID &&
		(actor.EnterpriseRole != identity.EnterpriseAdmin || actor.EnterpriseID == "")) {
		return user, ErrDenied
	}
	query := tx.Where("id = ? AND disabled_at IS NULL", id)
	if id != actor.UserID {
		query = query.Where("enterprise_id = ? AND role = ?", actor.EnterpriseID, identity.RoleMember).
			Where("EXISTS (SELECT 1 FROM users AS manager WHERE manager.id = ? AND manager.enterprise_id = ? AND manager.enterprise_role = ? AND manager.disabled_at IS NULL)",
				actor.UserID, actor.EnterpriseID, identity.EnterpriseAdmin)
	}
	err := query.First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return user, ErrDenied
	}
	return user, err
}

func List(ctx context.Context, database *gorm.DB, actor identity.Principal, id, date, status string, offset, limit int) ([]Item, bool, error) {
	rows := make([]Item, 0)
	err := database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, err := target(tx, actor, id)
		if err != nil {
			return err
		}
		query := tx.Where("user_id = ? AND enterprise_id = ? AND date = ?", id, user.EnterpriseID, date)
		switch status {
		case "pending":
			query = query.Where("attempted_at IS NULL")
		case "called":
			query = query.Where("attempted_at IS NOT NULL")
		case "":
		default:
			return ErrInvalid
		}
		if err := query.Order("created_at, rowid").Limit(limit + 1).Offset(offset).Find(&rows).Error; err != nil {
			return err
		}
		var oldIDs []string
		for _, item := range rows {
			if item.Result == "" && item.CallID != "" {
				oldIDs = append(oldIDs, item.CallID)
			}
		}
		if len(oldIDs) == 0 {
			return nil
		}
		var history []struct {
			CallID, Status, EndReason, OutcomeKind string
			SIPCode                                int
			AnsweredAt, EndedAt                    *time.Time
		}
		if err := tx.Table("voice_call_records").Where("user_id = ? AND call_id IN ?", id, oldIDs).Find(&history).Error; err != nil {
			return err
		}
		results := make(map[string]string, len(history))
		for _, record := range history {
			results[record.CallID] = CallResult(record.Status, record.EndReason, record.OutcomeKind,
				record.SIPCode, record.AnsweredAt != nil, record.EndedAt != nil)
		}
		for i := range rows {
			if rows[i].Result == "" {
				rows[i].Result = results[rows[i].CallID]
			}
		}
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if len(rows) > limit {
		return rows[:limit], true, nil
	}
	return rows, false, nil
}

func Import(ctx context.Context, database *gorm.DB, actor identity.Principal, id, secret, date string, rows []Row) (ImportResult, error) {
	result := ImportResult{Date: date}
	if len(rows) == 0 || len(rows) > MaxRows {
		return result, ErrInvalid
	}
	items := make([]Item, 0, len(rows))
	for index, row := range rows {
		key, phone := strings.TrimSpace(row.ExternalID), NormalizePhone(row.Phone)
		if key == "" || len([]rune(key)) > 128 || strings.ContainsFunc(key, unicode.IsControl) || !numberPattern.MatchString(phone) {
			return result, fmt.Errorf("%w，第 %d 条的标识或手机号无效", ErrInvalid, index+1)
		}
		items = append(items, Item{ID: uuid.NewString(), Date: date, ExternalID: key, Phone: phone})
	}
	err := database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var enterpriseID string
		if secret != "" {
			digest := keyDigest(secret)
			var key ImportKey
			err := tx.Table("call_task_import_keys AS k").Select("k.*").
				Joins("JOIN users AS u ON u.id = k.user_id AND u.enterprise_id = k.enterprise_id AND u.session_version = k.session_version AND u.disabled_at IS NULL").
				Where("k.digest = ?", digest).Take(&key).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrKey
			}
			if err != nil {
				return err
			}
			id, enterpriseID = key.UserID, key.EnterpriseID
		} else {
			user, err := target(tx, actor, id)
			if err != nil {
				return err
			}
			enterpriseID = user.EnterpriseID
		}
		now := time.Now().UTC()
		for _, item := range items {
			item.UserID, item.EnterpriseID, item.CreatedAt = id, enterpriseID, now
			inserted := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}, {Name: "enterprise_id"}, {Name: "date"}, {Name: "external_id"}}, DoNothing: true}).Create(&item)
			if inserted.Error != nil {
				return inserted.Error
			}
			if inserted.RowsAffected == 1 {
				result.Created++
				continue
			}
			var previous Item
			if err := tx.Select("phone").Where("user_id = ? AND enterprise_id = ? AND date = ? AND external_id = ?", id, enterpriseID, date, item.ExternalID).Take(&previous).Error; err != nil {
				return err
			}
			if previous.Phone != item.Phone {
				return fmt.Errorf("%w，第 %d 条与已有记录冲突", ErrConflict, result.Created+result.Existing+1)
			}
			result.Existing++
		}
		return nil
	})
	return result, err
}

func ChangeKey(ctx context.Context, database *gorm.DB, actor identity.Principal, id string, rotate bool) (string, error) {
	var secret string
	err := database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		user, err := target(tx, actor, id)
		if err != nil {
			return err
		}
		if !rotate {
			return tx.Delete(&ImportKey{}, "user_id = ?", id).Error
		}
		raw := make([]byte, 32)
		if _, err := rand.Read(raw); err != nil {
			return err
		}
		secret = "skct_" + base64.RawURLEncoding.EncodeToString(raw)
		key := ImportKey{UserID: id, EnterpriseID: user.EnterpriseID, SessionVersion: user.SessionVersion, Digest: keyDigest(secret)}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}}, UpdateAll: true}).Create(&key).Error
	})
	return secret, err
}

func keyDigest(secret string) string {
	digest := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(digest[:])
}

func UpdateNote(ctx context.Context, database *gorm.DB, userID, itemID, note string) (string, error) {
	note = strings.TrimSpace(note)
	if len([]rune(note)) > 500 || strings.ContainsRune(note, 0) {
		return "", fmt.Errorf("%w，备注最多 500 字", ErrInvalid)
	}
	result := database.WithContext(ctx).Model(&Item{}).
		Where("id = ? AND user_id = ?", itemID, userID).
		Where("EXISTS (SELECT 1 FROM users WHERE users.id = call_task_items.user_id AND users.enterprise_id = call_task_items.enterprise_id AND users.disabled_at IS NULL)").
		Update("note", note)
	if result.Error != nil {
		return "", result.Error
	}
	if result.RowsAffected == 0 {
		return "", ErrDenied
	}
	return note, nil
}

func CheckDial(ctx context.Context, database *gorm.DB, userID, itemID, number string, pendingOnly bool) error {
	var item Item
	err := database.WithContext(ctx).Table("call_task_items AS item").Select("item.phone, item.attempted_at").
		Joins("JOIN users AS u ON u.id = item.user_id AND u.enterprise_id = item.enterprise_id AND u.disabled_at IS NULL").
		Where("item.id = ? AND item.user_id = ?", itemID, userID).Take(&item).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && item.Phone != NormalizePhone(number)) {
		return ErrDenied
	}
	if err == nil && pendingOnly && item.AttemptedAt != nil {
		return ErrAlreadyDialed
	}
	return err
}

func NoteDial(tx *gorm.DB, userID, itemID, callID string, started time.Time) error {
	return tx.Model(&Item{}).Where("id = ? AND user_id = ? AND attempted_at IS NULL", itemID, userID).
		Updates(map[string]any{"attempted_at": started.UTC(), "call_id": callID}).Error
}

func NoteResult(tx *gorm.DB, userID, itemID, callID, result string) error {
	query := tx.Model(&Item{}).Where("id = ? AND user_id = ? AND call_id = ?", itemID, userID, callID)
	if result != "answered" {
		query = query.Where("result = '' OR result = 'dialing'")
	}
	return query.Update("result", result).Error
}

func CallResult(status, reason, outcome string, sipCode int, answered, ended bool) string {
	if answered || status == "connected" || status == "completed" {
		return "answered"
	}
	if !ended && (status == "calling" || status == "ringing") {
		return "dialing"
	}
	switch {
	case outcome == "no_answer" || status == "missed" || reason == "task_ring_timeout":
		return "no_answer"
	case outcome == "busy" || status == "busy" || sipCode == 486 || sipCode == 600:
		return "busy"
	case reason == "remote_bye" || reason == "remote_hangup" || reason == "remote_cancel" ||
		reason == "local_hangup" || reason == "local_cancel" || outcome == "local_canceled" ||
		outcome == "declined" || outcome == "remote_declined" || status == "declined" || sipCode == 603 || sipCode == 607:
		return "hung_up"
	default:
		return "failed"
	}
}
