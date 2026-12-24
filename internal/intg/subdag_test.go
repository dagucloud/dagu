// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/profile"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/dagucloud/dagu/v2/internal/test/intgharness"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func retryOutputStepScript(counterFile string) string {
	if runtime.GOOS == "windows" {
		return strings.TrimPrefix(fmt.Sprintf(`
$counterFile = %s
if (-not (Test-Path $counterFile)) {
  Set-Content -Path $counterFile -Value "1" -NoNewline
  Write-Output "output_attempt_1"
  exit 1
}

$count = (Get-Content -Raw -Path $counterFile).Trim()
if ($count -eq "1") {
  Set-Content -Path $counterFile -Value "2" -NoNewline
  Write-Output "output_attempt_2_success"
  exit 0
}
`, test.PowerShellQuote(counterFile)), "\n")
	}

	counterFile = test.ShellPath(counterFile)
	return strings.TrimPrefix(fmt.Sprintf(`
COUNTER_FILE=%s
if [ ! -f "$COUNTER_FILE" ]; then
  printf '%%s' "1" > "$COUNTER_FILE"
  echo "output_attempt_1"
  exit 1
fi

COUNT=$(cat "$COUNTER_FILE")
if [ "$COUNT" -eq "1" ]; then
  printf '%%s' "2" > "$COUNTER_FILE"
  echo "output_attempt_2_success"
  exit 0
fi
`, test.PosixQuote(counterFile)), "\n")
}

func indentCommandBlock(command string, spaces int) string {
	lines := strings.Split(strings.TrimRight(command, "\n"), "\n")
	prefix := strings.Repeat(" ", spaces)
	return prefix + strings.Join(lines, "\n"+prefix)
}

// envReportScript returns a portable command that prints labelled env values,
// one per line, preserving empty values.
func envReportScript(names ...string) string {
	if runtime.GOOS == "windows" {
		lines := make([]string, 0, len(names))
		for _, name := range names {
			lines = append(lines, fmt.Sprintf(`Write-Output "%s=$($env:%s)"`, name, name))
		}
		return strings.Join(lines, "\n")
	}
	format := make([]string, 0, len(names))
	args := make([]string, 0, len(names))
	for _, name := range names {
		format = append(format, name+"=%s")
		args = append(args, fmt.Sprintf(`"${%s:-}"`, name))
	}
	return fmt.Sprintf("printf '%s\\n' %s", strings.Join(format, "\\n"), strings.Join(args, " "))
}

