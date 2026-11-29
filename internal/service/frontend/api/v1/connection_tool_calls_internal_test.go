// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// askOnce asks one confirmation and returns the answer's action as its
// output.
func askOnce(ctx context.Context, answer mcpclient.Answer) json.RawMessage {
	res, err := answer(ctx, &sdk.ElicitRequest{Params: &sdk.ElicitParams{Message: "Send the draft?"}})
	if err != nil {
		return json.RawMessage(`{"error":{"kind":"canceled"}}`)
	}
	out, _ := json.Marshal(map[string]string{"answered": res.Action})
	return out
}

// A held call shows its form, takes an answer only from its starter
// through its connection, and is gone once it returns its output.
func TestToolCallAnswered(t *testing.T) {
	var calls toolCalls
	c, err := calls.hold("starter", "conn-1", 10)
	require.NoError(t, err)
	event, err := calls.run(t.Context(), c, askOnce)
	require.NoError(t, err)
	require.NotNil(t, event.confirm)
	assert.Equal(t, "Send the draft?", event.confirm.Message)

	accept := &sdk.ElicitResult{Action: "accept"}
	_, err = calls.answer(c.id, "other", "conn-1", accept)
	assert.Equal(t, errToolCallNotStarter, err)
	_, err = calls.answer(c.id, "starter", "conn-2", accept)
	assert.Equal(t, errToolCallNotFound, err)

	answered, err := calls.answer(c.id, "starter", "conn-1", accept)
	require.NoError(t, err)
	event, err = answered.wait(t.Context())
	require.NoError(t, err)
	assert.JSONEq(t, `{"answered":"accept"}`, string(event.output))

	_, err = calls.answer(c.id, "starter", "conn-1", accept)
	assert.Equal(t, errToolCallNotFound, err)
	assert.Zero(t, calls.bytes)
}

// A waiter that leaves ends the call, which frees its place.
func TestToolCallWaiterLeaves(t *testing.T) {
	var calls toolCalls
	c, err := calls.hold("starter", "conn-1", 0)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = calls.run(ctx, c, func(ctx context.Context, _ mcpclient.Answer) json.RawMessage {
		<-ctx.Done()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled)
	require.Eventually(t, func() bool {
		calls.mu.Lock()
		defer calls.mu.Unlock()
		return len(calls.calls) == 0 && calls.bytes == 0
	}, 5*time.Second, 10*time.Millisecond)
}

// The calls in flight are bounded in number and in the bytes they hold.
func TestToolCallsBounded(t *testing.T) {
	var byCount toolCalls
	for range maxToolCalls {
		_, err := byCount.hold("user", "conn-1", 0)
		require.NoError(t, err)
	}
	_, err := byCount.hold("user", "conn-1", 0)
	assert.Equal(t, errTooManyToolCalls, err)

	var byBytes toolCalls
	perCall := maxToolCallArguments + maxToolCallForm
	for range maxHeldToolCallBytes / perCall {
		_, err := byBytes.hold("user", "conn-1", maxToolCallArguments)
		require.NoError(t, err)
	}
	_, err = byBytes.hold("user", "conn-1", maxToolCallArguments)
	assert.Equal(t, errTooManyToolCalls, err)
}
