// socks5-egress exposes the host's direct outbound connection to local VoWiFi services.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/yibaiba/hideck/internal/proxy/server"
	"github.com/yibaiba/hideck/internal/upstreamproxy"
)

func main() {
	port := flag.Int("port", 11080, "SOCKS5 TCP port on localhost")
	probe := flag.Bool("probe", false, "verify SOCKS5 and UDP relay from this host")
	flag.Parse()
	if *port < 1 || *port > 65535 {
		log.Fatal("invalid SOCKS5 port")
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(*port))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *probe {
		result, err := upstreamproxy.ProbeSOCKS5(ctx, upstreamproxy.ProbeConfig{
			ProxyAddr: address,
			Timeout:   7 * time.Second,
		})
		if err != nil {
			log.Fatalf("%s: %s", result.Stage, result.FailureSummary())
		}
		fmt.Printf("listen=%s socks5=%t udp_associate=%t udp_relay=%t duration_ms=%d\n",
			address, result.HandshakeOK, result.UDPAssociateOK, result.UDPRelayOK, result.DurationMS)
		return
	}
	if err := serve(ctx, *port); err != nil {
		log.Fatal(err)
	}
}

func serve(ctx context.Context, port int) error {
	egress, err := server.New("local-egress", server.ModeSocks5, "127.0.0.1", port, "", false, "", "")
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- egress.Start() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return egress.Shutdown()
	}
}
