// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/dagucloud/dagu/v3/internal/test/intgharness"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestActionOutputsFromDistributedWorker(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("childWorker", func(t *testing.T) {
		actionDir := writeActionOutputBundle(t, `
name: notify-action-child
worker_selector:
  type: test-worker
steps:
  - id: publish
    action: outputs.write
    with:
      values:
        messageId: msg-123
        worker: remote-worker
`)

		f := newTestFixture(t, `
type: graph
steps:
  - id: call_action
    action: `+strconv.Quote("source:"+actionDir+"@local")+`

  - id: audit
    depends: [call_action]
    action: log.write
    with:
      message: "message=${call_action.outputs.messageId} worker=${call_action.outputs.worker}"
`, withLabels(map[string]string{"type": "test-worker"}), withLogPersistence())

		f.dagWrapper.Agent().RunSuccess(t)
		status, err := f.latestStatus()
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, status.Status)

		callAction := requireNodeByID(t, status, "call_action")
		require.NotNil(t, callAction.OutputsValue)
		require.JSONEq(t, `{"messageId":"msg-123","worker":"remote-worker"}`, *callAction.OutputsValue)

		audit := requireNodeByID(t, status, "audit")
		auditLog, err := os.ReadFile(audit.Stdout)
		require.NoError(t, err)
		require.Contains(t, string(auditLog), "message=msg-123 worker=remote-worker")
	})

}

func writeActionOutputBundle(t *testing.T, actionYAML string) string {
	t.Helper()
	actionDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(actionDir, "dagu-action.yaml"), []byte(`
apiVersion: v1alpha1
name: notify-action
dag: workflow.yaml
outputs:
  type: object
  additionalProperties: false
  required: [messageId, worker]
  properties:
    messageId:
      type: string
    worker:
      type: string
`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(actionDir, "workflow.yaml"), []byte(actionYAML), 0o600))
	return actionDir
}

func requireNodeByID(t *testing.T, status ir.DAGRunStatus, id string) *ir.Node {
	t.Helper()
	for _, node := range status.Nodes {
		if node == nil {
			continue
		}
		if node.Step.ID == id || node.Step.Name == id {
			return node
		}
	}
	require.Failf(t, "missing node", "node %q not found", id)
	return nil
}

func TestSubDAG_LocalCallsDistributed(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("localParentCallsDistributedChild", func(t *testing.T) {
		f := newTestFixture(t, `
steps:
  - name: run-local-on-worker
    action: dag.run
    with:
      dag: local-sub
    output: RESULT

---
name: local-sub
worker_selector:
  type: test-worker
steps:
  - name: worker-task
    run: echo "Hello from worker"
    output: MESSAGE
`, withLabels(map[string]string{"type": "test-worker"}))

		agent := f.dagWrapper.Agent()
		agent.RunSuccess(t)
		f.dagWrapper.AssertLatestStatus(t, ir.Succeeded)
	})
}

