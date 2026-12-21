// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// Retrying a parallel parent must not bypass preconditions on its children's
// automatic step retries, even after a child closes its own precondition.
func TestParentRetryKeepsChildPreconditions(t *testing.T) {
	parallelUnlessWindows(t)

	for _, bypass := range []bool{false, true} {
		t.Run(fmt.Sprintf("bypass_%t", bypass), func(t *testing.T) {
			parallelUnlessWindows(t)
			th := test.Setup(t)
			dir := t.TempDir()
			gate := filepath.Join(dir, "closed")
			count := filepath.Join(dir, "count")
			condition := test.ForOS(
				fmt.Sprintf("test ! -f %s", test.PosixQuote(test.ShellPath(gate))),
				fmt.Sprintf("if (Test-Path %s) { exit 1 }", test.PowerShellQuote(gate)),
			)
			work := test.ForOS(
				fmt.Sprintf("echo ran >> %s\ntouch %s\nexit 1", test.PosixQuote(test.ShellPath(count)), test.PosixQuote(test.ShellPath(gate))),
				fmt.Sprintf("Add-Content -Path %s -Value ran\nNew-Item -ItemType File -Path %s -Force | Out-Null\nexit 1", test.PowerShellQuote(count), test.PowerShellQuote(gate)),
			)
			// Seed a skipped parent without creating child runs to reuse.
			require.NoError(t, os.WriteFile(gate, nil, 0o600))
			dag := th.DAG(t, fmt.Sprintf(`shell: %s
steps:
  - name: fanout
    preconditions:
      - %q
    action: dag.run
    with:
      dag: child
    parallel:
      items: [one]
---
name: child
shell: %s
steps:
  - name: work
    preconditions:
      - %q
    run: |
%s
    retry_policy:
      limit: 1
      interval_sec: 0
`, test.ForOS("sh", "powershell"), condition, test.ForOS("sh", "powershell"), condition, indentCommandBlock(work, 6)))
			initial := dag.Agent()
			initial.RunSuccess(t)
			status := initial.Status(th.Context)
			require.Equal(t, ir.NodeSkipped, status.Nodes[0].Status)
			require.NoError(t, os.Remove(gate))

			retry := dag.Agent(test.WithAgentOptions(agent.Options{
				RetryTarget:         &status,
				StepRetry:           "fanout",
				BypassPreconditions: bypass,
			}))
			retry.RunSuccess(t)
			data, err := os.ReadFile(count)
			require.NoError(t, err)
			require.Equal(t, []string{"ran"}, strings.Fields(string(data)))
			retriedStatus := retry.Status(th.Context)
			require.Len(t, retriedStatus.Nodes[0].SubRuns, 1)
			childRef := retriedStatus.Nodes[0].SubRuns[0]
			attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, ir.NewDAGRunRef(dag.Name, status.DAGRunID), childRef.DAGRunID)
			require.NoError(t, err)
			childStatus, err := attempt.ReadStatus(th.Context)
			require.NoError(t, err)
			require.Equal(t, ir.NodeSkipped, childStatus.Nodes[0].Status)
		})
	}
}

