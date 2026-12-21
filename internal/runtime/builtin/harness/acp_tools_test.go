// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	acp "github.com/coder/acp-go-sdk"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toolClient returns a client of session "s" that tracks tool calls.
func toolClient(t *testing.T) (*acpHarnessClient, *bytes.Buffer) {
	t.Helper()
	e := &harnessExecutor{}
	var out bytes.Buffer
	client, release := e.newACPClient(&out, false)
	t.Cleanup(release)
	client.session = "s"
	client.tools = &toolTracker{}
	return client, &out
}

func send(t *testing.T, c *acpHarnessClient, u acp.SessionUpdate) {
	t.Helper()
	require.NoError(t, c.SessionUpdate(t.Context(), acp.SessionNotification{SessionId: "s", Update: u}))
}

func TestToolTrackerKeepsOnlyAllowlistedFields(t *testing.T) {
	c, _ := toolClient(t)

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
	c, _ := toolClient(t)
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
	c, out := toolClient(t)
	for i := range ir.MaxToolProgress + 5 {
		send(t, c, acp.StartToolCall(acp.ToolCallId(fmt.Sprint(i)), "t", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	}
	send(t, c, acp.UpdatePlan(acp.PlanEntry{Content: "secret plan"}))
	send(t, c, acp.UpdateAgentThoughtText("secret thought"))

	got := c.tools.snapshot()

	assert.Len(t, got, ir.MaxToolProgress)
	assert.Empty(t, out.String(), "thoughts and plans are not assistant output")
}

func TestToolTrackerIgnoresUpdatesAfterTheTurnAndReplay(t *testing.T) {
	tracked, _ := toolClient(t)
	tracked.finished = true
	send(t, tracked, acp.StartToolCall("a", "A", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	assert.Empty(t, tracked.tools.snapshot(), "updates after the turn, such as session close, are ignored")
	tracked.finished = false
	tracked.loading = true
	send(t, tracked, acp.StartToolCall("b", "B", acp.WithStartStatus(acp.ToolCallStatusInProgress)))
	assert.Empty(t, tracked.tools.snapshot(), "history replay is ignored")
}

func TestToolIDsDifferAcrossProcessesOfOneRun(t *testing.T) {
	c, _ := toolClient(t)
	send(t, c, acp.StartToolCall("a", "A", acp.WithStartStatus(acp.ToolCallStatusInProgress)))

	got := c.tools.snapshot()

	require.Len(t, got, 1)
	assert.Contains(t, got[0].ID, "tool-"+toolEpoch+"-", "a resumed process has another epoch, so its IDs never repeat")
}

// TestACPToolProgress runs an ACP step whose agent holds a tool call open
// until the first progress report has been read. Only an A2A run reports the
// call, with nothing of it but a known kind and status, and no step reports
// one once its attempt has ended.
func TestACPToolProgress(t *testing.T) {
	t.Parallel()
	for name, contextID := range map[string]string{"a2a": "ctx-1", "other": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			binary, err := os.Executable()
			require.NoError(t, err)
			dag := &ir.DAG{Name: "harness-test", WorkingDir: t.TempDir(), Harnesses: ir.HarnessDefinitions{"agent": {
				Protocol: "acp", Binary: binary, PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", "tool"},
			}}}
			step := ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
			ctx := runtime.NewContext(context.Background(), dag, "run-1", "", runtime.WithA2AContextID(contextID))
			ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
			exec, err := newHarness(ctx, step)
			require.NoError(t, err)
			harness := exec.(*harnessExecutor)
			var live []ir.ToolProgress
			var once sync.Once
			harness.SetProgressCallback(func() {
				once.Do(func() {
					live = harness.GetToolProgress()
					_ = os.WriteFile(filepath.Join(harness.workDir, "released"), nil, 0o600)
				})
			})

			require.NoError(t, exec.Run(ctx))

			assert.Nil(t, harness.GetToolProgress(), "nothing once the attempt has ended")
			if contextID == "" {
				assert.Nil(t, live, "only an A2A run records its tool calls")
				return
			}
			require.Len(t, live, 1)
			assert.Equal(t, "read", live[0].Kind)
			assert.Equal(t, "in_progress", live[0].Status)
			wire, err := json.Marshal(live)
			require.NoError(t, err)
			for _, agentValue := range []string{"agent-call-id", "agent-title", "agent-input"} {
				assert.NotContains(t, string(wire), agentValue)
			}
		})
	}
}
