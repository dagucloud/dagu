// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package queue_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestRetryAdmissionRollback(t *testing.T) {
	for _, change := range []string{"none", "rejected", "running", "attempt", "attempt key", "admission", "identity", "published"} {
		t.Run(change, func(t *testing.T) {
			status := &ir.DAGRunStatus{Name: "manual", DAGRunID: "run", AttemptID: "attempt", AttemptKey: "attempt-key", Status: ir.Waiting}
			backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
			repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
			admission, err := queue.PrepareRetry(t.Context(), repository, nil, status, queue.EnqueueRetryOptions{})
			require.NoError(t, err)
			require.NotNil(t, admission)
			assert.Equal(t, ir.Queued, admission.Status.Status)
			duplicate, err := queue.PrepareRetry(t.Context(), repository, nil, status, queue.EnqueueRetryOptions{})
			require.NoError(t, err)
			assert.Nil(t, duplicate)
			switch change {
			case "rejected":
				backend.status.Status = ir.Rejected
			case "running":
				backend.status.Status = ir.Running
			case "attempt":
				backend.status.AttemptID = "new-attempt"
			case "attempt key":
				backend.status.AttemptKey = "new-attempt-key"
			case "admission":
				backend.status.QueuedAt = "new-admission"
			case "identity":
				backend.status.ResumeAdmission = &ir.ResumeAdmission{ID: "new-admission"}
			case "published":
				backend.status.ResumeAdmission = &ir.ResumeAdmission{ID: "published-admission", Admitted: true}
			}
			before := cloneDAGRunStatus(backend.status)
			err = admission.Rollback(t.Context())
			if change == "none" {
				require.NoError(t, err)
				assert.Equal(t, status, backend.status)
			} else {
				require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
				assert.Equal(t, before, backend.status)
			}
		})
	}
}

// Resume intent is set only for checkpoint admission, cleared by ordinary
// retry admission, and restored if that admission is rolled back.
func TestRetryResumeFlag(t *testing.T) {
	status := &ir.DAGRunStatus{Name: "manual", DAGRunID: "run", AttemptID: "attempt", Status: ir.Waiting}
	backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
	repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})

	admission, err := queue.PrepareRetry(t.Context(), repository, nil, status, queue.EnqueueRetryOptions{Resume: true})
	require.NoError(t, err)
	require.NotNil(t, admission)
	assert.True(t, admission.Status.Resume)
	require.NoError(t, admission.Rollback(t.Context()))
	assert.False(t, backend.status.Resume)

	status = cloneDAGRunStatus(backend.status)
	status.Status = ir.Waiting
	status.Resume = true
	backend.status.Status = ir.Waiting
	backend.status.Resume = true
	admission, err = queue.PrepareRetry(t.Context(), repository, nil, status, queue.EnqueueRetryOptions{})
	require.NoError(t, err)
	require.NotNil(t, admission)
	assert.False(t, admission.Status.Resume)
	require.NoError(t, admission.Rollback(t.Context()))
	assert.True(t, backend.status.Resume)
}

func TestRetryDisabled(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   ir.Status
		disabled bool
		refused  bool
	}{
		{"failed disabled", ir.Failed, true, true},
		{"aborted disabled", ir.Aborted, true, true},
		{"failed ordinary", ir.Failed, false, false},
		{"waiting disabled resumes", ir.Waiting, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := &ir.DAGRunStatus{Name: "task", DAGRunID: "run", AttemptID: "attempt", Status: tc.status, RetryDisabled: tc.disabled}
			backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
			repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
			admission, err := queue.PrepareRetry(t.Context(), repository, nil, status, queue.EnqueueRetryOptions{})
			if tc.refused {
				require.ErrorIs(t, err, queue.ErrRetryDisabled)
				assert.Nil(t, admission)
				assert.Equal(t, tc.status, backend.status.Status)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, admission)
			assert.Equal(t, ir.Queued, admission.Status.Status)
			assert.Equal(t, tc.disabled, admission.Status.RetryDisabled)
		})
	}
}

// The caller's status may be a summary that lacks the flag; the stored latest decides.
func TestRetryDisabledStoredFlag(t *testing.T) {
	stored := &ir.DAGRunStatus{Name: "task", DAGRunID: "run", AttemptID: "attempt", Status: ir.Failed, RetryDisabled: true}
	backend := &stubDAGRunStore{status: cloneDAGRunStatus(stored)}
	repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
	summary := cloneDAGRunStatus(stored)
	summary.RetryDisabled = false
	_, err := queue.PrepareRetry(t.Context(), repository, nil, summary, queue.EnqueueRetryOptions{AutoRetry: true})
	require.ErrorIs(t, err, queue.ErrRetryDisabled)
	assert.Equal(t, ir.Failed, backend.status.Status)
	assert.Zero(t, backend.status.AutoRetryCount)
}

