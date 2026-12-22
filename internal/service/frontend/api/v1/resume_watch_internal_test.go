// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	gatedRoot  = ir.NewDAGRunRef("deploy", "run-1")
	gatedChild = ir.NewDAGRunRef("child", "child-1")
)

// Every action on a gate has a watch when the server resumes the
// run, so the scheduler continues a run whose server dies there. The watch
// goes once the coordinator holds the run. It stays when the resume fails and
// the action remains stored, and goes when the action is rolled back.
func TestGateActionWatch(t *testing.T) {
	t.Parallel()
	approve := func(ctx context.Context, a *API) error {
		_, err := a.ApproveDAGRunStep(ctx, openapiv1.ApproveDAGRunStepRequestObject{Name: gatedRoot.Name, DagRunId: gatedRoot.ID, StepName: "gate"})
		return err
	}
	pushBack := func(ctx context.Context, a *API) error {
		_, err := a.PushBackDAGRunStep(ctx, openapiv1.PushBackDAGRunStepRequestObject{Name: gatedRoot.Name, DagRunId: gatedRoot.ID, StepName: "gate"})
		return err
	}
	approveSub := func(ctx context.Context, a *API) error {
		_, err := a.ApproveSubDAGRunStep(ctx, openapiv1.ApproveSubDAGRunStepRequestObject{Name: gatedRoot.Name, DagRunId: gatedRoot.ID, SubDAGRunId: gatedChild.ID, StepName: "gate"})
		return err
	}
	pushBackSub := func(ctx context.Context, a *API) error {
		_, err := a.PushBackSubDAGRunStep(ctx, openapiv1.PushBackSubDAGRunStepRequestObject{Name: gatedRoot.Name, DagRunId: gatedRoot.ID, SubDAGRunId: gatedChild.ID, StepName: "gate"})
		return err
	}
	rejectSub := func(ctx context.Context, a *API) error {
		_, err := a.RejectSubDAGRunStep(ctx, openapiv1.RejectSubDAGRunStepRequestObject{Name: gatedRoot.Name, DagRunId: gatedRoot.ID, SubDAGRunId: gatedChild.ID, StepName: "gate"})
		return err
	}
	for _, tc := range []struct {
		name      string
		act       func(context.Context, *API) error
		sub       bool
		whenReady bool
		undone    bool
	}{
		{name: "Approve", act: approve, whenReady: true},
		{name: "PushBack", act: pushBack, undone: true},
		{name: "ApproveSub", act: approveSub, sub: true, whenReady: true},
		{name: "PushBackSub", act: pushBackSub, sub: true, undone: true},
		{name: "RejectSub", act: rejectSub, sub: true, whenReady: true},
	} {
		for _, dispatchErr := range []error{nil, errors.New("coordinator unavailable")} {
			name := tc.name + "Resumed"
			if dispatchErr != nil {
				name = tc.name + "Failed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f := newGateFixture(t, tc.sub)
				acted, root := gatedRoot, ir.DAGRunRef{}
				if tc.sub {
					acted, root = gatedChild, gatedRoot
				}
				var during []dagrun.ResumeWatch
				coordinator := &retryCoordinatorRecorder{dispatchErr: dispatchErr, onDispatch: func() { during = f.watches(t) }}
				f.api.coordinatorCli = coordinator

				err := tc.act(t.Context(), f.api)
				if dispatchErr != nil && tc.undone {
					require.ErrorIs(t, err, dispatchErr)
				} else {
					require.NoError(t, err)
				}

				require.Len(t, coordinator.dispatched, 1)
				assert.Equal(t, gatedRoot.ID, coordinator.dispatched[0].DAGRunID, "an action on a sub-run resumes its root")
				require.Len(t, during, 1)
				watch := during[0]
				assert.Equal(t, acted, watch.DAGRun)
				assert.Equal(t, "gate", watch.Step)
				assert.Equal(t, root, watch.Root)
				assert.Equal(t, tc.whenReady, watch.WhenReady)
				assert.NotEmpty(t, watch.AttemptID)
				if dispatchErr != nil && !tc.undone {
					assert.Len(t, f.watches(t), 1)
				} else {
					assert.Empty(t, f.watches(t))
				}
			})
		}
	}
}

