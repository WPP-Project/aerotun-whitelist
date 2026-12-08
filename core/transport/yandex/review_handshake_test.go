package yandex

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/p1neappleXpress/OpenFlux/transport"
)

func TestBoardsHandshakeIgnoresForeignAckAndParticipant(t *testing.T) {
	continueServer := make(chan struct{})
	var release sync.Once
	releaseServer := func() { release.Do(func() { close(continueServer) }) }
	sentWrong := make(chan struct{})
	serverErrors := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			serverErrors <- err
			return
		}
		defer conn.Close()
		write := func(s string) bool {
			if err := conn.WriteMessage(websocket.TextMessage, []byte(s)); err != nil {
				serverErrors <- err
				return false
			}
			return true
		}
		read := func() bool {
			_, _, err := conn.ReadMessage()
			if err != nil {
				serverErrors <- err
				return false
			}
			return true
		}
		if !write("0{}") || !read() || !write("40{}") || !read() {
			return
		}
		if !write(`430[{"subscribed":true}]`) || !read() {
			return
		}
		if !write(`430[]`) || !write(`432[]`) || !write(`42["dashboard",{"action":"participant-connected","data":{"participant":{"name":"foreign","hash":"foreign"}}}]`) || !write(`42["dashboard",{"action":"participant-connected","data":{"participant":{"name":"local","hash":"local-hash"}}}]`) {
			return
		}
		close(sentWrong)
		<-continueServer
		write(`431[{}]`)
	}))
	defer server.Close()
	defer releaseServer()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	tr := NewBoardsTransport("", transport.DefaultConfig())
	participant, creator := "local-user", "initial"
	sess := &boardsSession{Conn: conn, Info: boardsInfo{name: "local", userHash: participant, hash: "board"}}
	sess.participant.Store(&participant)
	sess.creatorHash.Store(&creator)
	result := make(chan error, 1)
	go func() { result <- tr.handshake(sess) }()
	select {
	case <-sentWrong:
	case err := <-serverErrors:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("server did not send wrong acknowledgements")
	}
	select {
	case err := <-result:
		t.Fatalf("handshake ended on foreign ACK/participant: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	releaseServer()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handshake did not accept matching ACK")
	}
	if got := *sess.creatorHash.Load(); got != "local-hash" {
		t.Fatalf("expected local creator hash, got %q", got)
	}
}