// Auto-retries refuse a failed run with an unsettled node, even when the caller
// passes a summary without nodes, while a manual retry remains allowed (#4893).
func TestAutoRetryUnsettled(t *testing.T) {
	unsettledStatus := func() *ir.DAGRunStatus {
		return &ir.DAGRunStatus{
			Name:      "task",
			DAGRunID:  "run",
			AttemptID: "attempt",
			Status:    ir.Failed,
			Nodes: []*ir.Node{
				{
					Step:      ir.Step{Name: "act"},
					Status:    ir.NodeFailed,
					Error:     "unconfirmed action",
					Unsettled: true,
				},
			},
		}
	}

	t.Run("AutoRetryRefused", func(t *testing.T) {
		stored := unsettledStatus()
		backend := &stubDAGRunStore{status: cloneDAGRunStatus(stored)}
		repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})

		admission, err := queue.PrepareRetry(t.Context(), repository, nil, stored, queue.EnqueueRetryOptions{AutoRetry: true})
		require.ErrorIs(t, err, queue.ErrAutoRetryUnsettled)
		assert.Nil(t, admission)
		assert.Equal(t, ir.Failed, backend.status.Status)
		assert.Zero(t, backend.status.AutoRetryCount)
	})

	t.Run("AutoRetrySummaryWithoutNodesRefused", func(t *testing.T) {
		stored := unsettledStatus()
		backend := &stubDAGRunStore{status: cloneDAGRunStatus(stored)}
		repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
		summary := cloneDAGRunStatus(stored)
		summary.Nodes = nil

		admission, err := queue.PrepareRetry(t.Context(), repository, nil, summary, queue.EnqueueRetryOptions{AutoRetry: true})
		require.ErrorIs(t, err, queue.ErrAutoRetryUnsettled)
		assert.Nil(t, admission)
		assert.Equal(t, ir.Failed, backend.status.Status)
		assert.Zero(t, backend.status.AutoRetryCount)
	})

	t.Run("ManualRetryAllowed", func(t *testing.T) {
		stored := unsettledStatus()
		backend := &stubDAGRunStore{status: cloneDAGRunStatus(stored)}
		repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})

		admission, err := queue.PrepareRetry(t.Context(), repository, nil, stored, queue.EnqueueRetryOptions{AutoRetry: false})
		require.NoError(t, err)
		require.NotNil(t, admission)
		assert.Equal(t, ir.Queued, admission.Status.Status)
		assert.Zero(t, backend.status.AutoRetryCount)
	})
}

func TestRetryAdmissionUsesChildStorageRoot(t *testing.T) {
	status := &ir.DAGRunStatus{
		Name:      "child",
		DAGRunID:  "child-run",
		AttemptID: "attempt",
		Status:    ir.Waiting,
	}
	root := ir.NewDAGRunRef("root", "root-run")
	backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
	repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})

	admission, err := queue.PrepareRetry(t.Context(), repository, nil, status, queue.EnqueueRetryOptions{
		Resume:     true,
		RootDAGRun: root,
	})
	require.NoError(t, err)
	require.NotNil(t, admission)
	assert.Equal(t, root, backend.lastRoot)

	require.NoError(t, admission.Rollback(t.Context()))
	assert.Equal(t, root, backend.lastRoot)
	assert.Equal(t, ir.Waiting, backend.status.Status)
}

func TestRetryAdmissionConcurrent(t *testing.T) {
	repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
	dag := &ir.DAG{Name: "manual"}
	attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	status := ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run", AttemptID: attempt.ID(), Status: ir.Waiting}
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
	admissions := make(chan *queue.RetryAdmission, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			admission, err := queue.PrepareRetry(t.Context(), repository, dag, &status, queue.EnqueueRetryOptions{})
			assert.NoError(t, err)
			admissions <- admission
		})
	}
	wg.Wait()
	close(admissions)
	accepted := 0
	for admission := range admissions {
		if admission != nil {
			accepted++
		}
	}
	assert.Equal(t, 1, accepted)
}

