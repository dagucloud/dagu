// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package humantask

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
)

const (
	defaultSettleTimeout  = 5 * time.Second
	defaultPollInterval   = 50 * time.Millisecond
	defaultEnqueueTimeout = 30 * time.Second
)

var errAlreadyDecided = errors.New("human task already decided")

// ErrorKind classifies failures that callers need to map to their transport.
type ErrorKind string

const (
	ErrorInvalid  ErrorKind = "invalid"
	ErrorNotFound ErrorKind = "not_found"
	ErrorConflict ErrorKind = "conflict"
	ErrorInternal ErrorKind = "internal"
)

// Error is a classified human-task operation failure.
type Error struct {
	Kind ErrorKind
	Err  error
}

func (e *Error) Error() string { return e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// KindOf returns the classified kind of err.
func KindOf(err error) ErrorKind {
	if target, ok := errors.AsType[*Error](err); ok {
		return target.Kind
	}
	return ErrorInternal
}

func errorf(kind ErrorKind, format string, args ...any) error {
	return &Error{Kind: kind, Err: fmt.Errorf(format, args...)}
}

// ResumeError reports a durable completion whose retry could not be queued.
type ResumeError struct {
	Result Result
	Err    error
}

func (e *ResumeError) Error() string {
	if e.Result.StepID != "" {
		return fmt.Sprintf(
			"human task %q was completed, but the DAG-run could not be queued for resume: %v",
			e.Result.StepID,
			e.Err,
		)
	}
	return fmt.Sprintf("the DAG-run could not be queued for resume: %v", e.Err)
}

func (e *ResumeError) Unwrap() error { return e.Err }

// Service completes human tasks and queues recoverable retries.
type Service struct {
	DAGRunRepository *persis.DAGRunRepository
	QueueStore       queue.QueueStore
	ProcRepository   processRepository
	Owner            runOwner
	Now              func() time.Time
	SettleTimeout    time.Duration
	PollInterval     time.Duration
	EnqueueTimeout   time.Duration
}

type processRepository interface {
	IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error)
}

// runOwner reaches the process of a running DAG-run.
type runOwner interface {
	RingRun(ctx context.Context, run *ir.DAGRunStatus, cmd dagrun.Command) error
	ResolveRootStatus(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) *ir.DAGRunStatus
}

// CompleteRequest identifies one human task and its typed input.
type CompleteRequest struct {
	DAGName  string
	DAGRunID string
	StepID   string
	Input    Input
	// ExpectedIteration, when set, must equal the push-back iteration of a task
	// that is not completed yet, so a request made for an earlier review changes
	// nothing.
	ExpectedIteration *int
	CompletedBy       string
	CompletedByID     string
}

// Result describes the observable outcome of a completion or resume request.
type Result struct {
	DAGName               string
	DAGRunID              string
	StepID                string
	AlreadyCompleted      bool
	Queued                bool
	RemainingWaitingSteps int
	// ResumeRequested reports that the run goes on: it took the completion
	// while it was running, or it was waiting and ready to resume, whether this
	// request queued the resume or a concurrent request queued it first.
	ResumeRequested bool
	// Running reports that the run took the completion while it was running, and
	// goes on.
	Running bool
}

type target struct {
	dag    *ir.DAG
	status *ir.DAGRunStatus
	ref    ir.DAGRunRef
	stepID string
}

func (s *Service) defaults() {
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.SettleTimeout <= 0 {
		s.SettleTimeout = defaultSettleTimeout
	}
	if s.PollInterval <= 0 {
		s.PollInterval = defaultPollInterval
	}
	if s.EnqueueTimeout <= 0 {
		s.EnqueueTimeout = defaultEnqueueTimeout
	}
}

func (s *Service) loadTarget(ctx context.Context, dagName, dagRunID, stepID string) (*target, error) {
	ref := ir.NewDAGRunRef(dagName, dagRunID)
	attempt, err := s.DAGRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		kind := ErrorInternal
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
			kind = ErrorNotFound
		}
		return nil, errorf(kind, "failed to find DAG-run %q with run ID %q: %v", dagName, dagRunID, err)
	}
	dag, err := attempt.ReadDAG(ctx)
	if err != nil {
		return nil, errorf(ErrorInternal, "failed to read DAG from run data: %v", err)
	}
	if dag == nil {
		return nil, errorf(ErrorInternal, "failed to read DAG from run data: DAG data is nil")
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, errorf(ErrorInternal, "failed to read DAG-run status: %v", err)
	}
	if status == nil {
		return nil, errorf(ErrorInternal, "failed to read DAG-run status: status data is nil")
	}
	if stepID != "" {
		status, err = s.waitForCompletionReady(ctx, attempt, dag, status, stepID)
		if err != nil {
			return nil, err
		}
	}
	storedRef := status.DAGRun()
	if storedRef.Zero() {
		return nil, errorf(ErrorInternal, "stored DAG-run identity is incomplete")
	}
	if storedRef != ref {
		return nil, errorf(ErrorInternal, "stored DAG-run identity %s does not match requested DAG-run %s", storedRef, ref)
	}
	return &target{dag: dag, status: status, ref: ref, stepID: stepID}, nil
}

