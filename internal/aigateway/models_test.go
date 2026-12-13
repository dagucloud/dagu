// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

// modelsPath is a base URL path, which can hold a secret.
const modelsPath = "/secret-path-value"

// modelsConnection returns a connection of preset that serves protocol,
// and a key source whose base URL of protocol is srv's under modelsPath.
func modelsConnection(srv *httptest.Server, preset string, protocol connection.Protocol, auth connection.Auth) (*connection.Connection, *fakeSource) {
	conn := &connection.Connection{
		Workspace: "ops", Name: "models", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: preset, Protocols: map[connection.Protocol]connection.ModelProtocol{protocol: {Origin: srv.URL, Auth: auth}}},
	}
	return conn, sourceFor(srv.URL+modelsPath, protocol, auth)
}

func newModelsReader(t *testing.T, src *fakeSource, timeout time.Duration) *aigateway.ModelsReader {
	t.Helper()
	r, err := aigateway.NewModelsReader(src, timeout)
	require.NoError(t, err)
	return r
}

// An anthropic-messages read sends the key in its auth form with the API
// version, follows has_more through last_id, and keeps each model's display
// name and supported effort levels. It drops an empty, repeated, or
// non-string ID and one that holds the key or the base URL's path, and a
// bad detail drops only that detail.
func TestReadModelsAnthropic(t *testing.T) {
	t.Parallel()
	pages := map[string]string{
		"": `{"data":[
			{"id":"claude-a","display_name":"Claude A","capabilities":{"effort":{"low":{"supported":true},"high":{"supported":true},"max":{"supported":false}}}},
			{"id":"claude-a"},{"id":""},{"id":7},{"id":"leak-` + realKey + `"},{"id":"leak` + modelsPath + `"},
			{"id":"claude-b","display_name":17,"capabilities":"bad"}
		],"has_more":true,"last_id":"claude-b"}`,
		"claude-b": `{"data":[{"id":"claude-c","display_name":"bad\u0007name"},{"id":"claude-d","display_name":"holds ` + realKey + `"}],"has_more":false,"last_id":"claude-d"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := r.URL.Path == modelsPath+"/v1/models" && r.Header.Get("X-Api-Key") == realKey &&
			r.Header.Get("Anthropic-Version") == "2023-06-01" && r.URL.Query().Get("limit") == "1000"
		page, found := pages[r.URL.Query().Get("after_id")]
		if !ok || !found {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, page)
	}))
	t.Cleanup(srv.Close)
	conn, src := modelsConnection(srv, "anthropic", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)

	models, truncated, err := newModelsReader(t, src, 5*time.Second).ReadModels(t.Context(), conn)
	require.NoError(t, err)
	assert.False(t, truncated)
	assert.Equal(t, []connection.Model{
		{ID: "claude-a", DisplayName: "Claude A", Efforts: []string{"low", "high"}},
		{ID: "claude-b"},
		{ID: "claude-c"},
		{ID: "claude-d"},
	}, models)
}

// An OpenAI protocol read takes the IDs of one response's data, with the
// key as a bearer token and no query, and keeps no detail.
func TestReadModelsOpenAI(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != modelsPath+"/models" || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer "+realKey {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"gpt-5","display_name":"GPT-5"},{"id":"gpt-5-mini"}],"has_more":true}`)
	}))
	t.Cleanup(srv.Close)
	conn, src := modelsConnection(srv, "openai", connection.ProtocolOpenAIResponses, connection.AuthBearer)

	models, truncated, err := newModelsReader(t, src, 5*time.Second).ReadModels(t.Context(), conn)
	require.NoError(t, err)
	assert.False(t, truncated)
	assert.Equal(t, []connection.Model{{ID: "gpt-5"}, {ID: "gpt-5-mini"}}, models)
}

