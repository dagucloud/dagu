// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package subflow_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runctx"
	runtimeexec "github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/runtime/modelusage"
	"github.com/dagucloud/dagu/v3/internal/runtime/workspacebundle"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator/subflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var _ dispatch.Dispatcher = (*mockDispatcher)(nil)

func TestRunnerShouldRun(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{}
	validReq := runtimeexec.SubWorkflowRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-1",
	}

	tests := []struct {
		name   string
		runner *subflow.Runner
		req    runtimeexec.SubWorkflowRequest
		want   bool
	}{
		{
			name: "nil runner",
			req:  validReq,
			want: false,
		},
		{
			name:   "missing dispatcher",
			runner: subflow.New(nil, config.ExecutionModeDistributed),
			req:    validReq,
			want:   false,
		},
		{
			name:   "missing child DAG",
			runner: subflow.New(dispatcher, config.ExecutionModeDistributed),
			req: runtimeexec.SubWorkflowRequest{
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
			},
			want: false,
		},
		{
			name:   "missing run ID",
			runner: subflow.New(dispatcher, config.ExecutionModeDistributed),
			req: runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child"},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
			},
			want: false,
		},
		{
			name:   "missing root DAG run",
			runner: subflow.New(dispatcher, config.ExecutionModeDistributed),
			req: runtimeexec.SubWorkflowRequest{
				DAG:   &ir.DAG{Name: "child"},
				RunID: "child-1",
			},
			want: false,
		},
		{
			name:   "retry under a running parent uses distributed path",
			runner: subflow.New(dispatcher, config.ExecutionModeDistributed),
			req: runtimeexec.SubWorkflowRequest{
				DAG:        validReq.DAG,
				RootDAGRun: validReq.RootDAGRun,
				RunID:      validReq.RunID,
				RetryPath:  dagrun.RetryPath{Live: true, Step: "work"},
			},
			want: true,
		},
		{
			name:   "force local wins over distributed mode and selector",
			runner: subflow.New(dispatcher, config.ExecutionModeDistributed),
			req: runtimeexec.SubWorkflowRequest{
				DAG:            &ir.DAG{Name: "child", ForceLocal: true},
				RootDAGRun:     ir.NewDAGRunRef("parent", "root-1"),
				RunID:          "child-1",
				WorkerSelector: map[string]string{"role": "gpu"},
			},
			want: false,
		},
		{
			name:   "worker selector uses distributed path in local mode",
			runner: subflow.New(dispatcher, config.ExecutionModeLocal),
			req: runtimeexec.SubWorkflowRequest{
				DAG:            &ir.DAG{Name: "child"},
				RootDAGRun:     ir.NewDAGRunRef("parent", "root-1"),
				RunID:          "child-1",
				WorkerSelector: map[string]string{"role": "gpu"},
			},
			want: true,
		},
		{
			name:   "distributed default mode uses distributed path",
			runner: subflow.New(dispatcher, config.ExecutionModeDistributed),
			req:    validReq,
			want:   true,
		},
		{
			name:   "bound child stays local in distributed mode",
			runner: subflow.New(dispatcher, config.ExecutionModeDistributed),
			req: runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child", NodeRequired: true},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
				Node:       "web01",
			},
			want: false,
		},
		{
			name:   "child bound to a worker node goes to that worker in local mode",
			runner: subflow.New(dispatcher, config.ExecutionModeLocal),
			req: runtimeexec.SubWorkflowRequest{
				DAG:            &ir.DAG{Name: "child", NodeRequired: true},
				RootDAGRun:     ir.NewDAGRunRef("parent", "root-1"),
				RunID:          "child-1",
				Node:           "tokyo-gw",
				TargetWorkerID: "tokyo-gw",
				TargetNodes:    []string{"tokyo-gw"},
			},
			want: true,
		},
		{
			name:   "local default mode stays local without selector",
			runner: subflow.New(dispatcher, config.ExecutionModeLocal),
			req:    validReq,
			want:   false,
		},
		{
			name:   "source-less dependencies use distributed path in local mode",
			runner: subflow.New(dispatcher, config.ExecutionModeLocal),
			req: runtimeexec.SubWorkflowRequest{
				DAG: &ir.DAG{
					Name: "child",
					Steps: []ir.Step{{
						Dependencies: []string{"input.txt"},
					}},
				},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
			},
			want: true,
		},
		{
			name:   "workspace keeps source-less dependencies local",
			runner: subflow.New(dispatcher, config.ExecutionModeLocal),
			req: runtimeexec.SubWorkflowRequest{
				DAG: &ir.DAG{
					Name: "child",
					Steps: []ir.Step{{
						Dependencies: []string{"input.txt"},
					}},
				},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
				Workspace:  &runtimeexec.SubWorkflowWorkspace{},
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, tt.runner.ShouldRun(context.Background(), tt.req))
		})
	}
}

