package tunnel

import (
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
	"gvisor.dev/gvisor/pkg/waiter"

	"github.com/p1neappleXpress/OpenFlux/network"
	"github.com/p1neappleXpress/OpenFlux/transport"
	"github.com/p1neappleXpress/OpenFlux/tunnel/l3"
	"github.com/p1neappleXpress/OpenFlux/utils"
	"golang.org/x/net/proxy"
)

// ExitMode выбирает, как выходная нода общается с интернетом.
type ExitMode int

const (
	ExitModeL3 ExitMode = iota
	ExitModeL4
)

func (m ExitMode) String() string {
	switch m {
	case ExitModeL3:
		return "l3"
	default:
		return "l4"
	}
}

func ParseExitMode(s string) (ExitMode, error) {
	switch s {
	case "", "l4", "proxy":
		return ExitModeL4, nil
	case "l3":
		return ExitModeL3, nil
	default:
		return ExitModeL4, fmt.Errorf("unknown mode %q (want l3|l4)", s)
	}
}

// ExitOptions configures outbound behavior on an L4 exit node.
type ExitOptions struct {
	OutboundSOCKS5 string
	BlockQUIC      bool
}

type TCPTunnel struct {
	gvisorStack *stack.Stack
	tunnelEP    *TunnelLinkEndpoint
	transport   transport.Transport
	isExitNode  bool
	exitMode    ExitMode
	dialTCP     func(context.Context, string, string) (net.Conn, error)
	blockQUIC   bool
	startTime   time.Time
	packetCount atomic.Uint64
	stopOnce    sync.Once
	stopCh      chan struct{}
	udpFlows    atomic.Int32
}

var (
	TCPBufMin     = 4 * 1024 * 1024
	TCPBufDefault = 16 * 1024 * 1024
	TCPBufMax     = 64 * 1024 * 1024

	// Small VPS exit nodes (e.g. MemoryMax=220M) cannot afford 16-64 MiB TCP
	// receive/send buffers per gVisor socket; 64 KiB..4 MiB comfortably saturates
	// carrier relays while keeping dozens of concurrent flows within budget.
	exitTCPBufMin     = 64 * 1024
	exitTCPBufDefault = 512 * 1024
	exitTCPBufMax     = 4 * 1024 * 1024

	tcpCopyBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 32*1024)
			return &b
		},
	}
	udpSmallBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 4096)
			return &b
		},
	}
	udpLargeBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, 65535)
			return &b
		},
	}
)

func envIntPositive(name string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil && n > 0 {
		return n
	}
	return def
}

func tcpBufferBounds(isExitNode bool) (minB, defB, maxB int) {
	if isExitNode {
		minB = envIntPositive("OPENFLUX_TCP_BUF_MIN", exitTCPBufMin)
		defB = envIntPositive("OPENFLUX_TCP_BUF_DEFAULT", exitTCPBufDefault)
		maxB = envIntPositive("OPENFLUX_TCP_BUF_MAX", exitTCPBufMax)
	} else {
		minB = envIntPositive("OPENFLUX_TCP_BUF_MIN", TCPBufMin)
		defB = envIntPositive("OPENFLUX_TCP_BUF_DEFAULT", TCPBufDefault)
		maxB = envIntPositive("OPENFLUX_TCP_BUF_MAX", TCPBufMax)
	}
	if defB < minB {
		defB = minB
	}
	if maxB < defB {
		maxB = defB
	}
	return minB, defB, maxB
}

// tcpMinRTO is the floor of the tunnel TCP's retransmission timeout. The
// carriers deliver everything, but not always on time - a relay that holds
// packets back for a second or three, a striped link waiting for its lanes to
// come back - and a timeout that fires while the data is merely late costs the
// connection its whole window: gVisor does not undo a spurious one, and after
// two or three of them a connection crawls at a few packets per round trip.
// Real losses (a queue drop) are repaired by SACK and tail loss probes long
// before this. OPENFLUX_TCP_MIN_RTO_MS.
var tcpMinRTO = func() time.Duration {
	if n, err := strconv.Atoi(os.Getenv("OPENFLUX_TCP_MIN_RTO_MS")); err == nil && n > 0 {
		return time.Duration(n) * time.Millisecond
	}
	return 3 * time.Second
}()

// TuneTCP sets the tunnel TCP's buffers, retransmission timeout floor and loss
// detection.
func TuneTCP(s *stack.Stack) {
	tuneTCP(s, false)
}

