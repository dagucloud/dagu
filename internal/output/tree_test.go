// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package output

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newTestRenderer creates a renderer with colors disabled for consistent test output.
func newTestRenderer() *Renderer {
	config := DefaultConfig()
	config.ColorEnabled = false
	return NewRenderer(config)
}

// newTestRendererWithConfig creates a renderer with custom config options.
func newTestRendererWithConfig(opts ...func(*Config)) *Renderer {
	config := DefaultConfig()
	config.ColorEnabled = false
	for _, opt := range opts {
		opt(&config)
	}
	return NewRenderer(config)
}

// createTempLogFile creates a temporary log file with the given content.
// Returns the file path and a cleanup function.
func createTempLogFile(t *testing.T, pattern, content string) (string, func()) {
	t.Helper()
	file, err := os.CreateTemp("", pattern)
	require.NoError(t, err)
	if content != "" {
		_, _ = file.WriteString(content)
	}
	_ = file.Close()
	return file.Name(), func() { _ = os.Remove(file.Name()) }
}

func TestRenderDAGStatus_BasicSuccess(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:01:00",
		Nodes: []*ir.Node{
			{
				Step:       ir.Step{Name: "step1", Command: "echo", Args: []string{"hello"}},
				Status:     ir.NodeSucceeded,
				StartedAt:  "2024-01-15 10:00:00",
				FinishedAt: "2024-01-15 10:00:30",
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "test-dag")
	require.Contains(t, output, "step1")
	require.Contains(t, output, "[succeeded]")
	require.Contains(t, output, "Result: Succeeded")
}

// How many times a repeated step ran is the main signal for a closed loop, and
// a step that used up its limit still reads as succeeded.
func TestRenderDAGStatus_RepeatCount(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		repeated  bool
		doneCount int
		want      string
	}{
		{name: "RepeatedManyTimes", repeated: true, doneCount: 5, want: "loop [succeeded] ×5\n"},
		{name: "RepeatedOnce", repeated: true, doneCount: 1, want: "loop [succeeded]\n"},
		{name: "NotRepeated", doneCount: 2, want: "loop [succeeded]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status := &ir.DAGRunStatus{
				Status: ir.Succeeded,
				Nodes: []*ir.Node{{
					Step:      ir.Step{Name: "loop"},
					Status:    ir.NodeSucceeded,
					Repeated:  tt.repeated,
					DoneCount: tt.doneCount,
				}},
			}

			output := newTestRenderer().RenderDAGStatus(&ir.DAG{Name: "test-dag"}, status)
			require.Contains(t, output, tt.want)
		})
	}
}

func TestRenderDAGStatus_BuildDecision(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "build-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "build"},
				Status: ir.NodeSucceeded,
				Build: &ir.BuildExecution{
					Decision:    "reuse",
					Reason:      "matched",
					Detail:      "recipe, inputs, and output match the committed manifest",
					ProducerRun: ir.NewDAGRunRef("build-dag", "run-1"),
				},
			},
			{
				Step:   ir.Step{Name: "publish"},
				Status: ir.NodeSkipped,
				Build: &ir.BuildExecution{
					Decision: "none",
					Reason:   "precondition_not_met",
				},
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "build: reuse (matched)")
	require.Contains(t, output, "producer: build-dag:run-1")
	require.Contains(t, output, "build: none (precondition_not_met)")
}

func TestRenderDAGStatus_FailedStep(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "failed-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Failed,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "failing-step", Command: "exit", Args: []string{"1"}},
				Status: ir.NodeFailed,
				Error:  "command exited with code 1",
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "[failed]")
	require.Contains(t, output, "error:")
	require.Contains(t, output, "command exited with code 1")
	require.Contains(t, output, "Result: Failed")
}

func TestRenderDAGStatus_MultipleSteps(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "multi-step-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "step1"}, Status: ir.NodeSucceeded},
			{Step: ir.Step{Name: "step2"}, Status: ir.NodeSucceeded},
			{Step: ir.Step{Name: "step3"}, Status: ir.NodeSucceeded},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "├─")
	require.Contains(t, output, "└─")
	require.Contains(t, output, "step1")
	require.Contains(t, output, "step2")
	require.Contains(t, output, "step3")
}

func TestRenderDAGStatus_LifecycleHandlers(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "handler-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Failed,
		OnInit: &ir.Node{
			Step:   ir.Step{Name: "onInit", Command: "exit", Args: []string{"1"}},
			Status: ir.NodeFailed,
			Error:  "init handler failed",
		},
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "step1"}, Status: ir.NodeNotStarted},
		},
		OnExit: &ir.Node{
			Step:   ir.Step{Name: "onExit"},
			Status: ir.NodeSucceeded,
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "onInit")
	require.Contains(t, output, "init handler failed")
	require.Contains(t, output, "onExit")
	assert.Less(t, strings.Index(output, "onInit"), strings.Index(output, "step1"),
		"init handler should render before the steps it precedes")
	assert.Less(t, strings.Index(output, "step1"), strings.Index(output, "onExit"),
		"exit handler should render after the steps")
}

