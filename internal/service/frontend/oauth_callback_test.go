// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/connect"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// A refused callback shows a fixed message, never the code or the state
// it was given, and the page may run only its own script. It wakes no
// attention reader, so a forged callback costs no read of the connections.
func TestOAuthCallbackRefusesUnknownState(t *testing.T) {
	t.Parallel()
	engine, _ := newCallbackEngine(t)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/oauth/callback?code=secret-code&state=forged-state", nil)
	completed := 0
	oauthCallbackHandler(engine, func() { completed++ }).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Zero(t, completed)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Contains(t, rec.Header().Get("Content-Security-Policy"), "default-src 'none'")
	assert.Contains(t, rec.Body.String(), callbackRefusedMessage)
	assert.Contains(t, rec.Body.String(), closePopupScript)
	assert.NotContains(t, rec.Body.String(), "secret-code")
	assert.NotContains(t, rec.Body.String(), "forged-state")
}

// A callback that completes its session runs completed once, which
// refreshes the connection attention for a first sign-in.
func TestOAuthCallbackRunsCompleted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine, connections := newCallbackEngine(t)
	conn := newCallbackConnection(t, connections, "")
	auth, err := engine.Start(ctx, conn, connect.StartOptions{
		User:     "alice",
		Redirect: connect.RedirectOptions{PublicURL: "https://dagu.example.com"},
	})
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/oauth/callback?"+callbackQuery(t, auth), nil)
	completed := 0
	oauthCallbackHandler(engine, func() { completed++ }).ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, 1, completed)
}

// A session whose recorded callback the main listener does not take is
// served on a listener at that loopback address while it waits: only GET
// of the callback's host and path, by the callback's rules, so a forged
// state is refused and keeps the listener open. The callback that
// completes the session closes it.
func TestCallbackListenerServesRecordedCallback(t *testing.T) {
	t.Parallel()
	engine, connections := newCallbackEngine(t)
	var completed atomic.Int32
	listeners := newCallbackListeners(oauthCallbackHandler(engine, func() { completed.Add(1) }))
	t.Cleanup(listeners.close)
	engine.ServeCallbacks(listeners)
	port := freeLoopbackPort(t)
	host := "localhost:" + port
	callback := "http://" + host + connect.CallbackPath
	auth, err := engine.Start(context.Background(), newCallbackConnection(t, connections, callback), localStart)
	require.NoError(t, err)
	require.Equal(t, callback, auth.Redirect.URI)

	get := func(host, target string) int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:"+port+target, nil)
		require.NoError(t, err)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	query := callbackQuery(t, auth)
	assert.Equal(t, http.StatusNotFound, get(host, "/other?"+query))
	assert.Equal(t, http.StatusNotFound, get("dagu.example.com", connect.CallbackPath+"?"+query))
	assert.Equal(t, http.StatusBadRequest, get(host, connect.CallbackPath+"?state=forged&code=code"))
	assert.Equal(t, http.StatusOK, get(host, connect.CallbackPath+"?"+query))
	assert.Equal(t, int32(1), completed.Load())
	assert.Eventually(t, func() bool { return !listening("127.0.0.1:" + port) }, 5*time.Second, 20*time.Millisecond)
}

// While another program holds the recorded callback's address, a start
// is refused with a message that names the callback, and no session
// starts.
func TestCallbackListenerAddressTaken(t *testing.T) {
	t.Parallel()
	engine, connections := newCallbackEngine(t)
	listeners := newCallbackListeners(http.NotFoundHandler())
	t.Cleanup(listeners.close)
	engine.ServeCallbacks(listeners)
	other, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	callback := "http://localhost:" + strconv.Itoa(other.Addr().(*net.TCPAddr).Port) + connect.CallbackPath
	conn := newCallbackConnection(t, connections, callback)

	_, err = engine.Start(context.Background(), conn, localStart)
	assert.ErrorIs(t, err, connect.ErrRedirectUnavailable)
	assert.ErrorContains(t, err, callback)
	state, err := connections.TokenState(context.Background(), conn)
	require.NoError(t, err)
	assert.Nil(t, state.Session)
}

