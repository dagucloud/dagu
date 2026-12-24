// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	gort "runtime"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"

	"github.com/dagucloud/dagu/v2/internal/build"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	filematerialization "github.com/dagucloud/dagu/v2/internal/persis/file/materialization"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	runtimeexec "github.com/dagucloud/dagu/v2/internal/runtime/executor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttemptRetryErrorOwnership(t *testing.T) {
	for _, runFailure := range []bool{false, true} {
		steps := []ir.Step{{Name: "repeat"}, {Name: "hard"}, {Name: "retry"}, {Name: "active"}}
		p, err := NewPlan(steps...)
		require.NoError(t, err)
		ctx := NewContext(t.Context(), &ir.DAG{Name: "errors", Steps: steps}, "run", "")
		r := New(&Config{})
		r.retryableFailures = map[string]string{"retry": "first"}
		p.GetNodeByName("active").SetStatus(ir.NodeRunning)
		hard := errors.New("independent failure")
		want := hard
		r.finalizeFailedNode(ctx, p.GetNodeByName("hard"), hard)
		if runFailure {
			want = errors.New("run failure")
			r.setLastError(want)
		}
		// A failed execution about to repeat precedes the independent
		// failure in plan order. Neither reset owns the independent error.
		repeating := p.GetNodeByName("repeat")
		r.finalizeFailedNode(ctx, repeating, errors.New("transient"))
		r.finalizeFailedNode(ctx, p.GetNodeByName("retry"), errors.New("fixed"))
		queued := make(map[*Node]*queuedStepRetry)
		target, acceptErr := r.acceptStepRetry(ctx, p, retryAdmission{ctx: ctx, step: "retry", failure: "first"}, queued, nil, nil)
		require.NoError(t, acceptErr)
		require.NotNil(t, target)
		started, err := r.dispatchStepRetry(ctx, p, target, queued[target])
		require.NoError(t, err)
		require.True(t, started)
		r.prepareNodeForRepeat(ctx, repeating, nil, nil)
		for _, n := range []*Node{target, repeating, p.GetNodeByName("active")} {
			n.SetStatus(ir.NodeSucceeded)
		}
		r.settleNodeErrors()
		require.ErrorIs(t, r.lastError, want)
		require.True(t, r.isError())
	}
}

func TestAttemptRetrySnapshot(t *testing.T) {
	steps := []ir.Step{{Name: "B"}, {Name: "C"}, {Name: "join", Depends: []string{"C", "B"}}, {Name: "other"}}
	p, err := NewPlan(steps...)
	require.NoError(t, err)
	ctx := NewContext(t.Context(), &ir.DAG{Name: "snapshot", Steps: steps}, "run", "")
	r := New(&Config{})
	b, c := p.GetNodeByName("B"), p.GetNodeByName("C")
	c.SetStatus(ir.NodeRunning)
	p.GetNodeByName("other").SetStatus(ir.NodeRunning)
	r.finalizeFailedNode(ctx, b, errors.New("first error"))
	r.retryableFailures = map[string]string{"B": "one"}
	first, ids := r.NodesWithFailures(p)
	queued := make(map[*Node]*queuedStepRetry)
	target, acceptErr := r.acceptStepRetry(ctx, p, retryAdmission{ctx: ctx, step: "B", failure: "one"}, queued, nil, nil)
	require.NoError(t, acceptErr)
	require.Same(t, b, target)
	started, err := r.dispatchStepRetry(ctx, p, target, queued[target])
	require.NoError(t, err)
	require.True(t, started)
	r.finalizeFailedNode(ctx, b, errors.New("second error"))
	r.retryableFailures["B"] = "two"
	require.EqualError(t, first[0].State.Error, "first error")
	require.Equal(t, "one", ids["B"])
	second, ids := r.NodesWithFailures(p)
	require.EqualError(t, second[0].State.Error, "second error")
	require.Equal(t, "two", ids["B"])
	c.SetStatus(ir.NodeSkipped)
	r.processCompletedNode(ctx, p, c, func(*Node) { t.Fatal("join should be skipped") })
	require.Equal(t, ir.NodeSkipped, p.GetNodeByName("join").Status())
	_, ids = r.NodesWithFailures(p)
	require.Empty(t, ids)
}

func TestCanRetryInChildFinishedGroup(t *testing.T) {
	parallelStep := ir.Step{
		Name:     "fanout",
		SubDAG:   &ir.SubDAG{Name: "child"},
		Parallel: &ir.ParallelConfig{MaxConcurrent: 2},
	}
	subRuns := []ir.SubDAGRun{{DAGRunID: "btc"}, {DAGRunID: "sol"}, {DAGRunID: "eth"}}
	makeRoot := func(parentStatus ir.NodeStatus, extra ...*ir.Node) *ir.DAGRunStatus {
		nodes := []*ir.Node{
			{
				Step:                parallelStep,
				Status:              parentStatus,
				SubRuns:             subRuns,
				ChildRetryAvailable: parentStatus == ir.NodeFailed || parentStatus == ir.NodePartiallySucceeded,
			},
			{Step: ir.Step{Name: "slow"}, Status: ir.NodeRunning},
		}
		nodes = append(nodes, extra...)
		return &ir.DAGRunStatus{Status: ir.Running, Nodes: nodes}
	}

	require.True(t, CanRetryInChild(makeRoot(ir.NodeRunning), "eth"))
	require.True(t, CanRetryInChild(makeRoot(ir.NodeFailed), "eth"))
	require.True(t, CanRetryInChild(makeRoot(ir.NodePartiallySucceeded), "eth"))
	require.False(t, CanRetryInChild(makeRoot(ir.NodeSucceeded), "eth"))
	require.False(t, CanRetryInChild(makeRoot(ir.NodeAborted), "eth"))
	require.False(t, CanRetryInChild(makeRoot(ir.NodeFailed), "unknown"))

	// A finished parallel group restored from an earlier root attempt (or read
	// from persisted status without live socket ChildRetryAvailable) must not
	// advertise child step retry.
	restoredRoot := makeRoot(ir.NodeFailed)
	restoredRoot.Nodes[0].ChildRetryAvailable = false
	require.False(t, CanRetryInChild(restoredRoot, "eth"))
	restoredPartial := makeRoot(ir.NodePartiallySucceeded)
	restoredPartial.Nodes[0].ChildRetryAvailable = false
	require.False(t, CanRetryInChild(restoredPartial, "eth"))

	// Blocked (ErrUpstreamFailed/ErrUpstreamAborted) or unstarted join dependents are allowed.
	require.True(t, CanRetryInChild(makeRoot(ir.NodeFailed,
		&ir.Node{Step: ir.Step{Name: "join", Depends: []string{"fanout", "slow"}}, Status: ir.NodeNotStarted},
	), "eth"))
	require.True(t, CanRetryInChild(makeRoot(ir.NodeFailed,
		&ir.Node{Step: ir.Step{Name: "after", Depends: []string{"fanout"}}, Status: ir.NodeAborted, Error: ErrUpstreamFailed.Error()},
		&ir.Node{Step: ir.Step{Name: "final", Depends: []string{"after"}}, Status: ir.NodeAborted, Error: ErrUpstreamAborted.Error()},
	), "eth"))

	// Consumed direct, indirect, or inferred dependents block advertisement.
	require.False(t, CanRetryInChild(makeRoot(ir.NodeFailed,
		&ir.Node{Step: ir.Step{Name: "consumer", Depends: []string{"fanout"}}, Status: ir.NodeRunning, StartedAt: "2026-01-01T00:00:00Z"},
	), "eth"))
	require.False(t, CanRetryInChild(makeRoot(ir.NodePartiallySucceeded,
		&ir.Node{Step: ir.Step{Name: "inferred", InferredDepends: []ir.InferredDependency{{Step: "fanout"}}}, Status: ir.NodeSucceeded, DoneCount: 1},
	), "eth"))
	require.False(t, CanRetryInChild(makeRoot(ir.NodeFailed,
		&ir.Node{Step: ir.Step{Name: "skipped", Depends: []string{"fanout"}}, Status: ir.NodeSkipped},
	), "eth"))

	// Root with no remaining active steps (e.g. running handlers) blocks advertisement.
	noActive := &ir.DAGRunStatus{
		Status: ir.Running,
		Nodes: []*ir.Node{
			{Step: parallelStep, Status: ir.NodeFailed, SubRuns: subRuns},
			{Step: ir.Step{Name: "slow"}, Status: ir.NodeSucceeded},
		},
	}
	require.False(t, CanRetryInChild(noActive, "eth"))
}

