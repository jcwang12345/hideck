package phone

import (
	"github.com/pion/rtp"
	"github.com/yibaiba/hideck/pkg/g711"
)

const sharedFrameBuffer = 3

type sharedAudio struct {
	primary, guest             *MediaSession
	primaryFrames, guestFrames chan []byte
	guestClock                 browserRTPClock
}

func (s *MediaSession) attachSharedAudio(guest *MediaSession) {
	group := &sharedAudio{primary: s, guest: guest,
		primaryFrames: make(chan []byte, sharedFrameBuffer), guestFrames: make(chan []byte, sharedFrameBuffer)}
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	guest.relayMu.Lock()
	defer guest.relayMu.Unlock()
	s.sharedAudio, guest.sharedAudio = group, group
	s.uplinkReclock = true
}

func (s *MediaSession) detachSharedAudio(guest *MediaSession) {
	s.relayMu.Lock()
	defer s.relayMu.Unlock()
	guest.relayMu.Lock()
	defer guest.relayMu.Unlock()
	s.sharedAudio, guest.sharedAudio = nil, nil
}

func queueSharedFrame(queue chan []byte, payload []byte) {
	if len(payload) != browserSamplesPerFrame {
		return
	}
	if len(queue) == cap(queue) {
		select {
		case <-queue:
		default:
		}
	}
	select {
	case queue <- payload:
	default:
	}
}

func takeSharedFrame(queue chan []byte) []byte {
	select {
	case frame := <-queue:
		return frame
	default:
		return nil
	}
}

// The primary session's existing playout clock drives all three outputs. Each
// participant receives the other two inputs, so their own speech is never echoed.
func (s *MediaSession) writeSharedAudio(group *sharedAudio, packet *rtp.Packet, clock *browserRTPClock) {
	var carrier []byte
	var header rtp.Header
	if packet != nil {
		endpoint, codec, ok := s.endpoint()
		if ok {
			var err error
			carrier, err = imsPayloadForBrowser(packet.Payload, endpoint, codec)
			if err != nil {
				s.imsRejected.Add(1)
				s.lost.Add(1)
				carrier = nil
			}
			header.SequenceNumber = packet.SequenceNumber
			header.Timestamp = scaleTimestamp(packet.Timestamp, endpoint.ClockRate, browserClockRate)
		}
	}
	if carrier != nil {
		s.recordMixedFrame(mixFromIMS, carrier)
	}
	primary := takeSharedFrame(group.primaryFrames)
	guest := takeSharedFrame(group.guestFrames)
	s.writeIMSAudio(&rtp.Packet{Payload: mixSharedFrames(primary, guest)})
	if writeSharedTrack(s, header, clock, mixSharedFrames(carrier, guest)) && carrier != nil {
		s.fromIMS.Add(1)
	}
	writeSharedTrack(group.guest, header, &group.guestClock, mixSharedFrames(carrier, primary))
}

func writeSharedTrack(session *MediaSession, anchor rtp.Header, clock *browserRTPClock, payload []byte) bool {
	anchor.Version, anchor.PayloadType = 2, pcmPayloadType
	packet := &rtp.Packet{Header: anchor, Payload: payload}
	clock.stamp(packet, len(payload))
	return session.track != nil && session.track.WriteRTP(packet) == nil
}

func mixSharedFrames(first, second []byte) []byte {
	mixed := make([]byte, browserSamplesPerFrame)
	for i := range mixed {
		sum := 0
		if i < len(first) {
			sum += int(g711.DecodeSample(first[i]))
		}
		if i < len(second) {
			sum += int(g711.DecodeSample(second[i]))
		}
		mixed[i] = g711.EncodeSample(int16(max(-32768, min(32767, sum))))
	}
	return mixed
}
