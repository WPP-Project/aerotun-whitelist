package tunnel

import "github.com/p1neappleXpress/OpenFlux/transport"

type proxyExit struct {
	trans transport.Transport
	opts  ExitOptions
	tun   *TCPTunnel
}

func newProxyExit(trans transport.Transport) *proxyExit {
	return &proxyExit{trans: trans}
}

func newProxyExitWithOptions(trans transport.Transport, opts ExitOptions) (*proxyExit, error) {
	if _, err := buildOutboundTCPDialer(opts.OutboundSOCKS5); err != nil {
		return nil, err
	}
	return &proxyExit{trans: trans, opts: opts}, nil
}

func (p *proxyExit) Mode() string { return "proxy" }

func (p *proxyExit) Start() error {
	p.tun = NewTCPTunnelWithOptions(p.trans, true, ExitModeL4, p.opts)
	return nil
}

func (p *proxyExit) Stop() error {
	if p.tun != nil {
		p.tun.Close()
	}
	return nil
}