func TestEnqueueRetry(t *testing.T) {
	t.Parallel()

	triggerActor := "alice"
	tests := []struct {
		name          string
		dag           *ir.DAG
		status        *ir.DAGRunStatus
		opts          queue.EnqueueRetryOptions
		backend       *stubDAGRunStore
		setupQueue    func(qs *testutil.MockQueueStore)
		assertErr     func(t *testing.T, err error)
		assertBackend func(t *testing.T, backend *stubDAGRunStore)
		wantQueued    bool
		wantErr       string
	}{
		{
			name:    "AlreadyQueued",
			dag:     &ir.DAG{Name: "test-dag"},
			status:  &ir.DAGRunStatus{Status: ir.Queued},
			backend: &stubDAGRunStore{},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
			},
		},
		{
			name: "SuccessRecordsTriggerActor",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:           "test-dag",
				DAGRunID:       "run-1",
				AttemptID:      "att-1",
				Status:         ir.Failed,
				AutoRetryCount: 2,
			},
			opts: queue.EnqueueRetryOptions{TriggerActor: &triggerActor},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name:           "test-dag",
					DAGRunID:       "run-1",
					AttemptID:      "att-1",
					Status:         ir.Failed,
					AutoRetryCount: 2,
					Log:            "/tmp/test-dag/run-1.log",
					WorkingDir:     "/tmp/test-dag/run-1",
					ProfileName:    "old-profile",
					TriggerActor:   "bob",
					WorkerID:       "worker-1",
					PID:            1234,
					PIDStartedAt:   5678,
					LeaseAt:        9012,
					ProfileResolvedAt: time.Date(
						2026, 3, 14, 14, 30, 0, 0, time.UTC,
					).Format(time.RFC3339),
				},
			},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.On("Enqueue", mock.Anything, "test-dag", queue.QueuePriorityHigh, ir.NewDAGRunRef("test-dag", "run-1")).
					Return(nil)
			},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, ir.Queued, backend.status.Status)
				assert.Equal(t, ir.TriggerTypeRetry, backend.status.TriggerType)
				assert.Equal(t, "alice", backend.status.TriggerActor)
				assert.NotEmpty(t, backend.status.QueuedAt)
				assert.Empty(t, backend.status.Conditions)
				assert.Equal(t, 2, backend.status.AutoRetryCount)
				assert.Equal(t, "old-profile", backend.status.ProfileName)
				assert.Equal(t, "/tmp/test-dag/run-1.log", backend.status.Log)
				assert.Equal(t, "/tmp/test-dag/run-1", backend.status.WorkingDir)
				assert.NotEmpty(t, backend.status.ProfileResolvedAt)
				assert.Empty(t, backend.status.WorkerID)
				assert.Zero(t, backend.status.PID)
				assert.Zero(t, backend.status.PIDStartedAt)
				assert.Zero(t, backend.status.LeaseAt)
			},
			wantQueued: true,
		},
		{
			// A retried backfill run keeps its backfill ID, waits behind
			// live runs, and is queued as a retry.
			name: "BackfillRunKeepsIdentity",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:        "test-dag",
				DAGRunID:    "run-backfill",
				AttemptID:   "att-backfill",
				Status:      ir.Failed,
				TriggerType: ir.TriggerTypeBackfill,
				BackfillID:  "bf123456",
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name:        "test-dag",
					DAGRunID:    "run-backfill",
					AttemptID:   "att-backfill",
					Status:      ir.Failed,
					TriggerType: ir.TriggerTypeBackfill,
					BackfillID:  "bf123456",
				},
			},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.On("Enqueue", mock.Anything, "test-dag", queue.QueuePriorityLow, ir.NewDAGRunRef("test-dag", "run-backfill")).
					Return(nil)
			},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, ir.TriggerTypeRetry, backend.status.TriggerType)
				assert.Equal(t, "bf123456", backend.status.BackfillID)
			},
			wantQueued: true,
		},
		{
			name: "AutoRetryIncrementsCount",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:           "test-dag",
				DAGRunID:       "run-auto",
				AttemptID:      "att-auto",
				Status:         ir.Failed,
				AutoRetryCount: 2,
			},
			opts: queue.EnqueueRetryOptions{AutoRetry: true},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name:           "test-dag",
					DAGRunID:       "run-auto",
					AttemptID:      "att-auto",
					Status:         ir.Failed,
					AutoRetryCount: 2,
					TriggerActor:   "bob",
				},
			},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.On("Enqueue", mock.Anything, "test-dag", queue.QueuePriorityHigh, ir.NewDAGRunRef("test-dag", "run-auto")).
					Return(nil)
			},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, 3, backend.status.AutoRetryCount)
				assert.Equal(t, "bob", backend.status.TriggerActor)
			},
			wantQueued: true,
		},
		{
			name: "UsesPersistedProcGroupWhenDAGIsNil",
			status: &ir.DAGRunStatus{
				Name:           "test-dag",
				DAGRunID:       "run-fast-path",
				AttemptID:      "att-fast-path",
				Status:         ir.Failed,
				AutoRetryCount: 1,
				ProcGroup:      "input-queue",
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name:           "test-dag",
					DAGRunID:       "run-fast-path",
					AttemptID:      "att-fast-path",
					Status:         ir.Failed,
					AutoRetryCount: 1,
					ProcGroup:      "custom-queue",
					Log:            "/tmp/test-dag/run-fast-path.log",
				},
			},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.On("Enqueue", mock.Anything, "custom-queue", queue.QueuePriorityHigh, ir.NewDAGRunRef("test-dag", "run-fast-path")).
					Return(nil)
			},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, ir.Queued, backend.status.Status)
				assert.Equal(t, "custom-queue", backend.status.ProcGroup)
			},
			wantQueued: true,
		},
		{
			name: "BackfillsMissingRootFromCallerStatus",
			dag:  &ir.DAG{Name: "child-dag"},
			status: &ir.DAGRunStatus{
				Name:      "child-dag",
				DAGRunID:  "run-root",
				AttemptID: "att-root",
				Status:    ir.Failed,
				Root:      ir.NewDAGRunRef("root-dag", "root-run"),
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name:      "child-dag",
					DAGRunID:  "run-root",
					AttemptID: "att-root",
					Status:    ir.Failed,
				},
			},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.On("Enqueue", mock.Anything, "child-dag", queue.QueuePriorityHigh, ir.NewDAGRunRef("child-dag", "run-root")).
					Return(nil)
			},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, ir.NewDAGRunRef("root-dag", "root-run"), backend.status.Root)
			},
			wantQueued: true,
		},
		{
			name: "PersistQueuedStatusFails",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:      "test-dag",
				DAGRunID:  "run-2",
				AttemptID: "att-2",
				Status:    ir.Failed,
			},
			backend: &stubDAGRunStore{
				status:   &ir.DAGRunStatus{Name: "test-dag", DAGRunID: "run-2", AttemptID: "att-2", Status: ir.Failed},
				firstErr: errors.New("cas error"),
			},
			wantErr: "persist queued retry status",
		},
		{
			name: "CompareAndSwapLosesRaceToSameAttemptQueued",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:       "test-dag",
				DAGRunID:   "run-3",
				AttemptID:  "att-3",
				AttemptKey: "key-3",
				Status:     ir.Failed,
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name: "test-dag", DAGRunID: "run-3", AttemptID: "att-3", AttemptKey: "key-3", Status: ir.Queued,
				},
			},
		},
		{
			name: "CompareAndSwapLosesRaceToDifferentLatestStatus",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:      "test-dag",
				DAGRunID:  "run-3b",
				AttemptID: "att-3b",
				Status:    ir.Failed,
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{Name: "test-dag", DAGRunID: "run-3b", AttemptID: "att-other", Status: ir.Running},
			},
			assertErr: func(t *testing.T, err error) {
				assert.ErrorIs(t, err, queue.ErrRetryStaleLatest)
			},
		},
		{
			name: "EnqueueFailsAndRollsBack",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:           "test-dag",
				DAGRunID:       "run-4",
				AttemptID:      "att-4",
				Status:         ir.Failed,
				AutoRetryCount: 1,
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name:           "test-dag",
					DAGRunID:       "run-4",
					AttemptID:      "att-4",
					Status:         ir.Failed,
					AutoRetryCount: 1,
					TriggerActor:   "bob",
					WorkerID:       "worker-1",
					PID:            1234,
					PIDStartedAt:   5678,
					LeaseAt:        9012,
				},
			},
			opts: queue.EnqueueRetryOptions{AutoRetry: true, TriggerActor: &triggerActor},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.On("Enqueue", mock.Anything, "test-dag", queue.QueuePriorityHigh, ir.NewDAGRunRef("test-dag", "run-4")).
					Return(errors.New("enqueue error"))
			},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, ir.Failed, backend.status.Status)
				assert.Empty(t, backend.status.QueuedAt)
				assert.Equal(t, ir.TriggerTypeUnknown, backend.status.TriggerType)
				assert.Equal(t, 1, backend.status.AutoRetryCount)
				assert.Equal(t, "bob", backend.status.TriggerActor)
				assert.Equal(t, "worker-1", backend.status.WorkerID)
				assert.Equal(t, ir.PID(1234), backend.status.PID)
				assert.Equal(t, int64(5678), backend.status.PIDStartedAt)
				assert.Equal(t, int64(9012), backend.status.LeaseAt)
			},
			wantErr: "enqueue retry",
		},
		{
			name: "EnqueueAndRollbackFail",
			dag:  &ir.DAG{Name: "test-dag"},
			status: &ir.DAGRunStatus{
				Name:      "test-dag",
				DAGRunID:  "run-rollback-failure",
				AttemptID: "att-rollback-failure",
				Status:    ir.Waiting,
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					Name:      "test-dag",
					DAGRunID:  "run-rollback-failure",
					AttemptID: "att-rollback-failure",
					Status:    ir.Waiting,
				},
				secondErr: errors.New("rollback error"),
			},
			setupQueue: func(qs *testutil.MockQueueStore) {
				qs.On("Enqueue", mock.Anything, "test-dag", queue.QueuePriorityHigh, ir.NewDAGRunRef("test-dag", "run-rollback-failure")).
					Return(errors.New("enqueue error"))
			},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, ir.Queued, backend.status.Status)
			},
			wantErr: "enqueue retry: enqueue error; rollback queued retry status: rollback error",
		},
		{
			name: "EmptyProcGroupRollsBackQueuedStatus",
			status: &ir.DAGRunStatus{
				DAGRunID:       "run-empty-group",
				AttemptID:      "att-empty-group",
				Status:         ir.Failed,
				AutoRetryCount: 1,
			},
			backend: &stubDAGRunStore{
				status: &ir.DAGRunStatus{
					DAGRunID:       "run-empty-group",
					AttemptID:      "att-empty-group",
					Status:         ir.Failed,
					AutoRetryCount: 1,
					TriggerActor:   "bob",
				},
			},
			opts: queue.EnqueueRetryOptions{TriggerActor: &triggerActor},
			assertBackend: func(t *testing.T, backend *stubDAGRunStore) {
				require.NotNil(t, backend.status)
				assert.Equal(t, ir.Failed, backend.status.Status)
				assert.Empty(t, backend.status.QueuedAt)
				assert.Equal(t, ir.TriggerTypeUnknown, backend.status.TriggerType)
				assert.Equal(t, 1, backend.status.AutoRetryCount)
				assert.Equal(t, "bob", backend.status.TriggerActor)
			},
			wantErr: "proc group is empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			qs := &testutil.MockQueueStore{}
			if tt.setupQueue != nil {
				tt.setupQueue(qs)
			}

			repository := persis.NewDAGRunRepository(tt.backend, nil, persis.DAGRunRepositoryOptions{})
			queued, err := queue.EnqueueRetry(ctx, repository, qs, tt.dag, tt.status, tt.opts)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			} else {
				if tt.assertErr != nil {
					require.Error(t, err)
					tt.assertErr(t, err)
				} else {
					require.NoError(t, err)
				}
			}
			assert.Equal(t, tt.wantQueued, queued)

			if tt.assertBackend != nil {
				tt.assertBackend(t, tt.backend)
			}
			qs.AssertExpectations(t)
		})
	}
}

