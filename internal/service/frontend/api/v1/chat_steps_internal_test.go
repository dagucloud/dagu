// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"net/http"
	"os/exec"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/computerhost"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/testutil"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	grpcstatus "google.golang.org/grpc/status"
)

// A resumed retry that exits before it claims the run undoes the message, so
// the step waits for a message again instead of refusing every later one.
func TestChatMessageRetryExitsEarly(t *testing.T) {
	t.Parallel()
	goExecutable, err := exec.LookPath("go")
	require.NoError(t, err)
	repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
		ResumeWatches: store.NewResumeWatchStore(file.NewCollection(t.TempDir())),
	})
	dag := &ir.DAG{Name: "chat", BaseConfigWorkspace: new(""), Steps: []ir.Step{{Name: "plan", Chat: true}}}
	attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), "run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	status := ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run", AttemptID: attempt.ID(), Status: ir.Waiting, FinishedAt: time.Now().Format(time.RFC3339),
		Nodes: []*ir.Node{{Step: dag.Steps[0], Status: ir.NodeWaiting}},
	}
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
	// The Go executable rejects "retry" before a Dagu attempt can start.
	cfg := &config.Config{
		Paths:  config.PathsConfig{Executable: goExecutable},
		Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}},
	}
	a := &API{config: cfg, dagRunRepository: repository, procRepository: &manualStepProcRepository{}, subCmdBuilder: launcher.NewSubCmdBuilder(cfg)}
	processes := launcher.NewProcessRegistry()
	ctx := launcher.ContextWithProcessRegistry(t.Context(), processes)

	response, err := a.SendDAGRunStepMessage(ctx, openapiv1.SendDAGRunStepMessageRequestObject{
		Name: dag.Name, DagRunId: "run", StepName: "plan",
		Body: &openapiv1.SendStepMessageRequest{Message: "Take plan B."},
	})
	require.NoError(t, err)
	require.IsType(t, openapiv1.SendDAGRunStepMessage200JSONResponse{}, response)

	// The retry counts as running until the undo that follows its exit ends.
	<-processes.Idle()
	latest, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	require.Equal(t, ir.Waiting, latest.Status)
	node, err := latest.NodeByName("plan")
	require.NoError(t, err)
	require.Equal(t, ir.NodeWaiting, node.Status)
	require.Nil(t, node.Chat.PendingMessage())
	watches, err := repository.ResumeWatches().List(t.Context())
	require.NoError(t, err)
	require.Empty(t, watches, "no resume is owed for an undone message")
}

