package billing

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/yibaiba/hideck/internal/phone"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Capture verifies the active subscription and its number binding, then
// snapshots the price before the gateway can dial.
func (s *Service) Capture(ctx context.Context, userID, poolID, numberID, requestID string, manual bool) error {
	day := s.today()
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		access, err := currentAccess(tx, userID, day)
		if err != nil {
			return err
		}
		if access.Subscription == nil {
			return ErrSubscriptionInactive
		}
		if !manual {
			return ErrForbidden
		}
		owners := make(map[string]string)
		if err := readExclusiveOwners(tx, []string{numberID}, day, owners); err != nil {
			return err
		}
		if owner := owners[numberID]; owner != "" && owner != userID {
			return ErrForbidden
		}
		sub := access.Subscription
		for _, line := range sub.Lines {
			if line.NumberID == numberID && line.PoolID == poolID {
				return tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&CallCharge{
					RequestID: requestID, UserID: userID, Username: sub.Username, SubscriptionID: sub.ID,
					PlanName: sub.PlanName, NumberID: numberID, SourceNumber: line.Number,
					MinuteCents: sub.Pricing.MinuteCents, Rounding: sub.Pricing.Rounding, Month: day[:7],
				}).Error
			}
		}
		return ErrForbidden
	})
}

func (s *Service) DiscardUndialed(ctx context.Context, requestID string) error {
	return s.db.WithContext(ctx).Where("request_id = ? AND ended_at IS NULL", requestID).Delete(&CallCharge{}).Error
}

func (s *Service) Finalize(ctx context.Context, record phone.CallRecord) error {
	if record.RequestID == "" || record.Direction != "outbound" || record.EndedAt == nil {
		return nil
	}
	var charge CallCharge
	err := s.db.WithContext(ctx).First(&charge, "request_id = ? AND user_id = ?", record.RequestID, record.UserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && charge.EndedAt != nil) {
		return nil
	}
	if err != nil {
		return err
	}
	seconds, billed, price := calculateUsage(charge, record)
	month := record.EndedAt.In(s.zone).Format("2006-01")
	if record.AnsweredAt != nil {
		month = record.AnsweredAt.In(s.zone).Format("2006-01")
	}
	return s.db.WithContext(ctx).Model(&charge).Where("ended_at IS NULL").Updates(map[string]any{
		"call_id": record.CallID, "peer": record.Peer, "answered_at": record.AnsweredAt, "ended_at": record.EndedAt,
		"month": month, "connected_seconds": seconds, "billed_seconds": billed, "charge_cents": price,
	}).Error
}

func calculateUsage(charge CallCharge, record phone.CallRecord) (int64, int64, int64) {
	if record.EndReason == "process_restart" {
		return 0, 0, 0
	}
	if record.AnsweredAt == nil || record.EndedAt == nil || !record.EndedAt.After(*record.AnsweredAt) {
		return 0, 0, 0
	}
	elapsed := record.EndedAt.Sub(*record.AnsweredAt)
	seconds := int64((elapsed-1)/time.Second) + 1
	if record.Status == phone.StatusFailed {
		return seconds, 0, 0
	}
	billed := seconds
	if charge.Rounding == CeilMinute {
		billed = ((seconds + 59) / 60) * 60
	}
	return seconds, billed, (billed*charge.MinuteCents + 30) / 60
}