func TestInlineSubDAG(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("FailedChildPublishesNoInternalState", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
steps:
  - name: run-local-child
    action: dag.run
    with:
      dag: failing-child

---

name: failing-child
steps:
  - name: check
    run: exit 1
`)

		agent := testDAG.Agent()
		require.Error(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.Failed)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)
		require.Len(t, dagRunStatus.Nodes, 1)

		result, err := os.ReadFile(dagRunStatus.Nodes[0].Stdout)
		require.NoError(t, err)
		require.Contains(t, string(result), "failing-child")
		require.NotContains(t, string(result), "CONTINUE_ON")
	})

	t.Run("SimpleExecution", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
steps:
  - name: run-local-child
    action: dag.run
    with:
      dag: local-child
      params: "NAME=World"
    output: SUB_RESULT

  - run: echo "Child said ${SUB_RESULT.outputs.GREETING}"
    depends: run-local-child

---

name: local-child
params:
  - NAME
steps:
  - run: echo "Hello, ${NAME}!"
    output: GREETING

  - run: echo "Greeting was ${GREETING}"
    depends: cmd_1
`)

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.Succeeded)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 2)
		require.Equal(t, "run-local-child", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status)

		logContent, err := os.ReadFile(dagRunStatus.Nodes[1].Stdout)
		require.NoError(t, err)
		require.Contains(t, string(logContent), "Child said Hello, World!")
	})

	t.Run("ThreeLevelNestingWithOutputPassing", func(t *testing.T) {
		parallelUnlessWindows(t)
		if runtime.GOOS == "windows" && raceEnabled() {
			t.Skip("Skipping nested inline subdag output passing on Windows race runs")
		}

		// middle-dag calls leaf-dag with parameter passing
		th := test.Setup(t)

		testDAG := th.DAG(t, `
steps:
  - name: run-middle-dag
    action: dag.run
    with:
      dag: middle-dag
      params: "ROOT_PARAM=FromRoot"

---

name: middle-dag
params:
  - ROOT_PARAM
steps:
  - run: echo "Received ${ROOT_PARAM}"
    output: MIDDLE_OUTPUT

  - name: run-leaf-dag
    action: dag.run
    with:
      dag: leaf-dag
      params: "MIDDLE_PARAM=${MIDDLE_OUTPUT} LEAF_PARAM=FromMiddle"

---

name: leaf-dag
params:
  - MIDDLE_PARAM
  - LEAF_PARAM
steps:
  - run: |
      echo "Middle: ${MIDDLE_PARAM}, Leaf: ${LEAF_PARAM}"
`)

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.Succeeded)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 1)
		require.Equal(t, "run-middle-dag", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status)
		require.Len(t, dagRunStatus.Nodes[0].SubRuns, 1, "middle-dag should have one sub-run")
	})

	t.Run("ParallelExecution", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, fmt.Sprintf(`
steps:
  - name: parallel-tasks
    action: dag.run
    with:
      dag: worker-dag
    parallel:
      items:
        - TASK_ID=1 TASK_NAME=alpha
        - TASK_ID=2 TASK_NAME=beta
        - TASK_ID=3 TASK_NAME=gamma
      max_concurrent: 2

---

name: worker-dag
params:
  - TASK_ID
  - TASK_NAME
steps:
  - name: report-task
    run: |
%s
    output: TASK_RESULT
`, indentCommandBlock(intgharness.PortableCommands().EnvOutputWithSeparator(": ", "TASK_ID", "TASK_NAME"), 6)))

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.Succeeded)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 1)
		require.Equal(t, "parallel-tasks", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status)
		require.Len(t, dagRunStatus.Nodes[0].SubRuns, 3)
	})

	t.Run("ConditionalExecution", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
env:
  - ENVIRONMENT: production
steps:
  - name: check-env
    run: echo "${ENVIRONMENT}"
    output: ENV_TYPE

  - name: run-prod-dag
    action: dag.run
    with:
      dag: production-dag
    depends: check-env
    preconditions:
      - condition: "${ENV_TYPE}"
        expected: "production"

  - name: run-dev-dag
    action: dag.run
    with:
      dag: development-dag
    depends: check-env
    preconditions:
      - condition: "${ENV_TYPE}"
        expected: "development"

---

name: production-dag
steps:
  - run: echo "Deploying to production"
  - run: echo "Verifying production deployment"
    depends: cmd_1

---

name: development-dag
steps:
  - run: echo "Building for development"
  - run: echo "Running development tests"
    depends: cmd_1
`)

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.Succeeded)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 3)
		require.Equal(t, "check-env", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status)
		require.Equal(t, "run-prod-dag", dagRunStatus.Nodes[1].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[1].Status)
		require.Equal(t, "run-dev-dag", dagRunStatus.Nodes[2].Step.Name)
		require.Equal(t, ir.NodeSkipped, dagRunStatus.Nodes[2].Status)
	})

	t.Run("OutputPassingBetweenDAGs", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
steps:
  - name: generate-data
    action: dag.run
    with:
      dag: generator-dag
    output: GEN_OUTPUT

  - name: process-data
    action: dag.run
    with:
      dag: processor-dag
      params: "INPUT_DATA=${GEN_OUTPUT.outputs.DATA}"
    depends: generate-data

---

name: generator-dag
steps:
  - run: echo "test-value-42"
    output: DATA

---

name: processor-dag
params:
  - INPUT_DATA
steps:
  - run: echo "Processing ${INPUT_DATA}"
    output: RESULT

  - run: |
      echo "Validated: ${RESULT}"
    depends: cmd_1
`)

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.Succeeded)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 2)
		require.Equal(t, "generate-data", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status)
		require.Equal(t, "process-data", dagRunStatus.Nodes[1].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[1].Status)
	})

	t.Run("NonExistentReference", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
steps:
  - name: run-missing-dag
    action: dag.run
    with:
      dag: non-existent-dag

---

name: some-other-dag
steps:
  - run: echo "test"
`)

		agent := testDAG.Agent()
		err := agent.Run(agent.Context)
		require.Error(t, err)
		require.Contains(t, err.Error(), "non-existent-dag")

		testDAG.AssertLatestStatus(t, ir.Failed)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 1)
		require.Equal(t, "run-missing-dag", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeFailed, dagRunStatus.Nodes[0].Status)
	})

	t.Run("ComplexDependencies", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
type: graph
steps:
  - name: setup
    run: echo "Setting up"
    output: SETUP_STATUS

  - name: task1
    action: dag.run
    with:
      dag: task-dag
      params: "TASK_NAME=Task1 SETUP=${SETUP_STATUS}"
    output: TASK1_RESULT
    depends: [setup]

  - name: task2
    action: dag.run
    with:
      dag: task-dag
      params: "TASK_NAME=Task2 SETUP=${SETUP_STATUS}"
    output: TASK2_RESULT
    depends: [setup]

  - name: combine
    run: |
      echo "Combining ${TASK1_RESULT.outputs.RESULT} and ${TASK2_RESULT.outputs.RESULT}"
    depends:
      - task1
      - task2

---

name: task-dag
params:
  - TASK_NAME
  - SETUP
steps:
  - run: echo "${TASK_NAME} processing with ${SETUP}"
    output: RESULT
`)

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.Succeeded)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, testDAG.DAG)
		require.NoError(t, err)

		require.Len(t, dagRunStatus.Nodes, 4)
		require.Equal(t, "setup", dagRunStatus.Nodes[0].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[0].Status)
		require.Equal(t, "task1", dagRunStatus.Nodes[1].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[1].Status)
		require.Equal(t, "task2", dagRunStatus.Nodes[2].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[2].Status)
		require.Equal(t, "combine", dagRunStatus.Nodes[3].Step.Name)
		require.Equal(t, ir.NodeSucceeded, dagRunStatus.Nodes[3].Status)

		logContent, err := os.ReadFile(dagRunStatus.Nodes[3].Stdout)
		require.NoError(t, err)
		require.Contains(t, string(logContent), "Combining")
		require.Contains(t, string(logContent), "Task1 processing with Setting up")
		require.Contains(t, string(logContent), "Task2 processing with Setting up")
	})

	t.Run("PartialSuccessParallel", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
steps:
  - name: parallel-tasks
    action: dag.run
    with:
      dag: worker-dag
    parallel:
      items:
        - TASK_ID=1 TASK_NAME=alpha
---

name: worker-dag
params:
  - TASK_ID
  - TASK_NAME
steps:
  - run: exit 1
    continue_on:
      failure: true

  - run: exit 0
`)

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.PartiallySucceeded)
	})

	t.Run("PartialSuccessSubDAG", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.Setup(t)

		testDAG := th.DAG(t, `
steps:
  - name: parallel-tasks
    action: dag.run
    with:
      dag: worker-dag
---

name: worker-dag
params:
  - TASK_ID
  - TASK_NAME
steps:
  - run: exit 1
    continue_on:
      failure: true

  - run: exit 0
`)

		agent := testDAG.Agent()
		require.NoError(t, agent.Run(agent.Context))

		testDAG.AssertLatestStatus(t, ir.PartiallySucceeded)
	})
}

func TestExternalSubDAG(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("BasicOutputCapture", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		th.CreateDAGFile(t, "parent_basic.yaml", `
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_basic
    output: SUB_OUTPUT
`)

		th.CreateDAGFile(t, "sub_basic.yaml", `
steps:
  - name: basic_step
    run: echo "hello_from_sub"
    output: STEP_OUTPUT
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		args := []string{"start", "--run-id", dagRunID, "parent_basic"}
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{"DAG run finished"},
		})

		ctx := context.Background()
		ref := ir.NewDAGRunRef("parent_basic", dagRunID)
		parentAttempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)

		parentStatus, err := parentAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), parentStatus.Status.String())

		subNode := parentStatus.Nodes[0]
		require.Equal(t, ir.NodeSucceeded.String(), subNode.Status.String())

		subAttempt, err := th.DAGRunRepository.FindSubAttempt(ctx, ref, subNode.SubRuns[0].DAGRunID)
		require.NoError(t, err)

		subStatus, err := subAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), subStatus.Status.String())

		basicStep := subStatus.Nodes[0]
		require.Equal(t, ir.NodeSucceeded.String(), basicStep.Status.String())

		require.NotNil(t, basicStep.OutputVariables, "OutputVariables should not be nil")
		variables := basicStep.OutputVariables.Variables()
		require.Contains(t, variables, "STEP_OUTPUT")
		require.Contains(t, variables["STEP_OUTPUT"], "hello_from_sub")
	})

	t.Run("RetrySubDAGRun", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		th.CreateDAGFile(t, "parent.yaml", `
steps:
  - name: parent
    action: dag.run
    with:
      dag: sub_1
      params: "PARAM=FOO"
`)

		th.CreateDAGFile(t, "sub_1.yaml", `
params: "PARAM=BAR"
steps:
  - name: sub_2
    action: dag.run
    with:
      dag: sub_2
      params: "PARAM=$PARAM"
`)

		th.CreateDAGFile(t, "sub_2.yaml", `
params: "PARAM=BAZ"
steps:
  - name: sub_2
    run: echo "Hello, $PARAM"
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		args := []string{"start", "--run-id", dagRunID, "parent"}
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{"DAG run finished"},
		})

		// Update the sub_2 status to "failed" to simulate a retry
		ctx := context.Background()
		ref := ir.NewDAGRunRef("parent", dagRunID)
		parentAttempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)

		updateStatus := func(rec dagrun.Attempt, dagRunStatus *ir.DAGRunStatus) {
			err = rec.Open(ctx)
			require.NoError(t, err)
			err = rec.Write(ctx, *dagRunStatus)
			require.NoError(t, err)
			err = rec.Close(ctx)
			require.NoError(t, err)
		}

		// Find and update sub_1 node status
		parentStatus, err := parentAttempt.ReadStatus(ctx)
		require.NoError(t, err)

		sub1Node := parentStatus.Nodes[0]
		sub1Node.Status = ir.NodeFailed
		updateStatus(parentAttempt, parentStatus)

		// Find and update sub_1 dag-run status
		sub1Attempt, err := th.DAGRunRepository.FindSubAttempt(ctx, ref, sub1Node.SubRuns[0].DAGRunID)
		require.NoError(t, err)

		sub1Status, err := sub1Attempt.ReadStatus(ctx)
		require.NoError(t, err)

		// Find and update sub_2 node status
		sub2Node := sub1Status.Nodes[0]
		sub2Node.Status = ir.NodeFailed
		updateStatus(sub1Attempt, sub1Status)

		// Find and update sub_2 dag-run status
		sub2Attempt, err := th.DAGRunRepository.FindSubAttempt(ctx, ref, sub2Node.SubRuns[0].DAGRunID)
		require.NoError(t, err)

		sub2Status, err := sub2Attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), sub2Status.Status.String())

		// Update the step in sub_2 to "failed"
		sub2Status.Nodes[0].Status = ir.NodeFailed
		updateStatus(sub2Attempt, sub2Status)

		// Verify sub_2 is now "failed"
		sub2Status, err = sub2Attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeFailed.String(), sub2Status.Nodes[0].Status.String())

		// Retry the DAG
		args = []string{"retry", "--run-id", dagRunID, "parent"}
		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{"DAG run finished"},
		})

		// Check if the sub_2 status is now "success"
		sub2Attempt, err = th.DAGRunRepository.FindSubAttempt(ctx, ref, sub2Node.SubRuns[0].DAGRunID)
		require.NoError(t, err)
		sub2Status, err = sub2Attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), sub2Status.Nodes[0].Status.String())
		require.Equal(t, "parent", sub2Status.Root.Name)
		require.Equal(t, dagRunID, sub2Status.Root.ID)
	})

	t.Run("ParentRetryDoesNotRerunSucceededSubDAGSteps", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		runDir := t.TempDir()
		successCounter := filepath.Join(runDir, "already-succeeded-count")
		failOnceMarker := filepath.Join(runDir, "fail-once-marker")

		incrementSuccessCounter := test.ForOS(
			fmt.Sprintf(`
count=0
if [ -f %s ]; then
  count=$(cat %s)
fi
count=$((count + 1))
printf '%%s' "$count" > %s
`, test.PosixQuote(test.ShellPath(successCounter)), test.PosixQuote(test.ShellPath(successCounter)), test.PosixQuote(test.ShellPath(successCounter))),
			fmt.Sprintf(`
$count = 0
if (Test-Path %s) {
  $raw = (Get-Content -Raw -Path %s).Trim()
  if ($raw) { $count = [int]$raw }
}
$count = $count + 1
Set-Content -Path %s -Value $count -NoNewline
`, test.PowerShellQuote(successCounter), test.PowerShellQuote(successCounter), test.PowerShellQuote(successCounter)),
		)
		failOnce := test.ForOS(
			fmt.Sprintf(`
if [ ! -f %s ]; then
  touch %s
  exit 1
fi
echo ok
`, test.PosixQuote(test.ShellPath(failOnceMarker)), test.PosixQuote(test.ShellPath(failOnceMarker))),
			fmt.Sprintf(`
if (-not (Test-Path %s)) {
  New-Item -ItemType File %s | Out-Null
  exit 1
}
"ok"
`, test.PowerShellQuote(failOnceMarker), test.PowerShellQuote(failOnceMarker)),
		)

		th.CreateDAGFile(t, "parent_retry_child_state.yaml", `
steps:
  - name: call-child
    action: dag.run
    with:
      dag: child_retry_state
`)

		th.CreateDAGFile(t, "child_retry_state.yaml", fmt.Sprintf(`
steps:
  - name: already-succeeded
    run: |
%s

  - name: fail-once
    run: |
%s
    depends: already-succeeded
`, indentCommandBlock(incrementSuccessCounter, 6), indentCommandBlock(failOnce, 6)))

		dagRunID := uuid.Must(uuid.NewV7()).String()
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id", dagRunID, "parent_retry_child_state"},
		})
		require.Error(t, err)

		counter, err := os.ReadFile(successCounter)
		require.NoError(t, err)
		require.Equal(t, "1", strings.TrimSpace(string(counter)))

		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args: []string{"retry", "--run-id", dagRunID, "parent_retry_child_state"},
		})

		counter, err = os.ReadFile(successCounter)
		require.NoError(t, err)
		require.Equal(t, "1", strings.TrimSpace(string(counter)), "parent retry should not rerun child steps that already succeeded")

		ref := ir.NewDAGRunRef("parent_retry_child_state", dagRunID)
		parentAttempt, err := th.DAGRunRepository.FindAttempt(context.Background(), ref)
		require.NoError(t, err)
		parentStatus, err := parentAttempt.ReadStatus(context.Background())
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, parentStatus.Status)
	})

	t.Run("RetryPolicyWithOutputCapture", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		counterFile := filepath.Join(t.TempDir(), "retry_counter_"+dagRunID)
		defer func() { _ = os.Remove(counterFile) }()

		th.CreateDAGFile(t, "parent_retry.yaml", `
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_retry
    output: SUB_OUTPUT
`)

		th.CreateDAGFile(t, "sub_retry.yaml", fmt.Sprintf(`
steps:
  - name: retry_step
    run: |
%s
    output: STEP_OUTPUT
    retry_policy:
      limit: 2
      interval_sec: 1
`, indentCommandBlock(retryOutputStepScript(counterFile), 6)))

		args := []string{"start", "--run-id", dagRunID, "parent_retry"}
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{"DAG run finished"},
		})

		ctx := context.Background()
		ref := ir.NewDAGRunRef("parent_retry", dagRunID)
		parentAttempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)

		parentStatus, err := parentAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), parentStatus.Status.String())

		subNode := parentStatus.Nodes[0]
		require.Equal(t, ir.NodeSucceeded.String(), subNode.Status.String())

		subAttempt, err := th.DAGRunRepository.FindSubAttempt(ctx, ref, subNode.SubRuns[0].DAGRunID)
		require.NoError(t, err)

		subStatus, err := subAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), subStatus.Status.String())

		retryStep := subStatus.Nodes[0]
		require.Equal(t, ir.NodeSucceeded.String(), retryStep.Status.String())
		require.NotNil(t, retryStep.OutputVariables)

		variables := retryStep.OutputVariables.Variables()
		require.Contains(t, variables, "STEP_OUTPUT")
		require.Contains(t, variables["STEP_OUTPUT"], "output_attempt_2_success")
	})
}

func TestRetryPolicy(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("BasicOutputCapture", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		counterFile := filepath.Join(t.TempDir(), "retry_counter_basic_"+dagRunID)
		defer func() { _ = os.Remove(counterFile) }()

		th.CreateDAGFile(t, "basic_retry.yaml", fmt.Sprintf(`
steps:
  - name: retry_step
    run: |
%s
    output: STEP_OUTPUT
    retry_policy:
      limit: 2
      interval_sec: 1
`, indentCommandBlock(retryOutputStepScript(counterFile), 6)))

		args := []string{"start", "--run-id", dagRunID, "basic_retry"}
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{"DAG run finished"},
		})

		ctx := context.Background()
		ref := ir.NewDAGRunRef("basic_retry", dagRunID)
		attempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)

		dagRunStatus, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), dagRunStatus.Status.String())

		retryStep := dagRunStatus.Nodes[0]
		require.Equal(t, ir.NodeSucceeded.String(), retryStep.Status.String())
		require.NotNil(t, retryStep.OutputVariables)

		variables := retryStep.OutputVariables.Variables()
		require.Contains(t, variables, "STEP_OUTPUT")
		require.Contains(t, variables["STEP_OUTPUT"], "output_attempt_2_success")
	})

	t.Run("NoRetryOutputCapture", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		th.CreateDAGFile(t, "no_retry.yaml", `
steps:
  - name: success_step
    run: echo "output_first_attempt_success"
    output: STEP_OUTPUT
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		args := []string{"start", "--run-id", dagRunID, "no_retry"}
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{"DAG run finished"},
		})

		ctx := context.Background()
		ref := ir.NewDAGRunRef("no_retry", dagRunID)
		attempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)

		dagRunStatus, err := attempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.NodeSucceeded.String(), dagRunStatus.Status.String())

		successStep := dagRunStatus.Nodes[0]
		require.Equal(t, ir.NodeSucceeded.String(), successStep.Status.String())
		require.NotNil(t, successStep.OutputVariables)

		variables := successStep.OutputVariables.Variables()
		require.Contains(t, variables, "STEP_OUTPUT")
		require.Contains(t, variables["STEP_OUTPUT"], "output_first_attempt_success")
	})
}