func TestEnqueueRetryRejectsUnconfirmedSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		processes queue.RunProcesses
	}{
		{
			name:      "LivenessUnavailable",
			processes: retryRunProcesses{err: errors.New("proc store unavailable")},
		},
		{
			name:      "SourceStillAlive",
			processes: retryRunProcesses{alive: true},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status := &ir.DAGRunStatus{
				Name:      "test-dag",
				DAGRunID:  "run-source",
				AttemptID: "att-source",
				Status:    ir.Failed,
				ProcGroup: "test-queue",
			}
			backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
			queueStore := &recordingRetryQueueStore{}
			repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
			defer cancel()

			queued, err := queue.EnqueueRetry(
				ctx,
				repository,
				queueStore,
				&ir.DAG{Name: "test-dag", Queue: "test-queue"},
				status,
				queue.EnqueueRetryOptions{Processes: tt.processes},
			)

			require.Error(t, err)
			assert.False(t, queued)
			assert.Equal(t, ir.Failed, backend.status.Status)
			assert.Zero(t, queueStore.enqueueCalls)
		})
	}
}

func TestEnqueueRetrySourceReleasePolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		autoRetry  bool
		wantQueued bool
		wantStatus ir.Status
		wantCalls  int
	}{
		{
			name:       "AutoRetryProbesOnce",
			autoRetry:  true,
			wantStatus: ir.Failed,
			wantCalls:  1,
		},
		{
			name:       "UserRetryWaits",
			wantQueued: true,
			wantStatus: ir.Queued,
			wantCalls:  2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			status := &ir.DAGRunStatus{
				Name:      "test-dag",
				DAGRunID:  "run-source",
				AttemptID: "att-source",
				Status:    ir.Failed,
				ProcGroup: "test-queue",
			}
			backend := &stubDAGRunStore{status: cloneDAGRunStatus(status)}
			queueStore := &recordingRetryQueueStore{}
			processes := &sequenceRetryRunProcesses{alive: []bool{true, false}}
			repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})

			queued, err := queue.EnqueueRetry(
				t.Context(),
				repository,
				queueStore,
				&ir.DAG{Name: "test-dag", Queue: "test-queue"},
				status,
				queue.EnqueueRetryOptions{AutoRetry: tt.autoRetry, Processes: processes},
			)

			require.NoError(t, err)
			assert.Equal(t, tt.wantQueued, queued)
			assert.Equal(t, tt.wantStatus, backend.status.Status)
			assert.Equal(t, tt.wantCalls, processes.calls)
			if tt.wantQueued {
				assert.Equal(t, 1, queueStore.enqueueCalls)
			} else {
				assert.Zero(t, queueStore.enqueueCalls)
			}
		})
	}
}

