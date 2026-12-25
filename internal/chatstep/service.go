// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package chatstep sends a person's messages to waiting chat steps, ends
// their chats, and reads their conversations (RFC 040). It also holds, releases,
// and decides steps (RFC 046). The HTTP API and the CLI act through it.
package chatstep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/pathresume"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/rerun"
)

// Audit actions of chat steps. A step of a sub DAG-run records them with the
// prefix "sub_".
const (
	AuditMessage = "dag_step_chat_message"
	AuditEnd     = "dag_step_chat_end"
)

const (
	subDAGAuditPrefix      = "sub_"
	defaultSettleTimeout   = 5 * time.Second
	defaultPollInterval    = 50 * time.Millisecond
	defaultRollbackTimeout = 10 * time.Second
)

var (
	// ErrRunNotFound reports a DAG-run that does not exist.
	ErrRunNotFound = errors.New("DAG-run not found")
	// ErrStepNotFound reports a step that the DAG-run does not have.
	ErrStepNotFound = errors.New("step not found")
	// ErrConflict reports a DAG-run whose state does not allow the action
	// now: it does not wait, or it changed while the action applied.
	ErrConflict = errors.New("conflict")
)

// conflictError is an ErrConflict with the text that a person reads.
type conflictError string

func (e conflictError) Error() string { return string(e) }

func (conflictError) Is(target error) bool { return target == ErrConflict }

const (
	// errRootBusy refuses an action on a sub DAG-run while the root DAG-run
	// runs another step.
	errRootBusy conflictError = "Another step of this run is still working. Try again when it finishes."
)

// Service acts on the chat steps of the DAG-runs in DAGRunRepository.
type Service struct {
	DAGRunRepository *persis.DAGRunRepository
	// ProcRepository tells whether the process of a local attempt still
	// finalizes the status that an action reads.
	ProcRepository processRepository
	// Owner reaches a running DAG-run. Only SetHold and Decide need it.
	Owner runOwner
	// Resumer resumes a DAG-run after an action.
	Resumer Resumer
	// Watches, when set, keeps the watch from which a scheduler resumes the
	// DAG-run of an action whose process died before the resume took it.
	Watches dagrun.ResumeWatchStore
	// Authorize, when set, refuses an action on a DAG-run, and on the root
	// DAG-run of a sub DAG-run, that the caller may not take.
	Authorize func(ctx context.Context, status *ir.DAGRunStatus) error
	// Audit, when set, records an action that was applied.
	Audit func(ctx context.Context, action string, details map[string]any)
	// Now returns the current time. Nil means time.Now.
	Now func() time.Time
	// SettleTimeout bounds the wait for an attempt to finalize its status,
	// and PollInterval paces it. Zero means the defaults.
	SettleTimeout time.Duration
	PollInterval  time.Duration
}

// Resumer resumes a DAG-run after a chat action, as the caller runs
// DAG-runs. A resumer whose retry claims the DAG-run after the method returns
// takes the action over, as TakenAction states.
type Resumer interface {
	// ResumeRun resumes the waiting root DAG-run ref from status.
	ResumeRun(ctx context.Context, ref ir.DAGRunRef, status *ir.DAGRunStatus, action TakenAction) error
	// ResumeSubRun resumes the sub DAG-run subDAGRunID of the root DAG-run
	// root with the ancestors that wait on it, so that they take its
	// outcome. storageRoot is the DAG-run whose storage holds the sub
	// DAG-run: root, or the sub DAG-run itself when it was enqueued as a
	// DAG-run of its own, which resumes alone. stepName names a step of the
	// sub DAG-run.
	ResumeSubRun(ctx context.Context, root, storageRoot ir.DAGRunRef, subDAGRunID, stepName string, action TakenAction) error
}

