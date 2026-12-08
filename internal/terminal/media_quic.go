package terminal

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
)

const (
	mediaHeader       = "X-Sky-Card-Media-QUIC"
	mediaProtocol     = "sky-card-media/1"
	mediaTicketSize   = 32
	mediaAuthTimeout  = 5 * time.Second
	mediaPacketMaxAge = 100 * time.Millisecond
)

type mediaPeer struct {
	id      string
	session *Session
}

type mediaServer struct {
	listener  *quic.Listener
	transport *quic.Transport
	conn      *net.UDPConn
	port      string
	tickets   map[[mediaTicketSize]byte]mediaPeer // guarded by Hub.mu
}

type queuedMedia struct {
	frame []byte
	at    time.Time
}

type mediaLane struct {
	conn *quic.Conn
	out  chan queuedMedia
}

func mediaConfig() *quic.Config {
	return &quic.Config{EnableDatagrams: true, HandshakeIdleTimeout: mediaAuthTimeout,
		KeepAlivePeriod: 3 * time.Second, MaxIdleTimeout: 10 * time.Second,
		MaxIncomingStreams: 1, MaxIncomingUniStreams: -1}
}

// ListenMedia enables a separate, authenticated UDP media path. A terminal
// receives its binding ticket only after authenticating on the control socket.
func (h *Hub) ListenMedia(address, publicPort, certFile, keyFile string) (net.Addr, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	var certMu sync.Mutex
	nextLoad := time.Now().Add(time.Minute)
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{mediaProtocol},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			certMu.Lock()
			defer certMu.Unlock()
			if time.Now().After(nextLoad) {
				if next, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
					cert = next
				}
				nextLoad = time.Now().Add(time.Minute)
			}
			current := cert
			return &current, nil
		}}
	return h.listenMedia(address, publicPort, tlsConfig)
}

func (h *Hub) listenMedia(address, publicPort string, config *tls.Config) (net.Addr, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || h.media != nil {
		return nil, errors.New("terminal media listener unavailable")
	}
	if publicPort != "" {
		port, err := strconv.ParseUint(publicPort, 10, 16)
		if err != nil || port == 0 {
			return nil, errors.New("invalid public terminal UDP media port")
		}
	}
	addr, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp", addr)
	if err != nil {
		return nil, err
	}
	transport := &quic.Transport{Conn: conn, VerifySourceAddress: func(net.Addr) bool { return true }}
	listener, err := transport.Listen(config, mediaConfig())
	if err != nil {
		_ = transport.Close()
		_ = conn.Close()
		return nil, err
	}
	if publicPort == "" {
		publicPort = strconv.Itoa(conn.LocalAddr().(*net.UDPAddr).Port)
	}
	media := &mediaServer{listener: listener, transport: transport, conn: conn,
		port: publicPort, tickets: make(map[[mediaTicketSize]byte]mediaPeer)}
	h.media = media
	go h.acceptMedia(media)
	return conn.LocalAddr(), nil
}

func (m *mediaServer) close() {
	_ = m.listener.Close()
	_ = m.transport.Close()
	_ = m.conn.Close()
}

func (m *mediaServer) offer() ([mediaTicketSize]byte, http.Header) {
	var ticket [mediaTicketSize]byte
	_, _ = rand.Read(ticket[:])
	header := make(http.Header)
	header.Set(mediaHeader, m.port+":"+base64.RawURLEncoding.EncodeToString(ticket[:]))
	return ticket, header
}

func (h *Hub) acceptMedia(media *mediaServer) {
	// Bound concurrent clients awaiting their control-session binding.
	slots := make(chan struct{}, 64)
	for {
		conn, err := media.listener.Accept(context.Background())
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
			go func() {
				binding, lane := h.bindMedia(media, conn)
				<-slots
				if lane == nil {
					_ = conn.CloseWithError(1, "media binding rejected")
					return
				}
				binding.session.runMedia(conn.Context(), binding.id, lane)
			}()
		default:
			_ = conn.CloseWithError(1, "media listener busy")
		}
	}
}

func (h *Hub) bindMedia(media *mediaServer, conn *quic.Conn) (mediaPeer, *mediaLane) {
	ctx, cancel := context.WithTimeout(conn.Context(), mediaAuthTimeout)
	defer cancel()
	stream, err := conn.AcceptStream(ctx)
	if err != nil || !conn.ConnectionState().SupportsDatagrams {
		return mediaPeer{}, nil
	}
	_ = stream.SetDeadline(time.Now().Add(mediaAuthTimeout))
	var ticket [mediaTicketSize]byte
	if _, err = io.ReadFull(stream, ticket[:]); err != nil {
		return mediaPeer{}, nil
	}
	lane := &mediaLane{conn: conn, out: make(chan queuedMedia, 8)}
	h.mu.Lock()
	binding, ok := media.tickets[ticket]
	if !ok || h.closed || !binding.session.attachMedia(lane) {
		h.mu.Unlock()
		return mediaPeer{}, nil
	}
	h.mu.Unlock()
	if _, err = stream.Write([]byte{1}); err != nil || stream.Close() != nil {
		binding.session.detachMedia(lane)
		return mediaPeer{}, nil
	}
	return binding, lane
}

