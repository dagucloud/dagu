// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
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

	// A dispatcher acknowledges an item before removing it, and a run handed
	// to another node stays queued after its item is gone.
	t.Run("SkipsDispatchedRun", func(t *testing.T) {
		fixture := newAdmissionFixture(t)
		admission := fixture.recordQueued(t, "run")
		require.NoError(t, queue.PublishAdmission(t.Context(), fixture.repository, fixture.queueStore, admission))
		items := fixture.items(t, admission.Queue)
		require.Len(t, items, 1)
		require.NoError(t, queue.AcknowledgeRetryAdmission(t.Context(), fixture.repository, items[0]))
		_, err := fixture.queueStore.DeleteByItemIDs(t.Context(), admission.Queue, []string{items[0].ID()})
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

	// An enqueue records the admission before the run's status, so a run
	// without a status may still be on its way to being recorded.
	t.Run("KeepsRunWithoutStatus", func(t *testing.T) {
		fixture := newAdmissionFixture(t)
		_, _, admission := fixture.record(t, "run")

		require.NoError(t, queue.RepairAdmissions(t.Context(), fixture.repository, fixture.queueStore))

		assert.Empty(t, fixture.items(t, admission.Queue))
		assert.Equal(t, []queue.Admission{admission}, fixture.admissions(t))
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

// record creates a new run and records its admission, which an enqueue does
// before it writes the run's queued status.
func (f admissionFixture) record(t *testing.T, runID string) (dagrun.Attempt, *ir.DAGRunStatus, queue.Admission) {
	t.Helper()
	attempt, err := f.repository.CreateAttempt(t.Context(), f.dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	status := &ir.DAGRunStatus{Name: f.dag.Name, DAGRunID: runID, AttemptID: attempt.ID(), Status: ir.Queued,
		QueuedAt: "2026-10-22T01:02:03Z"}
	admission := queue.NewAdmission(f.dag.Name, status)
	require.NoError(t, f.queueStore.RecordAdmission(t.Context(), admission))
	return attempt, status, admission
}

// recordQueued records a new run as queued, with its admission unpublished.
func (f admissionFixture) recordQueued(t *testing.T, runID string) queue.Admission {
	t.Helper()
	attempt, status, admission := f.record(t, runID)
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), *status))
	require.NoError(t, attempt.Close(t.Context()))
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
