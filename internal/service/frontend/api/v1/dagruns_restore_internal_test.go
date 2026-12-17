// Copyright The Dagu Authors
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

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestConcurrentRestorationResume(t *testing.T) {
	t.Parallel()
	noWorkers, err := status.New(codes.Unavailable, "no available workers").WithDetails(&errdetails.ErrorInfo{
		Domain: "coordinator.dagu", Reason: "dispatch_no_available_workers",
	})
	require.NoError(t, err)
	for _, tc := range []struct {
		name        string
		dispatchErr error
		rollbackErr error
	}{
		{name: "accepted"},
		{name: "rejected", dispatchErr: errors.New("test dispatch rejected")},
		{name: "no workers", dispatchErr: noWorkers.Err()},
		{name: "missing reply", dispatchErr: status.Error(codes.Unavailable, "connection reset")},
		{name: "rollback unavailable", dispatchErr: errors.New("test dispatch rejected"), rollbackErr: errors.New("test status storage unavailable")},
		{name: "indeterminate", dispatchErr: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestorePathFixture(t, tc.rollbackErr)
			dispatcher := &blockingRestorationDispatcher{
				entered: make(chan *dispatch.DispatchTask, 1),
				result:  make(chan error, 1),
			}
			f.api.coordinatorCli = dispatcher
			audits := &restAuditStore{}
			f.api.auditService = audit.New(audits)
			body := *f.body
			body.Resume = ptrOf(true)
			type outcome struct {
				result api.RestoreStepResponse
				err    error
			}
			done := make(chan outcome, 1)
			ctx := t.Context()
			go func() {
				result, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", &body)
				done <- outcome{result: result, err: err}
			}()
			var task *dispatch.DispatchTask
			select {
			case task = <-dispatcher.entered:
			case result := <-done:
				t.Fatalf("restoration returned before dispatch: %v", result.err)
			case <-time.After(10 * time.Second):
				t.Fatal("restoration did not reach dispatch")
			}
			require.Equal(t, f.root.ID, task.DAGRunID)
			path, err := dagrun.ParseRetryPath(task.RetryPath)
			require.NoError(t, err)
			require.Equal(t, dagrun.RetryLeafRestore, path.Leaf)
			require.Len(t, path.Hops, 2)
			readLeaf := func() *ir.DAGRunStatus {
				status, err := f.leaf.ReadStatusUncached(ctx)
				require.NoError(t, err)
				require.Equal(t, ir.Failed, status.Status)
				require.Equal(t, ir.NodeSucceeded, status.Nodes[0].Status)
				require.True(t, status.RestorationPending)
				return status
			}
			readLeaf()
			replayed, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", &body)
			var apiErr *Error
			require.ErrorAs(t, err, &apiErr)
			require.Equal(t, http.StatusConflict, apiErr.HTTPStatus)
			require.False(t, replayed.Resumed)

			dispatcher.result <- tc.dispatchErr
			first := <-done
			if tc.dispatchErr == nil {
				require.NoError(t, first.err)
				require.True(t, first.result.Resumed)
			} else {
				require.ErrorAs(t, first.err, &apiErr)
				require.Equal(t, http.StatusServiceUnavailable, apiErr.HTTPStatus)
				readLeaf()
				root, err := f.rootAttempt.ReadStatusUncached(ctx)
				require.NoError(t, err)
				details := apiErr.Details
				require.Equal(t, true, details["restorationStored"])
				if tc.rollbackErr != nil || errors.Is(tc.dispatchErr, context.DeadlineExceeded) || tc.name == "missing reply" {
					require.Equal(t, ir.Queued, root.Status)
					require.Equal(t, true, details["resumeUnconfirmed"])
					require.NotContains(t, details, "resumePending")
					require.Len(t, audits.entries, 1)
					return
				}
				require.Equal(t, ir.Failed, root.Status)
				require.Equal(t, true, details["resumePending"])
				require.Len(t, audits.entries, 1)

				dispatcher.result <- nil
				replayed, err = f.api.restoreStep(ctx, f.root, f.leafID, "broken", &body)
				require.NoError(t, err)
				require.True(t, replayed.Resumed)
				require.NotEqual(t, task.PreviousStatus.QueuedAt, (<-dispatcher.entered).PreviousStatus.QueuedAt)
			}
			require.Len(t, audits.entries, 2)
			require.Equal(t, "dag_step_restore", audits.entries[0].Action)
			require.Equal(t, "dag_step_restore_resume", audits.entries[1].Action)
			require.Contains(t, audits.entries[0].Details, "Verified result")
		})
	}
}

