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
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmd"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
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

// A failed step of an ended child run is retried while the parallel step that
// called it still runs. A call whose preconditions are not met anymore is refused,
// which changes nothing, whether the call runs or has ended. A used result, as in
// the child of #4111 that went on after the failure, needs includeDownstream, and
// the later step then runs again too.
func TestRetryParallelChildStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	ctx := server.Context
	for _, scenario := range []struct {
		name           string
		initial, final ir.Status // final is unset when the retry does not run.
	}{
		{"recover", ir.Failed, ir.Succeeded},
		{"used", ir.PartiallySucceeded, ir.Succeeded},
		{"gated", ir.Failed, ir.NotStarted},
		{"independent", ir.Failed, ir.Failed},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			dir := t.TempDir()
			release := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
			defer release("finish")
			defer release("release")
			extra, policy, gate := "", "", ""
			switch scenario.name {
			case "used":
				policy = "    continue_on:\n      failure: true\n"
			case "gated":
				gate = fmt.Sprintf("    preconditions: test ! -f %s/retry\n", test.PosixQuote(dir))
			case "independent":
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
    output: RESULT
%[4]s  - id: hold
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
%[3]s`, test.PosixQuote(dir), policy, extra, gate)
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
			body := map[string]any{"dagRunId": root.ID, "stepName": "work", "subDAGRunId": target}
			submit := func(failure string, expected int) string {
				body["failureId"] = ir.FailureID(failure, 0)
				return server.Client().Post(fmt.Sprintf("/api/v1/dag-runs/%s/%s/retry", root.Name, root.ID), body).
					ExpectStatus(expected).Send(t).Body
			}
			submit("stale", http.StatusConflict)
			downstreamRuns := []string{"fail", "hold"}
			if scenario.name == "used" {
				require.Contains(t, submit(original, http.StatusConflict), "Retry with the downstream steps to run them again too.")
				body["includeDownstream"] = true
				downstreamRuns = append(downstreamRuns, "fail")
			}
			if scenario.name == "gated" {
				require.Contains(t, submit(original, http.StatusConflict), unmetRefusal("fanout"))
				release("release")
				require.Eventually(t, func() bool { return status().Nodes[0].Status == ir.NodeFailed }, 15*time.Second, 50*time.Millisecond)
				ended := status().Nodes[0]
				require.Contains(t, ended.Error, "parallel execution failed")
				result, _ := ended.OutputVariables.Load("RESULT")
				require.Contains(t, result, `"succeeded": 1`)
				require.Contains(t, submit(original, http.StatusConflict), unmetRefusal("fanout"))
				refused := status().Nodes[0]
				ended.FinishedAt = refused.FinishedAt // The status shows it from the next write on.
				before, err := json.Marshal(ended)
				require.NoError(t, err)
				after, err := json.Marshal(refused)
				require.NoError(t, err)
				require.JSONEq(t, string(before), string(after))
				_, latest := readChildRun(t, server.Helper, root, target)
				require.Equal(t, original, latest)
				return
			}
			submit(original, http.StatusOK)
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
			require.ElementsMatch(t, downstreamRuns, strings.Fields(string(downstream)))
			t.Logf("root=%s target=%s->%s sibling=%s starts=%v final=%v", st.AttemptID, original, latest, kept, strings.Fields(string(count)), state)
		})
	}
}

// A failed step runs again while other branches run, then the steps that its
// failure blocked, both in the root run and in a running child run. A step whose
// result a later step used is refused by the name of that step.
func TestRetryWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	th := test.Command{Helper: server.Helper}
	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
	defer touch("handled")
	defer touch("release")
	branches := fmt.Sprintf(`type: graph
steps:
  - id: fetch_a
    run: echo a >> %[1]s/$DAG_NAME; test -f %[1]s/fixed
  - id: load_a
    depends: fetch_a
    run: echo load >> %[1]s/$DAG_NAME
  - id: fetch_b
    run: echo b >> %[1]s/$DAG_NAME; while [ ! -f %[1]s/release ]; do sleep 0.05; done
  - id: optional
    continue_on: failed
    run: exit 1
  - id: report
    depends: optional
    run: echo report >> %[1]s/$DAG_NAME
`, test.PosixQuote(dir))
	const name = "retry-running"
	handler := fmt.Sprintf("handler_on:\n  exit:\n    run: while [ ! -f %s/handled ]; do sleep 0.05; done\n", test.PosixQuote(dir))
	spec := handler + branches + "  - id: call\n    action: dag.run\n    with:\n      dag: retry-running-child\n---\nname: retry-running-child\n" + branches
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).ExpectStatus(http.StatusCreated).Send(t)
	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	url := "/api/v1/dag-runs/" + name + "/" + started.DagRunId
	read := func(path string) map[string]api.Node {
		var body struct {
			DagRunDetails api.DAGRunDetails `json:"dagRunDetails"`
		}
		response := server.Client().Get(url + path).Send(t)
		nodes := make(map[string]api.Node)
		if response.Response.StatusCode() == http.StatusOK {
			response.Unmarshal(t, &body)
			for _, node := range body.DagRunDetails.Nodes {
				nodes[node.Step.Name] = node
			}
		}
		return nodes
	}
	wait := func(path string, loaded api.NodeStatus) (nodes map[string]api.Node) {
		require.Eventually(t, func() bool {
			nodes = read(path)
			return nodes["load_a"].Status == loaded && nodes["report"].Status == api.NodeStatus(ir.NodeSucceeded) &&
				nodes["fetch_b"].Status == api.NodeStatus(ir.NodeRunning)
		}, 15*time.Second, 50*time.Millisecond)
		return nodes
	}
	blocked, loaded := api.NodeStatus(ir.NodeAborted), api.NodeStatus(ir.NodeSucceeded)
	wait("", blocked)
	childRunID := (*read("")["call"].SubRuns)[0].DagRunId
	childPath := "/sub-dag-runs/" + childRunID
	child := wait(childPath, blocked)

	const refusal = `Later step "report" already used this result.`
	require.Nil(t, child["fetch_a"].RetryRefusal)
	require.Equal(t, refusal, *child["optional"].RetryRefusal)
	retry := func(step string, want int) string {
		return server.Client().Post(url+"/retry", api.RetryDAGRunJSONRequestBody{
			DagRunId: started.DagRunId, StepName: &step, SubDAGRunId: &childRunID, FailureId: child[step].FailureId,
		}).ExpectStatus(want).Send(t).Body
	}
	command := func(step string) error {
		return th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id=" + started.DagRunId, "--step=" + step, name}})
	}
	touch("fixed")
	require.Contains(t, retry("optional", http.StatusConflict), "already used this result")
	require.EqualError(t, command("optional"), refusal)
	retry("fetch_a", http.StatusOK)
	require.Contains(t, retry("fetch_a", http.StatusConflict), "This failure was already retried.")
	require.NoError(t, command("fetch_a"))
	for path, dag := range map[string]string{"": name, childPath: "retry-running-child"} {
		wait(path, loaded)
		runs, err := os.ReadFile(filepath.Join(dir, dag))
		require.NoError(t, err)
		require.ElementsMatch(t, []string{"a", "b", "report", "a", "load"}, strings.Fields(string(runs)))
	}
	touch("release")
	require.Eventually(t, func() bool {
		return read("")["call"].Status == api.NodeStatus(ir.NodePartiallySucceeded)
	}, 15*time.Second, 50*time.Millisecond)

	// Only the exit handler still runs.
	const ended = "All steps of the run have ended, so they cannot be changed until the run itself ends."
	require.Eventually(t, func() bool {
		reason := read("")["optional"].RetryRefusal
		return reason != nil && *reason == ended
	}, 15*time.Second, 50*time.Millisecond)
	require.EqualError(t, command("optional"), ended)
	touch("handled")
	require.Eventually(t, func() bool {
		return read("")["optional"].RetryRefusal == nil
	}, 15*time.Second, 50*time.Millisecond)
}

// unmetRefusal is how the API says that the preconditions of a call are not met.
func unmetRefusal(call string) string {
	return fmt.Sprintf(`Step \"%s\" does not meet its preconditions now.`, call)
}

// liveRun is a run that a test starts and watches through the API.
type liveRun struct {
	server test.Server
	name   string
	id     string
}

func startLiveRun(t *testing.T, server test.Server, name, spec string) liveRun {
	t.Helper()
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: name, Spec: &spec}).ExpectStatus(http.StatusCreated).Send(t)
	var started api.ExecuteDAG200JSONResponse
	server.Client().Post("/api/v1/dags/"+name+"/start", api.ExecuteDAGJSONRequestBody{}).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &started)
	return liveRun{server: server, name: name, id: started.DagRunId}
}

