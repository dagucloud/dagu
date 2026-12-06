// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package chat

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/llm/llmtest"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

const connectionKey = "sk-ant-connection-key"

// modelConnections hands out one model connection, anthropic-main.
type modelConnections struct {
	runtime.Connections
	conn *connection.Connection
}

func (c modelConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	if name != c.conn.Name {
		return nil, connection.ErrNotFound
	}
	return c.conn, nil
}

// modelKeys holds the key of anthropic-main and its base URL.
type modelKeys struct{ baseURL string }

func (k modelKeys) ModelKey(context.Context, *connection.Connection) (broker.ModelKey, error) {
	return broker.ModelKey{Credential: connection.ModelCredential{Key: connectionKey, Endpoints: map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: k.baseURL, Auth: connection.AuthXAPIKey},
	}}}, nil
}

func (modelKeys) ModelKeyRejected(context.Context, *connection.Connection, int64) error { return nil }

// recordingGateway is a local gateway that records each request that the
// step's client sends it.
type recordingGateway struct {
	local *aigateway.Local
	mu    sync.Mutex
	sent  []*http.Request
}

func (g *recordingGateway) Transport(step string, conn *connection.Connection, protocol connection.Protocol, stepLog io.Writer) runtime.ModelTransport {
	return recordingTransport{ModelTransport: g.local.Transport(step, conn, protocol, stepLog), gateway: g}
}

type recordingTransport struct {
	runtime.ModelTransport
	gateway *recordingGateway
}

func (t recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.gateway.mu.Lock()
	t.gateway.sent = append(t.gateway.sent, req.Clone(req.Context()))
	t.gateway.mu.Unlock()
	return t.ModelTransport.RoundTrip(req)
}

// A chat step whose model names a model connection sends its requests
// through the run's gateway: the provider gets the key, while the step's
// client sends none, never sees the base URL, and reads the answer with the
// key masked. A provider beside the connection is never used.
func TestModelConnection(t *testing.T) {
	t.Parallel()
	tests := map[string]*ir.LLMConfig{
		"Step":         {Connection: "anthropic-main", Model: "claude-sonnet-4-6"},
		"WithProvider": {Provider: "openai", Model: "claude-sonnet-4-6", Connection: "anthropic-main"},
		"ModelEntry":   {Models: []ir.ModelEntry{{Connection: "anthropic-main", Name: "claude-sonnet-4-6"}}},
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			provider := &llmtest.Server{
				Path:    "/v1/messages",
				Headers: map[string]string{"X-Api-Key": connectionKey},
				Responses: []string{
					"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"done " + connectionKey + "\"}}\n\n" +
						"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
				},
			}
			baseURL := provider.Start(t)
			ctx, recorder := gatewayContext(t, baseURL)

			exec, err := newChatExecutor(ctx, ir.Step{
				Name:     "summarize",
				LLM:      cfg,
				Messages: []ir.PromptMessage{{Role: ir.LLMRoleUser, Content: "Summarize the release notes."}},
			})
			require.NoError(t, err)
			var stdout, stderr bytes.Buffer
			exec.SetStdout(&stdout)
			exec.SetStderr(&stderr)
			runCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			require.NoError(t, exec.Run(runCtx))

			assert.Equal(t, "done "+strings.Repeat("*", len(connectionKey))+"\n", stdout.String())
			require.Len(t, provider.Requests(), 1)
			require.Len(t, recorder.sent, 1)
			sent := recorder.sent[0]
			assert.NotContains(t, sent.URL.String(), baseURL, "the client never holds the base URL")
			for name, values := range sent.Header {
				assert.NotContains(t, strings.Join(values, ","), connectionKey, name)
			}
			assert.Empty(t, stderr.String())
		})
	}
}

