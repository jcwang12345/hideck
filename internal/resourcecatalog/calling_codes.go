package resourcecatalog

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/nyaruka/phonenumbers/v2"
)

var (
	ErrDestinationNotAllowed = errors.New("当前主叫号码未开放目标区号")
	ErrDestinationUnknown    = errors.New("无法识别目标号码的区号，请输入完整国际号码（+区号和号码）")
	supportedCallingCodes    = phonenumbers.GetSupportedCallingCodes()
)

func normalizeAllowedCallingCodes(input []string) ([]string, error) {
	if input == nil {
		return nil, nil
	}
	seen := make(map[int]bool)
	codes := make([]int, 0, len(input))
	for _, value := range input {
		value = strings.TrimSpace(value)
		code, err := strconv.Atoi(strings.TrimPrefix(value, "+"))
		if err != nil || !supportedCallingCodes[code] || value != "+"+strconv.Itoa(code) {
			return nil, fmt.Errorf("resource catalog: 无效的国际区号 %q，请使用 +1、+44 这样的格式", value)
		}
		if !seen[code] {
			seen[code] = true
			codes = append(codes, code)
		}
	}
	sort.Ints(codes)
	result := make([]string, 0, len(codes))
	for _, code := range codes {
		result = append(result, "+"+strconv.Itoa(code))
	}
	return result, nil
}

// OutboundDestination checks the calling code and returns the actual dial
// string. Whitelisted local numbers are sent in E.164 so the network dials
// the same destination the policy evaluated.
func (number PhoneNumber) OutboundDestination(callee, region string) (string, error) {
	if len(number.AllowedCallingCodes) == 0 {
		return callee, nil
	}
	value := strings.TrimSpace(callee)
	if strings.HasPrefix(value, "00") {
		value = "+" + value[2:]
	}
	digits := strings.TrimPrefix(value, "+")
	if digits == "" || strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
		return "", ErrDestinationUnknown
	}
	if region == "" && !strings.HasPrefix(value, "+") {
		if source, err := phonenumbers.Parse(number.E164, ""); err == nil {
			region = phonenumbers.GetRegionCodeForNumber(source)
			if region == "" {
				region = phonenumbers.GetRegionCodeForCountryCode(int(source.GetCountryCode()))
			}
		}
	}
	target, err := phonenumbers.Parse(value, region)
	if err != nil || phonenumbers.IsPossibleNumberWithReason(target) != phonenumbers.IS_POSSIBLE {
		return "", ErrDestinationUnknown
	}
	code := "+" + strconv.Itoa(int(target.GetCountryCode()))
	for _, allowed := range number.AllowedCallingCodes {
		if allowed == code {
			return phonenumbers.Format(target, phonenumbers.E164), nil
		}
	}
	return "", fmt.Errorf("%w（%s）", ErrDestinationNotAllowed, code)
}
