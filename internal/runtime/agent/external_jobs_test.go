// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/ir"
	dagRuntime "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

type childHistoryDelivery struct {
	dir string
	err error
}

func (*childHistoryDelivery) Finalize(context.Context, string, string) error { return nil }

func (d *childHistoryDelivery) FinalizeForeachHistory(_ context.Context, _, dir string) error {
	d.dir = dir
	return d.err
}

func TestStagedChildForeachHistory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	for _, uploadErr := range []error{nil, errors.New("archive unavailable")} {
		name := "delivered"
		if uploadErr != nil {
			name = "retained"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			th := test.Setup(t)
			dag := th.DAG(t, `steps:
  - id: each
    foreach:
      items: [one]
      steps:
        - id: body
          external_jobs: true
          run: printf '%s\n' '{"provider":"batch","id":"job","status":"done"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
`)
			require.NoError(t, os.MkdirAll(th.Config.Paths.LogDir, 0o750))
			previous := filepath.Join(th.Config.Paths.LogDir, "previous-run.log")
			require.NoError(t, os.WriteFile(previous, []byte("previous"), 0o600))
			delivery := &childHistoryDelivery{err: uploadErr}
			run := dag.Agent(test.WithAgentOptions(agent.Options{StageStepLogs: true, ArtifactFinalizer: delivery}))
			err := run.Run(th.Context)
			require.NotEmpty(t, delivery.dir)
			require.NotEqual(t, th.Config.Paths.LogDir, filepath.Dir(delivery.dir))
			if uploadErr == nil {
				require.NoError(t, err)
				require.NoDirExists(t, delivery.dir)
			} else {
				require.ErrorIs(t, err, dagRuntime.ErrForeachHistoryDelivery)
				items, err := filepath.Glob(filepath.Join(delivery.dir, "foreach", "each", "executions", "*", "0", "status.json"))
				require.NoError(t, err)
				require.Len(t, items, 1)
				record, err := os.ReadFile(items[0])
				require.NoError(t, err)
				require.Contains(t, string(record), `"id":"job"`)
			}
			require.FileExists(t, previous)
			status := run.Status(th.Context)
			attempt, err := th.DAGRunRepository.FindAttempt(th.Context, status.DAGRun())
			require.NoError(t, err)
			stored, err := attempt.ReadStatus(th.Context)
			require.NoError(t, err)
			require.Equal(t, stored.Status, status.Status)
			require.Equal(t, stored.Error, status.Error)
		})
	}
}

type selectiveHistoryFailure map[string]bool

func (selectiveHistoryFailure) Finalize(context.Context, string, string) error { return nil }

func (failed selectiveHistoryFailure) FinalizeForeachHistory(_ context.Context, _, dir string) error {
	pattern := filepath.Join(logpath.ForeachStepDir(dir, "each", nil), "executions", "*", "0", logpath.ForeachItemStatusFile)
	records, err := filepath.Glob(pattern)
	if err != nil || len(records) != 1 {
		return fmt.Errorf("expected a foreach item record in %s", dir)
	}
	data, err := os.ReadFile(records[0])
	if err != nil {
		return err
	}
	var item ir.ForeachItemStatus
	if err := json.Unmarshal(data, &item); err != nil {
		return err
	}
	if len(item.Steps) != 1 || len(item.Steps[0].ExternalJobs) != 1 {
		return errors.New("expected one external job")
	}
	if failed[item.Steps[0].ExternalJobs[0].ID] {
		return errors.New("archive unavailable")
	}
	return nil
}