// gatewayContext returns the context of a run with a model gateway, whose
// connection anthropic-main is served at baseURL with allowedModels.
func gatewayContext(t *testing.T, baseURL string, allowedModels ...string) (context.Context, *recordingGateway) {
	t.Helper()
	gateway, err := aigateway.New(aigateway.Config{Keys: modelKeys{baseURL: baseURL}})
	require.NoError(t, err)
	recorder := &recordingGateway{local: aigateway.NewLocal(gateway, "run-1", "release")}
	conn := &connection.Connection{
		Workspace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", AllowedModels: allowedModels, Protocols: map[connection.Protocol]connection.ModelProtocol{
			connection.ProtocolAnthropicMessages: {Origin: baseURL, Auth: connection.AuthXAPIKey},
		}},
	}
	ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "release"}, "run-1", "/tmp/log",
		runctx.WithConnections(modelConnections{conn: conn}), runctx.WithModelGateway(recorder))
	return runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "summarize"})), recorder
}

// otherProvider is an OpenAI-compatible provider that answers "fallback"
// and counts its requests.
func otherProvider(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"fallback"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &requests
}

// A step whose models name a model connection, in a run without a gateway
// such as a run on a worker, fails before any model request and names the
// connection. No entry of its list runs, so it never falls back to a
// provider or a key of the environment.
func TestModelConnectionNoGateway(t *testing.T) {
	t.Parallel()
	otherURL, requests := otherProvider(t)
	tests := map[string]*ir.LLMConfig{
		"WithProvider": {Provider: "openai", Model: "gpt-4o", Connection: "anthropic-main"},
		"MixedList": {Models: []ir.ModelEntry{
			{Connection: "anthropic-main", Name: "claude-sonnet-4-6"},
			{Provider: "local", Name: "test-model", BaseURL: otherURL},
		}},
		"ConnectionSecond": {Models: []ir.ModelEntry{
			{Provider: "local", Name: "test-model", BaseURL: otherURL},
			{Connection: "anthropic-main", Name: "claude-sonnet-4-6"},
		}},
	}
	for name, cfg := range tests {
		t.Run(name, func(t *testing.T) {
			ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "release"}, "run-1", "/tmp/log")
			ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, ir.Step{Name: "summarize"}))
			exec, err := newChatExecutor(ctx, ir.Step{
				Name:     "summarize",
				LLM:      cfg,
				Messages: []ir.PromptMessage{{Role: ir.LLMRoleUser, Content: "Summarize."}},
			})
			require.NoError(t, err)
			err = exec.Run(ctx)
			require.ErrorIs(t, err, errNoModelGateway)
			assert.ErrorContains(t, err, `step "summarize": connection "anthropic-main": this run has no model gateway`)
		})
	}
	assert.Zero(t, requests.Load(), "no entry sent a request")
}

// A model list may mix a connection with provider entries, each with its own
// credential (Spec 093 "Keys"), so a connection entry that the gateway
// refuses falls back to the next entry, as any failed entry does, and the
// step log names the refusal.
func TestModelConnectionFallback(t *testing.T) {
	t.Parallel()
	provider := &llmtest.Server{Path: "/v1/messages"}
	ctx, _ := gatewayContext(t, provider.Start(t), "claude-opus-4-6")
	otherURL, requests := otherProvider(t)
	exec, err := newChatExecutor(ctx, ir.Step{
		Name: "summarize",
		LLM: &ir.LLMConfig{Models: []ir.ModelEntry{
			{Connection: "anthropic-main", Name: "claude-sonnet-4-6"},
			{Provider: "local", Name: "test-model", BaseURL: otherURL},
		}},
		Messages: []ir.PromptMessage{{Role: ir.LLMRoleUser, Content: "Summarize."}},
	})
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	exec.SetStdout(&stdout)
	exec.SetStderr(&stderr)
	require.NoError(t, exec.Run(ctx))

	assert.Equal(t, "fallback\n", stdout.String())
	assert.Empty(t, provider.Requests(), "the refused request never reached the connection's provider")
	assert.Equal(t, int32(1), requests.Load())
	assert.Contains(t, stderr.String(), "model request POST /v1/messages: model_not_allowed")
}
