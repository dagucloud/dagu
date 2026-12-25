// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/chatstep"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
				DAGRunRepository: f.dagRunRepository, ProcRepository: runProcesses{f.procRepository}, Watches: f.dagRunRepository.ResumeWatches(), Resumer: dead,
				Owner: new(runtimepkg.NewManager(f.dagRunRepository, nil, &config.Config{})),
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

			f.settle(time.Now())
			require.Equal(t, ir.Waiting, f.status(watchedRoot, ir.DAGRunRef{}).Status, "the process still has time to resume the run")

			f.settle(time.Now().Add(2 * dagrun.ResumeWatchDelay))
			require.Equal(t, ir.Queued, f.status(watchedRoot, ir.DAGRunRef{}).Status)
			f.settle(time.Now().Add(2 * dagrun.ResumeWatchDelay))
			f.process(watchedRoot.Name)
			f.process(watchedRoot.Name)

			assert.EqualValues(t, 1, f.dispatcher.callCount.Load())
			assert.Equal(t, watchedRoot.ID, f.dispatcher.LastRequest().Task.DAGRunID)
			assert.Empty(t, f.watches())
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
			f.watch(watchedRoot, dagrun.ResumeWatch{AttemptID: status.AttemptID, Step: "gate", WhenReady: tc.whenReady})

			f.settle(time.Now())
			f.process(watchedRoot.Name)
			f.process(watchedRoot.Name)

			assert.Equal(t, tc.resumed, f.dispatcher.callCount.Load() == 1)
			assert.Empty(t, f.watches())
		})
	}
}

// A later attempt has taken the action that the watch guards.
func TestSettleLaterAttempt(t *testing.T) {
	f := newResumeFixture(t)
	f.writeRun(watchedRoot, ir.DAGRunRef{}, ir.Waiting, &ir.Node{Step: ir.Step{Name: "gate"}, Status: ir.NodeSucceeded})
	f.watch(watchedRoot, dagrun.ResumeWatch{AttemptID: "earlier", Step: "gate", WhenReady: true})

	f.settle(time.Now())

	assert.Zero(t, f.dispatcher.callCount.Load())
	assert.Equal(t, ir.Waiting, f.status(watchedRoot, ir.DAGRunRef{}).Status)
	assert.Empty(t, f.watches())
}

// A sub-run resumes with its root along the path to it, after a message or a
// push-back as after its last manual step is resolved, also when the dead
// process had admitted the sub-run or both. A rejected one reports its result
// to the root.
func TestSettleSubRunResume(t *testing.T) {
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
		kept      bool
	}{
		{name: "PushedBack", root: ir.Waiting, child: ir.Waiting, gate: ir.NodeNotStarted, want: path(dagrun.RetryLeafResume)},
		{name: "Approved", root: ir.Waiting, child: ir.Waiting, gate: ir.NodeSucceeded, whenReady: true, want: path(dagrun.RetryLeafResume)},
		{name: "SubRunAdmitted", root: ir.Waiting, child: ir.Queued, gate: ir.NodeSucceeded, whenReady: true, want: path(dagrun.RetryLeafResume)},
		{name: "BothAdmitted", root: ir.Queued, child: ir.Queued, gate: ir.NodeSucceeded, whenReady: true, want: path(dagrun.RetryLeafResume)},
		{name: "Rejected", root: ir.Waiting, child: ir.Rejected, gate: ir.NodeRejected, whenReady: true, want: path(dagrun.RetryLeafReuse)},
		{name: "RootRuns", root: ir.Running, child: ir.Queued, gate: ir.NodeSucceeded, whenReady: true, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResumeFixture(t)
			f.watchSubRun(tc.root, tc.child, tc.gate, tc.whenReady)

			f.settle(time.Now())

			if tc.kept {
				assert.Zero(t, f.dispatcher.callCount.Load())
				assert.Len(t, f.watches(), 1)
				return
			}
			require.EqualValues(t, 1, f.dispatcher.callCount.Load())
			task := f.dispatcher.LastRequest().Task
			assert.Equal(t, dispatch.DispatchOperationRetry, task.Operation)
			assert.Equal(t, watchedRoot.ID, task.DAGRunID)
			assert.Equal(t, watchedRoot.ID, task.RootDAGRunID)
			got, err := dagrun.ParseRetryPath(task.RetryPath)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.Empty(t, f.watches())
		})
	}
}

