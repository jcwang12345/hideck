package identity

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

var (
	ErrDepartmentNotFound = errors.New("department not found")
	ErrDepartmentInvalid  = errors.New("invalid department or parent")
	ErrDepartmentTaken    = errors.New("department name already exists at this level")
	ErrDepartmentInUse    = errors.New("department has users or subdepartments")
)

type Department struct {
	ID           string    `gorm:"primaryKey" json:"id"`
	EnterpriseID string    `gorm:"not null;uniqueIndex:idx_enterprise_department_name,priority:1" json:"enterprise_id"`
	ParentID     string    `gorm:"not null;default:'';uniqueIndex:idx_enterprise_department_name,priority:2" json:"parent_id"`
	Name         string    `gorm:"not null" json:"name"`
	NameKey      string    `gorm:"not null;uniqueIndex:idx_enterprise_department_name,priority:3" json:"-"`
	CreatedAt    time.Time `json:"-"`
	UpdatedAt    time.Time `json:"-"`
}

func (Department) TableName() string { return "enterprise_departments" }

func (s *Service) Departments(ctx context.Context) ([]Department, error) {
	rows := make([]Department, 0)
	err := s.db.WithContext(ctx).Order("name_key, id").Find(&rows).Error
	return rows, err
}

func (s *Service) SaveDepartment(ctx context.Context, enterpriseID, id, parentID, name string) (Department, error) {
	name, parentID = strings.TrimSpace(name), strings.TrimSpace(parentID)
	if name == "" || len([]rune(name)) > 120 || strings.ContainsFunc(name, unicode.IsControl) {
		return Department{}, ErrDepartmentInvalid
	}
	now := s.now().UTC()
	row := Department{
		ID: id, EnterpriseID: enterpriseID, ParentID: parentID,
		Name: name, NameKey: strings.ToLower(name), UpdatedAt: now,
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockEnterprise(tx, enterpriseID); err != nil {
			return err
		}
		var departments []Department
		if err := tx.Where("enterprise_id = ?", enterpriseID).Find(&departments).Error; err != nil {
			return err
		}
		byID := make(map[string]Department, len(departments))
		for _, department := range departments {
			byID[department.ID] = department
		}
		if id != "" {
			existing, ok := byID[id]
			if !ok {
				return ErrDepartmentNotFound
			}
			row.CreatedAt = existing.CreatedAt
		}
		visited := make(map[string]bool)
		for ancestor := parentID; ancestor != ""; {
			department, ok := byID[ancestor]
			if !ok || ancestor == id || visited[ancestor] {
				return ErrDepartmentInvalid
			}
			visited[ancestor] = true
			ancestor = department.ParentID
		}
		for _, department := range departments {
			if department.ID != id && department.ParentID == parentID && department.NameKey == row.NameKey {
				return ErrDepartmentTaken
			}
		}
		if id == "" {
			row.ID, row.CreatedAt = uuid.NewString(), now
			return tx.Create(&row).Error
		}
		return tx.Model(&Department{}).Where("id = ? AND enterprise_id = ?", id, enterpriseID).Updates(map[string]any{
			"parent_id": parentID, "name": row.Name, "name_key": row.NameKey, "updated_at": now,
		}).Error
	})
	return row, err
}

func (s *Service) DeleteDepartment(ctx context.Context, enterpriseID, id string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockEnterprise(tx, enterpriseID); err != nil {
			return err
		}
		var used bool
		if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM enterprise_departments WHERE enterprise_id = ? AND parent_id = ?)
			OR EXISTS (SELECT 1 FROM users WHERE enterprise_id = ? AND department_id = ?)`,
			enterpriseID, id, enterpriseID, id).Scan(&used).Error; err != nil {
			return err
		}
		if used {
			return ErrDepartmentInUse
		}
		result := tx.Where("id = ? AND enterprise_id = ?", id, enterpriseID).Delete(&Department{})
		if result.Error == nil && result.RowsAffected == 0 {
			return ErrDepartmentNotFound
		}
		return result.Error
	})
}

func validateUserDepartment(tx *gorm.DB, enterpriseID, departmentID string) error {
	if departmentID == "" {
		return nil
	}
	if enterpriseID == "" {
		return ErrDepartmentInvalid
	}
	var count int64
	if err := tx.Model(&Department{}).Where("enterprise_id = ? AND id = ?", enterpriseID, departmentID).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrDepartmentInvalid
	}
	return nil
}

func lockEnterprise(tx *gorm.DB, id string) error {
	result := tx.Exec("UPDATE enterprises SET updated_at = updated_at WHERE id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrEnterpriseNotFound
	}
	return nil
}
