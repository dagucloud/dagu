// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package http

import (
	"context"
	"crypto/tls"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	daguruntime "github.com/dagucloud/dagu/v2/internal/runtime"
)

// tokenSource hands out at-1, and at-2 once a token is reported, recording
// each report.
type tokenSource struct {
	conn *connection.Connection

	mu       sync.Mutex
	rejected []string
}

func (s *tokenSource) Connection(context.Context, string) (*connection.Connection, error) {
	return s.conn, nil
}

func (s *tokenSource) Account(context.Context, *connection.Connection) (string, error) {
	return "", nil
}

func (s *tokenSource) Token(context.Context, *connection.Connection, string, time.Duration) (string, time.Duration, error) {
	return "at-1", time.Hour, nil
}

func (s *tokenSource) Rejected(_ context.Context, _ *connection.Connection, _, token string, _ time.Duration) (string, time.Duration, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejected = append(s.rejected, token)
	return "at-2", time.Hour, nil
}

func (s *tokenSource) reports() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.rejected)
}

// apiServer is an HTTPS API that records the Authorization header of each
// request it receives.
type apiServer struct {
	srv *httptest.Server

	mu   sync.Mutex
	auth []string
}

func newAPIServer(t *testing.T, handler nethttp.HandlerFunc) *apiServer {
	t.Helper()
	s := &apiServer{}
	s.srv = httptest.NewTLSServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		s.mu.Lock()
		s.auth = append(s.auth, r.Header.Get("Authorization"))
		s.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// source returns a token source whose connection is bound to the server.
func (s *apiServer) source() *tokenSource {
	u, _ := url.Parse(s.srv.URL)
	return &tokenSource{conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2, BoundHosts: []string{u.Host}}}
}

func (s *apiServer) authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.auth)
}

// runConnected sends a GET of target through source's connection, trusting
// srv's certificate, with the step's masker recording what it is given.
func runConnected(t *testing.T, srv *apiServer, source *tokenSource, target string) (string, []string, error) {
	t.Helper()
	ctx := daguruntime.NewContext(t.Context(), &ir.DAG{Name: "http-test"}, "run-1", "", daguruntime.WithConnections(source))
	exec, err := newHTTP(ctx, ir.Step{ExecutorConfig: ir.ExecutorConfig{
		Type:   executorType,
		Config: map[string]any{"connection": "work", "method": "GET", "url": target},
	}})
	require.NoError(t, err)
	e := exec.(*http)
	roots := srv.srv.Client().Transport.(*nethttp.Transport).TLSClientConfig.RootCAs
	e.client.SetTLSClientConfig(&tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12})
	var masked []string
	e.SetSecretMasker(func(values ...string) { masked = append(masked, values...) })
	var out strings.Builder
	e.SetStdout(&out)
	err = e.Run(ctx)
	return out.String(), masked, err
}

// A 401 reports the refused token once and sends the request again with
// the token the source returns; a second 401 is the step's response.
func TestConnectionRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		refuse   []string
		wantAuth []string
		wantErr  bool
	}{
		{name: "Accepted", wantAuth: []string{"Bearer at-1"}},
		{name: "Refreshed", refuse: []string{"Bearer at-1"}, wantAuth: []string{"Bearer at-1", "Bearer at-2"}},
		{name: "RefusedAgain", refuse: []string{"Bearer at-1", "Bearer at-2"}, wantAuth: []string{"Bearer at-1", "Bearer at-2"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := newAPIServer(t, func(w nethttp.ResponseWriter, r *nethttp.Request) {
				if slices.Contains(tt.refuse, r.Header.Get("Authorization")) {
					w.WriteHeader(nethttp.StatusUnauthorized)
					return
				}
				_, _ = w.Write([]byte("ok"))
			})
			source := srv.source()

			out, masked, err := runConnected(t, srv, source, srv.srv.URL+"/v1/items")
			assert.Equal(t, tt.wantAuth, srv.authorizations())
			assert.Equal(t, tt.wantAuth[len(tt.wantAuth)-1], "Bearer "+masked[len(masked)-1])
			if tt.wantErr {
				require.ErrorIs(t, err, errHTTPStatusCode)
				assert.Equal(t, []string{"at-1"}, source.reports())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out, "ok")
		})
	}
}

// The token goes only over HTTPS to a bound host. Any other target fails
// before a request is sent.
func TestConnectionUnboundTarget(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w nethttp.ResponseWriter, _ *nethttp.Request) { _, _ = w.Write([]byte("ok")) })
	u, _ := url.Parse(srv.srv.URL)
	for name, target := range map[string]string{
		"PlainHTTP": "http://" + u.Host + "/v1/items",
		"OtherHost": "https://localhost:" + u.Port() + "/v1/items",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runConnected(t, srv, srv.source(), target)
			require.ErrorContains(t, err, "the token is sent only over HTTPS to the connection's bound hosts")
		})
	}
	assert.Empty(t, srv.authorizations())
}

// A redirect is followed only to HTTPS on the same host and port.
func TestConnectionRedirect(t *testing.T) {
	t.Parallel()
	other := newAPIServer(t, func(w nethttp.ResponseWriter, _ *nethttp.Request) { _, _ = w.Write([]byte("other")) })
	srv := newAPIServer(t, func(w nethttp.ResponseWriter, r *nethttp.Request) {
		switch r.URL.Path {
		case "/same":
			nethttp.Redirect(w, r, "/done", nethttp.StatusFound)
		case "/other":
			nethttp.Redirect(w, r, other.srv.URL+"/done", nethttp.StatusFound)
		default:
			_, _ = w.Write([]byte("done"))
		}
	})

	out, _, err := runConnected(t, srv, srv.source(), srv.srv.URL+"/same")
	require.NoError(t, err)
	assert.Contains(t, out, "done")

	_, _, err = runConnected(t, srv, srv.source(), srv.srv.URL+"/other")
	require.ErrorContains(t, err, "follows a redirect only to HTTPS on the same host and port")
	assert.Empty(t, other.authorizations())
}

// A field that would expose or replace the connection's token fails when
// the DAG loads.
func TestConnectionConflicts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		with    map[string]any
		wantErr string
	}{
		{name: "Debug", with: map[string]any{"debug": true}, wantErr: "with.debug cannot be combined with with.connection"},
		{name: "SkipTLSVerify", with: map[string]any{"skip_tls_verify": true}, wantErr: "with.skip_tls_verify cannot be combined"},
		{name: "Authorization", with: map[string]any{"headers": map[string]any{"authorization": "Bearer x"}}, wantErr: "must not set Authorization"},
		// A reference in another field resolves at run time.
		{name: "ReferenceElsewhere", with: map[string]any{"debug": true, "timeout": "${T}"}, wantErr: "with.debug cannot be combined"},
		{name: "Allowed", with: map[string]any{"headers": map[string]any{"Accept": "application/json"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := map[string]any{"connection": "work", "method": "GET", "url": "https://api.example.com"}
			for k, v := range tt.with {
				cfg[k] = v
			}
			err := validateStep(ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: cfg}})
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