func TestSubDAG_PassEnv(t *testing.T) {
	readChildResult := func(t *testing.T, th test.Command, parentName, dagRunID string) string {
		t.Helper()
		ctx := context.Background()
		ref := ir.NewDAGRunRef(parentName, dagRunID)
		parentAttempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)
		parentStatus, err := parentAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, parentStatus.Status)
		subNode := parentStatus.Nodes[0]
		require.Len(t, subNode.SubRuns, 1)
		subAttempt, err := th.DAGRunRepository.FindSubAttempt(ctx, ref, subNode.SubRuns[0].DAGRunID)
		require.NoError(t, err)
		subStatus, err := subAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, subStatus.Status)
		require.NotNil(t, subStatus.Nodes[0].OutputVariables)
		// Windows PowerShell output keeps CRLF line endings in captured output.
		return strings.ReplaceAll(
			subStatus.Nodes[0].OutputVariables.Variables()["RESULT"], "\r\n", "\n")
	}

	t.Run("Selective", func(t *testing.T) {
		th := test.SetupCommand(t)

		th.CreateDAGFile(t, "parent_pass_selective.yaml", `
env:
  - TODAY: "2026-03-05"
  - GH_USER: octocat
  - NOT_LISTED: not-requested
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_pass_env
    pass_env: [TODAY, GH_USER]
`)

		th.CreateDAGFile(t, "sub_pass_env.yaml", fmt.Sprintf(`
steps:
  - name: report
    run: |
%s
    output: RESULT
`, indentCommandBlock(envReportScript("TODAY", "GH_USER", "NOT_LISTED"), 6)))

		dagRunID := uuid.Must(uuid.NewV7()).String()
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        []string{"start", "--run-id", dagRunID, "parent_pass_selective"},
			ExpectedOut: []string{"DAG run finished"},
		})

		// Listed names resolve from the parent run environment. An in-process
		// child also sees unlisted parent values like NOT_LISTED through the
		// implicit local env scope; pass_env only controls the explicit set
		// forwarded to a child that runs on another host.
		require.Equal(t, "TODAY=2026-03-05\nGH_USER=octocat\nNOT_LISTED=not-requested", readChildResult(t, th, "parent_pass_selective", dagRunID))
	})

	t.Run("All", func(t *testing.T) {
		th := test.SetupCommand(t)
		t.Setenv("GH_USER", "octocat")

		th.CreateDAGFile(t, "parent_pass_all.yaml", `
env:
  - TODAY: "2026-03-05"
  - NOT_LISTED: not-requested
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_pass_env
    pass_env: true
`)

		th.CreateDAGFile(t, "sub_pass_env.yaml", fmt.Sprintf(`
steps:
  - name: report
    run: |
%s
    output: RESULT
`, indentCommandBlock(envReportScript("TODAY", "GH_USER", "NOT_LISTED"), 6)))

		dagRunID := uuid.Must(uuid.NewV7()).String()
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        []string{"start", "--run-id", dagRunID, "parent_pass_all"},
			ExpectedOut: []string{"DAG run finished"},
		})

		// GH_USER is a host process value, so pass_env: true never forwards
		// it. Only a name that is part of the parent run environment can be
		// listed explicitly.
		require.Equal(t, "TODAY=2026-03-05\nGH_USER=\nNOT_LISTED=not-requested", readChildResult(t, th, "parent_pass_all", dagRunID))
	})

	t.Run("Parallel", func(t *testing.T) {
		th := test.SetupCommand(t)

		th.CreateDAGFile(t, "parent_pass_parallel.yaml", `
env:
  - TODAY: "2026-03-05"
  - GH_USER: octocat
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_pass_env_parallel
      params: "ITEM_ID=${ITEM.id}"
    pass_env: [TODAY, GH_USER]
    parallel:
      items:
        - id: a
        - id: b

---

name: sub_pass_env_parallel
params:
  - ITEM_ID
steps:
  - name: report
    run: |
      echo "${ITEM_ID}:${TODAY}:${GH_USER}"
    output: RESULT
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        []string{"start", "--run-id", dagRunID, "parent_pass_parallel"},
			ExpectedOut: []string{"DAG run finished"},
		})

		ctx := context.Background()
		ref := ir.NewDAGRunRef("parent_pass_parallel", dagRunID)
		parentAttempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)
		parentStatus, err := parentAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, parentStatus.Status)
		require.Len(t, parentStatus.Nodes[0].SubRuns, 2)

		results := map[string]string{}
		for _, sub := range parentStatus.Nodes[0].SubRuns {
			subAttempt, err := th.DAGRunRepository.FindSubAttempt(ctx, ref, sub.DAGRunID)
			require.NoError(t, err)
			subStatus, err := subAttempt.ReadStatus(ctx)
			require.NoError(t, err)
			require.Equal(t, ir.Succeeded, subStatus.Status)
			require.NotNil(t, subStatus.Nodes[0].OutputVariables)
			result := subStatus.Nodes[0].OutputVariables.Variables()["RESULT"]
			results[strings.Split(result, ":")[0]] = result
		}
		require.Equal(t, "a:2026-03-05:octocat", results["a"])
		require.Equal(t, "b:2026-03-05:octocat", results["b"])
	})
}

// startSummary runs `dagu start` with the given arguments and returns the
// summary it printed to stdout, along with the command error.
func startSummary(t *testing.T, th test.Command, args ...string) (string, error) {
	t.Helper()
	var err error
	stdout, _ := captureOutput(t, func() {
		err = th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: append([]string{"start"}, args...),
		})
	})
	return stdout, err
}

// TestSubDAG_RecursiveOutput covers issue #2831: `dagu start --recursive-output`
// expands each sub-run's step tree in the final summary instead of leaving a
// bare "subdag:" reference.
func TestSubDAG_RecursiveOutput(t *testing.T) {
	// Not parallel: captures os.Stdout.
	th := test.SetupCommand(t)

	th.CreateDAGFile(t, "parent_recursive_out.yaml", `
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_recursive_out
`)

	th.CreateDAGFile(t, "sub_recursive_out.yaml", `
steps:
  - name: child_step
    run: echo "hello"
`)

	dagRunID := uuid.Must(uuid.NewV7()).String()
	summary, err := startSummary(t, th, "--run-id", dagRunID, "--recursive-output", "parent_recursive_out")
	require.NoError(t, err)

	require.Contains(t, summary, "(sub_recursive_out: succeeded)")
	require.Contains(t, summary, "child_step")
	require.NotContains(t, summary, "Sub-runs not expanded")
}

// A failed sub-run shows its failed step and that step's stderr, which the
// parent's own output does not carry.
func TestSubDAG_RecursiveOutputFailedChild(t *testing.T) {
	// Not parallel: captures os.Stdout.
	th := test.SetupCommand(t)

	th.CreateDAGFile(t, "parent_recursive_fail.yaml", `
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_recursive_fail
`)

	th.CreateDAGFile(t, "sub_recursive_fail.yaml", `
steps:
  - name: child_failing_step
    run: |
      `+test.ForOS(
		"echo child_stderr_marker 1>&2",
		"[Console]::Error.WriteLine('child_stderr_marker')",
	)+`
      exit 1
`)

	dagRunID := uuid.Must(uuid.NewV7()).String()
	summary, err := startSummary(t, th, "--run-id", dagRunID, "--recursive-output", "parent_recursive_fail")
	require.Error(t, err)

	require.Contains(t, summary, "(sub_recursive_fail: failed)")
	require.Contains(t, summary, "child_failing_step")
	require.Contains(t, summary, "child_stderr_marker")
}

// TestSubDAG_DefaultSummaryOmitsChildTree guards the default: without
// --recursive-output the summary keeps the bare sub-run reference.
func TestSubDAG_DefaultSummaryOmitsChildTree(t *testing.T) {
	// Not parallel: captures os.Stdout.
	th := test.SetupCommand(t)

	th.CreateDAGFile(t, "parent_default_out.yaml", `
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_default_out
`)

	th.CreateDAGFile(t, "sub_default_out.yaml", `
steps:
  - name: child_step_default
    run: echo "hello"
`)

	dagRunID := uuid.Must(uuid.NewV7()).String()
	summary, err := startSummary(t, th, "--run-id", dagRunID, "parent_default_out")
	require.NoError(t, err)

	require.Contains(t, summary, "subdag:")
	require.NotContains(t, summary, "child_step_default")
	require.NotContains(t, summary, "sub_default_out: succeeded")
}

// TestSubDAG_ChildParamsOverrideInheritedEnv covers a local child run that
// implicitly observes the parent run scope: values the calling step passes as
// the child's own params must win over same-named parent params and parent
// env values, while names the child does not declare still inherit.
func TestSubDAG_ChildParamsOverrideInheritedEnv(t *testing.T) {
	parallelUnlessWindows(t)

	readChildResult := func(t *testing.T, th test.Command, parentName, dagRunID string) string {
		t.Helper()
		ctx := context.Background()
		ref := ir.NewDAGRunRef(parentName, dagRunID)
		parentAttempt, err := th.DAGRunRepository.FindAttempt(ctx, ref)
		require.NoError(t, err)
		parentStatus, err := parentAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, parentStatus.Status)
		require.Len(t, parentStatus.Nodes[0].SubRuns, 1)
		subAttempt, err := th.DAGRunRepository.FindSubAttempt(ctx, ref, parentStatus.Nodes[0].SubRuns[0].DAGRunID)
		require.NoError(t, err)
		subStatus, err := subAttempt.ReadStatus(ctx)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, subStatus.Status)
		require.NotNil(t, subStatus.Nodes[0].OutputVariables)
		return strings.TrimSpace(subStatus.Nodes[0].OutputVariables.Variables()["RESULT"])
	}

	t.Run("NamedParams", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		th.CreateDAGFile(t, "parent_param_precedence.yaml", `
params:
  - PARAM_ONLY=from-parent-param
env:
  - SHARED_ENV: from-parent-env
  - ENV: prod-env
  - KEEP: inherited
steps:
  - name: call_sub
    action: dag.run
    with:
      dag: sub_param_precedence
      params: "SHARED_ENV=from-step PARAM_ONLY=from-step ENV=staging"

---

name: sub_param_precedence
params:
  - SHARED_ENV: ""
  - PARAM_ONLY: ""
  - ENV: ""
steps:
  - name: report
    run: |
      echo "SHARED_ENV=${SHARED_ENV} PARAM_ONLY=${PARAM_ONLY} ENV=${ENV} KEEP=${KEEP}"
    output: RESULT
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        []string{"start", "--run-id", dagRunID, "parent_param_precedence"},
			ExpectedOut: []string{"DAG run finished"},
		})

		require.Equal(t,
			"SHARED_ENV=from-step PARAM_ONLY=from-step ENV=staging KEEP=inherited",
			readChildResult(t, th, "parent_param_precedence", dagRunID))
	})

	// Positional params enter both runs under the numeric name they declare, so
	// the same precedence rule applies to the inherited positional value.
	t.Run("CallWithPositionalParams", func(t *testing.T) {
		parallelUnlessWindows(t)
		th := test.SetupCommand(t)

		th.CreateDAGFile(t, "parent_positional_precedence.yaml", `
params: "parentpos"
steps:
  - name: call_sub
    call: sub_positional_precedence
    params: "childpos"

---

name: sub_positional_precedence
steps:
  - name: report
    run: |
      echo "P1=${1}"
    output: RESULT
`)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args:        []string{"start", "--run-id", dagRunID, "parent_positional_precedence"},
			ExpectedOut: []string{"DAG run finished"},
		})

		require.Equal(t, "P1=childpos", readChildResult(t, th, "parent_positional_precedence", dagRunID))
	})
}

