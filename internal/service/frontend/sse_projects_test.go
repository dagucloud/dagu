// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A stream authenticates its caller again with the credentials it opened
// with, so a revoked credential stops its project topics once the last
// answer is older than streamCallerRecheck.
func TestStreamCallerAuthenticatesAgain(t *testing.T) {
	t.Parallel()
	var revoked atomic.Bool
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if revoked.Load() || r.Header.Get("Authorization") != "Bearer key" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			next.ServeHTTP(w, r.WithContext(authmodel.WithUser(r.Context(), &authmodel.User{ID: "u1"})))
		})
	}

	var caller *streamCaller
	handler := streamCallerMiddleware(authenticate)(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller, _ = r.Context().Value(streamCallerKey{}).(*streamCaller)
	}))
	req := httptest.NewRequest(http.MethodGet, "/events/stream", nil)
	req.Header.Set("Authorization", "Bearer key")
	handler.ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, caller)

	user, err := caller.current(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "u1", user.ID)

	revoked.Store(true)
	_, err = caller.current(t.Context())
	require.NoError(t, err, "the last answer stands until it is streamCallerRecheck old")

	caller.mu.Lock()
	caller.checkedAt = time.Now().Add(-streamCallerRecheck)
	caller.mu.Unlock()
	_, err = caller.current(t.Context())
	assert.ErrorIs(t, err, errStreamCallerGone)
}

// A stream reads only as the user that opened it: credentials that come to
// authenticate another user, as a desktop socket bound to another account
// does, no longer authenticate the stream.
func TestStreamCallerKeepsItsUser(t *testing.T) {
	t.Parallel()
	var id atomic.Value
	id.Store("u1")
	caller, opened := openStreamCaller(t, func() *authmodel.User { return &authmodel.User{ID: id.Load().(string)} })

	user, err := caller.fresh(opened)
	require.NoError(t, err)
	assert.Equal(t, "u1", user.ID)

	id.Store("u2")
	_, err = caller.fresh(opened)
	assert.ErrorIs(t, err, errStreamCallerGone)
}

// A server-wide topic reads as the caller that the stream's credentials
// authenticate now, so a role the caller lost no longer decides what it
// shows.
func TestStreamCallerFetchReadsAsCurrentCaller(t *testing.T) {
	t.Parallel()
	var role atomic.Value
	role.Store(authmodel.RoleAdmin)
	caller, opened := openStreamCaller(t, func() *authmodel.User {
		return &authmodel.User{ID: "u1", Role: role.Load().(authmodel.Role)}
	})
	fetch := streamCallerFetch(func(ctx context.Context, _ string) (any, error) {
		user, _ := authmodel.UserFromContext(ctx)
		return user.Role, nil
	})

	role.Store(authmodel.RoleViewer)
	caller.mu.Lock()
	caller.checkedAt = time.Now().Add(-streamCallerRecheck)
	caller.mu.Unlock()
	got, err := fetch(opened, "all")
	require.NoError(t, err)
	assert.Equal(t, authmodel.RoleViewer, got)
}

// openStreamCaller opens a stream whose credentials authenticate the user
// that user returns at each check, and returns its caller with the context
// of the opening request.
func openStreamCaller(t *testing.T, user func() *authmodel.User) (*streamCaller, context.Context) {
	t.Helper()
	authenticate := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(authmodel.WithUser(r.Context(), user())))
		})
	}
	var (
		caller *streamCaller
		opened context.Context
	)
	handler := streamCallerMiddleware(authenticate)(authenticate(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		caller, _ = r.Context().Value(streamCallerKey{}).(*streamCaller)
		opened = r.Context()
	})))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/events/stream", nil))
	require.NotNil(t, caller)
	return caller, opened
}