func (r liveRun) url() string { return "/api/v1/dag-runs/" + r.name + "/" + r.id }

// child returns the ID of the child run that a chain of calls leads to. Each
// call but the last must have one child run.
func (r liveRun) child(t *testing.T, index int, calls ...string) string {
	t.Helper()
	runID := ""
	for i, call := range calls {
		_, nodes := r.read(t, runID)
		n := 0
		if i == len(calls)-1 {
			n = index
		}
		require.NotNil(t, nodes[call].SubRuns)
		runID = (*nodes[call].SubRuns)[n].DagRunId
	}
	return runID
}

// read returns the root run, or a child run of it, and its steps by name.
func (r liveRun) read(t *testing.T, childRunID string) (api.DAGRunDetails, map[string]api.Node) {
	t.Helper()
	url := r.url()
	if childRunID != "" {
		url += "/sub-dag-runs/" + childRunID
	}
	var body struct {
		DagRunDetails api.DAGRunDetails `json:"dagRunDetails"`
	}
	nodes := make(map[string]api.Node)
	if response := r.server.Client().Get(url).Send(t); response.Response.StatusCode() == http.StatusOK {
		response.Unmarshal(t, &body)
		for _, node := range body.DagRunDetails.Nodes {
			nodes[node.Step.Name] = node
		}
	}
	return body.DagRunDetails, nodes
}