func TestExternalStepRetryEnabled(t *testing.T) {
	t.Run("DisabledByDefault", func(t *testing.T) {
		ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "test"}, "run-1", "test.log")
		assert.False(t, externalStepRetryEnabled(ctx))
	})

	t.Run("EnabledByProcessEnv", func(t *testing.T) {
		t.Setenv(runenv.EnvKeyExternalStepRetry, "1")
		ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "test"}, "run-1", "test.log")
		assert.True(t, externalStepRetryEnabled(ctx))
	})

	t.Run("EnabledByExecutionContextEnv", func(t *testing.T) {
		_ = os.Unsetenv(runenv.EnvKeyExternalStepRetry)
		ctx := runctx.NewContext(
			context.Background(),
			&ir.DAG{Name: "test"},
			"run-1",
			"test.log",
			runctx.WithEnvVars(runenv.EnvKeyExternalStepRetry+"=1"),
		)
		assert.True(t, externalStepRetryEnabled(ctx))
	})
}

func TestRunNodeExecution_ExternalStepRetrySkipsRepeatBookkeeping(t *testing.T) {
	t.Parallel()

	step := ir.Step{
		Name: "retrying-step",
		Commands: []ir.CommandEntry{
			{Command: "exit", Args: []string{"1"}, CmdWithArgs: "exit 1"},
		},
		RetryPolicy: ir.RetryPolicy{
			Limit:    1,
			Interval: 5 * time.Second,
		},
		RepeatPolicy: ir.RepeatPolicy{
			RepeatMode: ir.RepeatModeWhile,
			Interval:   time.Millisecond,
		},
	}
	plan, err := NewPlan(step)
	require.NoError(t, err)

	node := plan.GetNodeByName(step.Name)
	require.NotNil(t, node)

	logDir := t.TempDir()
	runner := New(&Config{
		DAGRunID: "run-1",
		LogDir:   logDir,
	})
	ctx := NewContext(
		context.Background(),
		&ir.DAG{Name: "retry-dag", WorkingDir: logDir},
		"run-1",
		filepath.Join(logDir, "dag.log"),
		runctx.WithEnvVars(runenv.EnvKeyExternalStepRetry+"=1"),
	)
	require.NoError(t, node.Prepare(ctx, logDir, "run-1"))

	runner.runNodeExecution(ctx, plan, node, nil)
	require.NoError(t, node.Teardown())

	assert.Equal(t, ir.NodeRetrying, node.State().Status)
	assert.Equal(t, 0, node.State().DoneCount)
	assert.Equal(t, 1, node.State().RetryCount)
}

func TestSetupVariables_StepEnvEvaluatesSequentiallyWithRuntimeVars(t *testing.T) {
	t.Parallel()

	envs := []string{
		"WORK_DIR=${DAG_RUN_ARTIFACTS_DIR}",
		"CURRENT_IDEA_PATH=${WORK_DIR}/current_idea.md",
	}
	tests := []struct {
		name         string
		step         ir.Step
		dagContainer *ir.Container
	}{
		{
			name: "step env",
			step: ir.Step{
				Name: "render",
				Env:  envs,
			},
		},
		{
			name: "step container env",
			step: ir.Step{
				Name:      "render",
				Container: &ir.Container{Env: envs},
			},
		},
		{
			name: "dag container fallback env",
			step: ir.Step{Name: "render"},
			dagContainer: &ir.Container{
				Env: envs,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			artifactDir := filepath.Join(t.TempDir(), "artifacts", "run-1")
			plan, err := NewPlan(tt.step)
			require.NoError(t, err)
			node := plan.GetNodeByName(tt.step.Name)
			require.NotNil(t, node)

			runner := New(&Config{})
			ctx := NewContext(
				context.Background(),
				&ir.DAG{
					Name:       "test-dag",
					WorkingDir: t.TempDir(),
					Container:  tt.dagContainer,
				},
				"run-1",
				filepath.Join(t.TempDir(), "dag.log"),
				WithArtifactDir(artifactDir),
			)

			ctx, err = runner.setupVariables(ctx, plan, node)
			require.NoError(t, err)

			result := AllEnvsMap(ctx)
			assert.Equal(t, artifactDir, result["WORK_DIR"])
			assert.Equal(t, filepath.Join(artifactDir, "current_idea.md"), filepath.Clean(result["CURRENT_IDEA_PATH"]))
		})
	}
}

// env_file variables of the selected container enter the step scope between
// step env and container env (spec 006).
func TestSetupVariablesEnvFile(t *testing.T) {
	t.Parallel()

	container := &ir.Container{
		EnvFile: []string{".env"},
		Env:     []string{"B=container"},
	}
	tests := []struct {
		name         string
		step         ir.Step
		dagContainer *ir.Container
	}{
		{
			name: "step container",
			step: ir.Step{Name: "render", Env: []string{"A=step"}, Container: container},
		},
		{
			name:         "dag container fallback",
			step:         ir.Step{Name: "render", Env: []string{"A=step"}},
			dagContainer: container,
		},
	}

	setup := func(t *testing.T, step ir.Step, dagContainer *ir.Container, workDir string) (context.Context, error) {
		t.Helper()
		plan, err := NewPlan(step)
		require.NoError(t, err)
		node := plan.GetNodeByName(step.Name)
		require.NotNil(t, node)

		ctx := NewContext(
			context.Background(),
			&ir.DAG{Name: "test-dag", WorkingDir: workDir, Container: dagContainer},
			"run-1",
			filepath.Join(t.TempDir(), "dag.log"),
		)
		return New(&Config{}).setupVariables(ctx, plan, node)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			workDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte("A=file\nB=file\nFILE_ONLY=f\n"), 0o600))

			ctx, err := setup(t, tt.step, tt.dagContainer, workDir)
			require.NoError(t, err)

			result := AllEnvsMap(ctx)
			assert.Equal(t, "file", result["A"])
			assert.Equal(t, "container", result["B"])
			assert.Equal(t, "f", result["FILE_ONLY"])
		})
	}

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		_, err := setup(t, ir.Step{
			Name:      "render",
			Container: &ir.Container{EnvFile: []string{"missing.env"}},
		}, nil, t.TempDir())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "missing.env")
	})
}

func TestPrepareBuildPlanInfersFileDependency(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	runWorkDir := t.TempDir()
	producer := ir.Step{
		ID:      "producer",
		Name:    "producer",
		Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
	}
	consumer := ir.Step{
		ID:     "consumer",
		Name:   "consumer",
		Inputs: []ir.StepInputDeclaration{{Name: "artifact", Path: "./artifact.txt"}},
	}
	plan, err := NewPlan(producer, consumer)
	require.NoError(t, err)
	ctx := NewContext(context.Background(), &ir.DAG{
		Name:       "build-test",
		Type:       ir.TypeBuild,
		WorkingDir: workingDir,
	}, "run-1", filepath.Join(workingDir, "dag.log"), WithWorkDir(runWorkDir))

	require.NoError(t, prepareBuildPlan(ctx, plan))
	producerNode := plan.GetNodeByName("producer")
	consumerNode := plan.GetNodeByName("consumer")
	require.NotNil(t, producerNode)
	require.NotNil(t, consumerNode)
	assert.True(t, plan.IsInferredDependency(producerNode.ID(), consumerNode.ID()))
	assert.Equal(t, []string{"producer"}, plan.NodeData()[1].Step.AllDepends())
	expectedOutput, err := build.ResolvePath(filepath.Join(workingDir, "artifact.txt"), "", true)
	require.NoError(t, err)
	assert.Equal(t, expectedOutput, producerNode.Step().Outputs[0].Path)
	assert.Equal(t, producerNode.Step().Outputs[0].Path, consumerNode.Step().Inputs[0].Path)
}

// The status writer marshals node snapshots while the runner prepares the
// plan, so resolving build paths must not write through a snapshot taken
// earlier.
func TestPrepareBuildPlanKeepsEarlierSnapshots(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	plan, err := NewPlan(ir.Step{
		ID:      "build",
		Name:    "build",
		Inputs:  []ir.StepInputDeclaration{{Name: "source", Path: "source.txt"}},
		Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
	})
	require.NoError(t, err)
	ctx := NewContext(context.Background(), &ir.DAG{
		Name:       "build-test",
		Type:       ir.TypeBuild,
		WorkingDir: workingDir,
	}, "run-1", filepath.Join(workingDir, "dag.log"))

	snapshot := plan.NodeData()[0].Step
	require.NoError(t, prepareBuildPlan(ctx, plan))

	assert.Equal(t, "source.txt", snapshot.Inputs[0].Path)
	assert.Equal(t, "artifact.txt", snapshot.Outputs[0].Path)
	assert.NotEqual(t, "artifact.txt", plan.GetNodeByName("build").Step().Outputs[0].Path)
}