func TestRestoreReclaimsInterruptedHandoff(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t, errors.New("frontend lost its store before releasing the handoff"))
	ctx := t.Context()
	f.body.Resume = ptrOf(true)
	var initial *dispatch.DispatchTask
	calls := 0
	dispatcher := &replayDispatcher{dispatch: func(rpc context.Context, task *dispatch.DispatchTask) error {
		calls++
		saved, err := f.rootAttempt.ReadStatusUncached(rpc)
		require.NoError(t, err)
		require.NotNil(t, saved.RestorationReplay)
		require.Equal(t, task.PreviousStatus.QueuedAt, saved.RestorationReplay.QueuedAt)
		require.Equal(t, task.RetryPath, saved.RestorationReplay.RetryPath)
		deadline, ok := rpc.Deadline()
		require.True(t, ok)
		require.Equal(t, deadline.UnixNano(), saved.RestorationReplay.OwnerUntil)
		if initial == nil {
			initial = task
			return context.DeadlineExceeded
		}
		require.Equal(t, initial.PreviousStatus.QueuedAt, task.PreviousStatus.QueuedAt)
		require.Equal(t, initial.RetryPath, task.RetryPath)
		return nil
	}}
	f.api.coordinatorCli = dispatcher
	_, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	var failure *Error
	require.ErrorAs(t, err, &failure)
	require.Equal(t, true, failure.Details["resumeUnconfirmed"])
	require.Equal(t, 1, calls)

	// Another frontend shares only the durable repository, not owner state.
	restarted := &API{
		config: f.api.config, dagRunRepository: f.api.dagRunRepository,
		defaultExecMode: f.api.defaultExecMode, coordinatorCli: dispatcher,
	}
	f.store.rollbackErr = nil
	_, err = restarted.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	require.ErrorAs(t, err, &failure)
	require.Equal(t, http.StatusConflict, failure.HTTPStatus)
	require.Equal(t, 1, calls)
	_, swapped, err := restarted.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, f.root, f.rootAttempt.ID(), ir.Queued,
		func(current *ir.DAGRunStatus) error {
			current.RestorationReplay.OwnerUntil = time.Now().Add(-time.Minute).UnixNano()
			return nil
		}, persis.DAGRunCompareAndSwapOptions{})
	require.NoError(t, err)
	require.True(t, swapped)
	resumed, err := restarted.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	require.NoError(t, err)
	require.True(t, resumed.Resumed)
	require.Equal(t, 2, calls)
	saved, err := f.rootAttempt.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Nil(t, saved.RestorationReplay)
}

func TestRestoreClosesIntakeBeforeDispatch(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t, nil)
	f.body.Resume = ptrOf(true)
	f.api.admission = new(intake.Gate)
	f.store.beforeSwap = func(ref ir.DAGRunRef) {
		if ref == f.root {
			f.api.admission.Close("draining")
		}
	}
	f.api.coordinatorCli = &replayDispatcher{dispatch: func(context.Context, *dispatch.DispatchTask) error {
		t.Fatal("dispatched after intake closed")
		return nil
	}}
	_, err := f.api.restoreStep(t.Context(), f.root, f.leafID, "broken", f.body)
	var failure *Error
	require.ErrorAs(t, err, &failure)
	require.Equal(t, http.StatusServiceUnavailable, failure.HTTPStatus)
	require.Equal(t, true, failure.Details["restorationStored"])
	require.Equal(t, true, failure.Details["resumePending"])
	root, err := f.rootAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	require.Equal(t, ir.Failed, root.Status)
	target, err := f.leaf.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	require.True(t, target.RestorationPending)
}