func TestRenderDAGStatus_RunningStatus(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "running-dag"}
	status := &ir.DAGRunStatus{
		Status:    ir.Running,
		StartedAt: "2024-01-15 10:00:00",
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "running-step"}, Status: ir.NodeRunning, StartedAt: "2024-01-15 10:00:00"},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "[running]")
	require.Contains(t, output, "Running")
}

// A running step names the condition of its wait_for that is not met, and
// why the last check failed. A step that ended does not.
func TestRenderDAGStatus_StepWait(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "backup"}
	wait := &ir.StepWait{Kind: ir.WaitInternet, Reason: "dial tcp: lookup cp.cloudflare.com: no such host"}
	status := &ir.DAGRunStatus{
		Status: ir.Running,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "upload"}, Status: ir.NodeRunning, WaitingFor: wait},
			{Step: ir.Step{Name: "archive"}, Status: ir.NodeAborted, WaitingFor: &ir.StepWait{Kind: ir.WaitFile, Target: "/Volumes/nas"}},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "[running, waiting for the internet: dial tcp: lookup cp.cloudflare.com: no such host]")
	require.Contains(t, output, "[aborted]")
	require.NotContains(t, output, "/Volumes/nas")
}

func TestRenderDAGStatus_WaitingHumanTask(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "deploy"}
	status := &ir.DAGRunStatus{
		Name:   "deploy",
		Status: ir.Waiting,
		Nodes: []*ir.Node{{
			Step: ir.Step{
				ID:   "production_review",
				Name: "production_review",
				HumanTask: &ir.HumanTaskConfig{
					Prompt: "Review production",
					Form:   []byte(`{"type":"object","additionalProperties":false}`),
				},
			},
			Status: ir.NodeWaiting,
		}},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)
	assert.Contains(t, output, "step id: production_review")
	assert.Contains(t, output, "prompt: Review production")
	assert.Contains(t, output, `form: {"type":"object","additionalProperties":false}`)
}

func TestRenderDAGStatus_WaitingHumanTaskPushBack(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "deploy"}
	status := &ir.DAGRunStatus{
		Name:   "deploy",
		Status: ir.Waiting,
		Nodes: []*ir.Node{{
			Step: ir.Step{
				ID:   "review",
				Name: "review",
				HumanTask: &ir.HumanTaskConfig{
					Prompt: "Review the change",
					PushBack: &ir.HumanTaskPushBackConfig{
						RewindTo: "implement",
						Form:     []byte(`{"type":"object","additionalProperties":false}`),
					},
				},
			},
			Status:            ir.NodeWaiting,
			ApprovalIteration: 2,
		}},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)
	assert.Contains(t, output, "push back: rewind to implement")
	assert.Contains(t, output, `push-back form: {"type":"object","additionalProperties":false}`)
	assert.Contains(t, output, "push-back iteration: 2")
}

func TestRenderDAGStatus_WaitingBrowserAsk(t *testing.T) {
	t.Parallel()

	expiresAt := time.Date(2026, 9, 24, 12, 0, 0, 0, time.UTC)
	dag := &ir.DAG{Name: "login"}
	status := &ir.DAGRunStatus{
		Status: ir.Waiting,
		Nodes: []*ir.Node{{
			Step:   ir.Step{Name: "sign_in"},
			Status: ir.NodeWaiting,
			AgentSession: &ir.AgentSession{
				Provider: "browser",
				State:    ir.AgentSessionWaiting,
				Interactions: []ir.AgentInteraction{{
					ID:        "ask-1-1",
					Kind:      ir.AgentInteractionQuestion,
					Status:    ir.AgentInteractionPending,
					Questions: []ir.AgentQuestion{{Header: "Browser input", Question: "Enter the code sent to your phone"}},
					ExpiresAt: expiresAt.Format(time.RFC3339Nano),
				}},
			},
		}},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)
	assert.Contains(t, output, "question: Enter the code sent to your phone")
	assert.Contains(t, output, "expires at: "+expiresAt.Local().Format(time.RFC3339))
}

func TestRenderDAGStatus_WaitingAgentPermission(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "agent"}
	status := &ir.DAGRunStatus{
		Status: ir.Waiting,
		Nodes: []*ir.Node{{
			Step:   ir.Step{Name: "code"},
			Status: ir.NodeWaiting,
			AgentSession: &ir.AgentSession{
				Provider: "opencode",
				State:    ir.AgentSessionWaiting,
				Interactions: []ir.AgentInteraction{{
					ID:         "perm-1",
					Kind:       ir.AgentInteractionPermission,
					Status:     ir.AgentInteractionPending,
					Permission: "bash",
					Patterns:   []string{"git push", "rm -rf build"},
				}},
			},
		}},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)
	assert.Contains(t, output, "permission: bash (git push, rm -rf build)")
}

