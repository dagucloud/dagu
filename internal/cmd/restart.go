// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	// A file that cannot be read, as one that is gone, names its runs by
	// its file name, so its runs still restart from their snapshots.
	name, err := extractDAGName(ctx, args[0])
	if err != nil {
		name = args[0]
	}

	// The scheduler follows the current definition, so it decides whether the
	// DAG is a service. The snapshot of a run decides only once the definition
	// is gone, so a definition that cannot be read is left to the snapshot.
	current, loadErr := ctx.loadDAGArg(args[0])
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
		// A name the namespace lacks, with no runs, is another namespace's.
		if _, elsewhere := errors.AsType[*dagElsewhereError](loadErr); elsewhere && errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			return loadErr
		}
		if err != nil {
			return fmt.Errorf("failed to find the latest execution history for DAG %s: %w", name, err)
		}
	}

	dagStatus, err := attempt.ReadStatus(ctx)
	if err != nil {
		return fmt.Errorf("failed to read status: %w", err)
	}

	dag, readErr := attempt.ReadDAG(ctx)
	// The argument may name the DAG rather than its file, so the file the run
	// came from decides whether the DAG is disabled.
	if readErr == nil {
		if err := runDefinition(ctx, dag).DisabledError(); err != nil {
			return err
		}
	}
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
			Conversations:            ctx.Persistence.DAGRunRepository.Conversations(),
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
			SkillsDir:                ctx.namespaceSkillsDir(),
			DAGRunLogDir:             ctx.namespacePaths().LogDir,
			DAGRunArtifactDir:        ctx.namespacePaths().ArtifactDir,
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
	procs    attemptLiveness
	attempts attemptLister
	dag      *ir.DAG
}

// stopTarget is an attempt a restart stops and the status read from it.
type stopTarget struct {
	attempt dagrun.Attempt
	status  *ir.DAGRunStatus
}

// attemptLiveness reports whether an attempt of a run holds a fresh process
// record.
type attemptLiveness interface {
	IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error)
	// WithLock runs fn while it holds the process group's lock, under which
	// a local run creates an attempt and takes its process record.
	WithLock(ctx context.Context, groupName string, fn func() error) error
}

// attemptLister lists the attempts of a DAG-run, newest first in the order
// the store created them.
type attemptLister interface {
	ListAttempts(ctx context.Context, ref ir.DAGRunRef) ([]dagrun.Attempt, error)
}

// stop stops the target attempt while it still runs, and then each attempt
// of the run that the store created after it, such as a retry that started
// once it ended. It returns when none of them runs. Each attempt is followed
// by its ID and its own file, never looked up again by run ID, as its status
// file can briefly read as another attempt's.
func (s runStopper) stop(ctx context.Context, target stopTarget) error {
	if err := s.stopAttempt(ctx, target); err != nil {
		return fmt.Errorf("failed to stop running DAG: %w", err)
	}
	if err := s.stopNewerAttempts(ctx, target); err != nil {
		return fmt.Errorf("failed to stop running DAG: %w", err)
	}
	return nil
}

// stopNewerAttempts stops each attempt that the store created after the
// target and returns once none of them runs. It lists the attempts again
// after each pass, as another retry can start meanwhile, until a listing
// holds no newer attempt it has not seen end.
func (s runStopper) stopNewerAttempts(ctx context.Context, target stopTarget) error {
	ended := make(map[string]bool)
	for {
		newer, _, err := s.newerAttempts(ctx, target.status.DAGRun(), target.status.AttemptID)
		if err != nil {
			return err
		}
		pending := false
		for _, attempt := range newer {
			if ended[attempt.ID()] {
				continue
			}
			pending = true
			if err := s.stopNewerAttempt(ctx, target, attempt); err != nil {
				return err
			}
			ended[attempt.ID()] = true
		}
		if !pending {
			return nil
		}
	}
}

// newerAttempts returns the attempts of the run that the store created after
// attemptID, newest first. gone reports that the attempt is no longer listed:
// the run was removed, or the attempt was hidden, as a dequeue hides it. An
// attempt that is not listed has no place in the order, so every listed
// attempt is returned then.
func (s runStopper) newerAttempts(ctx context.Context, ref ir.DAGRunRef, attemptID string) (newer []dagrun.Attempt, gone bool, err error) {
	attempts, err := s.attempts.ListAttempts(ctx, ref)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("failed to list the attempts of dag-run %s: %w", ref.ID, err)
	}
	i := slices.IndexFunc(attempts, func(attempt dagrun.Attempt) bool {
		return attempt.ID() == attemptID
	})
	if i < 0 {
		return attempts, true, nil
	}
	return attempts[:i], false, nil
}

