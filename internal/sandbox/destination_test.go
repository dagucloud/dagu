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

// An entry is read into the form in which programs name the destination: a
// name in lower case and in IDNA ASCII form, an address in its shortest form.
func TestParseDestination(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]sandbox.Destination{
		"API.example.com":         {Host: "api.example.com", Port: 443},
		"db.internal:5432":        {Host: "db.internal", Port: 5432},
		"localhost":               {Host: "localhost", Port: 443},
		"*.example.net":           {Host: "example.net", Wildcard: true, Port: 443},
		"Bücher.example":          {Host: "xn--bcher-kva.example", Port: 443},
		"xn--bcher-kva.example":   {Host: "xn--bcher-kva.example", Port: 443},
		"10.1.2.3:8080":           {Host: "10.1.2.3", Port: 8080},
		"2001:0db8:0:0:0:0:0:1":   {Host: "2001:db8::1", Port: 443},
		"[2001:DB8::1]:8443":      {Host: "2001:db8::1", Port: 8443},
		"[::ffff:10.0.0.1]":       {Host: "10.0.0.1", Port: 443},
		"a-b.c0.example.com:443":  {Host: "a-b.c0.example.com", Port: 443},
		"*.xn--bcher-kva.example": {Host: "xn--bcher-kva.example", Wildcard: true, Port: 443},
	} {
		got, err := sandbox.ParseDestination(text)
		require.NoError(t, err, text)
		assert.Equal(t, want, got, text)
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
	} {
		_, err := sandbox.ParseDestination(text)
		assert.Error(t, err, "%q", text)
	}
}
