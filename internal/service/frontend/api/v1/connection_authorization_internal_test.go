// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// A request to localhost or a loopback address gives its origin, with the
// base path, as the usable public URL when the server has none, also from
// the bridge gateway of a published container port. A proxy that rewrites
// Host to a loopback address marks the request with a forwarding header,
// or its browser names a page of another origin, so neither counts. A
// configured URL wins.
func TestLocalhostPublicURL(t *testing.T) {
	t.Parallel()
	publicURL := func(a *API, host, peer string, headers map[string]string) string {
		var got string
		handler := localhostOrigin("/dagu/")(func(ctx context.Context, _ http.ResponseWriter, _ *http.Request, _ any) (any, error) {
			got = a.usablePublicURL(ctx)
			return nil, nil
		}, "ListConnectionProviders")
		r := httptest.NewRequest(http.MethodGet, "http://"+host+"/dagu/api/v1/connection-providers", nil)
		r.RemoteAddr = peer
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		_, _ = handler(r.Context(), httptest.NewRecorder(), r, nil)
		return got
	}
	const local = "127.0.0.1:50000"
	a := &API{}
	assert.Equal(t, "http://localhost:8080/dagu", publicURL(a, "localhost:8080", local, nil))
	assert.Equal(t, "http://localhost:8080/dagu", publicURL(a, "localhost:8080", "[::1]:50000", map[string]string{"Referer": "http://localhost:8080/dagu/connections"}))
	assert.Equal(t, "http://127.0.0.1:8080/dagu", publicURL(a, "127.0.0.1:8080", local, nil))
	assert.Empty(t, publicURL(a, "dagu.internal:8080", local, nil))
	assert.Equal(t, "http://localhost:8080/dagu", publicURL(a, "localhost:8080", "172.17.0.1:50000", nil), "a published container port")
	assert.Empty(t, publicURL(a, "127.0.0.1:8080", local, map[string]string{"X-Forwarded-For": "192.0.2.10"}), "a proxy that says so")
	assert.Empty(t, publicURL(a, "127.0.0.1:8080", local, map[string]string{"X-Forwarded-Server": "proxy.example.com"}), "any X-Forwarded- header")
	assert.Empty(t, publicURL(a, "127.0.0.1:8080", local, map[string]string{"X-Real-IP": "192.0.2.10"}), "a proxy that names the client")
	assert.Empty(t, publicURL(a, "127.0.0.1:8080", local, map[string]string{"True-Client-IP": "192.0.2.10"}), "a CDN that names the client")
	assert.Empty(t, publicURL(a, "127.0.0.1:8080", local, map[string]string{"Referer": "https://dagu.example.com/connections"}), "a proxy that rewrote Host")
	assert.Empty(t, publicURL(a, "127.0.0.1:8080", local, map[string]string{"Origin": "https://dagu.example.com"}), "a proxy that rewrote Host")

	a.publicURL = func() string { return "https://dagu.example.com" }
	assert.Equal(t, "https://dagu.example.com", publicURL(a, "localhost:8080", local, nil))
}

// Only a request from this host records a web app's localhost callback.
// A browser at a published container port comes from a bridge gateway and
// does not share the server's loopback addresses.
func TestLocalCallbackFromThisHost(t *testing.T) {
	t.Parallel()
	callback := func(peer string) string {
		var got string
		handler := localhostOrigin("")(func(ctx context.Context, _ http.ResponseWriter, _ *http.Request, _ any) (any, error) {
			got = (&API{}).localCallback(ctx, connection.ClientTypeWeb)
			return nil, nil
		}, "CreateOAuthApp")
		r := httptest.NewRequest(http.MethodPost, "http://localhost:8080/api/v1/oauth-apps", nil)
		r.RemoteAddr = peer
		_, _ = handler(r.Context(), httptest.NewRecorder(), r, nil)
		return got
	}
	assert.Equal(t, "http://localhost:8080/oauth/callback", callback("127.0.0.1:50000"))
	assert.Equal(t, "http://localhost:8080/oauth/callback", callback("[::1]:50000"))
	assert.Empty(t, callback("172.17.0.1:50000"), "a published container port")
}
