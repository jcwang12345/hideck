package db

import (
	"errors"
	"strings"

	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"gorm.io/gorm"
)

// GetOutboundSourceNumber also supports SIM profiles with an explicitly mapped
// number in the voice inventory but no learned MSISDN from IMS or the modem.
func GetOutboundSourceNumber(identity SMSIdentity) (string, error) {
	number, err := GetPhoneNumberForSMSIdentity(identity)
	if err != nil || number != "" || DB == nil {
		return number, err
	}
	var numbers []string
	err = DB.Model(&resourcecatalog.PhoneNumber{}).
		Joins("JOIN resource_subscription_profiles AS p ON p.id = resource_phone_numbers.subscription_profile_id").
		Where("p.iccid = ? AND p.present = ?", CanonicalICCID(identity.ICCID), true).
		Limit(2).Pluck("resource_phone_numbers.e164", &numbers).Error
	if err != nil || len(numbers) != 1 {
		return "", err
	}
	return strings.TrimSpace(numbers[0]), nil
}

// GetPhoneNumberForSMSIdentity prefers the captured ICCID over an IMSI that
// may be reused across profiles. It falls back to IMSI only without an exact hit.
func GetPhoneNumberForSMSIdentity(identity SMSIdentity) (string, error) {
	iccid := CanonicalICCID(identity.ICCID)
	if phone, err := getCardPolicyPhoneOverride(iccid); err != nil || phone != "" {
		return phone, err
	}
	if phone, err := GetLearnedPhoneNumberByICCID(iccid); err != nil || phone != "" {
		return phone, err
	}
	return getMatchingIMSIPhoneNumber(strings.TrimSpace(identity.IMSI), iccid)
}

func GetLearnedPhoneNumberByICCID(iccid string) (string, error) {
	iccid = CanonicalICCID(iccid)
	if phone, err := getSIMSubscriptionPhoneNumberByICCID(iccid); err != nil || phone != "" {
		return phone, err
	}
	return getPendingPhoneNumberByICCID(iccid)
}

func getMatchingIMSIPhoneNumber(imsi, capturedICCID string) (string, error) {
	if DB == nil || imsi == "" {
		return "", nil
	}
	var subscription SIMSubscription
	err := DB.Select("phone_number", "current_iccid").Where("imsi = ?", imsi).
		Limit(1).Take(&subscription).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	boundICCID := CanonicalICCID(subscription.CurrentICCID)
	if capturedICCID != "" && boundICCID != "" && boundICCID != capturedICCID {
		return "", nil
	}
	if phone, err := getCardPolicyPhoneOverride(boundICCID); err != nil || phone != "" {
		return phone, err
	}
	return strings.TrimSpace(subscription.PhoneNumber), nil
}

func getPendingPhoneNumberByICCID(iccid string) (string, error) {
	if DB == nil || iccid == "" {
		return "", nil
	}
	var pending PendingPhoneNumber
	err := DB.Select("phone_number").
		Where("iccid = ? AND COALESCE(phone_number, '') <> ''", iccid).
		Limit(1).Take(&pending).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", nil
	}
	return strings.TrimSpace(pending.PhoneNumber), err
}
