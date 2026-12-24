// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"encoding/json"
	"fmt"
	"maps"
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
	"github.com/modelcontextprotocol/go-sdk/mcp"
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

func TestRetryParallelChildStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	ctx := server.Context
	for _, scenario := range []struct {
		name           string
		initial, final ir.Status
		downstream     bool
	}{
		{"recover", ir.Failed, ir.Succeeded, true},
		{"incomplete", ir.Failed, ir.Aborted, false},
		{"partial", ir.PartiallySucceeded, ir.Succeeded, false},
		{"independent", ir.Failed, ir.Failed, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			dir := t.TempDir()
			release := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
			defer release("finish")
			defer release("release")
			extra, policy := "", ""
			if scenario.initial == ir.PartiallySucceeded {
				policy = "    continue_on:\n      failure: true\n"
			}
			if scenario.final == ir.Failed {
				extra = "  - id: independent\n    run: '[ \"${params.ITEM}\" != fail ]'\n"
			}
			name := "retry-child-" + scenario.name
			spec := fmt.Sprintf(`type: graph
steps:
  - id: fanout
    action: dag.run
    with:
      dag: child
    parallel:
      max_concurrent: 1
      items:
        - ITEM: fail
        - ITEM: hold
  - id: hold
    run: while [ ! -f %[1]s/finish ]; do sleep 0.05; done
---
name: child
type: graph
params:
  - ITEM: pass
steps:
  - id: work
    run: |
      echo "${params.ITEM}" >> %[1]s/count
      if [ "${params.ITEM}" = hold ]; then
        while [ ! -f %[1]s/release ]; do sleep 0.05; done
      fi
      [ "${params.ITEM}" != fail ] || [ -f %[1]s/retry ]
%[2]s  - id: downstream
    depends: [work]
    run: echo "${params.ITEM}" >> %[1]s/downstream
%[3]s`, test.PosixQuote(dir), policy, extra)
			server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).ExpectStatus(http.StatusCreated).Send(t)
			var started api.ExecuteDAG200JSONResponse
			server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
			root := ir.NewDAGRunRef(name, started.DagRunId)
			status := func() *ir.DAGRunStatus {
				a, err := server.DAGRunRepository.FindAttempt(ctx, root)
				if err != nil {
					return nil
				}
				st, _ := a.ReadStatus(ctx)
				return st
			}
			require.Eventually(t, func() bool {
				data, _ := os.ReadFile(filepath.Join(dir, "count"))
				st := status()
				return string(data) == "fail\nhold\n" && st != nil && len(st.Nodes[0].SubRuns) == 2
			}, 15*time.Second, 50*time.Millisecond)
			st := status()
			target, sibling := st.Nodes[0].SubRuns[0].DAGRunID, st.Nodes[0].SubRuns[1].DAGRunID
			state, original := readChildRun(t, server.Helper, root, target)
			require.Equal(t, scenario.initial, state)
			_, other := readChildRun(t, server.Helper, root, sibling)
			release("retry")
			submit := func(failure string, expected int) {
				server.Client().Post(fmt.Sprintf("/api/v1/dag-runs/%s/%s/attempts/%s/retry", root.Name, root.ID, st.AttemptID), map[string]any{
					"stepName": "work", "failureId": failure, "child": map[string]any{"parentStep": "fanout", "subDAGRunId": target, "includeDownstream": scenario.downstream},
				}).ExpectStatus(expected).Send(t)
			}
			submit("stale", http.StatusConflict)
			submit(original, http.StatusAccepted)
			submit(original, http.StatusConflict)
			_, queued := readChildRun(t, server.Helper, root, target)
			require.Equal(t, original, queued)
			release("release")
			require.Eventually(t, func() bool {
				s := status()
				return s != nil && s.Status == ir.Running && s.Nodes[0].Status != ir.NodeRunning
			}, 15*time.Second, 50*time.Millisecond)
			submit(original, http.StatusConflict)
			release("finish")
			require.Eventually(t, func() bool {
				s := status()
				return s != nil && s.Status == scenario.final
			}, 15*time.Second, 50*time.Millisecond)
			submit(original, http.StatusConflict)
			final := status()
			require.Equal(t, st.AttemptID, final.AttemptID)
			state, latest := readChildRun(t, server.Helper, root, target)
			require.Equal(t, scenario.final, state)
			require.NotEqual(t, original, latest)
			_, kept := readChildRun(t, server.Helper, root, sibling)
			require.Equal(t, other, kept)
			count, err := os.ReadFile(filepath.Join(dir, "count"))
			require.NoError(t, err)
			require.Equal(t, "fail\nhold\nfail\n", string(count))
			downstream, err := os.ReadFile(filepath.Join(dir, "downstream"))
			require.NoError(t, err)
			if scenario.final == ir.Aborted {
				require.Equal(t, ir.NodeAborted, final.Nodes[0].Status)
				require.True(t, final.Incomplete)
				require.Equal(t, "hold\n", string(downstream))
			} else {
				require.ElementsMatch(t, []string{"fail", "hold"}, strings.Fields(string(downstream)))
			}
			t.Logf("root=%s target=%s->%s sibling=%s starts=%v final=%v", st.AttemptID, original, latest, kept, strings.Fields(string(count)), state)
		})
	}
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

func TestMCPAttemptRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	ctx := server.Context
	client := mcp.NewClient(&mcp.Implementation{Name: "retry-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             fmt.Sprintf("http://127.0.0.1:%d/mcp", server.Config.Server.Port),
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	dir := t.TempDir()
	release := func(file string) { require.NoError(t, os.WriteFile(filepath.Join(dir, file), nil, 0600)) }
	defer release("finish")
	defer release("release")
	const name = "mcp-retry"
	spec := fmt.Sprintf(`type: graph
steps:
  - id: root_command
    run: echo root >> %[1]s/count; test -f %[1]s/fixed
  - id: fanout
    action: dag.run
    with:
      dag: child
    parallel:
      max_concurrent: 1
      items:
        - ITEM: fail
        - ITEM: hold
  - id: hold
    run: while [ ! -f %[1]s/finish ]; do sleep 0.05; done
---
name: child
params:
  - ITEM: pass
steps:
  - id: work
    run: |
      echo "${params.ITEM}" >> %[1]s/count
      if [ "${params.ITEM}" = hold ]; then
        while [ ! -f %[1]s/release ]; do sleep 0.05; done
      fi
      test -f %[1]s/fixed
`, test.PosixQuote(dir))
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).ExpectStatus(http.StatusCreated).Send(t)

	call := func(tool string, args map[string]any, code string) map[string]any {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		require.NoError(t, err)
		require.Equal(t, code != "", res.IsError, "%v", res.StructuredContent)
		out := res.StructuredContent.(map[string]any)
		if code != "" {
			require.Equal(t, code, out["code"], "%v", out)
		}
		return out
	}
	id := call("dagu_execute", map[string]any{"action": "start", "name": name}, "")["dagRunId"]
	read := func(child any) map[string]any {
		args := map[string]any{"target": "run", "name": name, "dagRunId": id}
		if child != nil {
			args["subRunId"] = child
		}
		return call("dagu_read", args, "")["data"].(map[string]any)
	}
	wait := func(f func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !f() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for run: %v", read(nil))
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
	wait(func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "count"))
		return strings.Contains(string(data), "hold") && read(nil)["steps"].([]any)[0].(map[string]any)["failureId"] != nil
	})
	failureOf := func(child any) any {
		return read(child)["steps"].([]any)[0].(map[string]any)["failureId"]
	}
	root := read(nil)
	steps := root["steps"].([]any)
	command, parent := steps[0].(map[string]any), steps[1].(map[string]any)
	children := parent["subRuns"].([]any)
	target, sibling := children[0].(map[string]any)["dagRunId"], children[1].(map[string]any)["dagRunId"]
	child, other := read(target), read(sibling)
	require.NotEmpty(t, command["failureId"])
	require.NotEmpty(t, failureOf(target))
	release("fixed")
	rootArgs := map[string]any{"action": "retry", "name": name, "dagRunId": id, "stepName": command["name"], "attemptId": root["attemptId"], "failureId": command["failureId"]}
	childArgs := maps.Clone(rootArgs)
	childArgs["stepName"], childArgs["failureId"] = "work", failureOf(target)
	childArgs["parentStep"], childArgs["subDAGRunId"] = parent["name"], target
	childArgs["includeDownstream"] = true
	for _, args := range []map[string]any{rootArgs, childArgs} {
		for _, field := range []string{"attemptId", "failureId"} {
			stale := maps.Clone(args)
			stale[field] = "stale"
			call("dagu_execute", stale, "conflict")
		}
		result := call("dagu_execute", args, "")
		require.Equal(t, true, result["accepted"])
		t.Logf("accepted %v attempt=%v failure=%v child=%v", args["stepName"], result["attemptId"], args["failureId"], args["subDAGRunId"])
		call("dagu_execute", args, "conflict")
	}
	require.Equal(t, child["attemptId"], read(target)["attemptId"])
	release("release")
	wait(func() bool {
		return read(nil)["steps"].([]any)[1].(map[string]any)["status"] == float64(ir.NodeSucceeded)
	})
	call("dagu_execute", childArgs, "conflict")
	require.Nil(t, failureOf(target))
	release("finish")
	wait(func() bool { return read(nil)["status"] == float64(ir.Succeeded) })
	for _, args := range []map[string]any{rootArgs, childArgs} {
		call("dagu_execute", args, "conflict")
	}
	require.Equal(t, root["attemptId"], read(nil)["attemptId"])
	require.NotEqual(t, child["attemptId"], read(target)["attemptId"])
	require.Equal(t, other["attemptId"], read(sibling)["attemptId"])
	count, err := os.ReadFile(filepath.Join(dir, "count"))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"root", "root", "fail", "fail", "hold"}, strings.Fields(string(count)))
	t.Logf("run=%v child=%v sibling=%v succeeded starts=%v", id, read(target)["attemptId"], other["attemptId"], strings.Fields(string(count)))
	ordinary := map[string]any{"action": "retry", "name": name, "dagRunId": id, "stepName": "root_command", "dryRun": true}
	preview := call("dagu_execute", ordinary, "")
	require.NotEmpty(t, preview["retryPlan"])
	require.Equal(t, root["attemptId"], read(nil)["attemptId"])
	delete(ordinary, "dryRun")
	call("dagu_execute", ordinary, "")
	wait(func() bool {
		latest := read(nil)
		return latest["attemptId"] != root["attemptId"] && latest["status"] == float64(ir.Succeeded)
	})
	after, err := os.ReadFile(filepath.Join(dir, "count"))
	require.NoError(t, err)
	require.Equal(t, string(count)+"root\n", string(after))
	t.Logf("preview unchanged, explicit retry succeeded attempt=%v", read(nil)["attemptId"])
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