type retryRunProcesses struct {
	alive bool
	err   error
}

func (p retryRunProcesses) IsAttemptAlive(context.Context, string, ir.DAGRunRef, string) (bool, error) {
	return p.alive, p.err
}

type sequenceRetryRunProcesses struct {
	alive []bool
	calls int
}

func (p *sequenceRetryRunProcesses) IsAttemptAlive(context.Context, string, ir.DAGRunRef, string) (bool, error) {
	alive := p.alive[min(p.calls, len(p.alive)-1)]
	p.calls++
	return alive, nil
}

type recordingRetryQueueStore struct {
	queue.QueueStore
	enqueueCalls int
}

func (s *recordingRetryQueueStore) Enqueue(context.Context, string, queue.QueuePriority, ir.DAGRunRef) error {
	s.enqueueCalls++
	return nil
}

type stubDAGRunStore struct {
	testutil.DAGRunStoreStub
	status    *ir.DAGRunStatus
	firstErr  error
	secondErr error
	casCalls  int
	lastRoot  ir.DAGRunRef
	beforeCAS func()
}

func (s *stubDAGRunStore) CompareAndSwapLatestAttemptStatus(
	_ context.Context,
	req persis.DAGRunCompareAndSwapStatusRequest,
) (*ir.DAGRunStatus, bool, error) {
	s.casCalls++
	s.lastRoot = req.RootDAGRun
	if s.beforeCAS != nil {
		s.beforeCAS()
	}
	if s.casCalls == 1 && s.firstErr != nil {
		return nil, false, s.firstErr
	}
	if s.casCalls == 2 && s.secondErr != nil {
		return nil, false, s.secondErr
	}

	if s.status == nil {
		return nil, false, nil
	}

	if req.ExpectedAttemptID != s.status.AttemptID || req.ExpectedStatus != s.status.Status ||
		(req.ExpectedAttemptKey != "" && req.ExpectedAttemptKey != s.status.AttemptKey) {
		return s.cloneStatus(), false, nil
	}

	updated := s.cloneStatus()
	if err := req.Mutate(updated); err != nil {
		return nil, false, err
	}
	s.status = updated
	if req.AfterWrite != nil {
		req.AfterWrite(updated)
	}
	return s.cloneStatus(), true, nil
}

