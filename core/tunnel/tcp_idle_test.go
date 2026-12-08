package tunnel

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestCopyWithIdleTimeoutReclaimsSilentConn(t *testing.T) {
	c1, c2 := net.Pipe()
	dst1, dst2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	defer dst1.Close()
	defer dst2.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 1024)
		copyWithIdleTimeout(dst1, c2, dst1, 80*time.Millisecond, buf)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("copyWithIdleTimeout did not terminate silent connection")
	}
}

func TestCopyWithIdleTimeoutRefreshesOnPeerActivity(t *testing.T) {
	c1, c2 := net.Pipe()
	d1, d2 := net.Pipe()
	defer c1.Close()
	defer c2.Close()
	defer d1.Close()
	defer d2.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 1024)
		copyWithIdleTimeout(d1, c2, d1, 100*time.Millisecond, buf)
	}()

	for i := 0; i < 4; i++ {
		if _, err := c1.Write([]byte("ok")); err != nil {
			t.Fatalf("write #%d failed: %v", i, err)
		}
		tmp := make([]byte, 2)
		if _, err := io.ReadFull(d2, tmp); err != nil {
			t.Fatalf("read #%d failed: %v", i, err)
		}
		time.Sleep(40 * time.Millisecond)
	}
	select {
	case <-done:
		t.Fatal("copyWithIdleTimeout exited while traffic was active")
	default:
	}
}