// TakenAction is a stored action whose DAG-run resumes.
type TakenAction struct {
	// Undo restores the chat step as it was before the action, unless the
	// step changed since, and removes Watch. A resumer calls it when the
	// retry it started exits before it claims the DAG-run. It is nil for a
	// decision, which then stays stored for the watch.
	Undo Undo
	// Watch guards the action until a retry claims the DAG-run. A resumer
	// that starts such a retry keeps it, and removes it once the retry exits
	// after it claimed the DAG-run.
	Watch *dagrun.WatchedResume
	// Ended reports that the action ended a sub DAG-run, so that its ancestors
	// only take its result.
	Ended bool
}

// Undo restores a chat step as it was before an action, unless the step
// changed since.
type Undo func(ctx context.Context) error

type processRepository interface {
	IsAttemptAlive(ctx context.Context, groupName string, dagRun ir.DAGRunRef, attemptID string) (bool, error)
}

// Target names a chat step: a step of a root DAG-run, or of one of its sub
// DAG-runs when SubDAGRunID is set.
type Target struct {
	Root        ir.DAGRunRef
	SubDAGRunID string
	Step        string
}

// Actor is the person who takes an action.
type Actor struct {
	Name string
	ID   string
}

// Result is the outcome of an action that applied.
type Result struct {
	// Resumed reports that the DAG-run was resumed, or resumes once a worker
	// can take it.
	Resumed bool
	// WorkerWait tells why no worker can take the DAG-run yet, or is nil.
	WorkerWait *ir.DAGRunCondition
	// Iteration is how often the step was pushed back.
	Iteration int
	// ResumeError tells why the DAG-run did not resume, although it could with
	// the action, which stays stored. It is nil otherwise.
	ResumeError error
}

// Conversation is the state and the messages of a chat step.
type Conversation struct {
	// Status is the status of the step.
	Status ir.NodeStatus
	// Waiting reports that the step waits for a message.
	Waiting bool
	// Ended reports that a person ended the chat.
	Ended bool
	// Messages are the messages of the turns that ran, as stored: masked.
	Messages []ir.LLMMessage
	// WorkerWait tells why no worker can take the DAG-run yet, or is nil.
	WorkerWait *ir.DAGRunCondition
}

// action is a person's action on a waiting chat step.
type action struct {
	audit   string
	details map[string]any
	// check reports why the action cannot apply to node.
	check func(node *ir.Node) error
	// apply changes node, a step of the latest status, or more of status.
	apply func(status *ir.DAGRunStatus, node *ir.Node) error
	// whenReady reports that the run resumes only when the action lets it go
	// on, as resume decides; otherwise the action always resumes it.
	whenReady bool
	// resume reports whether the run resumes once the action applied to
	// node in status.
	resume func(status *ir.DAGRunStatus, node *ir.Node) bool
	// decides reports a decision, which stays stored once a retry took it, and
	// which another action that resumes the run at the same moment can carry.
	decides bool
	// keeps reports that the action stays stored when the resume fails.
	keeps bool
	// ends reports that the action ends the run.
	ends bool
}

// Send stores message from by as the message that the next turn of the
// waiting chat step of target answers, and resumes the DAG-run to run it.
func (s *Service) Send(ctx context.Context, target Target, message string, by Actor) (Result, error) {
	chatMessage := ir.ChatMessage{Content: message, By: by.Name, ByID: by.ID, At: s.now().UTC().Format(time.RFC3339)}
	return s.apply(ctx, target, action{
		audit:   AuditMessage,
		details: map[string]any{"message_bytes": len(message)},
		check: func(node *ir.Node) error {
			if err := dagrun.CheckChatSend(node); err != nil {
				return err
			}
			return dagrun.CheckChatMessage(message)
		},
		apply: func(_ *ir.DAGRunStatus, node *ir.Node) error {
			return dagrun.SendChatMessage(node, chatMessage)
		},
		resume: func(*ir.DAGRunStatus, *ir.Node) bool { return true },
	})
}

