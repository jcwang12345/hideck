package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const MediaKeyLength = 32
const maxMediaPacket = 4096

// Event carries a terminal-originated notification separate from RPC replies.
type Event struct {
	Kind     string          `json:"kind"`
	Data     json.RawMessage `json:"data"`
	Sequence uint64          `json:"sequence,omitempty"`
}

type PacketHandler func(key string, packet []byte)

type controlLink struct {
	conn   *websocket.Conn
	done   chan struct{}
	once   sync.Once
	peerID string
	role   string
	beat   atomic.Int64
	final  atomic.Bool
}

func newControlLink(conn *websocket.Conn, role, peerID string) *controlLink {
	link := &controlLink{conn: conn, done: make(chan struct{}), role: role, peerID: peerID}
	link.beat.Store(time.Now().UnixMilli())
	return link
}

func (l *controlLink) heartbeat() error {
	l.beat.Store(time.Now().UnixMilli())
	return l.conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
}

func (l *controlLink) close(stage string, err error) {
	l.once.Do(func() {
		_ = l.conn.Close()
		close(l.done)
		slog.Info("插卡终端 WSS 控制连接关闭", "terminal", l.peerID, "side", l.role,
			"stage", stage, "last_heartbeat_ms_ago", time.Since(time.UnixMilli(l.beat.Load())).Milliseconds(), "error", err)
	})
}

// Session survives a short control reconnect when both peers negotiated it.
// All control writes still share the websocket's single-writer lock.
type Session struct {
	control    atomic.Pointer[controlLink]
	writeMu    sync.Mutex
	packet     PacketHandler
	media      atomic.Pointer[mediaLane]
	mediaReady atomic.Bool
	mediaLost  atomic.Int64
	resumable  bool
	eventMu    sync.Mutex
	eventSeq   uint64
	events     []Event
}

func (s *Session) SetPacketHandler(handler PacketHandler) { s.packet = handler }

func (s *Session) receivePacket(frame []byte) {
	if key, payload, ok := parseMedia(frame); ok && s.packet != nil {
		s.packet(key, payload)
	}
}

func (s *Session) Publish(event Event) error {
	if !s.resumable {
		return s.writeReply(s.control.Load(), Reply{Event: &event})
	}
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	// Keep recent notifications even after a successful write: a TCP write
	// can return before the peer receives the event. Never replay RPC commands.
	s.eventSeq++
	event.Sequence = s.eventSeq
	if len(s.events) == 128 {
		copy(s.events, s.events[1:])
		s.events = s.events[:len(s.events)-1]
	}
	s.events = append(s.events, event)
	_ = s.writeReply(s.control.Load(), Reply{Event: &event})
	return nil
}

func (s *Session) resumeLink(link *controlLink) {
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	s.control.Store(link)
	for i := range s.events {
		if s.writeReply(link, Reply{Event: &s.events[i]}) != nil {
			return
		}
	}
}

func (s *Session) writeReply(link *controlLink, reply Reply) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if link == nil || s.control.Load() != link {
		return ErrOffline
	}
	_ = link.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	err := link.conn.WriteJSON(reply)
	if err != nil {
		link.close("write_control", err)
	}
	return err
}

func (s *Session) SendPacket(key string, payload []byte) error {
	if !ValidMediaKey(key) || len(payload) == 0 || len(payload) > maxMediaPacket {
		return errors.New("invalid terminal media packet")
	}
	frame := make([]byte, MediaKeyLength+len(payload))
	copy(frame, key)
	copy(frame[MediaKeyLength:], payload)
	if lane := s.media.Load(); lane != nil && lane.conn.Context().Err() == nil {
		lane.enqueue(frame)
		return nil
	}
	// Following a UDP interruption, fall back only after a new WSS heartbeat
	// confirms that control is still reachable. Audio must not fill a stalled
	// control socket and make it fail before the reconnect window can help.
	if s.resumable && s.mediaReady.Load() {
		link, lost := s.control.Load(), s.mediaLost.Load()
		if link == nil || lost == 0 || link.beat.Load() <= lost {
			return nil
		}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	link := s.control.Load()
	if link == nil {
		return nil
	}
	_ = link.conn.SetWriteDeadline(time.Now().Add(500 * time.Millisecond))
	err := link.conn.WriteMessage(websocket.BinaryMessage, frame)
	if err != nil {
		link.close("write_fallback_audio", err)
		if s.resumable {
			return nil
		}
	}
	return err
}

func ValidMediaKey(id string) bool {
	if len(id) != MediaKeyLength {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func parseMedia(frame []byte) (string, []byte, bool) {
	if len(frame) <= MediaKeyLength || len(frame) > MediaKeyLength+maxMediaPacket {
		return "", nil, false
	}
	key := string(frame[:MediaKeyLength])
	return key, frame[MediaKeyLength:], ValidMediaKey(key)
}

type progressKey struct{}

func SendProgress(ctx context.Context, body json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if send, ok := ctx.Value(progressKey{}).(func(json.RawMessage) error); ok {
		return send(body)
	}
	return nil
}

func (r Request) timeoutLimit() time.Duration {
	switch r.Operation {
	case SIMIdentityOperation, SIMSlotsOperation:
		return simIdentityTimeout
	case SIMProfileOperation:
		return simProfileTimeout
	case SIMAKAOperation:
		return simAKATimeout
	case SIMISIMIdentityOperation:
		return simISIMIdentityTimeout
	case SIMSMSCOperation:
		return simSMSCTimeout
	}
	if r.Progress {
		return maxProgressTimeout
	}
	return MaxOperationTimeout
}
