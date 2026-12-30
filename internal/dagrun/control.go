// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/uuid"
)

// A set tells what the run or a step should be. That is a level: sending it again
// changes nothing. The others name the execution that they are about, so that
// sending them again changes nothing either.
const (
	commandSet   = "set"
	desiredStop  = "stop"
	desiredHold  = "hold"
	desiredRun   = "run"
	commandRerun = "rerun"
	// commandSettle decides a step that waits for a person, or gives a failed step
	// another result.
	commandSettle = "settle"
	// commandDeliver gives a message to a chat step, or an answer to an agent
	// session, that waits for one.
	commandDeliver = "deliver"
)

// Reasons of a refused command.
const (
	// RefusedEnded tells that the run does not own the step anymore: its steps
	// have ended, or the child run that holds the step runs again.
	RefusedEnded = "ended"
	// RefusedStale tells that the failure is not the latest result of its step, or
	// that the step does not wait for the decision anymore.
	RefusedStale = "stale"
	// RefusedQueued tells that the step, or the call above it, already waits to
	// run again.
	RefusedQueued = "queued"
	// RefusedConsumed tells that a later step used the result of the step.
	RefusedConsumed = "consumed"
	// RefusedUnmet tells that a call that has to run again does not meet its
	// preconditions, or that a router does not pick it.
	RefusedUnmet = "unmet"
	// RefusedUnchecked tells that a call inside a child run has preconditions,
	// which the run that gets the command cannot check.
	RefusedUnchecked = "unchecked"
	// RefusedStarted tells that a step cannot be put on hold anymore: it has
	// started, or a step before it keeps it from running.
	RefusedStarted = "started"
	// RefusedStopping tells that the run is being stopped, or was.
	RefusedStopping = "stopping"
	// RefusedWaiting tells that the run waits for a person.
	RefusedWaiting = "waiting"
	// RefusedUnsupported tells that the owner cannot apply the command.
	RefusedUnsupported = "unsupported"
	// RefusedAgentHost tells that the run cannot reach the agent session, or the
	// agent server that would start a clean one.
	RefusedAgentHost = "agent_host"
	// RefusedAgentSession tells that the agent session to answer is gone.
	RefusedAgentSession = "agent_session"
	// RefusedAgentWorker tells that the agent session to answer is on another host
	// than the run that gets the command, which cannot see whether it is gone.
	RefusedAgentWorker = "agent_worker"
)

// RefusedError reports a command that the owner of a run refused.
type RefusedError struct {
	Reason string
	// Blocker is the step that is in the way, if one is.
	Blocker string
}

func (e *RefusedError) Error() string { return "the DAG-run refused the command: " + e.Reason }

// MaxAnswers is how many of its latest answers a run keeps, and how many reruns
// can wait for their answer, so that none is dropped before its sender reads it.
const MaxAnswers = 32

var (
	// ErrCommandPending reports that the owner has not answered in time. It
	// still can.
	ErrCommandPending = errors.New("the DAG-run has not answered the command yet")
	// ErrCommandUnsupported reports an owner that does not read commands, as one
	// that an older version started.
	ErrCommandUnsupported = errors.New("the DAG-run does not take commands")
	// ErrStepsEnded reports a run that starts no step anymore but has not parked.
	ErrStepsEnded = errors.New("the steps of the DAG-run have ended")
)

// Command asks the owner of a DAG-run to change it. A running run is owned by
// its process, and a parked one, which waits or has finished, by whoever
// changes it next.
type Command struct {
	ID      string `json:"id"`
	Op      string `json:"op"`
	Desired string `json:"desired,omitempty"`
	Target  Target `json:"target,omitzero"`
	RerunOptions
	Decision *Decision       `json:"decision,omitempty"`
	Result   *StepResult     `json:"result,omitempty"`
	Message  *ir.ChatMessage `json:"message,omitempty"`
	Answer   *AgentAnswer    `json:"answer,omitempty"`
	Actor    string          `json:"actor,omitempty"`
	At       time.Time       `json:"at"`
}

// WorkerCommandOps returns the operations of the commands that a DAG-run on a worker
// takes. The coordinator passes on no other.
func WorkerCommandOps() []string {
	return []string{commandSet, commandRerun, commandSettle, commandDeliver}
}

// Target names the step that a command is about.
type Target struct {
	// Path names the calls from the run that gets the command down to the child
	// run that holds the step, which has ended or waits. It is empty for a step of
	// the run itself.
	Path []RetryHop `json:"path,omitempty"`
	Step string     `json:"step"`
	// Failure is the ir.FailureID of the failure to retry or to replace, or of the
	// execution that waits for the decision, the message, or the answer.
	Failure string `json:"failure,omitempty"`
	// Iteration is the push-back iteration of the execution that waits. A step that
	// was pushed back and waits again has another one, even when Failure is the same.
	Iteration int `json:"iteration,omitempty"`
	// Session is the agent session of the execution that waits, if it has one, with only
	// what tells where it is.
	Session *ir.AgentSession `json:"session,omitempty"`
	// SessionDAGName names the child DAG that holds the session. Path
	// supplies its run ID but names only the steps that made the calls.
	SessionDAGName string `json:"sessionDagName,omitempty"`
}

