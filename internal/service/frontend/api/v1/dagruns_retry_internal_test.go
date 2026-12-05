// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type retryCoordinatorRecorder struct {
	stubCoordinatorClient
	dispatched  []*dispatch.DispatchTask
	dispatchErr error
}

var _ coordinator.Client = (*retryCoordinatorRecorder)(nil)

func (c *retryCoordinatorRecorder) Dispatch(_ context.Context, req dispatch.DispatchRequest) error {
	c.dispatched = append(c.dispatched, req.Task)
	return c.dispatchErr
}

func TestResumeManagedAttemptTargetsOwningWorker(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		Name: "managed_resume", YamlData: []byte("name: managed_resume"),
		WorkerSelector: map[string]string{"region": "apac"},
	}
	status := &ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "run-1", Status: ir.Waiting,
		Nodes: []*ir.Node{{
			Status: ir.NodeWaiting,
			AgentSession: &ir.AgentSession{
				Provider: "opencode", State: ir.AgentSessionWaiting, OwnerWorkerID: "worker-1",
			},
		}},
	}
	recorder := &retryCoordinatorRecorder{}
	api := &API{
		config: &config.Config{}, coordinatorCli: recorder,
		defaultExecMode: config.ExecutionModeLocal,
	}

	require.NoError(t, api.resumeManagedAttempt(t.Context(), dag, status, status.DAGRunID, nil, dagrun.RetryPath{}, ""))
	require.Len(t, recorder.dispatched, 1)
	task := recorder.dispatched[0]
	require.Equal(t, dispatch.DispatchOperationRetry, task.Operation)
	require.Equal(t, "worker-1", task.TargetWorkerID)
	require.Same(t, status, task.PreviousStatus)
}

func TestResumeSubDAGRunDispatchesCheckpointWithRoot(t *testing.T) {
	t.Parallel()
	fixture := newStoredChildResumeFixture(t)
	recorder := &retryCoordinatorRecorder{}
	a := &API{
		dagRunRepository: fixture.repository,
		config:           &config.Config{},
		coordinatorCli:   recorder,
		defaultExecMode:  config.ExecutionModeLocal,
	}

	require.NoError(t, a.resumeSubDAGRun(t.Context(), fixture.root, fixture.childID))
	require.Len(t, recorder.dispatched, 1)
	task := recorder.dispatched[0]
	assert.Equal(t, fixture.childID, task.DAGRunID)
	require.NotNil(t, task.PreviousStatus)
	assert.Equal(t, ir.Queued, task.PreviousStatus.Status)
	assert.True(t, task.PreviousStatus.Resume)
	assert.Equal(t, fixture.root, task.PreviousStatus.Root)
	assert.Equal(t, fixture.root, task.PreviousStatus.Parent)

	latest, err := fixture.childAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, latest.Status)
	assert.True(t, latest.Resume)
}

func TestResumeSubDAGRunDispatchFailureRollsBackChild(t *testing.T) {
	t.Parallel()
	fixture := newStoredChildResumeFixture(t)
	dispatchErr := errors.New("coordinator unavailable")
	recorder := &retryCoordinatorRecorder{dispatchErr: dispatchErr}
	a := &API{
		dagRunRepository: fixture.repository,
		config:           &config.Config{},
		coordinatorCli:   recorder,
		defaultExecMode:  config.ExecutionModeLocal,
	}

	err := a.resumeSubDAGRun(t.Context(), fixture.root, fixture.childID)
	require.ErrorIs(t, err, dispatchErr)
	latest, readErr := fixture.childAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, readErr)
	assert.Equal(t, ir.Waiting, latest.Status)
	assert.False(t, latest.Resume)
}

func TestResumeSubDAGRunLaunchFailureRollsBackChild(t *testing.T) {
	t.Parallel()
	fixture := newStoredChildResumeFixture(t)
	cfg := &config.Config{Paths: config.PathsConfig{Executable: filepath.Join(t.TempDir(), "missing-dagu")}}
	a := &API{
		dagRunRepository: fixture.repository,
		config:           cfg,
		subCmdBuilder:    launcher.NewSubCmdBuilder(cfg),
	}

	require.Error(t, a.resumeSubDAGRun(t.Context(), fixture.root, fixture.childID))
	latest, err := fixture.childAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, latest.Status)
	assert.False(t, latest.Resume)
}

func TestResumeSubDAGRunActiveChild(t *testing.T) {
	t.Parallel()
	for _, statusCode := range []ir.Status{ir.Running, ir.Queued} {
		t.Run(statusCode.String(), func(t *testing.T) {
			root := ir.NewDAGRunRef("root", "root-run")
			status := &ir.DAGRunStatus{
				Root: root, Parent: root, Name: "child", DAGRunID: "child-run", AttemptID: "attempt", Status: statusCode,
			}
			attempt := &manualStepAttempt{dag: &ir.DAG{Name: "child"}, statuses: []*ir.DAGRunStatus{status}}
			backend := &manualCASStore{status: status, attempt: attempt}
			repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
			a := &API{dagRunRepository: repository}

			err := a.resumeSubDAGRun(t.Context(), root, status.DAGRunID)
			if statusCode == ir.Running {
				require.ErrorContains(t, err, "not waiting for resume")
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, statusCode, backend.status.Status)
		})
	}
}

