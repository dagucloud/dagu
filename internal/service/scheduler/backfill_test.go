// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/backfill"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/connection/identity"
	"github.com/dagucloud/dagu/v3/internal/connection/identity/identitytest"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	filebackfill "github.com/dagucloud/dagu/v3/internal/persis/file/backfill"
	"github.com/dagucloud/dagu/v3/internal/persis/file/slotindex"
	"github.com/dagucloud/dagu/v3/internal/proc"
	queuedomain "github.com/dagucloud/dagu/v3/internal/queue"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestBackfillScheduleParams(t *testing.T) {
	f := newQueueFixture(t)
	dag, err := spec.LoadYAML(f.ctx, []byte(`
name: scheduled-report
params: {mode: default}
schedule:
  - expression: "0 5 * * *"
    params: {mode: y}
  - expression: "0 6 * * *"
    params: {mode: z}
  - expression: "0 5,6 * * *"
    params: {mode: overlap}
  - expression: "0 7 * * *"
steps:
  - run: echo report
`))
	require.NoError(t, err)

	cfg := &config.Config{}
	cfg.Paths.LogDir = t.TempDir()
	s := &Scheduler{config: cfg, scope: configScope(cfg), dagRunRepository: f.dagRunRepository, queueStore: f.queueStore}
	target := backfill.Target{DAG: dag, Schedule: backfill.SlotSchedule{Schedules: dag.Schedule, Location: time.UTC}}
	for _, tc := range []struct {
		runID    string
		hour     int
		explicit string
		want     string
	}{
		{runID: "first", hour: 5, want: "mode=y"},
		{runID: "second", hour: 6, want: "mode=z"},
		{runID: "explicit", hour: 6, explicit: "mode=manual", want: "mode=manual"},
		{runID: "defaults", hour: 7, want: "mode=default"},
	} {
		record := &backfill.Record{DAGName: dag.Name, ID: "bf123456"}
		record.Options.Params = tc.explicit
		slot := backfill.RecordSlot{At: time.Date(2026, 11, 12, tc.hour, 0, 0, 0, time.UTC)}
		require.NoError(t, s.enqueueBackfillRun(f.ctx, record, target, slot, tc.runID))
		attempt, err := f.dagRunRepository.FindAttempt(f.ctx, ir.NewDAGRunRef(dag.Name, tc.runID))
		require.NoError(t, err)
		status, err := attempt.ReadStatus(f.ctx)
		require.NoError(t, err)
		require.Contains(t, status.ParamsList, tc.want)
	}
}

// A backfilled run and the DAGs of its file have the subject of the file, which
// is set beside the definition and changes nothing else of the run. A backfill
// that an earlier version recorded names no file, and still runs.
func TestBackfillIdentity(t *testing.T) {
	const definition = `
name: nightly
schedule: "0 2 * * *"
working_dir: data
steps:
  - {id: call, run: ./call.sh, identity: {oidc: inventory}}
---
name: child
steps:
  - {id: call, run: ./call.sh, identity: {oidc: inventory}}
`
	f := newQueueFixture(t)
	dagsDir := t.TempDir()
	cfg := &config.Config{Core: config.Core{Location: time.UTC}}
	cfg.Paths.LogDir = t.TempDir()
	cfg.Paths.DAGsDir = dagsDir
	ctx := config.WithConfig(f.ctx, cfg)
	const serverID = "0190f0f0-0000-7000-8000-000000000001"
	keys := &identitytest.KeyStore{}
	signer := &identity.Signer{DAGsDir: dagsDir, Minter: func() *identity.Minter {
		return identity.NewMinter(keys, identity.Server{
			ID: identitytest.ServerID(serverID), CloudURL: "https://console.example.com",
			Licensed: func(context.Context) (bool, error) { return true, nil },
		})
	}}
	subject := func(dag *ir.DAG) string {
		t.Helper()
		token, err := signer.Source(identity.Run{DAG: dag, ID: "run-1", AttemptID: "attempt-1"}).
			Token(ctx, identity.TokenRequest{Provider: "oidc", Step: "call"})
		require.NoError(t, err)
		return strings.TrimPrefix(token.Subject, "server:"+serverID+":namespace:default:")
	}

	for runID, tc := range map[string]struct{ file, want, child string }{
		"recorded": {filepath.Join(dagsDir, "etl.yaml"), "dag:etl", "dag:etl"},
		"earlier":  {"", "inline:nightly", "inline:child"},
	} {
		s := &Scheduler{config: cfg, scope: configScope(cfg), dagRunRepository: f.dagRunRepository, queueStore: f.queueStore}
		record := &backfill.Record{ID: "bf123456", DAGName: "nightly", Definition: []byte(definition), SourceFile: tc.file}
		target, err := s.backfillTarget(ctx, record)
		require.NoError(t, err)
		slot := backfill.RecordSlot{At: time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)}
		require.NoError(t, s.enqueueBackfillRun(ctx, record, target, slot, runID))

		attempt, err := f.dagRunRepository.FindAttempt(ctx, ir.NewDAGRunRef("nightly", runID))
		require.NoError(t, err)
		dag, err := attempt.ReadDAG(ctx)
		require.NoError(t, err)
		assert.Equal(t, tc.want, subject(dag), runID)
		child, ok := dag.LocalDAG("child")
		require.True(t, ok)
		assert.Equal(t, tc.child, subject(child), runID)
		assert.Equal(t, "data", dag.WorkingDir, runID)
		assert.Empty(t, dag.SourceFile, runID)
	}
}