func TestSubDAG_FileWorkerSelectorEnv(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
steps:
  - name: run-child
    action: dag.run
    with:
      dag: env-selected-child
`, withLabels(map[string]string{"host": "serverA"}))

	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "env-selected-child", []byte(`
name: env-selected-child
env:
  TARGET_HOST: serverA
worker_selector:
  host: ${TARGET_HOST}
steps:
  - name: child-task
    run: echo "child executed on selected worker"
`))

	agent := f.dagWrapper.Agent()
	agent.RunSuccess(t)

	parentStatus := agent.Status(f.coord.Context)
	require.Len(t, parentStatus.Nodes, 1)
	require.Len(t, parentStatus.Nodes[0].SubRuns, 1)

	subRunID := parentStatus.Nodes[0].SubRuns[0].DAGRunID
	subAttempt, err := f.coord.DAGRunRepository.FindSubAttempt(
		f.coord.Context,
		ir.NewDAGRunRef(parentStatus.Name, parentStatus.DAGRunID),
		subRunID,
	)
	require.NoError(t, err)

	childStatus, err := subAttempt.ReadStatus(f.coord.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, childStatus.Status)
	require.Equal(t, "worker-1", childStatus.WorkerID)
}

func TestSubDAG_CallStepWorkerSelector(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("immediateParentDispatchesChildUsingCallStepSelector", func(t *testing.T) {
		f := newTestFixture(t, `
steps:
  - name: run-child-on-selected-worker
    action: dag.run
    with:
      dag: selected-child
    worker_selector:
      host: serverA

---
name: selected-child
steps:
  - name: child-task
    run: echo "child executed on selected worker"
`, withLabels(map[string]string{"host": "serverA"}))
		defer f.cleanup()

		agent := f.dagWrapper.Agent()
		agent.RunSuccess(t)

		parentStatus := agent.Status(f.coord.Context)
		require.Len(t, parentStatus.Nodes, 1)
		require.Len(t, parentStatus.Nodes[0].SubRuns, 1)

		subRunID := parentStatus.Nodes[0].SubRuns[0].DAGRunID
		subAttempt, err := f.coord.DAGRunRepository.FindSubAttempt(
			f.coord.Context,
			ir.NewDAGRunRef(parentStatus.Name, parentStatus.DAGRunID),
			subRunID,
		)
		require.NoError(t, err)

		childStatus, err := subAttempt.ReadStatus(f.coord.Context)
		require.NoError(t, err)
		require.NotNil(t, childStatus)
		require.Equal(t, ir.Succeeded, childStatus.Status)
		require.Equal(t, "worker-1", childStatus.WorkerID)
	})
}

func TestSubDAG_FailurePropagation(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("childFailurePropagatesToParent", func(t *testing.T) {
		f := newTestFixture(t, `
steps:
  - name: run-local-on-worker
    action: dag.run
    with:
      dag: local-sub

---
name: local-sub
worker_selector:
  type: test-worker
steps:
  - name: worker-task
    run: |
      echo "Start task"
      exit 1
`, withLabels(map[string]string{"type": "test-worker"}))

		agent := f.dagWrapper.Agent()

		err := agent.Run(agent.Context)
		require.Error(t, err)

		f.dagWrapper.AssertLatestStatus(t, ir.Failed)

		st, statusErr := f.latestStatus()
		require.NoError(t, statusErr)
		require.Len(t, st.Nodes, 1)

		node := st.Nodes[0]
		require.Equal(t, "run-local-on-worker", node.Step.Name)
		require.Equal(t, ir.NodeFailed, node.Status)
		require.Len(t, node.SubRuns, 1)
	})
}

// A child that fails on a worker gives the parent step the exit code of its
// failing step, as a child run in the parent's process does.
func TestSubDAG_FailureExitCode(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
steps:
  - id: call_child
    action: dag.run
    with:
      dag: failing-child
    continue_on: failed
  - id: report
    depends: [call_child]
    run: echo "${call_child.exit_code}"
    output: CHILD_EXIT_CODE

---
name: failing-child
worker_selector:
  type: test-worker
steps:
  - run: exit 7
`, withLabels(map[string]string{"type": "test-worker"}))

	agent := f.dagWrapper.Agent()
	_ = agent.Run(agent.Context)

	st, err := f.latestStatus()
	require.NoError(t, err)
	require.Equal(t, ir.NodeFailed, requireNodeByID(t, st, "call_child").Status)

	report := requireNodeByID(t, st, "report")
	require.NotNil(t, report.OutputVariables)
	value, ok := report.OutputVariables.Load("CHILD_EXIT_CODE")
	require.True(t, ok)
	require.Equal(t, "CHILD_EXIT_CODE=7", value)
}

// A child dispatched while every matching worker is busy waits past the
// dispatch reservation TTL and runs once a worker frees up, so its parent
// finishes instead of waiting on a child that never starts.
func TestSubDAG_WaitsForBusyWorker(t *testing.T) {
	parallelUnlessWindows(t)

	dir := t.TempDir()
	startedFile := filepath.Join(dir, "blocker.started")
	releaseFile := filepath.Join(dir, "blocker.release")
	t.Cleanup(func() {
		_ = os.WriteFile(releaseFile, []byte("ok"), 0o600)
	})
	commands := intgharness.PortableCommands()

	f := newTestFixture(t, fmt.Sprintf(`
type: graph
steps:
  - id: blocker
    action: dag.run
    with:
      dag: blocking-child
  - id: blocker_started
    run: |
%s
  - id: waiter
    depends: [blocker_started]
    action: dag.run
    with:
      dag: quick-child

---
name: blocking-child
worker_selector:
  test: "true"
steps:
  - run: |
%s

---
name: quick-child
worker_selector:
  test: "true"
steps:
  - run: echo done
`,
		indentYAMLBlock(commands.WaitForFile(startedFile), 6),
		indentYAMLBlock(test.JoinLines(commands.WriteFile(startedFile, "ok"), commands.WaitForFile(releaseFile)), 6),
	),
		withWorkerMaxActiveRuns(1),
		withStaleThresholds(testStaleHeartbeatThreshold, testStaleLeaseThreshold),
		withDispatchReservationTTL(testDispatchReservationTTL),
		withZombieDetectionInterval(testZombieDetectorInterval),
	)

	agent := f.dagWrapper.Agent()
	ctx, cancel := context.WithTimeout(agent.Context, distrTestTimeout(time.Minute))
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()

	waiterChildNotStarted := func() bool {
		st, err := f.latestStatus()
		if err != nil {
			return false
		}
		waiter := requireNodeByID(t, st, "waiter")
		if len(waiter.SubRuns) != 1 {
			return false
		}
		attempt, err := f.coord.DAGRunRepository.FindSubAttempt(
			f.coord.Context, ir.NewDAGRunRef(st.Name, st.DAGRunID), waiter.SubRuns[0].DAGRunID,
		)
		if err != nil {
			return false
		}
		child, err := attempt.ReadStatus(f.coord.Context)
		return err == nil && child.Status == ir.NotStarted
	}
	require.Eventually(t, waiterChildNotStarted, distrTestTimeout(15*time.Second), 100*time.Millisecond,
		"the second child should wait for the busy worker")
	require.Never(t, func() bool { return !waiterChildNotStarted() }, 3*testDispatchReservationTTL, 200*time.Millisecond,
		"the second child should keep waiting past the reservation TTL")

	require.NoError(t, os.WriteFile(releaseFile, []byte("ok"), 0o600))
	require.NoError(t, <-done)
	f.dagWrapper.AssertLatestStatus(t, ir.Succeeded)
}

