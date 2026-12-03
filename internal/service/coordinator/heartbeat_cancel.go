// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// Reasons the coordinator cancels a running attempt or drops its lease.
const (
	cancelReasonIncompleteTask = "running task is incomplete"
	cancelReasonLeaseMissing   = "lease missing"
	cancelReasonLeaseMismatch  = "lease belongs to another attempt"
	cancelReasonOtherProject   = "lease belongs to another project"
	cancelReasonRunMissing     = "run data missing"
	cancelReasonOtherAttempt   = "latest status names another attempt"
	cancelReasonFailed         = "run already finished without success"
	cancelReasonRequested      = "cancel requested"
	cancelReasonWorkerStopped  = "worker removed with stop"
)

// trackerRetention is the shortest time an attemptTracker keeps an attempt
// that nothing reports any more. It is longer than a gap between the
// heartbeats of a running attempt, so a gap does not restart the wait for
// its data.
const trackerRetention = 10 * time.Minute

// attemptTracker records since when an attempt has been observed in a state,
// such as with its data missing. Shared storage that stalls can report a file
// as missing for a moment, so the coordinator acts on missing data only after
// it stays missing for a grace period.
type attemptTracker struct {
	mu        sync.Mutex
	entries   map[string]trackedAttempt // Keyed by attempt key
	retention time.Duration             // Replaces trackerRetention when longer
	prunedAt  time.Time                 // When unreported entries were last dropped
}

type trackedAttempt struct {
	since    time.Time // First observation of the state
	lastSeen time.Time // Latest observation of the state
}

// observe records that attemptKey is in the state at now. It reports whether
// this is the first such observation and whether the state has lasted for at
// least grace.
func (m *attemptTracker) observe(attemptKey string, now time.Time, grace time.Duration) (first, expired bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.entries == nil {
		m.entries = make(map[string]trackedAttempt)
	}
	m.pruneLocked(now)
	entry, ok := m.entries[attemptKey]
	if !ok {
		entry.since = now
	}
	entry.lastSeen = now
	m.entries[attemptKey] = entry
	return !ok, now.Sub(entry.since) >= grace
}

// keepFor makes the tracker keep an attempt that nothing reports for at
// least d, for an observer that reports attempts less often than
// trackerRetention.
func (m *attemptTracker) keepFor(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.retention = d
}

// pruneLocked drops the attempts that nothing has reported for the
// retention, such as attempts whose worker stopped running them. It scans
// the entries at most once per retention.
func (m *attemptTracker) pruneLocked(now time.Time) {
	retention := max(trackerRetention, m.retention)
	if now.Sub(m.prunedAt) < retention {
		return
	}
	m.prunedAt = now
	for key, entry := range m.entries {
		if now.Sub(entry.lastSeen) > retention {
			delete(m.entries, key)
		}
	}
}

// clear records that attemptKey has left the state.
func (m *attemptTracker) clear(attemptKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, attemptKey)
}

// stillMissing records that the data of an attempt is missing and reports
// whether it has stayed missing for the stale lease threshold.
func (h *Handler) stillMissing(
	ctx context.Context,
	tracker *attemptTracker,
	dagRun ir.DAGRunRef,
	attemptKey string,
	reason string,
) bool {
	first, expired := tracker.observe(attemptKey, h.clock().UTC(), h.staleLeaseThreshold)
	if first && !expired {
		logger.Warn(ctx, "Distributed run data not found; acting only if it stays missing",
			tag.DAG(dagRun.Name),
			tag.RunID(dagRun.ID),
			tag.AttemptKey(attemptKey),
			tag.Reason(reason),
			slog.Duration("grace", h.staleLeaseThreshold),
		)
	}
	return expired
}

// cancelIfStillMissing returns reason once the data of task has been missing
// for the stale lease threshold, and "" before that.
func (h *Handler) cancelIfStillMissing(
	ctx context.Context,
	tracker *attemptTracker,
	task *coordinatorv1.RunningTask,
	reason string,
) string {
	if h.stillMissing(ctx, tracker, ir.NewDAGRunRef(task.DagName, task.DagRunId), task.AttemptKey, reason) {
		return reason
	}
	return ""
}

// appendCancelledRun adds task to cancelledRuns and logs why its worker must
// cancel it. Heartbeats repeat a cancel until the worker drops the task, so
// only the first cancel of an attempt is logged.
func (h *Handler) appendCancelledRun(
	ctx context.Context,
	cancelledRuns []*coordinatorv1.CancelledRun,
	workerID string,
	task *coordinatorv1.RunningTask,
	reason string,
) []*coordinatorv1.CancelledRun {
	if first, _ := h.cancelsSent.observe(task.GetAttemptKey(), h.clock().UTC(), 0); first {
		logger.Info(ctx, "Telling worker to cancel running attempt",
			tag.WorkerID(workerID),
			tag.DAG(task.GetDagName()),
			tag.RunID(task.GetDagRunId()),
			tag.AttemptKey(task.GetAttemptKey()),
			tag.Reason(reason),
		)
	}
	return appendCancelledRunIfMissing(cancelledRuns, task.GetAttemptKey())
}
