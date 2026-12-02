package identity

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	ErrEnterpriseNotFound = errors.New("enterprise not found")
	ErrEnterpriseInvalid  = errors.New("invalid enterprise or enterprise role")
	ErrEnterpriseTaken    = errors.New("enterprise name already exists")
	ErrEnterpriseInUse    = errors.New("enterprise has users")
)

type Enterprise struct {
	ID        string    `gorm:"primaryKey" json:"id"`
	Name      string    `gorm:"not null" json:"name"`
	NameKey   string    `gorm:"not null;uniqueIndex" json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (s *Service) Enterprises(ctx context.Context) ([]Enterprise, error) {
	rows := make([]Enterprise, 0)
	err := s.db.WithContext(ctx).Order("name_key, id").Find(&rows).Error
	return rows, err
}

func (s *Service) SaveEnterprise(ctx context.Context, id, name string) (Enterprise, error) {
	name = strings.TrimSpace(name)
	if name == "" || len([]rune(name)) > 120 || strings.ContainsFunc(name, unicode.IsControl) {
		return Enterprise{}, ErrEnterpriseInvalid
	}
	row := Enterprise{ID: id, Name: name, NameKey: strings.ToLower(name), UpdatedAt: s.now().UTC()}
	database := s.db.WithContext(ctx)
	if id == "" {
		row.ID, row.CreatedAt = uuid.NewString(), row.UpdatedAt
		result := database.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "name_key"}}, DoNothing: true}).Create(&row)
		if result.Error == nil && result.RowsAffected == 0 {
			return Enterprise{}, ErrEnterpriseTaken
		}
		return row, result.Error
	}
	result := database.Model(&Enterprise{}).Where("id = ?", id).Updates(map[string]any{
		"name": row.Name, "name_key": row.NameKey, "updated_at": row.UpdatedAt,
	})
	if err := result.Error; err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "enterprises.name_key") {
			return Enterprise{}, ErrEnterpriseTaken
		}
		return Enterprise{}, err
	}
	if result.RowsAffected == 0 {
		return Enterprise{}, ErrEnterpriseNotFound
	}
	return row, database.First(&row, "id = ?", row.ID).Error
}

func (s *Service) DeleteEnterprise(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		lock := tx.Exec("UPDATE enterprises SET updated_at = updated_at WHERE id = ?", id)
		if err := lock.Error; err != nil {
			return err
		}
		if lock.RowsAffected == 0 {
			return ErrEnterpriseNotFound
		}
		var count int64
		if err := tx.Model(&User{}).Where("enterprise_id = ?", id).Count(&count).Error; err != nil {
			return err
		}
		if count > 0 {
			return ErrEnterpriseInUse
		}
		return tx.Delete(&Enterprise{}, "id = ?", id).Error
	})
}

func validateEnterpriseMembership(tx *gorm.DB, role Role, id string, enterpriseRole EnterpriseRole) error {
	if id == "" && enterpriseRole == "" {
		return nil
	}
	if id == "" || role != RoleMember || (enterpriseRole != EnterpriseAdmin && enterpriseRole != EnterpriseEmployee) {
		return ErrEnterpriseInvalid
	}
	result := tx.Exec("UPDATE enterprises SET updated_at = updated_at WHERE id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrEnterpriseNotFound
	}
	return nil
}

func (s *Service) EnterpriseUsers(ctx context.Context, principal Principal) ([]User, error) {
	rows := make([]User, 0)
	if principal.EnterpriseRole != EnterpriseAdmin || principal.EnterpriseID == "" {
		return nil, ErrUnauthorized
	}
	err := s.db.WithContext(ctx).Where("enterprise_id = ? AND role = ?", principal.EnterpriseID, RoleMember).
		Where("EXISTS (SELECT 1 FROM users AS manager WHERE manager.id = ? AND manager.enterprise_id = ? AND manager.enterprise_role = ? AND manager.disabled_at IS NULL)",
			principal.UserID, principal.EnterpriseID, EnterpriseAdmin).Order("username_normalized").Find(&rows).Error
	return rows, err
}
