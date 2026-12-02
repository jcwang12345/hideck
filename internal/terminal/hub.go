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

	"github.com/gorilla/websocket"
)

const (
	ConnectPath         = "/api/terminal-agent/connect"
	maxFrameSize        = 2 << 20
	maxPending          = 16
	writeTimeout        = 5 * time.Second
	heartbeatInterval   = 12 * time.Second
	heartbeatTimeout    = 40 * time.Second
	MaxOperationTimeout = 2 * time.Minute
)

var (
	ErrOffline        = errors.New("terminal is offline")
	ErrBusy           = errors.New("terminal is busy")
	terminalIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
)

type Credential struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	TokenSHA256 string `json:"token_sha256"`
}

type Status struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
}

type Request struct {
	ID        uint64            `json:"id"`
	Operation string            `json:"operation"`
	DeviceID  string            `json:"device_id,omitempty"`
	Params    map[string]string `json:"params,omitempty"`
	Query     string            `json:"query,omitempty"`
	Body      json.RawMessage   `json:"body,omitempty"`
	TimeoutMS int64             `json:"timeout_ms"`
}

type Reply struct {
	ID     uint64          `json:"id"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
}

type peer struct {
	conn    *websocket.Conn
	done    chan struct{}
	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  uint64
	pending map[uint64]chan Reply
}

type enrolledTerminal struct {
	name string
	hash [sha256.Size]byte
	peer *peer
}

type Hub struct {
	mu        sync.RWMutex
	terminals map[string]*enrolledTerminal
	closed    bool
	upgrader  websocket.Upgrader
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
		h.terminals[entry.ID] = &enrolledTerminal{name: name, hash: hash}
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
		result = append(result, Status{ID: id, Name: t.name, Online: t.peer != nil})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result
}

func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for _, t := range h.terminals {
		if t.peer != nil {
			_ = t.peer.conn.Close()
		}
	}
}

func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id := r.Header.Get("X-Sky-Card-Terminal")
	key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	digest := sha256.Sum256([]byte(key))
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		http.Error(w, "terminal service unavailable", http.StatusServiceUnavailable)
		return
	}
	t := h.terminals[id]
	if !ok || len(key) < 32 || len(key) > 512 || t == nil || subtle.ConstantTimeCompare(digest[:], t.hash[:]) != 1 {
		h.mu.Unlock()
		http.Error(w, "invalid terminal credentials", http.StatusUnauthorized)
		return
	}
	if t.peer != nil {
		h.mu.Unlock()
		http.Error(w, "terminal already connected", http.StatusConflict)
		return
	}
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		h.mu.Unlock()
		return
	}
	p := &peer{conn: conn, done: make(chan struct{}), pending: make(map[uint64]chan Reply)}
	t.peer = p
	h.mu.Unlock()
	defer func() {
		_ = conn.Close()
		h.mu.Lock()
		t.peer = nil
		h.mu.Unlock()
		close(p.done)
	}()
	conn.SetReadLimit(maxFrameSize)
	_ = conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(heartbeatTimeout)) })
	go p.ping()
	for {
		var reply Reply
		if err := conn.ReadJSON(&reply); err != nil {
			return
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

func (p *peer) ping() {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-ticker.C:
			if p.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)) != nil {
				_ = p.conn.Close()
				return
			}
		}
	}
}

func (h *Hub) Call(ctx context.Context, terminalID string, request Request) (Reply, error) {
	h.mu.RLock()
	var p *peer
	if t := h.terminals[terminalID]; t != nil && !h.closed {
		p = t.peer
	}
	h.mu.RUnlock()
	if p == nil {
		return Reply{}, ErrOffline
	}

	ctx, cancel := context.WithTimeout(ctx, MaxOperationTimeout)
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
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.pending, request.ID)
		p.mu.Unlock()
	}()

	p.writeMu.Lock()
	remaining := time.Until(deadline)
	if remaining < time.Millisecond {
		p.writeMu.Unlock()
		return Reply{}, context.DeadlineExceeded
	}
	if err := ctx.Err(); err != nil {
		p.writeMu.Unlock()
		return Reply{}, err
	}
	request.TimeoutMS = remaining.Milliseconds()
	_ = p.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	err := p.conn.WriteJSON(request)
	p.writeMu.Unlock()
	if err != nil {
		_ = p.conn.Close()
		return Reply{}, ErrOffline
	}
	select {
	case <-ctx.Done():
		return Reply{}, ctx.Err()
	case <-p.done:
		return Reply{}, ErrOffline
	case response := <-result:
		return response, nil
	}
}