func TestRunner_StepRetryWithDownstreamIncludesInferredBuildDescendant(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	producer := ir.Step{
		ID:       "producer",
		Name:     "producer",
		Commands: []ir.CommandEntry{{Command: "echo", Args: []string{"producer"}}},
		Outputs:  []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
	}
	consumer := ir.Step{
		ID:       "consumer",
		Name:     "consumer",
		Commands: []ir.CommandEntry{{Command: "echo", Args: []string{"consumer"}}},
		Inputs:   []ir.StepInputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
	}
	dag := &ir.DAG{
		Name:               "build-test",
		Type:               ir.TypeBuild,
		WorkingDir:         workingDir,
		WorkingDirExplicit: true,
		Steps:              []ir.Step{producer, consumer},
	}
	nodes := []*Node{
		NodeWithData(NodeData{Step: producer, State: NodeState{Status: ir.NodeSucceeded}}),
		NodeWithData(NodeData{Step: consumer, State: NodeState{Status: ir.NodeSucceeded}}),
	}
	plan, err := CreateStepRetryPlanWithOptions(dag, nodes, producer.Name, StepRetryPlanOptions{
		IncludeDownstream: true,
	})
	require.NoError(t, err)

	runner := New(&Config{
		DAGRunID:             "run-1",
		Dry:                  true,
		NoReuse:              true,
		MaterializationStore: filematerialization.New(filepath.Join(t.TempDir(), "materializations")),
	})
	ctx := NewContext(
		context.Background(),
		dag,
		"run-1",
		filepath.Join(workingDir, "dag.log"),
		WithAttemptID("attempt-1"),
	)
	require.NoError(t, runner.Run(ctx, plan, nil))

	consumerBuild := plan.GetNodeByName(consumer.Name).State().Build
	require.NotNil(t, consumerBuild)
	assert.Equal(t, ir.BuildDecisionDeferred, consumerBuild.Decision)
}

// A step retry can select a step whose upstream still failed. That step never
// runs, which must not read as a successful run, whatever else the retry ran.
func TestRunner_StepRetryBlockedByFailedUpstreamFails(t *testing.T) {
	t.Parallel()

	failed := ir.Step{ID: "failed", Name: "failed", Commands: []ir.CommandEntry{{Command: "false"}}}
	succeeds := func(name string, depends ...string) ir.Step {
		return ir.Step{ID: name, Name: name, Commands: []ir.CommandEntry{{Command: "true"}}, Depends: depends}
	}
	retry := func(t *testing.T, workingDir, step string, downstream bool, states map[string]NodeState, steps ...ir.Step) (*Runner, *Plan, context.Context, error) {
		t.Helper()
		dag := &ir.DAG{Name: "step-retry", WorkingDir: workingDir, WorkingDirExplicit: true, Steps: steps}
		nodes := make([]*Node, 0, len(steps))
		for _, s := range steps {
			nodes = append(nodes, NodeWithData(NodeData{Step: s, State: states[s.Name]}))
		}
		plan, err := CreateStepRetryPlanWithOptions(dag, nodes, step, StepRetryPlanOptions{IncludeDownstream: downstream})
		require.NoError(t, err)
		runner := New(&Config{DAGRunID: "run-1", LogDir: t.TempDir()})
		ctx := NewContext(context.Background(), dag, "run-1", filepath.Join(workingDir, "dag.log"), WithAttemptID("attempt-1"))
		return runner, plan, ctx, runner.Run(ctx, plan, nil)
	}
	run := func(t *testing.T, workingDir, step string, states map[string]NodeState, steps ...ir.Step) (*Runner, *Plan, context.Context, error) {
		t.Helper()
		return retry(t, workingDir, step, true, states, steps...)
	}
	wasFailed, wasAborted := NodeState{Status: ir.NodeFailed}, NodeState{Status: ir.NodeAborted}

	t.Run("the selected step and its downstream are blocked", func(t *testing.T) {
		t.Parallel()
		blocked, next := succeeds("blocked", failed.Name), succeeds("next", "blocked")
		runner, plan, ctx, err := run(t, t.TempDir(), blocked.Name,
			map[string]NodeState{failed.Name: wasFailed, blocked.Name: wasAborted, next.Name: wasAborted},
			failed, blocked, next)

		require.ErrorIs(t, err, ErrUpstreamFailed)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeFailed, plan.GetNodeByName(failed.Name).State().Status)
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(blocked.Name).State().Status)
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(next.Name).State().Status)
	})

	t.Run("the selected step is behind a step an earlier attempt blocked", func(t *testing.T) {
		t.Parallel()
		gate, blocked := succeeds("gate", failed.Name), succeeds("blocked", "gate")
		restored := NodeState{Status: ir.NodeAborted, Error: errors.New(ErrUpstreamFailed.Error())}
		runner, plan, ctx, err := run(t, t.TempDir(), blocked.Name,
			map[string]NodeState{failed.Name: wasFailed, gate.Name: restored, blocked.Name: wasAborted},
			failed, gate, blocked)

		require.ErrorIs(t, err, ErrUpstreamAborted)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(gate.Name).State().Status)
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(blocked.Name).State().Status)
	})

	t.Run("the selected step is behind a step without an error", func(t *testing.T) {
		t.Parallel()
		gate, blocked := succeeds("gate"), succeeds("blocked", "gate")
		runner, plan, ctx, err := run(t, t.TempDir(), blocked.Name,
			map[string]NodeState{gate.Name: wasAborted, blocked.Name: wasAborted},
			gate, blocked)

		require.ErrorIs(t, err, ErrUpstreamAborted)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
	})

	t.Run("a downstream step is listed before the step blocking it", func(t *testing.T) {
		t.Parallel()
		blocked, next := succeeds("blocked", failed.Name), succeeds("next", "blocked")
		runner, plan, ctx, err := run(t, t.TempDir(), blocked.Name,
			map[string]NodeState{failed.Name: wasFailed, blocked.Name: wasAborted, next.Name: wasAborted},
			next, blocked, failed)

		require.ErrorIs(t, err, ErrUpstreamFailed)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(next.Name).State().Status)
	})

	t.Run("a join is blocked once the selected step ran", func(t *testing.T) {
		t.Parallel()
		target, join := succeeds("target"), succeeds("join", "target", failed.Name)
		runner, plan, ctx, err := run(t, t.TempDir(), target.Name,
			map[string]NodeState{failed.Name: wasFailed, target.Name: {Status: ir.NodeSucceeded}, join.Name: wasAborted},
			failed, target, join)

		require.ErrorIs(t, err, ErrUpstreamFailed)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeSucceeded, plan.GetNodeByName(target.Name).State().Status)
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(join.Name).State().Status)
	})

	t.Run("a repeating step clears its own failure beside a blocked join", func(t *testing.T) {
		t.Parallel()
		workingDir := t.TempDir()
		// It fails once, which the repeat clears from the last error, then succeeds.
		target := ir.Step{
			ID:   "target",
			Name: "target",
			Commands: []ir.CommandEntry{{Command: "sh", Args: []string{
				"-c", "test -f marker || { touch marker; exit 1; }",
			}}},
			RepeatPolicy: ir.RepeatPolicy{RepeatMode: ir.RepeatModeUntil, ExitCode: []int{0}, Limit: 3, Interval: time.Millisecond},
		}
		join := succeeds("join", "target", failed.Name)
		runner, plan, ctx, err := run(t, workingDir, target.Name,
			map[string]NodeState{failed.Name: wasFailed, target.Name: {Status: ir.NodeSucceeded}, join.Name: wasAborted},
			failed, target, join)

		require.ErrorIs(t, err, ErrUpstreamFailed)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
		assert.FileExists(t, filepath.Join(workingDir, "marker"))
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(join.Name).State().Status)
	})

	t.Run("the selected step is blocked without its downstream", func(t *testing.T) {
		t.Parallel()
		blocked, next := succeeds("blocked", failed.Name), succeeds("next", "blocked")
		runner, plan, ctx, err := retry(t, t.TempDir(), blocked.Name, false,
			map[string]NodeState{failed.Name: wasFailed, blocked.Name: wasAborted, next.Name: wasAborted},
			failed, blocked, next)

		require.ErrorIs(t, err, ErrUpstreamFailed)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
	})

	t.Run("the selected step is blocked beside a failure allowed to continue", func(t *testing.T) {
		t.Parallel()
		tolerated := ir.Step{
			ID:         "tolerated",
			Name:       "tolerated",
			Commands:   []ir.CommandEntry{{Command: "false"}},
			ContinueOn: ir.ContinueOn{Failure: true},
		}
		done, gate, blocked := succeeds("done"), succeeds("gate"), succeeds("blocked", "gate")
		runner, plan, ctx, err := retry(t, t.TempDir(), blocked.Name, false,
			map[string]NodeState{
				tolerated.Name: wasFailed,
				done.Name:      {Status: ir.NodeSucceeded},
				gate.Name:      wasAborted,
				blocked.Name:   wasAborted,
			},
			tolerated, done, gate, blocked)

		require.ErrorIs(t, err, ErrUpstreamAborted)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
	})

	t.Run("a selected step fails and may continue while its join is blocked", func(t *testing.T) {
		t.Parallel()
		target := ir.Step{
			ID:         "target",
			Name:       "target",
			Commands:   []ir.CommandEntry{{Command: "false"}},
			ContinueOn: ir.ContinueOn{Failure: true},
		}
		done, gate, join := succeeds("done"), succeeds("gate"), succeeds("join", "target", "gate")
		runner, plan, ctx, err := run(t, t.TempDir(), target.Name,
			map[string]NodeState{
				target.Name: wasFailed,
				done.Name:   {Status: ir.NodeSucceeded},
				gate.Name:   wasAborted,
				join.Name:   wasAborted,
			},
			target, done, gate, join)

		require.Error(t, err)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeFailed, plan.GetNodeByName(target.Name).State().Status)
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(join.Name).State().Status)
	})

	t.Run("a canceled run leaves a step behind one left aborted outside the selection", func(t *testing.T) {
		t.Parallel()
		first, second, third := succeeds("first"), succeeds("second", "first"), succeeds("third", "second")
		runner, plan, ctx, err := retry(t, t.TempDir(), first.Name, false,
			map[string]NodeState{first.Name: wasAborted, second.Name: wasAborted},
			first, second, third)

		require.ErrorContains(t, err, "steps not completed: second, third")
		assert.Equal(t, ir.Aborted, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeSucceeded, plan.GetNodeByName(first.Name).State().Status)
		assert.Equal(t, ir.NodeAborted, plan.GetNodeByName(second.Name).State().Status)
	})

	t.Run("a step stays failed outside the selection", func(t *testing.T) {
		t.Parallel()
		stranded, other := succeeds("stranded", failed.Name), succeeds("other")
		runner, plan, ctx, err := retry(t, t.TempDir(), other.Name, false,
			map[string]NodeState{failed.Name: wasFailed, other.Name: wasFailed},
			failed, stranded, other)

		require.EqualError(t, err, `step "failed" failed`)
		assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeSucceeded, plan.GetNodeByName(other.Name).State().Status)
	})

	t.Run("a step an earlier attempt blocked stays aborted outside the selection", func(t *testing.T) {
		t.Parallel()
		blocked, other := succeeds("blocked", failed.Name), succeeds("other")
		restored := NodeState{Status: ir.NodeAborted, Error: errors.New(ErrUpstreamFailed.Error())}
		runner, plan, ctx, err := run(t, t.TempDir(), other.Name,
			map[string]NodeState{failed.Name: {Status: ir.NodeSucceeded}, blocked.Name: restored, other.Name: wasFailed},
			failed, blocked, other)

		require.ErrorContains(t, err, "steps not completed: blocked")
		assert.Equal(t, ir.Aborted, runner.Status(ctx, plan))
		assert.Equal(t, ir.NodeSucceeded, plan.GetNodeByName(other.Name).State().Status)
	})
}

