// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/intake"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/stretchr/testify/require"
)

func TestRestoreRefusesWorker(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t)
	ctx := t.Context()
	_, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, f.root, f.rootAttempt.ID(), ir.Failed,
		func(s *ir.DAGRunStatus) error {
			s.WorkerID = "worker-1"
			return nil
		}, persis.DAGRunCompareAndSwapOptions{})
	require.NoError(t, err)
	require.True(t, swapped)
	_, err = f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	require.ErrorContains(t, err, "Only local")
	leaf, err := f.leaf.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.Equal(t, ir.NodeFailed, leaf.Nodes[0].Status)
}

func TestRestoreResumePermissions(t *testing.T) {
	t.Parallel()
	for _, child := range []bool{false, true} {
		f := newRestorePathFixture(t)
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
	f := newRestorePathFixture(t)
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
			f := newRestorePathFixture(t)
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

func newRestorePathFixture(t *testing.T) restorePathFixture {
	t.Helper()
	dir := t.TempDir()
	store := &restoreRollbackStore{DAGRunStore: filedagrun.NewStore(dir)}
	repo := persis.NewDAGRunRepository(store, filedagrun.NewWorkDirStore(filepath.Join(dir, "work"), dir), persis.DAGRunRepositoryOptions{})
	root := ir.NewDAGRunRef("restore_root", "root-run")
	middle := ir.NewDAGRunRef("restore_middle", "middle-run")
	leaf := ir.NewDAGRunRef("restore_leaf", "leaf-run")
	seed := func(run, parent ir.DAGRunRef, node *ir.Node, workspace string) dagrun.Attempt {
		t.Helper()
		ctx := t.Context()
		dag := &ir.DAG{Name: run.Name, Steps: []ir.Step{node.Step}}
		opts := persis.DAGRunCreateAttemptOptions{}
		if !parent.Zero() {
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
	beforeSwap func(ir.DAGRunRef)
}

func (s restoreRollbackStore) CompareAndSwapLatestAttemptStatus(ctx context.Context, req persis.DAGRunCompareAndSwapStatusRequest) (*ir.DAGRunStatus, bool, error) {
	if s.beforeSwap != nil {
		s.beforeSwap(req.DAGRun)
	}
	return s.DAGRunStore.CompareAndSwapLatestAttemptStatus(ctx, req)
}

func TestRestoredRunOutputsAfterResume(t *testing.T) {
	t.Parallel()
	f := newRestorePathFixture(t)
	ctx := t.Context()
	_, err := f.api.restoreStep(ctx, f.root, f.leafID, "broken", f.body)
	require.NoError(t, err)
	saved, err := f.leaf.ReadStatusUncached(ctx)
	require.NoError(t, err)
	require.True(t, saved.RestorationPending)

	// A local resume can publish new outputs in the same attempt directory.
	_, swapped, err := f.api.dagRunRepository.CompareAndSwapLatestAttemptStatus(ctx, saved.DAGRun(), saved.AttemptID, saved.Status,
		func(current *ir.DAGRunStatus) error {
			current.RestorationPending = false
			current.QueuedAt = time.Now().UTC().Format(time.RFC3339Nano)
			return nil
		}, persis.DAGRunCompareAndSwapOptions{RootDAGRun: f.root})
	require.NoError(t, err)
	require.True(t, swapped)
	require.NoError(t, f.leaf.WriteOutputs(ctx, &ir.DAGRunOutputs{
		Metadata: ir.OutputsMetadata{DAGRunID: f.leafID, AttemptID: saved.AttemptID},
		Outputs:  map[string]string{"result": "new execution"},
	}))
	outputs, err := readAttemptOutputs(ctx, f.leaf, saved)
	require.ErrorContains(t, err, "checkpoint changed")
	require.Nil(t, outputs)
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
			AttemptID: "previous",
		}),
	}}
	updated := withRestoredRunOutputs(recorded, status)
	require.Equal(t, recorded.Metadata, updated.Metadata)
	require.Equal(t, map[string]string{"value": "***", "different": "replacement", "historical": "***"}, updated.Outputs)
	require.Equal(t, "failed-value", recorded.Outputs["different"])
}

func TestRestoreRejectsProfileSecrets(t *testing.T) {
	t.Parallel()
	for _, where := range []string{"leaf", "ancestor", "root", "shadowed default", "default variables"} {
		t.Run(where, func(t *testing.T) {
			f := newRestorePathFixture(t)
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