// InChild reports whether a child run holds the step.
func (t Target) InChild() bool {
	return len(t.Path) > 0
}

// OwnStep returns the step of the run that gets the command: the target itself,
// or the call above it.
func (t Target) OwnStep() string {
	if t.InChild() {
		return t.Path[0].Step
	}
	return t.Step
}

// RerunOptions holds the choices of a person who runs a failed step again.
type RerunOptions struct {
	// IncludeDownstream also resets the later steps. In a running run, those
	// that the failure blocked follow in any case.
	IncludeDownstream bool `json:"includeDownstream,omitempty"`
	// BypassPreconditions skips the preconditions of the steps that are reset.
	BypassPreconditions bool `json:"bypassPreconditions,omitempty"`
}

// StepResult is the result that a person gives a failed step.
type StepResult struct {
	Status ir.NodeStatus `json:"status"`
	// Outputs are recorded as published by the step, by name.
	Outputs map[string]string `json:"outputs,omitempty"`
}

// Replaces reports whether r can replace a failure while the run is running. Such a
// result ends the step and does not block the steps after it.
func (r StepResult) Replaces() bool {
	switch r.Status {
	case ir.NodeSucceeded, ir.NodePartiallySucceeded, ir.NodeSkipped:
		return true
	case ir.NodeNotStarted, ir.NodeRunning, ir.NodeFailed, ir.NodeAborted, ir.NodeWaiting, ir.NodeRejected, ir.NodeRetrying, ir.NodeOnHold:
	}
	return false
}

// NewStopCommand returns a command that stops a DAG-run.
func NewStopCommand(at time.Time) (Command, error) {
	return newCommand(Command{Op: commandSet, Desired: desiredStop, At: at})
}

// NewHoldCommand returns a command that puts a step on hold, or releases it.
func NewHoldCommand(target Target, held bool, actor string, at time.Time) (Command, error) {
	desired := desiredRun
	if held {
		desired = desiredHold
	}
	return newCommand(Command{Op: commandSet, Desired: desired, Target: target, Actor: actor, At: at})
}

// NewRerunCommand returns a command that runs a failed step again.
func NewRerunCommand(target Target, opts RerunOptions, actor string, at time.Time) (Command, error) {
	return newCommand(Command{Op: commandRerun, Target: target, RerunOptions: opts, Actor: actor, At: at})
}

// NewResultCommand returns a command that replaces the failure of a step by result.
func NewResultCommand(target Target, result StepResult, actor string, at time.Time) (Command, error) {
	return newCommand(Command{Op: commandSettle, Target: target, Result: &result, Actor: actor, At: at})
}

// NewDecisionCommand returns a command that decides a waiting step.
func NewDecisionCommand(target Target, decision Decision, actor string, at time.Time) (Command, error) {
	return newCommand(Command{Op: commandSettle, Target: target, Decision: &decision, Actor: actor, At: at})
}

// NewMessageCommand returns a command that gives message to a waiting chat step.
func NewMessageCommand(target Target, message ir.ChatMessage, at time.Time) (Command, error) {
	return newCommand(Command{Op: commandDeliver, Target: target, Message: &message, Actor: message.By, At: at})
}

// NewAnswerCommand returns a command that gives answer to a waiting agent session.
func NewAnswerCommand(target Target, answer AgentAnswer, actor string, at time.Time) (Command, error) {
	return newCommand(Command{Op: commandDeliver, Target: target, Answer: &answer, Actor: actor, At: at})
}

func newCommand(cmd Command) (Command, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Command{}, fmt.Errorf("generate command ID: %w", err)
	}
	cmd.ID = id.String()
	return cmd, nil
}

// Stops reports whether the command asks the run to stop.
func (c Command) Stops() bool {
	return c.Op == commandSet && c.Desired == desiredStop
}

// Reruns reports whether the command asks to run a failed step again.
func (c Command) Reruns() bool {
	return c.Op == commandRerun
}

// SetsHold reports whether the command puts a step on hold or releases it.
func (c Command) SetsHold() bool {
	return c.Op == commandSet && (c.Desired == desiredHold || c.Desired == desiredRun)
}

// Settles reports whether the command decides a step that waits for a person.
func (c Command) Settles() bool {
	return c.Op == commandSettle && c.Decision != nil
}

// SetsResult reports whether the command gives a failed step of a running run another
// result.
func (c Command) SetsResult() bool {
	return c.Op == commandSettle && c.Result != nil && c.Result.Replaces()
}

// Delivers reports whether the command gives a message to a chat step, or an answer
// to an agent session.
func (c Command) Delivers() bool {
	return c.Op == commandDeliver && (c.Message != nil || c.Answer != nil)
}

// ChangesWaiting reports whether the command can change a step of a run that waits.
func (c Command) ChangesWaiting() bool {
	return c.SetsHold() || c.Settles() || c.Delivers()
}