// await waits until the named steps of the root run have a status. A step that ran
// shows its end shortly before its finish time. One that never started has none.
func (r liveRun) await(t *testing.T, status ir.NodeStatus, steps ...string) {
	t.Helper()
	r.awaitIn(t, "", status, steps...)
}

// awaitIn does the same for a child run, whose stored status can lack the finish
// time until something else happens in it.
func (r liveRun) awaitIn(t *testing.T, childRunID string, status ir.NodeStatus, steps ...string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, nodes := r.read(t, childRunID)
		return !slices.ContainsFunc(steps, func(step string) bool {
			node := nodes[step]
			unsettled := childRunID == "" && status.IsDone() && node.StartedAt != "" && node.FinishedAt == ""
			return node.Status != api.NodeStatus(status) || unsettled
		})
	}, 20*time.Second, 50*time.Millisecond)
}

func (r liveRun) awaitEnd(t *testing.T, want ir.Status) {
	t.Helper()
	require.Eventually(t, func() bool {
		run, _ := r.read(t, "")
		return run.Status == api.Status(want)
	}, 20*time.Second, 50*time.Millisecond)
}

// retry asks for a retry of the step work of a child run and returns the reply.
func (r liveRun) retry(t *testing.T, childRunID string, bypass bool, want int) string {
	t.Helper()
	step := "work"
	return r.server.Client().Post(r.url()+"/retry", api.RetryDAGRunJSONRequestBody{
		DagRunId: r.id, StepName: &step, SubDAGRunId: &childRunID, BypassPreconditions: &bypass,
	}).ExpectStatus(want).Send(t).Body
}

