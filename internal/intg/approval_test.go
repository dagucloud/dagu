// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

func TestWaitStepApproval(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("WaitStepEntersWaitStatus", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: wait-step
    run: "true"
    approval:
      prompt: "Please approve"
  - name: after-wait
    depends: [wait-step]
    run: echo "approved"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 2)
		require.Equal(t, "wait-step", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[0].Status)
		require.Equal(t, "after-wait", dagRunStatus.Nodes[1].Step.Name)
		require.Equal(t, ir.NodeNotStarted, dagRunStatus.Nodes[1].Status)
	})

	t.Run("WaitStepBlocksDependentNodes", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: before-wait
    run: echo "before"
  - name: wait-step
    depends: [before-wait]
    run: "true"
    approval: {}
  - name: after-wait-1
    depends: [wait-step]
    run: echo "after1"
  - name: after-wait-2
    depends: [wait-step]
    run: echo "after2"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 4)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status, "before-wait should succeed")
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[1].Status, "wait-step should be waiting")
		require.Equal(t, ir.NodeNotStarted, dagRunStatus.Nodes[2].Status, "after-wait-1 should not start")
		require.Equal(t, ir.NodeNotStarted, dagRunStatus.Nodes[3].Status, "after-wait-2 should not start")
	})

	t.Run("ParallelBranchWithWaitStep", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: branch-a-1
    run: echo "a1"
  - name: branch-a-2
    depends: [branch-a-1]
    run: echo "a2"
  - name: wait-branch
    run: "true"
    approval: {}
  - name: after-wait
    depends: [wait-branch]
    run: echo "after wait"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 4)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status, "branch-a-1 should succeed")
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[1].Status, "branch-a-2 should succeed")
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[2].Status, "wait-branch should be waiting")
		require.Equal(t, ir.NodeNotStarted, dagRunStatus.Nodes[3].Status, "after-wait should not start")
	})
}

func TestApprovalField(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("ApprovalFieldOnCommandStep", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: review-step
    run: echo "ready for review"
    approval:
      prompt: "Please review the output"
  - name: after-review
    depends: [review-step]
    run: echo "approved"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 2)
		// The command step should have executed (produced stdout) then entered waiting
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[0].Status, "review-step should be waiting")
		require.NotEmpty(t, dagRunStatus.Nodes[0].Stdout, "review-step should have stdout from command execution")
		require.Equal(t, ir.NodeNotStarted, dagRunStatus.Nodes[1].Status, "after-review should not start")
	})

	t.Run("ApprovalFieldOnScriptStep", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: script-step
    run: |
      echo "script output line 1"
      echo "script output line 2"
    approval:
      prompt: "Review the script output"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 1)
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[0].Status, "script-step should be waiting")
		require.NotEmpty(t, dagRunStatus.Nodes[0].Stdout, "script-step should have stdout")
	})

	t.Run("ApprovalFieldWithInputConfig", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: review-step
    run: echo "needs feedback"
    approval:
      prompt: "Please provide feedback"
      input: [FEEDBACK, NOTES]
      required: [FEEDBACK]
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 1)
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[0].Status)
		require.NotNil(t, dagRunStatus.Nodes[0].Step.Approval)
		require.Equal(t, "Please provide feedback", dagRunStatus.Nodes[0].Step.Approval.Prompt)
		require.Equal(t, []string{"FEEDBACK", "NOTES"}, dagRunStatus.Nodes[0].Step.Approval.Input)
		require.Equal(t, []string{"FEEDBACK"}, dagRunStatus.Nodes[0].Step.Approval.Required)
	})

	t.Run("MultipleApprovalSteps", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: step-a
    run: echo "step a output"
    approval:
      prompt: "Approve step A"
  - name: step-b
    run: echo "step b output"
    approval:
      prompt: "Approve step B"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 2)
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[0].Status, "step-a should be waiting")
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[1].Status, "step-b should be waiting")
	})

	t.Run("ApprovalStepWithDependency", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: step-a
    run: echo "upstream"
  - name: step-b
    depends: [step-a]
    run: echo "needs approval"
    approval:
      prompt: "Review step-b"
  - name: step-c
    depends: [step-b]
    run: echo "downstream"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 3)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status, "step-a should succeed")
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[1].Status, "step-b should be waiting")
		require.Equal(t, ir.NodeNotStarted, dagRunStatus.Nodes[2].Status, "step-c should not start")
	})

	t.Run("ApprovalFieldOnCallStep", func(t *testing.T) {
		t.Parallel()

		th := test.Setup(t)

		// Create the sub-DAG first
		subDAG := th.DAG(t, `
type: graph
steps:
  - name: sub-step
    run: echo "sub-dag output"
`)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: call-step
    action: dag.run
    with:
      dag: "`+subDAG.Name+`"
    approval:
      prompt: "Review sub-DAG results"
  - name: after-call
    depends: [call-step]
    run: echo "after call"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.NoError(t, err)

		testDAG.AssertLatestStatus(t, ir.Waiting)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 2)
		require.Equal(t, ir.NodeWaiting, dagRunStatus.Nodes[0].Status, "call-step should be waiting after sub-DAG completes")
		require.Equal(t, ir.NodeNotStarted, dagRunStatus.Nodes[1].Status, "after-call should not start")
	})
}

