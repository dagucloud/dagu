// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/proc"
	queuedomain "github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/dagucloud/dagu/v2/internal/testutil"
)

// serverQueueNamespace is one namespace of a serverQueueFixture.
type serverQueueNamespace struct {
	id        string
	runs      *persis.DAGRunRepository
	runsDir   string
	procs     *persis.ProcRepository
	processor *QueueProcessor
}

// serverQueueFixture is a supervisor over a queue defined in config.yaml
// that two namespaces share.
type serverQueueFixture struct {
	t          *testing.T
	ctx        context.Context
	server     *store.ServerQueueStore
	supervisor *QueueProcessor
	namespaces map[string]*serverQueueNamespace
	dag        *ir.DAG
}

const sharedQueue = "shared"

func newServerQueueFixture(t *testing.T, limit int) *serverQueueFixture {
	t.Helper()
	root := t.TempDir()
	queues := config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: sharedQueue, MaxActiveRuns: limit}}}
	f := &serverQueueFixture{
		t:          t,
		ctx:        context.Background(),
		server:     store.NewServerQueueStore(file.NewCollection(filepath.Join(root, "server"))),
		namespaces: make(map[string]*serverQueueNamespace),
		dag: &ir.DAG{
			Name: "etl", Queue: sharedQueue,
			YamlData: []byte("name: etl\nqueue: shared\nsteps:\n  - name: test\n    command: echo hello"),
			Steps:    []ir.Step{{Name: "test", Command: "echo hello"}},
		},
	}
	for _, id := range []string{"", "weather"} {
		dir := filepath.Join(root, "namespace-"+id)
		runsDir := filepath.Join(dir, "runs")
		runs := testutil.NewFileDAGRunRepository(runsDir, persis.DAGRunRepositoryOptions{LatestStatusToday: true})
		view := f.server.ForNamespace(id, store.NewQueueStore(file.NewCollection(filepath.Join(dir, "queue"))), []string{sharedQueue})
		procs := newSchedulerTestProcRepository(filepath.Join(dir, "proc"), nil)
		processor := NewQueueProcessor(view, runs, procs,
			localDAGExecutor(unlaunchableExecutable(t)), queues,
			WithBackoffConfig(BackoffConfig{InitialInterval: 10 * time.Millisecond, MaxInterval: 50 * time.Millisecond, MaxRetries: 2}))
		processor.sharedElsewhere = true
		f.namespaces[id] = &serverQueueNamespace{id: id, runs: runs, runsDir: runsDir, procs: procs, processor: processor}
	}
	f.supervisor = NewQueueProcessor(f.server, nil, nil, nil, queues)
	f.supervisor.server = &serverAdmission{store: f.server, processorOf: func(id string) (*QueueProcessor, unitPresence) {
		if p, ok := f.namespaces[id]; ok {
			return p.processor, unitRunning
		}
		return nil, unitUnregistered
	}}
	return f
}

