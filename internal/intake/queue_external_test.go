// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package intake_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestEnqueueRunDoesNotSeedQueuedCondition(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "queued-condition"}
	ir.InitializeDefaults(dag)
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmp, "dag-runs"), persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	now := time.Date(2026, 5, 19, 1, 2, 3, 0, time.UTC)

	_, err := intake.EnqueueRun(ctx, intake.QueueRequest{
		DAGRunRepository: dagRunRepository,
		QueueStore:       queueStore,
		DAG:              dag,
		DAGRunID:         "run-1",
		LogBaseDir:       filepath.Join(tmp, "logs"),
		Now:              func() time.Time { return now },
	})
	require.NoError(t, err)

	attempt, err := dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef(dag.Name, "run-1"))
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Queued, status.Status)
	require.Empty(t, status.Conditions)
}

// A run whose queue item cannot be published stays recorded, so an enqueue of
// the same run ID that is refused as a duplicate never loses the run: the
// repair puts it on its queue.
func TestEnqueueRunKeepsRunWhenPublishFails(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "kept-run"}
	ir.InitializeDefaults(dag)
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmp, "dag-runs"), persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	request := func(queueStore queue.QueueStore) intake.QueueRequest {
		return intake.QueueRequest{
			DAGRunRepository: dagRunRepository,
			QueueStore:       queueStore,
			DAG:              dag,
			DAGRunID:         "run-1",
			LogBaseDir:       filepath.Join(tmp, "logs"),
		}
	}

	queued, err := intake.EnqueueRun(ctx, request(&unpublishableQueueStore{QueueStore: queueStore}))
	require.NoError(t, err)

	_, err = intake.EnqueueRun(ctx, request(queueStore))
	require.ErrorIs(t, err, dagrun.ErrDAGRunAlreadyExists)

	require.NoError(t, queue.RepairAdmissions(ctx, dagRunRepository, queueStore))
	items, err := queueStore.List(ctx, queued.QueueName)
	require.NoError(t, err)
	require.Len(t, items, 1)
	ref, err := items[0].Data()
	require.NoError(t, err)
	require.Equal(t, queued.DAGRun, *ref)
}

var errQueueOffline = errors.New("queue offline")

// unpublishableQueueStore fails every publication of a queue item.
type unpublishableQueueStore struct {
	*store.QueueStore
}

func (s *unpublishableQueueStore) Enqueue(context.Context, string, queue.QueuePriority, ir.DAGRunRef) error {
	return errQueueOffline
}

func (s *unpublishableQueueStore) EnsureAdmissionItem(context.Context, queue.Admission) error {
	return errQueueOffline
}

// A run may be dispatched and finish as soon as its queue item exists, while
// its publisher has yet to return. The publisher must leave the finished
// status as it is.
func TestEnqueueRunKeepsStatusOfRunFinishedBeforePublishReturns(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "finished-run"}
	ir.InitializeDefaults(dag)
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmp, "dag-runs"), persis.DAGRunRepositoryOptions{})
	queueStore := &finishingQueueStore{
		QueueStore: store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue"))),
		repository: dagRunRepository,
	}

	queued, err := intake.EnqueueRun(ctx, intake.QueueRequest{
		DAGRunRepository: dagRunRepository,
		QueueStore:       queueStore,
		DAG:              dag,
		DAGRunID:         "run-1",
		LogBaseDir:       filepath.Join(tmp, "logs"),
	})
	require.NoError(t, err)
	require.NoError(t, queueStore.finishErr)

	attempt, err := dagRunRepository.FindAttempt(ctx, queued.DAGRun)
	require.NoError(t, err)
	status, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.Succeeded, status.Status)
}

// finishingQueueStore runs each admitted run to success as soon as its item
// exists, as a dispatcher that takes the item at once would.
type finishingQueueStore struct {
	*store.QueueStore
	repository *persis.DAGRunRepository
	finishErr  error
}

func (s *finishingQueueStore) EnsureAdmissionItem(ctx context.Context, admission queue.Admission) error {
	if err := s.QueueStore.EnsureAdmissionItem(ctx, admission); err != nil {
		return err
	}
	s.finishErr = finishRun(ctx, s.repository, admission.DAGRun)
	return nil
}

