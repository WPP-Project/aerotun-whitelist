package tunnel

import (
	"github.com/p1neappleXpress/OpenFlux/transport"
	"testing"
)

type pendingPeer struct{ transport.Transport }

func (p pendingPeer) PeerParameters() (transport.PeerParameters, bool) {
	return transport.PeerParameters{}, false
}
func TestPendingPeerUsesSafeMTU(t *testing.T) {
	a, _ := newTransportPair()
	tun := NewTCPTunnel(pendingPeer{a}, false)
	defer tun.Close()
	if got := tun.tunnelEP.MTU(); got != 1280 {
		t.Fatalf("pending peer MTU=%d, want 1280", got)
	}
}
