// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package tunnel

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"tailscale.com/ipn"
	"tailscale.com/tsnet"
)

// connectTimeout bounds the wait for the node to join the tailnet.
const connectTimeout = 60 * time.Second

// TailscaleProvider implements the Provider interface for Tailscale.
type TailscaleProvider struct {
	config    *TailscaleConfig
	stateDir  string
	mu        sync.RWMutex
	status    Status
	publicURL string
	startedAt time.Time
	errMsg    string
	server    *tsnet.Server
	listener  net.Listener
}

// NewTailscaleProvider creates a new Tailscale tunnel provider.
// Note: cfg.Hostname should be set by the caller (loader sets default to AppSlug)
func NewTailscaleProvider(cfg *TailscaleConfig, dataDir string) (*TailscaleProvider, error) {
	// Set state directory
	stateDir := cfg.StateDir
	if stateDir == "" {
		stateDir = filepath.Join(dataDir, "tailscale")
	}

	// Ensure state directory exists
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create tailscale state directory: %w", err)
	}

	return &TailscaleProvider{
		config:   cfg,
		stateDir: stateDir,
		status:   StatusDisabled,
	}, nil
}

// Name returns the provider name.
func (p *TailscaleProvider) Name() ProviderType {
	return ProviderTailscale
}

// Start joins the tailnet and opens the listener of the tunnel. It returns
// once the listener is open, or when joining fails, times out, or ctx ends.
func (p *TailscaleProvider) Start(ctx context.Context) error {
	p.mu.Lock()
	if p.status == StatusConnected || p.status == StatusConnecting {
		p.mu.Unlock()
		return nil
	}
	p.status = StatusConnecting
	p.startedAt = time.Now()
	p.errMsg = ""
	srv := &tsnet.Server{
		Hostname: p.config.Hostname,
		Dir:      p.stateDir,
		AuthKey:  p.config.AuthKey,
	}
	p.server = srv
	p.mu.Unlock()

	publicURL, ln, err := p.connect(ctx, srv)
	if err != nil {
		p.mu.Lock()
		p.server = nil
		p.status = StatusError
		p.errMsg = err.Error()
		p.mu.Unlock()
		return fmt.Errorf("tunnel failed: %w", err)
	}

	p.mu.Lock()
	p.publicURL = publicURL
	p.listener = ln
	p.status = StatusConnected
	p.mu.Unlock()
	return nil
}

// connect starts srv, joins the tailnet with it, and opens the listener of
// the mode that the configuration sets. It returns the URL of the tunnel, or
// an error when joining fails or ctx ends first; srv is then closed, unless
// it failed to start, as tsnet cannot close such a node.
func (p *TailscaleProvider) connect(ctx context.Context, srv *tsnet.Server) (string, net.Listener, error) {
	if err := srv.Start(); err != nil {
		return "", nil, fmt.Errorf("failed to start tailscale: %w", err)
	}
	// The listeners of TLS and Funnel wait without a context until the node
	// runs, and closing the node does not end that wait. join runs apart so
	// that connect returns when ctx ends; a join blocked there stays blocked.
	type joined struct {
		publicURL string
		ln        net.Listener
		err       error
	}
	result := make(chan joined, 1)
	go func() {
		publicURL, ln, err := p.join(ctx, srv)
		result <- joined{publicURL: publicURL, ln: ln, err: err}
	}()
	select {
	case r := <-result:
		if r.err != nil {
			_ = srv.Close()
			return "", nil, r.err
		}
		return r.publicURL, r.ln, nil
	case <-ctx.Done():
		// Closing srv closes its listeners; one that join opens later
		// belongs to a closed node.
		_ = srv.Close()
		return "", nil, ctx.Err()
	}
}