// A message to a run that no worker can take is kept, and the answer names the
// worker that the run waits for. No worker is asked to take the run. A second
// message is refused until the first has its reply.
func TestChatMessageWaitsForWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		run       string
		repeats   bool
		earlier   bool
		refusal   error
		want      ir.Status
		scheduled []string
	}{
		{name: "Root", run: "run", want: ir.Queued, scheduled: []string{"run"}},
		{name: "RefusedRoot", run: "run", refusal: noWorkerRefusal, want: ir.Queued, scheduled: []string{"run"}},
		{name: "SubRun", run: "child", want: ir.Waiting},
		{name: "RefusedSubRun", run: "child", refusal: noWorkerRefusal, want: ir.Waiting},
		{name: "SubRunOfRepeatedStep", run: "child", repeats: true, want: ir.Waiting},
		{name: "EarlierSubRunOfRepeatedStep", run: "child", repeats: true, earlier: true, want: ir.Waiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newWorkerChatFixture(t, true, tc.repeats)
			if tc.earlier {
				root, err := f.api.dagRunRepository.FindAttempt(t.Context(), workerChatRoot)
				require.NoError(t, err)
				rewriteStatus(t, root, func(status *ir.DAGRunStatus) {
					call := status.Nodes[1]
					call.SubRunsRepeated, call.SubRuns = call.SubRuns, []ir.SubDAGRun{{DAGRunID: "later", DAGName: workerChatChild.Name}}
				})
			}
			if tc.refusal != nil {
				// The worker leaves between the check and the dispatch.
				f.heartbeat(t)
				f.coordinator.dispatchErr = tc.refusal
			}

			response, err := f.send(t, tc.run, "Take plan B.")
			require.NoError(t, err)
			require.True(t, response.Resumed)
			require.NotNil(t, response.WorkerWait)
			require.Equal(t, map[string]string{"gpu": "true"}, *response.WorkerWait.WorkerSelector)
			if tc.refusal == nil {
				require.Empty(t, f.coordinator.dispatched)
			}

			status := f.status(t, tc.run)
			require.Equal(t, tc.want, status.Status)
			require.NotNil(t, status.WorkerWait())
			require.Equal(t, tc.scheduled, f.queued(t))
			watches, err := f.api.dagRunRepository.ResumeWatches().List(t.Context())
			require.NoError(t, err)
			if tc.want == ir.Waiting {
				require.Len(t, watches, 1)
				require.False(t, watches[0].Due.After(time.Now()), "the scheduler resumes the run at once")
				require.Equal(t, ir.Waiting, f.status(t, "run").Status)
				// Only an earlier sub-run of a repeating step resumes without its root.
				require.Equal(t, tc.earlier, f.status(t, "run").WorkerWait() == nil)
			} else {
				require.Empty(t, watches)
			}

			_, err = f.send(t, tc.run, "Take plan C.")
			require.Equal(t, http.StatusConflict, httpStatus(t, err))
			node, err := f.status(t, tc.run).NodeByName("plan")
			require.NoError(t, err)
			require.Equal(t, "Take plan B.", node.Chat.PendingMessage().Content)
		})
	}
}

// No scheduler reads the queues of library DAGs, so a message to one that would
// wait for a worker is refused.
func TestLibraryChatMessageNeedsWorker(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"run", "child"} {
		f := newWorkerChatFixture(t, true, false)
		f.ctx = context.WithValue(f.ctx, libraryScopeKey{}, true)

		_, err := f.send(t, run, "Take plan B.")

		require.Equal(t, http.StatusConflict, httpStatus(t, err), run)
		require.Empty(t, f.queued(t), run)
		status := f.status(t, run)
		require.Equal(t, ir.Waiting, status.Status, run)
		node, err := status.NodeByName("plan")
		require.NoError(t, err)
		require.Nil(t, node.Chat.PendingMessage(), run)
	}
}

// The restart of an agent session in a sub-run waits for a worker as a message
// does. The scheduler resumes only a sub-run that waits under a root that waits,
// so a restart in any other one is refused instead of lost.
func TestAgentRestartWaitsForWorker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		root, run ir.Status
		waits     bool
	}{
		{name: "Waiting", root: ir.Waiting, run: ir.Waiting, waits: true},
		{name: "Failed", root: ir.Waiting, run: ir.Failed},
		{name: "RootEnded", root: ir.Aborted, run: ir.Waiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newWorkerChatFixture(t, true, false)
			repository := f.api.dagRunRepository
			f.api.dagRunMgr = runtimepkg.NewManager(repository, nil, f.api.config)
			root, err := repository.FindAttempt(t.Context(), workerChatRoot)
			require.NoError(t, err)
			rewriteStatus(t, root, func(status *ir.DAGRunStatus) { status.Status = tc.root })
			child, err := repository.FindSubAttempt(t.Context(), workerChatRoot, workerChatChild.ID)
			require.NoError(t, err)
			rewriteStatus(t, child, func(status *ir.DAGRunStatus) {
				status.Status = tc.run
				if tc.run == ir.Failed {
					status.Nodes[0].Status = ir.NodeFailed
				}
				status.Nodes[0].AgentSession = &ir.AgentSession{Provider: computerhost.AgentProvider, Generation: 1, State: ir.AgentSessionWaiting}
			})

			_, err = f.api.restartAgentSession(t.Context(), workerChatRoot, workerChatChild.ID, "plan")

			require.Empty(t, f.coordinator.dispatched)
			watches, listErr := repository.ResumeWatches().List(t.Context())
			require.NoError(t, listErr)
			status := f.status(t, workerChatChild.ID)
			if tc.waits {
				require.NoError(t, err)
				require.Len(t, watches, 1)
				require.NotNil(t, status.WorkerWait())
				require.Equal(t, ir.NodeNotStarted, status.Nodes[0].Status)
				require.EqualValues(t, 2, status.Nodes[0].AgentSession.Generation)
				return
			}
			require.Equal(t, agentSessionActionConflict, classifyAgentSessionAction(err))
			require.Empty(t, watches)
			require.EqualValues(t, 1, status.Nodes[0].AgentSession.Generation)
		})
	}
}

