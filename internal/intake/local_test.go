// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intake

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/proc"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPrepareLocalExecutionAcquiresProcWithPreparedAttempt(t *testing.T) {
	t.Parallel()

	attempt := &queueAttempt{id: "attempt-1"}
	procRepository := &localProcRepository{handle: &localProcHandle{}}
	dag := newLocalDAG()
	root := ir.NewDAGRunRef("root-dag", "root-run")

	prepared, _, err := PrepareLocalExecution(context.Background(), LocalRequest{
		ProcRepository: procRepository,
		DAG:            dag,
		DAGRunID:       "run-1",
		Root:           root,
		TriggerType:    ir.TriggerTypeManual,
		BuildAttempt: func(context.Context) (dagrun.Attempt, error) {
			return attempt, nil
		},
	})

	require.NoError(t, err)
	require.NotNil(t, prepared)
	assert.Same(t, attempt, prepared.Attempt)
	assert.Same(t, dag, attempt.dag)
	assert.True(t, procRepository.locked)
	assert.True(t, procRepository.unlocked)
	assert.Equal(t, dag.ProcGroup(), procRepository.groupName)
	assert.Equal(t, "run-1", procRepository.meta.DAGRunID)
	assert.Equal(t, "attempt-1", procRepository.meta.AttemptID)
	assert.Equal(t, root.Name, procRepository.meta.RootName)
	assert.Equal(t, root.ID, procRepository.meta.RootDAGRunID)
}

func TestPrepareLocalExecutionRecordsFailedStatusWhenProcAcquireFails(t *testing.T) {
	t.Parallel()

	attempt := &queueAttempt{id: "attempt-1"}
	procRepository := &localProcRepository{
		handle:     &localProcHandle{},
		acquireErr: errors.New("already running"),
	}
	dag := newLocalDAG()

	_, _, err := PrepareLocalExecution(context.Background(), LocalRequest{
		ProcRepository: procRepository,
		DAG:            dag,
		DAGRunID:       "run-1",
		DefinitionID:   "daily.yaml",
		TriggerType:    ir.TriggerTypeManual,
		BuildAttempt: func(context.Context) (dagrun.Attempt, error) {
			return attempt, nil
		},
	})

	require.ErrorIs(t, err, ErrProcAcquisitionFailed)
	require.NotNil(t, attempt.status)
	assert.Equal(t, ir.Failed, attempt.status.Status)
	assert.Equal(t, "attempt-1", attempt.status.AttemptID)
	assert.Equal(t, "daily.yaml", attempt.status.DefinitionID)
	assert.Equal(t, "local", attempt.status.WorkerID)
	assert.Contains(t, attempt.status.Error, "already running")
	assert.True(t, attempt.closed)
	assert.True(t, procRepository.unlocked)
}