// A run that no worker can take is tried until one can, however long that
// lasts. Both runs wait in between, so a stop still ends them.
func TestSettleSubRunWaitsForWorker(t *testing.T) {
	f := newResumeFixture(t)
	f.dispatcher.errFunc = func(int32) error {
		return fmt.Errorf("dispatch: %w", status.Error(codes.FailedPrecondition, "no workers match the required selector"))
	}
	f.watchSubRun(ir.Waiting, ir.Waiting, ir.NodeNotStarted, false)

	for i := range 2 * maxResumeFailures {
		f.settle(time.Now().Add(time.Hour))
		require.EqualValues(t, i+1, f.dispatcher.callCount.Load())
		require.Equal(t, ir.Waiting, f.status(watchedRoot, ir.DAGRunRef{}).Status)
		require.Equal(t, ir.Waiting, f.status(watchedChild, watchedRoot).Status)
	}
	require.Len(t, f.watches(), 1)

	f.dispatcher.errFunc = nil
	f.settle(time.Now().Add(time.Hour))
	assert.Equal(t, ir.Queued, f.status(watchedRoot, ir.DAGRunRef{}).Status)
	assert.Empty(t, f.watches())
}

// While no worker is up for a sub-run, both runs wait and tell so, and a pass
// looks up no run. They resume once a worker is up that takes the root, or the
// sub-run when it runs on a worker of its own. The latest sub-run of a repeating
// step does so too. An earlier one, which an older version could leave waiting,
// resumes without its root, which then tells nothing. A rejected sub-run has
// ended, and only its root waits.
func TestParkedSubRunResumesOnWorker(t *testing.T) {
	for name, place := range map[string]func(*resumeFixture){
		"Root":                    func(*resumeFixture) {},
		"SubRun":                  func(f *resumeFixture) { f.dispatchedAlone = true },
		"SubRunOfRepeated":        func(f *resumeFixture) { f.repeats = true },
		"EarlierSubRunOfRepeated": func(f *resumeFixture) { f.repeats, f.repeatedSince = true, true },
		"RejectedSubRun":          func(f *resumeFixture) { f.rejected = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeFixture(t)
			place(f)
			testParkedSubRunResumes(t, f)
		})
	}
}

func testParkedSubRunResumes(t *testing.T, f *resumeFixture) {
	t.Helper()
	store := f.parkSubRun()

	lookups := store.lookups.Load()
	for i := range 5 {
		f.settle(time.Now().Add(time.Duration(i+1) * time.Hour))
		f.watcher.checkWorkers(f.ctx)
		f.watcher.settling.Wait()
	}
	assert.Equal(t, lookups, store.lookups.Load())
	assert.Zero(t, f.dispatcher.callCount.Load(), "a run that no worker can take takes no slot")

	f.heartbeat("cpu-2", map[string]string{"gpu": "false"})
	f.watcher.checkWorkers(f.ctx)
	f.watcher.settling.Wait()
	assert.Zero(t, f.dispatcher.callCount.Load())
	require.True(t, f.watcher.waitsForWorker())

	f.heartbeat("gpu-1", map[string]string{"gpu": "true"})
	f.watcher.checkWorkers(f.ctx)
	f.watcher.settling.Wait()
	assert.EqualValues(t, 1, f.dispatcher.callCount.Load())
	assert.Empty(t, f.watches())
	resumed, root := watchedRoot, ir.DAGRunRef{}
	if f.repeatedSince {
		resumed, root = watchedChild, watchedRoot
	}
	assert.Equal(t, resumed.ID, f.dispatcher.LastRequest().Task.DAGRunID)
	status := f.status(resumed, root)
	assert.Equal(t, ir.Queued, status.Status)
	assert.Nil(t, status.WorkerWait())
}

// The signal that a resume waits for a worker follows its parking, so that the
// watcher which it wakes finds the resume.
func TestParkedSubRunSignals(t *testing.T) {
	f := newResumeFixture(t)
	f.parkSubRun()
	<-f.watcher.changed

	f.watcher.mu.Lock()
	for _, state := range f.watcher.states {
		f.watcher.start(f.ctx, state.parked.watch, state)
	}
	select {
	case <-f.watcher.changed:
		t.Error("signalled before the resume was parked")
	case <-time.After(200 * time.Millisecond):
	}
	f.watcher.mu.Unlock()
	f.watcher.settling.Wait()

	assert.True(t, f.watcher.waitsForWorker())
	assert.Len(t, f.watcher.changed, 1)
}

