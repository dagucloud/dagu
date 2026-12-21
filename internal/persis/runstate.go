// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
	"github.com/gofrs/flock"
)

// WithAttemptCancelLock serializes live retry with cooperating stop writers.
// A stop can still publish its marker if locking fails. The file stays in the attempt
// directory so concurrent openers always lock the same inode.
func WithAttemptCancelLock(ctx context.Context, dir string, fn func() error) error {
	if dir == "" {
		return fn() // in-memory attempt
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	lock := flock.New(filepath.Join(dir, ".cancel.lock"))
	locked, err := lock.TryLockContext(ctx, 10*time.Millisecond)
	if err != nil {
		return err
	}
	if !locked {
		return fmt.Errorf("attempt cancellation lock unavailable")
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

// NewRunStateStore adapts a DAG-run repository to runtime execution state.
func NewRunStateStore(repository *DAGRunRepository, prepared dagrun.Attempt) runstate.Store {
	return &runStateStore{repository: repository, prepared: prepared}
}

type runStateStore struct {
	repository *DAGRunRepository
	prepared   dagrun.Attempt
}

func (s *runStateStore) BeginAttempt(ctx context.Context, req runstate.BeginAttemptRequest) (runstate.Attempt, error) {
	if req.DAG != nil && req.DAG.HistRetentionRuns == 0 {
		if _, err := s.repository.RemoveOldDAGRuns(ctx, req.DAG.Name, s.repository.HistRetentionDays(req.DAG), DAGRunRetentionOptions{}); err != nil {
			logger.Error(ctx, "DAG runs data cleanup failed", tag.Error(err))
		}
	}
	if req.DAG != nil {
		if err := s.repository.PruneSlots(ctx, req.DAG.Name, req.DAG.SlotRetentionDays); err != nil {
			logger.Error(ctx, "Schedule slot record cleanup failed", tag.Error(err))
		}
	}

	attempt := s.prepared
	if attempt != nil {
		if req.AttemptID != "" && attempt.ID() != req.AttemptID {
			return nil, fmt.Errorf(
				"prepared attempt ID %q does not match requested attempt ID %q",
				attempt.ID(),
				req.AttemptID,
			)
		}
		attempt.SetDAG(req.DAG)
	} else {
		created, err := s.repository.CreateAttempt(ctx, req.DAG, time.Now(), req.RunID, runStateAttemptOptions(req))
		if err != nil {
			return nil, err
		}
		attempt = created
	}

	if req.DAG != nil && req.DAG.HistRetentionRuns > 0 {
		retentionRuns := req.DAG.HistRetentionRuns
		if _, err := s.repository.RemoveOldDAGRuns(ctx, req.DAG.Name, 0, DAGRunRetentionOptions{
			RetentionRuns: &retentionRuns,
		}); err != nil {
			logger.Error(ctx, "DAG runs data cleanup failed", tag.Error(err))
		}
	}

	return runStateAttempt{
		Attempt:    attempt,
		repository: s.repository,
		workDirRef: workDirRef(req),
	}, nil
}

func (s *runStateStore) OpenAttempt(ctx context.Context, ref ir.DAGRunRef) (runstate.Attempt, error) {
	attempt, err := s.repository.FindAttempt(ctx, ref)
	if err != nil {
		return nil, err
	}
	return runStateAttempt{
		Attempt:    attempt,
		repository: s.repository,
		workDirRef: dagrun.WorkDirRef{RootDAGRun: ref, DAGRun: ref},
	}, nil
}

func (s *runStateStore) OpenChildAttempt(ctx context.Context, root ir.DAGRunRef, childRunID string) (runstate.Attempt, error) {
	attempt, err := s.repository.FindSubAttempt(ctx, root, childRunID)
	if err != nil {
		return nil, err
	}
	return runStateAttempt{
		Attempt:    attempt,
		repository: s.repository,
		workDirRef: dagrun.WorkDirRef{RootDAGRun: root, DAGRun: ir.DAGRunRef{ID: childRunID}},
	}, nil
}

func workDirRef(req runstate.BeginAttemptRequest) dagrun.WorkDirRef {
	name := ""
	if req.DAG != nil {
		name = req.DAG.Name
	}
	ref := ir.NewDAGRunRef(name, req.RunID)
	root := req.RootDAGRun
	if root.Zero() {
		root = ref
	}
	return dagrun.WorkDirRef{RootDAGRun: root, DAGRun: ref}
}

func runStateAttemptOptions(req runstate.BeginAttemptRequest) DAGRunCreateAttemptOptions {
	opts := DAGRunCreateAttemptOptions{
		Retry:     req.Retry,
		AttemptID: req.AttemptID,
	}
	if req.RootDAGRun.ID != "" && req.RootDAGRun.ID != req.RunID {
		opts.RootDAGRun = req.RootDAGRun
	}
	return opts
}

type runStateAttempt struct {
	dagrun.Attempt
	repository *DAGRunRepository
	workDirRef dagrun.WorkDirRef
}

// AttemptDir returns the directory of the attempt, or "" when the attempt
// does not live in a local directory.
func (a runStateAttempt) AttemptDir() string {
	if d, ok := a.Attempt.(interface{ Dir() string }); ok {
		return d.Dir()
	}
	return ""
}

func (a runStateAttempt) RecordStatus(ctx context.Context, status ir.DAGRunStatus) error {
	return a.Write(ctx, status)
}

func (a runStateAttempt) RecordOutputs(ctx context.Context, outputs *ir.DAGRunOutputs) error {
	return a.WriteOutputs(ctx, outputs)
}

func (a runStateAttempt) RequestCancel(ctx context.Context) error {
	return a.Abort(ctx)
}

func (a runStateAttempt) CancelRequested(ctx context.Context) (bool, error) {
	return a.IsAborting(ctx)
}

func (a runStateAttempt) MaterializeWorkDir(ctx context.Context) (string, error) {
	return a.repository.MaterializeWorkDir(ctx, a.workDirRef)
}

func (a runStateAttempt) SnapshotWorkDir(ctx context.Context, localDir string) error {
	return a.repository.SnapshotWorkDir(ctx, a.workDirRef, localDir)
}
