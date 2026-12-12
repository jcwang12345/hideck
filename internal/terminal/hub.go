// Package terminal connects remote device workers to the central server.
package terminal

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"log/slog"

	"github.com/gorilla/websocket"
)

const (
	ConnectPath          = "/api/terminal-agent/connect"
	QualityPath          = "/api/terminal-agent/quality/"
	maxFrameSize         = 2 << 20
	maxPending           = 16
	writeTimeout         = 5 * time.Second
	heartbeatInterval    = 12 * time.Second
	heartbeatTimeout     = 40 * time.Second
	controlResumeHeader  = "X-Sky-Card-Control-Resume"
	controlSessionHeader = "X-Sky-Card-Control-Session"
	controlResumeGrace   = 45 * time.Second
	MaxOperationTimeout  = 2 * time.Minute
	maxProgressTimeout   = 5*time.Minute + 10*time.Second
)

var (
	ErrOffline        = errors.New("terminal is offline")
	ErrResultUnknown  = errors.New("terminal disconnected before reporting the operation result")
	ErrBusy           = errors.New("terminal is busy")
	terminalIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

type Credential struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	TokenSHA256  string `json:"token_sha256"`
	CloudSIM     bool   `json:"cloud_sim,omitempty"`
	QualityGroup string `json:"quality_group,omitempty"`
}

type QualityPeer struct {
	ID     string
	Online bool
}

type Status struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Online   bool   `json:"online"`
	CloudSIM bool   `json:"cloud_sim,omitempty"`
}

