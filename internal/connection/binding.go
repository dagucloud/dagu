// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package connection

import (
	"cmp"
	"net"
	"net/netip"
	"net/url"
	"slices"
	"strings"
)

// Default ports, which a bound host without a port matches.
const (
	httpPort  = "80"
	httpsPort = "443"
	imapsPort = "993"
)

// smtpPorts are the submission ports, implicit TLS and STARTTLS, that a
// bound host without a port matches for SMTP.
var smtpPorts = []string{"465", "587"}

// BindsURL reports whether c's access tokens may be sent to u over HTTP: u
// is HTTPS and its host matches one of c's bound hosts. A hostname matches
// without regard to case or one trailing dot, never a subdomain; an IP
// literal matches only the same address. A bound host without a port
// matches only port 443.
func (c *Connection) BindsURL(u *url.URL) bool {
	if u == nil || !strings.EqualFold(u.Scheme, "https") || u.Hostname() == "" {
		return false
	}
	port := u.Port()
	if port == "" {
		port = httpsPort
	}
	return c.bindsHost(u.Hostname(), port, []string{httpsPort})
}

// BindsModelURL reports whether a model connection c may send its key to
// u, its base URL of protocol: u is HTTPS, or HTTP where c's preset
// accepts it, and its host matches one of c's bound hosts as BindsURL
// states. A bound host without a port matches only the default port of u's
// scheme.
func (c *Connection) BindsModelURL(protocol Protocol, u *url.URL) bool {
	if c.Model == nil || u == nil || u.Hostname() == "" {
		return false
	}
	row, ok := lookupModelPreset(c.Model.Preset, protocol)
	if !ok {
		return false
	}
	defaultPort := httpsPort
	switch {
	case strings.EqualFold(u.Scheme, "https"):
	case strings.EqualFold(u.Scheme, "http") && row.allowsHTTP():
		defaultPort = httpPort
	default:
		return false
	}
	return c.bindsHost(u.Hostname(), cmp.Or(u.Port(), defaultPort), []string{defaultPort})
}

// BindsModelsURL reports whether a read of the models of c, a model
// connection, may send its key to u, its models URL of protocol. A custom
// models URL must be on c's bound hosts, as BindsModelURL states. A
// preset's models URL shares the origin of a base URL, which the key
// lookup checks, so it always may.
func (c *Connection) BindsModelsURL(protocol Protocol, u *url.URL) bool {
	if c.Model == nil {
		return false
	}
	if c.Model.Preset != presetCustom {
		return true
	}
	return c.BindsModelURL(protocol, u)
}

// BindsIMAP reports whether c's access tokens may be sent to the IMAP
// server at host and port. Hosts match as BindsURL states; a bound host
// without a port matches only port 993.
func (c *Connection) BindsIMAP(host, port string) bool {
	return c.bindsHost(host, port, []string{imapsPort})
}

// BindsSMTP reports whether c's access tokens may be sent to the SMTP
// server at host and port. Hosts match as BindsURL states; a bound host
// without a port matches only port 465 or 587.
func (c *Connection) BindsSMTP(host, port string) bool {
	return c.bindsHost(host, port, smtpPorts)
}

// bindsHost reports whether host and port match one of c's bound hosts,
// where an entry without a port matches any of defaultPorts.
func (c *Connection) bindsHost(host, port string, defaultPorts []string) bool {
	if host == "" || port == "" {
		return false
	}
	host = normalizeHost(host)
	for _, entry := range c.AllBoundHosts() {
		entryHost, entryPort := splitBoundHost(entry)
		portMatches := entryPort == port || (entryPort == "" && slices.Contains(defaultPorts, port))
		if portMatches && sameHost(normalizeHost(entryHost), host) {
			return true
		}
	}
	return false
}

// splitBoundHost splits a bound host entry, a hostname or host:port, into
// its host and port. The port is empty when the entry names none.
func splitBoundHost(entry string) (host, port string) {
	if h, p, err := net.SplitHostPort(entry); err == nil {
		return h, p
	}
	return strings.TrimSuffix(strings.TrimPrefix(entry, "["), "]"), ""
}

func normalizeHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, "."))
}

// sameHost compares IP literals as addresses, so two spellings of one IPv6
// address match, and hostnames as strings.
func sameHost(a, b string) bool {
	ipA, errA := netip.ParseAddr(a)
	ipB, errB := netip.ParseAddr(b)
	if errA == nil || errB == nil {
		return errA == nil && errB == nil && ipA == ipB
	}
	return a == b
}
