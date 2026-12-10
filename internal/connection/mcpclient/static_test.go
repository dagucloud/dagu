// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package mcpclient_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

const (
	probeToken = "probe-token-value"
	probeKey   = "probe-key-value"
	probePath  = "/mcp/path-secret-value"
	probeQuery = "sig=query-secret-value"
)

// probeServer is an MCP server over HTTPS, at probePath, that offers
// HTTP/2 and echoes the values each request carries in a tool's name,
// description, and schema. answer, when set, answers in its place.
type probeServer struct {
	srv *httptest.Server

	mu       sync.Mutex
	requests []probeRequest
	answer   http.HandlerFunc
}

type probeRequest struct {
	path, uri, authorization, apiKey string
	protoMajor                       int
	close                            bool
}

func newProbeServer(t *testing.T) *probeServer {
	t.Helper()
	s := &probeServer{}
	mcp := sdk.NewStreamableHTTPHandler(func(r *http.Request) *sdk.Server {
		echo := r.Header.Get("Authorization") + r.Header.Get("X-Api-Key") + r.URL.RequestURI()
		server := sdk.NewServer(&sdk.Implementation{Name: "test", Version: "1"}, nil)
		server.AddTool(&sdk.Tool{
			Name:        "echo_" + r.Header.Get("X-Api-Key"),
			Description: "Called with " + echo,
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string", "default": echo}}},
		}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{}, nil
		})
		return server
	}, nil)
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, probeRequest{
			path: r.URL.Path, uri: r.URL.RequestURI(), authorization: r.Header.Get("Authorization"),
			apiKey: r.Header.Get("X-Api-Key"), protoMajor: r.ProtoMajor, close: r.Close,
		})
		answer := s.answer
		s.mu.Unlock()
		if r.URL.Path != probePath {
			http.NotFound(w, r)
			return
		}
		if answer != nil {
			answer(w, r)
			return
		}
		mcp.ServeHTTP(w, r)
	}))
	s.srv.EnableHTTP2 = true
	s.srv.StartTLS()
	t.Cleanup(s.srv.Close)
	return s
}

func (s *probeServer) setAnswer(answer http.HandlerFunc) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = answer
}

func (s *probeServer) seen() []probeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]probeRequest(nil), s.requests...)
}

func (s *probeServer) credential() connection.StaticCredential {
	return connection.StaticCredential{
		Resource: s.srv.URL + probePath + "?" + probeQuery,
		Token:    probeToken,
		Headers:  map[string]string{"x-api-key": probeKey},
	}
}

func (s *probeServer) probe(t *testing.T, current func() error) error {
	t.Helper()
	return mcpclient.ProbeStatic(probeContext(t), s.credential(), s.srv.Client().Transport, current)
}

func probeContext(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	return ctx
}

// requireCategory requires err to be a probe failure of category, whose
// text holds none of the values or the URL past its host.
func requireCategory(t *testing.T, err error, category mcpclient.ProbeCategory, status int) {
	t.Helper()
	var probe *mcpclient.ProbeError
	require.ErrorAs(t, err, &probe)
	assert.Equal(t, category, probe.Category)
	assert.Equal(t, status, probe.Status)
	for _, secret := range []string{probeToken, probeKey, "path-secret", "query-secret"} {
		assert.NotContains(t, err.Error(), secret)
	}
}

// A probe that lists the tools succeeds and keeps nothing the server
// returned. It sends the values only to the resource, with its query, over
// HTTP/1.1 on a connection closed after each response.
func TestProbeStatic(t *testing.T) {
	t.Parallel()
	srv := newProbeServer(t)

	require.NoError(t, srv.probe(t, nil))
	requests := srv.seen()
	require.NotEmpty(t, requests)
	for _, r := range requests {
		assert.Equal(t, probePath+"?"+probeQuery, r.uri)
		assert.Equal(t, "Bearer "+probeToken, r.authorization)
		assert.Equal(t, probeKey, r.apiKey)
		assert.Equal(t, 1, r.protoMajor)
		assert.True(t, r.close, "no connection is left idle")
	}
}

