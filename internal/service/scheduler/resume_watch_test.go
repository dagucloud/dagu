// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	watchedRoot  = ir.NewDAGRunRef("deploy", "run-1")
	watchedChild = ir.NewDAGRunRef("child", "child-1")
)

// A process that dies between storing a chat action and resuming the run
// leaves the run to the scheduler, which resumes it once, after the time the
// process had to do so.
func TestDeadChatProcess(t *testing.T) {
	for name, act := range map[string]func(context.Context, *chatstep.Service, chatstep.Target) error{
		"Send": func(ctx context.Context, s *chatstep.Service, target chatstep.Target) error {
			_, err := s.Send(ctx, target, "Take plan B.", chatstep.Actor{Name: "alice"})
			return err
		},
		"End": func(ctx context.Context, s *chatstep.Service, target chatstep.Target) error {
			_, err := s.End(ctx, target, chatstep.Actor{Name: "alice"})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeFixture(t)
			plan := ir.Step{Name: "plan", Chat: true, ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat}}
			f.writeRun(watchedRoot, ir.DAGRunRef{}, ir.Waiting,
				&ir.Node{Step: plan, Status: ir.NodeWaiting},
				&ir.Node{Step: ir.Step{Name: "next", Depends: []string{"plan"}}, Status: ir.NodeNotStarted})
			dead := &deadResumer{reached: make(chan struct{}), exit: make(chan struct{})}
			service := &chatstep.Service{
				DAGRunRepository: f.dagRunRepository, ProcRepository: runProcesses{f.procRepository}, QueueStore: f.queueStore, Resumer: dead,
			}
			acted := make(chan error, 1)
			go func() {
				acted <- act(f.ctx, service, chatstep.Target{Root: watchedRoot, Step: "plan"})
			}()
			// The process stops for good where it would resume the run. The
			// test lets go of its goroutine only at the end.
			t.Cleanup(func() {
				close(dead.exit)
				<-acted
			})
			<-dead.reached

			f.process(watchedRoot.Name)
			require.Equal(t, ir.Waiting, f.status(watchedRoot, ir.DAGRunRef{}).Status, "the process still has time to resume the run")

			f.expireWatches(watchedRoot.Name)
			f.process(watchedRoot.Name)
			require.Equal(t, ir.Queued, f.status(watchedRoot, ir.DAGRunRef{}).Status)
			f.process(watchedRoot.Name)
			f.process(watchedRoot.Name)

			assert.EqualValues(t, 1, f.dispatcher.callCount.Load())
			assert.Equal(t, watchedRoot.ID, f.dispatcher.LastRequest().Task.DAGRunID)
			assert.Empty(t, f.items(watchedRoot.Name))
		})
	}
}

// A due watch of a root run resumes the run only when the run shows a stored
// action that no resume took.
func TestSettleRootResume(t *testing.T) {
	gate := ir.Step{Name: "gate", Approval: &ir.ApprovalConfig{}}
	other := ir.Step{Name: "other", Approval: &ir.ApprovalConfig{}}
	for _, tc := range []struct {
		name      string
		status    ir.Status
		gate      ir.NodeStatus
		other     ir.NodeStatus
		whenReady bool
		edit      func(*ir.DAGRunStatus)
		resumed   bool
	}{
		{name: "Approved", status: ir.Waiting, gate: ir.NodeSucceeded, other: ir.NodeSucceeded, whenReady: true, resumed: true},
		{name: "OtherGateWaits", status: ir.Waiting, gate: ir.NodeSucceeded, other: ir.NodeWaiting, whenReady: true},
		{name: "PushedBack", status: ir.Waiting, gate: ir.NodeNotStarted, other: ir.NodeWaiting, resumed: true},
		{name: "NotStored", status: ir.Waiting, gate: ir.NodeWaiting, other: ir.NodeSucceeded},
		{name: "Resumed", status: ir.Running, gate: ir.NodeSucceeded, other: ir.NodeSucceeded, whenReady: true},
		{
			name: "RetryNeverStarted", status: ir.Queued, gate: ir.NodeSucceeded, other: ir.NodeSucceeded, whenReady: true,
			edit: func(status *ir.DAGRunStatus) { status.Resume = true }, resumed: true,
		},
		{
			name: "NeverPublished", status: ir.Queued, gate: ir.NodeSucceeded, other: ir.NodeSucceeded, whenReady: true,
			edit: func(status *ir.DAGRunStatus) {
				status.Resume, status.ResumeAdmission = true, &ir.ResumeAdmission{ID: "admission"}
			},
			resumed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumeFixture(t)
			status := f.writeRun(watchedRoot, ir.DAGRunRef{}, tc.status, &ir.Node{Step: gate, Status: tc.gate}, &ir.Node{Step: other, Status: tc.other})
			if tc.edit != nil {
				status.QueuedAt = time.Now().UTC().Format(time.RFC3339Nano)
				tc.edit(status)
				f.write(f.attempt(watchedRoot, ir.DAGRunRef{}), status)
			}
			f.watch(watchedRoot, queuedomain.ResumeWatch{AttemptID: status.AttemptID, Step: "gate", WhenReady: tc.whenReady})

			f.process(watchedRoot.Name)
			f.process(watchedRoot.Name)
			f.process(watchedRoot.Name)

			assert.Equal(t, tc.resumed, f.dispatcher.callCount.Load() == 1)
			assert.Empty(t, f.items(watchedRoot.Name))
		})
	}
}

