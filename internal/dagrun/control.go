// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
)

// commandSet is the operation that sets what a run should be. It is a level:
// sending it again changes nothing.
const commandSet = "set"

// Reasons of a refused command.
const (
	refusedEnded       = "ended"
	refusedUnsupported = "unsupported"
)

// maxAnswers is how many answers a status keeps, the latest ones.
const maxAnswers = 32

// Command asks the owner of a DAG-run to change it. A running run is owned by
// its process, and a parked one, which waits or has finished, by whoever
// changes it next.
type Command struct {
	ID      string          `json:"id"`
	Op      string          `json:"op"`
	Desired ir.DesiredState `json:"desired,omitempty"`
	At      time.Time       `json:"at"`
}

// NewStopCommand returns a command that stops a DAG-run.
func NewStopCommand(at time.Time) (Command, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Command{}, fmt.Errorf("generate command ID: %w", err)
	}
	return Command{ID: id.String(), Op: commandSet, Desired: ir.DesiredStop, At: at}, nil
}

// Stops reports whether the command asks the run to stop.
func (c Command) Stops() bool {
	return c.Op == commandSet && c.Desired == ir.DesiredStop
}

// ControlLog holds the commands sent to the run of an attempt until their
// answers are saved.
type ControlLog interface {
	// Lock takes the lock of the run, which excludes sending a command while
	// the run parks, and returns the function that releases it.
	Lock(ctx context.Context) (func() error, error)
	// Append saves a command for the owner of the run.
	Append(cmd Command) error
	// Commands returns the saved commands, oldest first. It returns those it
	// can read together with an error for the others.
	Commands() ([]Command, error)
	// Remove deletes commands whose answers are saved.
	Remove(commands []Command) error
}

// AnswerCommands applies to status the commands it does not answer yet and adds
// their answers. A parked run that should stop ends aborted at now.
func AnswerCommands(status *ir.DAGRunStatus, commands []Command, now time.Time) {
	for _, cmd := range commands {
		if slices.ContainsFunc(status.Answers, func(a ir.CommandAnswer) bool { return a.ID == cmd.ID }) {
			continue
		}
		answer := ir.CommandAnswer{ID: cmd.ID, Verdict: ir.CommandApplied}
		switch {
		case !cmd.Stops():
			answer.Verdict, answer.Reason = ir.CommandRefused, refusedUnsupported
		case status.Status.IsTerminal() && !StopEndsParked(status):
			answer.Verdict, answer.Reason = ir.CommandRefused, refusedEnded
		default:
			status.Desired = cmd.Desired
		}
		// The slice may be shared with a status that was saved before.
		status.Answers = append(slices.Clip(status.Answers), answer)
	}
	status.Answers = status.Answers[max(0, len(status.Answers)-maxAnswers):]

	if status.Desired != ir.DesiredStop || !StopEndsParked(status) {
		return
	}
	if status.Status == ir.Waiting {
		AbortWaiting(status, stringutil.FormatTime(now))
		return
	}
	status.Status = ir.Aborted
}

// StopEndsParked reports whether a stop changes the parked run: it waits for a
// person, or for its next automatic retry.
func StopEndsParked(status *ir.DAGRunStatus) bool {
	return status.Status == ir.Waiting || CanCancelFailedAutoRetryPendingRun(status)
}