// A step of a child run whose call has ended runs again while another branch of
// the root runs. Only that child run and the steps that its failure blocked
// follow, at every depth, and the run ends like one that never failed.
func TestRetryFinishedCall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	th := test.Command{Helper: server.Helper}
	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
	defer touch("finish")
	run := startLiveRun(t, server, "retry-finished", fmt.Sprintf(`type: graph
handler_on:
  success:
    run: echo success >> %[1]s/runs
  failure:
    run: echo failure >> %[1]s/runs
steps:
  - id: group
    preconditions: test ! -f %[1]s/closed
    action: dag.run
    with:
      dag: leaf
    parallel:
      max_concurrent: 1
      items:
        - ITEM: bad
        - ITEM: good
        - ITEM: worse
    output: GROUP
  - id: after_group
    depends: group
    run: printf '%%s' "$GROUP" > %[1]s/group
  - id: single
    action: dag.run
    with:
      dag: middle
  - id: after_single
    depends: single
    run: echo after_single >> %[1]s/runs
  - id: hold
    run: while [ ! -f %[1]s/finish ]; do sleep 0.05; done
---
name: middle
type: graph
steps:
  - id: inner
    preconditions: test -d %[1]s
    action: dag.run
    with:
      dag: leaf
      params: ITEM=deep
  - id: after_inner
    depends: inner
    run: echo after_inner >> %[1]s/runs
---
name: leaf
type: graph
params:
  - ITEM: none
steps:
  - id: before
    run: echo "before ${params.ITEM}" >> %[1]s/runs
  - id: work
    depends: before
    run: echo "work ${params.ITEM}" >> %[1]s/runs; [ "${params.ITEM}" = good ] || test -f %[1]s/fixed
  - id: after
    depends: work
    run: echo "after ${params.ITEM}" >> %[1]s/runs
`, test.PosixQuote(dir)))
	run.await(t, ir.NodeFailed, "group", "single")
	root, steps := run.read(t, "")
	bad, good, worse := run.child(t, 0, "group"), run.child(t, 1, "group"), run.child(t, 2, "group")
	deep := run.child(t, 0, "single", "inner")
	kept, _ := run.read(t, good)
	touch("fixed")

	// A call whose preconditions are not met is not touched, and a retry that
	// bypasses them does so for itself only.
	touch("closed")
	require.Contains(t, run.retry(t, bad, false, http.StatusConflict), unmetRefusal("group"))
	_, unchanged := run.read(t, "")
	require.Equal(t, steps["group"], unchanged["group"])
	run.retry(t, bad, true, http.StatusOK)
	require.Contains(t, run.retry(t, worse, false, http.StatusConflict), unmetRefusal("group"))
	require.NoError(t, os.Remove(filepath.Join(dir, "closed")))
	run.retry(t, worse, false, http.StatusOK)

	// Only the child run itself could check the preconditions of a call in it.
	require.Contains(t, run.retry(t, deep, false, http.StatusConflict), `The preconditions of step \"inner\" cannot be checked`)
	th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: []string{
		"retry", "--run-id=" + run.id, "--sub-run-id=" + deep, "--step=work", "--bypass-preconditions", run.name,
	}})
	run.await(t, ir.NodeSucceeded, "group", "after_group", "single", "after_single")
	run.awaitEnd(t, ir.Running)
	touch("finish")
	run.awaitEnd(t, ir.Succeeded)

	ended, _ := run.read(t, "")
	require.Equal(t, root.AttemptId, ended.AttemptId)
	reused, _ := run.read(t, good)
	require.Equal(t, kept.AttemptId, reused.AttemptId)
	var output struct {
		Summary struct{ Total, Succeeded, Failed int }
	}
	data, err := os.ReadFile(filepath.Join(dir, "group"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &output), "%s", data)
	require.Equal(t, 3, output.Summary.Total)
	require.Equal(t, 3, output.Summary.Succeeded)
	runs, err := os.ReadFile(filepath.Join(dir, "runs"))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{
		"before bad", "work bad", "work bad", "after bad",
		"before good", "work good", "after good",
		"before worse", "work worse", "work worse", "after worse",
		"before deep", "work deep", "work deep", "after deep", "after_inner", "after_single",
		"success",
	}, strings.Split(strings.TrimSpace(string(runs)), "\n"))
}