// A later attempt has taken the action that the watch guards.
func TestSettleLaterAttempt(t *testing.T) {
	f := newResumeFixture(t)
	f.writeRun(watchedRoot, ir.DAGRunRef{}, ir.Waiting, &ir.Node{Step: ir.Step{Name: "gate"}, Status: ir.NodeSucceeded})
	f.watch(watchedRoot, queuedomain.ResumeWatch{AttemptID: "earlier", Step: "gate", WhenReady: true})

	f.process(watchedRoot.Name)

	assert.Zero(t, f.dispatcher.callCount.Load())
	assert.Equal(t, ir.Waiting, f.status(watchedRoot, ir.DAGRunRef{}).Status)
	assert.Empty(t, f.items(watchedRoot.Name))
}

// A sub-run that got a message or a push-back resumes alone. One whose
// manual steps are resolved resumes its root along the path to it, also when
// the dead process had admitted the sub-run or both. A rejected one reports
// its result to the root.
func TestSettleSubRunResume(t *testing.T) {
	alone := dagrun.RetryPath{}
	path := func(leaf dagrun.RetryLeaf) dagrun.RetryPath {
		return dagrun.RetryPath{Hops: []dagrun.RetryHop{{Step: "call", RunID: watchedChild.ID}}, Leaf: leaf}
	}
	for _, tc := range []struct {
		name      string
		root      ir.Status
		child     ir.Status
		gate      ir.NodeStatus
		whenReady bool
		want      dagrun.RetryPath
		launched  ir.DAGRunRef
		kept      bool
	}{
		{name: "PushedBack", root: ir.Waiting, child: ir.Waiting, gate: ir.NodeNotStarted, want: alone, launched: watchedChild},
		{name: "Approved", root: ir.Waiting, child: ir.Waiting, gate: ir.NodeSucceeded, whenReady: true, want: path(dagrun.RetryLeafResume), launched: watchedRoot},
		{name: "SubRunAdmitted", root: ir.Waiting, child: ir.Queued, gate: ir.NodeSucceeded, whenReady: true, want: path(dagrun.RetryLeafResume), launched: watchedRoot},
		{name: "BothAdmitted", root: ir.Queued, child: ir.Queued, gate: ir.NodeSucceeded, whenReady: true, want: path(dagrun.RetryLeafResume), launched: watchedRoot},
		{name: "Rejected", root: ir.Waiting, child: ir.Rejected, gate: ir.NodeRejected, whenReady: true, want: path(dagrun.RetryLeafReuse), launched: watchedRoot},
		{name: "RootDone", root: ir.Succeeded, child: ir.Waiting, gate: ir.NodeSucceeded, whenReady: true, want: alone, launched: watchedChild},
		{name: "RootRuns", root: ir.Running, child: ir.Queued, gate: ir.NodeSucceeded, whenReady: true, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumeFixture(t)
			f.writeRun(watchedRoot, ir.DAGRunRef{}, tc.root, &ir.Node{
				Step: ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: watchedChild.Name}}, Status: ir.NodeWaiting,
				SubRuns: []ir.SubDAGRun{{DAGRunID: watchedChild.ID, DAGName: watchedChild.Name}},
			})
			child := f.writeRun(watchedChild, watchedRoot, tc.child, &ir.Node{Step: ir.Step{Name: "gate"}, Status: tc.gate})
			f.watch(watchedChild, queuedomain.ResumeWatch{AttemptID: child.AttemptID, Step: "gate", Root: watchedRoot, WhenReady: tc.whenReady})

			f.process(watchedChild.Name)

			if tc.kept {
				assert.Zero(t, f.dispatcher.callCount.Load())
				assert.Len(t, f.items(watchedChild.Name), 1)
				return
			}
			require.EqualValues(t, 1, f.dispatcher.callCount.Load())
			task := f.dispatcher.LastRequest().Task
			assert.Equal(t, dispatch.DispatchOperationRetry, task.Operation)
			assert.Equal(t, tc.launched.ID, task.DAGRunID)
			assert.Equal(t, watchedRoot.ID, task.RootDAGRunID)
			got, err := dagrun.ParseRetryPath(task.RetryPath)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Empty(t, f.items(watchedChild.Name))
		})
	}
}

// resumeFixture is a queue fixture whose runs go to a coordinator that
// records them.
type resumeFixture struct {
	*queueFixture
	dispatcher *mockDispatcher
}

