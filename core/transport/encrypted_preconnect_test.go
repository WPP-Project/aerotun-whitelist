package transport

import (
	"errors"
	"testing"
	"time"
)

type errOnceTransport struct {
	*BaseTransport
	fail atomicBool
}

type atomicBool struct {
	v bool
}

func (f *errOnceTransport) Start() error            { return nil }
func (f *errOnceTransport) Stop() error             { return nil }
func (f *errOnceTransport) Receive(func([]byte))    {}
func (f *errOnceTransport) IsConnected() bool       { return !f.fail.v }
func (f *errOnceTransport) Send(p []byte) error {
	if f.fail.v {
		return errors.New("boards: no session")
	}
	return nil
}

func TestEncryptedTransportDoesNotRotateKDFBeforeFirstSuccessfulSend(t *testing.T) {
	inner := &errOnceTransport{
		BaseTransport: NewBaseTransport(DefaultConfig()),
		fail:          atomicBool{v: true},
	}
	enc, err := NewEncryptedTransport(inner, "secret-key-with-enough-entropy", "https://boards.yandex.ru/whiteboard/?hash=abc", false)
	if err != nil {
		t.Fatal(err)
	}
	enc.SetAlternateContexts([]string{ContextPlaceholder})

	// Simulate failed Send() calls while WS is still connecting/authorizing.
	if err := enc.Send([]byte("hello-1")); err == nil {
		t.Fatal("expected pre-connect send failure")
	}
	enc.ring.mu.Lock()
	// Even if time elapsed well past contextFirstRotate, r.started must still be zero.
	startedZero := enc.ring.started.IsZero()
	sendIdx := enc.ring.send
	enc.ring.mu.Unlock()
	if !startedZero {
		t.Fatal("expected ring.started to remain zero after failed pre-connect Send")
	}
	if sendIdx != 0 {
		t.Fatalf("expected primary context index 0 after pre-connect error, got %d", sendIdx)
	}

	// Simulate aging well past contextFirstRotate and sending again while still disconnected.
	enc.ring.mu.Lock()
	enc.ring.started = time.Time{}
	enc.ring.mu.Unlock()
	if err := enc.Send([]byte("hello-2")); err == nil {
		t.Fatal("expected pre-connect send failure")
	}
	if got := enc.ring.sendKeys().context; got != "https://boards.yandex.ru/whiteboard/?hash=abc" {
		t.Fatalf("KDF context rotated prematurely to %q", got)
	}

	// Once inner.Send succeeds, r.started arms.
	inner.fail.v = false
	if err := enc.Send([]byte("hello-3")); err != nil {
		t.Fatalf("expected send success: %v", err)
	}
	enc.ring.mu.Lock()
	armed := !enc.ring.started.IsZero()
	enc.ring.mu.Unlock()
	if !armed {
		t.Fatal("expected ring.started to arm after first successful Send")
	}
}
