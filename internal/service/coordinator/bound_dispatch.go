// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/inventory"
)

// goneWorkerGrace is how long a worker node must have been silent, and its
// run's task must have waited, before the coordinator fails a bound run for
// it, and how long the resume of a sub DAG-run must have been pending before
// it ends when no worker is left for it. It is the wait for a matching worker,
// so a replacement that registers within it still takes the run; without that
// wait it is the stale heartbeat threshold.
func (h *Handler) goneWorkerGrace() time.Duration {
	if h.workerWaitTimeout > 0 {
		return h.workerWaitTimeout
	}
	return h.staleHeartbeatThreshold
}

// expireGoneWorkerDispatches ends the wait of the pending tasks whose worker
// is gone: those bound to a worker node, and those that resume a sub DAG-run
// for which no worker is left. The coordinator refuses or holds such a task
// while no worker is up, but one admitted before then waits for a worker to
// poll and never expires, so its run, or the root that waits for it, would
// keep its queue slot. Expiring the task makes it unclaimable, in the store,
// before its run ends, so a replacement worker's claim and the end cannot
// both happen, and a restart between the two leaves the task for the next
// pass.
func (h *Handler) expireGoneWorkerDispatches(ctx context.Context, now time.Time) {
	if h.dispatchTaskStore == nil || h.stores(ctx).DAGRunRepository == nil {
		return
	}
	grace := h.goneWorkerGrace()
	if grace <= 0 || now.Sub(h.startedAt) < grace {
		return
	}
	cutoff := now.Add(-grace)
	tasks, err := h.dispatchTaskStore.ListBoundPending(ctx, cutoff)
	if err != nil {
		logger.Warn(ctx, "Failed to list the pending dispatches that wait for one worker or resume a sub DAG-run", tag.Error(err))
		return
	}
	workers := h.healthyWorkersOnce(ctx)
	for _, task := range tasks {
		reason, gone, err := h.taskWorkerGone(ctx, task, workers, now, grace)
		if err != nil {
			logger.Warn(ctx, "Failed to tell whether the worker of a pending dispatch is gone",
				tag.WorkerID(task.BoundNode), tag.RunID(task.DAGRunID), tag.Error(err))
			continue
		}
		if !gone {
			continue
		}
		expired, err := h.dispatchTaskStore.ExpirePending(context.WithoutCancel(ctx), task.AttemptKey, reason, cutoff, now)
		if err != nil {
			logger.Warn(ctx, "Failed to expire a pending dispatch whose worker is gone",
				tag.WorkerID(task.BoundNode), tag.RunID(task.DAGRunID), tag.Error(err))
			continue
		}
		if !expired {
			continue
		}
		logger.Warn(ctx, "The worker of a pending dispatch is gone; ending the wait of its run",
			tag.WorkerID(task.BoundNode), tag.RunID(task.DAGRunID), tag.AttemptKey(task.AttemptKey),
			slog.String("reason", reason))
		task.ExpiredReason = reason
		h.failHeldDispatch(ctx, task, workers, now)
	}
}

// healthyWorkers returns the workers that are up.
type healthyWorkers func() ([]dispatch.WorkerHeartbeatRecord, error)

// healthyWorkersOnce returns the workers that are up when they are first asked
// for, so that a pass over many tasks lists them at most once.
func (h *Handler) healthyWorkersOnce(ctx context.Context) healthyWorkers {
	return sync.OnceValues(func() ([]dispatch.WorkerHeartbeatRecord, error) {
		return h.listHealthyWorkers(ctx)
	})
}

// taskWorkerGone reports whether the worker that a pending task waits for is
// gone, and the run error that says why.
func (h *Handler) taskWorkerGone(ctx context.Context, task *dispatch.DispatchTask, workers healthyWorkers, now time.Time, grace time.Duration) (string, bool, error) {
	if task.BoundNode == "" {
		records, err := workers()
		if err != nil || pendingShortfall(records, task) == nil {
			return "", false, err
		}
		return h.heldDispatchError(task, workers), true, nil
	}
	record, lastSeen, err := h.lastHeartbeat(ctx, task.BoundNode)
	if err != nil {
		return "", false, err
	}
	reason, gone, err := h.boundWorkerGone(ctx, task.BoundNode, lastSeen, now, grace)
	if err == nil && !gone && record != nil {
		reason, gone = boundWorkerCannotServe(task, *record)
	}
	return reason, gone, err
}

