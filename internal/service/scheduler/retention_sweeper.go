// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// retentionSweepInterval is the gap between two sweeps, so a run is removed
// within a day after its retention ends.
const retentionSweepInterval = 24 * time.Hour

// retentionSweeper removes the finished DAG runs older than the server's
// retention, also for a DAG that does not run or has no definition.
//
// A DAG with a definition keeps its runs for its own hist_retention_days when
// that is longer, and a DAG that keeps a number of runs is left alone. A DAG
// whose definition is gone or does not load has the server's retention.
type retentionSweeper struct {
	dagRunRepository *persis.DAGRunRepository
	entries          func() []DAGEntry
	retentionDays    int
	interval         time.Duration
	now              func() time.Time
}

func newRetentionSweeper(dagRunRepository *persis.DAGRunRepository, entries func() []DAGEntry, retentionDays int) *retentionSweeper {
	return &retentionSweeper{
		dagRunRepository: dagRunRepository,
		entries:          entries,
		retentionDays:    retentionDays,
		interval:         retentionSweepInterval,
		now:              time.Now,
	}
}

// run sweeps once, then at each interval until ctx ends.
func (r *retentionSweeper) run(ctx context.Context) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		r.sweep(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// sweep removes the runs past retention of every DAG that holds runs.
func (r *retentionSweeper) sweep(ctx context.Context) {
	started := r.now()

	// keepRuns marks a DAG that keeps a number of runs instead of days.
	const keepRuns = -1
	retention := make(map[string]int)
	for _, entry := range r.entries() {
		dag := entry.DAG
		if dag == nil || dag.Name == "" {
			continue
		}
		days := max(r.retentionDays, dag.HistRetentionDays)
		if dag.HistRetentionRuns > 0 {
			days = keepRuns
		}
		// Definitions that share a name share their runs: the longest
		// retention among them applies.
		if known, ok := retention[dag.Name]; ok && (known == keepRuns || (days != keepRuns && days <= known)) {
			continue
		}
		retention[dag.Name] = days
	}

	defined := make([]string, 0, len(retention))
	removed := 0
	for name, days := range retention {
		defined = append(defined, name)
		if days != keepRuns {
			removed += r.remove(ctx, name, days, started)
		}
	}

	names, err := r.dagRunRepository.DAGNames(ctx, defined)
	if err != nil {
		logger.Warn(ctx, "Failed to list the DAGs that hold runs", tag.Error(err))
	}
	for _, name := range names {
		removed += r.remove(ctx, name, r.retentionDays, started)
	}

	if removed > 0 {
		logger.Info(ctx, "Removed DAG runs past retention",
			tag.Count(removed),
			slog.Duration("duration", r.now().Sub(started)),
		)
	}
}

// remove removes the finished runs of the DAG older than days before now,
// and returns how many it removed.
func (r *retentionSweeper) remove(ctx context.Context, name string, days int, now time.Time) int {
	if ctx.Err() != nil {
		return 0
	}
	olderThan := now.AddDate(0, 0, -days)
	removed, err := r.dagRunRepository.RemoveOldDAGRuns(ctx, name, days, persis.DAGRunRetentionOptions{OlderThan: &olderThan})
	if err != nil && ctx.Err() == nil {
		logger.Warn(ctx, "Failed to remove DAG runs past retention", tag.DAG(name), tag.Error(err))
	}
	return len(removed)
}
