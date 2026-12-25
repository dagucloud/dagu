// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/backfill"
	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filebackfill "github.com/dagucloud/dagu/v2/internal/persis/file/backfill"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// executeCommand runs a cobra command with silenced errors and usage output.
func executeCommand(ctx context.Context, c *cobra.Command, args []string) error {
	c.SetContext(ctx)
	c.SetArgs(test.WithConfigFlag(args, config.GetConfig(ctx)))
	c.SilenceErrors = true
	c.SilenceUsage = true
	return c.Execute()
}

// executeCommandCapture runs a cobra command and returns its stdout buffer.
func executeCommandCapture(ctx context.Context, c *cobra.Command, args []string) (string, error) {
	var stdout bytes.Buffer
	c.SetOut(&stdout)
	err := executeCommand(ctx, c, args)
	return stdout.String(), err
}

// decodeSingleJSONObject decodes raw as exactly one JSON object and rejects any
// trailing tokens or text.
func decodeSingleJSONObject(t *testing.T, raw string) map[string]any {
	t.Helper()

	dec := json.NewDecoder(strings.NewReader(raw))
	var obj map[string]any
	require.NoError(t, dec.Decode(&obj), "stdout must be valid JSON: %q", raw)
	require.NotNil(t, obj)
	var extra any
	require.ErrorIs(t, dec.Decode(&extra), io.EOF, "stdout must contain exactly one JSON object: %q", raw)
	return obj
}

// boundedWaitTimeout returns want, shortened when needed to stay inside the
// test deadline.
func boundedWaitTimeout(t *testing.T, want time.Duration) time.Duration {
	t.Helper()

	if deadline, ok := t.Deadline(); ok {
		remaining := time.Until(deadline) - 15*time.Second
		if remaining > 0 && remaining < want {
			return remaining
		}
	}
	return want
}

// waitForDAGRunning waits until the DAG is in running state. Reaching it means
// spawning a process and writing the first status file, and that cost varies
// widely with host load, so the budget is generous rather than fixed.
func waitForDAGRunning(t *testing.T, th test.Command, dagName string) {
	t.Helper()
	require.Eventually(t, func() bool {
		statuses, err := th.DAGRunRepository.RecentStatuses(th.Context, dagName, 1)
		if err != nil {
			return false
		}
		if len(statuses) < 1 {
			return false
		}
		return statuses[0].Status == ir.Running
	}, boundedWaitTimeout(t, time.Minute), time.Millisecond*50)
}

