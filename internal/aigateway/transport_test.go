// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package aigateway_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/llm"
)

// stepClient returns an HTTP client of the step "summarize" whose requests go
// through a local gateway over src, and the step's log.
func stepClient(t *testing.T, src *fakeSource) (*http.Client, *aigateway.Transport, *bytes.Buffer) {
	t.Helper()
	return stepClientWith(t, src, testLimits())
}

// stepClientWith is stepClient with the limits of the gateway.
func stepClientWith(t *testing.T, src *fakeSource, limits aigateway.Limits) (*http.Client, *aigateway.Transport, *bytes.Buffer) {
	t.Helper()
	stepLog := &bytes.Buffer{}
	local := aigateway.NewLocal(newGateway(t, src, limits, nil), "run-1", "release")
	transport := local.Transport("summarize", testConnection(), connection.ProtocolAnthropicMessages, stepLog)
	return &http.Client{Transport: transport}, transport, stepLog
}

// The step's client sends no key and gets the provider's answer with the key
// masked, while the provider gets the key.
func TestTransportAnswer(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, realKey, r.Header.Get("X-Api-Key"))
		_, _ = io.WriteString(w, `{"echo":"`+r.Header.Get("X-Api-Key")+`"}`)
	}))
	defer upstream.Close()
	client, transport, stepLog := stepClient(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey))

	req, err := http.NewRequest(http.MethodPost, "http://model-gateway/v1/messages", strings.NewReader(`{"model":"m"}`))
	require.NoError(t, err)
	req.Header.Set("X-Api-Key", "placeholder")
	resp, err := client.Do(req)
	require.NoError(t, err)
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, `{"echo":"`+strings.Repeat("*", len(realKey))+`"}`, string(data))
	assert.NoError(t, transport.Failure())
	assert.Empty(t, stepLog.String())
}

// A refusal is an answer in the error format of the protocol, with the
// headers of Spec 094, and one line in the step log.
func TestTransportRefusal(t *testing.T) {
	t.Parallel()
	src := sourceFor("https://provider.invalid", connection.ProtocolAnthropicMessages, connection.AuthXAPIKey)
	src.readErr = broker.ErrReconnectRequired
	client, transport, stepLog := stepClient(t, src)

	tests := []struct {
		path      string
		status    int
		reason    aigateway.Reason
		noRetry   bool
		challenge bool
	}{
		{"/v1/files", http.StatusNotFound, aigateway.ReasonPathNotAllowed, true, false},
		{"/v1/messages", http.StatusUnauthorized, aigateway.ReasonReconnectRequired, true, true},
	}
	for _, tc := range tests {
		resp, err := client.Post("http://model-gateway"+tc.path, "application/json", strings.NewReader(`{}`))
		require.NoError(t, err)
		data, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())

		assert.Equal(t, tc.status, resp.StatusCode, tc.path)
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
		assert.Equal(t, "false", resp.Header.Get("X-Should-Retry"))
		if tc.challenge {
			assert.Equal(t, `Bearer realm="dagu"`, resp.Header.Get("Www-Authenticate"))
		}
		assert.Contains(t, string(data), `"type":"dagu_relay_error"`)
		assert.Contains(t, string(data), string(tc.reason)+": ")
		assert.ErrorIs(t, transport.Failure(), &aigateway.Failure{Reason: tc.reason})
		assert.Contains(t, stepLog.String(), "model request POST "+tc.path+": "+string(tc.reason))
	}
	assert.Contains(t, stepLog.String(), "[kind: auth_required]")
	assert.Equal(t, 2, strings.Count(stepLog.String(), "\n"))
}

