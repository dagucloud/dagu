// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package http

import (
	"context"
	"crypto/tls"
	"maps"
	nethttp "net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// source returns a token source whose connection is bound to the server
// and to also.
func (s *apiServer) source(also ...*apiServer) *tokenSource {
	var hosts []string
	for _, srv := range append([]*apiServer{s}, also...) {
		u, _ := url.Parse(srv.srv.URL)
		hosts = append(hosts, u.Host)
	}
	return &tokenSource{conn: &connection.Connection{Name: "work", Provider: connection.ProviderOAuth2, BoundHosts: hosts}}
}

func (s *apiServer) authorizations() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.auth)
}

// get is the with block of a GET of target through the connection.
func get(target string) map[string]any {
	return map[string]any{"connection": "work", "method": "GET", "url": target}
}

// runConnected runs a step with the with block cfg through source's
// connection, trusting srv's certificate, with the step's masker recording
// what it is given.
func runConnected(t *testing.T, srv *apiServer, source *tokenSource, cfg map[string]any) (string, []string, error) {
	t.Helper()
	ctx := daguruntime.NewContext(t.Context(), &ir.DAG{Name: "http-test"}, "run-1", "", daguruntime.WithConnections(source))
	exec, err := newHTTP(ctx, ir.Step{ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: cfg}})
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

			out, masked, err := runConnected(t, srv, source, get(srv.srv.URL+"/v1/items"))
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

// The request sent again after a 401 carries the form fields the first one
// did.
func TestConnectionResendForm(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var got []string
	srv := newAPIServer(t, func(w nethttp.ResponseWriter, r *nethttp.Request) {
		mu.Lock()
		got = append(got, r.FormValue("description"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "Bearer at-1" {
			w.WriteHeader(nethttp.StatusUnauthorized)
		}
	})
	cfg := map[string]any{"connection": "work", "method": "POST", "url": srv.srv.URL + "/v1/uploads", "form": map[string]any{"description": "nightly"}}

	_, _, err := runConnected(t, srv, srv.source(), cfg)
	require.NoError(t, err)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"nightly", "nightly"}, got)
}

// A 401 after a redirect is not resent: the server may have taken the
// first request already, as a POST that a 303 turns into a GET, or one
// that 307s lead back to the first URL with its method.
func TestConnectionRefusedAfterRedirect(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// handle answers the nth POST, counting from 1.
		handle    func(w nethttp.ResponseWriter, r *nethttp.Request, n int32)
		wantPosts int32
	}{
		{
			name: "SeeOther",
			handle: func(w nethttp.ResponseWriter, r *nethttp.Request, _ int32) {
				nethttp.Redirect(w, r, "/v1/messages/1", nethttp.StatusSeeOther)
			},
			wantPosts: 1,
		},
		{
			name: "BackToFirstURL",
			handle: func(w nethttp.ResponseWriter, r *nethttp.Request, n int32) {
				switch {
				case n == 1:
					nethttp.Redirect(w, r, "/v1/route", nethttp.StatusTemporaryRedirect)
				case r.URL.Path == "/v1/route":
					nethttp.Redirect(w, r, "/v1/messages", nethttp.StatusTemporaryRedirect)
				default:
					w.WriteHeader(nethttp.StatusUnauthorized)
				}
			},
			wantPosts: 3,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			srv := newAPIServer(t, func(w nethttp.ResponseWriter, r *nethttp.Request) {
				if r.Method != nethttp.MethodPost {
					w.WriteHeader(nethttp.StatusUnauthorized)
					return
				}
				tt.handle(w, r, posts.Add(1))
			})
			source := srv.source()
			cfg := map[string]any{"connection": "work", "method": "POST", "url": srv.srv.URL + "/v1/messages", "body": "hi"}

			_, _, err := runConnected(t, srv, source, cfg)
			require.ErrorIs(t, err, errHTTPStatusCode)
			assert.Equal(t, tt.wantPosts, posts.Load())
			assert.Empty(t, source.reports())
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
			_, _, err := runConnected(t, srv, srv.source(), get(target))
			require.ErrorContains(t, err, "the token is sent only over HTTPS to the connection's bound hosts")
		})
	}
	assert.Empty(t, srv.authorizations())
}