// The files that another DAG of the parent's file needs do not send a child to
// a worker.
func TestRunnerShouldRunLocalDAG(t *testing.T) {
	t.Parallel()

	parent := &ir.DAG{Name: "parent", LocalDAGs: map[string]*ir.DAG{
		"child": {Name: "child", YamlData: []byte("name: child\nsteps:\n  - run: ls\n")},
		"build": {Name: "build", Steps: []ir.Step{{Dependencies: []string{"input.txt"}}}},
	}}
	ctx := runctx.WithContext(context.Background(), runctx.Context{DAG: parent})
	runner := subflow.New(&mockDispatcher{}, config.ExecutionModeLocal)
	for name, want := range map[string]bool{"child": false, "build": true} {
		child, err := runtimeexec.NewSubDAGExecutor(ctx, name)
		require.NoError(t, err)
		t.Cleanup(func() { _ = child.Cleanup(ctx) })
		assert.Equal(t, want, runner.ShouldRun(ctx, runtimeexec.SubWorkflowRequest{
			DAG: child.DAG, ParentDAG: parent, RootDAGRun: ir.NewDAGRunRef("parent", "root-1"), RunID: "child-1",
		}), name)
	}
}

func TestRunnerRunDispatchesWorkflowRequest(t *testing.T) {
	t.Parallel()

	outputValue := `{"typed":true}`
	var outputVars collections.SyncMap
	outputVars.Store("RESULT", "RESULT=ok")

	dispatcher := &mockDispatcher{
		statuses: []*dispatch.DAGRunStatusResult{
			{Found: false},
			{
				Found: true,
				Status: &ir.DAGRunStatus{
					Name:     "child",
					DAGRunID: "child-1",
					Status:   ir.Succeeded,
					Params:   "ITEM=1",
					Nodes: []*ir.Node{
						{
							OutputVariables: &outputVars,
							OutputsValue:    &outputValue,
						},
					},
				},
			},
		},
	}
	runner := newFastRunner(dispatcher)

	req := runtimeexec.SubWorkflowRequest{
		DAG: &ir.DAG{
			Name:           "child",
			YamlData:       []byte("name: child"),
			BaseConfigData: []byte("child-base"),
		},
		ParentDAG: &ir.DAG{
			Name:           "parent",
			BaseConfigData: []byte("parent-base"),
		},
		RootDAGRun:        ir.NewDAGRunRef("parent", "root-1"),
		ParentDAGRun:      ir.NewDAGRunRef("parent", "parent-1"),
		RunID:             "child-1",
		Params:            "ITEM=1",
		WorkerSelector:    map[string]string{"role": "gpu"},
		ExternalStepRetry: true,
	}

	result, err := runner.Run(context.Background(), req)
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, dispatcher.dispatches, 1)
	task := dispatcher.dispatches[0]
	assert.Equal(t, dispatch.DispatchOperationStart, task.Operation)
	assert.Equal(t, ir.TriggerTypeSubDAG, task.TriggerType)
	assert.Equal(t, "child-1", task.DAGRunID)
	assert.Equal(t, "child", task.Target)
	assert.Equal(t, "ITEM=1", task.Params)
	assert.Equal(t, "parent", task.RootDAGRunName)
	assert.Equal(t, "root-1", task.RootDAGRunID)
	assert.Equal(t, "parent", task.ParentDAGRunName)
	assert.Equal(t, "parent-1", task.ParentDAGRunID)
	assert.Equal(t, "child-base", task.BaseConfig)
	assert.Equal(t, map[string]string{"role": "gpu"}, task.WorkerSelector)
	assert.True(t, task.ExternalStepRetry)

	assert.Equal(t, ir.Succeeded, result.Status)
	assert.Equal(t, "ok", result.Outputs["RESULT"])
	assert.Equal(t, true, result.OutputValues["typed"])
}

// The parent gets the results that the child's DAG declares as typed values, from
// the status of a run that ended just now and of one that it does not run again.
func TestRunnerRunReturnsResults(t *testing.T) {
	t.Parallel()

	published, late := `{"orders":"12","report":"{\"ok\":true}"}`, `{"total":99,"extra":"kept"}`
	succeeded := &dispatch.DAGRunStatusResult{Found: true, Status: &ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-1", Status: ir.Succeeded,
		DAGOutputs: map[string]ir.DAGOutput{
			"total":  {Step: "count", Output: "orders"},
			"report": {Step: "count", Output: "report"},
		},
		Nodes: []*ir.Node{
			{
				Step: ir.Step{ID: "count", Outputs: []ir.StepOutputDeclaration{
					{Name: "orders"}, {Name: "report", Type: ir.StepDeclaredOutputTypeJSON},
				}},
				Status: ir.NodeSucceeded, StepOutputsValue: &published,
			},
			{Step: ir.Step{ID: "late"}, Status: ir.NodeSucceeded, OutputsValue: &late},
		},
	}}

	for name, tc := range map[string]struct {
		statuses []*dispatch.DAGRunStatusResult
		reuse    bool
	}{
		"Ended":  {statuses: []*dispatch.DAGRunStatusResult{{Found: false}, succeeded}},
		"Reused": {statuses: []*dispatch.DAGRunStatusResult{succeeded}, reuse: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			result, err := newFastRunner(&mockDispatcher{statuses: tc.statuses}).Run(t.Context(), runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
				Reuse:      tc.reuse,
			})
			require.NoError(t, err)
			assert.Equal(t, map[string]any{
				"total": "12", "report": map[string]any{"ok": true}, "extra": "kept",
			}, result.OutputValues)
		})
	}
}