func TestRenderDAGStatus_WaitingHumanTaskPreservesResolvedPromptAndUTF8(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Name: "deploy"}
	status := &ir.DAGRunStatus{
		Status: ir.Waiting,
		Nodes: []*ir.Node{
			{
				Step: ir.Step{
					ID:        "empty_prompt",
					Name:      "empty_prompt",
					HumanTask: &ir.HumanTaskConfig{},
				},
				Status: ir.NodeWaiting,
			},
			{
				Step: ir.Step{
					ID:   "multiline",
					Name: "multiline",
					HumanTask: &ir.HumanTaskConfig{
						Prompt: "第一行\n第二行",
						Form:   []byte(`{"type":"object","description":"日本語の長い説明文を安全に折り返します"}`),
					},
				},
				Status: ir.NodeWaiting,
			},
		},
	}

	output := newTestRendererWithConfig(func(config *Config) { config.MaxWidth = 28 }).RenderDAGStatus(dag, status)
	assert.True(t, utf8.ValidString(output))
	assert.Contains(t, output, "prompt: \n")
	assert.Contains(t, output, "prompt: 第一行")
	assert.Contains(t, output, "第二行")
	assert.NotContains(t, output, "\n第二行")
}

func TestRenderDAGStatus_AbortedStatus(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "aborted-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Aborted,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:00:30",
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "aborted-step"}, Status: ir.NodeAborted},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "[aborted]")
	require.Contains(t, output, "Result: Aborted")
}

func TestRenderDAGStatus_RunError(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Name:   "test-dag",
		Status: ir.Aborted,
		Error:  "the run is incomplete, steps not completed: c",
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "Result: Aborted\nError: the run is incomplete, steps not completed: c\n")
}

func TestRenderDAGStatus_PartiallySucceededStatus(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "partial-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.PartiallySucceeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:00:30",
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "partial-step"}, Status: ir.NodePartiallySucceeded},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "[partially_succeeded]")
	require.Contains(t, output, "Result: Partially Succeeded")
}

func TestRenderDAGStatus_QueuedStatus(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "queued-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Queued,
		Nodes:  []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "Queued")
}

func TestRenderDAGStatus_NotStartedStatus(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "not-started-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.NotStarted,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "not-started-step"}, Status: ir.NodeNotStarted},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "Not Started")
}

func TestRenderDAGStatus_SkippedStep(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "skipped-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "skipped-step"}, Status: ir.NodeSkipped},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "[skipped]")
}

func TestRenderDAGStatus_WithSubRuns(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "parent-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "sub-step"},
				Status: ir.NodeSucceeded,
				SubRuns: []ir.SubDAGRun{
					{DAGRunID: "sub-run-123", Params: "param1=value1"},
				},
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "subdag:")
	require.Contains(t, output, "sub-run-123")
	require.Contains(t, output, "param1=value1")
}

func TestRenderDAGStatus_WithSubRunsNoParams(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "parent-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "sub-step"},
				Status: ir.NodeSucceeded,
				SubRuns: []ir.SubDAGRun{
					{DAGRunID: "sub-run-456"},
				},
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "sub-run-456")
}

func TestRenderDAGStatus_SubRunExpansion(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "parent-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "call-child"},
				Status: ir.NodeSucceeded,
				SubRuns: []ir.SubDAGRun{
					{DAGRunID: "sub-run-1", DAGName: "child-dag"},
				},
			},
		},
	}
	childStatus := &ir.DAGRunStatus{
		Name:   "child-dag",
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "child-step"},
				Status: ir.NodeSucceeded,
				SubRuns: []ir.SubDAGRun{
					{DAGRunID: "grand-run-1", DAGName: "grand-dag"},
				},
			},
		},
	}
	grandStatus := &ir.DAGRunStatus{
		Name:   "grand-dag",
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "grand-step"}, Status: ir.NodeSucceeded},
		},
	}
	resolver := func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
		switch sub.DAGRunID {
		case "sub-run-1":
			return childStatus, nil
		case "grand-run-1":
			return grandStatus, nil
		}
		return nil, fmt.Errorf("unknown sub-run")
	}

	output := newTestRendererWithConfig(func(c *Config) {
		c.SubRunResolver = resolver
	}).RenderDAGStatus(dag, status)

	require.Contains(t, output, "subdag: sub-run-1 (child-dag: succeeded)")
	require.Contains(t, output, "child-step")
	require.Contains(t, output, "subdag: grand-run-1 (grand-dag: succeeded)")
	require.Contains(t, output, "grand-step")
	require.NotContains(t, output, "Sub-runs not expanded")
}

func TestRenderDAGStatus_SubRunExpansionDepthCap(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "parent-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "call-child"},
				Status: ir.NodeSucceeded,
				SubRuns: []ir.SubDAGRun{
					{DAGRunID: "sub-run-1", DAGName: "child-dag"},
				},
			},
		},
	}
	childStatus := &ir.DAGRunStatus{
		Name:   "child-dag",
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "child-step"}, Status: ir.NodeSucceeded},
		},
	}

	output := newTestRendererWithConfig(func(c *Config) {
		c.MaxSubRunDepth = 0
		c.SubRunResolver = func(ir.SubDAGRun) (*ir.DAGRunStatus, error) {
			return childStatus, nil
		}
	}).RenderDAGStatus(dag, status)

	require.Contains(t, output, "subdag: sub-run-1")
	require.NotContains(t, output, "child-step")
}

