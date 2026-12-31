// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/noderuns"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/stretchr/testify/require"
)

// helper to count total dependencies in a plan
func totalDeps(p *runtime.Plan) int {
	c := 0
	for _, node := range p.Nodes() {
		c += len(p.Dependents(node.ID()))
	}
	return c
}

// helper to quickly make a Node
func makeNode(name string, status ir.NodeStatus, depends ...string) *runtime.Node {
	return runtime.NodeWithData(runtime.NodeData{
		Step:  ir.Step{Name: name, Depends: depends},
		State: runtime.NodeState{Status: status},
	})
}

func TestPlan_Cyclic(t *testing.T) {
	step1 := ir.Step{Name: "1", Depends: []string{"2"}}
	step2 := ir.Step{Name: "2", Depends: []string{"1"}}
	_, err := runtime.NewPlan(step1, step2)
	require.Error(t, err)
	require.ErrorIs(t, err, runtime.ErrCyclicPlan)
}

func TestPlan_NodeByName(t *testing.T) {
	steps := []ir.Step{{Name: "a"}, {Name: "b", Depends: []string{"a"}}}
	p, err := runtime.NewPlan(steps...)
	require.NoError(t, err)
	require.NotNil(t, p.GetNodeByName("a"))
	require.NotNil(t, p.GetNodeByName("b"))
	require.Nil(t, p.GetNodeByName("c"))
}

func TestPlan_ExplicitDependencyRemainsExplicit(t *testing.T) {
	t.Parallel()

	plan, err := runtime.NewPlan(
		ir.Step{Name: "producer"},
		ir.Step{Name: "consumer", Depends: []string{"producer"}},
	)
	require.NoError(t, err)
	require.NoError(t, plan.AddInferredDependency("producer", "consumer"))

	producer := plan.GetNodeByName("producer")
	consumer := plan.GetNodeByName("consumer")
	require.False(t, plan.IsInferredDependency(producer.ID(), consumer.ID()))
}

func TestPlan_DependencyStructures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		steps             []ir.Step
		wantTotalDeps     int
		wantOutgoingCount int // nodes with dependents
		wantIncomingCount int // nodes with dependencies
	}{
		{
			name: "basic",
			steps: []ir.Step{
				{Name: "step1", Commands: []ir.CommandEntry{{Command: "echo", Args: []string{"1"}}}},
				{Name: "step2", Commands: []ir.CommandEntry{{Command: "echo", Args: []string{"2"}}}, Depends: []string{"step1"}},
				{Name: "step3", Commands: []ir.CommandEntry{{Command: "echo", Args: []string{"3"}}}, Depends: []string{"step2", "step1"}},
			},
			wantTotalDeps:     3, // 1->2,1->3,2->3
			wantOutgoingCount: 2, // step1 (has 2,3), step2 (has 3)
			wantIncomingCount: 2, // step2 (has 1), step3 (has 1,2)
		},
		{
			name: "single chain",
			steps: []ir.Step{
				{Name: "download"},
				{Name: "process", Depends: []string{"download"}},
				{Name: "cleanup", Depends: []string{"process"}},
			},
			wantTotalDeps:     2,
			wantOutgoingCount: 2,
			wantIncomingCount: 2,
		},
		{
			name: "fan in/out",
			steps: []ir.Step{
				{Name: "download"},
				{Name: "extract"},
				{Name: "process", Depends: []string{"download", "extract"}},
				{Name: "cleanup", Depends: []string{"process"}},
			},
			wantTotalDeps:     3, // dl->process, extract->process, process->cleanup
			wantOutgoingCount: 3, // download, extract, process
			wantIncomingCount: 2, // process, cleanup
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := runtime.NewPlan(tt.steps...)
			require.NoError(t, err)
			require.Equal(t, tt.wantTotalDeps, totalDeps(p))

			outgoing := 0
			incoming := 0
			for _, n := range p.Nodes() {
				if len(p.Dependents(n.ID())) > 0 {
					outgoing++
				}
				if len(p.Dependencies(n.ID())) > 0 {
					incoming++
				}
			}

			require.Equal(t, tt.wantOutgoingCount, outgoing)
			require.Equal(t, tt.wantIncomingCount, incoming)
		})
	}
}

func TestRetryPlan(t *testing.T) {
	ctx := context.Background()
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "1"}, {Name: "2", Depends: []string{"1"}}, {Name: "3", Depends: []string{"2"}},
		{Name: "4"}, {Name: "5", Depends: []string{"4"}}, {Name: "6", Depends: []string{"5"}}, {Name: "7", Depends: []string{"6"}},
		{Name: "8"},
		{Name: "9"}, {Name: "10", Depends: []string{"9"}},
		{Name: "11"}, {Name: "12", Depends: []string{"11"}},
	}}
	nodes := []*runtime.Node{
		makeNode("1", ir.NodeSucceeded),
		makeNode("2", ir.NodeFailed, "1"),
		makeNode("3", ir.NodeAborted, "2"),
		makeNode("4", ir.NodeSkipped),
		makeNode("5", ir.NodeFailed, "4"),
		makeNode("6", ir.NodeSucceeded, "5"),
		makeNode("7", ir.NodeSkipped, "6"),
		makeNode("8", ir.NodeSkipped),
		makeNode("9", ir.NodePartiallySucceeded),
		makeNode("10", ir.NodeSucceeded, "9"),
		makeNode("11", ir.NodeSucceeded),
		makeNode("12", ir.NodeSucceeded, "11"),
	}
	p, err := runtime.CreateRetryPlan(ctx, dag, nodes...)
	require.NoError(t, err)
	require.NotNil(t, p)
	// expectations based on failed, partially succeeded, and aborted states triggering retry propagation
	require.Equal(t, ir.NodeSucceeded, nodes[0].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[1].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[2].State().Status)
	require.Equal(t, ir.NodeSkipped, nodes[3].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[4].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[5].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[6].State().Status)
	require.Equal(t, ir.NodeSkipped, nodes[7].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[8].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[9].State().Status)
	require.Equal(t, ir.NodeSucceeded, nodes[10].State().Status)
	require.Equal(t, ir.NodeSucceeded, nodes[11].State().Status)
}