func TestSubDAG_UnmetChildPreconditionContinuesOnSkipped(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
steps:
  - id: call_child
    action: dag.run
    with:
      dag: guarded-child
    continue_on: skipped
  - id: after_child
    depends: [call_child]
    run: echo "continued"

---
name: guarded-child
worker_selector:
  type: test-worker
preconditions:
  - condition: "blocked"
    expected: "ready"
steps:
  - id: should_not_run
    run: echo "should not run"
`, withLabels(map[string]string{"type": "test-worker"}))

	f.dagWrapper.Agent().RunSuccess(t)
	parentStatus, err := f.latestStatus()
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, parentStatus.Status)

	callChild := requireNodeByID(t, parentStatus, "call_child")
	require.Equal(t, ir.NodeSkipped, callChild.Status)
	require.Len(t, callChild.SubRuns, 1)
	require.Equal(t, ir.NodeSucceeded, requireNodeByID(t, parentStatus, "after_child").Status)

	subAttempt, err := f.coord.DAGRunRepository.FindSubAttempt(
		f.coord.Context,
		ir.NewDAGRunRef(parentStatus.Name, parentStatus.DAGRunID),
		callChild.SubRuns[0].DAGRunID,
	)
	require.NoError(t, err)

	childStatus, err := subAttempt.ReadStatus(f.coord.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Aborted, childStatus.Status)
	require.Equal(t, ir.NodeNotStarted, requireNodeByID(t, *childStatus, "should_not_run").Status)
}

func TestSubDAG_NoMatchingWorker(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("failsWhenNoWorkerMatchesSelector", func(t *testing.T) {
		f := newTestFixture(t, `
steps:
  - name: run-on-nonexistent-worker
    action: dag.run
    with:
      dag: local-sub
    output: RESULT

---

name: local-sub
worker_selector:
  type: nonexistent-worker
steps:
  - name: worker-task
    run: echo "Should not run"
    output: MESSAGE
`, withWorkerCount(0))

		agent := f.dagWrapper.Agent()

		ctx, cancel := context.WithTimeout(f.coord.Context, 5*time.Second)
		defer cancel()
		err := agent.Run(ctx)
		require.Error(t, err)

		st := agent.Status(f.coord.Context)
		require.NotEqual(t, ir.Succeeded, st.Status)
	})
}

func TestSubDAG_DifferentWorkers(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("parentAndChildOnDifferentWorkers", func(t *testing.T) {
		childYAML := `
name: child-remote
worker_selector:
  type: child
steps:
  - name: child-step
    run: echo "child executed"
`
		f := newTestFixture(t, `
name: parent-remote
worker_selector:
  type: parent
steps:
  - action: dag.run
    with:
      dag: child-remote
`, withLabels(map[string]string{"type": "parent"}))
		defer f.cleanup()

		f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "child-remote", []byte(childYAML))

		childWorker := f.setupWorker("child-worker", map[string]string{"type": "child"}, "")
		_ = childWorker

		require.NoError(t, f.enqueue())
		f.waitForQueued()
		f.startScheduler(30 * time.Second)

		status := f.waitForStatus(ir.Succeeded, 25*time.Second)

		require.Equal(t, ir.Succeeded, status.Status)
	})
}

func TestSubDAG_SharedNothingNestedNamedFileDependencies(t *testing.T) {
	parallelUnlessWindows(t)

	const (
		stageDependency = "stage-input.txt"
		stageContent    = "dependency for stage worker"
		leafDependency  = "leaf-input.txt"
		leafContent     = "dependency for leaf worker"
	)

	f := newTestFixture(t, `
name: shared-nothing-root
worker_selector:
  layer: root
steps:
  - id: call_stage
    action: dag.run
    with:
      dag: shared-nothing-stage
`, withWorkerCount(0), withLogPersistence())
	defer f.cleanup()

	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "shared-nothing-stage", []byte(`
name: shared-nothing-stage
worker_selector:
  layer: stage
steps:
  - id: read_stage_dependency
    dependencies:
      - `+stageDependency+`
    action: file.read
    with:
      path: `+stageDependency+`
    output: CONTENT
  - id: call_leaf
    depends: [read_stage_dependency]
    action: dag.run
    with:
      dag: shared-nothing-leaf
`))
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "shared-nothing-leaf", []byte(`
name: shared-nothing-leaf
worker_selector:
  layer: leaf
steps:
  - id: read_leaf_dependency
    dependencies:
      - `+leafDependency+`
    action: file.read
    with:
      path: `+leafDependency+`
    output: CONTENT
`))
	require.NoError(t, os.WriteFile(filepath.Join(f.coord.Config.Paths.DAGsDir, stageDependency), []byte(stageContent), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(f.coord.Config.Paths.DAGsDir, leafDependency), []byte(leafContent), 0o600))

	f.workers = append(f.workers,
		f.setupWorkerMode("root-worker", map[string]string{"layer": "root"}, "", true, nil),
		f.setupWorkerMode("stage-worker", map[string]string{"layer": "stage"}, "", true, nil),
		f.setupWorkerMode("leaf-worker", map[string]string{"layer": "leaf"}, "", true, nil),
	)

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)

	rootStatus := f.waitForStatus(ir.Succeeded, executionStatusTimeout())
	require.Equal(t, "root-worker", rootStatus.WorkerID)
	rootCall := requireNodeByID(t, rootStatus, "call_stage")
	require.Len(t, rootCall.SubRuns, 1)

	rootRef := ir.NewDAGRunRef(rootStatus.Name, rootStatus.DAGRunID)
	stageStatus := readDistributedSubAttemptStatus(t, f, rootRef, rootCall.SubRuns[0].DAGRunID)
	require.Equal(t, ir.Succeeded, stageStatus.Status)
	require.Equal(t, "stage-worker", stageStatus.WorkerID)
	require.Equal(t, rootRef, stageStatus.Root)
	require.Equal(t, rootRef, stageStatus.Parent)
	require.Equal(t, stageContent, nodeOutputValue(t, requireNodeByID(t, *stageStatus, "read_stage_dependency"), "CONTENT"))

	stageCall := requireNodeByID(t, *stageStatus, "call_leaf")
	require.Len(t, stageCall.SubRuns, 1)
	leafStatus := readDistributedSubAttemptStatus(t, f, rootRef, stageCall.SubRuns[0].DAGRunID)
	require.Equal(t, ir.Succeeded, leafStatus.Status)
	require.Equal(t, "leaf-worker", leafStatus.WorkerID)
	require.Equal(t, rootRef, leafStatus.Root)
	require.Equal(t, ir.NewDAGRunRef(stageStatus.Name, stageStatus.DAGRunID), leafStatus.Parent)
	require.Equal(t, leafContent, nodeOutputValue(t, requireNodeByID(t, *leafStatus, "read_leaf_dependency"), "CONTENT"))
}

func TestSubDAG_DispatchedParentRunsInlineNamedChild(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
name: nested-inline-root
worker_selector:
  layer: root
steps:
  - id: call_parent
    action: dag.run
    with:
      dag: nested-inline-parent
`, withWorkerCount(0), withLogPersistence())
	defer f.cleanup()

	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "nested-inline-parent", []byte(`
name: nested-inline-parent
worker_selector:
  layer: parent
steps:
  - id: call_child
    action: dag.run
    with:
      dag: nested-inline-child
`))
	f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "nested-inline-child", []byte(`
name: nested-inline-child
steps:
  - id: complete
    run: echo inline child completed
`))

	f.workers = append(f.workers,
		f.setupWorkerMode("root-worker", map[string]string{"layer": "root"}, "", true, nil),
		f.setupWorkerMode("parent-worker", map[string]string{"layer": "parent"}, "", true, nil),
	)

	require.NoError(t, f.enqueue())
	f.waitForQueued()
	f.startScheduler(30 * time.Second)

	rootStatus := f.waitForStatus(ir.Succeeded, executionStatusTimeout())
	require.Equal(t, "root-worker", rootStatus.WorkerID)
	rootCall := requireNodeByID(t, rootStatus, "call_parent")
	require.Len(t, rootCall.SubRuns, 1)

	rootRef := ir.NewDAGRunRef(rootStatus.Name, rootStatus.DAGRunID)
	parentStatus := readDistributedSubAttemptStatus(t, f, rootRef, rootCall.SubRuns[0].DAGRunID)
	require.Equal(t, ir.Succeeded, parentStatus.Status)
	require.Equal(t, "parent-worker", parentStatus.WorkerID)
	parentCall := requireNodeByID(t, *parentStatus, "call_child")
	require.Len(t, parentCall.SubRuns, 1)

	childStatus := readDistributedSubAttemptStatus(t, f, rootRef, parentCall.SubRuns[0].DAGRunID)
	require.Equal(t, ir.Succeeded, childStatus.Status)
	require.Equal(t, "parent-worker", childStatus.WorkerID)
	require.Equal(t, ir.NewDAGRunRef(parentStatus.Name, parentStatus.DAGRunID), childStatus.Parent)
}

