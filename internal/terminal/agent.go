package terminal

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type Handler func(context.Context, Request) Reply
type ConnectHandler func(context.Context, *Session) Handler

type Agent struct {
	id           string
	endpoint     string
	token        string
	tls          *tls.Config
	dialer       *net.Dialer
	qualityURL   string
	qualityHTTP  *http.Client
	qualityAudio *http.Client
}

func NewAgent(id, centerURL, tokenFile string) (*Agent, error) {
	return NewAgentWithCA(id, centerURL, tokenFile, "")
}

// NewAgentWithCA accepts a private trust anchor for the center connection only.
func NewAgentWithCA(id, centerURL, tokenFile, caFile string) (*Agent, error) {
	return NewAgentWithCenterDNS(id, centerURL, tokenFile, caFile, "")
}

// NewAgentWithCenterDNS optionally resolves the center through a dedicated DNS server.
// The URL hostname remains the TLS server name and the HTTP host.
func NewAgentWithCenterDNS(id, centerURL, tokenFile, caFile, dnsServer string) (*Agent, error) {
	if !validID(id) {
		return nil, errors.New("invalid terminal ID")
	}
	address, err := url.Parse(centerURL)
	if err != nil || address.Hostname() == "" || address.User != nil || address.RawQuery != "" || address.Fragment != "" || (address.Path != "" && address.Path != "/") {
		return nil, errors.New("terminal center must be an HTTPS origin")
	}
	switch address.Scheme {
	case "https":
		address.Scheme = "wss"
	case "http":
		if caFile != "" {
			return nil, errors.New("terminal center CA requires HTTPS")
		}
		if host := address.Hostname(); host != "127.0.0.1" && host != "::1" && host != "localhost" {
			return nil, errors.New("unencrypted terminal connections are limited to localhost")
		}
		address.Scheme = "ws"
	default:
		return nil, errors.New("terminal center must be an HTTPS origin")
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read terminal token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	if len(token) < 32 || len(token) > 512 || strings.ContainsAny(token, " \r\n\t") {
		return nil, errors.New("invalid terminal token")
	}
	var tlsConfig *tls.Config
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read terminal center CA: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("invalid terminal center CA certificate")
		}
		tlsConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	}
	address.Path = ConnectPath
	quality := *address
	quality.Path = QualityPath
	quality.Scheme = "https"
	if address.Scheme == "ws" {
		quality.Scheme = "http"
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	var dialer *net.Dialer
	if dnsServer != "" {
		host, port, err := net.SplitHostPort(dnsServer)
		portNumber, portErr := strconv.ParseUint(port, 10, 16)
		if err != nil || portErr != nil || portNumber == 0 || net.ParseIP(host) == nil {
			return nil, errors.New("terminal center DNS server must be a literal IP and port")
		}
		dnsDialer := &net.Dialer{}
		resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dnsDialer.DialContext(ctx, network, dnsServer)
		}}
		dialer = &net.Dialer{Timeout: 8 * time.Second, Resolver: resolver}
		transport.DialContext = dialer.DialContext
	}
	client := &http.Client{Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	audioClient := &http.Client{Transport: transport.Clone(), CheckRedirect: client.CheckRedirect}
	return &Agent{id: id, endpoint: address.String(), token: token, tls: tlsConfig, dialer: dialer,
		qualityURL: quality.String(), qualityHTTP: client, qualityAudio: audioClient}, nil
}