func finishRun(ctx context.Context, repository *persis.DAGRunRepository, ref ir.DAGRunRef) error {
	attempt, err := repository.FindAttempt(ctx, ref)
	if err != nil {
		return err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return err
	}
	status.Status = ir.Succeeded
	if err := attempt.Open(ctx); err != nil {
		return err
	}
	if err := attempt.Write(ctx, *status); err != nil {
		_ = attempt.Close(ctx)
		return err
	}
	return attempt.Close(ctx)
}

// A backfill run that the repair puts on its queue still waits behind the
// other runs of the queue, even those enqueued after it.
func TestEnqueueRunRepairsBackfillRunBehindOthers(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "backfill-run"}
	ir.InitializeDefaults(dag)
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmp, "dag-runs"), persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	base := time.Date(2026, 5, 19, 1, 2, 3, 0, time.UTC)
	request := func(queueStore queue.QueueStore, runID, backfillID string, at time.Time) intake.QueueRequest {
		return intake.QueueRequest{
			DAGRunRepository: dagRunRepository,
			QueueStore:       queueStore,
			DAG:              dag,
			DAGRunID:         runID,
			BackfillID:       backfillID,
			LogBaseDir:       filepath.Join(tmp, "logs"),
			Now:              func() time.Time { return at },
		}
	}

	_, err := intake.EnqueueRun(ctx, request(&unpublishableQueueStore{QueueStore: queueStore}, "backfill", "bf123456", base))
	require.NoError(t, err)
	_, err = intake.EnqueueRun(ctx, request(queueStore, "manual", "", base.Add(time.Second)))
	require.NoError(t, err)
	require.NoError(t, queue.RepairAdmissions(ctx, dagRunRepository, queueStore))

	items, err := queueStore.List(ctx, dag.ProcGroup())
	require.NoError(t, err)
	got := make([]string, 0, len(items))
	for _, item := range items {
		ref, err := item.Data()
		require.NoError(t, err)
		got = append(got, ref.ID)
	}
	require.Equal(t, []string{"manual", "backfill"}, got)
}

// An enqueue of the same run ID may overlap one whose admission cannot be
// recorded. Either the overlapping enqueue creates the run, or the run it was
// refused for reaches its queue; the run is never lost.
func TestEnqueueRunLosesNoRunWhenAdmissionFails(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "unrecorded-run"}
	ir.InitializeDefaults(dag)
	history := filepath.Join(tmp, "dag-runs")
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	request := func(queueStore queue.QueueStore) intake.QueueRequest {
		return intake.QueueRequest{
			// Each enqueue runs as its own process would, over the same data.
			DAGRunRepository: testutil.NewFileDAGRunRepository(history, persis.DAGRunRepositoryOptions{}),
			QueueStore:       queueStore,
			DAG:              dag,
			DAGRunID:         "run-1",
			LogBaseDir:       filepath.Join(tmp, "logs"),
		}
	}

	var overlapErr error
	overlapDone := make(chan struct{})
	unrecordable := &unrecordableQueueStore{QueueStore: queueStore, recording: func() {
		go func() {
			defer close(overlapDone)
			_, overlapErr = intake.EnqueueRun(ctx, request(queueStore))
		}()
		// Gives the overlapping enqueue time to reach its duplicate check,
		// which waits while the run's creation holds the DAG's lock.
		select {
		case <-overlapDone:
		case <-time.After(200 * time.Millisecond):
		}
	}}

	_, err := intake.EnqueueRun(ctx, request(unrecordable))
	require.ErrorIs(t, err, errQueueOffline)
	<-overlapDone

	if !errors.Is(overlapErr, dagrun.ErrDAGRunAlreadyExists) {
		require.NoError(t, overlapErr)
	}
	repository := testutil.NewFileDAGRunRepository(history, persis.DAGRunRepositoryOptions{})
	require.NoError(t, queue.RepairAdmissions(ctx, repository, queueStore))
	items, err := queueStore.List(ctx, dag.ProcGroup())
	require.NoError(t, err)
	require.Len(t, items, 1)
	ref, err := items[0].Data()
	require.NoError(t, err)
	require.Equal(t, ir.NewDAGRunRef(dag.Name, "run-1"), *ref)
}

// unrecordableQueueStore fails to record any admission, and calls recording
// first.
type unrecordableQueueStore struct {
	*store.QueueStore
	recording func()
}

