package billing

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/yibaiba/hideck/internal/identity"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const dayLayout = "2006-01-02"

var (
	ErrInvalid              = errors.New("套餐参数无效")
	ErrNotFound             = errors.New("套餐或用户不存在")
	ErrForbidden            = errors.New("当前套餐未授权此号码")
	ErrSubscriptionInactive = errors.New("当前账号没有生效的套餐，请联系管理员")
	ErrSubscriptionUsed     = errors.New("该套餐已有通话或正在计费，不能编辑或删除。可结束套餐后重新开通")
)

type Service struct {
	db   *gorm.DB
	zone *time.Location
	now  func() time.Time
}

func New(database *gorm.DB, now func() time.Time) (*Service, error) {
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	s := &Service{db: database, zone: zone, now: now}
	if err := database.AutoMigrate(&Plan{}, &PlanVersion{}, &Subscription{}, &Line{}, &CallCharge{}); err != nil {
		return nil, err
	}
	// Preserve the actual dial time in existing invoices before call history can be deleted.
	if database.Migrator().HasColumn("voice_call_records", "started_at") {
		if err := database.Exec(`
			UPDATE billing_call_charges AS b
			SET started_at = v.started_at
			FROM voice_call_records AS v
			WHERE b.started_at IS NULL AND b.ended_at IS NOT NULL
				AND v.call_id = b.call_id AND v.request_id = b.request_id AND v.user_id = b.user_id
				AND v.direction = 'outbound' AND date(v.started_at) <> '0001-01-01'
		`).Error; err != nil {
			return nil, err
		}
	}
	if err := s.seedPlans(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Service) today() string { return s.now().In(s.zone).Format(dayLayout) }

func (s *Service) Location() *time.Location { return s.zone }

func (s *Service) seedPlans() error {
	plans := []PlanVersion{
		{PlanID: "monthly-number", Version: 1, Name: "按账号包月", Pricing: Pricing{
			MonthlyBasis: PerUser, MonthlyCents: 60000, Rounding: BySecond, Prorate: true,
		}},
		{PlanID: "monthly-usage", Version: 1, Name: "按用户计时", Pricing: Pricing{
			MonthlyBasis: PerUser, MonthlyCents: 30000, MinuteCents: 60, Rounding: BySecond, Prorate: true,
		}},
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&PlanVersion{}).Where("plan_id = ? AND name = ? AND monthly_basis = ?", "monthly-number", "按号包月", PerNumber).
			UpdateColumn("name", "按账号包月").Error; err != nil {
			return err
		}
		if err := tx.Model(&Subscription{}).Where("plan_id = ? AND plan_version > 0 AND plan_name = ? AND monthly_basis = ?", "monthly-number", "按号包月", PerNumber).
			UpdateColumn("plan_name", "按账号包月").Error; err != nil {
			return err
		}
		for _, model := range []any{&PlanVersion{}, &Subscription{}} {
			if err := tx.Model(model).Where("monthly_basis = ?", PerNumber).UpdateColumn("monthly_basis", PerUser).Error; err != nil {
				return err
			}
		}
		for _, terms := range plans {
			plan := Plan{ID: terms.PlanID, Enabled: true, Version: 1}
			result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&plan)
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected == 1 {
				if err := tx.Create(&terms).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func validateTerms(name string, pricing Pricing) error {
	if strings.TrimSpace(name) == "" || len([]rune(name)) > 128 {
		return fmt.Errorf("%w：请填写最多 128 字的套餐名称", ErrInvalid)
	}
	if pricing.MonthlyCents < 0 || pricing.MonthlyCents > 100_000_000 ||
		pricing.MinuteCents < 0 || pricing.MinuteCents > 1_000_000 {
		return fmt.Errorf("%w：价格超出允许范围", ErrInvalid)
	}
	if pricing.Rounding != BySecond && pricing.Rounding != CeilMinute {
		return fmt.Errorf("%w：请选择按秒或按每通向上取整到分钟", ErrInvalid)
	}
	return nil
}

func (s *Service) Plans(ctx context.Context) ([]Plan, error) {
	database := s.db.WithContext(ctx)
	plans := make([]Plan, 0)
	if err := database.Order("created_at, id").Find(&plans).Error; err != nil {
		return nil, err
	}
	for i := range plans {
		if err := database.First(&plans[i].Terms, "plan_id = ? AND version = ?", plans[i].ID, plans[i].Version).Error; err != nil {
			return nil, err
		}
	}
	return plans, nil
}

func (s *Service) SavePlan(ctx context.Context, id, name string, pricing Pricing, enabled bool) (Plan, error) {
	pricing.MonthlyBasis = PerUser
	if err := validateTerms(name, pricing); err != nil {
		return Plan{}, err
	}
	plan := Plan{ID: id}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if id == "" {
			plan.ID, plan.Version, plan.Enabled = uuid.NewString(), 1, enabled
			if err := tx.Create(&plan).Error; err != nil {
				return err
			}
		} else {
			if err := tx.First(&plan, "id = ?", id).Error; err != nil {
				return notFound(err)
			}
			plan.Version++
			plan.Enabled = enabled
			if err := tx.Model(&plan).Updates(map[string]any{"version": plan.Version, "enabled": enabled}).Error; err != nil {
				return err
			}
		}
		plan.Terms = PlanVersion{PlanID: plan.ID, Version: plan.Version, Name: strings.TrimSpace(name), Pricing: pricing}
		return tx.Create(&plan.Terms).Error
	})
	return plan, err
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}

func (s *Service) Subscriptions(ctx context.Context, userID string) ([]Subscription, error) {
	items := make([]Subscription, 0)
	err := subscriptionRecords(s.db.WithContext(ctx)).Where("user_id = ?", userID).Order("starts_on DESC, created_at DESC").Find(&items).Error
	return items, err
}

type UserPlanSummary struct {
	Name            string   `json:"name"`
	StartsOn        string   `json:"starts_on"`
	NumberCount     int      `json:"number_count"`
	Pending         bool     `json:"pending"`
	IncomingNumbers []string `json:"incoming_numbers" gorm:"serializer:json"`
}

func (s *Service) UserPlanSummaries(ctx context.Context) (map[string]UserPlanSummary, error) {
	day := s.today()
	var rows []struct {
		UserID          string
		UserPlanSummary `gorm:"embedded"`
	}
	err := s.db.WithContext(ctx).Table("billing_subscriptions AS sub").
		Select(`sub.user_id, sub.plan_name AS name, sub.starts_on, COUNT(line.number_id) AS number_count,
			json_group_array(DISTINCT COALESCE(NULLIF(number.e164, ''), line.number)) FILTER (
				WHERE sub.starts_on <= ? AND NOT line.outbound_only AND (number.e164 <> '' OR line.number <> '')
			) AS incoming_numbers`, day).
		Joins("LEFT JOIN billing_lines AS line ON line.subscription_id = sub.id").
		Joins("LEFT JOIN resource_phone_numbers AS number ON number.id = line.number_id").
		Where("sub.cancelled = ? AND (sub.ends_on = '' OR (sub.ends_on > ? AND sub.ends_on > sub.starts_on))", false, day).
		Group("sub.id, sub.user_id, sub.plan_name, sub.starts_on").
		Order("sub.starts_on ASC, sub.id ASC").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	summaries := make(map[string]UserPlanSummary, len(rows))
	for _, row := range rows {
		// For each user the current contract sorts before scheduled changes.
		if _, ok := summaries[row.UserID]; !ok {
			row.Pending = row.StartsOn > day
			slices.Sort(row.IncomingNumbers)
			summaries[row.UserID] = row.UserPlanSummary
		}
	}
	return summaries, nil
}

func (s *Service) Access(ctx context.Context, userID string) (Access, error) {
	return currentAccess(s.db.WithContext(ctx), userID, s.today())
}

type RoutingSettings struct {
	CountryRouting bool `json:"country_routing"`
	CanadaFromUS   bool `json:"canada_from_us"`
	NANPOnly       bool `json:"nanp_only"`
}

type RoutingUpdate struct {
	CountryRouting *bool `json:"country_routing,omitempty"`
	CanadaFromUS   *bool `json:"canada_from_us,omitempty"`
	NANPOnly       *bool `json:"nanp_only,omitempty"`
}

func (s *Service) Routing(ctx context.Context, userID string) (RoutingSettings, error) {
	var user identity.User
	err := s.db.WithContext(ctx).Select("country_routing", "canada_from_us", "nanp_only").
		First(&user, "id = ? AND role = ?", userID, identity.RoleMember).Error
	return RoutingSettings{CountryRouting: user.CountryRouting, CanadaFromUS: user.CanadaFromUS, NANPOnly: user.NANPOnly}, notFound(err)
}

func (s *Service) SetRouting(ctx context.Context, userID string, update RoutingUpdate) error {
	changes := map[string]any{}
	if update.CountryRouting != nil {
		changes["country_routing"] = *update.CountryRouting
	}
	if update.CanadaFromUS != nil {
		changes["canada_from_us"] = *update.CanadaFromUS
	}
	if update.NANPOnly != nil {
		changes["nanp_only"] = *update.NANPOnly
	}
	if len(changes) == 0 {
		return ErrInvalid
	}
	result := s.db.WithContext(ctx).Model(&identity.User{}).Where("id = ? AND role = ?", userID, identity.RoleMember).
		Updates(changes)
	if result.Error == nil && result.RowsAffected == 0 {
		return ErrNotFound
	}
	return result.Error
}

func currentAccess(tx *gorm.DB, userID, day string) (Access, error) {
	var sub Subscription
	err := tx.Preload("Lines").Where("user_id = ? AND cancelled = ? AND starts_on <= ? AND (ends_on = '' OR ends_on > ?)", userID, false, day, day).
		Order("starts_on DESC").First(&sub).Error
	if err == nil {
		return Access{Managed: true, Subscription: &sub}, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return Access{}, err
	}
	var count int64
	err = tx.Model(&Subscription{}).Where("user_id = ? AND starts_on <= ? AND cancelled = ?", userID, day, false).Limit(1).Count(&count).Error
	return Access{Managed: count > 0}, err
}

func (s *Service) Assign(ctx context.Context, userID string, input Assignment) (Subscription, error) {
	today := s.today()
	if err := s.validateAssignment(input, today); err != nil {
		return Subscription{}, err
	}
	sub := Subscription{
		ID: uuid.NewString(), UserID: userID, PlanID: input.PlanID, StartsOn: input.StartsOn,
		EndsOn: input.EndsOn, PlannedEndsOn: input.EndsOn,
	}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE users SET updated_at = updated_at WHERE id = ?", userID).Error; err != nil {
			return err
		}
		var user identity.User
		if err := tx.First(&user, "id = ? AND role = ? AND disabled_at IS NULL", userID, identity.RoleMember).Error; err != nil {
			return notFound(err)
		}
		sub.Username = user.Username
		if err := assignmentTerms(tx, input, &sub); err != nil {
			return err
		}
		if err := bindSubscriptionWindow(tx, &sub, input.Lines); err != nil {
			return err
		}
		if err := setIncomingNumbers(sub.Lines, input.IncomingNumberIDs); err != nil {
			return err
		}
		if err := tx.Omit("Lines").Create(&sub).Error; err != nil {
			return err
		}
		return tx.Create(&sub.Lines).Error
	})
	return sub, err
}

