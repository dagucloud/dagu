// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/persis"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/service/scheduler"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// queueDispatchRetryEnv marks a retry as the queue's dispatch of a queued run,
// as the scheduler launches it.
var queueDispatchRetryEnv = []string{runenv.EnvKeyQueueDispatchRetry + "=1"}

func TestRetryCommand(t *testing.T) {
	t.Parallel()

	t.Run("RetryDAGWithFilePath", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `params: "p1"
steps:
  - name: "1"
    run: echo param is $1
`)

		// Run a DAG.
		args := []string{"start", `--params="foo"`, dagFile.Location}
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: args})

		// Find the dag-run ID.
		dagRepository := th.DAGRepository
		ctx := context.Background()

		dag, err := dagRepository.GetMetadata(ctx, dagFile.Location)
		require.NoError(t, err)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(ctx, dag)
		require.NoError(t, err)
		require.Equal(t, dagRunStatus.Status, ir.Succeeded)
		require.NotNil(t, dagRunStatus.Status)

		// Retry with the dag-run ID using file path.
		args = []string{"retry", fmt.Sprintf("--run-id=%s", dagRunStatus.DAGRunID), dagFile.Location}
		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{`[1=foo]`},
		})
	})

	t.Run("RetryDAGWithName", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `params: "p1"
steps:
  - name: "1"
    run: echo param is $1
`)

		// Run a DAG.
		args := []string{"start", `--params="bar"`, dagFile.Location}
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: args})

		// Find the dag-run ID.
		dagRepository := th.DAGRepository
		ctx := context.Background()

		dag, err := dagRepository.GetMetadata(ctx, dagFile.Location)
		require.NoError(t, err)

		dagRunStatus, err := th.DAGRunMgr.GetLatestStatus(ctx, dag)
		require.NoError(t, err)
		require.Equal(t, dagRunStatus.Status, ir.Succeeded)
		require.NotNil(t, dagRunStatus.Status)

		// Retry with the dag-run ID using DAG name.
		args = []string{"retry", fmt.Sprintf("--run-id=%s", dagRunStatus.DAGRunID), dag.Name}
		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args:        args,
			ExpectedOut: []string{`[1=bar]`},
		})
	})

	t.Run("QueuedCatchupRegeneratesLogAndPreservesTriggerType", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `name: queued-catchup-dag
steps:
  - name: "1"
    run: echo queued catchup
`)

		runID := "queued-catchup-run"
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)

		scheduleTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		status := ir.NewStatusBuilder(dagFile.DAG).Create(
			runID,
			ir.Queued,
			0,
			time.Time{},
			ir.WithAttemptID(attempt.ID()),
			ir.WithTriggerType(ir.TriggerTypeCatchUp),
			ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
			ir.WithScheduleTime(stringutil.FormatTime(scheduleTime)),
		)
		writeStatus(t, th.Context, attempt, status)

		args := []string{"retry", fmt.Sprintf("--run-id=%s", runID), dagFile.Location}
		th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: args})

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)

		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)
		require.Equal(t, ir.TriggerTypeCatchUp, latestStatus.TriggerType)
		require.NotEmpty(t, latestStatus.Log)
		require.FileExists(t, latestStatus.Log)
	})

	t.Run("QueuedRetryCreatesNewAttempt", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `name: queued-retry-dag
steps:
  - name: "1"
    run: echo queued retry
`)

		runID := "queued-retry-run"
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		logPath := filepath.Join(th.NamespacePaths.LogDir, "queued-retry-test.log")
		require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

		status := ir.NewStatusBuilder(dagFile.DAG).Create(
			runID,
			ir.Queued,
			0,
			time.Time{},
			ir.WithAttemptID(attempt.ID()),
			ir.WithTriggerType(ir.TriggerTypeRetry),
			ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
			ir.WithLogFilePath(logPath),
		)
		writeStatus(t, th.Context, attempt, status)

		args := []string{"retry", fmt.Sprintf("--run-id=%s", runID), dagFile.Location}
		th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: args})

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)
		require.NotEqual(t, attempt.ID(), latestAttempt.ID())

		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)
		require.Equal(t, ir.TriggerTypeRetry, latestStatus.TriggerType)
	})

	// A queued retry must not publish a state that the source can overwrite.
	t.Run("QueuedRetryRejectsLiveSource", func(t *testing.T) {
		t.Parallel()

		const dagName = "queued-retry-live-source-dag"
		th := test.SetupCommand(t, test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Queues = config.Queues{
				Enabled: true,
				Config: []config.QueueConfig{{
					Name:          dagName,
					MaxActiveRuns: 1,
				}},
			}
		}))

		dagFile := th.DAG(t, `name: queued-retry-live-source-dag
steps:
  - name: "1"
    run: echo queued retry
`)

		runID := "queued-retry-live-source-run"
		startedAt := time.Now().Add(-time.Minute)
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, startedAt, runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		logPath := filepath.Join(th.NamespacePaths.LogDir, "queued-retry-live-source-test.log")
		require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

		status := ir.NewStatusBuilder(dagFile.DAG).Create(
			runID,
			ir.Failed,
			1,
			startedAt,
			ir.WithAttemptID(attempt.ID()),
			ir.WithLogFilePath(logPath),
		)
		writeStatus(t, th.Context, attempt, status)

		proc, err := th.ProcRepository.Acquire(th.Context, dagFile.ProcGroup(), proc.ProcMeta{
			StartedAt:    startedAt.Unix(),
			Name:         dagFile.Name,
			DAGRunID:     runID,
			AttemptID:    attempt.ID(),
			RootName:     dagFile.Name,
			RootDAGRunID: runID,
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = proc.Stop(th.Context)
		})

		args := []string{"retry", fmt.Sprintf("--run-id=%s", runID), dagFile.Location}
		err = th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: args})
		require.Error(t, err)
		require.Contains(t, err.Error(), "is still finalizing")

		items, err := th.QueueStore.List(th.Context, dagFile.ProcGroup())
		require.NoError(t, err)
		require.Empty(t, items)

		failedStatus, err := attempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Failed, failedStatus.Status)
	})

	t.Run("QueueDispatchRetryTreatsMissingRunAsStaleDispatch", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())

		dagFile := th.DAG(t, `name: queue-dispatch-stale-retry
steps:
  - name: "1"
    run: echo stale dispatch
`)

		output, err := test.RunBuiltCLICommand(t, th.Helper, queueDispatchRetryEnv, "retry", "--run-id=missing-run", dagFile.Location)
		require.Error(t, err)
		require.Contains(t, string(output), "dag-run is not queued")
	})

	t.Run("QueueDispatchRetryUsesQueuedAttempt", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())

		dagFile := th.DAG(t, fmt.Sprintf(`name: queue-dispatch-existing-attempt
steps:
  - name: "1"
    run: %s
    dependencies: templates/**
`, test.ForOS("cat templates/input.txt", "type templates/input.txt")))
		templateDir := filepath.Join(dagFile.WorkingDir, "templates")
		require.NoError(t, os.MkdirAll(templateDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(templateDir, "input.txt"), []byte("queued dispatch"), 0o600))

		runID := "queue-dispatch-run"
		queuedDAG := dagFile.Clone()
		queuedDAG.Location = ""
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, queuedDAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		// Intake leaves the log directory to the run.
		logPath := filepath.Join(th.NamespacePaths.LogDir, "queue-dispatch-run", "queue-dispatch-test.log")

		status := ir.NewStatusBuilder(queuedDAG).Create(
			runID,
			ir.Queued,
			0,
			time.Time{},
			ir.WithAttemptID(attempt.ID()),
			ir.WithTriggerType(ir.TriggerTypeWebhook),
			ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
			ir.WithLogFilePath(logPath),
		)
		writeStatus(t, th.Context, attempt, status)

		args := []string{"retry", fmt.Sprintf("--run-id=%s", runID), dagFile.Location}
		test.RunBuiltCLI(t, th.Helper, queueDispatchRetryEnv, args...)

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)
		require.Equal(t, attempt.ID(), latestAttempt.ID())

		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)
		require.Equal(t, ir.TriggerTypeWebhook, latestStatus.TriggerType)
	})

	t.Run("QueueDispatchKeepsRetryDisabledAndTriggerSubject", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())

		dagFile := th.DAG(t, `name: queue-dispatch-retry-disabled
steps:
  - name: "1"
    run: echo ok
`)
		runID := "queue-dispatch-retry-disabled-run"
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		logPath := filepath.Join(th.NamespacePaths.LogDir, "queue-dispatch-retry-disabled.log")
		require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

		subject := &ir.TriggerSubject{Type: "a2a", ID: "caller"}
		status := ir.NewStatusBuilder(dagFile.DAG).Create(
			runID,
			ir.Queued,
			0,
			time.Time{},
			ir.WithAttemptID(attempt.ID()),
			ir.WithTriggerType(ir.TriggerTypeWebhook),
			ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
			ir.WithLogFilePath(logPath),
			ir.WithTriggerSubject(subject),
			ir.WithRetryDisabled(true),
			ir.WithA2AContextID("ctx-1"),
			ir.WithA2AContextKey("context-key"),
		)
		writeStatus(t, th.Context, attempt, status)

		test.RunBuiltCLI(t, th.Helper, queueDispatchRetryEnv, "retry", "--run-id="+runID, dagFile.Location)

		latest, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)
		got, err := latest.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, got.Status)
		require.True(t, got.RetryDisabled)
		require.Equal(t, subject, got.TriggerSubject)
		require.Equal(t, "ctx-1", got.A2AContextID)
		require.Equal(t, "context-key", got.A2AContextKey)
	})

	t.Run("QueueDispatchRetryTriggerCreatesNewAttempt", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())

		dagFile := th.DAG(t, `name: queue-dispatch-retry-attempt
steps:
  - name: "1"
    run: echo queued retry dispatch
`)

		runID := "queue-dispatch-retry-run"
		attempt, err := th.DAGRunRepository.CreateAttempt(th.Context, dagFile.DAG, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
		require.NoError(t, err)
		logPath := filepath.Join(th.NamespacePaths.LogDir, "queue-dispatch-retry-test.log")
		require.NoError(t, os.MkdirAll(filepath.Dir(logPath), 0o750))

		status := ir.NewStatusBuilder(dagFile.DAG).Create(
			runID,
			ir.Queued,
			0,
			time.Time{},
			ir.WithAttemptID(attempt.ID()),
			ir.WithTriggerType(ir.TriggerTypeRetry),
			ir.WithQueuedAt(stringutil.FormatTime(time.Now())),
			ir.WithLogFilePath(logPath),
		)
		writeStatus(t, th.Context, attempt, status)

		args := []string{"retry", fmt.Sprintf("--run-id=%s", runID), dagFile.Location}
		test.RunBuiltCLI(t, th.Helper, queueDispatchRetryEnv, args...)

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)
		require.NotEqual(t, attempt.ID(), latestAttempt.ID())

		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)
		require.Equal(t, ir.TriggerTypeRetry, latestStatus.TriggerType)
	})

	t.Run("RetryAllowsRootFlagPointingAtSameRun", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `name: retry-root-same-run
steps:
  - name: "1"
    run: echo retry root
`)

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id=root-same-run", dagFile.Location},
		})

		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args: []string{
				"retry",
				"--run-id=root-same-run",
				"--root=" + dagFile.Name + ":root-same-run",
				dagFile.Location,
			},
		})

		latestAttempt, err := th.DAGRunRepository.FindAttempt(
			th.Context,
			ir.NewDAGRunRef(dagFile.Name, "root-same-run"),
		)
		require.NoError(t, err)

		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)
	})

	t.Run("StepRetryPreservesExplicitWorkingDir", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		workDir := t.TempDir()
		shell := test.ForOS("sh", "powershell")
		command := test.ForOS(`      pwd > observed.txt
      if [ ! -f marker ]; then
        touch marker
        exit 1
      fi
      echo retry ok`, `      (Get-Location).Path | Set-Content -Path observed.txt -NoNewline
      if (-not (Test-Path marker)) {
        New-Item -ItemType File marker | Out-Null
        exit 1
      }
      Write-Output "retry ok"`)

		dagFile := th.DAG(t, fmt.Sprintf(`name: retry-working-dir
working_dir: %q
steps:
  - name: target
    run: |
%s
    with:
      shell: %s
`, workDir, command, shell))

		runID := "retry-working-dir-run"
		err := th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id", runID, dagFile.Location},
		})
		require.Error(t, err)

		failedAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)
		failedStatus, err := failedAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, filepath.Clean(workDir), filepath.Clean(failedStatus.WorkingDir))
		require.Len(t, failedStatus.Nodes, 1)
		require.Equal(t, filepath.Clean(workDir), filepath.Clean(failedStatus.Nodes[0].WorkingDir))

		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args: []string{"retry", "--run-id", runID, "--step", "target", dagFile.Name},
		})

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)
		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)

		observed, err := os.ReadFile(filepath.Join(workDir, "observed.txt"))
		require.NoError(t, err)
		expectedDir := filepath.Clean(workDir)
		observedDir := filepath.Clean(strings.TrimSpace(string(observed)))
		if runtime.GOOS == "windows" {
			expectedInfo, err := os.Stat(expectedDir)
			require.NoError(t, err)
			observedInfo, err := os.Stat(observedDir)
			require.NoError(t, err)
			require.True(t, os.SameFile(expectedInfo, observedInfo), "expected %q, got %q", expectedDir, observedDir)
		} else {
			require.Equal(t, expectedDir, observedDir)
		}
	})

	// A retry copies the file dependencies from the DAG's directory again, not
	// from the copy of the first attempt. That attempt ran its step, or failed
	// on its param, before it recorded a working directory.
	t.Run("TakesFileDependenciesAnew", func(t *testing.T) {
		t.Parallel()

		for name, hasParam := range map[string]bool{"AfterStep": true, "BeforeStep": false} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				th := test.SetupCommand(t)
				param := filepath.Join(t.TempDir(), "param")
				dagFile := th.DAG(t, fmt.Sprintf(`params:
  - name: STAMP
    eval: '$(%s "%s")'
steps:
  - name: read
    action: file.read
    with:
      path: input.txt
    dependencies: input.txt
    output: MESSAGE
`, test.ForOS("cat", "type"), param))
				input := filepath.Join(dagFile.WorkingDir, "input.txt")
				require.NoError(t, os.WriteFile(input, []byte("old"), 0o600))
				start := test.CmdTest{Args: []string{"start", "--run-id", "run-1", dagFile.Location}}
				if hasParam {
					require.NoError(t, os.WriteFile(param, []byte("1"), 0o600))
					th.RunCommand(t, cmd.Start(), start)
				} else {
					require.Error(t, th.RunCommandWithError(t, cmd.Start(), start))
					require.NoError(t, os.WriteFile(param, []byte("1"), 0o600))
				}

				require.NoError(t, os.WriteFile(input, []byte("new"), 0o600))
				th.RunCommand(t, cmd.Retry(), test.CmdTest{
					Args: []string{"retry", "--run-id", "run-1", "--step", "read", dagFile.Name},
				})

				attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, "run-1"))
				require.NoError(t, err)
				status, err := attempt.ReadStatus(th.Context)
				require.NoError(t, err)
				require.Equal(t, "new", test.StatusOutputValue(t, status, "MESSAGE"))
			})
		}
	})

	// A retry writes the current files over the run's directory. What the steps
	// wrote there stays, next to a declared file and elsewhere, and so does a
	// file that the DAG's directory no longer has.
	t.Run("KeepsFilesOfSteps", func(t *testing.T) {
		t.Parallel()

		for name, retryArgs := range map[string][]string{"Whole": nil, "Step": {"--step", "flag", "--downstream"}} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				th := test.SetupCommand(t)
				dagFile := th.DAG(t, `type: chain
steps:
  - id: beside
    action: file.write
    with: {path: data/beside.txt, content: beside}
    dependencies: data
  - id: elsewhere
    action: file.write
    with: {path: elsewhere.txt, content: elsewhere}
  - id: flag
    action: file.read
    with: {path: data/flag.txt}
  - id: read_beside
    action: file.read
    with: {path: data/beside.txt}
    output: BESIDE
  - id: read_elsewhere
    action: file.read
    with: {path: elsewhere.txt}
    output: ELSEWHERE
  - id: read_declared
    action: file.read
    with: {path: data/declared.txt}
    output: DECLARED
  - id: read_removed
    action: file.read
    with: {path: data/removed.txt}
    output: REMOVED
`)
				data := filepath.Join(dagFile.WorkingDir, "data")
				require.NoError(t, os.Mkdir(data, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(data, "declared.txt"), []byte("old"), 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(data, "removed.txt"), []byte("removed"), 0o600))
				require.Error(t, th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
					Args: []string{"start", "--run-id", "run-1", dagFile.Location},
				}))

				require.NoError(t, os.WriteFile(filepath.Join(data, "flag.txt"), nil, 0o600))
				require.NoError(t, os.WriteFile(filepath.Join(data, "declared.txt"), []byte("new"), 0o600))
				require.NoError(t, os.Remove(filepath.Join(data, "removed.txt")))
				th.RunCommand(t, cmd.Retry(), test.CmdTest{
					Args: append(append([]string{"retry", "--run-id", "run-1"}, retryArgs...), dagFile.Name),
				})

				attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, "run-1"))
				require.NoError(t, err)
				status, err := attempt.ReadStatus(th.Context)
				require.NoError(t, err)
				for output, want := range map[string]string{
					"BESIDE": "beside", "ELSEWHERE": "elsewhere", "DECLARED": "new", "REMOVED": "removed",
				} {
					require.Equal(t, want, test.StatusOutputValue(t, status, output))
				}
			})
		}
	})

	// Each inline child keeps what its steps wrote, next to the current files
	// of its parent. It reads its secret files from the current ones as well.
	t.Run("KeepsFilesOfInlineChildren", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		out := t.TempDir()
		dagFile := th.DAG(t, fmt.Sprintf(`steps:
  - id: call
    parallel: [a, b]
    action: dag.run
    with: {dag: child, params: "NAME=${ITEM}"}
---
name: child
type: chain
params: {NAME: ""}
secrets:
  - {name: TOKEN, provider: file, key: data/token.txt}
steps:
  - id: write
    action: file.write
    with: {path: data/name.txt, content: '${params.NAME}'}
    dependencies: data
  - id: flag
    action: file.read
    with: {path: data/flag.txt}
  - id: copy
    action: file.copy
    with: {source: data/name.txt, destination: '%[1]s/${params.NAME}.txt'}
  - id: token
    action: file.write
    with: {path: '%[1]s/${params.NAME}.token', content: '${env.TOKEN}'}
`, filepath.ToSlash(out)))
		data := filepath.Join(dagFile.WorkingDir, "data")
		require.NoError(t, os.Mkdir(data, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(data, "token.txt"), []byte("old"), 0o600))
		require.Error(t, th.RunCommandWithError(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", "--run-id", "run-1", dagFile.Location},
		}))

		require.NoError(t, os.WriteFile(filepath.Join(data, "flag.txt"), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(data, "token.txt"), []byte("new"), 0o600))
		th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id", "run-1", dagFile.Name}})

		for file, want := range map[string]string{"a.txt": "a", "b.txt": "b", "a.token": "new", "b.token": "new"} {
			got, err := os.ReadFile(filepath.Join(out, file))
			require.NoError(t, err)
			require.Equal(t, want, string(got))
		}
	})

	// A run that goes on after a human task has the files that it waited with.
	t.Run("ResumeKeepsFiles", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `type: chain
steps:
  - id: review
    action: human.task
    with: {prompt: Ship it?}
  - id: deploy
    action: file.read
    with: {path: deploy.txt}
    dependencies: deploy.txt
    output: DEPLOYED
`)
		deploy := filepath.Join(dagFile.WorkingDir, "deploy.txt")
		require.NoError(t, os.WriteFile(deploy, []byte("reviewed"), 0o600))
		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id", "run-1", dagFile.Location}})

		require.NoError(t, os.WriteFile(deploy, []byte("edited"), 0o600))
		th.RunCommand(t, cmd.HumanTask(), test.CmdTest{
			Args: []string{"human-task", "complete", "--run-id", "run-1", "--step", "review", dagFile.Name},
		})
		th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id", "run-1", dagFile.Name}})

		attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, "run-1"))
		require.NoError(t, err)
		status, err := attempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, "reviewed", test.StatusOutputValue(t, status, "DEPLOYED"))
	})

	// A retry while a step waits leaves the files that the person reviews, for
	// the whole run and for a step beside the one that waits.
	t.Run("KeepsFilesWhileWaiting", func(t *testing.T) {
		t.Parallel()

		for name, retryArgs := range map[string][]string{"Whole": nil, "Step": {"--step", "beside"}} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				th := test.SetupCommand(t)
				dagFile := th.DAG(t, `type: graph
steps:
  - id: review
    action: file.read
    with: {path: deploy.txt}
    dependencies: deploy.txt
    approval: {}
  - id: beside
    action: file.read
    with: {path: deploy.txt}
    output: BESIDE
`)
				deploy := filepath.Join(dagFile.WorkingDir, "deploy.txt")
				require.NoError(t, os.WriteFile(deploy, []byte("reviewed"), 0o600))
				th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id", "run-1", dagFile.Location}})

				require.NoError(t, os.WriteFile(deploy, []byte("edited"), 0o600))
				th.RunCommand(t, cmd.Retry(), test.CmdTest{
					Args: append(append([]string{"retry", "--run-id", "run-1"}, retryArgs...), dagFile.Name),
				})

				attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, "run-1"))
				require.NoError(t, err)
				status, err := attempt.ReadStatus(th.Context)
				require.NoError(t, err)
				require.Equal(t, ir.Waiting, status.Status)
				require.Equal(t, "reviewed", test.StatusOutputValue(t, status, "BESIDE"))
				got, err := os.ReadFile(filepath.Join(status.WorkingDir, "deploy.txt"))
				require.NoError(t, err)
				require.Equal(t, "reviewed", string(got))
			})
		}
	})

	// The work directory with the files that a person reviewed is gone, so the
	// run does not go on with the current ones. A directory that a step emptied
	// is still the one that was reviewed. A DAG that declares no file waited
	// with none.
	t.Run("ResumeNeedsWorkDir", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			name         string
			dependencies string
			emptied      bool
			refused      bool
		}{
			{name: "Deleted", dependencies: "dependencies: deploy.txt", refused: true},
			{name: "Emptied", dependencies: "dependencies: deploy.txt", emptied: true},
			{name: "NothingDeclared"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				th := test.SetupCommand(t)
				dagFile := th.DAG(t, fmt.Sprintf(`type: chain
steps:
  - id: review
    action: human.task
    with: {prompt: Ship it?}
    %s
  - id: deploy
    action: file.stat
    with: {path: deploy.txt, missing_ok: true}
`, tc.dependencies))
				require.NoError(t, os.WriteFile(filepath.Join(dagFile.WorkingDir, "deploy.txt"), nil, 0o600))
				th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id", "run-1", dagFile.Location}})
				latest := func() *ir.DAGRunStatus {
					attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, "run-1"))
					require.NoError(t, err)
					status, err := attempt.ReadStatus(th.Context)
					require.NoError(t, err)
					return status
				}
				workDir := latest().WorkingDir
				require.NotEqual(t, dagFile.WorkingDir, workDir)
				require.NoError(t, os.RemoveAll(workDir))
				if tc.emptied {
					require.NoError(t, os.Mkdir(workDir, 0o750))
				}

				th.RunCommand(t, cmd.HumanTask(), test.CmdTest{
					Args: []string{"human-task", "complete", "--run-id", "run-1", "--step", "review", dagFile.Name},
				})
				retry := test.CmdTest{Args: []string{"retry", "--run-id", "run-1", dagFile.Name}}
				if !tc.refused {
					th.RunCommand(t, cmd.Retry(), retry)
					require.Equal(t, ir.Succeeded, latest().Status)
					require.NoFileExists(t, filepath.Join(workDir, "deploy.txt"))
					return
				}
				for range 2 {
					err := th.RunCommandWithError(t, cmd.Retry(), retry)
					require.ErrorContains(t, err, "the files that the run waited with in "+workDir+" are gone")
					require.False(t, latest().Status.IsTerminal())
				}
			})
		}
	})

	t.Run("StepRetryBypassesPreconditions", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `name: retry-bypass-preconditions
steps:
  - name: target
    run: echo ran
    output: RESULT
    preconditions:
      - condition: blocked
        expected: ready
`)

		th.RunCommand(t, cmd.Start(), test.CmdTest{
			Args: []string{"start", dagFile.Location},
		})

		dag, err := th.DAGRepository.GetMetadata(th.Context, dagFile.Location)
		require.NoError(t, err)
		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag)
		require.NoError(t, err)
		require.Len(t, status.Nodes, 1)
		require.Equal(t, ir.NodeSkipped, status.Nodes[0].Status)

		// Without the flag the unmet precondition keeps skipping the step.
		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args: []string{"retry", "--run-id", status.DAGRunID, "--step", "target", dagFile.Name},
		})

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, status.DAGRunID))
		require.NoError(t, err)
		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Len(t, latestStatus.Nodes, 1)
		require.Equal(t, ir.NodeSkipped, latestStatus.Nodes[0].Status)

		th.RunCommand(t, cmd.Retry(), test.CmdTest{
			Args: []string{
				"retry", "--run-id", status.DAGRunID, "--step", "target",
				"--bypass-preconditions", dagFile.Name,
			},
		})

		latestAttempt, err = th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, status.DAGRunID))
		require.NoError(t, err)
		latestStatus, err = latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Len(t, latestStatus.Nodes, 1)
		require.Equal(t, ir.NodeSucceeded, latestStatus.Nodes[0].Status)
		require.Equal(t, "ran", test.StatusOutputValue(t, latestStatus, "RESULT"))
	})

	t.Run("BypassPreconditionsRequiresStep", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `steps:
  - name: "1"
    run: echo ok
`)

		err := th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{
			Args: []string{"retry", "--run-id=any", "--bypass-preconditions", dagFile.Location},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "--bypass-preconditions requires --step")
	})

	t.Run("QueuedCatchupRetryRestoresEnvSecretsFromPersistedFullDAG", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t, test.WithBuiltExecutable())

		dagFile := th.DAG(t, `name: queued-catchup-secret-dag
secrets:
  - name: EXPORTED_SECRET
    provider: env
    key: QUEUED_CATCHUP_SECRET_SOURCE
steps:
  - name: "1"
    run: printf '%s|%s' "$EXPORTED_SECRET" "${QUEUED_CATCHUP_SECRET_SOURCE:-}"
    output: RESULT
`)

		metadataOnly, err := spec.Load(
			th.Context,
			dagFile.Location,
			spec.OnlyMetadata(),
			spec.WithoutEval(),
			spec.SkipSchemaValidation(),
		)
		require.NoError(t, err)
		require.Empty(t, metadataOnly.Secrets)

		runID := "queued-catchup-secret-run"
		scheduleTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		require.NoError(t, scheduler.EnqueueCatchupRun(
			th.Context,
			th.DAGRunRepository,
			th.QueueStore,
			th.NamespacePaths.LogDir,
			th.NamespacePaths.ArtifactDir,
			th.Config.Paths.BaseConfig,
			"",
			th.Config.Paths.DAGsDir,
			metadataOnly.FileName(),
			metadataOnly,
			runID,
			ir.TriggerTypeCatchUp,
			scheduleTime,
			ir.ScheduleWindow{},
			"",
			"",
		))

		args := []string{"retry", fmt.Sprintf("--run-id=%s", runID), dagFile.Location}
		test.RunBuiltCLI(t, th.Helper, []string{"QUEUED_CATCHUP_SECRET_SOURCE=from-host"}, args...)

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, runID))
		require.NoError(t, err)

		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)
		require.Equal(t, ir.TriggerTypeCatchUp, latestStatus.TriggerType)
		require.Equal(t, masking.DefaultMaskString+"|", test.StatusOutputValue(t, latestStatus, "RESULT"))
	})

	// A backfill run keeps its backfill and its trigger type when the queue
	// dispatches it and again when it is retried, so the rules that set
	// backfill runs apart keep applying to it.
	t.Run("BackfillRunKeepsIdentityThroughRetries", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)
		dagFile := th.DAG(t, `name: backfill-retry-dag
steps:
  - name: "1"
    run: echo backfill
`)
		runID := "backfill-bf123456-0-20261001T020000Z"
		_, err := intake.EnqueueRun(th.Context, intake.QueueRequest{
			DAGRunRepository: th.DAGRunRepository,
			QueueStore:       th.QueueStore,
			DAG:              dagFile.DAG,
			DAGRunID:         runID,
			LogBaseDir:       th.NamespacePaths.LogDir,
			ArtifactBaseDir:  th.NamespacePaths.ArtifactDir,
			TriggerType:      ir.TriggerTypeBackfill,
			ScheduleTime:     "2026-10-01T02:00:00Z",
			BackfillID:       "bf123456",
		})
		require.NoError(t, err)

		ref := ir.NewDAGRunRef(dagFile.Name, runID)
		for range 2 {
			th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: []string{"retry", "--run-id=" + runID, dagFile.Location}})

			attempt, err := th.DAGRunRepository.FindAttempt(th.Context, ref)
			require.NoError(t, err)
			status, err := attempt.ReadStatus(th.Context)
			require.NoError(t, err)
			require.Equal(t, ir.Succeeded, status.Status)
			require.Equal(t, ir.TriggerTypeBackfill, status.TriggerType)
			require.Equal(t, "bf123456", status.BackfillID)
			require.Equal(t, "2026-10-01T02:00:00Z", status.ScheduleTime)
		}
	})

	t.Run("TrueRetryKeepsRetryTriggerType", func(t *testing.T) {
		t.Parallel()

		th := test.SetupCommand(t)

		dagFile := th.DAG(t, `name: retry-trigger-dag
steps:
  - name: "1"
    run: echo retry trigger
`)

		th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dagFile.Location}})

		status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dagFile.DAG)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, status.Status)

		args := []string{"retry", fmt.Sprintf("--run-id=%s", status.DAGRunID), dagFile.Location}
		th.RunCommand(t, cmd.Retry(), test.CmdTest{Args: args})

		latestAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dagFile.Name, status.DAGRunID))
		require.NoError(t, err)

		latestStatus, err := latestAttempt.ReadStatus(th.Context)
		require.NoError(t, err)
		require.Equal(t, ir.Succeeded, latestStatus.Status)
		require.Equal(t, ir.TriggerTypeRetry, latestStatus.TriggerType)
	})
}