// A call whose result a later step used is not retried. A stop ends a retried
// child run, and no step after the call starts.
func TestStopRetriedCall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t)
	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
	run := startLiveRun(t, server, "stop-retried", fmt.Sprintf(`type: graph
steps:
  - id: optional
    continue_on: failed
    action: dag.run
    with:
      dag: leaf
  - id: report
    depends: optional
    run: exit 0
  - id: call
    action: dag.run
    with:
      dag: leaf
      params: ITEM=call
  - id: blocked
    depends: call
    run: touch %[1]s/blocked
  - id: hold
    run: sleep 60
---
name: leaf
params:
  - ITEM: none
steps:
  - id: work
    run: test -f %[1]s/fixed && sleep 60
`, test.PosixQuote(dir)))
	run.await(t, ir.NodeFailed, "optional", "call")
	run.await(t, ir.NodeSucceeded, "report")
	optional, call := run.child(t, 0, "optional"), run.child(t, 0, "call")
	_, steps := run.read(t, optional)
	require.Equal(t, `Later step "report" already used this result.`, *steps["work"].RetryRefusal)
	require.Contains(t, run.retry(t, optional, false, http.StatusConflict), "already used this result")

	touch("fixed")
	run.retry(t, call, false, http.StatusOK)
	require.Eventually(t, func() bool {
		_, steps := run.read(t, call)
		return steps["work"].Status == api.NodeStatus(ir.NodeRunning)
	}, 20*time.Second, 50*time.Millisecond)
	server.Client().Post(run.url()+"/stop", nil).ExpectStatus(http.StatusOK).Send(t)
	run.awaitEnd(t, ir.Aborted)
	child, _ := run.read(t, call)
	require.Equal(t, api.Status(ir.Aborted), child.Status)
	require.NoFileExists(t, filepath.Join(dir, "blocked"))
}

// A later step in an ended run between the failed step and the root used the
// result. A retry with includeDownstream runs the step and every step after it
// on the path again, a later call with a new child run, while steps off the path
// keep their results. Without it, the retry is refused by the name of the later
// step. A later step of the running root that used the result refuses the retry
// either way.
func TestRetryUsedResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	th := test.Command{Helper: server.Helper}
	dir := t.TempDir()
	touch := func(name string) { require.NoError(t, os.WriteFile(filepath.Join(dir, name), nil, 0600)) }
	defer touch("finish")
	run := startLiveRun(t, server, "retry-used", fmt.Sprintf(`type: graph
steps:
  - id: single
    action: dag.run
    with:
      dag: middle
  - id: optional
    continue_on: failed
    action: dag.run
    with:
      dag: leaf
      params: ITEM=optional
  - id: report
    depends: optional
    run: echo report >> %[1]s/runs
  - id: hold
    run: while [ ! -f %[1]s/finish ]; do sleep 0.05; done
---
name: middle
type: graph
steps:
  - id: inner
    continue_on: failed
    action: dag.run
    with:
      dag: leaf
      params: ITEM=deep
  - id: after_inner
    depends: inner
    run: echo after_inner >> %[1]s/runs
  - id: notify
    depends: after_inner
    action: dag.run
    with:
      dag: note
  - id: aside
    run: echo aside >> %[1]s/runs
---
name: note
steps:
  - id: write
    run: echo note >> %[1]s/runs
---
name: leaf
type: graph
params:
  - ITEM: none
steps:
  - id: work
    run: echo "work ${params.ITEM}" >> %[1]s/runs; test -f %[1]s/fixed
  - id: after
    depends: work
    run: echo "after ${params.ITEM}" >> %[1]s/runs
`, test.PosixQuote(dir)))
	run.await(t, ir.NodePartiallySucceeded, "single")
	run.await(t, ir.NodeSucceeded, "report")
	middle, deep, optional := run.child(t, 0, "single"), run.child(t, 0, "single", "inner"), run.child(t, 0, "optional")
	noted := run.child(t, 0, "single", "notify")
	const used = `Later step "after_inner" already used this result. Retry with the downstream steps to run them again too.`
	_, steps := run.read(t, deep)
	require.Equal(t, used, *steps["work"].RetryRefusal)
	require.True(t, *steps["work"].RetryNeedsDownstream)
	_, steps = run.read(t, optional)
	require.Equal(t, `Later step "report" already used this result.`, *steps["work"].RetryRefusal)
	require.Nil(t, steps["work"].RetryNeedsDownstream)

	touch("fixed")
	retry := func(childRunID string, downstream bool, want int) string {
		step := "work"
		return server.Client().Post(run.url()+"/retry", api.RetryDAGRunJSONRequestBody{
			DagRunId: run.id, StepName: &step, SubDAGRunId: &childRunID, IncludeDownstream: &downstream,
		}).ExpectStatus(want).Send(t).Body
	}
	require.Contains(t, retry(deep, false, http.StatusConflict), "Retry with the downstream steps")
	require.Contains(t, retry(optional, true, http.StatusConflict), `Later step \"report\" already used this result."`)
	args := []string{"retry", "--run-id=" + run.id, "--sub-run-id=" + deep, "--step=work", run.name}
	require.EqualError(t, th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: args}), used)
	th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: append(args, "--downstream")})
	run.await(t, ir.NodeSucceeded, "single")
	touch("finish")
	run.awaitEnd(t, ir.PartiallySucceeded)
	runs, err := os.ReadFile(filepath.Join(dir, "runs"))
	require.NoError(t, err)
	require.ElementsMatch(t, []string{
		"work deep", "after_inner", "note", "aside", "work optional", "report",
		"work deep", "after deep", "after_inner", "note",
	}, strings.Split(strings.TrimSpace(string(runs)), "\n"))
	_, steps = run.read(t, middle)
	require.NotEqual(t, noted, (*steps["notify"].SubRuns)[0].DagRunId)
	require.Equal(t, noted, (*steps["notify"].SubRunsRepeated)[0].DagRunId)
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

