// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/inventory"
)

// goneWorkerGrace is how long a worker node must have been silent, and its
// run's task must have waited, before the coordinator fails a bound run for
// it. It is the wait for a matching worker, so a replacement that registers
// within it still takes the run; without that wait it is the stale heartbeat
// threshold.
func (h *Handler) goneWorkerGrace() time.Duration {
	if h.workerWaitTimeout > 0 {
		return h.workerWaitTimeout
	}
	return h.staleHeartbeatThreshold
}

// expireGoneWorkerDispatches ends the wait of the pending tasks bound to a
// worker node that is gone. The coordinator refuses a new bound dispatch while
// the worker is offline, but a task admitted before then waits for the worker
// to poll and never expires, so its run would keep its queue slot. Expiring
// the task makes it unclaimable, in the store, before its run fails, so a
// replacement worker's claim and the failure cannot both happen, and a
// restart between the two leaves the task for the next pass.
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
		logger.Warn(ctx, "Failed to list pending dispatches bound to a worker node", tag.Error(err))
		return
	}
	for _, task := range tasks {
		reason, gone, err := h.boundWorkerGone(ctx, task.BoundNode, now, grace)
		if err == nil && !gone && task.Project != (dispatch.ProjectScope{}) {
			reason, gone, err = h.boundWorkerWithoutProjects(ctx, task.BoundNode)
		}
		if err == nil && !gone && storedTaskNeedsSandbox(ctx, task) {
			reason, gone, err = h.boundWorkerWithoutSandbox(ctx, task.BoundNode)
		}
		if err != nil {
			logger.Warn(ctx, "Failed to tell whether a bound worker is gone",
				tag.WorkerID(task.BoundNode), tag.RunID(task.DAGRunID), tag.Error(err))
			continue
		}
		if !gone {
			continue
		}
		expired, err := h.dispatchTaskStore.ExpirePending(context.WithoutCancel(ctx), task.AttemptKey, reason, cutoff, now)
		if err != nil {
			logger.Warn(ctx, "Failed to expire a dispatch bound to a gone worker",
				tag.WorkerID(task.BoundNode), tag.RunID(task.DAGRunID), tag.Error(err))
			continue
		}
		if !expired {
			continue
		}
		logger.Warn(ctx, "A worker node is gone before taking its bound run; failing the run",
			tag.WorkerID(task.BoundNode), tag.RunID(task.DAGRunID), tag.AttemptKey(task.AttemptKey),
			slog.String("reason", reason))
		task.ExpiredReason = reason
		h.failHeldDispatch(ctx, task, now)
	}
}

// boundWorkerGone reports whether the worker node has been gone for the grace,
// and the run error that says why. A worker is gone when it sent no heartbeat
// for the grace, as its heartbeat record or, once that is dropped, its worker
// node record shows, or when nothing shows it. A worker that heartbeats is
// not gone, also while it is being removed, since a replacement may take its
// place. The node record of a worker recorded as online dates only its first
// heartbeat, so it says nothing of when the worker was last seen.
func (h *Handler) boundWorkerGone(ctx context.Context, node string, now time.Time, grace time.Duration) (string, bool, error) {
	lastSeen, err := h.workerLastSeen(ctx, node)
	if err != nil {
		return "", false, err
	}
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

// boundWorkerWithoutProjects reports whether the worker node's last
// heartbeat says it has no projects, so it takes no task of another
// project, and the run error that says why.
func (h *Handler) boundWorkerWithoutProjects(ctx context.Context, node string) (string, bool, error) {
	record, ok, err := h.boundWorkerHeartbeat(ctx, node)
	if !ok || err != nil || record.Projects {
		return "", false, err
	}
	return fmt.Sprintf("worker node %q runs %s without projects on, so it cannot take a run of another project; upgrade it to %s and turn projects on",
		node, daguVersion(record.Version), daguVersion(config.Version)), true, nil
}

// boundWorkerWithoutSandbox reports whether the worker node's last
// heartbeat reports no sandbox mode, so it takes no task that needs one, and
// the run error that says why.
func (h *Handler) boundWorkerWithoutSandbox(ctx context.Context, node string) (string, bool, error) {
	record, ok, err := h.boundWorkerHeartbeat(ctx, node)
	if !ok || err != nil || dispatch.MeetsSandboxNeed(record.SandboxMode, true) {
		return "", false, err
	}
	return fmt.Sprintf("worker node %q: %v", node, errNoSandboxWorkers), true, nil
}

// boundWorkerHeartbeat returns the last heartbeat of the worker node, as the
// shared presence record or, without that store, this coordinator's copy
// holds it; false when none is held.
func (h *Handler) boundWorkerHeartbeat(ctx context.Context, node string) (dispatch.WorkerHeartbeatRecord, bool, error) {
	if h.workerHeartbeatStore == nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		info, ok := h.heartbeats[node]
		if !ok {
			return dispatch.WorkerHeartbeatRecord{}, false, nil
		}
		return dispatch.WorkerHeartbeatRecord{Projects: info.projects, Version: info.version, SandboxMode: info.sandboxMode}, true, nil
	}
	record, err := h.workerHeartbeatStore.Get(ctx, node)
	if errors.Is(err, dispatch.ErrWorkerHeartbeatNotFound) {
		return dispatch.WorkerHeartbeatRecord{}, false, nil
	}
	if err != nil {
		return dispatch.WorkerHeartbeatRecord{}, false, err
	}
	return *record, true, nil
}

// workerLastSeen returns when the worker sent its last heartbeat, as the
// shared presence record or, without that store, this coordinator's copy
// holds it, or the zero time when none is held.
func (h *Handler) workerLastSeen(ctx context.Context, workerID string) (time.Time, error) {
	if h.workerHeartbeatStore == nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		if info, ok := h.heartbeats[workerID]; ok {
			return info.lastHeartbeatAt, nil
		}
		return time.Time{}, nil
	}
	record, err := h.workerHeartbeatStore.Get(ctx, workerID)
	if errors.Is(err, dispatch.ErrWorkerHeartbeatNotFound) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return record.LastHeartbeatTime(), nil
}