// A Microsoft connection, whose token depends on the resource, fails with
// a message saying so.
func TestConnectionMicrosoft(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w nethttp.ResponseWriter, _ *nethttp.Request) { _, _ = w.Write([]byte("ok")) })
	source := srv.source()
	source.conn.Provider = connection.ProviderMicrosoft

	_, _, err := runConnected(t, srv, source, get(srv.srv.URL+"/v1/items"))
	require.ErrorContains(t, err, "cannot use a Microsoft connection yet")
	assert.Empty(t, srv.authorizations())
}

// An mcp connection's token is for its MCP server, so the step fails
// before a request, naming the field and the consumer that takes it.
func TestConnectionMCP(t *testing.T) {
	t.Parallel()
	srv := newAPIServer(t, func(w nethttp.ResponseWriter, _ *nethttp.Request) { _, _ = w.Write([]byte("ok")) })
	source := srv.source()
	source.conn.Provider = connection.ProviderMCP

	_, _, err := runConnected(t, srv, source, get(srv.srv.URL+"/v1/items"))
	require.ErrorContains(t, err, `connection "work": http.request's with.connection cannot use an mcp connection; its token is only for its MCP server, which mcp.call calls`)
	assert.Empty(t, srv.authorizations())
}

// A redirect is followed only to HTTPS on the same host and port, also
// when the connection binds the target. A refused target's path and query,
// which may sign a link, stay out of the error.
func TestConnectionRedirect(t *testing.T) {
	t.Parallel()
	other := newAPIServer(t, func(w nethttp.ResponseWriter, _ *nethttp.Request) { _, _ = w.Write([]byte("other")) })
	srv := newAPIServer(t, func(w nethttp.ResponseWriter, r *nethttp.Request) {
		switch r.URL.Path {
		case "/same":
			nethttp.Redirect(w, r, "/done", nethttp.StatusFound)
		case "/other":
			nethttp.Redirect(w, r, other.srv.URL+"/obj?X-Signature=signed", nethttp.StatusFound)
		case "/plain":
			nethttp.Redirect(w, r, "http://"+r.Host+"/done", nethttp.StatusFound)
		case "/unparsable":
			w.Header().Set("Location", other.srv.URL+"/obj?X-Signature=signed#%zz")
			w.WriteHeader(nethttp.StatusFound)
		default:
			_, _ = w.Write([]byte("done"))
		}
	})
	source := srv.source(other)

	out, _, err := runConnected(t, srv, source, get(srv.srv.URL+"/same"))
	require.NoError(t, err)
	assert.Contains(t, out, "done")

	for path, wantErr := range map[string]string{
		"/other":      "follows a redirect only to HTTPS on the same host and port",
		"/plain":      "follows a redirect only to HTTPS on the same host and port",
		"/unparsable": "failed to parse the redirect's Location header",
	} {
		_, _, err = runConnected(t, srv, source, get(srv.srv.URL+path))
		require.ErrorContains(t, err, wantErr)
		assert.NotContains(t, err.Error(), "X-Signature")
	}
	assert.Empty(t, other.authorizations())
}

// A field that would expose the connection's token, replace it, or send it
// elsewhere fails when the DAG loads.
func TestConnectionConflicts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		with    map[string]any
		command string
		wantErr string
	}{
		{name: "Debug", with: map[string]any{"debug": true}, wantErr: "with.debug cannot be combined with with.connection"},
		{name: "SkipTLSVerify", with: map[string]any{"skip_tls_verify": true}, wantErr: "with.skip_tls_verify cannot be combined"},
		{name: "Authorization", with: map[string]any{"headers": map[string]any{"authorization": "Bearer x"}}, wantErr: "must not set Authorization"},
		{name: "Host", with: map[string]any{"headers": map[string]any{"Host": "other.example.com"}}, wantErr: "must not set Host"},
		// Admission checks with.url only, so a URL may not come from command.
		{name: "Command", command: "GET", wantErr: "takes its URL from with.url, not from command or args"},
		// A reference in another field resolves at run time.
		{name: "ReferenceElsewhere", with: map[string]any{"debug": true, "timeout": "${T}"}, wantErr: "with.debug cannot be combined"},
		{name: "Allowed", with: map[string]any{"headers": map[string]any{"Accept": "application/json"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := get("https://api.example.com")
			maps.Copy(cfg, tt.with)
			step := ir.Step{Command: tt.command, ExecutorConfig: ir.ExecutorConfig{Type: executorType, Config: cfg}}
			err := validateStep(step)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}
}