func TestRestoreReplayUncertainDispatch(t *testing.T) {
	t.Parallel()
	for _, nested := range []bool{false, true} {
		name := "root"
		if nested {
			name = "nested"
		}
		t.Run(name, func(t *testing.T) {
			f := newRestorePathFixture(t, nil)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			// An independently saved restoration must not be able to take
			// over the route of an unconfirmed dispatch.
			_, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, f.root, f.rootAttempt.ID(), ir.Failed,
				func(current *ir.DAGRunStatus) error {
					current.Nodes = append(current.Nodes, &ir.Node{Step: ir.Step{Name: "other"}, Status: ir.NodeFailed})
					return nil
				}, persis.DAGRunCompareAndSwapOptions{})
			require.NoError(t, err)
			require.True(t, swapped)
			other := &api.RestoreStepRequest{AttemptId: f.rootAttempt.ID(), Reason: f.body.Reason}
			_, err = f.api.restoreStep(ctx, f.root, "", "other", other)
			require.NoError(t, err)
			other.Resume = ptrOf(true)
			childID, step := f.leafID, "broken"
			body := *f.body
			if !nested {
				childID, step = "", "call"
				body.AttemptId, body.RootAttemptId = f.rootAttempt.ID(), nil
			}
			body.Resume = ptrOf(true)
			audits := &restAuditStore{}
			f.api.auditService = audit.New(audits)
			var first *dispatch.DispatchTask
			calls := 0
			f.api.coordinatorCli = &replayDispatcher{dispatch: func(rpc context.Context, task *dispatch.DispatchTask) error {
				calls++
				require.LessOrEqual(t, calls, 3)
				deadline, ok := rpc.Deadline()
				require.True(t, ok)
				limit, _ := ctx.Deadline()
				require.False(t, deadline.After(limit))
				if calls == 1 {
					first = task
					return status.Error(codes.Internal, "failed to list workers")
				}
				require.Equal(t, first.RetryPath, task.RetryPath)
				require.Equal(t, first.PreviousStatus.QueuedAt, task.PreviousStatus.QueuedAt)
				require.Equal(t, first.PreviousStatus.AttemptID, task.PreviousStatus.AttemptID)
				if calls == 2 {
					// A refusal to replay does not disprove the first handoff.
					return status.Error(codes.FailedPrecondition, "worker offline")
				}
				// A second client must not dispatch during the replay either.
				_, err := f.api.restoreStep(ctx, f.root, childID, step, &body)
				var conflict *Error
				require.ErrorAs(t, err, &conflict)
				require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
				return nil
			}}
			for range 2 {
				_, err := f.api.restoreStep(ctx, f.root, childID, step, &body)
				var unavailable *Error
				require.ErrorAs(t, err, &unavailable)
				require.Equal(t, http.StatusServiceUnavailable, unavailable.HTTPStatus)
				require.Equal(t, true, unavailable.Details["restorationStored"])
				require.Equal(t, true, unavailable.Details["resumeUnconfirmed"])
				root, err := f.rootAttempt.ReadStatusUncached(ctx)
				require.NoError(t, err)
				require.Equal(t, ir.Queued, root.Status)
				require.Equal(t, first.PreviousStatus.QueuedAt, root.QueuedAt)
				// A configuration change must not publish this direct handoff
				// to the local queue.
				f.api.config.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: f.root.Name, MaxActiveRuns: 1}}}
			}
			_, err = f.api.restoreStep(ctx, f.root, "", "other", other)
			var conflict *Error
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
			result, err := f.api.restoreStep(ctx, f.root, childID, step, &body)
			require.NoError(t, err)
			require.True(t, result.Resumed)
			_, err = f.api.restoreStep(ctx, f.root, childID, step, &body)
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
			require.Equal(t, 3, calls)
			require.Len(t, audits.entries, 2)
			require.Equal(t, "dag_step_restore_resume", audits.entries[1].Action)
		})
	}
}

type replayDispatcher struct {
	stubCoordinatorClient
	dispatch func(context.Context, *dispatch.DispatchTask) error
}

func (d *replayDispatcher) Dispatch(ctx context.Context, req dispatch.DispatchRequest) error {
	return d.dispatch(ctx, req.Task)
}

type blockingRestorationDispatcher struct {
	stubCoordinatorClient
	entered chan *dispatch.DispatchTask
	result  chan error
}

