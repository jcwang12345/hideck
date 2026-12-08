package billing

import (
	"context"
	"errors"
	"fmt"

	"github.com/yibaiba/hideck/internal/identity"
	"gorm.io/gorm"
)

func subscriptionRecords(tx *gorm.DB) *gorm.DB {
	return tx.Model(&Subscription{}).Select(`billing_subscriptions.*,
		EXISTS (SELECT 1 FROM billing_call_charges WHERE subscription_id = billing_subscriptions.id) AS has_usage`).Preload("Lines")
}

func (s *Service) UpdateSubscription(ctx context.Context, userID, id string, input Assignment) (Subscription, error) {
	today := s.today()
	var result Subscription
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		current, err := unusedSubscription(tx, userID, id)
		if err != nil {
			return err
		}
		if subscriptionStatus(current, today) == "cancelled" {
			return fmt.Errorf("%w：已取消的套餐可以删除，请重新开通所需套餐", ErrInvalid)
		}
		firstAllowed := today
		if input.StartsOn == current.StartsOn {
			firstAllowed = current.StartsOn
		}
		if err := s.validateAssignment(input, firstAllowed); err != nil {
			return err
		}
		if current.EndsOn != "" && input.EndsOn == "" {
			return fmt.Errorf("%w：请选择套餐结束日期", ErrInvalid)
		}
		if err := guardActiveSubscription(tx, current, today); err != nil {
			return err
		}

		result = current
		result.StartsOn = input.StartsOn
		if input.EndsOn != current.EndsOn {
			result.EndsOn, result.PlannedEndsOn = input.EndsOn, input.EndsOn
		}
		if subscriptionStatus(current, today) != "active" {
			if err := guardActiveSubscription(tx, result, today); err != nil {
				return err
			}
		}
		if input.PlanID != "" || input.Pricing != nil {
			result.PlanID, result.PlanVersion = input.PlanID, 0
			if err := assignmentTerms(tx, input, &result); err != nil {
				return err
			}
		}
		if result.StartsOn != current.StartsOn {
			if err := restorePreviousSubscription(tx, current, result.StartsOn); err != nil {
				return err
			}
		}
		if err := bindSubscriptionWindow(tx, &result, input.Lines); err != nil {
			return err
		}
		numbers := input.IncomingNumberIDs
		if numbers == nil {
			// An older client may edit the package without sending its incoming settings.
			previous := make(map[string]bool, len(current.Lines))
			for _, line := range current.Lines {
				previous[line.NumberID] = !line.OutboundOnly
			}
			for _, line := range result.Lines {
				if previous[line.NumberID] {
					numbers = append(numbers, line.NumberID)
				}
			}
		}
		if err := setIncomingNumbers(result.Lines, numbers); err != nil {
			return err
		}
		if err := tx.Model(&current).Select("plan_id", "plan_version", "plan_name",
			"monthly_basis", "monthly_cents", "minute_cents", "rounding", "prorate",
			"starts_on", "ends_on", "planned_ends_on").Updates(result).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&Line{}).Error; err != nil {
			return err
		}
		return tx.Create(&result.Lines).Error
	})
	return result, err
}

// SetIncomingNumbers changes call access without rewriting subscription terms or usage.
func (s *Service) SetIncomingNumbers(ctx context.Context, userID, id string, numbers []string) (Subscription, error) {
	var sub Subscription
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE billing_subscriptions SET id = id WHERE id = ? AND user_id = ?", id, userID).Error; err != nil {
			return err
		}
		if err := subscriptionRecords(tx).First(&sub, "id = ? AND user_id = ?", id, userID).Error; err != nil {
			return notFound(err)
		}
		status := subscriptionStatus(sub, s.today())
		if status != "active" && status != "pending" {
			return fmt.Errorf("%w：只能修改生效中或待生效套餐的接听号码", ErrInvalid)
		}
		if err := setIncomingNumbers(sub.Lines, numbers); err != nil {
			return err
		}
		var outboundOnly any = true
		if len(numbers) != 0 {
			outboundOnly = gorm.Expr("CASE WHEN number_id IN ? THEN ? ELSE ? END", numbers, false, true)
		}
		return tx.Model(&Line{}).Where("subscription_id = ?", id).UpdateColumn("outbound_only", outboundOnly).Error
	})
	return sub, err
}