// End ends the chat of the waiting chat step of target on behalf of by. The
// DAG-run resumes when the step succeeded and that lets a step run.
func (s *Service) End(ctx context.Context, target Target, by Actor) (Result, error) {
	return s.apply(ctx, target, action{
		audit:     AuditEnd,
		check:     dagrun.CheckChatEnd,
		whenReady: true,
		apply: func(_ *ir.DAGRunStatus, node *ir.Node) error {
			return dagrun.EndChat(node, by.Name, by.ID, s.now())
		},
		resume: func(status *ir.DAGRunStatus, node *ir.Node) bool {
			return node.Status == ir.NodeSucceeded && rerun.CanContinue(status)
		},
	})
}

// Conversation reads the conversation of the step of target, a step whose
// conversation Dagu keeps.
func (s *Service) Conversation(ctx context.Context, target Target) (*Conversation, error) {
	attempt, _, err := s.findAttempt(ctx, target)
	if err != nil {
		return nil, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, fmt.Errorf("read DAG-run status: %w", err)
	}
	node, err := findNode(status, target.Step)
	if err != nil {
		return nil, err
	}
	if !node.Step.HoldsConversation() {
		return nil, fmt.Errorf("%w: %s", dagrun.ErrNotChatStep, target.Step)
	}
	messages, err := StepMessages(ctx, s.DAGRunRepository.Conversations(), status.DAGRun(), node, attempt, nil)
	if err != nil {
		return nil, fmt.Errorf("read the messages of step %s: %w", target.Step, err)
	}
	return &Conversation{
		Status:   node.Status,
		Waiting:  dagrun.ChatWaiting(node),
		Ended:    node.Chat.Ended(),
		Messages: messages,

		WorkerWait: status.WorkerWait(),
	}, nil
}

// apply applies act to the step of target, whose run has to wait.
func (s *Service) apply(ctx context.Context, target Target, act action) (Result, error) {
	status, storageRoot, err := s.loadWaitingRun(ctx, target)
	if err != nil {
		return Result{}, err
	}
	return s.applyTo(ctx, target, storageRoot, status, act)
}

// applyTo applies act to the step of target in the latest status of its run,
// which waits with status, resumes the run when act needs it, and audits it. A
// resume that fails restores the step and fails the action, unless act keeps it.
// The watch placed before the action is stored lets a scheduler resume the run
// when this process dies in between.
func (s *Service) applyTo(ctx context.Context, target Target, storageRoot ir.DAGRunRef, status *ir.DAGRunStatus, act action) (Result, error) {
	waiting, err := findNode(status, target.Step)
	if err != nil {
		return Result{}, err
	}
	if err := act.check(waiting); err != nil {
		return Result{}, err
	}

	watch := dagrun.WatchResume(ctx, s.Watches, status, dagrun.ResumeWatch{
		Step: target.Step, Root: subRunRoot(storageRoot, status), WhenReady: act.whenReady,
	})
	defer watch.Done(ctx)

	var original *ir.DAGRunStatus
	updated, swapped, err := s.compareAndSwap(ctx, storageRoot, status, func(latest *ir.DAGRunStatus) error {
		node, err := findNode(latest, target.Step)
		if err != nil {
			return err
		}
		if original, err = cloneStatus(latest); err != nil {
			return fmt.Errorf("serialize status for chat rollback: %w", err)
		}
		return act.apply(latest, node)
	})
	if err != nil {
		return Result{}, err
	}
	if !swapped {
		return Result{}, fmt.Errorf("%w: DAG-run state changed before the action could be applied", ErrConflict)
	}

	node, err := findNode(updated, target.Step)
	if err != nil {
		return Result{}, err
	}
	result := Result{Iteration: node.ApprovalIteration}
	resumed := act.resume(updated, node)
	if resumed {
		undo := func(ctx context.Context) error {
			if err := s.rollback(ctx, storageRoot, updated, original); err != nil {
				return err
			}
			watch.Remove(ctx)
			return nil
		}
		taken := TakenAction{Undo: undo, Watch: watch, Ended: act.ends}
		if act.decides {
			taken.Undo = nil
		}
		err := s.resume(ctx, target, storageRoot, updated, taken)
		if act.decides && !act.ends && errors.Is(err, queue.ErrRetryStaleLatest) {
			if err = s.checkCarried(ctx, target, updated.AttemptID, waiting, err); errors.Is(err, ErrConflict) {
				return Result{}, err
			}
		}
		if err != nil && act.keeps {
			logger.Error(ctx, "Failed to resume DAG-run after the action", tag.Error(err))
			watch.Keep()
			s.audit(ctx, target, act, false)
			result.ResumeError = err
			return result, nil
		}
		if err != nil {
			logger.Error(ctx, "Failed to resume DAG-run after the action, rolling back", tag.Error(err))
			if rollbackErr := undo(ctx); rollbackErr != nil {
				// The action stays stored, so its watch stays too.
				watch.Keep()
				logger.Error(ctx, "Failed to roll back the action", tag.Error(rollbackErr))
			}
			return Result{}, fmt.Errorf("failed to resume DAG-run after the action: %w", err)
		}
		logger.Info(ctx, "DAG-run resumed after the action",
			tag.RunID(updated.DAGRunID),
			slog.String("step", target.Step),
			slog.String("action", act.audit),
		)
	}
	s.audit(ctx, target, act, resumed)
	result.Resumed = resumed
	if resumed {
		result.WorkerWait = s.workerWait(ctx, target)
	}
	return result, nil
}

