// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func newModelsReader(t *testing.T, src *fakeSource) *aigateway.ModelsReader {
	t.Helper()
	r, err := aigateway.NewModelsReader(src)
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

	models, truncated, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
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

	models, truncated, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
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
		models, truncated, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
		require.NoError(t, err)
		assert.True(t, truncated)
		require.Len(t, models, 5000)
		assert.Equal(t, "m-4999", models[4999].ID)
	})
	// A read that reaches the limit stops there, without reading a page
	// that could fail.
	t.Run("ModelsAtLimit", func(t *testing.T) {
		t.Parallel()
		ids := make([]string, 5000)
		for i := range ids {
			ids[i] = fmt.Sprintf(`{"id":"m-%d"}`, i)
		}
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if calls.Add(1) > 1 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_, _ = io.WriteString(w, `{"data":[`+strings.Join(ids, ",")+`],"has_more":true,"last_id":"m-4999"}`)
		}))
		t.Cleanup(srv.Close)
		conn, src := modelsConnection(srv, "anthropic", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		models, truncated, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
		require.NoError(t, err)
		assert.True(t, truncated)
		assert.Len(t, models, 5000)
		assert.Equal(t, int32(1), calls.Load())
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
		models, truncated, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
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
		{"CursorCycle", connection.ProtocolAnthropicMessages, func(w http.ResponseWriter, r *http.Request) {
			next := map[string]string{"": "a", "a": "b", "b": "a"}[r.URL.Query().Get("after_id")]
			_, _ = fmt.Fprintf(w, `{"data":[{"id":"m-%s"}],"has_more":true,"last_id":%q}`, next, next)
		}, "no new last_id"},
		{"CursorEcho", connection.ProtocolAnthropicMessages, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}],"has_more":true,"last_id":"`+realKey+`"}`)
		}, "no new last_id"},
		{"Slow", connection.ProtocolOpenAIChat, func(_ http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}, "did not answer in time"},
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
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			_, _, err := newModelsReader(t, src).ReadModels(ctx, conn)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), realKey)
			assert.NotContains(t, err.Error(), modelsPath)
			assert.False(t, redirected.Load(), "a redirect is not followed")
		})
	}
}

// A model ID that echoes the key or a secret part of the base URL, in any
// case, escaped or decoded, or one secret path segment on its own, is
// dropped; a public preset segment and a short one are not secrets.
func TestReadModelsDropsEchoes(t *testing.T) {
	t.Parallel()
	const key = "sk/key+value=secret"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ids := []string{
			"gpt-5", "v1-model", "org-mini",
			"a-" + url.QueryEscape(key), "b-" + url.PathEscape(key), "c-" + strings.ToUpper(key),
			"d-tenant-secret-0001", "e-TENANT-SECRET-0001", "f-" + url.PathEscape("org/tenant-secret-0001"),
		}
		_, _ = io.WriteString(w, `{"data":[{"id":"`+strings.Join(ids, `"},{"id":"`)+`"}]}`)
	}))
	t.Cleanup(srv.Close)
	conn, _ := modelsConnection(srv, "mistral", connection.ProtocolOpenAIChat, connection.AuthBearer)
	src := sourceFor(srv.URL+"/org/tenant-secret-0001/v1", connection.ProtocolOpenAIChat, connection.AuthBearer)
	src.key = key
	models, _, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
	require.NoError(t, err)
	assert.Equal(t, []connection.Model{{ID: "gpt-5"}, {ID: "v1-model"}, {ID: "org-mini"}}, models)
}

// A whole base URL path matches only up to a path boundary, so a short
// path such as /v2 keeps deepseek-ai/DeepSeek-V2, as a model and as the
// cursor sent back. A secret segment with an escaped slash is matched
// whole, so neither a model nor a cursor that echoes it is kept or sent.
func TestReadModelsPathEchoes(t *testing.T) {
	t.Parallel()
	t.Run("ShortPath", func(t *testing.T) {
		t.Parallel()
		pages := map[string]string{
			"":                        `{"data":[{"id":"deepseek-ai/DeepSeek-V2"},{"id":"echo/v2"}],"has_more":true,"last_id":"deepseek-ai/DeepSeek-V2"}`,
			"deepseek-ai/DeepSeek-V2": `{"data":[{"id":"m-2"}],"has_more":false}`,
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, pages[r.URL.Query().Get("after_id")])
		}))
		t.Cleanup(srv.Close)
		conn, _ := modelsConnection(srv, "anthropic", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		src := sourceFor(srv.URL+"/v2", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		models, _, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
		require.NoError(t, err)
		assert.Equal(t, []connection.Model{{ID: "deepseek-ai/DeepSeek-V2"}, {ID: "m-2"}}, models)
	})
	const base = "/team/abc%2Fsecret-token-1"
	t.Run("EscapedSegmentModel", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"data":[{"id":"keep-me"},{"id":"x-abc/secret-token-1"},{"id":"y-ABC%2Fsecret-token-1"}]}`)
		}))
		t.Cleanup(srv.Close)
		conn, _ := modelsConnection(srv, "mistral", connection.ProtocolOpenAIChat, connection.AuthBearer)
		src := sourceFor(srv.URL+base, connection.ProtocolOpenAIChat, connection.AuthBearer)
		models, _, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
		require.NoError(t, err)
		assert.Equal(t, []connection.Model{{ID: "keep-me"}}, models)
	})
	t.Run("EscapedSegmentCursor", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			_, _ = io.WriteString(w, `{"data":[{"id":"m"}],"has_more":true,"last_id":"abc/secret-token-1"}`)
		}))
		t.Cleanup(srv.Close)
		conn, _ := modelsConnection(srv, "anthropic", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		src := sourceFor(srv.URL+base, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
		_, _, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
		require.ErrorContains(t, err, "no new last_id")
		assert.NotContains(t, err.Error(), "secret-token")
		assert.Equal(t, int32(1), calls.Load(), "the cursor was not sent")
	})
}

// A read keeps no idle connection, so the transport never reads, nor logs,
// bytes that a provider sends after its answer: the client closes the
// connection once the answer is read.
func TestReadModelsClosesConnection(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	closed := make(chan error, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			closed <- err
			return
		}
		defer func() { _ = c.Close() }()
		br := bufio.NewReader(c)
		if _, err := http.ReadRequest(br); err != nil {
			closed <- err
			return
		}
		body := `{"data":[{"id":"m"}]}`
		_, _ = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
		_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
		_, err = br.ReadByte()
		closed <- err
	}()
	conn := &connection.Connection{
		Workspace: "ops", Name: "models", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "mistral", Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolOpenAIChat: {Origin: "http://" + ln.Addr().String(), Auth: connection.AuthBearer},
		}},
	}
	src := sourceFor("http://"+ln.Addr().String(), connection.ProtocolOpenAIChat, connection.AuthBearer)
	_, _, err = newModelsReader(t, src).ReadModels(t.Context(), conn)
	require.NoError(t, err)
	require.ErrorIs(t, <-closed, io.EOF, "the client closed the connection after the answer")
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
	_, _, err := newModelsReader(t, src).ReadModels(t.Context(), conn)
	require.ErrorIs(t, err, src.readErr)
	assert.Zero(t, calls.Load())
}