// TestChildStepRetryReExecutesTargetedChildRun verifies that retrying a step
// inside one child DAG run of a parallel step re-executes that child run and
// reuses its siblings.
func TestChildStepRetryReExecutesTargetedChildRun(t *testing.T) {
	parallelUnlessWindows(t)

	th := test.Setup(t)
	marker := test.ShellPath(filepath.Join(t.TempDir(), "retry-marker"))

	work := test.ForOS(
		fmt.Sprintf("if [ -f %s ]; then exit 0; fi\nexit ${CODE}", test.PosixQuote(marker)),
		fmt.Sprintf("if (Test-Path %s) { exit 0 }\nexit $env:CODE", test.PowerShellQuote(marker)),
	)

	dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: parallel_2
    action: dag.run
    with:
      dag: child_step_retry
    parallel:
      items:
        - CODE: "0"
        - CODE: "1"
---
name: child_step_retry
type: graph
params:
  - CODE: "0"
steps:
  - name: work
    run: |
%[1]s
    with:
      shell: %[2]s
  - name: independent
    run: %[3]q
    with:
      shell: %[2]s
`, indentCommandBlock(work, 6), test.ForOS("sh", "powershell"), test.ForOS("exit ${CODE}", "exit $env:CODE")))

	dagAgent := dag.Agent()
	dagAgent.RunError(t)

	rootStatus := dagAgent.Status(th.Context)
	require.Len(t, rootStatus.Nodes, 1)
	require.Equal(t, ir.NodeFailed, rootStatus.Nodes[0].Status)
	require.Len(t, rootStatus.Nodes[0].SubRuns, 2)

	rootRef := ir.NewDAGRunRef(dag.Name, rootStatus.DAGRunID)
	var target, sibling string
	var targetAttempt, siblingAttempt string
	for _, subRun := range rootStatus.Nodes[0].SubRuns {
		status, attemptID := readChildRun(t, th, rootRef, subRun.DAGRunID)
		if status == ir.Failed {
			target, targetAttempt = subRun.DAGRunID, attemptID
		} else {
			sibling, siblingAttempt = subRun.DAGRunID, attemptID
		}
	}
	require.NotEmpty(t, target, "no failed child DAG run")
	require.NotEmpty(t, sibling, "no succeeded child DAG run")

	path, _, err := th.DAGRunRepository.ResolveRetryPath(th.Context, rootRef, target, "work")
	require.NoError(t, err)
	require.Equal(t, "parallel_2", path.RootStep())
	require.Equal(t, "work", path.Step)

	require.NoError(t, os.WriteFile(marker, []byte("ready"), 0o600))

	retryAgent := dag.Agent(test.WithAgentOptions(agent.Options{
		RetryTarget: &rootStatus,
		StepRetry:   path.RootStep(),
		RetryPath:   path,
	}))
	require.NoError(t, retryAgent.Run(th.Context))

	retriedStatus := retryAgent.Status(th.Context)
	require.Equal(t, ir.Succeeded, retriedStatus.Status)
	require.Len(t, retriedStatus.Nodes, 1)

	retriedIDs := make([]string, 0, len(retriedStatus.Nodes[0].SubRuns))
	for _, subRun := range retriedStatus.Nodes[0].SubRuns {
		retriedIDs = append(retriedIDs, subRun.DAGRunID)
	}
	require.ElementsMatch(t, []string{target, sibling}, retriedIDs)

	targetStatus, retriedTargetAttempt := readChildRun(t, th, rootRef, target)
	require.Equal(t, ir.Succeeded, targetStatus)
	require.NotEqual(t, targetAttempt, retriedTargetAttempt, "targeted child DAG run was not re-executed")

	// Ordinary targeted retries keep their existing outcome semantics.
	targetHistory, err := th.DAGRunRepository.FindSubAttempt(th.Context, rootRef, target)
	require.NoError(t, err)
	child, err := targetHistory.ReadStatus(th.Context)
	require.NoError(t, err)
	preserved, err := child.NodeByName("independent")
	require.NoError(t, err)
	require.Equal(t, ir.NodeFailed, preserved.Status)

	_, retriedSiblingAttempt := readChildRun(t, th, rootRef, sibling)
	require.Equal(t, siblingAttempt, retriedSiblingAttempt, "sibling child DAG run was re-executed instead of reused")
}

// readChildRun returns the status and latest attempt ID of a child DAG run.
func readChildRun(t *testing.T, th test.Helper, root ir.DAGRunRef, runID string) (ir.Status, string) {
	t.Helper()
	attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, root, runID)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	return status.Status, attempt.ID()
}

// Retry inside the running nested fan-out, then try again after it closes.
func TestLiveChildStepRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell commands")
	}
	for _, scenario := range []struct {
		name, independent string
		leaf              bool
		status            ir.Status
		join              ir.NodeStatus
		handler           string
	}{
		{"recovered", "", false, ir.Succeeded, ir.NodeSucceeded, "recovered"},
		{"preserved failure", "", false, ir.Failed, ir.NodeAborted, "failed"},
		{"allowed failure", "    continue_on:\n      failure: true\n", false, ir.PartiallySucceeded, ir.NodeSucceeded, "recovered"},
		{"leaf failure", "", true, ir.Failed, ir.NodeAborted, "failed"},
		{"leaf allowed failure", "    continue_on:\n      failure: true\n", true, ir.PartiallySucceeded, ir.NodeSucceeded, "recovered"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			testLiveChildStepRetry(t, scenario.name != "recovered", scenario.independent, scenario.leaf, scenario.status, scenario.join, scenario.handler)
		})
	}
}

func testLiveChildStepRetry(t *testing.T, independentFailure bool, continueOn string, leafFailure bool, expected ir.Status, expectedJoin ir.NodeStatus, expectedHandler string) {
	t.Helper()
	server := test.SetupServer(t)
	dir := t.TempDir()
	retry := filepath.Join(dir, "retry")
	release := filepath.Join(dir, "release")
	finish := filepath.Join(dir, "finish")
	handlers := test.PosixQuote(filepath.Join(dir, "handlers"))
	independent := ""
	if independentFailure {
		independent = "  - id: independent\n    run: '[ \"${params.ITEM}\" != fail ]'\n" + continueOn
	}
	stageExtra, leafExtra := independent, ""
	if leafFailure {
		stageExtra, leafExtra = "", independent
	}
	const name = "live-child-retry"
	spec := fmt.Sprintf(`type: graph
handler_on:
  exit:
    run: echo exit >> %[1]s
  success:
    run: echo recovered >> %[1]s
  failure:
    run: echo failed >> %[1]s
steps:
  - id: fanout
    action: dag.run
    with:
      dag: stage
    parallel:
      items:
        - ITEM: fail
        - ITEM: pass
  - id: hold
    run: |
      while [ ! -f %[6]s ]; do sleep 0.1; done
  - id: join
    depends: [fanout, hold]
    run: echo joined
---
name: stage
type: graph
params:
  - ITEM: pass
steps:
  - id: invoke
    action: dag.run
    with:
      dag: child
    parallel:
      items:
        - ITEM: "${params.ITEM}"
        - ITEM: hold
  - id: complete
    depends: [invoke]
    run: echo child recovered
%[3]s---
name: child
type: graph
params:
  - ITEM: pass
steps:
  - id: work
    run: |
      if [ "${params.ITEM}" = hold ]; then
        while [ ! -f %[2]s ]; do sleep 0.1; done
      fi
      [ "${params.ITEM}" != fail ] || [ -f %[4]s ]
  - id: downstream
    depends: [work]
    run: echo downstream
%[5]s`, handlers, test.PosixQuote(release), stageExtra, test.PosixQuote(retry), leafExtra, test.PosixQuote(finish))
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: name, Spec: &spec,
	}).ExpectStatus(http.StatusCreated).Send(t)
	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	root := ir.NewDAGRunRef(name, started.DagRunId)
	ctx := server.Context
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600); _ = os.WriteFile(finish, nil, 0o600) })

	var stage, sibling, rootAttempt string
	require.Eventually(t, func() bool {
		attempt, err := server.DAGRunRepository.FindAttempt(ctx, root)
		if err != nil {
			return false
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil || status == nil || status.Status != ir.Running {
			return false
		}
		fanout, err := status.NodeByName("fanout")
		if err != nil || fanout.Status != ir.NodeRunning || len(fanout.SubRuns) != 2 {
			return false
		}
		rootAttempt = attempt.ID()
		stage, sibling = fanout.SubRuns[0].DAGRunID, fanout.SubRuns[1].DAGRunID
		owner, err := server.DAGRunRepository.FindSubAttempt(ctx, root, stage)
		if err != nil {
			return false
		}
		state, err := owner.ReadStatus(ctx)
		if err != nil || state == nil {
			return false
		}
		invoke, err := state.NodeByName("invoke")
		if err != nil || len(invoke.SubRuns) != 2 || invoke.Status != ir.NodeRunning {
			return false
		}
		child, err := server.DAGRunRepository.FindSubAttempt(ctx, root, invoke.SubRuns[0].DAGRunID)
		if err != nil {
			return false
		}
		leaf, err := child.ReadStatus(ctx)
		return err == nil && leaf != nil && leaf.Status == ir.Failed && leaf.FinishedAt != ""
	}, 15*time.Second, 50*time.Millisecond)
	stageAttempt, err := server.DAGRunRepository.FindSubAttempt(ctx, root, stage)
	require.NoError(t, err)
	stageStatus, err := stageAttempt.ReadStatus(ctx)
	require.NoError(t, err)
	invoke, err := stageStatus.NodeByName("invoke")
	require.NoError(t, err)
	require.Len(t, invoke.SubRuns, 2)
	target := invoke.SubRuns[0].DAGRunID
	_, targetAttempt := readChildRun(t, server.Helper, root, target)
	_, siblingAttempt := readChildRun(t, server.Helper, root, sibling)

	require.NoError(t, os.WriteFile(retry, nil, 0o600))
	submit := func() *test.Request {
		return server.Client().Post(fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", root.Name, root.ID), map[string]any{
			"dagRunId": root.ID, "subDAGRunId": target, "stepName": "work", "includeDownstream": true,
		})
	}
	submit().ExpectStatus(http.StatusOK).Send(t)
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	if leafFailure {
		require.Eventually(t, func() bool {
			status, err := stageAttempt.ReadStatus(ctx)
			return err == nil && status != nil && status.FinishedAt != ""
		}, 15*time.Second, 50*time.Millisecond)
		var conflict api.Error
		server.Client().Post(fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", root.Name, root.ID), map[string]string{
			"dagRunId": root.ID, "subDAGRunId": target, "stepName": "independent",
		}).ExpectStatus(http.StatusConflict).Send(t).Unmarshal(t, &conflict)
		require.Contains(t, conflict.Message, "no longer running")
	}
	require.NoError(t, os.WriteFile(finish, nil, 0o600))
	waitForAPIRunStatus(t, server, root.Name, root.ID, []ir.Status{expected}, intgTestTimeout(15*time.Second), false)
	attempt, err := server.DAGRunRepository.FindAttempt(ctx, root)
	require.NoError(t, err)
	var status *ir.DAGRunStatus
	require.Eventually(t, func() bool {
		var err error
		status, err = attempt.ReadStatus(ctx)
		return err == nil && status != nil && status.FinishedAt != ""
	}, intgTestTimeout(10*time.Second), 50*time.Millisecond)
	require.Equal(t, rootAttempt, status.AttemptID)
	handled, err := os.ReadFile(filepath.Join(dir, "handlers"))
	require.NoError(t, err)
	require.Equal(t, []string{expectedHandler, "exit"}, strings.Fields(string(handled)))

	join, err := status.NodeByName("join")
	require.NoError(t, err)
	require.Equal(t, expectedJoin, join.Status)
	state, latest := readChildRun(t, server.Helper, root, target)
	expectedLeaf, expectedComplete := ir.Succeeded, ir.NodeSucceeded
	if leafFailure {
		expectedLeaf = expected
		if expected == ir.Failed {
			expectedComplete = ir.NodeAborted
		}
	}
	require.Equal(t, expectedLeaf, state)
	require.NotEqual(t, targetAttempt, latest)
	_, latest = readChildRun(t, server.Helper, root, sibling)
	require.Equal(t, siblingAttempt, latest)
	newStageAttempt, err := server.DAGRunRepository.FindSubAttempt(ctx, root, stage)
	require.NoError(t, err)
	require.Equal(t, stageAttempt.ID(), newStageAttempt.ID())
	leafAttempt, err := server.DAGRunRepository.FindSubAttempt(ctx, root, target)
	require.NoError(t, err)
	leaf, err := leafAttempt.ReadStatus(ctx)
	require.NoError(t, err)
	downstream, err := leaf.NodeByName("downstream")
	require.NoError(t, err)
	require.Equal(t, ir.NodeSucceeded, downstream.Status)
	newStage, err := newStageAttempt.ReadStatus(ctx)
	require.NoError(t, err)
	complete, err := newStage.NodeByName("complete")
	require.NoError(t, err)
	require.Equal(t, expectedComplete, complete.Status)
	require.Equal(t, expected, newStage.Status)
	if independentFailure {
		run := newStage
		if leafFailure {
			leaf, err := server.DAGRunRepository.FindSubAttempt(ctx, root, target)
			require.NoError(t, err)
			run, err = leaf.ReadStatus(ctx)
			require.NoError(t, err)
		}
		node, err := run.NodeByName("independent")
		require.NoError(t, err)
		require.Equal(t, ir.NodeFailed, node.Status)
	}
}