func (s *unrecordableQueueStore) RecordAdmission(context.Context, queue.Admission) error {
	s.recording()
	return errQueueOffline
}

// An enqueuing process may stop right after it creates its run. A later
// enqueue of the run ID is refused as a duplicate, so the scheduler's repair
// must still put the run on its queue.
func TestEnqueueRunRecoversRunOfStoppedEnqueue(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	dag := &ir.DAG{Name: "stopped-enqueue"}
	ir.InitializeDefaults(dag)
	history := filepath.Join(tmp, "dag-runs")
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	request := func(repository *persis.DAGRunRepository) intake.QueueRequest {
		return intake.QueueRequest{
			DAGRunRepository: repository,
			QueueStore:       queueStore,
			DAG:              dag,
			DAGRunID:         "run-1",
			LogBaseDir:       filepath.Join(tmp, "logs"),
		}
	}

	stopping := &stoppingDAGRunStore{DAGRunStore: filedagrun.NewStore(history), created: make(chan struct{})}
	stoppingRepository := persis.NewDAGRunRepository(stopping,
		filedagrun.NewWorkDirStore(filepath.Join(history, ".dag-run-work"), history), persis.DAGRunRepositoryOptions{})
	ctx, stop := context.WithCancel(context.Background())
	enqueueDone := make(chan struct{})
	t.Cleanup(func() {
		stop()
		<-enqueueDone
	})
	go func() {
		defer close(enqueueDone)
		_, _ = intake.EnqueueRun(ctx, request(stoppingRepository))
	}()
	select {
	case <-stopping.created:
	case <-enqueueDone:
		t.Fatal("enqueue ended before it created its run")
	}

	repository := testutil.NewFileDAGRunRepository(history, persis.DAGRunRepositoryOptions{})
	_, err := intake.EnqueueRun(t.Context(), request(repository))
	require.ErrorIs(t, err, dagrun.ErrDAGRunAlreadyExists)

	require.NoError(t, queue.RepairAdmissions(t.Context(), repository, queueStore))
	items, err := queueStore.List(t.Context(), dag.ProcGroup())
	require.NoError(t, err)
	require.Len(t, items, 1)
	ref, err := items[0].Data()
	require.NoError(t, err)
	require.Equal(t, ir.NewDAGRunRef(dag.Name, "run-1"), *ref)
}

// stoppingDAGRunStore stands for an enqueuing process that stops once it has
// created its run: CreateAttempt closes created and then returns only when
// its context ends.
type stoppingDAGRunStore struct {
	persis.DAGRunStore
	created chan struct{}
}

func (s *stoppingDAGRunStore) CreateAttempt(ctx context.Context, req persis.DAGRunCreateAttemptRequest) (dagrun.Attempt, error) {
	if _, err := s.DAGRunStore.CreateAttempt(ctx, req); err != nil {
		return nil, err
	}
	close(s.created)
	<-ctx.Done()
	return nil, ctx.Err()
}

// Runs enqueued within one millisecond keep the order of their enqueue times
// in the queue.
func TestEnqueueRunKeepsOrderWithinMillisecond(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	tmp := t.TempDir()
	dag := &ir.DAG{Name: "ordered-runs"}
	ir.InitializeDefaults(dag)
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmp, "dag-runs"), persis.DAGRunRepositoryOptions{})
	queueStore := store.NewQueueStore(file.NewCollection(filepath.Join(tmp, "queue")))
	base := time.Date(2026, 5, 19, 1, 2, 3, 0, time.UTC)

	var want []ir.DAGRunRef
	for i := range 5 {
		queued, err := intake.EnqueueRun(ctx, intake.QueueRequest{
			DAGRunRepository: dagRunRepository,
			QueueStore:       queueStore,
			DAG:              dag,
			DAGRunID:         fmt.Sprintf("run-%d", i),
			LogBaseDir:       filepath.Join(tmp, "logs"),
			Now:              func() time.Time { return base.Add(time.Duration(i)) },
		})
		require.NoError(t, err)
		want = append(want, queued.DAGRun)
	}

	items, err := queueStore.List(ctx, dag.ProcGroup())
	require.NoError(t, err)
	got := make([]ir.DAGRunRef, 0, len(items))
	for _, item := range items {
		ref, err := item.Data()
		require.NoError(t, err)
		got = append(got, *ref)
	}
	require.Equal(t, want, got)
}
