// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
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

	user, err := caller.current()
	require.NoError(t, err)
	assert.Equal(t, "u1", user.ID)

	revoked.Store(true)
	_, err = caller.current()
	require.NoError(t, err, "the last answer stands until it is streamCallerRecheck old")

	caller.mu.Lock()
	caller.checkedAt = time.Now().Add(-streamCallerRecheck)
	caller.mu.Unlock()
	_, err = caller.current()
	assert.ErrorIs(t, err, errStreamCallerGone)
}