func (a *Agent) QualityRequest(ctx context.Context, method, action, runToken string, body io.Reader) (*http.Response, error) {
	switch action {
	case "claim", "audio", "renew", "result":
	default:
		return nil, errors.New("invalid terminal quality operation")
	}
	request, err := http.NewRequestWithContext(ctx, method, a.qualityURL+action, body)
	if err != nil {
		return nil, err
	}
	request.Header.Set("X-Sky-Card-Terminal", a.id)
	request.Header.Set("Authorization", "Bearer "+a.token)
	if runToken != "" {
		request.Header.Set("X-Sky-Card-Quality-Run", runToken)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	// Keep long audio responses off the connection used for lease renewal.
	if action == "audio" {
		return a.qualityAudio.Do(request)
	}
	return a.qualityHTTP.Do(request)
}

func (a *Agent) Run(ctx context.Context, handle Handler, onDisconnect func(error)) {
	a.RunSession(ctx, func(context.Context, *Session) Handler { return handle }, onDisconnect)
}

func (a *Agent) RunSession(ctx context.Context, connect ConnectHandler, onDisconnect func(error)) {
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := a.runConnection(ctx, connect)
		if ctx.Err() != nil {
			return
		}
		if onDisconnect != nil {
			onDisconnect(err)
		}
		if time.Since(start) >= heartbeatInterval {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		delay = min(delay*2, 20*time.Second)
	}
}

func (a *Agent) runConnection(ctx context.Context, connect ConnectHandler) error {
	var random [mediaTicketSize]byte
	_, _ = rand.Read(random[:])
	key := base64.RawURLEncoding.EncodeToString(random[:])
	link, response, err := a.dialControl(ctx, key, false)
	if err != nil {
		return err
	}
	sessionCtx, cancel := context.WithCancel(ctx)
	session := &Session{resumable: response.Header.Get(controlResumeHeader) == "1"}
	session.control.Store(link)
	handle := connect(sessionCtx, session)
	mediaDone := make(chan struct{})
	go func() {
		defer close(mediaDone)
		if strings.HasPrefix(a.endpoint, "wss://") {
			a.runMedia(sessionCtx, session, response.Header.Get(mediaHeader))
		}
	}()
	var tasks sync.WaitGroup
	slots := make(chan struct{}, 8)
	inventorySlots := make(chan struct{}, 2)
	defer func() {
		cancel()
		tasks.Wait()
		<-mediaDone
	}()
	for {
		err = readAgentControl(sessionCtx, session, link, handle, &tasks, slots, inventorySlots)
		session.control.CompareAndSwap(link, nil)
		if !session.resumable || sessionCtx.Err() != nil {
			return err
		}
		recovery, stop := context.WithTimeout(sessionCtx, controlResumeGrace)
		link, err = a.resumeControl(recovery, key)
		stop()
		if err != nil {
			return err
		}
		session.resumeLink(link)
		slog.Info("插卡终端 WSS 控制已续接", "terminal", a.id, "side", "terminal")
	}
}

var errControlExpired = errors.New("terminal control session expired")

func (a *Agent) resumeControl(ctx context.Context, key string) (*controlLink, error) {
	for {
		link, response, err := a.dialControl(ctx, key, true)
		if err == nil {
			if response.Header.Get(controlResumeHeader) == "1" {
				return link, nil
			}
			link.close("resume_unsupported", nil)
			return nil, errControlExpired
		}
		if errors.Is(err, errControlExpired) || ctx.Err() != nil {
			return nil, err
		}
		slog.Info("插卡终端 WSS 续接等待重试", "terminal", a.id, "error", err)
		timer := time.NewTimer(2 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (a *Agent) dialControl(ctx context.Context, key string, resume bool) (*controlLink, *http.Response, error) {
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second, TLSClientConfig: a.tls}
	if a.dialer != nil {
		dialer.NetDialContext = a.dialer.DialContext
	}
	header := make(http.Header)
	header.Set("Authorization", "Bearer "+a.token)
	header.Set("X-Sky-Card-Terminal", a.id)
	if strings.HasPrefix(a.endpoint, "wss://") {
		header.Set(mediaHeader, "1")
	}
	header.Set(controlSessionHeader, key)
	if resume {
		header.Set(controlResumeHeader, "1")
	}
	conn, response, err := dialer.DialContext(ctx, a.endpoint, header)
	if err != nil {
		if response != nil {
			defer response.Body.Close()
			if response.StatusCode == http.StatusGone && resume {
				return nil, nil, errControlExpired
			}
			return nil, nil, fmt.Errorf("terminal connection rejected: HTTP %d", response.StatusCode)
		}
		return nil, nil, fmt.Errorf("connect to center: %w", err)
	}
	return newControlLink(conn, "terminal", a.id), response, nil
}

const DeviceInventoryOperation = "inventory.devices"

func readAgentControl(ctx context.Context, session *Session, link *controlLink, handle Handler, tasks *sync.WaitGroup, slots, inventorySlots chan struct{}) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		_ = link.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "terminal shutdown"), time.Now().Add(250*time.Millisecond))
		link.close("control_context", ctx.Err())
	})
	defer stop()
	defer link.close("control_ended", nil)
	conn := link.conn
	conn.SetReadLimit(maxFrameSize)
	_ = conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
	pong := conn.PingHandler()
	conn.SetPingHandler(func(message string) error {
		if err := link.heartbeat(); err != nil {
			return err
		}
		return pong(message)
	})
	for {
		messageType, message, err := conn.ReadMessage()
		if err != nil {
			link.close("read_control", err)
			return err
		}
		if messageType == websocket.BinaryMessage {
			session.receivePacket(message)
			continue
		}
		var request Request
		if err := json.Unmarshal(message, &request); err != nil {
			continue
		}
		requestSlots := slots
		switch request.Operation {
		case "GET /devices", DeviceInventoryOperation:
			// Cached inventory can still be served while hardware operations wait.
			requestSlots = inventorySlots
		}
		select {
		case requestSlots <- struct{}{}:
		default:
			reply := Reply{ID: request.ID, Status: http.StatusServiceUnavailable, Body: []byte(`{"code":"terminal_busy","message":"终端正在处理其他操作，请稍后再试"}`)}
			if err := session.writeReply(link, reply); err != nil {
				return err
			}
			continue
		}
		tasks.Go(func() {
			defer func() { <-requestSlots }()
			ms := max(int64(1), min(request.TimeoutMS, request.timeoutLimit().Milliseconds()))
			callCtx, stopCall := context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
			defer stopCall()
			if request.Progress {
				callCtx = context.WithValue(callCtx, progressKey{}, func(body json.RawMessage) error {
					return session.writeReply(link, Reply{ID: request.ID, Progress: body})
				})
			}
			reply := handle(callCtx, request)
			reply.ID = request.ID
			_ = session.writeReply(link, reply)
		})
	}
}