func (s *stubDAGRunStore) FindAttempt(context.Context, ir.DAGRunRef) (dagrun.Attempt, error) {
	if s.status == nil {
		return nil, dagrun.ErrDAGRunIDNotFound
	}
	return &testutil.MockAttempt{Status: s.cloneStatus()}, nil
}

func (s *stubDAGRunStore) cloneStatus() *ir.DAGRunStatus {
	return cloneDAGRunStatus(s.status)
}

func cloneDAGRunStatus(status *ir.DAGRunStatus) *ir.DAGRunStatus {
	if status == nil {
		return nil
	}
	cloned := *status
	return &cloned
}

func TestEnqueueRetryReceiptOwnsGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dag := &ir.DAG{Name: "test-dag"}
	source := ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run", AttemptID: "attempt", Status: ir.Failed}
	current := source
	backend := &stubDAGRunStore{status: &current}
	repo := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
	items := store.NewQueueStore(file.NewCollection(t.TempDir()))

	receipt, err := queue.EnqueueRetryWithReceipt(ctx, repo, items, dag, &source, queue.EnqueueRetryOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, receipt)
	require.Equal(t, backend.status.QueuedAt, receipt)
	list, err := items.List(ctx, dag.Name)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.NoError(t, queue.AcknowledgeRetryAdmission(ctx, repo, list[0]))
	require.True(t, queue.MatchesRetryAdmission(list[0], backend.status))
	successor := *backend.status
	successor.QueuedAt = receipt + "-next"
	require.False(t, queue.MatchesRetryAdmission(list[0], &successor))
	duplicate, err := queue.EnqueueRetryWithReceipt(ctx, repo, items, dag, &source, queue.EnqueueRetryOptions{})
	require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
	require.Empty(t, duplicate)

	// A distributed worker can finish this generation with the same ID and
	// terminal status as the original attempt. The old snapshot is still stale.
	backend.status.Status = ir.Failed
	duplicate, err = queue.EnqueueRetryWithReceipt(ctx, repo, items, dag, &source, queue.EnqueueRetryOptions{})
	require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
	require.Empty(t, duplicate)
	require.Equal(t, receipt, backend.status.QueuedAt)
	count, err := items.Len(ctx, dag.Name)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