func TestSubDAG_DispatchedParentDefersSourceLessNamedChildDependencies(t *testing.T) {
	parallelUnlessWindows(t)

	const (
		childDependency = "nested-inline-child.txt"
		childContent    = "dependency packaged by the coordinator"
	)

	for name, childHeader := range map[string]string{
		"NameOfFile": "name: nested-dependency-child\n",
		// The run keeps the text of the call as its name, by which the
		// coordinator finds the file.
		"OwnName": "name: own-name\nworker_selector:\n  layer: parent\n",
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)

			f := newTestFixture(t, `
name: nested-dependency-root
worker_selector:
  layer: root
steps:
  - id: call_parent
    action: dag.run
    with:
      dag: nested-dependency-parent
`, withWorkerCount(0), withLogPersistence())
			defer f.cleanup()

			f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "nested-dependency-parent", []byte(`
name: nested-dependency-parent
worker_selector:
  layer: parent
steps:
  - id: call_child
    action: dag.run
    with:
      dag: nested-dependency-child
`))
			f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, "nested-dependency-child", []byte(childHeader+`
steps:
  - id: read_dependency
    dependencies:
      - `+childDependency+`
    action: file.read
    with:
      path: `+childDependency+`
    output: CONTENT
`))
			require.NoError(t, os.WriteFile(filepath.Join(f.coord.Config.Paths.DAGsDir, childDependency), []byte(childContent), 0o600))

			f.workers = append(f.workers,
				f.setupWorkerMode("root-worker", map[string]string{"layer": "root"}, "", true, nil),
				f.setupWorkerMode("parent-worker", map[string]string{"layer": "parent"}, "", true, nil),
			)

			require.NoError(t, f.enqueue())
			f.waitForQueued()
			f.startScheduler(30 * time.Second)

			rootStatus := f.waitForStatus(ir.Succeeded, executionStatusTimeout())
			rootCall := requireNodeByID(t, rootStatus, "call_parent")
			require.Len(t, rootCall.SubRuns, 1)

			rootRef := ir.NewDAGRunRef(rootStatus.Name, rootStatus.DAGRunID)
			parentStatus := readDistributedSubAttemptStatus(t, f, rootRef, rootCall.SubRuns[0].DAGRunID)
			parentCall := requireNodeByID(t, *parentStatus, "call_child")
			require.Len(t, parentCall.SubRuns, 1)

			childStatus := readDistributedSubAttemptStatus(t, f, rootRef, parentCall.SubRuns[0].DAGRunID)
			require.Equal(t, ir.Succeeded, childStatus.Status)
			require.Equal(t, "nested-dependency-child", childStatus.Name)
			require.Equal(t, ir.NewDAGRunRef(parentStatus.Name, parentStatus.DAGRunID), childStatus.Parent)
			require.Equal(t, childContent, nodeOutputValue(t, requireNodeByID(t, *childStatus, "read_dependency"), "CONTENT"))
		})
	}
}

