package config

import (
	"testing"

	"github.com/spf13/viper"
)

func TestOutboundLimitsDecodePerCardAndExplicitDisable(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)
	path := writeTempConfig(t, `outbound_limits:
  call_number_daily:
    per_day: 100
    timezone: Asia/Shanghai
  sms_quiet_hours:
    timezone: America/New_York
    start_hour: 8
    end_hour: 21
  calls:
    per_hour: 40
  sms:
    disabled: true
  cards:
    "8986001234567890123":
      sms:
        disabled: false
        per_day: 200
`)
	config, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	limits := config.OutboundLimits
	if limits.CallNumberDaily == nil || limits.CallNumberDaily.PerDay != 100 || limits.CallNumberDaily.Zone != "Asia/Shanghai" ||
		limits.SMSQuietHours == nil || limits.SMSQuietHours.Zone != "America/New_York" || limits.SMSQuietHours.StartHour != 8 || limits.SMSQuietHours.EndHour != 21 {
		t.Fatalf("daily number and SMS window settings were not decoded: %+v", limits)
	}
	if limits.Calls.PerHour != 40 || limits.SMS.Disabled == nil || !*limits.SMS.Disabled {
		t.Fatalf("limits=%+v", limits)
	}
	card := limits.Cards["8986001234567890123"]
	if card.SMS.PerDay != 200 || card.SMS.Disabled == nil || *card.SMS.Disabled {
		t.Fatalf("card=%+v", card)
	}
}
