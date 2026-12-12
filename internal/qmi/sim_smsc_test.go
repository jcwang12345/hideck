package qmicore

import (
	"bytes"
	"testing"

	"github.com/yibaiba/hideck/pkg/smscodec"
)

func TestSIMSMSCRecordUsesOnlyPresentServiceCenter(t *testing.T) {
	record := bytes.Repeat([]byte{0xff}, 33)
	params := record[len(record)-28:]
	params[0] = 0xfd
	copy(params[1:13], smscodec.EncodeAddress("+12025550101"))
	copy(params[13:25], smscodec.EncodeAddress("+12025550123"))
	if got := smsCenterFromRecord(record); got != "+12025550123" {
		t.Fatalf("decoded service center = %q", got)
	}
	params[0] = 0xff
	if got := smsCenterFromRecord(record); got != "" {
		t.Fatalf("absent service center = %q", got)
	}
	params[0], params[13] = 0xfd, 0xff
	if got := smsCenterFromRecord(record); got != "" {
		t.Fatalf("invalid service center = %q", got)
	}
	if got := smsCenterFromRecord(record[:27]); got != "" {
		t.Fatalf("truncated record decoded as %q", got)
	}
}
