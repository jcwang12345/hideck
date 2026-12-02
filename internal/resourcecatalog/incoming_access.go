package resourcecatalog

import (
	"context"
	"net/url"
	"strings"

	"github.com/nyaruka/phonenumbers/v2"
)

// CanReceiveIncoming checks the current pool grants for the live SIM and called number.
func (s *Service) CanReceiveIncoming(ctx context.Context, userID, iccid, callee, detectedNumber string) (bool, error) {
	numberID, err := s.IncomingNumberID(ctx, iccid, callee, detectedNumber)
	if err != nil || numberID == "" {
		return false, err
	}
	var count int64
	err = s.database.WithContext(ctx).Table("resource_number_pool_members AS members").
		Joins("JOIN resource_number_pools AS pools ON pools.id = members.number_pool_id AND pools.enabled = ?", true).
		Joins("JOIN resource_number_pool_users AS grants ON grants.number_pool_id = pools.id AND grants.enabled = ?", true).
		Where("members.phone_number_id = ? AND members.enabled = ? AND grants.user_id = ?", numberID, true, userID).
		Count(&count).Error
	return count > 0, err
}

func (s *Service) IncomingNumberID(ctx context.Context, iccid, callee, detectedNumber string) (string, error) {
	type numberIdentity struct {
		ID     string
		E164   string
		Status string
		IMSI   string
	}
	var numbers []numberIdentity
	db := s.database.WithContext(ctx)
	query := db.Table("resource_phone_numbers AS nums").
		Select("nums.id, nums.e164, nums.status, profiles.imsi").
		Joins("JOIN resource_subscription_profiles AS profiles ON profiles.id = nums.subscription_profile_id").
		Where("profiles.iccid = ? AND profiles.present = ? AND profiles.active = ?", iccid, true, true)
	if ValidE164(detectedNumber) {
		query = query.Where("nums.e164 = ?", detectedNumber)
	}
	if err := query.Scan(&numbers).Error; err != nil {
		return "", err
	}
	if len(numbers) == 0 {
		return "", nil
	}
	called := incomingCalledUser(callee)
	var numberID string
	for _, number := range numbers {
		// An empty destination or the SIM's own IMSI can identify one line
		// only when the entire active profile has a single catalogued number.
		singleLine := len(numbers) == 1 && (called == "" || called == number.IMSI)
		if !singleLine && !matchesCalledNumber(called, number.E164) {
			continue
		}
		if numberID != "" || smsNumberDisabled(number.Status) {
			return "", nil
		}
		numberID = number.ID
	}
	return numberID, nil
}

func incomingCalledUser(value string) string {
	value = strings.TrimSpace(value)
	if _, rest, ok := strings.Cut(value, "<"); ok {
		value = strings.TrimSuffix(strings.TrimSpace(rest), ">")
	}
	lower := strings.ToLower(value)
	for _, prefix := range []string{"sip:", "sips:", "tel:"} {
		if strings.HasPrefix(lower, prefix) {
			value = value[len(prefix):]
			break
		}
	}
	if i := strings.IndexAny(value, "@;?"); i >= 0 {
		value = value[:i]
	}
	if decoded, err := url.PathUnescape(value); err == nil {
		value = decoded
	}
	return strings.TrimSpace(value)
}

func matchesCalledNumber(called, e164 string) bool {
	if called == e164 || called == strings.TrimPrefix(e164, "+") {
		return true
	}
	if called == "" || strings.HasPrefix(called, "+") || strings.IndexFunc(called, func(r rune) bool {
		return r < '0' || r > '9'
	}) >= 0 {
		return false
	}
	known, err := phonenumbers.Parse(e164, "")
	if err != nil {
		return false
	}
	parsed, err := phonenumbers.Parse(called, phonenumbers.GetRegionCodeForNumber(known))
	return err == nil && phonenumbers.Format(parsed, phonenumbers.E164) == e164
}
