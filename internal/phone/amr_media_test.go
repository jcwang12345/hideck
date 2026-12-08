package phone

import (
	"strings"
	"testing"
)

func TestAMRMediaPayloadConversionAndClockScaling(t *testing.T) {
	for _, test := range []struct {
		name       string
		sampleRate int
		pcmSamples int
	}{
		{name: "AMR", sampleRate: 8000, pcmSamples: 160},
		{name: "AMR-WB", sampleRate: 16000, pcmSamples: 320},
	} {
		t.Run(test.name, func(t *testing.T) {
			codec := &vectorRealtimeCodec{sampleRate: test.sampleRate, pcmSamples: test.pcmSamples}
			endpoint := rtpEndpoint{Codec: test.name, ClockRate: test.sampleRate}
			browser := make([]byte, 160)
			for index := range browser {
				browser[index] = pcmToMuLaw(int16(index * 10))
			}
			toIMS, err := browserPayloadForIMS(browser, endpoint, codec)
			if err != nil {
				t.Fatal(err)
			}
			if len(codec.encodedPCM) != test.pcmSamples || string(toIMS) != "encoded" {
				t.Fatalf("encoded samples=%d payload=%q", len(codec.encodedPCM), toIMS)
			}
			fromIMS, err := imsPayloadForBrowser([]byte("frame"), endpoint, codec)
			if err != nil {
				t.Fatal(err)
			}
			if len(fromIMS) != 160 {
				t.Fatalf("browser samples=%d, want 160", len(fromIMS))
			}
			if got := scaleTimestamp(160, browserClockRate, test.sampleRate); got != uint32(test.sampleRate/50) {
				t.Fatalf("outbound timestamp=%d", got)
			}
			if got := scaleTimestamp(uint32(test.sampleRate/50), test.sampleRate, browserClockRate); got != 160 {
				t.Fatalf("inbound timestamp=%d", got)
			}
		})
	}
}

func TestAMRAttachRejectsMissingEncoderExplicitly(t *testing.T) {
	session := &MediaSession{}
	_, err := session.createRealtimeCodec(rtpEndpoint{Codec: "AMR-WB", ClockRate: 16000})
	if err == nil || !strings.Contains(err.Error(), "AMR-WB") || !strings.Contains(err.Error(), "unavailable encoder") {
		t.Fatalf("error = %v", err)
	}
}

func TestInboundG711PreferenceKeepsAMRFallback(t *testing.T) {
	manager, err := NewMediaManager(MediaOptions{
		UDPAddress: "127.0.0.1:0", RealtimeCodecs: []string{"AMR-WB"},
		NewRealtimeCodec: func(_, _ string) (RealtimeCodec, error) {
			return &vectorRealtimeCodec{sampleRate: 16000, pcmSamples: 320}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	session, err := manager.CreateHeadless("inbound-qa")
	if err != nil {
		t.Fatal(err)
	}
	wideband := amrEndpointSDP(40000, "AMR-WB", 104, 16000)
	mixed := strings.Replace(wideband, "RTP/AVP 104", "RTP/AVP 104 0", 1)
	for _, test := range []struct {
		sdp        string
		preferG711 bool
		want       string
	}{
		{mixed, true, "PCMU"},
		{wideband, true, "AMR-WB"},
		{mixed, false, "AMR-WB"},
	} {
		if err := session.attach(test.sdp, test.preferG711); err != nil {
			t.Fatal(err)
		}
		if endpoint, _, ok := session.endpoint(); !ok || endpoint.Codec != test.want {
			t.Fatalf("codec = %q, attached = %t, want %q", endpoint.Codec, ok, test.want)
		}
	}
}

type vectorRealtimeCodec struct {
	sampleRate int
	pcmSamples int
	encodedPCM []int16
}

func (codec *vectorRealtimeCodec) SampleRate() int { return codec.sampleRate }

func (codec *vectorRealtimeCodec) Decode([]byte) ([]int16, error) {
	pcm := make([]int16, codec.pcmSamples)
	for index := range pcm {
		pcm[index] = int16(index * 10)
	}
	return pcm, nil
}

func (codec *vectorRealtimeCodec) Encode(pcm []int16) ([]byte, error) {
	codec.encodedPCM = append([]int16(nil), pcm...)
	return []byte("encoded"), nil
}

func (codec *vectorRealtimeCodec) Close() error { return nil }