// The main listener takes a recorded callback at an address it holds, at
// that address or on every address of its family, and serves the
// callback's path there whatever its own base path, so no listener opens
// there. One that serves TLS takes none. Here the main listener's port is
// held, so a listener that opened would fail.
func TestCallbackListenerMainServes(t *testing.T) {
	t.Parallel()
	main, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = main.Close() })
	port := main.Addr().(*net.TCPAddr).Port
	listeners := newCallbackListeners(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(listeners.close)
	onMain := listeners.onMain(http.NotFoundHandler())
	get := func(target string) int {
		rec := httptest.NewRecorder()
		onMain.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		return rec.Code
	}
	until := time.Now().Add(time.Minute)
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	callback := origin + "/dagu" + connect.CallbackPath

	listeners.useMain(main.Addr(), false)
	require.NoError(t, listeners.Serve(callback, "s1", until))
	assert.Equal(t, http.StatusAccepted, get(callback))
	assert.Equal(t, http.StatusNotFound, get(origin+"/other"))
	listeners.Release("s1")
	assert.Equal(t, http.StatusNotFound, get(callback))

	listeners.useMain(&net.TCPAddr{IP: net.IPv4zero, Port: port}, false)
	require.NoError(t, listeners.Serve(callback, "s2", until))
	listeners.Release("s2")
	listeners.useMain(main.Addr(), true)
	assert.Error(t, listeners.Serve(callback, "s3", until))
}

// A localhost callback is received at both loopback addresses, since a
// browser may pick either. While another program holds one of them, the
// start fails and the server holds neither.
func TestCallbackListenerLocalhost(t *testing.T) {
	t.Parallel()
	if !ipv6Loopback() {
		t.Skip("this host has no IPv6 loopback address")
	}
	listeners := newCallbackListeners(http.NotFoundHandler())
	t.Cleanup(listeners.close)
	until := time.Now().Add(time.Minute)
	port := freeLoopbackPort(t)
	require.NoError(t, listeners.Serve("http://localhost:"+port+connect.CallbackPath, "s1", until))
	assert.True(t, listening("127.0.0.1:"+port))
	assert.True(t, listening("[::1]:"+port))

	other, err := net.Listen("tcp", "[::1]:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close() })
	held := strconv.Itoa(other.Addr().(*net.TCPAddr).Port)
	assert.Error(t, listeners.Serve("http://localhost:"+held+connect.CallbackPath, "s2", until))
	assert.False(t, listening("127.0.0.1:"+held))
}

// A listener closes when its last session expires without a callback.
func TestCallbackListenerExpires(t *testing.T) {
	t.Parallel()
	listeners := newCallbackListeners(http.NotFoundHandler())
	t.Cleanup(listeners.close)
	addr := "127.0.0.1:" + freeLoopbackPort(t)
	require.NoError(t, listeners.Serve("http://"+addr+connect.CallbackPath, "s1", time.Now().Add(100*time.Millisecond)))
	assert.Eventually(t, func() bool { return !listening(addr) }, 5*time.Second, 20*time.Millisecond)
}

// A start right after the last session at an address ended listens there
// again, so the ended listener frees the address before it is forgotten.
func TestCallbackListenerReopens(t *testing.T) {
	t.Parallel()
	listeners := newCallbackListeners(http.NotFoundHandler())
	t.Cleanup(listeners.close)
	callback := "http://127.0.0.1:" + freeLoopbackPort(t) + connect.CallbackPath
	until := time.Now().Add(time.Minute)
	for _, session := range []string{"s1", "s2", "s3"} {
		require.NoError(t, listeners.Serve(callback, session, until))
		listeners.Release(session)
	}
}

// localStart starts a session from a request that reached a server
// without a public URL at localhost.
var localStart = connect.StartOptions{
	User:     "alice",
	Redirect: connect.RedirectOptions{PublicURL: "http://127.0.0.1:9090", Localhost: true},
}

// newCallbackConnection returns an oauth2 connection on a web app that
// recorded callback, or none when callback is empty.
func newCallbackConnection(t *testing.T, connections connection.Store, callback string) *connection.Connection {
	t.Helper()
	ctx := context.Background()
	app, err := connections.CreateApp(ctx, &connection.App{
		Name:         "Example",
		Provider:     connection.ProviderOAuth2,
		Kind:         connection.AppKindBYO,
		ClientID:     "client",
		ClientSecret: "secret",
		ClientType:   connection.ClientTypeWeb,
		CallbackURI:  callback,
		Endpoints:    &connection.Endpoints{Token: callbackTokenURL},
	})
	require.NoError(t, err)
	conn, err := connections.Create(ctx, &connection.Connection{
		Workspace: project.DefaultName,
		Name:      "work",
		Provider:  connection.ProviderOAuth2,
		App:       app.ID,
		Grant:     connection.GrantAuthorizationCode,
		Scopes:    []string{"scope-a"},
		Services:  []connection.Service{{Name: "svc", Access: connection.AccessRead}},
	})
	require.NoError(t, err)
	return conn
}

// callbackQuery returns the query of the provider's redirect after a
// consent to auth.
func callbackQuery(t *testing.T, auth *connect.Authorization) string {
	t.Helper()
	authURL, err := url.Parse(auth.URL)
	require.NoError(t, err)
	return url.Values{"state": {authURL.Query().Get("state")}, "code": {"code"}}.Encode()
}

// freeLoopbackPort returns a port on 127.0.0.1 that nothing listens on.
func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	require.NoError(t, ln.Close())
	return port
}

