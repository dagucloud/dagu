// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// A command reaches a run through one door:
//
//	submit                            park
//	  running: append to its log        lock the run
//	           ring its process         answer the commands in the log
//	           wait until unlocked      write the parked status
//	  parked:  lock the DAG, answer     unlock
//
// So a run reads a command before it parks, or the sender finds the run parked.
// A stop waits for nothing before it rings, and a sender never holds the lock
// of the run, so the end of a run does not wait for it. A run that parks applies
// a stop, and refuses a command about a step: only the sender can continue the
// run after that, so it then changes the parked run itself.
//
// A run on a worker has no control log of its own. The coordinator passes the
// commands on with its heartbeats, and takes the lock when the run parks: it saves
// no last status that lacks an answer, so the worker answers and reports again.
//
// Whoever changes a parked run takes the lock of the DAG, as older versions do. That
// change first answers a command that a run parked without its lock can leave
// in the log. Only the coordinator holds both locks, that of the run first: to save
// a run that waits, and to change a waiting child run for its owner on a worker. Then
// it holds the lock of the owner, which cannot park or end meanwhile, and takes that of
// the DAG of the root run, under which its child runs are stored.

// runLockTimeout is how long the lock of a run is waited for. A run must end,
// and a stop must return, even if the lock is stuck, so both then go on
// without it.
const runLockTimeout = 2 * time.Second

// ringInterval is the time between two calls of a run that has not answered.
const ringInterval = 500 * time.Millisecond

var errTooManyCommands = errors.New("too many commands wait for an answer of the DAG-run")

// SubmitCommand gives cmd to the owner of the root DAG-run of attempt, and
// returns the status that the run had. When a stop ends that status, as
// dagrun.StopEndsParked reports, the run is changed on return. For any other
// run it calls ring, which tells the run to stop, and returns its error. A run
// of a local process also finds cmd in its control log, within seconds.
func (r *DAGRunRepository) SubmitCommand(
	ctx context.Context, attempt dagrun.Attempt, cmd dagrun.Command, ring func() error,
) (*ir.DAGRunStatus, error) {
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		logger.Warn(ctx, "Failed to read the DAG run to send it a command", tag.Error(err))
		return nil, ring()
	}
	log := controlLogOf(attempt)
	switch {
	case status.Status == ir.Waiting && !status.Parent.Zero():
		return status, dagrun.ErrWaitingAbortNotRoot
	case dagrun.StopEndsParked(status):
		return status, r.stopParked(ctx, status, cmd)
	case log == nil || status.Status != ir.Running || status.WorkerID != "" && status.WorkerID != "local":
		return status, ring()
	}

	if err := appendCommand(log, cmd); err != nil {
		logger.Warn(ctx, "Failed to save a command for the DAG run", tag.Error(err))
	}
	ringErr := ring()
	// The run may have read its log before cmd was in it, and parked since.
	awaitUnlock(ctx, log)
	if latest, err := attempt.ReadStatusUncached(ctx); err == nil && dagrun.StopEndsParked(latest) {
		return latest, r.stopParked(ctx, latest, cmd)
	}
	return status, ringErr
}