// writeQueuedRun writes a queued run of the fixture's DAG, a backfill run
// when backfillID is set.
func writeQueuedRun(t *testing.T, f *queueFixture, runID, backfillID string) ir.DAGRunRef {
	t.Helper()
	run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, run.Open(f.ctx))
	st := ir.InitialStatus(f.dag)
	st.Status, st.DAGRunID, st.AttemptID, st.BackfillID = ir.Queued, runID, run.ID(), backfillID
	require.NoError(t, run.Write(f.ctx, st))
	require.NoError(t, run.Close(f.ctx))
	return ir.NewDAGRunRef(f.dag.Name, runID)
}

// A queued backfill run does not keep a DAG busy for its live schedule; a
// queued live run does.
func TestLiveQueuedCheckerIgnoresBackfillRuns(t *testing.T) {
	f := newQueueFixture(t).withDAG("live-queued-dag", 1)
	check := liveQueuedChecker(f.queueStore, liveRunChecker(f.dagRunRepository))

	backfillRun := writeQueuedRun(t, f, "backfill-run", "bf123456")
	require.NoError(t, f.queueStore.Enqueue(f.ctx, f.dag.Name, queuedomain.QueuePriorityLow, backfillRun))
	busy, err := check(f.ctx, f.dag)
	require.NoError(t, err)
	assert.False(t, busy)

	liveRun := writeQueuedRun(t, f, "live-run", "")
	require.NoError(t, f.queueStore.Enqueue(f.ctx, f.dag.Name, queuedomain.QueuePriorityHigh, liveRun))
	busy, err = check(f.ctx, f.dag)
	require.NoError(t, err)
	assert.True(t, busy)
}

func TestLiveRunningCheckerIgnoresBackfillRuns(t *testing.T) {
	f := newQueueFixture(t).withDAG("live-running-dag", 1)
	backfillRun := writeQueuedRun(t, f, "backfill-run", "bf123456")
	liveRun := writeQueuedRun(t, f, "live-run", "")
	entry := func(ref ir.DAGRunRef) proc.ProcEntry {
		return proc.ProcEntry{GroupName: f.dag.ProcGroup(), Fresh: true, Meta: proc.ProcMeta{Name: ref.Name, DAGRunID: ref.ID}}
	}
	elsewhere := entry(liveRun)
	elsewhere.GroupName = "another-queue"

	for _, tc := range []struct {
		name    string
		entries []proc.ProcEntry
		want    bool
	}{
		{"backfill run only", []proc.ProcEntry{entry(backfillRun)}, false},
		{"live run too", []proc.ProcEntry{entry(backfillRun), entry(liveRun)}, true},
		// The count is of the DAG's queue, so a run in another queue does
		// not make it busy.
		{"live run in another queue", []proc.ProcEntry{entry(backfillRun), elsewhere}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			procRepository := &mockProcRepository{}
			procRepository.On("CountAliveByDAGName", mock.Anything, f.dag.ProcGroup(), f.dag.Name).Return(len(tc.entries), nil)
			procRepository.On("ListAllEntries", mock.Anything).Return(tc.entries, nil)

			busy, err := liveRunningChecker(procRepository, liveRunChecker(f.dagRunRepository))(f.ctx, f.dag)
			require.NoError(t, err)
			assert.Equal(t, tc.want, busy)
		})
	}
}

