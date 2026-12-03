// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/procutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/spf13/cobra"
)

func Restart() *cobra.Command {
	return NewCommand(
		&cobra.Command{
			Use:   "restart [flags] <DAG name>",
			Short: "Restart a running DAG-run with a new ID",
			Long: `Stop a currently running DAG-run and immediately restart it with the same configuration but with a new DAG-run ID.

It first gracefully stops the active DAG-run, ensuring all resources are properly released, then
initiates a new DAG-run with identical parameters.

Flags:
  --run-id string (optional) Unique identifier of the DAG-run to restart. If not provided,
                             the command will find the current running DAG-run by the given DAG name.

Example:
  dagu restart --run-id=abc123 my_dag
`,
			Args: cobra.ExactArgs(1),
		}, restartFlags, runRestart,
	)
}

var restartFlags = []commandLineFlag{dagRunIDFlagRestart, scheduleTimeFlag, scheduledAtFlag}

func runRestart(ctx *Context, args []string) error {
	if ctx.IsRemote() {
		return remoteRunRestart(ctx, args)
	}
	dagRunID, err := ctx.StringParam("run-id")
	if err != nil {
		return fmt.Errorf("failed to get dag-run ID: %w", err)
	}
	name := args[0]

	// The scheduler follows the current definition, so it decides whether the
	// DAG is a service. The snapshot of a run decides only once the definition
	// is gone.
	current, loadErr := spec.Load(ctx, args[0], ctx.projectLoadOptions()...)
	if loadErr == nil && current.RestartPolicy.Enabled() {
		return errRestartServiceDAG(current.Name, current.RestartPolicy)
	}

	var attempt dagrun.Attempt
	if dagRunID != "" {
		// Retrieve the previous run for the specified dag-run ID.
		dagRunRef := ir.NewDAGRunRef(name, dagRunID)
		attempt, err = ctx.Persistence.DAGRunRepository.FindAttempt(ctx, dagRunRef)
		if err != nil {
			return fmt.Errorf("failed to find the run for dag-run ID %s: %w", dagRunID, err)
		}
	} else {
		attempt, err = ctx.Persistence.DAGRunRepository.LatestAttempt(ctx, name, persis.DAGRunLatestAttemptOptions{})
		if err != nil {
			return fmt.Errorf("failed to find the latest execution history for DAG %s: %w", name, err)
		}
	}

	dagStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return fmt.Errorf("failed to read status: %w", err)
	}

	dag, readErr := attempt.ReadDAG(ctx)
	if readErr == nil && loadErr != nil && dag.RestartPolicy.Enabled() {
		return errRestartServiceDAG(dag.Name, dag.RestartPolicy)
	}

	if dagStatus.Status != ir.Running {
		return fmt.Errorf("DAG %s is not running, current status: %s", name, dagStatus.Status)
	}
	if readErr != nil {
		return fmt.Errorf("failed to read DAG from execution history: %w", readErr)
	}

	dag, err = ctx.restoreRunDAG(dag, dagStatus)
	if err != nil {
		return fmt.Errorf("failed to restore DAG from status: %w", err)
	}

	slot, err := runSlotParams(ctx, dag, dagStatus.ProfileName, false)
	if err != nil {
		return err
	}
	// The restarted run is for the same slot unless the flags name another.
	if slot.scheduleTime == "" {
		slot = runSlot{scheduleTime: dagStatus.ScheduleTime, window: dagStatus.ScheduleWindow()}
	}
	// Without a slot, the restarted run settles its slot and dates when it
	// starts, after the restart wait. They are checked now, so a restart
	// whose dates cannot resolve is refused before the original run stops.
	dates, err := slotDates(ctx, dag, dagStatus.ProfileName, withDefaultSlot(ctx, dag, dagStatus.ProfileName, slot))
	if err != nil {
		return err
	}
	if slot.scheduleTime == "" {
		dates = nil
	}
	opts := runOptions{
		triggerType:    ir.TriggerTypeUnknown,
		scheduleTime:   slot.scheduleTime,
		scheduleWindow: slot.window,
		dates:          dates,
		profileName:    dagStatus.ProfileName,
		definitionID:   dagStatus.DAGDefinitionID(),
		noReuse:        dagStatus.NoReuse,
		targetNodes:    dagStatus.TargetNodes,
	}
	// A slot an operator names makes the run manual, so the scheduler reads
	// it by when it ran and it cannot stand in for the scheduler's run.
	if slot.operatorChosen {
		opts.triggerType = ir.TriggerTypeManual
	}
	// The attempt it read is stopped by its ID, which reaches a run on a
	// worker too, where no local process holds it.
	if err := handleRestartProcess(ctx, dag, stopTarget{attempt: attempt, status: dagStatus}, dagStatus.BoundWorker, opts); err != nil {
		return fmt.Errorf("restart process failed for DAG %s: %w", dag.Name, err)
	}

	return nil
}

