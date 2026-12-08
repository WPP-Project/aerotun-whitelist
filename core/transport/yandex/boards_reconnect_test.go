package yandex

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/p1neappleXpress/OpenFlux/transport"
)

func TestBoardsEngineReadTimeout(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  time.Duration
	}{
		{`0{"pingInterval":25000,"pingTimeout":30000}`, 65 * time.Second},
		{`0{}`, boardsReadDeadline},
		{`0{"pingInterval":9223372036854775807,"pingTimeout":1000}`, boardsReadDeadline},
		{`0{"pingInterval":1,"pingTimeout":1}`, boardsReadDeadline},
		{`nonsense`, boardsReadDeadline},
	} {
		if got := boardsEngineReadTimeout([]byte(tc.input)); got != tc.want {
			t.Errorf("%q: got %v, want %v", tc.input, got, tc.want)
		}
	}
}
func TestBoardsSendNeedsLiveSession(t *testing.T) {
	tr := NewBoardsTransport("", transport.DefaultConfig())
	sess := &boardsSession{Queue: make(chan []byte, 1)}
	tr.session.Store(sess)
	if err := tr.Send([]byte("x")); err == nil {
		t.Fatal("unready session accepted packet")
	}
	sess.queueMu.Lock()
	sess.queueReady = true
	sess.queueMu.Unlock()
	if err := tr.Send([]byte("x")); err != nil {
		t.Fatalf("ready session rejected packet: %v", err)
	}
	if err := tr.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := tr.Send([]byte("x")); err == nil {
		t.Fatal("stopped session accepted packet")
	}
}