func (d *blockingRestorationDispatcher) Dispatch(ctx context.Context, req dispatch.DispatchRequest) error {
	d.entered <- req.Task
	select {
	case err := <-d.result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestRestoreResumePermissions(t *testing.T) {
	t.Parallel()
	for _, child := range []bool{false, true} {
		f := newRestorePathFixture(t, nil)
		env := newExternalTestEnv(t,
			"allowed runs.update workflow:default/restore_root#root-run",
			"allowed runs.retry workflow:default/restore_root#root-run",
			"save runs.update workflow:default/restore_root#root-run",
			"denied runs.retry workflow:default/restore_root#root-run")
		f.api.externalAuthz = env.api.externalAuthz
		f.api.admission = new(intake.Gate)
		f.api.admission.Close("service draining")
		body := *f.body
		body.Resume = ptrOf(true)
		target, childID, step := f.leaf, f.leafID, "broken"
		if !child {
			target, childID, step = f.rootAttempt, "", "call"
			body.AttemptId, body.RootAttemptId = target.ID(), nil
		}

		_, err := f.api.restoreStep(asSubject("denied"), f.root, childID, step, &body)
		require.ErrorIs(t, err, errExternalDenied)
		_, err = f.api.restoreStep(asSubject("save"), f.root, childID, step, &body)
		require.ErrorIs(t, err, errExternalDenied)
		_, err = f.api.restoreStep(asSubject("allowed"), f.root, childID, step, &body)
		require.ErrorContains(t, err, "service draining")
		before, err := target.ReadStatusUncached(t.Context())
		require.NoError(t, err)
		require.Equal(t, ir.NodeFailed, before.Nodes[0].Status)
		require.Nil(t, before.Nodes[0].Restoration)

		body.Resume = nil
		_, err = f.api.restoreStep(asSubject("denied"), f.root, childID, step, &body)
		require.ErrorIs(t, err, errExternalDenied)
		_, err = f.api.restoreStep(asSubject("save"), f.root, childID, step, &body)
		require.NoError(t, err)
		after, err := target.ReadStatusUncached(t.Context())
		require.NoError(t, err)
		require.NotNil(t, after.Nodes[0].Restoration)
		require.Equal(t, "save", after.Nodes[0].Restoration.ByID)
	}
}

func TestRestoreRequiresAncestorExecute(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t, nil)
	caller := &auth.User{
		ID: "operator-id", Username: "operator", AuthProvider: auth.AuthProviderCloud, Role: auth.RoleAdmin,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
			{Workspace: "root", Role: auth.RoleOperator},
			{Workspace: "leaf", Role: auth.RoleOperator},
			{Workspace: "middle", Role: auth.RoleViewer},
		}},
	}
	ctx := auth.WithUser(asSubject("external"), caller)
	_, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	require.ErrorIs(t, err, errInsufficientPermissions)
	leaf, err := f.leaf.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.NodeFailed, leaf.Nodes[0].Status)
	caller.WorkspaceAccess.Grants[2].Role = auth.RoleOperator
	_, err = f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	require.NoError(t, err)
	leaf, err = f.leaf.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, caller.ID, leaf.Nodes[0].Restoration.ByID)
}

func TestRestoreRechecksAncestorCalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		admission bool
		rootCall  bool
	}{
		{name: "middle before child save"},
		{name: "root before child save", rootCall: true},
		{name: "middle before root admission", admission: true},
		{name: "root before root admission", admission: true, rootCall: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRestorePathFixture(t, nil)
			ctx := t.Context()
			ancestor, childID := f.rootAttempt, ""
			if !tc.rootCall {
				childID = "middle-run"
				var err error
				ancestor, err = f.api.dagRunRepository.FindSubAttempt(ctx, f.root, childID)
				require.NoError(t, err)
			}
			// Complete the ancestor immediately before the store acquires
			// the lock for the child save or root admission.
			f.store.beforeSwap = func(run ir.DAGRunRef) {
				if (run == f.root) != tc.admission {
					return
				}
				f.store.beforeSwap = nil
				body := *f.body
				body.AttemptId = ancestor.ID()
				if tc.rootCall {
					body.RootAttemptId = nil
				}
				_, err := f.api.restoreStep(ctx, f.root, childID, "call", &body)
				require.NoError(t, err)
			}
			body := *f.body
			body.Resume = ptrOf(true)
			_, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", &body)
			var conflict *Error
			require.ErrorAs(t, err, &conflict)
			require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
			root, err := f.rootAttempt.ReadStatusUncached(ctx)
			require.NoError(t, err)
			require.Equal(t, ir.Failed, root.Status)
			saved, err := ancestor.ReadStatusUncached(ctx)
			require.NoError(t, err)
			require.Equal(t, ir.NodeSucceeded, saved.Nodes[0].Status)
			leaf, err := f.leaf.ReadStatusUncached(ctx)
			require.NoError(t, err)
			if tc.admission {
				require.Equal(t, true, conflict.Details["restorationStored"])
				require.Equal(t, ir.NodeSucceeded, leaf.Nodes[0].Status)
			} else {
				require.Equal(t, ir.NodeFailed, leaf.Nodes[0].Status)
			}
		})
	}
}