// A run is retried only after it stopped, so a node it records as running
// never finished, as when its process died, and runs again.
func TestRetryPlanRunningNode(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "start"}, {Name: "gate", Depends: []string{"start"}}, {Name: "mark", Depends: []string{"gate"}},
	}}
	nodes := []*runtime.Node{
		makeNode("start", ir.NodeSucceeded),
		makeNode("gate", ir.NodeRunning, "start"),
		makeNode("mark", ir.NodeNotStarted, "gate"),
	}
	_, err := runtime.CreateRetryPlan(context.Background(), dag, nodes...)
	require.NoError(t, err)
	require.Equal(t, ir.NodeSucceeded, nodes[0].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[1].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[2].State().Status)
}

// Checkpoint resume preserves partial work, human completion, and approval
// inputs, while leaving downstream work eligible and explicit retry behavior unchanged.
func TestRetryPlanResume(t *testing.T) {
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "partial"},
		{Name: "review", Depends: []string{"partial"}, HumanTask: &ir.HumanTaskConfig{Prompt: "Review"}},
		{Name: "approve", Depends: []string{"partial"}, Approval: &ir.ApprovalConfig{}},
		{Name: "after", Depends: []string{"review", "approve"}},
		{Name: "independent"},
		{Name: "failed"},
		{Name: "blocked", Depends: []string{"failed"}},
		{Name: "rejected"},
		{Name: "interrupted"},
	}}
	partial := makeNode("partial", ir.NodePartiallySucceeded)
	review := runtime.NodeWithData(runtime.NodeData{
		Step:  ir.Step{Name: "review", Depends: []string{"partial"}, HumanTask: &ir.HumanTaskConfig{Prompt: "Review"}},
		State: runtime.NodeState{Status: ir.NodeSucceeded, HumanTaskInput: []byte(`{}`)},
	})
	approve := runtime.NodeWithData(runtime.NodeData{
		Step: ir.Step{Name: "approve", Depends: []string{"partial"}, Approval: &ir.ApprovalConfig{}},
		State: runtime.NodeState{
			Status:         ir.NodeSucceeded,
			ApprovalInputs: map[string]string{"environment": "production"},
		},
	})
	after := makeNode("after", ir.NodeNotStarted, "review", "approve")
	independent := makeNode("independent", ir.NodeSucceeded)

	// Only a retry runs these again.
	failed := makeNode("failed", ir.NodeFailed)
	blocked := makeNode("blocked", ir.NodeAborted, "failed")
	rejected := makeNode("rejected", ir.NodeRejected)
	// Its process died before the run's status was repaired.
	interrupted := makeNode("interrupted", ir.NodeRunning)

	plan, err := runtime.CreateRetryPlanWithOptions(context.Background(), dag, runtime.RetryPlanOptions{Resume: true},
		partial, review, approve, after, independent, failed, blocked, rejected, interrupted)
	require.NoError(t, err)
	require.Equal(t, ir.NodeFailed, failed.State().Status)
	require.Equal(t, ir.NodeAborted, blocked.State().Status)
	require.Equal(t, ir.NodeRejected, rejected.State().Status)
	require.Equal(t, ir.NodeNotStarted, interrupted.State().Status)
	require.Equal(t, ir.NodePartiallySucceeded, partial.State().Status)
	require.Equal(t, ir.NodeSucceeded, review.State().Status)
	require.Equal(t, map[string]string{"environment": "production"}, plan.GetNodeByName("approve").State().ApprovalInputs)
	require.Equal(t, ir.NodeNotStarted, after.State().Status)
	require.Equal(t, ir.NodeSucceeded, independent.State().Status)
}

func TestRetryPlanWithRejectedNode(t *testing.T) {
	ctx := context.Background()
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "1"}, {Name: "2", Depends: []string{"1"}}, {Name: "3", Depends: []string{"2"}},
	}}

	// Create rejected node with metadata
	rejectedNode := runtime.NodeWithData(runtime.NodeData{
		Step: ir.Step{Name: "2", Depends: []string{"1"}},
		State: runtime.NodeState{
			Status:          ir.NodeRejected,
			RejectedAt:      "2024-01-15T10:00:00Z",
			RejectedBy:      "test-user",
			RejectedByID:    "user-1",
			RejectionReason: "test reason",
		},
	})

	nodes := []*runtime.Node{
		makeNode("1", ir.NodeSucceeded),
		rejectedNode,
		makeNode("3", ir.NodeAborted, "2"),
	}
	p, err := runtime.CreateRetryPlan(ctx, dag, nodes...)
	require.NoError(t, err)
	require.NotNil(t, p)

	// Rejected node should be cleared and retried
	require.Equal(t, ir.NodeSucceeded, nodes[0].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[1].State().Status)
	require.Equal(t, ir.NodeNotStarted, nodes[2].State().Status)

	// Rejection metadata should be cleared
	require.Empty(t, rejectedNode.State().RejectedAt)
	require.Empty(t, rejectedNode.State().RejectedBy)
	require.Empty(t, rejectedNode.State().RejectedByID)
	require.Empty(t, rejectedNode.State().RejectionReason)
}

func TestRetryPlan_RebindsStepsFromRestoredDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "approve"},
		{
			Name:    "container-step",
			Depends: []string{"approve"},
			Env:     []string{"STEP_ENV=from-step"},
			Container: &ir.Container{
				Image: "alpine:3",
				Env:   []string{"CONTAINER_ENV=from-container"},
			},
		},
	}}
	nodes := []*runtime.Node{
		makeNode("approve", ir.NodeSucceeded),
		runtime.NodeWithData(runtime.NodeData{
			Step: ir.Step{
				Name:    "container-step",
				Depends: []string{"approve"},
				Container: &ir.Container{
					Image: "alpine:3",
				},
			},
			State: runtime.NodeState{Status: ir.NodeNotStarted},
		}),
	}

	p, err := runtime.CreateRetryPlan(ctx, dag, nodes...)
	require.NoError(t, err)
	require.NotNil(t, p)

	rebound := nodes[1].Step()
	require.Equal(t, ir.NodeNotStarted, nodes[1].State().Status)
	require.Equal(t, []string{"STEP_ENV=from-step"}, rebound.Env)
	require.NotNil(t, rebound.Container)
	require.Equal(t, []string{"CONTAINER_ENV=from-container"}, rebound.Container.Env)
}

