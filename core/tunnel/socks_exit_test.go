package tunnel

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
)

type noopTransport struct {
	*transport.BaseTransport
}

func newNoopTransport() *noopTransport {
	return &noopTransport{BaseTransport: transport.NewBaseTransport(transport.DefaultConfig())}
}

func (n *noopTransport) Start() error     { return nil }
func (n *noopTransport) Stop() error      { return nil }
func (n *noopTransport) Send([]byte) error { return nil }
func (n *noopTransport) Receive(func([]byte)) {}

func TestNewExitNodeWithOptionsRejectsL3AndSOCKS5(t *testing.T) {
	if _, err := NewExitNodeWithOptions(newNoopTransport(), "l3", ExitOptions{OutboundSOCKS5: "127.0.0.1:10809"}); err == nil {
		t.Fatal("expected error combining l3 mode and OutboundSOCKS5")
	}
	if _, err := NewExitNodeWithOptions(newNoopTransport(), "l4", ExitOptions{OutboundSOCKS5: "bad-addr"}); err == nil {
		t.Fatal("expected error for malformed OutboundSOCKS5 address")
	}
}

func TestBuildOutboundTCPDialerUsesSOCKS5(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	gotTarget := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// SOCKS5 method greeting: [ver, nmethods, methods...]
		hdr := make([]byte, 3)
		if _, err := io.ReadFull(conn, hdr); err != nil {
			return
		}
		_, _ = conn.Write([]byte{0x05, 0x00})
		// Request: [ver=5, cmd=1, rsv=0, atyp=1(IPv4)]
		req := make([]byte, 4)
		if _, err := io.ReadFull(conn, req); err != nil {
			return
		}
		addr := make([]byte, 4+2)
		if _, err := io.ReadFull(conn, addr); err != nil {
			return
		}
		ip := net.IP(addr[:4]).String()
		port := binary.BigEndian.Uint16(addr[4:6])
		gotTarget <- net.JoinHostPort(ip, itoa(int(port)))
		// Reply succeeded
		_, _ = conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		_, _ = conn.Write([]byte("OK"))
	}()

	dialFn, err := buildOutboundTCPDialer(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := dialFn(ctx, "tcp", "1.2.3.4:443")
	if err != nil {
		t.Fatalf("dialFn failed: %v", err)
	}
	defer c.Close()

	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "OK" {
		t.Fatalf("expected OK through SOCKS5, got %q (%v)", string(buf), err)
	}
	select {
	case target := <-gotTarget:
		if target != "1.2.3.4:443" {
			t.Fatalf("expected SOCKS5 CONNECT to 1.2.3.4:443, got %q", target)
		}
	case <-time.After(time.Second):
		t.Fatal("SOCKS5 server did not receive target")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