// A name that the child's DAG declares does not reach the parent as a variable when
// it has no result, so that no reader takes the variable for the result.
func TestRunnerRunOmitsMissingResult(t *testing.T) {
	t.Parallel()

	variables := &collections.SyncMap{}
	variables.Store("TOTAL", "TOTAL=99")
	variables.Store("OTHER", "OTHER=kept")
	result, err := newFastRunner(&mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{{Found: true, Status: &ir.DAGRunStatus{
		Name: "child", DAGRunID: "child-1", Status: ir.Succeeded,
		DAGOutputs: map[string]ir.DAGOutput{"TOTAL": {Step: "count", Output: "orders"}},
		Nodes: []*ir.Node{
			{Step: ir.Step{ID: "count"}, Status: ir.NodeSkipped},
			{Step: ir.Step{ID: "late"}, Status: ir.NodeSucceeded, OutputVariables: variables},
		},
	}}}}).Run(t.Context(), runtimeexec.SubWorkflowRequest{
		DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-1",
		Reuse:      true,
	})
	require.NoError(t, err)
	assert.Empty(t, result.OutputValues)
	assert.Equal(t, map[string]string{"OTHER": "kept"}, result.Outputs)
}

// A child on a worker gets, of the secrets of its parent run, the values that
// its params, passed env or parallel item carry, in any spelling, so that it
// masks them and keeps them from its agent.run steps. It gets no other secret
// of the parent run (Spec 103).
func TestRunnerRunCarriesParentSecrets(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{
		statuses: []*dispatch.DAGRunStatusResult{
			{Found: false},
			{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Succeeded}},
		},
	}
	runner := newFastRunner(dispatcher)

	_, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
		DAG:           &ir.DAG{Name: "child", YamlData: []byte("name: child")},
		RootDAGRun:    ir.NewDAGRunRef("parent", "root-1"),
		ParentDAGRun:  ir.NewDAGRunRef("parent", "parent-1"),
		RunID:         "child-1",
		Params:        "TOKEN=in-params",
		PassedEnv:     []string{`BODY={"key":"in-\"env\""}`},
		ParallelItem:  "in-item",
		ParentSecrets: []string{"in-params", `in-"env"`, "in-item", "not-sent"},
	})
	require.NoError(t, err)

	require.Len(t, dispatcher.dispatches, 1)
	assert.Equal(t, []string{"in-params", `in-"env"`, "in-item"}, dispatcher.dispatches[0].ParentSecrets)
}

// A child bound to a worker node is dispatched to that worker with its node,
// and a command step's child carries the step and the parent's params.
func TestRunnerRunDispatchesBoundWorkerChild(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
		{Found: false},
		{Found: true, Status: &ir.DAGRunStatus{Name: "parent", DAGRunID: "child-1", Status: ir.Succeeded}},
	}}
	runner := newFastRunner(dispatcher)
	parent := &ir.DAG{Name: "parent", YamlData: []byte("name: parent"), Params: []string{"version=1.2"}}

	_, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
		DAG:            parent,
		ParentDAG:      parent,
		RootDAGRun:     ir.NewDAGRunRef("parent", "root-1"),
		ParentDAGRun:   ir.NewDAGRunRef("parent", "root-1"),
		RunID:          "child-1",
		Node:           "tokyo-gw",
		TargetWorkerID: "tokyo-gw",
		NodeStep:       "deploy",
		TargetNodes:    []string{"tokyo-gw", "web01"},
	})
	require.NoError(t, err)

	require.Len(t, dispatcher.dispatches, 1)
	task := dispatcher.dispatches[0]
	assert.Equal(t, "tokyo-gw", task.TargetWorkerID)
	assert.Equal(t, "tokyo-gw", task.BoundNode)
	assert.Equal(t, "deploy", task.NodeStep)
	assert.Equal(t, []string{"tokyo-gw", "web01"}, task.TargetNodes, "the child keeps its parent's node list")
	assert.Equal(t, `version="1.2"`, task.Params)
}

// A dispatched child carries the skills its definition lists. The definition
// of a local DAG or of a command step with nodes holds the parent's documents,
// so it also carries the parent's skills; another child carries its own only.
func TestRunnerRunDispatchesTheSkillsOfTheChild(t *testing.T) {
	t.Parallel()

	withSkills := func(name string, skills ...string) *ir.DAG {
		dag := &ir.DAG{Name: name, YamlData: []byte("name: " + name)}
		for _, skill := range skills {
			dag.Steps = append(dag.Steps, ir.Step{LLM: &ir.LLMConfig{Skills: []ir.SkillEntry{{Name: skill}}}})
		}
		return dag
	}
	local := withSkills("helper", "helper-skill")
	parent := withSkills("parent", "parent-skill")
	parent.LocalDAGs = map[string]*ir.DAG{"helper": local}
	tests := []struct {
		name     string
		child    *ir.DAG
		nodeStep string
		want     []string
	}{
		{name: "OtherDAG", child: withSkills("other", "other-skill"), want: []string{"other-skill"}},
		{name: "LocalDAG", child: local, want: []string{"helper-skill", "parent-skill"}},
		{name: "NodeStep", child: withSkills("parent"), nodeStep: "deploy", want: []string{"helper-skill", "parent-skill"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
				{Found: false},
				{Found: true, Status: &ir.DAGRunStatus{Name: tt.child.Name, DAGRunID: "child-1", Status: ir.Succeeded}},
			}}
			_, err := newFastRunner(dispatcher).Run(context.Background(), runtimeexec.SubWorkflowRequest{
				DAG:            tt.child,
				ParentDAG:      parent,
				RootDAGRun:     ir.NewDAGRunRef("parent", "root-1"),
				ParentDAGRun:   ir.NewDAGRunRef("parent", "root-1"),
				RunID:          "child-1",
				TargetWorkerID: "tokyo-gw",
				NodeStep:       tt.nodeStep,
			})
			require.NoError(t, err)

			require.Len(t, dispatcher.dispatches, 1)
			var names []string
			for _, entry := range dispatcher.dispatches[0].Skills {
				names = append(names, entry.Name)
			}
			assert.Equal(t, tt.want, names)
		})
	}
}