// TestSubDAG_FieldsReadChildValues covers the DAG-level fields of a child run
// in this process: what the child declares wins, and names it does not declare
// still resolve to the values of the step that calls it. Each stand-in returns
// the value that the field gave it.
func TestSubDAG_FieldsReadChildValues(t *testing.T) {
	const (
		ref  = "${CHILD_ENV}_${CHILD_PARAM}_${SHARED_ENV}_${STEP_ENV}"
		want = "env_param_child_step"
		// The parent has a secret of the second name too, which an env entry of
		// the child also reads for the third. The calling step has a value of
		// the last name.
		password     = "${CHILD_SECRET}_${SHARED_SECRET}_${READS_SHARED}_${OWN_PASSWORD}"
		wantPassword = "child-only_child-shared_child-shared_child$word"
	)
	t.Setenv("CHILD_KEY", "child-only")
	t.Setenv("HOST_TOO", "host")
	t.Setenv("CHILD_SHARED_KEY", "child-shared")
	t.Setenv("CHILD_DOLLAR_KEY", "child$word")
	t.Setenv("PARENT_SHARED_KEY", "parent-shared")
	login := harness.SSHServerOptions{User: want, Password: wantPassword}
	sshChild, sshCaller := harness.StartSSHServer(t, login), harness.StartSSHServer(t, login)
	mailPort, sender := startMailRecorder(t)

	pulled, registryLogin := startPullRecorder(t)
	// S3 refuses a request once its key is recorded.
	var s3Key atomic.Value
	bucket := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, credential, _ := strings.Cut(r.Header.Get("Authorization"), "Credential=")
		key, _, _ := strings.Cut(credential, "/")
		s3Key.Store(key)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(bucket.Close)

	notMet := func(child *ir.DAGRunStatus) any {
		var errs []string
		for _, result := range child.Preconditions {
			if result.Error != "" {
				errs = append(errs, result.Condition.Condition+": "+result.Error)
			}
		}
		return strings.Join(errs, "\n")
	}

	tests := []struct {
		name string
		// params are more params of the child, and child is the rest of its YAML.
		params, child string
		want          any
		got           func(child *ir.DAGRunStatus) any
	}{
		{
			name: "Preconditions",
			child: `
preconditions:
  - {condition: "` + ref + `", expected: ` + want + `}
  - {condition: "` + password + `", expected: ` + wantPassword + `}
  - {condition: "${env.CHILD_ENV}", expected: env}
  - {condition: "${params.CHILD_PARAM}", expected: param}
  - {condition: "${params.PASSED}", expected: passed}
  - {condition: "${params.SHARED_PARAM}", expected: child}
  - {condition: "${consts.child_const}", expected: child}
  - {condition: "${consts.shared_const}", expected: child}
  - {condition: "${NESTED}", expected: env-x}
  - {condition: "${NESTED_SECRET}", expected: child-only-x}
  - {condition: "${INHERITED}", expected: parent}
  - {condition: "${GIVEN}", expected: passed}
  - {condition: "${OWN_NAME}", expected: child}
  - {condition: "${dates.child_day} ${dates.parent_day}", expected: 're:^[0-9-]+ [0-9-]+$'}
  - {condition: "${params}", expected: 're:"CHILD_PARAM":"param"'}
  - {condition: "${DAG_PARAMS_JSON}", expected: 're:"CHILD_PARAM":"param"'}
  - {condition: "${RUN_ENV}", expected: step}
  - {condition: "${PARENT_ENV}", expected: parent}
  - {condition: "${PARENT_OUTPUT}", expected: parent}
  - {condition: "${greet.exitCode}", expected: "0"}
  - {condition: "${params.PARENT_PARAM}", expected: parent}
  - {condition: "${consts.parent_const}", expected: parent}
  - {condition: "${context.step.id}", expected: call}
  - condition: |
      ` + test.ForOS(`test "$CHILD_ENV$STEP_ENV" = envstep`, `if ("$env:CHILD_ENV$env:STEP_ENV" -ne "envstep") { exit 1 }`) + `
steps:
  - run: echo ok
`,
			want: "",
			got:  notMet,
		},
		{
			// A declared value that refers to a name without a value in the
			// child, its own name included, reads the caller's. A value that the
			// host has too is the one that the child's steps read. A const reads
			// only other consts.
			name:   "CallersValues",
			params: `  - SELF_PARAM: "${SELF_PARAM}"`,
			child: `
preconditions:
  - {condition: "${SELF}", expected: step}
  - {condition: "${SELF_SUFFIX}", expected: step-x}
  - {condition: "${SELF_DEFAULT}", expected: step}
  - {condition: "${CALLERS}", expected: step}
  - {condition: "${CALLERS_NESTED}", expected: step-x}
  - {condition: "${HOST_TOO}", expected: host-x}
  - {condition: "${SELF_BASE}", expected: step-base}
  - {condition: "${CALLERS_BEARER}", expected: bearer-parent-shared}
  - {condition: "${SELF_PARAM}", expected: parent}
  - {condition: "${consts.callers_const}", expected: "${STEP_ENV}"}
steps:
  - run: echo ok
`,
			want: "",
			got:  notMet,
		},
		{
			name: "SSH",
			child: `
ssh: {user: "` + ref + `", host: 127.0.0.1, port: "${SSH_PORT}", password: "` + password + `", strict_host_key: false}
steps:
  - action: ssh.run
    with: {command: "true"}
`,
			want: "child 1, caller 0",
			got: func(*ir.DAGRunStatus) any {
				return fmt.Sprintf("child %d, caller %d", len(sshChild.Commands()), sshCaller.AuthAttempts())
			},
		},
		{
			name: "ErrorMail",
			child: `
smtp: {host: 127.0.0.1, port: "${SMTP_PORT}"}
mail_on: {failure: true}
error_mail: {from: "` + ref + `@error.test", to: ops@example.test}
steps:
  - run: exit 1
`,
			want: want + "@error.test",
			got:  func(*ir.DAGRunStatus) any { return sender.Load() },
		},
		{
			name: "InfoMail",
			child: `
smtp: {host: 127.0.0.1, port: "${SMTP_PORT}"}
mail_on: {success: true}
info_mail: {from: "` + ref + `@info.test", to: ops@example.test}
steps:
  - run: exit 0
`,
			want: want + "@info.test",
			got:  func(*ir.DAGRunStatus) any { return sender.Load() },
		},
		{
			name: "WaitMail",
			child: `
smtp: {host: 127.0.0.1, port: "${SMTP_PORT}"}
mail_on: {wait: true}
wait_mail: {from: "` + ref + `@wait.test", to: ops@example.test}
steps:
  - id: review
    run: exit 0
    approval: {prompt: ok}
`,
			want: want + "@wait.test",
			got:  func(*ir.DAGRunStatus) any { return sender.Load() },
		},
		{
			name: "S3",
			child: `
s3: {endpoint: "` + bucket.URL + `", force_path_style: true, region: us-east-1, bucket: data, access_key_id: "` + ref + `", secret_access_key: key}
steps:
  - action: s3.list
`,
			want: want,
			got:  func(*ir.DAGRunStatus) any { return s3Key.Load() },
		},
		{
			name: "RegistryAuths",
			child: `
registry_auths:
  registry.test: {username: "` + ref + `", password: "` + password + `"}
steps:
  - action: docker.run
    with: {image: "registry.test/app", pull: always}
`,
			want: want + ":" + wantPassword,
			got:  func(*ir.DAGRunStatus) any { return registryLogin.Load() },
		},
		{
			name: "Container",
			child: `
container: {image: "` + ref + `", pull_policy: always}
steps:
  - run: echo ok
`,
			want: want,
			got:  func(*ir.DAGRunStatus) any { return pulled.Load() },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th := test.Setup(t)
			require.NoError(t, os.WriteFile(th.Config.Paths.BaseConfig, []byte(`env: [SELF_BASE: "${SELF_BASE}-base"]`), 0o600))
			dag := th.DAG(t, `
params:
  - PARENT_PARAM: parent
  - SHARED_PARAM: parent
  - SELF_PARAM: parent
dates:
  parent_day: -1d
consts:
  - parent_const: parent
  - shared_const: parent
  - callers_const: parent
env:
  - PARENT_ENV: parent
  - RUN_ENV: parent
  - CALLERS_BEARER: "bearer-${SHARED_SECRET}"
secrets:
  - {name: SHARED_SECRET, provider: env, key: PARENT_SHARED_KEY}
steps:
  - id: greet
    run: echo parent
    output: PARENT_OUTPUT
  - id: call
    depends: greet
    env:
      - STEP_ENV: step
      - SHARED_ENV: step
      - RUN_ENV: step
      - SSH_PORT: "`+sshCaller.Port+`"
      - SELF: step
      - SELF_SUFFIX: step
      - SELF_DEFAULT: step
      - CALLERS: step
      - CALLERS_NESTED: step
      - HOST_TOO: step
      - SELF_BASE: step
      - NESTED: step
      - NESTED_SECRET: step
      - INHERITED: step
      - OWN_PASSWORD: step
      - GIVEN: passed
    pass_env: [GIVEN]
    action: dag.run
    with:
      dag: child
      params:
        PASSED: passed
---
name: child
params:
  - CHILD_PARAM: param
  - SHARED_PARAM: child
  - PASSED: ""
`+tt.params+`
dates:
  child_day: -2d
consts:
  - child_const: child
  - shared_const: child
  - callers_const: "${STEP_ENV}"
env:
  - CHILD_ENV: env
  - SHARED_ENV: child
  - SSH_PORT: "`+sshChild.Port+`"
  - SMTP_PORT: "`+mailPort+`"
  - SELF: "${SELF}"
  - SELF_SUFFIX: "${SELF_SUFFIX}-x"
  - SELF_DEFAULT: "${SELF_DEFAULT:-default}"
  - CALLERS: "${STEP_ENV}"
  - CALLERS_NESTED: "${CALLERS}-x"
  - NESTED: "${CHILD_ENV}-x"
  - NESTED_SECRET: "${CHILD_SECRET}-x"
  - INHERITED: "${PARENT_ENV}"
  - SHARED_SECRET: "${SHARED_SECRET}"
  - READS_SHARED: "${SHARED_SECRET}"
  - OWN_PASSWORD: "${DOLLAR_SECRET}"
  - HOST_TOO: "${HOST_TOO}-x"
  - GIVEN: child
  - OWN_NAME: "${context.dag.name}"
secrets:
  - {name: CHILD_SECRET, provider: env, key: CHILD_KEY}
  - {name: SHARED_SECRET, provider: env, key: CHILD_SHARED_KEY}
  - {name: DOLLAR_SECRET, provider: env, key: CHILD_DOLLAR_KEY}
`+tt.child)
			require.Equal(t, tt.want, tt.got(runChild(t, th, dag)))
		})
	}
}

