package voice

import (
	"fmt"
	"strings"
	"time"
)

func isEarlySessionDisposition(value string) bool {
	disposition, _, _ := strings.Cut(value, ";")
	return strings.EqualFold(strings.TrimSpace(disposition), "early-session")
}

// RFC 3959 §4 refuses a separate early-session offer by answering with all ports zero.
func refuseEarlySessionSDP(offer string) []byte {
	var mediaLines strings.Builder
	for _, line := range splitSDPTextLines(offer) {
		fields := strings.Fields(line)
		if len(fields) >= 4 && strings.HasPrefix(fields[0], "m=") {
			fmt.Fprintf(&mediaLines, "%s 0 %s %s\r\n", fields[0], fields[2], fields[3])
		}
	}
	if mediaLines.Len() == 0 {
		return nil
	}
	return []byte(fmt.Sprintf("v=0\r\no=- %d 0 IN IP4 0.0.0.0\r\ns=-\r\nc=IN IP4 0.0.0.0\r\nt=0 0\r\n%s",
		time.Now().UnixNano(), mediaLines.String()))
}