// writeRun records a run of the fixture's DAG in namespace id with status.
func (f *serverQueueFixture) writeRun(id, runID string, status ir.Status) ir.DAGRunRef {
	f.t.Helper()
	run, err := f.namespaces[id].runs.CreateAttempt(f.ctx, f.dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(f.t, err)
	require.NoError(f.t, run.Open(f.ctx))
	st := ir.InitialStatus(f.dag)
	st.Status, st.DAGRunID, st.AttemptID = status, runID, run.ID()
	st.TriggerType = ir.TriggerTypeManual
	require.NoError(f.t, run.Write(f.ctx, st))
	require.NoError(f.t, run.Close(f.ctx))
	return ir.NewDAGRunRef(f.dag.Name, runID)
}

// liveProcess gives the run of namespace id a live process heartbeat until
// the test ends or the returned handle stops.
func (f *serverQueueFixture) liveProcess(id string, ref ir.DAGRunRef) proc.ProcHandle {
	f.t.Helper()
	handle, err := f.namespaces[id].procs.Acquire(f.ctx, sharedQueue, proc.ProcMeta{
		StartedAt: time.Now().Unix(), Name: ref.Name, DAGRunID: ref.ID, AttemptID: "attempt-1",
		RootName: ref.Name, RootDAGRunID: ref.ID,
	})
	require.NoError(f.t, err)
	f.t.Cleanup(func() { _ = handle.Stop(context.Background()) })
	return handle
}

func (f *serverQueueFixture) setStatus(id string, ref ir.DAGRunRef, status ir.Status) {
	f.t.Helper()
	attempt, err := f.namespaces[id].runs.FindAttempt(f.ctx, ref)
	require.NoError(f.t, err)
	st, err := attempt.ReadStatus(f.ctx)
	require.NoError(f.t, err)
	st.Status = status
	require.NoError(f.t, attempt.Open(f.ctx))
	require.NoError(f.t, attempt.Write(f.ctx, *st))
	require.NoError(f.t, attempt.Close(f.ctx))
}

func (f *serverQueueFixture) status(id string, ref ir.DAGRunRef) ir.Status {
	f.t.Helper()
	attempt, err := f.namespaces[id].runs.FindAttempt(f.ctx, ref)
	require.NoError(f.t, err)
	st, err := attempt.ReadStatus(f.ctx)
	require.NoError(f.t, err)
	return st.Status
}

func (f *serverQueueFixture) admitted() []queuedomain.AdmittedRun {
	f.t.Helper()
	runs, err := f.server.Admitted(f.ctx, sharedQueue)
	require.NoError(f.t, err)
	return runs
}

// A queue defined in config.yaml has one limit across namespaces: a run one
// namespace's processor launched holds the slot that another namespace's run
// waits for, and the supervisor frees it once it reads the run as ended,
// counting the admitted runs rather than any process heartbeat.
func TestServerQueueAdmitsAcrossNamespaces(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	running := f.writeRun("weather", "run-1", ir.Running)
	process := f.liveProcess("weather", running)
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{NamespaceID: "weather", DAGRun: running})
	require.NoError(t, err)
	require.True(t, ok)
	waiting := f.writeRun("", "run-2", ir.Queued)
	require.NoError(t, f.namespaces[""].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, waiting))

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Queued, f.status("", waiting), "the other namespace's run holds the only slot")
	require.Len(t, f.admitted(), 1)
	assert.Empty(t, f.supervisor.wakeUpCh, "a full shared queue should wait for a free slot")

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Empty(t, f.supervisor.wakeUpCh, "the shared queue should stay parked")

	f.setStatus("weather", running, ir.Succeeded)
	require.NoError(t, process.Stop(f.ctx))
	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	// The executable cannot launch, so the admitted run fails at once and
	// frees its slot.
	assert.Equal(t, ir.Failed, f.status("", waiting), "the freed slot admits the waiting run")
	assert.Empty(t, f.supervisor.wakeUpCh, "the batch itself should not schedule another pass")
	require.Eventually(t, func() bool { return len(f.admitted()) == 0 }, 5*time.Second, 10*time.Millisecond,
		"a run that ended frees its slot")
}

// Runs of every namespace are admitted oldest first, up to the limit.
func TestServerQueueAdmitsOldestFirst(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 2)
	var refs []struct {
		namespace string
		ref       ir.DAGRunRef
	}
	for i, namespace := range []string{"weather", "", "weather"} {
		ref := f.writeRun(namespace, fmt.Sprintf("run-%d", i), ir.Queued)
		require.NoError(t, f.namespaces[namespace].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, ref))
		refs = append(refs, struct {
			namespace string
			ref       ir.DAGRunRef
		}{namespace, ref})
	}

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Failed, f.status(refs[0].namespace, refs[0].ref))
	assert.Equal(t, ir.Failed, f.status(refs[1].namespace, refs[1].ref))
	assert.Equal(t, ir.Queued, f.status(refs[2].namespace, refs[2].ref), "the third run waits beyond the limit")
}

// A run that an earlier scheduler launched keeps its slot while its
// process lives, though its status still reads queued, so a takeover never
// admits a second run past the limit.
func TestServerQueueKeepsSlotOfLaunchingRun(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	launching := f.writeRun("weather", "run-1", ir.Queued)
	// An earlier scheduler admitted it, longer ago than a hand-off is held.
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{
		NamespaceID: "weather", DAGRun: launching, AdmittedAt: time.Now().Add(-time.Hour),
	})
	require.NoError(t, err)
	require.True(t, ok)
	handle := f.liveProcess("weather", launching)
	waiting := f.writeRun("", "run-2", ir.Queued)
	require.NoError(t, f.namespaces[""].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, waiting))

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Queued, f.status("", waiting), "the launching run holds the only slot")
	require.Len(t, f.admitted(), 1)

	require.NoError(t, handle.Stop(f.ctx))
	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Failed, f.status("", waiting), "the slot frees once the process is gone")
}

// A run whose item an earlier hand-off left in the queue holds its slot
// already; the next run in line takes a free slot rather than waiting
// behind that item.
func TestServerQueueSkipsAdmittedItem(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 2)
	running := f.writeRun("weather", "run-1", ir.Running)
	require.NoError(t, f.namespaces["weather"].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, running))
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{NamespaceID: "weather", DAGRun: running})
	require.NoError(t, err)
	require.True(t, ok)
	waiting := f.writeRun("", "run-2", ir.Queued)
	require.NoError(t, f.namespaces[""].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, waiting))

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Failed, f.status("", waiting), "the free slot admits the next run")
	assert.Equal(t, ir.Running, f.status("weather", running))
}