func TestRunnerRunReportsUnmetRootPrecondition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		status  ir.DAGRunStatus
		want    bool
		wantErr bool
	}{
		{
			name: "aborted because precondition was not met",
			status: ir.DAGRunStatus{
				Status: ir.Aborted,
				Preconditions: []ir.ConditionResult{
					{Error: "condition was not met"},
				},
			},
			want: true,
		},
		{
			name: "aborted after preconditions passed",
			status: ir.DAGRunStatus{
				Status: ir.Aborted,
				Preconditions: []ir.ConditionResult{
					{Condition: ir.Condition{Condition: "ready", Expected: "ready"}},
				},
			},
		},
		{
			name: "precondition evaluation failed",
			status: ir.DAGRunStatus{
				Status: ir.Failed,
				Preconditions: []ir.ConditionResult{
					{Error: "failed to evaluate condition"},
				},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dispatcher := &mockDispatcher{
				statuses: []*dispatch.DAGRunStatusResult{
					{Found: false},
					{Found: true, Status: &tt.status},
				},
			}
			runner := newFastRunner(dispatcher)

			result, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
			})
			assert.Equal(t, tt.wantErr, err != nil)
			require.NotNil(t, result)
			assert.Equal(t, tt.want, result.PreconditionNotMet)
		})
	}
}

// A failed child returns the error of the step that failed last, so the
// parent step reads the same exit code as from a child run in its process.
// The result also tells how far the child got and when it ran, for the
// records of a step with nodes.
func TestRunnerRunReturnsFailedChildError(t *testing.T) {
	t.Parallel()

	failedNode := func(name, err, finishedAt string) *ir.Node {
		return &ir.Node{Step: ir.Step{Name: name}, Status: ir.NodeFailed, Error: err, FinishedAt: finishedAt}
	}
	tests := []struct {
		name           string
		status         ir.DAGRunStatus
		wantErr        string
		wantSteps      ir.StepProgress
		wantFailedStep string
		wantUnsettled  bool
		wantIncomplete bool
	}{
		{
			name:           "incomplete",
			status:         ir.DAGRunStatus{Status: ir.Aborted, Incomplete: true, Error: "steps left"},
			wantErr:        "steps left",
			wantIncomplete: true,
		},
		{
			name:   "stopped",
			status: ir.DAGRunStatus{Status: ir.Aborted},
		},
		{
			name: "last failed step",
			status: ir.DAGRunStatus{Status: ir.Failed, Nodes: []*ir.Node{
				failedNode("late", "exit status 7", "2026-10-31T10:00:02.000Z"),
				failedNode("early", "exit status 3", "2026-10-31T10:00:01.000Z"),
				{Step: ir.Step{Name: "ok"}, Status: ir.NodeSucceeded},
			}},
			wantErr:        "exit status 7",
			wantSteps:      ir.StepProgress{Done: 1, Total: 3},
			wantFailedStep: "late",
		},
		{
			name: "unsettled failed step",
			status: ir.DAGRunStatus{Status: ir.Failed, Nodes: []*ir.Node{
				{Step: ir.Step{Name: "act"}, Status: ir.NodeFailed, Error: "unconfirmed press", Unsettled: true},
			}},
			wantErr:        "unconfirmed press",
			wantSteps:      ir.StepProgress{Total: 1},
			wantFailedStep: "act",
			wantUnsettled:  true,
		},
		{
			name:    "no failed step",
			status:  ir.DAGRunStatus{Status: ir.Failed},
			wantErr: "sub DAG run child-1 failed with status: failed",
		},
		{
			name: "succeeded",
			status: ir.DAGRunStatus{
				Status:     ir.Succeeded,
				StartedAt:  "2026-10-31T10:00:00.000Z",
				FinishedAt: "2026-10-31T10:00:05.000Z",
				Nodes: []*ir.Node{
					{Step: ir.Step{Name: "ok"}, Status: ir.NodeSucceeded},
				},
			},
			wantSteps: ir.StepProgress{Done: 1, Total: 1},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
				{Found: false},
				{Found: true, Status: &tt.status},
			}}
			result, err := newFastRunner(dispatcher).Run(context.Background(), runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
			})
			require.NotNil(t, result)
			assert.Equal(t, tt.status.Status, result.Status)
			assert.Equal(t, &tt.wantSteps, result.Steps)
			assert.Equal(t, tt.wantFailedStep, result.FailedStep)
			assert.Equal(t, tt.wantUnsettled, result.Unsettled)
			assert.Equal(t, tt.wantIncomplete, result.Incomplete)
			assert.Equal(t, tt.status.StartedAt, result.StartedAt)
			assert.Equal(t, tt.status.FinishedAt, result.FinishedAt)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.EqualError(t, err, tt.wantErr)
		})
	}
}

