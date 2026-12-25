// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package persis

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/runstate"
)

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
		log:        controlLogOf(attempt),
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
	// log is nil for a run that takes no commands.
	log dagrun.ControlLog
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
	waits := status.Status == ir.Waiting
	if a.log == nil || !waits && !status.Status.IsTerminal() {
		return a.Write(ctx, status)
	}
	// The run must end, so it parks without the lock too.
	unlock, _ := LockRun(ctx, a.Attempt)
	err := ParkAttempt(ctx, a.Attempt, &status)
	unlock()
	if err != nil {
		return err
	}
	if waits && status.Status != ir.Waiting {
		a.repository.abortWaitingSubRuns(ctx, &status)
	}
	return nil
}

func (a runStateAttempt) RecordOutputs(ctx context.Context, outputs *ir.DAGRunOutputs) error {
	return a.WriteOutputs(ctx, outputs)
}

func (a runStateAttempt) RequestCancel(ctx context.Context) error {
	return a.Abort(ctx)
}

func (a runStateAttempt) Commands(ctx context.Context) (bool, []dagrun.Command, error) {
	// Older versions, and a parent that stops its child run, only leave a flag.
	stop, err := a.IsAborting(ctx)
	if a.log == nil {
		return stop, nil, err
	}
	commands, logErr := a.log.Commands()
	if logErr != nil {
		logger.Warn(ctx, "Failed to read the commands of the DAG run", tag.Error(logErr))
	}
	stop = stop || slices.ContainsFunc(commands, dagrun.Command.Stops)
	return stop, slices.DeleteFunc(commands, dagrun.Command.Stops), err
}

func (a runStateAttempt) RemoveCommands(_ context.Context, commands []dagrun.Command) error {
	return a.log.Remove(commands)
}

func (a runStateAttempt) MaterializeWorkDir(ctx context.Context) (string, error) {
	return a.repository.MaterializeWorkDir(ctx, a.workDirRef)
}

func (a runStateAttempt) SnapshotWorkDir(ctx context.Context, localDir string) error {
	return a.repository.SnapshotWorkDir(ctx, a.workDirRef, localDir)
}