// A step that its upstream keeps from starting calls no child, so a step retry
// leaves it none of the earlier ones.
func TestStepRetryDropsChildRunsOfBlockedStep(t *testing.T) {
	parallelUnlessWindows(t)

	th := test.Setup(t)
	closed := filepath.Join(t.TempDir(), "closed")
	dag := th.DAG(t, fmt.Sprintf(`shell: %s
type: graph
steps:
  - name: build
    run: exit 0
  - name: check
    depends: build
    preconditions:
      - %q
    run: exit 0
  - name: call
    depends: check
    action: dag.run
    with:
      dag: child
---
name: child
steps:
  - name: work
    run: exit 0
`, test.ForOS("sh", "powershell"), absent(closed)))
	first := dag.Agent()
	first.RunSuccess(t)
	status := first.Status(th.Context)
	require.Len(t, status.Nodes[2].SubRuns, 1)

	require.NoError(t, os.WriteFile(closed, nil, 0o600))
	retry := dag.Agent(test.WithAgentOptions(agent.Options{
		RetryTarget: &status, StepRetry: "build", IncludeDownstream: true,
	}))
	retry.RunSuccess(t)
	retried := retry.Status(th.Context)
	require.Equal(t, ir.NodeSkipped, retried.Nodes[2].Status)
	require.Empty(t, retried.Nodes[2].SubRuns)
}

