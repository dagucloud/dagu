// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// codexTurnBody returns the body of a Responses request of codex whose turn
// metadata names kind.
func codexTurnBody(t *testing.T, kind string) string {
	t.Helper()
	metadata, err := json.Marshal(map[string]any{"turn_id": "t-1", "request_kind": kind})
	require.NoError(t, err)
	body, err := json.Marshal(map[string]any{
		"model": "gpt-5", "stream": true,
		"client_metadata": map[string]string{"session_id": "s-1", "x-codex-turn-metadata": string(metadata)},
	})
	require.NoError(t, err)
	return string(body)
}

// codex has no limit of turns of its own: with max_tool_iterations, the relay
// of the attempt passes that many model turns of the CLI, and a request that
// is not a turn, and refuses the next turn. The attempt then fails with the
// kind error and the reason max_tool_iterations, also when the CLI reported
// turn.failed (Spec 091, "The provider codex").
func TestAgentRunCodexTurnLimit(t *testing.T) {
	t.Parallel()
	turns := 1
	run := newCodexAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review.", MaxToolIterations: &turns}, nil)
	env, done := run.start(t, run.ctx)
	baseURL := codexBaseURL.FindStringSubmatch(run.file(t, "args"))[1]
	for _, tc := range []struct {
		kind   string
		status int
	}{
		{"turn", http.StatusOK}, {"compaction", http.StatusOK}, {"turn", http.StatusBadRequest},
	} {
		req, err := http.NewRequest(http.MethodPost, baseURL+"/responses", strings.NewReader(codexTurnBody(t, tc.kind)))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+env["MODEL_RELAY_API_KEY"])
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, tc.status, resp.StatusCode, tc.kind)
	}
	run.finish(t, `{"type":"turn.started"}`+"\n"+
		`{"type":"turn.failed","error":{"message":"unexpected status 400 Bad Request"}}`, "1")

	agentErr, ok := executor.AsAgentError(<-done)
	require.True(t, ok)
	assert.Equal(t, ir.AgentKindError, agentErr.Kind)
	assert.Equal(t, "max_tool_iterations", agentErr.Reason)
	assert.Equal(t, 1, run.exec.(executor.ExitCoder).ExitCode())
	assert.Contains(t, run.stderr.String(), "model request POST /responses: max_tool_iterations: the attempt reached its limit of 1 model turns")
}