// listening reports whether something accepts connections at addr.
func listening(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// newCallbackEngine returns a connect engine on a fresh data directory,
// with callbackProvider for oauth2 connections, and its connection store.
func newCallbackEngine(t *testing.T) (*connect.Engine, connection.Store) {
	t.Helper()
	stores := persisfile.NewServerStores(&config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	connections, err := stores.ConnectionStore()
	require.NoError(t, err)
	enc, err := stores.Encryptor()
	require.NoError(t, err)
	engine, err := connect.New(connect.Config{
		Store:     connections,
		Locks:     stores.ConnectionLocks(),
		Encryptor: enc,
		Providers: map[connection.Provider]connect.Provider{connection.ProviderOAuth2: callbackProvider{}},
	})
	require.NoError(t, err)
	return engine, connections
}

// callbackTokenURL is the token endpoint that an oauth2 app must name; no
// test request reaches it.
const callbackTokenURL = "https://provider.example/token"

// callbackProvider grants every consent without calling a provider.
type callbackProvider struct{}

func (callbackProvider) ParseClientFile([]byte, connect.RedirectOptions) (*connection.App, error) {
	return nil, errors.New("not supported")
}

func (callbackProvider) Endpoint(*connection.App) (oauth2.Endpoint, error) {
	return oauth2.Endpoint{AuthURL: "https://provider.example/authorize", TokenURL: callbackTokenURL}, nil
}

func (callbackProvider) AuthorizationParams(*connection.App, *connection.Connection) []oauth2.AuthCodeOption {
	return nil
}

func (callbackProvider) Exchange(context.Context, *oauth2.Config, *connection.Connection, string, ...oauth2.AuthCodeOption) (*oauth2.Token, error) {
	return &oauth2.Token{AccessToken: "at", RefreshToken: "rt", Expiry: time.Now().Add(time.Hour)}, nil
}

func (callbackProvider) Identity(context.Context, *connection.App, *oauth2.Token) (connect.Identity, error) {
	return connect.Identity{Account: "user@example.com", AccountID: "sub-1"}, nil
}

func (callbackProvider) Probe(_ context.Context, _ *connection.App, conn *connection.Connection, _ *oauth2.Token) []connection.Probe {
	probes := make([]connection.Probe, len(conn.Services))
	for i, svc := range conn.Services {
		probes[i] = connection.Probe{Service: svc.Name}
	}
	return probes
}