func TestRetryCommand_BuiltExecutableRestoresExplicitEnv(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t, test.WithBuiltExecutable())
	markerPath := th.TempFile(t, "retry-marker", nil)
	require.NoError(t, os.Remove(markerPath))

	dag := th.DAG(t, fmt.Sprintf(`name: built-retry-explicit-env
env:
  - EXPORTED_SECRET: ${CMD_RETRY_EXPLICIT_ENV}
steps:
  - name: "capture"
    run: |
      if [ ! -f %[1]q ]; then
        touch %[1]q
        printf '%%s|%%s' "$EXPORTED_SECRET" "${CMD_RETRY_EXPLICIT_ENV:-}"
        exit 1
      fi
      printf '%%s|%%s' "$EXPORTED_SECRET" "${CMD_RETRY_EXPLICIT_ENV:-}"
    with:
      shell: bash
    output: RESULT
`, markerPath))

	_, err := test.RunBuiltCLICommand(t, th.Helper, []string{"CMD_RETRY_EXPLICIT_ENV=from-host"}, "start", dag.Location)
	require.Error(t, err)

	initialStatus, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	require.Equal(t, ir.Failed, initialStatus.Status)

	initialAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, initialStatus.DAGRunID))
	require.NoError(t, err)

	test.RunBuiltCLI(t, th.Helper, nil, "retry", fmt.Sprintf("--run-id=%s", initialStatus.DAGRunID), dag.Location)

	retriedAttempt, err := th.DAGRunRepository.FindAttempt(th.Context, ir.NewDAGRunRef(dag.Name, initialStatus.DAGRunID))
	require.NoError(t, err)
	require.NotEqual(t, initialAttempt.ID(), retriedAttempt.ID())

	retriedStatus, err := retriedAttempt.ReadStatus(th.Context)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, retriedStatus.Status)
	require.Equal(t, "from-host|", test.StatusOutputValue(t, retriedStatus, "RESULT"))
}