// A run just handed to a worker keeps its slot while the coordinator's
// task may not show in the scheduler's dispatch index yet.
func TestServerQueueKeepsSlotOfHandedOffRun(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	handedOff := f.writeRun("weather", "run-1", ir.Queued)
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{NamespaceID: "weather", DAGRun: handedOff})
	require.NoError(t, err)
	require.True(t, ok)
	waiting := f.writeRun("", "run-2", ir.Queued)
	require.NoError(t, f.namespaces[""].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, waiting))

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Queued, f.status("", waiting), "the handed-off run holds the only slot")
	require.Len(t, f.admitted(), 1)
}

// With queues disabled, no queue is shared, so a namespace's processor
// drains a queue config.yaml still names from the namespace's own store.
func TestNamespaceProcessorListsOwnQueues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	server := store.NewServerQueueStore(file.NewCollection(filepath.Join(root, "server")))
	view := server.ForNamespace("", store.NewQueueStore(file.NewCollection(filepath.Join(root, "local"))), nil)
	require.NoError(t, view.Enqueue(ctx, sharedQueue, queuedomain.QueuePriorityHigh, ir.NewDAGRunRef("etl", "run-1")))
	processor := NewQueueProcessor(view, nil, nil, nil,
		config.Queues{Config: []config.QueueConfig{{Name: sharedQueue, MaxActiveRuns: 1}}})
	processor.sharedElsewhere = true

	names, err := processor.listQueues(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{sharedQueue}, names)
}

// A missing namespace's run that ended frees its slot: its run store is still
// read, though the namespace is not scheduled.
func TestServerQueueFreesSlotOfMissingNamespace(t *testing.T) {
	t.Parallel()
	// Succeeded, running here with its process gone, and queued long after
	// a scheduler that stopped before handing it off admitted it.
	for _, status := range []ir.Status{ir.Succeeded, ir.Running, ir.Queued} {
		t.Run(status.String(), func(t *testing.T) {
			t.Parallel()
			freesSlotOfMissingNamespace(t, status)
		})
	}
}

func freesSlotOfMissingNamespace(t *testing.T, status ir.Status) {
	f := newServerQueueFixture(t, 1)
	ended := f.writeRun("weather", "run-1", status)
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{
		NamespaceID: "weather", DAGRun: ended, AdmittedAt: time.Now().Add(-time.Hour),
	})
	require.NoError(t, err)
	require.True(t, ok)
	weather := f.namespaces["weather"]
	f.supervisor.server.processorOf = func(id string) (*QueueProcessor, unitPresence) {
		if id == "weather" {
			return nil, unitAbsent
		}
		return f.namespaces[id].processor, unitRunning
	}
	f.supervisor.server.runsOf = func(id string) (*persis.DAGRunRepository, *persis.ProcRepository) {
		if id == "weather" {
			return weather.runs, weather.procs
		}
		return nil, nil
	}
	waiting := f.writeRun("", "run-2", ir.Queued)
	require.NoError(t, f.namespaces[""].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, waiting))

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Failed, f.status("", waiting), "the ended run's slot is free")
}

// A run in progress when the scheduler starts, launched by an earlier
// scheduler or before its queue was added to config.yaml, holds a slot.
func TestSchedulerAdoptsRunningRuns(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	weather := f.namespaces["weather"]
	ref := f.writeRun("weather", "run-1", ir.Running)
	f.liveProcess("weather", ref)
	s := &Scheduler{
		procRepository: weather.procs,
		sharedQueues:   f.server,
		config:         &config.Config{Queues: config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: sharedQueue, MaxActiveRuns: 1}}}},
		scope:          scope{namespaceID: "weather"},
	}

	s.adoptRunning(f.ctx)
	admitted := f.admitted()
	require.Len(t, admitted, 1)
	assert.Equal(t, "weather", admitted[0].NamespaceID)
	assert.Equal(t, ref, admitted[0].DAGRun)
}