// SubmitStepCommand gives cmd, which is about a step, to the running DAG-run of
// attempt and returns the answer. It calls ring, which makes the run read its
// control log, until the answer is there. Without an answer by the end of ctx it
// returns dagrun.ErrCommandPending, and the run can still apply cmd. After any
// other error it cannot: dagrun.ErrStepsEnded tells that the run only finishes,
// and dagrun.ErrCommandUnsupported that it reads no commands.
func (r *DAGRunRepository) SubmitStepCommand(
	ctx context.Context, attempt dagrun.Attempt, cmd dagrun.Command, ring func() error,
) (ir.CommandAnswer, error) {
	log := controlLogOf(attempt)
	if log == nil {
		return ir.CommandAnswer{}, dagrun.ErrCommandUnsupported
	}
	saved, err := log.Commands()
	if err != nil {
		return ir.CommandAnswer{}, err
	}
	if len(saved) >= dagrun.MaxAnswers {
		return ir.CommandAnswer{}, errTooManyCommands
	}
	if err := log.Append(cmd); err != nil {
		return ir.CommandAnswer{}, err
	}
	// Nobody applies cmd once it is withdrawn, or once the run has parked.
	withdraw := func() {
		if err := log.Remove([]dagrun.Command{cmd}); err != nil {
			logger.Warn(ctx, "Failed to withdraw a command from the DAG run", tag.Error(err))
		}
	}
	for {
		ringErr := ring()
		if errors.Is(ringErr, dagrun.ErrCommandUnsupported) {
			withdraw()
			return ir.CommandAnswer{}, ringErr
		}
		awaitUnlock(ctx, log)
		// The answer can be there when ctx ends.
		status, err := attempt.ReadStatusUncached(context.WithoutCancel(ctx))
		if err == nil {
			for _, answer := range status.Answers {
				if answer.ID == cmd.ID {
					return answer, nil
				}
			}
			if status.Status != ir.Running {
				withdraw()
				return dagrun.RefuseParked(cmd, status.Status), nil
			}
		}
		if errors.Is(ringErr, dagrun.ErrStepsEnded) {
			withdraw()
			return ir.CommandAnswer{}, ringErr
		}
		select {
		case <-time.After(ringInterval):
		case <-ctx.Done():
			return ir.CommandAnswer{}, dagrun.ErrCommandPending
		}
	}
}

// awaitUnlock waits for a run that is parking, but not for a stuck lock.
func awaitUnlock(ctx context.Context, log dagrun.ControlLog) {
	waitCtx, cancel := context.WithTimeout(ctx, runLockTimeout)
	defer cancel()
	if err := log.AwaitUnlock(waitCtx); err != nil && ctx.Err() == nil {
		logger.Warn(ctx, "Continuing without the lock of the DAG run", tag.Error(err))
	}
}

// appendCommand saves cmd unless the log holds the same request already.
func appendCommand(log dagrun.ControlLog, cmd dagrun.Command) error {
	if saved, _ := log.Commands(); cmd.Stops() && slices.ContainsFunc(saved, dagrun.Command.Stops) {
		return nil
	}
	return log.Append(cmd)
}

// stopParked ends the parked root run that status describes. It fails,
// changing nothing, when the run has left that state for another than aborted.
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
	case swapped, latest != nil && latest.Status == ir.Aborted:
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
// write answers the commands in its control log, which can change status. The
// caller has called LockRun.
func ParkAttempt(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) error {
	log := controlLogOf(attempt)
	if log == nil {
		return attempt.Write(ctx, *status)
	}
	commands, err := log.Commands()
	if err != nil {
		logger.Warn(ctx, "Failed to read the commands of the DAG run", tag.Error(err))
	}
	dagrun.AnswerCommands(status, commands, time.Now())
	if err := attempt.Write(ctx, *status); err != nil {
		return err
	}
	if err := log.Remove(commands); err != nil {
		logger.Warn(ctx, "Failed to remove the answered commands of the DAG run", tag.Error(err))
	}
	return nil
}

// LockRun takes the lock of the run of attempt, which only one can park at a
// time. It returns the function that releases the lock, and reports whether it
// got the lock: it gives up after a few seconds. A run that is out of time still
// needs the lock to end, so the end of ctx does not matter.
func LockRun(ctx context.Context, attempt dagrun.Attempt) (unlock func(), locked bool) {
	log := controlLogOf(attempt)
	if log == nil {
		return func() {}, true
	}
	lockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), runLockTimeout)
	defer cancel()
	release, err := log.Lock(lockCtx)
	if err != nil {
		logger.Warn(ctx, "Failed to take the lock of the DAG run", tag.Error(err))
		return func() {}, false
	}
	return func() {
		if err := release(); err != nil {
			logger.Warn(ctx, "Failed to release the lock of the DAG run", tag.Error(err))
		}
	}, true
}

// controlLogOf returns the control log of attempt, or nil when it has none.
func controlLogOf(attempt dagrun.Attempt) dagrun.ControlLog {
	if p, ok := attempt.(interface{ ControlLog() dagrun.ControlLog }); ok {
		return p.ControlLog()
	}
	return nil
}
