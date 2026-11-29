// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	api "github.com/dagucloud/dagu/v2/api/v1"
)

const (
	callPath   = "POST /connections/work/tools/send_message/call"
	answerPath = "POST /connections/work/calls/call-1/confirmation"
)

func callToolsReply(readOnly bool) api.ConnectionToolsResponse {
	return api.ConnectionToolsResponse{Servers: []api.ConnectionToolServer{{Server: "gmail", Tools: []api.ConnectionTool{
		{Name: "send_message", Annotations: &map[string]any{"readOnlyHint": readOnly}},
	}}}}
}

func confirmReply() api.ConnectionToolCallResponse {
	return api.ConnectionToolCallResponse{
		Status: api.ConnectionToolCallResponseStatusConfirm,
		Call:   new("call-1"),
		Confirmation: &api.ConnectionToolConfirmation{
			Message: "Send the draft?\x1b[2J",
			RequestedSchema: &map[string]any{
				"type":       "object",
				"properties": map[string]any{"note": map[string]any{"type": "string"}, "copies": map[string]any{"type": "integer"}},
				"required":   []any{"note"},
			},
		},
	}
}

// On a terminal, call shows the server's form without control characters,
// sends the answer, and prints the output without them either.
func TestConnectionCallConfirm(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(true),
		callPath:                      confirmReply(),
		answerPath: api.ConnectionToolCallResponse{
			Status: api.ConnectionToolCallResponseStatusDone,
			Output: &map[string]any{"content": []any{map[string]any{"type": "text", "text": "sent \x1b[31mred\x1b[0m\u009b"}}, "is_error": false},
		},
	})
	// Accept; copies answers a non-number first, then 2; note is required.
	c, out := testConnectionCLI(client, strings.NewReader("y\nmany\n2\n\nhello\n"), nil)
	c.term.interactive = true

	require.NoError(t, c.call(context.Background(), "work", "gmail", "send_message", `{"to":"ops@example.com"}`, false))

	var sent api.ConnectionToolCallRequest
	fake.body(t, callPath, &sent)
	assert.Equal(t, "gmail", *sent.Server)
	assert.Equal(t, "ops@example.com", (*sent.Arguments)["to"])
	var answer api.ConnectionToolCallAnswer
	fake.body(t, answerPath, &answer)
	assert.Equal(t, api.ConnectionToolCallAnswerActionAccept, answer.Action)
	assert.Equal(t, map[string]any{"note": "hello", "copies": float64(2)}, *answer.Content)
	printed := out.String()
	assert.Contains(t, printed, "The server asks: Send the draft?[2J")
	assert.Contains(t, printed, "answer a whole number")
	assert.Contains(t, printed, "note is required")
	assert.Contains(t, printed, `"text": "sent [31mred[0m"`)
	assert.NotContains(t, printed, "\x1b")
	assert.NotContains(t, printed, "\u009b")
	assert.NotContains(t, printed, "may change data", "a read-only tool is called without asking")
}

// Without a terminal, a tool that is not read-only needs --yes, and a
// server's form fails the call with confirmation_required after declining
// it, since --yes never answers the server.
func TestConnectionCallNoTerminal(t *testing.T) {
	t.Parallel()
	fake, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(false),
		callPath:                      confirmReply(),
		answerPath:                    api.ConnectionToolCallResponse{Status: api.ConnectionToolCallResponseStatusDone},
	})
	c, _ := testConnectionCLI(client, strings.NewReader(""), nil)

	require.ErrorContains(t, c.call(context.Background(), "work", "gmail", "send_message", "", false), "pass --yes")
	assert.NotContains(t, fake.sent(), callPath+"?workspace=ops")

	err := c.call(context.Background(), "work", "gmail", "send_message", "", true)
	require.ErrorContains(t, err, "confirmation_required")
	var answer api.ConnectionToolCallAnswer
	fake.body(t, answerPath, &answer)
	assert.Equal(t, api.ConnectionToolCallAnswerActionDecline, answer.Action)
}

// An output that holds an error is printed, and fails the command with
// its kind.
func TestConnectionCallFailure(t *testing.T) {
	t.Parallel()
	_, client := newFakeConnectionAPI(t, map[string]any{
		"GET /connections/work/tools": callToolsReply(true),
		callPath: api.ConnectionToolCallResponse{
			Status: api.ConnectionToolCallResponseStatusDone,
			Output: &map[string]any{"error": map[string]any{"kind": "auth", "message": "reconnect required"}},
		},
	})
	c, out := testConnectionCLI(client, strings.NewReader(""), nil)

	require.ErrorContains(t, c.call(context.Background(), "work", "gmail", "send_message", "", false), "auth: reconnect required")
	assert.Contains(t, out.String(), `"kind": "auth"`)
	require.ErrorContains(t, c.call(context.Background(), "work", "gmail", "send_message", "[1]", false), "--args must be one JSON object")
}