// TestRetryFinishedParallelChildStep verifies RFC 027 finished-step live retry
// for a direct local parallel child DAG: fanout (BTC, SOL, ETH) finishes while
// an independent slow branch still runs, and retrying ETH's failed step reuses
// BTC and SOL and creates a new attempt only on ETH's original child run.
func TestRetryFinishedParallelChildStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	ctx := server.Context

	type scenario struct {
		name               string
		childContinueOn    bool
		parentContinueOn   bool
		fixETH             bool
		includeDownstream  bool
		withJoin           bool
		withConsumed       bool
		withUnrelatedFail  bool
		initialParent      ir.NodeStatus
		initialETH         ir.Status
		finalParent        ir.NodeStatus
		finalETH           ir.Status
		finalRoot          ir.Status
		wantHandler        string
		wantIncomplete     bool
		wantRejectedReason string
	}

	scenarios := []scenario{
		{
			name:              "recover",
			fixETH:            true,
			includeDownstream: true,
			initialParent:     ir.NodeFailed,
			initialETH:        ir.Failed,
			finalParent:       ir.NodeSucceeded,
			finalETH:          ir.Succeeded,
			finalRoot:         ir.Succeeded,
			wantHandler:       "success",
		},
		{
			name:              "fail_again",
			fixETH:            false,
			includeDownstream: true,
			initialParent:     ir.NodeFailed,
			initialETH:        ir.Failed,
			finalParent:       ir.NodeFailed,
			finalETH:          ir.Failed,
			finalRoot:         ir.Failed,
			wantHandler:       "failure",
		},
		{
			name:              "partial_parent_recovers",
			childContinueOn:   true,
			fixETH:            true,
			includeDownstream: true,
			initialParent:     ir.NodePartiallySucceeded,
			initialETH:        ir.PartiallySucceeded,
			finalParent:       ir.NodeSucceeded,
			finalETH:          ir.Succeeded,
			finalRoot:         ir.Succeeded,
			wantHandler:       "success",
		},
		{
			name:              "incomplete_single_step",
			fixETH:            true,
			includeDownstream: false,
			initialParent:     ir.NodeFailed,
			initialETH:        ir.Failed,
			finalParent:       ir.NodeAborted,
			finalETH:          ir.Aborted,
			finalRoot:         ir.Aborted,
			wantHandler:       "abort",
			wantIncomplete:    true,
		},
		{
			name:              "join_runs_after_recover",
			fixETH:            true,
			includeDownstream: true,
			withJoin:          true,
			initialParent:     ir.NodeFailed,
			initialETH:        ir.Failed,
			finalParent:       ir.NodeSucceeded,
			finalETH:          ir.Succeeded,
			finalRoot:         ir.Succeeded,
			wantHandler:       "success",
		},
		{
			name:               "consumed_rejected",
			parentContinueOn:   true,
			fixETH:             true,
			includeDownstream:  true,
			withConsumed:       true,
			initialParent:      ir.NodeFailed,
			initialETH:         ir.Failed,
			finalParent:        ir.NodeFailed,
			finalETH:           ir.Failed,
			finalRoot:          ir.PartiallySucceeded,
			wantHandler:        "success",
			wantRejectedReason: "consumer",
		},
		{
			name:              "preserves_unrelated_failure",
			fixETH:            true,
			includeDownstream: true,
			withUnrelatedFail: true,
			initialParent:     ir.NodeFailed,
			initialETH:        ir.Failed,
			finalParent:       ir.NodeSucceeded,
			finalETH:          ir.Succeeded,
			finalRoot:         ir.Failed,
			wantHandler:       "failure",
		},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			dir := t.TempDir()
			release := func(name string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0o600))
			}
			defer release("finish")

			parentContinue := ""
			if sc.parentContinueOn {
				parentContinue = "    continue_on:\n      failure: true\n"
			}
			childContinue := ""
			if sc.childContinueOn {
				childContinue = "    continue_on:\n      failure: true\n"
			}
			extraRootSteps := ""
			if sc.withJoin {
				extraRootSteps += fmt.Sprintf(`  - id: report
    depends: [fanout, slow_branch]
    run: printf '%%s\n' '${fanout.outputs}' > %[1]s/join_outputs && echo report >> %[1]s/root_runs
`, test.PosixQuote(dir))
			}
			if sc.withConsumed {
				extraRootSteps += fmt.Sprintf(`  - id: consumer
    depends: [fanout]
    run: echo consumer >> %[1]s/root_runs
`, test.PosixQuote(dir))
			}
			if sc.withUnrelatedFail {
				extraRootSteps += `  - id: unrelated_fail
    run: exit 17
`
			}

			dagName := "fg-" + sc.name
			spec := fmt.Sprintf(`type: graph
handler_on:
  success:
    run: echo success >> %[1]s/handlers
  failure:
    run: echo failure >> %[1]s/handlers
  abort:
    run: echo abort >> %[1]s/handlers
  exit:
    run: echo exit >> %[1]s/handlers
steps:
  - id: fanout
    action: dag.run
    with:
      dag: child
    output: FANOUT_RESULT
    parallel:
      items:
        - ASSET: BTC
        - ASSET: SOL
        - ASSET: ETH
%[2]s  - id: slow_branch
    run: |
      echo slow >> %[1]s/root_runs
      while [ ! -f %[1]s/finish ]; do sleep 0.05; done
%[3]s---
name: child
type: graph
params:
  - ASSET: BTC
steps:
  - id: work
    output: ASSET_OUT
    run: |
      echo "${params.ASSET}" >> %[1]s/child_work
      if [ "${params.ASSET}" = ETH ] && [ ! -f %[1]s/fix_eth ]; then
        echo "ETH_FAIL"
        exit 1
      fi
      echo "${params.ASSET}_OK"
%[4]s  - id: after
    depends: [work]
    output: AFTER_OUT
    run: |
      echo "${params.ASSET}" >> %[1]s/child_after
      echo "${params.ASSET}_DONE"
`, test.PosixQuote(dir), parentContinue, extraRootSteps, childContinue)

			server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
				Name: dagName,
				Spec: &spec,
			}).ExpectStatus(http.StatusCreated).Send(t)

			var started api.ExecuteDAG200JSONResponse
			server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{}).
				ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
			rootRef := ir.NewDAGRunRef(dagName, started.DagRunId)

			readRoot := func() *ir.DAGRunStatus {
				st, err := server.DAGRunMgr.GetSavedStatus(ctx, rootRef)
				if err != nil {
					return nil
				}
				return st
			}

			// Wait until fanout finishes while slow_branch is still running.
			require.Eventually(t, func() bool {
				st := readRoot()
				if st == nil || st.Status != ir.Running {
					return false
				}
				fanout, err := st.NodeByName("fanout")
				if err != nil || fanout.Status != sc.initialParent || len(fanout.SubRuns) != 3 {
					return false
				}
				slow, err := st.NodeByName("slow_branch")
				if err != nil || slow.Status != ir.NodeRunning {
					return false
				}
				if sc.withConsumed {
					consumer, err := st.NodeByName("consumer")
					if err != nil || consumer.Status != ir.NodeSucceeded {
						return false
					}
				}
				if sc.withUnrelatedFail {
					other, err := st.NodeByName("unrelated_fail")
					if err != nil || other.Status != ir.NodeFailed {
						return false
					}
				}
				return true
			}, 15*time.Second, 50*time.Millisecond)

			st := readRoot()
			fanoutNode, err := st.NodeByName("fanout")
			require.NoError(t, err)
			require.Len(t, fanoutNode.SubRuns, 3)
			btcID := fanoutNode.SubRuns[0].DAGRunID
			solID := fanoutNode.SubRuns[1].DAGRunID
			ethID := fanoutNode.SubRuns[2].DAGRunID

			btcStatus, btcOrigAttempt := readChildRun(t, server.Helper, rootRef, btcID)
			solStatus, solOrigAttempt := readChildRun(t, server.Helper, rootRef, solID)
			ethStatus, ethOrigAttempt := readChildRun(t, server.Helper, rootRef, ethID)
			require.Equal(t, ir.Succeeded, btcStatus)
			require.Equal(t, ir.Succeeded, solStatus)
			require.Equal(t, sc.initialETH, ethStatus)

			// Check child details failureId advertisement via API.
			var ethDetails api.GetSubDAGRunDetails200JSONResponse
			server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s", rootRef.Name, rootRef.ID, ethID)).
				ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &ethDetails)
			var workFailureID string
			for _, n := range ethDetails.DagRunDetails.Nodes {
				if n.Step.Name == "work" && n.FailureId != nil {
					workFailureID = *n.FailureId
				}
			}
			if sc.wantRejectedReason != "" {
				require.Empty(t, workFailureID, "consumed parent must not advertise failureId")
			} else {
				require.Equal(t, ethOrigAttempt, workFailureID)
			}

			if sc.fixETH {
				release("fix_eth")
			}

			submit := func(failureID string, expected int) string {
				resp := server.Client().Post(
					fmt.Sprintf("/api/v1/dag-runs/%s/%s/attempts/%s/retry", rootRef.Name, rootRef.ID, st.AttemptID),
					map[string]any{
						"stepName":  "work",
						"failureId": failureID,
						"child": map[string]any{
							"parentStep":        "fanout",
							"subDAGRunId":       ethID,
							"includeDownstream": sc.includeDownstream,
						},
					},
				).ExpectStatus(expected).Send(t)
				return resp.Body
			}

			// Stale failureId must always be rejected.
			submit("stale-failure-id", http.StatusConflict)

			if sc.wantRejectedReason != "" {
				body := submit(ethOrigAttempt, http.StatusConflict)
				require.Contains(t, body, sc.wantRejectedReason)
			} else {
				submit(ethOrigAttempt, http.StatusAccepted)
				// Immediate duplicate must be rejected.
				submit(ethOrigAttempt, http.StatusConflict)

				// Wait until fanout completes its reopened execution while slow_branch still runs.
				require.Eventually(t, func() bool {
					cur := readRoot()
					if cur == nil || cur.Status != ir.Running {
						return false
					}
					fn, err := cur.NodeByName("fanout")
					if err != nil {
						return false
					}
					_, latestETH := readChildRun(t, server.Helper, rootRef, ethID)
					return latestETH != ethOrigAttempt && fn.Status == sc.finalParent
				}, 15*time.Second, 50*time.Millisecond)
			}

			// Release the independent slow branch and wait for the root to settle.
			release("finish")
			require.Eventually(t, func() bool {
				cur := readRoot()
				return cur != nil && cur.Status == sc.finalRoot && cur.FinishedAt != ""
			}, 15*time.Second, 50*time.Millisecond)

			// Stale live retry after root finishes must be rejected and never fall back.
			submit(ethOrigAttempt, http.StatusConflict)

			final := readRoot()
			require.Equal(t, st.AttemptID, final.AttemptID, "root must keep its original attempt ID")
			require.Equal(t, sc.finalRoot, final.Status)
			require.Equal(t, sc.wantIncomplete, final.Incomplete)

			finalFanout, err := final.NodeByName("fanout")
			require.NoError(t, err)
			require.Equal(t, sc.finalParent, finalFanout.Status)
			require.Len(t, finalFanout.SubRuns, 3)
			require.Equal(t, []string{btcID, solID, ethID}, []string{
				finalFanout.SubRuns[0].DAGRunID,
				finalFanout.SubRuns[1].DAGRunID,
				finalFanout.SubRuns[2].DAGRunID,
			}, "original child identities and order must be preserved")

			// Verify child attempt IDs: BTC and SOL untouched, only ETH got a new attempt (unless rejected).
			_, btcFinalAttempt := readChildRun(t, server.Helper, rootRef, btcID)
			_, solFinalAttempt := readChildRun(t, server.Helper, rootRef, solID)
			ethFinalStatus, ethFinalAttempt := readChildRun(t, server.Helper, rootRef, ethID)
			require.Equal(t, btcOrigAttempt, btcFinalAttempt, "BTC must be reused")
			require.Equal(t, solOrigAttempt, solFinalAttempt, "SOL must be reused")
			require.Equal(t, sc.finalETH, ethFinalStatus)
			if sc.wantRejectedReason != "" {
				require.Equal(t, ethOrigAttempt, ethFinalAttempt)
			} else {
				require.NotEqual(t, ethOrigAttempt, ethFinalAttempt, "ETH must get a new attempt on its original run")
			}

			// Verify execution counts.
			workLines, err := os.ReadFile(filepath.Join(dir, "child_work"))
			require.NoError(t, err)
			expectedWork := []string{"BTC", "SOL", "ETH", "ETH"}
			if sc.wantRejectedReason != "" {
				expectedWork = []string{"BTC", "SOL", "ETH"}
			}
			require.ElementsMatch(t, expectedWork, strings.Fields(string(workLines)))

			rootRuns, err := os.ReadFile(filepath.Join(dir, "root_runs"))
			require.NoError(t, err)
			expectedRootRuns := []string{"slow"}
			if sc.withJoin {
				expectedRootRuns = append(expectedRootRuns, "report")
			}
			if sc.withConsumed {
				expectedRootRuns = append(expectedRootRuns, "consumer")
			}
			require.ElementsMatch(t, expectedRootRuns, strings.Fields(string(rootRuns)))

			// Verify aggregated outputs on recovery and join.
			if sc.finalParent == ir.NodeSucceeded {
				require.NotNil(t, finalFanout.OutputsValue)
				require.Contains(t, *finalFanout.OutputsValue, "BTC_OK")
				require.Contains(t, *finalFanout.OutputsValue, "SOL_OK")
				require.Contains(t, *finalFanout.OutputsValue, "ETH_OK")
				require.NotNil(t, finalFanout.OutputVariables)
				raw, ok := finalFanout.OutputVariables.Load("FANOUT_RESULT")
				require.True(t, ok)
				_, jsonText, cut := strings.Cut(raw.(string), "=")
				require.True(t, cut)
				var agg struct {
					Summary struct {
						Total     int `json:"total"`
						Succeeded int `json:"succeeded"`
						Failed    int `json:"failed"`
					} `json:"summary"`
					Results []struct {
						DAGRunID string `json:"dagRunId"`
						Status   string `json:"status"`
					} `json:"results"`
				}
				require.NoError(t, json.Unmarshal([]byte(jsonText), &agg))
				require.Equal(t, 3, agg.Summary.Total)
				require.Equal(t, 3, agg.Summary.Succeeded)
				require.Equal(t, 0, agg.Summary.Failed)
				require.Len(t, agg.Results, 3)
				require.Equal(t, []string{btcID, solID, ethID}, []string{
					agg.Results[0].DAGRunID,
					agg.Results[1].DAGRunID,
					agg.Results[2].DAGRunID,
				})
				if sc.withJoin {
					joinOut, err := os.ReadFile(filepath.Join(dir, "join_outputs"))
					require.NoError(t, err)
					require.Contains(t, string(joinOut), "ETH_OK")
					require.Contains(t, string(joinOut), "BTC_OK")
					require.Contains(t, string(joinOut), "SOL_OK")
				}
			}

			// Verify lifecycle handlers ran once with the final outcome.
			handlers, err := os.ReadFile(filepath.Join(dir, "handlers"))
			require.NoError(t, err)
			require.Equal(t, []string{sc.wantHandler, "exit"}, strings.Fields(string(handlers)))
		})
	}
}

