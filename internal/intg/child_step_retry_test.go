// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
params:
  - CODE: "0"
steps:
  - name: work
    run: |
%s
    with:
      shell: %s
`, indentCommandBlock(work, 6), test.ForOS("sh", "powershell")))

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

	_, retriedSiblingAttempt := readChildRun(t, th, rootRef, sibling)
	require.Equal(t, siblingAttempt, retriedSiblingAttempt, "sibling child DAG run was re-executed instead of reused")
}

// A step retry inside a child run can leave later steps of that run aborted. The
// calling step is then aborted, unless its own timeout stopped the child run:
// that is a failure, as for any child run.
func TestChildStepRetryLeavesLaterSteps(t *testing.T) {
	parallelUnlessWindows(t)

	for _, tc := range []struct {
		name     string
		work     string
		want     ir.Status
		wantCall ir.NodeStatus
		wantErr  string
	}{
		{"Incomplete", "exit 0", ir.Aborted, ir.NodeAborted, "steps not completed: call"},
		{"CallTimesOut", test.ForOS("sleep 30", "Start-Sleep 30"), ir.Failed, ir.NodeFailed, "step timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parallelUnlessWindows(t)

			th := test.Setup(t)
			marker := test.ShellPath(filepath.Join(t.TempDir(), "retry-marker"))
			work := test.ForOS(
				fmt.Sprintf("if [ ! -f %s ]; then exit 1; fi\n%s", test.PosixQuote(marker), tc.work),
				fmt.Sprintf("if (-not (Test-Path %s)) { exit 1 }\n%s", test.PowerShellQuote(marker), tc.work),
			)
			dag := th.DAG(t, fmt.Sprintf(`steps:
  - name: call
    action: dag.run
    with:
      dag: child_later_steps
    timeout_sec: 5
---
name: child_later_steps
type: graph
steps:
  - name: work
    run: |
%s
    with:
      shell: %s
  - name: later
    run: "exit 0"
    depends: [work]
`, indentCommandBlock(work, 6), test.ForOS("sh", "powershell")))

			first := dag.Agent()
			first.RunError(t)
			firstStatus := first.Status(th.Context)
			rootRef := ir.NewDAGRunRef(dag.Name, firstStatus.DAGRunID)
			path, _, err := th.DAGRunRepository.ResolveRetryPath(th.Context, rootRef, firstStatus.Nodes[0].SubRuns[0].DAGRunID, "work")
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(marker, []byte("ready"), 0o600))

			retry := dag.Agent(test.WithAgentOptions(agent.Options{
				RetryTarget: &firstStatus,
				StepRetry:   path.RootStep(),
				RetryPath:   path,
			}))
			require.ErrorContains(t, retry.Run(th.Context), tc.wantErr)
			status := retry.Status(th.Context)
			require.Equal(t, tc.want.String(), status.Status.String())
			require.Equal(t, tc.wantCall.String(), status.Nodes[0].Status.String())
			require.Equal(t, tc.want == ir.Aborted, status.Incomplete)
		})
	}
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