// Opened human tasks keep the prompt and artifacts resolved when they opened;
// the restored DAG step only holds the unresolved templates.
func TestRetryPlan_KeepsOpenedHumanTaskSnapshot(t *testing.T) {
	t.Parallel()

	template := &ir.HumanTaskConfig{
		Prompt:    "Review ${params.target}",
		Artifacts: []string{"reports/${params.target}.md"},
	}
	resolved := &ir.HumanTaskConfig{
		Prompt:    "Review production",
		Artifacts: []string{"reports/production.md"},
	}
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "waiting", HumanTask: template},
		{Name: "completed", HumanTask: template},
	}}
	waiting := runtime.NodeWithData(runtime.NodeData{
		Step:  ir.Step{Name: "waiting", HumanTask: resolved},
		State: runtime.NodeState{Status: ir.NodeWaiting},
	})
	completed := runtime.NodeWithData(runtime.NodeData{
		Step: ir.Step{Name: "completed", HumanTask: resolved},
		State: runtime.NodeState{
			Status:         ir.NodeSucceeded,
			HumanTaskInput: []byte(`{}`),
		},
	})

	_, err := runtime.CreateRetryPlan(context.Background(), dag, waiting, completed)
	require.NoError(t, err)

	require.Equal(t, ir.NodeWaiting, waiting.State().Status)
	require.Equal(t, resolved, waiting.Step().HumanTask)
	require.Equal(t, resolved, completed.Step().HumanTask)
}

// A resume re-runs failed steps and everything after them. Steps reset that
// way stay in the same push-back cycle, so they keep its iteration, feedback,
// history, and previous stdout.
func TestRetryPlan_KeepsPushBackContext(t *testing.T) {
	t.Parallel()

	pushBack := runtime.NodeState{
		ApprovalIteration:      1,
		PushBackInputs:         map[string]string{"feedback": "add tests"},
		PushBackHistory:        []ir.PushBackEntry{{Iteration: 1, By: "alice", Inputs: map[string]string{"feedback": "add tests"}}},
		PushBackPreviousStdout: "/logs/review.out",
	}
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "implement"},
		{Name: "lint"},
		{Name: "review", Depends: []string{"implement", "lint"}},
	}}
	failedState := pushBack
	failedState.Status = ir.NodeFailed
	implement := runtime.NodeWithData(runtime.NodeData{Step: ir.Step{Name: "implement"}, State: failedState})
	resetState := pushBack
	resetState.Status = ir.NodeNotStarted
	review := runtime.NodeWithData(runtime.NodeData{
		Step:  ir.Step{Name: "review", Depends: []string{"implement", "lint"}},
		State: resetState,
	})

	_, err := runtime.CreateRetryPlan(context.Background(), dag, implement, makeNode("lint", ir.NodeFailed), review)
	require.NoError(t, err)

	for _, node := range []*runtime.Node{implement, review} {
		state := node.State()
		require.Equal(t, ir.NodeNotStarted, state.Status, node.Name())
		require.Equal(t, pushBack.ApprovalIteration, state.ApprovalIteration, node.Name())
		require.Equal(t, pushBack.PushBackInputs, state.PushBackInputs, node.Name())
		require.Equal(t, pushBack.PushBackHistory, state.PushBackHistory, node.Name())
		require.Equal(t, pushBack.PushBackPreviousStdout, state.PushBackPreviousStdout, node.Name())
	}
}

func TestStepRetryPlan_KeepsPushBackContext(t *testing.T) {
	t.Parallel()

	state := runtime.NodeState{
		Status:            ir.NodeSucceeded,
		ApprovalIteration: 2,
		PushBackInputs:    map[string]string{"feedback": "rename it"},
		PushBackHistory:   []ir.PushBackEntry{{Iteration: 2, Inputs: map[string]string{"feedback": "rename it"}}},
	}
	dag := &ir.DAG{Steps: []ir.Step{{Name: "implement"}}}
	implement := runtime.NodeWithData(runtime.NodeData{Step: ir.Step{Name: "implement"}, State: state})

	_, err := runtime.CreateStepRetryPlan(dag, []*runtime.Node{implement}, "implement")
	require.NoError(t, err)

	retried := implement.State()
	require.Equal(t, ir.NodeNotStarted, retried.Status)
	require.Equal(t, 2, retried.ApprovalIteration)
	require.Equal(t, state.PushBackInputs, retried.PushBackInputs)
	require.Equal(t, state.PushBackHistory, retried.PushBackHistory)
}

// Only the retry of a held step itself removes its hold.
func TestRetryKeepsHolds(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{Steps: []ir.Step{{Name: "A"}, {Name: "B", Depends: []string{"A"}}, {Name: "C", Depends: []string{"B"}}}}
	for step, want := range map[string][]string{"": {"B", "C"}, "A": {"B", "C"}, "B": {"C"}} {
		held := runtime.NodeState{Status: ir.NodeAborted, Hold: &ir.StepHold{By: "alice"}}
		nodes := []*runtime.Node{
			runtime.NodeWithData(runtime.NodeData{Step: dag.Steps[0], State: runtime.NodeState{Status: ir.NodeFailed}}),
			runtime.NodeWithData(runtime.NodeData{Step: dag.Steps[1], State: held}),
			runtime.NodeWithData(runtime.NodeData{Step: dag.Steps[2], State: held}),
		}
		var err error
		if step == "" {
			_, err = runtime.CreateRetryPlan(t.Context(), dag, nodes...)
		} else {
			_, err = runtime.CreateStepRetryPlanWithOptions(dag, nodes, step, runtime.StepRetryPlanOptions{IncludeDownstream: true})
		}
		require.NoError(t, err)
		var got []string
		for _, node := range nodes {
			if node.State().Hold != nil {
				got = append(got, node.Name())
			}
		}
		require.Equal(t, want, got, "retry of %q", step)
	}
}

func TestRetryPlan_ResetHumanTaskUsesTemplate(t *testing.T) {
	t.Parallel()

	template := &ir.HumanTaskConfig{Prompt: "Review ${params.target}"}
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "build"},
		{Name: "review", Depends: []string{"build"}, HumanTask: template},
	}}
	review := runtime.NodeWithData(runtime.NodeData{
		Step: ir.Step{
			Name:      "review",
			Depends:   []string{"build"},
			HumanTask: &ir.HumanTaskConfig{Prompt: "Review production"},
		},
		State: runtime.NodeState{Status: ir.NodeWaiting},
	})

	_, err := runtime.CreateRetryPlan(context.Background(), dag, makeNode("build", ir.NodeFailed), review)
	require.NoError(t, err)

	require.Equal(t, ir.NodeNotStarted, review.State().Status)
	require.Equal(t, template, review.Step().HumanTask)
}