// writeRunningRun writes an attempt of a running run of f.dag, as a retry of
// the run when retry is set. Its step waits since waitSince, or works when
// waitSince is zero.
func writeRunningRun(t *testing.T, f *queueFixture, runID, backfillID string, retry bool, waitSince time.Time) ir.DAGRunRef {
	t.Helper()
	run, err := f.dagRunRepository.CreateAttempt(f.ctx, f.dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{Retry: retry})
	require.NoError(t, err)
	require.NoError(t, run.Open(f.ctx))
	st := ir.InitialStatus(f.dag)
	st.Status, st.DAGRunID, st.AttemptID, st.BackfillID = ir.Running, runID, run.ID(), backfillID
	st.Nodes = []*ir.Node{runningNode(f.dag.Steps[0], waitSince)}
	require.NoError(t, run.Write(f.ctx, st))
	require.NoError(t, run.Close(f.ctx))
	return ir.NewDAGRunRef(f.dag.Name, runID)
}

// runningNode returns a running step that waits since waitSince, or works
// when waitSince is zero.
func runningNode(step ir.Step, waitSince time.Time) *ir.Node {
	node := &ir.Node{Step: step, Status: ir.NodeRunning}
	if !waitSince.IsZero() {
		node.WaitingFor = &ir.StepWait{Kind: ir.WaitService, Target: "db:5432", Since: stringutil.FormatTime(waitSince)}
	}
	return node
}

// The wait that holds back a DAG's live slots is read from the stored status
// of each run that lives here, whichever run is the latest: the earliest of
// their waits, or none while one of them works. A backfill run holds no slot
// back. Without a run here, the latest run stands for one on a worker.
func TestLiveWaitCheckerReadsTheRunsThatHoldSlotsBack(t *testing.T) {
	f := newQueueFixture(t).withDAG("waiting-dag", 3)
	at := func(minute int) time.Time { return time.Date(2026, 2, 7, 12, minute, 0, 0, time.UTC) }
	early := writeRunningRun(t, f, "early", "", false, at(0))
	late := writeRunningRun(t, f, "late", "", false, at(30))
	working := writeRunningRun(t, f, "working", "", false, time.Time{})
	backfillRun := writeRunningRun(t, f, "backfill", "bf123456", false, time.Time{})
	writeRunningRun(t, f, "retried", "", false, time.Time{})
	retried := writeRunningRun(t, f, "retried", "", true, at(10))
	entry := func(ref ir.DAGRunRef) proc.ProcEntry {
		return proc.ProcEntry{GroupName: f.dag.ProcGroup(), Fresh: true, Meta: proc.ProcMeta{Name: ref.Name, DAGRunID: ref.ID}}
	}
	latest := func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
		return ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{runningNode(f.dag.Steps[0], at(45))}}, nil
	}

	for _, tc := range []struct {
		name    string
		entries []proc.ProcEntry
		want    time.Time
	}{
		{"one run", []proc.ProcEntry{entry(late)}, at(30)},
		{"several runs", []proc.ProcEntry{entry(late), entry(early)}, at(0)},
		{"a run works", []proc.ProcEntry{entry(early), entry(working)}, time.Time{}},
		{"retry", []proc.ProcEntry{entry(retried)}, at(10)},
		{"backfill run", []proc.ProcEntry{entry(backfillRun), entry(late)}, at(30)},
		{"run without a status", []proc.ProcEntry{entry(ir.NewDAGRunRef(f.dag.Name, "unwritten"))}, time.Time{}},
		{"run on a worker", nil, at(45)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			procRepository := &mockProcRepository{}
			procRepository.On("ListAllEntries", mock.Anything).Return(tc.entries, nil)

			since, err := liveWaitChecker(procRepository, f.dagRunRepository, latest)(f.ctx, f.dag)
			require.NoError(t, err)
			assert.True(t, tc.want.Equal(since), "want %s, got %s", tc.want, since)
		})
	}
}