// join waits until srv has joined the tailnet, and opens the listener of the
// mode that the configuration sets. It returns the URL of the tunnel.
func (p *TailscaleProvider) join(ctx context.Context, srv *tsnet.Server) (string, net.Listener, error) {
	lc, err := srv.LocalClient()
	if err != nil {
		return "", nil, fmt.Errorf("failed to get tailscale client: %w", err)
	}

	// Wait for the node to join the tailnet.
	deadline := time.After(connectTimeout)
	for {
		status, err := lc.Status(ctx)
		if err == nil && status.BackendState == "Running" {
			break
		}
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-deadline:
			return "", nil, fmt.Errorf("timeout waiting for tailscale connection (%s)", connectTimeout)
		case <-time.After(100 * time.Millisecond):
		}
	}

	status, err := lc.Status(ctx)
	if err != nil {
		return "", nil, fmt.Errorf("failed to get tailscale status: %w", err)
	}
	dnsName := status.Self.DNSName
	if dnsName != "" && dnsName[len(dnsName)-1] == '.' {
		dnsName = dnsName[:len(dnsName)-1]
	}

	var ln net.Listener
	scheme := "https"
	switch {
	case p.config.Funnel:
		// Funnel serves the public internet over TLS.
		if ln, err = srv.ListenFunnel("tcp", ":443"); err != nil {
			return "", nil, fmt.Errorf("failed to start funnel listener: %w", err)
		}
	case p.config.HTTPS:
		// TLS on the tailnet needs HTTPS enabled in the Tailscale admin.
		if ln, err = srv.ListenTLS("tcp", ":443"); err != nil {
			return "", nil, fmt.Errorf("failed to start TLS listener: %w", err)
		}
	default:
		// Plain HTTP on the tailnet, which WireGuard already encrypts.
		scheme = "http"
		if ln, err = srv.Listen("tcp", ":80"); err != nil {
			return "", nil, fmt.Errorf("failed to start listener: %w", err)
		}
	}
	return fmt.Sprintf("%s://%s", scheme, dnsName), ln, nil
}

// Stop closes the listener of the tunnel and leaves the tailnet.
func (p *TailscaleProvider) Stop(_ context.Context) error {
	p.mu.Lock()
	server, listener := p.server, p.listener
	p.status = StatusDisabled
	p.publicURL = ""
	p.server = nil
	p.listener = nil
	p.mu.Unlock()

	if listener != nil {
		_ = listener.Close()
	}
	if server != nil {
		_ = server.Close()
	}
	return nil
}

// Listener returns the listener of the tunnel while it is connected, or nil.
func (p *TailscaleProvider) Listener() net.Listener {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.listener
}

// Info returns current tunnel information.
func (p *TailscaleProvider) Info() Info {
	p.mu.RLock()
	defer p.mu.RUnlock()

	mode := "direct"
	if p.config.Funnel {
		mode = "funnel"
	}

	return Info{
		Provider:  ProviderTailscale,
		Status:    p.status,
		PublicURL: p.publicURL,
		Error:     p.errMsg,
		StartedAt: p.startedAt,
		Mode:      mode,
		IsPublic:  p.config.Funnel,
	}
}

// PublicURL returns the public URL when connected.
func (p *TailscaleProvider) PublicURL() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.publicURL
}

// IsPublic returns true if Funnel is enabled.
func (p *TailscaleProvider) IsPublic() bool {
	return p.config.Funnel
}

// ClientAddr returns the address of the client of c, a connection that the
// listener of the tunnel accepted. For a connection that Funnel relays, it is
// the address of the visitor, which Tailscale gives apart from the remote
// address of the connection, the relay's. For a connection from the tailnet,
// it is the address of the peer. It is the zero AddrPort when the address
// cannot be found.
func ClientAddr(c net.Conn) netip.AddrPort {
	if tlsConn, ok := c.(*tls.Conn); ok {
		c = tlsConn.NetConn()
	}
	if funnel, ok := c.(*ipn.FunnelConn); ok {
		return unmap(funnel.Src)
	}
	remote := c.RemoteAddr()
	if remote == nil {
		return netip.AddrPort{}
	}
	addr, err := netip.ParseAddrPort(remote.String())
	if err != nil {
		return netip.AddrPort{}
	}
	return unmap(addr)
}

// unmap returns addr with an IPv4-mapped IPv6 address as IPv4.
func unmap(addr netip.AddrPort) netip.AddrPort {
	return netip.AddrPortFrom(addr.Addr().Unmap(), addr.Port())
}
