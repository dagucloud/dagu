// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// commandsUnanswered is why a status that would park a run is not saved.
const commandsUnanswered = "commands of the run wait for an answer"

// commandBells knows the runs whose run heartbeats reach this coordinator, and which
// of them have to look at their control log. It is in memory, so the heartbeat of a
// run without commands reads no file.
type commandBells struct {
	mu       sync.Mutex
	runs     map[string]*commandBell // Keyed by attempt key
	prunedAt time.Time               // When runs without heartbeats were last dropped
}

type commandBell struct {
	ops      []string // The operations of the commands that the worker takes
	rung     bool
	lastSeen time.Time
}

// heartbeat records a run heartbeat at now, whose worker takes commands with ops, and
// returns whether the run has to look at its control log: after a ring, and at its
// first heartbeat, as an earlier ring may have reached another coordinator.
func (b *commandBells) heartbeat(attemptKey string, ops []string, now time.Time) (rung bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Sub(b.prunedAt) >= trackerRetention {
		b.prunedAt = now
		for key, bell := range b.runs {
			if now.Sub(bell.lastSeen) > trackerRetention {
				delete(b.runs, key)
			}
		}
	}
	bell := b.runs[attemptKey]
	if bell == nil {
		bell = &commandBell{rung: true}
		if b.runs == nil {
			b.runs = make(map[string]*commandBell)
		}
		b.runs[attemptKey] = bell
	}
	bell.ops, bell.lastSeen = ops, now
	rung = bell.rung && len(ops) > 0
	bell.rung = bell.rung && !rung
	return rung
}

// ring makes the next heartbeat of a run look at its control log, for a command with
// the operation op, and returns whether its worker takes that.
func (b *commandBells) ring(attemptKey, op string) coordinatorv1.CommandSupport {
	b.mu.Lock()
	defer b.mu.Unlock()
	bell := b.runs[attemptKey]
	switch {
	case bell == nil:
		return coordinatorv1.CommandSupport_COMMAND_SUPPORT_UNKNOWN
	case !slices.Contains(bell.ops, op):
		return coordinatorv1.CommandSupport_COMMAND_SUPPORT_NOT_TAKEN
	}
	bell.rung = true
	return coordinatorv1.CommandSupport_COMMAND_SUPPORT_TAKEN
}

// forget drops a run whose last status is saved.
func (b *commandBells) forget(attemptKey string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.runs, attemptKey)
}

// runCommands returns the unanswered commands with ops for the run of task, whose
// heartbeat arrived. It reads the control log only after a ring, and then again at
// each heartbeat until the saved status of the run holds every answer.
func (h *Handler) runCommands(ctx context.Context, task *coordinatorv1.RunningTask, ops []string) []*coordinatorv1.RunCommand {
	if !h.commandBells.heartbeat(task.AttemptKey, ops, h.clock()) {
		return nil
	}
	attempt, status, err := h.resolveLatestAttemptForRunningTask(ctx, task)
	if err != nil {
		h.commandBells.ring(task.AttemptKey, ops[0])
		return nil
	}
	if status.AttemptKey != task.AttemptKey {
		return nil
	}
	open, answered, err := loggedCommands(ctx, attempt, status.Answers)
	if err != nil {
		h.commandBells.ring(task.AttemptKey, ops[0])
	}
	removeCommands(ctx, attempt, answered)
	open = slices.DeleteFunc(open, func(cmd dagrun.Command) bool { return !slices.Contains(ops, cmd.Op) })
	if len(open) == 0 {
		return nil
	}
	h.commandBells.ring(task.AttemptKey, open[0].Op)
	commands, err := convert.CommandsToProto(task.AttemptKey, open)
	if err != nil {
		logger.Warn(ctx, "Failed to pass the commands of a DAG run to its worker", tag.RunID(task.DagRunId), tag.Error(err))
	}
	return commands
}

// loggedCommands returns the oldest commands in the control log of attempt, those that
// answers does not answer and the others. They are no more than a status has answers,
// so that one report can answer them all. With an error, commands that cannot be read
// are missing.
func loggedCommands(ctx context.Context, attempt dagrun.Attempt, answers []ir.CommandAnswer) (open, answered []dagrun.Command, err error) {
	log := controlLogOf(attempt)
	if log == nil {
		return nil, nil, nil
	}
	commands, err := log.Commands()
	if err != nil {
		logger.Warn(ctx, "Failed to read the commands of the DAG run", tag.Error(err))
	}
	for _, cmd := range commands[:min(len(commands), dagrun.MaxAnswers)] {
		if dagrun.Answered(answers, cmd) {
			answered = append(answered, cmd)
		} else {
			open = append(open, cmd)
		}
	}
	return open, answered, err
}

// removeCommands deletes commands whose answers are saved.
func removeCommands(ctx context.Context, attempt dagrun.Attempt, commands []dagrun.Command) {
	if len(commands) == 0 {
		return
	}
	if err := controlLogOf(attempt).Remove(commands); err != nil {
		logger.Warn(ctx, "Failed to remove the answered commands of the DAG run", tag.Error(err))
	}
}

// controlLogOf returns the control log of attempt, or nil when it has none.
func controlLogOf(attempt dagrun.Attempt) dagrun.ControlLog {
	if p, ok := attempt.(interface{ ControlLog() dagrun.ControlLog }); ok {
		return p.ControlLog()
	}
	return nil
}