type restorePathFixture struct {
	api         *API
	store       *restoreRollbackStore
	root        ir.DAGRunRef
	rootAttempt dagrun.Attempt
	leaf        dagrun.Attempt
	leafID      string
	body        *api.RestoreStepRequest
}

func newRestorePathFixture(t *testing.T, rollbackErr error) restorePathFixture {
	t.Helper()
	dir := t.TempDir()
	store := &restoreRollbackStore{DAGRunStore: filedagrun.NewStore(dir), rollbackErr: rollbackErr}
	repo := persis.NewDAGRunRepository(store, filedagrun.NewWorkDirStore(filepath.Join(dir, "work"), dir), persis.DAGRunRepositoryOptions{})
	root := ir.NewDAGRunRef("restore_root", "root-run")
	middle := ir.NewDAGRunRef("restore_middle", "middle-run")
	leaf := ir.NewDAGRunRef("restore_leaf", "leaf-run")
	seed := func(run, parent ir.DAGRunRef, node *ir.Node, workspace string) dagrun.Attempt {
		t.Helper()
		ctx := t.Context()
		dag := &ir.DAG{Name: run.Name, Steps: []ir.Step{node.Step}}
		opts := persis.DAGRunCreateAttemptOptions{}
		if parent.Zero() {
			dag.WorkerSelector = map[string]string{"fixture": "restoration"}
		} else {
			opts.RootDAGRun = root
		}
		attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), run.ID, opts)
		require.NoError(t, err)
		require.NoError(t, attempt.Open(ctx))
		require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
			Name: run.Name, DAGRunID: run.ID, Root: root, Parent: parent, AttemptID: attempt.ID(),
			Status: ir.Failed, FinishedAt: time.Now().UTC().Format(time.RFC3339Nano),
			Nodes: []*ir.Node{node}, Labels: []string{"workspace=" + workspace},
		}))
		require.NoError(t, attempt.Close(ctx))
		return attempt
	}
	call := func(child ir.DAGRunRef) *ir.Node {
		return &ir.Node{
			Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: child.Name}}, Status: ir.NodeFailed,
			SubRuns: []ir.SubDAGRun{{DAGRunID: child.ID, DAGName: child.Name}},
		}
	}
	rootAttempt := seed(root, ir.DAGRunRef{}, call(middle), "root")
	seed(middle, root, call(leaf), "middle")
	leafAttempt := seed(leaf, middle, &ir.Node{Step: ir.Step{Name: "broken"}, Status: ir.NodeFailed}, "leaf")
	return restorePathFixture{
		api: &API{
			config:           &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}},
			dagRunRepository: repo, defaultExecMode: config.ExecutionModeLocal,
		},
		store: store, root: root, rootAttempt: rootAttempt, leaf: leafAttempt, leafID: leaf.ID,
		body: &api.RestoreStepRequest{AttemptId: leafAttempt.ID(), RootAttemptId: ptrOf(rootAttempt.ID()), Reason: "Verified result"},
	}
}

type restoreRollbackStore struct {
	persis.DAGRunStore
	rollbackErr error
	beforeSwap  func(ir.DAGRunRef)
}

func (s restoreRollbackStore) CompareAndSwapLatestAttemptStatus(ctx context.Context, req persis.DAGRunCompareAndSwapStatusRequest) (*ir.DAGRunStatus, bool, error) {
	if s.beforeSwap != nil {
		s.beforeSwap(req.DAGRun)
	}
	if s.rollbackErr != nil && req.ExpectedStatus == ir.Queued {
		return nil, false, s.rollbackErr
	}
	return s.DAGRunStore.CompareAndSwapLatestAttemptStatus(ctx, req)
}