// A hand-off whose reply may have been lost keeps its slot; one the
// coordinator refused frees it.
func TestHandoffOutcomeUnknown(t *testing.T) {
	t.Parallel()
	assert.True(t, handoffOutcomeUnknown(status.Error(codes.DeadlineExceeded, "timeout")))
	assert.True(t, handoffOutcomeUnknown(fmt.Errorf("dispatch: %w", context.DeadlineExceeded)))
	assert.True(t, handoffOutcomeUnknown(status.Error(codes.Canceled, "canceled")))
	assert.True(t, handoffOutcomeUnknown(status.Error(codes.Internal, "bind failed after publish")))
	assert.False(t, handoffOutcomeUnknown(status.Error(codes.FailedPrecondition, "refused")))
	assert.True(t, handoffOutcomeUnknown(status.Error(codes.Unavailable, "connection reset")),
		"a connection lost after the coordinator stored the task reads as unavailable")
	assert.True(t, handoffOutcomeUnknown(fmt.Errorf("no coordinators available")),
		"a client error may follow an earlier attempt that stored the task")
	assert.False(t, handoffOutcomeUnknown(nil))
}

// The supervisor admits no run until every namespace's unit has started and
// counted the runs it found in progress.
func TestServerQueuesWaitForUnits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		counting := &countingQueueListStore{}
		q := &serverQueues{
			processor: NewQueueProcessor(counting, nil, nil, nil, config.Queues{}),
			store:     store.NewServerQueueStore(file.NewCollection(filepath.Join(t.TempDir(), "server"))),
			quit:      make(chan struct{}),
		}
		ready := make(chan struct{})
		q.start(t.Context(), ready)
		defer q.stop(context.Background())
		synctest.Wait()
		require.Zero(t, counting.lists.Load(), "no pass before the units are ready")

		close(ready)
		synctest.Wait()
		require.Equal(t, int32(1), counting.lists.Load())
	})
}

// A run handed to a worker keeps its slot while it reads as queued after
// the hand-off, as the coordinator's task may not show in the dispatch
// index yet, and frees it as soon as it reads as ended.
func TestServerQueueHoldsHandedOffSlot(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	ref := f.writeRun("weather", "run-1", ir.Queued)
	// Admitted long ago, so only the hand-off's end can hold the slot.
	run := queuedomain.AdmittedRun{NamespaceID: "weather", DAGRun: ref, AdmittedAt: time.Now().Add(-time.Hour)}
	ok, err := f.server.Admit(f.ctx, sharedQueue, run)
	require.NoError(t, err)
	require.True(t, ok)
	a := f.supervisor.server
	a.hold(sharedQueue, run, func() {}).settle()

	holding, err := a.occupied(f.ctx, sharedQueue)
	require.NoError(t, err)
	assert.Len(t, holding, 1, "queued right after the hand-off")

	f.setStatus("weather", ref, ir.Succeeded)
	holding, err = a.occupied(f.ctx, sharedQueue)
	require.NoError(t, err)
	assert.Empty(t, holding, "a run that ended frees its slot at once")
	assert.Empty(t, f.admitted())
}

// A run that reads as running with no live process and no worker lease,
// whose process died with no zombie detector to fail it, holds no slot.
func TestServerQueueFreesSlotOfDeadRun(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	dead := f.writeRun("weather", "run-1", ir.Running)
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{NamespaceID: "weather", DAGRun: dead})
	require.NoError(t, err)
	require.True(t, ok)
	waiting := f.writeRun("", "run-2", ir.Queued)
	require.NoError(t, f.namespaces[""].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, waiting))

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	assert.Equal(t, ir.Failed, f.status("", waiting), "the dead run's slot is free")
}

// Runs of a queue config.yaml no longer defines, which a process with an
// older config.yaml wrote to the shared store, go back to their namespace's
// own queue rather than being admitted by the supervisor.
func TestServerQueueReturnsUnsharedItems(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	ref := f.writeRun("weather", "run-1", ir.Queued)
	// The old config.yaml shared "retired"; this one does not.
	old := f.server.ForNamespace("weather", store.NewQueueStore(file.NewCollection(filepath.Join(t.TempDir(), "old"))), []string{"retired"})
	require.NoError(t, old.Enqueue(f.ctx, "retired", queuedomain.QueuePriorityHigh, ref))

	// The supervisor's loop tracks each queue it finds in the shared store.
	f.supervisor.queues.Store("retired", &queue{maxConcurrency: 1})
	f.supervisor.ProcessQueueItems(f.ctx, "retired")
	left, err := f.server.List(f.ctx, "retired")
	require.NoError(t, err)
	assert.Empty(t, left)
	own, err := f.namespaces["weather"].processor.queueStore.List(f.ctx, "retired")
	require.NoError(t, err)
	assert.Len(t, own, 1)
	assert.Equal(t, ir.Queued, f.status("weather", ref), "the supervisor ran nothing")
}

