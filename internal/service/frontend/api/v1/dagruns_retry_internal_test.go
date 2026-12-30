// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/agentsession/host"
	"github.com/dagucloud/dagu/v3/internal/audit"
	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/sock"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/computerhost"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/dispatch"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/launcher"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/pathresume"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/proto/convert"
	runtimepkg "github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/service/coordinator"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

type retryCoordinatorRecorder struct {
	stubCoordinatorClient
	dispatched  []*dispatch.DispatchTask
	dispatchErr error
	// onDispatch, when set, runs while a dispatch is under way.
	onDispatch func()
}

var _ coordinator.Client = (*retryCoordinatorRecorder)(nil)

func (c *retryCoordinatorRecorder) Dispatch(_ context.Context, req dispatch.DispatchRequest) error {
	c.dispatched = append(c.dispatched, req.Task)
	if c.onDispatch != nil {
		c.onDispatch()
	}
	return c.dispatchErr
}

// A worker's run of a DAG file behind links has no other source for the entry
// that names it.
func TestDispatchStartSendsIdentityFile(t *testing.T) {
	t.Parallel()
	recorder := &retryCoordinatorRecorder{dispatchErr: errors.New("coordinator unavailable")}
	a := &API{config: &config.Config{}, coordinatorCli: recorder}
	dag := &ir.DAG{Name: "etl", SourceFile: "/dags/..data-v1/etl.yaml", IdentityFile: "/dags/etl.yaml"}
	require.ErrorIs(t, a.dispatchStartToCoordinator(t.Context(), dag, startDAGRunOptions{dagRunID: "run-1"}, "", 0), recorder.dispatchErr)

	require.Len(t, recorder.dispatched, 1)
	wire, err := convert.DispatchTaskToProto(recorder.dispatched[0])
	require.NoError(t, err)
	task, err := convert.ProtoToDispatchTask(wire)
	require.NoError(t, err)
	assert.Equal(t, dag.SourceFile, task.SourceFile)
	assert.Equal(t, dag.IdentityFile, task.IdentityFile)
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

	require.NoError(t, a.resumeSubDAGRunAlone(t.Context(), fixture.root, fixture.childID))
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

	err := a.resumeSubDAGRunAlone(t.Context(), fixture.root, fixture.childID)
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

	require.Error(t, a.resumeSubDAGRunAlone(t.Context(), fixture.root, fixture.childID))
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

			err := a.resumeSubDAGRunAlone(t.Context(), root, status.DAGRunID)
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

// A child of a waiting root resumes through a step retry of the root's call
// step, so a worker continues the child inside the root run.
func TestResumeSubDAGRunDispatchesRootPath(t *testing.T) {
	t.Parallel()
	fixture := newStoredWaitingCallFixture(t)
	recorder := &retryCoordinatorRecorder{}
	a := &API{
		dagRunRepository: fixture.repository,
		config:           &config.Config{},
		coordinatorCli:   recorder,
		defaultExecMode:  config.ExecutionModeLocal,
	}

	require.NoError(t, a.resumeSubDAGRun(t.Context(), fixture.root, fixture.root, fixture.childID, "gate"))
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
func TestResumeSubDAGRunTargetsSessionOwner(t *testing.T) {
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

			require.NoError(t, a.resumeSubDAGRun(t.Context(), fixture.root, fixture.root, fixture.childID, "gate"))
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

func TestResumeSubDAGRunDispatchFailureRollsBackPath(t *testing.T) {
	t.Parallel()
	fixture := newStoredWaitingCallFixture(t)
	dispatchErr := errors.New("coordinator unavailable")
	a := &API{
		dagRunRepository: fixture.repository,
		config:           &config.Config{},
		coordinatorCli:   &retryCoordinatorRecorder{dispatchErr: dispatchErr},
		defaultExecMode:  config.ExecutionModeLocal,
	}

	err := a.resumeSubDAGRun(t.Context(), fixture.root, fixture.root, fixture.childID, "gate")
	require.ErrorIs(t, err, dispatchErr)
	root, err := fixture.rootAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, root.Status)
	child, err := fixture.childAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, child.Status)
	assert.False(t, child.Resume)
}

// A root that runs takes no child back along its path: the resume is refused
// with nothing changed.
func TestResumeSubDAGRunOfRunningRoot(t *testing.T) {
	t.Parallel()
	fixture := newStoredWaitingCallFixture(t)
	rewriteStatus(t, fixture.rootAttempt, func(status *ir.DAGRunStatus) { status.Status = ir.Running })
	recorder := &retryCoordinatorRecorder{}
	a := &API{
		dagRunRepository: fixture.repository,
		config:           &config.Config{},
		coordinatorCli:   recorder,
		defaultExecMode:  config.ExecutionModeDistributed,
	}

	err := a.resumeSubDAGRun(t.Context(), fixture.root, fixture.root, fixture.childID, "gate")
	require.ErrorIs(t, err, pathresume.ErrRootNotWaiting)
	assert.Empty(t, recorder.dispatched)
	child, err := fixture.childAttempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, child.Status)
}