func TestChildHistoryFailurePropagates(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()
	for _, tc := range []struct {
		name      string
		fanout    bool
		allow     bool
		failures  selectiveHistoryFailure
		successes int
	}{
		{name: "single", failures: selectiveHistoryFailure{"first": true}},
		{name: "all fail", fanout: true, failures: selectiveHistoryFailure{"first": true, "second": true}},
		{name: "mixed", fanout: true, failures: selectiveHistoryFailure{"first": true}, successes: 1},
		{name: "allow failure", fanout: true, allow: true, failures: selectiveHistoryFailure{"first": true}, successes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			th := test.Setup(t)
			th.CreateDAGFile(t, th.Config.Paths.DAGsDir, "recording-child", []byte(`
params:
  - VALUE: first
steps:
  - id: emit
    run: printf '%s' "$VALUE"
    output: RESULT
  - id: each
    depends: [emit]
    foreach:
      items: [one]
      steps:
        - id: body
          external_jobs: true
          run: |
            printf '{"provider":"batch","id":"%s","status":"done"}\n' "$VALUE" >> "$DAGU_EXTERNAL_JOBS_FILE"
`))
			downstream := filepath.Join(t.TempDir(), "downstream")
			param := "first"
			options := ""
			if tc.fanout {
				param = "${ITEM}"
				options = `    parallel:
      max_concurrent: 2
      items: [first, second]
`
			}
			consume := "touch " + test.PosixQuote(downstream)
			if tc.allow {
				options += "    continue_on: failed\n"
				consume = `printf '%s\n' '${call.outputs}' > ` + test.PosixQuote(downstream)
			}
			parent := th.DAG(t, `
steps:
  - id: call
    action: dag.run
    with:
      dag: recording-child
      params:
        VALUE: `+param+"\n"+options+`  - id: downstream
    depends: [call]
    run: |
      `+consume+"\n")
			runner := coordinator.NewSubWorkflowRunnerFactory(coordinator.SubWorkflowRunnerConfig{
				DAGRunMgr:         th.DAGRunMgr,
				DAGRepository:     th.DAGRepository,
				DAGRunRepository:  th.DAGRunRepository,
				DAGRunLogDir:      th.Config.Paths.LogDir,
				ArtifactFinalizer: tc.failures,
				LocalOnly:         true,
			})
			run := parent.Agent(test.WithAgentOptions(agent.Options{SubWorkflowRunnerFactory: runner}))
			require.Error(t, run.Run(th.Context))
			parentStatus := run.Status(th.Context)
			call := parentStatus.Nodes[0]
			require.Equal(t, ir.NodeFailed, call.Status)
			if tc.allow {
				require.Equal(t, ir.PartiallySucceeded, parentStatus.Status)
				require.Equal(t, ir.NodeSucceeded, parentStatus.Nodes[1].Status)
				contents, err := os.ReadFile(downstream)
				require.NoError(t, err)
				require.JSONEq(t, `[{"RESULT":"second"}]`, string(contents))
			} else {
				require.Equal(t, ir.Failed, parentStatus.Status)
				require.Equal(t, ir.NodeAborted, parentStatus.Nodes[1].Status)
				require.NoFileExists(t, downstream)
			}

			numChildren := len(tc.failures) + tc.successes
			require.Len(t, call.SubRuns, numChildren)
			out, err := os.ReadFile(call.Stdout)
			require.NoError(t, err)
			if !tc.fanout {
				require.Contains(t, string(out), `"status": "failed"`)
			} else {
				var aggregate struct {
					Summary struct{ Total, Succeeded, Failed int }
					Outputs []map[string]string
					Results []struct{ Status string }
				}
				require.NoError(t, json.Unmarshal(out, &aggregate))
				require.Equal(t, numChildren, aggregate.Summary.Total)
				require.Equal(t, tc.successes, aggregate.Summary.Succeeded)
				require.Equal(t, len(tc.failures), aggregate.Summary.Failed)
				require.Len(t, aggregate.Results, numChildren)
				require.Equal(t, "failed", aggregate.Results[0].Status)
				if tc.successes == 1 {
					require.Equal(t, "succeeded", aggregate.Results[1].Status)
					require.Equal(t, []map[string]string{{"RESULT": "second"}}, aggregate.Outputs)
				} else {
					require.Empty(t, aggregate.Outputs)
					require.Equal(t, "failed", aggregate.Results[1].Status)
				}
			}
			var failed int
			for _, subRun := range call.SubRuns {
				attempt, err := th.DAGRunRepository.FindSubAttempt(th.Context, parentStatus.DAGRun(), subRun.DAGRunID)
				require.NoError(t, err)
				childStatus, err := attempt.ReadStatus(th.Context)
				require.NoError(t, err)
				if childStatus.Status == ir.Failed {
					failed++
					require.Contains(t, childStatus.Error, "foreach history delivery failed")
				} else {
					require.Equal(t, ir.Succeeded, childStatus.Status)
				}
				require.Equal(t, ir.NodeSucceeded, childStatus.Nodes[1].Status)
			}
			require.Equal(t, len(tc.failures), failed)
		})
	}
}