func tuneTCP(s *stack.Stack, isExitNode bool) {
	minRTO := tcpip.TCPMinRTOOption(tcpMinRTO)
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &minRTO); err != nil {
		utils.Debugf("[TUNNEL] set min RTO: %v", err)
	}
	// Loss detection by duplicate ACKs, not by time (RACK) and no tail loss
	// probes. A carrier hands packets over in order, only sometimes late, so
	// a real loss always shows up as duplicate ACKs - while RACK and TLP take
	// lateness for loss: at the start of every connection the handshake's
	// quick round trip set their clocks, the first data took a few times
	// longer, and the spurious "recovery" left CUBIC at a window of 4 for the
	// next ten seconds. OPENFLUX_TCP_RACK=1 restores gVisor's default.
	if os.Getenv("OPENFLUX_TCP_RACK") != "1" {
		recovery := tcpip.TCPRecovery(0)
		if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &recovery); err != nil {
			utils.Debugf("[TUNNEL] set loss recovery: %v", err)
		}
	}
	minB, defB, maxB := tcpBufferBounds(isExitNode)
	rcv := tcpip.TCPReceiveBufferSizeRangeOption{Min: minB, Default: defB, Max: maxB}
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &rcv); err != nil {
		utils.Debugf("[TUNNEL] set recv buffer: %v", err)
	}
	snd := tcpip.TCPSendBufferSizeRangeOption{Min: minB, Default: defB, Max: maxB}
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &snd); err != nil {
		utils.Debugf("[TUNNEL] set send buffer: %v", err)
	}
	sack := tcpip.TCPSACKEnabled(true)
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &sack); err != nil {
		utils.Debugf("[TUNNEL] set SACK: %v", err)
	}
	modRcv := tcpip.TCPModerateReceiveBufferOption(true)
	if err := s.SetTransportProtocolOption(tcp.ProtocolNumber, &modRcv); err != nil {
		utils.Debugf("[TUNNEL] set moderate recv buf: %v", err)
	}
}

func NewTCPTunnel(trans transport.Transport, isExitNode bool) *TCPTunnel {
	return NewTCPTunnelMode(trans, isExitNode, ExitModeL4)
}

func NewTCPTunnelMode(trans transport.Transport, isExitNode bool, mode ExitMode) *TCPTunnel {
	return NewTCPTunnelWithOptions(trans, isExitNode, mode, ExitOptions{})
}

func buildOutboundTCPDialer(socksAddr string) (func(context.Context, string, string) (net.Conn, error), error) {
	if socksAddr == "" {
		return nil, nil
	}
	if _, _, err := net.SplitHostPort(socksAddr); err != nil {
		return nil, fmt.Errorf("invalid outbound socks5 address %q: %w", socksAddr, err)
	}
	base := &net.Dialer{Timeout: 10 * time.Second}
	d, err := proxy.SOCKS5("tcp", socksAddr, nil, base)
	if err != nil {
		return nil, fmt.Errorf("init outbound socks5 %q: %w", socksAddr, err)
	}
	if cd, ok := d.(proxy.ContextDialer); ok {
		return cd.DialContext, nil
	}
	return func(_ context.Context, network, addr string) (net.Conn, error) {
		return d.Dial(network, addr)
	}, nil
}