// A step retry with the steps after it starts their child runs over, however they
// call a DAG, also in a second retry: every step of a child run runs again, and
// dag.enqueue queues a new run. The retried step goes on with its own child run,
// and no step of a replaced child run can be retried.
func TestStepRetryRestartsLaterChildRuns(t *testing.T) {
	parallelUnlessWindows(t)

	th := test.Setup(t)
	dir := t.TempDir()
	shell := test.ForOS("sh", "powershell")
	dag := th.DAG(t, fmt.Sprintf(`shell: %[1]s
type: graph
steps:
  - id: build
    action: dag.run
    with: {dag: child, params: ITEM=build}
  - id: single
    depends: build
    action: dag.run
    with: {dag: child, params: ITEM=single}
  - id: group
    depends: build
    action: dag.run
    with: {dag: child}
    parallel:
      items: [ITEM=a, ITEM=b]
  - id: each
    depends: build
    foreach:
      items: [each]
      steps:
        - id: call
          action: dag.run
          with: {dag: child, params: "ITEM=${foreach.item}"}
  - id: queued
    depends: build
    action: dag.enqueue
    with: {dag: child, params: ITEM=queued}
---
name: child
shell: %[1]s
working_dir: %[2]q
params:
  - ITEM: none
steps:
  - id: work
    run: %[3]s
`, shell, dir, test.ForOS("echo ran >> seen-${params.ITEM}.txt", "Add-Content -Path seen-${params.ITEM}.txt -Value ran")))
	first := dag.Agent()
	first.RunSuccess(t)
	status := first.Status(th.Context)
	step := func(name string) *ir.Node {
		node, err := status.NodeByName(name)
		require.NoError(t, err)
		return node
	}
	built := step("build").SubRuns
	calls := map[string]int{"single": 1, "group": 2, "queued": 1}
	earlier := make(map[string][]ir.SubDAGRun)
	for call, count := range calls {
		earlier[call] = step(call).SubRuns
		require.Len(t, earlier[call], count, call)
	}

	for retries := 1; retries <= 2; retries++ {
		retry := dag.Agent(test.WithAgentOptions(agent.Options{
			RetryTarget: &status, StepRetry: "build", IncludeDownstream: true,
		}))
		retry.RunSuccess(t)
		status = retry.Status(th.Context)

		ran := 1 + retries
		require.Equal(t, map[string]int{"build": 1, "single": ran, "a": ran, "b": ran, "each": ran},
			readStepExecutionCounts(t, dir, "build", "single", "a", "b", "each"))
		require.Equal(t, built, step("build").SubRuns)
		for call, count := range calls {
			node := step(call)
			require.Equal(t, earlier[call], node.EarlierSubRuns(), call)
			require.Len(t, node.SubRuns, count, call)
			for _, run := range node.SubRuns {
				require.False(t, slices.ContainsFunc(earlier[call], func(replaced ir.SubDAGRun) bool {
					return replaced.DAGRunID == run.DAGRunID
				}), call)
			}
			earlier[call] = slices.Concat(earlier[call], node.SubRuns)
		}
	}
	_, _, err := th.DAGRunRepository.ResolveRetryPath(th.Context, status.DAGRun(), earlier["single"][0].DAGRunID, "work")
	require.ErrorIs(t, err, dagrun.ErrReplacedRun)
}

// A retry of a call whose upstream failed blocks it, which leaves it without its
// child runs and its start time. A later retry with the steps after the upstream
// still starts the child run of the call over.
func TestStepRetryRestartsBlockedCall(t *testing.T) {
	parallelUnlessWindows(t)

	th := test.Setup(t)
	dir := t.TempDir()
	broken := filepath.Join(dir, "broken")
	shell := test.ForOS("sh", "powershell")
	dag := th.DAG(t, fmt.Sprintf(`shell: %[1]s
type: graph
steps:
  - id: a
    run: %[2]q
  - id: call
    depends: a
    action: dag.run
    with: {dag: child}
---
name: child
shell: %[1]s
working_dir: %[3]q
steps:
  - id: work
    run: %[4]s
`, shell, absent(broken), dir, test.ForOS("echo ran >> seen-child.txt", "Add-Content -Path seen-child.txt -Value ran")))
	first := dag.Agent()
	first.RunSuccess(t)
	status := first.Status(th.Context)
	retry := func(step string, downstream bool) *test.Agent {
		return dag.Agent(test.WithAgentOptions(agent.Options{RetryTarget: &status, StepRetry: step, IncludeDownstream: downstream}))
	}

	require.NoError(t, os.WriteFile(broken, nil, 0o600))
	for _, step := range []string{"a", "call"} {
		blocked := retry(step, false)
		blocked.RunError(t)
		status = blocked.Status(th.Context)
	}
	require.Equal(t, ir.NodeAborted, status.Nodes[1].Status)
	require.Empty(t, status.Nodes[1].SubRuns)

	require.NoError(t, os.Remove(broken))
	retry("a", true).RunSuccess(t)
	require.Equal(t, map[string]int{"child": 2}, readStepExecutionCounts(t, dir, "child"))
}

