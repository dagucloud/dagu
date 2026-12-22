// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

func TestClearStartupClaim(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late=%t", late), func(t *testing.T) {
			th := test.SetupCommand(t, test.WithBuiltExecutable())
			dag := th.DAG(t, `name: startup
steps:
  - name: a
    run: echo clear
`)
			att, err := th.DAGRunRepository.CreateAttempt(th.Context, dag.DAG, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			st := ir.InitialStatus(dag.DAG)
			st.AttemptID, st.DAGRunID, st.ClearSource = att.ID(), "run", "previous"
			st.Log = filepath.Join(th.Config.Paths.LogDir, "startup.log")
			published := time.Now()
			if late {
				published = published.Add(-time.Minute)
			}
			st.StartedAt = stringutil.FormatTime(published)
			writeStatus(t, th.Context, att, st)
			out, runErr := test.RunBuiltCLICommand(t, th.Helper, []string{runenv.EnvKeyClearAttempt + "=" + att.ID()}, "retry", "--run-id=run", dag.Location)
			got, err := att.ReadStatusUncached(th.Context)
			require.NoError(t, err)
			if late {
				require.Error(t, runErr, string(out))
				require.Equal(t, ir.Failed, got.Status, string(out))
				require.Empty(t, got.Nodes[0].ExecutionID)
				require.Contains(t, got.Error, "timed out")
			} else {
				require.NoError(t, runErr, string(out))
				require.Equal(t, ir.Succeeded, got.Status, string(out))
				require.NotEmpty(t, got.Nodes[0].ExecutionID)
			}
		})
	}
}

func TestQueueRetryStatuslessAttempt(t *testing.T) {
	for _, mode := range []string{"manual", "auto", "resume", "owned", "wrong-source"} {
		t.Run(mode, func(t *testing.T) {
			th := test.SetupCommand(t, test.WithBuiltExecutable())
			dag := th.DAG(t, `name: queued-orphan
steps:
  - name: a
    run: echo recovered
`)
			ctx, repo := th.Context, th.DAGRunRepository
			att, err := repo.CreateAttempt(ctx, dag.DAG, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
			require.NoError(t, err)
			st := ir.InitialStatus(dag.DAG)
			st.AttemptID, st.DAGRunID, st.Status = att.ID(), "run", ir.Queued
			st.TriggerType, st.Resume, st.QueuedAt = ir.TriggerTypeRetry, mode == "resume", stringutil.FormatTime(time.Now())
			st.Log = filepath.Join(th.Config.Paths.LogDir, "queued.log")
			st.Nodes[0].Status = ir.NodeFailed
			if mode == "auto" {
				st.AutoRetryCount, st.AutoRetryLimit = 1, 2
			}
			if mode == "wrong-source" {
				st.AttemptID = "stale"
			}
			writeStatus(t, ctx, att, st)
			orphan, err := repo.CreateAttempt(ctx, dag.DAG, time.Now().Add(time.Second), "run", persis.DAGRunCreateAttemptOptions{Retry: true})
			require.NoError(t, err)
			if mode == "owned" {
				owner, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), proc.ProcMeta{Name: dag.Name, DAGRunID: "run", AttemptID: orphan.ID(), StartedAt: time.Now().Unix(), RootName: dag.Name, RootDAGRunID: "run"})
				require.NoError(t, err)
				defer func() { require.NoError(t, owner.Stop(ctx)) }()
			}
			out, runErr := test.RunBuiltCLICommand(t, th.Helper, queueDispatchRetryEnv, "retry", "--run-id=run", dag.Location)
			attempts, err := repo.ListAttempts(ctx, st.DAGRun())
			require.NoError(t, err)
			if mode == "owned" || mode == "wrong-source" {
				require.Error(t, runErr, string(out))
				require.Len(t, attempts, 2)
				require.Equal(t, orphan.ID(), attempts[0].ID())
				return
			}
			require.NoError(t, runErr, string(out))
			require.Len(t, attempts, 3)
			got, err := attempts[0].ReadStatusUncached(ctx)
			require.NoError(t, err)
			require.Equal(t, ir.Succeeded, got.Status)
			require.Equal(t, orphan.ID(), attempts[1].ID())
		})
	}
}

