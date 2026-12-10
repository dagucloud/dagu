// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/dagrunindex"
)

const (
	// removalLockHold is how long a removal by age keeps the lock of a run
	// history before it lets the processes waiting for it in.
	removalLockHold = 2 * time.Second
	// removalPause is how long it then leaves the lock free: long enough
	// for every waiter to try once.
	removalPause = 2 * lockRetryInterval
	// lockRenewAfter is the age at which it renews the lock before it
	// removes a run, so that no other process takes the lock over as stale.
	lockRenewAfter = LockStaleThreshold / 3
)

// RemoveExpiredDAGRuns implements persis.DAGRunStore.
func (store *Store) RemoveExpiredDAGRuns(ctx context.Context, req persis.DAGRunExpiryRequest) (persis.DAGRunExpiryResult, error) {
	if req.OlderThan.IsZero() {
		return persis.DAGRunExpiryResult{}, nil
	}
	return store.dataRoot(req.Name).removeExpired(ctx, req.OlderThan.Time, 0, req.DryRun, req.Hooks)
}

// SweepExpiredDAGRuns implements persis.DAGRunStore.
//
// A history is read only once a day directory of it is older than the
// server's retention, which no history's retention is shorter than.
func (store *Store) SweepExpiredDAGRuns(ctx context.Context, req persis.DAGRunSweepRequest) (persis.DAGRunSweepResult, error) {
	var result persis.DAGRunSweepResult
	if req.ServerDays <= 0 {
		return result, nil
	}
	dirs, err := listDirsSorted(store.baseDir, false, nil)
	if err != nil {
		return result, fmt.Errorf("failed to list run histories: %w", err)
	}

	defined := definedRetention(req.Definitions)
	now := req.Now.UTC()
	oldest := now.AddDate(0, 0, -req.ServerDays)
	var errs []error
	for _, dir := range dirs {
		if err := ctx.Err(); err != nil {
			return result, errors.Join(append(errs, err)...)
		}
		root := newDataRoot(store.baseDir, dir, store.artifactDir)
		root.paths = store.paths

		days, err := root.daysBefore(ctx, oldest)
		if err != nil {
			errs = append(errs, fmt.Errorf("run history %s: %w", dir, err))
			continue
		}
		if len(days) == 0 {
			continue
		}
		retention, ok := defined[strings.ToLower(dir)]
		if !ok {
			retention, ok = root.recordedRetention(ctx, req.ServerDays)
		}
		if !ok {
			result.Unknown++
			continue
		}
		if retention.KeepRuns {
			continue
		}

		removed, err := root.removeExpired(ctx, now.AddDate(0, 0, -retention.Days), retention.KeepNewest, false, req.Hooks)
		result.Removed += removed.Removed
		result.Skipped += removed.Skipped
		result.Failed += removed.Failed
		if err != nil {
			errs = append(errs, fmt.Errorf("run history %s: %w", dir, err))
		}
	}
	return result, errors.Join(errs...)
}

// definedRetention returns the retention of each history that a defined DAG
// keeps its runs in, by the name of its directory in lower case. DAGs whose
// names differ only in letter case share a directory on some file systems,
// so they share the longer retention on all of them.
func definedRetention(definitions map[string]persis.DAGRunRetention) map[string]persis.DAGRunRetention {
	defined := make(map[string]persis.DAGRunRetention, len(definitions))
	for name, retention := range definitions {
		for dir := range dagDirNames([]string{name}) {
			key := strings.ToLower(dir)
			if known, ok := defined[key]; ok {
				retention = retention.Merge(known)
			}
			defined[key] = retention
		}
	}
	return defined
}