func NewTCPTunnelWithOptions(trans transport.Transport, isExitNode bool, mode ExitMode, opts ExitOptions) *TCPTunnel {
	var dialFn func(context.Context, string, string) (net.Conn, error)
	if isExitNode && opts.OutboundSOCKS5 != "" {
		var err error
		dialFn, err = buildOutboundTCPDialer(opts.OutboundSOCKS5)
		if err != nil {
			utils.Infof("[EXIT] %v; falling back to direct dial", err)
		} else {
			utils.Infof("[EXIT] TCP egress chained through SOCKS5 %s (blockQUIC=%t)", opts.OutboundSOCKS5, opts.BlockQUIC)
		}
	}
	t := &TCPTunnel{
		transport:  trans,
		isExitNode: isExitNode,
		exitMode:   mode,
		dialTCP:    dialFn,
		blockQUIC:  opts.BlockQUIC,
		startTime:  time.Now(),
		stopCh:     make(chan struct{}),
	}

	utils.Debugf("[TUNNEL] Net stack init...")
	t.gvisorStack = stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcpProtocol(), udp.NewProtocol},
	})

	tuneTCP(t.gvisorStack, isExitNode)

	tunnelEP := NewTunnelLinkEndpoint()
	if n, ok := trans.(transport.PeerParameterProvider); ok {
		// An exit can build its stack before the session handshake finishes.
		// Until the peer limit is known, use the protocol minimum instead of
		// producing 1500-byte packets that a 1280-byte peer would reject.
		tunnelEP.SetMTU(1280)
		if p, ready := n.PeerParameters(); ready {
			tunnelEP.SetMTU(uint32(min(1500, p.MaxPacketSize)))
		}
	}
	// "->" points towards the internet and "<-" back towards the device on
	// both sides, as in the L3 and utun logs, so one flow reads the same in
	// the client's and the exit's log.
	toPeer, fromPeer := network.DirOutbound, network.DirInbound
	if isExitNode {
		toPeer, fromPeer = network.DirInbound, network.DirOutbound
	}
	tunnelEP.onOutgoingPacket = func(data []byte) {
		network.LogPacket("TUNNEL", toPeer, data)
		if err := trans.Send(data); err != nil {
			utils.Debugf("[TUNNEL] trans.Send error: %v", err)
		}
	}
	t.tunnelEP = tunnelEP

	tunnelNIC := tcpip.NICID(1)
	if err := t.gvisorStack.CreateNIC(tunnelNIC, tunnelEP); err != nil {
		utils.Debugf("[TUNNEL] CreateNIC tunnel error: %v", err)
	}

	if isExitNode {
		t.setupExitNodeProxy(tunnelNIC)
	} else {
		t.setupClient(tunnelNIC)
	}

	trans.Receive(func(data []byte) {
		network.LogPacket("TUNNEL", fromPeer, data)
		tunnelEP.InjectInbound(data)
	})

	utils.SafeGo("tunnel.printStats", t.printStats)
	return t
}

func (t *TCPTunnel) setupExitNodeProxy(tunnelNIC tcpip.NICID) {
	utils.Debugf("[TUNNEL] EXIT NODE - proxy mode (no raw sockets)")

	t.gvisorStack.SetPromiscuousMode(tunnelNIC, true)
	t.gvisorStack.SetSpoofing(tunnelNIC, true)
	t.gvisorStack.AddRoute(tcpip.Route{
		Destination: header.IPv4EmptySubnet,
		NIC:         tunnelNIC,
	})

	fwd := tcp.NewForwarder(t.gvisorStack, 0, 8192, t.handleExitTCP)
	t.gvisorStack.SetTransportProtocolHandler(tcp.ProtocolNumber, fwd.HandlePacket)
	udpFwd := udp.NewForwarder(t.gvisorStack, t.handleExitUDP)
	t.gvisorStack.SetTransportProtocolHandler(udp.ProtocolNumber, udpFwd.HandlePacket)
}

const (
	udpIdleTimeout  = 2 * time.Minute
	dnsIdleTimeout  = 15 * time.Second
	maxExitUDPFlows = 512
)

func udpIdleTimeoutForPort(port uint16) time.Duration {
	if port == 53 {
		return dnsIdleTimeout
	}
	return udpIdleTimeout
}

func (t *TCPTunnel) handleExitUDP(r *udp.ForwarderRequest) bool {
	id := r.ID()
	if t.blockQUIC && id.LocalPort == 443 {
		// Force QUIC/HTTP3 clients back onto TCP+TLS so Xray can inspect SNI.
		return true
	}
	if t.udpFlows.Add(1) > maxExitUDPFlows {
		t.udpFlows.Add(-1)
		return true
	}
	dest := net.JoinHostPort(id.LocalAddress.String(), fmt.Sprintf("%d", id.LocalPort))
	idleTimeout := udpIdleTimeoutForPort(id.LocalPort)
	isDNS := id.LocalPort == 53

	var wq waiter.Queue
	ep, tErr := r.CreateEndpoint(&wq)
	if tErr != nil {
		t.udpFlows.Add(-1)
		utils.Debugf("[EXIT] UDP CreateEndpoint %s: %v", dest, tErr)
		return true
	}
	local := gonet.NewUDPConn(&wq, ep)
	remote, err := net.DialTimeout("udp", dest, 10*time.Second)
	if err != nil {
		utils.Debugf("[EXIT] UDP dial %s failed: %v", dest, err)
		local.Close()
		t.udpFlows.Add(-1)
		return true
	}

	utils.SafeGo("exit.udp-flow", func() {
		defer t.udpFlows.Add(-1)
		refresh := func() {
			deadline := time.Now().Add(idleTimeout)
			_ = local.SetReadDeadline(deadline)
			_ = remote.SetReadDeadline(deadline)
		}
		refresh()
		var once sync.Once
		closeBoth := func() {
			_ = local.Close()
			_ = remote.Close()
		}
		pump := func(dst, src net.Conn) {
			defer once.Do(closeBoth)
			pool := &udpLargeBufPool
			if isDNS {
				pool = &udpSmallBufPool
			}
			bp := pool.Get().(*[]byte)
			defer pool.Put(bp)
			buf := *bp
			for {
				n, err := src.Read(buf)
				if err != nil {
					return
				}
				refresh()
				_ = dst.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if _, err := dst.Write(buf[:n]); err != nil {
					return
				}
			}
		}
		done := make(chan struct{})
		go func() { defer close(done); pump(remote, local) }()
		pump(local, remote)
		<-done
	})
	return true
}