// TestSubDAG_FieldsMatchTopLevel compares a child run in this process with a
// top-level run of the same DAG. Each source of values, and each pair of them,
// gives the DAG a name. A DAG-level field reads the name directly and through
// each kind of declaration. The step that calls the child sets all the names.
func TestSubDAG_FieldsMatchTopLevel(t *testing.T) {
	sources := []string{"BASE", "DOTENV", "PARAM", "ENV", "DEFAULT", "DEFAULT_SECRET", "SELECTED", "SELECTED_SECRET", "SECRET"}
	declared := make(map[string]string)
	declare := func(source, name, value string) {
		switch source {
		case "DOTENV":
			declared[source] += fmt.Sprintf("%s='%s'\n", name, value)
		case "SECRET":
			t.Setenv("KEY_OF_"+name, value)
			declared[source] += fmt.Sprintf("  - {name: %s, provider: env, key: KEY_OF_%s}\n", name, name)
		default:
			declared[source] += fmt.Sprintf("  - %s: \"%s\"\n", name, value)
		}
	}
	var names []string
	values := make(map[string]map[string]string)
	for i, first := range sources {
		values[first] = make(map[string]string)
		for _, second := range sources[:i+1] {
			// A profile has one value for a name.
			if first == second+"_SECRET" {
				continue
			}
			name := first + "_AND_" + second
			names = append(names, name)
			values[first][name], values[second][name] = "from "+first, "from "+second
		}
	}
	readers := []string{"BASE", "DOTENV", "PARAM", "ENV"}
	// Another source replaces the value of an entry that reads its own name.
	for _, reader := range readers {
		for _, source := range sources {
			// A param outranks a default of the profile, so a top-level run has
			// only the text of the param.
			outranks := reader == "PARAM" && strings.HasPrefix(source, "DEFAULT")
			if source != reader && !outranks {
				name := reader + "_OWN_AND_" + source
				names = append(names, name)
				values[source][name] = "from " + source
				declare(reader, name, "${"+name+"}")
			}
		}
	}
	var field, callerEnv strings.Builder
	read := func(name string) {
		fmt.Fprintf(&field, "      %s=${%s}\n", name, name)
		fmt.Fprintf(&callerEnv, "      - %s: from caller\n", name)
	}
	for _, name := range names {
		read(name)
		for _, reader := range readers {
			// The values of a dotenv file resolve in no fixed order.
			if reader == "DOTENV" && strings.Contains(name, reader) {
				continue
			}
			declare(reader, reader+"_READS_"+name, "<${"+name+"}>")
			read(reader + "_READS_" + name)
		}
		declare("ENV", "NESTED_READS_"+name, "<${ENV_READS_"+name+"}>")
		read("NESTED_READS_" + name)
	}
	// The values come last, so the env entries above refer to later ones.
	for source, given := range values {
		for name, value := range given {
			declare(source, name, value)
		}
	}

	for _, host := range []string{"unset", "set"} {
		t.Run("Host="+host, func(t *testing.T) {
			if host == "set" {
				for _, name := range names {
					t.Setenv(name, "from host")
				}
			}
			_, login := startPullRecorder(t)
			th := test.Setup(t)
			require.NoError(t, os.WriteFile(th.Config.Paths.BaseConfig, []byte("env:\n"+declared["BASE"]), 0o600))

			options := agent.Options{
				ProfileStore: file.NewProfileStore(th.Context, th.Config, th.Backend.Collection(persis.CollectionProfiles)),
				SecretStore:  file.NewSecretStore(th.Context, th.Config, th.Backend.Collection(persis.CollectionSecrets)),
				ProfileName:  "selected",
			}
			defaults, err := profile.NewInherited(profile.GlobalInheritedRef(), profile.InheritedCreateInput{}, time.Now())
			require.NoError(t, err)
			selected, err := profile.New(profile.CreateInput{Name: options.ProfileName}, time.Now())
			require.NoError(t, err)
			manager := profile.NewManager(options.ProfileStore, options.SecretStore)
			for source, p := range map[string]*profile.Profile{"DEFAULT": defaults, "SELECTED": selected} {
				require.NoError(t, options.ProfileStore.Create(th.Context, p))
				for name, value := range values[source] {
					p, err = manager.SetVariable(th.Context, p, name, value, "test")
					require.NoError(t, err)
				}
				for name, value := range values[source+"_SECRET"] {
					p, err = manager.SetSecret(th.Context, p, name, value, "test")
					require.NoError(t, err)
				}
			}

			child := `
dotenv: '` + th.TempFile(t, "child.env", []byte(declared["DOTENV"])) + `'
params:
` + declared["PARAM"] + `
env:
` + declared["ENV"] + `
secrets:
` + declared["SECRET"] + `
registry_auths:
  registry.test:
    password: none
    username: |
` + field.String() + `
steps:
  - action: docker.run
    with: {image: "registry.test/app", pull: always}
`
			// The field gives its value to the daemon, which refuses the pull.
			run := func(dag test.DAG) any {
				require.Error(t, dag.Agent(test.WithAgentOptions(options)).Run(th.Context))
				return login.Swap("")
			}
			topLevel := run(th.DAG(t, child))
			require.Contains(t, topLevel, "\nSECRET_AND_PARAM=from SECRET\n")
			require.Equal(t, topLevel, run(th.DAG(t, `
steps:
  - action: dag.run
    with: {dag: child}
    env:
`+callerEnv.String()+`
---
name: child
`+child)))
		})
	}
}