// recordedRetention returns the retention that the newest run of the history
// recorded with its DAG, read from the newest attempt that holds one.
func (dr DataRoot) recordedRetention(ctx context.Context, serverDays int) (persis.DAGRunRetention, bool) {
	runs, err := dr.listRecentDAGRuns(ctx, latestAttemptLookback)
	if err != nil {
		return persis.DAGRunRetention{}, false
	}
	for _, run := range runs {
		attDirs, err := run.listAttemptDirs()
		if err != nil {
			continue
		}
		for _, attDir := range attDirs {
			data, err := fileutil.ReadFile(filepath.Join(run.baseDir, attDir, DAGDefinition))
			if err != nil {
				continue
			}
			// Only the retention is read, so a run stays readable when
			// the rest of the DAG it recorded no longer is.
			var recorded struct {
				HistRetentionDays int              `json:"histRetentionDays"`
				HistRetentionRuns int              `json:"histRetentionRuns"`
				RestartPolicy     ir.RestartPolicy `json:"restartPolicy"`
			}
			if err := json.Unmarshal(data, &recorded); err != nil {
				continue
			}
			return persis.NewDAGRunRetention(&ir.DAG{
				HistRetentionDays: recorded.HistRetentionDays,
				HistRetentionRuns: recorded.HistRetentionRuns,
				RestartPolicy:     recorded.RestartPolicy,
			}, serverDays), true
		}
	}
	return persis.DAGRunRetention{}, false
}