// Without a scheduler no one would answer a message that waits for a worker,
// so it is refused and the step still waits for one.
func TestChatMessageNeedsScheduler(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"run", "child"} {
		t.Run(run, func(t *testing.T) {
			t.Parallel()
			f := newWorkerChatFixture(t, false, false)

			_, err := f.send(t, run, "Take plan B.")

			require.Equal(t, http.StatusServiceUnavailable, httpStatus(t, err))
			require.ErrorContains(t, err, "no scheduler is running")
			status := f.status(t, run)
			require.Equal(t, ir.Waiting, status.Status)
			node, err := status.NodeByName("plan")
			require.NoError(t, err)
			require.Equal(t, ir.NodeWaiting, node.Status)
			require.Nil(t, node.Chat.PendingMessage())
			require.Empty(t, f.queued(t))
			watches, err := f.api.dagRunRepository.ResumeWatches().List(t.Context())
			require.NoError(t, err)
			require.Empty(t, watches)
		})
	}
}

var noWorkerRefusal = grpcstatus.Error(codes.FailedPrecondition, "no workers match the required selector")

// workerChatFixture is a server whose run "run" waits on its chat step, and on
// the chat step of its sub-run "child", which a repeating step may call. Both
// need a gpu worker.
type workerChatFixture struct {
	ctx         context.Context
	api         *API
	coordinator *retryCoordinatorRecorder
	heartbeats  dispatch.WorkerHeartbeatStore
	queue       queue.QueueStore
}

var (
	workerChatRoot  = ir.NewDAGRunRef("chat", "run")
	workerChatChild = ir.NewDAGRunRef("chat_child", "child")
)

func newWorkerChatFixture(t *testing.T, scheduler, repeats bool) *workerChatFixture {
	t.Helper()
	repository := testutil.NewFileDAGRunRepository(t.TempDir(), persis.DAGRunRepositoryOptions{
		ResumeWatches: store.NewResumeWatchStore(file.NewCollection(t.TempDir())),
	})
	plan := &ir.Node{Step: ir.Step{Name: "plan", Chat: true}, Status: ir.NodeWaiting}
	call := &ir.Node{
		Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: workerChatChild.Name}}, Status: ir.NodeWaiting,
		SubRuns: []ir.SubDAGRun{{DAGRunID: workerChatChild.ID, DAGName: workerChatChild.Name}},
	}
	if repeats {
		call.Step.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
	}
	nodes := map[ir.DAGRunRef][]*ir.Node{workerChatRoot: {plan, call}, workerChatChild: {plan}}
	for _, ref := range []ir.DAGRunRef{workerChatRoot, workerChatChild} {
		dag := &ir.DAG{Name: ref.Name, BaseConfigWorkspace: new(""), WorkerSelector: map[string]string{"gpu": "true"}}
		for _, node := range nodes[ref] {
			dag.Steps = append(dag.Steps, node.Step)
		}
		status := ir.DAGRunStatus{
			Name: ref.Name, DAGRunID: ref.ID, Root: workerChatRoot, Status: ir.Waiting, FinishedAt: time.Now().Format(time.RFC3339), Nodes: nodes[ref],
		}
		var options persis.DAGRunCreateAttemptOptions
		if ref != workerChatRoot {
			status.Parent, options.RootDAGRun = workerChatRoot, workerChatRoot
		}
		attempt, err := repository.CreateAttempt(t.Context(), dag, time.Now(), ref.ID, options)
		require.NoError(t, err)
		status.AttemptID = attempt.ID()
		require.NoError(t, attempt.Open(t.Context()))
		require.NoError(t, attempt.Write(t.Context(), status))
		require.NoError(t, attempt.Close(t.Context()))
	}
	var members []serviceregistry.HostInfo
	if scheduler {
		members = append(members, serviceregistry.HostInfo{Status: serviceregistry.ServiceStatusActive})
	}
	f := &workerChatFixture{
		ctx:         t.Context(),
		coordinator: &retryCoordinatorRecorder{},
		heartbeats:  store.NewWorkerHeartbeatStore(file.NewCollection(t.TempDir())),
		queue:       store.NewQueueStore(file.NewCollection(t.TempDir())),
	}
	f.api = &API{
		config:           &config.Config{Server: config.Server{Permissions: map[config.Permission]bool{config.PermissionRunDAGs: true}}},
		dagRunRepository: repository, procRepository: &manualStepProcRepository{},
		coordinatorCli: f.coordinator, workerHeartbeatStore: f.heartbeats, queueStore: f.queue,
		serviceRegistry: schedulerMembers{members: members},
	}
	return f
}