// The agent of an agent DAG decides whether the work is done, so an action left
// aborted does not end a run that the agent finished as aborted.
func TestRunnerStatusAgentDAGKeepsAbortedAction(t *testing.T) {
	t.Parallel()

	node := func(name string, status ir.NodeStatus) *Node {
		return NodeWithData(NodeData{Step: ir.Step{Name: name}, State: NodeState{Status: status}})
	}
	plan, err := NewPlanFromNodes(node(ir.AgentStepName, ir.NodeSucceeded), node("action", ir.NodeAborted))
	require.NoError(t, err)

	assert.Equal(t, ir.Succeeded, New(&Config{}).Status(context.Background(), plan))
}

// Descendants reached through inferred build edges are reset at run start,
// after build planning resolved their paths. A reset human task still reopens
// from its template, and the other reset steps keep their resolved paths.
func TestFinalizeStepRetrySelectionReopensHumanTaskFromTemplate(t *testing.T) {
	t.Parallel()

	template := &ir.HumanTaskConfig{Prompt: "Review ${params.target}"}
	producer := ir.Step{Name: "producer", Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}}}
	consumer := ir.Step{Name: "consumer", Inputs: []ir.StepInputDeclaration{{Name: "artifact", Path: "artifact.txt"}}}
	review := ir.Step{Name: "review", Depends: []string{"consumer"}, HumanTask: template}
	dag := &ir.DAG{Type: ir.TypeBuild, Steps: []ir.Step{producer, consumer, review}}
	openedReview := review
	openedReview.HumanTask = &ir.HumanTaskConfig{Prompt: "Review production"}
	nodes := []*Node{
		NodeWithData(NodeData{Step: producer, State: NodeState{Status: ir.NodeSucceeded}}),
		NodeWithData(NodeData{Step: consumer, State: NodeState{Status: ir.NodeSucceeded}}),
		NodeWithData(NodeData{
			Step:  openedReview,
			State: NodeState{Status: ir.NodeSucceeded, HumanTaskInput: []byte(`{}`)},
		}),
	}
	plan, err := CreateStepRetryPlanWithOptions(dag, nodes, producer.Name, StepRetryPlanOptions{
		IncludeDownstream: true,
	})
	require.NoError(t, err)

	resolvedConsumer := nodes[1].Step()
	resolvedConsumer.Inputs = []ir.StepInputDeclaration{{Name: "artifact", Path: "/work/artifact.txt"}}
	nodes[1].SetStep(resolvedConsumer)
	require.NoError(t, plan.AddInferredDependency(producer.Name, consumer.Name))
	plan.finalizeStepRetrySelection()

	assert.Equal(t, ir.NodeNotStarted, nodes[1].State().Status)
	assert.Equal(t, "/work/artifact.txt", nodes[1].Step().Inputs[0].Path)
	assert.Equal(t, ir.NodeNotStarted, nodes[2].State().Status)
	assert.Equal(t, template, nodes[2].Step().HumanTask)
}

func TestPrepareBuildPlanRejectsRedirectAlias(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		field      string
		targetKind string
		artifact   bool
	}{
		{name: "stdout output", field: "stdout", targetKind: "output"},
		{name: "stderr output", field: "stderr", targetKind: "output"},
		{name: "stdout input", field: "stdout", targetKind: "input"},
		{name: "stderr input", field: "stderr", targetKind: "input"},
		{name: "stdout artifact output", field: "stdout.artifact", targetKind: "output", artifact: true},
		{name: "stderr artifact output", field: "stderr.artifact", targetKind: "output", artifact: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workingDir := t.TempDir()
			runWorkDir := t.TempDir()
			artifactDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(workingDir, "source.txt"), []byte("source"), 0o600))

			outputPath := "artifact.txt"
			redirectPath := "./source.txt"
			if tt.targetKind == "output" {
				redirectPath = "./artifact.txt"
			}
			if tt.artifact {
				outputPath = "${context.paths.artifacts_dir}/artifact.txt"
				redirectPath = "artifact.txt"
			}
			step := ir.Step{
				ID:      "build",
				Name:    "build",
				Inputs:  []ir.StepInputDeclaration{{Name: "source", Path: "source.txt"}},
				Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: outputPath}},
			}
			switch tt.field {
			case "stdout":
				step.Stdout = redirectPath
			case "stderr":
				step.Stderr = redirectPath
			case "stdout.artifact":
				step.StdoutArtifact = redirectPath
			case "stderr.artifact":
				step.StderrArtifact = redirectPath
			}
			plan, err := NewPlan(step)
			require.NoError(t, err)
			ctx := NewContext(context.Background(), &ir.DAG{
				Name:       "build-test",
				Type:       ir.TypeBuild,
				WorkingDir: workingDir,
			}, "run-1", filepath.Join(workingDir, "dag.log"), WithArtifactDir(artifactDir), WithWorkDir(runWorkDir))

			err = prepareBuildPlan(ctx, plan)
			require.ErrorContains(t, err, tt.field+" path aliases build "+tt.targetKind)
		})
	}
}