// The runs of a resume that needs two workers name the one that is missing now.
func TestParkedSubRunNamesMissingWorker(t *testing.T) {
	f := newResumeFixture(t)
	f.dispatchedAlone, f.rootSelector = true, map[string]string{"disk": "large"}
	f.parkSubRun()

	f.heartbeat("disk-1", f.rootSelector)
	f.watcher.checkWorkers(f.ctx)
	f.watcher.settling.Wait()

	require.True(t, f.watcher.waitsForWorker())
	assert.Zero(t, f.dispatcher.callCount.Load())
	assert.Equal(t, f.selector, f.status(watchedRoot, ir.DAGRunRef{}).WorkerWait().WorkerSelector)
	assert.Equal(t, f.selector, f.status(watchedChild, watchedRoot).WorkerWait().WorkerSelector)
}

// A run that was stopped or deleted while it waits for a worker is not tried
// again, whichever run of the resume that is.
func TestParkedSubRunEnds(t *testing.T) {
	stop := func(f *resumeFixture, ref, root ir.DAGRunRef) {
		status := f.status(ref, root)
		dagrun.AbortWaiting(status, time.Now().UTC().Format(time.RFC3339))
		f.write(f.attempt(ref, root), status)
	}
	for name, end := range map[string]func(*resumeFixture){
		"RootStopped":   func(f *resumeFixture) { stop(f, watchedRoot, ir.DAGRunRef{}) },
		"SubRunStopped": func(f *resumeFixture) { stop(f, watchedChild, watchedRoot) },
		"Deleted": func(f *resumeFixture) {
			require.NoError(f.t, f.dagRunRepository.RemoveDAGRun(f.ctx, watchedRoot, persis.DAGRunRemoveOptions{}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newResumeFixture(t)
			f.parkSubRun()

			end(f)
			f.settle(time.Now().Add(time.Hour))

			assert.Empty(t, f.watches())
			f.settle(time.Now().Add(2 * time.Hour))
			assert.False(t, f.watcher.waitsForWorker())
			assert.Zero(t, f.dispatcher.callCount.Load())
		})
	}
}

// A sub-run does not resume once its root was stopped or finished. One that
// a dead process left queued, which the stop could not end, ends too.
func TestSettleSubRunOfEndedRoot(t *testing.T) {
	for _, root := range []ir.Status{ir.Aborted, ir.Failed, ir.Succeeded} {
		for child, want := range map[ir.Status]ir.Status{ir.Queued: ir.Aborted, ir.Waiting: ir.Waiting} {
			t.Run(root.String()+"/"+child.String(), func(t *testing.T) {
				f := newResumeFixture(t)
				f.watchSubRun(root, child, ir.NodeSucceeded, true)

				f.settle(time.Now())

				assert.Zero(t, f.dispatcher.callCount.Load())
				assert.Equal(t, want, f.status(watchedChild, watchedRoot).Status)
				assert.Equal(t, root, f.status(watchedRoot, ir.DAGRunRef{}).Status)
				assert.Empty(t, f.watches())
			})
		}
	}
}

// A watch that cannot be settled yet takes no slot of the queue of its run.
func TestUnsettledWatchKeepsQueueFree(t *testing.T) {
	f := newResumeFixture(t)
	f.watchSubRun(ir.Running, ir.Queued, ir.NodeSucceeded, true)
	f.withDAG(watchedChild.Name, 1).enqueueRuns(1)

	f.settle(time.Now())
	f.process(watchedChild.Name)

	require.EqualValues(t, 1, f.dispatcher.callCount.Load())
	assert.Equal(t, "run-1", f.dispatcher.LastRequest().Task.DAGRunID)
	assert.Len(t, f.watches(), 1)
}

// A retry on this host is not started again while it runs. Retries that exit
// before they claim the sub-run are spaced out and end, and the sub-run then
// still waits with its action stored.
func TestRelaunchSubRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake executable is a shell script")
	}
	f := newResumeFixture(t)
	dir := t.TempDir()
	launches, release := filepath.Join(dir, "launches"), filepath.Join(dir, "release")
	executable := filepath.Join(dir, "dagu")
	script := fmt.Sprintf("#!/bin/sh\necho launch >> '%s'\nwhile [ ! -e '%s' ]; do sleep 0.02; done\nexit 1\n", launches, release)
	require.NoError(t, os.WriteFile(executable, []byte(script), 0o700)) //nolint:gosec // The test runs the script.
	f.watcher.executor = localDAGExecutor(executable)
	f.watchSubRun(ir.Waiting, ir.Waiting, ir.NodeNotStarted, false)
	launched := func() int {
		data, err := os.ReadFile(launches) //nolint:gosec // The path is the test's own.
		if err != nil {
			return 0
		}
		return strings.Count(string(data), "launch")
	}
	later := time.Now().Add(time.Hour)

	f.watcher.pass(f.ctx, later)
	require.Eventually(t, func() bool { return launched() == 1 }, 10*time.Second, 10*time.Millisecond)
	f.watcher.pass(f.ctx, later)
	require.NoError(t, os.WriteFile(release, nil, 0o600))
	f.watcher.settling.Wait()
	require.Equal(t, 1, launched(), "the retry was still running")

	f.settle(time.Now())
	require.Equal(t, 1, launched(), "the next try is not due yet")

	for range maxResumeFailures + 1 {
		f.settle(later)
	}
	assert.Equal(t, maxResumeFailures, launched())
	assert.Empty(t, f.watches())
	assert.Contains(t, f.logs(), "Gave up resuming a DAG run")
	child := f.status(watchedChild, watchedRoot)
	assert.Equal(t, ir.Waiting, child.Status)
	assert.Equal(t, ir.NodeNotStarted, child.Nodes[0].Status)
}

