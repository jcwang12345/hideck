package voice

import "testing"

func TestInboundSDPAnswerUsesBoundControlPort(t *testing.T) {
	const sample = "v=0\r\no=hideck 0 0 IN IP6 2001:db8::1\r\nm=audio 4000 RTP/AVP 0\r\nc=IN IP6 2001:db8::1\r\na=rtcp:4001\r\nm=video 5000 RTP/AVP 96\r\na=rtcp:5001"
	const want = "v=0\r\no=- 123456 1 IN IP6 2001:db8::1\r\nm=audio 4000 RTP/AVP 0\r\nc=IN IP6 2001:db8::1\r\na=rtcp:49001\r\nm=video 5000 RTP/AVP 96\r\na=rtcp:5001\r\n"
	if got := finalizeInboundSDPAnswer([]byte(sample), 49001, 123456); got != want {
		t.Fatalf("SDP answer = %q, want %q", got, want)
	}
}