// A coordinator that stops answering, as while it restarts, leaves the
// child's outcome unknown, so the parent waits for the child through each
// outage shorter than the unavailable limit, and an answer between outages
// restarts the limit. An outage past the limit has a lasting cause, such as
// a namespace the coordinator never opens, and ends the wait, also when the
// coordinator accepts lookups but never answers them.
func TestRunnerRunCoordinatorOutage(t *testing.T) {
	t.Parallel()

	const unavailableLimit = 200 * time.Millisecond
	running := &dispatch.DAGRunStatusResult{Found: true, Status: &ir.DAGRunStatus{Status: ir.Running}}
	succeeded := &dispatch.DAGRunStatusResult{Found: true, Status: &ir.DAGRunStatus{Status: ir.Succeeded}}
	tests := []struct {
		name    string
		outage  time.Duration
		outages int
		stall   bool
		// answers holds the answer after each outage.
		answers []*dispatch.DAGRunStatusResult
		wantErr error
	}{
		{
			name:    "OutagesLongerThanLimitTogether",
			outage:  unavailableLimit / 2,
			outages: 3,
			answers: []*dispatch.DAGRunStatusResult{running, running, succeeded},
		},
		{
			name:    "OutagePastLimit",
			outage:  time.Hour,
			outages: 1,
			wantErr: dispatch.ErrCoordinatorUnavailable,
		},
		{
			name:    "UnansweredLookup",
			outage:  time.Hour,
			outages: 1,
			stall:   true,
			wantErr: dispatch.ErrCoordinatorUnavailable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// The deadline ends a wait that stops polling, or a lookup that
			// stalls, instead of hanging the test.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			dispatcher := &outageDispatcher{
				// The first answer is to the lookup made before the dispatch.
				mockDispatcher: &mockDispatcher{statuses: append([]*dispatch.DAGRunStatusResult{{Found: false}}, tt.answers...)},
				outage:         tt.outage,
				outages:        tt.outages,
			}
			if tt.stall {
				dispatcher.stall = ctx.Done()
			}
			runner := subflow.New(
				dispatcher,
				config.ExecutionModeDistributed,
				subflow.WithPollInterval(time.Millisecond),
				subflow.WithLogInterval(time.Hour),
				subflow.WithCancellationTimeout(time.Millisecond),
				subflow.WithUnavailableLimit(unavailableLimit),
			)
			result, err := runner.Run(ctx, runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
			})
			require.NoError(t, ctx.Err(), "the wait must end before the test deadline")
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				// The parent no longer watches the child, which may run on.
				assert.ErrorContains(t, err, "child-1 for 200ms, so it may still be running")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, ir.Succeeded, result.Status)
			assert.Zero(t, dispatcher.outages)
		})
	}
}

func TestRunnerRunPreservesDAGBaseConfigWithWorkspace(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{
		statuses: []*dispatch.DAGRunStatusResult{
			{Found: false},
			{Found: true, Status: &ir.DAGRunStatus{Status: ir.Succeeded}},
		},
	}
	runner := newFastRunner(dispatcher)
	baseConfig := []byte("env:\n  BASE_VALUE: base\n")

	_, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
		DAG: &ir.DAG{
			Name:           "child",
			YamlData:       []byte("name: child\nsteps: []\n"),
			BaseConfigData: baseConfig,
		},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-1",
		Workspace: &runtimeexec.SubWorkflowWorkspace{
			Descriptor: workspacebundle.Descriptor{
				Digest:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				DAGPath: "dag.yaml",
			},
		},
	})
	require.NoError(t, err)
	require.Len(t, dispatcher.dispatches, 1)
	assert.Equal(t, string(baseConfig), dispatcher.dispatches[0].BaseConfig)
}

func TestRunnerRunRejectsBuildWorkflow(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{}
	runner := newFastRunner(dispatcher)
	result, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
		DAG:        &ir.DAG{Name: "child", Type: ir.TypeBuild},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-1",
	})

	require.Nil(t, result)
	require.ErrorIs(t, err, dispatch.ErrBuildRequiresLocal)
	require.Empty(t, dispatcher.dispatches)
}

func TestRunnerRunDispatchesRetryWhenChildRunExists(t *testing.T) {
	t.Parallel()

	previous := &ir.DAGRunStatus{
		Name:      "child",
		DAGRunID:  "child-1",
		ProcGroup: "queue-a",
		Status:    ir.Failed,
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "already-done"},
				Status: ir.NodeSucceeded,
			},
			{
				Step:   ir.Step{Name: "flaky"},
				Status: ir.NodeFailed,
			},
		},
	}
	dispatcher := &mockDispatcher{
		statuses: []*dispatch.DAGRunStatusResult{
			{Found: true, Status: previous},
			{
				Found: true,
				Status: &ir.DAGRunStatus{
					Name:     "child",
					DAGRunID: "child-1",
					Status:   ir.Succeeded,
				},
			},
		},
	}
	runner := newFastRunner(dispatcher)

	result, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
		DAG: &ir.DAG{
			Name:     "child",
			YamlData: []byte("name: child"),
		},
		RootDAGRun:   ir.NewDAGRunRef("parent", "root-1"),
		ParentDAGRun: ir.NewDAGRunRef("parent", "parent-1"),
		RunID:        "child-1",
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, dispatcher.dispatches, 1)
	task := dispatcher.dispatches[0]
	assert.Equal(t, dispatch.DispatchOperationRetry, task.Operation)
	assert.Empty(t, task.Step)
	assert.Equal(t, previous, task.PreviousStatus)
	assert.Equal(t, "queue-a", task.QueueName)
	assert.Equal(t, ir.Succeeded, result.Status)
}