// errRestartServiceDAG rejects the restart of a DAG that sets restart_policy:
// the scheduler starts its runs, and a run started by the command next to them
// would race with the scheduler's own restart.
func errRestartServiceDAG(name string, policy ir.RestartPolicy) error {
	return fmt.Errorf(
		"DAG %s sets restart_policy %q, so the scheduler starts its runs: stop the running run instead "+
			"(with unless-stopped, start the DAG again after the stop)",
		name, policy,
	)
}

// handleRestartProcess stops the attempt old and starts a new run where the
// rules place it. A run started bound to the worker node admitted restarts
// on that worker.
func handleRestartProcess(
	ctx *Context,
	d *ir.DAG,
	old stopTarget,
	admitted string,
	opts runOptions,
) error {
	placement, err := placeRun(ctx, d, opts.targetNodes, admitted)
	if err != nil {
		return err
	}
	// The coordinator, and the worker of a bound run, are checked before the
	// run stops, so a restart that cannot dispatch stops nothing.
	if placement.dispatched() {
		if err := requireWorkerOnline(ctx, placement.client, placement.worker); err != nil {
			return err
		}
	}
	opts.boundWorker = placement.worker
	stopper := runStopper{
		cli:      ctx.DAGRunMgr,
		procs:    ctx.Persistence.ProcRepository,
		attempts: ctx.Persistence.DAGRunRepository,
		dag:      d,
	}
	if err := stopper.stop(ctx, old); err != nil {
		return err
	}

	if d.RestartWait > 0 {
		logger.Info(ctx, "Waiting for restart", tag.Duration(d.RestartWait))
		time.Sleep(d.RestartWait)
	}

	newDagRunID, err := genRunID()
	if err != nil {
		return fmt.Errorf("failed to generate dag-run ID: %w", err)
	}
	opts.root = ir.NewDAGRunRef(d.Name, newDagRunID)
	if placement.dispatched() {
		return dispatchToCoordinatorAndWait(ctx, d, newDagRunID, opts, placement.client)
	}

	return withPreparedLocalExecution(
		ctx,
		d,
		newDagRunID,
		opts,
		func(execCtx context.Context) (dagrun.Attempt, error) {
			return ctx.Persistence.DAGRunRepository.CreateAttempt(execCtx, d, time.Now(), newDagRunID, persis.DAGRunCreateAttemptOptions{})
		},
		func(preparedAttempt dagrun.Attempt) error {
			return executeDAGWithRunID(ctx, ctx.DAGRunMgr, d, newDagRunID, opts, preparedAttempt)
		},
	)
}