type lostPublicationResult struct{ stubDAGRunStore }

func (s *lostPublicationResult) CompareAndSwapLatestAttemptStatus(ctx context.Context, req persis.DAGRunCompareAndSwapStatusRequest) (*ir.DAGRunStatus, bool, error) {
	saved, swapped, err := s.stubDAGRunStore.CompareAndSwapLatestAttemptStatus(ctx, req)
	if swapped && req.ExpectedStatus == ir.Queued {
		// A sync failure can follow the append that made this generation
		// runnable. Its worker might even have reported before the reread.
		s.status.Status = ir.Running
		return nil, false, errors.New("sync failed")
	}
	return saved, swapped, err
}

func TestEnqueueRetryReceiptReconcilesVisibleCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	source := ir.DAGRunStatus{Name: "dag", DAGRunID: "run", AttemptID: "attempt", Status: ir.Failed}
	backend := &lostPublicationResult{stubDAGRunStore{status: cloneDAGRunStatus(&source)}}
	repo := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
	items := store.NewQueueStore(file.NewCollection(t.TempDir()))
	receipt, err := queue.EnqueueRetryWithReceipt(ctx, repo, items, nil, &source, queue.EnqueueRetryOptions{})
	require.NoError(t, err)
	require.NotEmpty(t, receipt)
	require.Equal(t, backend.status.QueuedAt, receipt)
	require.Equal(t, ir.Running, backend.status.Status)
	list, err := items.List(ctx, source.Name)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.True(t, queue.MatchesRetryAdmission(list[0], backend.status))
}

func TestEnqueueRetryReceiptRollbackRemovesOnlyFailedPublication(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	source := ir.DAGRunStatus{Name: "dag", DAGRunID: "run", AttemptID: "attempt", Status: ir.Failed}
	backend := &stubDAGRunStore{status: cloneDAGRunStatus(&source)}
	repo := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
	dir := t.TempDir()
	items := &failedAdmissionStore{
		QueueStore:  store.NewQueueStore(file.NewCollection(dir)),
		queueDir:    dir,
		afterCreate: true,
		dropIndex:   true,
		err:         errors.New("index write failed"),
	}
	require.NoError(t, items.Enqueue(ctx, source.Name, queue.QueuePriorityHigh, source.DAGRun()))
	before, err := items.List(ctx, source.Name)
	require.NoError(t, err)
	require.Len(t, before, 1)
	receipt, err := queue.EnqueueRetryWithReceipt(ctx, repo, items, nil, &source, queue.EnqueueRetryOptions{})
	require.ErrorIs(t, err, items.err)
	require.Empty(t, receipt)
	require.Equal(t, source.Status, backend.status.Status)
	require.Empty(t, backend.status.QueuedAt)
	after, err := items.List(ctx, source.Name)
	require.NoError(t, err)
	require.Len(t, after, 1)
	require.Equal(t, before[0].ID(), after[0].ID())
}