// TestFinishedGroupRetryDynamicItemsBypassAndMCP verifies dynamic item
// stability, child bypassPreconditions, MCP read/execute parity (including
// consumed rejection reason), and ordinary post-finish retry behavior.
func TestFinishedGroupRetryDynamicItemsBypassAndMCP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	ctx := server.Context
	client := mcp.NewClient(&mcp.Implementation{Name: "fg-mcp-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             fmt.Sprintf("http://127.0.0.1:%d/mcp", server.Config.Server.Port),
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()

	call := func(tool string, args map[string]any, code string) map[string]any {
		t.Helper()
		res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
		require.NoError(t, err)
		require.Equal(t, code != "", res.IsError, "%v", res.StructuredContent)
		out := res.StructuredContent.(map[string]any)
		if code != "" {
			require.Equal(t, code, out["code"], "%v", out)
		}
		return out
	}

	dir := t.TempDir()
	itemsFile := filepath.Join(dir, "items.txt")
	require.NoError(t, os.WriteFile(itemsFile, []byte("BTC SOL ETH"), 0o600))
	gateFile := filepath.Join(dir, "precond_open")
	require.NoError(t, os.WriteFile(gateFile, nil, 0o600))
	release := func(file string) { require.NoError(t, os.WriteFile(filepath.Join(dir, file), nil, 0o600)) }
	defer release("finish")

	const name = "fg-mcp-dynamic"
	spec := fmt.Sprintf(`type: graph
steps:
  - id: load_items
    output: ITEMS
    run: cat %[1]s
  - id: fanout
    depends: [load_items]
    action: dag.run
    with:
      dag: child
      params: "ITEM=${ITEM}"
    parallel: ${ITEMS}
  - id: slow_branch
    run: while [ ! -f %[2]s/finish ]; do sleep 0.05; done
---
name: child
type: graph
params:
  - ITEM: BTC
steps:
  - id: work
    preconditions:
      - "test -f %[3]s"
    run: |
      echo "${params.ITEM}" >> %[2]s/work_runs
      if [ "${params.ITEM}" = ETH ] && [ ! -f %[2]s/fix_eth ]; then
        exit 1
      fi
  - id: after
    depends: [work]
    run: echo "${params.ITEM}" >> %[2]s/after_runs
`, test.PosixQuote(itemsFile), test.PosixQuote(dir), test.PosixQuote(gateFile))

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).ExpectStatus(http.StatusCreated).Send(t)
	runID := call("dagu_execute", map[string]any{"action": "start", "name": name}, "")["dagRunId"]

	readRun := func(child any) map[string]any {
		args := map[string]any{"target": "run", "name": name, "dagRunId": runID}
		if child != nil {
			args["subRunId"] = child
		}
		return call("dagu_read", args, "")["data"].(map[string]any)
	}
	wait := func(cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting: root=%v", readRun(nil))
			}
			time.Sleep(50 * time.Millisecond)
		}
	}

	stepByName := func(run map[string]any, stepName string) map[string]any {
		for _, raw := range run["steps"].([]any) {
			m := raw.(map[string]any)
			if m["name"] == stepName {
				return m
			}
		}
		return nil
	}

	// Wait for fanout to finish Failed while slow_branch still runs.
	wait(func() bool {
		root := readRun(nil)
		if root["status"] != float64(ir.Running) {
			return false
		}
		fn := stepByName(root, "fanout")
		slow := stepByName(root, "slow_branch")
		return fn != nil && fn["status"] == float64(ir.NodeFailed) &&
			slow != nil && slow["status"] == float64(ir.NodeRunning)
	})

	root := readRun(nil)
	subRuns := stepByName(root, "fanout")["subRuns"].([]any)
	require.Len(t, subRuns, 3)
	btcID := subRuns[0].(map[string]any)["dagRunId"]
	solID := subRuns[1].(map[string]any)["dagRunId"]
	ethID := subRuns[2].(map[string]any)["dagRunId"]

	btcOrig := readRun(btcID)["attemptId"]
	solOrig := readRun(solID)["attemptId"]
	ethData := readRun(ethID)
	ethOrig := ethData["attemptId"]
	ethFailureID := ethData["steps"].([]any)[0].(map[string]any)["failureId"]
	require.Equal(t, ethOrig, ethFailureID)

	// Mutate items file AND close ETH's precondition before retrying with bypassPreconditions: true.
	require.NoError(t, os.WriteFile(itemsFile, []byte("DOGE XRP"), 0o600))
	require.NoError(t, os.Remove(gateFile))
	release("fix_eth")

	args := map[string]any{
		"action":              "retry",
		"name":                name,
		"dagRunId":            runID,
		"attemptId":           root["attemptId"],
		"stepName":            "work",
		"failureId":           ethFailureID,
		"parentStep":          "fanout",
		"subDAGRunId":         ethID,
		"includeDownstream":   true,
		"bypassPreconditions": true,
	}
	stale := maps.Clone(args)
	stale["failureId"] = "stale"
	call("dagu_execute", stale, "conflict")

	accepted := call("dagu_execute", args, "")
	require.Equal(t, true, accepted["accepted"])
	call("dagu_execute", args, "conflict")

	wait(func() bool {
		cur := readRun(nil)
		return cur["status"] == float64(ir.Running) &&
			stepByName(cur, "fanout")["status"] == float64(ir.NodeSucceeded)
	})

	// Release slow_branch and verify root finishes Succeeded on same attemptId.
	release("finish")
	wait(func() bool { return readRun(nil)["status"] == float64(ir.Succeeded) })

	// Stale live attempt retry after root finishes must reject, never fall back.
	call("dagu_execute", args, "conflict")

	finalRoot := readRun(nil)
	require.Equal(t, root["attemptId"], finalRoot["attemptId"])
	require.Equal(t, btcOrig, readRun(btcID)["attemptId"])
	require.Equal(t, solOrig, readRun(solID)["attemptId"])
	require.NotEqual(t, ethOrig, readRun(ethID)["attemptId"])

	workRuns, err := os.ReadFile(filepath.Join(dir, "work_runs"))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"BTC", "SOL", "ETH", "ETH"}, strings.Fields(string(workRuns)))
	afterRuns, err := os.ReadFile(filepath.Join(dir, "after_runs"))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"BTC", "SOL", "ETH"}, strings.Fields(string(afterRuns)))

	// Ordinary post-finish retry still works unchanged.
	ordinary := map[string]any{"action": "retry", "name": name, "dagRunId": runID, "stepName": "slow_branch"}
	call("dagu_execute", ordinary, "")
	wait(func() bool {
		cur := readRun(nil)
		return cur["attemptId"] != root["attemptId"] && cur["status"] == float64(ir.Succeeded)
	})
}