func TestExternalJobsDuringExecutionAndRetry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()
	th := test.Setup(t)
	gate := filepath.Join(t.TempDir(), "continue")
	marker := filepath.Join(t.TempDir(), "retried")
	dag := th.DAG(t, `type: graph
steps:
  - id: submit
    external_jobs: true
    retry_policy:
      limit: 1
      interval_sec: 0
    run: |
      test -n "$DAGU_EXTERNAL_JOBS_FILE"
      printf '%s\n' '{"provider":"batch","id":"shared","status":"running"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
      printf '%s\n' '{"provider":"batch","id":"a","status":"queued"}' >> "$DAGU_EXTERNAL_JOBS_FILE" &
      printf '%s\n' '{"provider":"batch","id":"b","status":"queued"}' >> "$DAGU_EXTERNAL_JOBS_FILE" &
      wait
      while [ ! -f `+test.PosixQuote(gate)+` ]; do sleep 0.05; done
      if [ ! -f `+test.PosixQuote(marker)+` ]; then
        touch `+test.PosixQuote(marker)+`
        exit 1
      fi
      printf '%s\n' '{"provider":"batch","id":"shared","status":"done","url":"https://jobs.example.test/jobs/shared"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
  - id: other
    external_jobs: true
    run: |
      printf '%s\n' '{"provider":"batch","id":"shared","status":"other","url":"https://jobs.example.test/jobs/shared?token=private"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
      exit 0
`)
	ctx, cancel := context.WithCancel(th.Context)
	runRef := ir.NewDAGRunRef(dag.Name, "external-jobs")
	run := dag.Agent(test.WithDAGRunID(runRef.ID))
	finished := make(chan error, 1)
	go func() { finished <- run.Run(ctx) }()
	t.Cleanup(func() {
		_ = os.WriteFile(gate, nil, 0o600)
		cancel()
		// Let Dagu finish its write before the fixture's directories disappear.
		<-finished
	})

	require.Eventually(t, func() bool {
		attempt, err := th.DAGRunRepository.FindAttempt(ctx, runRef)
		if err != nil {
			return false
		}
		live, err := attempt.ReadStatus(ctx)
		if err != nil {
			return false
		}
		node, err := live.NodeByName("submit")
		return err == nil && node.Status == ir.NodeRunning && len(node.ExternalJobs) == 3
	}, 20*time.Second, 50*time.Millisecond)
	require.NoError(t, os.WriteFile(gate, nil, 0o600))

	select {
	case err := <-finished:
		close(finished)
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("external job fixture did not finish")
	}
	attempt, err := th.DAGRunRepository.FindAttempt(ctx, runRef)
	require.NoError(t, err)
	stored, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	submit, err := stored.NodeByName("submit")
	require.NoError(t, err)
	require.Len(t, submit.ExternalJobs, 6)
	first, retry := submit.ExternalJobs[0], submit.ExternalJobs[3]
	require.Equal(t, "shared", first.ID)
	require.Equal(t, first.ID, retry.ID)
	require.Equal(t, "running", first.Status)
	require.Equal(t, "done", retry.Status)
	require.Equal(t, stored.AttemptID, first.RunAttemptID)
	require.Equal(t, first.RunAttemptID, retry.RunAttemptID)
	require.Equal(t, 0, first.RetryCount)
	require.Equal(t, 1, retry.RetryCount)
	require.NotEqual(t, first.ExecutionID, retry.ExecutionID)
	other, err := stored.NodeByName("other")
	require.NoError(t, err)
	require.Len(t, other.ExternalJobs, 1)
	require.Equal(t, "other", other.ExternalJobs[0].Status)
	require.Empty(t, other.ExternalJobs[0].URL)

	manual := dag.Agent(test.WithAgentOptions(agent.Options{RetryTarget: stored, StepRetry: "submit"}))
	manual.RunSuccess(t)
	current := manual.Status(ctx)
	submit, err = current.NodeByName("submit")
	require.NoError(t, err)
	require.Len(t, submit.ExternalJobs, 9)
	require.Equal(t, first, submit.ExternalJobs[0])
	require.Equal(t, current.AttemptID, submit.ExternalJobs[6].RunAttemptID)
	require.NotEqual(t, stored.AttemptID, current.AttemptID)
	require.NotEqual(t, retry.ExecutionID, submit.ExternalJobs[6].ExecutionID)
	require.Equal(t, retry.RetryCount, submit.ExternalJobs[6].RetryCount)
}