func TestStatusCommand(t *testing.T) {
	t.Parallel()

	t.Run("StatusDAGRunning", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		release := newHoldFile(t)
		dagFile := th.DAG(t, fmt.Sprintf(`steps:
  - name: "1"
    run: %q
`, holdUntilFileExistsCommand(release)))
		done := make(chan error, 1)
		go func() {
			done <- th.ExecuteCommand(cmd.Start(), test.CmdTest{Args: []string{"start", dagFile.Location}})
		}()

		waitForDAGRunning(t, th, dagFile.Name)

		err := executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)

		releaseHoldFile(t, release)
		require.NoError(t, <-done)
	})

	t.Run("StatusDAGSuccess", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGError", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "error"
    run: exit 1
`)
		dag, err := th.DAGRepository.GetMetadata(th.Context, dagFile.Location)
		require.NoError(t, err)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)

		err = attempt.Open(th.Context)
		require.NoError(t, err)

		status := ir.DAGRunStatus{
			Name:       dag.Name,
			DAGRunID:   dagRunID,
			Status:     ir.Failed,
			StartedAt:  time.Now().Format(time.RFC3339),
			FinishedAt: time.Now().Format(time.RFC3339),
			AttemptID:  attempt.ID(),
			Nodes: []*ir.Node{
				{
					Step:   ir.Step{Name: "error"},
					Status: ir.NodeFailed,
					Error:  "exit status 1",
				},
			},
		}
		err = attempt.Write(th.Context, status)
		require.NoError(t, err)

		err = attempt.Close(th.Context)
		require.NoError(t, err)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGWithParams", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `params:
  - param1
  - param2
steps:
  - name: "print-params"
    run: "echo Param1: ${param1}, Param2: ${param2}"
`)
		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location, "--params=custom1 custom2"})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGWithSpecificRunID", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		runID := uuid.Must(uuid.NewV7()).String()

		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location, "--run-id=" + runID})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location, "--run-id=" + runID})
		require.NoError(t, err)
	})

	t.Run("StatusDAGMultipleRuns", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		err = executeCommand(th.Context, cmd.Start(), []string{dagFile.Location})
		require.NoError(t, err)

		require.Eventually(t, func() bool {
			statuses, err := dagFile.DAGRunRepository.RecentStatuses(th.Context, dagFile.Name, 3)
			if err != nil {
				return false
			}
			return len(statuses) == 2
		}, 5*time.Second, 50*time.Millisecond)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGWithSkippedSteps", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "check"
    run: "false"
    continue_on:
      failure: true
  - name: "skipped"
    run: "echo 'This will be skipped'"
    preconditions:
      - condition: "test -f /nonexistent"
`)
		dag, err := th.DAGRepository.GetMetadata(th.Context, dagFile.Location)
		require.NoError(t, err)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)

		err = attempt.Open(th.Context)
		require.NoError(t, err)

		now := time.Now().Format(time.RFC3339)
		status := ir.DAGRunStatus{
			Name:       dag.Name,
			DAGRunID:   dagRunID,
			Status:     ir.Failed,
			StartedAt:  now,
			FinishedAt: now,
			AttemptID:  attempt.ID(),
			Nodes: []*ir.Node{
				{
					Step:       ir.Step{Name: "check"},
					Status:     ir.NodeFailed,
					Error:      "exit status 1",
					StartedAt:  now,
					FinishedAt: now,
				},
				{
					Step:       ir.Step{Name: "skipped"},
					Status:     ir.NodeSkipped,
					StartedAt:  "-",
					FinishedAt: now,
				},
			},
		}
		err = attempt.Write(th.Context, status)
		require.NoError(t, err)

		err = attempt.Close(th.Context)
		require.NoError(t, err)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGCancel", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		release := newHoldFile(t)
		dagFile := th.DAG(t, fmt.Sprintf(`steps:
  - name: "1"
    run: %q
`, holdUntilFileExistsCommand(release)))
		done := make(chan error, 1)
		go func() {
			done <- th.ExecuteCommand(cmd.Start(), test.CmdTest{Args: []string{"start", dagFile.Location}})
		}()

		waitForDAGRunning(t, th, dagFile.Name)

		th.RunCommand(t, cmd.Stop(), test.CmdTest{Args: []string{"stop", dagFile.Location}})
		require.NoError(t, <-done)

		err := executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGWithManySteps", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		stepCount := 10
		if runtime.GOOS == "windows" {
			// The status renderer behavior is the same with fewer steps, and
			// Windows CI pays a large per-step shell startup cost.
			stepCount = 4
		}
		var dagContent strings.Builder
		for i := range stepCount {
			fmt.Fprintf(&dagContent, "  - name: \"step%d\"\n    command: \"echo 'Step %d'\"\n", i+1, i+1)
		}
		dagFile := th.DAG(t, "steps:\n"+dagContent.String())
		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGByName", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGWithPID", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		release := newHoldFile(t)
		dagFile := th.DAG(t, fmt.Sprintf(`steps:
  - name: "1"
    run: %q
`, holdUntilFileExistsCommand(release)))
		done := make(chan error, 1)
		go func() {
			done <- th.ExecuteCommand(cmd.Start(), test.CmdTest{Args: []string{"start", dagFile.Location}})
		}()

		waitForDAGRunning(t, th, dagFile.Name)

		err := executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)

		releaseHoldFile(t, release)
		require.NoError(t, <-done)
	})

	t.Run("StatusDAGWithAttemptID", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		ctx := context.Background()
		dag, err := th.DAGRepository.GetMetadata(ctx, dagFile.Location)
		require.NoError(t, err)

		status, err := th.DAGRunMgr.GetLatestStatus(ctx, dag)
		require.NoError(t, err)
		require.NotEmpty(t, status.AttemptID)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGWithLogPaths", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location})
		require.NoError(t, err)

		dagFile.AssertLatestStatus(t, ir.Succeeded)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusDAGWithBinaryLogContent", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		dag, err := th.DAGRepository.GetMetadata(th.Context, dagFile.Location)
		require.NoError(t, err)

		dagRunID := uuid.Must(uuid.NewV7()).String()
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, time.Now(), dagRunID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)

		err = attempt.Open(th.Context)
		require.NoError(t, err)

		now := time.Now().Format(time.RFC3339)
		status := ir.DAGRunStatus{
			Name:       dag.Name,
			DAGRunID:   dagRunID,
			Status:     ir.Succeeded,
			StartedAt:  now,
			FinishedAt: now,
			AttemptID:  attempt.ID(),
			Nodes: []*ir.Node{
				{
					Step:   ir.Step{Name: "binary_output"},
					Status: ir.NodeSucceeded,
					Stdout: "/nonexistent/binary.log",
					Stderr: "",
				},
			},
		}
		err = attempt.Write(th.Context, status)
		require.NoError(t, err)

		err = attempt.Close(th.Context)
		require.NoError(t, err)

		err = executeCommand(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
	})

	t.Run("StatusSubDAGRun", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())
		dagFile := th.DAG(t, `steps:
  - name: run-child
    action: dag.run
    with:
      dag: child-dag
      params: "NAME=World"

---

name: child-dag
params:
  - NAME
steps:
  - name: greet
    run: echo "Hello, ${NAME}!"
`)
		parentRunID := uuid.Must(uuid.NewV7()).String()

		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location, "--run-id=" + parentRunID})
		require.NoError(t, err)

		parentRef := ir.NewDAGRunRef(dagFile.Location, parentRunID)
		var parentAttempt dagrun.Attempt
		require.Eventually(t, func() bool {
			var err error
			parentAttempt, err = th.DAGRunRepository.FindAttempt(th.Context, parentRef)
			if err != nil {
				return false
			}
			parentStatus, err := parentAttempt.ReadStatus(th.Context)
			if err != nil {
				return false
			}
			return len(parentStatus.Nodes) > 0 && len(parentStatus.Nodes[0].SubRuns) > 0
		}, 5*time.Second, 50*time.Millisecond, "parent status should have nodes with sub-runs")

		parentStatus, err := parentAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Len(t, parentStatus.Nodes, 1)
		require.NotEmpty(t, parentStatus.Nodes[0].SubRuns)

		subDAGRunID := parentStatus.Nodes[0].SubRuns[0].DAGRunID

		err = executeCommand(th.Context, cmd.Status(), []string{
			dagFile.Location,
			"--run-id=" + parentRunID,
			"--sub-run-id=" + subDAGRunID,
		})
		require.NoError(t, err)
	})

	t.Run("StatusSubDAGRunMissingParentRunID", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		err := executeCommand(th.Context, cmd.Status(), []string{dagFile.Location, "--sub-run-id=some-sub-id"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "--sub-run-id requires --run-id")
	})

	t.Run("StatusSubDAGRunNotFound", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `steps:
  - name: "success"
    run: "echo 'Success!'"
`)
		parentRunID := uuid.Must(uuid.NewV7()).String()

		err := executeCommand(th.Context, cmd.Start(), []string{dagFile.Location, "--run-id=" + parentRunID})
		require.NoError(t, err)

		parentRef := ir.NewDAGRunRef(dagFile.Location, parentRunID)
		require.Eventually(t, func() bool {
			attempt, err := th.DAGRunRepository.FindAttempt(th.Context, parentRef)
			if err != nil {
				return false
			}
			status, err := attempt.ReadStatus(th.Context)
			if err != nil {
				return false
			}
			return status.Status != ir.Running
		}, 5*time.Second, 50*time.Millisecond, "DAG run should complete")

		err = executeCommand(th.Context, cmd.Status(), []string{
			dagFile.Location,
			"--run-id=" + parentRunID,
			"--sub-run-id=non-existent-sub-id",
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to find sub dag-run")
	})
}

