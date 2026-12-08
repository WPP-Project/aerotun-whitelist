package mobile

import (
	"github.com/p1neappleXpress/OpenFlux/transport"
	"sync"
	"testing"
	"time"
)

type slowStartCarrier struct {
	entered chan struct{}
	release chan struct{}
	stopped chan struct{}
	once    sync.Once
	cb      func([]byte)
}

func (s *slowStartCarrier) Start() error                    { close(s.entered); <-s.release; return nil }
func (s *slowStartCarrier) Stop() error                     { s.once.Do(func() { close(s.stopped) }); return nil }
func (s *slowStartCarrier) Send([]byte) error               { return nil }
func (s *slowStartCarrier) Receive(f func([]byte))          { s.cb = f }
func (s *slowStartCarrier) IsConnected() bool               { return true }
func (s *slowStartCarrier) Stats() transport.TransportStats { return transport.TransportStats{} }
func TestPacketStopDuringStartCannotPublishStaleTransport(t *testing.T) {
	Stop()
	c := &slowStartCarrier{entered: make(chan struct{}), release: make(chan struct{}), stopped: make(chan struct{})}
	result := make(chan string, 1)
	go func() { result <- startPacket(func() (transport.Transport, error) { return c, nil }) }()
	select {
	case <-c.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("start not entered")
	}
	Stop()
	if got := startPacket(func() (transport.Transport, error) { t.Error("overlapping build called"); return c, nil }); got == "" {
		t.Fatal("overlapping start accepted")
	}
	c.cb([]byte("stale"))
	close(c.release)
	select {
	case got := <-result:
		if got == "" {
			t.Fatal("cancelled start reported success")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled start did not finish")
	}
	select {
	case <-c.stopped:
	case <-time.After(time.Second):
		t.Fatal("carrier not stopped")
	}
	if IsConnected() {
		t.Fatal("cancelled carrier was published")
	}
	if p := Read(); p != nil {
		t.Fatal("stale packet delivered")
	}
	Stop()
}