func TestApprovalPushBackExposesHistoricalFeedbackEnvAcrossRewoundScope(t *testing.T) {
	parallelUnlessWindows(t)

	const username = "reviewer"
	const password = "secretpass123"

	server := test.SetupServer(t, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Server.Auth.Mode = config.AuthModeBasic
		cfg.Server.Auth.Basic.Username = username
		cfg.Server.Auth.Basic.Password = password
	}))

	dagName := "intg_pushback_scope_env"
	snippet := indentTestScript(pushBackSnapshotScript(), 6)
	spec := fmt.Sprintf(`name: %s
type: graph
steps:
  - name: prepare
    run: |
%s
  - name: draft
    depends: [prepare]
    run: |
%s
  - name: review
    depends: [draft]
    run: |
%s
    approval:
      prompt: "Review and revise"
      input: [FEEDBACK]
      rewind_to: prepare
  - name: publish
    depends: [review]
    run: |
%s
`, dagName,
		snippet,
		snippet,
		snippet,
		snippet)

	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{
		Name: dagName,
		Spec: &spec,
	}).WithBasicAuth(username, password).ExpectStatus(http.StatusCreated).Send(t)

	runID := "pushback-history-env"
	startResp := server.Client().Post(
		fmt.Sprintf("/api/v1/dags/%s/start", dagName),
		api.ExecuteDAGJSONRequestBody{DagRunId: &runID},
	).WithBasicAuth(username, password).ExpectStatus(http.StatusOK).Send(t)

	var startBody api.ExecuteDAG200JSONResponse
	startResp.Unmarshal(t, &startBody)
	require.Equal(t, api.DAGRunId(runID), startBody.DagRunId)

	waitForApprovalStepWaitingStatus(t, server, dagName, runID, "review", 0)

	firstInputs := map[string]string{"FEEDBACK": "first pass"}
	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/review/push-back", dagName, runID),
		api.PushBackStepRequest{Inputs: &firstInputs},
	).WithBasicAuth(username, password).ExpectStatus(http.StatusOK).Send(t)

	waitForApprovalStepWaitingStatus(t, server, dagName, runID, "review", 1)

	secondInputs := map[string]string{"FEEDBACK": "second pass"}
	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/review/push-back", dagName, runID),
		api.PushBackStepRequest{Inputs: &secondInputs},
	).WithBasicAuth(username, password).ExpectStatus(http.StatusOK).Send(t)

	status := waitForApprovalStepWaitingStatus(t, server, dagName, runID, "review", 2)
	reviewNode := nodeByName(t, status, "review")
	require.Equal(t, ir.NodeWaiting, reviewNode.Status)
	require.Equal(t, 2, reviewNode.ApprovalIteration)
	require.Equal(t, "second pass", reviewNode.PushBackInputs["FEEDBACK"])

	server.Client().Post(
		fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/review/approve", dagName, runID),
		api.ApproveStepRequest{},
	).WithBasicAuth(username, password).ExpectStatus(http.StatusOK).Send(t)

	status = waitForDAGRunStatus(t, server, dagName, runID, ir.Succeeded)

	for _, stepName := range []string{"prepare", "draft", "review", "publish"} {
		node := nodeByName(t, status, stepName)
		stdoutContent, err := os.ReadFile(node.Stdout)
		require.NoError(t, err)
		require.Equal(t, "second pass", lastLabeledOutputValue(string(stdoutContent), "FEEDBACK="), "%s did not receive latest feedback", stepName)
		requirePushBackPayload(t, stepName, lastLabeledOutputValue(string(stdoutContent), "DAG_PUSHBACK="), username)
	}
}

