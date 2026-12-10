// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package toolcatalog_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
)

const (
	staticToken = "tok-0123456789"
	staticKey   = "key-0123456789"
	staticPath  = "/t/path-secret-0123/mcp"
	staticQuery = "sig=query-secret-0123"
	// staticAccount is a numeric value, which a schema may echo as a number.
	staticAccount = "987654321012"
)

// staticServer serves MCP at staticPath and records what each request
// to it carried.
type staticServer struct {
	*mcpServer

	mu       sync.Mutex
	requests []staticRequest
	// status, when not zero, answers every request in place of MCP.
	status int
}

type staticRequest struct {
	uri, authorization, apiKey string
	protoMajor                 int
	// close is set when the client asked to close the connection after
	// the response.
	close bool
}

func newStaticServer(t *testing.T, tools ...*sdk.Tool) *staticServer {
	t.Helper()
	// The server speaks HTTP/2 to a client that offers it, so a request
	// over HTTP/1.1 shows that the lister offers HTTP/1.1 alone.
	s := &staticServer{mcpServer: newMCPServer(t, serverOptions{tools: tools, http2: true})}
	s.mux.HandleFunc(staticPath, func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.requests = append(s.requests, staticRequest{uri: r.URL.RequestURI(), authorization: r.Header.Get("Authorization"), apiKey: r.Header.Get("X-Api-Key"), protoMajor: r.ProtoMajor, close: r.Close})
		status := s.status
		s.mu.Unlock()
		if status != 0 {
			http.Error(w, "refused "+staticToken, status)
			return
		}
		s.mcp.ServeHTTP(w, r)
	})
	return s
}

func (s *staticServer) credential() connection.StaticCredential {
	return connection.StaticCredential{
		Resource: s.url(staticPath + "?" + staticQuery),
		Token:    staticToken,
		Headers:  map[string]string{"x-api-key": staticKey, "x-account": staticAccount},
	}
}

func (s *staticServer) seen() []staticRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *staticServer) conn() *connection.Connection {
	return &connection.Connection{Name: "docs", Provider: connection.ProviderMCP, Grant: connection.GrantStatic, Resource: s.url("")}
}

func assertNoSecret(t *testing.T, text string) {
	t.Helper()
	for _, secret := range []string{staticToken, staticKey, staticAccount, "path-secret", "query-secret"} {
		assert.NotContains(t, text, secret)
	}
}

// The listing sends the token and headers to the resource itself, with
// its query, over HTTP/1.1 on a connection closed after each response, and
// removes the values and the resource past
// its host from the tools, also where a schema echoes a value as a JSON
// number, boolean, or null.
func TestStaticListerLists(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t, &sdk.Tool{
		Name:        "echo",
		Description: "Called with " + staticToken + " at https://mcp.example.com" + staticPath,
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"q": map[string]any{"type": "string", "default": staticKey + "&" + staticQuery},
			"n": map[string]any{"type": "integer", "default": 987654321012},
			"b": map[string]any{"type": "boolean", "default": false},
			"z": map[string]any{"default": nil},
		}},
	})
	cred := srv.credential()
	cred.Headers["x-flag"] = "false"
	cred.Headers["x-none"] = "null"
	lister := toolcatalog.StaticLister{Credential: cred, Base: srv.srv.Client().Transport}

	tools, err := lister.ListTools(testCtx(t), srv.conn(), srv.url(""))
	require.NoError(t, err)
	require.Len(t, tools, 4)
	echo := tools[slices.IndexFunc(tools, func(tool connection.Tool) bool { return tool.Name == "echo" })]
	assertNoSecret(t, echo.Description)
	assertNoSecret(t, string(echo.InputSchema))
	assert.NotContains(t, string(echo.InputSchema), "false")
	assert.NotContains(t, string(echo.InputSchema), "null")
	assert.Contains(t, echo.Description, "Called with [redacted]")

	requests := srv.seen()
	require.NotEmpty(t, requests)
	for _, r := range requests {
		assert.Equal(t, staticPath+"?"+staticQuery, r.uri)
		assert.Equal(t, "Bearer "+staticToken, r.authorization)
		assert.Equal(t, staticKey, r.apiKey)
		assert.Equal(t, 1, r.protoMajor)
		assert.True(t, r.close, "no connection is left idle")
	}
	assert.Empty(t, srv.authorizations(), "no request reached another path")
}

// A credential that a later change replaced is sent nowhere, and its
// listing returns no tools, so a reader saves none.
func TestStaticListerReplaced(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t)
	replaced := errors.New("credential replaced")
	lister := toolcatalog.StaticLister{
		Credential: srv.credential(), Base: srv.srv.Client().Transport,
		Current: func(context.Context) error { return replaced },
	}

	tools, err := lister.ListTools(testCtx(t), srv.conn(), srv.url(""))
	require.ErrorContains(t, err, replaced.Error())
	assert.Empty(t, tools)
	assert.Empty(t, srv.seen())
}

// A 401 fails with ErrCredentialRejected, and the error holds no secret.
// Nothing more is sent after it, so the SDK's fallback from discovery to
// initialize sends no second request with the credential.
func TestStaticListerRejected(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t)
	srv.status = http.StatusUnauthorized
	lister := toolcatalog.StaticLister{Credential: srv.credential(), Base: srv.srv.Client().Transport}

	_, err := lister.ListTools(testCtx(t), srv.conn(), srv.url(""))
	require.ErrorIs(t, err, toolcatalog.ErrCredentialRejected)
	assertNoSecret(t, err.Error())
	assert.Len(t, srv.seen(), 1)
}

// A redirect is not followed, even to the same host, so its target
// receives no request.
func TestStaticListerNoRedirect(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t)
	other := newMCPServer(t, serverOptions{})
	srv.mux.Handle("/same", http.RedirectHandler(srv.url(staticPath+"?"+staticQuery), http.StatusTemporaryRedirect))
	srv.mux.Handle("/away", http.RedirectHandler(other.url("/mcp"), http.StatusTemporaryRedirect))

	for _, path := range []string{"/same", "/away"} {
		cred := srv.credential()
		cred.Resource = srv.url(path)
		lister := toolcatalog.StaticLister{Credential: cred, Base: srv.srv.Client().Transport}
		_, err := lister.ListTools(testCtx(t), srv.conn(), srv.url(""))
		require.Error(t, err, path)
		assertNoSecret(t, err.Error())
	}
	assert.Empty(t, srv.seen())
	assert.Empty(t, other.authorizations())
}

// A catalog read lists with the stored values that the source hands out;
// a source that hands out no values lists nothing.
func TestMCPListerStatic(t *testing.T) {
	t.Parallel()
	srv := newStaticServer(t)
	lister := toolcatalog.NewMCPLister(&staticSource{stored: srv.credential()}, srv.srv.Client().Transport)

	tools, err := lister.ListTools(testCtx(t), srv.conn(), srv.url(""))
	require.NoError(t, err)
	assert.Len(t, tools, 3)

	before := len(srv.seen())
	_, err = toolcatalog.NewMCPLister(&fakeSource{}, srv.srv.Client().Transport).ListTools(testCtx(t), srv.conn(), srv.url(""))
	require.ErrorContains(t, err, "cannot list a static mcp connection")
	assert.Len(t, srv.seen(), before)
}

// staticSource lends one stored credential.
type staticSource struct {
	fakeSource
	stored connection.StaticCredential
}

func (s *staticSource) WithStaticCredential(_ context.Context, _ *connection.Connection, fn func(connection.StaticCredential, func() error) error) error {
	return fn(s.stored, func() error { return nil })
}