func TestRestoredRunOutputsPreserveRecordedMask(t *testing.T) {
	t.Parallel()
	recorded := &ir.DAGRunOutputs{
		Metadata: ir.OutputsMetadata{AttemptID: "stored", Status: "failed"},
		Outputs:  map[string]string{"value": "***", "different": "failed-value", "historical": "***"},
	}
	node := func(name, value string, restoration *ir.StepRestoration) *ir.Node {
		return &ir.Node{
			Step: ir.Step{Output: name}, Status: ir.NodeSucceeded,
			OutputValue: ptrOf(value), Restoration: restoration,
		}
	}
	restoration := &ir.StepRestoration{AttemptID: "stored"}
	status := &ir.DAGRunStatus{AttemptID: "stored", RestorationPending: true, Nodes: []*ir.Node{
		node("VALUE", "replacement replaced by later node", restoration),
		node("VALUE", "original unmasked checkpoint", nil),
		node("DIFFERENT", "replacement", restoration),
		node("HISTORICAL", "old unmasked replacement", &ir.StepRestoration{
			AttemptID: "stored", Checkpoint: &ir.RestorationCheckpoint{FinishedAt: "previous-round"},
		}),
	}}
	updated := withRestoredRunOutputs(recorded, status)
	require.Equal(t, recorded.Metadata, updated.Metadata)
	require.Equal(t, map[string]string{"value": "***", "different": "replacement", "historical": "***"}, updated.Outputs)
	require.Equal(t, "failed-value", recorded.Outputs["different"])
}

func TestRestoreReplayAfterSameAttemptFails(t *testing.T) {
	t.Parallel()
	for _, nested := range []bool{false, true} {
		name := "root"
		if nested {
			name = "nested"
		}
		t.Run(name, func(t *testing.T) {
			f := newRestorePathFixture(t, nil)
			ctx := t.Context()
			checkpoint, err := f.rootAttempt.ReadStatusUncached(ctx)
			require.NoError(t, err)
			body := *f.body
			childID := f.leafID
			if !nested {
				childID = ""
				body.AttemptId, body.RootAttemptId = checkpoint.AttemptID, nil
				_, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, f.root, checkpoint.AttemptID, ir.Failed,
					func(current *ir.DAGRunStatus) error {
						current.Nodes = append(current.Nodes, &ir.Node{Step: ir.Step{Name: "broken"}, Status: ir.NodeFailed})
						return nil
					}, persis.DAGRunCompareAndSwapOptions{})
				require.NoError(t, err)
				require.True(t, swapped)
			}
			body.Resume = ptrOf(true)
			dispatcher := &blockingRestorationDispatcher{entered: make(chan *dispatch.DispatchTask, 2), result: make(chan error, 2)}
			dispatcher.result <- nil
			dispatcher.result <- nil
			f.api.coordinatorCli = dispatcher

			audits := &restorationAuditBarrier{paused: make(chan struct{}), proceed: make(chan struct{})}
			f.api.auditService = audit.New(audits)
			completed := make(chan error, 1)
			go func() {
				_, err := f.api.restoreStep(ctx, f.root, childID, "broken", &body)
				completed <- err
			}()
			defer close(audits.proceed)
			select {
			case <-audits.paused:
			case err := <-completed:
				t.Fatalf("first restoration stopped before audit: %v", err)
			case <-time.After(10 * time.Second):
				t.Fatal("first restoration did not reach audit")
			}
			second, err := f.api.restoreStep(ctx, f.root, childID, "broken", &body)
			require.NoError(t, err)
			require.True(t, second.Resumed)

			// A worker finishes a new execution under the same attempt ID.
			_, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, f.root, checkpoint.AttemptID, ir.Queued,
				func(current *ir.DAGRunStatus) error {
					current.Status = ir.Failed
					current.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
					current.RestorationClaimDigest = "next-fixture-claim"
					current.RestorationPending = false
					return nil
				}, persis.DAGRunCompareAndSwapOptions{})
			require.NoError(t, err)
			require.True(t, swapped)
			audits.proceed <- struct{}{}
			select {
			case err := <-completed:
				var conflict *Error
				require.ErrorAs(t, err, &conflict)
				require.Equal(t, http.StatusConflict, conflict.HTTPStatus)
			case <-time.After(10 * time.Second):
				t.Fatal("first restoration did not return")
			}
			require.Len(t, dispatcher.entered, 1)
			require.Len(t, audits.entries, 2)
			require.Equal(t, "dag_step_restore", audits.entries[0].Action)
			require.Equal(t, "dag_step_restore_resume", audits.entries[1].Action)
		})
	}
}

