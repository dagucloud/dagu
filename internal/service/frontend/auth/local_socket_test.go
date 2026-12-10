// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/auth"
	persiststore "github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/persis/testutil"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
)

// TestSocketUserGeneration shows each answer to a request of the socket
// user carrying the generation, and a request pinned to another generation
// getting the distinct 401.
func TestSocketUserGeneration(t *testing.T) {
	t.Parallel()
	_, bound, _ := newSocketUser(t)
	_, generation, err := bound.Resolve(t.Context(), "")
	require.NoError(t, err)
	handler := Middleware(Options{AuthRequired: true, JWTValidator: newMockTokenValidator(), SocketUser: bound.Resolve})(&testHandler{})
	serve := func(pinned string) *httptest.ResponseRecorder {
		r := onLocalSocket(httptest.NewRequest(http.MethodGet, "/api/v1/dags", nil))
		if pinned != "" {
			r.Header.Set(generationHeader, pinned)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}

	for _, pinned := range []string{"", generation} {
		w := serve(pinned)
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, generation, w.Header().Get(generationHeader))
	}
	w := serve("older")
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	var body authErrorBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	assert.Equal(t, authErrorBody{Code: "auth.desktop_session_changed", Message: "Dagu restarted. Reload to continue."}, body)
}

// TestSocketUserRecheck shows an open request of the socket user ending
// once the user's role changes. It shortens the check interval, so it does
// not run in parallel.
func TestSocketUserRecheck(t *testing.T) {
	previous := recheckInterval
	recheckInterval = 10 * time.Millisecond
	t.Cleanup(func() { recheckInterval = previous })
	users, bound, alice := newSocketUser(t)
	opened := make(chan struct{})
	ended := make(chan struct{})
	handler := SocketUserMiddleware(bound.Resolve)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(opened)
		<-r.Context().Done()
		close(ended)
	}))
	go handler.ServeHTTP(httptest.NewRecorder(), onLocalSocket(httptest.NewRequest(http.MethodGet, "/api/v1/terminal/ws", nil)))
	<-opened

	select {
	case <-ended:
		t.Fatal("the request ended while the user was unchanged")
	case <-time.After(50 * time.Millisecond):
	}
	_, err := users.Patch(t.Context(), alice.ID, auth.UserPatch{Role: new(auth.RoleViewer)})
	require.NoError(t, err)
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the request stayed open after the role changed")
	}
}

// newSocketUser returns a user store that holds the administrator alice,
// bound by name as the socket user.
func newSocketUser(t *testing.T) (auth.UserStore, *authservice.BoundUser, *auth.User) {
	t.Helper()
	users, err := persiststore.NewUserStore(testutil.NewMemoryBackend().Collection("users"))
	require.NoError(t, err)
	alice := auth.NewUser("alice", "hash", auth.RoleAdmin)
	require.NoError(t, users.Create(context.Background(), alice))
	return users, authservice.NewNamedUser(users, "alice"), alice
}

// onLocalSocket returns r as the server receives it on the local socket.
func onLocalSocket(r *http.Request) *http.Request {
	addr := &net.UnixAddr{Name: "dagu.sock", Net: "unix"}
	return r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, addr))
}
