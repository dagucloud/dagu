// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
)

// retryMarkerTempInfix is in the name of the temporary file of a marker write.
const retryMarkerTempInfix = retryCandidateExt + ".tmp."

// retryMarkerSettleAge is how long a marker stays after the last write that
// marked its run, while the run awaits no automatic retry. A scan that reads
// the run before that write's status lands, or reads a stale copy of it,
// sees no candidate, and the age keeps the marker for the status.
const retryMarkerSettleAge = 10 * time.Minute

// retryMarkers is where a store marks each run that a status write is about
// to make a retry candidate, and the base directory that markers name runs
// in. A marker is a hint: a scan judges each marked run from its latest
// status, and the full scan finds a candidate whose marker is missing. The
// zero value marks nothing.
type retryMarkers struct {
	dir  string
	base string
}

// retryMarker is what a marker holds: the run's directory relative to the
// base directory, with forward slashes.
type retryMarker struct {
	Run string `json:"run"`
}

// retryMarkerCache keeps what the last scan of the markers read of each
// marked run, by marker name, for at most limit runs.
type retryMarkerCache struct {
	mu      sync.Mutex
	limit   int
	entries map[string]retryMarkerEntry
}

// retryMarkerEntry is a marked run and its candidate status, nil when it
// awaits no automatic retry, as read while its marker, directory and status
// file had the infos. Every write that makes the run await a retry rewrites
// the marker.
type retryMarkerEntry struct {
	run        *DAGRun
	markerInfo os.FileInfo
	runInfo    os.FileInfo
	statusFile string
	statusInfo os.FileInfo
	candidate  *ir.DAGRunStatus
}

// awaitsAutoRetry reports whether status is a retry candidate with retries
// left, which is what a marker announces.
func awaitsAutoRetry(status ir.DAGRunStatus) bool {
	return isRetryCandidateStatus(status) && status.AutoRetryCount < status.AutoRetryLimit
}

// mark marks the run whose status file is statusFile.
func (markers retryMarkers) mark(statusFile string) error {
	if markers.dir == "" {
		return nil
	}
	runDir, _, ok := retryCandidateRootPaths(statusFile)
	if !ok {
		return nil
	}
	run, err := markers.run(runDir)
	if err != nil {
		return err
	}
	data, err := json.Marshal(retryMarker{Run: run})
	if err != nil {
		return fmt.Errorf("marshal retry marker: %w", err)
	}
	if err := fileutil.MkdirAll(markers.dir, 0750); err != nil {
		return fmt.Errorf("create retry marker directory: %w", err)
	}
	return fileutil.WriteFileAtomic(filepath.Join(markers.dir, retryMarkerName(run)), data, 0600)
}

// unmark removes the marker of the run in runDir, if it has one.
func (markers retryMarkers) unmark(runDir string) error {
	if markers.dir == "" {
		return nil
	}
	run, err := markers.run(runDir)
	if err != nil {
		return err
	}
	err = fileutil.Remove(filepath.Join(markers.dir, retryMarkerName(run)))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// run returns how a marker names the run in runDir.
func (markers retryMarkers) run(runDir string) (string, error) {
	rel, err := filepath.Rel(markers.base, runDir)
	if err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("run directory %s is not in %s", runDir, markers.base)
	}
	return filepath.ToSlash(rel), nil
}

// retryMarkerName is the file name of the marker of run.
func retryMarkerName(run string) string {
	sum := sha256.Sum256([]byte(run))
	return hex.EncodeToString(sum[:]) + retryCandidateExt
}

// ListMarkedRetryCandidates returns the marked runs that await an automatic
// retry, judged from their latest status, and reads no other run. It removes
// a marker that names no run, or a run that is gone or older than from, and
// the marker of a run that awaits no retry once no write has marked the run
// for ten minutes. Without markers, it lists every candidate as
// ListRetryCandidates does.
func (store *Store) ListMarkedRetryCandidates(ctx context.Context, from persis.TimeInUTC) ([]*ir.DAGRunStatus, error) {
	dir := store.retryMarkers.dir
	if dir == "" {
		return store.ListRetryCandidates(ctx, from)
	}
	entries, err := fileutil.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read retry marker directory %s: %w", dir, err)
	}

	previous := store.markedRuns.take()
	current := make(map[string]retryMarkerEntry, min(len(entries), store.markedRuns.limit))
	defer store.markedRuns.keep(current)

	var candidates []*ir.DAGRunStatus
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			logger.Warn(ctx, "Failed to read retry marker", tag.File(path), tag.Error(err))
			continue
		}

		var remove bool
		switch {
		case strings.Contains(name, retryMarkerTempInfix):
			// Left by a marker write that crashed.
			remove = !from.IsZero() && info.ModTime().Before(from.Time)
		case filepath.Ext(name) == retryCandidateExt:
			judged, err := store.judgeMarkedRun(ctx, name, info, previous[name], from)
			if errors.Is(err, os.ErrNotExist) {
				// Changed during the scan; the next scan judges it.
				continue
			}
			if err != nil {
				logger.Warn(ctx, "Failed to read a run marked for retry", tag.File(path), tag.Error(err))
				continue
			}
			switch {
			case judged.run == nil:
				remove = true
			case judged.candidate == nil && time.Since(info.ModTime()) >= retryMarkerSettleAge:
				// A write that marks the run again replaces the marker, so
				// the marker goes only if it is still the one judged.
				remove = unchangedRetryMarker(path, info)
			default:
				if len(current) < store.markedRuns.limit {
					current[name] = judged
				}
				if judged.candidate != nil {
					candidate := *judged.candidate
					candidates = append(candidates, &candidate)
				}
			}
		default:
			continue
		}
		if !remove {
			continue
		}
		if err := fileutil.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Warn(ctx, "Failed to remove retry marker", tag.File(path), tag.Error(err))
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].CreatedAt > candidates[j].CreatedAt
	})
	return candidates, nil
}