func TestRunnerRunReusesSucceededChildForExternalStepRetry(t *testing.T) {
	t.Parallel()

	var outputVars collections.SyncMap
	outputVars.Store("RESULT", "RESULT=ok")
	previous := &ir.DAGRunStatus{
		Name:     "child",
		DAGRunID: "child-1",
		Status:   ir.Succeeded,
		Nodes: []*ir.Node{
			{OutputVariables: &outputVars},
		},
	}
	dispatcher := &mockDispatcher{
		statuses: []*dispatch.DAGRunStatusResult{
			{Found: true, Status: previous},
		},
	}
	runner := newFastRunner(dispatcher)

	result, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
		DAG: &ir.DAG{
			Name:     "child",
			YamlData: []byte("name: child"),
		},
		RootDAGRun:        ir.NewDAGRunRef("parent", "root-1"),
		ParentDAGRun:      ir.NewDAGRunRef("parent", "parent-1"),
		RunID:             "child-1",
		ExternalStepRetry: true,
	})

	require.NoError(t, err)
	require.NotNil(t, result)
	require.Empty(t, dispatcher.dispatches)
	assert.Equal(t, ir.Succeeded, result.Status)
	assert.Equal(t, "ok", result.Outputs["RESULT"])
}

func TestRunnerRunReuseRequiresPersistedChild(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{
		statuses: []*dispatch.DAGRunStatusResult{{Found: false}},
	}
	runner := newFastRunner(dispatcher)

	result, err := runner.Run(context.Background(), runtimeexec.SubWorkflowRequest{
		DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-1",
		Reuse:      true,
	})

	require.ErrorContains(t, err, "persisted child workflow status not found for DAG run child-1")
	assert.Nil(t, result)
	assert.Empty(t, dispatcher.dispatches)
}

func TestRunnerRetryDispatchesPreviousStatus(t *testing.T) {
	t.Parallel()

	previous := &ir.DAGRunStatus{
		Name:      "child",
		DAGRunID:  "child-1",
		ProcGroup: "queue-a",
		Status:    ir.Queued,
	}
	dispatcher := &mockDispatcher{
		statuses: []*dispatch.DAGRunStatusResult{
			{Found: true, Status: previous},
			{
				Found: true,
				Status: &ir.DAGRunStatus{
					Name:     "child",
					DAGRunID: "child-1",
					Status:   ir.Succeeded,
				},
			},
		},
	}
	runner := newFastRunner(dispatcher)

	result, err := runner.Retry(context.Background(), runtimeexec.SubWorkflowRetryRequest{
		SubWorkflowRequest: runtimeexec.SubWorkflowRequest{
			DAG: &ir.DAG{
				Name:     "child",
				YamlData: []byte("name: child"),
			},
			RootDAGRun:   ir.NewDAGRunRef("parent", "root-1"),
			ParentDAGRun: ir.NewDAGRunRef("parent", "parent-1"),
			RunID:        "child-1",
		},
		StepName: "flaky",
	})
	require.NoError(t, err)
	require.NotNil(t, result)

	require.Len(t, dispatcher.dispatches, 1)
	task := dispatcher.dispatches[0]
	assert.Equal(t, dispatch.DispatchOperationRetry, task.Operation)
	assert.Equal(t, "flaky", task.Step)
	assert.Equal(t, previous, task.PreviousStatus)
	assert.Equal(t, "queue-a", task.QueueName)
	assert.Equal(t, ir.Succeeded, result.Status)
}

// A retry packs the files of the parent's run again, so the coordinator may not
// have their bundle yet.
func TestRunnerRetryUploadsWorkspace(t *testing.T) {
	t.Parallel()

	req := runtimeexec.SubWorkflowRequest{
		DAG:          &ir.DAG{Name: "child", YamlData: []byte("name: child")},
		RootDAGRun:   ir.NewDAGRunRef("parent", "root-1"),
		ParentDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:        "child-1",
		Workspace:    &runtimeexec.SubWorkflowWorkspace{Descriptor: workspacebundle.Descriptor{Digest: "changed"}},
	}
	for name, retry := range map[string]func(*subflow.Runner) (*ir.RunStatus, error){
		"Run": func(r *subflow.Runner) (*ir.RunStatus, error) { return r.Run(context.Background(), req) },
		"Step": func(r *subflow.Runner) (*ir.RunStatus, error) {
			return r.Retry(context.Background(), runtimeexec.SubWorkflowRetryRequest{SubWorkflowRequest: req, StepName: "flaky"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
				{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Failed}},
				{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Succeeded}},
			}}

			_, err := retry(newFastRunner(dispatcher))

			require.NoError(t, err)
			require.Len(t, dispatcher.dispatches, 1)
			assert.Equal(t, dispatch.DispatchOperationRetry, dispatcher.dispatches[0].Operation)
			assert.Equal(t, "changed", dispatcher.dispatches[0].WorkspaceBundleDigest)
		})
	}
}

// A child that waits for a person ends the call, so that its parent waits as
// well instead of following the child.
func TestRunnerRunReturnsWaitingChild(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
		{Found: false},
		{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Running}},
		{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Waiting}},
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	result, err := newFastRunner(dispatcher).Run(ctx, runtimeexec.SubWorkflowRequest{
		DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-1",
	})

	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, result.Status)
	assert.Len(t, dispatcher.dispatches, 1)
}

