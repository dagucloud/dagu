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

// hostNames converts a host name to the IDNA ASCII form in which programs
// look it up. It refuses a name with a character other than a letter, a
// digit, or a hyphen, and a name with an empty label or one that is too long.
var hostNames = idna.New(idna.MapForLookup(), idna.BidiRule(), idna.VerifyDNSLength(true))

var errDestination = errors.New("expected a host name, a wildcard such as *.example.com, or an address, with an optional port, such as api.example.com:443")

// CheckDestination refuses text unless it is an entry of the key network: a
// host name, a wildcard, or an address, with an optional port (Spec 117,
// "Network"). An IPv6 address with a port is in brackets, such as
// [2001:db8::1]:443. A host name can be in Unicode or in its IDNA ASCII form.
func CheckDestination(text string) error {
	host, err := destinationHost(text)
	if err != nil {
		return err
	}
	host, wildcard := strings.CutPrefix(host, "*.")
	if net.ParseIP(host) != nil {
		if wildcard {
			return errors.New("a wildcard needs a host name, not an address")
		}
		return nil
	}
	name, err := hostNames.ToASCII(host)
	// The last label is neither empty nor a number. It is empty for a name
	// that ends with the dot of the root, which some versions of IDNA accept,
	// and a number makes the name read as a malformed address, such as
	// 300.1.2.3.
	last := name[strings.LastIndex(name, ".")+1:]
	if err != nil || strings.Trim(last, "0123456789") == "" {
		return errDestination
	}
	return nil
}

// destinationHost returns the host of an entry and checks its port. An IPv6
// address has colons: with a port it is in brackets, and without one it
// stands alone.
func destinationHost(text string) (string, error) {
	host := text
	var port string
	var hasPort bool
	switch {
	case strings.HasPrefix(text, "["):
		addr, rest, closed := strings.Cut(text[1:], "]")
		if !closed || !isIPv6(addr) {
			return "", errDestination
		}
		host = addr
		if rest != "" {
			if port, hasPort = strings.CutPrefix(rest, ":"); !hasPort {
				return "", errDestination
			}
		}
	case strings.Count(text, ":") > 1:
		if !isIPv6(text) {
			return "", errDestination
		}
	default:
		host, port, hasPort = strings.Cut(text, ":")
	}
	if hasPort {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != port {
			return "", fmt.Errorf("the port must be a whole number from 1 to 65535, got %q", port)
		}
	}
	return host, nil
}

func isIPv6(text string) bool {
	return strings.Contains(text, ":") && net.ParseIP(text) != nil
}
