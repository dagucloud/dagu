// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
)

// ipAccessPolicy restricts the clients of the server by address, with
// allowedIPs and trustedProxies. For those of the tunnel, tunnelIPs replaces
// allowedIPs unless it is empty.
type ipAccessPolicy struct {
	allowedIPs     []netip.Prefix
	trustedProxies []netip.Prefix
	tunnelIPs      []netip.Prefix
}

// newIPAccessPolicy returns the policy of ip_access in cfg and of
// tunnelAllowedIPs, tunnel.allowed_ips.
func newIPAccessPolicy(cfg config.IPAccessConfig, tunnelAllowedIPs []string) (*ipAccessPolicy, error) {
	allowedIPs, err := parseIPAccessPrefixes("allowed IP", cfg.AllowedIPs)
	if err != nil {
		return nil, err
	}
	trustedProxies, err := parseIPAccessPrefixes("trusted proxy", cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}
	tunnelIPs, err := parseIPAccessPrefixes("tunnel allowed IP", tunnelAllowedIPs)
	if err != nil {
		return nil, err
	}
	return &ipAccessPolicy{allowedIPs: allowedIPs, trustedProxies: trustedProxies, tunnelIPs: tunnelIPs}, nil
}

func parseIPAccessPrefixes(kind string, values []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := parseIPAccessPrefix(value)
		if err != nil {
			return nil, fmt.Errorf("invalid %s %q: %w", kind, value, err)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}

func parseIPAccessPrefix(value string) (netip.Prefix, error) {
	if strings.Contains(value, "/") {
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			return netip.Prefix{}, err
		}
		if prefix.Addr().Is4In6() {
			if prefix.Bits() < 96 {
				return netip.Prefix{}, fmt.Errorf("mapped IPv4 prefix length must be at least 96")
			}
			prefix = netip.PrefixFrom(prefix.Addr().Unmap(), prefix.Bits()-96)
		}
		return prefix.Masked(), nil
	}

	addr, err := netip.ParseAddr(value)
	if err != nil {
		return netip.Prefix{}, err
	}
	addr = addr.Unmap()
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func (p *ipAccessPolicy) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.admits(r) {
			http.Error(w, "access denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// admits reports whether the client of r may reach the server. A client of
// the tunnel is judged by the address that the tunnel tells, never by a
// header, and is refused when the tunnel cannot tell one. Any other client is
// judged by its peer, unless trustedProxies names the proxies that tell the
// client: a loopback peer alone does not show that a proxy wrote the header.
// Without a list, every client is admitted.
func (p *ipAccessPolicy) admits(r *http.Request) bool {
	if client, ok := auth.TunnelClient(r.Context()); ok {
		allowed := p.tunnelIPs
		if len(allowed) == 0 {
			allowed = p.allowedIPs
		}
		return len(allowed) == 0 || client.IsValid() && prefixesContain(allowed, client.Addr())
	}
	if len(p.allowedIPs) == 0 {
		return true
	}
	client, err := parseRequestIP(r.RemoteAddr)
	if len(p.trustedProxies) > 0 {
		client, err = clientIP(r, p.isTrustedProxy)
	}
	return err == nil && prefixesContain(p.allowedIPs, client)
}

// identifyClient carries the address of the client of each request in its
// context, for the limit on failed sign-ins and the audit log. It takes the
// word of a trusted proxy and of any loopback address, listed in
// trustedProxies or not, so that the clients of a proxy on the same host keep
// a limit each. A request whose client cannot be told carries none.
func (p *ipAccessPolicy) identifyClient(next http.Handler) http.Handler {
	trusted := func(addr netip.Addr) bool {
		return addr.IsLoopback() || p.isTrustedProxy(addr)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if client, err := clientIP(r, trusted); err == nil {
			r = r.WithContext(authmodel.WithClientIP(r.Context(), client.String()))
		}
		next.ServeHTTP(w, r)
	})
}

// fromTrustedProxy reports whether the request's direct peer is a trusted
// proxy. With no trusted proxies configured, only loopback peers qualify. A
// request on the local socket or through the tunnel never does.
func (p *ipAccessPolicy) fromTrustedProxy(r *http.Request) bool {
	return fromProxy(r, p.isTrustedProxy)
}

// fromProxy reports whether the direct peer of r is a proxy that trusted
// accepts. A request on the local socket or through the tunnel never comes
// from one.
func fromProxy(r *http.Request, trusted func(netip.Addr) bool) bool {
	if _, throughTunnel := auth.TunnelClient(r.Context()); throughTunnel || auth.FromLocalSocket(r) {
		return false
	}
	peer, err := parseRequestIP(r.RemoteAddr)
	return err == nil && trusted(peer)
}

// isTrustedProxy reports whether addr is a trusted proxy: one of
// trustedProxies, or a loopback address when there are none.
func (p *ipAccessPolicy) isTrustedProxy(addr netip.Addr) bool {
	if len(p.trustedProxies) == 0 {
		return addr.IsLoopback()
	}
	return prefixesContain(p.trustedProxies, addr)
}

// clientIP returns the address of the client of r. It is the peer, unless
// fromProxy reports the peer as a proxy that trusted accepts. Then it is the
// rightmost address of X-Forwarded-For that trusted does not accept, or the
// leftmost one when it accepts all: each proxy appends the address that it
// received the request from, so what the client wrote ahead of that does not
// count. Without an address in X-Forwarded-For, it is X-Real-IP, and without
// that, the peer. It fails when the address that it would take does not
// parse.
func clientIP(r *http.Request, trusted func(netip.Addr) bool) (netip.Addr, error) {
	peer, err := parseRequestIP(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, err
	}
	if !fromProxy(r, trusted) {
		return peer, nil
	}

	var forwarded netip.Addr
	values := r.Header.Values("X-Forwarded-For")
	for _, value := range slices.Backward(values) {
		parts := strings.Split(value, ",")
		for _, part := range slices.Backward(parts) {
			// A list may hold empty elements, which mean nothing.
			if strings.TrimSpace(part) == "" {
				continue
			}
			addr, err := parseRequestIP(part)
			if err != nil {
				return netip.Addr{}, err
			}
			if !trusted(addr) {
				return addr, nil
			}
			forwarded = addr
		}
	}
	if forwarded.IsValid() {
		return forwarded, nil
	}

	if values := r.Header.Values("X-Real-IP"); len(values) > 0 {
		if len(values) != 1 {
			return netip.Addr{}, fmt.Errorf("multiple X-Real-IP headers")
		}
		return parseRequestIP(values[0])
	}
	return peer, nil
}

func parseRequestIP(value string) (netip.Addr, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return netip.Addr{}, fmt.Errorf("empty IP address")
	}
	if addr, err := netip.ParseAddr(value); err == nil {
		return addr.Unmap(), nil
	}
	addrPort, err := netip.ParseAddrPort(value)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("invalid IP address %q: %w", value, err)
	}
	return addrPort.Addr().Unmap(), nil
}

func prefixesContain(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, prefix := range prefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}
