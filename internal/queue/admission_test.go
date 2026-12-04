// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each case leaves a recorded admission behind, as an enqueue that stopped
// before publishing does, and checks what the repair makes of it.
func TestRepairAdmissions(t *testing.T) {
	t.Run("PublishesOnceAcrossSchedulers", func(t *testing.T) {
		fixture := newAdmissionFixture(t)
		admission := fixture.recordQueued(t, "run")

		// Each scheduler process has its own stores over the same data.
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			repository, queueStore := fixture.otherProcess()
			wg.Go(func() { errs[i] = queue.RepairAdmissions(t.Context(), repository, queueStore) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))

		items := fixture.items(t, admission.Queue)
		require.Len(t, items, 1)
		assert.True(t, queue.MatchesRetryAdmission(items[0], fixture.status(t, admission.DAGRun)))
		assert.Empty(t, fixture.admissions(t))
	})

	// A publisher may stop after creating the item and before recording it as
	// published. The dispatcher acknowledges the item before removing it, and
	// a run handed to another node stays queued after its item is gone.
	t.Run("SkipsDispatchedRun", func(t *testing.T) {
		fixture := newAdmissionFixture(t)
		admission := fixture.recordQueued(t, "run")
		_, err := fixture.queueStore.EnsureAdmissionItem(t.Context(), queue.QueuePriorityHigh, admission)
		require.NoError(t, err)
		items := fixture.items(t, admission.Queue)
		require.Len(t, items, 1)
		require.NoError(t, queue.AcknowledgeRetryAdmission(t.Context(), fixture.repository, items[0]))
		_, err = fixture.queueStore.DeleteByItemIDs(t.Context(), admission.Queue, []string{items[0].ID()})
		require.NoError(t, err)

		require.NoError(t, queue.RepairAdmissions(t.Context(), fixture.repository, fixture.queueStore))

		assert.Empty(t, fixture.items(t, admission.Queue))
		assert.Equal(t, ir.Queued, fixture.status(t, admission.DAGRun).Status)
		assert.Empty(t, fixture.admissions(t))
	})

	t.Run("ForgetsRemovedRun", func(t *testing.T) {
		fixture := newAdmissionFixture(t)
		admission := fixture.recordQueued(t, "run")
		require.NoError(t, fixture.repository.RemoveDAGRun(t.Context(), admission.DAGRun, persis.DAGRunRemoveOptions{}))

		require.NoError(t, queue.RepairAdmissions(t.Context(), fixture.repository, fixture.queueStore))

		assert.Empty(t, fixture.items(t, admission.Queue))
		assert.Empty(t, fixture.admissions(t))
	})

	// The run is found absent without a search of the DAG's run history,
	// which here holds a day the repair cannot read.
	t.Run("ForgetsAbsentRunWithoutReadingHistory", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("directory permissions do not deny reading here")
		}
		fixture := newAdmissionFixture(t)
		unreadable := filepath.Join(fixture.history, filedagrun.DAGDirName(fixture.history, fixture.dag.Name), "dag-runs", "2020", "01", "01")
		require.NoError(t, os.MkdirAll(unreadable, 0o750))
		require.NoError(t, os.Chmod(unreadable, 0))
		t.Cleanup(func() { _ = os.Chmod(unreadable, 0o750) })
		status := ir.DAGRunStatus{Name: fixture.dag.Name, DAGRunID: "absent", AttemptID: "attempt", Status: ir.Queued,
			QueuedAt: "2026-10-22T01:02:03Z"}
		require.NoError(t, fixture.queueStore.RecordAdmission(t.Context(), queue.NewAdmission(fixture.dag.Name, &status, time.Now())))

		require.NoError(t, queue.RepairAdmissions(t.Context(), fixture.repository, fixture.queueStore))

		assert.Empty(t, fixture.admissions(t))
	})

	// An admission that cannot be read is set aside, and the others are
	// published.
	t.Run("PublishesPastUnreadableAdmission", func(t *testing.T) {
		fixture := newAdmissionFixture(t)
		admission := fixture.recordQueued(t, "run")
		require.NoError(t, os.WriteFile(filepath.Join(fixture.queueDir, admission.Queue, "admission_unreadable.json"), []byte("{"), 0o600))

		require.Error(t, queue.RepairAdmissions(t.Context(), fixture.repository, fixture.queueStore))
		assert.Len(t, fixture.items(t, admission.Queue), 1)

		require.NoError(t, queue.RepairAdmissions(t.Context(), fixture.repository, fixture.queueStore))
		assert.Empty(t, fixture.admissions(t))
	})
}

type admissionFixture struct {
	repository *persis.DAGRunRepository
	queueStore *store.QueueStore
	dag        *ir.DAG
	history    string
	queueDir   string
}

func newAdmissionFixture(t *testing.T) admissionFixture {
	t.Helper()
	root := t.TempDir()
	history, queueDir := filepath.Join(root, "history"), filepath.Join(root, "queue")
	return admissionFixture{
		repository: testutil.NewFileDAGRunRepository(history, persis.DAGRunRepositoryOptions{}),
		queueStore: store.NewQueueStore(file.NewCollection(queueDir)),
		dag:        &ir.DAG{Name: "admission"},
		history:    history,
		queueDir:   queueDir,
	}
}

// recordQueued creates a new run as an enqueue does: queued, with its
// admission recorded and unpublished.
func (f admissionFixture) recordQueued(t *testing.T, runID string) queue.Admission {
	t.Helper()
	var admission queue.Admission
	now := time.Now()
	_, err := f.repository.CreateAttempt(t.Context(), f.dag, now, runID, persis.DAGRunCreateAttemptOptions{
		QueuedStatus: func(ctx context.Context, attemptID string) (ir.DAGRunStatus, error) {
			status := ir.DAGRunStatus{Name: f.dag.Name, DAGRunID: runID, AttemptID: attemptID, Status: ir.Queued,
				QueuedAt: "2026-10-22T01:02:03Z"}
			admission = queue.NewAdmission(f.dag.Name, &status, now)
			return status, f.queueStore.RecordAdmission(ctx, admission)
		},
	})
	require.NoError(t, err)
	return admission
}

func (f admissionFixture) otherProcess() (*persis.DAGRunRepository, *store.QueueStore) {
	return testutil.NewFileDAGRunRepository(f.history, persis.DAGRunRepositoryOptions{}),
		store.NewQueueStore(file.NewCollection(f.queueDir))
}

func (f admissionFixture) items(t *testing.T, queueName string) []queue.QueuedItemData {
	t.Helper()
	items, err := f.queueStore.List(t.Context(), queueName)
	require.NoError(t, err)
	return items
}

func (f admissionFixture) admissions(t *testing.T) []queue.Admission {
	t.Helper()
	admissions, err := f.queueStore.Admissions(t.Context())
	require.NoError(t, err)
	return admissions
}

func (f admissionFixture) status(t *testing.T, ref ir.DAGRunRef) *ir.DAGRunStatus {
	t.Helper()
	attempt, err := f.repository.FindAttempt(t.Context(), ref)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(t.Context())
	require.NoError(t, err)
	return status
}
