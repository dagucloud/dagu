// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandbox_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

func TestParseDestination(t *testing.T) {
	t.Parallel()

	for _, text := range []string{
		"API.example.com", "db.internal:5432", "localhost", "*.example.net", "Bücher.example",
		"xn--bcher-kva.example", "*.xn--bcher-kva.example", "a-b.c0.example.com:443",
		"10.1.2.3:8080", "2001:0db8:0:0:0:0:0:1", "[2001:DB8::1]:8443", "[::ffff:10.0.0.1]",
		"*", "host.internal:5432", "*.host.internal",
	} {
		_, err := sandbox.ParseDestination(text, sandbox.DefaultPort)
		assert.NoError(t, err, text)
	}
}

func TestParseDestinationRejects(t *testing.T) {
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
		// "*" stands alone.
		"*:443", "**",
		// Only the ports that an entry names reach the host.
		"host.internal", "HOST.internal",
	} {
		_, err := sandbox.ParseDestination(text, sandbox.DefaultPort)
		assert.Error(t, err, "%q", text)
	}
}

// An entry of sandbox.deny_network names every port of host.internal without
// a port.
func TestParseDenyHostInternal(t *testing.T) {
	t.Parallel()

	entry, err := sandbox.ParseDestination("host.internal", 0)
	require.NoError(t, err)
	assert.True(t, entry.Matches(sandbox.HostInternal, 5432))
}

func TestDestinationMatches(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		entry, host string
		port        int
		want        bool
	}{
		{"api.example.com", "API.example.com", 443, true},
		{"api.example.com", "api.example.com", 80, false},
		{"api.example.com:80", "api.example.com", 80, true},
		{"api.example.com", "evil-api.example.com", 443, false},
		{"api.example.com", "api.example.com.evil.test", 443, false},
		{"*.example.net", "a.b.example.net", 443, true},
		{"*.example.net", "example.net", 443, false},
		{"*.example.net", "xexample.net", 443, false},
		{"[2001:DB8::1]:8443", "2001:0db8:0:0:0:0:0:1", 8443, true},
		{"2001:db8::1", "2001:db8::1", 443, true},
		{"10.1.2.3", "10.1.2.3", 443, true},
		{"[::ffff:10.1.2.3]", "10.1.2.3", 443, true},
		{"10.1.2.3", "::ffff:10.1.2.3", 443, true},
		{"Bücher.example", "xn--bcher-kva.example", 443, true},
		{"xn--bcher-kva.example", "BÜCHER.example", 443, true},
		// IDNA does not map U+0130 to "i", as Go's lower case does.
		{"bi.example", "bİ.example", 443, false},
		// "*" stands for addresses, which a name is not before it resolves.
		{"*", "example.com", 443, false},
		{"*", "1.1.1.1", 443, false},
	} {
		entry, err := sandbox.ParseDestination(tc.entry, sandbox.DefaultPort)
		require.NoError(t, err, tc.entry)
		host, err := sandbox.CanonicalHost(tc.host)
		require.NoError(t, err, tc.host)
		assert.Equal(t, tc.want, entry.Matches(host, tc.port), "%s %s:%d", tc.entry, tc.host, tc.port)
	}

	everyPort, err := sandbox.ParseDestination("api.example.com", 0)
	require.NoError(t, err)
	assert.True(t, everyPort.Matches("api.example.com", 80), "without a default port, every port matches")
}

func TestCanonicalHostRejects(t *testing.T) {
	t.Parallel()

	// A program can look up and dial these, and no entry can name them.
	for _, host := range []string{"", "my_host.example", "example.com.", "fe80::1%eth0", "a..b", "300.1.2.3"} {
		_, err := sandbox.CanonicalHost(host)
		assert.ErrorIs(t, err, sandbox.ErrInvalidHost, "%q", host)
	}
}