// A step retry that waits for a person resumes in another process, which reads
// the child runs from the store. A call that then calls no child lists none, so
// the diagnosis reports its own error and not that of an earlier child.
func TestResumedStepRetryDropsChildRuns(t *testing.T) {
	parallelUnlessWindows(t)

	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	th := test.Command{Helper: server.Helper}
	dir := t.TempDir()
	items, closed := filepath.Join(dir, "items"), filepath.Join(dir, "closed")
	require.NoError(t, os.WriteFile(items, []byte("one"), 0o600))
	dag := th.DAG(t, fmt.Sprintf(`shell: %s
type: graph
steps:
  - id: build
    run: %q
    output: ITEMS
  - id: gate
    depends: build
    action: human.task
    with:
      prompt: go
  - id: fanout
    depends: gate
    parallel: ${ITEMS}
    action: dag.run
    with:
      dag: child
      params: "ITEM=${ITEM}"
  - id: skipped
    depends: gate
    preconditions:
      - %q
    action: dag.run
    with:
      dag: child
---
name: child
params:
  - ITEM: none
steps:
  - id: work
    run: exit 1
`, test.ForOS("sh", "powershell"), test.ForOS(
		"cat "+test.PosixQuote(test.ShellPath(items)),
		"Get-Content "+test.PowerShellQuote(items),
	), absent(closed)))
	resume := func() {
		t.Helper()
		th.RunCommand(t, cmd.HumanTask(), test.CmdTest{Args: []string{"human-task", "complete", "--run-id=run-1", "--step=gate", dag.Name}})
		require.Error(t, th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id=run-1", dag.Location}}))
	}
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=run-1", dag.Location}})
	resume()

	require.NoError(t, os.WriteFile(items, nil, 0o600))
	require.NoError(t, os.WriteFile(closed, nil, 0o600))
	th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id=run-1", "--step=build", "--downstream", dag.Location}})
	resume()

	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, ir.NodeFailed, status.Nodes[2].Status)
	assert.Empty(t, status.Nodes[2].SubRuns)
	require.Equal(t, ir.NodeSkipped, status.Nodes[3].Status)
	assert.Empty(t, status.Nodes[3].SubRuns)

	client := mcp.NewClient(&mcp.Implementation{Name: "retry-test", Version: "1"}, nil)
	session, err := client.Connect(server.Context, &mcp.StreamableClientTransport{
		Endpoint:             fmt.Sprintf("http://127.0.0.1:%d/mcp", server.Config.Server.Port),
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	defer func() { _ = session.Close() }()
	res, err := session.CallTool(server.Context, &mcp.CallToolParams{Name: "dagu_read", Arguments: map[string]any{
		"target": "diagnose", "name": dag.Name, "dagRunId": "run-1",
	}})
	require.NoError(t, err)
	require.False(t, res.IsError, "%v", res.StructuredContent)
	failures := res.StructuredContent.(map[string]any)["data"].(map[string]any)["failures"].([]any)
	require.Len(t, failures, 1)
	require.Contains(t, failures[0].(map[string]any)["error"], "at least one item")
}

// absent returns a precondition command that is met while path does not exist.
func absent(path string) string {
	return test.ForOS(
		fmt.Sprintf("test ! -f %s", test.PosixQuote(test.ShellPath(path))),
		fmt.Sprintf("if (Test-Path %s) { exit 1 }", test.PowerShellQuote(path)),
	)
}

func TestMCPRetryWhileRunning(t *testing.T) {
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
	rootArgs := map[string]any{"action": "retry", "name": name, "dagRunId": id, "stepName": command["name"], "failureId": command["failureId"]}
	childArgs := maps.Clone(rootArgs)
	childArgs["stepName"], childArgs["failureId"] = "work", failureOf(target)
	childArgs["subDAGRunId"] = target
	childArgs["includeDownstream"] = true
	for _, args := range []map[string]any{rootArgs, childArgs} {
		stale := maps.Clone(args)
		stale["failureId"] = "stale"
		call("dagu_execute", stale, "conflict")
		call("dagu_execute", args, "")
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
