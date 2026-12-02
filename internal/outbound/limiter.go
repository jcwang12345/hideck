package outbound

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"time"
)

type Event struct {
	At    time.Time `json:"at"`
	Units int       `json:"units"`
}

type Key struct {
	ICCID       string
	Kind        Kind
	LegacyICCID string
}

// Update must serialize read-modify-write across callers and persist atomically.
// An error from apply must leave the stored history unchanged.
type Store interface {
	Update(context.Context, Key, func([]Event) ([]Event, error)) error
}

type Request struct {
	ICCID        string
	SourceNumber string
	Kind         Kind
	Units        int
}

type LimitedError struct {
	Kind       Kind
	Reason     string
	Detail     string
	RetryAfter time.Duration
}

func (e *LimitedError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	label := "短信发送"
	if e.Kind == Call {
		label = "外呼"
	}
	if e.Reason == "request_too_large" {
		return label + "分段数量超过单卡额度，请缩短内容或调整限流配置"
	}
	return fmt.Sprintf("本 SIM 的%s已达到限流额度（%s），请在 %d 秒后重试", label, e.Reason, e.RetrySeconds())
}

func (e *LimitedError) RetrySeconds() int64 { return int64(math.Ceil(e.RetryAfter.Seconds())) }

type Limiter struct {
	store     Store
	config    Config
	now       func() time.Time
	callDay   *time.Location
	callCap   int
	smsWindow *time.Location
	smsQuiet  SMSQuietHours
}

func New(store Store, config Config, now func() time.Time) (*Limiter, error) {
	if store == nil {
		return nil, errors.New("outbound limits: persistent store is required")
	}
	policy, err := config.normalized()
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	limiter := &Limiter{store: store, config: policy, now: now}
	if quota := policy.CallNumberDaily; quota != nil {
		zone := quota.Zone
		if zone == "" {
			zone = defaultCallNumberDailyZone
		}
		limiter.callDay, err = time.LoadLocation(zone)
		if err != nil || zone == "Local" || quota.PerDay < 0 || quota.PerDay > MaxCallNumberDailyLimit {
			return nil, errors.New("outbound limits: invalid call_number_daily timezone or per_day")
		}
		limiter.callCap = quota.PerDay
		if limiter.callCap == 0 {
			limiter.callCap = DefaultCallNumberDailyLimit
		}
	}
	if hours := policy.SMSQuietHours; hours != nil {
		limiter.smsWindow, err = time.LoadLocation(hours.Zone)
		if err != nil || hours.Zone == "" || hours.Zone == "Local" || hours.StartHour < 0 || hours.EndHour > 23 || hours.StartHour >= hours.EndHour {
			return nil, errors.New("outbound limits: invalid sms_quiet_hours timezone or hours")
		}
		limiter.smsQuiet = *hours
	}
	return limiter, nil
}

func (l *Limiter) RequiresSourceNumber() bool { return l.callDay != nil }

func (l *Limiter) CallNumberDailyLimit() CallNumberDaily {
	if l.callDay == nil {
		return CallNumberDaily{Zone: defaultCallNumberDailyZone}
	}
	return CallNumberDaily{PerDay: l.callCap, Zone: l.callDay.String()}
}

func (l *Limiter) WithCallNumberDailyLimit(perDay int) (*Limiter, error) {
	cfg := l.config
	quota := l.CallNumberDailyLimit()
	quota.PerDay = perDay
	cfg.CallNumberDaily = &quota
	return New(l.store, cfg, l.now)
}

var sourceE164 = regexp.MustCompile(`^\+[1-9][0-9]{5,14}$`)

func (l *Limiter) consumeCallNumber(ctx context.Context, request Request, iccid string) error {
	if !sourceE164.MatchString(request.SourceNumber) {
		return errors.New("当前 SIM 未确认主叫号码，请在卡策略填写带国家区号的本机号码")
	}
	key := Key{ICCID: fmt.Sprintf("number:%x", sha256.Sum256([]byte(request.SourceNumber))), Kind: Call, LegacyICCID: iccid}
	return l.store.Update(ctx, key, func(events []Event) ([]Event, error) {
		now := l.now().In(l.callDay)
		start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, l.callDay)
		end := start.AddDate(0, 0, 1)
		kept := make([]Event, 0, len(events)+1)
		used := 0
		for _, event := range events {
			if event.Units <= 0 {
				return nil, errors.New("outbound limits: corrupt usage history")
			}
			if !event.At.Before(start) {
				kept = append(kept, event)
				used += event.Units
			}
		}
		if request.Units > l.callCap-used {
			return nil, &LimitedError{Kind: Call, Reason: "source_number_daily", RetryAfter: end.Sub(now), Detail: fmt.Sprintf("本主叫号码今日外呼已达到 %d 次上限，请于 %s 次日 00:00 后重试", l.callCap, l.callDay)}
		}
		kept = append(kept, Event{At: now, Units: request.Units})
		sort.SliceStable(kept, func(i, j int) bool { return kept[i].At.Before(kept[j].At) })
		return kept, nil
	})
}

