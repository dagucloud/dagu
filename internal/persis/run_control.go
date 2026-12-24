// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A command reaches a root run through one door:
//
//	submit                            park
//	  lock the run                      lock the run
//	  running: append to its log        answer the commands in the log
//	  parked:  lock the DAG, answer     write the parked status
//	  unlock                            unlock
//
// The locks are always taken in this order: the run, then its DAG. Whoever
// changes a parked run otherwise takes only the lock of the DAG, as versions
// without the lock of the run do. That change first answers a command that a
// run parked without the lock can leave in the log.

// runLockTimeout is how long the lock of a run is waited for. A stop must
// reach its run and a run must end even if the lock is stuck, so both then go
// on without it.
const runLockTimeout = 2 * time.Second

// SubmitCommand gives cmd to the owner of the root DAG-run of attempt, and
// returns the status that the run had. When a stop ends that status, as
// dagrun.StopEndsParked reports, the run is changed on return. A run of a local
// process finds cmd in its control log within seconds, or once its process is
// told to look. Any other run does not take commands.
func (r *DAGRunRepository) SubmitCommand(
	ctx context.Context, attempt dagrun.Attempt, cmd dagrun.Command,
) (*ir.DAGRunStatus, error) {
	log := controlLogOf(attempt)
	defer lockRun(ctx, log)()

	status, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return nil, err
	}
	switch {
	case status.Status == ir.Waiting && !status.Parent.Zero():
		return status, dagrun.ErrWaitingAbortNotRoot
	case dagrun.StopEndsParked(status):
		return status, r.stopParked(ctx, status, cmd)
	case status.Status == ir.Running && (status.WorkerID == "" || status.WorkerID == "local") && log != nil:
		return status, appendCommand(log, cmd)
	}
	return status, nil
}

// appendCommand saves cmd unless the log holds the same request already.
func appendCommand(log dagrun.ControlLog, cmd dagrun.Command) error {
	if saved, _ := log.Commands(); cmd.Stops() && slices.ContainsFunc(saved, dagrun.Command.Stops) {
		return nil
	}
	return log.Append(cmd)
}

// stopParked ends the parked root run that status describes. It fails,
// changing nothing, when the run has left that state.
func (r *DAGRunRepository) stopParked(ctx context.Context, status *ir.DAGRunStatus, cmd dagrun.Command) error {
	latest, swapped, err := r.CompareAndSwapLatestAttemptStatus(
		ctx, status.DAGRun(), status.AttemptID, status.Status,
		func(latest *ir.DAGRunStatus) error {
			dagrun.AnswerCommands(latest, []dagrun.Command{cmd}, cmd.At)
			return nil
		},
		DAGRunCompareAndSwapOptions{},
	)
	waiting := status.Status == ir.Waiting
	switch {
	case err != nil && waiting:
		return fmt.Errorf("stop waiting dag-run %s: %w", status.DAGRun(), err)
	case err != nil:
		return fmt.Errorf("cancel failed auto-retry pending DAG-run: %w", err)
	case swapped && waiting:
		r.abortWaitingSubRuns(ctx, latest)
		return nil
	case swapped, latest != nil && latest.Status == ir.Aborted && latest.Desired == ir.DesiredStop:
		return nil
	case !waiting:
		return &dagrun.FailedAutoRetryCancelStateChangedError{CurrentStatus: latest}
	case latest == nil:
		return dagrun.ErrWaitingAbortStateChanged
	default:
		return fmt.Errorf("%w (status: %s)", dagrun.ErrWaitingAbortStateChanged, latest.Status)
	}
}

// ParkAttempt writes the last status of an attempt open for writing. The same
// write answers the commands still in its control log, which can change status.
func ParkAttempt(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) error {
	log := controlLogOf(attempt)
	if log == nil {
		return attempt.Write(ctx, *status)
	}
	defer lockRun(ctx, log)()
	commands, err := log.Commands()
	if err != nil {
		logger.Warn(ctx, "Failed to read the commands of the DAG run", tag.Error(err))
	}
	return writeAnswers(ctx, attempt, log, status, commands)
}

