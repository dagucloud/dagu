// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type retryTestProvider struct {
	chatFunc func(ctx context.Context, req *ChatRequest) (*ChatResponse, error)
}

func (p *retryTestProvider) Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	return p.chatFunc(ctx, req)
}

func (p *retryTestProvider) ChatStream(context.Context, *ChatRequest) (<-chan StreamEvent, error) {
	ch := make(chan StreamEvent)
	close(ch)
	return ch, nil
}

func (p *retryTestProvider) Name() string {
	return "retry-test"
}

func TestChatWithRetry(t *testing.T) {
	t.Parallel()

	// A failure after the provider answered allows one more send: the
	// provider may have processed and billed the request.
	for _, tc := range []struct {
		name string
		err  error
		want int32
	}{
		{name: "BodyCutOff", err: WrapError("openrouter", fmt.Errorf("failed to decode response: %w", io.ErrUnexpectedEOF)), want: 2},
		// A canceled read whose own context is live is an interruption of
		// the transport.
		{name: "ReadCanceled", err: WrapError("openrouter", fmt.Errorf("failed to decode response: %w", context.Canceled)), want: 2},
		{name: "EmptyAnswer", err: fmt.Errorf("empty chat response: %w", ErrServerError), want: 2},
		{name: "InvalidRequest", err: ErrInvalidRequest, want: 1},
		{name: "Unauthorized", err: ErrUnauthorized, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				provider := &retryTestProvider{
					chatFunc: func(context.Context, *ChatRequest) (*ChatResponse, error) {
						calls.Add(1)
						return nil, tc.err
					},
				}

				_, err := ChatWithRetry(t.Context(), provider, &ChatRequest{Model: "test"}, RetryOptions{Log: io.Discard})
				require.ErrorIs(t, err, tc.err)
				assert.Equal(t, tc.want, calls.Load())
			})
		})
	}

	t.Run("RetriesTransientDecodeFailure", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var calls atomic.Int32
			provider := &retryTestProvider{
				chatFunc: func(_ context.Context, _ *ChatRequest) (*ChatResponse, error) {
					if calls.Add(1) == 1 {
						return nil, WrapError("openrouter", fmt.Errorf("failed to decode response: %w", io.ErrUnexpectedEOF))
					}
					return &ChatResponse{Content: "ok", FinishReason: "stop"}, nil
				},
			}

			resp, err := ChatWithRetry(t.Context(), provider, &ChatRequest{Model: "test"}, RetryOptions{Log: io.Discard})
			require.NoError(t, err)
			require.NotNil(t, resp)
			assert.Equal(t, "ok", resp.Content)
			assert.Equal(t, int32(2), calls.Load())
		})
	})

	t.Run("does not retry when parent context is canceled", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		var calls atomic.Int32
		provider := &retryTestProvider{
			chatFunc: func(_ context.Context, _ *ChatRequest) (*ChatResponse, error) {
				calls.Add(1)
				return nil, WrapError("openrouter", fmt.Errorf("failed to decode response: %w", context.Canceled))
			},
		}

		_, err := ChatWithRetry(ctx, provider, &ChatRequest{Model: "test"}, RetryOptions{})
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(1), calls.Load())
	})

	t.Run("normalizes request before provider call", func(t *testing.T) {
		t.Parallel()

		var captured *ChatRequest
		provider := &retryTestProvider{
			chatFunc: func(_ context.Context, req *ChatRequest) (*ChatResponse, error) {
				captured = req
				return &ChatResponse{Content: "ok", FinishReason: "stop"}, nil
			},
		}
		req := &ChatRequest{
			Model: "test",
			Tools: []Tool{
				testTool(WebSearchToolName, "first"),
				testTool(WebSearchToolName, "second"),
			},
			WebSearch: &WebSearchRequest{Enabled: true},
		}

		_, err := ChatWithRetry(context.Background(), provider, req, RetryOptions{})
		require.NoError(t, err)
		require.NotNil(t, captured)
		require.Len(t, captured.Tools, 1)
		assert.False(t, captured.WebSearch.Enabled)
		assert.True(t, req.WebSearch.Enabled, "normalization must not mutate caller request")
	})
}

func TestIsRetryableTransportError(t *testing.T) {
	t.Parallel()

	assert.True(t, isRetryableTransportError(io.ErrUnexpectedEOF))
	assert.True(t, isRetryableTransportError(context.DeadlineExceeded))
	assert.False(t, isRetryableTransportError(errors.New("permanent")))
}
