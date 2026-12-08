package billing

import "time"

const (
	PerUser    = "user"
	PerNumber  = "number"
	BySecond   = "seconds"
	CeilMinute = "ceil_minute"
)

type Pricing struct {
	MonthlyBasis string `json:"monthly_basis"`
	MonthlyCents int64  `json:"monthly_cents"`
	MinuteCents  int64  `json:"minute_cents"`
	Rounding     string `json:"rounding"`
	Prorate      bool   `json:"prorate"`
}

type Plan struct {
	ID        string      `gorm:"primaryKey" json:"id"`
	Enabled   bool        `json:"enabled"`
	Version   int         `json:"version"`
	Terms     PlanVersion `gorm:"-" json:"terms"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

func (Plan) TableName() string { return "billing_plans" }

type PlanVersion struct {
	PlanID    string    `gorm:"primaryKey" json:"plan_id"`
	Version   int       `gorm:"primaryKey;autoIncrement:false" json:"version"`
	Name      string    `json:"name"`
	Pricing   Pricing   `gorm:"embedded" json:"pricing"`
	CreatedAt time.Time `json:"created_at"`
}

func (PlanVersion) TableName() string { return "billing_plan_versions" }

type Subscription struct {
	ID          string  `gorm:"primaryKey" json:"id"`
	UserID      string  `gorm:"index" json:"user_id"`
	Username    string  `json:"username"`
	PlanID      string  `json:"plan_id,omitempty"`
	PlanVersion int     `json:"plan_version,omitempty"`
	PlanName    string  `json:"plan_name"`
	Pricing     Pricing `gorm:"embedded" json:"pricing"`
	StartsOn    string  `gorm:"index" json:"starts_on"`
	EndsOn      string  `gorm:"not null;default:''" json:"ends_on,omitempty"`
	// Keep the chosen end when a replacement shortens the effective period.
	PlannedEndsOn string    `gorm:"not null;default:''" json:"-"`
	Cancelled     bool      `gorm:"not null;default:false" json:"cancelled,omitempty"`
	Lines         []Line    `gorm:"foreignKey:SubscriptionID" json:"lines"`
	HasUsage      bool      `gorm:"->;-:migration" json:"has_usage,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

func (Subscription) TableName() string { return "billing_subscriptions" }

type SubscriptionStatement struct {
	Subscription
	Status       string `json:"status"`
	MonthlyCents int64  `json:"monthly_cents"`
	UsageCents   int64  `json:"usage_cents"`
}

type Line struct {
	SubscriptionID string `gorm:"primaryKey" json:"-"`
	NumberID       string `gorm:"primaryKey;index" json:"number_id"`
	CardID         string `json:"card_id,omitempty"`
	PoolID         string `gorm:"index" json:"pool_id"`
	Number         string `json:"number"`
	Label          string `json:"label,omitempty"`
	OutboundOnly   bool   `gorm:"not null;default:false" json:"outbound_only"`
}

func (Line) TableName() string { return "billing_lines" }

type CallCharge struct {
	RequestID        string     `gorm:"primaryKey" json:"request_id"`
	CallID           string     `gorm:"index" json:"call_id"`
	SubscriptionID   string     `gorm:"index" json:"subscription_id"`
	UserID           string     `gorm:"index:idx_billing_usage,priority:2" json:"user_id"`
	Username         string     `json:"username"`
	PlanName         string     `json:"plan_name"`
	NumberID         string     `json:"number_id"`
	CardID           string     `json:"card_id,omitempty"`
	SourceNumber     string     `json:"source_number"`
	Peer             string     `json:"peer"`
	MinuteCents      int64      `json:"minute_cents"`
	Rounding         string     `json:"rounding"`
	Month            string     `gorm:"index:idx_billing_usage,priority:1" json:"month"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	AnsweredAt       *time.Time `json:"answered_at,omitempty"`
	EndedAt          *time.Time `json:"ended_at,omitempty"`
	ConnectedSeconds int64      `json:"connected_seconds"`
	BilledSeconds    int64      `json:"billed_seconds"`
	ChargeCents      int64      `json:"charge_cents"`
	CreatedAt        time.Time  `json:"created_at"`
}

func (CallCharge) TableName() string { return "billing_call_charges" }

type Assignment struct {
	PlanID            string   `json:"plan_id"`
	Name              string   `json:"name"`
	Pricing           *Pricing `json:"pricing,omitempty"`
	StartsOn          string   `json:"starts_on"`
	EndsOn            string   `json:"ends_on,omitempty"` // Exclusive in Asia/Shanghai.
	Lines             []Line   `json:"lines"`
	IncomingNumberIDs []string `json:"incoming_number_ids"`
}

type Access struct {
	Managed      bool          `json:"managed"`
	Subscription *Subscription `json:"subscription,omitempty"`
}

type Fee struct {
	PlanName  string `json:"plan_name"`
	StartsOn  string `json:"starts_on"`
	EndsOn    string `json:"ends_on"`
	Quantity  int64  `json:"quantity"`
	UnitCents int64  `json:"unit_cents"`
	FeeCents  int64  `json:"fee_cents"`
}

type Invoice struct {
	Month            string       `json:"month"`
	UserID           string       `json:"user_id"`
	Username         string       `json:"username"`
	MonthlyCents     int64        `json:"monthly_cents"`
	UsageCents       int64        `json:"usage_cents"`
	TotalCents       int64        `json:"total_cents"`
	ConnectedSeconds int64        `json:"connected_seconds"`
	Fees             []Fee        `json:"fees"`
	Calls            []CallCharge `json:"calls"`
}