type Request struct {
	ID        uint64            `json:"id"`
	Operation string            `json:"operation"`
	DeviceID  string            `json:"device_id,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
	Query     string            `json:"query,omitempty"`
	Body      json.RawMessage   `json:"body,omitempty"`
	TimeoutMS int64             `json:"timeout_ms"`
	Progress  bool              `json:"progress,omitempty"`
}

type Reply struct {
	ID       uint64          `json:"id"`
	Status   int             `json:"status"`
	Body     json.RawMessage `json:"body,omitempty"`
	Event    *Event          `json:"event,omitempty"`
	Progress json.RawMessage `json:"progress,omitempty"`
}

type peer struct {
	generation  uint64
	done        chan struct{}
	session     *Session
	resumeKey   string
	suspended   *time.Timer
	wantsMedia  bool
	mediaTicket [mediaTicketSize]byte
	mu          sync.Mutex
	nextID      uint64
	lastEvent   uint64
	pending     map[uint64]chan Reply
	progress    map[uint64]chan json.RawMessage
}

type enrolledTerminal struct {
	name         string
	hash         [sha256.Size]byte
	peer         *peer
	cloudSIM     bool
	qualityGroup string
}

type Hub struct {
	mu         sync.RWMutex
	terminals  map[string]*enrolledTerminal
	generation uint64
	closed     bool
	upgrader   websocket.Upgrader
	onEvent    func(string, uint64, Event)
	onPacket   func(string, uint64, string, []byte)
	onOffline  func(string, uint64)
	media      *mediaServer
}

// SetStreamHandlers is called before the center accepts connections.
func (h *Hub) SetStreamHandlers(event func(string, uint64, Event), packet func(string, uint64, string, []byte), offline func(string, uint64)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onEvent, h.onPacket, h.onOffline = event, packet, offline
}

func (h *Hub) SendPacket(terminalID string, generation uint64, key string, payload []byte) error {
	h.mu.RLock()
	var p *peer
	if t := h.terminals[terminalID]; !h.closed && t != nil && t.peer != nil && t.peer.generation == generation {
		p = t.peer
	}
	h.mu.RUnlock()
	if p == nil {
		return ErrOffline
	}
	return p.session.SendPacket(key, payload)
}

func LoadHub(path string) (*Hub, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	var entries []Credential
	if err := decoder.Decode(&entries); err != nil {
		return nil, fmt.Errorf("invalid terminal registry: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected content after terminal registry")
	}
	return NewHub(entries)
}

func validID(id string) bool {
	return terminalIDPattern.MatchString(id) && id != "local"
}

func NewHub(entries []Credential) (*Hub, error) {
	h := &Hub{
		terminals: make(map[string]*enrolledTerminal, len(entries)),
		upgrader:  websocket.Upgrader{HandshakeTimeout: writeTimeout},
	}
	digests := make(map[[sha256.Size]byte]bool, len(entries))
	for _, entry := range entries {
		if !validID(entry.ID) || h.terminals[entry.ID] != nil {
			return nil, fmt.Errorf("invalid or duplicate terminal ID %q", entry.ID)
		}
		if entry.QualityGroup != "" && !terminalIDPattern.MatchString(entry.QualityGroup) {
			return nil, fmt.Errorf("invalid quality group for terminal %q", entry.ID)
		}
		digest, err := hex.DecodeString(entry.TokenSHA256)
		if err != nil || len(digest) != sha256.Size {
			return nil, fmt.Errorf("invalid token hash for terminal %q", entry.ID)
		}
		hash := [sha256.Size]byte(digest)
		if digests[hash] {
			return nil, errors.New("terminal credentials must be unique")
		}
		digests[hash] = true
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			name = entry.ID
		}
		h.terminals[entry.ID] = &enrolledTerminal{name: name, hash: hash, cloudSIM: entry.CloudSIM, qualityGroup: entry.QualityGroup}
	}
	return h, nil
}

func DeviceKey(terminalID, localID string) string {
	return terminalID + "~" + base64.RawURLEncoding.EncodeToString([]byte(localID))
}

func ParseDeviceKey(key string) (terminalID, localID string, ok bool) {
	id, encoded, found := strings.Cut(key, "~")
	if !found || !validID(id) {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) == 0 || len(raw) > 200 || strings.ContainsAny(string(raw), "/\\\x00") {
		return "", "", false
	}
	return id, string(raw), true
}

func (h *Hub) List() []Status {
	h.mu.RLock()
	defer h.mu.RUnlock()
	result := make([]Status, 0, len(h.terminals))
	for id, t := range h.terminals {
		result = append(result, Status{ID: id, Name: t.name, Online: t.peer != nil && t.peer.session.control.Load() != nil, CloudSIM: t.cloudSIM})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

// QualityPeers lists other explicitly enrolled workers permitted to share recordings.
func (h *Hub) QualityPeers(id string) []QualityPeer {
	h.mu.RLock()
	defer h.mu.RUnlock()
	origin := h.terminals[id]
	if h.closed || origin == nil || origin.qualityGroup == "" {
		return nil
	}
	var result []QualityPeer
	for peerID, node := range h.terminals {
		if peerID != id && node.qualityGroup == origin.qualityGroup {
			result = append(result, QualityPeer{ID: peerID, Online: node.peer != nil && node.peer.session.control.Load() != nil})
		}
	}
	return result
}

// ConnectionGeneration identifies the current authenticated connection. Zero
// means offline. Cached data from a previous connection must not be routed.
func (h *Hub) ConnectionGeneration(id string) uint64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if t := h.terminals[id]; !h.closed && t != nil && t.peer != nil && t.peer.session.control.Load() != nil {
		return t.peer.generation
	}
	return 0
}

// HasGeneration includes a peer whose physical control connection is being
// restored. Already received voice events still belong to that generation.
func (h *Hub) HasGeneration(id string, generation uint64) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	t := h.terminals[id]
	return !h.closed && t != nil && t.peer != nil && t.peer.generation == generation
}

func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	media := h.media
	var retired []struct {
		id string
		p  *peer
	}
	for id, t := range h.terminals {
		if t.peer != nil {
			p := t.peer
			h.removePeer(t, p)
			retired = append(retired, struct {
				id string
				p  *peer
			}{id, p})
		}
	}
	h.mu.Unlock()
	if media != nil {
		media.close()
	}
	for _, item := range retired {
		h.finishPeer(item.id, item.p)
	}
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		http.Error(w, "terminal service unavailable", http.StatusServiceUnavailable)
		return
	}
	id, t := h.authenticate(r)
	if t == nil {
		h.mu.Unlock()
		http.Error(w, "invalid terminal credentials", http.StatusUnauthorized)
		return
	}
	resumeKey, resume := readControlResume(r)
	p := t.peer
	if p != nil && (!resume || subtle.ConstantTimeCompare([]byte(p.resumeKey), []byte(resumeKey)) != 1 || p.session.control.Load() != nil || p.suspended == nil) {
		h.mu.Unlock()
		http.Error(w, "terminal already connected", http.StatusConflict)
		return
	}
	if p == nil && resume {
		h.mu.Unlock()
		http.Error(w, "terminal control session expired", http.StatusGone)
		return
	}
	var mediaTicket [mediaTicketSize]byte
	headers := make(http.Header)
	wantsMedia := p == nil && h.media != nil && r.Header.Get(mediaHeader) == "1"
	if wantsMedia {
		mediaTicket, headers = h.media.offer()
	}
	if resumeKey != "" {
		headers.Set(controlResumeHeader, "1")
	}
	conn, err := h.upgrader.Upgrade(w, r, headers)
	if err != nil {
		h.mu.Unlock()
		return
	}
	if p == nil {
		h.generation++
		p = &peer{session: &Session{resumable: resumeKey != ""}, generation: h.generation, done: make(chan struct{}),
			pending: make(map[uint64]chan Reply), progress: make(map[uint64]chan json.RawMessage),
			resumeKey: resumeKey, wantsMedia: wantsMedia, mediaTicket: mediaTicket}
		if onPacket := h.onPacket; onPacket != nil {
			p.session.SetPacketHandler(func(key string, payload []byte) { onPacket(id, p.generation, key, payload) })
		}
		t.peer = p
		if wantsMedia {
			h.media.tickets[mediaTicket] = mediaPeer{id: id, session: p.session}
		}
	} else {
		p.suspended.Stop()
		p.suspended = nil
	}
	link := newControlLink(conn, "center", id)
	p.session.control.Store(link)
	onEvent := h.onEvent
	h.mu.Unlock()
	if resume {
		slog.Info("插卡终端 WSS 控制已续接", "terminal", id, "side", "center", "generation", p.generation)
	}
	defer h.releaseControl(id, t, p, link)
	conn.SetReadLimit(maxFrameSize)
	_ = conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
	conn.SetPongHandler(func(string) error { return link.heartbeat() })
	go link.ping()
	for {
		messageType, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				link.final.Store(true)
			}
			link.close("read_control", err)
			return
		}
		if messageType == websocket.BinaryMessage {
			p.session.receivePacket(message)
			continue
		}
		var reply Reply
		if err := json.Unmarshal(message, &reply); err != nil {
			link.final.Store(true)
			link.close("decode_control", err)
			return
		}
		if reply.Event != nil {
			if reply.ID == 0 && onEvent != nil {
				seq := reply.Event.Sequence
				if seq == 0 || seq > p.lastEvent {
					if seq != 0 {
						p.lastEvent = seq
					}
					onEvent(id, p.generation, *reply.Event)
				}
			}
			continue
		}
		if len(reply.Progress) != 0 {
			p.mu.Lock()
			stream := p.progress[reply.ID]
			p.mu.Unlock()
			if stream != nil {
				select {
				case stream <- reply.Progress:
				default:
				}
			}
			continue
		}
		p.mu.Lock()
		result := p.pending[reply.ID]
		delete(p.pending, reply.ID)
		p.mu.Unlock()
		if result != nil {
			result <- reply
		}
	}
}

func readControlResume(r *http.Request) (string, bool) {
	key := r.Header.Get(controlSessionHeader)
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(key)
	if err != nil || len(decoded) != mediaTicketSize {
		return "", false
	}
	return key, r.Header.Get(controlResumeHeader) == "1"
}

func (h *Hub) releaseControl(id string, t *enrolledTerminal, p *peer, link *controlLink) {
	link.close("control_ended", nil)
	h.mu.Lock()
	if t.peer != p || !p.session.control.CompareAndSwap(link, nil) {
		h.mu.Unlock()
		return
	}
	if !h.closed && p.resumeKey != "" && !link.final.Load() {
		var timer *time.Timer
		timer = time.AfterFunc(controlResumeGrace, func() {
			h.mu.Lock()
			if t.peer != p || p.session.control.Load() != nil || p.suspended != timer {
				h.mu.Unlock()
				return
			}
			h.removePeer(t, p)
			h.mu.Unlock()
			h.finishPeer(id, p)
		})
		p.suspended = timer
		h.mu.Unlock()
		slog.Info("插卡终端通话进入控制续接窗口", "terminal", id, "generation", p.generation, "grace_seconds", int(controlResumeGrace.Seconds()))
		return
	}
	h.removePeer(t, p)
	h.mu.Unlock()
	h.finishPeer(id, p)
}

// removePeer requires the hub mutex. Only the caller that removes the current
// peer may finish it and therefore end the calls owned by that generation.
func (h *Hub) removePeer(t *enrolledTerminal, p *peer) {
	t.peer = nil
	if p.suspended != nil {
		p.suspended.Stop()
		p.suspended = nil
	}
	if p.wantsMedia {
		delete(h.media.tickets, p.mediaTicket)
	}
}

func (h *Hub) finishPeer(id string, p *peer) {
	if link := p.session.control.Swap(nil); link != nil {
		link.close("terminal_session_ended", nil)
	}
	p.session.closeMedia()
	close(p.done)
	h.mu.RLock()
	offline := h.onOffline
	h.mu.RUnlock()
	if offline != nil {
		offline(id, p.generation)
	}
}

// AuthenticateHTTP uses the same per-terminal credentials as the control stream.
func (h *Hub) AuthenticateHTTP(r *http.Request) (string, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if h.closed {
		return "", false
	}
	id, item := h.authenticate(r)
	return id, item != nil
}

// The caller holds h.mu while reading enrolled terminals.
func (h *Hub) authenticate(r *http.Request) (string, *enrolledTerminal) {
	id := r.Header.Get("X-Sky-Card-Terminal")
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	item := h.terminals[id]
	if !ok || len(key) < 32 || len(key) > 512 || item == nil {
		return "", nil
	}
	digest := sha256.Sum256([]byte(key))
	if subtle.ConstantTimeCompare(digest[:], item.hash[:]) != 1 {
		return "", nil
	}
	return id, item
}

func (l *controlLink) ping() {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-ticker.C:
			if err := l.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				l.close("write_ping", err)
				return
			}
		}
	}
}

func (h *Hub) Disconnect(id string, generation uint64) {
	h.mu.Lock()
	if t := h.terminals[id]; t != nil && t.peer != nil && t.peer.generation == generation {
		p := t.peer
		h.removePeer(t, p)
		h.mu.Unlock()
		h.finishPeer(id, p)
		return
	}
	h.mu.Unlock()
}

func (h *Hub) Call(ctx context.Context, terminalID string, request Request) (Reply, error) {
	return h.CallGeneration(ctx, terminalID, 0, request)
}

func (h *Hub) CallGeneration(ctx context.Context, terminalID string, generation uint64, request Request) (Reply, error) {
	return h.call(ctx, terminalID, generation, request, nil)
}

func (h *Hub) CallProgress(ctx context.Context, terminalID string, request Request, progress func(json.RawMessage)) (Reply, error) {
	return h.call(ctx, terminalID, 0, request, progress)
}

func (h *Hub) call(ctx context.Context, terminalID string, generation uint64, request Request, progress func(json.RawMessage)) (Reply, error) {
	h.mu.RLock()
	var p *peer
	if t := h.terminals[terminalID]; t != nil && !h.closed {
		p = t.peer
	}
	h.mu.RUnlock()
	if p == nil || (generation != 0 && generation != p.generation) {
		return Reply{}, ErrOffline
	}
	link := p.session.control.Load()
	if link == nil {
		return Reply{}, ErrOffline
	}

	request.Progress = progress != nil
	limit := request.timeoutLimit()
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	deadline, _ := ctx.Deadline()
	result := make(chan Reply, 1)
	p.mu.Lock()
	if len(p.pending) >= maxPending {
		p.mu.Unlock()
		return Reply{}, ErrBusy
	}
	p.nextID++
	request.ID = p.nextID
	p.pending[request.ID] = result
	var updates chan json.RawMessage
	if progress != nil {
		updates = make(chan json.RawMessage, 64)
		p.progress[request.ID] = updates
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, request.ID)
		delete(p.progress, request.ID)
		p.mu.Unlock()
	}()

	p.session.writeMu.Lock()
	remaining := time.Until(deadline)
	if remaining < time.Millisecond {
		p.session.writeMu.Unlock()
		return Reply{}, context.DeadlineExceeded
	}
	if err := ctx.Err(); err != nil {
		p.session.writeMu.Unlock()
		return Reply{}, err
	}
	if p.session.control.Load() != link {
		p.session.writeMu.Unlock()
		return Reply{}, ErrOffline
	}
	request.TimeoutMS = remaining.Milliseconds()
	_ = link.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	err := link.conn.WriteJSON(request)
	p.session.writeMu.Unlock()
	if err != nil {
		link.close("write_request", err)
		return Reply{}, ErrResultUnknown
	}
	for {
		select {
		case <-ctx.Done():
			return Reply{}, ctx.Err()
		case <-p.done:
			return Reply{}, ErrResultUnknown
		case <-link.done:
			return Reply{}, ErrResultUnknown
		case update := <-updates:
			progress(update)
		case response := <-result:
			for len(updates) > 0 {
				progress(<-updates)
			}
			return response, nil
		}
	}
}