// A downstream step retry reopens completed human tasks from the template so
// they resolve again; tasks outside the selection keep their snapshot.
func TestStepRetryPlan_DownstreamReopensHumanTaskFromTemplate(t *testing.T) {
	t.Parallel()

	template := &ir.HumanTaskConfig{
		Prompt:    "Review ${params.target}",
		Artifacts: []string{"reports/${params.target}.md"},
	}
	resolved := &ir.HumanTaskConfig{
		Prompt:    "Review production",
		Artifacts: []string{"reports/production.md"},
	}
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "build"},
		{Name: "review", Depends: []string{"build"}, HumanTask: template},
		{Name: "audit", HumanTask: template},
	}}
	completed := runtime.NodeState{Status: ir.NodeSucceeded, HumanTaskInput: []byte(`{}`)}
	review := runtime.NodeWithData(runtime.NodeData{
		Step:  ir.Step{Name: "review", Depends: []string{"build"}, HumanTask: resolved},
		State: completed,
	})
	audit := runtime.NodeWithData(runtime.NodeData{
		Step:  ir.Step{Name: "audit", HumanTask: resolved},
		State: completed,
	})
	nodes := []*runtime.Node{makeNode("build", ir.NodeSucceeded), review, audit}

	_, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, "build", runtime.StepRetryPlanOptions{
		IncludeDownstream: true,
	})
	require.NoError(t, err)

	require.Equal(t, ir.NodeNotStarted, review.State().Status)
	require.Equal(t, template, review.Step().HumanTask)
	require.Equal(t, ir.NodeSucceeded, audit.State().Status)
	require.Equal(t, resolved, audit.Step().HumanTask)
}

func TestStepRetryPlan_RebindsStepsFromRestoredDAG(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Steps: []ir.Step{
		{
			Name: "container-step",
			Env:  []string{"STEP_ENV=from-step"},
			Container: &ir.Container{
				Image: "alpine:3",
				Env:   []string{"CONTAINER_ENV=from-container"},
			},
		},
	}}
	nodes := []*runtime.Node{
		runtime.NodeWithData(runtime.NodeData{
			Step: ir.Step{
				Name: "container-step",
				Container: &ir.Container{
					Image: "alpine:3",
				},
			},
			State: runtime.NodeState{Status: ir.NodeSucceeded},
		}),
	}

	p, err := runtime.CreateStepRetryPlan(dag, nodes, "container-step")
	require.NoError(t, err)
	require.NotNil(t, p)

	rebound := nodes[0].Step()
	require.Equal(t, ir.NodeNotStarted, nodes[0].State().Status)
	require.Equal(t, []string{"STEP_ENV=from-step"}, rebound.Env)
	require.NotNil(t, rebound.Container)
	require.Equal(t, []string{"CONTAINER_ENV=from-container"}, rebound.Container.Env)
}

func TestRetryPlan_ReplacesPersistedRuntimeMutatedStepSnapshot(t *testing.T) {
	t.Parallel()

	sourceStep := ir.Step{
		Name:   "target",
		Dir:    "${STEP_DIR}",
		Script: "echo source",
		Commands: []ir.CommandEntry{
			{Command: "echo", Args: []string{"source"}, CmdWithArgs: "echo source"},
		},
		Stdout: "/source/stdout",
		Stderr: "/source/stderr",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "command",
			Config: map[string]any{
				"shell": "bash",
			},
		},
		RetryPolicy: ir.RetryPolicy{
			LimitStr:       "${RETRY_LIMIT}",
			IntervalSecStr: "${RETRY_INTERVAL}",
		},
		RepeatPolicy: ir.RepeatPolicy{
			RepeatMode:  ir.RepeatModeUntil,
			LimitStr:    "${REPEAT_LIMIT}",
			IntervalStr: "${REPEAT_INTERVAL}",
		},
	}
	dag := &ir.DAG{
		Steps: []ir.Step{sourceStep},
	}
	node := runtime.NodeWithData(runtime.NodeData{
		Step: ir.Step{
			Name:   "target",
			Dir:    "/stale/effective/work/dir",
			Script: "echo evaluated",
			Commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"evaluated"}, CmdWithArgs: "echo evaluated"},
			},
			Stdout: "/stale/stdout",
			Stderr: "/stale/stderr",
			ExecutorConfig: ir.ExecutorConfig{
				Type: "command",
				Config: map[string]any{
					"shell": "sh",
				},
			},
			RetryPolicy: ir.RetryPolicy{
				Limit:    3,
				Interval: time.Second,
			},
			RepeatPolicy: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
				Limit:      4,
				Interval:   time.Second,
			},
		},
		State: runtime.NodeState{
			Status:     ir.NodeFailed,
			WorkingDir: "/stale/effective/work/dir",
		},
	})

	plan, err := runtime.CreateRetryPlan(context.Background(), dag, node)
	require.NoError(t, err)

	target := plan.GetNodeByName("target")
	require.NotNil(t, target)
	require.Equal(t, sourceStep, target.Step())
	require.Equal(t, ir.NodeNotStarted, target.State().Status)
	require.Empty(t, target.State().WorkingDir)
}