func TestEnqueueRetryReceiptInvalidatedBeforePublication(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"stopped", "superseded"} {
		t.Run(reason, func(t *testing.T) {
			ctx := t.Context()
			source := ir.DAGRunStatus{Name: "dag", DAGRunID: "run", AttemptID: "attempt", Status: ir.Failed}
			backend := &stubDAGRunStore{status: cloneDAGRunStatus(&source)}
			backend.beforeCAS = func() {
				if backend.casCalls == 2 {
					if reason == "stopped" {
						backend.status.Status = ir.Aborted
					} else {
						backend.status.QueuedAt = "2026-12-01T00:00:00Z"
					}
				}
			}
			repo := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
			items := store.NewQueueStore(file.NewCollection(t.TempDir()))
			receipt, err := queue.EnqueueRetryWithReceipt(ctx, repo, items, nil, &source, queue.EnqueueRetryOptions{})
			require.ErrorIs(t, err, queue.ErrRetryStaleLatest)
			require.Empty(t, receipt)
			list, err := items.List(ctx, source.Name)
			require.NoError(t, err)
			require.Empty(t, list)
			if reason == "stopped" {
				require.Equal(t, ir.Aborted, backend.status.Status)
			} else {
				require.Equal(t, "2026-12-01T00:00:00Z", backend.status.QueuedAt)
			}
		})
	}
}

func TestEnqueueRetryReceiptCannotDispatchBeforeCommit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	history := t.TempDir()
	repo := testutil.NewFileDAGRunRepository(history, persis.DAGRunRepositoryOptions{})
	dag := testQueueAbortDAG()
	ref := ir.NewDAGRunRef(dag.Name, "run")
	writeAttemptStatus(t, ctx, repo, dag, ref.ID, ir.Failed, persis.DAGRunCreateAttemptOptions{}, time.Now())
	source := readRunStatus(t, ctx, repo, ref)
	items := store.NewQueueStore(file.NewCollection(t.TempDir()))
	stalled := &lockLostAdmissionStore{QueueStore: items, takeover: func() {
		require.NoError(t, dirlock.ForceUnlock(filepath.Join(history, dag.Name, "dag-runs")))
		list, err := items.List(ctx, dag.ProcGroup())
		require.NoError(t, err)
		require.Len(t, list, 1)
		require.ErrorContains(t, queue.AcknowledgeRetryAdmission(ctx, repo, list[0]), "not committed")
		require.False(t, queue.MatchesRetryAdmission(list[0], readRunStatus(t, ctx, repo, ref)))
	}}
	receipt, err := queue.EnqueueRetryWithReceipt(ctx, repo, stalled, dag, source, queue.EnqueueRetryOptions{})
	require.ErrorIs(t, err, dirlock.ErrLockNotHeld)
	require.Empty(t, receipt)
	require.Equal(t, ir.Failed, readRunStatus(t, ctx, repo, ref).Status)
	list, err := items.List(ctx, dag.ProcGroup())
	require.NoError(t, err)
	require.Empty(t, list)
}

func TestEnqueueRetryReceiptStopTakesOverStalledPublisher(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	history := t.TempDir()
	repo := testutil.NewFileDAGRunRepository(history, persis.DAGRunRepositoryOptions{})
	dag := testQueueAbortDAG()
	ref := ir.NewDAGRunRef(dag.Name, "run")
	writeAttemptStatus(t, ctx, repo, dag, ref.ID, ir.Failed, persis.DAGRunCreateAttemptOptions{}, time.Now())
	source := readRunStatus(t, ctx, repo, ref)
	items := &blockedAdmissionStore{
		QueueStore: store.NewQueueStore(file.NewCollection(t.TempDir())),
		entered:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(items.release) })
	defer release()
	var receipt string
	done := make(chan error, 1)
	go func() {
		var err error
		receipt, err = queue.EnqueueRetryWithReceipt(ctx, repo, items, dag, source, queue.EnqueueRetryOptions{})
		done <- err
	}()
	select {
	case <-items.entered:
	case err := <-done:
		t.Fatalf("publisher exited before queue insertion: %v", err)
	}
	require.NoError(t, dirlock.ForceUnlock(filepath.Join(history, dag.Name, "dag-runs")))
	require.NoError(t, queue.AbortQueuedDAGRun(ctx, repo, ref))
	release()
	require.ErrorIs(t, <-done, dirlock.ErrLockNotHeld)
	require.Empty(t, receipt)
	list, err := items.List(ctx, dag.Name)
	require.NoError(t, err)
	require.Empty(t, list)
}