func TestSubDAG_InSameFile(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("parentAndChildInSameYAMLFile", func(t *testing.T) {
		f := newTestFixture(t, `
steps:
  - action: dag.run
    with:
      dag: dotest
params:
  - URL: default_value
---
name: dotest
worker_selector:
  foo: bar
steps:
  - name: task
    run: echo "Sub-DAG executed"
`, withLabels(map[string]string{"foo": "bar"}))
		defer f.cleanup()

		f.startScheduler(30 * time.Second)

		require.NoError(t, f.start())

		status := f.waitForStatus(ir.Succeeded, 20*time.Second)

		require.Equal(t, ir.Succeeded, status.Status)
	})
}

func TestSubDAG_ParentWithInlineChildOnWorker(t *testing.T) {
	parallelUnlessWindows(t)

	t.Run("parentDispatchedToWorkerWithInlineSubDAG", func(t *testing.T) {
		// The parent DAG has a worker_selector so the entire multi-document
		// YAML is sent to the worker. The worker loads it with
		// WithName(task.Target), which previously overrode ALL document
		// names (including inline sub-DAGs), causing LocalDAGs lookup to
		// fail with "file does not exist".
		//
		// The inline child also has a worker_selector so it dispatches
		// through the coordinator because workers execute task payloads
		// without a local DAGRunRepository for subprocess-based sub-DAG execution.
		f := newTestFixture(t, `
worker_selector:
  test: "true"
steps:
  - name: call-child
    action: dag.run
    with:
      dag: inline-child
---
name: inline-child
worker_selector:
  test: "true"
steps:
  - name: task
    run: echo "inline child executed"
`)
		defer f.cleanup()

		require.NoError(t, f.enqueue())
		f.waitForQueued()
		f.startScheduler(30 * time.Second)

		status := f.waitForStatus(ir.Succeeded, 25*time.Second)

		require.Equal(t, ir.Succeeded, status.Status)
		f.assertAllNodesSucceeded(status)
	})
}

