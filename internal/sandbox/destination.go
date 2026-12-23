// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// defaultPort is the port of a destination that names none.
const defaultPort = 443

// Destination is an entry of the key network: a host name, a wildcard, or an
// address, with a port (Spec 117, "Network").
type Destination struct {
	// Host is the host name in lower case and in its IDNA ASCII form, without
	// a leading "*." and without a trailing dot, or the address in its
	// shortest form.
	Host string
	// Wildcard is true for an entry that starts with "*.". It stands for each
	// name below Host, and not for Host itself.
	Wildcard bool
	// Port is the port that the entry names, or 443.
	Port int
}

// hostNames converts a host name to the IDNA ASCII form in which programs
// look it up. It refuses a name with a character other than a letter, a
// digit, or a hyphen, and a name with an empty label or one that is too long.
var hostNames = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

var errDestination = errors.New("expected a host name, a wildcard such as *.example.com, or an address, with an optional port, such as api.example.com:443")

// ParseDestination reads an entry of the key network. An IPv6 address with a
// port is in brackets, such as [2001:db8::1]:443. A host name can be in
// Unicode or in its IDNA ASCII form.
func ParseDestination(text string) (Destination, error) {
	host, port, err := splitDestination(text)
	if err != nil {
		return Destination{}, err
	}
	destination := Destination{Port: port}
	host, destination.Wildcard = strings.CutPrefix(host, "*.")
	if ip := net.ParseIP(host); ip != nil {
		if destination.Wildcard {
			return Destination{}, errors.New("a wildcard needs a host name, not an address")
		}
		destination.Host = ip.String()
		return destination, nil
	}
	name, err := hostNames.ToASCII(host)
	// The last label is neither empty nor a number. It is empty for a name
	// that ends with the dot of the root, which some versions of IDNA accept,
	// and a number makes the name read as a malformed address, such as
	// 300.1.2.3.
	last := name[strings.LastIndex(name, ".")+1:]
	if err != nil || strings.Trim(last, "0123456789") == "" {
		return Destination{}, errDestination
	}
	destination.Host = name
	return destination, nil
}

// splitDestination splits an entry into its host and its port. An IPv6
// address has colons: with a port it is in brackets, and without one it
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
	if !hasPort {
		return host, defaultPort, nil
	}
	port, err = strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return "", 0, fmt.Errorf("the port must be a whole number from 1 to 65535, got %q", portText)
	}
	return host, port, nil
}

func isIPv6(text string) bool {
	return strings.Contains(text, ":") && net.ParseIP(text) != nil
}