func TestExternalJobsPersistBeforeRetryBackoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()
	th := test.Setup(t)
	gate := filepath.Join(t.TempDir(), "continue")
	dag := th.DAG(t, `steps:
  - id: submit
    external_jobs: true
    retry_policy:
      limit: 1
      interval_sec: 60
    run: |
      printf '%s\n' '{"provider":"batch","id":"job","status":"running"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
      while [ ! -f `+test.PosixQuote(gate)+` ]; do sleep 0.05; done
      printf '%s\n' '{"provider":"batch","id":"job","status":"failed"}' >> "$DAGU_EXTERNAL_JOBS_FILE"
      exit 1
`)
	ctx, cancel := context.WithCancel(th.Context)
	runRef := ir.NewDAGRunRef(dag.Name, "external-jobs-backoff")
	run := dag.Agent(test.WithDAGRunID(runRef.ID))
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = run.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	readJob := func(status string, retry int) bool {
		attempt, err := th.DAGRunRepository.FindAttempt(ctx, runRef)
		if err != nil {
			return false
		}
		stored, err := attempt.ReadStatus(ctx)
		if err != nil {
			return false
		}
		node, err := stored.NodeByName("submit")
		return err == nil && node.RetryCount == retry && len(node.ExternalJobs) == 1 &&
			node.ExternalJobs[0].Status == status
	}
	require.Eventually(t, func() bool { return readJob("running", 0) }, 10*time.Second, 50*time.Millisecond)
	require.NoError(t, os.WriteFile(gate, nil, 0o600))
	require.Eventually(t, func() bool { return readJob("failed", 1) }, 10*time.Second, 50*time.Millisecond)
	select {
	case <-done:
		t.Fatal("run finished before retry backoff")
	default:
	}
}

func TestExternalJobsKeepForeachParentAndBodyRetries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX shell commands")
	}
	t.Parallel()
	th := test.Setup(t)
	marker := filepath.Join(t.TempDir(), "state")
	dag := th.DAG(t, `steps:
  - id: each
    retry_policy:
      limit: 1
      interval_sec: 0
    foreach:
      items: [one]
      steps:
        - id: submit
          external_jobs: true
          retry_policy:
            limit: 1
            interval_sec: 0
          run: |
            attempts=0
            if test -f `+test.PosixQuote(marker)+`; then
              attempts=$(cat `+test.PosixQuote(marker)+`)
            fi
            printf '%s\n' "$((attempts + 1))" > `+test.PosixQuote(marker)+`
            printf '{"provider":"batch","id":"job-%s","status":"registered"}\n' "$attempts" >> "$DAGU_EXTERNAL_JOBS_FILE"
            test "$attempts" -ge 2
`)
	run := dag.Agent()
	run.RunSuccess(t)
	stored := run.Status(th.Context)
	each, err := stored.NodeByName("each")
	require.NoError(t, err)
	dir := logpath.ForeachStepDir(filepath.Dir(each.Stdout), "each", nil)
	executions, _, err := logpath.ReadForeachExecutionPage(dir, 1)
	require.NoError(t, err)
	require.Len(t, executions, 2)
	require.NotEqual(t, executions[0].ID, executions[1].ID)
	require.Equal(t, []int{0, 1}, []int{executions[0].RetryCount, executions[1].RetryCount})
	for i, execution := range executions {
		require.Equal(t, stored.AttemptID, execution.RunAttemptID)
		path := filepath.Join(logpath.ForeachExecutionDir(dir, execution.ID), "0", logpath.ForeachItemStatusFile)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		var item ir.ForeachItemStatus
		require.NoError(t, json.Unmarshal(data, &item))
		require.Equal(t, &execution, item.Execution)
		require.Len(t, item.Steps, 1)
		jobs := item.Steps[0].ExternalJobs
		if i == 0 {
			require.Len(t, jobs, 2)
			require.Equal(t, "job-0", jobs[0].ID)
			require.Equal(t, "job-1", jobs[1].ID)
			require.Equal(t, 1, jobs[1].RetryCount)
			require.NotEqual(t, jobs[0].ExecutionID, jobs[1].ExecutionID)
		} else {
			require.Len(t, jobs, 1)
			require.Equal(t, "job-2", jobs[0].ID)
		}
		require.Zero(t, jobs[0].RetryCount)
		require.Equal(t, stored.AttemptID, jobs[0].RunAttemptID)
	}
}