func TestStepRetryPlan(t *testing.T) {
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "1"}, {Name: "2", Depends: []string{"1"}}, {Name: "3", Depends: []string{"2"}},
		{Name: "4"}, {Name: "5", Depends: []string{"4"}}, {Name: "6", Depends: []string{"5"}}, {Name: "7", Depends: []string{"6"}},
	}}
	baseNodes := []*runtime.Node{
		makeNode("1", ir.NodeSucceeded),
		makeNode("2", ir.NodeFailed, "1"),
		makeNode("3", ir.NodeAborted, "2"),
		makeNode("4", ir.NodeSkipped),
		makeNode("5", ir.NodeFailed, "4"),
		makeNode("6", ir.NodeSucceeded, "5"),
		makeNode("7", ir.NodeSkipped, "6"),
	}
	tests := []struct {
		name       string
		step       string
		wantStatus map[string]ir.NodeStatus
	}{
		{
			name: "retry failed step",
			step: "2",
			wantStatus: map[string]ir.NodeStatus{
				"1": ir.NodeSucceeded,
				"2": ir.NodeNotStarted,
				"3": ir.NodeAborted,
				"4": ir.NodeSkipped,
				"5": ir.NodeFailed,
				"6": ir.NodeSucceeded,
				"7": ir.NodeSkipped,
			},
		},
		{
			name: "retry succeeded first",
			step: "1",
			wantStatus: map[string]ir.NodeStatus{
				"1": ir.NodeNotStarted,
				"2": ir.NodeFailed,
				"3": ir.NodeAborted,
				"4": ir.NodeSkipped,
				"5": ir.NodeFailed,
				"6": ir.NodeSucceeded,
				"7": ir.NodeSkipped,
			},
		},
		{
			name: "retry succeeded middle",
			step: "6",
			wantStatus: map[string]ir.NodeStatus{
				"1": ir.NodeSucceeded,
				"2": ir.NodeFailed,
				"3": ir.NodeAborted,
				"4": ir.NodeSkipped,
				"5": ir.NodeFailed,
				"6": ir.NodeNotStarted,
				"7": ir.NodeSkipped,
			},
		},
		{
			name: "retry succeeded last",
			step: "7",
			wantStatus: map[string]ir.NodeStatus{
				"1": ir.NodeSucceeded,
				"2": ir.NodeFailed,
				"3": ir.NodeAborted,
				"4": ir.NodeSkipped,
				"5": ir.NodeFailed,
				"6": ir.NodeSucceeded,
				"7": ir.NodeNotStarted,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// deep copy nodes (statuses) for isolation
			nodes := make([]*runtime.Node, 0, len(baseNodes))
			for _, n := range baseNodes {
				nodes = append(nodes, makeNode(n.Name(), n.State().Status, n.Step().Depends...))
			}
			p, err := runtime.CreateStepRetryPlan(dag, nodes, tt.step)
			require.NoError(t, err)
			require.NotNil(t, p)
			for _, n := range nodes {
				require.Equal(t, tt.wantStatus[n.Name()], n.State().Status, "status mismatch for %s", n.Name())
			}
		})
	}
}

func TestStepRetryPlan_IncludeDownstream(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "A"},
		{Name: "B", Depends: []string{"A"}},
		{Name: "C", Depends: []string{"B"}},
		{Name: "D", Depends: []string{"A"}},
		{Name: "E", Depends: []string{"B", "D"}},
	}}

	tests := []struct {
		name               string
		step               string
		wantStatus         map[string]ir.NodeStatus
		wantSkippedByRetry map[string]bool
	}{
		{
			name: "retry succeeded middle with descendants",
			step: "B",
			wantStatus: map[string]ir.NodeStatus{
				"A": ir.NodeSucceeded,
				"B": ir.NodeNotStarted,
				"C": ir.NodeNotStarted,
				"D": ir.NodeSkipped,
				"E": ir.NodeNotStarted,
			},
			wantSkippedByRetry: map[string]bool{"D": true},
		},
		{
			name: "retry failed step with descendants",
			step: "B",
			wantStatus: map[string]ir.NodeStatus{
				"A": ir.NodeSucceeded,
				"B": ir.NodeNotStarted,
				"C": ir.NodeNotStarted,
				"D": ir.NodeSkipped,
				"E": ir.NodeNotStarted,
			},
			wantSkippedByRetry: map[string]bool{"D": true},
		},
		{
			name: "retry skipped branch keeps unrelated success",
			step: "D",
			wantStatus: map[string]ir.NodeStatus{
				"A": ir.NodeSucceeded,
				"B": ir.NodeFailed,
				"C": ir.NodeAborted,
				"D": ir.NodeNotStarted,
				"E": ir.NodeNotStarted,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			nodes := []*runtime.Node{
				makeNode("A", ir.NodeSucceeded),
				makeNode("B", ir.NodeFailed, "A"),
				makeNode("C", ir.NodeAborted, "B"),
				makeNode("D", ir.NodeSkipped, "A"),
				makeNode("E", ir.NodeSkipped, "B", "D"),
			}
			if tt.name == "retry succeeded middle with descendants" {
				nodes[1] = makeNode("B", ir.NodeSucceeded, "A")
				nodes[2] = makeNode("C", ir.NodeSucceeded, "B")
				nodes[4] = makeNode("E", ir.NodeSucceeded, "B", "D")
			}
			p, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, tt.step, runtime.StepRetryPlanOptions{
				IncludeDownstream: true,
			})
			require.NoError(t, err)
			require.NotNil(t, p)
			for _, n := range nodes {
				require.Equal(t, tt.wantStatus[n.Name()], n.State().Status, "status mismatch for %s", n.Name())
				require.Equal(t, tt.wantSkippedByRetry[n.Name()], n.State().SkippedByRetry, "SkippedByRetry mismatch for %s", n.Name())
			}
		})
	}
}