func TestReferencedAttemptReturnsDetachedStorageRoot(t *testing.T) {
	t.Parallel()
	root := ir.NewDAGRunRef("root", "root-run")
	child := ir.NewDAGRunRef("child", "child-run")
	attempt := &manualStepAttempt{dag: &ir.DAG{Name: child.Name}}
	backend := &detachedAttemptStore{attempt: attempt}
	repository := persis.NewDAGRunRepository(backend, nil, persis.DAGRunRepositoryOptions{})
	a := &API{dagRunRepository: repository}

	got, storageRoot, err := a.getReferencedAttemptWithRoot(t.Context(), root, child.ID, child.Name)
	require.NoError(t, err)
	assert.NotNil(t, got)
	assert.Equal(t, child, storageRoot)
}

type storedChildResumeFixture struct {
	repository   *persis.DAGRunRepository
	root         ir.DAGRunRef
	childID      string
	childAttempt dagrun.Attempt
}

func newStoredChildResumeFixture(t *testing.T) storedChildResumeFixture {
	t.Helper()
	ctx := t.Context()
	root := ir.NewDAGRunRef("root_resume", "root-run")
	rootDAG := &ir.DAG{Name: root.Name}
	childDAG := &ir.DAG{Name: "child_resume", WorkerSelector: map[string]string{"region": "apac"}}
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	rootAttempt, err := repository.CreateAttempt(ctx, rootDAG, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	rootStatus := ir.DAGRunStatus{Root: root, Name: root.Name, DAGRunID: root.ID, AttemptID: rootAttempt.ID(), Status: ir.Running}
	require.NoError(t, rootAttempt.Open(ctx))
	require.NoError(t, rootAttempt.Write(ctx, rootStatus))
	require.NoError(t, rootAttempt.Close(ctx))

	childID := "child-run"
	childAttempt, err := repository.CreateAttempt(ctx, childDAG, time.Now(), childID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	childStatus := ir.DAGRunStatus{
		Root: root, Parent: root, Name: childDAG.Name, DAGRunID: childID, AttemptID: childAttempt.ID(), Status: ir.Waiting,
		FinishedAt: time.Now().Format(time.RFC3339),
	}
	require.NoError(t, childAttempt.Open(ctx))
	require.NoError(t, childAttempt.Write(ctx, childStatus))
	require.NoError(t, childAttempt.Close(ctx))
	return storedChildResumeFixture{repository: repository, root: root, childID: childID, childAttempt: childAttempt}
}

// A resolved child of a waiting root resumes through a step retry of the
// root's call step, so a worker continues the child inside the root run.
func TestResumeResolvedSubDAGRunDispatchesRootPath(t *testing.T) {
	t.Parallel()
	fixture := newStoredWaitingCallFixture(t)
	recorder := &retryCoordinatorRecorder{}
	a := &API{
		dagRunRepository: fixture.repository,
		config:           &config.Config{},
		coordinatorCli:   recorder,
		defaultExecMode:  config.ExecutionModeLocal,
	}

	require.NoError(t, a.resumeResolvedSubDAGRun(t.Context(), fixture.root, fixture.root, fixture.childID, "gate"))
	require.Len(t, recorder.dispatched, 1)
	task := recorder.dispatched[0]
	assert.Equal(t, fixture.root.ID, task.DAGRunID)
	assert.Equal(t, "call-child", task.Step)
	require.NotNil(t, task.PreviousStatus)
	assert.Equal(t, ir.Queued, task.PreviousStatus.Status)
	path, err := dagrun.ParseRetryPath(task.RetryPath)
	require.NoError(t, err)
	assert.Equal(t, dagrun.RetryPath{
		Hops: []dagrun.RetryHop{{Step: "call-child", RunID: fixture.childID}},
		Leaf: dagrun.RetryLeafResume,
	}, path)

	child, err := fixture.childAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Queued, child.Status)
	assert.True(t, child.Resume)
}

// A resume along a retry path goes to the worker that holds the session of
// the sub-run it continues, when that sub-run reported under the root
// attempt's claim, as a sub-run in the root's process does. A sub-run
// dispatched on its own has its own claim, even on the root's worker, so its
// session does not pin the root.
func TestResumeResolvedSubDAGRunTargetsSessionOwner(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		childClaim string
		want       string
	}{
		{name: "InRootProcess", childClaim: "root-claim", want: "worker-1"},
		{name: "Dispatched", childClaim: "child-claim"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newStoredWaitingCallFixture(t)
			rewriteStatus(t, fixture.rootAttempt, func(status *ir.DAGRunStatus) {
				status.ClaimKey = "root-claim"
			})
			rewriteStatus(t, fixture.childAttempt, func(status *ir.DAGRunStatus) {
				status.WorkerID, status.ClaimKey = "worker-1", tt.childClaim
				status.Nodes = append(status.Nodes, &ir.Node{
					Step: ir.Step{Name: "agent", Depends: []string{"gate"}}, Status: ir.NodeWaiting,
					AgentSession: &ir.AgentSession{Provider: "opencode", State: ir.AgentSessionWaiting, OwnerWorkerID: "worker-1"},
				})
			})
			recorder := &retryCoordinatorRecorder{}
			a := &API{
				dagRunRepository: fixture.repository,
				config:           &config.Config{},
				coordinatorCli:   recorder,
				defaultExecMode:  config.ExecutionModeLocal,
			}

			require.NoError(t, a.resumeResolvedSubDAGRun(t.Context(), fixture.root, fixture.root, fixture.childID, "gate"))
			require.Len(t, recorder.dispatched, 1)
			assert.Equal(t, "call-child", recorder.dispatched[0].Step)
			assert.Equal(t, tt.want, recorder.dispatched[0].TargetWorkerID)
		})
	}
}

// rewriteStatus stores attempt's latest status after edit changes it.
func rewriteStatus(t *testing.T, attempt dagrun.Attempt, edit func(*ir.DAGRunStatus)) {
	t.Helper()
	status, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	edit(status)
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), *status))
	require.NoError(t, attempt.Close(t.Context()))
}