const exitTCPIdleTimeout = 10 * time.Minute

func copyWithIdleTimeout(dst, src, peer net.Conn, idleTimeout time.Duration, buf []byte) {
	refresh := func() {
		if idleTimeout <= 0 {
			return
		}
		deadline := time.Now().Add(idleTimeout)
		_ = src.SetReadDeadline(deadline)
		if peer != nil {
			_ = peer.SetReadDeadline(deadline)
		}
	}
	refresh()
	for {
		n, err := src.Read(buf)
		if n > 0 {
			refresh()
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func (t *TCPTunnel) handleExitTCP(r *tcp.ForwarderRequest) {
	id := r.ID()
	dest := net.JoinHostPort(id.LocalAddress.String(), strconv.Itoa(int(id.LocalPort)))

	var wq waiter.Queue
	ep, tErr := r.CreateEndpoint(&wq)
	if tErr != nil {
		utils.Debugf("[EXIT] CreateEndpoint %s: %v", dest, tErr)
		r.Complete(true)
		return
	}
	r.Complete(false)
	local := gonet.NewTCPConn(&wq, ep)

	utils.SafeGo("exit.flow", func() {
		var remote net.Conn
		var err error
		if t.dialTCP != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			remote, err = t.dialTCP(ctx, "tcp", dest)
			cancel()
		} else {
			remote, err = net.DialTimeout("tcp", dest, 10*time.Second)
		}
		if err != nil {
			utils.Debugf("[EXIT] dial %s failed: %v", dest, err)
			local.Close()
			return
		}
		if tc, ok := remote.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
			_ = tc.SetKeepAliveConfig(net.KeepAliveConfig{
				Enable:   true,
				Idle:     30 * time.Second,
				Interval: 10 * time.Second,
				Count:    3,
			})
			// No SO_RCVBUF / SO_SNDBUF: setting one turns the kernel's
			// buffer autotuning off for the socket and is cut to
			// net.core.[rw]mem_max - 208 KB on a stock Linux. A Telemost exit
			// that asked for 16 MB got 416 KB and fetched from the internet
			// at 1.4 MB/s over a 50 ms path (42 MB/s left alone), which capped
			// every download through it.
		}
		utils.Debugf("[EXIT] %s connected", dest)

		var once sync.Once
		closeBoth := func() {
			local.Close()
			remote.Close()
		}
		go func() {
			defer once.Do(closeBoth)
			bp := tcpCopyBufPool.Get().(*[]byte)
			defer tcpCopyBufPool.Put(bp)
			copyWithIdleTimeout(remote, local, remote, exitTCPIdleTimeout, *bp)
		}()
		bp := tcpCopyBufPool.Get().(*[]byte)
		copyWithIdleTimeout(local, remote, local, exitTCPIdleTimeout, *bp)
		tcpCopyBufPool.Put(bp)
		once.Do(closeBoth)
	})
}

func (t *TCPTunnel) setupClient(tunnelNIC tcpip.NICID) {
	clientAddr := tcpip.AddrFrom4([4]byte{10, 10, 10, 2})
	t.gvisorStack.AddProtocolAddress(tunnelNIC, tcpip.ProtocolAddress{
		Protocol: ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddressWithPrefix{
			Address:   clientAddr,
			PrefixLen: 24,
		},
	}, stack.AddressProperties{})

	t.gvisorStack.AddRoute(tcpip.Route{
		Destination: header.IPv4EmptySubnet,
		NIC:         tunnelNIC,
	})
}

var dialTimeout = 10 * time.Second

func (t *TCPTunnel) DialTCP(address string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("split address: %w", err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return nil, fmt.Errorf("bad port in %q", address)
	}

	ip, err := t.resolveIPv4(host)
	if err != nil {
		return nil, err
	}
	utils.Debugf("[TUNNEL] DialTCP %s -> %s:%d", address, ip.String(), port)

	nic := tcpip.NICID(1)
	if t.isExitNode && false {
		nic = tcpip.NICID(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	conn, err := gonet.DialContextTCP(ctx, t.gvisorStack, tcpip.FullAddress{
		NIC:  nic,
		Addr: tcpip.AddrFrom4([4]byte{ip[0], ip[1], ip[2], ip[3]}),
		Port: uint16(port),
	}, ipv4.ProtocolNumber)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

// resolveIPv4 resolves host to an IPv4 address using the local system
// resolver (for a literal IP this is just a parse, no lookup).
func (t *TCPTunnel) resolveIPv4(host string) (net.IP, error) {
	if literal := net.ParseIP(host); literal != nil {
		if ip4 := literal.To4(); ip4 != nil {
			return ip4, nil
		}
		return nil, fmt.Errorf("IPv6 not supported")
	}

	tcpAddr, err := net.ResolveTCPAddr("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return nil, fmt.Errorf("resolve: %w", err)
	}
	ip4 := tcpAddr.IP.To4()
	if ip4 == nil {
		return nil, fmt.Errorf("IPv6 not supported")
	}
	return ip4, nil
}

func (t *TCPTunnel) DialUDP(address string) (net.Conn, error) {
	udpAddr, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		return nil, fmt.Errorf("resolve UDP: %w", err)
	}
	ip := udpAddr.IP.To4()
	if ip == nil {
		return nil, fmt.Errorf("IPv6 not supported")
	}
	remote := &tcpip.FullAddress{
		NIC:  1,
		Addr: tcpip.AddrFrom4([4]byte{ip[0], ip[1], ip[2], ip[3]}),
		Port: uint16(udpAddr.Port),
	}
	return gonet.DialUDP(t.gvisorStack, nil, remote, ipv4.ProtocolNumber)
}

func (t *TCPTunnel) ListenTCP(port uint16) (net.Listener, error) {
	return gonet.ListenTCP(t.gvisorStack, tcpip.FullAddress{
		NIC:  1,
		Port: port,
	}, ipv4.ProtocolNumber)
}

func (t *TCPTunnel) Close() {
	t.stopOnce.Do(func() {
		close(t.stopCh)
		t.gvisorStack.Close()
	})
}

func (t *TCPTunnel) printStats() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-t.stopCh:
			return
		case <-ticker.C:
			tcp := t.gvisorStack.Stats().TCP
			utils.Packetf("[STATS] uptime=%v mode=%s established=%d segs=%d retrans=%d fastRetx=%d sackRec=%d tlp=%d timeouts=%d spuriousRTO=%d",
				time.Since(t.startTime).Round(time.Second), t.exitMode.String(),
				tcp.CurrentEstablished.Value(), tcp.SegmentsSent.Value(), tcp.Retransmits.Value(),
				tcp.FastRetransmit.Value(), tcp.SACKRecovery.Value(), tcp.TLPRecovery.Value(),
				tcp.Timeouts.Value(), tcp.SpuriousRTORecovery.Value())
			t.logBusiestFlow()
		}
	}
}

// logBusiestFlow logs the congestion state of the connection with the
// largest window - the one a download runs on.
func (t *TCPTunnel) logBusiestFlow() {
	var best tcpip.TCPInfoOption
	for _, te := range t.gvisorStack.RegisteredEndpoints() {
		ep, ok := te.(tcpip.Endpoint)
		if !ok {
			continue
		}
		var info tcpip.TCPInfoOption
		if ep.GetSockOpt(&info) == nil && info.SndCwnd > best.SndCwnd {
			best = info
		}
	}
	if best.SndCwnd > 0 {
		utils.Packetf("[STATS] busiest flow: cwnd=%d ssthresh=%d rtt=%s rttvar=%s rto=%s",
			best.SndCwnd, best.SndSsthresh, best.RTT.Round(time.Millisecond),
			best.RTTVar.Round(time.Millisecond), best.RTO.Round(time.Millisecond))
	}
}

func SetLocalIP(ip string) error { return l3.SetLocalIP(ip) }
