package transport

import (
	"sync/atomic"
	"testing"
	"time"
)

func fastKeepalive(sessions ...*Session) {
	for _, s := range sessions {
		s.keepaliveInterval = 20 * time.Millisecond
		s.linkTimeout = 100 * time.Millisecond
	}
}

func blackhole(wires ...*startCountingWire) {
	for _, w := range wires {
		w.mu.Lock()
		w.drop = true
		w.mu.Unlock()
	}
}

func sentCount(w *startCountingWire) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.packets)
}

func startPair(t *testing.T, client, exit *Session) {
	t.Helper()
	if err := exit.Start(); err != nil {
		t.Fatal(err)
	}
	if err := client.Start(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "both sides ready", func() bool { return client.IsConnected() && exit.IsConnected() })
}

// A carrier can stay attached to its document (IsConnected) while the
// peer's side of it is down; traffic must move to a carrier that still
// reaches the peer.
func TestSessionFailsOverWhenCarrierStopsReachingPeer(t *testing.T) {
	client, exit, cw, ew := linkedSessions(t, "direct", "yandex")
	fastKeepalive(client, exit)
	var got atomic.Int32
	exit.Receive(func([]byte) { got.Add(1) })
	startPair(t, client, exit)
	eventually(t, "keepalive support to be detected", func() bool {
		client.mu.Lock()
		defer client.mu.Unlock()
		return client.peerKeepalive
	})

	if got := client.ActiveTransport(); got != "direct" {
		t.Fatalf("active transport = %q, want direct", got)
	}
	blackhole(cw["direct"], ew["direct"])
	eventually(t, "data to arrive over the remaining carrier", func() bool {
		_ = client.Send(testIPv4(40, 6))
		return got.Load() > 0
	})
	if !client.IsConnected() {
		t.Fatal("session reported down while a carrier still reaches the peer")
	}
	eventually(t, "the active transport to follow the failover", func() bool {
		return client.ActiveTransport() == "yandex"
	})
}

func TestSessionPrefersHigherPriorityCarrier(t *testing.T) {
	client, exit, cw, _ := linkedSessions(t, "direct", "yandex")
	var got atomic.Int32
	exit.Receive(func([]byte) { got.Add(1) })
	startPair(t, client, exit)

	before := sentCount(cw["yandex"])
	for i := 0; i < 5; i++ {
		if err := client.Send(testIPv4(40, 6)); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "data delivery", func() bool { return got.Load() == 5 })
	if after := sentCount(cw["yandex"]); after != before {
		t.Fatalf("lower-priority carrier carried data while the preferred one was live (%d -> %d)", before, after)
	}
}

// Peers that predate keepalive never answer pings; their carriers must not
// age out of routing.
func TestSessionToleratesPeerWithoutKeepalive(t *testing.T) {
	client, exit, _, _ := linkedSessions(t, "direct")
	fastKeepalive(client, exit)
	exit.noPong = true
	var got atomic.Int32
	exit.Receive(func([]byte) { got.Add(1) })
	startPair(t, client, exit)

	time.Sleep(300 * time.Millisecond)
	if !client.IsConnected() {
		t.Fatal("carrier aged out against a peer without keepalive")
	}
	if err := client.Send(testIPv4(40, 6)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "data delivery", func() bool { return got.Load() == 1 })
}

// Carriers of equal top priority share the traffic, so the app must be told
// all of them, and not the lower-priority standby.
func TestSessionActiveTransportsNameTheWholeTopGroup(t *testing.T) {
	priorities := []int{100, 100, 50}
	client, exit, _, _ := linkedSessionsWith(t, func(i int) int { return priorities[i] }, "boards", "yandex", "direct")
	fastKeepalive(client, exit)
	startPair(t, client, exit)

	eventually(t, "both top-priority carriers to be active", func() bool {
		got := client.ActiveTransports()
		return len(got) == 2 && got[0] == "boards" && got[1] == "yandex"
	})
	if got := client.ActiveTransport(); got != "boards" {
		t.Fatalf("ActiveTransport = %q, want the first of the group", got)
	}

	_ = client.Stop()
	if got := client.ActiveTransports(); got != nil {
		t.Fatalf("ActiveTransports after Stop = %v, want none", got)
	}
}

func TestSessionDoesNotFallbackToClassicAfterDisconnect(t *testing.T) {
	client, exit, cw, ew := linkedSessions(t, "boards")
	client.mu.Lock()
	client.classic = ClassicFallback
	client.classicCodec = CodecBatched
	client.links["boards"].classicCodec = NewCodecTransport(client.links["boards"].demux.side(false), CodecBatched, true)
	client.links["boards"].classicEnc = client.links["boards"].encrypted.SharingKeys(client.links["boards"].classicCodec)
	client.mu.Unlock()
	fastKeepalive(client, exit)
	startPair(t, client, exit)
	eventually(t, "keepalive support to be detected", func() bool {
		client.mu.Lock()
		defer client.mu.Unlock()
		return client.peerKeepalive
	})

	blackhole(cw["boards"], ew["boards"])
	eventually(t, "client to report disconnected after link timeout", func() bool {
		return !client.IsConnected()
	})
	if err := client.Send(testIPv4(40, 6)); err == nil {
		t.Fatal("client accepted Send in classic fallback after an established Session timed out")
	}
}

func TestSessionDelayedCarrierGetsFullHandshakeWindow(t *testing.T) {
	client, exit, cw, _ := linkedSessions(t, "boards")
	// Carrier stays offline longer than handshakeTimeout (180ms < 300ms), then
	// wakes via ReconnectCarriers() and still finishes handshake inside timeout.
	client.SetRestartBackoff(200*time.Millisecond, 500*time.Millisecond)
	client.handshakeTimeout = 180 * time.Millisecond
	cw["boards"].failures.Store(1)

	if err := exit.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(240 * time.Millisecond)
		client.ReconnectCarriers()
	}()
	if err := client.Start(); err != nil {
		t.Fatalf("delayed carrier should receive full handshake window after coming online: %v", err)
	}
	if !client.IsConnected() {
		t.Fatal("expected connected session")
	}
}

func TestSessionExitResetsOnClientIdleAndStopsLinkPing(t *testing.T) {
	client, exit, _, ew := linkedSessions(t, "boards")
	fastKeepalive(client, exit)
	exit.exitIdleTimeout = 120 * time.Millisecond
	startPair(t, client, exit)
	eventually(t, "exit keepalive detected", func() bool {
		exit.mu.Lock()
		defer exit.mu.Unlock()
		return exit.peerKeepalive
	})

	// Abruptly stop client without notifying exit: exit must reset ready after
	// exitIdleTimeout and stop emitting LinkPing frames onto empty carriers.
	_ = client.Stop()
	eventually(t, "exit resets ready after client vanishes", func() bool {
		exit.mu.Lock()
		defer exit.mu.Unlock()
		return !exit.ready
	})
	afterReset := sentCount(ew["boards"])
	time.Sleep(150 * time.Millisecond)
	if nowCount := sentCount(ew["boards"]); nowCount != afterReset {
		t.Fatalf("exit kept sending %d idle LinkPing/control packets after reset", nowCount-afterReset)
	}
}