// TestSubDAG_UnresolvedSecretFails covers a child run in this process whose
// own secret has no value: it fails as a top-level run does, before it signs
// in anywhere, though its parent has a secret of the same name.
func TestSubDAG_UnresolvedSecretFails(t *testing.T) {
	t.Setenv("PARENT_KEY", "parent-password")
	server := harness.StartSSHServer(t, harness.SSHServerOptions{User: "deploy", Password: "parent-password"})
	child := `
secrets: [{name: PASSWORD, provider: env, key: MISSING_KEY}]
ssh: {user: deploy, host: 127.0.0.1, port: "` + server.Port + `", password: "${PASSWORD}", strict_host_key: false}
steps:
  - action: ssh.run
    with: {command: "true"}
`
	th := test.Setup(t)
	topLevel := th.DAG(t, child)
	require.Error(t, topLevel.Agent().Run(th.Context))
	want, err := th.DAGRunMgr.GetLatestStatus(th.Context, topLevel.DAG)
	require.NoError(t, err)

	got := runChild(t, th, th.DAG(t, `
secrets: [{name: PASSWORD, provider: env, key: PARENT_KEY}]
steps:
  - id: call
    action: dag.run
    with: {dag: child}
---
name: child
`+child))

	require.Equal(t, ir.Failed, got.Status)
	require.Contains(t, got.Error, "failed to resolve secrets")
	require.Equal(t, want.Error, got.Error)
	require.Zero(t, server.AuthAttempts())
}