// TestStatusJSON verifies that `dagu status --format json` selects the
// requested run rather than latest, returns canonical run and step fields for
// succeeded and failed runs without leaking params or log contents, omits the
// backfill note, and rejects invalid flags cleanly.
func TestStatusJSON(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dagFile := th.DAG(t, `steps:
  - name: "build"
    run: "echo build"
  - name: "deploy"
    run: "echo deploy"
`)
	dag, err := th.DAGRepository.GetMetadata(th.Context, dagFile.Location)
	require.NoError(t, err)

	// Write a real log file on disk to prove JSON reports paths, not log contents.
	logDir := t.TempDir()
	run1Stdout := filepath.Join(logDir, "run1-build.out")
	run1Stderr := filepath.Join(logDir, "run1-build.err")
	require.NoError(t, os.WriteFile(run1Stdout, []byte("SENSITIVE_LOG_CONTENT_SHOULD_NOT_APPEAR\n"), 0o600))
	require.NoError(t, os.WriteFile(run1Stderr, []byte(""), 0o600))

	writeRun := func(runID string, at time.Time, status ir.DAGRunStatus) {
		t.Helper()
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dag, at, runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(th.Context))
		status.Name = dag.Name
		status.DAGRunID = runID
		status.AttemptID = attempt.ID()
		require.NoError(t, attempt.Write(th.Context, status))
		require.NoError(t, attempt.Close(th.Context))
	}

	t1 := time.Now().UTC().Add(-2 * time.Minute)
	run1ID := uuid.Must(uuid.NewV7()).String()
	writeRun(run1ID, t1, ir.DAGRunStatus{
		Status:     ir.Succeeded,
		StartedAt:  t1.Format(time.RFC3339),
		FinishedAt: t1.Add(time.Second).Format(time.RFC3339),
		Params:     "SECRET_PARAM=top-secret-1",
		ParamsList: []string{"SECRET_PARAM=top-secret-1"},
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "build"},
				Status: ir.NodeSucceeded,
				Stdout: run1Stdout,
				Stderr: run1Stderr,
			},
			{
				Step:   ir.Step{Name: "deploy"},
				Status: ir.NodeSkipped,
				Stdout: "",
				Stderr: "",
			},
		},
	})

	t2 := time.Now().UTC().Add(-1 * time.Minute)
	run2ID := uuid.Must(uuid.NewV7()).String()
	run2BuildOut := filepath.Join(logDir, "run2-build.out")
	run2BuildErr := filepath.Join(logDir, "run2-build.err")
	run2DeployOut := filepath.Join(logDir, "run2-deploy.out")
	run2DeployErr := filepath.Join(logDir, "run2-deploy.err")
	writeRun(run2ID, t2, ir.DAGRunStatus{
		Status:     ir.Failed,
		StartedAt:  t2.Format(time.RFC3339),
		FinishedAt: t2.Add(time.Second).Format(time.RFC3339),
		Params:     "API_KEY=top-secret-2",
		ParamsList: []string{"API_KEY=top-secret-2"},
		Nodes: []*ir.Node{
			{
				Step:   ir.Step{Name: "build"},
				Status: ir.NodeSucceeded,
				Stdout: run2BuildOut,
				Stderr: run2BuildErr,
			},
			{
				Step:   ir.Step{Name: "deploy"},
				Status: ir.NodeFailed,
				Error:  "\x1b[31mexit status 1\x1b[0m",
				Stdout: run2DeployOut,
				Stderr: run2DeployErr,
			},
		},
	})

	// Record an open backfill so we can verify text mode prints the backfill
	// note while JSON mode omits it. The DAG's backfills are its namespace's.
	paths, err := th.Config.NamespacePaths(namespace.DefaultName)
	require.NoError(t, err)
	bfStore := filebackfill.New(filebackfill.Dir(paths.OtherStateDir))
	require.NoError(t, bfStore.Create(th.Context, &backfill.Record{
		ID:        "bf-status-json",
		DAGName:   dag.Name,
		DAGFile:   dagFile.Location,
		CreatedAt: time.Now().UTC(),
		PlannedAt: time.Now().UTC(),
		Slots: []backfill.RecordSlot{
			{At: t1},
		},
	}))

	t.Run("SelectsRequestedRunNotLatest", func(t *testing.T) {
		out, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"--format", "json", "--run-id=" + run1ID, dagFile.Location,
		})
		require.NoError(t, err)

		obj := decodeSingleJSONObject(t, out)
		assert.Equal(t, map[string]any{
			"name":     dag.Name,
			"dagRunId": run1ID,
			"status":   "succeeded",
			"steps": []any{
				map[string]any{
					"name":   "build",
					"status": "succeeded",
					"stdout": run1Stdout,
					"stderr": run1Stderr,
				},
				map[string]any{
					"name":   "deploy",
					"status": "skipped",
					"stdout": "",
					"stderr": "",
				},
			},
		}, obj)
		assert.NotContains(t, out, "SECRET_PARAM")
		assert.NotContains(t, out, "top-secret-1")
		assert.NotContains(t, out, "SENSITIVE_LOG_CONTENT")
		assert.NotContains(t, out, "Latest backfill")
	})

	t.Run("FailedRunIsSuccessfulLookup", func(t *testing.T) {
		out, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"--format", "json", "--run-id=" + run2ID, dagFile.Location,
		})
		require.NoError(t, err)

		obj := decodeSingleJSONObject(t, out)
		assert.Equal(t, map[string]any{
			"name":     dag.Name,
			"dagRunId": run2ID,
			"status":   "failed",
			"steps": []any{
				map[string]any{
					"name":   "build",
					"status": "succeeded",
					"stdout": run2BuildOut,
					"stderr": run2BuildErr,
				},
				map[string]any{
					"name":   "deploy",
					"status": "failed",
					"error":  "exit status 1",
					"stdout": run2DeployOut,
					"stderr": run2DeployErr,
				},
			},
		}, obj)
		assert.NotContains(t, out, "API_KEY")
		assert.NotContains(t, out, "top-secret-2")
	})

	t.Run("LatestOmitsBackfillNoteInJSON", func(t *testing.T) {
		textOut, err := executeCommandCapture(th.Context, cmd.Status(), []string{dagFile.Location})
		require.NoError(t, err)
		assert.Contains(t, textOut, "Latest backfill bf-status-json")

		jsonOut, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"--format", "json", dagFile.Location,
		})
		require.NoError(t, err)

		obj := decodeSingleJSONObject(t, jsonOut)
		assert.Equal(t, run2ID, obj["dagRunId"])
		assert.Equal(t, "failed", obj["status"])
		assert.NotContains(t, jsonOut, "Latest backfill")
	})

	t.Run("InvalidFormat", func(t *testing.T) {
		out, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"--format", "yaml", "--run-id=" + run1ID, dagFile.Location,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--format")
		assert.Contains(t, err.Error(), "use text or json")
		assert.Empty(t, out)
	})

	t.Run("RejectsRecursiveOutput", func(t *testing.T) {
		out, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"--format", "json", "--recursive-output", "--run-id=" + run1ID, dagFile.Location,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--recursive-output")
		assert.Contains(t, err.Error(), "--format json")
		assert.Empty(t, out)
	})

	t.Run("MissingRun", func(t *testing.T) {
		out, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"--format", "json", "--run-id=missing-run-id", dagFile.Location,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "missing-run-id")
		assert.Empty(t, out)
	})

	t.Run("EmptyStepsEncodesArray", func(t *testing.T) {
		t3 := time.Now().UTC().Add(-3 * time.Minute)
		runEmptyID := uuid.Must(uuid.NewV7()).String()
		writeRun(runEmptyID, t3, ir.DAGRunStatus{
			Status: ir.Queued,
		})

		out, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"-f", "json", "--run-id=" + runEmptyID, dagFile.Location,
		})
		require.NoError(t, err)

		obj := decodeSingleJSONObject(t, out)
		assert.Equal(t, map[string]any{
			"name":     dag.Name,
			"dagRunId": runEmptyID,
			"status":   "queued",
			"steps":    []any{},
		}, obj)
	})

	t.Run("IncludesFailedLifecycleHandler", func(t *testing.T) {
		t4 := time.Now().UTC().Add(-4 * time.Minute)
		runHandlerID := uuid.Must(uuid.NewV7()).String()
		exitOut := filepath.Join(logDir, "run4-exit.out")
		exitErr := filepath.Join(logDir, "run4-exit.err")
		writeRun(runHandlerID, t4, ir.DAGRunStatus{
			Status:     ir.Failed,
			StartedAt:  t4.Format(time.RFC3339),
			FinishedAt: t4.Add(time.Second).Format(time.RFC3339),
			Nodes: []*ir.Node{
				{
					Step:   ir.Step{Name: "build"},
					Status: ir.NodeSucceeded,
					Stdout: run1Stdout,
					Stderr: run1Stderr,
				},
			},
			OnExit: &ir.Node{
				Step:   ir.Step{Name: "onExit"},
				Status: ir.NodeFailed,
				Error:  "exit status 1",
				Stdout: exitOut,
				Stderr: exitErr,
			},
		})

		out, err := executeCommandCapture(th.Context, cmd.Status(), []string{
			"--format", "json", "--run-id=" + runHandlerID, dagFile.Location,
		})
		require.NoError(t, err)

		obj := decodeSingleJSONObject(t, out)
		assert.Equal(t, map[string]any{
			"name":     dag.Name,
			"dagRunId": runHandlerID,
			"status":   "failed",
			"steps": []any{
				map[string]any{
					"name":   "build",
					"status": "succeeded",
					"stdout": run1Stdout,
					"stderr": run1Stderr,
				},
				map[string]any{
					"name":   "onExit",
					"status": "failed",
					"error":  "exit status 1",
					"stdout": exitOut,
					"stderr": exitErr,
				},
			},
		}, obj)
	})
}
