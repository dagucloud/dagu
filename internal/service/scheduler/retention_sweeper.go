// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"log/slog"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
)

const (
	// retentionSweepDelay keeps the first sweep clear of the scheduler's
	// start, and a scheduler that restarts in a loop from sweeping each time.
	retentionSweepDelay = 5 * time.Minute
	// retentionSweepInterval is the gap between two sweeps, so a run is
	// removed within a day after its retention ends.
	retentionSweepInterval = 24 * time.Hour
)

// retentionSweeper removes, once per interval, the finished DAG runs past
// retention, also those of a DAG that does not run or has no definition.
type retentionSweeper struct {
	// sweep removes the runs past retention, given the defined DAGs, or is
	// nil while the retention is unset.
	sweep func(ctx context.Context, definitions []*ir.DAG) (persis.DAGRunSweepResult, error)
	// expire, when set, removes the copy for dagu migrate undo once it
	// expires.
	expire   func(ctx context.Context) error
	entries  func() []DAGEntry
	delay    time.Duration
	interval time.Duration
}

func newRetentionSweeper(dagRunRepository *persis.DAGRunRepository, entries func() []DAGEntry) *retentionSweeper {
	return &retentionSweeper{
		sweep:    dagRunRepository.SweepExpiredDAGRuns,
		entries:  entries,
		delay:    retentionSweepDelay,
		interval: retentionSweepInterval,
	}
}

// run sweeps after the delay, then at each interval until ctx ends.
func (r *retentionSweeper) run(ctx context.Context) {
	timer := time.NewTimer(r.delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		r.sweepOnce(ctx)
		timer.Reset(r.interval)
	}
}

func (r *retentionSweeper) sweepOnce(ctx context.Context) {
	defer func() {
		if rec := recover(); rec != nil {
			logger.Error(ctx, "DAG run retention sweep panicked", tag.Error(panicToError(rec)))
		}
	}()
	if r.expire != nil {
		if err := r.expire(ctx); err != nil && ctx.Err() == nil {
			logger.Warn(ctx, "Failed to remove the expired copy for dagu migrate undo", tag.Error(err))
		}
	}
	if r.sweep == nil {
		return
	}

	started := time.Now()
	entries := r.entries()
	definitions := make([]*ir.DAG, 0, len(entries))
	for _, entry := range entries {
		definitions = append(definitions, entry.DAG)
	}

	result, err := r.sweep(ctx, definitions)
	attrs := []slog.Attr{
		slog.Int("removed", result.Removed),
		slog.Int("skipped", result.Skipped),
		slog.Int("failed", result.Failed),
		slog.Int("unknown_retention", result.Unknown),
		tag.Duration(time.Since(started)),
	}
	switch {
	case err != nil && ctx.Err() == nil:
		logger.Warn(ctx, "DAG run retention sweep finished with errors", append(attrs, tag.Error(err))...)
	case result.Removed+result.Skipped+result.Unknown > 0:
		logger.Info(ctx, "Removed DAG runs past retention", attrs...)
	}
}