func (f *workerChatFixture) heartbeat(t *testing.T) {
	t.Helper()
	require.NoError(t, f.heartbeats.Upsert(t.Context(), dispatch.WorkerHeartbeatRecord{
		WorkerID: "gpu-1", Labels: map[string]string{"gpu": "true"}, ConnectionConsumers: []string{spec.ConnectionConsumerChat},
		LastHeartbeatAt: time.Now().UnixMilli(),
	}))
}

func (f *workerChatFixture) send(t *testing.T, run, message string) (openapiv1.ChatStepActionResponse, error) {
	t.Helper()
	body := &openapiv1.SendStepMessageRequest{Message: message}
	if run == workerChatRoot.ID {
		response, err := f.api.SendDAGRunStepMessage(f.ctx, openapiv1.SendDAGRunStepMessageRequestObject{
			Name: workerChatRoot.Name, DagRunId: run, StepName: "plan", Body: body,
		})
		if err != nil {
			return openapiv1.ChatStepActionResponse{}, err
		}
		return openapiv1.ChatStepActionResponse(response.(openapiv1.SendDAGRunStepMessage200JSONResponse)), nil
	}
	response, err := f.api.SendSubDAGRunStepMessage(f.ctx, openapiv1.SendSubDAGRunStepMessageRequestObject{
		Name: workerChatRoot.Name, DagRunId: workerChatRoot.ID, SubDAGRunId: run, StepName: "plan", Body: body,
	})
	if err != nil {
		return openapiv1.ChatStepActionResponse{}, err
	}
	return openapiv1.ChatStepActionResponse(response.(openapiv1.SendSubDAGRunStepMessage200JSONResponse)), nil
}

func (f *workerChatFixture) status(t *testing.T, run string) *ir.DAGRunStatus {
	t.Helper()
	attempt, err := f.api.dagRunRepository.FindAttempt(t.Context(), workerChatRoot)
	if run != workerChatRoot.ID {
		attempt, err = f.api.dagRunRepository.FindSubAttempt(t.Context(), workerChatRoot, run)
	}
	require.NoError(t, err)
	status, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	return status
}

// queued returns the IDs of the runs in the queue of the root.
func (f *workerChatFixture) queued(t *testing.T) []string {
	t.Helper()
	items, err := f.queue.List(t.Context(), workerChatRoot.Name)
	require.NoError(t, err)
	var ids []string
	for _, item := range items {
		ref, err := item.Data()
		require.NoError(t, err)
		ids = append(ids, ref.ID)
	}
	return ids
}
