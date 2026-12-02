package billing

import (
	"context"
	"slices"
	"sort"
)

type CardInvoiceFee struct {
	Fee
	Username string `json:"username"`
	Number   string `json:"number,omitempty"`
}

type CardInvoice struct {
	Month            string           `json:"month"`
	Key              string           `json:"key"`
	CardID           string           `json:"card_id,omitempty"`
	DeviceID         string           `json:"device_id,omitempty"`
	Numbers          []string         `json:"numbers"`
	CallCount        int              `json:"call_count"`
	ConnectedSeconds int64            `json:"connected_seconds"`
	BilledSeconds    int64            `json:"billed_seconds"`
	MonthlyCents     int64            `json:"monthly_cents"`
	UsageCents       int64            `json:"usage_cents"`
	TotalCents       int64            `json:"total_cents"`
	Fees             []CardInvoiceFee `json:"fees"`
	Calls            []CallCharge     `json:"calls"`
}

type invoiceCardSources struct {
	numberCards map[string]string
	callCards   map[string]string
	cardDevices map[string]string
}

func (s *Service) cardInvoiceSources(ctx context.Context, month, userID string) (invoiceCardSources, error) {
	sources := invoiceCardSources{make(map[string]string), make(map[string]string), make(map[string]string)}
	database := s.db.WithContext(ctx)
	var numbers []struct{ ID, CardID string }
	if err := database.Table("resource_phone_numbers AS n").Select("n.id, p.card_container_id AS card_id").
		Joins("JOIN resource_subscription_profiles AS p ON p.id = n.subscription_profile_id").Scan(&numbers).Error; err != nil {
		return sources, err
	}
	for _, number := range numbers {
		sources.numberCards[number.ID] = number.CardID
	}
	var devices []struct{ ID, LastDeviceID string }
	if err := database.Table("resource_card_containers").Select("id, last_device_id").Scan(&devices).Error; err != nil {
		return sources, err
	}
	for _, card := range devices {
		sources.cardDevices[card.ID] = card.LastDeviceID
	}
	// Older charges lack a card snapshot. Match them to the actual call
	// before falling back to the catalog.
	var calls []struct{ RequestID, CardID string }
	query := database.Table("billing_call_charges AS c").Select("c.request_id, v.card_id").
		Joins("JOIN voice_call_records AS v ON v.call_id = c.call_id AND v.request_id = c.request_id AND v.user_id = c.user_id").
		Where("c.month = ? AND c.ended_at IS NOT NULL AND COALESCE(c.card_id, '') = '' AND COALESCE(v.card_id, '') <> ''", month)
	if userID != "" {
		query = query.Where("c.user_id = ?", userID)
	}
	if err := query.Scan(&calls).Error; err != nil {
		return sources, err
	}
	for _, call := range calls {
		sources.callCards[call.RequestID] = call.CardID
	}
	return sources, nil
}

func (s *Service) CardInvoices(ctx context.Context, month, userID string) ([]CardInvoice, error) {
	ledger, err := s.loadMonthlyLedger(ctx, month, userID)
	if err != nil {
		return nil, err
	}
	sources, err := s.cardInvoiceSources(ctx, ledger.month, userID)
	if err != nil {
		return nil, err
	}
	groups := make(map[string]*CardInvoice)
	invoice := func(cardID string, userFee bool) *CardInvoice {
		key := "card:" + cardID
		if cardID == "" {
			key = "unknown-card"
		}
		if userFee {
			key = "user-fee"
		}
		if groups[key] == nil {
			groups[key] = &CardInvoice{Key: key, CardID: cardID, DeviceID: sources.cardDevices[cardID],
				Month: ledger.month, Numbers: []string{}, Fees: []CardInvoiceFee{}, Calls: []CallCharge{}}
		}
		return groups[key]
	}
	for _, contract := range ledger.contracts {
		fee, billed := ledger.fees[contract.ID]
		if !billed {
			continue
		}
		row := invoice("", true)
		row.MonthlyCents += fee.FeeCents
		row.Fees = append(row.Fees, CardInvoiceFee{Fee: fee, Username: contract.Username})
	}
	for _, call := range ledger.usage {
		cardID := call.CardID
		if cardID == "" {
			cardID = sources.callCards[call.RequestID]
		}
		if cardID == "" {
			cardID = sources.numberCards[call.NumberID]
		}
		row := invoice(cardID, false)
		row.CallCount++
		row.ConnectedSeconds += call.ConnectedSeconds
		row.BilledSeconds += call.BilledSeconds
		row.UsageCents += call.ChargeCents
		row.Calls = append(row.Calls, call)
		addInvoiceNumber(row, call.SourceNumber)
	}
	items := make([]CardInvoice, 0, len(groups))
	for _, row := range groups {
		slices.Sort(row.Numbers)
		row.TotalCents = row.MonthlyCents + row.UsageCents
		items = append(items, *row)
	}
	sort.Slice(items, func(i, j int) bool {
		if (items[i].CardID == "") != (items[j].CardID == "") {
			return items[i].CardID != ""
		}
		if items[i].DeviceID != items[j].DeviceID {
			return items[i].DeviceID < items[j].DeviceID
		}
		return items[i].Key < items[j].Key
	})
	return items, nil
}

func addInvoiceNumber(invoice *CardInvoice, number string) {
	if number != "" && !slices.Contains(invoice.Numbers, number) {
		invoice.Numbers = append(invoice.Numbers, number)
	}
}