// executeDAGWithRunID executes a DAG with a pre-generated run ID.
func executeDAGWithRunID(
	ctx *Context,
	cli runtime.Manager,
	dag *ir.DAG,
	dagRunID string,
	opts runOptions,
	preparedAttempt dagrun.Attempt,
) error {
	logFile, err := ctx.OpenLogFile(dag, dagRunID)
	if err != nil {
		return fmt.Errorf("failed to initialize log file: %w", err)
	}
	defer func() {
		_ = logFile.Close()
	}()

	ctx.LogToFile(logFile)

	ctx.Context = logger.WithValues(ctx.Context, tag.DAG(dag.Name), tag.RunID(dagRunID))

	logger.Info(ctx, "Dag-run restart initiated", tag.File(logFile.Name()))

	artifactDir, err := ctx.GenArtifactDir(dag, dagRunID)
	if err != nil {
		return fmt.Errorf("failed to initialize artifact directory: %w", err)
	}

	dr, err := ctx.dagRepository(dagRepositoryConfig{
		SearchPaths: []string{filepath.Dir(dag.Location)},
	})
	if err != nil {
		return fmt.Errorf("failed to initialize DAG store: %w", err)
	}

	as := ctx.runtimeStores()
	extraEnvs, err := prepareDAGTools(ctx, dag)
	if err != nil {
		return err
	}
	runState := withJobReports(ctx, persis.NewRunStateStore(ctx.Persistence.DAGRunRepository, preparedAttempt),
		jobRun{workerID: "local", keepTrigger: true})

	agentInstance := agent.New(
		dagRunID,
		dag,
		filepath.Dir(logFile.Name()),
		logFile.Name(),
		cli,
		dr,
		agent.Options{
			Dry:                      false,
			ExtraEnvs:                extraEnvs,
			AttemptID:                agentAttemptID("", preparedAttempt),
			RunStateStore:            runState,
			StateStore:               ctx.Persistence.StateStore,
			MaterializationStore:     as.MaterializationStore,
			NoReuse:                  opts.noReuse,
			DAGDefinitionID:          opts.definitionID,
			ProfileName:              opts.profileName,
			TriggerType:              opts.triggerType,
			ParallelItem:             parallelItemFromEnv(dag.Env),
			SecretStore:              as.SecretStore,
			SecretReferenceResolver:  as.SecretResolver,
			ConnectionChecker:        as.Connections,
			ProfileStore:             as.ProfileStore,
			ProfileResolver:          as.ProfileResolver,
			NodeSelector:             as.Nodes,
			HostKeys:                 as.HostKeys,
			TargetNodes:              opts.targetNodes,
			ServiceRegistry:          ctx.Persistence.ServiceRegistry,
			SubWorkflowRunnerFactory: ctx.SubWorkflowRunnerFactory(as, "local"),
			RootDAGRun:               ir.NewDAGRunRef(dag.Name, dagRunID),
			PeerConfig:               ctx.Config.Core.Peer,
			DefaultExecMode:          ctx.Config.DefaultExecMode,
			ScheduleTime:             opts.scheduleTime,
			ScheduleWindow:           opts.scheduleWindow,
			Dates:                    opts.dates,
			ArtifactDir:              artifactDir,
			DAGRunLogDir:             ctx.projectPaths().LogDir,
			DAGRunArtifactDir:        ctx.projectPaths().ArtifactDir,
		})

	ctx.LogToFile(logFile)
	listenSignals(ctx, agentInstance)
	if err := agentInstance.Run(ctx); err != nil {
		if !ctx.Quiet {
			agentInstance.PrintSummary(ctx)
		}
		return fmt.Errorf("dag-run failed: %w", err)
	}

	return nil
}

// restartStopPollInterval is how often a restart checks a run it stops.
const restartStopPollInterval = 100 * time.Millisecond

// runStopper stops the attempts of a DAG-run for a restart.
type runStopper struct {
	cli      runtime.Manager
	procs    runLiveness
	attempts attemptFinder
	dag      *ir.DAG
}

// stopTarget is an attempt a restart stops and the status read from it.
type stopTarget struct {
	attempt dagrun.Attempt
	status  *ir.DAGRunStatus
}

// runLiveness reports whether a run, or one attempt of it, holds a fresh
// process record.
type runLiveness interface {
	IsRunAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef) (bool, error)
	IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error)
}

// attemptFinder finds the latest attempt of a DAG-run.
type attemptFinder interface {
	FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error)
}