func TestRetryCommand_DownstreamRequiresStep(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dagFile := th.DAG(t, `steps:
  - name: "1"
    run: echo ok
`)
	err := th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{
		Args: []string{"retry", "--run-id=any", "--downstream", dagFile.Location},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "--downstream requires --step")
}

// With a run key, a retry reports its trigger, retry, which a run dagu start
// begins without --trigger-type leaves out. Not parallel: the run key comes
// from the environment.
func TestRetryCommand_JobRunTrigger(t *testing.T) {
	console := newJobConsole(t)
	th := test.SetupCommand(t)
	dag := th.DAG(t, `steps:
  - name: "1"
    run: echo ok
`)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
	first, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)

	th.RunCommand(t, cmd.Retry(), test.CmdTest{
		Args: []string{"retry", "--run-id=" + first.DAGRunID, dag.Location},
	})

	retried, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	console.requireAttemptReported(t, retried.AttemptID, "retry")
}

func TestRetryCommand_RefusesRetryDisabledRun(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	dag := th.DAG(t, `steps:
  - name: "1"
    run: echo ok
`)
	th.RunCommand(t, cmd.Start(), test.CmdTest{Args: []string{"start", dag.Location}})
	first, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)

	attempt, err := th.DAGRunRepository.FindAttempt(th.Context, first.DAGRun())
	require.NoError(t, err)
	disabled := first
	disabled.RetryDisabled = true
	writeStatus(t, th.Context, attempt, disabled)

	err = th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{
		Args: []string{"retry", "--run-id=" + first.DAGRunID, dag.Location},
	})
	require.ErrorIs(t, err, queue.ErrRetryDisabled)
	after, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
	require.NoError(t, err)
	assert.Equal(t, first.AttemptID, after.AttemptID)
	assert.Equal(t, ir.Succeeded, after.Status)
}

