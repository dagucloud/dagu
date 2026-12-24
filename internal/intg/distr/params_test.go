// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package distr_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParams_DistributedSubDAGInlineDefsSuccess(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
steps:
  - name: invoke-child
    action: dag.run
    with:
      dag: worker-inline-child
      params: "region=us-west-2 count=5 debug=true"

---
name: worker-inline-child
worker_selector:
  type: test-worker
params:
  - name: region
    type: string
    enum: [us-east-1, us-west-2]
    required: true
  - name: count
    type: integer
    minimum: 1
    maximum: 10
    required: true
  - name: debug
    type: boolean
    required: true
steps:
  - name: shell-values
    run: echo "region=$region count=$count debug=$debug"
    output: SHELL_VALUES
  - name: params-json
    run: printenv DAG_PARAMS_JSON
    output: PARAMS_JSON
`, withLabels(map[string]string{"type": "test-worker"}))

	agent := f.dagWrapper.Agent()
	agent.RunSuccess(t)
	f.dagWrapper.AssertLatestStatus(t, ir.Succeeded)

	rootStatus, err := f.latestStatus()
	require.NoError(t, err)
	require.Len(t, rootStatus.Nodes, 1)
	require.Len(t, rootStatus.Nodes[0].SubRuns, 1)

	rootRef := ir.NewDAGRunRef(rootStatus.Name, rootStatus.DAGRunID)
	subRunID := rootStatus.Nodes[0].SubRuns[0].DAGRunID
	subStatus := readDistributedSubAttemptStatus(t, f, rootRef, subRunID)

	require.Equal(t, ir.Succeeded, subStatus.Status)
	assert.Equal(t, []string{"region=us-west-2", "count=5", "debug=true"}, subStatus.ParamsList)
	require.Len(t, subStatus.Nodes, 2)
	assert.Equal(t, "region=us-west-2 count=5 debug=true", nodeOutputValue(t, subStatus.Nodes[0], "SHELL_VALUES"))
	assert.JSONEq(t, `{"region":"us-west-2","count":"5","debug":"true"}`, nodeOutputValue(t, subStatus.Nodes[1], "PARAMS_JSON"))
}

func TestParams_DistributedSubDAGInlineDefsFailure(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
steps:
  - name: invoke-child
    action: dag.run
    with:
      dag: worker-inline-child
      params: "region=us-west-2 count=abc"

---
name: worker-inline-child
worker_selector:
  type: test-worker
params:
  - name: region
    type: string
    enum: [us-east-1, us-west-2]
    required: true
  - name: count
    type: integer
    minimum: 1
    maximum: 10
    required: true
steps:
  - name: shell-values
    run: echo "region=$region count=$count"
    output: SHELL_VALUES
`, withLabels(map[string]string{"type": "test-worker"}))

	agent := f.dagWrapper.Agent()
	err := agent.Run(agent.Context)
	require.Error(t, err)

	f.dagWrapper.AssertLatestStatus(t, ir.Failed)

	rootStatus, statusErr := f.latestStatus()
	require.NoError(t, statusErr)
	require.Equal(t, ir.Failed, rootStatus.Status)
	require.Len(t, rootStatus.Nodes, 1)
	require.Equal(t, ir.NodeFailed, rootStatus.Nodes[0].Status)
	require.True(t, statusErrorsContain(rootStatus.Errors(), "count"), "expected parent status errors to mention count")
}