// The steps after a retried step start their child runs over, so that a call does
// not go on with a child run that has nothing left to do, and a step with nodes
// keeps only the names of its recorded nodes. Each counts a restart, also when it
// lists no child runs: a retry can have blocked it since it ran. The retried step
// goes on with its own.
func TestStepRetryPlan_RestartsLaterChildRuns(t *testing.T) {
	t.Parallel()

	ran := func(step ir.Step, state runtime.NodeState) *runtime.Node {
		if step.Name != "target" {
			step.Depends = []string{"target"}
		}
		state.StartedAt = time.Now()
		return runtime.NodeWithData(runtime.NodeData{Step: step, State: state})
	}
	call := func(name string, state runtime.NodeState) *runtime.Node {
		return ran(ir.Step{Name: name, SubDAG: &ir.SubDAG{Name: "child"}}, state)
	}
	run := func(id string) []runtime.SubDAGRun { return []runtime.SubDAGRun{{DAGRunID: id}} }
	web := &ir.NodeTargets{Selector: "web"}
	replaced := []ir.SubDAGRun{{DAGRunID: "replaced"}}
	for _, opts := range []runtime.StepRetryPlanOptions{{IncludeDownstream: true}, {IncludeBlocked: true}} {
		pushedBack := &ir.ReplacedSubRuns{Iteration: 2, SubRuns: []ir.SubDAGRun{{DAGRunID: "pushed-back"}}}
		nodes := []*runtime.Node{
			ran(ir.Step{Name: "target", SubDAG: &ir.SubDAG{Name: "child"}, Nodes: web}, runtime.NodeState{
				Status: ir.NodeFailed, SubRuns: run("target"), RetryNodeRunsDir: "target-records",
			}),
			call("single", runtime.NodeState{Status: ir.NodeSucceeded, SubRuns: run("replaced")}),
			call("repeated", runtime.NodeState{
				Status: ir.NodeSucceeded, SubRuns: run("latest"), SubRunsRepeated: run("earlier"), ReplacedSubRuns: pushedBack,
			}),
			ran(ir.Step{Name: "nodes", Nodes: web}, runtime.NodeState{
				Status: ir.NodeSucceeded, SubRuns: run("node"), RetryNodeRunsDir: "node-records",
			}),
			// A foreach step lists none of the child runs of its bodies.
			ran(ir.Step{Name: "foreach", Foreach: &ir.ForeachConfig{}}, runtime.NodeState{Status: ir.NodeSucceeded}),
			runtime.NodeWithData(runtime.NodeData{
				Step:  ir.Step{Name: "blocked", Depends: []string{"target"}},
				State: runtime.NodeState{Status: ir.NodeAborted, ReplacedSubRuns: &ir.ReplacedSubRuns{Restarts: 1, SubRuns: replaced}},
			}),
			makeNode("unstarted", ir.NodeNotStarted, "target"),
		}
		dag := &ir.DAG{}
		for _, node := range nodes {
			dag.Steps = append(dag.Steps, node.Step())
		}

		_, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, "target", opts)
		require.NoError(t, err)

		want := map[string]*ir.ReplacedSubRuns{
			"single": {Restarts: 1, SubRuns: replaced},
			"repeated": {Iteration: 2, Restarts: 1, SubRuns: []ir.SubDAGRun{
				{DAGRunID: "pushed-back"}, {DAGRunID: "earlier"}, {DAGRunID: "latest"},
			}},
			"nodes":     {Restarts: 1, SubRuns: []ir.SubDAGRun{{DAGRunID: "node"}}},
			"foreach":   {Restarts: 1},
			"blocked":   {Restarts: 2, SubRuns: replaced},
			"unstarted": {Restarts: 1},
		}
		target := nodes[0].State()
		require.Equal(t, run("target"), target.SubRuns)
		require.Equal(t, "target-records", target.RetryNodeRunsDir)
		require.False(t, target.RetryNodeNamesOnly)
		require.Nil(t, target.ReplacedSubRuns)
		for _, node := range nodes[1:] {
			state := node.State()
			require.Equal(t, want[node.Name()], state.ReplacedSubRuns, node.Name())
			require.Empty(t, state.SubRuns, node.Name())
			require.Empty(t, state.SubRunsRepeated, node.Name())
		}
		restarted := nodes[3].State()
		require.Equal(t, "node-records", restarted.RetryNodeRunsDir)
		require.True(t, restarted.RetryNodeNamesOnly)
	}
}

// A step with nodes that a retry of an earlier step restarted keeps only the
// names of its recorded nodes until it records them again. A retry that blocked
// it leaves the mark, so a later retry of the step alone still gives its nodes
// new child runs. Once the step has recorded its nodes, a retry keeps them whole.
func TestStepRetryPlan_RestartedNodeNames(t *testing.T) {
	t.Parallel()

	stdout := filepath.Join(t.TempDir(), "deploy.out")
	recorded := noderuns.Dir(stdout, "deploy")
	_, err := noderuns.Write(recorded, []ir.NodeRun{{Node: "web01", Status: ir.NodeRunSucceeded, DAGRunID: "new"}})
	require.NoError(t, err)
	for _, tc := range []struct {
		state     runtime.NodeState
		wantDir   string
		namesOnly bool
	}{
		{state: runtime.NodeState{Status: ir.NodeAborted}, wantDir: "old-records", namesOnly: true},
		{state: runtime.NodeState{Status: ir.NodeSucceeded, Stdout: stdout}, wantDir: recorded},
	} {
		tc.state.RetryNodeRunsDir, tc.state.RetryNodeNamesOnly = "old-records", true
		nodes := []*runtime.Node{
			makeNode("a", ir.NodeSucceeded),
			runtime.NodeWithData(runtime.NodeData{
				Step:  ir.Step{Name: "deploy", Depends: []string{"a"}, Nodes: &ir.NodeTargets{Selector: "web"}},
				State: tc.state,
			}),
		}
		dag := &ir.DAG{Steps: []ir.Step{nodes[0].Step(), nodes[1].Step()}}

		_, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, "deploy", runtime.StepRetryPlanOptions{})
		require.NoError(t, err)
		state := nodes[1].State()
		require.Equal(t, tc.wantDir, state.RetryNodeRunsDir)
		require.Equal(t, tc.namesOnly, state.RetryNodeNamesOnly)
	}
}

func TestStepRetryPlan_BypassPreconditions(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "A"},
		{Name: "B", Depends: []string{"A"}},
		{Name: "C", Depends: []string{"B"}},
		{Name: "D", Depends: []string{"A"}},
		{Name: "E", Depends: []string{"B", "D"}},
	}}

	tests := []struct {
		name              string
		step              string
		includeDownstream bool
		bypassPrecond     bool
		wantBypass        map[string]bool
	}{
		{
			name:              "target and reset descendants bypass",
			step:              "B",
			includeDownstream: true,
			bypassPrecond:     true,
			wantBypass: map[string]bool{
				"A": false, "B": true, "C": true, "D": false, "E": true,
			},
		},
		{
			name:          "target only bypass without downstream",
			step:          "B",
			bypassPrecond: true,
			wantBypass: map[string]bool{
				"A": false, "B": true, "C": false, "D": false, "E": false,
			},
		},
		{
			name:              "no bypass leaves all unset",
			step:              "B",
			includeDownstream: true,
			wantBypass: map[string]bool{
				"A": false, "B": false, "C": false, "D": false, "E": false,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			nodes := []*runtime.Node{
				makeNode("A", ir.NodeSucceeded),
				makeNode("B", ir.NodeFailed, "A"),
				makeNode("C", ir.NodeSucceeded, "B"),
				makeNode("D", ir.NodeSkipped, "A"),
				makeNode("E", ir.NodeSkipped, "B", "D"),
			}
			p, err := runtime.CreateStepRetryPlanWithOptions(dag, nodes, tt.step, runtime.StepRetryPlanOptions{
				IncludeDownstream:   tt.includeDownstream,
				BypassPreconditions: tt.bypassPrecond,
			})
			require.NoError(t, err)
			require.NotNil(t, p)
			for _, n := range nodes {
				require.Equal(t, tt.wantBypass[n.Name()], n.BypassPreconditions(), "bypass mismatch for %s", n.Name())
			}
		})
	}
}