// workerWait tells why no worker can take the resumed DAG-run of target yet.
func (s *Service) workerWait(ctx context.Context, target Target) *ir.DAGRunCondition {
	attempt, _, err := s.findAttempt(ctx, target)
	if err != nil {
		return nil
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil
	}
	return status.WorkerWait()
}

// loadWaitingRun reads the settled status of the DAG-run of target and checks
// that the caller may act on it and that it waits. It also returns the
// DAG-run whose storage holds it (see findAttempt). For a sub DAG-run, the
// caller must be allowed to act on the root DAG-run too, which resumes with
// it; the root must wait when it holds the sub DAG-run.
func (s *Service) loadWaitingRun(ctx context.Context, target Target) (*ir.DAGRunStatus, ir.DAGRunRef, error) {
	attempt, storageRoot, err := s.findAttempt(ctx, target)
	if err != nil {
		return nil, ir.DAGRunRef{}, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, ir.DAGRunRef{}, fmt.Errorf("read DAG-run status: %w", err)
	}
	if err := s.authorize(ctx, status); err != nil {
		return nil, ir.DAGRunRef{}, err
	}
	if status, err = s.waitSettled(ctx, attempt, status); err != nil {
		return nil, ir.DAGRunRef{}, fmt.Errorf("error waiting for DAG-run to settle: %w", err)
	}
	if status.Status != ir.Waiting {
		return nil, ir.DAGRunRef{}, fmt.Errorf("%w: DAG-run is not waiting (status: %s)", ErrConflict, status.Status)
	}
	if target.SubDAGRunID == "" {
		return status, storageRoot, nil
	}
	rootStatus, err := s.readStatus(ctx, target.Root)
	if err != nil {
		return nil, ir.DAGRunRef{}, fmt.Errorf("error reading root DAG-run status: %w", err)
	}
	if err := s.authorize(ctx, rootStatus); err != nil {
		return nil, ir.DAGRunRef{}, err
	}
	if storageRoot != target.Root {
		return status, storageRoot, nil
	}
	if rootStatus, err = pathresume.AwaitRoot(ctx, s.DAGRunRepository, target.Root, rootStatus, status, s.settleTimeout(), s.pollInterval()); err != nil {
		return nil, ir.DAGRunRef{}, fmt.Errorf("error waiting for root DAG-run to settle: %w", err)
	}
	if rootStatus.Status == ir.Running || rootStatus.Status == ir.Queued {
		return nil, ir.DAGRunRef{}, errRootBusy
	}
	if rootStatus.Status != ir.Waiting {
		return nil, ir.DAGRunRef{}, fmt.Errorf("%w: root DAG-run is not waiting (status: %s)", ErrConflict, rootStatus.Status)
	}
	return status, storageRoot, nil
}