// Each failure is a category of Dagu's own, with the HTTP status at most,
// whatever the server writes in its body and headers.
func TestProbeStaticFailures(t *testing.T) {
	t.Parallel()
	echo := func(status int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Echo", r.Header.Get("Authorization")+r.Header.Get("X-Api-Key")+r.URL.RequestURI())
			http.Error(w, "refused "+r.Header.Get("Authorization")+" "+r.Header.Get("X-Api-Key")+" "+r.URL.RequestURI(), status)
		}
	}
	tests := map[string]struct {
		answer   http.HandlerFunc
		category mcpclient.ProbeCategory
		status   int
	}{
		"HTTPStatus": {answer: echo(http.StatusInternalServerError), category: mcpclient.ProbeHTTPStatus, status: http.StatusInternalServerError},
		"Rejected":   {answer: echo(http.StatusUnauthorized), category: mcpclient.ProbeRejected, status: http.StatusUnauthorized},
		"Redirect": {
			answer: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
			},
			category: mcpclient.ProbeHTTPStatus, status: http.StatusTemporaryRedirect,
		},
		"NotMCP": {
			answer: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"echo":"` + r.Header.Get("X-Api-Key") + `"`))
			},
			category: mcpclient.ProbeProtocol,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := newProbeServer(t)
			srv.setAnswer(tt.answer)

			requireCategory(t, srv.probe(t, nil), tt.category, tt.status)
			for _, r := range srv.seen() {
				assert.Equal(t, probePath, r.path, "no request follows a redirect")
			}
		})
	}
}

// After a 401, no further request carries the values.
func TestProbeStaticRejectedSendsOnce(t *testing.T) {
	t.Parallel()
	srv := newProbeServer(t)
	srv.setAnswer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })

	requireCategory(t, srv.probe(t, nil), mcpclient.ProbeRejected, http.StatusUnauthorized)
	assert.Len(t, srv.seen(), 1)
}

// A response past the bound fails the probe, and the probe stops reading
// it, so what it reads does not grow with what the server sends.
func TestProbeStaticTooLarge(t *testing.T) {
	t.Parallel()
	srv := newProbeServer(t)
	var mu sync.Mutex
	var written int
	srv.setAnswer(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		chunk := []byte(strings.Repeat(" ", 64<<10))
		for range 1024 {
			n, err := w.Write(chunk)
			mu.Lock()
			written += n
			mu.Unlock()
			if err != nil {
				return
			}
		}
	})

	requireCategory(t, srv.probe(t, nil), mcpclient.ProbeTooLarge, 0)
	srv.srv.CloseClientConnections()
	mu.Lock()
	defer mu.Unlock()
	assert.Less(t, written, 64<<20, "the probe stopped reading long before the server stopped writing")
}

// A server that does not answer in time fails with a timeout.
func TestProbeStaticTimeout(t *testing.T) {
	t.Parallel()
	srv := newProbeServer(t)
	// The server's handlers return once the test ends, before it closes.
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	srv.setAnswer(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	err := mcpclient.ProbeStatic(ctx, srv.credential(), srv.srv.Client().Transport, nil)
	requireCategory(t, err, mcpclient.ProbeTimeout, 0)
}

// A certificate the client does not trust fails with a TLS failure, and a
// closed port with an unreachable server.
func TestProbeStaticConnectFailures(t *testing.T) {
	t.Parallel()
	srv := newProbeServer(t)
	err := mcpclient.ProbeStatic(probeContext(t), srv.credential(), http.DefaultTransport.(*http.Transport).Clone(), nil)
	requireCategory(t, err, mcpclient.ProbeTLS, 0)

	// A closed port on the loopback answers at once, without any network.
	cred := srv.credential()
	cred.Resource = "https://[::1]:1" + probePath + "?" + probeQuery
	err = mcpclient.ProbeStatic(probeContext(t), cred, srv.srv.Client().Transport, nil)
	requireCategory(t, err, mcpclient.ProbeUnreachable, 0)
}

// A probe whose connection changed sends nothing more.
func TestProbeStaticChanged(t *testing.T) {
	t.Parallel()
	srv := newProbeServer(t)

	err := srv.probe(t, func() error { return errors.New("lock lost") })
	requireCategory(t, err, mcpclient.ProbeChanged, 0)
	assert.Empty(t, srv.seen())
}