// decide gives decision on behalf of by to the run of target, which can run, wait,
// or be about to do either. It returns the status after it, and whether the
// running run took it. check, which sees the task before that, ends decide with
// its error and the status that the task has.
func (s *Service) decide(
	ctx context.Context, target *target, decision dagrun.Decision, by string, check func(*ir.Node) error,
) (updated *ir.DAGRunStatus, running bool, err error) {
	node, err := findNodeByID(target.status.Nodes, target.stepID)
	if err != nil {
		return nil, false, err
	}
	at := s.Now()
	decided, err := s.DAGRunRepository.DecideStep(ctx, node.Step.Name, func(target dagrun.Target) (dagrun.Command, error) {
		return dagrun.NewDecisionCommand(target, decision, by, at)
	}, persis.StepChange{
		Find: func(ctx context.Context) (persis.StepRun, error) {
			attempt, latest, err := s.findDecidable(ctx, target, check)
			if errors.Is(err, errAlreadyDecided) {
				updated = latest
			}
			return persis.StepRun{RetryPathRun: persis.RetryPathRun{Attempt: attempt, Status: latest}}, err
		},
		Ring: s.Owner.RingRun,
		Parked: func(status *ir.DAGRunStatus, cmd dagrun.Command) (bool, error) {
			latest, swapped, err := s.DAGRunRepository.CompareAndSwapLatestAttemptStatus(
				ctx, target.ref, status.AttemptID, ir.Waiting,
				func(latest *ir.DAGRunStatus) error {
					_, err := cmd.Decide(latest)
					return err
				},
				persis.DAGRunCompareAndSwapOptions{},
			)
			if _, refused := errors.AsType[dagrun.DecisionRefusal](err); refused {
				return false, nil // Another look tells what the task is now.
			}
			if swapped {
				updated = latest
			}
			return swapped, err
		},
	})
	_, refused := errors.AsType[dagrun.DecisionRefusal](err)
	switch {
	case updated != nil:
		return updated, false, err
	case err == nil:
		return decided, true, nil
	case refused:
		err = errorf(ErrorConflict, "human task step %q cannot be decided now: %v", target.stepID, err)
	case errors.Is(err, dagrun.ErrCommandPending):
		err = errorf(ErrorConflict, "DAG-run %s has not answered yet and may still do this, so check it before trying again", target.ref)
	case errors.Is(err, dagrun.ErrCommandUnsupported):
		err = notWaiting(target, ir.Running)
	default:
		err = classifyMutationError("failed to decide human task", err)
	}
	return nil, false, err
}

// findDecidable returns the latest attempt of the run of target and its settled
// status, once check and the run allow to decide the task.
func (s *Service) findDecidable(ctx context.Context, target *target, check func(*ir.Node) error) (dagrun.Attempt, *ir.DAGRunStatus, error) {
	attempt, err := s.DAGRunRepository.FindAttempt(ctx, target.ref)
	if err != nil {
		return nil, nil, err
	}
	status, err := attempt.ReadStatusUncached(ctx)
	if err != nil {
		return nil, nil, err
	}
	status = s.Owner.ResolveRootStatus(ctx, attempt, status)
	if status, err = s.waitForCompletionReady(ctx, attempt, target.dag, status, target.stepID); err != nil {
		return nil, nil, err
	}
	node, err := findNodeByID(status.Nodes, target.stepID)
	if err != nil {
		return nil, nil, err
	}
	if err := check(node); err != nil {
		return nil, status, err
	}
	if !persis.TakesDecisions(status) {
		return nil, nil, notWaiting(target, status.Status)
	}
	if node.Status != ir.NodeWaiting {
		return nil, nil, errorf(ErrorConflict, "human task step %q is not waiting (status: %s)", target.stepID, node.Status)
	}
	return attempt, status, nil
}

func notWaiting(target *target, status ir.Status) error {
	return errorf(ErrorConflict, "DAG-run %s is not waiting (status: %s)", target.ref, status)
}

func (t *target) withStatus(status *ir.DAGRunStatus) *target {
	clone := *t
	clone.status = status
	return &clone
}

func resultFor(status *ir.DAGRunStatus, stepID string, alreadyCompleted bool) Result {
	if status == nil {
		return Result{StepID: stepID, AlreadyCompleted: alreadyCompleted}
	}
	return Result{
		DAGName:               status.Name,
		DAGRunID:              status.DAGRunID,
		StepID:                stepID,
		AlreadyCompleted:      alreadyCompleted,
		RemainingWaitingSteps: countWaitingNodes(status.Nodes),
	}
}