// A streamed answer reaches the step event by event, and closing the body
// ends the call to the provider.
func TestTransportStream(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	upstreamDone := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(upstreamDone)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: ping\ndata: 1\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer upstream.Close()
	defer close(release)
	// The idle timeout outlasts the wait below, so only the close can end the
	// call in time.
	limits := testLimits()
	limits.IdleTimeout = time.Minute
	limits.TotalTimeout = time.Minute
	client, _, _ := stepClientWith(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), limits)

	resp, err := client.Post("http://model-gateway/v1/messages", "application/json", strings.NewReader(`{}`))
	require.NoError(t, err)
	line, err := bufio.NewReader(resp.Body).ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "event: ping\n", line, "the first event arrives before the answer ends")
	require.NoError(t, resp.Body.Close())
	select {
	case <-upstreamDone:
	case <-time.After(3 * time.Second):
		t.Fatal("the call to the provider kept running after the body was closed")
	}
}

// A client that stops reading a 401 keeps its reason, key_rejected, as a
// provider client does with a long error answer.
func TestTransportKeepsAnswerReason(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write(bytes.Repeat([]byte("x"), 1<<20))
	}))
	defer upstream.Close()
	client, transport, _ := stepClient(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey))

	resp, err := client.Post("http://model-gateway/v1/messages", "application/json", strings.NewReader(`{}`))
	require.NoError(t, err)
	_, err = resp.Body.Read(make([]byte, 16))
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Eventually(t, func() bool {
		return errors.Is(transport.Failure(), &aigateway.Failure{Reason: aigateway.ReasonKeyRejected})
	}, 3*time.Second, 10*time.Millisecond)
}

// The read that ends a cut answer returns only once the transport gives the
// request's reason, so the step's error names it. The client reads nothing
// until the idle timeout passes, so the timeout ends the call through the
// blocked write. The provider never ends the answer, so any other ordering
// of the scheduler also ends in upstream_timeout.
func TestTransportReasonBeforeEnd(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 64<<10))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	limits := testLimits()
	limits.IdleTimeout = 100 * time.Millisecond
	client, transport, _ := stepClientWith(t, sourceFor(upstream.URL, connection.ProtocolAnthropicMessages, connection.AuthXAPIKey), limits)

	resp, err := client.Post("http://model-gateway/v1/messages", "application/json", strings.NewReader(`{}`))
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	time.Sleep(3 * limits.IdleTimeout)
	_, err = io.ReadAll(resp.Body)
	require.Error(t, err)
	assert.ErrorIs(t, transport.Failure(), &aigateway.Failure{Reason: aigateway.ReasonUpstreamTimeout})
}

// An answer that the gateway cuts off after its head is sent again only when
// a later request can pass: response_too_large ends the request, while a
// broken upstream gets one more send, as for any request that the provider
// may have processed.
func TestTransportCutAnswerSends(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reason aigateway.Reason
		sends  int
	}{
		"TooLarge": {reason: aigateway.ReasonResponseTooLarge, sends: 1},
		"Broken":   {reason: aigateway.ReasonUpstreamError, sends: 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				gateway := &fakeDoer{handler: func(ctx context.Context, _ aigateway.Request, sink aigateway.ResponseSink) (aigateway.Reason, *aigateway.Failure) {
					_ = sink.Head(ctx, http.StatusOK, http.Header{"Content-Type": {"application/json"}})
					_ = sink.Write(ctx, []byte(`{"content":`))
					return "", aigateway.Fail(tc.reason, "cut")
				}}
				subject := aigateway.Subject{RunID: "run-1", DAGName: "release", StepName: "summarize"}
				client := llm.NewHTTPClient(llm.Config{
					Transport: aigateway.NewTransport(gateway, subject, testConnection(), connection.ProtocolAnthropicMessages, nil),
				})

				_, err := llm.Retry(t.Context(), llm.RetryOptions{Log: io.Discard}, func(ctx context.Context) ([]byte, error) {
					body, err := client.Do(ctx, "http://model-gateway/v1/messages", []byte(`{}`), nil)
					if err != nil {
						return nil, err
					}
					defer func() { _ = body.Close() }()
					return io.ReadAll(body)
				})
				require.Error(t, err)
				assert.Equal(t, tc.sends, gateway.count())
			})
		})
	}
}