func (s *Service) validateAssignment(input Assignment, firstAllowedDay string) error {
	start, err := time.ParseInLocation(dayLayout, input.StartsOn, s.zone)
	if err != nil || start.Format(dayLayout) != input.StartsOn || input.StartsOn < firstAllowedDay {
		return fmt.Errorf("%w：请选择有效的套餐生效日期", ErrInvalid)
	}
	if len(input.Lines) == 0 || len(input.Lines) > 200 {
		return fmt.Errorf("%w：请选择 1 至 200 个主叫号码", ErrInvalid)
	}
	if input.EndsOn != "" {
		end, err := time.ParseInLocation(dayLayout, input.EndsOn, s.zone)
		if err != nil || end.Format(dayLayout) != input.EndsOn || !end.After(start) {
			return fmt.Errorf("%w：请选择有效的套餐起止日期", ErrInvalid)
		}
	}
	return nil
}

func bindSubscriptionWindow(tx *gorm.DB, sub *Subscription, requested []Line) error {
	var later int64
	overlapping := tx.Model(&Subscription{}).Where("user_id = ? AND id <> ? AND starts_on >= ? AND cancelled = ? AND (ends_on = '' OR ends_on > starts_on)", sub.UserID, sub.ID, sub.StartsOn, false)
	if sub.EndsOn != "" {
		overlapping = overlapping.Where("starts_on < ?", sub.EndsOn)
	}
	if err := overlapping.Count(&later).Error; err != nil {
		return err
	}
	if later > 0 {
		return fmt.Errorf("%w：所选期间与已开通或待生效的套餐重叠，请调整起止日期", ErrInvalid)
	}
	lines, err := bindLines(tx, *sub, requested)
	if err != nil {
		return err
	}
	sub.Lines = lines
	return tx.Model(&Subscription{}).
		Where("user_id = ? AND id <> ? AND cancelled = ? AND starts_on < ? AND (ends_on = '' OR ends_on > ?)", sub.UserID, sub.ID, false, sub.StartsOn, sub.StartsOn).
		Update("ends_on", sub.StartsOn).Error
}