func TestRenderDAGStatus_SubRunExpansionResolverError(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "parent-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "call-child"},
				Status: ir.NodeSucceeded,
				SubRuns: []ir.SubDAGRun{
					{DAGRunID: "sub-run-1", DAGName: "child-dag"},
				},
			},
		},
	}

	output := newTestRendererWithConfig(func(c *Config) {
		c.SubRunResolver = func(ir.SubDAGRun) (*ir.DAGRunStatus, error) {
			return nil, fmt.Errorf("no stored status")
		}
	}).RenderDAGStatus(dag, status)

	// The bare reference line stays when the sub-run cannot be resolved.
	require.Contains(t, output, "subdag: sub-run-1\n")
	require.Contains(t, output, "Sub-runs not expanded: 1 not loaded\n")
}

// fanOutStatus returns a run whose single step started the given sub-runs.
func fanOutStatus(subRunIDs ...string) *ir.DAGRunStatus {
	subRuns := make([]ir.SubDAGRun, 0, len(subRunIDs))
	for _, id := range subRunIDs {
		subRuns = append(subRuns, ir.SubDAGRun{DAGRunID: id, DAGName: "child-dag"})
	}
	return &ir.DAGRunStatus{
		Name:     "parent-dag",
		DAGRunID: "root-run",
		Status:   ir.Failed,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "fan-out"}, Status: ir.NodeFailed, SubRuns: subRuns},
		},
	}
}

// subRunStatus returns a sub-run status with one step named after the run.
func subRunStatus(id string, status ir.Status) *ir.DAGRunStatus {
	return &ir.DAGRunStatus{
		Name:   "child-dag",
		Status: status,
		Nodes:  []*ir.Node{{Step: ir.Step{Name: "step-of-" + id}, Status: ir.NodeSucceeded}},
	}
}

// A failed sub-run is expanded even when more succeeded sub-runs than the
// budget allows come before it, and the notice counts what was left out. A
// partially succeeded sub-run counts as failed, since some of its steps failed.
func TestRenderDAGStatus_SubRunExpansionFailedFirst(t *testing.T) {
	t.Parallel()
	for _, status := range []ir.Status{ir.Failed, ir.PartiallySucceeded} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			ids := make([]string, 0, maxExpandedSubRuns+6)
			for i := range maxExpandedSubRuns + 5 {
				ids = append(ids, fmt.Sprintf("ok-%03d", i))
			}
			ids = append(ids, "bad-run")

			output := newTestRendererWithConfig(func(c *Config) {
				c.SubRunResolver = func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
					if sub.DAGRunID == "bad-run" {
						return subRunStatus(sub.DAGRunID, status), nil
					}
					return subRunStatus(sub.DAGRunID, ir.Succeeded), nil
				}
			}).RenderDAGStatus(&ir.DAG{Name: "parent-dag"}, fanOutStatus(ids...))

			require.Contains(t, output, "subdag: bad-run (child-dag: "+status.String()+")")
			require.Contains(t, output, "step-of-bad-run")
			require.Contains(t, output, "step-of-ok-000")
			require.NotContains(t, output, fmt.Sprintf("step-of-ok-%03d", maxExpandedSubRuns))
			require.Contains(t, output, "Sub-runs not expanded: 5 not failed\n")
			require.Contains(t, output, "dagu status parent-dag --run-id root-run --sub-run-id <sub-run-id>")
		})
	}
}

func TestRenderDAGStatus_SubRunExpansionFailedBudget(t *testing.T) {
	t.Parallel()
	ids := make([]string, 0, maxExpandedFailedSubRuns+2)
	for i := range maxExpandedFailedSubRuns + 2 {
		ids = append(ids, fmt.Sprintf("bad-%03d", i))
	}

	output := newTestRendererWithConfig(func(c *Config) {
		c.SubRunResolver = func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
			return subRunStatus(sub.DAGRunID, ir.Failed), nil
		}
	}).RenderDAGStatus(&ir.DAG{Name: "parent-dag"}, fanOutStatus(ids...))

	require.Contains(t, output, "step-of-bad-000")
	require.NotContains(t, output, fmt.Sprintf("step-of-bad-%03d", maxExpandedFailedSubRuns))
	require.Contains(t, output, "Sub-runs not expanded: 2 failed\n")
}

// Sub-runs nested below the depth limit keep the reference line and are
// reported without being looked up.
func TestRenderDAGStatus_SubRunExpansionBelowDepth(t *testing.T) {
	t.Parallel()
	child := subRunStatus("child-run", ir.Succeeded)
	child.Nodes[0].SubRuns = []ir.SubDAGRun{{DAGRunID: "grand-run", DAGName: "grand-dag"}}

	output := newTestRendererWithConfig(func(c *Config) {
		c.MaxSubRunDepth = 1
		c.SubRunResolver = func(sub ir.SubDAGRun) (*ir.DAGRunStatus, error) {
			if sub.DAGRunID == "child-run" {
				return child, nil
			}
			return subRunStatus(sub.DAGRunID, ir.Succeeded), nil
		}
	}).RenderDAGStatus(&ir.DAG{Name: "parent-dag"}, fanOutStatus("child-run"))

	require.Contains(t, output, "step-of-child-run")
	require.Contains(t, output, "subdag: grand-run\n")
	require.NotContains(t, output, "step-of-grand-run")
	require.Contains(t, output, "Sub-runs not expanded: 1 below depth 1\n")
}