func TestPrepareBuildPlanChecksPlainRedirectWhenArtifactRedirectIsSet(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	artifactDir := t.TempDir()
	step := ir.Step{
		ID:             "build",
		Name:           "build",
		Outputs:        []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}},
		Stdout:         "./artifact.txt",
		StdoutArtifact: "step.log",
	}
	plan, err := NewPlan(step)
	require.NoError(t, err)
	ctx := NewContext(context.Background(), &ir.DAG{
		Name:               "build-test",
		Type:               ir.TypeBuild,
		WorkingDir:         workingDir,
		WorkingDirExplicit: true,
	}, "run-1", filepath.Join(workingDir, "dag.log"), WithArtifactDir(artifactDir))

	err = prepareBuildPlan(ctx, plan)
	require.ErrorContains(t, err, "stdout path aliases build output")
}

// Creating the parents of a redirect beneath a declared path would turn that
// file into a directory and break later runs, so the plan must reject it first.
func TestBuildRedirectUnderDeclaredPath(t *testing.T) {
	t.Parallel()

	const inputName, outputName = "source.txt", "result.txt"
	tests := []struct {
		name       string
		parent     string
		targetKind string
	}{
		{name: "Input", parent: inputName, targetKind: "input"},
		{name: "Output", parent: outputName, targetKind: "output"},
		{name: "DeepOutput", parent: filepath.Join(outputName, "logs", "deep"), targetKind: "output"},
	}
	declarations := func(step ir.Step) ir.Step {
		step.Inputs = []ir.StepInputDeclaration{{Name: "source", Path: inputName}}
		step.Outputs = []ir.StepOutputDeclaration{{Name: "result", Path: outputName}}
		return step
	}
	newContext := func(workingDir string) context.Context {
		return NewContext(context.Background(), &ir.DAG{
			Name:               "build-test",
			Type:               ir.TypeBuild,
			WorkingDir:         workingDir,
			WorkingDirExplicit: true,
		}, "run-1", filepath.Join(workingDir, "dag.log"))
	}
	newWorkingDir := func(t *testing.T) string {
		t.Helper()
		workingDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(workingDir, inputName), []byte("source"), 0o600))
		return workingDir
	}

	for _, tt := range tests {
		t.Run(tt.name+"Static", func(t *testing.T) {
			t.Parallel()

			workingDir := newWorkingDir(t)
			plan, err := NewPlan(declarations(ir.Step{
				ID:     "build",
				Name:   "build",
				Stdout: filepath.Join(tt.parent, "build.log"),
			}))
			require.NoError(t, err)

			err = prepareBuildPlan(newContext(workingDir), plan)
			require.ErrorContains(t, err, "stdout path is inside build "+tt.targetKind)
			assert.NoDirExists(t, filepath.Join(workingDir, outputName))
		})

		t.Run(tt.name+"LateResolved", func(t *testing.T) {
			t.Parallel()

			workingDir := newWorkingDir(t)
			plan, err := NewPlan(
				ir.Step{ID: "producer", Name: "producer", Output: "TARGET"},
				declarations(ir.Step{
					ID:      "consumer",
					Name:    "consumer",
					Depends: []string{"producer"},
					Stdout:  "${producer.output}",
				}),
			)
			require.NoError(t, err)
			ctx := newContext(workingDir)
			require.NoError(t, prepareBuildPlan(ctx, plan))

			plan.GetNodeByName("producer").setOutputValue(filepath.Join(workingDir, tt.parent, "build.log"))
			consumer := plan.GetNodeByName("consumer")
			ctx, err = New(&Config{}).setupVariables(ctx, plan, consumer)
			require.NoError(t, err)

			err = validateBuildRuntimeRedirectAliases(ctx, plan, consumer)
			require.ErrorContains(t, err, "stdout path is inside build "+tt.targetKind)
		})
	}
}

func TestValidateBuildRuntimeRedirectAliases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		field      string
		targetKind string
		artifact   bool
		reference  string
	}{
		{name: "stdout input", field: "stdout", targetKind: "input", reference: "$producer.output"},
		{name: "stdout artifact output", field: "stdout.artifact", targetKind: "output", artifact: true, reference: "${producer.output}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			workingDir := t.TempDir()
			artifactDir := t.TempDir()
			sourcePath := filepath.Join(workingDir, "source.txt")
			require.NoError(t, os.WriteFile(sourcePath, []byte("source"), 0o600))

			producer := ir.Step{ID: "producer", Name: "producer", Output: "TARGET"}
			outputPath := "result.txt"
			resolvedRedirect := sourcePath
			consumer := ir.Step{
				ID:      "consumer",
				Name:    "consumer",
				Depends: []string{"producer"},
				Inputs:  []ir.StepInputDeclaration{{Name: "source", Path: "source.txt"}},
			}
			if tt.artifact {
				outputPath = "${context.paths.artifacts_dir}/result.txt"
				resolvedRedirect = "result.txt"
				consumer.StdoutArtifact = tt.reference
			} else {
				consumer.Stdout = tt.reference
			}
			consumer.Outputs = []ir.StepOutputDeclaration{{Name: "result", Path: outputPath}}

			plan, err := NewPlan(producer, consumer)
			require.NoError(t, err)
			ctx := NewContext(context.Background(), &ir.DAG{
				Name:               "build-test",
				Type:               ir.TypeBuild,
				WorkingDir:         workingDir,
				WorkingDirExplicit: true,
			}, "run-1", filepath.Join(workingDir, "dag.log"), WithArtifactDir(artifactDir))
			require.NoError(t, prepareBuildPlan(ctx, plan))

			producerNode := plan.GetNodeByName("producer")
			consumerNode := plan.GetNodeByName("consumer")
			require.NotNil(t, producerNode)
			require.NotNil(t, consumerNode)
			producerNode.setOutputValue(resolvedRedirect)

			runner := New(&Config{})
			ctx, err = runner.setupVariables(ctx, plan, consumerNode)
			require.NoError(t, err)
			err = validateBuildRuntimeRedirectAliases(ctx, plan, consumerNode)
			require.ErrorContains(t, err, tt.field+" path aliases build "+tt.targetKind)
		})
	}
}

func TestEnvironmentWithoutAttemptPathsRecognizesReferenceForms(t *testing.T) {
	t.Parallel()

	values := []string{
		"KEEP=${params.keep}",
		"BRACED_INPUT=${inputs.source}",
		"PLAIN_INPUT=$inputs.source",
		"BRACED_OUTPUT=${outputs.artifact}",
		"PLAIN_OUTPUT=$outputs.artifact",
	}

	assert.Equal(t, []string{"KEEP=${params.keep}"}, environmentWithoutAttemptPaths(values))
	assert.Equal(t, []string{
		"KEEP=${params.keep}",
		"BRACED_INPUT=${inputs.source}",
		"PLAIN_INPUT=$inputs.source",
	}, environmentWithoutAttemptOutputs(values))
}

func TestBuildInputIsAvailableToStepPrecondition(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	inputPath := filepath.Join(workingDir, "source.txt")
	require.NoError(t, os.WriteFile(inputPath, []byte("source"), 0o600))
	step := ir.Step{
		ID:            "build",
		Name:          "build",
		Inputs:        []ir.StepInputDeclaration{{Name: "source", Path: inputPath}},
		Outputs:       []ir.StepOutputDeclaration{{Name: "artifact", Path: filepath.Join(workingDir, "artifact.txt")}},
		Env:           []string{"SOURCE=${inputs.source}"},
		Preconditions: []*ir.Condition{{Condition: `test -f "$SOURCE"`}},
	}
	plan, err := NewPlan(step)
	require.NoError(t, err)
	dag := &ir.DAG{
		Name:               "build-test",
		Type:               ir.TypeBuild,
		WorkingDir:         workingDir,
		WorkingDirExplicit: true,
		Shell:              "sh",
	}
	ctx := NewContext(context.Background(), dag, "run-1", filepath.Join(workingDir, "dag.log"))
	runner := New(&Config{
		DAGRunID:             "run-1",
		MaterializationStore: filematerialization.New(filepath.Join(t.TempDir(), "materializations")),
	})
	node := plan.GetNodeByName(step.Name)
	require.NotNil(t, node)

	ctx, err = runner.setupVariables(ctx, plan, node)
	require.NoError(t, err)
	ctx = runner.setupNodeExecutionEnv(ctx, node)
	ctx, session, err := runner.startBuildSession(ctx, plan, node)
	require.NoError(t, err)
	require.NotNil(t, session)
	t.Cleanup(func() { require.NoError(t, session.Close("")) })

	assert.Equal(t, inputPath, GetEnv(ctx).Inputs["source"])
	assert.Equal(t, inputPath, AllEnvsMap(ctx)["SOURCE"])
	require.NoError(t, node.evalPreconditions(ctx, nil))
}

