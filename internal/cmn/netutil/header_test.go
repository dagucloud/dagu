// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package netutil_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/netutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetRequestHeaders(t *testing.T) {
	t.Parallel()
	var host, value string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		host, value = r.Host, r.Header.Get("X-Test")
	}))
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	require.NoError(t, err)

	netutil.SetRequestHeaders(req, map[string]string{"host": "hooks.example.com", "X-Test": "yes"})
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()

	assert.Equal(t, "hooks.example.com", host)
	assert.Equal(t, "yes", value)
}

func TestHostHeader(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "hooks.example.com", netutil.HostHeader(map[string]string{"HOST": "hooks.example.com", "X-Test": "yes"}))
	assert.Empty(t, netutil.HostHeader(map[string]string{"X-Test": "yes"}))
}