// A run that waits for an approval goes on with the files that it waited with,
// after a push-back and after the approval: the declared ones that a person
// reviewed, and those that its steps wrote. An inline child DAG that starts
// after the approval gets them too.
func TestApprovalKeepsFileDependencies(t *testing.T) {
	parallelUnlessWindows(t)

	const dagName, runID = "intg_approval_files", "approval-files"
	server := test.SetupServer(t)
	dir := server.Config.Paths.DAGsDir
	deploy := filepath.Join(dir, "deploy.txt")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "data"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "data", "seed.txt"), nil, 0o600))
	require.NoError(t, os.WriteFile(deploy, []byte("reviewed"), 0o600))
	fromChild := filepath.Join(t.TempDir(), "child.txt")
	spec := fmt.Sprintf(`type: chain
steps:
  - id: beside
    action: file.write
    with: {path: data/report.txt, content: report}
    dependencies: [data, deploy.txt]
  - id: elsewhere
    action: file.write
    with: {path: note.txt, content: note}
  - id: review
    action: file.read
    with: {path: deploy.txt}
    output: REVIEWED
    approval: {}
  - id: deploy
    action: file.read
    with: {path: deploy.txt}
    output: DEPLOYED
  - id: read_beside
    action: file.read
    with: {path: data/report.txt}
    output: REPORT
  - id: read_elsewhere
    action: file.read
    with: {path: note.txt}
    output: NOTE
  - id: call
    action: dag.run
    with: {dag: child}
---
name: child
steps:
  - id: copy
    action: file.copy
    with: {source: deploy.txt, destination: '%s'}
    dependencies: deploy.txt
`, filepath.ToSlash(fromChild))
	server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: dagName, Spec: &spec}).
		ExpectStatus(http.StatusCreated).Send(t)
	start := runID
	server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &start}).
		ExpectStatus(http.StatusOK).Send(t)
	waitForApprovalStepWaitingStatus(t, server, dagName, runID, "review", 0)
	require.NoError(t, os.WriteFile(deploy, []byte("edited"), 0o600))

	step := fmt.Sprintf("/api/v1/dag-runs/%s/%s/steps/review/", dagName, runID)
	server.Client().Post(step+"push-back", api.PushBackStepRequest{}).ExpectStatus(http.StatusOK).Send(t)
	status := waitForApprovalStepWaitingStatus(t, server, dagName, runID, "review", 1)
	require.Equal(t, "reviewed", test.StatusOutputValue(t, status, "REVIEWED"))

	server.Client().Post(step+"approve", api.ApproveStepRequest{}).ExpectStatus(http.StatusOK).Send(t)
	status = waitForDAGRunStatus(t, server, dagName, runID, ir.Succeeded)
	for output, want := range map[string]string{"DEPLOYED": "reviewed", "REPORT": "report", "NOTE": "note"} {
		require.Equal(t, want, test.StatusOutputValue(t, status, output))
	}
	got, err := os.ReadFile(fromChild)
	require.NoError(t, err)
	require.Equal(t, "reviewed", string(got))
}