func (a *Agent) runMedia(ctx context.Context, session *Session, offer string) {
	port, encoded, ok := strings.Cut(offer, ":")
	number, portErr := strconv.ParseUint(port, 10, 16)
	ticket, ticketErr := base64.RawURLEncoding.Strict().DecodeString(encoded)
	endpoint, urlErr := url.Parse(a.endpoint)
	if !ok || portErr != nil || number == 0 || ticketErr != nil || len(ticket) != mediaTicketSize || urlErr != nil {
		return
	}
	config := &tls.Config{}
	if a.tls != nil {
		config = a.tls.Clone()
	}
	config.MinVersion = tls.VersionTLS13
	config.NextProtos = []string{mediaProtocol}
	config.ServerName = endpoint.Hostname()
	address := net.JoinHostPort(endpoint.Hostname(), port)
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, mediaAuthTimeout)
		conn, err := dialMedia(attempt, address, config, ticket)
		cancel()
		if err == nil {
			lane := &mediaLane{conn: conn, out: make(chan queuedMedia, 8)}
			if session.attachMedia(lane) {
				session.runMedia(ctx, a.id, lane)
			} else {
				_ = conn.CloseWithError(0, "media lane already available")
			}
		} else if ctx.Err() == nil {
			slog.Debug("插卡终端 UDP 媒体未就绪，继续使用 WSS", "terminal", a.id, "error", err)
		}
		timer := time.NewTimer(5 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func dialMedia(ctx context.Context, address string, config *tls.Config, ticket []byte) (*quic.Conn, error) {
	conn, err := quic.DialAddr(ctx, address, config, mediaConfig())
	if err != nil {
		return nil, err
	}
	if err = validateMediaBinding(ctx, conn, ticket); err != nil {
		_ = conn.CloseWithError(1, "media binding rejected")
		return nil, err
	}
	return conn, nil
}

func validateMediaBinding(ctx context.Context, conn *quic.Conn, ticket []byte) error {
	if !conn.ConnectionState().SupportsDatagrams {
		return errors.New("QUIC datagrams unavailable")
	}
	stream, err := conn.OpenStreamSync(ctx)
	if err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	_ = stream.SetDeadline(deadline)
	if _, err := stream.Write(ticket); err != nil {
		return err
	}
	if err := stream.Close(); err != nil {
		return err
	}
	var confirmation [1]byte
	if _, err := io.ReadFull(stream, confirmation[:]); err != nil {
		return err
	}
	if confirmation[0] != 1 {
		return errors.New("QUIC media binding rejected")
	}
	return nil
}

func (s *Session) attachMedia(lane *mediaLane) bool {
	old := s.media.Load()
	if (old == nil || old.conn.Context().Err() != nil) && s.media.CompareAndSwap(old, lane) {
		s.mediaReady.Store(true)
		s.mediaLost.Store(0)
		return true
	}
	return false
}

func (s *Session) closeMedia() {
	if lane := s.media.Swap(nil); lane != nil {
		s.mediaLost.Store(time.Now().UnixMilli())
		_ = lane.conn.CloseWithError(0, "control session closed")
	}
}

func (s *Session) detachMedia(lane *mediaLane) {
	if s.media.CompareAndSwap(lane, nil) {
		s.mediaLost.Store(time.Now().UnixMilli())
	}
}

func (s *Session) runMedia(ctx context.Context, id string, lane *mediaLane) {
	defer s.detachMedia(lane)
	defer lane.conn.CloseWithError(0, "media session closed")
	slog.Info("插卡终端 UDP 媒体已连接", "terminal", id)
	go lane.send(ctx)
	received := 0
	for ctx.Err() == nil && lane.conn.Context().Err() == nil {
		frame, err := lane.conn.ReceiveDatagram(ctx)
		if err != nil {
			break
		}
		if received == 0 {
			slog.Info("插卡终端 UDP 媒体已收到数据", "terminal", id)
		}
		received++
		s.receivePacket(frame)
	}
	slog.Info("插卡终端 UDP 媒体已断开", "terminal", id, "datagrams_received", received)
}

func (l *mediaLane) enqueue(frame []byte) {
	packet := queuedMedia{frame: frame, at: time.Now()}
	select {
	case l.out <- packet:
		return
	default:
	}
	// Prefer recent audio under congestion. Keep the RTP and control readers
	// clear of quic-go's potentially blocking datagram send queue.
	select {
	case <-l.out:
	default:
	}
	select {
	case l.out <- packet:
	default:
	}
}

func (l *mediaLane) send(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.conn.Context().Done():
			return
		case packet := <-l.out:
			if time.Since(packet.at) <= mediaPacketMaxAge {
				_ = l.conn.SendDatagram(packet.frame)
			}
		}
	}
}