func assignmentTerms(tx *gorm.DB, input Assignment, sub *Subscription) error {
	if input.PlanID != "" {
		var plan Plan
		if err := tx.First(&plan, "id = ? AND enabled = ?", input.PlanID, true).Error; err != nil {
			return notFound(err)
		}
		var terms PlanVersion
		if err := tx.First(&terms, "plan_id = ? AND version = ?", plan.ID, plan.Version).Error; err != nil {
			return err
		}
		sub.PlanVersion, sub.PlanName, sub.Pricing = plan.Version, terms.Name, terms.Pricing
	}
	if input.Pricing != nil {
		sub.PlanName, sub.Pricing = strings.TrimSpace(input.Name), *input.Pricing
	}
	sub.Pricing.MonthlyBasis = PerUser
	return validateTerms(sub.PlanName, sub.Pricing)
}

func bindLines(tx *gorm.DB, sub Subscription, requested []Line) ([]Line, error) {
	seen := make(map[string]bool, len(requested))
	lines := make([]Line, 0, len(requested))
	for _, input := range requested {
		if input.NumberID == "" || input.PoolID == "" || seen[input.NumberID] {
			return nil, fmt.Errorf("%w：号码绑定不能为空或重复", ErrInvalid)
		}
		seen[input.NumberID] = true
		line := Line{SubscriptionID: sub.ID, NumberID: input.NumberID, PoolID: input.PoolID}
		var source struct{ Number, Label, CardID string }
		query := tx.Table("resource_number_pool_members AS m").Select("n.e164 AS number, n.label, sp.card_container_id AS card_id").
			Joins("JOIN resource_number_pools AS p ON p.id = m.number_pool_id AND p.enabled = ?", true).
			Joins("JOIN resource_phone_numbers AS n ON n.id = m.phone_number_id").
			Joins("JOIN resource_subscription_profiles AS sp ON sp.id = n.subscription_profile_id").
			Where("m.phone_number_id = ? AND m.number_pool_id = ? AND m.enabled = ? AND n.status NOT IN ?", input.NumberID, input.PoolID, true, []string{"disabled", "suspended"})
		if err := query.Scan(&source).Error; err != nil {
			return nil, err
		}
		if source.Number == "" {
			return nil, fmt.Errorf("%w：所选号码已移出号码池或未绑定 SIM 档案", ErrInvalid)
		}
		line.Number, line.Label, line.CardID = source.Number, source.Label, source.CardID
		lines = append(lines, line)
	}
	return lines, nil
}

func (s *Service) End(ctx context.Context, userID, id, day string) error {
	today := s.today()
	if day == "" {
		day = today
	}
	if date, err := time.ParseInLocation(dayLayout, day, s.zone); err != nil || date.Format(dayLayout) != day || day < today {
		return fmt.Errorf("%w：结束日期早于今天或格式无效", ErrInvalid)
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var sub Subscription
		if err := tx.First(&sub, "id = ? AND user_id = ?", id, userID).Error; err != nil {
			return notFound(err)
		}
		end := max(day, sub.StartsOn)
		if sub.EndsOn == end && end > sub.StartsOn && sub.PlannedEndsOn != end {
			return tx.Model(&sub).Update("planned_ends_on", end).Error
		}
		if sub.EndsOn != "" && sub.EndsOn <= end {
			return nil
		}
		cancelFuture := end == sub.StartsOn && today < sub.StartsOn
		updates := map[string]any{"ends_on": end, "cancelled": cancelFuture}
		if !cancelFuture {
			updates["planned_ends_on"] = end
		}
		if err := tx.Model(&sub).Updates(updates).Error; err != nil {
			return err
		}
		if cancelFuture {
			return restorePreviousSubscription(tx, sub, "")
		}
		return nil
	})
}