// An inline child waits with the files in its directory too: one that its step
// wrote, and a declared one that its step changed. Only the parent declares
// that file. When the directory is gone, the child gets the declared file as
// its parent waited with it.
func TestApprovalKeepsFilesOfInlineChild(t *testing.T) {
	parallelUnlessWindows(t)

	for _, tc := range []struct {
		name     string
		deleted  bool
		status   ir.Status
		deployed string
	}{
		{name: "Kept", status: ir.Succeeded, deployed: "changed"},
		// The last step reads the file that is not declared.
		{name: "Deleted", deleted: true, status: ir.Failed, deployed: "declared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parallelUnlessWindows(t)

			const dagName, runID = "intg_approval_child_files", "approval-child-files"
			server := test.SetupServer(t)
			deploy := filepath.Join(server.Config.Paths.DAGsDir, "deploy.txt")
			require.NoError(t, os.WriteFile(deploy, []byte("declared"), 0o600))
			spec := `type: chain
steps:
  - id: declare
    action: file.read
    with: {path: deploy.txt}
    dependencies: deploy.txt
  - id: call
    action: dag.run
    with: {dag: child}
---
name: child
type: chain
steps:
  - id: write
    action: file.write
    with: {path: report.txt, content: report}
  - id: change
    action: file.write
    with: {path: deploy.txt, content: changed, overwrite: true}
  - id: review
    action: file.read
    with: {path: deploy.txt}
    approval: {}
  - id: deploy
    action: file.read
    with: {path: deploy.txt}
    output: DEPLOYED
  - id: read
    action: file.read
    with: {path: report.txt}
`
			server.Client().Post("/api/v1/dags", api.CreateNewDAGJSONRequestBody{Name: dagName, Spec: &spec}).
				ExpectStatus(http.StatusCreated).Send(t)
			start := runID
			server.Client().Post("/api/v1/dags/"+dagName+"/start", api.ExecuteDAGJSONRequestBody{DagRunId: &start}).
				ExpectStatus(http.StatusOK).Send(t)
			status := waitForDAGRunStatus(t, server, dagName, runID, ir.Waiting)
			require.Len(t, status.Nodes[1].SubRuns, 1)
			childID := status.Nodes[1].SubRuns[0].DAGRunID
			child := func() *ir.DAGRunStatus {
				attempt, err := server.DAGRunRepository.FindSubAttempt(server.Context, ir.NewDAGRunRef(dagName, runID), childID)
				require.NoError(t, err)
				status, err := attempt.ReadStatus(server.Context)
				require.NoError(t, err)
				return status
			}
			require.NoError(t, os.WriteFile(deploy, []byte("edited"), 0o600))
			if tc.deleted {
				require.NoError(t, os.RemoveAll(child().WorkingDir))
			}

			server.Client().Post(
				fmt.Sprintf("/api/v1/dag-runs/%s/%s/sub-dag-runs/%s/steps/review/approve", dagName, runID, childID),
				api.ApproveStepRequest{},
			).ExpectStatus(http.StatusOK).Send(t)
			waitForDAGRunStatus(t, server, dagName, runID, tc.status)
			require.Equal(t, tc.deployed, test.StatusOutputValue(t, child(), "DEPLOYED"))
		})
	}
}

func pushBackSnapshotScript() string {
	return test.ForOS(
		"printf 'FEEDBACK=%s\\n' \"${FEEDBACK:-}\"\nprintf 'DAG_PUSHBACK=%s\\n' \"${DAG_PUSHBACK:-}\"\nprintf '%s\\n' ready",
		"Write-Output ('FEEDBACK=' + [string]$env:FEEDBACK)\nWrite-Output ('DAG_PUSHBACK=' + [string]$env:DAG_PUSHBACK)\nWrite-Output 'ready'",
	)
}

func waitForApprovalStepWaitingStatus(
	t *testing.T,
	server test.Server,
	dagName, dagRunID, stepName string,
	iteration int,
) *ir.DAGRunStatus {
	t.Helper()

	return waitForRunProgress(t, server, ir.NewDAGRunRef(dagName, dagRunID), "approval step should reach waiting status", func(status *ir.DAGRunStatus) bool {
		if status.Status != ir.Waiting {
			return false
		}
		for _, node := range status.Nodes {
			if node.Step.Name != stepName {
				continue
			}
			return node.Status == ir.NodeWaiting && node.ApprovalIteration == iteration
		}

		return false
	})
}

func waitForDAGRunStatus(
	t *testing.T,
	server test.Server,
	dagName, dagRunID string,
	expected ir.Status,
) *ir.DAGRunStatus {
	t.Helper()

	return waitForRunProgress(t, server, ir.NewDAGRunRef(dagName, dagRunID), "run should reach status "+expected.String(), func(status *ir.DAGRunStatus) bool {
		return status.Status == expected
	})
}