// TestSubDAG_FieldSecretsStayMasked covers DAG-level fields of a child run in
// this process that fail with a secret in the error: the logs, and what the
// child and its parent store, hold the secret only masked.
func TestSubDAG_FieldSecretsStayMasked(t *testing.T) {
	const secret = "field-secret-5b1d7e"
	t.Setenv("CHILD_KEY", secret)

	tests := []struct {
		name  string
		field string
		got   func(child *ir.DAGRunStatus) string
	}{
		{
			name:  "Precondition",
			field: `preconditions: [{condition: "${TOKEN}", expected: never}]`,
			got:   func(child *ir.DAGRunStatus) string { return child.Preconditions[0].Error },
		},
		{
			name:  "SSH",
			field: `ssh: {user: deploy, host: 127.0.0.1, key: "missing/${TOKEN}"}`,
			got:   func(child *ir.DAGRunStatus) string { return child.Error },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			th := test.Setup(t, test.WithCaptureLoggingOutput())
			child := runChild(t, th, th.DAG(t, `
steps:
  - id: call
    action: dag.run
    with: {dag: child}
---
name: child
secrets: [{name: TOKEN, provider: env, key: CHILD_KEY}]
`+tt.field+`
steps:
  - run: echo ok
`))

			require.Contains(t, tt.got(child), "*******")
			require.NotContains(t, th.LoggingOutput.String(), secret)
			for _, dir := range []string{th.Config.Paths.DAGRunsDir, th.Config.Paths.LogDir} {
				require.NoError(t, filepath.WalkDir(dir, func(file string, entry os.DirEntry, err error) error {
					if err != nil || entry.IsDir() {
						return err
					}
					data, err := os.ReadFile(file) //nolint:gosec // a file of the test's run
					require.NotContains(t, string(data), secret, file)
					return err
				}))
			}
		})
	}
}