// judgeMarkedRun reads the run that the marker name marks, unless cached
// shows the marker and the run unchanged. A nil run means the marker goes:
// it names no run, or a run that is gone or older than from.
func (store *Store) judgeMarkedRun(ctx context.Context, name string, markerInfo os.FileInfo, cached retryMarkerEntry, from persis.TimeInUTC) (retryMarkerEntry, error) {
	if cached.run == nil || !sameRetryCandidateFile(cached.markerInfo, markerInfo) {
		run, err := store.readRetryMarker(name)
		if err != nil || run == nil {
			return retryMarkerEntry{}, err
		}
		cached = retryMarkerEntry{run: run}
	}
	run := cached.run
	if !from.IsZero() && run.timestamp.Before(from.Time) {
		return retryMarkerEntry{}, nil
	}
	runInfo, err := os.Stat(run.baseDir)
	if errors.Is(err, os.ErrNotExist) {
		return retryMarkerEntry{}, nil
	}
	if err != nil {
		return retryMarkerEntry{}, err
	}
	if cached.runInfo != nil && sameRetryCandidateFile(cached.runInfo, runInfo) && cached.statusFile != "" {
		if info, err := os.Stat(cached.statusFile); err == nil && sameRetryCandidateFile(cached.statusInfo, info) {
			return cached, nil
		}
	}

	judged := retryMarkerEntry{run: run, markerInfo: markerInfo, runInfo: runInfo}
	// One listing decides the attempt judged and the attempts newer than
	// it, so the checks below see them from the same view of the run.
	attDirs, err := run.listAttemptDirs()
	if err != nil {
		return retryMarkerEntry{}, err
	}
	// The status cache that the UI shares is left alone, as the full scan,
	// which reads no status, leaves it.
	attempt, err := run.latestAttemptIn(ctx, attDirs, nil)
	if errors.Is(err, dagrun.ErrNoStatusData) {
		return judged, nil
	}
	if err != nil {
		return retryMarkerEntry{}, err
	}
	// The attempts newer than the judged one hold no status yet, or a
	// dequeue hid them. A dequeue leaves the failed attempt before it no
	// automatic retry, or the dequeue would not last, even once a newer
	// attempt is created.
	judgedDir := filepath.Base(filepath.Dir(attempt.file))
	var newer bool
	for _, dir := range attDirs {
		if dir == judgedDir {
			break
		}
		if strings.HasPrefix(dir, ".") {
			return judged, nil
		}
		// A dequeue during the scan renames an attempt listed here, which
		// the attempt search then skipped as having no status. The caller
		// leaves a run that changed during the scan to the next scan.
		if _, err := os.Stat(filepath.Join(run.baseDir, dir)); err != nil {
			return retryMarkerEntry{}, err
		}
		newer = true
	}
	// The info is taken before the read, so a status written during the read
	// is read again by the next scan.
	if judged.statusInfo, err = os.Stat(attempt.file); err != nil {
		return retryMarkerEntry{}, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return retryMarkerEntry{}, err
	}
	// The first status of a newer attempt changes nothing that the cache
	// compares, so the judgement is cached only when no attempt is newer.
	if !newer {
		judged.statusFile = attempt.file
	}
	if awaitsAutoRetry(*status) {
		candidate := retryCandidateStatus(*status)
		judged.candidate = &candidate
	}
	return judged, nil
}

// unchangedRetryMarker reports whether the marker at path is still the file
// that info describes. It opens the marker, since on a network file system a
// stat can return attributes that the client cached before a write.
func unchangedRetryMarker(path string, info os.FileInfo) bool {
	file, err := fileutil.Open(path)
	if err != nil {
		return false
	}
	current, err := file.Stat()
	_ = file.Close()
	return err == nil && sameRetryCandidateFile(info, current)
}

// readRetryMarker returns the run that the marker name marks, or nil when
// the marker is corrupt.
func (store *Store) readRetryMarker(name string) (*DAGRun, error) {
	data, err := fileutil.ReadFile(filepath.Join(store.retryMarkers.dir, name))
	if err != nil {
		return nil, err
	}
	var marker retryMarker
	if json.Unmarshal(data, &marker) != nil || retryMarkerName(marker.Run) != name {
		return nil, nil
	}
	rel := filepath.FromSlash(marker.Run)
	if !filepath.IsLocal(rel) {
		return nil, nil
	}
	run, err := store.dagRun(filepath.Join(store.baseDir, rel))
	if err != nil {
		return nil, nil
	}
	return run, nil
}

// take returns the entries of the last scan, which the cache no longer
// holds until keep.
func (cache *retryMarkerCache) take() map[string]retryMarkerEntry {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	entries := cache.entries
	cache.entries = nil
	return entries
}

// keep makes entries the ones of the last scan.
func (cache *retryMarkerCache) keep(entries map[string]retryMarkerEntry) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.entries = entries
}
