package yandex

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
)

func TestBoardsAckMatchesIDAndArray(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		want bool
	}{
		{"431[]", true}, {"431[{\"ok\":true}]", true}, {"430[]", false},
		{"432[]", false}, {"431", false}, {"431{}", false}, {"431[", false},
		{"4310[]", false}, {"431null", false},
	} {
		if got := isBoardsAck([]byte(tc.msg), 1); got != tc.want {
			t.Errorf("%q: got %v, want %v", tc.msg, got, tc.want)
		}
	}
}

func TestBoardsWriterStopsWithItsConnection(t *testing.T) {
	tr := NewBoardsTransport("", transport.DefaultConfig())
	for i := 0; i < 10; i++ {
		sess := &boardsSession{Queue: make(chan []byte)}
		stop, exited := make(chan struct{}), make(chan struct{})
		go func() { defer close(exited); tr.writerLoop(sess, stop) }()
		close(stop)
		select {
		case <-exited:
		case <-time.After(time.Second):
			t.Fatalf("writer %d remained running", i)
		}
	}
}

func TestBoardsForeignParticipantDoesNotChangeCreator(t *testing.T) {
	tr := NewBoardsTransport("", transport.DefaultConfig())
	initial := "initial"
	sess := &boardsSession{Info: boardsInfo{name: "local"}}
	sess.creatorHash.Store(&initial)
	tr.handleParticipantConnected(sess, json.RawMessage(`{"participant":{"name":"other","hash":"remote"}}`))
	if got := *sess.creatorHash.Load(); got != initial {
		t.Fatalf("foreign participant changed creator to %q", got)
	}
}