// The results that a child's DAG declares reach the parent and the outputs that
// the coordinator records of the child, whether the child runs in the process of
// its parent on a worker, which leaves the coordinator no definition of its DAG, or
// is dispatched to a worker of its own.
func TestSubDAG_ResultsOnWorker(t *testing.T) {
	parallelUnlessWindows(t)

	for name, childSelector := range map[string]string{
		"InParentProcess": "",
		"Dispatched":      "worker_selector:\n  type: test-worker\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newTestFixture(t, `
worker_selector:
  type: test-worker
steps:
  - id: child
    action: dag.run
    with:
      dag: counted
  - id: use
    depends: child
    run: echo '${child.outputs.total}'
    output: SEEN

---
name: counted
`+childSelector+`outputs:
  total: ${count.outputs.orders}
steps:
  - id: count
    run: printf 'orders=12\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: orders
`, withLabels(map[string]string{"type": "test-worker"}), withWorkerCount(2))
			defer f.cleanup()

			require.NoError(t, f.start())
			f.startScheduler(30 * time.Second)
			status := f.waitForStatus(ir.Succeeded, 30*time.Second)

			use := requireNodeByID(t, status, "use")
			require.NotNil(t, use.OutputValue)
			require.Equal(t, "12", *use.OutputValue)

			child := requireNodeByID(t, status, "child")
			require.Len(t, child.SubRuns, 1)
			attempt, err := f.coord.DAGRunRepository.FindSubAttempt(f.coord.Context, status.DAGRun(), child.SubRuns[0].DAGRunID)
			require.NoError(t, err)
			outputs, err := attempt.ReadOutputs(f.coord.Context)
			require.NoError(t, err)
			require.NotNil(t, outputs)
			require.Equal(t, map[string]string{"total": "12"}, outputs.Outputs)
		})
	}
}

func TestSubDAG_PassEnvDistributed(t *testing.T) {
	parallelUnlessWindows(t)

	readChildResult := func(t *testing.T, f *testFixture) string {
		t.Helper()
		parentStatus, err := f.latestStatus()
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, parentStatus.Status)
		require.Len(t, parentStatus.Nodes, 1)
		require.Len(t, parentStatus.Nodes[0].SubRuns, 1)

		subRunID := parentStatus.Nodes[0].SubRuns[0].DAGRunID
		subAttempt, err := f.coord.DAGRunRepository.FindSubAttempt(
			f.coord.Context,
			ir.NewDAGRunRef(parentStatus.Name, parentStatus.DAGRunID),
			subRunID,
		)
		require.NoError(t, err)

		childStatus, err := subAttempt.ReadStatus(f.coord.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, childStatus.Status)
		require.Len(t, childStatus.Nodes, 1)
		return nodeOutputValue(t, childStatus.Nodes[0], "RESULT")
	}

	t.Run("selective", func(t *testing.T) {
		parallelUnlessWindows(t)
		f := newTestFixture(t, `
env:
  - TODAY: "2026-03-05"
  - NOT_LISTED: not-requested
steps:
  - name: run-child
    action: dag.run
    with:
      dag: env-child
    pass_env: [TODAY, GH_USER]

---
name: env-child
worker_selector:
  type: test-worker
steps:
  - name: report
    run: echo "TODAY=${TODAY} GH=${GH_USER} NL=${NOT_LISTED}"
    output: RESULT
`, withLabels(map[string]string{"type": "test-worker"}))
		defer f.cleanup()

		agent := f.dagWrapper.Agent()
		agent.RunSuccess(t)

		require.Equal(t, "TODAY=2026-03-05 GH= NL=", readChildResult(t, f))
	})

	t.Run("all", func(t *testing.T) {
		parallelUnlessWindows(t)
		f := newTestFixture(t, `
env:
  - TODAY: "2026-03-05"
  - NOT_LISTED: not-requested
steps:
  - name: run-child
    action: dag.run
    with:
      dag: env-child
    pass_env: true

---
name: env-child
worker_selector:
  type: test-worker
steps:
  - name: report
    run: echo "TODAY=${TODAY} NL=${NOT_LISTED}"
    output: RESULT
`, withLabels(map[string]string{"type": "test-worker"}))
		defer f.cleanup()

		agent := f.dagWrapper.Agent()
		agent.RunSuccess(t)

		require.Equal(t, "TODAY=2026-03-05 NL=not-requested", readChildResult(t, f))
	})

	t.Run("defaultNoInheritance", func(t *testing.T) {
		parallelUnlessWindows(t)
		f := newTestFixture(t, `
env:
  - TODAY: "2026-03-05"
steps:
  - name: run-child
    action: dag.run
    with:
      dag: env-child

---
name: env-child
worker_selector:
  type: test-worker
steps:
  - name: report
    run: echo "TODAY=${TODAY}"
    output: RESULT
`, withLabels(map[string]string{"type": "test-worker"}))
		defer f.cleanup()

		agent := f.dagWrapper.Agent()
		agent.RunSuccess(t)

		require.Equal(t, "TODAY=", readChildResult(t, f))
	})

	t.Run("parallel", func(t *testing.T) {
		parallelUnlessWindows(t)
		f := newTestFixture(t, `
env:
  - TODAY: "2026-03-05"
steps:
  - name: run-children
    action: dag.run
    with:
      dag: env-child
      params: "ITEM_ID=${ITEM.id}"
    pass_env: [TODAY]
    parallel:
      items:
        - id: a
        - id: b

---
name: env-child
worker_selector:
  type: test-worker
params:
  - ITEM_ID
steps:
  - name: report
    run: echo "${ITEM_ID}:${TODAY}"
    output: RESULT
`, withLabels(map[string]string{"type": "test-worker"}))
		defer f.cleanup()

		agent := f.dagWrapper.Agent()
		agent.RunSuccess(t)

		parentStatus, err := f.latestStatus()
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, parentStatus.Status)
		require.Len(t, parentStatus.Nodes, 1)
		require.Len(t, parentStatus.Nodes[0].SubRuns, 2)

		rootRef := ir.NewDAGRunRef(parentStatus.Name, parentStatus.DAGRunID)
		results := map[string]string{}
		for _, sub := range parentStatus.Nodes[0].SubRuns {
			childStatus := readDistributedSubAttemptStatus(t, f, rootRef, sub.DAGRunID)
			require.Equal(t, ir.Succeeded, childStatus.Status)
			result := nodeOutputValue(t, childStatus.Nodes[0], "RESULT")
			results[strings.Split(result, ":")[0]] = result
		}
		require.Equal(t, "a:2026-03-05", results["a"])
		require.Equal(t, "b:2026-03-05", results["b"])
	})
}

// A child whose name holds a reference runs in its parent's process on the
// worker, as a child named as written does, also below a child named as
// written.
func TestSubDAG_ReferenceNamedChildOnWorker(t *testing.T) {
	t.Parallel()

	const leaf = `
name: ref-leaf-prod
steps:
  - id: note
    action: log.write
    with:
      message: leaf ran
`
	tests := []struct {
		name string
		root string
		// files are the DAG files the run reads, by name.
		files map[string]string
		// path holds the IDs of the steps that run each child down to the
		// leaf.
		path []string
	}{
		{
			name: "child",
			root: `
params:
  - env: prod
worker_selector:
  test: "true"
steps:
  - id: call_leaf
    action: dag.run
    with:
      dag: ref-leaf-${params.env}
`,
			files: map[string]string{"ref-leaf-prod": leaf},
			path:  []string{"call_leaf"},
		},
		{
			name: "grandchild",
			root: `
worker_selector:
  test: "true"
steps:
  - id: call_mid
    action: dag.run
    with:
      dag: ref-mid
`,
			files: map[string]string{
				"ref-mid": `
name: ref-mid
params:
  - env: prod
steps:
  - id: call_leaf
    action: dag.run
    with:
      dag: ref-leaf-${params.env}
`,
				"ref-leaf-prod": leaf,
			},
			path: []string{"call_mid", "call_leaf"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			f := newTestFixture(t, tt.root)
			for name, yaml := range tt.files {
				f.coord.CreateDAGFile(t, f.coord.Config.Paths.DAGsDir, name, []byte(yaml))
			}

			_, err := f.dispatchDirect()
			require.NoError(t, err)
			status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
			require.Equal(t, ir.Succeeded, status.Status, status.Error)
			f.assertWorkerID(status, "worker-1")

			rootRef := ir.NewDAGRunRef(status.Name, status.DAGRunID)
			current := &status
			for _, stepID := range tt.path {
				call := requireNodeByID(t, *current, stepID)
				require.Len(t, call.SubRuns, 1)
				current = readDistributedSubAttemptStatus(t, f, rootRef, call.SubRuns[0].DAGRunID)
				require.Equal(t, ir.Succeeded, current.Status)
			}
			require.Equal(t, "ref-leaf-prod", current.Name)
		})
	}
}

// A child file runs in its parent's process on a worker without the DAG files,
// however the parent spells it. The run goes by the text of the call.
func TestSubDAG_ChildNameOnIsolatedWorker(t *testing.T) {
	t.Parallel()

	const steps = "steps:\n  - id: note\n    action: log.write\n    with: {message: child ran}\n"
	for name, tt := range map[string]struct {
		dag  string
		file string
		yaml string
		want string
	}{
		"OwnName":   {dag: "child-file", file: "child-file", yaml: "name: own-name\n" + steps, want: "child-file"},
		"Extension": {dag: "child-file.yaml", file: "child-file", yaml: steps, want: "child-file.yaml"},
		// A path is no DAG name, so the file names the run.
		"Directory":        {dag: "team/child-file", file: "team/child-file", yaml: steps, want: "child-file"},
		"DirectoryOwnName": {dag: "team/child-file", file: "team/child-file", yaml: "name: own-name\n" + steps, want: "own-name"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
steps:
  - id: call_child
    action: dag.run
    with:
      dag: %s
`, tt.dag), withIsolatedWorker())
			dagsDir := f.coord.Config.Paths.DAGsDir
			require.NoError(t, os.MkdirAll(filepath.Join(dagsDir, filepath.Dir(tt.file)), 0o750))
			f.coord.CreateDAGFile(t, dagsDir, tt.file, []byte(tt.yaml))

			_, err := f.dispatchDirect()
			require.NoError(t, err)
			status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
			require.Equal(t, ir.Succeeded, status.Status, status.Error)

			call := requireNodeByID(t, status, "call_child")
			require.Len(t, call.SubRuns, 1)
			child := readDistributedSubAttemptStatus(t, f, ir.NewDAGRunRef(status.Name, status.DAGRunID), call.SubRuns[0].DAGRunID)
			require.Equal(t, ir.Succeeded, child.Status)
			require.Equal(t, tt.want, child.Name)
		})
	}
}

