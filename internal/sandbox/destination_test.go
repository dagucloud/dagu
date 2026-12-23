// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

func TestCheckDestination(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		"API.example.com", "db.internal:5432", "localhost", "*.example.net", "Bücher.example",
		"xn--bcher-kva.example", "*.xn--bcher-kva.example", "a-b.c0.example.com:443",
		"10.1.2.3:8080", "2001:0db8:0:0:0:0:0:1", "[2001:DB8::1]:8443", "[::ffff:10.0.0.1]",
	} {
		assert.NoError(t, sandbox.CheckDestination(text), text)
	}
}

func TestCheckDestinationRejects(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		// Not a host name.
		"", ".", "*.", "a..b", "api.example.com.", "api.example.com..", "-api.example.com", "api-.example.com",
		"a.com,b.com", "example.com?x=1", "#", "%%", "${params.host}", "user@example.com", "api example.com",
		"api.example.com\n", "api.\x00example.com", "https://api.example.com", "api.example.com/path",
		"my_host.example", "bü_cher.example", "*.*.example.com", "example.*",
		// A label has at most 63 characters.
		strings.Repeat("a", 64) + ".example",
		// A number in the last label reads as an address.
		"300.1.2.3", "1.2.3", "example.123",
		// Not an address.
		"*.10.0.0.1", "[::1", "[::1]x", "[10.0.0.1]:443", "2001:db8::zz", "fe80::1%en0", "[fe80::1%en0]:443",
		// Not a port.
		":443", "api.example.com:", "[::1]:", "api.example.com:0", "api.example.com:65536",
		"api.example.com:0443", "api.example.com:https",
	} {
		assert.Error(t, sandbox.CheckDestination(text), "%q", text)
	}
}