// A session of a child resumes the root, which takes the outcome of the child.
// It is refused while the root runs a call that repeats, which changes no child,
// except that a root about to wait on the child gets a moment to. A child whose root
// has ended resumes alone. All of it holds for a child on a worker too. A step
// that has ended restarts only once neither its run nor the root runs.
func TestAgentRestartInChildOfBusyRoot(t *testing.T) {
	t.Parallel()
	const rootRun, childRun = "root-run", "child-run"
	for name, tc := range map[string]struct {
		root      ir.Status
		child     ir.Status // Of a child whose step has ended.
		workerID  string
		childEnds time.Duration // How long ago the child started to wait.
		rootWaits bool          // The root starts to wait during the restart.
		resumed   string        // The DAG-run that resumes, or "" when refused.
		refusal   string
	}{
		"RootRuns":              {root: ir.Running, childEnds: time.Hour},
		"RootOfDispatchedChild": {root: ir.Running, childEnds: time.Hour, workerID: "worker-1"},
		"RootAboutToWait":       {root: ir.Running, workerID: "worker-1", rootWaits: true, resumed: rootRun},
		"RootHasEnded":          {root: ir.Failed, resumed: childRun},
		"EndedStepRootRuns":     {root: ir.Running, child: ir.Failed, childEnds: time.Hour, refusal: "The root DAG-run is still working"},
		"EndedStepRunRuns":      {root: ir.Running, child: ir.Running, refusal: "DAG-run is still running"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newStoredWaitingCallFixture(t)
			rewriteStatus(t, fixture.rootAttempt, func(status *ir.DAGRunStatus) {
				status.Status = tc.root
				status.Nodes[0].Step.RepeatPolicy.RepeatMode = ir.RepeatModeUntil
			})
			rewriteStatus(t, fixture.childAttempt, func(status *ir.DAGRunStatus) {
				status.FinishedAt = time.Now().Add(-tc.childEnds).Format(time.RFC3339Nano)
				status.WorkerID = tc.workerID
				status.Nodes[0].Status = ir.NodeWaiting
				status.Nodes[0].AgentSession = &ir.AgentSession{
					Provider: computerhost.AgentProvider, Generation: 1, State: ir.AgentSessionWaiting,
				}
				if tc.child != ir.NotStarted {
					status.Status, status.Nodes[0].Status = tc.child, ir.NodeFailed
				}
			})
			before, err := fixture.childAttempt.ReadStatusUncached(t.Context())
			require.NoError(t, err)
			recorder := &retryCoordinatorRecorder{}
			cfg := &config.Config{}
			a := &API{
				dagRunRepository: fixture.repository,
				procRepository:   &manualStepProcRepository{},
				dagRunMgr:        runtimepkg.NewManager(fixture.repository, nil, cfg),
				config:           cfg,
				coordinatorCli:   recorder,
				defaultExecMode:  config.ExecutionModeDistributed,
			}
			var parked sync.WaitGroup
			if tc.rootWaits {
				parked.Go(func() {
					time.Sleep(200 * time.Millisecond)
					rewriteStatus(t, fixture.rootAttempt, func(status *ir.DAGRunStatus) { status.Status = ir.Waiting })
				})
			}

			_, err = a.restartAgentSession(t.Context(), fixture.root, fixture.childID, "gate")
			parked.Wait()

			if tc.resumed == "" {
				var apiErr *Error
				require.ErrorAs(t, err, &apiErr)
				assert.Equal(t, http.StatusConflict, apiErr.HTTPStatus)
				assert.Contains(t, apiErr.Message, tc.refusal)
				assert.Empty(t, recorder.dispatched)
				child, err := fixture.childAttempt.ReadStatusUncached(t.Context())
				require.NoError(t, err)
				assert.Equal(t, before.Status, child.Status)
				assert.Equal(t, before.Nodes[0].Status, child.Nodes[0].Status)
				assert.Equal(t, 1, child.Nodes[0].AgentSession.Generation)
				return
			}
			require.NoError(t, err)
			require.Len(t, recorder.dispatched, 1)
			assert.Equal(t, tc.resumed, recorder.dispatched[0].DAGRunID)
		})
	}
}

