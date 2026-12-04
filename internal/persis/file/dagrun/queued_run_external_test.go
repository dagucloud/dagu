// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/stretchr/testify/require"
)

// A queued run's creation may stall after it last renewed the DAG's lock and
// before its run moves into place. Once another process has taken the lock
// over and the repair has found the run absent, the creation must not make
// the run visible: if it then stopped, a later enqueue would be refused as a
// duplicate of a run that never reaches its queue.
func TestQueuedRunStalledPastItsLockNeverAppears(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	history := filepath.Join(tmp, "dag-runs")
	dag := &ir.DAG{Name: "stalled-creation"}
	ir.InitializeDefaults(dag)
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	newRepository := func(s persis.DAGRunStore) *persis.DAGRunRepository {
		return persis.NewDAGRunRepository(s,
			filedagrun.NewWorkDirStore(filepath.Join(history, ".dag-run-work"), history), persis.DAGRunRepositoryOptions{})
	}
	request := func(repository *persis.DAGRunRepository) intake.QueueRequest {
		return intake.QueueRequest{
			DAGRunRepository: repository,
			QueueStore:       queueStore,
			DAG:              dag,
			DAGRunID:         "run-1",
			LogBaseDir:       filepath.Join(tmp, "logs"),
		}
	}
	repository := newRepository(filedagrun.NewStore(history))

	stalled := filedagrun.NewStore(history)
	filedagrun.SetBeforeQueuedRunVisibleForTest(stalled, func() {
		// Another process takes the lock over, as it may once the creation
		// stops renewing it, and runs the repair.
		require.NoError(t, dirlock.ForceUnlock(filepath.Join(history, filedagrun.DAGDirName(history, dag.Name), "dag-runs")))
		require.NoError(t, queue.RepairAdmissions(ctx, repository, queueStore))
	})
	_, _ = intake.EnqueueRun(ctx, request(newRepository(stopsAfterCreate{DAGRunStore: stalled})))

	_, err := intake.EnqueueRun(ctx, request(repository))
	if !errors.Is(err, dagrun.ErrDAGRunAlreadyExists) {
		require.NoError(t, err)
	}
	require.NoError(t, queue.RepairAdmissions(ctx, repository, queueStore))
	items, err := queueStore.List(ctx, dag.ProcGroup())
	require.NoError(t, err)
	require.Len(t, items, 1)
}

var errStopped = errors.New("process stopped")

// stopsAfterCreate stands for a process that stops as soon as it has created
// its run, before it can publish it.
type stopsAfterCreate struct {
	persis.DAGRunStore
}

func (s stopsAfterCreate) CreateAttempt(ctx context.Context, req persis.DAGRunCreateAttemptRequest) (dagrun.Attempt, error) {
	if _, err := s.DAGRunStore.CreateAttempt(ctx, req); err != nil {
		return nil, err
	}
	return nil, errStopped
}