func TestBuildRunnerFingerprintsResolvedRecipe(t *testing.T) {
	t.Parallel()

	if gort.GOOS == "windows" {
		t.Skip("uses a POSIX shell script")
	}

	dataDir := t.TempDir()
	inputPath := filepath.Join(dataDir, "source.txt")
	outputPath := filepath.Join(dataDir, "artifact.txt")
	require.NoError(t, os.WriteFile(inputPath, []byte("source"), 0o600))
	store := filematerialization.New(filepath.Join(t.TempDir(), "materializations"))

	run := func(runID, version string) ir.BuildExecution {
		t.Helper()
		step := ir.Step{
			ID:       "build",
			Name:     "build",
			Commands: []ir.CommandEntry{{CmdWithArgs: `printf '%s' "${consts.version}" > "${outputs.artifact}"`}},
			Inputs:   []ir.StepInputDeclaration{{Name: "source", Path: inputPath}},
			Outputs:  []ir.StepOutputDeclaration{{Name: "artifact", Path: outputPath}},
		}
		plan, err := NewPlan(step)
		require.NoError(t, err)
		dag := &ir.DAG{
			Name:       "build-test",
			Type:       ir.TypeBuild,
			WorkingDir: dataDir,
			Shell:      "sh",
			Consts:     map[string]any{"version": version},
		}
		ctx := NewContext(
			context.Background(),
			dag,
			runID,
			filepath.Join(t.TempDir(), "dag.log"),
			WithAttemptID(runID+"-attempt"),
			WithWorkDir(t.TempDir()),
		)
		runner := New(&Config{
			DAGRunID:             runID,
			LogDir:               t.TempDir(),
			MaterializationStore: store,
		})
		require.NoError(t, runner.Run(ctx, plan, nil))
		node := plan.GetNodeByName(step.Name)
		require.NotNil(t, node)
		require.NotNil(t, node.State().Build)
		return *node.State().Build
	}

	first := run("run-1", "v1")
	require.Equal(t, ir.BuildDecisionExecute, first.Decision)
	content, err := os.ReadFile(outputPath)
	require.NoError(t, err)
	require.Equal(t, "v1", string(content))

	second := run("run-2", "v1")
	require.Equal(t, ir.BuildDecisionReuse, second.Decision)

	third := run("run-3", "v2")
	require.Equal(t, ir.BuildDecisionExecute, third.Decision)
	require.Equal(t, ir.BuildReasonRecipeChanged, third.Reason)
	content, err = os.ReadFile(outputPath)
	require.NoError(t, err)
	require.Equal(t, "v2", string(content))
}

func TestEvaluateBuildNodeReportsReusePublishFailure(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	workingDir := t.TempDir()
	inputPath := filepath.Join(workingDir, "input.txt")
	outputPath := filepath.Join(workingDir, "output.txt")
	require.NoError(t, os.WriteFile(inputPath, []byte("input"), 0o600))
	dag := &ir.DAG{Name: "build-test", Type: ir.TypeBuild, WorkingDir: workingDir}
	step := ir.Step{
		ID:       "build",
		Name:     "build",
		Commands: []ir.CommandEntry{{Command: "build"}},
		Inputs:   []ir.StepInputDeclaration{{Name: "source", Path: inputPath}},
		Outputs:  []ir.StepOutputDeclaration{{Name: "artifact", Path: outputPath}},
	}
	store := filematerialization.New(filepath.Join(t.TempDir(), "materializations"))
	request := build.PrepareRequest{
		DAG:         dag,
		Step:        step,
		DAGRunID:    "run-1",
		AttemptID:   "attempt-1",
		WorkingDir:  workingDir,
		Shell:       []string{"sh"},
		Environment: map[string]string{},
	}

	first, err := build.Prepare(ctx, store, request)
	require.NoError(t, err)
	require.NoError(t, first.Evaluate(ctx))
	_, stagingPath, err := first.NewAttempt(0)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(stagingPath, []byte("output"), 0o600))
	require.NoError(t, first.Commit(ctx, stagingPath))
	require.NoError(t, first.Close(stagingPath))

	request.DAGRunID = "run-2"
	request.AttemptID = "attempt-2"
	second, err := build.Prepare(ctx, store, request)
	require.NoError(t, err)
	require.NoError(t, second.Evaluate(ctx))
	require.True(t, second.Reused())
	t.Cleanup(func() { require.NoError(t, second.Close("")) })

	plan, err := NewPlan(step)
	require.NoError(t, err)
	node := plan.GetNodeByName(step.Name)
	require.NotNil(t, node)
	node.setStepOutputsValue("{")
	reported := 0
	runner := New(&Config{})

	handled := runner.evaluateBuildNode(ctx, node, second, func() { reported++ })

	require.True(t, handled)
	require.Equal(t, ir.NodeFailed, node.State().Status)
	require.Equal(t, 1, reported)
}

func TestBuildRepeatRemovesUncommittedStagingOutput(t *testing.T) {
	t.Parallel()

	if gort.GOOS == "windows" {
		t.Skip("uses a POSIX shell script")
	}

	workingDir := t.TempDir()
	inputPath := filepath.Join(workingDir, "input.txt")
	outputPath := filepath.Join(workingDir, "artifact.txt")
	counterPath := filepath.Join(workingDir, "counter")
	require.NoError(t, os.WriteFile(inputPath, []byte("input"), 0o600))
	step := ir.Step{
		ID:   "build",
		Name: "build",
		Script: fmt.Sprintf(`
if [ ! -f %q ]; then
  touch %q
  echo partial > "${outputs.artifact}"
  exit 1
fi
echo complete > "${outputs.artifact}"
`, counterPath, counterPath),
		Inputs:  []ir.StepInputDeclaration{{Name: "source", Path: inputPath}},
		Outputs: []ir.StepOutputDeclaration{{Name: "artifact", Path: outputPath}},
		ContinueOn: ir.ContinueOn{
			Failure:     true,
			MarkSuccess: true,
			ExitCode:    []int{1},
		},
		RepeatPolicy: ir.RepeatPolicy{RepeatMode: ir.RepeatModeUntil},
	}
	plan, err := NewPlan(step)
	require.NoError(t, err)
	runner := New(&Config{
		DAGRunID:             "run-1",
		LogDir:               t.TempDir(),
		MaterializationStore: filematerialization.New(filepath.Join(t.TempDir(), "materializations")),
	})
	dag := &ir.DAG{
		Name:               "build-test",
		Type:               ir.TypeBuild,
		WorkingDir:         workingDir,
		WorkingDirExplicit: true,
		Shell:              "sh",
	}
	// touch comes from the host PATH, which steps only see through BaseEnv.
	ctx := config.WithConfig(context.Background(), &config.Config{
		Core: config.Core{BaseEnv: config.NewBaseEnv([]string{"PATH=" + os.Getenv("PATH")})},
	})
	ctx = NewContext(ctx, dag, "run-1", filepath.Join(workingDir, "dag.log"))

	require.NoError(t, runner.Run(ctx, plan, nil))
	content, err := os.ReadFile(outputPath)
	require.NoError(t, err)
	require.Equal(t, "complete\n", string(content))
	stagingFiles, err := filepath.Glob(filepath.Join(workingDir, ".artifact.txt.dagu-*.tmp"))
	require.NoError(t, err)
	require.Empty(t, stagingFiles)
}

func TestPrepareBuildPlanRejectsInferredCycle(t *testing.T) {
	t.Parallel()

	workingDir := t.TempDir()
	first := ir.Step{
		ID:      "first",
		Name:    "first",
		Inputs:  []ir.StepInputDeclaration{{Name: "second", Path: "second.txt"}},
		Outputs: []ir.StepOutputDeclaration{{Name: "first", Path: "first.txt"}},
	}
	second := ir.Step{
		ID:      "second",
		Name:    "second",
		Inputs:  []ir.StepInputDeclaration{{Name: "first", Path: "first.txt"}},
		Outputs: []ir.StepOutputDeclaration{{Name: "second", Path: "second.txt"}},
	}
	plan, err := NewPlan(first, second)
	require.NoError(t, err)
	ctx := NewContext(context.Background(), &ir.DAG{
		Name:       "build-test",
		Type:       ir.TypeBuild,
		WorkingDir: workingDir,
	}, "run-1", filepath.Join(workingDir, "dag.log"))

	err = prepareBuildPlan(ctx, plan)
	require.ErrorIs(t, err, ErrCyclicPlan)
	firstNode := plan.GetNodeByName("first")
	secondNode := plan.GetNodeByName("second")
	require.NotNil(t, firstNode)
	require.NotNil(t, secondNode)
	assert.True(t, plan.IsInferredDependency(secondNode.ID(), firstNode.ID()))
	assert.False(t, plan.IsInferredDependency(firstNode.ID(), secondNode.ID()))
	assert.Empty(t, plan.Dependents(firstNode.ID()))
	assert.Equal(t, []int{secondNode.ID()}, plan.Dependencies(firstNode.ID()))
}