func setIncomingNumbers(lines []Line, numbers []string) error {
	bound := make(map[string]int, len(lines))
	for i := range lines {
		bound[lines[i].NumberID] = i
		lines[i].OutboundOnly = true
	}
	for _, number := range numbers {
		i, ok := bound[number]
		if !ok || !lines[i].OutboundOnly {
			return fmt.Errorf("%w：接听号码必须是已绑定的拨号号码且不能重复", ErrInvalid)
		}
		lines[i].OutboundOnly = false
	}
	return nil
}

func (s *Service) DeleteSubscription(ctx context.Context, userID, id string) (Subscription, error) {
	today := s.today()
	var removed Subscription
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		removed, err = unusedSubscription(tx, userID, id)
		if err != nil {
			return err
		}
		if err := guardActiveSubscription(tx, removed, today); err != nil {
			return err
		}
		if subscriptionStatus(removed, today) != "cancelled" {
			if err := restorePreviousSubscription(tx, removed, ""); err != nil {
				return err
			}
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&Line{}).Error; err != nil {
			return err
		}
		return tx.Delete(&removed).Error
	})
	return removed, err
}

func unusedSubscription(tx *gorm.DB, userID, id string) (Subscription, error) {
	// Take the write lock before checking usage to serialize with call capture.
	if err := tx.Exec("UPDATE billing_subscriptions SET id = id WHERE id = ? AND user_id = ?", id, userID).Error; err != nil {
		return Subscription{}, err
	}
	var item Subscription
	if err := subscriptionRecords(tx).First(&item, "id = ? AND user_id = ?", id, userID).Error; err != nil {
		return Subscription{}, notFound(err)
	}
	if item.HasUsage {
		return Subscription{}, ErrSubscriptionUsed
	}
	return item, nil
}

func guardActiveSubscription(tx *gorm.DB, sub Subscription, today string) error {
	if subscriptionStatus(sub, today) != "active" || !tx.Migrator().HasTable("voice_call_records") {
		return nil
	}
	var calls int64
	if err := tx.Table("voice_call_records").Where("user_id = ? AND ended_at IS NULL", sub.UserID).Limit(1).Count(&calls).Error; err != nil {
		return err
	}
	if calls != 0 {
		return identity.ErrUserInCall
	}
	return nil
}

func restorePreviousSubscription(tx *gorm.DB, removed Subscription, replacementStart string) error {
	var previous Subscription
	err := tx.Preload("Lines").Where("user_id = ? AND starts_on < ? AND ends_on = ? AND cancelled = ?", removed.UserID, removed.StartsOn, removed.StartsOn, false).
		Order("starts_on DESC").First(&previous).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	// A replacement moved earlier into the previous period will shorten it directly.
	if previous.StartsOn < replacementStart && replacementStart <= removed.StartsOn {
		return nil
	}

	var next Subscription
	err = tx.Where("user_id = ? AND starts_on > ? AND cancelled = ? AND (ends_on = '' OR ends_on > starts_on)", removed.UserID, removed.StartsOn, false).
		Order("starts_on").First(&next).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	window := previous
	window.StartsOn, window.EndsOn = removed.StartsOn, next.StartsOn
	for _, limit := range []string{previous.PlannedEndsOn, replacementStart} {
		if limit > removed.StartsOn && (window.EndsOn == "" || limit < window.EndsOn) {
			window.EndsOn = limit
		}
	}
	if previous.PlannedEndsOn != "" && previous.PlannedEndsOn <= removed.StartsOn {
		return nil
	}
	if _, err := bindLines(tx, window, previous.Lines); err != nil {
		return err
	}
	return tx.Model(&previous).Update("ends_on", window.EndsOn).Error
}