// waitForRunProgress waits until match accepts the saved status of the run.
// A start, push-back, or approval answers before the run's process has
// started, which on a loaded Windows runner can take most of a wait budget,
// so the budget counts from the run's last change rather than from the
// call: the wait fails once the run stops changing.
func waitForRunProgress(t *testing.T, server test.Server, ref ir.DAGRunRef, label string, match func(*ir.DAGRunStatus) bool) *ir.DAGRunStatus {
	t.Helper()

	budget := intgTestTimeout(15 * time.Second)
	deadline := time.Now().Add(budget)
	last := "no saved status"
	for {
		if status, ok := savedRunStatus(server, ref); ok {
			if match(status) {
				return status
			}
			if progress := runProgress(status); progress != last {
				last, deadline = progress, time.Now().Add(budget)
			}
		}
		if time.Now().After(deadline) {
			require.FailNowf(t, label, "the run did not change for %s; last seen: %s", budget, last)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// savedRunStatus reads the run's saved status as it is, without the repair
// of a stale running status that the run manager's read makes.
func savedRunStatus(server test.Server, ref ir.DAGRunRef) (*ir.DAGRunStatus, bool) {
	attempt, err := server.DAGRunRepository.FindAttempt(server.Context, ref)
	if err != nil {
		return nil, false
	}
	status, err := attempt.ReadStatus(server.Context)
	return status, err == nil
}

// runProgress describes how far the run has got: its status and the status
// and approval iteration of each step.
func runProgress(status *ir.DAGRunStatus) string {
	parts := []string{status.Status.String()}
	for _, node := range status.Nodes {
		parts = append(parts, fmt.Sprintf("%s=%s#%d", node.Step.Name, node.Status, node.ApprovalIteration))
	}
	return strings.Join(parts, " ")
}

func nodeByName(t *testing.T, status *ir.DAGRunStatus, stepName string) *ir.Node {
	t.Helper()

	for _, node := range status.Nodes {
		if node.Step.Name == stepName {
			return node
		}
	}

	require.FailNowf(t, "node not found", "step %s not found in DAG run status", stepName)
	return nil
}

func requirePushBackPayload(t *testing.T, stepName, raw, expectedUser string) {
	t.Helper()

	require.NotEmptyf(t, raw, "%s stdout did not contain DAG_PUSHBACK output", stepName)

	var payload struct {
		Iteration int               `json:"iteration"`
		By        string            `json:"by"`
		At        string            `json:"at"`
		Inputs    map[string]string `json:"inputs"`
		History   []struct {
			Iteration int               `json:"iteration"`
			By        string            `json:"by"`
			At        string            `json:"at"`
			Inputs    map[string]string `json:"inputs"`
		} `json:"history"`
	}
	require.NoError(t, json.Unmarshal([]byte(raw), &payload))
	require.Equalf(t, 2, payload.Iteration, "%s saw unexpected push-back iteration", stepName)
	require.Equalf(t, expectedUser, payload.By, "%s saw unexpected latest push-back actor", stepName)
	require.NotEmptyf(t, payload.At, "%s saw empty latest push-back timestamp", stepName)
	_, err := time.Parse(time.RFC3339, payload.At)
	require.NoErrorf(t, err, "%s saw invalid latest push-back timestamp", stepName)
	require.Equalf(t, "second pass", payload.Inputs["FEEDBACK"], "%s saw unexpected latest feedback", stepName)
	require.Lenf(t, payload.History, 2, "%s saw unexpected push-back history length", stepName)
	require.Equalf(t, 1, payload.History[0].Iteration, "%s saw unexpected first push-back iteration", stepName)
	require.Equalf(t, expectedUser, payload.History[0].By, "%s saw unexpected first push-back actor", stepName)
	require.NotEmptyf(t, payload.History[0].At, "%s saw empty first push-back timestamp", stepName)
	_, err = time.Parse(time.RFC3339, payload.History[0].At)
	require.NoErrorf(t, err, "%s saw invalid first push-back timestamp", stepName)
	require.Equalf(t, "first pass", payload.History[0].Inputs["FEEDBACK"], "%s saw unexpected first push-back feedback", stepName)
	require.Equalf(t, 2, payload.History[1].Iteration, "%s saw unexpected second push-back iteration", stepName)
	require.Equalf(t, expectedUser, payload.History[1].By, "%s saw unexpected second push-back actor", stepName)
	require.NotEmptyf(t, payload.History[1].At, "%s saw empty second push-back timestamp", stepName)
	_, err = time.Parse(time.RFC3339, payload.History[1].At)
	require.NoErrorf(t, err, "%s saw invalid second push-back timestamp", stepName)
	require.Equalf(t, payload.At, payload.History[1].At, "%s saw mismatched latest push-back timestamp", stepName)
	require.Equalf(t, "second pass", payload.History[1].Inputs["FEEDBACK"], "%s saw unexpected second push-back feedback", stepName)
}

func lastLabeledOutputValue(output, prefix string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	for _, raw := range slices.Backward(lines) {
		line := strings.TrimSpace(raw)
		if after, ok := strings.CutPrefix(line, prefix); ok {
			return after
		}
	}
	return ""
}
