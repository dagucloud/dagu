// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

const (
	// dagFileSnapshotRetries bounds how long watcher handling waits for
	// atomic replace operations to settle before treating the file as deleted.
	dagFileSnapshotRetries = 6
	// dagFileSnapshotInitialWait keeps the common retry path short for
	// transient Windows sharing and rename gaps.
	dagFileSnapshotInitialWait = 10 * time.Millisecond
	// dagFileSnapshotMaxWait caps backoff so watcher processing stays responsive.
	dagFileSnapshotMaxWait = 100 * time.Millisecond
)

// dagFileSource resolves watched DAG files into stable metadata snapshots.
type dagFileSource struct {
	dir  string
	load func(context.Context, string) (*ir.DAG, error)
}

// dagFileSnapshot represents the scheduler-visible state of one DAG file.
type dagFileSnapshot struct {
	dag    *ir.DAG
	exists bool
	// blocked reports a file that does not load here: one that exists but
	// does not load until its workspace label is settled, or another
	// namespace's, as one that runs in place as its.
	blocked bool
	// stamp is taken before the file is read, so a write that lands during the
	// load is still seen as a change by the next full refresh.
	stamp dagFileStamp
	// statAt is when stamp was taken, in Unix nanoseconds.
	statAt int64
}

// newDAGFileSource creates the production DAG file source for a watched directory.
func newDAGFileSource(dir string, dagRepository *persis.DAGRepository) *dagFileSource {
	load := loadDAGMetadata
	if dagRepository != nil {
		load = func(ctx context.Context, filePath string) (*ir.DAG, error) {
			return dagRepository.GetMetadata(ctx, filePath)
		}
	}
	return &dagFileSource{
		dir:  dir,
		load: load,
	}
}

// loadDAGMetadata loads only scheduler metadata from a DAG spec file.
func loadDAGMetadata(ctx context.Context, filePath string) (*ir.DAG, error) {
	return spec.Load(
		ctx,
		filePath,
		spec.OnlyMetadata(),
		spec.WithoutEval(),
		spec.SkipSchemaValidation(),
	)
}

// snapshot returns the current stable state of a DAG file for watcher handling.
func (s *dagFileSource) snapshot(ctx context.Context, fileName string) (dagFileSnapshot, error) {
	filePath := filepath.Join(s.dir, fileName)
	wait := dagFileSnapshotInitialWait

	for attempt := 0; ; attempt++ {
		statAt := time.Now().UnixNano()
		var stamp dagFileStamp
		if info, err := os.Stat(filePath); err == nil {
			stamp = dagFileStamp{size: info.Size(), modTime: info.ModTime().UnixNano()}
		}
		dag, err := s.load(ctx, filePath)
		if err == nil {
			return dagFileSnapshot{dag: dag, exists: true, stamp: stamp, statAt: statAt}, nil
		}

		if errors.Is(err, ErrExternalSymlinkDisabled) || !errors.Is(err, os.ErrNotExist) {
			return dagFileSnapshot{}, err
		}
		// A file that does not load until its workspace label is settled
		// exists, so waiting for it changes nothing. It is left out, and
		// the full refresh reports it once.
		if _, ok := errors.AsType[*unsettledError](err); ok {
			return dagFileSnapshot{blocked: true}, nil
		}
		// Another namespace's file stays its while it is replaced.
		if lookupErr, ok := errors.AsType[*namespaceLookupError](err); ok && lookupErr.owned {
			return dagFileSnapshot{blocked: true}, nil
		}
		if attempt >= dagFileSnapshotRetries {
			return dagFileSnapshot{exists: false}, nil
		}
		if !sleepDAGFileSnapshot(ctx, wait) {
			return dagFileSnapshot{}, ctx.Err()
		}
		wait *= 2
		if wait > dagFileSnapshotMaxWait {
			wait = dagFileSnapshotMaxWait
		}
	}
}

// sleepDAGFileSnapshot waits between snapshot retries while honoring cancellation.
func sleepDAGFileSnapshot(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