// Lookups are capped whether or not they succeed, and the sub-runs that were
// not loaded are reported.
func TestRenderDAGStatus_SubRunExpansionLookupCap(t *testing.T) {
	t.Parallel()
	ids := make([]string, 0, maxSubRunLookups+3)
	for i := range maxSubRunLookups + 3 {
		ids = append(ids, fmt.Sprintf("run-%04d", i))
	}

	lookups := 0
	output := newTestRendererWithConfig(func(c *Config) {
		c.SubRunResolver = func(ir.SubDAGRun) (*ir.DAGRunStatus, error) {
			lookups++
			return nil, fmt.Errorf("no stored status")
		}
	}).RenderDAGStatus(&ir.DAG{Name: "parent-dag"}, fanOutStatus(ids...))

	require.Equal(t, maxSubRunLookups, lookups)
	require.Contains(t, output, fmt.Sprintf("Sub-runs not expanded: %d not loaded\n", maxSubRunLookups+3))
}

func TestRenderDAGStatus_DisabledOutputs(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step1", Command: "echo"},
				Status: ir.NodeSucceeded,
				Stdout: "/tmp/nonexistent-stdout.log",
				Stderr: "/tmp/nonexistent-stderr.log",
			},
		},
	}

	renderer := newTestRendererWithConfig(func(c *Config) {
		c.ShowStdout = false
		c.ShowStderr = false
	})
	output := renderer.RenderDAGStatus(dag, status)

	require.NotContains(t, output, "stdout:")
	require.NotContains(t, output, "stderr:")
}

func TestRenderDAGStatus_WithActualLogFiles(t *testing.T) {
	t.Parallel()

	stdoutPath, cleanupStdout := createTempLogFile(t, "stdout-*.log", "Hello from stdout\nLine 2\n")
	defer cleanupStdout()

	stderrPath, cleanupStderr := createTempLogFile(t, "stderr-*.log", "Warning: something happened\n")
	defer cleanupStderr()

	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:00:30",
		Nodes: []*ir.Node{
			{
				Step:       ir.Step{Name: "step1", Command: "echo"},
				Status:     ir.NodeSucceeded,
				StartedAt:  "2024-01-15 10:00:00",
				FinishedAt: "2024-01-15 10:00:30",
				Stdout:     stdoutPath,
				Stderr:     stderrPath,
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "Hello from stdout")
	require.Contains(t, output, "Warning: something happened")
}

func TestRenderDAGStatus_WithTruncatedOutput(t *testing.T) {
	t.Parallel()

	tmpfile, err := os.CreateTemp("", "stdout-*.log")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tmpfile.Name()) }()
	for i := 1; i <= 100; i++ {
		_, _ = fmt.Fprintf(tmpfile, "Line %d\n", i)
	}
	_ = tmpfile.Close()

	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step1"},
				Status: ir.NodeSucceeded,
				Stdout: tmpfile.Name(),
			},
		},
	}

	renderer := newTestRendererWithConfig(func(c *Config) {
		c.MaxOutputLines = 10
	})
	output := renderer.RenderDAGStatus(dag, status)

	require.Contains(t, output, "... (90 more lines)")
	require.Contains(t, output, "Line 91")
}

func TestRenderDAGStatus_StartTimeFallback(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		startedAt string
	}{
		{name: "empty", startedAt: ""},
		{name: "dash", startedAt: "-"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag := &ir.DAG{Name: "test-dag"}
			status := &ir.DAGRunStatus{
				Status:    ir.NotStarted,
				StartedAt: tt.startedAt,
				Nodes:     []*ir.Node{},
			}

			output := newTestRenderer().RenderDAGStatus(dag, status)

			require.Contains(t, output, "dag: test-dag")
		})
	}
}

func TestRenderDAGStatus_NoDuration(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:    ir.NotStarted,
		StartedAt: "",
		Nodes:     []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.NotContains(t, output, "dag: test-dag (")
}

func TestRenderDAGStatus_InvalidTimeFormat(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "invalid-time",
		FinishedAt: "also-invalid",
		Nodes:      []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "dag: test-dag")
}

func TestReadLogFileTail_AllLines(t *testing.T) {
	t.Parallel()

	tmpfile, err := os.CreateTemp("", "test-log-*.txt")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tmpfile.Name()) }()
	for i := 1; i <= 10; i++ {
		_, _ = fmt.Fprintf(tmpfile, "Line %d\n", i)
	}
	_ = tmpfile.Close()

	lines, truncated, err := ReadLogFileTail(tmpfile.Name(), 0)
	require.NoError(t, err)
	require.Len(t, lines, 10)
	require.Equal(t, 0, truncated)
}

func TestReadLogFileTail_WithLimit(t *testing.T) {
	t.Parallel()

	tmpfile, err := os.CreateTemp("", "test-log-*.txt")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tmpfile.Name()) }()
	for i := 1; i <= 100; i++ {
		_, _ = fmt.Fprintf(tmpfile, "Line %d\n", i)
	}
	_ = tmpfile.Close()

	lines, truncated, err := ReadLogFileTail(tmpfile.Name(), 10)
	require.NoError(t, err)
	require.Len(t, lines, 10)
	require.Equal(t, 90, truncated)
	require.Equal(t, "Line 91", lines[0])
	require.Equal(t, "Line 100", lines[9])
}