func TestStepRetryPlan_PreservesRetryCountForRetryingStep(t *testing.T) {
	dag := &ir.DAG{Steps: []ir.Step{
		{Name: "retrying-step", RetryPolicy: ir.RetryPolicy{Limit: 1}},
	}}
	nodes := []*runtime.Node{
		runtime.NodeWithData(runtime.NodeData{
			Step: dag.Steps[0],
			State: runtime.NodeState{
				Status:     ir.NodeRetrying,
				RetryCount: 1,
			},
		}),
	}

	p, err := runtime.CreateStepRetryPlan(dag, nodes, "retrying-step")
	require.NoError(t, err)
	require.NotNil(t, p)
	require.Equal(t, ir.NodeNotStarted, nodes[0].State().Status)
	require.Equal(t, 1, nodes[0].State().RetryCount)
}

func TestStepRetryPlanStartsNewManagedAgentGeneration(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Steps: []ir.Step{{Name: "implement"}}}
	node := runtime.NodeWithData(runtime.NodeData{
		Step: dag.Steps[0],
		State: runtime.NodeState{
			Status: ir.NodeFailed,
			AgentSession: &ir.AgentSession{
				Provider: "opencode", SessionID: "session-1", SessionOwned: true,
				OwnerWorkerID: "worker-a", State: ir.AgentSessionFailed, PromptSent: true,
				PromptMessageID: "message-1", Generation: 1,
			},
		},
	})

	_, err := runtime.CreateStepRetryPlan(dag, []*runtime.Node{node}, "implement")
	require.NoError(t, err)

	session := node.GetAgentSession()
	require.NotNil(t, session)
	require.Empty(t, session.SessionID)
	require.Empty(t, session.OwnerWorkerID)
	require.Equal(t, ir.AgentSessionStarting, session.State)
	require.Equal(t, 2, session.Generation)
	require.False(t, session.PromptSent)
	require.Empty(t, session.PromptMessageID)
	require.True(t, session.RestartPending)
	require.Equal(t, "session-1", session.DiscardedSessionID)
	require.True(t, session.DiscardedOwned)
}

func TestPlan_Timing(t *testing.T) {
	steps := []ir.Step{{Name: "a"}}
	p, err := runtime.NewPlan(steps...)
	require.NoError(t, err)
	require.True(t, p.IsStarted())
	require.False(t, p.IsFinished())
	require.True(t, p.Duration() >= 0)
	p.Finish()
	require.True(t, p.IsFinished())
	finish := p.FinishAt()
	require.WithinDuration(t, time.Now(), finish, time.Second)
}

func TestPlan_NodeStates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name              string
		nodes             []*runtime.Node
		wantHasRunning    bool
		wantHasWaiting    bool
		wantHasNotStarted bool
		wantHasRejected   bool
		wantHasFailed     bool
	}{
		{
			name: "all succeeded",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeSucceeded),
				makeNode("b", ir.NodeSucceeded, "a"),
			},
		},
		{
			name: "one running",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeSucceeded),
				makeNode("b", ir.NodeRunning, "a"),
			},
			wantHasRunning: true,
		},
		{
			name: "one waiting with blocked dependents",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeWaiting),
				makeNode("b", ir.NodeNotStarted, "a"),
			},
			wantHasWaiting:    true,
			wantHasNotStarted: true,
		},
		{
			name: "one rejected",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeRejected),
				makeNode("b", ir.NodeNotStarted, "a"),
			},
			wantHasRejected:   true,
			wantHasNotStarted: true,
		},
		{
			name: "one failed",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeFailed),
				makeNode("b", ir.NodeSucceeded),
			},
			wantHasFailed: true,
		},
		{
			name: "rejected and waiting together",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeRejected),
				makeNode("b", ir.NodeWaiting),
			},
			wantHasRejected: true,
			wantHasWaiting:  true,
		},
		{
			name: "mix of all states",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeRunning),
				makeNode("b", ir.NodeWaiting),
				makeNode("c", ir.NodeNotStarted, "b"),
				makeNode("d", ir.NodeSucceeded),
			},
			wantHasRunning:    true,
			wantHasWaiting:    true,
			wantHasNotStarted: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := runtime.NewPlanFromNodes(tt.nodes...)
			require.NoError(t, err)

			states := p.NodeStates()
			require.Equal(t, tt.wantHasRunning, states.HasRunning, "hasRunning")
			require.Equal(t, tt.wantHasWaiting, states.HasWaiting, "hasWaiting")
			require.Equal(t, tt.wantHasNotStarted, states.HasNotStarted, "hasNotStarted")
			require.Equal(t, tt.wantHasRejected, states.HasRejected, "hasRejected")
			require.Equal(t, tt.wantHasFailed, states.HasFailed, "hasFailed")
		})
	}
}

func TestPlan_StepNames(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		nodes     []*runtime.Node
		wantNames []string
	}{
		{
			name: "no waiting",
			nodes: []*runtime.Node{
				makeNode("a", ir.NodeSucceeded),
			},
			wantNames: nil,
		},
		{
			name: "one waiting",
			nodes: []*runtime.Node{
				makeNode("wait-step", ir.NodeWaiting),
			},
			wantNames: []string{"wait-step"},
		},
		{
			name: "multiple waiting",
			nodes: []*runtime.Node{
				makeNode("wait-1", ir.NodeWaiting),
				makeNode("wait-2", ir.NodeWaiting),
				makeNode("not-waiting", ir.NodeSucceeded),
			},
			wantNames: []string{"wait-1", "wait-2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := runtime.NewPlanFromNodes(tt.nodes...)
			require.NoError(t, err)

			names := p.StepNames(ir.NodeWaiting)
			require.Equal(t, tt.wantNames, names)
		})
	}
}