// resumeFixture is a queue fixture whose runs go to a coordinator that
// records them.
type resumeFixture struct {
	*queueFixture
	dispatcher *mockDispatcher
	watcher    *resumeWatcher
	heartbeats dispatch.WorkerHeartbeatStore
	// selector is the worker selector of the runs that writeRun records.
	selector map[string]string
	// dispatchedAlone puts the sub-runs on a worker of their own. Any worker
	// takes their root then, unless it has rootSelector.
	dispatchedAlone bool
	rootSelector    map[string]string
	// repeats makes the step that calls the sub-runs a repeating one.
	repeats bool
	// repeatedSince makes that step have called another sub-run since.
	repeatedSince bool
	// rejected makes the action on the sub-run a rejection, which ended it.
	rejected bool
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
	f.watcher = &resumeWatcher{
		repository: f.dagRunRepository, processes: runProcesses{f.procRepository}, queueStore: f.queueStore,
		executor: f.processor.dagExecutor, closed: func() bool { return false },
	}
	return f
}

// writeRun records a run ref with nodes, as a sub-run of root when root is
// set.
func (f *resumeFixture) writeRun(ref, root ir.DAGRunRef, runStatus ir.Status, nodes ...*ir.Node) *ir.DAGRunStatus {
	f.t.Helper()
	dag := &ir.DAG{Name: ref.Name}
	if root.Zero() && f.dispatchedAlone {
		dag.WorkerSelector = f.rootSelector
	} else {
		dag.WorkerSelector = f.selector
	}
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
		if f.dispatchedAlone {
			status.ClaimKey = "child-claim"
		}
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

// watchSubRun records a root that calls a sub-run, whose step gate has the
// status gate, and a due watch of that sub-run.
func (f *resumeFixture) watchSubRun(root, child ir.Status, gate ir.NodeStatus, whenReady bool) {
	f.t.Helper()
	call := ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: watchedChild.Name}}
	if f.repeats {
		call.RepeatPolicy.RepeatMode = ir.RepeatModeWhile
	}
	node := &ir.Node{
		Step: call, Status: ir.NodeWaiting,
		SubRuns: []ir.SubDAGRun{{DAGRunID: watchedChild.ID, DAGName: watchedChild.Name}},
	}
	if f.repeatedSince {
		node.SubRunsRepeated, node.SubRuns = node.SubRuns, []ir.SubDAGRun{{DAGRunID: "child-2", DAGName: watchedChild.Name}}
	}
	f.writeRun(watchedRoot, ir.DAGRunRef{}, root, node)
	status := f.writeRun(watchedChild, watchedRoot, child, &ir.Node{Step: ir.Step{Name: "gate"}, Status: gate})
	f.watch(watchedChild, dagrun.ResumeWatch{AttemptID: status.AttemptID, Step: "gate", Root: watchedRoot, WhenReady: whenReady})
}