// A push-back in a sub-run runs its root too, so it needs the permission to
// run the root's workspace.
func TestPushBackSubDAGRunNeedsRoot(t *testing.T) {
	t.Parallel()
	f := newGateFixture(t, true)
	coordinator := &retryCoordinatorRecorder{}
	f.api.coordinatorCli = coordinator
	f.api.authService = struct{ AuthService }{}
	root, err := f.api.dagRunRepository.FindAttempt(t.Context(), gatedRoot)
	require.NoError(t, err)
	rewriteStatus(t, root, func(status *ir.DAGRunStatus) { status.Labels = []string{"workspace=ops"} })
	sub, err := f.api.dagRunRepository.FindSubAttempt(t.Context(), gatedRoot, gatedChild.ID)
	require.NoError(t, err)
	rewriteStatus(t, sub, func(status *ir.DAGRunStatus) { status.Labels = []string{"workspace=dev"} })
	pushBackAs := func(workspaces ...string) error {
		access := &auth.WorkspaceAccess{}
		for _, name := range workspaces {
			access.Grants = append(access.Grants, auth.WorkspaceGrant{Workspace: name, Role: auth.RoleOperator})
		}
		ctx := auth.WithUser(t.Context(), &auth.User{Username: "alice", Role: auth.RoleViewer, WorkspaceAccess: access})
		_, err := f.api.PushBackSubDAGRunStep(ctx, openapiv1.PushBackSubDAGRunStepRequestObject{
			Name: gatedRoot.Name, DagRunId: gatedRoot.ID, SubDAGRunId: gatedChild.ID, StepName: "gate",
		})
		return err
	}

	require.ErrorIs(t, pushBackAs("dev"), errInsufficientPermissions)
	assert.Empty(t, coordinator.dispatched)
	require.NoError(t, pushBackAs("dev", "ops"))
	assert.Len(t, coordinator.dispatched, 1)
}

// An approval stays stored when the retry on this host exits before it claims
// the run, so its watch stays for the scheduler.
func TestApprovalRetryExitsEarly(t *testing.T) {
	t.Parallel()
	goExecutable, err := exec.LookPath("go")
	require.NoError(t, err)
	f := newGateFixture(t, false)
	// The Go executable rejects "retry" before a Dagu attempt can start.
	f.api.subCmdBuilder = launcher.NewSubCmdBuilder(&config.Config{Paths: config.PathsConfig{Executable: goExecutable}})
	f.api.defaultExecMode = config.ExecutionModeLocal
	processes := launcher.NewProcessRegistry()

	response, err := f.api.ApproveDAGRunStep(launcher.ContextWithProcessRegistry(t.Context(), processes),
		openapiv1.ApproveDAGRunStepRequestObject{Name: gatedRoot.Name, DagRunId: gatedRoot.ID, StepName: "gate"})
	require.NoError(t, err)
	require.IsType(t, &openapiv1.ApproveDAGRunStep200JSONResponse{}, response)
	<-processes.Idle()

	assert.Len(t, f.watches(t), 1)
}

type gateFixture struct {
	api *API
}

// newGateFixture stores a root run that waits on the approval step gate, or,
// with sub, on a sub-run that waits on it.
func newGateFixture(t *testing.T, sub bool) *gateFixture {
	t.Helper()
	repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
		ResumeWatches: store.NewResumeWatchStore(file.NewCollection(t.TempDir())),
	})
	gate := &ir.Node{Step: ir.Step{Name: "gate", Approval: &ir.ApprovalConfig{}}, Status: ir.NodeWaiting}
	if sub {
		writeWaitingRun(t, repository, gatedRoot, ir.DAGRunRef{}, &ir.Node{
			Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: gatedChild.Name}}, Status: ir.NodeWaiting,
			SubRuns: []ir.SubDAGRun{{DAGRunID: gatedChild.ID, DAGName: gatedChild.Name}},
		})
		writeWaitingRun(t, repository, gatedChild, gatedRoot, gate)
	} else {
		writeWaitingRun(t, repository, gatedRoot, ir.DAGRunRef{}, gate)
	}
	cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
	return &gateFixture{api: &API{
		config: cfg, dagRunRepository: repository, procRepository: &manualStepProcRepository{},
		dagRunMgr: runtimepkg.NewManager(repository, nil, cfg), queueStore: store.NewQueueStore(file.NewCollection(t.TempDir())),
		defaultExecMode: config.ExecutionModeDistributed,
	}}
}

// writeWaitingRun stores the waiting run ref with nodes, as a sub-run of root
// unless root is zero.
func writeWaitingRun(t *testing.T, repository *persis.DAGRunRepository, ref, root ir.DAGRunRef, nodes ...*ir.Node) {
	t.Helper()
	dag := &ir.DAG{Name: ref.Name, BaseConfigWorkspace: new("")}
	for _, node := range nodes {
		dag.Steps = append(dag.Steps, node.Step)
	}
	attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	status := ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Root: ref, Status: ir.Waiting,
		FinishedAt: time.Now().Format(time.RFC3339), Nodes: nodes,
	}
	if !root.Zero() {
		status.Root, status.Parent = root, root
	}
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
}

func (f *gateFixture) watches(t *testing.T) []dagrun.ResumeWatch {
	t.Helper()
	watches, err := f.api.dagRunRepository.ResumeWatches().List(t.Context())
	require.NoError(t, err)
	return watches
}
