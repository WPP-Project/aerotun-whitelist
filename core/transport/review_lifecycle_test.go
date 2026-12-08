package transport

import (
	"testing"
	"time"
)

type blockedStopTransport struct {
	fakeTransport
	entered  chan struct{}
	release  chan struct{}
	finished chan struct{}
}

func (f *blockedStopTransport) Stop() error {
	close(f.entered)
	<-f.release
	close(f.finished)
	return nil
}

func TestSessionStopReportsBlockedCarrierAndRetry(t *testing.T) {
	s, err := NewSession(testParams, false)
	if err != nil {
		t.Fatal(err)
	}
	f := &blockedStopTransport{entered: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
	s.links["test"] = &transportLink{batched: NewBatchedTransport(f)}
	result := make(chan error, 1)
	go func() { result <- s.Stop() }()
	select {
	case <-f.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("carrier stop not called")
	}
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("Stop reported success while carrier was blocked")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Stop did not time out")
	}
	close(f.release)
	select {
	case <-f.finished:
	case <-time.After(time.Second):
		t.Fatal("carrier did not finish")
	}
	if err := s.Stop(); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestBatchedSendRejectedAfterStop(t *testing.T) {
	b := NewBatchedTransport(&fakeTransport{})
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	if err := b.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := b.Send([]byte("packet")); err == nil {
		t.Fatal("Send accepted after Stop")
	}
}

func TestBatchedSendConcurrentWithStoppingCarrier(t *testing.T) {
	f := &blockedStopTransport{entered: make(chan struct{}), release: make(chan struct{}), finished: make(chan struct{})}
	b := NewBatchedTransport(f)
	if err := b.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- b.Stop() }()
	select {
	case <-f.entered:
	case <-time.After(time.Second):
		t.Fatal("carrier Stop not entered")
	}
	sent := make(chan error, 1)
	go func() { sent <- b.Send([]byte("packet")) }()
	select {
	case <-sent:
		t.Fatal("Send returned while Stop held lifecycle lock")
	case <-time.After(50 * time.Millisecond):
	}
	close(f.release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err == nil {
		t.Fatal("Send accepted during Stop")
	}
}

type blockedStartTransport struct {
	fakeTransport
	entered chan struct{}
	release chan struct{}
}

func (f *blockedStartTransport) Start() error { close(f.entered); <-f.release; return nil }
func TestSessionStartInterruptedByStop(t *testing.T) {
	s, err := NewSession(testParams, false)
	if err != nil {
		t.Fatal(err)
	}
	f := &blockedStartTransport{entered: make(chan struct{}), release: make(chan struct{})}
	s.links["test"] = &transportLink{name: "test", batched: NewBatchedTransport(f)}
	s.order = []string{"test"}
	result := make(chan error, 1)
	go func() { result <- s.Start() }()
	select {
	case <-f.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("carrier start not entered")
	}
	stopped := make(chan error, 1)
	go func() { stopped <- s.Stop() }()
	select {
	case err := <-stopped:
		if err == nil {
			t.Fatal("stop reported success while start blocked")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not time out")
	}
	close(f.release)
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("cancelled session started")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("start did not finish")
	}
	if err := s.Stop(); err != nil {
		t.Fatalf("final stop: %v", err)
	}
}
