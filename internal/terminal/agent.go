package terminal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type Handler func(context.Context, Request) Reply

type Agent struct {
	id       string
	endpoint string
	token    string
}

func NewAgent(id, centerURL, tokenFile string) (*Agent, error) {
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
	address.Path = ConnectPath
	return &Agent{id: id, endpoint: address.String(), token: token}, nil
}

func (a *Agent) Run(ctx context.Context, handle Handler, onDisconnect func(error)) {
	delay := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := a.runConnection(ctx, handle)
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

func (a *Agent) runConnection(ctx context.Context, handle Handler) error {
	dialer := websocket.Dialer{HandshakeTimeout: 8 * time.Second}
	header := make(http.Header)
	header.Set("Authorization", "Bearer "+a.token)
	header.Set("X-Sky-Card-Terminal", a.id)
	conn, response, err := dialer.DialContext(ctx, a.endpoint, header)
	if err != nil {
		if response != nil {
			defer response.Body.Close()
			return fmt.Errorf("terminal connection rejected: HTTP %d", response.StatusCode)
		}
		return fmt.Errorf("connect to center: %w", err)
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	conn.SetReadLimit(maxFrameSize)
	_ = conn.SetReadDeadline(time.Now().Add(heartbeatTimeout))
	pong := conn.PingHandler()
	conn.SetPingHandler(func(message string) error {
		if err := conn.SetReadDeadline(time.Now().Add(heartbeatTimeout)); err != nil {
			return err
		}
		return pong(message)
	})

	var writer sync.Mutex
	var tasks sync.WaitGroup
	slots := make(chan struct{}, 8)
	send := func(response Reply) error {
		writer.Lock()
		defer writer.Unlock()
		_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		return conn.WriteJSON(response)
	}
	defer func() {
		cancel()
		_ = conn.Close()
		tasks.Wait()
	}()
	for {
		var request Request
		if err := conn.ReadJSON(&request); err != nil {
			return err
		}
		select {
		case slots <- struct{}{}:
		default:
			if err := send(Reply{ID: request.ID, Status: http.StatusServiceUnavailable, Body: []byte(`{"message":"终端正在处理其他操作，请稍后再试"}`)}); err != nil {
				return err
			}
			continue
		}
		tasks.Go(func() {
			defer func() { <-slots }()
			ms := max(int64(1), min(request.TimeoutMS, MaxOperationTimeout.Milliseconds()))
			callCtx, stopCall := context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
			defer stopCall()
			reply := handle(callCtx, request)
			reply.ID = request.ID
			if err := send(reply); err != nil {
				_ = conn.Close()
			}
		})
	}
}
