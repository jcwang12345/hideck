package terminalvoice

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"sync"
)

var localhost = net.IPv4(127, 0, 0, 1)

type relay struct {
	conn *net.UDPConn
	mu   sync.RWMutex
	port int
}

func newRelay(send func([]byte) error) (*relay, error) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: localhost})
	if err != nil {
		return nil, err
	}
	r := &relay{conn: conn}
	go func() {
		buffer := make([]byte, 4096)
		for {
			n, source, err := conn.ReadFromUDP(buffer)
			if err != nil {
				return
			}
			if source.IP.Equal(localhost) && source.Port == r.target() {
				if send(buffer[:n]) != nil {
					r.close()
					return
				}
			}
		}
	}()
	return r, nil
}

func (r *relay) close() { _ = r.conn.Close() }

func (r *relay) target() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.port
}

func (r *relay) receive(packet []byte) {
	if port := r.target(); port != 0 {
		_, _ = r.conn.WriteToUDP(packet, &net.UDPAddr{IP: localhost, Port: port})
	}
}

// route accepts only the internal RTP SDP produced by a local media engine.
func (r *relay) describe(raw string, local bool) (string, error) {
	if raw == "" {
		return "", nil
	}
	var port int
	connected := false
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	for i, line := range lines {
		switch {
		case strings.HasPrefix(line, "c="):
			if strings.Join(strings.Fields(line), " ") != "c=IN IP4 127.0.0.1" {
				return "", errors.New("terminal RTP endpoint must be loopback")
			}
			connected = true
		case strings.HasPrefix(line, "a=rtcp:"):
			lines[i] = ""
		case strings.HasPrefix(line, "m="):
			fields := strings.Fields(line)
			if port != 0 || len(fields) < 4 || fields[0] != "m=audio" || fields[2] != "RTP/AVP" {
				return "", errors.New("invalid terminal audio description")
			}
			port, _ = strconv.Atoi(fields[1])
			if port < 1 || port > 65535 {
				return "", errors.New("invalid terminal RTP port")
			}
			fields[1] = strconv.Itoa(r.conn.LocalAddr().(*net.UDPAddr).Port)
			lines[i] = strings.Join(fields, " ")
		}
	}
	if !connected || port == 0 {
		return "", errors.New("terminal audio description has no loopback endpoint")
	}
	if local {
		r.mu.Lock()
		r.port = port
		r.mu.Unlock()
	}
	return strings.Join(lines, "\r\n"), nil
}
