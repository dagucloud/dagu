// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

// syncBuffer is a buffer that several goroutines write.
type syncBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// The audit line is a line of the log. It has the fields of Spec 094, "Audit", and
// never the key, a header value, a body or a model name.
func TestDo_AuditLineHasNoKey(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"model":"claude-secret-model-name"}`))
	}))
	defer upstream.Close()
	src := sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	g := newGateway(t, src, testLimits(), nil)

	buf := &syncBuffer{b: &bytes.Buffer{}}
	ctx := logger.WithLogger(context.Background(), logger.NewLogger(logger.WithWriter(buf), logger.WithFormat("json"), logger.WithQuiet()))
	req := request("/v1/messages", `{"model":"claude-secret-model-name","prompt":"top secret prompt"}`)
	req.Header.Set("Authorization", "Bearer header-value-secret")
	require.Nil(t, failureOnly(g.Do(ctx, req, &recSink{})))
	require.NotNil(t, failureOnly(g.Do(ctx, request("/v1/complete", `{}`), &recSink{})))

	buf.mu.Lock()
	line := buf.b.String()
	buf.mu.Unlock()
	assert.Equal(t, 2, strings.Count(line, `"action":"model_relay_request"`), "one line for each request")
	for _, want := range []string{`"route":"messages"`, `"status":200`, `"connection":"cle1"`, `"project":"ops"`, `"worker_id":"w1"`, `"run_id":"run-1"`,
		`"first_byte_ms":`, `"reason":"path_not_allowed"`, `"request_bytes":65`} {
		assert.Contains(t, line, want)
	}
	for _, secret := range []string{realKey, "header-value-secret", "claude-secret-model-name", "top secret prompt", realKey[:8], upstream.URL} {
		assert.NotContains(t, line, secret)
	}
	// A text field with no value is absent: the refusal has no route and the
	// success has no reason.
	assert.NotContains(t, line, `":""`)
}

// A client of the relay can send any token as its method, such as a value
// that holds a secret, so the audit line names only a method of HTTP.
func TestDo_AuditMethod(t *testing.T) {
	t.Parallel()
	g := newGateway(t, sourceFor("https://api.example.com", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), testLimits(), nil)
	buf := &syncBuffer{b: &bytes.Buffer{}}
	ctx := logger.WithLogger(context.Background(), logger.NewLogger(logger.WithWriter(buf), logger.WithFormat("json"), logger.WithQuiet()))
	req := request("/v1/messages", `{}`)
	req.Method = "SK-ANT-RELAY-SECRET"
	require.NotNil(t, failureOnly(g.Do(ctx, req, &recSink{})))

	buf.mu.Lock()
	line := buf.b.String()
	buf.mu.Unlock()
	assert.Contains(t, line, `"method":"other"`)
	assert.NotContains(t, line, "SK-ANT-RELAY-SECRET")
}

// A request that an identity check refuses before the gateway has its audit
// line too, with the reason and its status, and no run ID when the check
// gave none.
func TestAuditRefusal(t *testing.T) {
	t.Parallel()
	g := newGateway(t, sourceFor("https://api.example.com", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), testLimits(), nil)
	buf := &syncBuffer{b: &bytes.Buffer{}}
	ctx := logger.WithLogger(context.Background(), logger.NewLogger(logger.WithWriter(buf), logger.WithFormat("json"), logger.WithQuiet()))

	g.AuditRefusal(ctx, aigateway.Subject{DAGName: "chat-dag", StepName: "ask", WorkerID: "worker-1"}, "anthropic-main", "", http.MethodPost,
		aigateway.Fail(aigateway.ReasonConnectionForbidden, "model relay access denied"))

	buf.mu.Lock()
	line := buf.b.String()
	buf.mu.Unlock()
	for _, want := range []string{`"action":"model_relay_request"`, `"reason":"connection_forbidden"`, `"status":403`,
		`"dag":"chat-dag"`, `"step":"ask"`, `"worker_id":"worker-1"`, `"connection":"anthropic-main"`, `"method":"POST"`} {
		assert.Contains(t, line, want)
	}
	assert.NotContains(t, line, `"run_id"`)
	assert.NotContains(t, line, `"project"`)
}