// The scheduler holds the definition, whose queue still reads values, so a
// run of the DAG in the queue the run resolved keeps the DAG busy.
func TestLiveCheckersFindRunsInQueuesFromParams(t *testing.T) {
	f := newQueueFixture(t).withDAG("device-dag", 1)
	f.dag.Queue = "bench-${params.DEVICE_ID}"
	run := writeQueuedRun(t, f, "live-run", "")

	t.Run("Running", func(t *testing.T) {
		procRepository := &mockProcRepository{}
		procRepository.On("CountAliveByDAGName", mock.Anything, f.dag.ProcGroup(), f.dag.Name).Return(0, nil).Maybe()
		procRepository.On("ListAllEntries", mock.Anything).Return([]proc.ProcEntry{
			{GroupName: "bench-a", Fresh: true, Meta: proc.ProcMeta{Name: run.Name, DAGRunID: run.ID}},
		}, nil)

		busy, err := liveRunningChecker(procRepository, liveRunChecker(f.dagRunRepository))(f.ctx, f.dag)
		require.NoError(t, err)
		assert.True(t, busy)
	})

	t.Run("Queued", func(t *testing.T) {
		check := liveQueuedChecker(f.queueStore, liveRunChecker(f.dagRunRepository))
		require.NoError(t, f.queueStore.Enqueue(f.ctx, "bench-a", queuedomain.QueuePriorityLow, run))

		busy, err := check(f.ctx, f.dag)
		require.NoError(t, err)
		assert.True(t, busy)
	})
}

// fixedProfile resolves every DAG's default profile to one name.
type fixedProfile string

func (p fixedProfile) ResolveProfile(context.Context, string) (string, error) {
	return string(p), nil
}

// Catchup leaves a slot to a backfill that holds it under the DAG's default
// profile, whose schedule is the only one that fires.
func TestGuardCatchupSlotUsesTheDefaultProfile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	schedule, err := ir.NewCronSchedule("0 2 * * *")
	require.NoError(t, err)
	schedule.Profile = "prod"
	dag := &ir.DAG{Name: "etl", Schedule: []ir.Schedule{schedule}}
	repository := testutil.NewFileDAGRunRepository(filepath.Join(dir, "dag-runs"), persis.DAGRunRepositoryOptions{
		SlotIndex: slotindex.New(filepath.Join(dir, "slot-index")),
		Location:  time.UTC,
	})
	cfg := &config.Config{}
	cfg.Core.Location = time.UTC
	s := &Scheduler{
		dagExecutor:      &DAGExecutor{profileResolver: fixedProfile("prod")},
		backfills:        &backfill.Dispatcher{Store: filebackfill.New(filepath.Join(dir, "backfills"))},
		dagRunRepository: repository,
		config:           cfg,
	}
	slot := time.Date(2026, 10, 1, 2, 0, 0, 0, time.UTC)
	attempt, err := repository.CreateAttempt(ctx, dag, time.Now(), "backfill-run", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{
		Name: dag.Name, DAGRunID: "backfill-run", AttemptID: attempt.ID(), Status: ir.Queued,
		ScheduleTime: slot.Format(time.RFC3339), TriggerType: ir.TriggerTypeBackfill, BackfillID: "bf123456", ProfileName: "prod",
	}))
	require.NoError(t, attempt.Close(ctx))

	enqueued := false
	held, err := s.guardCatchupSlot(ctx, DAGEntry{DAG: dag, DefinitionID: "etl"}, slot, func() error {
		enqueued = true
		return nil
	})
	require.NoError(t, err)
	assert.True(t, held)
	assert.False(t, enqueued)

	held, err = s.guardCatchupSlot(ctx, DAGEntry{DAG: dag, DefinitionID: "etl"}, slot.AddDate(0, 0, 1), func() error {
		enqueued = true
		return nil
	})
	require.NoError(t, err)
	assert.False(t, held)
	assert.True(t, enqueued, "a slot no backfill holds is queued")
}

// A backfill's DAG is gone once its file is deleted or defines another DAG,
// and disabled while its file, or the base config, disables it.
func TestBackfillDAGState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Paths.DAGsDir = dir
	cfg.Paths.BaseConfig = filepath.Join(dir, "base.yaml")
	cfg.Paths.CalendarsDir = filepath.Join(dir, "calendars")
	s := &Scheduler{config: cfg, scope: configScope(cfg)}
	record := &backfill.Record{DAGName: "etl", DAGFile: filepath.Join(dir, "etl.yaml")}
	write := func(path, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	expect := func(want backfill.DAGState, msg string) {
		t.Helper()
		state, err := s.backfillDAGState(ctx, record)
		require.NoError(t, err)
		assert.Equal(t, want, state, msg)
	}
	const steps = "steps:\n  - run: echo hi\n"

	write(record.DAGFile, "name: etl\n"+steps)
	expect(backfill.DAGPresent, "the file defines the DAG")

	write(record.DAGFile, "name: etl\ndisabled: true\n"+steps)
	expect(backfill.DAGDisabled, "the file disables the DAG")

	// The state reads no calendar, so one that does not load hides nothing.
	write(record.DAGFile, "name: etl\ndisabled: true\ncalendar: gone\nschedule: \"0 9 * * *\"\n"+steps)
	expect(backfill.DAGDisabled, "a calendar that does not load")

	write(cfg.Paths.BaseConfig, "disabled: true\n")
	write(record.DAGFile, "name: etl\n"+steps)
	expect(backfill.DAGDisabled, "the base config disables the DAG")

	write(record.DAGFile, "name: renamed\n"+steps)
	expect(backfill.DAGGone, "the file defines another DAG")

	require.NoError(t, os.Remove(record.DAGFile))
	expect(backfill.DAGGone, "the file is gone")
}

