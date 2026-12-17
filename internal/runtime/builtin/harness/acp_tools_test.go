// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toolClient(t *testing.T, tracked bool) (*acpHarnessClient, *bytes.Buffer) {
	t.Helper()
	e := &harnessExecutor{}
	var out bytes.Buffer
	client, release := e.newACPClient(&out, false)
	t.Cleanup(release)
	client.session = "s"
	if tracked {
		client.tools = &toolTracker{}
	}
	e.acpClient = client
	return client, &out
}

func send(t *testing.T, c *acpHarnessClient, u acp.SessionUpdate) {
	t.Helper()
	require.NoError(t, c.SessionUpdate(t.Context(), acp.SessionNotification{SessionId: "s", Update: u}))
}

func TestToolTrackerKeepsOnlyAllowlistedFields(t *testing.T) {
	c, _ := toolClient(t, true)

	send(t, c, acp.StartToolCall("secret-call-id", "cat /etc/passwd",
		acp.WithStartKind(acp.ToolKindRead), acp.WithStartRawInput(map[string]any{"token": "hunter2"})))
	send(t, c, acp.UpdateToolCall("secret-call-id", acp.WithUpdateStatus(acp.ToolCallStatusInProgress)))

	got := c.tools.snapshot()
	require.Len(t, got, 1)
	assert.Equal(t, "read", got[0].Kind)
	assert.Equal(t, "in_progress", got[0].Status)
	wire, err := json.Marshal(got)
	require.NoError(t, err)
	for _, secret := range []string{"secret-call-id", "passwd", "hunter2", "cat"} {
		assert.NotContains(t, string(wire), secret)
	}
}

func TestToolTrackerSparseUnknownAndInterleavedUpdates(t *testing.T) {
	c, _ := toolClient(t, true)
	send(t, c, acp.StartToolCall("a", "A", acp.WithStartKind("bogus")))
	send(t, c, acp.StartToolCall("b", "B", acp.WithStartKind(acp.ToolKindEdit)))
	send(t, c, acp.UpdateToolCall("b", acp.WithUpdateStatus(acp.ToolCallStatusCompleted)))
	send(t, c, acp.UpdateToolCall("a", acp.WithUpdateStatus(acp.ToolCallStatusInProgress)))
	send(t, c, acp.UpdateToolCall("unknown", acp.WithUpdateStatus(acp.ToolCallStatusFailed)))
	send(t, c, acp.UpdateToolCall("a", acp.WithUpdateStatus("exotic")))

	got := c.tools.snapshot()

	require.Len(t, got, 2)
	assert.Equal(t, []string{"other", "in_progress"}, []string{got[0].Kind, got[0].Status}, "unknown kind becomes other; unsupported status is ignored")
	assert.Equal(t, []string{"edit", "completed"}, []string{got[1].Kind, got[1].Status})
	assert.NotEqual(t, got[0].ID, got[1].ID)
}

func TestToolTrackerIsBoundedAndIgnoresOtherNotifications(t *testing.T) {
	c, out := toolClient(t, true)
	for i := range ir.MaxToolProgress + 5 {
		send(t, c, acp.StartToolCall(acp.ToolCallId(fmt.Sprint(i)), "t", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	}
	send(t, c, acp.UpdatePlan(acp.PlanEntry{Content: "secret plan"}))
	send(t, c, acp.UpdateAgentThoughtText("secret thought"))

	got := c.tools.snapshot()

	assert.Len(t, got, ir.MaxToolProgress)
	assert.Empty(t, out.String(), "thoughts and plans are not assistant output")
}

func TestToolProgressIsOffWithoutA2ATriggerAndAfterTheTurn(t *testing.T) {
	c, _ := toolClient(t, false)
	send(t, c, acp.StartToolCall("a", "A", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	assert.Nil(t, c.tools)
	e := &harnessExecutor{acpClient: c}
	assert.Nil(t, e.GetToolProgress())

	tracked, _ := toolClient(t, true)
	tracked.finished = true
	send(t, tracked, acp.StartToolCall("a", "A", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	assert.Empty(t, tracked.tools.snapshot(), "updates after the turn, such as session close, are ignored")
	tracked.finished = false
	tracked.loading = true
	send(t, tracked, acp.StartToolCall("b", "B", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	assert.Empty(t, tracked.tools.snapshot(), "history replay is ignored")
}

func TestToolIDsDifferAcrossProcessesOfOneRun(t *testing.T) {
	c, _ := toolClient(t, true)
	send(t, c, acp.StartToolCall("a", "A", acp.WithStartStatus(acp.ToolCallStatusInProgress)))

	got := c.tools.snapshot()

	require.Len(t, got, 1)
	assert.Contains(t, got[0].ID, "tool-"+toolEpoch+"-", "a resumed process has another epoch, so its IDs never repeat")
}

func TestExecutorReportsNothingOnceTheAttemptEnded(t *testing.T) {
	c, _ := toolClient(t, true)
	send(t, c, acp.StartToolCall("a", "A", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	e := &harnessExecutor{acpClient: c}
	require.Len(t, e.GetToolProgress(), 1)

	e.acpClient = nil

	assert.Nil(t, e.GetToolProgress())
}