// stop stops the target attempt while it still runs, and then any retry of
// the run that runs once it ended. It returns when none runs. Each attempt is
// followed by its ID and its own file, never looked up again by run ID, as
// its status file can briefly read as an earlier attempt's.
func (s runStopper) stop(ctx context.Context, target stopTarget) error {
	for next := &target; next != nil; {
		if err := s.stopAttempt(ctx, *next); err != nil {
			return fmt.Errorf("failed to stop running DAG: %w", err)
		}
		retry, err := s.runningRetry(ctx, *next)
		if err != nil {
			return fmt.Errorf("failed to stop running DAG: %w", err)
		}
		next = retry
	}
	return nil
}

// stopAttempt stops the attempt while it runs and returns once it no longer
// does.
//
// A local attempt's status file can briefly hold no status: the run replaces
// the file when it compacts it, and on Windows a read during the replace
// finds no file. The run's latest status then belongs to an earlier attempt,
// or to none, and the stop leaves that attempt alone.
func (s runStopper) stopAttempt(ctx context.Context, target stopTarget) error {
	st := target.status
	for {
		running, err := s.isRunning(ctx, target)
		if err != nil {
			return err
		}
		if !running {
			return nil
		}

		// A stop that finds no status for the attempt and no socket to reach
		// did not reach it, and is sent again on the next check.
		if err := s.cli.StopAttempt(ctx, s.dag, st.DAGRunID, st.AttemptID); err != nil && (!isLocalRun(st) || !errors.Is(err, dagrun.ErrNoStatusData)) {
			return err
		}

		if err := waitStopPoll(ctx); err != nil {
			return err
		}
	}
}

// isRunning reports whether the target attempt still runs: by the run's
// current status while that is the attempt's, and otherwise by the
// attempt's own file. The run releases a local attempt's process record only
// after it closes that file, so while the file cannot be read either, the
// attempt runs as long as the record is fresh or, as for a stale-run repair,
// its process lives.
func (s runStopper) isRunning(ctx context.Context, target stopTarget) (bool, error) {
	st := target.status
	dagStatus, err := s.cli.GetCurrentStatus(ctx, s.dag, st.DAGRunID)
	if err == nil && dagStatus.AttemptID == st.AttemptID {
		return dagStatus.Status == ir.Running, nil
	}
	// A retry may be the latest attempt once this one ended, and a process
	// that hosts runs in itself outlives the attempts it ran.
	own, ownErr := target.attempt.ReadStatus(ctx)
	if !isLocalRun(st) {
		switch {
		case ownErr == nil:
			return own.Status == ir.Running, nil
		case err != nil:
			return false, fmt.Errorf("failed to get current status: %w", err)
		default:
			// The latest status is another attempt's while this one's file
			// cannot be read, as while it is replaced.
			return true, nil
		}
	}
	if ownErr == nil && own.Status != ir.Running {
		return false, nil
	}
	alive, aliveErr := s.procs.IsAttemptAlive(ctx, s.dag.ProcGroup(), st.DAGRun(), st.AttemptID)
	if aliveErr != nil {
		return false, fmt.Errorf("failed to check whether dag-run %s is alive: %w", st.DAGRunID, errors.Join(err, aliveErr))
	}
	if alive {
		return true, nil
	}
	matched, _, _ := procutil.MatchesStartTime(int(st.PID), st.PIDStartedAt)
	return matched, nil
}