func TestResumeResolvedSubDAGRunDispatchFailureRollsBackPath(t *testing.T) {
	t.Parallel()
	fixture := newStoredWaitingCallFixture(t)
	dispatchErr := errors.New("coordinator unavailable")
	a := &API{
		dagRunRepository: fixture.repository,
		config:           &config.Config{},
		coordinatorCli:   &retryCoordinatorRecorder{dispatchErr: dispatchErr},
		defaultExecMode:  config.ExecutionModeLocal,
	}

	err := a.resumeResolvedSubDAGRun(t.Context(), fixture.root, fixture.root, fixture.childID, "gate")
	require.ErrorIs(t, err, dispatchErr)
	root, err := fixture.rootAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, root.Status)
	child, err := fixture.childAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, child.Status)
	assert.False(t, child.Resume)
}

type storedWaitingCallFixture struct {
	repository   *persis.DAGRunRepository
	root         ir.DAGRunRef
	rootAttempt  dagrun.Attempt
	childID      string
	childAttempt dagrun.Attempt
}

// newStoredWaitingCallFixture stores a root that a worker left waiting on its
// call-child step, and the child run that step called, whose only gate is
// already approved.
func newStoredWaitingCallFixture(t *testing.T) storedWaitingCallFixture {
	t.Helper()
	ctx := t.Context()
	root := ir.NewDAGRunRef("root_waiting_call", "root-run")
	childID := "child-run"
	callStep := ir.Step{Name: "call-child", SubDAG: &ir.SubDAG{Name: "child_waiting_call"}}
	rootDAG := &ir.DAG{Name: root.Name, Steps: []ir.Step{callStep}, WorkerSelector: map[string]string{"region": "apac"}}
	childDAG := &ir.DAG{Name: callStep.SubDAG.Name}
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	rootAttempt, err := repository.CreateAttempt(ctx, rootDAG, time.Now(), root.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, rootAttempt.Open(ctx))
	require.NoError(t, rootAttempt.Write(ctx, ir.DAGRunStatus{
		Root: root, Name: root.Name, DAGRunID: root.ID, AttemptID: rootAttempt.ID(), Status: ir.Waiting,
		WorkerID: "worker-1", FinishedAt: time.Now().Format(time.RFC3339),
		Nodes: []*ir.Node{{
			Step: callStep, Status: ir.NodeWaiting,
			SubRuns: []ir.SubDAGRun{{DAGRunID: childID, DAGName: childDAG.Name}},
		}},
	}))
	require.NoError(t, rootAttempt.Close(ctx))

	childAttempt, err := repository.CreateAttempt(ctx, childDAG, time.Now(), childID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	require.NoError(t, childAttempt.Open(ctx))
	require.NoError(t, childAttempt.Write(ctx, ir.DAGRunStatus{
		Root: root, Parent: root, Name: childDAG.Name, DAGRunID: childID, AttemptID: childAttempt.ID(), Status: ir.Waiting,
		FinishedAt: time.Now().Format(time.RFC3339),
		Nodes:      []*ir.Node{{Step: ir.Step{Name: "gate"}, Status: ir.NodeSucceeded}},
	}))
	require.NoError(t, childAttempt.Close(ctx))
	return storedWaitingCallFixture{
		repository: repository, root: root, rootAttempt: rootAttempt, childID: childID, childAttempt: childAttempt,
	}
}

type detachedAttemptStore struct {
	testutil.DAGRunStoreStub
	attempt dagrun.Attempt
}

func (s *detachedAttemptStore) FindSubAttempt(context.Context, ir.DAGRunRef, string) (dagrun.Attempt, error) {
	return nil, dagrun.ErrDAGRunIDNotFound
}

func (s *detachedAttemptStore) FindAttempt(context.Context, ir.DAGRunRef) (dagrun.Attempt, error) {
	return s.attempt, nil
}

func TestRetryDAGRun_DispatchesRetryToCoordinator(t *testing.T) {
	t.Parallel()
	ctx := auth.WithUser(context.Background(), &auth.User{Username: "alice"})
	tmpDir := t.TempDir()

	dagFile := filepath.Join(tmpDir, "distributed-retry.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(`
name: distributed_retry_dag
worker_selector:
  region: apac
steps:
  - name: main
    run: echo distributed retry
`), 0o600))

	dag, err := spec.Load(ctx, dagFile)
	require.NoError(t, err)

	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := dagRunRepository.CreateAttempt(
		ctx,
		dag,
		time.Now().Add(-2*time.Minute),
		"distributed-run",
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)

	status := ir.NewStatusBuilder(dag).Create(
		"distributed-run",
		ir.Failed,
		0,
		time.Now().Add(-2*time.Minute),
		ir.WithAttemptID(attempt.ID()),
		ir.WithFinishedAt(time.Now().Add(-time.Minute)),
		ir.WithError("step failed"),
	)
	require.NotEmpty(t, status.Nodes)
	status.Nodes[0].Status = ir.NodeFailed
	status.Nodes[0].Error = "step failed"
	status.Nodes[0].FinishedAt = stringutil.FormatTime(time.Now().Add(-time.Minute))

	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	coordinatorCli := &retryCoordinatorRecorder{}
	api := &API{
		dagRunRepository: dagRunRepository,
		config: &config.Config{
			Server: config.Server{
				Permissions: map[config.Permission]bool{
					config.PermissionRunDAGs: true,
				},
			},
		},
		coordinatorCli:  coordinatorCli,
		defaultExecMode: config.ExecutionModeLocal,
	}

	resp, err := api.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     dag.Name,
		DagRunId: "distributed-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId: "distributed-run",
		},
	})
	require.NoError(t, err)
	_, ok := resp.(openapiv1.RetryDAGRun200Response)
	require.True(t, ok)

	require.Len(t, coordinatorCli.dispatched, 1)
	task := coordinatorCli.dispatched[0]
	require.Equal(t, dispatch.DispatchOperationRetry, task.Operation)
	require.Equal(t, dag.Name, task.Target)
	require.Equal(t, "distributed-run", task.DAGRunID)
	require.Equal(t, dag.WorkerSelector, task.WorkerSelector)
	require.Equal(t, "alice", task.TriggerActor)
	require.NotNil(t, task.PreviousStatus)
}

func TestRetryDAGRun_RejectsDistributedBuildWorkflow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmpDir := t.TempDir()
	dagFile := filepath.Join(tmpDir, "build-retry.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(`
name: build_retry_dag
type: build
worker_selector:
  region: apac
steps:
  - name: main
    run: echo build retry
`), 0o600))
	dag, err := spec.Load(ctx, dagFile)
	require.NoError(t, err)

	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := dagRunRepository.CreateAttempt(
		ctx,
		dag,
		time.Now().Add(-2*time.Minute),
		"build-run",
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)
	status := ir.NewStatusBuilder(dag).Create(
		"build-run",
		ir.Failed,
		0,
		time.Now().Add(-2*time.Minute),
		ir.WithAttemptID(attempt.ID()),
		ir.WithFinishedAt(time.Now().Add(-time.Minute)),
		ir.WithError("step failed"),
	)
	require.NotEmpty(t, status.Nodes)
	status.Nodes[0].Status = ir.NodeFailed
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	coordinatorCli := &retryCoordinatorRecorder{}
	api := &API{
		dagRunRepository: dagRunRepository,
		config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
			config.PermissionRunDAGs: true,
		}}},
		coordinatorCli:  coordinatorCli,
		defaultExecMode: config.ExecutionModeLocal,
	}

	resp, err := api.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     dag.Name,
		DagRunId: "build-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId: "build-run",
		},
	})
	require.Nil(t, resp)
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	require.Contains(t, apiErr.Message, "build workflows require local execution")
	require.Empty(t, coordinatorCli.dispatched)
}

func TestRetryDAGRun_RejectsMismatchedBodyDagRunID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	api := &API{
		config: &config.Config{
			Server: config.Server{
				Permissions: map[config.Permission]bool{
					config.PermissionRunDAGs: true,
				},
			},
		},
	}

	resp, err := api.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     "distributed_retry_dag",
		DagRunId: "path-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId: "body-run",
		},
	})
	require.Nil(t, resp)

	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	require.Equal(t, openapiv1.ErrorCodeBadRequest, apiErr.Code)
	require.Contains(t, apiErr.Message, "must match the path parameter")
}

func TestRetryDAGRun_RejectsWaitingDAGAndStepRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dag := &ir.DAG{
		Name:  "waiting_retry_dag",
		Steps: []ir.Step{{Name: "approve"}},
	}
	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := dagRunRepository.CreateAttempt(
		ctx,
		dag,
		time.Now().Add(-time.Minute),
		"waiting-run",
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)

	status := ir.NewStatusBuilder(dag).Create(
		"waiting-run",
		ir.Waiting,
		0,
		time.Now().Add(-time.Minute),
		ir.WithAttemptID(attempt.ID()),
	)
	require.Len(t, status.Nodes, 1)
	status.Nodes[0].Status = ir.NodeSucceeded
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	apiServer := &API{
		dagRunRepository: dagRunRepository,
		config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
			config.PermissionRunDAGs: true,
		}}},
	}

	tests := []struct {
		name     string
		stepName string
	}{
		{name: "DAG"},
		{name: "Step", stepName: "approve"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body := &openapiv1.RetryDAGRunJSONRequestBody{DagRunId: "waiting-run"}
			if test.stepName != "" {
				body.StepName = &test.stepName
			}
			resp, err := apiServer.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
				Name:     dag.Name,
				DagRunId: "waiting-run",
				Body:     body,
			})
			require.Nil(t, resp)
			var apiErr *Error
			require.ErrorAs(t, err, &apiErr)
			require.Equal(t, http.StatusConflict, apiErr.HTTPStatus)
			require.Equal(t, openapiv1.ErrorCodeConflict, apiErr.Code)
			require.Contains(t, apiErr.Message, "is waiting and cannot be retried")
		})
	}
}

func TestRetryDAGRun_ResolvesLatestPathDagRunID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tmpDir := t.TempDir()

	dagFile := filepath.Join(tmpDir, "distributed-retry-latest.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(`
name: distributed_retry_latest_dag
worker_selector:
  region: apac
steps:
  - name: main
    run: echo distributed retry latest
`), 0o600))

	dag, err := spec.Load(ctx, dagFile)
	require.NoError(t, err)

	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := dagRunRepository.CreateAttempt(
		ctx,
		dag,
		time.Now().Add(-time.Minute),
		"latest-run",
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)

	status := ir.NewStatusBuilder(dag).Create(
		"latest-run",
		ir.Failed,
		0,
		time.Now().Add(-time.Minute),
		ir.WithAttemptID(attempt.ID()),
		ir.WithFinishedAt(time.Now().Add(-30*time.Second)),
		ir.WithError("step failed"),
	)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	coordinatorCli := &retryCoordinatorRecorder{}
	api := &API{
		dagRunRepository: dagRunRepository,
		config: &config.Config{
			Server: config.Server{
				Permissions: map[config.Permission]bool{
					config.PermissionRunDAGs: true,
				},
			},
		},
		coordinatorCli:  coordinatorCli,
		defaultExecMode: config.ExecutionModeLocal,
	}

	resp, err := api.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     dag.Name,
		DagRunId: "latest",
	})
	require.NoError(t, err)
	_, ok := resp.(openapiv1.RetryDAGRun200Response)
	require.True(t, ok)

	require.Len(t, coordinatorCli.dispatched, 1)
	require.Equal(t, "latest-run", coordinatorCli.dispatched[0].DAGRunID)
}

func TestRetryDAGRun_TargetsPersistedChildStepFromRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rootRef := ir.NewDAGRunRef("root_retry_dag", "root-run")
	rootStep := ir.Step{
		Name:           "parallel-children",
		ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeParallel},
		SubDAG:         &ir.SubDAG{Name: "child_retry_dag"},
		Parallel:       &ir.ParallelConfig{},
	}
	rootDAG := &ir.DAG{
		Name:           rootRef.Name,
		Steps:          []ir.Step{rootStep},
		WorkerSelector: map[string]string{"region": "apac"},
	}
	childStep := ir.Step{Name: "target-step"}
	childDAG := &ir.DAG{Name: "child_retry_dag", Steps: []ir.Step{childStep}}
	repository := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})

	rootAttempt, err := repository.CreateAttempt(ctx, rootDAG, time.Now().Add(-time.Minute), rootRef.ID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	rootStatus := ir.DAGRunStatus{
		Root:      rootRef,
		Name:      rootRef.Name,
		DAGRunID:  rootRef.ID,
		AttemptID: rootAttempt.ID(),
		Status:    ir.Failed,
		Nodes: []*ir.Node{{
			Step:   rootStep,
			Status: ir.NodeFailed,
			SubRuns: []ir.SubDAGRun{
				{DAGRunID: "child-success", DAGName: childDAG.Name, Params: "ITEM=one"},
				{DAGRunID: "child-target", DAGName: childDAG.Name, Params: "ITEM=two"},
			},
		}},
	}
	require.NoError(t, rootAttempt.Open(ctx))
	require.NoError(t, rootAttempt.Write(ctx, rootStatus))
	require.NoError(t, rootAttempt.Close(ctx))

	childAttempt, err := repository.CreateAttempt(ctx, childDAG, time.Now(), "child-target", persis.DAGRunCreateAttemptOptions{RootDAGRun: rootRef})
	require.NoError(t, err)
	childStatus := ir.DAGRunStatus{
		Root:         rootRef,
		Parent:       rootRef,
		Name:         childDAG.Name,
		DAGRunID:     "child-target",
		AttemptID:    childAttempt.ID(),
		Status:       ir.Succeeded,
		ParallelItem: "item-two",
		Nodes:        []*ir.Node{{Step: childStep, Status: ir.NodeSucceeded}},
	}
	require.NoError(t, childAttempt.Open(ctx))
	require.NoError(t, childAttempt.Write(ctx, childStatus))
	require.NoError(t, childAttempt.Close(ctx))

	coordinatorCli := &retryCoordinatorRecorder{}
	apiServer := &API{
		dagRunRepository: repository,
		config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
			config.PermissionRunDAGs: true,
		}}},
		coordinatorCli:  coordinatorCli,
		defaultExecMode: config.ExecutionModeLocal,
	}
	subRunID := "child-target"
	stepName := childStep.Name
	request := openapiv1.RetryDAGRunRequestObject{
		Name:     rootRef.Name,
		DagRunId: rootRef.ID,
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId:    rootRef.ID,
			SubDAGRunId: &subRunID,
			StepName:    &stepName,
		},
	}

	resp, err := apiServer.RetryDAGRun(ctx, request)
	require.NoError(t, err)
	_, ok := resp.(openapiv1.RetryDAGRun200Response)
	require.True(t, ok)
	require.Len(t, coordinatorCli.dispatched, 1)
	task := coordinatorCli.dispatched[0]
	require.Equal(t, rootStep.Name, task.Step)
	require.NotNil(t, task.PreviousStatus)
	require.Equal(t, ir.Failed, task.PreviousStatus.Status)
	require.Empty(t, task.PreviousStatus.ParallelItem)
	require.Equal(t, childStatus.ParallelItem, task.ParallelItem)
	path, err := dagrun.ParseRetryPath(task.RetryPath)
	require.NoError(t, err)
	require.Equal(t, childStep.Name, path.Step)
	require.Equal(t, subRunID, path.Hops[0].RunID)
}

func TestRetryDAGRun_RejectsIncludeDownstreamWithoutStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	includeDownstream := true
	apiServer := &API{
		config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
			config.PermissionRunDAGs: true,
		}}},
	}

	resp, err := apiServer.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     "any",
		DagRunId: "run-1",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId:          "run-1",
			IncludeDownstream: &includeDownstream,
		},
	})
	require.Nil(t, resp)
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	require.Contains(t, apiErr.Message, "includeDownstream requires stepName")
}

func TestRetryDAGRun_RejectsBypassPreconditionsWithoutStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bypassPreconditions := true
	apiServer := &API{
		config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
			config.PermissionRunDAGs: true,
		}}},
	}

	resp, err := apiServer.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     "any",
		DagRunId: "run-1",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId:            "run-1",
			BypassPreconditions: &bypassPreconditions,
		},
	})
	require.Nil(t, resp)
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
	require.Contains(t, apiErr.Message, "bypassPreconditions requires stepName")
}

func TestRetryDAGRunSchema_StepScopedOptionsRequireStepName(t *testing.T) {
	t.Parallel()

	// The parse the servers of this package share; parsing the spec again
	// costs more than the rest of the test.
	swagger, err := loadBaseOpenAPISpec()
	require.NoError(t, err)
	pathItem := swagger.Paths.Find("/dag-runs/{name}/{dagRunId}/retry")
	require.NotNil(t, pathItem)
	require.NotNil(t, pathItem.Post)
	require.NotNil(t, pathItem.Post.RequestBody)
	schema := pathItem.Post.RequestBody.Value.Content["application/json"].Schema
	require.NotNil(t, schema)
	require.NotNil(t, schema.Value)

	validate := func(body map[string]any) error {
		return schema.Value.VisitJSON(body)
	}

	require.NoError(t, validate(map[string]any{"dagRunId": "run-1"}))
	require.NoError(t, validate(map[string]any{"dagRunId": "run-1", "stepName": "build"}))
	require.NoError(t, validate(map[string]any{"dagRunId": "run-1", "includeDownstream": false}))
	require.NoError(t, validate(map[string]any{"dagRunId": "run-1", "bypassPreconditions": false}))
	require.NoError(t, validate(map[string]any{
		"dagRunId": "run-1", "stepName": "build", "includeDownstream": true,
	}))
	require.NoError(t, validate(map[string]any{
		"dagRunId": "run-1", "stepName": "build", "bypassPreconditions": true,
	}))
	require.NoError(t, validate(map[string]any{
		"dagRunId": "run-1", "stepName": "build", "includeDownstream": true, "bypassPreconditions": true,
	}))
	require.Error(t, validate(map[string]any{"includeDownstream": true}))
	require.Error(t, validate(map[string]any{"dagRunId": "run-1", "includeDownstream": true}))
	require.Error(t, validate(map[string]any{"bypassPreconditions": true}))
	require.Error(t, validate(map[string]any{"dagRunId": "run-1", "bypassPreconditions": true}))
}

func TestRetryDAGRun_DispatchesIncludeDownstream(t *testing.T) {
	t.Parallel()
	ctx := auth.WithUser(context.Background(), &auth.User{Username: "alice"})
	tmpDir := t.TempDir()

	dagFile := filepath.Join(tmpDir, "downstream-retry.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(`
name: downstream_retry_dag
worker_selector:
  region: apac
steps:
  - name: first
    run: echo first
  - name: second
    run: echo second
    depends:
      - first
`), 0o600))

	dag, err := spec.Load(ctx, dagFile)
	require.NoError(t, err)

	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := dagRunRepository.CreateAttempt(
		ctx,
		dag,
		time.Now().Add(-2*time.Minute),
		"downstream-run",
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)

	status := ir.NewStatusBuilder(dag).Create(
		"downstream-run",
		ir.Succeeded,
		0,
		time.Now().Add(-2*time.Minute),
		ir.WithAttemptID(attempt.ID()),
		ir.WithFinishedAt(time.Now().Add(-time.Minute)),
	)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	coordinatorCli := &retryCoordinatorRecorder{}
	apiServer := &API{
		dagRunRepository: dagRunRepository,
		config: &config.Config{
			Server: config.Server{
				Permissions: map[config.Permission]bool{
					config.PermissionRunDAGs: true,
				},
			},
		},
		coordinatorCli:  coordinatorCli,
		defaultExecMode: config.ExecutionModeLocal,
	}

	stepName := "first"
	includeDownstream := true
	resp, err := apiServer.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     dag.Name,
		DagRunId: "downstream-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId:          "downstream-run",
			StepName:          &stepName,
			IncludeDownstream: &includeDownstream,
		},
	})
	require.NoError(t, err)
	_, ok := resp.(openapiv1.RetryDAGRun200Response)
	require.True(t, ok)
	require.Len(t, coordinatorCli.dispatched, 1)
	task := coordinatorCli.dispatched[0]
	require.Equal(t, "first", task.Step)
	require.True(t, task.IncludeDownstream)
}

func TestRetryDAGRun_DispatchesBypassPreconditions(t *testing.T) {
	t.Parallel()
	ctx := auth.WithUser(context.Background(), &auth.User{Username: "alice"})
	tmpDir := t.TempDir()

	dagFile := filepath.Join(tmpDir, "bypass-retry.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(`
name: bypass_retry_dag
worker_selector:
  region: apac
steps:
  - name: gated
    run: echo gated
    preconditions:
      - condition: "false"
`), 0o600))

	dag, err := spec.Load(ctx, dagFile)
	require.NoError(t, err)

	dagRunRepository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	attempt, err := dagRunRepository.CreateAttempt(
		ctx,
		dag,
		time.Now().Add(-2*time.Minute),
		"bypass-run",
		persis.DAGRunCreateAttemptOptions{},
	)
	require.NoError(t, err)

	status := ir.NewStatusBuilder(dag).Create(
		"bypass-run",
		ir.Failed,
		0,
		time.Now().Add(-2*time.Minute),
		ir.WithAttemptID(attempt.ID()),
		ir.WithFinishedAt(time.Now().Add(-time.Minute)),
		ir.WithError("step failed"),
	)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))

	coordinatorCli := &retryCoordinatorRecorder{}
	apiServer := &API{
		dagRunRepository: dagRunRepository,
		config: &config.Config{
			Server: config.Server{
				Permissions: map[config.Permission]bool{
					config.PermissionRunDAGs: true,
				},
			},
		},
		coordinatorCli:  coordinatorCli,
		defaultExecMode: config.ExecutionModeLocal,
	}

	stepName := "gated"
	bypassPreconditions := true
	resp, err := apiServer.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name:     dag.Name,
		DagRunId: "bypass-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{
			DagRunId:            "bypass-run",
			StepName:            &stepName,
			BypassPreconditions: &bypassPreconditions,
		},
	})
	require.NoError(t, err)
	_, ok := resp.(openapiv1.RetryDAGRun200Response)
	require.True(t, ok)
	require.Len(t, coordinatorCli.dispatched, 1)
	task := coordinatorCli.dispatched[0]
	require.Equal(t, "gated", task.Step)
	require.True(t, task.BypassPreconditions)
}

// boundRetryFixture is a failed DAG-run that a retry already moved from an
// earlier attempt to a latest one.
type boundRetryFixture struct {
	dag        *ir.DAG
	repository *persis.DAGRunRepository
	earlier    string
	latest     string
}

func newBoundRetryFixture(t *testing.T) boundRetryFixture {
	t.Helper()
	ctx := t.Context()
	tmpDir := t.TempDir()
	dagFile := filepath.Join(tmpDir, "bound-retry.yaml")
	require.NoError(t, os.WriteFile(dagFile, []byte(`
name: bound_retry_dag
worker_selector:
  region: apac
steps:
  - name: main
    run: echo bound retry
`), 0o600))
	dag, err := spec.Load(ctx, dagFile)
	require.NoError(t, err)

	repository := testutil.NewFileDAGRunRepository(filepath.Join(tmpDir, "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	fixture := boundRetryFixture{dag: dag, repository: repository}
	for i, retry := range []bool{false, true} {
		startedAt := time.Now().Add(time.Duration(i-2) * time.Minute)
		attempt, err := repository.CreateAttempt(ctx, dag, startedAt, "bound-run", persis.DAGRunCreateAttemptOptions{Retry: retry})
		require.NoError(t, err)
		status := ir.NewStatusBuilder(dag).Create("bound-run", ir.Failed, 0, startedAt,
			ir.WithAttemptID(attempt.ID()),
			ir.WithFinishedAt(startedAt.Add(30*time.Second)),
			ir.WithError("step failed"),
		)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, status))
		require.NoError(t, attempt.Close(ctx))
		if retry {
			fixture.latest = attempt.ID()
		} else {
			fixture.earlier = attempt.ID()
		}
	}
	return fixture
}

func requireAttemptConflict(t *testing.T, err error, reason, latest string) {
	t.Helper()
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusConflict, apiErr.HTTPStatus)
	require.Equal(t, openapiv1.ErrorCodeConflict, apiErr.Code)
	require.Equal(t, map[string]any{"reason": reason, "attemptId": latest}, apiErr.Details)
}

func TestRetryDAGRun_BoundToAttempt(t *testing.T) {
	t.Parallel()
	fixture := newBoundRetryFixture(t)

	tests := []struct {
		name       string
		attemptID  string
		wantReason string
	}{
		{name: "Unbound"},
		{name: "Latest", attemptID: fixture.latest},
		{name: "Earlier", attemptID: fixture.earlier, wantReason: "attempt_superseded"},
		{name: "Unknown", attemptID: "no-such-attempt", wantReason: "attempt_not_found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			recorder := &retryCoordinatorRecorder{}
			a := &API{
				dagRunRepository: fixture.repository,
				config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
					config.PermissionRunDAGs: true,
				}}},
				coordinatorCli:  recorder,
				defaultExecMode: config.ExecutionModeLocal,
			}
			body := &openapiv1.RetryDAGRunJSONRequestBody{DagRunId: "bound-run"}
			if tt.attemptID != "" {
				body.AttemptId = &tt.attemptID
			}

			_, err := a.RetryDAGRun(t.Context(), openapiv1.RetryDAGRunRequestObject{
				Name: fixture.dag.Name, DagRunId: "bound-run", Body: body,
			})

			if tt.wantReason == "" {
				require.NoError(t, err)
				require.Len(t, recorder.dispatched, 1)
				require.Equal(t, tt.attemptID, recorder.dispatched[0].ExpectedAttemptID)
				return
			}
			requireAttemptConflict(t, err, tt.wantReason, fixture.latest)
			require.Empty(t, recorder.dispatched)
		})
	}
}

// The coordinator refuses a bound retry when a newer attempt appeared after
// the API's check, here one whose status is not written yet, so run reads
// still show the bound attempt as latest. The API answers that refusal as
// the conflict naming the newer attempt.
func TestRetryDAGRun_DistributedRetryLosesToNewerAttempt(t *testing.T) {
	t.Parallel()
	fixture := newBoundRetryFixture(t)
	newer, err := fixture.repository.CreateAttempt(t.Context(), fixture.dag, time.Now(), "bound-run", persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	recorder := &retryCoordinatorRecorder{dispatchErr: errors.New("failed to prepare attempt: superseded")}
	a := &API{
		dagRunRepository: fixture.repository,
		config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
			config.PermissionRunDAGs: true,
		}}},
		coordinatorCli:  recorder,
		defaultExecMode: config.ExecutionModeLocal,
	}

	_, err = a.RetryDAGRun(t.Context(), openapiv1.RetryDAGRunRequestObject{
		Name: fixture.dag.Name, DagRunId: "bound-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{DagRunId: "bound-run", AttemptId: &fixture.latest},
	})

	requireAttemptConflict(t, err, "attempt_superseded", newer.ID())
	require.Len(t, recorder.dispatched, 1)
	require.Equal(t, fixture.latest, recorder.dispatched[0].ExpectedAttemptID)
}

// A dequeued attempt is hidden from run reads but still belongs to the run,
// so naming it is a superseded attempt, not an unknown one.
func TestRetryDAGRun_HiddenAttemptIsSuperseded(t *testing.T) {
	t.Parallel()
	fixture := newBoundRetryFixture(t)
	attempts, err := fixture.repository.ListAttempts(t.Context(), ir.NewDAGRunRef(fixture.dag.Name, "bound-run"))
	require.NoError(t, err)
	require.Equal(t, fixture.latest, attempts[0].ID())
	require.NoError(t, attempts[0].Hide(t.Context()))
	a := &API{
		dagRunRepository: fixture.repository,
		config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
			config.PermissionRunDAGs: true,
		}}},
		coordinatorCli:  &retryCoordinatorRecorder{},
		defaultExecMode: config.ExecutionModeLocal,
	}

	_, err = a.RetryDAGRun(t.Context(), openapiv1.RetryDAGRunRequestObject{
		Name: fixture.dag.Name, DagRunId: "bound-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{DagRunId: "bound-run", AttemptId: &fixture.latest},
	})

	requireAttemptConflict(t, err, "attempt_superseded", fixture.earlier)
}

func TestRetryDAGRun_RejectsBlankAttemptID(t *testing.T) {
	t.Parallel()
	a := &API{config: &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{
		config.PermissionRunDAGs: true,
	}}}}
	blank := "  "

	_, err := a.RetryDAGRun(t.Context(), openapiv1.RetryDAGRunRequestObject{
		Name: "bound_retry_dag", DagRunId: "bound-run",
		Body: &openapiv1.RetryDAGRunJSONRequestBody{DagRunId: "bound-run", AttemptId: &blank},
	})

	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusBadRequest, apiErr.HTTPStatus)
}

// A queued retry admits the attempt it checked only while that attempt is the
// latest, so a newer attempt made after the check still answers the conflict.
func TestEnqueueRetry_ReportsAttemptSupersededAfterCheck(t *testing.T) {
	t.Parallel()
	fixture := newBoundRetryFixture(t)
	attempts, err := fixture.repository.ListAttempts(t.Context(), ir.NewDAGRunRef(fixture.dag.Name, "bound-run"))
	require.NoError(t, err)
	var checked *ir.DAGRunStatus
	for _, attempt := range attempts {
		if attempt.ID() == fixture.earlier {
			checked, err = attempt.ReadStatus(t.Context())
			require.NoError(t, err)
		}
	}
	require.NotNil(t, checked)
	queueStore := store.NewQueueStore(file.NewCollection(t.TempDir()))
	a := &API{dagRunRepository: fixture.repository, queueStore: queueStore}

	err = a.enqueueRetry(t.Context(), checked, fixture.dag, fixture.earlier)

	requireAttemptConflict(t, err, "attempt_superseded", fixture.latest)
	items, err := queueStore.List(t.Context(), fixture.dag.ProcGroup())
	require.NoError(t, err)
	require.Empty(t, items)
}

// A bound queued retry is admitted only while its attempt is the newest. An
// attempt another creator has made but not yet written a status to refuses
// the admission, and the run keeps its status.
func TestEnqueueRetry_RefusesNewerAttemptWithoutStatus(t *testing.T) {
	t.Parallel()
	fixture := newBoundRetryFixture(t)
	ref := ir.NewDAGRunRef(fixture.dag.Name, "bound-run")
	latest, err := fixture.repository.FindAttempt(t.Context(), ref)
	require.NoError(t, err)
	checked, err := latest.ReadStatus(t.Context())
	require.NoError(t, err)
	newer, err := fixture.repository.CreateAttempt(t.Context(), fixture.dag, time.Now(), "bound-run", persis.DAGRunCreateAttemptOptions{Retry: true})
	require.NoError(t, err)
	queueStore := store.NewQueueStore(file.NewCollection(t.TempDir()))
	a := &API{dagRunRepository: fixture.repository, queueStore: queueStore}

	err = a.enqueueRetry(t.Context(), checked, fixture.dag, fixture.latest)

	requireAttemptConflict(t, err, "attempt_superseded", newer.ID())
	unchanged, err := latest.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	require.Equal(t, ir.Failed, unchanged.Status)
	items, err := queueStore.List(t.Context(), fixture.dag.ProcGroup())
	require.NoError(t, err)
	require.Empty(t, items)
}

// A bound retry process that reserved its attempt and then failed did not
// lose to a newer attempt, so the request answers no conflict.
func TestWaitForBoundRetry_ReservedThenFailed(t *testing.T) {
	t.Parallel()
	fixture := newBoundRetryFixture(t)
	_, err := fixture.repository.CreateAttempt(t.Context(), fixture.dag, time.Now(), "bound-run", persis.DAGRunCreateAttemptOptions{
		Retry: true, AttemptID: "reserved", UniqueAttemptID: true, ExpectedLatestAttemptID: fixture.latest,
	})
	require.NoError(t, err)
	done := make(chan error, 1)
	done <- errors.New("exit status 1")
	a := &API{dagRunRepository: fixture.repository}

	err = a.waitForBoundRetry(t.Context(), ir.NewDAGRunRef(fixture.dag.Name, "bound-run"), "reserved", fixture.latest, done)

	require.NoError(t, err)
}

// A bound retry process that failed before it reserved an attempt, with no
// newer attempt to blame, answers its error rather than success.
func TestWaitForBoundRetry_FailedBeforeReserving(t *testing.T) {
	t.Parallel()
	fixture := newBoundRetryFixture(t)
	done := make(chan error, 1)
	done <- errors.New("exit status 1")
	a := &API{dagRunRepository: fixture.repository}

	err := a.waitForBoundRetry(t.Context(), ir.NewDAGRunRef(fixture.dag.Name, "bound-run"), "never-reserved", fixture.latest, done)

	require.ErrorContains(t, err, "exit status 1")
	var apiErr *Error
	require.False(t, errors.As(err, &apiErr))
}