// report must not release the sender until the receiver has acknowledged the
// update, so a node's status reaches durable storage before execution
// continues past it.
func TestReportWaitsForAck(t *testing.T) {
	t.Parallel()

	r := New(&Config{})
	ch := make(chan ProgressUpdate)
	node := &Node{}

	returned := make(chan struct{})
	go func() {
		r.report(context.Background(), ch, node)
		close(returned)
	}()

	update := <-ch
	require.Same(t, node, update.Node)
	select {
	case <-returned:
		t.Fatal("report returned before the update was acknowledged")
	case <-time.After(50 * time.Millisecond):
	}

	update.Ack(nil)
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("report did not return after the update was acknowledged")
	}
}

// A receiver that reports a persistence failure must not change the run
// outcome: the terminal status write decides that.
func TestReportKeepsRunOutcomeOnAckError(t *testing.T) {
	t.Parallel()

	r := New(&Config{})
	ch := make(chan ProgressUpdate)
	go func() {
		update := <-ch
		update.Ack(errors.New("sync error"))
	}()

	r.report(context.Background(), ch, &Node{})
	require.False(t, r.isError())
}

// A receiver that never acknowledges must not pin the sender for the rest of
// the run; a cancelled context releases it.
func TestReportStopsWaitingOnContextDone(t *testing.T) {
	t.Parallel()

	r := New(&Config{})
	ch := make(chan ProgressUpdate)
	go func() { <-ch }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan struct{})
	go func() {
		r.report(ctx, ch, &Node{})
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("report did not return after the context was cancelled")
	}
}

// A nil progress channel is the "nobody is listening" case and must never
// block, so senders can stay unconditional.
func TestReportWithoutChannelDoesNotBlock(t *testing.T) {
	t.Parallel()

	New(&Config{}).report(context.Background(), nil, &Node{})
}

// A sender that stopped waiting must not wedge the receiver: the ack it
// abandoned is still buffered, so a later one is dropped rather than blocking
// the goroutine that drives every other node's status write.
func TestAckDoesNotBlockAfterSenderAbandonsWait(t *testing.T) {
	t.Parallel()

	r := New(&Config{})
	ch := make(chan ProgressUpdate)
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		r.report(ctx, ch, &Node{})
	}()

	update := <-ch
	acked := make(chan struct{})
	go func() {
		update.Ack(nil)
		update.Ack(nil)
		close(acked)
	}()

	select {
	case <-acked:
	case <-time.After(time.Second):
		t.Fatal("Ack blocked after the sender stopped waiting")
	}
}

func TestResolveHumanTaskArtifacts(t *testing.T) {
	newContext := func(entries map[string]string) context.Context {
		ctx := runctx.NewContext(context.Background(), &ir.DAG{Name: "test-dag"}, "", "")
		env := NewEnv(ctx, ir.Step{Name: "review"})
		env.Scope = env.Scope.WithEntries(entries, cmnvalue.EnvSourceStepEnv)
		return WithEnv(ctx, env)
	}

	t.Run("ResolvesReferences", func(t *testing.T) {
		ctx := newContext(map[string]string{"OUT": "reports"})

		got, err := resolveHumanTaskArtifacts(ctx, []string{"${OUT}/report.html", "changes.diff"})

		require.NoError(t, err)
		assert.Equal(t, []string{"reports/report.html", "changes.diff"}, got)
	})

	// Two distinct templates can collapse to one path, which must not fail the
	// task or render the same reference twice.
	t.Run("DeduplicatesResolvedPaths", func(t *testing.T) {
		ctx := newContext(map[string]string{"A": "reports", "B": "reports"})

		got, err := resolveHumanTaskArtifacts(ctx, []string{"${A}/r.html", "changes.diff", "${B}/r.html"})

		require.NoError(t, err)
		assert.Equal(t, []string{"reports/r.html", "changes.diff"}, got)
	})

	t.Run("RejectsResolvedEmptyPath", func(t *testing.T) {
		ctx := newContext(map[string]string{"OUT": ""})

		_, err := resolveHumanTaskArtifacts(ctx, []string{"${OUT}"})

		require.ErrorContains(t, err, "must not be empty")
	})

	t.Run("NoArtifacts", func(t *testing.T) {
		got, err := resolveHumanTaskArtifacts(newContext(nil), nil)

		require.NoError(t, err)
		assert.Nil(t, got)
	})

	// A reference can carry path segments that the authored literal never had,
	// so the resolved value must be re-checked against the artifact-path rules.
	t.Run("RejectsResolvedEscape", func(t *testing.T) {
		ctx := newContext(map[string]string{"OUT": "../../etc"})

		_, err := resolveHumanTaskArtifacts(ctx, []string{"${OUT}/passwd"})

		require.ErrorContains(t, err, "parent directory")
	})

	t.Run("RejectsResolvedAbsolutePath", func(t *testing.T) {
		ctx := newContext(map[string]string{"OUT": "/etc"})

		_, err := resolveHumanTaskArtifacts(ctx, []string{"${OUT}/passwd"})

		require.ErrorContains(t, err, "must be relative")
	})
}

// A dependent can start while the finish of its dependency is being recorded:
// the status of the dependency is final before its finish time is set. The
// start of the dependent then moves to that finish.
func TestRunner_ClampDependentStarts(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	finished := base.Add(50 * time.Millisecond)

	dep := NewNode(ir.Step{Name: "dep"}, NodeState{Status: ir.NodeSucceeded, StartedAt: base, FinishedAt: finished})
	early := NewNode(ir.Step{Name: "early", Depends: []string{"dep"}}, NodeState{
		Status:     ir.NodeSucceeded,
		StartedAt:  base.Add(30 * time.Millisecond),
		FinishedAt: base.Add(40 * time.Millisecond),
	})
	late := NewNode(ir.Step{Name: "late", Depends: []string{"dep"}}, NodeState{
		Status:    ir.NodeRunning,
		StartedAt: base.Add(80 * time.Millisecond),
	})
	// A dependent that kept the times of an earlier run, as in a step retry
	// without its downstream steps.
	kept := NewNode(ir.Step{Name: "kept", Depends: []string{"dep"}}, NodeState{
		Status:     ir.NodeSucceeded,
		StartedAt:  base.Add(-time.Hour),
		FinishedAt: base.Add(-59 * time.Minute),
	})
	plan, err := NewPlanFromNodes(dep, early, late, kept)
	require.NoError(t, err)

	New(&Config{}).clampDependentStarts(plan, plan.GetNodeByName("dep"))

	state := plan.GetNodeByName("early").State()
	assert.True(t, state.StartedAt.Equal(finished), "start %s", state.StartedAt)
	assert.False(t, state.FinishedAt.Before(state.StartedAt), "finish before start")
	assert.True(t, plan.GetNodeByName("late").State().StartedAt.Equal(base.Add(80*time.Millisecond)))
	keptState := plan.GetNodeByName("kept").State()
	assert.True(t, keptState.StartedAt.Equal(base.Add(-time.Hour)), "start %s", keptState.StartedAt)
	assert.True(t, keptState.FinishedAt.Equal(base.Add(-59*time.Minute)), "finish %s", keptState.FinishedAt)
}

// An abort or timeout that interrupts the final condition evaluation owns the
// outcome; on_limit: fail must not turn that interrupted check into a failed
// step.
func TestFailRepeatLimitInterruptedCheck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ctx = WithEnv(ctx, NewEnv(ctx, ir.Step{}))
	cancel()

	node := NewNode(ir.Step{Name: "poll"}, NodeState{Status: ir.NodeSucceeded})
	rp := ir.RepeatPolicy{
		RepeatMode: ir.RepeatModeUntil,
		Limit:      2,
		OnLimit:    ir.RepeatOnLimitFail,
		Condition:  &ir.Condition{Condition: "not-a-number", Expected: "num:>=1"},
	}

	r := &Runner{}
	r.failRepeatLimit(ctx, node, rp, nil)

	require.NotNil(t, ctx.Err())
	assert.Equal(t, ir.NodeSucceeded, node.State().Status,
		"an interrupted check must be left to the abort/timeout outcome")
}

// A graceful `dagu stop` sets the runner's canceled flag without canceling
// ctx. The final condition evaluation must then leave the outcome to the
// stop, not mark the step as failed by on_limit: fail.
func TestFailRepeatLimitGracefulStop(t *testing.T) {
	ctx := WithEnv(context.Background(), NewEnv(context.Background(), ir.Step{}))

	node := NewNode(ir.Step{Name: "poll"}, NodeState{Status: ir.NodeSucceeded})
	rp := ir.RepeatPolicy{
		RepeatMode: ir.RepeatModeUntil,
		Limit:      2,
		OnLimit:    ir.RepeatOnLimitFail,
		Condition:  &ir.Condition{Condition: "0", Expected: "num:>=1"},
	}

	r := &Runner{canceled: 1}
	r.failRepeatLimit(ctx, node, rp, nil)

	require.Nil(t, ctx.Err())
	assert.Equal(t, ir.NodeSucceeded, node.State().Status,
		"a graceful stop must be left to the abort outcome")
}

