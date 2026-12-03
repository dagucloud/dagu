// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// askEach asks each question in order, as one call, and returns the
// actions answered, keyed by question.
func askEach(questions ...string) func(context.Context, mcpclient.Answer) (json.RawMessage, <-chan struct{}) {
	return func(ctx context.Context, answer mcpclient.Answer) (json.RawMessage, <-chan struct{}) {
		answered := map[string]string{}
		for _, q := range questions {
			res, err := answer(ctx, &sdk.ElicitRequest{Params: &sdk.ElicitParams{Message: q}})
			if err != nil {
				return errorOutput("canceled", err.Error()), closedSession()
			}
			answered[q] = res.Action
		}
		out, _ := json.Marshal(answered)
		return out, closedSession()
	}
}

// closedSession reports a call whose session has already closed.
func closedSession() <-chan struct{} {
	closed := make(chan struct{})
	close(closed)
	return closed
}

// heldCalls reports the calls in flight.
func heldCalls(calls *toolCalls) int {
	calls.mu.Lock()
	defer calls.mu.Unlock()
	return len(calls.calls)
}

// Each form of a call gets its own ID. An answer reaches only the form it
// names, from the call's starter through its connection, so a replayed
// answer to an earlier form never answers a later one. The call is gone
// once it returns its output.
func TestToolCallAnswered(t *testing.T) {
	var calls toolCalls
	c, err := calls.hold("starter", "conn-1")
	require.NoError(t, err)
	first, err := calls.run(t.Context(), c, askEach("Send?", "Archive?"))
	require.NoError(t, err)
	require.NotNil(t, first.confirm)
	assert.Equal(t, "Send?", first.confirm.Message)

	accept := &sdk.ElicitResult{Action: "accept"}
	_, err = calls.answer(first.id, "other", "conn-1", accept)
	assert.Equal(t, errToolCallNotStarter, err)
	_, err = calls.answer(first.id, "starter", "conn-2", accept)
	assert.Equal(t, errToolCallNotFound, err)

	_, err = calls.answer(first.id, "starter", "conn-1", accept)
	require.NoError(t, err)
	second, err := calls.wait(t.Context(), c)
	require.NoError(t, err)
	require.NotNil(t, second.confirm)
	assert.Equal(t, "Archive?", second.confirm.Message)
	assert.NotEqual(t, first.id, second.id)

	_, err = calls.answer(first.id, "starter", "conn-1", accept)
	assert.Equal(t, errToolCallNotFound, err, "a replay of the first answer")
	_, err = calls.answer(second.id, "starter", "conn-1", &sdk.ElicitResult{Action: "decline"})
	require.NoError(t, err)
	done, err := calls.wait(t.Context(), c)
	require.NoError(t, err)
	assert.JSONEq(t, `{"Send?":"accept","Archive?":"decline"}`, string(done.output))

	_, err = calls.answer(second.id, "starter", "conn-1", accept)
	assert.Equal(t, errToolCallNotFound, err)
	assert.Zero(t, heldCalls(&calls))
}

// Forms that a server sends at once are shown one at a time, and each
// answer reaches the form it names.
func TestToolCallConcurrentForms(t *testing.T) {
	var calls toolCalls
	c, err := calls.hold("starter", "conn-1")
	require.NoError(t, err)
	event, err := calls.run(t.Context(), c, func(ctx context.Context, answer mcpclient.Answer) (json.RawMessage, <-chan struct{}) {
		var mu sync.Mutex
		answered := map[string]string{}
		var wg sync.WaitGroup
		for _, q := range []string{"A?", "B?"} {
			wg.Go(func() {
				res, err := answer(ctx, &sdk.ElicitRequest{Params: &sdk.ElicitParams{Message: q}})
				if err == nil {
					mu.Lock()
					answered[q] = res.Action
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		out, _ := json.Marshal(answered)
		return out, closedSession()
	})
	require.NoError(t, err)

	want := map[string]string{"A?": "accept", "B?": "decline"}
	for range 2 {
		require.NotNil(t, event.confirm)
		_, err = calls.answer(event.id, "starter", "conn-1", &sdk.ElicitResult{Action: want[event.confirm.Message]})
		require.NoError(t, err)
		event, err = calls.wait(t.Context(), c)
		require.NoError(t, err)
	}
	assert.JSONEq(t, `{"A?":"accept","B?":"decline"}`, string(event.output))
}

// A waiter that leaves ends the call, which frees its place.
func TestToolCallWaiterLeaves(t *testing.T) {
	var calls toolCalls
	c, err := calls.hold("starter", "conn-1")
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = calls.run(ctx, c, func(ctx context.Context, _ mcpclient.Answer) (json.RawMessage, <-chan struct{}) {
		<-ctx.Done()
		return nil, closedSession()
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Eventually(t, func() bool { return heldCalls(&calls) == 0 }, 5*time.Second, 10*time.Millisecond)
}

// A call whose session still closes keeps its place in the limits until
// the close ends, though its output goes out at once.
func TestToolCallClosingHoldsPlace(t *testing.T) {
	var calls toolCalls
	c, err := calls.hold("user", "conn-1")
	require.NoError(t, err)
	closing := make(chan struct{})
	event, err := calls.run(t.Context(), c, func(context.Context, mcpclient.Answer) (json.RawMessage, <-chan struct{}) {
		return json.RawMessage(`{"ok":true}`), closing
	})
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(event.output))

	for range maxToolCallsPerUser - 1 {
		_, err := calls.hold("user", "conn-1")
		require.NoError(t, err)
	}
	_, err = calls.hold("user", "conn-1")
	assert.Equal(t, errTooManyUserToolCalls, err, "the closing call gave up its place")

	close(closing)
	require.Eventually(t, func() bool { return heldCalls(&calls) == maxToolCallsPerUser-1 }, 5*time.Second, 10*time.Millisecond)
}

// The calls in flight are bounded per user and in number.
func TestToolCallsBounded(t *testing.T) {
	var perUser toolCalls
	for range maxToolCallsPerUser {
		_, err := perUser.hold("user", "conn-1")
		require.NoError(t, err)
	}
	_, err := perUser.hold("user", "conn-1")
	assert.Equal(t, errTooManyUserToolCalls, err)
	_, err = perUser.hold("other", "conn-1")
	assert.NoError(t, err)

	var byCount toolCalls
	for i := range maxToolCalls {
		_, err := byCount.hold(string(rune('a'+i)), "conn-1")
		require.NoError(t, err)
	}
	_, err = byCount.hold("late", "conn-1")
	assert.Equal(t, errTooManyToolCalls, err)
}