// A run that has a status keeps what it recorded, also when the execution uses
// the attempt that was queued.
func TestPrepareLocalExecutionKeepsRunWhenProcAcquireFails(t *testing.T) {
	t.Parallel()

	root := ir.NewDAGRunRef("test-dag", "run-1")
	for _, tt := range []struct {
		name, runID string
		before      ir.Status
		wantTrigger ir.TriggerType
	}{
		{name: "Retry", runID: root.ID, before: ir.Failed, wantTrigger: ir.TriggerTypeRetry},
		{name: "RetrySubDAG", runID: "sub-1", before: ir.Failed, wantTrigger: ir.TriggerTypeRetry},
		{name: "Queued", runID: root.ID, before: ir.Queued, wantTrigger: ir.TriggerTypeScheduler},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			dag := newLocalDAG()
			dag.Steps = []ir.Step{{Name: "build"}, {Name: "deploy"}}
			repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
			var opts persis.DAGRunCreateAttemptOptions
			if tt.runID != root.ID {
				_, err := repository.CreateAttempt(ctx, dag, time.Now(), root.ID, opts)
				require.NoError(t, err)
				opts.RootDAGRun = root
			}
			earlier, err := repository.CreateAttempt(ctx, dag, time.Now(), tt.runID, opts)
			require.NoError(t, err)
			require.NoError(t, earlier.Open(ctx))
			require.NoError(t, earlier.Write(ctx, ir.DAGRunStatus{
				Name: dag.Name, DAGRunID: tt.runID, AttemptID: earlier.ID(), Status: tt.before,
				TriggerType: ir.TriggerTypeScheduler, ScheduleTime: "2026-12-24T09:00:00Z", AutoRetryCount: 1,
				Log: "run.log", ArchiveDir: "artifacts",
				Nodes: []*ir.Node{
					{Step: dag.Steps[0], Status: ir.NodeSucceeded},
					{Step: dag.Steps[1], Status: ir.NodeFailed},
				},
			}))
			require.NoError(t, earlier.Close(ctx))

			_, _, err = PrepareLocalExecution(ctx, LocalRequest{
				ProcRepository:   &localProcRepository{acquireErr: errors.New("disk full")},
				DAGRunRepository: repository,
				DAG:              dag,
				DAGRunID:         tt.runID,
				Root:             root,
				BuildAttempt: func(context.Context) (dagrun.Attempt, error) {
					if tt.before == ir.Queued {
						return earlier, nil
					}
					opts.Retry = true
					return repository.CreateAttempt(ctx, dag, time.Now(), tt.runID, opts)
				},
			}, func(status *ir.DAGRunStatus) { status.Nodes[0].Status = ir.NodeNotStarted })
			require.ErrorIs(t, err, ErrProcAcquisitionFailed)

			attempt, err := repository.FindAttempt(ctx, root)
			if tt.runID != root.ID {
				attempt, err = repository.FindSubAttempt(ctx, root, tt.runID)
			}
			require.NoError(t, err)
			status, err := attempt.ReadStatus(ctx)
			require.NoError(t, err)
			assert.Equal(t, tt.before == ir.Queued, status.AttemptID == earlier.ID())
			assert.Equal(t, ir.Failed, status.Status)
			assert.Equal(t, "disk full", status.Error)
			assert.NotEmpty(t, status.FinishedAt)
			assert.Equal(t, tt.wantTrigger, status.TriggerType)
			assert.Equal(t, "2026-12-24T09:00:00Z", status.ScheduleTime)
			assert.Equal(t, 1, status.AutoRetryCount)
			assert.Equal(t, "run.log", status.Log)
			assert.Equal(t, "artifacts", status.ArchiveDir)
			require.Len(t, status.Nodes, 2)
			assert.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status, "the caller resets it")
			assert.Equal(t, ir.NodeFailed, status.Nodes[1].Status)
		})
	}
}

func TestPrepareLocalExecutionReturnsFailureRecordingErrorWhenRecordFails(t *testing.T) {
	t.Parallel()

	recordErr := errors.New("status write failed")
	attempt := &queueAttempt{id: "attempt-1", writeErr: recordErr}
	procRepository := &localProcRepository{
		handle:     &localProcHandle{},
		acquireErr: errors.New("already running"),
	}
	dag := newLocalDAG()

	_, _, err := PrepareLocalExecution(context.Background(), LocalRequest{
		ProcRepository: procRepository,
		DAG:            dag,
		DAGRunID:       "run-1",
		TriggerType:    ir.TriggerTypeManual,
		BuildAttempt: func(context.Context) (dagrun.Attempt, error) {
			return attempt, nil
		},
	})

	require.ErrorIs(t, err, ErrProcAcquisitionFailed)
	assert.ErrorIs(t, err, recordErr)
	assert.Contains(t, err.Error(), "already running")
	assert.Contains(t, err.Error(), "failed to record prepared local execution failure")
	assert.True(t, procRepository.unlocked)
}