func TestClearRunningRetry(t *testing.T) {
	th := test.SetupCommand(t)
	dag := th.DAG(t, `name: abandoned
steps:
  - name: a
    run: echo recovered
`)
	ctx, repo := th.Context, th.DAGRunRepository
	att, err := repo.CreateAttempt(ctx, dag.DAG, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	st := ir.InitialStatus(dag.DAG)
	st.AttemptID, st.DAGRunID, st.ClearSource = att.ID(), "run", "previous"
	st.Status, st.Nodes[0].Status = ir.Running, ir.NodeRunning
	st.StartedAt = stringutil.FormatTime(time.Now().Add(-time.Hour))
	st.Log = filepath.Join(th.Config.Paths.LogDir, "abandoned.log")
	writeStatus(t, ctx, att, st)
	owner, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), proc.ProcMeta{Name: dag.Name, DAGRunID: "run", AttemptID: att.ID(), StartedAt: time.Now().Unix(), RootName: dag.Name, RootDAGRunID: "run"})
	require.NoError(t, err)
	args := test.CmdTest{Args: []string{"retry", "--run-id=run", dag.Location}}
	err = th.RunCommandWithError(t, cmd.Retry(), args)
	require.NoError(t, owner.Stop(ctx))
	require.Error(t, err)
	owned, err := att.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Running, owned.Status)
	th.RunCommand(t, cmd.Retry(), args)
	latest, err := repo.FindAttempt(ctx, st.DAGRun())
	require.NoError(t, err)
	require.NotEqual(t, att.ID(), latest.ID())
	got, err := latest.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, got.Status)
}

func TestRetryStatuslessAttempt(t *testing.T) {
	th := test.SetupCommand(t)
	dag := th.DAG(t, `name: orphan
steps:
  - name: a
    run: echo recovered
`)
	ctx, repo := th.Context, th.DAGRunRepository
	att, err := repo.CreateAttempt(ctx, dag.DAG, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	st := ir.InitialStatus(dag.DAG)
	st.AttemptID, st.DAGRunID, st.Status = att.ID(), "run", ir.Failed
	st.Log = filepath.Join(th.Config.Paths.LogDir, "orphan.log")
	st.Nodes[0].Status = ir.NodeFailed
	writeStatus(t, ctx, att, st)
	orphan, err := repo.CreateAttempt(ctx, dag.DAG, time.Now().Add(time.Second), "run", persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	owner, err := th.ProcRepository.Acquire(ctx, dag.ProcGroup(), proc.ProcMeta{Name: dag.Name, DAGRunID: "run", AttemptID: orphan.ID(), StartedAt: time.Now().Unix(), RootName: dag.Name, RootDAGRunID: "run"})
	require.NoError(t, err)
	args := test.CmdTest{Args: []string{"retry", "--run-id=run", dag.Location}}
	err = th.RunCommandWithError(t, cmd.Retry(), args)
	require.NoError(t, owner.Stop(ctx))
	require.Error(t, err)
	th.RunCommand(t, cmd.Retry(), args)
	attempts, err := repo.ListAttempts(ctx, st.DAGRun())
	require.NoError(t, err)
	require.Len(t, attempts, 3)
	got, err := attempts[0].ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, got.Status)
	require.Equal(t, orphan.ID(), attempts[1].ID())
}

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
		logPath := filepath.Join(th.Config.Paths.LogDir, "queued-retry-test.log")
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
		logPath := filepath.Join(th.Config.Paths.LogDir, "queued-retry-live-source-test.log")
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
		logPath := filepath.Join(th.Config.Paths.LogDir, "queue-dispatch-run", "queue-dispatch-test.log")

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
		logPath := filepath.Join(th.Config.Paths.LogDir, "queue-dispatch-retry-disabled.log")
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
		logPath := filepath.Join(th.Config.Paths.LogDir, "queue-dispatch-retry-test.log")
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
			th.Config.Paths.LogDir,
			th.Config.Paths.ArtifactDir,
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
			LogBaseDir:       th.Config.Paths.LogDir,
			ArtifactBaseDir:  th.Config.Paths.ArtifactDir,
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
