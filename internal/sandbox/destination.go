// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// DefaultPort is the port of an entry of the key network that names none.
const DefaultPort = 443

// HostInternal is the name at which a sandbox reaches the loopback interface
// of the host, on each port that an entry of the key network names with it.
const HostInternal = "host.internal"

// everyPublic is the entry that stands for every public address on every
// port.
const everyPublic = "*"

// hostNames converts a host name to the IDNA ASCII form in which programs
// look it up, in lower case. It refuses a name with a character other than a
// letter, a digit, or a hyphen, and a name with an empty label or one that is
// too long.
var hostNames = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

var errDestination = errors.New(`expected "*", a host name, a wildcard such as *.example.com, or an address, with an optional port, such as api.example.com:443`)

// Destination is an entry of a list of network destinations (Spec 117,
// "Network"): "*", or a host name, a wildcard, or an address, with a port.
type Destination struct {
	// host is in the form that CanonicalHost gives, without the "*." of a
	// wildcard.
	host string
	// wildcard is true for an entry that starts with "*.". It matches each
	// name below host, and not host itself.
	wildcard bool
	// public is true for the entry "*", which stands for every public
	// address on every port. It names no host.
	public bool
	// port is zero when every port matches.
	port int
}

// ParseDestination reads an entry of the key network, or of the setting
// sandbox.deny_network. An entry without a port gets defaultPort, where zero
// stands for every port. An IPv6 address with a port is in brackets, such as
// [2001:db8::1]:443. A host name can be in Unicode or in its IDNA ASCII form.
// Where there is a default port, host.internal needs a port of its own: only
// the ports that an entry names reach the host.
func ParseDestination(text string, defaultPort int) (Destination, error) {
	if text == everyPublic {
		return Destination{public: true}, nil
	}
	host, port, err := splitDestination(text)
	if err != nil {
		return Destination{}, err
	}
	destination := Destination{port: defaultPort}
	if port != 0 {
		destination.port = port
	}
	host, destination.wildcard = strings.CutPrefix(host, "*.")
	if destination.host, err = CanonicalHost(host); err != nil {
		return Destination{}, errDestination
	}
	switch {
	case destination.wildcard && isAddr(destination.host):
		return Destination{}, errors.New("a wildcard needs a host name, not an address")
	case destination.host == HostInternal && !destination.wildcard && port == 0 && defaultPort != 0:
		return Destination{}, errors.New("host.internal needs a port, such as host.internal:5432")
	}
	return destination, nil
}

// Matches reports whether the entry names host and port. host is in the form
// that CanonicalHost gives. A name is never resolved, so the entry "*", which
// stands for addresses, names no host.
func (d Destination) Matches(host string, port int) bool {
	if d.public || d.port != 0 && d.port != port {
		return false
	}
	if d.wildcard {
		return strings.HasSuffix(host, "."+d.host)
	}
	return host == d.host
}

// exact reports whether the entry names host itself, which is not true of a
// wildcard.
func (d Destination) exact(host string, port int) bool {
	return !d.wildcard && d.Matches(host, port)
}

// CanonicalHost returns a host name in lower case and in its IDNA ASCII form,
// or an address in its shortest form, with an IPv4-mapped IPv6 address as
// IPv4, so that two spellings of one host compare equal. It refuses anything
// else, such as a name that ends with a dot, or an IPv6 address with a zone.
func CanonicalHost(host string) (string, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" {
			return "", ErrInvalidHost
		}
		return addr.Unmap().String(), nil
	}
	name, err := hostNames.ToASCII(host)
	// The last label is neither empty nor a number. It is empty for a name
	// that ends with the dot of the root, which some versions of IDNA accept,
	// and a number makes the name read as a malformed address, such as
	// 300.1.2.3.
	last := name[strings.LastIndex(name, ".")+1:]
	if err != nil || strings.Trim(last, "0123456789") == "" {
		return "", ErrInvalidHost
	}
	return name, nil
}

// splitDestination returns the host of an entry, and its port or zero. An
// IPv6 address has colons: with a port it is in brackets, and without one it
// stands alone.
func splitDestination(text string) (host string, port int, err error) {
	host = text
	var portText string
	var hasPort bool
	switch {
	case strings.HasPrefix(text, "["):
		addr, rest, closed := strings.Cut(text[1:], "]")
		if !closed || !isIPv6(addr) {
			return "", 0, errDestination
		}
		host = addr
		if rest != "" {
			if portText, hasPort = strings.CutPrefix(rest, ":"); !hasPort {
				return "", 0, errDestination
			}
		}
	case strings.Count(text, ":") > 1:
		if !isIPv6(text) {
			return "", 0, errDestination
		}
	default:
		host, portText, hasPort = strings.Cut(text, ":")
	}
	if hasPort {
		port, err = strconv.Atoi(portText)
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
			return "", 0, fmt.Errorf("the port must be a whole number from 1 to 65535, got %q", portText)
		}
	}
	return host, port, nil
}

func isIPv6(text string) bool {
	addr, err := netip.ParseAddr(text)
	return err == nil && addr.Is6() && addr.Zone() == ""
}

func isAddr(host string) bool {
	_, err := netip.ParseAddr(host)
	return err == nil
}