// The end of a run of a DAG with an open backfill advances that DAG's
// backfills at once, not at the next dispatch interval. A run end of another
// DAG advances nothing, and the backfills of other DAGs wait for the interval.
func TestBackfillAdvancesWhenItsRunEnds(t *testing.T) {
	t.Parallel()
	store := newCallRecordingStore("etl", "report")
	s := startTestBackfillDispatcher(t, store)
	store.expect(t, time.Second, "open", "lock etl", "lock report", "summaries")

	time.Sleep(backfillWakeGap)
	s.wakeBackfills("other")
	store.expectNone(t, 200*time.Millisecond)

	s.wakeBackfills("etl")
	s.wakeBackfills("etl")
	store.expect(t, time.Second, "open", "lock etl")
	store.expectNone(t, 200*time.Millisecond)
}

// Run ends that keep coming do not keep the dispatcher busy: an advance they
// wake waits at least backfillWakeGap after the one before.
func TestBackfillWakesKeepAGap(t *testing.T) {
	t.Parallel()
	store := newCallRecordingStore("etl")
	s := startTestBackfillDispatcher(t, store)
	store.expect(t, time.Second, "open", "lock etl", "summaries")

	s.wakeBackfills("etl")
	store.expectNone(t, backfillWakeGap/2)
	store.expect(t, 2*backfillWakeGap, "open", "lock etl")
}

// startTestBackfillDispatcher runs the backfill dispatch loop of a scheduler
// whose backfills are kept in store, until the test ends.
func startTestBackfillDispatcher(t *testing.T, store *callRecordingStore) *Scheduler {
	t.Helper()
	s := &Scheduler{
		backfills:     &backfill.Dispatcher{Store: store},
		backfillWakes: newBackfillWakes(),
		quit:          make(chan any),
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.startBackfillDispatcher(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return s
}

// callRecordingStore holds one open backfill for each of its DAGs and records
// the calls a tick makes: the read of the open backfills, the lock of each
// DAG it advances, and the read of the summaries that ends a full tick. Every
// lock fails, so a tick advances nothing.
type callRecordingStore struct {
	backfill.Store
	records []*backfill.Record
	calls   chan string
}

func newCallRecordingStore(dagNames ...string) *callRecordingStore {
	store := &callRecordingStore{calls: make(chan string, 32)}
	for _, name := range dagNames {
		store.records = append(store.records, &backfill.Record{ID: "bf-" + name, DAGName: name})
	}
	return store
}

func (s *callRecordingStore) Open(context.Context) ([]*backfill.Record, error) {
	s.calls <- "open"
	return s.records, nil
}

func (s *callRecordingStore) LockDAG(_ context.Context, dagName string) (func(), error) {
	s.calls <- "lock " + dagName
	return nil, errors.New("locked")
}

func (s *callRecordingStore) Summaries(context.Context) ([]backfill.Summary, error) {
	s.calls <- "summaries"
	return nil, nil
}

// expect requires the next calls to be want, each within the given time.
func (s *callRecordingStore) expect(t *testing.T, within time.Duration, want ...string) {
	t.Helper()
	for _, call := range want {
		select {
		case got := <-s.calls:
			require.Equal(t, call, got)
		case <-time.After(within):
			require.Failf(t, "missing call", "no %q within %v", call, within)
		}
	}
}

// expectNone requires no call within the given time.
func (s *callRecordingStore) expectNone(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case got := <-s.calls:
		require.Failf(t, "unexpected call", "%q", got)
	case <-time.After(within):
	}
}
