// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// newAPIServer serves an API over TLS. It refuses firstToken, as a server
// does a revoked token, and answers secondToken with a body that echoes
// both tokens, so masking is observable. The returned env makes dagu trust
// its certificate.
func newAPIServer(t *testing.T) (*httptest.Server, []string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("trusting the test certificate needs SSL_CERT_FILE, which only Linux honors")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secondToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("tokens " + firstToken + " " + secondToken))
	}))
	t.Cleanup(srv.Close)
	ca := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600))
	return srv, []string{"API_URL=" + srv.URL + "/v1/items", "SSL_CERT_FILE=" + ca}
}

// A step sends its request with the connection's token. A 401 to the
// stored token refreshes it once and resends the request, the step
// records its connection, and no token reaches the step's output, logs,
// or run status.
func TestHTTPRequestWithConnection(t *testing.T) {
	t.Parallel()

	api, apiEnv := newAPIServer(t)
	tokens, refreshes := newTokenEndpoint(t)
	u, err := url.Parse(api.URL)
	require.NoError(t, err)
	home := apiConnection(t, u.Host, tokens.URL, true)

	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(append(home.env, apiEnv...), inOps("start", "http_request.yaml")...)
	result.ExpectExitCode(0)
	// The step's output masker replaces each token; expectNoToken below
	// shows neither remains in any file.
	dagu.ExpectFileContains("items.out", "tokens *")
	require.EqualValues(t, 1, refreshes.Load())

	state, err := home.store.TokenState(context.Background(), home.conn)
	require.NoError(t, err)
	require.Equal(t, secondToken, state.AccessTokens[""].Token)

	expectRecorded(t, `"connection":{"name":"work-api"}`, home.dir, dagu.ProjectPath("."))
	for _, dir := range []string{home.dir, dagu.ProjectPath(".")} {
		expectNoToken(t, dir, firstToken, secondToken)
	}
}

// A step whose connection was never connected fails, recording why, and
// the run's other steps run.
func TestHTTPRequestReconnectRequired(t *testing.T) {
	t.Parallel()

	home := apiConnection(t, "127.0.0.1:9", "https://auth.example.com/token", false)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(home.env, inOps("start", "http_request_pending.yaml")...)
	result.ExpectNonZeroExitCode()
	dagu.ExpectFileContains("executed.txt", "executed")
	expectRecorded(t, `"connection":{"name":"work-api","failure":"reconnect_required"}`, home.dir, dagu.ProjectPath("."))
	expectRecorded(t, "never connected", home.dir, dagu.ProjectPath("."))
}

// While experimental_connections is off, a run with an http.request that
// names a connection stops before its first step.
func TestHTTPRequestWhileOff(t *testing.T) {
	t.Parallel()

	home := apiConnection(t, "127.0.0.1:9", "https://auth.example.com/token", true)
	// The later entry overrides the switch that newHome turns on.
	env := append(home.env, "DAGU_EXPERIMENTAL_CONNECTIONS=false")
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, inOps("start", "http_request_pending.yaml")...)
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`connection "work-api": connections are not enabled`)
	dagu.ExpectNoFile("executed.txt")
}

// A URL from a reference is checked when the step sends it: plain HTTP
// fails the step before any request, and the run's other steps run.
func TestHTTPRequestReferencedURL(t *testing.T) {
	t.Parallel()

	home := apiConnection(t, "127.0.0.1:9", "https://auth.example.com/token", true)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(home.env, inOps("start", "http_request_reference.yaml")...)
	result.ExpectNonZeroExitCode()
	dagu.ExpectFileContains("executed.txt", "executed")
	expectRecorded(t, "the token is sent only over HTTPS to the connection's bound hosts, and http://127.0.0.1:9 is not one", home.dir, dagu.ProjectPath("."))
}

// Debug output and a static Authorization header cannot be combined with a
// connection.
func TestHTTPRequestConflicts(t *testing.T) {
	t.Parallel()

	for file, stderr := range map[string]string{
		"http_request_debug.yaml":         "with.debug cannot be combined with with.connection",
		"http_request_authorization.yaml": "with.headers must not set Authorization with with.connection",
	} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(stderr)
		})
	}
}