// An answer looks up the session of a step under the run that holds the step:
// the root, a parallel child whose sibling runs the same step, or a child of
// a child. A session that is gone refuses the answer and is marked unavailable
// in that run alone, unless a running run owns the status. The session of a worker
// is not looked up on this host, and is gone with the worker.
func TestAgentAnswerFindsSessionOfRun(t *testing.T) {
	t.Parallel()
	const step = "login"
	root := ir.NewDAGRunRef("root", "root-1")
	child, sibling, nested := ir.NewDAGRunRef("child", "child-1"), ir.NewDAGRunRef("child", "child-2"), ir.NewDAGRunRef("nested", "nested-1")
	runs := []ir.DAGRunRef{root, child, sibling, nested}
	call := func(children ...ir.DAGRunRef) *ir.Node {
		node := &ir.Node{Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: children[0].Name}}, Status: ir.NodeWaiting}
		for _, ref := range children {
			node.SubRuns = append(node.SubRuns, ir.SubDAGRun{DAGRunID: ref.ID, DAGName: ref.Name})
		}
		return node
	}
	keepsNone := func(ir.DAGRunRef) bool { return false }
	devtools := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"webSocketDebuggerUrl":"ws://127.0.0.1/devtools/browser/x"}`)
	}))
	t.Cleanup(devtools.Close)
	keepSession := func(t *testing.T, dataDir, provider string, ref ir.DAGRunRef) {
		t.Helper()
		deadline := time.Now().Add(time.Hour)
		if provider == browserhost.AgentProvider {
			require.NoError(t, browserhost.NewStore(filepath.Join(dataDir, browserhost.DataDirName)).Save(browserhost.Record{
				ID:      browserhost.StepKey(host.Run{DAGName: ref.Name, DAGRunID: ref.ID}, "", step).ID,
				DAGName: ref.Name, DAGRunID: ref.ID, StepName: step, State: browserhost.StateDetached, Deadline: deadline, CDPURL: devtools.URL,
			}))
			return
		}
		require.NoError(t, computerhost.NewStore(filepath.Join(dataDir, computerhost.DataDirName)).Save(computerhost.Record{
			DAGName: ref.Name, DAGRunID: ref.ID, StepName: step, Deadline: deadline,
		}))
	}

	for _, provider := range []string{browserhost.AgentProvider, computerhost.AgentProvider} {
		for name, answered := range map[string]ir.DAGRunRef{"Root": root, "ParallelChild": child, "NestedChild": nested} {
			for _, tc := range []struct {
				session string
				owner   string
				// keeps reports whether this host keeps the session of ref.
				keeps       func(ref ir.DAGRunRef) bool
				dispatchErr error
				rootRuns    bool
				gone        bool
			}{
				{session: "Open", keeps: func(ref ir.DAGRunRef) bool { return ref == answered }},
				{session: "Gone", keeps: func(ref ir.DAGRunRef) bool { return ref != answered }, gone: true},
				{session: "GoneWhileRootRuns", keeps: keepsNone, rootRuns: true, gone: true},
				{session: "OnWorker", owner: "worker-1", keeps: keepsNone},
				{session: "OnLostWorker", owner: "worker-2", keeps: keepsNone, gone: true},
				{session: "OnWorkerThatRefuses", owner: "worker-1", keeps: keepsNone, dispatchErr: grpcstatus.Error(codes.FailedPrecondition, "no worker"), gone: true},
			} {
				t.Run(provider+"/"+name+"/"+tc.session, func(t *testing.T) {
					t.Parallel()
					repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{})
					login := func() *ir.Node {
						return &ir.Node{Step: ir.Step{Name: step}, Status: ir.NodeWaiting, AgentSession: &ir.AgentSession{
							Provider: provider, OwnerWorkerID: tc.owner, Generation: 1, State: ir.AgentSessionWaiting,
							Interactions: []ir.AgentInteraction{{
								ID: "ask-1", Kind: ir.AgentInteractionQuestion, Status: ir.AgentInteractionPending,
								Questions: []ir.AgentQuestion{{Question: "Code?", Custom: true}},
							}},
						}}
					}
					writeWaitingRun(t, repository, root, ir.DAGRunRef{}, login(), call(child, sibling))
					writeWaitingRun(t, repository, child, root, login())
					writeWaitingRun(t, repository, sibling, root, login(), call(nested))
					writeWaitingRun(t, repository, nested, root, login())
					nestedAttempt, err := repository.FindSubAttempt(t.Context(), root, nested.ID)
					require.NoError(t, err)
					rewriteStatus(t, nestedAttempt, func(status *ir.DAGRunStatus) { status.Parent = sibling })
					if tc.rootRuns {
						rootAttempt, err := repository.FindAttempt(t.Context(), root)
						require.NoError(t, err)
						rewriteStatus(t, rootAttempt, func(status *ir.DAGRunStatus) { status.Status = ir.Running })
					}
					cfg := &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}}
					for _, ref := range runs {
						if tc.keeps(ref) {
							keepSession(t, cfg.Paths.DataDir, provider, ref)
						}
					}
					heartbeats := store.NewWorkerHeartbeatStore(file.NewCollection(t.TempDir()))
					require.NoError(t, heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
						WorkerID: "worker-1", LastHeartbeatAt: time.Now().UnixMilli(),
					}))
					recorder := &retryCoordinatorRecorder{dispatchErr: tc.dispatchErr}
					a := &API{
						dagRunRepository: repository, procRepository: &manualStepProcRepository{},
						dagRunMgr: runtimepkg.NewManager(repository, nil, cfg), config: cfg, coordinatorCli: recorder,
						workerHeartbeatStore: heartbeats, defaultExecMode: config.ExecutionModeDistributed,
					}
					sessionOf := func(ref ir.DAGRunRef) *ir.AgentSession {
						attempt, err := repository.FindAttempt(t.Context(), root)
						if ref != root {
							attempt, err = repository.FindSubAttempt(t.Context(), root, ref.ID)
						}
						require.NoError(t, err)
						status, err := attempt.ReadStatusUncached(t.Context())
						require.NoError(t, err)
						node, err := status.NodeByName(step)
						require.NoError(t, err)
						return node.AgentSession
					}
					subRunID := ""
					if answered != root {
						subRunID = answered.ID
					}

					answers := [][]string{{"123456"}}
					response, err := a.respondAgentInteraction(t.Context(), root, subRunID, step, "ask-1", &openapiv1.AgentInteractionResponseRequest{Answers: &answers})

					if tc.gone {
						require.Error(t, err)
						assert.Equal(t, agentSessionActionConflict, classifyAgentSessionAction(err))
						if tc.dispatchErr == nil {
							assert.Empty(t, recorder.dispatched)
						}
						for _, ref := range runs {
							want := ir.AgentSessionWaiting
							if ref == answered && !tc.rootRuns {
								want = ir.AgentSessionUnavailable
							}
							assert.Equal(t, want, sessionOf(ref).State, ref.ID)
						}
						return
					}
					require.NoError(t, err)
					assert.True(t, response.Resumed)
					assert.Equal(t, answers, sessionOf(answered).Interactions[0].Answers)
					require.Len(t, recorder.dispatched, 1)
					assert.Equal(t, root.ID, recorder.dispatched[0].DAGRunID)
				})
			}
		}
	}
}

// The same run ID in another DAG, namespace or library cannot supply the answer.
func TestAgentOwnerScope(t *testing.T) {
	t.Parallel()

	f := newAgentResumeFixture(t, false, false)
	status := *f.status
	status.Status = ir.Running
	for _, tc := range []struct {
		name, dag, ns      string
		library, available bool
	}{
		{"Default", f.root.Name, "DEFAULT", false, true},
		{"DAG", "other", "default", false, false},
		{"Namespace", f.root.Name, "ops", false, false},
		{"Library", f.root.Name, "default", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []runtimepkg.ManagerOption{runtimepkg.WithManagerNamespace(namespace.Namespace{Name: tc.ns})}
			if tc.library {
				opts = append(opts, runtimepkg.WithManagerLibrary())
			}
			f.api.dagRunMgr = runtimepkg.NewManager(f.api.dagRunRepository, nil, f.api.config, opts...)
			status.Name = tc.dag
			err := f.api.requireAgentOwnerAvailable(t.Context(), status.DAGRun(), &status, "agent")
			if tc.available {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, lostSessionMessage(computerhost.AgentProvider))
			}
		})
	}
}

// A second answer, as from an old browser tab, is refused as one wherever the step and
// its run have got to. The first answer to a question that a dead run left open meets a
// run that takes none. Neither changes the session, also when its host is gone.
func TestAgentAnswerAfterSessionEnded(t *testing.T) {
	t.Parallel()
	const answered, open = ir.AgentInteractionAnswered, ir.AgentInteractionPending
	for name, tc := range map[string]struct {
		run      ir.Status
		step     ir.NodeStatus
		session  ir.AgentSessionState
		question ir.AgentInteractionStatus
		conflict bool
	}{
		"StepSucceeded":        {run: ir.Waiting, step: ir.NodeSucceeded, session: ir.AgentSessionSucceeded, question: answered},
		"RunSucceeded":         {run: ir.Succeeded, step: ir.NodeSucceeded, session: ir.AgentSessionSucceeded, question: answered},
		"StepWaitsForApproval": {run: ir.Waiting, step: ir.NodeWaiting, session: ir.AgentSessionSucceeded, question: answered},
		"StepAsksNextQuestion": {run: ir.Waiting, step: ir.NodeWaiting, session: ir.AgentSessionWaiting, question: answered},
		"RunDied":              {run: ir.Failed, step: ir.NodeFailed, session: ir.AgentSessionWaiting, question: open, conflict: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newAgentResumeFixture(t, true, false)
			sessions := computerhost.NewStore(filepath.Join(f.api.config.Paths.DataDir, computerhost.DataDirName))
			require.NoError(t, sessions.Clear(computerhost.Step{DAGName: f.status.Name, DAGRunID: f.subRunID, StepName: "agent"}, ""))
			f.status.Status = tc.run
			node := f.status.Nodes[0]
			node.Status, node.AgentSession.State = tc.step, tc.session
			node.AgentSession.Interactions[0].Status = tc.question

			answers := [][]string{{"yes"}}
			_, err := f.api.respondAgentInteraction(t.Context(), f.root, f.subRunID, "agent", "ask-1", &openapiv1.AgentInteractionResponseRequest{Answers: &answers})

			require.Error(t, err)
			if tc.conflict {
				var refused *Error
				require.ErrorAs(t, err, &refused)
				assert.Equal(t, http.StatusConflict, refused.HTTPStatus)
			} else {
				assert.Equal(t, agentSessionActionBadRequest, classifyAgentSessionAction(err))
			}
			assert.Equal(t, tc.session, f.status.Nodes[0].AgentSession.State)
		})
	}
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

// A run that an older version started has no door for a retry. The request is
// refused, and leaves nothing behind that the run could find later.
func TestRetryInRunOfOlderVersion(t *testing.T) {
	ctx := t.Context()
	repo := testutil.NewFileDAGRunRepository(filepath.Join(t.TempDir(), "dag-runs"), persis.DAGRunRepositoryOptions{LatestStatusToday: true})
	dag := &ir.DAG{Name: "retry", Steps: []ir.Step{{Name: "B"}, {Name: "C"}}}
	attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	status := ir.NewStatusBuilder(dag).Create("run", ir.Running, 0, time.Now(), ir.WithAttemptID(attempt.ID()))
	status.Nodes[0].Status, status.Nodes[1].Status = ir.NodeFailed, ir.NodeRunning
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
	cfg := &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}}
	cfg.Paths.DataDir = t.TempDir()
	mgr := runtimepkg.NewManager(repo, nil, cfg)
	store := &restAuditStore{}
	a := &API{dagRunMgr: mgr, dagRunRepository: repo, config: cfg, auditService: audit.New(store)}
	srv, err := sock.NewServer(mgr.SocketAddr(status.DAGRun()), http.NotFound)
	require.NoError(t, err)
	listen := make(chan error, 1)
	go func() { _ = srv.Serve(ctx, listen) }()
	require.NoError(t, <-listen)
	defer func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(ctx))) }()

	step := "B"
	_, err = a.RetryDAGRun(ctx, openapiv1.RetryDAGRunRequestObject{
		Name: "retry", DagRunId: "run", Body: &openapiv1.RetryDAGRunJSONRequestBody{DagRunId: "run", StepName: &step},
	})

	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusConflict, apiErr.HTTPStatus)
	require.Contains(t, apiErr.Message, "older version")
	commands, err := attempt.(interface{ ControlLog() dagrun.ControlLog }).ControlLog().Commands()
	require.NoError(t, err)
	require.Empty(t, commands)
	require.Empty(t, store.entries)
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
	audits := &restAuditStore{}
	apiServer := &API{
		auditService:     audit.New(audits),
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
	require.Len(t, audits.entries, 1)
	require.Contains(t, audits.entries[0].Details, `"sub_dag_run_id":"child-target"`)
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