// boundWorkerGone reports whether the worker node has been gone for the grace,
// and the run error that says why. A worker is gone when it sent no heartbeat
// for the grace, as its heartbeat record or, once that is dropped, its worker
// node record shows, or when nothing shows it. A worker that heartbeats is
// not gone, also while it is being removed, since a replacement may take its
// place. The node record of a worker recorded as online dates only its first
// heartbeat, so it says nothing of when the worker was last seen.
func (h *Handler) boundWorkerGone(ctx context.Context, node string, lastSeen, now time.Time, grace time.Duration) (string, bool, error) {
	if lastSeen.IsZero() && h.workerNodes != nil {
		recorded, err := h.workerNodes.store.Get(ctx, node)
		switch {
		case errors.Is(err, inventory.ErrWorkerNodeNotFound):
		case err != nil:
			return "", false, err
		case !recorded.Online:
			lastSeen = recorded.LastSeenAt
		}
	}
	if !lastSeen.IsZero() && now.Sub(lastSeen) < grace {
		return "", false, nil
	}
	removed, err := h.workerRemoved(ctx, node)
	if err != nil {
		return "", false, err
	}
	if removed {
		return fmt.Sprintf("worker node %q was removed before it took the run", node), true, nil
	}
	return fmt.Sprintf("worker node %q is offline and did not take the run within %s", node, grace), true, nil
}

// boundWorkerCannotServe reports whether the last heartbeat record of the
// worker node the task is bound to says that it cannot take the task, and
// the run error that says why: it has no namespaces, for a task of another
// namespace, or it does not run a connection consumer that the task uses.
func boundWorkerCannotServe(task *dispatch.DispatchTask, record dispatch.WorkerHeartbeatRecord) (string, bool) {
	node := task.BoundNode
	record = withLegacyConsumers(record)
	switch {
	case task.Namespace != (dispatch.NamespaceScope{}) && !record.Namespaces:
		return fmt.Sprintf("worker node %q runs %s without namespaces on, so it cannot take a run of another namespace; upgrade it to %s and turn namespaces on",
			node, daguVersion(record.Version), daguVersion(config.Version)), true
	case !dispatch.RunsConnectionConsumers(record.ConnectionConsumers, task.ConnectionConsumers):
		shortfall := connectionShortfall([]dispatch.WorkerHeartbeatRecord{record}, nil, "", task.ConnectionConsumers)
		return fmt.Sprintf("worker node %q: %v", node, shortfall), true
	}
	return "", false
}

// lastHeartbeat returns the last heartbeat record of the worker and when it
// arrived, as the shared presence store or, without that store, this
// coordinator's copy holds them, or nil and the zero time when none is held.
func (h *Handler) lastHeartbeat(ctx context.Context, workerID string) (*dispatch.WorkerHeartbeatRecord, time.Time, error) {
	if h.workerHeartbeatStore == nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		info, ok := h.heartbeats[workerID]
		if !ok {
			return nil, time.Time{}, nil
		}
		return &dispatch.WorkerHeartbeatRecord{
			WorkerID: workerID, Namespaces: info.namespaces, Version: info.version,
			ConnectionConsumers: info.connectionConsumers, LastHeartbeatAt: info.lastHeartbeatAt.UnixMilli(),
		}, info.lastHeartbeatAt, nil
	}
	record, err := h.workerHeartbeatStore.Get(ctx, workerID)
	if errors.Is(err, dispatch.ErrWorkerHeartbeatNotFound) {
		return nil, time.Time{}, nil
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	return record, record.LastHeartbeatTime(), nil
}