func TestReadLogFileTail_NegativeLimit(t *testing.T) {
	t.Parallel()

	path, cleanup := createTempLogFile(t, "test-log-*.txt", "Line 1\nLine 2\n")
	defer cleanup()

	lines, truncated, err := ReadLogFileTail(path, -5)
	require.NoError(t, err)
	require.Len(t, lines, 2)
	require.Equal(t, 0, truncated)
}

func TestReadLogFileTail_EmptyFile(t *testing.T) {
	t.Parallel()

	path, cleanup := createTempLogFile(t, "test-log-*.txt", "")
	defer cleanup()

	lines, truncated, err := ReadLogFileTail(path, 10)
	require.NoError(t, err)
	require.Len(t, lines, 0)
	require.Equal(t, 0, truncated)
}

func TestReadLogFileTail_NonexistentFile(t *testing.T) {
	t.Parallel()

	lines, truncated, err := ReadLogFileTail("/nonexistent/path/file.log", 10)
	require.NoError(t, err)
	require.Nil(t, lines)
	require.Equal(t, 0, truncated)
}

func TestReadLogFileTail_EmptyPath(t *testing.T) {
	t.Parallel()

	lines, truncated, err := ReadLogFileTail("", 10)
	require.NoError(t, err)
	require.Nil(t, lines)
	require.Equal(t, 0, truncated)
}

func TestReadLogFileTail_BinaryContent(t *testing.T) {
	t.Parallel()

	tmpfile, err := os.CreateTemp("", "test-log-*.bin")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tmpfile.Name()) }()
	_, _ = tmpfile.Write([]byte{0x00, 0x01, 0x02, 0xFF, 0xFE})
	_ = tmpfile.Close()

	lines, _, err := ReadLogFileTail(tmpfile.Name(), 10)
	require.NoError(t, err)
	require.Len(t, lines, 1)
	require.Equal(t, "(binary data)", lines[0])
}

func TestReadLogFileTail_LargeFile(t *testing.T) {
	t.Parallel()

	tmpfile, err := os.CreateTemp("", "test-large-*.txt")
	require.NoError(t, err)
	defer func() { _ = os.Remove(tmpfile.Name()) }()
	data := make([]byte, 11*1024*1024)
	for i := range data {
		data[i] = 'x'
	}
	_, _ = tmpfile.Write(data)
	_ = tmpfile.Close()

	lines, truncated, err := ReadLogFileTail(tmpfile.Name(), 10)
	require.NoError(t, err)
	require.Equal(t, 0, truncated)
	require.Len(t, lines, 1)
	require.Equal(t, "(file too large, >10MB)", lines[0])
}

func TestStatusText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status ir.Status
		text   string
	}{
		{ir.Running, "Running"},
		{ir.Succeeded, "Succeeded"},
		{ir.Failed, "Failed"},
		{ir.Aborted, "Aborted"},
		{ir.PartiallySucceeded, "Partially Succeeded"},
		{ir.Queued, "Queued"},
		{ir.NotStarted, "Not Started"},
	}

	for _, tt := range tests {
		t.Run(tt.status.String(), func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.text, StatusText(tt.status))
		})
	}
}

func TestDefaultConfig(t *testing.T) {
	t.Parallel()
	config := DefaultConfig()

	require.True(t, config.ColorEnabled)
	require.True(t, config.ShowStdout)
	require.True(t, config.ShowStderr)
	require.Equal(t, DefaultMaxOutputLines, config.MaxOutputLines)
}

func TestRenderDAGStatus_TreeStructure(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "tree-test"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{Step: ir.Step{Name: "first_step"}, Status: ir.NodeSucceeded},
			{Step: ir.Step{Name: "last_step"}, Status: ir.NodeSucceeded},
		},
	}

	renderer := newTestRendererWithConfig(func(c *Config) {
		c.ShowStdout = false
		c.ShowStderr = false
	})
	output := renderer.RenderDAGStatus(dag, status)

	require.Contains(t, output, "├─first_step")
	require.Contains(t, output, "└─last_step")
}

func TestIsBinaryContent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		data     []byte
		expected bool
	}{
		{"empty", []byte{}, false},
		{"text", []byte("hello world"), false},
		{"with null", []byte{0x00, 'a', 'b'}, true},
		{"high non-printable", []byte{0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0a}, true},
		{"mostly text", []byte("hello\nworld\ttab"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, isBinaryContent(tt.data))
		})
	}
}

func TestRenderDAGStatus_WithMultipleCommands(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "multi-cmd-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step: ir.Step{
					Name: "multi-step",
					Commands: []ir.CommandEntry{
						{Command: "echo", Args: []string{"first"}, CmdWithArgs: "echo first"},
						{Command: "echo", Args: []string{"second"}, CmdWithArgs: "echo second"},
					},
				},
				Status: ir.NodeSucceeded,
			},
		},
	}

	renderer := newTestRendererWithConfig(func(c *Config) {
		c.ShowStdout = false
		c.ShowStderr = false
	})
	output := renderer.RenderDAGStatus(dag, status)

	require.Contains(t, output, "echo first")
	require.Contains(t, output, "echo second")
}