// Reconcile closes results durably stored by the call service before a
// restart or an interrupted terminal observer.
func (s *Service) Reconcile(ctx context.Context) error {
	var pending []phone.CallRecord
	if err := s.db.WithContext(ctx).Table("voice_call_records AS c").Select("c.*").
		Joins("JOIN billing_call_charges AS b ON b.request_id = c.request_id AND b.user_id = c.user_id").
		Where("b.ended_at IS NULL AND c.ended_at IS NOT NULL AND c.direction = ?", "outbound").Find(&pending).Error; err != nil {
		return err
	}
	for _, record := range pending {
		if err := s.Finalize(ctx, record); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Charges(ctx context.Context, ids []string) (map[string]CallCharge, error) {
	charges := make(map[string]CallCharge)
	if len(ids) == 0 {
		return charges, nil
	}
	var rows []CallCharge
	if err := s.db.WithContext(ctx).Where("request_id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		charges[row.RequestID] = row
	}
	return charges, nil
}

func (s *Service) Invoices(ctx context.Context, month, userID string) ([]Invoice, error) {
	start, err := s.billingMonth(month)
	if err != nil {
		return nil, err
	}
	month = start.Format("2006-01")
	if err := s.Reconcile(ctx); err != nil {
		return nil, err
	}
	end := start.AddDate(0, 1, 0)
	first, next := start.Format(dayLayout), end.Format(dayLayout)
	byUser := make(map[string]*Invoice)
	invoice := func(id, username string) *Invoice {
		if row := byUser[id]; row != nil {
			return row
		}
		row := &Invoice{Month: month, UserID: id, Username: username, Fees: []Fee{}, Calls: []CallCharge{}}
		byUser[id] = row
		return row
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		subs := tx.Preload("Lines").Where("starts_on < ? AND (ends_on = '' OR (ends_on > ? AND ends_on > starts_on))", next, first)
		calls := tx.Where("month = ? AND ended_at IS NOT NULL", month)
		if userID != "" {
			subs = subs.Where("user_id = ?", userID)
			calls = calls.Where("user_id = ?", userID)
		}
		var contracts []Subscription
		if err := subs.Order("starts_on ASC, id ASC").Find(&contracts).Error; err != nil {
			return err
		}
		fees := monthlySubscriptionFees(contracts, start, end)
		for _, contract := range contracts {
			fee, billed := fees[contract.ID]
			if !billed {
				continue
			}
			row := invoice(contract.UserID, contract.Username)
			row.Fees = append(row.Fees, fee)
			row.MonthlyCents += fee.FeeCents
		}
		var usage []CallCharge
		if err := calls.Order("ended_at, request_id").Find(&usage).Error; err != nil {
			return err
		}
		for _, call := range usage {
			row := invoice(call.UserID, call.Username)
			row.Calls = append(row.Calls, call)
			row.UsageCents += call.ChargeCents
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	items := make([]Invoice, 0, len(byUser))
	for _, row := range byUser {
		row.TotalCents = row.MonthlyCents + row.UsageCents
		items = append(items, *row)
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Username == items[j].Username {
			return items[i].UserID < items[j].UserID
		}
		return items[i].Username < items[j].Username
	})
	return items, nil
}

func (s *Service) billingMonth(month string) (time.Time, error) {
	if month == "" {
		month = s.now().In(s.zone).Format("2006-01")
	}
	start, err := time.ParseInLocation("2006-01", month, s.zone)
	if err != nil || start.Format("2006-01") != month {
		return time.Time{}, fmt.Errorf("%w：账期格式应为 YYYY-MM", ErrInvalid)
	}
	return start, nil
}

// Contracts must be ordered by start date for the first non-prorated fee.
func monthlySubscriptionFees(contracts []Subscription, start, end time.Time) map[string]Fee {
	fees := make(map[string]Fee, len(contracts))
	chargedNonProrated := make(map[string]bool)
	first, next := start.Format(dayLayout), end.Format(dayLayout)
	for _, contract := range contracts {
		if contract.Cancelled || contract.StartsOn >= next ||
			(contract.EndsOn != "" && (contract.EndsOn <= first || contract.EndsOn <= contract.StartsOn)) {
			continue
		}
		fee := monthlyFee(contract, start, end)
		if !contract.Pricing.Prorate {
			if chargedNonProrated[contract.UserID] {
				fee.FeeCents = 0
			}
			chargedNonProrated[contract.UserID] = true
		}
		fees[contract.ID] = fee
	}
	return fees
}

func monthlyFee(contract Subscription, start, end time.Time) Fee {
	from := max(contract.StartsOn, start.Format(dayLayout))
	to := end.Format(dayLayout)
	if contract.EndsOn != "" {
		to = min(to, contract.EndsOn)
	}
	quantity := int64(1)
	if contract.Pricing.MonthlyBasis == PerNumber {
		quantity = int64(len(contract.Lines))
	}
	amount := quantity * contract.Pricing.MonthlyCents
	if contract.Pricing.Prorate {
		begin, _ := time.Parse(dayLayout, from)
		finish, _ := time.Parse(dayLayout, to)
		days := int64(finish.Sub(begin) / (24 * time.Hour))
		monthDays := int64(end.Sub(start) / (24 * time.Hour))
		amount = (amount*days + monthDays/2) / monthDays
	}
	return Fee{PlanName: contract.PlanName, StartsOn: from, EndsOn: to, Quantity: quantity,
		UnitCents: contract.Pricing.MonthlyCents, FeeCents: amount}
}