// A dag.run step that passes no params must still enforce the child's
// required params on the worker. The child has no worker_selector so the
// parent dispatches it without resolving its params first.
func TestParams_DistributedSubDAGRequiredMissing(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
steps:
  - name: invoke-child
    action: dag.run
    with:
      dag: worker-required-child

---
name: worker-required-child
params:
  - name: region
    type: string
    required: true
steps:
  - name: should-not-run
    run: echo "region=$region"
`, withConfigMutator(func(c *config.Config) {
		c.DefaultExecMode = config.ExecutionModeDistributed
	}))

	agent := f.dagWrapper.Agent()
	err := agent.Run(agent.Context)
	require.Error(t, err)

	f.dagWrapper.AssertLatestStatus(t, ir.Failed)

	rootStatus, statusErr := f.latestStatus()
	require.NoError(t, statusErr)
	require.Len(t, rootStatus.Nodes, 1)
	require.Equal(t, ir.NodeFailed, rootStatus.Nodes[0].Status)
	require.Len(t, rootStatus.Nodes[0].SubRuns, 1)

	rootRef := ir.NewDAGRunRef(rootStatus.Name, rootStatus.DAGRunID)
	subStatus := readDistributedSubAttemptStatus(t, f, rootRef, rootStatus.Nodes[0].SubRuns[0].DAGRunID)
	require.Equal(t, ir.Failed, subStatus.Status)
	assert.Contains(t, subStatus.Error, "region")
	assert.Empty(t, subStatus.Nodes)
}

func TestParams_DistributedQueuedRunRuntimeParams(t *testing.T) {
	parallelUnlessWindows(t)

	f := newTestFixture(t, `
name: queued-runtime-params
worker_selector:
  test: "true"
params:
  - name: content_hash
    type: string
    required: true
steps:
  - name: shell-value
    run: echo "content_hash=$content_hash"
    output: SHELL_VALUE
  - name: params-json
    run: printenv DAG_PARAMS_JSON
    output: PARAMS_JSON
`)
	defer f.cleanup()

	require.NoError(t, f.enqueueWithParams("content_hash=sha256:abc123"))
	f.waitForQueued()

	queuedStatus, err := f.latestStatus()
	require.NoError(t, err)
	require.Equal(t, ir.Queued, queuedStatus.Status)
	require.Equal(t, []string{"content_hash=sha256:abc123"}, queuedStatus.ParamsList)

	f.startScheduler(30 * time.Second)
	status := f.waitForStatus(ir.Succeeded, executionStatusTimeout())

	require.Equal(t, []string{"content_hash=sha256:abc123"}, status.ParamsList)
	require.Len(t, status.Nodes, 2)
	assert.Equal(t, "content_hash=sha256:abc123", nodeOutputValue(t, status.Nodes[0], "SHELL_VALUE"))
	assert.JSONEq(t, `{"content_hash":"sha256:abc123"}`, nodeOutputValue(t, status.Nodes[1], "PARAMS_JSON"))
}

// The worker evaluates a param's eval once, whatever starts the run: the
// command that starts or queues it, the scheduler, and the coordinator run no
// eval. Each eval records the process that ran it. The worker and coordinator
// share the process of the test.
func TestParams_DistributedEvalRunsOnceOnTheWorker(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX command snippets")
	}
	t.Parallel()

	for _, tt := range []struct {
		name    string
		trigger func(t *testing.T, f *testFixture)
		queued  bool
	}{
		{name: "Start", trigger: func(t *testing.T, f *testFixture) { require.NoError(t, f.start()) }},
		{name: "Enqueue", trigger: func(t *testing.T, f *testFixture) { require.NoError(t, f.enqueue()) }, queued: true},
		{name: "Catchup", trigger: func(t *testing.T, f *testFixture) {
			_, err := f.enqueueCatchup(time.Now())
			require.NoError(t, err)
		}, queued: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			evals := filepath.Join(t.TempDir(), "evals")
			f := newTestFixture(t, fmt.Sprintf(`
worker_selector:
  test: "true"
params:
  - name: region
    default: eu
  - name: stamp
    eval: '$(echo $PPID >> "%s"; echo ${params.region}-stamp)'
env:
  - STAMP: ${params.stamp}
steps:
  - name: show
    run: echo "$STAMP"
    output: SHOWN
`, evals), withCoordinatorEnabled())
			defer f.cleanup()

			tt.trigger(t, f)
			if tt.queued {
				f.waitForQueued()
				queued, err := f.latestStatus()
				require.NoError(t, err)
				assert.Equal(t, []string{"region=eu"}, queued.ParamsList)
				assert.NoFileExists(t, evals)
				f.startScheduler(30 * time.Second)
			}

			f.waitForStatus(ir.Succeeded, executionStatusTimeout())
			status := f.requireRanOn(ir.Succeeded, "worker-1")
			assert.Equal(t, []string{"region=eu", "stamp=eu-stamp"}, status.ParamsList)
			assert.Equal(t, "eu-stamp", nodeOutputValue(t, status.Nodes[0], "SHOWN"))
			ran, err := os.ReadFile(evals)
			require.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("%d\n", os.Getpid()), string(ran))
		})
	}
}

func readDistributedSubAttemptStatus(t *testing.T, f *testFixture, rootRef ir.DAGRunRef, subRunID string) *ir.DAGRunStatus {
	t.Helper()

	attempt, err := f.coord.DAGRunRepository.FindSubAttempt(f.coord.Context, rootRef, subRunID)
	require.NoError(t, err)

	status, err := attempt.ReadStatus(f.coord.Context)
	require.NoError(t, err)

	return status
}

func nodeOutputValue(t *testing.T, node *ir.Node, key string) string {
	t.Helper()

	require.NotNil(t, node.OutputVariables, "node %s should have output variables", node.Step.Name)
	value, ok := node.OutputVariables.Load(key)
	require.True(t, ok, "node %s should expose output %s", node.Step.Name, key)

	raw := fmt.Sprint(value)
	require.NotEmpty(t, raw, "node %s output %s should not be empty", node.Step.Name, key)
	if after, ok0 := strings.CutPrefix(raw, key+"="); ok0 {
		return after
	}
	return raw
}

func statusErrorsContain(errs []error, needle string) bool {
	for _, err := range errs {
		if strings.Contains(err.Error(), needle) {
			return true
		}
	}
	return false
}

// A run that its worker cannot load or set up ends before its first step. A
// retry of it runs with the params that the run was given, not with the
// defaults.
func TestParams_RetryAfterFailedStart(t *testing.T) {
	const definition = `
worker_selector:
  start: fails
params:
  - name: DIR
    default: /srv
steps:
  - run: echo
`
	for name, tc := range map[string]struct {
		definition string
		// onTask changes the task that the worker received.
		onTask  func(context.Context, *coordinatorv1.Task) bool
		wantErr string
	}{
		"Load": {
			definition: definition,
			onTask: func(_ context.Context, task *coordinatorv1.Task) bool {
				task.Definition = "steps: ["
				return false
			},
			wantErr: "failed to load DAG",
		},
		"Setup": {
			definition: definition + fmt.Sprintf(`
tools:
  registry: {type: local, path: %q}
  packages:
    - {package: example/tool, version: v1.0.0, commands: [tool]}
`, filepath.Join(t.TempDir(), "missing.yaml")),
			wantErr: "prepare DAG tools",
		},
	} {
		t.Run(name, func(t *testing.T) {
			parallelUnlessWindows(t)

			f := newTestFixture(t, tc.definition, withCoordinatorEnabled())
			f.workers = append(f.workers, f.setupWorkerWithAfterAckHook("failing-worker", map[string]string{"start": "fails"}, "", tc.onTask))
			builder := launcher.NewSubCmdBuilder(f.coord.Config)

			require.Error(t, f.runCommand(asUser(builder.Start(f.dagWrapper.DAG, launcher.StartOptions{Quiet: true, Params: `DIR="/tmp/a b"`}))))
			first, err := f.latestStatus()
			require.NoError(t, err)
			require.Contains(t, first.Error, tc.wantErr)

			// The retry fails the same way, so its status names the params it got.
			require.Error(t, f.runCommand(asUser(builder.Retry(f.dagWrapper.DAG, launcher.RetryOptions{DAGRunID: first.DAGRunID}))))
			retried, err := f.latestStatus()
			require.NoError(t, err)
			require.NotEqual(t, first.AttemptID, retried.AttemptID)
			assert.Equal(t, "DIR=/tmp/a b", retried.Params)
			assert.Equal(t, []string{"DIR=/tmp/a b"}, retried.ParamsList)
		})
	}
}