// stopNewerAttempt stops an attempt created after the target and returns
// once it ended. An attempt whose status does not read, as one that is being
// created or whose file is being replaced, is waited for: on this host while
// it holds a fresh process record, which a run takes before it writes its
// first status, and for a run on a worker until its status reads.
func (s runStopper) stopNewerAttempt(ctx context.Context, target stopTarget, attempt dagrun.Attempt) error {
	for {
		status, err := attempt.ReadStatus(ctx)
		if err == nil {
			return s.stopAttempt(ctx, stopTarget{attempt: attempt, status: status})
		}
		if isLocalRun(target.status) {
			// Under the lock, an attempt that a local run is creating has its
			// record already, or does not exist yet.
			var alive bool
			aliveErr := s.procs.WithLock(ctx, s.dag.ProcGroup(), func() error {
				var err error
				alive, err = s.procs.IsAttemptAlive(ctx, s.dag.ProcGroup(), target.status.DAGRun(), attempt.ID())
				return err
			})
			if aliveErr != nil {
				return fmt.Errorf("failed to check whether dag-run %s is alive: %w", target.status.DAGRunID, errors.Join(err, aliveErr))
			}
			if !alive {
				return nil
			}
			// A live attempt whose status does not read can still take a stop
			// through its socket.
			if err := s.cli.StopAttempt(ctx, s.dag, target.status.DAGRunID, attempt.ID()); err != nil && !retryLocalStop(err) {
				return err
			}
		} else {
			// A worker attempt ends once a newer one supersedes it or it is
			// no longer listed. Only a status not yet readable is waited for.
			newer, gone, listErr := s.newerAttempts(ctx, target.status.DAGRun(), attempt.ID())
			if listErr != nil {
				return listErr
			}
			if gone || len(newer) > 0 {
				return nil
			}
			if !statusMissing(err) {
				return fmt.Errorf("failed to read the status of attempt %s: %w", attempt.ID(), err)
			}
		}
		if err := waitStopPoll(ctx); err != nil {
			return err
		}
	}
}

// A local agent can see the marker even when syncing its directory failed.
// Keep polling the attempt and retrying the stop until it exits, just as
// when its status is briefly unavailable. A worker may not see the marker.
func retryLocalStop(err error) bool {
	return errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrStopSyncUnconfirmed)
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
		// did not reach it, and is sent again on the next check. One that
		// finds the attempt's directory gone met a removed run, which the
		// next check sees.
		if err := s.cli.StopAttempt(ctx, s.dag, st.DAGRunID, st.AttemptID); err != nil && !errors.Is(err, os.ErrNotExist) && (!isLocalRun(st) || !retryLocalStop(err)) {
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
		return s.isWorkerAttemptRunning(ctx, st, own, ownErr)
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
	// Once the attempt released its record, a status that cannot be parsed
	// will not read again.
	if ownErr != nil && !statusMissing(ownErr) {
		return false, fmt.Errorf("failed to read the status of attempt %s: %w", st.AttemptID, ownErr)
	}
	// A process that hosts runs in itself outlives them, so its identity
	// counts only while the attempt is still listed as the run's newest.
	newer, gone, listErr := s.newerAttempts(ctx, st.DAGRun(), st.AttemptID)
	if listErr != nil {
		return false, listErr
	}
	if gone || len(newer) > 0 {
		return false, nil
	}
	matched, _, _ := procutil.MatchesStartTime(int(st.PID), st.PIDStartedAt)
	return matched, nil
}

// isWorkerAttemptRunning reports whether a worker attempt still runs once the
// run's latest status turned out to be another attempt's, or unreadable. No
// record on this host tells whether a worker attempt runs. A newer attempt
// supersedes it, and the coordinator then rejects its final report, so its
// status can read running for good. An attempt that is no longer listed, as
// in a removed run or after a dequeue hid it, has no status left to read.
// Otherwise its own status decides, and a status file that is missing,
// as while it is replaced, is waited for until it reads again.
func (s runStopper) isWorkerAttemptRunning(ctx context.Context, st, own *ir.DAGRunStatus, ownErr error) (bool, error) {
	newer, gone, err := s.newerAttempts(ctx, st.DAGRun(), st.AttemptID)
	switch {
	case err != nil:
		return false, err
	case gone || len(newer) > 0:
		return false, nil
	case ownErr == nil:
		return own.Status == ir.Running, nil
	case statusMissing(ownErr):
		return true, nil
	default:
		return false, fmt.Errorf("failed to read the status of attempt %s: %w", st.AttemptID, ownErr)
	}
}

// statusMissing reports whether a status read failed because the attempt has
// no status to read yet: its file does not exist, as while it is replaced, or
// holds no complete line, as before the first write of a new attempt. A file
// whose records cannot be parsed is not missing.
func statusMissing(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, dagrun.ErrNoStatusData)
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