func writeStatus(t *testing.T, ctx context.Context, attempt dagrun.Attempt, status ir.DAGRunStatus) {
	t.Helper()

	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
}

// A retry that cannot take its process record runs nothing, so the run keeps
// its steps, apart from those that the retry was to run again.
func TestRetryCommand_KeepsRunWithoutProcessRecord(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a folder that the test cannot write")
	}
	t.Parallel()

	for _, tt := range []struct {
		name string
		args []string
		want []ir.NodeStatus
	}{
		{name: "Run", want: []ir.NodeStatus{ir.NodeSucceeded, ir.NodeFailed, ir.NodeAborted}},
		{name: "Step", args: []string{"--step=first"}, want: []ir.NodeStatus{ir.NodeNotStarted, ir.NodeFailed, ir.NodeAborted}},
		{name: "Downstream", args: []string{"--step=first", "--downstream"}, want: []ir.NodeStatus{ir.NodeNotStarted, ir.NodeNotStarted, ir.NodeNotStarted}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			th := test.SetupCommand(t)
			dag := th.DAG(t, `type: graph
steps:
  - id: first
    run: exit 0
  - id: second
    depends: first
    run: exit 1
  - id: third
    depends: second
    run: exit 0
`)
			require.Error(t, th.RunCommandWithError(t, cmd.Start(), test.CmdTest{Args: []string{"start", "--run-id=run-1", dag.Location}}))
			before, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)

			processes := filepath.Join(th.NamespacePaths.ProcDir, dag.ProcGroup(), dag.Name)
			require.NoError(t, os.MkdirAll(processes, 0o750))
			require.NoError(t, os.Chmod(processes, 0o500))
			t.Cleanup(func() { _ = os.Chmod(processes, 0o750) })
			args := slices.Concat([]string{"retry", "--run-id=run-1"}, tt.args, []string{dag.Name})
			err = th.RunCommandWithError(t, cmd.Retry(), test.CmdTest{Args: args})
			require.ErrorContains(t, err, "failed to acquire process handle")

			status, err := th.DAGRunMgr.GetLatestStatus(th.Context, dag.DAG)
			require.NoError(t, err)
			require.NotEqual(t, before.AttemptID, status.AttemptID)
			require.Equal(t, ir.Failed, status.Status)
			require.Contains(t, status.Error, "permission denied")
			require.Equal(t, ir.TriggerTypeRetry, status.TriggerType)
			require.Equal(t, before.Log, status.Log)
			var got []ir.NodeStatus
			for _, node := range status.Nodes {
				got = append(got, node.Status)
			}
			require.Equal(t, tt.want, got)
		})
	}
}