func TestCreateRetryPlan_PreservesExplicitStepWorkingDirOnly(t *testing.T) {
	t.Parallel()

	const explicitStepWorkDir = "explicit-step-work-dir"

	tests := []struct {
		name         string
		dagStepDir   string
		stateWorkDir string
		wantStepDir  string
		wantEnvDir   string
	}{
		{
			name:         "implicit step working dir ignores persisted effective work dir",
			stateWorkDir: "/var/lib/dagu/data/dag-runs/example/dag-runs/2026/06/04/dag-run_20260604_134911Z_run/work",
			wantStepDir:  "",
			wantEnvDir:   "fresh-run-work-dir",
		},
		{
			name:         "configured step working dir keeps restored source dir",
			dagStepDir:   explicitStepWorkDir,
			stateWorkDir: "/var/lib/dagu/data/dag-runs/example/work",
			wantStepDir:  explicitStepWorkDir,
			wantEnvDir:   explicitStepWorkDir,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dagStepDir := tt.dagStepDir
			wantStepDir := tt.wantStepDir
			wantEnvDir := tt.wantEnvDir
			if dagStepDir == explicitStepWorkDir {
				dagStepDir = t.TempDir()
				wantStepDir = dagStepDir
				wantEnvDir = dagStepDir
			}

			dag := &ir.DAG{
				Name: "retry-work-dir",
				Steps: []ir.Step{
					{Name: "target", Dir: dagStepDir},
				},
			}
			node := runtime.NodeWithData(runtime.NodeData{
				Step: ir.Step{Name: "target"},
				State: runtime.NodeState{
					Status:     ir.NodeFailed,
					WorkingDir: tt.stateWorkDir,
				},
			})
			freshRunWorkDir := t.TempDir()
			ctx := runtime.NewContext(
				context.Background(),
				dag,
				"retry-run",
				"dag.log",
				runtime.WithWorkDir(freshRunWorkDir),
			)

			plan, err := runtime.CreateRetryPlan(ctx, dag, node)
			require.NoError(t, err)

			target := plan.GetNodeByName("target")
			require.NotNil(t, target)
			require.Equal(t, wantStepDir, target.Step().Dir)

			if wantEnvDir == "fresh-run-work-dir" {
				wantEnvDir = freshRunWorkDir
			}
			env := runtime.NewPlanEnv(ctx, target.Step(), plan)
			require.Equal(t, wantEnvDir, env.WorkingDir)
		})
	}
}

func TestCreateRetryPlan_ExplicitVariableStepDirUsesRestoredSourceDefinition(t *testing.T) {
	t.Parallel()

	restoredStepWorkDir := t.TempDir()
	dag := &ir.DAG{
		Name: "retry-variable-work-dir",
		Env: []string{
			"STEP_WORK_DIR=" + restoredStepWorkDir,
		},
		Steps: []ir.Step{
			{Name: "target", Dir: "${STEP_WORK_DIR}"},
		},
	}
	node := runtime.NodeWithData(runtime.NodeData{
		Step: ir.Step{Name: "target", Dir: restoredStepWorkDir},
		State: runtime.NodeState{
			Status:     ir.NodeFailed,
			WorkingDir: "/stale/effective/work/dir",
		},
	})
	ctx := runtime.NewContext(context.Background(), dag, "retry-run", "dag.log")

	plan, err := runtime.CreateRetryPlan(ctx, dag, node)
	require.NoError(t, err)

	target := plan.GetNodeByName("target")
	require.NotNil(t, target)
	require.Equal(t, "${STEP_WORK_DIR}", target.Step().Dir)

	env := runtime.NewPlanEnv(ctx, target.Step(), plan)
	require.Equal(t, restoredStepWorkDir, env.WorkingDir)
}

func TestCreateRetryPlan_CommandStepUsesNewRunWorkDirAfterRetry(t *testing.T) {
	t.Parallel()

	staleRunWorkDir := "/var/lib/dagu/data/dag-runs/abc_build-c3c5/dag-runs/2026/06/04/dag-run_20260604_134911Z_019e92e5-2799-762b-9e13-6bb7eac6e62f/work"
	freshRunWorkDir := t.TempDir()
	dag := &ir.DAG{
		Name: "command-retry-work-dir",
		Steps: []ir.Step{
			{
				Name:   "build",
				Script: "echo ok",
			},
		},
	}
	node := runtime.NodeWithData(runtime.NodeData{
		Step: ir.Step{
			Name:   "build",
			Script: "echo ok",
		},
		State: runtime.NodeState{
			Status:     ir.NodeFailed,
			WorkingDir: staleRunWorkDir,
		},
	})
	ctx := runtime.NewContext(
		context.Background(),
		dag,
		"retry-run",
		"dag.log",
		runtime.WithWorkDir(freshRunWorkDir),
	)

	plan, err := runtime.CreateRetryPlan(ctx, dag, node)
	require.NoError(t, err)

	target := plan.GetNodeByName("build")
	require.NotNil(t, target)
	require.Empty(t, target.Step().Dir)

	env := runtime.NewPlanEnv(ctx, target.Step(), plan)
	require.Equal(t, freshRunWorkDir, env.WorkingDir)
	require.NotEqual(t, staleRunWorkDir, env.WorkingDir)
}

func TestPlan_InferredDependsFromStep(t *testing.T) {
	t.Parallel()

	plan, err := runtime.NewPlan(
		ir.Step{Name: "producer"},
		ir.Step{Name: "consumer", InferredDepends: []ir.InferredDependency{{Step: "producer", Field: "steps[1].run"}}},
	)
	require.NoError(t, err)

	producer := plan.GetNodeByName("producer")
	consumer := plan.GetNodeByName("consumer")
	require.Equal(t, []int{producer.ID()}, plan.Dependencies(consumer.ID()))
	require.True(t, plan.IsInferredDependency(producer.ID(), consumer.ID()))
}

func TestPlan_InferredDependsCycle(t *testing.T) {
	t.Parallel()

	_, err := runtime.NewPlan(
		ir.Step{Name: "a", Depends: []string{"b"}},
		ir.Step{Name: "b", InferredDepends: []ir.InferredDependency{{Step: "a"}}},
	)
	require.ErrorIs(t, err, runtime.ErrCyclicPlan)
}