// A run that fails before it has a status gets one. The run that a retry
// continues has one, which holds its steps, so it keeps it.
func TestPrepareLocalExecutionRecordFailure(t *testing.T) {
	t.Parallel()

	root := ir.NewDAGRunRef("test-dag", "run-1")
	for _, tt := range []struct {
		name  string
		runID string
		// before is the status of an earlier attempt of the run.
		before *ir.DAGRunStatus
	}{
		{name: "Start", runID: root.ID},
		{name: "StartSubDAG", runID: "sub-1"},
		{name: "Retry", runID: root.ID, before: &ir.DAGRunStatus{Name: "test-dag", DAGRunID: root.ID, Status: ir.Failed, Error: "exit status 1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dag := newLocalDAG()
			dag.Steps = []ir.Step{{Name: "build"}}
			repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
			create := func(runID string, opts persis.DAGRunCreateAttemptOptions) dagrun.Attempt {
				attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), runID, opts)
				require.NoError(t, err)
				return attempt
			}
			opts := persis.DAGRunCreateAttemptOptions{Retry: tt.before != nil}
			if tt.runID != root.ID {
				create(root.ID, persis.DAGRunCreateAttemptOptions{})
				opts.RootDAGRun = root
			}
			if tt.before != nil {
				earlier := create(tt.runID, persis.DAGRunCreateAttemptOptions{})
				require.NoError(t, earlier.Open(ctx))
				require.NoError(t, earlier.Write(ctx, *tt.before))
				require.NoError(t, earlier.Close(ctx))
			}

			_, recordFailure, err := PrepareLocalExecution(ctx, LocalRequest{
				ProcRepository:   &localProcRepository{handle: &localProcHandle{}},
				DAGRunRepository: repository,
				DAG:              dag,
				DAGRunID:         tt.runID,
				Root:             root,
				TriggerType:      ir.TriggerTypeManual,
				BuildAttempt: func(context.Context) (dagrun.Attempt, error) {
					return create(tt.runID, opts), nil
				},
			})
			require.NoError(t, err)
			// The failure is recorded also when the command was cancelled.
			cancel()
			require.NoError(t, recordFailure(errors.New("prepare DAG tools: no registry"), ir.WithLogFilePath("run.log")))
			require.NoError(t, recordFailure(errors.New("later")))

			ctx = context.Background()
			attempt, err := repository.FindAttempt(ctx, root)
			if tt.runID != root.ID {
				attempt, err = repository.FindSubAttempt(ctx, root, tt.runID)
			}
			require.NoError(t, err)
			status, err := attempt.ReadStatus(ctx)
			require.NoError(t, err)
			assert.Equal(t, ir.Failed, status.Status)
			if tt.before != nil {
				assert.Equal(t, tt.before.Error, status.Error)
				return
			}
			assert.Equal(t, "prepare DAG tools: no registry", status.Error)
			assert.Equal(t, "run.log", status.Log)
			assert.Equal(t, root, status.Root)
			assert.NotEmpty(t, status.FinishedAt)
			require.Len(t, status.Nodes, 1)
			assert.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status)
		})
	}
}

func newLocalDAG() *ir.DAG {
	dag := &ir.DAG{
		Name:   "test-dag",
		LogDir: "logs",
	}
	ir.InitializeDefaults(dag)
	return dag
}

type localProcRepository struct {
	handle     proc.ProcHandle
	acquireErr error
	locked     bool
	unlocked   bool
	groupName  string
	meta       proc.ProcMeta
	fresh      []proc.ProcEntry
}

func (s *localProcRepository) FreshEntriesByDAGName(context.Context, string, string) ([]proc.ProcEntry, error) {
	return s.fresh, nil
}

func (s *localProcRepository) WithLock(_ context.Context, groupName string, fn func() error) error {
	s.locked = true
	s.groupName = groupName
	err := fn()
	s.unlocked = true
	return err
}

func (s *localProcRepository) Acquire(_ context.Context, groupName string, meta proc.ProcMeta) (proc.ProcHandle, error) {
	s.groupName = groupName
	s.meta = meta
	if s.acquireErr != nil {
		return nil, s.acquireErr
	}
	return s.handle, nil
}

type localProcHandle struct{}