// runningRetry returns a retry of the run, a later attempt than the ended
// one, that runs, or nil when none does.
//
// For a local run, a latest status that is not a running retry is accepted
// only once no attempt of the run holds a fresh process record. The ended
// attempt holds one until it closes its status file, and while a file is
// replaced the latest status can belong to an earlier attempt. For a run on
// a worker, the ended attempt's final status was read, and a read that fails
// while that file is replaced does not undo it.
func (s runStopper) runningRetry(ctx context.Context, ended stopTarget) (*stopTarget, error) {
	st := ended.status
	for {
		dagStatus, err := s.cli.GetCurrentStatus(ctx, s.dag, st.DAGRunID)
		candidate := err == nil && dagStatus.Status == ir.Running && dagStatus.AttemptID != st.AttemptID
		retry := false
		if candidate {
			var retryErr error
			if retry, retryErr = s.isRetry(ctx, ended, dagStatus); retryErr != nil {
				return nil, retryErr
			}
		}
		switch {
		case retry:
			attempt, findErr := s.attempts.FindAttempt(ctx, dagStatus.DAGRun())
			if findErr == nil && attempt.ID() == dagStatus.AttemptID {
				return &stopTarget{attempt: attempt, status: dagStatus}, nil
			}
		case !isLocalRun(st):
			if !candidate {
				return nil, nil
			}
		default:
			alive, aliveErr := s.procs.IsRunAlive(ctx, s.dag.ProcGroup(), st.DAGRun())
			if aliveErr != nil {
				return nil, fmt.Errorf("failed to check whether dag-run %s is alive: %w", st.DAGRunID, errors.Join(err, aliveErr))
			}
			if !alive {
				return nil, nil
			}
		}
		if err := waitStopPoll(ctx); err != nil {
			return nil, err
		}
	}
}

// isRetry reports whether the running attempt is a later attempt than the
// ended one, and not an earlier one that read as the latest while the ended
// attempt's file was replaced. A local retry holds a fresh process record
// from before it runs, which an earlier attempt that only reads as running
// lacks. For a run on a worker, the running attempt read as the latest while
// the ended attempt's own file reads, so it is the later one.
func (s runStopper) isRetry(ctx context.Context, ended stopTarget, running *ir.DAGRunStatus) (bool, error) {
	if isLocalRun(running) {
		alive, err := s.procs.IsAttemptAlive(ctx, s.dag.ProcGroup(), running.DAGRun(), running.AttemptID)
		if err != nil {
			return false, fmt.Errorf("failed to check whether dag-run %s is alive: %w", running.DAGRunID, err)
		}
		return alive, nil
	}
	_, err := ended.attempt.ReadStatus(ctx)
	return err == nil, nil
}

// waitStopPoll waits one poll interval, or returns the context's error once
// it ends.
func waitStopPoll(ctx context.Context) error {
	timer := time.NewTimer(restartStopPollInterval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// isLocalRun reports whether the run's process runs on this host.
func isLocalRun(status *ir.DAGRunStatus) bool {
	return status.WorkerID == "" || status.WorkerID == "local"
}

// requireWorkerOnline fails unless the coordinator answers and the worker
// sent a heartbeat recently enough for a dispatch to reach it. An empty
// worker requires only the coordinator. The worker can still be lost while
// the run stops and during restart_wait_sec; the dispatch then fails as
// offline.
func requireWorkerOnline(ctx context.Context, cli coordinator.Client, worker string) error {
	workers, err := cli.GetWorkers(ctx)
	switch {
	case err != nil && worker == "":
		return fmt.Errorf("failed to reach the coordinator: %w", err)
	case err != nil:
		return fmt.Errorf("failed to reach the coordinator of worker node %q: %w", worker, err)
	case worker == "":
		return nil
	}
	now := time.Now()
	if !slices.ContainsFunc(workers, func(w *coordinatorv1.WorkerInfo) bool {
		// The coordinator lists stale heartbeats until it sweeps them, so the
		// check applies the freshness rule its dispatch applies.
		return w.GetWorkerId() == worker && dispatch.WorkerHeartbeatFresh(dispatch.WorkerHeartbeatRecord{
			WorkerID:        w.GetWorkerId(),
			LastHeartbeatAt: time.Unix(w.GetLastHeartbeatAt(), 0).UnixMilli(),
		}, now, dispatch.DefaultStaleWorkerHeartbeatThreshold)
	}) {
		return fmt.Errorf("worker node %q is offline", worker)
	}
	return nil
}