// runChild runs dag, whose step call starts one child run, and returns the
// status that the child stored.
func runChild(t *testing.T, th test.Helper, dag test.DAG) *ir.DAGRunStatus {
	t.Helper()
	if err := dag.Agent().Run(th.Context); err != nil {
		t.Log(err)
	}
	status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	call, err := status.NodeByName("call")
	require.NoError(t, err)
	require.Len(t, call.SubRuns, 1)
	attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, status.DAGRun(), call.SubRuns[0].DAGRunID)
	require.NoError(t, err)
	child, err := attempt.ReadStatus(th.Context)
	require.NoError(t, err)
	return child
}

// startPullRecorder starts a Docker daemon that refuses each pull once it has
// the name of the image and the login, as user:password.
func startPullRecorder(t *testing.T) (image, login *atomic.Value) {
	t.Helper()
	image, login = new(atomic.Value), new(atomic.Value)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/info"):
			_, _ = io.WriteString(w, `{"OSType":"linux","Architecture":"amd64"}`)
			return
		case strings.HasSuffix(r.URL.Path, "/images/create"):
			var auth struct{ Username, Password string }
			data, _ := base64.URLEncoding.DecodeString(r.Header.Get("X-Registry-Auth"))
			_ = json.Unmarshal(data, &auth)
			login.Store(auth.Username + ":" + auth.Password)
			image.Store(path.Base(r.URL.Query().Get("fromImage")))
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(daemon.Close)
	t.Setenv("DOCKER_HOST", "tcp://"+daemon.Listener.Addr().String())
	t.Setenv("DAGU_CONTAINER_RUNTIME", "")
	return image, login
}

// startMailRecorder starts an SMTP server without TLS or login. It returns the
// server's port and the sender of the last message.
func startMailRecorder(t *testing.T) (port string, sender *atomic.Value) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	sender = new(atomic.Value)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = io.WriteString(conn, "220 ready\r\n")
			for lines, inData := bufio.NewScanner(conn), false; lines.Scan(); {
				line := lines.Text()
				if from, ok := strings.CutPrefix(line, "MAIL FROM:"); ok {
					address, _, _ := strings.Cut(strings.TrimPrefix(from, "<"), ">")
					sender.Store(address)
				}
				switch {
				case line == "DATA":
					inData = true
					_, _ = io.WriteString(conn, "354 go on\r\n")
				case !inData || line == ".":
					inData = false
					_, _ = io.WriteString(conn, "250 ok\r\n")
				}
			}
			_ = conn.Close()
		}
	}()
	_, port, err = net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	return port, sender
}