// findAttempt finds the latest attempt of the DAG-run of target and the
// DAG-run whose storage holds it. A sub DAG-run is stored under its root,
// unless it was enqueued as a DAG-run of its own (dag.enqueue): such a sub
// DAG-run is found through the step of the root that lists it, and is its
// own storage root.
func (s *Service) findAttempt(ctx context.Context, target Target) (dagrun.Attempt, ir.DAGRunRef, error) {
	if target.SubDAGRunID == "" {
		attempt, err := s.DAGRunRepository.FindAttempt(ctx, target.Root)
		return attempt, target.Root, lookupError(target, err)
	}
	attempt, err := s.DAGRunRepository.FindSubAttempt(ctx, target.Root, target.SubDAGRunID)
	if !errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return attempt, target.Root, lookupError(target, err)
	}
	dagName, nameErr := s.subDAGName(ctx, target)
	if nameErr != nil {
		return nil, ir.DAGRunRef{}, nameErr
	}
	if dagName == "" {
		return nil, ir.DAGRunRef{}, lookupError(target, err)
	}
	ref := ir.NewDAGRunRef(dagName, target.SubDAGRunID)
	attempt, err = s.DAGRunRepository.FindAttempt(ctx, ref)
	return attempt, ref, lookupError(target, err)
}

// subDAGName returns the DAG name that the root DAG-run of target records
// for its sub DAG-run, or "" when it records none.
func (s *Service) subDAGName(ctx context.Context, target Target) (string, error) {
	status, err := s.readStatus(ctx, target.Root)
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read root DAG-run status: %w", err)
	}
	for _, node := range status.Nodes {
		for _, subRuns := range [][]ir.SubDAGRun{node.SubRuns, node.SubRunsRepeated} {
			for _, subRun := range subRuns {
				if subRun.DAGRunID == target.SubDAGRunID && subRun.DAGName != "" {
					return subRun.DAGName, nil
				}
			}
		}
	}
	return "", nil
}

func (s *Service) readStatus(ctx context.Context, ref ir.DAGRunRef) (*ir.DAGRunStatus, error) {
	attempt, err := s.DAGRunRepository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return attempt.ReadStatus(ctx)
}

func lookupError(target Target, err error) error {
	if errors.Is(err, dagrun.ErrDAGRunIDNotFound) {
		return fmt.Errorf("%w: %s", ErrRunNotFound, runName(target))
	}
	if err != nil {
		return fmt.Errorf("find DAG-run %s: %w", runName(target), err)
	}
	return nil
}

// waitSettled waits until the attempt that recorded a waiting status has
// finalized it, and returns the status it finalized.
func (s *Service) waitSettled(ctx context.Context, attempt dagrun.Attempt, status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
	return queue.Settle(ctx, s.ProcRepository, attempt, status, s.settleTimeout(), s.pollInterval())
}

// compareAndSwap applies mutate to the latest status of the DAG-run of
// status, stored under storageRoot, while its attempt and status are those
// of status. An error of mutate is returned as is.
func (s *Service) compareAndSwap(
	ctx context.Context,
	storageRoot ir.DAGRunRef,
	status *ir.DAGRunStatus,
	mutate func(*ir.DAGRunStatus) error,
) (*ir.DAGRunStatus, bool, error) {
	options := persis.DAGRunCompareAndSwapOptions{RootDAGRun: subRunRoot(storageRoot, status)}
	var mutateErr error
	updated, swapped, err := s.DAGRunRepository.CompareAndSwapLatestAttemptStatus(
		ctx, status.DAGRun(), status.AttemptID, status.Status,
		func(latest *ir.DAGRunStatus) error {
			mutateErr = mutate(latest)
			return mutateErr
		},
		options,
	)
	if mutateErr != nil {
		return nil, false, mutateErr
	}
	if err != nil {
		return nil, false, fmt.Errorf("error persisting chat action: %w", err)
	}
	return updated, swapped, nil
}