// daysBefore returns the day directories that can hold a run created before
// cutoff, oldest first.
func (dr DataRoot) daysBefore(ctx context.Context, cutoff time.Time) ([]string, error) {
	last := cutoff.UTC().Format("20060102")
	years, err := listDirsSorted(dr.dagRunsDir, false, reYear)
	if err != nil {
		return nil, fmt.Errorf("failed to list years: %w", err)
	}
	var days []string
	for _, year := range years {
		if year > last[:4] {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		yearPath := filepath.Join(dr.dagRunsDir, year)
		months, err := listDirsSorted(yearPath, false, reMonth)
		if err != nil {
			return nil, fmt.Errorf("failed to list months in %s: %w", yearPath, err)
		}
		for _, month := range months {
			if year+month > last[:6] {
				break
			}
			monthPath := filepath.Join(yearPath, month)
			monthDays, err := listDirsSorted(monthPath, false, reDay)
			if err != nil {
				return nil, fmt.Errorf("failed to list days in %s: %w", monthPath, err)
			}
			for _, day := range monthDays {
				if year+month+day > last {
					break
				}
				days = append(days, filepath.Join(monthPath, day))
			}
		}
	}
	return days, nil
}

// removeExpired removes the finished runs created and last updated before
// cutoff, oldest first, except the keepNewest newest runs, and tells hooks of
// each. A run it cannot judge or remove is counted as failed and passed over.
// A run whose cleanup fails once it is removed still counts as removed. The
// error reports the first cause of each.
func (dr DataRoot) removeExpired(ctx context.Context, cutoff time.Time, keepNewest int, dryRun bool, hooks persis.DAGRunRemovalHooks) (persis.DAGRunExpiryResult, error) {
	e := &expiry{root: dr, cutoff: cutoff.UTC(), keepNewest: keepNewest, dryRun: dryRun, hooks: hooks, hold: removalLockHold}
	// Deferred, so that a hook that panics does not leave the history locked.
	defer e.unlock(ctx)
	err := e.run(ctx)
	if e.result.Failed > 0 {
		err = errors.Join(err, fmt.Errorf("%d DAG runs were not removed: %w", e.result.Failed, e.firstErr))
	}
	if e.cleanupFailed > 0 {
		err = errors.Join(err, fmt.Errorf("%d cleanups after removing DAG runs failed: %w", e.cleanupFailed, e.cleanupErr))
	}
	return e.result, err
}

// expiry is one removal by age over a run history.
//
// It holds the lock of the history while it judges and removes a run, so
// that no attempt of the run is created in between, and gives the lock up
// every hold so that the runs of the DAG keep starting.
type expiry struct {
	root   DataRoot
	cutoff time.Time
	// keepNewest is how many of the newest runs are kept whatever their age.
	keepNewest int
	dryRun     bool
	hooks      persis.DAGRunRemovalHooks
	// hold is how long the lock is kept before the waiters are let in.
	hold time.Duration
	// kept names the directories of the newest runs that are kept.
	kept map[string]struct{}

	result persis.DAGRunExpiryResult
	// firstErr is the first cause of a run counted as failed.
	firstErr error
	// cleanupFailed counts the cleanups that failed after a removal, and
	// cleanupErr is the first cause.
	cleanupFailed int
	cleanupErr    error

	locked    bool
	lockedAt  time.Time
	renewedAt time.Time
}

func (e *expiry) run(ctx context.Context) error {
	days, err := e.root.daysBefore(ctx, e.cutoff)
	if err != nil || len(days) == 0 {
		return err
	}
	if err := e.findKept(ctx); err != nil {
		return err
	}
	for _, day := range days {
		if err := e.removeDay(ctx, day); err != nil {
			return err
		}
	}
	return nil
}

// findKept lists the newest runs to keep. A run created meanwhile has no
// status older than the cutoff and is not removed either, so the newest runs
// of the history stay in place.
func (e *expiry) findKept(ctx context.Context) error {
	if e.keepNewest <= 0 {
		return nil
	}
	newest, err := e.root.listRecentDAGRuns(ctx, e.keepNewest)
	if err != nil {
		return fmt.Errorf("failed to list the newest runs: %w", err)
	}
	e.kept = make(map[string]struct{}, len(newest))
	for _, run := range newest {
		e.kept[filepath.Base(run.baseDir)] = struct{}{}
	}
	return nil
}

// removeDay removes the expired runs of one day directory, then the
// directory once it is empty.
func (e *expiry) removeDay(ctx context.Context, dayPath string) error {
	names, err := listDirsSorted(dayPath, false, reDAGRunDir)
	if err != nil {
		return fmt.Errorf("failed to list runs in %s: %w", dayPath, err)
	}
	removed := false
	for _, name := range names {
		if _, ok := e.kept[name]; ok {
			continue
		}
		run, err := newDAGRun(filepath.Join(dayPath, name), e.root.artifactDir, e.root.paths)
		if err != nil || !run.timestamp.Before(e.cutoff) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := e.lock(ctx); err != nil {
			return err
		}
		done, err := e.removeRun(ctx, run)
		if err != nil {
			return err
		}
		removed = removed || done
	}
	if removed && !e.dryRun {
		// The index of the day no longer matches its runs, and would keep
		// the directory from being empty.
		dagrunindex.DeleteIndex(dayPath)
		if err := e.root.removeEmptyDir(dayPath); err != nil {
			e.failCleanup(err)
		}
	}
	return nil
}

// removeRun removes run when it is finished and was last updated before the
// cutoff, and reports whether it did. Only losing the lock is an error.
func (e *expiry) removeRun(ctx context.Context, run *DAGRun) (bool, error) {
	removal, verdict, err := e.judge(ctx, run)
	if err != nil {
		e.fail(err)
		return false, nil
	}
	switch verdict {
	case runKept:
		return false, nil
	case runUnjudged:
		e.result.Skipped++
		return false, nil
	case runExpired:
	}

	if e.dryRun {
		e.result.Removed++
		e.told(ctx, removal)
		return true, nil
	}
	if e.hooks.Prepare != nil {
		if err := e.hooks.Prepare(ctx, removal); err != nil {
			e.fail(fmt.Errorf("prepare removal of dag-run %s: %w", run.dagRunID, err))
			return false, nil
		}
	}
	if time.Since(e.renewedAt) >= lockRenewAfter {
		if err := e.root.Heartbeat(ctx); err != nil {
			e.locked = false
			return false, fmt.Errorf("lost the lock of the run history: %w", err)
		}
		e.renewedAt = time.Now()
	}
	if err := run.Remove(ctx); err != nil {
		e.fail(fmt.Errorf("remove dag-run %s: %w", run.dagRunID, err))
		return false, nil
	}
	e.result.Removed++
	e.told(ctx, removal)
	return true, nil
}

// told tells the Removed hook of a removal. Its error does not stop the
// removal by age.
func (e *expiry) told(ctx context.Context, removal persis.DAGRunRemoval) {
	if e.hooks.Removed == nil {
		return
	}
	if err := e.hooks.Removed(ctx, removal); err != nil {
		e.failCleanup(err)
	}
}

type runVerdict int

const (
	// runKept is a run that is active, or was updated since the cutoff.
	runKept runVerdict = iota
	// runUnjudged is a run that holds no status.
	runUnjudged
	// runExpired is a finished run last updated before the cutoff.
	runExpired
)

// judge reads the latest status of run and of its sub-runs. The run is
// expired only when it and every sub-run are finished and none was updated
// since the cutoff: a sub-run can be retried long after its root ended.
func (e *expiry) judge(ctx context.Context, run *DAGRun) (persis.DAGRunRemoval, runVerdict, error) {
	status, verdict, err := e.judgeOne(ctx, run)
	if err != nil || verdict != runExpired {
		return persis.DAGRunRemoval{}, verdict, err
	}
	removal := persis.DAGRunRemoval{DAGRun: ir.NewDAGRunRef(status.Name, run.dagRunID), Status: status}

	subRuns, err := run.ListSubDAGRuns(ctx)
	if err != nil {
		return persis.DAGRunRemoval{}, runKept, err
	}
	for _, subRun := range subRuns {
		subStatus, verdict, err := e.judgeOne(ctx, subRun)
		if err != nil || verdict != runExpired {
			return persis.DAGRunRemoval{}, verdict, err
		}
		removal.SubStatuses = append(removal.SubStatuses, subStatus)
	}
	return removal, runExpired, nil
}

func (e *expiry) judgeOne(ctx context.Context, run *DAGRun) (*ir.DAGRunStatus, runVerdict, error) {
	attempt, err := run.LatestAttempt(ctx, nil)
	if errors.Is(err, dagrun.ErrNoStatusData) {
		return nil, runUnjudged, nil
	}
	if err != nil {
		return nil, runKept, fmt.Errorf("find the latest attempt of dag-run %s: %w", run.dagRunID, err)
	}
	// A retry holds an attempt directory before its first status.
	retrying, err := hasNewerStatuslessAttempt(ctx, run, attempt)
	if err != nil {
		return nil, runKept, fmt.Errorf("list the attempts of dag-run %s: %w", run.dagRunID, err)
	}
	if retrying {
		return nil, runKept, nil
	}
	updated, err := attempt.ModTime()
	if err != nil {
		return nil, runKept, fmt.Errorf("read the update time of dag-run %s: %w", run.dagRunID, err)
	}
	if !updated.Before(e.cutoff) {
		return nil, runKept, nil
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return nil, runKept, fmt.Errorf("read the status of dag-run %s: %w", run.dagRunID, err)
	}
	if status.Status.IsActive() {
		return nil, runKept, nil
	}
	return status, runExpired, nil
}

// lock takes the lock of the history, after a pause when it was held for
// hold. A dry run takes no lock.
func (e *expiry) lock(ctx context.Context) error {
	if e.dryRun {
		return nil
	}
	if e.locked {
		if time.Since(e.lockedAt) < e.hold {
			return nil
		}
		e.unlock(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(removalPause):
		}
	}
	if err := e.root.Lock(ctx); err != nil {
		return fmt.Errorf("failed to acquire the lock of the run history: %w", err)
	}
	e.locked = true
	e.lockedAt = time.Now()
	e.renewedAt = e.lockedAt
	return nil
}

func (e *expiry) unlock(ctx context.Context) {
	if !e.locked {
		return
	}
	e.locked = false
	if err := e.root.Unlock(); err != nil {
		logger.Error(ctx, "Failed to unlock the run history", tag.Error(err))
	}
}

// fail counts a run that was not removed.
func (e *expiry) fail(err error) {
	e.result.Failed++
	if e.firstErr == nil {
		e.firstErr = err
	}
}

// failCleanup counts a cleanup that failed after a removal.
func (e *expiry) failCleanup(err error) {
	e.cleanupFailed++
	if e.cleanupErr == nil {
		e.cleanupErr = err
	}
}
