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
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// Reasons a heartbeat response tells a worker to cancel a running attempt.
const (
	cancelReasonIncompleteTask = "running task is incomplete"
	cancelReasonLeaseMissing   = "lease missing"
	cancelReasonLeaseMismatch  = "lease belongs to another attempt"
	cancelReasonRunMissing     = "run data missing"
	cancelReasonSuperseded     = "superseded by a newer attempt"
	cancelReasonFailed         = "run already finished without success"
	cancelReasonRequested      = "cancel requested"
	cancelReasonWorkerStopped  = "worker removed with stop"
)

// missingTracker records since when heartbeats have found the data of a
// running attempt missing. Shared storage that stalls can report a file as
// missing for a moment, so an attempt is cancelled for missing data only
// after the data stays missing for a grace period.
type missingTracker struct {
	mu      sync.Mutex
	entries map[string]missingEntry // Keyed by attempt key
}

type missingEntry struct {
	since    time.Time // First heartbeat that found the data missing
	lastSeen time.Time // Latest heartbeat that found the data missing
}

// observe records that the data of attemptKey is missing at now. It reports
// whether this is the first such observation and whether the data has been
// missing for at least grace.
func (m *missingTracker) observe(attemptKey string, now time.Time, grace time.Duration) (first, expired bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.entries == nil {
		m.entries = make(map[string]missingEntry)
	}
	// Forget attempts that no heartbeat has reported for a grace period,
	// such as attempts whose worker stopped running them.
	for key, entry := range m.entries {
		if now.Sub(entry.lastSeen) > grace {
			delete(m.entries, key)
		}
	}
	entry, ok := m.entries[attemptKey]
	if !ok {
		entry.since = now
	}
	entry.lastSeen = now
	m.entries[attemptKey] = entry
	return !ok, now.Sub(entry.since) >= grace
}

// found records that the data of attemptKey was read.
func (m *missingTracker) found(attemptKey string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.entries, attemptKey)
}

// cancelIfStillMissing returns reason once the data of task has been missing
// for the stale lease threshold, and "" before that.
func (h *Handler) cancelIfStillMissing(
	ctx context.Context,
	tracker *missingTracker,
	task *coordinatorv1.RunningTask,
	reason string,
) string {
	first, expired := tracker.observe(task.AttemptKey, h.clock().UTC(), h.staleLeaseThreshold)
	if expired {
		return reason
	}
	if first {
		logger.Warn(ctx, "Running attempt data not found; cancelling only if it stays missing",
			tag.DAG(task.DagName),
			tag.RunID(task.DagRunId),
			tag.AttemptKey(task.AttemptKey),
			tag.Reason(reason),
			slog.Duration("grace", h.staleLeaseThreshold),
		)
	}
	return ""
}

// appendCancelledRun adds task to cancelledRuns and logs why its worker must
// cancel it.
func appendCancelledRun(
	ctx context.Context,
	cancelledRuns []*coordinatorv1.CancelledRun,
	workerID string,
	task *coordinatorv1.RunningTask,
	reason string,
) []*coordinatorv1.CancelledRun {
	logger.Info(ctx, "Telling worker to cancel running attempt",
		tag.WorkerID(workerID),
		tag.DAG(task.GetDagName()),
		tag.RunID(task.GetDagRunId()),
		tag.AttemptKey(task.GetAttemptKey()),
		tag.Reason(reason),
	)
	return appendCancelledRunIfMissing(cancelledRuns, task.GetAttemptKey())
}
