// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
)

// DefaultPort is the port of a destination of the key network that names none.
const DefaultPort = 443

// Destination is one entry of a list of network destinations: a host name, a
// wildcard, or an address, with a port.
type Destination struct {
	// Host is the host name in lower case and in its IDNA ASCII form, without a
	// leading "*." and without a trailing dot, or the address in its shortest
	// form.
	Host string
	// Wildcard is true for an entry that starts with "*.". It matches each name
	// below Host, and not Host itself.
	Wildcard bool
	// Port is zero when every port matches.
	Port int
}

// ParseDestination reads one entry. An entry without a port gets defaultPort,
// where zero stands for every port. An IPv6 address with a port is in brackets,
// such as [2001:db8::1]:443. A host name can be in Unicode or in its IDNA ASCII
// form.
func ParseDestination(text string, defaultPort int) (Destination, error) {
	destination := Destination{Port: defaultPort}
	invalid := errors.New("expected a host name or an address with an optional port, such as api.example.com:443")
	host, rest, ok := splitDestination(text)
	if !ok {
		return Destination{}, invalid
	}
	if p, hasPort := strings.CutPrefix(rest, ":"); hasPort {
		port, err := strconv.Atoi(p)
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != p {
			return Destination{}, fmt.Errorf("the port must be a whole number from 1 to 65535, got %q", p)
		}
		destination.Port = port
	}
	host, destination.Wildcard = strings.CutPrefix(host, "*.")
	if strings.ContainsAny(host, "/\\@*[]") || strings.ContainsFunc(host, notHostRune) {
		return Destination{}, invalid
	}
	// IDNA maps the name before it is lowercased, as in normalizeHost.
	host, err := asciiHost(host)
	if err != nil {
		return Destination{}, errors.New("the host name is not a valid internationalized name")
	}
	// IDNA maps dots such as U+3002 to ".", so the one optional root dot is
	// removed after the mapping.
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if hasEmptyLabel(host) {
		return Destination{}, invalid
	}
	if destination.Wildcard && net.ParseIP(host) != nil {
		return Destination{}, errors.New("a wildcard needs a host name, not an address")
	}
	destination.Host = canonicalAddr(host)
	return destination, nil
}

// Matches reports whether the entry covers the host and the port. The host is a
// name or an address, as a program wrote it. A name is never resolved.
func (d Destination) Matches(host string, port int) bool {
	if d.Port != 0 && d.Port != port {
		return false
	}
	host = normalizeHost(host)
	if d.Wildcard {
		sub, ok := strings.CutSuffix(host, "."+d.Host)
		return ok && !hasEmptyLabel(sub)
	}
	return host == d.Host
}

// splitDestination splits a destination into its host and the rest, which is empty or
// a colon and the port. An IPv6 address has colons: with a port it is in
// brackets, and without one it stands alone. ok is false for a form that is
// neither.
func splitDestination(text string) (host, rest string, ok bool) {
	if inner, bracketed := strings.CutPrefix(text, "["); bracketed {
		addr, after, closed := strings.Cut(inner, "]")
		if !closed || !isIPv6(addr) || (after != "" && !strings.HasPrefix(after, ":")) {
			return "", "", false
		}
		return addr, after, true
	}
	if strings.Count(text, ":") > 1 {
		return text, "", isIPv6(text)
	}
	if i := strings.Index(text, ":"); i >= 0 {
		return text[:i], text[i:], true
	}
	return text, "", true
}

func isIPv6(text string) bool {
	return strings.Contains(text, ":") && net.ParseIP(text) != nil
}

// notHostRune reports a rune that no host name or address has.
func notHostRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r)
}

// hasEmptyLabel reports whether name is empty or has an empty label, left by a
// leading, trailing, or doubled dot.
func hasEmptyLabel(name string) bool {
	for label := range strings.SplitSeq(name, ".") {
		if label == "" {
			return true
		}
	}
	return false
}

// asciiHost gives a host name with letters outside ASCII in its IDNA ASCII form,
// the form in which programs look it up. An ASCII name stays as it is.
func asciiHost(host string) (string, error) {
	if !strings.ContainsFunc(host, func(r rune) bool { return r > unicode.MaxASCII }) {
		return host, nil
	}
	return idna.Lookup.ToASCII(host)
}

// canonicalAddr gives an address in its shortest form, so that two spellings of
// one IPv6 address match. A host name stays as it is.
func canonicalAddr(host string) string {
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	return host
}

// normalizeHost puts a host in the form of Destination.Host. A name that has
// no IDNA ASCII form stays in Unicode and matches no entry. IDNA maps the name
// before it is lowercased, so the name that matches is the name that is
// resolved: Go lowercases U+0130 to "i", where IDNA keeps another label.
func normalizeHost(host string) string {
	if ascii, err := asciiHost(host); err == nil {
		host = strings.ToLower(ascii)
	}
	return canonicalAddr(strings.TrimSuffix(host, "."))
}
