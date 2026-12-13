// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpprobe

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A call's transport adds the values to a request to the stored URL, over
// HTTP/1.1, and refuses any other URL without sending it: another path or
// query of the server, or another host.
func TestTransport(t *testing.T) {
	t.Parallel()
	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	client := &http.Client{Transport: f.client.Transport(f.credential())}

	resp, err := client.Post(f.srv.URL+testPath, "application/json", strings.NewReader(`{}`))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	assert.Equal(t, http.StatusTeapot, resp.StatusCode)

	for _, other := range []string{f.srv.URL + "/mcp", f.srv.URL + "/mcp/path-secret?sig=other", "https://example.com" + testPath} {
		resp, err := client.Post(other, "application/json", strings.NewReader(`{}`))
		if err == nil {
			_ = resp.Body.Close()
		}
		require.ErrorIs(t, err, errOtherURL, other)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	require.Len(t, f.seen, 1)
	got := f.seen[0]
	assert.Equal(t, testPath, got.uri)
	assert.Equal(t, "HTTP/1.1", got.proto)
	assert.Equal(t, "Bearer "+testToken, got.header.Get("Authorization"))
	assert.Equal(t, testKey, got.header.Get("X-Api-Key"))
	assert.Len(t, f.conns, 1, "a refused URL is never dialed")
}
