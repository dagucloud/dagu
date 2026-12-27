// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"cmp"
	"context"
	"maps"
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

// commandBells knows the tasks whose run heartbeats reach this coordinator, and which
// of their runs have to look at their control log. It is in memory, so the heartbeat of
// a task without commands reads no file.
type commandBells struct {
	mu       sync.Mutex
	tasks    map[string]*commandBell // Keyed by the attempt key of the task
	prunedAt time.Time               // When tasks without heartbeats were last dropped
}

type commandBell struct {
	ops []string // The operations of the commands that the worker takes
	// rung holds the IDs of the runs that have to look: the run of the task, and
	// child runs in its process.
	rung     map[string]struct{}
	lastSeen time.Time
}

// heartbeat records a run heartbeat of task at now, whose worker takes commands with
// ops, and returns the runs that have to look at their control log: those that were
// rung, and the run of the task at its first heartbeat, as an earlier ring may have
// reached another coordinator.
func (b *commandBells) heartbeat(task *coordinatorv1.RunningTask, ops []string, now time.Time) (rung []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Sub(b.prunedAt) >= trackerRetention {
		b.prunedAt = now
		for key, bell := range b.tasks {
			if now.Sub(bell.lastSeen) > trackerRetention {
				delete(b.tasks, key)
			}
		}
	}
	bell := b.tasks[task.AttemptKey]
	if bell == nil {
		bell = &commandBell{rung: map[string]struct{}{task.DagRunId: {}}}
		if b.tasks == nil {
			b.tasks = make(map[string]*commandBell)
		}
		b.tasks[task.AttemptKey] = bell
	}
	bell.ops, bell.lastSeen = ops, now
	if len(ops) == 0 || len(bell.rung) == 0 {
		return nil
	}
	rung = slices.Sorted(maps.Keys(bell.rung))
	clear(bell.rung)
	return rung
}

// ring makes the next heartbeat of the task with attemptKey look at the control log of
// runID, one of its runs, for a command with the operation op. It returns whether the
// worker takes that.
func (b *commandBells) ring(attemptKey, runID, op string) coordinatorv1.CommandSupport {
	b.mu.Lock()
	defer b.mu.Unlock()
	bell := b.tasks[attemptKey]
	switch {
	case bell == nil:
		return coordinatorv1.CommandSupport_COMMAND_SUPPORT_UNKNOWN
	case !slices.Contains(bell.ops, op):
		return coordinatorv1.CommandSupport_COMMAND_SUPPORT_NOT_TAKEN
	}
	bell.rung[runID] = struct{}{}
	return coordinatorv1.CommandSupport_COMMAND_SUPPORT_TAKEN
}

// forget drops a task once the last status of its run is saved.
func (b *commandBells) forget(attemptKey string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.tasks, attemptKey)
}

// runCommands returns the unanswered commands with ops for the runs of task, whose
// heartbeat arrived.
func (h *Handler) runCommands(ctx context.Context, task *coordinatorv1.RunningTask, ops []string) []*coordinatorv1.RunCommand {
	var commands []*coordinatorv1.RunCommand
	for _, runID := range h.commandBells.heartbeat(task, ops, h.clock()) {
		commands = append(commands, h.loggedRunCommands(ctx, task, runID, ops)...)
	}
	return commands
}

// loggedRunCommands returns those of runID, the run of task or a child run in its
// process. It rings the run again until its saved status holds every answer.
func (h *Handler) loggedRunCommands(ctx context.Context, task *coordinatorv1.RunningTask, runID string, ops []string) []*coordinatorv1.RunCommand {
	root := ir.NewDAGRunRef(cmp.Or(task.RootDagRunName, task.DagName), cmp.Or(task.RootDagRunId, task.DagRunId))
	attempt, status, err := h.resolveLatestAttempt(ctx, task.DagName, runID, root)
	if err != nil {
		h.commandBells.ring(task.AttemptKey, runID, ops[0])
		return nil
	}
	if status.EffectiveClaimKey() != task.AttemptKey || status.Status != ir.Running {
		return nil
	}
	open, answered, err := loggedCommands(ctx, attempt, status.Answers)
	if err != nil {
		h.commandBells.ring(task.AttemptKey, runID, ops[0])
	}
	removeCommands(ctx, attempt, answered)
	open = slices.DeleteFunc(open, func(cmd dagrun.Command) bool { return !slices.Contains(ops, cmd.Op) })
	if len(open) == 0 {
		return nil
	}
	h.commandBells.ring(task.AttemptKey, runID, open[0].Op)
	commands, err := convert.CommandsToProto(status.AttemptKey, open)
	if err != nil {
		logger.Warn(ctx, "Failed to pass the commands of a DAG run to its worker", tag.RunID(runID), tag.Error(err))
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