func TestRenderDAGStatus_WithLegacyCommand(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "legacy-cmd-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step: ir.Step{
					Name:        "legacy-step",
					CmdWithArgs: "echo hello world",
				},
				Status: ir.NodeSucceeded,
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "echo hello world")
}

func TestRenderDAGStatus_WithLegacyCommandAndArgs(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "legacy-cmd-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step: ir.Step{
					Name:    "legacy-step",
					Command: "echo",
					Args:    []string{"hello", "world"},
				},
				Status: ir.NodeSucceeded,
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "echo hello world")
}

func TestRenderDAGStatus_NoCommand(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "no-cmd-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "no-cmd-step"},
				Status: ir.NodeSucceeded,
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "no-cmd-step")
}

func TestTrimTrailingEmptyLines(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		{"no trailing", []string{"a", "b"}, []string{"a", "b"}},
		{"one trailing", []string{"a", "b", ""}, []string{"a", "b"}},
		{"multiple trailing", []string{"a", "", ""}, []string{"a"}},
		{"all empty", []string{"", "", ""}, []string{}},
		{"empty input", []string{}, []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, trimTrailingEmptyLines(tt.input))
		})
	}
}

func TestNodeStatusToStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		nodeStatus ir.NodeStatus
		expected   ir.Status
	}{
		{ir.NodeRunning, ir.Running},
		{ir.NodeRetrying, ir.Running},
		{ir.NodeSucceeded, ir.Succeeded},
		{ir.NodeFailed, ir.Failed},
		{ir.NodeAborted, ir.Aborted},
		{ir.NodePartiallySucceeded, ir.PartiallySucceeded},
		{ir.NodeWaiting, ir.Waiting},
		{ir.NodeOnHold, ir.Waiting},
		{ir.NodeRejected, ir.Rejected},
		{ir.NodeSkipped, ir.NotStarted},
		{ir.NodeNotStarted, ir.NotStarted},
		{ir.NodeStatus(999), ir.NotStarted},
	}

	for _, tt := range tests {
		t.Run(tt.nodeStatus.String(), func(t *testing.T) {
			require.Equal(t, tt.expected, nodeStatusToStatus(tt.nodeStatus))
		})
	}
}

func TestShouldShowDuration(t *testing.T) {
	t.Parallel()

	assert.True(t, shouldShowDuration(ir.NodeRunning))
	assert.True(t, shouldShowDuration(ir.NodeRetrying))
	assert.True(t, shouldShowDuration(ir.NodeSucceeded))
	assert.False(t, shouldShowDuration(ir.NodeWaiting))
	assert.False(t, shouldShowDuration(ir.NodeSkipped))
}

func TestRenderDAGStatus_UnknownStatus(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "unknown-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Status(999),
		Nodes:  []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "Result:")
}

func TestRenderDAGStatus_OnlyStdout(t *testing.T) {
	t.Parallel()

	stdoutPath, cleanup := createTempLogFile(t, "stdout-*.log", "Hello stdout\n")
	defer cleanup()

	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step1", Command: "echo"},
				Status: ir.NodeSucceeded,
				Stdout: stdoutPath,
			},
		},
	}

	renderer := newTestRendererWithConfig(func(c *Config) {
		c.ShowStdout = true
		c.ShowStderr = false
	})
	output := renderer.RenderDAGStatus(dag, status)

	require.Contains(t, output, "stdout:")
	require.NotContains(t, output, "stderr:")
}

func TestRenderDAGStatus_OnlyStderr(t *testing.T) {
	t.Parallel()

	stderrPath, cleanup := createTempLogFile(t, "stderr-*.log", "Hello stderr\n")
	defer cleanup()

	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step1", Command: "echo"},
				Status: ir.NodeSucceeded,
				Stderr: stderrPath,
			},
		},
	}

	renderer := newTestRendererWithConfig(func(c *Config) {
		c.ShowStdout = false
		c.ShowStderr = true
	})
	output := renderer.RenderDAGStatus(dag, status)

	require.NotContains(t, output, "stdout:")
	require.Contains(t, output, "stderr:")
}

func TestReadLogFileTail_PermissionDenied(t *testing.T) {
	t.Parallel()

	path, cleanup := createTempLogFile(t, "test-perm-*.txt", "test content\n")
	defer cleanup()

	if err := os.Chmod(path, 0o000); err != nil {
		t.Skip("Cannot change permissions on this system")
	}
	defer func() { _ = os.Chmod(path, 0o644) }()

	lines, truncated, err := ReadLogFileTail(path, 10)
	if err == nil {
		t.Skip("System allows reading file without read permission")
	}
	require.Nil(t, lines)
	require.Equal(t, 0, truncated)
}

func TestCalculateDuration_InvalidFinishedAt(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "invalid-time-format",
		Nodes:      []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "dag: test-dag")
}

func TestCalculateDuration_NotRunningWithDashFinishedAt(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "-",
		Nodes:      []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "dag: test-dag")
}

func TestCalculateDuration_NotRunningWithEmptyFinishedAt(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "",
		Nodes:      []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "dag: test-dag")
}