// Hold returns the hold that c, which sets it, leaves on a step that has the hold
// current, and why c is refused if it is. started reports a step that cannot be
// put on hold anymore.
func (c Command) Hold(current *ir.StepHold, started bool) (hold *ir.StepHold, refusal string) {
	switch {
	case c.Desired == desiredRun:
		return nil, ""
	case current != nil:
		return current, ""
	case started:
		return nil, RefusedStarted
	}
	return &ir.StepHold{By: c.Actor, At: stringutil.FormatTime(c.At)}, ""
}

// ApplyHold puts node, a step of a run that waits, on hold as c asks, or releases
// it. When c is refused, it returns the reason and changes nothing.
func (c Command) ApplyHold(node *ir.Node) (refusal string) {
	hold, refusal := c.Hold(node.Hold, node.Status != ir.NodeNotStarted)
	if refusal != "" {
		return refusal
	}
	if hold == nil && node.Status == ir.NodeOnHold {
		node.Status = ir.NodeNotStarted
	}
	node.Hold = hold
	return ""
}

// RetryPath returns the path on which the calls down to the step of c run again: to
// retry the step, or to take the child run that waited for c.
func (c Command) RetryPath() RetryPath {
	path := RetryPath{Hops: c.Target.Path, Live: true}
	switch {
	case c.Reruns():
		path.Step, path.Actor = c.Target.Step, c.Actor
	case c.Settles() && c.Decision.Outcome == OutcomeRejected:
		path.Leaf = RetryLeafReuse
	default:
		path.Leaf = RetryLeafResume
	}
	return path
}

// ControlLog holds the commands sent to the run of an attempt until their
// answers are saved.
type ControlLog interface {
	// Lock takes the lock of the run and returns the function that releases it. It
	// is held while the run parks, and while a child run that waits is changed on
	// behalf of the run, which then neither parks nor ends.
	Lock(ctx context.Context) (func() error, error)
	// AwaitUnlock waits until nobody holds the lock of the run.
	AwaitUnlock(ctx context.Context) error
	// Append saves a command for the owner of the run.
	Append(cmd Command) error
	// Commands returns the saved commands, oldest first. It returns those it
	// can read together with an error for the others.
	Commands() ([]Command, error)
	// Remove deletes commands whose answers are saved.
	Remove(commands []Command) error
}

// AnswerCommands applies commands to the status of a parked run and adds their
// answers. A stop ends a run that is not over yet as aborted at now.
func AnswerCommands(status *ir.DAGRunStatus, commands []Command, now time.Time) {
	for _, cmd := range commands {
		answer := ir.CommandAnswer{ID: cmd.ID, Verdict: ir.CommandApplied}
		switch {
		case Answered(status.Answers, cmd):
			continue
		case cmd.Reruns() || cmd.SetsResult() || cmd.ChangesWaiting():
			answer = RefuseParked(cmd, status.Status)
		case !cmd.Stops():
			answer.Verdict, answer.Reason = ir.CommandRefused, RefusedUnsupported
		case status.Status.IsSuccess():
			answer.Verdict, answer.Reason = ir.CommandRefused, RefusedEnded
		default:
			StopParked(status, now)
		}
		status.Answers = AddAnswer(status.Answers, answer)
	}
}

// StopParked applies a stop at now to status, a parked run. A run that the stop
// changes, as StopEndsParked reports, ends aborted. Any other stays as it is.
func StopParked(status *ir.DAGRunStatus, now time.Time) {
	switch {
	case status.Status == ir.Waiting:
		AbortWaiting(status, stringutil.FormatTime(now))
	case StopEndsParked(status):
		status.Status = ir.Aborted
	}
}

// RefuseParked returns the answer to a command about a step of a run that parked
// with status. A step of a run that waits can still be decided, held, and
// released by the sender, which also continues the run.
func RefuseParked(cmd Command, status ir.Status) ir.CommandAnswer {
	reason := RefusedEnded
	if status == ir.Aborted {
		reason = RefusedStopping
	}
	if status == ir.Waiting {
		reason = RefusedWaiting
	}
	return ir.CommandAnswer{ID: cmd.ID, Verdict: ir.CommandRefused, Reason: reason}
}

// AddAnswer returns answers with answer, without the oldest when they are too
// many.
func AddAnswer(answers []ir.CommandAnswer, answer ir.CommandAnswer) []ir.CommandAnswer {
	answers = append(slices.Clone(answers), answer)
	return answers[max(0, len(answers)-MaxAnswers):]
}

// Answered reports whether answers holds the answer to cmd.
func Answered(answers []ir.CommandAnswer, cmd Command) bool {
	return slices.ContainsFunc(answers, func(answer ir.CommandAnswer) bool { return answer.ID == cmd.ID })
}

// StopEndsParked reports whether a stop changes the parked run: it waits for a
// person, or for its next automatic retry.
func StopEndsParked(status *ir.DAGRunStatus) bool {
	return status.Status == ir.Waiting || CanCancelFailedAutoRetryPendingRun(status)
}