// A read keeps the first 5000 models and reads at most 10 pages, and says
// that it stopped there.
func TestReadModelsTruncated(t *testing.T) {
	t.Parallel()
	t.Run("Models", func(t *testing.T) {
		t.Parallel()
		ids := make([]string, 5001)
		for i := range ids {
			ids[i] = fmt.Sprintf(`{"id":"m-%d"}`, i)
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"data":[`+strings.Join(ids, ",")+`]}`)
		}))
		t.Cleanup(srv.Close)
		conn, src := modelsConnection(srv, "openai", connection.ProtocolOpenAIResponses, connection.AuthBearer)
		models, truncated, err := newModelsReader(t, src, 5*time.Second).ReadModels(t.Context(), conn)
		require.NoError(t, err)
		assert.True(t, truncated)
		require.Len(t, models, 5000)
		assert.Equal(t, "m-4999", models[4999].ID)
	})
	t.Run("Pages", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			n := calls.Add(1)
			_, _ = fmt.Fprintf(w, `{"data":[{"id":"m-%d"}],"has_more":true,"last_id":"m-%d"}`, n, n)
		}))
		t.Cleanup(srv.Close)
		conn, src := modelsConnection(srv, "anthropic", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		models, truncated, err := newModelsReader(t, src, 5*time.Second).ReadModels(t.Context(), conn)
		require.NoError(t, err)
		assert.True(t, truncated)
		assert.Len(t, models, 10)
		assert.Equal(t, int32(10), calls.Load())
	})
}

// A read fails, with an error that holds neither the key nor the base
// URL's path, on an error status, whose body it does not read; on a
// redirect, which it does not follow; on an answer it cannot take; and when
// the provider is slow.
func TestReadModelsErrors(t *testing.T) {
	t.Parallel()
	var redirected atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	t.Cleanup(elsewhere.Close)
	tests := []struct {
		name     string
		protocol connection.Protocol
		handler  http.HandlerFunc
		want     string
	}{
		{"Status", connection.ProtocolOpenAIChat, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":"bad key `+realKey+`"}`)
		}, "401 Unauthorized"},
		{"Redirect", connection.ProtocolOpenAIChat, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL+modelsPath, http.StatusFound)
		}, "redirect status 302"},
		{"NoData", connection.ProtocolOpenAIChat, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"object":"list"}`)
		}, "no field data"},
		{"NotJSON", connection.ProtocolOpenAIChat, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `<html>`)
		}, "not a JSON object"},
		{"Encoded", connection.ProtocolOpenAIChat, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = io.WriteString(w, `{"data":[]}`)
		}, "content encoding"},
		{"TooLarge", connection.ProtocolOpenAIChat, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"data":[`+strings.Repeat(" ", 4<<20)+`]}`)
		}, "more than 4194304 bytes"},
		{"StaleCursor", connection.ProtocolAnthropicMessages, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}],"has_more":true,"last_id":""}`)
		}, "no new last_id"},
		{"Slow", connection.ProtocolOpenAIChat, func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}, "did not answer within"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(tt.handler)
			t.Cleanup(srv.Close)
			preset := "mistral"
			if tt.protocol == connection.ProtocolAnthropicMessages {
				preset = "anthropic"
			}
			conn, src := modelsConnection(srv, preset, tt.protocol, connection.AuthBearer)
			_, _, err := newModelsReader(t, src, 500*time.Millisecond).ReadModels(t.Context(), conn)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), realKey)
			assert.NotContains(t, err.Error(), modelsPath)
			assert.False(t, redirected.Load(), "a redirect is not followed")
		})
	}
}

// A read sends no request while the key source hands out no key, as for a
// connection that needs its key rotated.
func TestReadModelsWithoutKey(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	t.Cleanup(srv.Close)
	conn, src := modelsConnection(srv, "mistral", connection.ProtocolOpenAIChat, connection.AuthBearer)
	src.readErr = errors.New("reconnect required")
	_, _, err := newModelsReader(t, src, 5*time.Second).ReadModels(t.Context(), conn)
	require.ErrorIs(t, err, src.readErr)
	assert.Zero(t, calls.Load())
}