func TestRenderDAGStatus_NodeDurationWithInvalidTime(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status: ir.Succeeded,
		Nodes: []*ir.Node{
			{
				Step:       ir.Step{Name: "step1"},
				Status:     ir.NodeSucceeded,
				StartedAt:  "2024-01-15 10:00:00",
				FinishedAt: "invalid-time",
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "step1")
}

func TestRenderDAGStatus_RunningNodeCalculatesDuration(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:    ir.Running,
		StartedAt: "2024-01-15 10:00:00",
		Nodes: []*ir.Node{
			{
				Step:      ir.Step{Name: "running-step"},
				Status:    ir.NodeRunning,
				StartedAt: "2024-01-15 10:00:00",
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "running-step")
	require.Contains(t, output, "(")
}

func TestCleanLogLine_CarriageReturn(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{"no carriage return", "hello world", []string{"hello world"}},
		{"single carriage return", "first\rsecond", []string{"second"}},
		{"multiple carriage returns", "a\rb\rc\rd", []string{"d"}},
		{"curl progress bar", "  0     0    0     0    0     0      0      0 --:--:-- --:--:-- --:--:--     0\r100   123  100   123    0     0   1000      0 --:--:-- --:--:-- --:--:--  1000", []string{"100   123  100   123    0     0   1000      0 --:--:-- --:--:-- --:--:--  1000"}},
		{"empty after carriage return", "something\r", []string{"something"}},
		{"all empty segments", "\r\r\r", nil},
		{"empty line", "", nil},
		{"whitespace only", "   ", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, cleanLogLine(tt.input))
		})
	}
}

func TestCleanControlChars(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"normal text", "hello world", "hello world"},
		{"with tab", "hello\tworld", "hello\tworld"},
		{"with bell char", "hello\x07world", "helloworld"},
		{"with escape", "hello\x1bworld", "helloworld"},
		{"with backspace", "hello\x08world", "helloworld"},
		{"empty", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, cleanControlChars(tt.input))
		})
	}
}

func TestCleanErrorMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"no stderr tail", "command failed: exit status 1", "command failed: exit status 1"},
		{"with stderr tail newline prefix", "command failed: exit status 1\nrecent stderr (tail):\nsome error output", "command failed: exit status 1"},
		{"with stderr tail no newline prefix", "failed to execute: exit status 56recent stderr (tail):\nerror details", "failed to execute: exit status 56"},
		{"empty string", "", ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, cleanErrorMessage(tt.input))
		})
	}
}

func TestReadLogFileTail_WithCarriageReturns(t *testing.T) {
	t.Parallel()

	content := "  0     0    0     0    0     0      0      0 --:--:-- --:--:-- --:--:--     0\r100   123  100   123    0     0   1000      0 --:--:-- --:--:-- --:--:--  1000\nDownloaded file.txt\n"
	path, cleanup := createTempLogFile(t, "test-curl-*.txt", content)
	defer cleanup()

	lines, truncated, err := ReadLogFileTail(path, 0)
	require.NoError(t, err)
	require.Equal(t, 0, truncated)
	require.Len(t, lines, 2)
	require.Contains(t, lines[0], "100")
}

func TestRenderDAGStatus_ShowsLogFilePaths(t *testing.T) {
	t.Parallel()

	stdoutPath, cleanupStdout := createTempLogFile(t, "stdout-*.log", "Hello from stdout\n")
	defer cleanupStdout()

	stderrPath, cleanupStderr := createTempLogFile(t, "stderr-*.log", "Warning message\n")
	defer cleanupStderr()

	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:00:30",
		Nodes: []*ir.Node{
			{
				Step:       ir.Step{Name: "step1", Command: "echo"},
				Status:     ir.NodeSucceeded,
				StartedAt:  "2024-01-15 10:00:00",
				FinishedAt: "2024-01-15 10:00:30",
				Stdout:     stdoutPath,
				Stderr:     stderrPath,
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "stdout: "+stdoutPath)
	require.Contains(t, output, "stderr: "+stderrPath)
	require.Contains(t, output, "Hello from stdout")
	require.Contains(t, output, "Warning message")
}

func TestRenderDAGStatus_ShowsSchedulerLog(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:00:30",
		Log:        "/path/to/scheduler.log",
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step1"},
				Status: ir.NodeSucceeded,
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "log: /path/to/scheduler.log")
}

func TestRenderDAGStatus_NoSchedulerLogWhenEmpty(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:00:30",
		Log:        "",
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "step1"},
				Status: ir.NodeSucceeded,
			},
		},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.NotContains(t, output, "log:")
}

func TestRenderDAGStatus_SchedulerLogLastBranchWhenNoSteps(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Name: "test-dag"}
	status := &ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  "2024-01-15 10:00:00",
		FinishedAt: "2024-01-15 10:00:30",
		Log:        "/path/to/scheduler.log",
		Nodes:      []*ir.Node{},
	}

	output := newTestRenderer().RenderDAGStatus(dag, status)

	require.Contains(t, output, "└─log:")
}

func TestWrapTextMultibyteBoundary(t *testing.T) {
	t.Parallel()

	// A word wider than maxWidth is split into chunks; a byte-width cut must
	// not split a multibyte rune.
	word := strings.Repeat("界", 20)
	lines := wrapText(word, 20)
	require.NotEmpty(t, lines)
	for _, line := range lines {
		assert.True(t, utf8.ValidString(line))
	}
	assert.Equal(t, word, strings.Join(lines, ""))
}