// A child that the end of the parent's context stops fails with that end,
// as a child that runs in the parent's process does. A child that finished
// before the stop keeps its result.
func TestRunnerRunReportsChildStoppedByContext(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		status  ir.Status
		wantErr bool
	}{
		{name: "Stopped", status: ir.Aborted, wantErr: true},
		{name: "FinishedFirst", status: ir.Succeeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
				{Found: false},
				{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: tc.status}},
			}}
			runner := subflow.New(
				dispatcher,
				config.ExecutionModeDistributed,
				subflow.WithPollInterval(time.Hour),
				subflow.WithLogInterval(time.Hour),
			)
			ctx, cancel := context.WithTimeout(t.Context(), 0)
			defer cancel()

			result, err := runner.Run(ctx, runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
			})

			require.Len(t, dispatcher.cancels, 1)
			require.NotNil(t, result)
			assert.Equal(t, tc.status, result.Status)
			if tc.wantErr {
				require.ErrorIs(t, err, context.DeadlineExceeded)
				return
			}
			require.NoError(t, err)
		})
	}
}

// A child whose stop nothing confirms fails with the end of the parent's
// context.
func TestRunnerRunReportsUnconfirmedStop(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{}
	runner := subflow.New(
		dispatcher,
		config.ExecutionModeDistributed,
		subflow.WithPollInterval(time.Hour),
		subflow.WithLogInterval(time.Hour),
		subflow.WithCancellationTimeout(time.Millisecond),
	)
	ctx, cancel := context.WithTimeout(t.Context(), 0)
	defer cancel()

	result, err := runner.Run(ctx, runtimeexec.SubWorkflowRequest{
		DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
		RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
		RunID:      "child-1",
	})

	require.Len(t, dispatcher.cancels, 1)
	assert.Nil(t, result)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// A child that resumes goes back to the worker that holds the agent session
// it waited for. A child without one can go to any worker.
func TestRunnerRunResumesAgentSessionOnItsWorker(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		session *ir.AgentSession
		want    string
	}{
		"session on a worker": {session: &ir.AgentSession{OwnerWorkerID: "worker-1"}, want: "worker-1"},
		"no session":          {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
				{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Queued, Nodes: []*ir.Node{
					{Step: ir.Step{Name: "login"}, Status: ir.NodeNotStarted, AgentSession: tc.session},
				}}},
				{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Succeeded}},
			}}

			_, err := newFastRunner(dispatcher).Run(t.Context(), runtimeexec.SubWorkflowRequest{
				DAG:        &ir.DAG{Name: "child", YamlData: []byte("name: child")},
				RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
				RunID:      "child-1",
			})

			require.NoError(t, err)
			require.Len(t, dispatcher.dispatches, 1)
			assert.Equal(t, tc.want, dispatcher.dispatches[0].TargetWorkerID)
		})
	}
}

// A distributed child's model usage reaches the parent step while the child
// runs and when it ends, each report replacing the one before, with the name
// of a tool of the child that reported none.
func TestRunnerReportsChildModelUsage(t *testing.T) {
	t.Parallel()

	usage := func(calls int64) *ir.StepModelUsage {
		return &ir.StepModelUsage{NotReported: "gemini", Models: []ir.ModelUsage{{Provider: "openrouter", Model: "kitewell/included", Calls: calls, InputTokens: 100 * calls}}}
	}
	status := func(state ir.Status, calls int64) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: state, Nodes: []*ir.Node{{Step: ir.Step{Name: "ask"}, ModelUsage: usage(calls)}}}
	}
	dispatcher := &mockDispatcher{statuses: []*dispatch.DAGRunStatusResult{
		{Found: true, Status: &ir.DAGRunStatus{Name: "child", DAGRunID: "child-1", Status: ir.Failed}},
		{Found: true, Status: status(ir.Running, 1)},
		{Found: true, Status: status(ir.Succeeded, 2)},
	}}
	runner := newFastRunner(dispatcher)
	meter := modelusage.NewMeter(nil)

	result, err := runner.Retry(modelusage.WithMeter(context.Background(), meter), runtimeexec.SubWorkflowRetryRequest{
		SubWorkflowRequest: runtimeexec.SubWorkflowRequest{
			DAG:          &ir.DAG{Name: "child", YamlData: []byte("name: child")},
			RootDAGRun:   ir.NewDAGRunRef("parent", "root-1"),
			ParentDAGRun: ir.NewDAGRunRef("parent", "parent-1"),
			RunID:        "child-1",
		},
		StepName: "flaky",
	})
	require.NoError(t, err)
	assert.Equal(t, usage(2).Models, result.ModelUsage)
	assert.Equal(t, usage(2).Models, meter.Snapshot().Total(), "the finished child's total replaced the running one")
	assert.Equal(t, "gemini", meter.Snapshot().NotReported)
}

func TestRunnerRetryRejectsEmptyStepName(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{}
	runner := newFastRunner(dispatcher)

	result, err := runner.Retry(context.Background(), runtimeexec.SubWorkflowRetryRequest{
		SubWorkflowRequest: runtimeexec.SubWorkflowRequest{
			DAG: &ir.DAG{
				Name:     "child",
				YamlData: []byte("name: child"),
			},
			RootDAGRun: ir.NewDAGRunRef("parent", "root-1"),
			RunID:      "child-1",
		},
	})

	require.Error(t, err)
	assert.Nil(t, result)
	assert.Contains(t, err.Error(), "retry step name is not set")
	assert.Empty(t, dispatcher.dispatches)
}

