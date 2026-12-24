// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"fmt"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/google/uuid"
)

// A stop sets what the run should be. That is a level: sending it again changes
// nothing.
const (
	commandSet  = "set"
	desiredStop = "stop"
)

// Reasons of a refused command.
const (
	refusedEnded       = "ended"
	refusedUnsupported = "unsupported"
)

// Command asks the owner of a DAG-run to change it. A running run is owned by
// its process, and a parked one, which waits or has finished, by whoever
// changes it next.
type Command struct {
	ID      string    `json:"id"`
	Op      string    `json:"op"`
	Desired string    `json:"desired,omitempty"`
	At      time.Time `json:"at"`
}

// NewStopCommand returns a command that stops a DAG-run.
func NewStopCommand(at time.Time) (Command, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Command{}, fmt.Errorf("generate command ID: %w", err)
	}
	return Command{ID: id.String(), Op: commandSet, Desired: desiredStop, At: at}, nil
}

// Stops reports whether the command asks the run to stop.
func (c Command) Stops() bool {
	return c.Op == commandSet && c.Desired == desiredStop
}

// ControlLog holds the commands sent to the run of an attempt until their
// answers are saved.
type ControlLog interface {
	// Lock takes the lock of the run, which is held while the run parks, and
	// returns the function that releases it.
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
		case !cmd.Stops():
			answer.Verdict, answer.Reason = ir.CommandRefused, refusedUnsupported
		case status.Status.IsSuccess():
			answer.Verdict, answer.Reason = ir.CommandRefused, refusedEnded
		case status.Status == ir.Waiting:
			AbortWaiting(status, stringutil.FormatTime(now))
		case StopEndsParked(status):
			status.Status = ir.Aborted
		}
		status.Answers = append(status.Answers, answer)
	}
}

// StopEndsParked reports whether a stop changes the parked run: it waits for a
// person, or for its next automatic retry.
func StopEndsParked(status *ir.DAGRunStatus) bool {
	return status.Status == ir.Waiting || CanCancelFailedAutoRetryPendingRun(status)
}