// A retry with a live process holds its slot though its status still
// reads as its earlier, ended attempt.
func TestServerQueueKeepsSlotOfLiveRetry(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	retry := f.writeRun("weather", "run-1", ir.Failed)
	f.liveProcess("weather", retry)
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{
		NamespaceID: "weather", DAGRun: retry, AdmittedAt: time.Now().Add(-time.Hour),
	})
	require.NoError(t, err)
	require.True(t, ok)

	holding, err := f.supervisor.server.occupied(f.ctx, sharedQueue)
	require.NoError(t, err)
	assert.Len(t, holding, 1)
}

// A run whose saved DAG definition is gone can never start. It fails,
// naming why, and leaves the queue, so the runs behind it get the slot
// rather than waiting behind it for good.
func TestServerQueueFailsRunWithBrokenDefinition(t *testing.T) {
	t.Parallel()
	// Gone, and present but not decodable, which also blocks writing the
	// run's status.
	for _, malformed := range []bool{false, true} {
		t.Run(fmt.Sprintf("malformed=%v", malformed), func(t *testing.T) {
			t.Parallel()
			failsRunWithBrokenDefinition(t, malformed)
		})
	}
}

func failsRunWithBrokenDefinition(t *testing.T, malformed bool) {
	f := newServerQueueFixture(t, 1)
	broken := f.writeRun("weather", "run-1", ir.Queued)
	require.NoError(t, f.namespaces["weather"].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, broken))
	next := f.writeRun("", "run-2", ir.Queued)
	require.NoError(t, f.namespaces[""].processor.queueStore.Enqueue(f.ctx, sharedQueue, queuedomain.QueuePriorityHigh, next))
	removed := 0
	require.NoError(t, filepath.WalkDir(f.namespaces["weather"].runsDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "dag.json" {
			removed++
			if malformed {
				return os.WriteFile(path, []byte("{"), 0o600)
			}
			return os.Remove(path)
		}
		return err
	}))
	require.Equal(t, 1, removed)

	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)
	f.supervisor.ProcessQueueItems(f.ctx, sharedQueue)

	if !malformed {
		attempt, err := f.namespaces["weather"].runs.FindAttempt(f.ctx, broken)
		require.NoError(t, err)
		status, err := attempt.ReadStatus(f.ctx)
		require.NoError(t, err)
		assert.Equal(t, ir.Failed, status.Status)
		assert.Contains(t, status.Error, "DAG definition")
		assert.Contains(t, status.Error, "cannot be read")
	}
	assert.Equal(t, ir.Failed, f.status("", next), "the run behind it got the slot")
	left, err := f.server.List(f.ctx, sharedQueue)
	require.NoError(t, err)
	assert.Empty(t, left)
}

// A missing namespace's run that reads as running on a worker whose lease
// and task are gone frees its slot.
func TestServerQueueFreesSlotOfMissingNamespaceDeadWorker(t *testing.T) {
	t.Parallel()
	f := newServerQueueFixture(t, 1)
	ref := f.writeRun("weather", "run-1", ir.Running)
	attempt, err := f.namespaces["weather"].runs.FindAttempt(f.ctx, ref)
	require.NoError(t, err)
	st, err := attempt.ReadStatus(f.ctx)
	require.NoError(t, err)
	st.WorkerID = "worker-1"
	require.NoError(t, attempt.Open(f.ctx))
	require.NoError(t, attempt.Write(f.ctx, *st))
	require.NoError(t, attempt.Close(f.ctx))
	ok, err := f.server.Admit(f.ctx, sharedQueue, queuedomain.AdmittedRun{
		NamespaceID: "weather", DAGRun: ref, AdmittedAt: time.Now().Add(-time.Hour),
	})
	require.NoError(t, err)
	require.True(t, ok)
	weather := f.namespaces["weather"]
	a := f.supervisor.server
	a.processorOf = func(id string) (*QueueProcessor, unitPresence) {
		if id == "weather" {
			return nil, unitAbsent
		}
		return f.namespaces[id].processor, unitRunning
	}
	a.runsOf = func(string) (*persis.DAGRunRepository, *persis.ProcRepository) { return weather.runs, weather.procs }
	held := true
	a.handedOff = func(context.Context, string, ir.DAGRunRef, dagrun.Attempt, *ir.DAGRunStatus) bool { return held }

	holding, err := a.occupied(f.ctx, sharedQueue)
	require.NoError(t, err)
	assert.Len(t, holding, 1, "kept while the worker's lease holds it")
	held = false
	holding, err = a.occupied(f.ctx, sharedQueue)
	require.NoError(t, err)
	assert.Empty(t, holding, "freed once no lease or task holds it")
}