// writeAnswers saves status with the answers to commands, then drops them from
// the log.
func writeAnswers(
	ctx context.Context, attempt dagrun.Attempt, log dagrun.ControlLog, status *ir.DAGRunStatus, commands []dagrun.Command,
) error {
	dagrun.AnswerCommands(status, commands, time.Now())
	if err := attempt.Write(ctx, *status); err != nil {
		return err
	}
	// A command that stays in the log is not applied again, as status holds
	// its answer.
	if err := log.Remove(commands); err != nil {
		logger.Warn(ctx, "Failed to remove the answered commands of the DAG run", tag.Error(err))
	}
	return nil
}

// lockRun takes the lock of the run that log belongs to and returns the
// function that releases it. It gives up after runLockTimeout. A run that is
// out of time still needs the lock to end, so the end of ctx does not matter.
func lockRun(ctx context.Context, log dagrun.ControlLog) func() {
	if log == nil {
		return func() {}
	}
	lockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runLockTimeout)
	defer cancel()
	unlock, err := log.Lock(lockCtx)
	if err != nil {
		logger.Warn(ctx, "Continuing without the lock of the DAG run", tag.Error(err))
		return func() {}
	}
	return func() {
		if err := unlock(); err != nil {
			logger.Warn(ctx, "Failed to release the lock of the DAG run", tag.Error(err))
		}
	}
}

// controlLogOf returns the control log of attempt, or nil when it has none.
func controlLogOf(attempt dagrun.Attempt) dagrun.ControlLog {
	if p, ok := attempt.(interface{ ControlLog() dagrun.ControlLog }); ok {
		return p.ControlLog()
	}
	return nil
}

// runOwner is the process that runs a root DAG-run, as the owner of its
// commands. Every status it writes holds what they asked for so far.
type runOwner struct {
	attempt dagrun.Attempt
	log     dagrun.ControlLog

	// mu orders the writes, so that none drops an answer that is saved.
	mu      sync.Mutex
	desired ir.DesiredState
	answers []ir.CommandAnswer
}

// newRunOwner returns the owner of a run, or nil for a child run, which is
// stopped through its root, and for an attempt without a control log.
func newRunOwner(attempt dagrun.Attempt, ref dagrun.WorkDirRef) *runOwner {
	log := controlLogOf(attempt)
	if log == nil || ref.RootDAGRun != ref.DAGRun {
		return nil
	}
	return &runOwner{attempt: attempt, log: log}
}

// stopRequested reports whether a command asked the run to stop.
func (o *runOwner) stopRequested(ctx context.Context) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.desired == ir.DesiredStop {
		return true
	}
	commands, err := o.log.Commands()
	if err != nil {
		logger.Warn(ctx, "Failed to read the commands of the DAG run", tag.Error(err))
	}
	return slices.ContainsFunc(commands, dagrun.Command.Stops)
}

func (o *runOwner) record(ctx context.Context, status ir.DAGRunStatus) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	status.Desired, status.Answers = o.desired, o.answers
	return o.attempt.Write(ctx, status)
}

func (o *runOwner) answer(ctx context.Context, status ir.DAGRunStatus) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	commands, err := o.log.Commands()
	if len(commands) == 0 {
		return err
	}
	status.Desired, status.Answers = o.desired, o.answers
	if err := writeAnswers(ctx, o.attempt, o.log, &status, commands); err != nil {
		return err
	}
	o.desired, o.answers = status.Desired, status.Answers
	return nil
}

func (o *runOwner) park(ctx context.Context, status *ir.DAGRunStatus) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	status.Desired, status.Answers = o.desired, o.answers
	return ParkAttempt(ctx, o.attempt, status)
}