func (h *localProcHandle) Stop(context.Context) error { return nil }

// A DAG with a restart_policy has one run at a time. The check is made under the
// process lock, so that of two starts that race, one sees the other. A process
// whose run has a final status only cleans up, so it holds the DAG no longer.
func TestPrepareLocalExecutionServiceDAG(t *testing.T) {
	t.Parallel()

	rootEntry := func(runID string) proc.ProcEntry {
		return proc.ProcEntry{Meta: proc.ProcMeta{Name: "test-dag", DAGRunID: runID, AttemptID: "live", RootName: "test-dag", RootDAGRunID: runID}, Fresh: true}
	}
	subEntry := proc.ProcEntry{Meta: proc.ProcMeta{Name: "test-dag", DAGRunID: "sub", RootName: "parent-dag", RootDAGRunID: "parent"}, Fresh: true}
	liveStatus := func(status ir.Status) *ir.DAGRunStatus {
		return &ir.DAGRunStatus{AttemptID: "live", Status: status}
	}

	for _, tt := range []struct {
		name   string
		policy ir.RestartPolicy
		parent ir.DAGRunRef
		fresh  []proc.ProcEntry
		// live is the status of the run that the fresh entries name.
		live    *ir.DAGRunStatus
		refused bool
	}{
		{name: "AnotherRunAlive", policy: ir.RestartPolicyAlways, fresh: []proc.ProcEntry{rootEntry("run-2")}, live: liveStatus(ir.Running), refused: true},
		{name: "AnotherRunUnread", policy: ir.RestartPolicyAlways, fresh: []proc.ProcEntry{rootEntry("run-2")}, refused: true},
		{name: "AnotherRunEnded", policy: ir.RestartPolicyAlways, fresh: []proc.ProcEntry{rootEntry("run-2")}, live: liveStatus(ir.Succeeded)},
		{name: "NoRunAlive", policy: ir.RestartPolicyAlways},
		{name: "OwnRunAlive", policy: ir.RestartPolicyAlways, fresh: []proc.ProcEntry{rootEntry("run-1")}},
		{name: "SubDAGRunAlive", policy: ir.RestartPolicyAlways, fresh: []proc.ProcEntry{subEntry}},
		{name: "StartedAsSubDAG", policy: ir.RestartPolicyAlways, parent: ir.NewDAGRunRef("parent-dag", "parent"), fresh: []proc.ProcEntry{rootEntry("run-2")}},
		{name: "NoPolicy", fresh: []proc.ProcEntry{rootEntry("run-2")}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			procRepository := &localProcRepository{handle: &localProcHandle{}, fresh: tt.fresh}
			dag := newLocalDAG()
			dag.RestartPolicy = tt.policy
			built := false

			prepared, _, err := PrepareLocalExecution(context.Background(), LocalRequest{
				ProcRepository:   procRepository,
				DAGRunRepository: persis.NewDAGRunRepository(&localRunStore{status: tt.live}, nil, persis.DAGRunRepositoryOptions{}),
				DAG:              dag,
				DAGRunID:         "run-1",
				Parent:           tt.parent,
				TriggerType:      ir.TriggerTypeManual,
				BuildAttempt: func(context.Context) (dagrun.Attempt, error) {
					built = true
					return &queueAttempt{id: "attempt-1"}, nil
				},
			})

			if tt.refused {
				require.ErrorIs(t, err, runtime.ErrServiceRunActive)
				assert.False(t, built, "a refused run leaves no attempt")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, prepared)
		})
	}
}

// localRunStore holds the status of the run of a live process. Without one,
// the run cannot be found.
type localRunStore struct {
	testutil.DAGRunStoreStub
	status *ir.DAGRunStatus
}

func (s *localRunStore) FindAttempt(context.Context, ir.DAGRunRef) (dagrun.Attempt, error) {
	if s.status == nil {
		return nil, dagrun.ErrDAGRunIDNotFound
	}
	return &queueAttempt{id: s.status.AttemptID, status: s.status}, nil
}