// subRunRoot returns storageRoot when the DAG-run of status is a sub DAG-run
// stored under it, or the zero reference for a DAG-run of its own.
func subRunRoot(storageRoot ir.DAGRunRef, status *ir.DAGRunStatus) ir.DAGRunRef {
	if storageRoot == status.DAGRun() {
		return ir.DAGRunRef{}
	}
	return storageRoot
}

func (s *Service) resume(ctx context.Context, target Target, storageRoot ir.DAGRunRef, status *ir.DAGRunStatus, action TakenAction) error {
	if s.Resumer == nil {
		return errors.New("no resumer is configured")
	}
	if target.SubDAGRunID == "" {
		return s.Resumer.ResumeRun(ctx, target.Root, status, action)
	}
	return s.Resumer.ResumeSubRun(ctx, target.Root, storageRoot, target.SubDAGRunID, target.Step, action)
}

// rollback restores the steps that applied changed from original, unless
// they changed since.
func (s *Service) rollback(ctx context.Context, storageRoot ir.DAGRunRef, applied, original *ir.DAGRunStatus) error {
	if original == nil {
		return errors.New("chat rollback status is nil")
	}
	appliedClone, err := cloneStatus(applied)
	if err != nil {
		return fmt.Errorf("serialize chat action for rollback: %w", err)
	}
	rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultRollbackTimeout)
	defer cancel()
	_, swapped, err := s.compareAndSwap(rollbackCtx, storageRoot, applied, func(latest *ir.DAGRunStatus) error {
		return dagrun.RevertPushBack(latest, original, appliedClone)
	})
	if err != nil {
		return fmt.Errorf("roll back chat action: %w", err)
	}
	if !swapped {
		return errors.New("DAG-run state changed before the chat action could be rolled back")
	}
	return nil
}

func (s *Service) authorize(ctx context.Context, status *ir.DAGRunStatus) error {
	if s.Authorize == nil {
		return nil
	}
	return s.Authorize(ctx, status)
}

func (s *Service) audit(ctx context.Context, target Target, act action, resumed bool) {
	if s.Audit == nil {
		return
	}
	details := map[string]any{
		"dag_name":   target.Root.Name,
		"dag_run_id": target.Root.ID,
		"step_name":  target.Step,
	}
	if !act.ends {
		details["resumed"] = resumed
	}
	maps.Copy(details, act.details)
	name := act.audit
	if target.SubDAGRunID != "" {
		details["sub_dag_run_id"] = target.SubDAGRunID
		name = subDAGAuditPrefix + name
	}
	s.Audit(ctx, name, details)
}

func (s *Service) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

func (s *Service) settleTimeout() time.Duration {
	if s.SettleTimeout <= 0 {
		return defaultSettleTimeout
	}
	return s.SettleTimeout
}

func (s *Service) pollInterval() time.Duration {
	if s.PollInterval <= 0 {
		return defaultPollInterval
	}
	return s.PollInterval
}

func findNode(status *ir.DAGRunStatus, step string) (*ir.Node, error) {
	node, err := status.NodeByName(step)
	if err != nil {
		return nil, fmt.Errorf("%w: step %s in DAG-run %s", ErrStepNotFound, step, status.DAGRunID)
	}
	return node, nil
}

func cloneStatus(status *ir.DAGRunStatus) (*ir.DAGRunStatus, error) {
	data, err := json.Marshal(status)
	if err != nil {
		return nil, err
	}
	var clone ir.DAGRunStatus
	if err := json.Unmarshal(data, &clone); err != nil {
		return nil, err
	}
	return &clone, nil
}

func runName(target Target) string {
	if target.SubDAGRunID != "" {
		return fmt.Sprintf("%s (sub DAG-run %s)", target.Root, target.SubDAGRunID)
	}
	return target.Root.String()
}