type restorationAuditBarrier struct {
	restAuditStore
	paused  chan struct{}
	proceed chan struct{}
}

func (s *restorationAuditBarrier) Append(ctx context.Context, entry *audit.Entry) error {
	err := s.restAuditStore.Append(ctx, entry)
	if entry.Action == "dag_step_restore" {
		close(s.paused)
		select {
		case <-s.proceed:
		case <-ctx.Done():
		}
	}
	return err
}

func TestRestoreRejectsProfileSecrets(t *testing.T) {
	t.Parallel()
	for _, where := range []string{"leaf", "ancestor", "root", "shadowed default", "default variables"} {
		t.Run(where, func(t *testing.T) {
			f := newRestorePathFixture(t, nil)
			ctx := t.Context()
			attempt, opts := f.leaf, persis.DAGRunCompareAndSwapOptions{RootDAGRun: f.root}
			switch where {
			case "root":
				attempt, opts = f.rootAttempt, persis.DAGRunCompareAndSwapOptions{}
			case "ancestor":
				var err error
				attempt, err = f.api.dagRunRepository.FindSubAttempt(ctx, f.root, "middle-run")
				require.NoError(t, err)
			}
			status, err := attempt.ReadStatusUncached(ctx)
			require.NoError(t, err)
			_, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, status.DAGRun(), status.AttemptID, status.Status,
				func(current *ir.DAGRunStatus) error {
					switch where {
					case "shadowed default":
						current.ProfileName = "selected-fixture"
						current.ProfileResolvedAt = "resolved"
						current.ProfileEntries = []ir.RuntimeProfileEntry{{Key: "EXAMPLE", Kind: "variable"}}
					case "default variables":
						current.ProfileResolvedAt = "resolved"
						current.ProfileEntries = []ir.RuntimeProfileEntry{{Key: "EXAMPLE", Kind: "variable"}}
					default:
						current.ProfileEntries = []ir.RuntimeProfileEntry{{Key: "EXAMPLE", Kind: "secret"}}
					}
					return nil
				}, opts)
			require.NoError(t, err)
			require.True(t, swapped)
			leaf, err := f.leaf.ReadStatusUncached(ctx)
			require.NoError(t, err)
			_, swapped, err = f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, leaf.DAGRun(), leaf.AttemptID, leaf.Status,
				func(current *ir.DAGRunStatus) error {
					current.Nodes[0].Step.Output = "RESULT"
					return nil
				}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: f.root})
			require.NoError(t, err)
			require.True(t, swapped)
			f.body.Outputs = ptrOf(map[string]string{"RESULT": "synthetic-profile-fixture"})
			_, err = f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
			if where == "default variables" {
				require.NoError(t, err)
				persisted, err := f.leaf.ReadStatusUncached(ctx)
				require.NoError(t, err)
				require.Equal(t, ir.NodeSucceeded, persisted.Nodes[0].Status)
				return
			}
			var rejected *Error
			require.ErrorAs(t, err, &rejected)
			require.Equal(t, http.StatusBadRequest, rejected.HTTPStatus)
			require.Contains(t, rejected.Message, "secret masking rules")
			persisted, err := f.leaf.ReadStatusUncached(ctx)
			require.NoError(t, err)
			require.Nil(t, persisted.Nodes[0].OutputValue)
			require.Equal(t, ir.NodeFailed, persisted.Nodes[0].Status)
		})
	}
}