// A call step that retries runs its child again while the parent goes on in the
// same attempt. Each execution of the child, and of a child of that child, is
// an attempt of its own on the coordinator, which goes on from the failed step
// and leaves the logs of the one before it.
func TestSubDAG_RetriedInRunningParent(t *testing.T) {
	parallelUnlessWindows(t)
	if runtime.GOOS == "windows" {
		t.Skip("the steps are POSIX shell scripts")
	}

	dir := t.TempDir()
	f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
steps:
  - id: call
    action: dag.run
    with:
      dag: child
    retry_policy:
      limit: 1
      interval_sec: 1
---
name: child
steps:
  - id: build
    run: echo run >> %[2]q; echo "build $(grep -c run %[2]q)"
  - id: nested
    depends: build
    action: dag.run
    with:
      dag: grandchild
---
name: grandchild
steps:
  - id: deploy
    run: |
      echo run >> %[1]q
      echo "deploy $(grep -c run %[1]q)"
      [ "$(grep -c run %[1]q)" -gt 1 ]
`, filepath.Join(dir, "deploys"), filepath.Join(dir, "builds")), withIsolatedWorker(), withLogPersistence())

	_, err := f.dispatchDirect()
	require.NoError(t, err)
	status := f.waitForStatusIn([]ir.Status{ir.Succeeded, ir.Failed}, executionStatusTimeout())
	require.Equal(t, ir.Succeeded, status.Status, status.Error)

	root := ir.NewDAGRunRef(status.Name, status.DAGRunID)
	child := readDistributedSubAttemptStatus(t, f, root, requireNodeByID(t, status, "call").SubRuns[0].DAGRunID)
	require.Equal(t, ir.Succeeded, child.Status)
	require.Equal(t, "build 1\n", getLogContent(t, requireNodeByID(t, *child, "build").Stdout))
	nested := readDistributedSubAttemptStatus(t, f, root, requireNodeByID(t, *child, "nested").SubRuns[0].DAGRunID)
	require.Equal(t, ir.Succeeded, nested.Status)
	require.Equal(t, "deploy 2\n", getLogContent(t, requireNodeByID(t, *nested, "deploy").Stdout))

	var logs []string
	for _, path := range findLogFiles(t, f.logDir(), status.Name, status.DAGRunID, "deploy", "stdout") {
		logs = append(logs, getLogContent(t, path))
	}
	require.ElementsMatch(t, []string{"deploy 1\n", "deploy 2\n"}, logs)
}

// Two items of a foreach step that call one DAG with the same params each get
// a child run of their own.
func TestSubDAG_ForeachItemsCallSameDAG(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
steps:
  - id: each
    foreach:
      items: [a, b]
      steps:
        - id: call
          action: dag.run
          with:
            dag: child
      collect:
        run: ${call.outputs.run}
---
name: child
worker_selector:
  type: test-worker
steps:
  - id: report
    action: outputs.write
    with:
      values:
        run: ${context.run.id}
`, withLabels(map[string]string{"type": "test-worker"}))

	f.dagWrapper.Agent().RunSuccess(t)
	status, err := f.latestStatus()
	require.NoError(t, err)

	raw, err := os.ReadFile(requireNodeByID(t, status, "each").Stdout)
	require.NoError(t, err)
	var aggregate struct {
		Outputs []struct {
			Run string `json:"run"`
		} `json:"outputs"`
	}
	require.NoError(t, json.Unmarshal(raw, &aggregate))
	require.Len(t, aggregate.Outputs, 2)
	require.NotEmpty(t, aggregate.Outputs[0].Run)
	require.NotEqual(t, aggregate.Outputs[0].Run, aggregate.Outputs[1].Run)
}