// TestPostRunInputsRetryRejectsRestoredFanoutChildRetry verifies end-to-end
// over HTTP that after `inputs -> fanout` fails on ETH, a post-run targeted
// retry of `inputs` alone (without downstream) neither exposes a failureId for
// the restored ETH failure nor accepts a live attempt retry while `inputs` runs.
func TestPostRunInputsRetryRejectsRestoredFanoutChildRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	dir := t.TempDir()
	gateFile := filepath.Join(dir, "inputs_gate")
	ethRunsFile := filepath.Join(dir, "eth_runs")
	require.NoError(t, os.WriteFile(gateFile, []byte("ok"), 0o600))

	dagName := "fg-postrun-inputs-scope"
	spec := fmt.Sprintf(`type: graph
steps:
  - id: inputs
    run: while [ ! -f %[1]s ]; do sleep 0.05; done
  - id: fanout
    depends: [inputs]
    action: dag.run
    with:
      dag: child
    parallel:
      items:
        - ASSET: BTC
        - ASSET: SOL
        - ASSET: ETH
---
name: child
type: graph
params:
  - ASSET: BTC
steps:
  - id: work
    run: |
      if [ "${params.ASSET}" = ETH ]; then
        echo run >> %[2]s
        exit 1
      fi
`, gateFile, ethRunsFile)

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: dagName, Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)
	var startResp api.ExecuteDAG200JSONResponse
	server.Client().Post(fmt.Sprintf("/api/v1/dags/%s/start", dagName), api.ExecuteDAGJSONRequestBody{}).
		ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &startResp)
	runID := startResp.DagRunId

	getRoot := func() api.DAGRunDetails {
		var r api.GetDAGRunDetails200JSONResponse
		server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s", dagName, runID)).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &r)
		return r.DagRunDetails
	}
	getChild := func(subID string) api.DAGRunDetails {
		var r api.GetSubDAGRunDetails200JSONResponse
		server.Client().Get(fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s", dagName, runID, subID)).
			ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &r)
		return r.DagRunDetails
	}

	var attempt1 api.DAGRunDetails
	require.Eventually(t, func() bool {
		attempt1 = getRoot()
		return attempt1.Status == api.StatusFailed && attempt1.FinishedAt != ""
	}, 20*time.Second, 50*time.Millisecond)
	var fanoutSubRuns []api.SubDAGRun
	for _, n := range attempt1.Nodes {
		if n.Step.Name == "fanout" && n.SubRuns != nil {
			fanoutSubRuns = *n.SubRuns
		}
	}
	require.Len(t, fanoutSubRuns, 3)
	ethID := fanoutSubRuns[2].DagRunId
	ethAttempt1 := getChild(ethID).AttemptId
	require.NotNil(t, ethAttempt1)

	// Close the gate so `inputs` stays running during attempt 2, then launch a
	// post-run targeted retry of `inputs` alone (without downstream).
	require.NoError(t, os.Remove(gateFile))
	server.Client().Post(fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", dagName, runID), map[string]any{
		"dagRunId": runID,
		"stepName": "inputs",
	}).ExpectStatus(http.StatusOK).Send(t)

	var attempt2 api.DAGRunDetails
	require.Eventually(t, func() bool {
		attempt2 = getRoot()
		if attempt2.Status != api.StatusRunning || attempt2.AttemptId == nil || attempt1.AttemptId == nil || *attempt2.AttemptId == *attempt1.AttemptId {
			return false
		}
		var inputsRunning, fanoutFailed bool
		for _, n := range attempt2.Nodes {
			if n.Step.Name == "inputs" && n.Status == api.NodeStatusRunning {
				inputsRunning = true
			}
			if n.Step.Name == "fanout" && n.Status == api.NodeStatusFailed {
				fanoutFailed = true
			}
		}
		return inputsRunning && fanoutFailed
	}, 20*time.Second, 50*time.Millisecond)

	// Snapshot must NOT advertise failureId on the restored ETH child while
	// inputs runs in attempt 2.
	ethDetails := getChild(ethID)
	require.Len(t, ethDetails.Nodes, 1)
	require.Nil(t, ethDetails.Nodes[0].FailureId)

	// Direct live attempt retry must return 409 Conflict and must NOT bypass
	// still-running `inputs` or start ETH again.
	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/attempts/%s/retry", dagName, runID, *attempt2.AttemptId),
		map[string]any{
			"stepName":  "work",
			"failureId": *ethAttempt1,
			"child": map[string]any{
				"parentStep":        "fanout",
				"subDAGRunId":       ethID,
				"includeDownstream": true,
			},
		},
	).ExpectStatus(http.StatusConflict).Send(t)

	// Finish `inputs` and confirm ETH only ever ran once (in attempt 1).
	require.NoError(t, os.WriteFile(gateFile, []byte("ok"), 0o600))
	require.Eventually(t, func() bool {
		cur := getRoot()
		return cur.FinishedAt != "" && cur.Status != api.StatusRunning
	}, 20*time.Second, 50*time.Millisecond)
	ethRuns, err := os.ReadFile(ethRunsFile)
	require.NoError(t, err)
	require.Equal(t, []string{"run"}, strings.Fields(string(ethRuns)))
}
