package billing

import (
	"context"

	"gorm.io/gorm"
)

func (s *Service) SubscriptionStatements(ctx context.Context, month string) ([]SubscriptionStatement, error) {
	start, err := s.billingMonth(month)
	if err != nil {
		return nil, err
	}
	if err := s.Reconcile(ctx); err != nil {
		return nil, err
	}
	statements := make([]SubscriptionStatement, 0)
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var contracts []Subscription
		if err := subscriptionRecords(tx).Order("starts_on ASC, id ASC").Find(&contracts).Error; err != nil {
			return err
		}
		if len(contracts) == 0 {
			return nil
		}
		var totals []struct {
			SubscriptionID string
			UsageCents     int64
		}
		if err := tx.Model(&CallCharge{}).
			Select("subscription_id, SUM(charge_cents) AS usage_cents").
			Where("month = ? AND ended_at IS NOT NULL", start.Format("2006-01")).
			Group("subscription_id").Scan(&totals).Error; err != nil {
			return err
		}
		usage := make(map[string]int64, len(totals))
		for _, total := range totals {
			usage[total.SubscriptionID] = total.UsageCents
		}
		fees := monthlySubscriptionFees(contracts, start, start.AddDate(0, 1, 0))
		today := s.today()
		for i := len(contracts) - 1; i >= 0; i-- {
			contract := contracts[i]
			statements = append(statements, SubscriptionStatement{
				Subscription: contract, Status: subscriptionStatus(contract, today),
				MonthlyCents: fees[contract.ID].FeeCents, UsageCents: usage[contract.ID],
			})
		}
		return nil
	})
	return statements, err
}

func subscriptionStatus(contract Subscription, today string) string {
	switch {
	case contract.Cancelled || (contract.EndsOn != "" && contract.EndsOn <= contract.StartsOn):
		return "cancelled"
	case contract.StartsOn > today:
		return "pending"
	case contract.EndsOn != "" && contract.EndsOn <= today:
		return "ended"
	default:
		return "active"
	}
}