// argsRecorder is an executor that records the arguments of each execution
// and fails the first one.
type argsRecorder struct {
	args     []string
	attempts *[][]string
}

func (*argsRecorder) SetStdout(io.Writer) {}

func (*argsRecorder) SetStderr(io.Writer) {}

func (*argsRecorder) Kill(os.Signal) error { return nil }

func (e *argsRecorder) Run(context.Context) error {
	*e.attempts = append(*e.attempts, e.args)
	if len(*e.attempts) == 1 {
		return errors.New("transient failure")
	}
	return nil
}

// Each attempt has paths of its own, such as DAGU_OUTPUT_FILE, which the
// attempt removes at its end. A retry resolves the arguments again, so that
// they name the paths of the new attempt.
func TestRetryResolvesArgsAgain(t *testing.T) {
	t.Parallel()

	var attempts [][]string
	executorType := "test-args-recorder"
	runtimeexec.RegisterExecutor(executorType, func(_ context.Context, step ir.Step) (runtimeexec.Executor, error) {
		return &argsRecorder{args: step.Commands[0].Args, attempts: &attempts}, nil
	}, nil, registry.ExecutorCapabilities{})
	t.Cleanup(func() { runtimeexec.UnregisterExecutor(executorType) })

	step := ir.Step{
		Name:           "publish",
		Commands:       []ir.CommandEntry{{Command: "publish", Args: []string{"${" + runenv.EnvKeyDAGUOutputFile + "}"}}},
		ExecutorConfig: ir.ExecutorConfig{Type: executorType},
		RetryPolicy:    ir.RetryPolicy{Limit: 1, Interval: time.Millisecond},
	}
	plan, err := NewPlan(step)
	require.NoError(t, err)
	logDir := t.TempDir()
	ctx := NewContext(context.Background(), &ir.DAG{Name: "retry", Steps: []ir.Step{step}}, "run-1", filepath.Join(logDir, "run.log"))

	require.NoError(t, New(&Config{LogDir: logDir}).Run(ctx, plan, nil))

	require.Len(t, attempts, 2)
	require.Len(t, attempts[0], 1)
	require.Len(t, attempts[1], 1)
	assert.NotEmpty(t, attempts[1][0])
	assert.NotEqual(t, attempts[0][0], attempts[1][0])
}

type statusDeterminingExec struct {
	status ir.NodeStatus
}

func (*statusDeterminingExec) SetStdout(io.Writer) {}
func (*statusDeterminingExec) SetStderr(io.Writer) {}
func (*statusDeterminingExec) Kill(os.Signal) error {
	return nil
}
func (*statusDeterminingExec) Run(context.Context) error { return nil }
func (e *statusDeterminingExec) DetermineNodeStatus() (ir.NodeStatus, error) {
	return e.status, nil
}

type testExecutorOverrides map[string]func() runtimeexec.Executor

func (m testExecutorOverrides) Executor(_ context.Context, step ir.Step) (runtimeexec.Executor, bool) {
	fn, ok := m[step.Name]
	if !ok {
		return nil, false
	}
	return fn(), true
}

// Node preparation failures belong to the node (not global lastError), so
// forgetting that node's error clears it while preserving unrelated failures.
func TestRunner_PrepareFailureScopedToNode(t *testing.T) {
	for _, tc := range []struct {
		name               string
		withUnrelatedError bool
	}{
		{"ForgetClearsPrepareFailure", false},
		{"PreservesUnrelatedNodeFailure", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []ir.Step{{Name: "fanout"}, {Name: "other"}}
			plan, err := NewPlan(steps...)
			require.NoError(t, err)
			r := New(&Config{})
			otherErr := errors.New("unrelated failure")
			prepErr := errors.New("prepare failed")

			if tc.withUnrelatedError {
				r.recordNodeError(plan.GetNodeByName("other"), otherErr)
			}
			r.recordNodeError(plan.GetNodeByName("fanout"), prepErr)

			r.mu.Lock()
			r.forgetNodeError(plan.GetNodeByName("fanout"))
			r.mu.Unlock()
			r.settleNodeErrors()

			if tc.withUnrelatedError {
				require.ErrorIs(t, r.lastError, otherErr)
			} else {
				require.NoError(t, r.lastError)
			}
		})
	}
}

// Ordinary runs (not a reopened finished parallel step) must keep their
// existing ErrUpstreamAborted behavior when an aborted step blocks a dependent.
func TestUpstreamAbortedPreservedForOrdinaryRun(t *testing.T) {
	dir := t.TempDir()
	steps := []ir.Step{
		{Name: "a", ExecutorConfig: ir.ExecutorConfig{Type: "command"}},
		{Name: "b", Depends: []string{"a"}, ExecutorConfig: ir.ExecutorConfig{Type: "command"}},
	}
	plan, err := NewPlan(steps...)
	require.NoError(t, err)
	runner := New(&Config{
		LogDir: dir,
		ExecutorOverride: testExecutorOverrides{
			"a": func() runtimeexec.Executor { return &statusDeterminingExec{status: ir.NodeAborted} },
			"b": func() runtimeexec.Executor { return &statusDeterminingExec{status: ir.NodeSucceeded} },
		},
	})
	ctx := NewContext(t.Context(), &ir.DAG{Name: "ordinary-abort", WorkingDir: dir, Steps: steps}, "run-1", "")
	err = runner.Run(ctx, plan, nil)
	require.ErrorIs(t, err, ErrUpstreamAborted)
	assert.Equal(t, ir.Failed, runner.Status(ctx, plan))
	assert.Equal(t, ir.NodeAborted, plan.GetNodeByName("a").Status())
	assert.Equal(t, ir.NodeAborted, plan.GetNodeByName("b").Status())
}

// When Node.Prepare succeeds in outputs.setup (opening log handles and
// registering a RunSecrets watcher) and then fails in setupRetryPolicy,
// Prepare must release the opened handles and stop the watcher without
// overwriting the original prepare error.
func TestPrepareFailureReleasesOutputsAndWatcher(t *testing.T) {
	dir := t.TempDir()
	runSecrets := runctx.NewRunSecrets(nil, nil)
	step := ir.Step{
		Name: "fanout",
		RetryPolicy: ir.RetryPolicy{
			LimitStr: "not-a-number",
		},
	}
	dag := &ir.DAG{Name: "prep-cleanup", WorkingDir: dir, Steps: []ir.Step{step}}
	ctx := NewContext(t.Context(), dag, "run-1", "", WithRunSecrets(runSecrets))
	ctx = WithEnv(ctx, NewEnv(ctx, step))

	node := NewNode(step, NodeState{})
	err := node.Prepare(ctx, dir, "run-1")
	require.ErrorContains(t, err, "failed to setup retry policy")

	node.outputs.mu.Lock()
	closed := node.outputs.closed
	stdoutFile := node.outputs.stdoutFile
	stderrFile := node.outputs.stderrFile
	stopWatch := node.outputs.stopSecretWatch
	node.outputs.mu.Unlock()

	assert.True(t, closed, "outputs must be closed on prepare failure")
	assert.Nil(t, stdoutFile, "stdout file handle must be released")
	assert.Nil(t, stderrFile, "stderr file handle must be released")
	assert.Nil(t, stopWatch, "secret watcher must be stopped and cleared")

	// Verify closePreparedOutputs never overwrites an existing node error or
	// status even when closing encounters an error (e.g. a pre-closed fd).
	closedPipeR, closedPipeW, pipeErr := os.Pipe()
	require.NoError(t, pipeErr)
	require.NoError(t, closedPipeR.Close())
	require.NoError(t, closedPipeW.Close())

	origErr := errors.New("original error")
	node.SetStatus(ir.NodePartiallySucceeded)
	node.SetError(origErr)
	node.outputs.mu.Lock()
	node.outputs.closed = false
	node.outputs.stdoutFile = closedPipeW
	node.outputs.mu.Unlock()

	node.closePreparedOutputs(ctx)

	assert.Equal(t, ir.NodePartiallySucceeded, node.Status())
	assert.Equal(t, origErr, node.Error())
	node.outputs.mu.Lock()
	assert.True(t, node.outputs.closed)
	assert.Nil(t, node.outputs.stdoutFile)
	node.outputs.mu.Unlock()
}