func TestRunnerCancelRequestsDispatcherCancel(t *testing.T) {
	t.Parallel()

	dispatcher := &mockDispatcher{}
	runner := newFastRunner(dispatcher)
	root := ir.NewDAGRunRef("parent", "root-1")

	err := runner.Cancel(context.Background(), runtimeexec.SubWorkflowCancelRequest{
		DAG:        &ir.DAG{Name: "child"},
		RootDAGRun: root,
		RunID:      "child-1",
	})
	require.NoError(t, err)

	require.Len(t, dispatcher.cancels, 1)
	cancel := dispatcher.cancels[0]
	assert.Equal(t, "child", cancel.name)
	assert.Equal(t, "child-1", cancel.id)
	require.NotNil(t, cancel.root)
	assert.Equal(t, root, *cancel.root)
}

func TestRunnerCleanupDispatcherOwnership(t *testing.T) {
	t.Parallel()

	t.Run("owned dispatcher", func(t *testing.T) {
		dispatcher := &mockDispatcher{}
		runner := subflow.New(dispatcher, config.ExecutionModeDistributed)

		require.NoError(t, runner.Cleanup(context.Background()))
		assert.Equal(t, 1, dispatcher.cleanupCalls)
	})

	t.Run("caller-owned dispatcher", func(t *testing.T) {
		dispatcher := &mockDispatcher{}
		runner := subflow.New(
			dispatcher,
			config.ExecutionModeDistributed,
			subflow.WithoutDispatcherCleanup(),
		)

		require.NoError(t, runner.Cleanup(context.Background()))
		assert.Zero(t, dispatcher.cleanupCalls)
	})
}

func newFastRunner(dispatcher dispatch.Dispatcher) *subflow.Runner {
	return subflow.New(
		dispatcher,
		config.ExecutionModeDistributed,
		subflow.WithPollInterval(time.Millisecond),
		subflow.WithLogInterval(time.Hour),
	)
}

type mockDispatcher struct {
	dispatches   []*dispatch.DispatchTask
	bundles      []string
	statuses     []*dispatch.DAGRunStatusResult
	cancels      []cancelRequest
	cleanupCalls int
}

type cancelRequest struct {
	name string
	id   string
	root *ir.DAGRunRef
}

// Dispatch refuses a task whose workspace bundle was not uploaded, as the
// coordinator does.
func (m *mockDispatcher) Dispatch(_ context.Context, req dispatch.DispatchRequest) error {
	if digest := req.Task.WorkspaceBundleDigest; digest != "" && !slices.Contains(m.bundles, digest) {
		return errors.New("workspace bundle is missing or corrupt")
	}
	m.dispatches = append(m.dispatches, req.Task)
	return nil
}

func (m *mockDispatcher) PutWorkspaceBundle(_ context.Context, desc workspacebundle.Descriptor, _ []byte) error {
	m.bundles = append(m.bundles, desc.Digest)
	return nil
}

func (m *mockDispatcher) GetWorkspaceBundle(context.Context, string) ([]byte, error) {
	return nil, nil
}

func (m *mockDispatcher) Cleanup(context.Context) error {
	m.cleanupCalls++
	return nil
}

func (m *mockDispatcher) GetDAGRunStatus(
	_ context.Context,
	_ string,
	_ string,
	_ *ir.DAGRunRef,
) (*dispatch.DAGRunStatusResult, error) {
	if len(m.statuses) == 0 {
		return &dispatch.DAGRunStatusResult{Found: false}, nil
	}
	status := m.statuses[0]
	m.statuses = m.statuses[1:]
	return status, nil
}

func (m *mockDispatcher) RequestCancel(_ context.Context, name, id string, root *ir.DAGRunRef) error {
	m.cancels = append(m.cancels, cancelRequest{name: name, id: id, root: root})
	return nil
}

// outageDispatcher fails status lookups after the child's dispatch with the
// coordinator unavailable for outages periods of outage each. Between and
// after them, mockDispatcher answers one lookup. With stall set, a lookup in
// an outage gets no answer until its context ends or stall closes, as from a
// coordinator that accepts calls but never answers.
type outageDispatcher struct {
	*mockDispatcher
	outage      time.Duration
	outages     int
	stall       <-chan struct{}
	outageStart time.Time
}

func (d *outageDispatcher) GetDAGRunStatus(
	ctx context.Context,
	name string,
	id string,
	root *ir.DAGRunRef,
) (*dispatch.DAGRunStatusResult, error) {
	if len(d.dispatches) > 0 && d.outages > 0 {
		if d.outageStart.IsZero() {
			d.outageStart = time.Now()
		}
		if time.Since(d.outageStart) < d.outage {
			if d.stall != nil {
				select {
				case <-ctx.Done():
				case <-d.stall:
				}
				return nil, fmt.Errorf("%w: %w", dispatch.ErrCoordinatorUnavailable, context.DeadlineExceeded)
			}
			return nil, fmt.Errorf("health check failed: %w", dispatch.ErrCoordinatorUnavailable)
		}
		d.outages--
		d.outageStart = time.Time{}
	}
	return d.mockDispatcher.GetDAGRunStatus(ctx, name, id, root)
}