// A child run sees nothing of the foreach step that calls it but what pass_env
// names, in the parent's process as on a worker.
func TestSubDAG_ForeachScopeStaysOutOfChild(t *testing.T) {
	parallelUnlessWindows(t)

	for name, tc := range map[string]struct{ selector, workerID string }{
		"inProcess": {workerID: "local"},
		"onWorker":  {selector: "worker_selector:\n  type: test-worker\n", workerID: "worker-1"},
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)

			f := newTestFixture(t, `
steps:
  - id: plan
    run: echo hello
    output: GREETING
  - id: each
    depends: [plan]
    env:
      - REGION: eu
    foreach:
      items: [a]
      steps:
        - id: call
          action: dag.run
          with:
            dag: child
        - id: call_with_region
          action: dag.run
          with:
            dag: child
          pass_env: [REGION]
      collect:
        call: ${call.outputs.run}
        call_with_region: ${call_with_region.outputs.run}
---
name: child
`+tc.selector+`
steps:
  - id: report
    action: outputs.write
    with:
      values:
        run: ${context.run.id}
        region: ${REGION}
        greeting: ${GREETING}
        item: ${foreach.item}
`, withLabels(map[string]string{"type": "test-worker"}))

			f.dagWrapper.Agent().RunSuccess(t)
			status, err := f.latestStatus()
			require.NoError(t, err)
			raw, err := os.ReadFile(requireNodeByID(t, status, "each").Stdout)
			require.NoError(t, err)
			var aggregate struct {
				Outputs []map[string]string `json:"outputs"`
			}
			require.NoError(t, json.Unmarshal(raw, &aggregate))
			require.Len(t, aggregate.Outputs, 1)

			for step, region := range map[string]string{"call": "${REGION}", "call_with_region": "eu"} {
				runID := aggregate.Outputs[0][step]
				attempt, err := f.coord.DAGRunRepository.FindSubAttempt(f.coord.Context, status.DAGRun(), runID)
				require.NoError(t, err)
				child, err := attempt.ReadStatus(f.coord.Context)
				require.NoError(t, err)
				assert.Equal(t, tc.workerID, child.WorkerID, step)
				seen := requireNodeByID(t, *child, "report").OutputsValue
				require.NotNil(t, seen)
				assert.JSONEq(t, fmt.Sprintf(
					`{"run": %q, "region": %q, "greeting": "${GREETING}", "item": "${foreach.item}"}`, runID, region,
				), *seen, step)
			}
		})
	}
}
