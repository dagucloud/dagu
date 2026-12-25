// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Strict validation stays off so the generated handler, not the OpenAPI
// validator, decodes the body.
func TestConfigureRoutesInvalidJSON(t *testing.T) {
	t.Parallel()
	a := &API{
		config: &config.Config{
			Server: config.Server{
				APIBasePath: "/api/v1",
				Auth:        config.Auth{Mode: config.AuthModeNone},
			},
		},
	}
	WithNamespacesForTest(t)(a)
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		require.NoError(t, a.ConfigureRoutes(t.Context(), r, time.Second))
	})

	request := httptest.NewRequest(http.MethodPost, "/api/v1/sync/publish-all", strings.NewReader(`{"`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, request)

	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	var body apiv1.Error
	require.NoError(t, json.NewDecoder(recorder.Body).Decode(&body))
	assert.Equal(t, apiv1.ErrorCodeBadRequest, body.Code)
}

// While connections are off, every connection endpoint answers 404, as a
// path the router does not serve does. Turned on, the endpoints are served.
func TestConfigureRoutesHidesConnections(t *testing.T) {
	t.Parallel()
	router := func(connectionsOn bool) http.Handler {
		a := &API{
			config: &config.Config{
				Server: config.Server{
					APIBasePath: "/api/v1",
					Auth:        config.Auth{Mode: config.AuthModeNone},
				},
				ConnectionsEnabled: connectionsOn,
			},
		}
		WithNamespacesForTest(t)(a)
		router := chi.NewRouter()
		router.Route("/api/v1", func(r chi.Router) {
			require.NoError(t, a.ConfigureRoutes(t.Context(), r, time.Second))
		})
		return router
	}
	// Each router is built from the whole spec, so the two are shared.
	off, on := router(false), router(true)
	serve := func(router http.Handler, method, path string) int {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(method, path, nil))
		return recorder.Code
	}

	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/oauth-apps"},
		{http.MethodGet, "/api/v1/oauth-apps/app-1"},
		{http.MethodGet, "/api/v1/connections"},
		{http.MethodGet, "/api/v1/connections/work"},
		{http.MethodGet, "/api/v1/connections/work/tools"},
		{http.MethodPost, "/api/v1/connections/work/tools/search_threads/call"},
		{http.MethodPost, "/api/v1/connections/work/calls/call-1/confirmation"},
		{http.MethodPost, "/api/v1/connections/work/token"},
		{http.MethodGet, "/api/v1/connection-attention"},
		{http.MethodGet, "/api/v1/connection-providers"},
		{http.MethodGet, "/api/v1/connection-templates?connection=work"},
		{http.MethodGet, "/api/v1/model-choices?dag=etl&consumer=claude"},
	} {
		t.Run(route.method+route.path, func(t *testing.T) {
			assert.Equal(t, http.StatusNotFound, serve(off, route.method, route.path))
			assert.NotEqual(t, http.StatusNotFound, serve(on, route.method, route.path))
		})
	}
}

// A human-task completion or push-back over the input limit is refused with
// payload_too_large before a handler reads it.
func TestHumanTaskCompletionBodyLimit(t *testing.T) {
	t.Parallel()
	a := &API{
		config: &config.Config{
			Server: config.Server{
				APIBasePath: "/api/v1",
				Auth:        config.Auth{Mode: config.AuthModeNone},
			},
		},
	}
	WithNamespacesForTest(t)(a)
	router := chi.NewRouter()
	router.Route("/api/v1", func(r chi.Router) {
		require.NoError(t, a.ConfigureRoutes(t.Context(), r, time.Second))
	})

	body := strings.Repeat("x", int(maxHumanTaskRequestBodyBytes)+1)
	for _, operation := range []string{"complete", "push-back"} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost,
			"/api/v1/dag-runs/test/run-1/human-tasks/review/"+operation, strings.NewReader(body)))

		assert.Equal(t, http.StatusRequestEntityTooLarge, recorder.Code, operation)
		var apiError apiv1.Error
		require.NoError(t, json.NewDecoder(recorder.Body).Decode(&apiError), operation)
		assert.Equal(t, apiv1.ErrorCodePayloadTooLarge, apiError.Code, operation)
	}
}