func TestBoardsGetWhiteboardInfoRejectsAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"error":{"code":250,"description":"Presentation not found"}}`))
	}))
	defer srv.Close()

	tr := NewBoardsTransport("", transport.DefaultConfig())
	client := &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			clone := req.Clone(req.Context())
			u, _ := url.Parse(srv.URL + req.URL.RequestURI())
			clone.URL = u
			clone.Host = u.Host
			return http.DefaultTransport.RoundTrip(clone)
		}),
	}
	if _, err := tr.getWhiteboardInfo(client, "deadhash"); err == nil {
		t.Fatal("expected error for API error 250, got nil")
	}
}

func TestBoardsApplyCookiesUsedOnReconnect(t *testing.T) {
	tr := NewBoardsTransport("https://boards.yandex.ru/whiteboard/?hash=0123456789abcdef0123456789abcdef", transport.DefaultConfig())
	if err := tr.ApplyCookies(map[string]string{"yandexuid": "fresh999", "spravka": "sp1"}); err != nil {
		t.Fatal(err)
	}
	info := boardsInfo{
		hash: "0123456789abcdef0123456789abcdef",
		jwt:  "old.jwt.val",
		cookies: []*http.Cookie{
			{Name: "yandexuid", Value: "stale000"},
			{Name: "token_0123456789abcdef0123456789abcdef", Value: "old.jwt.val"},
		},
	}
	hdr := tr.buildWSCookieHeader(info)
	if !strings.Contains(hdr, "yandexuid=fresh999") {
		t.Fatalf("expected updated cookie from jar in WS header, got %q", hdr)
	}
	if !strings.Contains(hdr, "token_0123456789abcdef0123456789abcdef=old.jwt.val") {
		t.Fatalf("expected token cookie fallback in WS header, got %q", hdr)
	}
}

func TestBoardsDropQueueBoundedAndCountsDrops(t *testing.T) {
	tr := NewBoardsTransport("", transport.DefaultConfig())
	part := "me"
	sess := &boardsSession{
		Info:      boardsInfo{name: "me", userHash: "u"},
		dropQueue: make(chan map[string]interface{}, 4),
	}
	sess.participant.Store(&part)

	payload := json.RawMessage(`{"name":"peer","objects":[
		{"_attributes_":{"value":"YQ==","creatorHash":"other"},"hash":"1"},
		{"_attributes_":{"value":"Yg==","creatorHash":"other"},"hash":"2"},
		{"_attributes_":{"value":"Yw==","creatorHash":"other"},"hash":"3"},
		{"_attributes_":{"value":"ZA==","creatorHash":"other"},"hash":"4"},
		{"_attributes_":{"value":"ZQ==","creatorHash":"other"},"hash":"5"},
		{"_attributes_":{"value":"Zg==","creatorHash":"other"},"hash":"6"}
	]}`)
	var delivered int
	tr.Receive(func(b []byte) {
		if len(b) > 0 && bytes.Equal(b, b) {
			delivered++
		}
	})
	tr.handleServerModifyObjects(sess, payload, "server-modify-objects")
	if delivered != 6 {
		t.Fatalf("expected all 6 payloads delivered, got %d", delivered)
	}
	st := tr.DropStats()
	if len(sess.dropQueue) != 4 || st.Enqueued != 6 || st.Dropped != 2 {
		t.Fatalf("expected len=4 Enqueued=6 Dropped=2 (bounded queue), got len=%d %+v", len(sess.dropQueue), st)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		tr.cleanupLoop(sess, stop)
	}()
	close(stop)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cleanupLoop did not exit on stop")
	}
}

func TestBoardsReconnectNudgeCoalesced(t *testing.T) {
	tr := NewBoardsTransport("", transport.DefaultConfig())
	// Multiple rapid network transitions coalesce cleanly into a single wake-up nudge.
	tr.Reconnect()
	tr.Reconnect()
	if len(tr.nudge) != 1 {
		t.Fatalf("expected coalesced nudge len=1, got %d", len(tr.nudge))
	}
	<-tr.nudge
	if len(tr.nudge) != 0 {
		t.Fatalf("expected nudge drained, got %d", len(tr.nudge))
	}
}

func TestBoardsReconnectCancelsInFlightAttempt(t *testing.T) {
	tr := NewBoardsTransport("", transport.DefaultConfig())
	ctx, cancel := context.WithCancel(context.Background())
	tr.setAttemptCancel(cancel)

	tr.Reconnect()

	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("Reconnect() did not cancel in-flight attempt context")
	}
	if len(tr.nudge) != 1 {
		t.Fatalf("expected wake-up nudge len=1, got %d", len(tr.nudge))
	}
}

func TestBoardsUpdateReconnectPolicyTriggersReauthOnPeriodic1005(t *testing.T) {
	if boardsHandshakeWait < 60*time.Second {
		t.Fatalf("boardsHandshakeWait = %v, want >= 60s for slow LTE 431 reads", boardsHandshakeWait)
	}
	errDrop := context.DeadlineExceeded
	consec, streak := 0, 0
	var reauth, resetAttempt bool

	// 1) Fast <45s failure -> immediate reauth, keeps attempt backoff.
	consec, streak, reauth, resetAttempt = updateBoardsReconnectPolicy(20*time.Second, errDrop, consec, streak)
	if !reauth || resetAttempt || consec != 1 || streak != 1 {
		t.Fatalf("fast drop got consec=%d streak=%d reauth=%v reset=%v", consec, streak, reauth, resetAttempt)
	}

	// 2) Healthy >=5m run resets shortDropStreak & consec & attempt.
	consec, streak, reauth, resetAttempt = updateBoardsReconnectPolicy(6*time.Minute, errDrop, consec, streak)
	if reauth || !resetAttempt || consec != 0 || streak != 0 {
		t.Fatalf("healthy drop got consec=%d streak=%d reauth=%v reset=%v", consec, streak, reauth, resetAttempt)
	}

	// 3) Repeating ~1m45s close-1005 drops (<5m) trigger reauth on the 3rd drop while keeping attempt reset.
	for i := 1; i <= 2; i++ {
		consec, streak, reauth, resetAttempt = updateBoardsReconnectPolicy(105*time.Second, errDrop, consec, streak)
		if reauth || !resetAttempt || consec != 0 || streak != i {
			t.Fatalf("drop #%d got consec=%d streak=%d reauth=%v reset=%v", i, consec, streak, reauth, resetAttempt)
		}
	}
	consec, streak, reauth, resetAttempt = updateBoardsReconnectPolicy(105*time.Second, errDrop, consec, streak)
	if !reauth || !resetAttempt || consec != 0 || streak != 0 {
		t.Fatalf("drop #3 want reauth=true reset=true streak=0, got consec=%d streak=%d reauth=%v reset=%v", consec, streak, reauth, resetAttempt)
	}
}