func newResumeFixture(t *testing.T) *resumeFixture {
	t.Helper()
	f := &resumeFixture{
		queueFixture: newQueueFixture(t).withDAG(watchedRoot.Name, 1).withProcessor(config.Queues{}).simulateQueue(1, false),
		dispatcher:   &mockDispatcher{},
	}
	f.processor.queues.Store(watchedChild.Name, &queue{maxConcurrency: 1})
	f.processor.dagExecutor = NewDAGExecutor(f.dispatcher, nil, config.ExecutionModeDistributed, "")
	activeStore := store.NewActiveDistributedRunStore(file.NewCollection(filepath.Join(f.distributedDir, "active-runs")))
	tasks := store.NewDispatchTaskStore(file.NewCollection(f.distributedDir), store.WithDispatchAdmissionLiveness(f.leaseStore, activeStore))
	f.processor.dispatchTaskStore, f.processor.dispatchAdmissionStore = tasks, tasks
	return f
}

// writeRun records a run ref with nodes, as a sub-run of root when root is
// set.
func (f *resumeFixture) writeRun(ref, root ir.DAGRunRef, runStatus ir.Status, nodes ...*ir.Node) *ir.DAGRunStatus {
	f.t.Helper()
	dag := &ir.DAG{Name: ref.Name}
	for _, node := range nodes {
		dag.Steps = append(dag.Steps, node.Step)
	}
	attempt, err := f.dagRunRepository.CreateAttempt(f.ctx, dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(f.t, err)
	status := &ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Root: ref, Status: runStatus, Resume: runStatus == ir.Queued,
		FinishedAt: time.Now().UTC().Format(time.RFC3339), Nodes: nodes,
	}
	if !root.Zero() {
		status.Root, status.Parent = root, root
	}
	f.write(attempt, status)
	return status
}

func (f *resumeFixture) write(attempt dagrun.Attempt, status *ir.DAGRunStatus) {
	f.t.Helper()
	require.NoError(f.t, attempt.Open(f.ctx))
	require.NoError(f.t, attempt.Write(f.ctx, *status))
	require.NoError(f.t, attempt.Close(f.ctx))
}

func (f *resumeFixture) status(ref, root ir.DAGRunRef) *ir.DAGRunStatus {
	f.t.Helper()
	status, err := f.attempt(ref, root).ReadStatusUncached(f.ctx)
	require.NoError(f.t, err)
	return status
}

func (f *resumeFixture) attempt(ref, root ir.DAGRunRef) dagrun.Attempt {
	f.t.Helper()
	var (
		attempt dagrun.Attempt
		err     error
	)
	if root.Zero() {
		attempt, err = f.dagRunRepository.FindAttempt(f.ctx, ref)
	} else {
		attempt, err = f.dagRunRepository.FindSubAttempt(f.ctx, root, ref.ID)
	}
	require.NoError(f.t, err)
	return attempt
}

// watch places a watch of ref that is due.
func (f *resumeFixture) watch(ref ir.DAGRunRef, watch queuedomain.ResumeWatch) {
	f.t.Helper()
	watch.Due = time.Now().Add(-time.Second)
	_, err := f.queueStore.EnqueueResumeWatch(f.ctx, ref.Name, ref, watch)
	require.NoError(f.t, err)
}

// expireWatches replaces the watches of the queue with ones that are due.
func (f *resumeFixture) expireWatches(name string) {
	f.t.Helper()
	for _, item := range f.items(name) {
		watch := queuedomain.ResumeWatchOf(item)
		if watch == nil {
			continue
		}
		ref, err := item.Data()
		require.NoError(f.t, err)
		_, err = f.queueStore.DeleteByItemIDs(f.ctx, name, []string{item.ID()})
		require.NoError(f.t, err)
		f.watch(*ref, *watch)
	}
}

func (f *resumeFixture) process(name string) {
	f.t.Helper()
	f.processor.ProcessQueueItems(f.ctx, name)
}

func (f *resumeFixture) items(name string) []queuedomain.QueuedItemData {
	f.t.Helper()
	items, err := f.queueStore.List(f.ctx, name)
	require.NoError(f.t, err)
	return items
}

// deadResumer stands for a process that dies when it would resume a run.
type deadResumer struct {
	reached chan struct{}
	exit    chan struct{}
}

func (r *deadResumer) die() error {
	close(r.reached)
	<-r.exit
	return context.Canceled
}

func (r *deadResumer) ResumeRun(context.Context, ir.DAGRunRef, *ir.DAGRunStatus, chatstep.TakenAction) error {
	return r.die()
}

func (r *deadResumer) ResumeSubRun(context.Context, ir.DAGRunRef, ir.DAGRunRef, string, chatstep.TakenAction) error {
	return r.die()
}

func (r *deadResumer) ResumeResolvedSubRun(context.Context, ir.DAGRunRef, ir.DAGRunRef, string, string, chatstep.TakenAction) error {
	return r.die()
}