func TestReadWorkerOutputsForCurrentExecution(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newRestorePathFixture(t, nil)
	update := func(queued string, expected *bool) *ir.DAGRunStatus {
		t.Helper()
		saved, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, f.root, f.rootAttempt.ID(), ir.Failed,
			func(current *ir.DAGRunStatus) error {
				current.QueuedAt = queued
				current.WorkerID = "worker"
				current.WorkerHasOutputs = expected
				current.RestorationPending = true
				checkpoint := current.RestorationCheckpoint()
				current.Nodes = []*ir.Node{{
					Status: ir.NodeSucceeded, Step: ir.Step{Name: "step", Output: "RESTORED"}, OutputValue: ptrOf("replacement"),
					Restoration: &ir.StepRestoration{AttemptID: current.AttemptID, Checkpoint: &checkpoint},
				}}
				return nil
			}, persis.DAGRunCompareAndSwapOptions{})
		require.NoError(t, err)
		require.True(t, swapped)
		return saved
	}
	older := update("previous", nil)
	current := update("next", ptrOf(true))
	outputs, err := readAttemptOutputs(ctx, f.rootAttempt, older)
	require.Nil(t, outputs)
	require.ErrorContains(t, err, "attempt changed")
	checkRecovery := func() {
		t.Helper()
		recovered, err := readAttemptOutputs(ctx, f.rootAttempt, current)
		require.NoError(t, err)
		require.Equal(t, current.QueuedAt, recovered.Metadata.QueuedAt)
		require.Equal(t, map[string]string{"restored": "replacement"}, recovered.Outputs)
	}
	checkRecovery()
	dir := f.rootAttempt.(interface{ Dir() string }).Dir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, filedagrun.OutputsFile), []byte(`{"outputs":`), 0o600))
	checkRecovery()
	recorded := &ir.DAGRunOutputs{
		Metadata: ir.OutputsMetadata{
			DAGRunID: f.root.ID, DAGName: f.root.Name, AttemptID: current.AttemptID,
			CompletedAt: current.FinishedAt, QueuedAt: older.QueuedAt,
		},
		Outputs: map[string]string{"ordinary": "***"},
	}
	require.NoError(t, f.rootAttempt.WriteOutputs(ctx, recorded))
	checkRecovery()
	recorded.Metadata.QueuedAt, recorded.Metadata.CompletedAt = current.QueuedAt, "prior-finish"
	require.NoError(t, f.rootAttempt.WriteOutputs(ctx, recorded))
	checkRecovery()
	legacy := update("next", nil)
	_, err = readAttemptOutputs(ctx, f.rootAttempt, legacy)
	require.ErrorIs(t, err, ErrRunOutputsPending)
	current = update("next", ptrOf(true))
	recorded.Metadata.CompletedAt = current.FinishedAt
	require.NoError(t, f.rootAttempt.WriteOutputs(ctx, recorded))
	outputs, err = readAttemptOutputs(ctx, f.rootAttempt, current)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"ordinary": "***", "restored": "replacement"}, outputs.Outputs)
	empty := update("empty", new(false))
	outputs, err = readAttemptOutputs(ctx, f.rootAttempt, empty)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"restored": "replacement"}, outputs.Outputs)
}

func TestReadDistributedChildOutputs(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t, nil)
	ctx := t.Context()
	status, err := f.leaf.ReadStatusUncached(ctx)
	require.NoError(t, err)
	original, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, status.DAGRun(), status.AttemptID, status.Status,
		func(current *ir.DAGRunStatus) error {
			current.AttemptID = "logical-worker-attempt"
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: f.root})
	require.NoError(t, err)
	require.True(t, swapped)
	require.NotEqual(t, f.leaf.ID(), original.AttemptID)
	require.NoError(t, f.leaf.WriteOutputs(ctx, &ir.DAGRunOutputs{
		Metadata: ir.OutputsMetadata{DAGRunID: f.leafID, DAGName: original.Name, AttemptID: original.AttemptID},
		Outputs:  map[string]string{"sample": "expected"},
	}))
	outputs, err := readAttemptOutputs(ctx, f.leaf, original)
	require.NoError(t, err)
	require.Equal(t, "expected", outputs.Outputs["sample"])
	_, swapped, err = f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, original.DAGRun(), original.AttemptID, original.Status,
		func(current *ir.DAGRunStatus) error {
			current.QueuedAt = time.Now().UTC().Format(time.RFC3339Nano)
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: f.root})
	require.NoError(t, err)
	require.True(t, swapped)
	outputs, err = readAttemptOutputs(ctx, f.leaf, original)
	require.ErrorContains(t, err, "attempt changed")
	require.Nil(t, outputs)
}