// parkSubRun settles the watch of a sub-run while no gpu worker is up, which
// the run that resumes needs. It returns the store that counts the lookups of
// runs.
func (f *resumeFixture) parkSubRun() *lookupStore {
	f.t.Helper()
	runs := &lookupStore{DAGRunStore: filedagrun.NewStore(f.t.TempDir())}
	f.dagRunRepository = persis.NewDAGRunRepository(runs, nil, persis.DAGRunRepositoryOptions{ResumeWatches: f.dagRunRepository.ResumeWatches()})
	f.watcher.repository = f.dagRunRepository
	f.heartbeats = store.NewWorkerHeartbeatStore(file.NewCollection(f.t.TempDir()))
	f.watcher.workers = &queuedomain.Workers{Heartbeats: f.heartbeats}
	f.watcher.changed = make(chan struct{}, 1)
	f.heartbeat("cpu-1", map[string]string{"gpu": "false"})
	f.selector = map[string]string{"gpu": "true"}
	if f.rejected {
		f.watchSubRun(ir.Waiting, ir.Rejected, ir.NodeRejected, true)
	} else {
		f.watchSubRun(ir.Waiting, ir.Waiting, ir.NodeNotStarted, false)
	}

	f.settle(time.Now())

	require.True(f.t, f.watcher.waitsForWorker())
	missing := f.selector
	if f.rootSelector != nil {
		missing = f.rootSelector
	}
	for ref, root := range map[ir.DAGRunRef]ir.DAGRunRef{watchedRoot: {}, watchedChild: watchedRoot} {
		status := f.status(ref, root)
		if f.rejected && !root.Zero() {
			require.Equal(f.t, ir.Rejected, status.Status)
			continue
		}
		require.Equal(f.t, ir.Waiting, status.Status)
		if f.repeatedSince && root.Zero() {
			require.Nil(f.t, status.WorkerWait())
			continue
		}
		require.NotNil(f.t, status.WorkerWait())
		require.Equal(f.t, missing, status.WorkerWait().WorkerSelector)
	}
	return runs
}

// heartbeat reports a worker that is up.
func (f *resumeFixture) heartbeat(workerID string, labels map[string]string) {
	f.t.Helper()
	require.NoError(f.t, f.heartbeats.Upsert(f.ctx, dispatch.WorkerHeartbeatRecord{
		WorkerID: workerID, Labels: labels, LastHeartbeatAt: time.Now().UnixMilli(),
	}))
}

// lookupStore counts the lookups of runs.
type lookupStore struct {
	persis.DAGRunStore
	lookups atomic.Int32
}

func (s *lookupStore) FindAttempt(ctx context.Context, ref ir.DAGRunRef) (dagrun.Attempt, error) {
	s.lookups.Add(1)
	return s.DAGRunStore.FindAttempt(ctx, ref)
}

func (s *lookupStore) FindSubAttempt(ctx context.Context, ref ir.DAGRunRef, subDAGRunID string) (dagrun.Attempt, error) {
	s.lookups.Add(1)
	return s.DAGRunStore.FindSubAttempt(ctx, ref, subDAGRunID)
}

// watch places a watch of ref that is due.
func (f *resumeFixture) watch(ref ir.DAGRunRef, watch dagrun.ResumeWatch) {
	f.t.Helper()
	watch.DAGRun, watch.Due = ref, time.Now().Add(-time.Second)
	_, err := f.dagRunRepository.ResumeWatches().Add(f.ctx, watch)
	require.NoError(f.t, err)
}

func (f *resumeFixture) watches() []dagrun.ResumeWatch {
	f.t.Helper()
	watches, err := f.dagRunRepository.ResumeWatches().List(f.ctx)
	require.NoError(f.t, err)
	return watches
}

// settle settles the watches that are due at now.
func (f *resumeFixture) settle(now time.Time) {
	f.t.Helper()
	f.watcher.pass(f.ctx, now)
	f.watcher.settling.Wait()
}

func (f *resumeFixture) process(name string) {
	f.t.Helper()
	f.processor.ProcessQueueItems(f.ctx, name)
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

func (r *deadResumer) ResumeSubRun(context.Context, ir.DAGRunRef, ir.DAGRunRef, string, string, chatstep.TakenAction) error {
	return r.die()
}