func (l *Limiter) CheckSMSWindow() error {
	if l.smsWindow == nil {
		return nil
	}
	now := l.now().In(l.smsWindow)
	hours := l.smsQuiet
	if now.Hour() < hours.StartHour || now.Hour() >= hours.EndHour {
		return nil
	}
	end := time.Date(now.Year(), now.Month(), now.Day(), hours.EndHour, 0, 0, 0, l.smsWindow)
	return &LimitedError{Kind: SMS, Reason: "sms_quiet_hours", RetryAfter: end.Sub(now), Detail: fmt.Sprintf("%s %02d:00–%02d:00 禁止发送短信", l.smsWindow, hours.StartHour, hours.EndHour)}
}

// Consume records an outbound attempt before dispatch. Failed and uncertain
// attempts remain counted; protocol retries within that attempt are not charged again.
func (l *Limiter) Consume(ctx context.Context, request Request) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if request.Kind != Call && request.Kind != SMS {
		return errors.New("outbound limits: invalid traffic kind")
	}
	if request.Units <= 0 {
		return errors.New("outbound limits: units must be positive")
	}
	id := CanonicalICCID(request.ICCID)
	if request.Kind == SMS {
		if err := l.CheckSMSWindow(); err != nil {
			return err
		}
	}
	if request.Kind == Call && l.RequiresSourceNumber() {
		if id == "" {
			return errors.New("尚未识别 SIM，无法确认主叫号码")
		}
		return l.consumeCallNumber(ctx, request, id)
	}
	limit := l.limitFor(id, request.Kind)
	if limit.Disabled != nil && *limit.Disabled {
		return nil
	}
	if id == "" {
		return errors.New("尚未识别 SIM 的 ICCID，无法记录外发额度，请等待设备就绪")
	}
	if request.Units > limit.PerHour || request.Units > limit.PerDay {
		return &LimitedError{Kind: request.Kind, Reason: "request_too_large"}
	}
	return l.store.Update(ctx, Key{ICCID: id, Kind: request.Kind}, func(events []Event) ([]Event, error) {
		return consumeHistory(events, historyRequest{Request: request, Limit: limit, Now: l.now()})
	})
}

func (l *Limiter) limitFor(id string, kind Kind) Limit {
	policy := l.config.Policy
	if card, ok := l.config.Cards[id]; ok {
		policy = card
	}
	if kind == Call {
		return policy.Calls
	}
	return policy.SMS
}

type historyRequest struct {
	Request
	Limit Limit
	Now   time.Time
}

type usageWindow struct {
	duration time.Duration
	limit    int
	reason   string
}

func consumeHistory(events []Event, request historyRequest) ([]Event, error) {
	kept := make([]Event, 0, len(events)+1)
	var latest time.Time
	for _, event := range events {
		if event.Units <= 0 {
			return nil, errors.New("outbound limits: corrupt usage history")
		}
		if event.At.After(latest) {
			latest = event.At
		}
		if event.At.After(request.Now.Add(-24 * time.Hour)) {
			kept = append(kept, event)
		}
	}
	deadline := latest.Add(time.Duration(request.Limit.IntervalSeconds) * time.Second)
	reason := "最小间隔"
	for _, window := range []usageWindow{
		{time.Hour, request.Limit.PerHour, "滚动一小时"}, {24 * time.Hour, request.Limit.PerDay, "滚动24小时"},
	} {
		until := windowDeadline(kept, request, window)
		if until.After(deadline) {
			deadline, reason = until, window.reason
		}
	}
	if deadline.After(request.Now) {
		return nil, &LimitedError{Kind: request.Kind, Reason: reason, RetryAfter: deadline.Sub(request.Now)}
	}
	return append(kept, Event{At: request.Now, Units: request.Units}), nil
}

func windowDeadline(events []Event, request historyRequest, window usageWindow) time.Time {
	used := 0
	for _, event := range events {
		if event.At.After(request.Now.Add(-window.duration)) {
			used += event.Units
		}
	}
	for _, event := range events {
		if used <= window.limit-request.Units {
			break
		}
		if !event.At.After(request.Now.Add(-window.duration)) {
			continue
		}
		used -= event.Units
		if used <= window.limit-request.Units {
			return event.At.Add(window.duration)
		}
	}
	return time.Time{}
}
