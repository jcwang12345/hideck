package api

import (
	"errors"
	"slices"
	"strings"

	"github.com/nyaruka/phonenumbers/v2"
	"github.com/yibaiba/hideck/internal/billing"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"
)

type dialCountryOption struct {
	Region string `json:"region"`
	Name   string `json:"name"`
	Code   int    `json:"calling_code"`
}

func phoneRegions(number *phonenumbers.PhoneNumber) []string {
	var regions []string
	for _, region := range phonenumbers.GetRegionCodesForCountryCode(int(number.GetCountryCode())) {
		if region != phonenumbers.REGION_CODE_FOR_NON_GEO_ENTITY && phonenumbers.IsValidNumberForRegion(number, region) {
			regions = append(regions, region)
		}
	}
	return regions
}

func callerRegion(number string) string {
	parsed, err := phonenumbers.Parse(number, "")
	if err == nil {
		if regions := phoneRegions(parsed); len(regions) == 1 {
			return regions[0]
		}
	}
	return ""
}

func dialCountryOptions(lines []billing.Line, canadaFromUS bool) []dialCountryOption {
	options := []dialCountryOption{}
	seen := make(map[string]bool)
	for _, line := range lines {
		region := callerRegion(line.Number)
		if region == "" || seen[region] {
			continue
		}
		seen[region] = true
		name := display.Chinese.Regions().Name(language.MustParseRegion(region))
		options = append(options, dialCountryOption{region, name, phonenumbers.GetCountryCodeForRegion(region)})
	}
	if canadaFromUS && seen["US"] && !seen["CA"] {
		options = append(options, dialCountryOption{"CA", display.Chinese.Regions().Name(language.MustParseRegion("CA")), 1})
	}
	slices.SortFunc(options, func(a, b dialCountryOption) int { return strings.Compare(a.Region, b.Region) })
	return options
}

func resolveDialCountry(callee, choice string) (destination, region string, err error) {
	choice = strings.ToUpper(strings.TrimSpace(choice))
	if choice == "" && !strings.HasPrefix(callee, "+") && !strings.HasPrefix(callee, "00") {
		return "", "", dispatchAttemptError{"destination_region_required", errors.New("请输入带 + 和国家区号的完整号码，或选择被叫国家或地区")}
	}
	parsed, err := parseDialDestination(callee, choice)
	if err != nil {
		return "", "", err
	}
	regions := phoneRegions(parsed)
	switch {
	case choice != "" && !slices.Contains(regions, choice):
		return "", "", dispatchAttemptError{"invalid_destination", errors.New("被叫号码和选择的国家或地区不匹配")}
	case choice != "":
		region = choice
	case len(regions) == 1:
		region = regions[0]
	case len(regions) > 1:
		return "", "", dispatchAttemptError{"destination_region_required", errors.New("这个号码的区号由多个地区共用，请选择被叫国家或地区")}
	default:
		return "", "", dispatchAttemptError{"invalid_destination", errors.New("无法识别被叫号码的国家或地区，请检查号码")}
	}
	return phonenumbers.Format(parsed, phonenumbers.E164), region, nil
}

func parseDialDestination(callee, defaultRegion string) (*phonenumbers.PhoneNumber, error) {
	if strings.HasPrefix(callee, "00") {
		callee = "+" + callee[2:]
	}
	digits := strings.TrimPrefix(callee, "+")
	if digits != "" && strings.IndexFunc(digits, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
		if parsed, err := phonenumbers.Parse(callee, defaultRegion); err == nil && phonenumbers.IsPossibleNumber(parsed) {
			return parsed, nil
		}
	}
	return nil, dispatchAttemptError{"invalid_destination", errors.New("请输入有效的被叫号码")}
}

func resolveNANPDestination(callee string) (string, error) {
	parsed, err := parseDialDestination(callee, "US")
	if err != nil {
		return "", err
	}
	if parsed.GetCountryCode() != 1 {
		return "", dispatchAttemptError{"destination_not_allowed", errors.New("当前套餐仅支持 +1 区号")}
	}
	if phonenumbers.IsPossibleNumberWithReason(parsed) != phonenumbers.IS_POSSIBLE {
		return "", dispatchAttemptError{"invalid_destination", errors.New("请输入 +1 区号下完整的 10 位号码")}
	}
	return phonenumbers.Format(parsed, phonenumbers.E164), nil
}

func nanpNumberIDs(lines []billing.Line) []string {
	var ids []string
	for _, line := range lines {
		if strings.HasPrefix(line.Number, "+1") {
			ids = append(ids, line.NumberID)
		}
	}
	return ids
}

func authorizedCountryNumbers(lines []billing.Line, region, selected string, canadaFromUS bool) ([]string, error) {
	var numbers []string
	var usFallback []string
	for _, line := range lines {
		lineRegion := callerRegion(line.Number)
		if lineRegion == region {
			numbers = append(numbers, line.NumberID)
		} else if region == "CA" && canadaFromUS && lineRegion == "US" {
			usFallback = append(usFallback, line.NumberID)
		}
	}
	if len(numbers) == 0 {
		numbers = usFallback
	}
	if len(numbers) == 0 {
		return nil, dispatchAttemptError{"destination_country_unbound", errors.New("当前套餐未开通该国家或地区的线路")}
	}
	if selected != "" && !slices.Contains(numbers, selected) {
		return nil, dispatchAttemptError{"caller_country_mismatch", errors.New("所选主叫号码与被叫国家或地区不匹配，请改用自动选线或选择同地区的号码")}
	}
	return numbers, nil
}
