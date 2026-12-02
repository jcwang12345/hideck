package resourcecatalog

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/automation"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrResourceInUse = errors.New("resource catalog item is in use")

type inUseError string

func (err inUseError) Error() string { return string(err) }
func (err inUseError) Unwrap() error { return ErrResourceInUse }

func (s *Service) DeleteNumberPool(ctx context.Context, actorID, id string) error {
	return s.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var pool NumberPool
		if err := tx.First(&pool, "id = ?", strings.TrimSpace(id)).Error; err != nil {
			return err
		}
		if err := blockDeletion(tx.Model(&DispatchPolicy{}).Where("number_pool_id = ?", pool.ID), "请先删除此号码池的调度策略"); err != nil {
			return err
		}
		if err := blockTaskReference(tx, pool.ID, false); err != nil {
			return err
		}
		if err := blockBillingLines(tx, pool.ID, "", nil); err != nil {
			return err
		}
		if err := blockActiveLease(tx, "pool_id", pool.ID); err != nil {
			return err
		}
		if err := tx.Where("number_pool_id = ?", pool.ID).Delete(&NumberPoolMember{}).Error; err != nil {
			return err
		}
		if err := tx.Where("number_pool_id = ?", pool.ID).Delete(&NumberPoolUser{}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&pool).Error; err != nil {
			return err
		}
		return createAudit(tx, actorID, "number_pool.deleted", "number_pool", pool.ID, pool, time.Now().UTC())
	})
}

func (s *Service) DeletePhoneNumber(ctx context.Context, actorID, id string) error {
	return s.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var number PhoneNumber
		if err := tx.First(&number, "id = ?", strings.TrimSpace(id)).Error; err != nil {
			return err
		}
		if err := blockBillingLines(tx, "", number.ID, nil); err != nil {
			return err
		}
		if err := blockDeletion(tx.Model(&NumberPoolMember{}).Where("phone_number_id = ?", number.ID), "请先从号码池移除此号码"); err != nil {
			return err
		}
		if err := blockActiveLease(tx, "number_id", number.ID); err != nil {
			return err
		}
		if number.SubscriptionProfileID != nil {
			exclusion := PhoneNumberExclusion{ProfileID: *number.SubscriptionProfileID, E164: number.E164}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&exclusion).Error; err != nil {
				return err
			}
		}
		if err := tx.Delete(&number).Error; err != nil {
			return err
		}
		return createAudit(tx, actorID, "phone_number.deleted", "phone_number", number.ID, number, time.Now().UTC())
	})
}

func (s *Service) DeleteDispatchPolicy(ctx context.Context, actorID, id string) error {
	return s.database.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var policy DispatchPolicy
		if err := tx.First(&policy, "id = ?", strings.TrimSpace(id)).Error; err != nil {
			return err
		}
		if policy.Enabled {
			var alternatives int64
			if err := tx.Model(&DispatchPolicy{}).Where("number_pool_id = ? AND id <> ? AND enabled = ?", policy.NumberPoolID, policy.ID, true).Count(&alternatives).Error; err != nil {
				return err
			}
			if alternatives == 0 {
				if err := blockTaskReference(tx, policy.NumberPoolID, true); err != nil {
					return err
				}
			}
		}
		if err := tx.Delete(&policy).Error; err != nil {
			return err
		}
		return createAudit(tx, actorID, "dispatch_policy.deleted", "dispatch_policy", policy.ID, policy, time.Now().UTC())
	})
}

func blockDeletion(query *gorm.DB, message string) error {
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return inUseError(message)
	}
	return nil
}

func blockActiveLease(tx *gorm.DB, column, id string) error {
	if !tx.Migrator().HasTable("resource_leases") {
		return nil
	}
	return blockDeletion(tx.Table("resource_leases").Where(column+" = ? AND released_at IS NULL", id), "此资源正在通话或调度中，请稍后再删除")
}

func blockTaskReference(tx *gorm.DB, poolID string, enabledOnly bool) error {
	if !tx.Migrator().HasTable("automatic_tasks") {
		return nil
	}
	query := tx.Table("automatic_tasks").Where("trigger_pool_id = ? AND trigger_type = ?", poolID, automation.TriggerRemoteDecline)
	message := "请先删除或调整引用此号码池的养号任务"
	if enabledOnly {
		query = query.Where("enabled = ?", true)
		message = "该号码池的养号任务仍在使用此策略，请先停用任务或启用另一条调度策略"
	}
	return blockDeletion(query, message)
}

func blockBillingLines(tx *gorm.DB, poolID, numberID string, keep []string) error {
	if !tx.Migrator().HasTable("billing_lines") {
		return nil
	}
	query := tx.Table("billing_lines AS line").
		Joins("JOIN billing_subscriptions AS sub ON sub.id = line.subscription_id").
		Where("sub.ends_on = '' OR (sub.ends_on > sub.starts_on AND sub.ends_on > date('now', '+8 hours'))")
	if poolID != "" {
		query = query.Where("line.pool_id = ?", poolID)
	}
	if numberID != "" {
		query = query.Where("line.number_id = ?", numberID)
	}
	if len(keep) > 0 {
		query = query.Where("line.number_id NOT IN ?", keep)
	}
	return blockDeletion(query, "请先解除或调整有效及待生效的套餐号码绑定")
}
