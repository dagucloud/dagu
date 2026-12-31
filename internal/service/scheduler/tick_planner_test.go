// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
	filedag "github.com/dagucloud/dagu/v3/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/testutil"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockStateStore struct {
	state   *schedulerstate.State
	catchup map[string][]time.Time
	loadErr error
	saveErr error
	// catchupErr fails each SaveCatchup, which catchupWrites counts.
	catchupErr    error
	mu            sync.Mutex
	saved         []*schedulerstate.State
	catchupWrites int
	onSave        func(*schedulerstate.State)
	// onSaveCatchup runs during each SaveCatchup, after the slots are kept.
	onSaveCatchup func()
}

func (m *mockStateStore) Load(_ context.Context) (*schedulerstate.State, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.loadErr != nil {
		return nil, m.loadErr
	}
	if m.state == nil {
		return &schedulerstate.State{
			DAGs: make(map[string]schedulerstate.DAGWatermark),
		}, nil
	}
	return schedulerstate.Clone(m.state), nil
}

func (m *mockStateStore) LoadDAG(ctx context.Context, dag string) (schedulerstate.DAGWatermark, error) {
	state, err := m.Load(ctx)
	if err != nil {
		return schedulerstate.DAGWatermark{}, err
	}
	return state.DAGs[dag], nil
}

func (m *mockStateStore) Save(_ context.Context, state *schedulerstate.State) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.saveErr != nil {
		return m.saveErr
	}
	m.saved = append(m.saved, schedulerstate.Clone(state))
	if m.onSave != nil {
		m.onSave(state)
	}
	return nil
}

func (m *mockStateStore) LoadCatchup(context.Context) (map[string][]time.Time, error) {
	return m.savedCatchup(), nil
}

func (m *mockStateStore) SaveCatchup(_ context.Context, slots map[string][]time.Time) error {
	m.mu.Lock()
	m.catchupWrites++
	err := m.catchupErr
	if err == nil {
		m.catchup = maps.Clone(slots)
	}
	onSaveCatchup := m.onSaveCatchup
	m.mu.Unlock()
	if onSaveCatchup != nil {
		onSaveCatchup()
	}
	return err
}

func (m *mockStateStore) savedCatchup() map[string][]time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.catchup)
}

func (m *mockStateStore) catchupWriteCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.catchupWrites
}

func (m *mockStateStore) saveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.saved)
}

func (m *mockStateStore) lastSaved() *schedulerstate.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.saved) == 0 {
		return nil
	}
	return schedulerstate.Clone(m.saved[len(m.saved)-1])
}

func newMockState(lastTick time.Time) *schedulerstate.State {
	return &schedulerstate.State{
		LastTick: lastTick,
		DAGs:     make(map[string]schedulerstate.DAGWatermark),
	}
}

func newHourlyCatchupDAG(t *testing.T, name string) *ir.DAG {
	t.Helper()
	return &ir.DAG{
		Name:          name,
		CatchupWindow: 6 * time.Hour,
		Schedule:      []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
}

func testDAGEntries(dags ...*ir.DAG) []DAGEntry {
	entries := make([]DAGEntry, 0, len(dags))
	for _, dag := range dags {
		entries = append(entries, DAGEntry{DefinitionID: dag.SuspendFlagName(), DAG: dag})
	}
	return entries
}

type testProfileResolver struct {
	profile string
	err     error
	dagName string
}

func (r *testProfileResolver) ResolveProfile(_ context.Context, dagName string) (string, error) {
	r.dagName = dagName
	return r.profile, r.err
}

func mustParseProfileSchedule(t *testing.T, expr, profile string) ir.Schedule {
	t.Helper()
	schedule := mustParseSchedule(t, expr)
	schedule.Profile = profile
	return schedule
}

func newTestTickPlanner(store schedulerstate.Store) (*TickPlanner, chan DAGChangeEvent) {
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		RunExists: func(_ context.Context, _ *ir.DAG, _ string) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})
	return tp, eventCh
}

func TestResumePreservesPending(t *testing.T) {
	t.Parallel()

	for _, policy := range []ir.OverlapPolicy{ir.OverlapPolicyAll, ir.OverlapPolicyLatest} {
		t.Run(string(policy), func(t *testing.T) {
			base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
			wake := base.Add(10 * time.Minute)
			store := &mockStateStore{state: newMockState(base.Add(-2 * time.Minute))}
			planner, _ := newTestTickPlanner(store)
			planner.cfg.Clock = func() time.Time { return base }
			planner.cfg.Location = time.UTC
			running := true
			planner.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return running, nil }
			planner.cfg.Enqueue = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error { return nil }
			dag := &ir.DAG{Name: "pending", CatchupWindow: 3 * time.Minute, OverlapPolicy: policy,
				Schedule: []ir.Schedule{mustParseSchedule(t, "* * * * *")}}
			require.NoError(t, planner.Init(t.Context(), testDAGEntries(dag)))
			planner.resume(t.Context(), wake)
			planner.resume(t.Context(), wake)
			require.Empty(t, planner.Plan(t.Context(), wake), "active work must defer catchup")
			planner.Advance(wake)
			running = false
			want := []time.Time{base.Add(-time.Minute), base, wake.Add(-2 * time.Minute), wake.Add(-time.Minute), wake}
			if policy == ir.OverlapPolicyLatest {
				want = []time.Time{wake}
			}
			for i, scheduled := range want {
				tick := wake.Add(time.Duration(i+1) * time.Minute)
				runs := planner.Plan(t.Context(), tick)
				require.Len(t, runs, 1)
				require.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
				require.True(t, scheduled.Equal(runs[0].ScheduledTime), "slot %d: %s", i, runs[0].ScheduledTime)
				planner.DispatchRun(t.Context(), runs[0])
				planner.Advance(tick)
			}
			// All recovered slots were consumed once; the next run is a new live slot.
			next := wake.Add(time.Duration(len(want)+1) * time.Minute)
			runs := planner.Plan(t.Context(), next)
			require.Len(t, runs, 1)
			require.Equal(t, ir.TriggerTypeScheduler, runs[0].TriggerType)
			require.True(t, next.Equal(runs[0].ScheduledTime))
		})
	}
}

func TestCatchupBufferLimit(t *testing.T) {
	t.Parallel()

	const gap = 10
	for _, path := range []string{"resume", "update"} {
		for _, policy := range []ir.OverlapPolicy{ir.OverlapPolicyAll, ir.OverlapPolicySkip, ir.OverlapPolicyLatest} {
			for _, pending := range []int{2, DefaultMaxBufferItems - gap, DefaultMaxBufferItems - 1, DefaultMaxBufferItems} {
				t.Run(fmt.Sprintf("%s/%s/%d", path, policy, pending), func(t *testing.T) {
					base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
					now := base
					store := &mockStateStore{state: newMockState(base.Add(-time.Duration(pending) * time.Minute))}
					planner, _ := newTestTickPlanner(store)
					planner.cfg.Clock = func() time.Time { return now }
					planner.cfg.Enqueue = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error {
						return errors.New("enqueue failed")
					}
					dag := &ir.DAG{Name: "buffer-limit", CatchupWindow: 48 * time.Hour, OverlapPolicy: policy,
						Schedule: []ir.Schedule{mustParseSchedule(t, "* * * * *")}}
					require.NoError(t, planner.Init(t.Context(), testDAGEntries(dag)))
					planner.Advance(base)
					now = base.Add(gap * time.Minute)
					for range 2 {
						switch path {
						case "resume":
							planner.resume(t.Context(), now)
						case "update":
							updated := *dag
							updated.Timeout = time.Minute
							planner.entryMu.Lock()
							planner.applyEvent(t.Context(), DAGChangeEvent{Type: DAGChangeUpdated, DAGEntry: DAGEntry{DAG: &updated}})
							planner.entryMu.Unlock()
						}
					}

					// Recovery retains the newest slots once, including when the buffer fills.
					count := min(pending+gap, DefaultMaxBufferItems)
					if policy == ir.OverlapPolicyLatest {
						count = 1
					}
					planner.Flush(t.Context())
					if count < pending+gap {
						// Persist discarded slots without consuming the retained backlog.
						want := now.Add(-time.Duration(count) * time.Minute)
						require.True(t, want.Equal(store.lastSaved().DAGs[dag.Name].LastScheduledTime), "discarded slots must advance the checkpoint to %s", want)
					}

					// A failed enqueue must preserve the first retained slot for retry.
					runs := planner.Plan(t.Context(), now)
					require.Len(t, runs, 1)
					planner.DispatchRun(t.Context(), runs[0])
					planner.Advance(now)
					planner.cfg.Enqueue = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error { return nil }

					for i := range count {
						tick := now.Add(time.Duration(i+1) * time.Minute)
						runs := planner.Plan(t.Context(), tick)
						require.Len(t, runs, 1)
						require.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
						want := now.Add(time.Duration(i-count+1) * time.Minute)
						require.True(t, want.Equal(runs[0].ScheduledTime), "slot %d: got %s, want %s", i, runs[0].ScheduledTime, want)
						planner.DispatchRun(t.Context(), runs[0])
						planner.Advance(tick)
					}
					runs = planner.Plan(t.Context(), now.Add(time.Duration(count+1)*time.Minute))
					require.Len(t, runs, 1)
					require.Equal(t, ir.TriggerTypeScheduler, runs[0].TriggerType)
				})
			}
		}
	}
}

func TestCatchupTimezone(t *testing.T) {
	t.Parallel()

	location, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	wake := time.Date(2026, 1, 2, 10, 0, 0, 0, location).UTC()
	checkpoint := wake.Add(-2 * time.Hour)
	for _, path := range []string{"init", "update", "resume"} {
		for _, expression := range []string{"0 9 * * *", "CRON_TZ=UTC 0 0 * * *"} {
			t.Run(path+"/"+expression, func(t *testing.T) {
				now := checkpoint
				if path == "init" {
					now = wake
				}
				planner, _ := newTestTickPlanner(&mockStateStore{state: newMockState(checkpoint)})
				planner.cfg.Clock = func() time.Time { return now }
				planner.cfg.Location = location
				dag := &ir.DAG{Name: "local-morning", CatchupWindow: 4 * time.Hour, OverlapPolicy: ir.OverlapPolicyLatest,
					Schedule: []ir.Schedule{mustParseSchedule(t, expression)}}
				require.NoError(t, planner.Init(t.Context(), testDAGEntries(dag)))
				now = wake
				switch path {
				case "update":
					planner.entryMu.Lock()
					planner.applyEvent(t.Context(), DAGChangeEvent{Type: DAGChangeUpdated, DAGEntry: DAGEntry{DAG: dag}})
					planner.entryMu.Unlock()
				case "resume":
					planner.resume(t.Context(), now)
				}
				// A UTC checkpoint at 08:00 JST must recover the missed 09:00 JST run.
				runs := planner.Plan(t.Context(), now)
				require.Len(t, runs, 1)
				require.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
				require.True(t, wake.Add(-time.Hour).Equal(runs[0].ScheduledTime))
			})
		}
	}
}

func TestTickPlanner_InitNoStateStore(t *testing.T) {
	t.Parallel()
	tp := NewTickPlanner(TickPlannerConfig{})
	err := tp.Init(context.Background(), nil)
	require.NoError(t, err)
}

func TestTickPlanner_InitLoadError(t *testing.T) {
	t.Parallel()
	store := &mockStateStore{loadErr: errors.New("disk error")}
	tp, _ := newTestTickPlanner(store)

	err := tp.Init(context.Background(), nil)
	require.NoError(t, err) // non-fatal
	// Falls back to empty state on load error
	tp.mu.RLock()
	require.NotNil(t, tp.watermarkState)
	require.NotNil(t, tp.watermarkState.DAGs)
	tp.mu.RUnlock()
}

func TestTickPlanner_InitSkipsEntriesWithoutDAGs(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{})
	require.NoError(t, tp.Init(context.Background(), []DAGEntry{{DefinitionID: "invalid.yaml"}}))
	assert.Empty(t, tp.entries)
	assert.Empty(t, tp.buffers)
}

func TestTickPlanner_InitWithMissedRuns(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}
	tp, _ := newTestTickPlanner(store)

	dag := newHourlyCatchupDAG(t, "test-dag")
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	buf, ok := tp.buffers["test-dag"]
	require.True(t, ok)
	// Should have 3 missed: 10:00, 11:00, 12:00
	require.Equal(t, 3, buf.Len())
}

// A planner with no saved tick whose DAGs came to be scheduled at 10:30, as
// those of a namespace created then, replays only the slots after that time.
// It records no outage: no scheduler that ran them was down.
func TestTickPlanner_InitReplaysSinceScheduled(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{})
	tp.cfg.scheduledSince = time.Date(2026, 2, 7, 10, 30, 0, 0, time.UTC)
	periods := &periodRecorder{}
	tp.cfg.Periods = periods

	dag := newHourlyCatchupDAG(t, "test-dag")
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	buf, ok := tp.buffers["test-dag"]
	require.True(t, ok)
	// 11:00 and 12:00; the six-hour window alone reaches back to 07:00.
	require.Equal(t, 2, buf.Len())
	recorded, _, err := periods.Ended(t.Context(), "")
	require.NoError(t, err)
	assert.Empty(t, recorded)
}

func TestTickPlanner_Advance(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	tickTime := time.Date(2026, 2, 7, 13, 0, 0, 0, time.UTC)
	tp.Advance(tickTime)

	tp.mu.RLock()
	require.Equal(t, tickTime, tp.watermarkState.LastTick)
	tp.mu.RUnlock()
}

func TestTickPlanner_AdvanceBeforeInit(t *testing.T) {
	t.Parallel()

	tp := NewTickPlanner(TickPlannerConfig{})
	// Init must be called before Advance to set watermarkState.
	// This test verifies Init+Advance works with all-default config.
	require.NoError(t, tp.Init(context.Background(), nil))
	tp.Advance(time.Now())
}

func TestTickPlanner_FlushWritesSnapshot(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	tickTime := time.Date(2026, 2, 7, 13, 0, 0, 0, time.UTC)
	tp.Advance(tickTime)
	tp.Flush(context.Background())

	saved := store.lastSaved()
	require.NotNil(t, saved)
	require.Equal(t, tickTime, saved.LastTick)
}

func TestTickPlanner_FlushHandlesSaveError(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{saveErr: errors.New("write error")}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	tp.Advance(time.Now())
	tp.Flush(context.Background())

	assert.Nil(t, store.lastSaved())
}

func TestTickPlanner_FlushWritesCurrentSnapshot(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	tp.Flush(context.Background())
	assert.NotNil(t, store.lastSaved())
}

// heldStateStore holds the save of the snapshot taken at holdTick until
// release closes, to keep a flush between its snapshot and its save.
type heldStateStore struct {
	mockStateStore
	holdTick time.Time
	held     chan struct{}
	release  chan struct{}
}

func (s *heldStateStore) Save(ctx context.Context, state *schedulerstate.State) error {
	if state.LastTick.Equal(s.holdTick) {
		close(s.held)
		<-s.release
	}
	return s.mockStateStore.Save(ctx, state)
}

// A flush that snapshots later must save later, or the older snapshot stays
// on disk until the next flush.
func TestTickPlanner_FlushSavesInSnapshotOrder(t *testing.T) {
	t.Parallel()

	first := time.Date(2026, 2, 7, 13, 0, 0, 0, time.UTC)
	second := first.Add(time.Minute)
	store := &heldStateStore{holdTick: first, held: make(chan struct{}), release: make(chan struct{})}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(t.Context(), nil))

	tp.Advance(first)
	firstDone := make(chan struct{})
	go func() {
		tp.Flush(t.Context())
		close(firstDone)
	}()
	<-store.held

	tp.Advance(second)
	secondDone := make(chan struct{})
	go func() {
		tp.Flush(t.Context())
		close(secondDone)
	}()
	// Give the later flush time to overtake the held one.
	select {
	case <-secondDone:
	case <-time.After(100 * time.Millisecond):
	}
	close(store.release)
	<-firstDone
	<-secondDone

	assert.Equal(t, second, store.lastSaved().LastTick)
}

// Events already queued, as one directory refresh sends them, are saved
// together, and a lone event is still saved without waiting for the
// periodic flush.
func TestTickPlanner_DrainSavesQueuedEventsOnce(t *testing.T) {
	t.Parallel()

	const queued = 200
	store := &mockStateStore{}
	tp, eventCh := newTestTickPlanner(store)
	require.NoError(t, tp.Init(t.Context(), nil))
	savesAfterInit := len(store.saved)

	addEvent := func(name string) DAGChangeEvent {
		return DAGChangeEvent{Type: DAGChangeAdded, DAGEntry: DAGEntry{DAG: &ir.DAG{
			Name:     name,
			Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		}}}
	}
	for i := range queued {
		eventCh <- addEvent(fmt.Sprintf("dag-%d", i))
	}
	savedDAGs := func() int {
		saved := store.lastSaved()
		if saved == nil {
			return 0
		}
		return len(saved.DAGs)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tp.Start(ctx)
	require.Eventually(t, func() bool { return savedDAGs() == queued }, 2*time.Second, 5*time.Millisecond)
	store.mu.Lock()
	burstSaves := len(store.saved) - savesAfterInit
	store.mu.Unlock()
	assert.Equal(t, 1, burstSaves)

	eventCh <- addEvent("lone-dag")
	require.Eventually(t, func() bool { return savedDAGs() == queued+1 }, 2*time.Second, 5*time.Millisecond)
}

func TestTickPlanner_PlanCatchupDispatches(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)),
	}
	tp, _ := newTestTickPlanner(store)

	dag := newHourlyCatchupDAG(t, "my-dag")
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	// Should have one catchup run (drains one per tick)
	assert.Len(t, runs, 1)
	assert.Equal(t, "my-dag", runs[0].DAG.Name)
	assert.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
}

func TestTickPlanner_PlanCatchupSkipOverlap(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)),
	}

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return true, nil // DAG is always running
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: eventCh,
	})

	dag := newHourlyCatchupDAG(t, "skip-dag")
	dag.OverlapPolicy = ir.OverlapPolicySkip
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	initialLen := tp.buffers["skip-dag"].Len()

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	// Should have skipped (popped without returning a run)
	assert.Len(t, runs, 0)
	// Buffer should be shorter by one (item was popped/discarded)
	if buf, ok := tp.buffers["skip-dag"]; ok {
		assert.Equal(t, initialLen-1, buf.Len())
	}
}

func TestTickPlanner_PlanLiveRun(t *testing.T) {
	t.Parallel()

	// Create a planner with no catchup, just a live schedule
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: eventCh,
	})

	dag := &ir.DAG{
		Name:     "live-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	// Tick at 12:00 — hourly schedule should fire
	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	assert.Len(t, runs, 1)
	assert.Equal(t, "live-dag", runs[0].DAG.Name)
	assert.Equal(t, ir.TriggerTypeScheduler, runs[0].TriggerType)
}

func TestTickPlanner_PlanEveryInterval(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return start
		},
		Events: eventCh,
	})

	schedule, err := ir.NewCronSchedule("@every 2m")
	require.NoError(t, err)
	dag := &ir.DAG{
		Name:     "every-dag",
		Schedule: []ir.Schedule{schedule},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	// The epoch-aligned two-minute grid lands on every other minute tick.
	for i, wantRun := range []bool{true, false, true} {
		tick := start.Add(time.Duration(i) * time.Minute)
		runs := tp.Plan(context.Background(), tick)
		if !wantRun {
			assert.Empty(t, runs, "tick %s", tick)
			continue
		}
		require.Len(t, runs, 1, "tick %s", tick)
		assert.True(t, tick.Equal(runs[0].ScheduledTime), "tick %s: got %s", tick, runs[0].ScheduledTime)
	}
}

func TestTickPlanner_PlanSuspendedDAGSkipped(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return true, nil // Always suspended
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: eventCh,
	})

	dag := &ir.DAG{
		Name:     "suspended-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0)
}

// A tick decides the suspension of every DAG from one read, except a DAG
// with a stop or restart due: those runs start with no check of their own,
// so the DAG is checked as they are planned.
func TestTickPlanner_PlanReadsSuspensionOnce(t *testing.T) {
	t.Parallel()

	hourly := mustParseSchedule(t, "0 * * * *")
	reads := 0
	var checked []string
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, name string) (bool, error) {
			checked = append(checked, name)
			return name == "restart", nil
		},
		SuspensionSnapshot: func(context.Context) (IsSuspendedFunc, error) {
			reads++
			return func(_ context.Context, name string) (bool, error) { return name == "suspended", nil }, nil
		},
		Clock:    func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Location: time.UTC,
		Events:   make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(
		&ir.DAG{Name: "start", Schedule: []ir.Schedule{hourly}},
		&ir.DAG{Name: "suspended", Schedule: []ir.Schedule{hourly}},
		&ir.DAG{Name: "restart", RestartSchedule: []ir.Schedule{hourly}},
	)))
	checked = nil

	runs := tp.Plan(t.Context(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))

	require.Len(t, runs, 1)
	assert.Equal(t, "start", runs[0].DAG.Name)
	assert.Equal(t, 1, reads)
	assert.Equal(t, []string{"restart"}, checked)
}

// A tick whose read of the suspensions fails checks each DAG on its own: a
// DAG whose check fails starts nothing, and the others start.
func TestTickPlanner_PlanSuspensionReadFailure(t *testing.T) {
	t.Parallel()

	hourly := mustParseSchedule(t, "0 * * * *")
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, name string) (bool, error) {
			if name == "unreadable" {
				return false, errors.New("read suspend flag")
			}
			return false, nil
		},
		SuspensionSnapshot: func(context.Context) (IsSuspendedFunc, error) {
			return nil, errors.New("read suspend flags")
		},
		Clock:    func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Location: time.UTC,
		Events:   make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(
		&ir.DAG{Name: "readable", Schedule: []ir.Schedule{hourly}},
		&ir.DAG{Name: "unreadable", Schedule: []ir.Schedule{hourly}},
	)))

	runs := tp.Plan(t.Context(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))

	require.Len(t, runs, 1)
	assert.Equal(t, "readable", runs[0].DAG.Name)
}

func TestTickPlanner_PlanSuspendedCatchupDropsBufferAndAdvancesWatermark(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return true, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return now
		},
		Events: eventCh,
	})

	dag := newHourlyCatchupDAG(t, "suspended-catchup-dag")
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))
	_, ok := tp.buffers[dag.Name]
	require.True(t, ok, "catchup buffer should exist before planning while suspended")

	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0)
	_, ok = tp.buffers[dag.Name]
	assert.False(t, ok, "catchup buffer should be cleared while suspended")

	tp.mu.RLock()
	wm, ok := tp.watermarkState.DAGs[dag.Name]
	tp.mu.RUnlock()
	require.True(t, ok)
	assert.Equal(t, now, wm.LastScheduledTime)
}

func TestTickPlanner_ApplyEvent_Added(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	newDAG := &ir.DAG{
		Name:     "new-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}

	tp.entryMu.Lock()
	tp.applyEvent(context.Background(), DAGChangeEvent{
		Type:     DAGChangeAdded,
		DAGEntry: DAGEntry{DAG: newDAG},
	})
	tp.entryMu.Unlock()

	// Verify entry was added
	_, ok := tp.entries["new-dag"]
	assert.True(t, ok, "new-dag should be in entries")

	// Watermark should be set for new DAG
	tp.mu.RLock()
	_, hasWM := tp.watermarkState.DAGs["new-dag"]
	tp.mu.RUnlock()
	assert.True(t, hasWM, "watermark should be set for new DAG")
}

func TestTickPlanner_ApplyEvent_Deleted(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)

	dag := &ir.DAG{
		Name:     "del-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	// Verify it exists
	_, ok := tp.entries["del-dag"]
	require.True(t, ok)

	tp.entryMu.Lock()
	tp.applyEvent(context.Background(), DAGChangeEvent{
		Type:     DAGChangeDeleted,
		DAGEntry: DAGEntry{DAG: dag},
	})
	tp.entryMu.Unlock()

	// Verify entry was removed
	_, ok = tp.entries["del-dag"]
	assert.False(t, ok, "del-dag should be removed from entries")

	tp.mu.RLock()
	_, hasWM := tp.watermarkState.DAGs["del-dag"]
	tp.mu.RUnlock()
	assert.True(t, hasWM, "del-dag watermark should be retained during the rewrite grace window")
}

func TestTickPlanner_DeletedWatermarkExpiresAfterGraceWindow(t *testing.T) {
	t.Parallel()

	const graceWindow = 2 * time.Minute

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	clock := now
	eventCh := make(chan DAGChangeEvent, 256)
	store := &mockStateStore{}
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		RunExists: func(_ context.Context, _ *ir.DAG, _ string) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return clock
		},
		Events: eventCh,
	})

	dag := &ir.DAG{
		Name:     "deleted-after-grace",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	tp.entryMu.Lock()
	tp.applyEvent(context.Background(), DAGChangeEvent{
		Type:     DAGChangeDeleted,
		DAGEntry: DAGEntry{DAG: dag},
	})
	tp.entryMu.Unlock()

	tp.mu.RLock()
	_, hasWM := tp.watermarkState.DAGs[dag.Name]
	tp.mu.RUnlock()
	require.True(t, hasWM, "watermark should remain available during the rewrite grace window")

	clock = now.Add(graceWindow + time.Second)
	tp.Plan(context.Background(), clock)
	tp.Flush(context.Background())

	tp.mu.RLock()
	_, hasWM = tp.watermarkState.DAGs[dag.Name]
	tp.mu.RUnlock()
	assert.False(t, hasWM, "watermark should be pruned after the grace window expires")

	saved := store.lastSaved()
	require.NotNil(t, saved)
	_, hasPersisted := saved.DAGs[dag.Name]
	assert.False(t, hasPersisted, "expired deleted watermark should not be persisted")
}

func TestTickPlanner_ApplyEvent_Updated(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}
	tp, _ := newTestTickPlanner(store)

	dag := newHourlyCatchupDAG(t, "upd-dag")
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	// Should have a buffer from init
	_, hasBuf := tp.buffers["upd-dag"]
	require.True(t, hasBuf)

	// Send Updated event with different schedule
	updatedDAG := &ir.DAG{
		Name:          "upd-dag",
		CatchupWindow: 6 * time.Hour,
		Schedule:      []ir.Schedule{mustParseSchedule(t, "*/30 * * * *")}, // changed schedule
	}

	tp.entryMu.Lock()
	tp.applyEvent(context.Background(), DAGChangeEvent{
		Type:     DAGChangeUpdated,
		DAGEntry: DAGEntry{DAG: updatedDAG},
	})
	tp.entryMu.Unlock()

	// Entry should be updated
	entry, ok := tp.entries["upd-dag"]
	require.True(t, ok)
	assert.Equal(t, "*/30 * * * *", entry.DAG.Schedule[0].Expression)
}

func TestUpdatePreservesPending(t *testing.T) {
	t.Parallel()

	for _, change := range []string{"timeout", "latest", "latest-gap", "disabled", "removed", "schedule"} {
		t.Run(change, func(t *testing.T) {
			base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
			now := base
			planner, _ := newTestTickPlanner(&mockStateStore{state: newMockState(base.Add(-2 * time.Minute))})
			planner.cfg.Clock = func() time.Time { return now }
			planner.cfg.Location = time.UTC
			planner.cfg.Enqueue = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error { return nil }
			dag := &ir.DAG{Name: "updated", CatchupWindow: time.Hour, OverlapPolicy: ir.OverlapPolicyAll,
				Schedule: []ir.Schedule{mustParseSchedule(t, "* * * * *")}}
			if change == "schedule" {
				dag.Schedule = []ir.Schedule{mustParseSchedule(t, "59 * * * *"), mustParseSchedule(t, "0 * * * *")}
			}
			require.NoError(t, planner.Init(t.Context(), testDAGEntries(dag)))
			// Pending work survives later global checkpoints and unrelated definition edits.
			now = base.Add(time.Minute)
			planner.Advance(now)
			updated := *dag
			updated.Timeout = 10 * time.Minute
			want := []time.Time{base.Add(-time.Minute), base}
			switch change {
			case "latest":
				updated.OverlapPolicy = ir.OverlapPolicyLatest
				want = []time.Time{base}
			case "latest-gap":
				updated.OverlapPolicy = ir.OverlapPolicyLatest
				updated.CatchupWindow = 48 * time.Hour
				now = base.Add(updated.CatchupWindow)
				want = []time.Time{now}
			case "disabled":
				updated.CatchupWindow = 0
				want = nil
			case "removed":
				updated.Schedule = nil
				want = nil
			case "schedule":
				updated.Schedule = []ir.Schedule{mustParseSchedule(t, "0 * * * *")}
				want = []time.Time{base}
			}
			planner.entryMu.Lock()
			planner.applyEvent(t.Context(), DAGChangeEvent{Type: DAGChangeUpdated,
				DAGEntry: DAGEntry{DAG: &updated, DefinitionID: "updated"}})
			planner.entryMu.Unlock()
			for _, scheduled := range want {
				now = now.Add(time.Minute)
				runs := planner.Plan(t.Context(), now)
				require.Len(t, runs, 1)
				require.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
				require.True(t, scheduled.Equal(runs[0].ScheduledTime))
				require.Same(t, &updated, runs[0].DAG)
				planner.DispatchRun(t.Context(), runs[0])
				planner.Advance(now)
			}
			now = now.Add(time.Minute)
			runs := planner.Plan(t.Context(), now)
			if change == "removed" || change == "schedule" {
				require.Empty(t, runs)
			} else {
				require.Len(t, runs, 1)
				require.Equal(t, ir.TriggerTypeScheduler, runs[0].TriggerType)
				require.True(t, now.Equal(runs[0].ScheduledTime))
			}
		})
	}
}

// A flush writes the state only once a watermark or the last tick changed.
func TestTickPlanner_FlushSkipsUnchangedState(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(t.Context(), nil))
	saves := func() int {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.saved)
	}
	tp.Flush(t.Context())
	flushed := saves()
	tp.Flush(t.Context())
	assert.Equal(t, flushed, saves())

	tp.Advance(time.Date(2026, 1, 1, 0, 1, 0, 0, time.UTC))
	tp.Flush(t.Context())
	assert.Equal(t, flushed+1, saves())
}

// A change sent as several events, such as one refresh, is saved once after
// its last event, even when the queue empties between its events.
func TestTickPlanner_DrainSavesAChangeAfterItsLastEvent(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, eventCh := newTestTickPlanner(store)
	require.NoError(t, tp.Init(t.Context(), nil))
	saves := func() int {
		store.mu.Lock()
		defer store.mu.Unlock()
		return len(store.saved)
	}
	savesAfterInit := saves()
	addEvent := func(name string, more bool) DAGChangeEvent {
		return DAGChangeEvent{Type: DAGChangeAdded, More: more, DAGEntry: DAGEntry{DAG: &ir.DAG{
			Name:     name,
			Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		}}}
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tp.Start(ctx)
	eventCh <- addEvent("first", true)
	require.Eventually(t, func() bool {
		tp.entryMu.Lock()
		defer tp.entryMu.Unlock()
		_, ok := tp.entries["first"]
		return ok
	}, 2*time.Second, 5*time.Millisecond)
	// Leave the drainer time to save early, which it must not do.
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, savesAfterInit, saves(), "a change must not be saved before its last event")

	eventCh <- addEvent("last", false)
	require.Eventually(t, func() bool {
		saved := store.lastSaved()
		return saved != nil && len(saved.DAGs) == 2
	}, 2*time.Second, 5*time.Millisecond)
	assert.Equal(t, savesAfterInit+1, saves())
}

// State a restart cannot rebuild from the DAG files is saved before the next
// event, even inside a change. Other state waits for the change to end.
func TestTickPlanner_DrainSavesUnrebuildableStateAtOnce(t *testing.T) {
	t.Parallel()

	hourly := mustParseSchedule(t, "0 * * * *")
	halfHourly := mustParseSchedule(t, "*/30 * * * *")
	tests := []struct {
		name    string
		initial *ir.DAG
		// prior is applied first, in the same unsaved change.
		prior   *DAGChangeEvent
		event   DAGChangeEvent
		saveNow bool
	}{
		{
			name:    "new catch-up DAG",
			event:   DAGChangeEvent{Type: DAGChangeAdded, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", CatchupWindow: time.Hour, Schedule: []ir.Schedule{hourly}}}},
			saveNow: true,
		},
		{
			name:  "new DAG without catch-up",
			event: DAGChangeEvent{Type: DAGChangeAdded, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", Schedule: []ir.Schedule{hourly}}}},
		},
		{
			name:    "pending one-off",
			event:   DAGChangeEvent{Type: DAGChangeAdded, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", Schedule: []ir.Schedule{mustOneOffSchedule(t, "2026-02-07T13:00:00Z")}}}},
			saveNow: true,
		},
		{
			name:    "removed one-off",
			initial: &ir.DAG{Name: "d", Schedule: []ir.Schedule{mustOneOffSchedule(t, "2026-02-07T13:00:00Z")}},
			event:   DAGChangeEvent{Type: DAGChangeUpdated, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d"}}},
			saveNow: true,
		},
		{
			name:    "one-off registered after its time",
			event:   DAGChangeEvent{Type: DAGChangeAdded, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", Schedule: []ir.Schedule{mustOneOffSchedule(t, "2026-02-07T11:00:00Z")}}}},
			saveNow: true,
		},
		{
			name:    "catch-up enabled on a DAG added in the same change",
			prior:   &DAGChangeEvent{Type: DAGChangeAdded, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", Schedule: []ir.Schedule{hourly}}}},
			event:   DAGChangeEvent{Type: DAGChangeUpdated, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", CatchupWindow: time.Hour, Schedule: []ir.Schedule{hourly}}}},
			saveNow: true,
		},
		{
			name:    "schedule edit with skip_if_successful",
			initial: &ir.DAG{Name: "d", SkipIfSuccessful: true, Schedule: []ir.Schedule{hourly}},
			event:   DAGChangeEvent{Type: DAGChangeUpdated, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", SkipIfSuccessful: true, Schedule: []ir.Schedule{halfHourly}}}},
			saveNow: true,
		},
		{
			name:    "schedule edit without skip_if_successful",
			initial: &ir.DAG{Name: "d", Schedule: []ir.Schedule{hourly}},
			event:   DAGChangeEvent{Type: DAGChangeUpdated, DAGEntry: DAGEntry{DAG: &ir.DAG{Name: "d", Schedule: []ir.Schedule{halfHourly}}}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := &mockStateStore{}
			tp, eventCh := newTestTickPlanner(store)
			var initial []DAGEntry
			if tc.initial != nil {
				initial = testDAGEntries(tc.initial)
			}
			require.NoError(t, tp.Init(t.Context(), initial))
			saves := func() int {
				store.mu.Lock()
				defer store.mu.Unlock()
				return len(store.saved)
			}
			savesAfterInit := saves()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tp.Start(ctx)
			applied := func(dag *ir.DAG) func() bool {
				return func() bool {
					tp.entryMu.Lock()
					defer tp.entryMu.Unlock()
					entry, ok := tp.entries["d"]
					return ok && entry.DAG == dag
				}
			}
			// More events of the change follow, so only state saved at once
			// reaches the store.
			if tc.prior != nil {
				tc.prior.More = true
				eventCh <- *tc.prior
				require.Eventually(t, applied(tc.prior.DAG), 2*time.Second, 5*time.Millisecond)
				require.Equal(t, savesAfterInit, saves())
			}
			tc.event.More = true
			eventCh <- tc.event
			if tc.saveNow {
				require.Eventually(t, func() bool { return saves() > savesAfterInit }, 2*time.Second, 5*time.Millisecond)
				return
			}
			require.Eventually(t, applied(tc.event.DAG), 2*time.Second, 5*time.Millisecond)
			// Leave the drainer time to save early, which it must not do.
			time.Sleep(50 * time.Millisecond)
			assert.Equal(t, savesAfterInit, saves())
		})
	}
}

func TestTickPlanner_UpdatedEventSavesWatermarkMutations(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}
	tp, eventCh := newTestTickPlanner(store)

	dag := &ir.DAG{
		Name:          "upd-latest-dag",
		CatchupWindow: 6 * time.Hour,
		Schedule:      []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		OverlapPolicy: ir.OverlapPolicyLatest,
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))
	initFingerprint := store.lastSaved().DAGs[dag.Name].StartScheduleFingerprint

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tp.Start(ctx)
	eventCh <- DAGChangeEvent{
		Type: DAGChangeUpdated,
		DAGEntry: DAGEntry{
			DAG: &ir.DAG{
				Name:          "upd-latest-dag",
				CatchupWindow: 6 * time.Hour,
				Schedule:      []ir.Schedule{mustParseSchedule(t, "*/30 * * * *")},
				OverlapPolicy: ir.OverlapPolicyLatest,
			},
		},
	}

	// The save comes from the event, well before the periodic flush.
	require.Eventually(t, func() bool {
		return store.lastSaved().DAGs[dag.Name].StartScheduleFingerprint != initFingerprint
	}, 2*time.Second, 5*time.Millisecond, "watermark mutations should be saved on update")
}

func TestTickPlanner_ConcurrentFlushAndAdvance(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	var wg sync.WaitGroup
	for i := range 100 {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			tp.Advance(time.Date(2026, 2, 7, 12, i, 0, 0, time.UTC))
		}(i)
		go func() {
			defer wg.Done()
			tp.Flush(context.Background())
		}()
	}
	wg.Wait()
}

func TestTickPlanner_PrunesStaleDAGEntries(t *testing.T) {
	t.Parallel()

	state := newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC))
	state.DAGs = map[string]schedulerstate.DAGWatermark{
		"active-dag":  {LastScheduledTime: time.Date(2026, 2, 7, 8, 0, 0, 0, time.UTC)},
		"deleted-dag": {LastScheduledTime: time.Date(2026, 2, 7, 7, 0, 0, 0, time.UTC)},
		"gone-dag":    {LastScheduledTime: time.Date(2026, 2, 7, 6, 0, 0, 0, time.UTC)},
	}
	store := &mockStateStore{state: state}
	tp, _ := newTestTickPlanner(store)

	dags := []*ir.DAG{{Name: "active-dag"}}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dags...)))

	tp.mu.RLock()
	_, hasActive := tp.watermarkState.DAGs["active-dag"]
	_, hasDeleted := tp.watermarkState.DAGs["deleted-dag"]
	_, hasGone := tp.watermarkState.DAGs["gone-dag"]
	tp.mu.RUnlock()

	assert.True(t, hasActive, "active-dag should remain")
	assert.False(t, hasDeleted, "deleted-dag should be pruned")
	assert.False(t, hasGone, "gone-dag should be pruned")
}

func TestTickPlanner_NilStateStoreFullPath(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		Events: eventCh,
	})

	require.NoError(t, tp.Init(context.Background(), testDAGEntries(&ir.DAG{Name: "any-dag"})))

	tp.Advance(time.Now())
	tp.Plan(context.Background(), time.Now())
	tp.Flush(context.Background())

	// With noop defaults, watermarkState is always initialized
	tp.mu.RLock()
	assert.NotNil(t, tp.watermarkState)
	tp.mu.RUnlock()
}

func TestTickPlanner_AdvanceUpdatesPerDAGWatermarks(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	scheduledTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp.lastPlanResult = []PlannedRun{
		{
			DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "test-dag"}},
			RunID:         "run-1",
			ScheduledTime: scheduledTime,
			TriggerType:   ir.TriggerTypeScheduler,
			Schedule:      mustParseSchedule(t, "0 * * * *"),
		},
	}

	tickTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp.Advance(tickTime)

	tp.mu.RLock()
	wm, ok := tp.watermarkState.DAGs["test-dag"]
	tp.mu.RUnlock()
	assert.True(t, ok, "per-DAG watermark should be set")
	assert.Equal(t, scheduledTime, wm.LastScheduledTime)
}

func TestTickPlanner_PlanBufferCleansEmpty(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)),
	}
	tp, _ := newTestTickPlanner(store)

	dag := newHourlyCatchupDAG(t, "drain-dag")
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	_, exists := tp.buffers["drain-dag"]
	require.True(t, exists, "buffer should exist after init")

	// Drain all items (1 per Plan call)
	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	for range 10 {
		tp.Plan(context.Background(), now)
	}

	_, exists = tp.buffers["drain-dag"]
	assert.False(t, exists, "empty buffer should be removed from map")
}

func TestTickPlanner_ShouldRunGuardRunning(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: eventCh,
	})

	dag := &ir.DAG{
		Name:     "running-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0, "should not plan run when DAG is already running")
}

// A running backfill run does not hold a live slot back, even as the latest
// run of a DAG that has no other run.
func TestTickPlanner_ShouldRunPastARunningBackfillRun(t *testing.T) {
	t.Parallel()

	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running, BackfillID: "bf123456"}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: make(chan DAGChangeEvent, 256),
	})
	dag := &ir.DAG{
		Name:     "backfilled-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	runs := tp.Plan(context.Background(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))
	assert.Len(t, runs, 1, "the live slot runs")
}

// A slot skipped because its DAG is busy is logged with the DAG and the slot,
// so the missing run can be traced.
func TestPlanLogsBusySkip(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		running bool
		queued  bool
		want    string
	}{
		{"Running", true, false, "Skipping job because the DAG is running"},
		{"Queued", false, true, "Skipping job because a run of the DAG is queued"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			logs := &syncBuffer{buf: new(bytes.Buffer)}
			ctx := logger.WithFixedLogger(t.Context(), logger.NewLogger(
				logger.WithFormat("text"), logger.WithWriter(logs),
			))
			tp, _ := newTestTickPlanner(&mockStateStore{state: newMockState(now.Add(-time.Minute))})
			tp.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return tt.running, nil }
			tp.cfg.IsQueued = func(context.Context, *ir.DAG) (bool, error) { return tt.queued, nil }
			dag := &ir.DAG{Name: "busy-dag", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
			require.NoError(t, tp.Init(ctx, testDAGEntries(dag)))

			require.Empty(t, tp.Plan(ctx, now))
			out := logs.String()
			assert.Contains(t, out, tt.want)
			assert.Contains(t, out, "dag=busy-dag")
			assert.Contains(t, out, "scheduled-time=2026-02-07T12:00:00")
		})
	}
}

func TestTickPlanner_PlanStopSchedule(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:         "stop-dag",
		StopSchedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	require.Len(t, runs, 1)
	assert.Equal(t, "stop-dag", runs[0].DAG.Name)
	assert.Equal(t, ScheduleTypeStop, runs[0].ScheduleType)
}

func TestTickPlanner_PlanStopSkipsNotRunning(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Succeeded}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:         "stop-dag-not-running",
		StopSchedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0, "stop should be skipped when DAG is not running")
}

func TestTickPlanner_PlanRestartSchedule(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:            "restart-dag",
		RestartSchedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	require.Len(t, runs, 1)
	assert.Equal(t, "restart-dag", runs[0].DAG.Name)
	assert.Equal(t, ScheduleTypeRestart, runs[0].ScheduleType)
}

func TestTickPlanner_PlanSuspendedStopSkipped(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return true, nil // Always suspended
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:         "suspended-stop-dag",
		StopSchedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0, "suspended DAG's stop schedule should be skipped")
}

// A disabled DAG starts no run, from its start or restart schedule, but its
// stop schedule still stops a run in progress.
func TestTickPlanner_PlanDisabledDAGStopsOnly(t *testing.T) {
	t.Parallel()

	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   make(chan DAGChangeEvent, 256),
	})

	hourly := mustParseSchedule(t, "0 * * * *")
	dag := &ir.DAG{
		Name:            "disabled-dag",
		Disabled:        true,
		Schedule:        []ir.Schedule{hourly},
		StopSchedule:    []ir.Schedule{hourly},
		RestartSchedule: []ir.Schedule{hourly},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	runs := tp.Plan(context.Background(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))
	require.Len(t, runs, 1)
	assert.Equal(t, ScheduleTypeStop, runs[0].ScheduleType)
}

func TestTickPlanner_AdvanceIgnoresStopRestartWatermarks(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	tp, _ := newTestTickPlanner(store)
	require.NoError(t, tp.Init(context.Background(), nil))

	startTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	stopTime := time.Date(2026, 2, 7, 12, 30, 0, 0, time.UTC)
	restartTime := time.Date(2026, 2, 7, 13, 0, 0, 0, time.UTC)

	tp.lastPlanResult = []PlannedRun{
		{
			DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "test-dag"}},
			RunID:         "run-1",
			ScheduledTime: startTime,
			ScheduleType:  ScheduleTypeStart,
			Schedule:      mustParseSchedule(t, "0 * * * *"),
		},
		{
			DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "test-dag"}},
			ScheduledTime: stopTime,
			ScheduleType:  ScheduleTypeStop,
		},
		{
			DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "test-dag"}},
			ScheduledTime: restartTime,
			ScheduleType:  ScheduleTypeRestart,
		},
	}

	tp.Advance(startTime)

	tp.mu.RLock()
	wm, ok := tp.watermarkState.DAGs["test-dag"]
	tp.mu.RUnlock()

	require.True(t, ok, "watermark should exist for test-dag")
	assert.Equal(t, startTime, wm.LastScheduledTime,
		"watermark should reflect start time, not stop/restart")
}

func TestTickPlanner_PlanStopRestartWithNonUTCTimezone(t *testing.T) {
	t.Parallel()

	est := time.FixedZone("EST", -5*3600)

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 20, 0, 0, 0, time.UTC)
		},
		Location: est,
		Events:   eventCh,
	})

	// 3pm EST = 20:00 UTC
	dag := &ir.DAG{
		Name:         "tz-stop-dag",
		StopSchedule: []ir.Schedule{mustParseSchedule(t, "0 15 * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	// Tick at 20:00 UTC = 15:00 EST — should match the stop schedule
	now := time.Date(2026, 2, 7, 20, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	require.Len(t, runs, 1, "stop schedule should fire in EST timezone")
	assert.Equal(t, ScheduleTypeStop, runs[0].ScheduleType)
}

func TestTickPlanner_IsRunningErrorAssumesNotRunning(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)),
	}

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, errors.New("proc store error")
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: eventCh,
	})

	dag := newHourlyCatchupDAG(t, "err-running-dag")
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	// IsRunning error should be logged, assumed not running, and catchup dispatched
	assert.Len(t, runs, 1, "should still dispatch catchup run when IsRunning returns error")
}

func TestTickPlanner_IsQueuedErrorDefersCatchupWithoutDroppingState(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)),
	}

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		IsQueued: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, errors.New("queue read failed")
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: eventCh,
	})

	dag := newHourlyCatchupDAG(t, "queue-error-dag")
	dag.OverlapPolicy = ir.OverlapPolicySkip
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	initialBuf, ok := tp.buffers["queue-error-dag"]
	require.True(t, ok)
	initialLen := initialBuf.Len()
	initialItem, ok := initialBuf.Peek()
	require.True(t, ok)

	tp.mu.RLock()
	initialWatermark, hadInitialWatermark := tp.watermarkState.DAGs["queue-error-dag"]
	tp.mu.RUnlock()

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	assert.Len(t, runs, 0, "planner should defer the DAG instead of emitting live or catchup runs")

	buf, ok := tp.buffers["queue-error-dag"]
	require.True(t, ok, "catchup buffer must remain intact on queue read error")
	assert.Equal(t, initialLen, buf.Len())
	item, ok := buf.Peek()
	require.True(t, ok)
	assert.Equal(t, initialItem.ScheduledTime, item.ScheduledTime)

	tp.mu.RLock()
	deferWatermark, hasDeferredWatermark := tp.watermarkState.DAGs["queue-error-dag"]
	tp.mu.RUnlock()
	assert.Equal(t, hadInitialWatermark, hasDeferredWatermark)
	if hadInitialWatermark {
		assert.Equal(t, initialWatermark.LastScheduledTime, deferWatermark.LastScheduledTime)
	}
}

func TestTickPlanner_GetLatestStatusErrorSkipsStop(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, errors.New("status error")
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:         "status-err-dag",
		StopSchedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	assert.Len(t, runs, 0, "stop should be skipped when GetLatestStatus returns error")
}

func TestTickPlanner_DispatchRunStopError(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		Stop: func(_ context.Context, _ *ir.DAG) error {
			return errors.New("stop failed")
		},
		Events: eventCh,
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	// Should not panic; error is logged internally
	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "stop-err-dag"}},
		ScheduledTime: time.Now(),
		ScheduleType:  ScheduleTypeStop,
	})
}

func TestTickPlanner_DispatchRunRestartError(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		Restart: func(_ context.Context, _ DAGEntry, _ time.Time) error {
			return errors.New("restart failed")
		},
		Events: eventCh,
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	// Should not panic; error is logged internally
	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "restart-err-dag"}},
		ScheduledTime: time.Now(),
		ScheduleType:  ScheduleTypeRestart,
	})
}

func TestTickPlanner_StopRestartRunsHaveEmptyRunID(t *testing.T) {
	t.Parallel()

	// Use two DAGs: one for start (needs status != Running), one for stop+restart (needs Running)
	startDAG := &ir.DAG{
		Name:     "start-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	stopRestartDAG := &ir.DAG{
		Name:            "stop-restart-dag",
		StopSchedule:    []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		RestartSchedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, dag *ir.DAG) (ir.DAGRunStatus, error) {
			if dag.Name == "stop-restart-dag" {
				return ir.DAGRunStatus{Status: ir.Running}, nil
			}
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	require.NoError(t, tp.Init(context.Background(), testDAGEntries(startDAG, stopRestartDAG)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	require.Len(t, runs, 3, "should produce start, stop, and restart runs")

	var startRun, stopRun, restartRun *PlannedRun
	for i := range runs {
		switch runs[i].ScheduleType {
		case ScheduleTypeStart:
			startRun = &runs[i]
		case ScheduleTypeStop:
			stopRun = &runs[i]
		case ScheduleTypeRestart:
			restartRun = &runs[i]
		}
	}

	require.NotNil(t, startRun, "start run should exist")
	require.NotNil(t, stopRun, "stop run should exist")
	require.NotNil(t, restartRun, "restart run should exist")

	assert.NotEmpty(t, startRun.RunID, "start run should have a RunID")
	assert.Empty(t, stopRun.RunID, "stop run should have empty RunID")
	assert.Empty(t, restartRun.RunID, "restart run should have empty RunID")
}

func TestTickPlanner_CatchupBlocksStopRestartSchedules(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:            "catchup-blocks-dag",
		CatchupWindow:   6 * time.Hour,
		Schedule:        []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		StopSchedule:    []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		RestartSchedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	// Should only produce the catchup run, not stop/restart
	require.Len(t, runs, 1, "catchup should block stop/restart schedules")
	assert.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
}

func TestTickPlanner_ConcurrentPlanAndEvents(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore: store,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Events: eventCh,
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	ctx, cancel := context.WithCancel(context.Background())
	tp.Start(ctx)

	var wg sync.WaitGroup

	// Pre-build DAGs outside goroutine to avoid t.Fatal from non-test goroutine
	dags := make([]*ir.DAG, 50)
	for i := range 50 {
		dags[i] = &ir.DAG{
			Name:     fmt.Sprintf("dag-%d", i),
			Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		}
	}

	// Push events concurrently
	wg.Go(func() {
		for i := range 50 {
			eventCh <- DAGChangeEvent{
				Type:     DAGChangeAdded,
				DAGEntry: DAGEntry{DAG: dags[i]},
			}
		}
	})

	// Call Plan concurrently
	wg.Go(func() {
		now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		for range 50 {
			tp.Plan(context.Background(), now)
		}
	})

	wg.Wait()

	// Wait for drain goroutine to process all events by verifying
	// all 50 DAGs are present in the planner's state.
	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	require.Eventually(t, func() bool {
		planned := tp.Plan(context.Background(), now)
		return len(planned) == 50
	}, 5*time.Second, 10*time.Millisecond)

	cancel()
	tp.Stop(context.Background())
}

func TestTickPlanner_ShouldRunSkipIfSuccessful(t *testing.T) {
	t.Parallel()

	// DAG with SkipIfSuccessful=true, schedule fires at 12:00 hourly
	// Latest status: succeeded, started at 11:30 (between prevExecTime=11:00 and scheduledTime=12:00)
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) { return false, nil },
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{
				Status:    ir.Succeeded,
				StartedAt: "2026-02-07T11:30:00Z",
			}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    eventCh,
	})

	dag := &ir.DAG{
		Name:             "skip-success-dag",
		SkipIfSuccessful: true,
		Schedule:         []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0, "should skip when SkipIfSuccessful and last run succeeded in interval")
}

func TestTickPlanner_ShouldRunSkipIfSuccessfulIgnoresStaleEditedScheduleSlot(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) { return false, nil },
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{
				Status:       ir.Succeeded,
				StartedAt:    "2026-02-07T12:34:00Z",
				ScheduleTime: "2026-02-07T12:34:00Z",
				TriggerType:  ir.TriggerTypeScheduler,
			}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 43, 0, 0, time.UTC) },
		Events:    eventCh,
	})

	dag := &ir.DAG{
		Name:             "skip-success-edited-schedule-dag",
		SkipIfSuccessful: true,
		Schedule:         []ir.Schedule{mustParseSchedule(t, "43 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 43, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 1, "should not skip when the last success belongs to a removed schedule slot")
}

func TestTickPlanner_ShouldRunSkipIfSuccessfulFallsBackToManualRunStartTime(t *testing.T) {
	t.Parallel()

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) { return false, nil },
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{
				Status:      ir.Succeeded,
				StartedAt:   "2026-02-07T12:34:00Z",
				TriggerType: ir.TriggerTypeManual,
			}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 43, 0, 0, time.UTC) },
		Events:    eventCh,
	})

	dag := &ir.DAG{
		Name:             "skip-success-manual-fallback-dag",
		SkipIfSuccessful: true,
		Schedule:         []ir.Schedule{mustParseSchedule(t, "43 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 43, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0, "should still skip when a manual run already succeeded in the current interval")
}

func TestLatestScheduledSlotMarksRemovedScheduleSlotStale(t *testing.T) {
	t.Parallel()

	scheduledAt, state := latestScheduledSlot(ir.DAGRunStatus{
		ScheduleTime: "2026-02-07T12:34:00Z",
	}, mustParseSchedule(t, "43 * * * *"))

	assert.Equal(t, latestScheduledSlotStale, state)
	assert.Equal(t, time.Date(2026, 2, 7, 12, 34, 0, 0, time.UTC), scheduledAt)
}

// A manual run started for a slot is read by when it ran, as a manual run
// without a slot is.
func TestLatestScheduledSlotIgnoresManualRunSlot(t *testing.T) {
	t.Parallel()

	_, state := latestScheduledSlot(ir.DAGRunStatus{
		ScheduleTime: "2026-02-07T12:00:00Z",
		TriggerType:  ir.TriggerTypeManual,
	}, mustParseSchedule(t, "0 * * * *"))

	assert.Equal(t, latestScheduledSlotUnknown, state)
}

func TestTickPlanner_ProfileScopedStartSchedules(t *testing.T) {
	t.Parallel()

	resolver := &testProfileResolver{profile: "prod"}
	tp := NewTickPlanner(TickPlannerConfig{
		ProfileResolver: resolver,
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    make(chan DAGChangeEvent, 1),
	})
	dag := &ir.DAG{
		Name:     "profile-scoped-start-dag",
		Location: "/tmp/profile-scoped-start-dag.yaml",
		Labels:   ir.NewLabels([]string{"workspace=ops"}),
		Schedule: []ir.Schedule{
			mustParseProfileSchedule(t, "0 * * * *", "prod"),
			mustParseProfileSchedule(t, "0 * * * *", "dev"),
		},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	runs := tp.Plan(context.Background(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))
	require.Len(t, runs, 1)
	assert.Equal(t, "prod", runs[0].Schedule.Profile)
	assert.Equal(t, "profile-scoped-start-dag", resolver.dagName)
}

func TestTickPlanner_ProfileScopedStartSchedulesWithoutDefaultProfile(t *testing.T) {
	t.Parallel()

	tp := NewTickPlanner(TickPlannerConfig{
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    make(chan DAGChangeEvent, 1),
	})
	dag := &ir.DAG{
		Name: "profile-scoped-empty-default-dag",
		Schedule: []ir.Schedule{
			mustParseProfileSchedule(t, "0 * * * *", "prod"),
			mustParseSchedule(t, "0 * * * *"),
		},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	runs := tp.Plan(context.Background(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))
	require.Len(t, runs, 1)
	assert.Empty(t, runs[0].Schedule.Profile)
}

func TestTickPlanner_ProfileScopedSchedulesResolveErrorFailsClosed(t *testing.T) {
	t.Parallel()

	tp := NewTickPlanner(TickPlannerConfig{
		ProfileResolver: &testProfileResolver{err: errors.New("profile store unavailable")},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    make(chan DAGChangeEvent, 1),
	})
	dag := &ir.DAG{
		Name:     "profile-resolve-error-dag",
		Location: "/tmp/profile-resolve-error-dag.yaml",
		Schedule: []ir.Schedule{mustParseProfileSchedule(t, "0 * * * *", "prod")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	runs := tp.Plan(context.Background(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))
	assert.Empty(t, runs)
}

func TestTickPlanner_ProfileScopedStopRestartSchedules(t *testing.T) {
	t.Parallel()

	tp := NewTickPlanner(TickPlannerConfig{
		ProfileResolver: &testProfileResolver{profile: "dev"},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{Status: ir.Running}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    make(chan DAGChangeEvent, 1),
	})
	dag := &ir.DAG{
		Name:     "profile-scoped-control-dag",
		Location: "/tmp/profile-scoped-control-dag.yaml",
		StopSchedule: []ir.Schedule{
			mustParseProfileSchedule(t, "0 * * * *", "prod"),
			mustParseProfileSchedule(t, "0 * * * *", "dev"),
		},
		RestartSchedule: []ir.Schedule{
			mustParseProfileSchedule(t, "0 * * * *", "prod"),
			mustParseProfileSchedule(t, "0 * * * *", "dev"),
		},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	runs := tp.Plan(context.Background(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))
	require.Len(t, runs, 2)
	var stopCount, restartCount int
	for _, run := range runs {
		switch run.ScheduleType {
		case ScheduleTypeStart:
			t.Fatalf("unexpected start schedule run: %+v", run)
		case ScheduleTypeStop:
			stopCount++
		case ScheduleTypeRestart:
			restartCount++
		}
	}
	assert.Equal(t, 1, stopCount)
	assert.Equal(t, 1, restartCount)
}

func TestTickPlanner_ProfileScopedCatchupSchedules(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:      store,
		QueuesEnabled:   true,
		ProfileResolver: &testProfileResolver{profile: "dev"},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    make(chan DAGChangeEvent, 1),
	})
	dag := &ir.DAG{
		Name:          "profile-scoped-catchup-dag",
		Location:      "/tmp/profile-scoped-catchup-dag.yaml",
		CatchupWindow: 6 * time.Hour,
		Schedule: []ir.Schedule{
			mustParseProfileSchedule(t, "0 * * * *", "prod"),
			mustParseProfileSchedule(t, "30 * * * *", "dev"),
		},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	buf, ok := tp.buffers[dag.Name]
	require.True(t, ok)
	require.Equal(t, 3, buf.Len())
	for buf.Len() > 0 {
		item, ok := buf.Pop()
		require.True(t, ok)
		assert.Equal(t, "dev", item.Schedule.Profile)
	}
}

func TestTickPlanner_ProfileChangeDropsInactiveCatchupSchedules(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}
	resolver := &testProfileResolver{profile: "dev"}
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:      store,
		QueuesEnabled:   true,
		ProfileResolver: resolver,
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return now },
		Location:  time.UTC,
		Events:    make(chan DAGChangeEvent, 1),
	})
	dag := &ir.DAG{
		Name:          "profile-change-catchup-dag",
		Location:      "/tmp/profile-change-catchup-dag.yaml",
		CatchupWindow: 6 * time.Hour,
		Schedule: []ir.Schedule{
			mustParseProfileSchedule(t, "30 * * * *", "dev"),
		},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	buf, ok := tp.buffers[dag.Name]
	require.True(t, ok)
	require.Equal(t, 3, buf.Len())

	resolver.profile = "prod"
	runs := tp.Plan(context.Background(), now)
	assert.Empty(t, runs)
	_, ok = tp.buffers[dag.Name]
	assert.False(t, ok)

	tp.mu.RLock()
	wm, ok := tp.watermarkState.DAGs[dag.Name]
	tp.mu.RUnlock()
	require.True(t, ok)
	assert.Equal(t, time.Date(2026, 2, 7, 11, 30, 0, 0, time.UTC), wm.LastScheduledTime)
}

func TestTickPlanner_ShouldRunAlreadyFinished(t *testing.T) {
	t.Parallel()

	// Latest status has StartedAt >= scheduledTime (12:00)
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) { return false, nil },
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{
				Status:    ir.Succeeded,
				StartedAt: "2026-02-07T12:00:00Z",
			}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    eventCh,
	})

	dag := &ir.DAG{
		Name:     "already-finished-dag",
		Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 0, "should skip when last run started at/after scheduled time")
}

func TestTickPlanner_ShouldRunFailedPreviousRunNotSkipped(t *testing.T) {
	t.Parallel()

	// SkipIfSuccessful=true but last run failed — should NOT skip
	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) { return false, nil },
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{
				Status:    ir.Failed,
				StartedAt: "2026-02-07T11:30:00Z",
			}, nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) { return false, nil },
		Clock:     func() time.Time { return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC) },
		Events:    eventCh,
	})

	dag := &ir.DAG{
		Name:             "failed-run-dag",
		SkipIfSuccessful: true,
		Schedule:         []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)
	assert.Len(t, runs, 1, "should NOT skip when SkipIfSuccessful but last run failed")
}

func TestTickPlanner_DispatchRunStart(t *testing.T) {
	t.Parallel()

	var (
		dispatched      bool
		gotScheduleTime time.Time
	)
	tp := NewTickPlanner(TickPlannerConfig{
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, scheduleTime time.Time, _ string) error {
			dispatched = true
			gotScheduleTime = scheduleTime
			return nil
		},
		Events: make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	scheduledTime := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "start-dag"}},
		RunID:         "run-1",
		ScheduledTime: scheduledTime,
		ScheduleType:  ScheduleTypeStart,
		TriggerType:   ir.TriggerTypeScheduler,
	})
	assert.True(t, dispatched, "Dispatch callback should be invoked for ScheduleTypeStart")
	assert.Equal(t, scheduledTime, gotScheduleTime, "Dispatch callback should receive the scheduled time")
}

func TestTickPlannerScheduleParams(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	first := mustParseSchedule(t, "0 5 * * *")
	first.Params = []byte(`{"mode":"y"}`)
	second := mustParseSchedule(t, "0 6 * * *")
	second.Params = []byte(`{"mode":"z"}`)
	overlap := mustParseSchedule(t, "0 5,6 * * *")
	overlap.Params = []byte(`{"mode":"other"}`)
	dag := &ir.DAG{Name: "with-params", Schedule: []ir.Schedule{first, second, overlap}}
	entry := DAGEntry{DAG: dag}
	start := time.Date(2026, 2, 7, 5, 0, 0, 0, time.UTC)

	var inputs []string
	record := func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, params string) error {
		inputs = append(inputs, params)
		return nil
	}
	tp := NewTickPlanner(TickPlannerConfig{
		Dispatch:  record,
		Enqueue:   record,
		Location:  time.UTC,
		RunExists: func(context.Context, *ir.DAG, string) (bool, error) { return false, nil },
		Clock:     func() time.Time { return start.Add(-time.Minute) },
	})
	require.NoError(t, tp.Init(ctx, []DAGEntry{entry}))

	for _, at := range []time.Time{start, start.Add(time.Hour)} {
		runs := tp.Plan(ctx, at)
		require.Len(t, runs, 1)
		tp.DispatchRun(ctx, runs[0])
		tp.Advance(at)
	}
	require.Equal(t, []string{string(first.Params), string(second.Params)}, inputs)

	inputs = nil
	intervals := computeMissedScheduleIntervals(dag.Schedule, start.Add(-time.Minute), start.Add(time.Hour))
	require.Len(t, intervals, 2)
	for _, interval := range intervals {
		tp.DispatchRun(ctx, tp.createPlannedRun(entry, interval.Schedule, interval.ScheduledTime, ir.TriggerTypeCatchUp))
	}
	require.Equal(t, []string{string(first.Params), string(second.Params)}, inputs)
}

// A scheduled run whose queue is configured waits for capacity instead of
// starting as its schedule fires. The planner asks with the run's params, as
// a queue that reads values names the run's queue only once they resolve.
func TestTickPlanner_DispatchRunStartQueued(t *testing.T) {
	t.Parallel()

	var dispatched, enqueued bool
	tp := NewTickPlanner(TickPlannerConfig{
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			dispatched = true
			return nil
		},
		Enqueue: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			enqueued = true
			return nil
		},
		QueuesEnabled: true,
		HasGlobalQueue: func(_ context.Context, _ *ir.DAG, params string) (bool, error) {
			switch params {
			case `{"DEVICE_ID":"a"}`:
				return true, nil
			case `{"DEVICE_ID":"usb/1"}`:
				return false, errors.New("queue name must not contain path separators")
			default:
				return false, nil
			}
		},
		RunExists: func(context.Context, *ir.DAG, string) (bool, error) { return false, nil },
		Events:    make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	dispatchRun := func(params string) {
		dispatched, enqueued = false, false
		tp.DispatchRun(context.Background(), PlannedRun{
			DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "device-dag", Queue: "bench-${params.DEVICE_ID}"}},
			RunID:         "run-" + params,
			ScheduledTime: time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC),
			ScheduleType:  ScheduleTypeStart,
			TriggerType:   ir.TriggerTypeScheduler,
			Schedule:      ir.Schedule{Params: []byte(params)},
		})
	}

	dispatchRun(`{"DEVICE_ID":"a"}`)
	assert.True(t, enqueued, "a run the queue paces should be enqueued")
	assert.False(t, dispatched, "a run the queue paces should not start directly")

	dispatchRun(`{"DEVICE_ID":"b"}`)
	assert.True(t, dispatched, "a run without a configured queue should start directly")
	assert.False(t, enqueued, "a run without a configured queue should not be enqueued")

	dispatchRun(`{"DEVICE_ID":"usb/1"}`)
	assert.False(t, dispatched, "a run whose queue does not resolve should not start")
	assert.False(t, enqueued, "a run whose queue does not resolve should not be enqueued")
}

func TestTickPlanner_DispatchRunSuspendedStartSkipped(t *testing.T) {
	t.Parallel()

	dispatched := false
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, _ string) (bool, error) { return true, nil },
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			dispatched = true
			return nil
		},
		Events: make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "start-dag"}},
		RunID:         "run-1",
		ScheduledTime: time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC),
		ScheduleType:  ScheduleTypeStart,
		TriggerType:   ir.TriggerTypeScheduler,
	})

	assert.False(t, dispatched, "suspended scheduler-managed run should not dispatch")
}

func TestTickPlanner_DispatchRunSuspensionReadErrorSkipped(t *testing.T) {
	t.Parallel()

	checkedName := ""
	dispatched := false
	tp := NewTickPlanner(TickPlannerConfig{
		IsSuspended: func(_ context.Context, name string) (bool, error) {
			checkedName = name
			return false, errors.New("read suspend flag")
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			dispatched = true
			return nil
		},
		Events: make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "start-dag"}},
		RunID:         "run-1",
		ScheduledTime: time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC),
		ScheduleType:  ScheduleTypeStart,
		TriggerType:   ir.TriggerTypeScheduler,
	})

	assert.Equal(t, "start-dag", checkedName)
	assert.False(t, dispatched, "scheduler-managed run should not dispatch when suspension state is unavailable")
}

func TestTickPlanner_DispatchRunCatchupSuspensionReadErrorRequeues(t *testing.T) {
	t.Parallel()

	dag := newHourlyCatchupDAG(t, "catchup-dag")
	scheduledTime := time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)
	tp := NewTickPlanner(TickPlannerConfig{
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, errors.New("read suspend flag")
		},
		Enqueue: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			t.Fatal("catch-up run must not enqueue when suspension state is unavailable")
			return nil
		},
		Events: make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: dag},
		RunID:         "run-1",
		ScheduledTime: scheduledTime,
		ScheduleType:  ScheduleTypeStart,
		TriggerType:   ir.TriggerTypeCatchUp,
	})

	buf, ok := tp.buffers[dag.Name]
	require.True(t, ok)
	require.Equal(t, 1, buf.Len())
	item, ok := buf.Peek()
	require.True(t, ok)
	assert.Equal(t, scheduledTime, item.ScheduledTime)
}

func TestTickPlanner_DispatchRunSuspendedCatchupAdvancesWatermark(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	enqueued := false
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended:   func(_ context.Context, _ string) (bool, error) { return true, nil },
		Enqueue: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			enqueued = true
			return nil
		},
		Events: make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	scheduledTime := time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)
	dag := newHourlyCatchupDAG(t, "suspended-catchup-dag")
	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: dag},
		RunID:         "run-1",
		ScheduledTime: scheduledTime,
		ScheduleType:  ScheduleTypeStart,
		TriggerType:   ir.TriggerTypeCatchUp,
	})

	assert.False(t, enqueued, "suspended catchup run should not enqueue")
	tp.mu.RLock()
	wm, ok := tp.watermarkState.DAGs[dag.Name]
	tp.mu.RUnlock()
	require.True(t, ok)
	assert.Equal(t, scheduledTime, wm.LastScheduledTime)
}

func TestTickPlanner_DispatchRunLegacyCatchupAttemptAdvancesWatermark(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{}
	scheduledTime := time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)
	dag := newHourlyCatchupDAG(t, "legacy.catchup-dag")
	legacyRunID := generateLegacyCatchupRunID(dag.Name, scheduledTime)
	var checkedRunIDs []string

	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		Enqueue: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			t.Fatal("enqueue should not be called when the legacy run already exists")
			return nil
		},
		RunExists: func(_ context.Context, _ *ir.DAG, runID string) (bool, error) {
			checkedRunIDs = append(checkedRunIDs, runID)
			return runID == legacyRunID, nil
		},
		Events: make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	run := tp.createPlannedRun(DAGEntry{DAG: dag}, ir.Schedule{}, scheduledTime, ir.TriggerTypeCatchUp)
	tp.DispatchRun(context.Background(), run)

	assert.Equal(t, []string{legacyRunID}, checkedRunIDs)
	tp.mu.RLock()
	wm, ok := tp.watermarkState.DAGs[dag.Name]
	tp.mu.RUnlock()
	require.True(t, ok)
	assert.Equal(t, scheduledTime, wm.LastScheduledTime)
}

func TestTickPlanner_DispatchRunRestartForwardsScheduledTime(t *testing.T) {
	t.Parallel()

	var gotScheduleTime time.Time
	tp := NewTickPlanner(TickPlannerConfig{
		Restart: func(_ context.Context, _ DAGEntry, scheduleTime time.Time) error {
			gotScheduleTime = scheduleTime
			return nil
		},
		Events: make(chan DAGChangeEvent, 1),
	})
	require.NoError(t, tp.Init(context.Background(), nil))

	scheduledTime := time.Date(2026, 2, 7, 13, 0, 0, 0, time.UTC)
	tp.DispatchRun(context.Background(), PlannedRun{
		DAGEntry:      DAGEntry{DAG: &ir.DAG{Name: "restart-dag"}},
		ScheduledTime: scheduledTime,
		ScheduleType:  ScheduleTypeRestart,
	})

	assert.Equal(t, scheduledTime, gotScheduleTime)
}

func TestTickPlanner_StartStop(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{})
	require.NoError(t, tp.Init(context.Background(), nil))

	ctx := context.Background()
	tp.Start(ctx)

	// Stop should not hang; Start uses wg.Add(2) synchronously so Stop
	// can be called immediately without waiting for the goroutines to begin.
	done := make(chan struct{})
	go func() {
		tp.Stop(ctx)
		close(done)
	}()

	select {
	case <-done:
		// success
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not complete in time")
	}
}

func TestTickPlanner_InitBuffersLatestCollapse(t *testing.T) {
	t.Parallel()

	// Watermark at 06:00, now at 12:00, hourly cron → 6 missed intervals.
	// With "latest" policy, buffer should collapse to 1 item (12:00).
	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 6, 0, 0, 0, time.UTC)),
	}
	tp, _ := newTestTickPlanner(store)

	dag := &ir.DAG{
		Name:          "latest-init-dag",
		CatchupWindow: 12 * time.Hour,
		Schedule:      []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		OverlapPolicy: ir.OverlapPolicyLatest,
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	buf, ok := tp.buffers["latest-init-dag"]
	require.True(t, ok, "buffer should exist")
	assert.Equal(t, 1, buf.Len(), "latest policy should collapse buffer to 1 item")

	item, ok := buf.Peek()
	require.True(t, ok)
	assert.Equal(t, time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC), item.ScheduledTime,
		"remaining item should be the latest (12:00)")

	// Watermark should be advanced past the discarded items
	tp.mu.RLock()
	wm, hasWM := tp.watermarkState.DAGs["latest-init-dag"]
	tp.mu.RUnlock()
	require.True(t, hasWM)
	assert.Equal(t, time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC), wm.LastScheduledTime,
		"watermark should be at the last discarded item (11:00)")
}

func TestTickPlanner_PlanLatestNotRunning(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return false, nil // DAG is not running
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:          "latest-nr-dag",
		CatchupWindow: 6 * time.Hour,
		Schedule:      []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		OverlapPolicy: ir.OverlapPolicyLatest,
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	// Should dispatch exactly 1 run — the latest (12:00), not the oldest (10:00)
	require.Len(t, runs, 1)
	assert.Equal(t, time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC), runs[0].ScheduledTime,
		"should dispatch the latest interval, not the oldest")
	assert.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)

	// Buffer should be empty after dispatch
	_, bufExists := tp.buffers["latest-nr-dag"]
	assert.False(t, bufExists, "buffer should be cleaned up after draining")
}

func TestTickPlanner_PlanLatestRunning(t *testing.T) {
	t.Parallel()

	store := &mockStateStore{
		state: newMockState(time.Date(2026, 2, 7, 9, 0, 0, 0, time.UTC)),
	}

	eventCh := make(chan DAGChangeEvent, 256)
	tp := NewTickPlanner(TickPlannerConfig{
		StateStore:    store,
		QueuesEnabled: true,
		IsSuspended: func(_ context.Context, _ string) (bool, error) {
			return false, nil
		},
		GetLatestStatus: func(_ context.Context, _ *ir.DAG) (ir.DAGRunStatus, error) {
			return ir.DAGRunStatus{}, nil
		},
		Dispatch: func(_ context.Context, _ DAGEntry, _ string, _ ir.TriggerType, _ time.Time, _ string) error {
			return nil
		},
		IsRunning: func(_ context.Context, _ *ir.DAG) (bool, error) {
			return true, nil // DAG is running
		},
		Clock: func() time.Time {
			return time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
		},
		Location: time.UTC,
		Events:   eventCh,
	})

	dag := &ir.DAG{
		Name:          "latest-run-dag",
		CatchupWindow: 6 * time.Hour,
		Schedule:      []ir.Schedule{mustParseSchedule(t, "0 * * * *")},
		OverlapPolicy: ir.OverlapPolicyLatest,
	}
	require.NoError(t, tp.Init(context.Background(), testDAGEntries(dag)))

	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(context.Background(), now)

	// No dispatch when DAG is running
	assert.Len(t, runs, 0, "should not dispatch when DAG is running")

	// Buffer should be collapsed to 1 item (the latest)
	buf, ok := tp.buffers["latest-run-dag"]
	require.True(t, ok, "buffer should still exist")
	assert.Equal(t, 1, buf.Len(), "buffer should be collapsed to 1 item")

	item, ok := buf.Peek()
	require.True(t, ok)
	assert.Equal(t, time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC), item.ScheduledTime,
		"remaining item should be the latest (12:00)")

	// Watermark should be advanced past discarded items
	tp.mu.RLock()
	wm, hasWM := tp.watermarkState.DAGs["latest-run-dag"]
	tp.mu.RUnlock()
	require.True(t, hasWM)
	assert.Equal(t, time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC), wm.LastScheduledTime,
		"watermark should be at the last discarded item (11:00)")
}

func TestComputePrevExecTime(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		schedule string
		next     time.Time
		want     time.Time
	}{
		{
			name:     "HourlySchedule",
			schedule: "0 * * * *",
			next:     time.Date(2020, 1, 1, 2, 0, 0, 0, time.UTC),
			want:     time.Date(2020, 1, 1, 1, 0, 0, 0, time.UTC),
		},
		{
			name:     "EveryFiveMinutes",
			schedule: "*/5 * * * *",
			next:     time.Date(2020, 1, 1, 1, 5, 0, 0, time.UTC),
			want:     time.Date(2020, 1, 1, 1, 0, 0, 0, time.UTC),
		},
		{
			name:     "DailySchedule",
			schedule: "0 0 * * *",
			next:     time.Date(2020, 1, 2, 0, 0, 0, 0, time.UTC),
			want:     time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		},
		{
			name:     "NonUniform_9_17",
			schedule: "0 9,17 * * *",
			next:     time.Date(2020, 1, 1, 17, 0, 0, 0, time.UTC),
			want:     time.Date(2020, 1, 1, 9, 0, 0, 0, time.UTC),
		},
		{
			name:     "NonUniform_9_17_AtMorning",
			schedule: "0 9,17 * * *",
			next:     time.Date(2020, 1, 2, 9, 0, 0, 0, time.UTC),
			want:     time.Date(2020, 1, 1, 17, 0, 0, 0, time.UTC),
		},
		{
			name:     "WeeklySchedule",
			schedule: "0 9 * * 1",
			next:     time.Date(2020, 1, 13, 9, 0, 0, 0, time.UTC), // Monday
			want:     time.Date(2020, 1, 6, 9, 0, 0, 0, time.UTC),  // Previous Monday
		},
		{
			// The previous fire is half a year back, beyond a month of lookback.
			name:     "UnevenTwiceYearly",
			schedule: "0 0 1 1,7 *",
			next:     time.Date(2020, 7, 1, 0, 0, 0, 0, time.UTC),
			want:     time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sched := mustParseSchedule(t, tt.schedule)
			got := computePrevExecTime(tt.next, sched)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A scheduler down for longer than a month still finds the slot of a sparse
// schedule that it missed.
func TestLatestCronSlotFindsSparseSlot(t *testing.T) {
	t.Parallel()

	quarterly := mustParseSchedule(t, "0 0 1 */3 *")
	from := time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)

	slot, ok := latestCronSlot([]ir.Schedule{quarterly}, from, to)

	require.True(t, ok)
	assert.Equal(t, time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC), slot)

	_, ok = latestCronSlot([]ir.Schedule{quarterly}, time.Date(2026, 4, 2, 0, 0, 0, 0, time.UTC), to)
	assert.False(t, ok, "a slot at or before from is not missed")
}

func TestInheritedScheduling(t *testing.T) {
	t.Parallel()

	for _, recursive := range []bool{false, true} {
		for _, policy := range []ir.OverlapPolicy{ir.OverlapPolicySkip, ir.OverlapPolicyAll, ir.OverlapPolicyLatest} {
			t.Run(fmt.Sprintf("Recursive=%t/%s", recursive, policy), func(t *testing.T) {
				root := t.TempDir()
				dir := filepath.Join(root, "dags")
				fileDir := dir
				if recursive {
					fileDir = filepath.Join(dir, "nested")
				}
				require.NoError(t, os.MkdirAll(fileDir, 0750))
				path := filepath.Join(fileDir, "scheduled.yaml")
				require.NoError(t, os.WriteFile(path, []byte("steps:\n  - run: echo tick\n"), 0600))
				basePath := filepath.Join(root, "base.yaml")
				base := fmt.Sprintf("schedule:\n  start: '* * * * *'\n  stop: '0 0 * * *'\n  restart: '0 1 * * *'\ncatchup_window: 1h\noverlap_policy: %s\nqueue: pool\n", policy)
				require.NoError(t, os.WriteFile(basePath, []byte(base), 0600))
				opts := []filedag.Option{filedag.WithSkipExamples(true), filedag.WithBaseConfig(basePath), filedag.WithRecursiveDiscovery(recursive)}
				loadOpts := []spec.LoadOption{spec.WithBaseConfig(basePath), spec.WithoutEval()}
				repo := testutil.NewFileDAGRepository(dir, opts...)
				reader := filedag.NewFileEntryReader(dir, repo, recursive, basePath)
				require.NoError(t, reader.Init(t.Context()))
				t.Cleanup(reader.Stop)
				entries := reader.Entries()
				require.Len(t, entries, 1)
				full, err := spec.Load(t.Context(), path, loadOpts...)
				require.NoError(t, err)
				metadata := entries[0].DAG
				require.Equal(t, full.ProcGroup(), metadata.ProcGroup())
				require.Equal(t, "pool", metadata.ProcGroup())
				require.Equal(t, full.Schedule, metadata.Schedule)
				require.Equal(t, full.StopSchedule, metadata.StopSchedule)
				require.Equal(t, full.RestartSchedule, metadata.RestartSchedule)

				for _, guard := range []string{"running", "queued"} {
					t.Run(guard, func(t *testing.T) {
						now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
						busy := true
						enqueued := make(map[string]int)
						newPlanner := func(queues bool) *TickPlanner {
							planner, _ := newTestTickPlanner(&mockStateStore{state: newMockState(now.Add(-3 * time.Minute))})
							planner.cfg.QueuesEnabled = queues
							planner.cfg.IsRunning = func(_ context.Context, dag *ir.DAG) (bool, error) {
								require.Equal(t, full.ProcGroup(), dag.ProcGroup())
								return busy && guard == "running", nil
							}
							planner.cfg.IsQueued = func(_ context.Context, dag *ir.DAG) (bool, error) {
								require.Equal(t, full.ProcGroup(), dag.ProcGroup())
								return busy && guard == "queued", nil
							}
							planner.cfg.Enqueue = func(_ context.Context, entry DAGEntry, runID string, _ ir.TriggerType, _ time.Time, _ string) error {
								require.Equal(t, full.ProcGroup(), entry.DAG.ProcGroup())
								enqueued[runID]++
								return nil
							}

							require.NoError(t, planner.Init(t.Context(), entries))
							return planner
						}
						planner := newPlanner(true)
						require.Empty(t, planner.Plan(t.Context(), now))
						busy = false
						runs := planner.Plan(t.Context(), now.Add(time.Minute))
						require.Len(t, runs, 1)
						require.Equal(t, ir.TriggerTypeCatchUp, runs[0].TriggerType)
						var want time.Time
						switch policy {
						case ir.OverlapPolicyAll:
							want = now.Add(-2 * time.Minute)
						case ir.OverlapPolicySkip:
							want = now.Add(-time.Minute)
						case ir.OverlapPolicyLatest:
							want = now
						}
						require.True(t, want.Equal(runs[0].ScheduledTime))
						planner.DispatchRun(t.Context(), runs[0])
						require.Equal(t, 1, enqueued[runs[0].RunID])
						disabled := newPlanner(false)
						runs = disabled.Plan(t.Context(), now)
						require.Len(t, runs, 1)
						require.Equal(t, ir.TriggerTypeScheduler, runs[0].TriggerType)
					})
				}
			})
		}
	}
}

func TestBaseRefreshUpdatesPlanner(t *testing.T) {
	t.Parallel()

	for _, recursive := range []bool{false, true} {
		t.Run(fmt.Sprint(recursive), func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "dags")
			require.NoError(t, os.MkdirAll(dir, 0750))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "scheduled.yaml"), []byte("name: scheduled\nsteps:\n  - run: echo tick\n"), 0600))
			base := filepath.Join(root, "base.yaml")
			require.NoError(t, os.WriteFile(base, []byte("queue: old\nschedule: '0 * * * *'\n"), 0600))
			repo := testutil.NewFileDAGRepository(dir, filedag.WithBaseConfig(base), filedag.WithRecursiveDiscovery(recursive))
			reader := filedag.NewFileEntryReader(dir, repo, recursive, base)
			require.NoError(t, reader.Init(t.Context()))
			t.Cleanup(reader.Stop)
			planner, _ := newTestTickPlanner(nil)
			require.NoError(t, planner.Init(t.Context(), reader.Entries()))
			require.NoError(t, os.WriteFile(base, []byte("queue: updated\nschedule: '*/5 * * * *'\n"), 0600))
			go reader.Start(t.Context())
			select {
			case event := <-reader.Events():
				require.Equal(t, DAGChangeUpdated, event.Type)
				planner.applyEvent(t.Context(), event)
			case <-time.After(3 * time.Second):
				t.Fatal("base update did not notify the planner")
			}
			dag := planner.entries["scheduled"].DAG
			require.Equal(t, "updated", dag.ProcGroup())
			require.Equal(t, "*/5 * * * *", dag.Schedule[0].Expression)
		})
	}
}

// lastSlot is the DAG's latest start slot as the planner keeps it.
func lastSlot(tp *TickPlanner, dagName string) *schedulerstate.ScheduleSlot {
	tp.mu.RLock()
	defer tp.mu.RUnlock()
	return tp.watermarkState.DAGs[dagName].LastSlot
}

// Each due cron slot keeps what came of it: why a guard held it back, or
// that it was planned to run. A slot a guard declined also reaches the slot
// index with its reason; a failed check or a slot that already ran does not.
func TestTickPlanner_SlotOutcomes(t *testing.T) {
	t.Parallel()

	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	errCheck := errors.New("check failed")
	for _, tc := range []struct {
		name    string
		set     func(*TickPlanner, *ir.DAG)
		want    schedulerstate.SlotOutcome
		skipped string
	}{
		{"planned", func(*TickPlanner, *ir.DAG) {}, schedulerstate.SlotPlanned, ""},
		{"running", func(tp *TickPlanner, _ *ir.DAG) {
			tp.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return true, nil }
		}, schedulerstate.SlotRunning, "running"},
		{"queued", func(tp *TickPlanner, _ *ir.DAG) {
			tp.cfg.IsQueued = func(context.Context, *ir.DAG) (bool, error) { return true, nil }
		}, schedulerstate.SlotQueued, "queued"},
		{"check error", func(tp *TickPlanner, _ *ir.DAG) {
			tp.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return false, errCheck }
		}, schedulerstate.SlotFailed, ""},
		{"done", func(tp *TickPlanner, _ *ir.DAG) {
			tp.cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
				return ir.DAGRunStatus{Status: ir.Succeeded, ScheduleTime: "2026-02-07T12:00:00Z"}, nil
			}
		}, schedulerstate.SlotDone, ""},
		{"succeeded", func(tp *TickPlanner, dag *ir.DAG) {
			dag.SkipIfSuccessful = true
			tp.cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
				return ir.DAGRunStatus{Status: ir.Succeeded, StartedAt: "2026-02-07T11:30:00Z"}, nil
			}
		}, schedulerstate.SlotSucceeded, "succeeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tp, _ := newTestTickPlanner(&mockStateStore{})
			var skipped []string
			tp.cfg.RecordSkippedSlot = func(_ context.Context, dagName string, at time.Time, schedule, reason string) error {
				assert.Equal(t, "hourly", dagName)
				assert.Equal(t, slot, at)
				assert.Equal(t, "0 * * * *", schedule)
				skipped = append(skipped, reason)
				return nil
			}
			dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
			tc.set(tp, dag)
			require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

			tp.Plan(t.Context(), slot)

			assert.Equal(t, &schedulerstate.ScheduleSlot{At: slot, Outcome: tc.want}, lastSlot(tp, "hourly"))
			if tc.skipped == "" {
				assert.Empty(t, skipped)
			} else {
				assert.Equal(t, []string{tc.skipped}, skipped)
			}
		})
	}
}

// A slot one schedule declines but another schedule firing at the same time
// runs is not recorded as skipped: its run records it.
func TestTickPlanner_SlotRunByAnotherScheduleIsNotSkipped(t *testing.T) {
	t.Parallel()

	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp, _ := newTestTickPlanner(&mockStateStore{})
	var skipped []string
	tp.cfg.RecordSkippedSlot = func(_ context.Context, _ string, _ time.Time, schedule, reason string) error {
		skipped = append(skipped, schedule+" "+reason)
		return nil
	}
	// The 11:15 success holds back the hourly slot, whose previous fire is
	// 11:00, but not the half-hourly one, whose previous fire is 11:30.
	tp.cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
		return ir.DAGRunStatus{Status: ir.Succeeded, StartedAt: "2026-02-07T11:15:00Z"}, nil
	}
	dag := &ir.DAG{Name: "twice", SkipIfSuccessful: true, Schedule: []ir.Schedule{
		mustParseSchedule(t, "0 * * * *"),
		mustParseSchedule(t, "*/30 * * * *"),
	}}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

	runs := tp.Plan(t.Context(), slot)

	require.Len(t, runs, 1)
	assert.Equal(t, slot, runs[0].ScheduledTime)
	assert.Empty(t, skipped)
}

// A planned slot settles as dispatched or failed by its dispatch, even when
// the dispatch finishes before the tick advances; planning it again changes
// nothing.
func TestTickPlanner_DispatchSettlesSlot(t *testing.T) {
	t.Parallel()

	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		err  error
		want schedulerstate.SlotOutcome
	}{
		{"dispatched", nil, schedulerstate.SlotDispatched},
		{"failed", errors.New("spawn failed"), schedulerstate.SlotFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tp, _ := newTestTickPlanner(&mockStateStore{})
			tp.cfg.Dispatch = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error { return tc.err }
			dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
			require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

			runs := tp.Plan(t.Context(), slot)
			require.Len(t, runs, 1)
			tp.DispatchRun(t.Context(), runs[0])
			tp.Advance(slot)
			assert.False(t, tp.recordSlot("hourly", slot, schedulerstate.SlotPlanned), "a settled slot is not planned again")

			assert.Equal(t, &schedulerstate.ScheduleSlot{At: slot, Outcome: tc.want}, lastSlot(tp, "hourly"))
		})
	}
}

// The latest slot never moves back to an earlier one.
func TestTickPlanner_SlotNeverMovesBack(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{})
	require.NoError(t, tp.Init(t.Context(), nil))
	later := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)

	require.True(t, tp.recordSlot("dag", later, schedulerstate.SlotMissed))
	assert.False(t, tp.recordSlot("dag", later.Add(-time.Hour), schedulerstate.SlotDispatched))
	assert.Equal(t, &schedulerstate.ScheduleSlot{At: later, Outcome: schedulerstate.SlotMissed}, lastSlot(tp, "dag"))
}

// A slot that was dispatched stays so when it is looked at again, as by a
// scheduler restarted within the slot's minute.
func TestTickPlanner_DispatchedSlotStays(t *testing.T) {
	t.Parallel()

	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp, _ := newTestTickPlanner(&mockStateStore{})
	require.NoError(t, tp.Init(t.Context(), nil))

	require.True(t, tp.recordSlot("dag", slot, schedulerstate.SlotDispatched))
	assert.False(t, tp.recordSlot("dag", slot, schedulerstate.SlotRunning))
	assert.Equal(t, schedulerstate.SlotDispatched, lastSlot(tp, "dag").Outcome)
}

// A catch-up slot records its dispatch, and one its overlap policy drops
// records the overlap, in the scheduler state and in the slot index.
func TestTickPlanner_CatchupSlots(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{state: newMockState(time.Date(2026, 2, 7, 10, 0, 0, 0, time.UTC))})
	tp.cfg.Enqueue = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error { return nil }
	var skipped []string
	tp.cfg.RecordSkippedSlot = func(_ context.Context, _ string, _ time.Time, _, reason string) error {
		skipped = append(skipped, reason)
		return nil
	}
	dag := newHourlyCatchupDAG(t, "catchup")
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))
	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)

	runs := tp.Plan(t.Context(), now)
	require.Len(t, runs, 1)
	tp.DispatchRun(t.Context(), runs[0])
	assert.Equal(t, &schedulerstate.ScheduleSlot{At: runs[0].ScheduledTime, Outcome: schedulerstate.SlotDispatched},
		lastSlot(tp, "catchup"))

	dag.OverlapPolicy = ir.OverlapPolicySkip
	tp.buffers["catchup"].overlapPolicy = ir.OverlapPolicySkip
	tp.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return true, nil }
	tp.Plan(t.Context(), now.Add(time.Minute))
	assert.Equal(t, schedulerstate.SlotOverlap, lastSlot(tp, "catchup").Outcome)
	assert.Equal(t, []string{"overlap"}, skipped)
}

// Catchup leaves a slot a backfill holds and records it done.
func TestTickPlanner_CatchupSkipsSlotABackfillHolds(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{state: newMockState(time.Date(2026, 2, 7, 10, 0, 0, 0, time.UTC))})
	var enqueued int
	tp.cfg.Enqueue = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error {
		enqueued++
		return nil
	}
	tp.cfg.BackfillGuard = func(context.Context, DAGEntry, time.Time, func() error) (bool, error) { return true, nil }
	dag := newHourlyCatchupDAG(t, "catchup")
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

	runs := tp.Plan(t.Context(), time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC))
	require.Len(t, runs, 1)
	tp.DispatchRun(t.Context(), runs[0])

	assert.Zero(t, enqueued)
	assert.Equal(t, &schedulerstate.ScheduleSlot{At: runs[0].ScheduledTime, Outcome: schedulerstate.SlotDone}, lastSlot(tp, "catchup"))
}

// A scheduler that starts after its last tick records, for each DAG it does
// not catch up, the latest slot that came due meanwhile as missed; the
// current minute's slot is left to the first tick. A DAG caught up or
// suspended records none.
func TestTickPlanner_InitRecordsMissedSlot(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{state: newMockState(time.Date(2026, 2, 7, 9, 30, 0, 0, time.UTC))})
	tp.cfg.IsSuspended = func(_ context.Context, name string) (bool, error) { return name == "suspended", nil }
	hourly := func(name string) *ir.DAG {
		return &ir.DAG{Name: name, Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
	}
	suspended := hourly("suspended")
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(hourly("hourly"), newHourlyCatchupDAG(t, "catchup"), suspended)))

	assert.Equal(t, &schedulerstate.ScheduleSlot{At: time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC), Outcome: schedulerstate.SlotMissed},
		lastSlot(tp, "hourly"))
	assert.Nil(t, lastSlot(tp, "catchup"))
	assert.Nil(t, lastSlot(tp, "suspended"))
}

// A slot left planned when the scheduler stopped is dispatched once the
// DAG's latest run is of that slot; otherwise it stays planned. A manual run
// started for the slot is not the scheduler's run of it.
func TestTickPlanner_InitSettlesPlannedSlot(t *testing.T) {
	t.Parallel()

	slot := time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name         string
		scheduleTime string
		triggerType  ir.TriggerType
		want         schedulerstate.SlotOutcome
	}{
		{"ran", "2026-02-07T11:00:00Z", ir.TriggerTypeScheduler, schedulerstate.SlotDispatched},
		{"never ran", "2026-02-07T10:00:00Z", ir.TriggerTypeScheduler, schedulerstate.SlotPlanned},
		{"manual run of the slot", "2026-02-07T11:00:00Z", ir.TriggerTypeManual, schedulerstate.SlotPlanned},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := newMockState(time.Date(2026, 2, 7, 11, 0, 0, 0, time.UTC))
			state.DAGs["hourly"] = schedulerstate.DAGWatermark{
				LastSlot: &schedulerstate.ScheduleSlot{At: slot, Outcome: schedulerstate.SlotPlanned},
			}
			tp, _ := newTestTickPlanner(&mockStateStore{state: state})
			tp.cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
				return ir.DAGRunStatus{Status: ir.Succeeded, ScheduleTime: tc.scheduleTime, TriggerType: tc.triggerType}, nil
			}
			dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}

			require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

			assert.Equal(t, &schedulerstate.ScheduleSlot{At: slot, Outcome: tc.want}, lastSlot(tp, "hourly"))
		})
	}
}

// A tick that wakes late records the latest slot it slept through as
// missed, even without queues; the slot of the tick it wakes at is its own.
func TestTickPlanner_ResumeRecordsMissedSlot(t *testing.T) {
	t.Parallel()

	start := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp, _ := newTestTickPlanner(&mockStateStore{})
	tp.cfg.QueuesEnabled = false
	dag := &ir.DAG{Name: "quarterly", Schedule: []ir.Schedule{mustParseSchedule(t, "*/15 * * * *")}}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))
	tp.Advance(start)

	tp.resume(t.Context(), start.Add(30*time.Minute))

	assert.Equal(t, &schedulerstate.ScheduleSlot{At: start.Add(15 * time.Minute), Outcome: schedulerstate.SlotMissed},
		lastSlot(tp, "quarterly"))
}

// A live run and the replay of its slot must collide, so that only one of them
// can run after a failover.
func TestLiveCatchupSameID(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{})
	dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)

	live := tp.createPlannedRun(DAGEntry{DAG: dag}, dag.Schedule[0], slot, ir.TriggerTypeScheduler)
	replay := tp.createPlannedRun(DAGEntry{DAG: dag}, dag.Schedule[0], slot, ir.TriggerTypeCatchUp)

	assert.Equal(t, live.RunID, replay.RunID)
}

// When a failed dispatch cannot be checked against the stored runs, the slot may
// have started, so it is neither recorded as failed nor dropped from catch-up.
func TestDispatchLookupError(t *testing.T) {
	t.Parallel()

	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	newPlanner := func(t *testing.T) (*TickPlanner, *ir.DAG) {
		t.Helper()
		tp, _ := newTestTickPlanner(&mockStateStore{})
		dispatchErr := errors.New("dispatch failed")
		tp.cfg.Dispatch = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error { return dispatchErr }
		tp.cfg.Enqueue = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error { return dispatchErr }
		tp.cfg.RunExists = func(_ context.Context, _ *ir.DAG, runID string) (bool, error) {
			if strings.HasPrefix(runID, slotPrefix) {
				return false, errors.New("unreadable")
			}
			return false, nil
		}
		dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
		require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))
		return tp, dag
	}

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		tp, _ := newPlanner(t)

		runs := tp.Plan(t.Context(), slot)
		require.Len(t, runs, 1)
		tp.DispatchRun(t.Context(), runs[0])

		assert.Equal(t, &schedulerstate.ScheduleSlot{At: slot, Outcome: schedulerstate.SlotPlanned}, lastSlot(tp, "hourly"))
	})

	t.Run("catch-up", func(t *testing.T) {
		t.Parallel()
		tp, dag := newPlanner(t)

		run := tp.createPlannedRun(DAGEntry{DAG: dag}, dag.Schedule[0], slot, ir.TriggerTypeCatchUp)
		tp.DispatchRun(t.Context(), run)

		item, ok := tp.buffers[dag.Name].Peek()
		require.True(t, ok, "the slot stays in the catch-up buffer")
		assert.Equal(t, slot, item.ScheduledTime)
	})
}

// A distributed dispatch can fail because another scheduler already started the
// slot. That slot ran, so it must not be recorded as failed or replayed.
func TestDispatchExistingRun(t *testing.T) {
	t.Parallel()

	tp, _ := newTestTickPlanner(&mockStateStore{})
	tp.cfg.Dispatch = func(context.Context, DAGEntry, string, ir.TriggerType, time.Time, string) error {
		return errors.New("dag-run already exists")
	}
	tp.cfg.RunExists = func(context.Context, *ir.DAG, string) (bool, error) { return true, nil }
	dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

	slot := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(t.Context(), slot)
	require.Len(t, runs, 1)
	tp.DispatchRun(t.Context(), runs[0])

	assert.Equal(t, &schedulerstate.ScheduleSlot{At: slot, Outcome: schedulerstate.SlotDispatched}, lastSlot(tp, "hourly"))
}

// Slots that fell between a failed scheduler's last tick and the takeover are
// replayed once, within the recovery window and only after a takeover. The
// first tick runs the current minute's slot, so it is never replayed.
func TestFailoverRecovery(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	now := base.Add(2*time.Minute + 40*time.Second)
	window := 2 * time.Minute
	missed := func(at time.Time) *schedulerstate.ScheduleSlot {
		return &schedulerstate.ScheduleSlot{At: at, Outcome: schedulerstate.SlotMissed}
	}
	planned := func(at time.Time) *schedulerstate.ScheduleSlot {
		return &schedulerstate.ScheduleSlot{At: at, Outcome: schedulerstate.SlotPlanned}
	}
	for _, tc := range []struct {
		name       string
		lastTick   time.Time
		lastSlot   *schedulerstate.ScheduleSlot
		window     time.Duration
		noQueues   bool
		wantReplay []time.Time
		wantSlot   *schedulerstate.ScheduleSlot
	}{
		{name: "gap", lastTick: base, window: window, wantReplay: []time.Time{base.Add(time.Minute)}},
		{
			name:       "only inside the window",
			lastTick:   base.Add(-10 * time.Minute),
			window:     window,
			wantReplay: []time.Time{base.Add(time.Minute)},
			wantSlot:   missed(base),
		},
		{
			name:       "planned but never started",
			lastTick:   base.Add(time.Minute),
			lastSlot:   planned(base.Add(time.Minute)),
			window:     window,
			wantReplay: []time.Time{base.Add(time.Minute)},
		},
		{
			name:     "planned in the current minute",
			lastTick: base.Add(2 * time.Minute),
			lastSlot: planned(base.Add(2 * time.Minute)),
			window:   window,
		},
		{name: "normal start", lastTick: base, wantSlot: missed(base.Add(time.Minute))},
		{name: "queues disabled", lastTick: base, window: window, noQueues: true, wantSlot: missed(base.Add(time.Minute))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag := &ir.DAG{Name: "minutely", Schedule: []ir.Schedule{mustParseSchedule(t, "* * * * *")}}
			state := newMockState(tc.lastTick)
			state.DAGs = map[string]schedulerstate.DAGWatermark{dag.Name: {LastSlot: tc.lastSlot}}
			tp, _ := newTestTickPlanner(&mockStateStore{state: state})
			tp.cfg.Clock = func() time.Time { return now }
			tp.cfg.QueuesEnabled = !tc.noQueues
			tp.cfg.RecoveryWindow = func() time.Duration { return tc.window }

			require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

			var replayed []time.Time
			if buffer := tp.buffers[dag.Name]; buffer != nil {
				for _, item := range buffer.items {
					assert.Equal(t, ir.TriggerTypeCatchUp, item.TriggerType)
					replayed = append(replayed, item.ScheduledTime.UTC())
				}
			}
			assert.Equal(t, tc.wantReplay, replayed)
			if tc.wantSlot != nil {
				assert.Equal(t, tc.wantSlot, lastSlot(tp, dag.Name))
			}
		})
	}
}

// periodRecorder keeps the periods the planner records as ended, and the
// DAGs whose held-back slots it records.
type periodRecorder struct {
	mu          sync.Mutex
	periods     []schedulerstate.Period
	waitingDAGs []string
}

func (r *periodRecorder) AddDown(_ context.Context, down schedulerstate.Period) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.periods = append(r.periods, schedulerstate.Period{From: down.From, To: down.To, Reason: schedulerstate.PeriodDown})
	return nil
}

func (r *periodRecorder) AddSuspended(_ context.Context, dag string, _ schedulerstate.Period) error {
	return fmt.Errorf("the scheduler records no suspension, as of %s", dag)
}

func (r *periodRecorder) AddWaiting(_ context.Context, dag string, held schedulerstate.Period) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	held.Reason = schedulerstate.PeriodWaiting
	r.periods = append(r.periods, held)
	r.waitingDAGs = append(r.waitingDAGs, dag)
	return nil
}

func (r *periodRecorder) Ended(context.Context, string) ([]schedulerstate.Period, schedulerstate.Dismissal, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.periods), schedulerstate.Dismissal{}, nil
}

func (r *periodRecorder) EndedForDAGs(context.Context) (schedulerstate.EndedPeriods, error) {
	return r.Ended, nil
}

func (r *periodRecorder) Dismiss(context.Context, string, schedulerstate.Dismissal) error {
	return errors.New("the scheduler records no dismissal")
}

// A scheduler that starts more than a minute after the last tick records the
// time between as one period in which no scheduler ran, up to its first tick,
// which runs its own minute. A takeover replays the slots of its recovery
// window, so the period ends where the window starts.
func TestTickPlanner_InitRecordsOutage(t *testing.T) {
	t.Parallel()
	feb7 := func(hour, minute int) time.Time { return time.Date(2026, 2, 7, hour, minute, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name     string
		lastTick time.Time
		recovery time.Duration
		want     []schedulerstate.Period
	}{
		{name: "outage", lastTick: feb7(9, 0), want: []schedulerstate.Period{{From: feb7(9, 0), To: feb7(12, 0), Reason: schedulerstate.PeriodDown}}},
		{name: "takeover", lastTick: feb7(9, 0), recovery: 2 * time.Minute, want: []schedulerstate.Period{{From: feb7(9, 0), To: feb7(11, 58), Reason: schedulerstate.PeriodDown}}},
		{name: "restart within a minute", lastTick: feb7(11, 59)},
		{name: "first start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tp, _ := newTestTickPlanner(&mockStateStore{state: newMockState(tc.lastTick)})
			periods := &periodRecorder{}
			tp.cfg.Periods = periods
			tp.cfg.RecoveryWindow = func() time.Duration { return tc.recovery }
			dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
			require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

			recorded, _, err := periods.Ended(t.Context(), "")
			require.NoError(t, err)
			assert.Equal(t, tc.want, recorded)
		})
	}
}

// A tick that comes late, as after the host slept, records the time it
// missed as a period in which no scheduler ran.
func TestTickPlanner_ResumeRecordsOutage(t *testing.T) {
	t.Parallel()
	tp, _ := newTestTickPlanner(&mockStateStore{})
	periods := &periodRecorder{}
	tp.cfg.Periods = periods
	dag := &ir.DAG{Name: "quarterly", Schedule: []ir.Schedule{mustParseSchedule(t, "*/15 * * * *")}}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))
	lastTick := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp.Advance(lastTick)

	tp.resume(t.Context(), lastTick.Add(45*time.Minute))

	recorded, _, err := periods.Ended(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, []schedulerstate.Period{
		{From: lastTick, To: lastTick.Add(45 * time.Minute), Reason: schedulerstate.PeriodDown},
	}, recorded)
}

// reportDAG returns an hourly DAG kept in the file report.yaml.
func reportDAG(t *testing.T) *ir.DAG {
	t.Helper()
	return &ir.DAG{Name: "nightly", Location: "/dags/report.yaml", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
}

// runningStatus returns the status of a running run whose step waits since
// waitSince, or works when waitSince is zero.
func runningStatus(waitSince time.Time) ir.DAGRunStatus {
	node := &ir.Node{Status: ir.NodeRunning}
	if !waitSince.IsZero() {
		node.WaitingFor = &ir.StepWait{Kind: ir.WaitService, Target: "db:5432", Since: stringutil.FormatTime(waitSince)}
	}
	return ir.DAGRunStatus{Status: ir.Running, Nodes: []*ir.Node{node}}
}

// A live slot that an active run holds back counts as held back by a wait
// when the latest run of the DAG waits, also on a worker, from the fire
// before it. A slot that a working step or a queued run holds back does not.
func TestTickPlanner_RecordsLiveSlotsAWaitHeldBack(t *testing.T) {
	t.Parallel()
	hour := func(h int) time.Time { return time.Date(2026, 2, 7, h, 0, 0, 0, time.UTC) }
	waits := runningStatus(hour(11).Add(30 * time.Minute))
	held := []schedulerstate.Period{
		{From: hour(11), To: hour(12), Reason: schedulerstate.PeriodWaiting},
		{From: hour(12), To: hour(13), Reason: schedulerstate.PeriodWaiting},
	}
	for _, tc := range []struct {
		name    string
		running bool
		queued  bool
		latest  ir.DAGRunStatus
		want    []schedulerstate.Period
	}{
		{name: "wait", running: true, latest: waits, want: held},
		// A run on a worker has no process here; its status holds the slot back.
		{name: "wait on a worker", latest: waits, want: held},
		{name: "working step", running: true, latest: runningStatus(time.Time{})},
		{name: "queued run", queued: true, latest: waits},
		{name: "no active run", latest: ir.DAGRunStatus{Status: ir.Succeeded}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tp, _ := newTestTickPlanner(&mockStateStore{})
			periods := &periodRecorder{}
			tp.cfg.Periods = periods
			tp.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return tc.running, nil }
			tp.cfg.IsQueued = func(context.Context, *ir.DAG) (bool, error) { return tc.queued, nil }
			tp.cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) { return tc.latest, nil }
			require.NoError(t, tp.Init(t.Context(), testDAGEntries(reportDAG(t))))

			tp.Plan(t.Context(), hour(12))
			tp.Plan(t.Context(), hour(13))

			assert.Equal(t, tc.want, recordedPeriods(t, tp))
			for _, key := range periods.waitingDAGs {
				assert.Equal(t, "report", key, "periods are kept by file name")
			}
		})
	}
}

// A scheduler that starts again in the minute of a slot evaluates the slot
// again, while the run that the slot started waits. That slot does not count
// as held back by the wait; the next one does.
func TestTickPlanner_RecordsNoOwnSlotOfAWaitingRunAfterARestart(t *testing.T) {
	t.Parallel()
	hour := func(h int) time.Time { return time.Date(2026, 2, 7, h, 0, 0, 0, time.UTC) }
	tp, _ := newTestTickPlanner(&mockStateStore{state: newMockState(hour(12))})
	tp.cfg.Periods = &periodRecorder{}
	tp.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return true, nil }
	tp.cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
		status := runningStatus(hour(12).Add(5 * time.Second))
		status.TriggerType = ir.TriggerTypeScheduler
		status.ScheduleTime = stringutil.FormatTime(hour(12))
		return status, nil
	}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(reportDAG(t))))

	tp.Plan(t.Context(), hour(12))
	tp.Plan(t.Context(), hour(13))

	want := []schedulerstate.Period{{From: hour(12), To: hour(13), Reason: schedulerstate.PeriodWaiting}}
	assert.Equal(t, want, recordedPeriods(t, tp))
}

// A scheduler that starts during a wait records the outage apart from the
// slots the wait held back. Catch-up decides what comes of the slots it
// queues, also of the one in the minute it starts in: overlap_policy skip
// drops each while the run waits, which counts as held back by the wait, also
// a slot that came due before the wait began. The policies all and latest keep
// the slots for after the wait, which does not.
func TestTickPlanner_RecordsCatchupSlotsAWaitHeldBack(t *testing.T) {
	t.Parallel()
	hour := func(h, minute int) time.Time { return time.Date(2026, 2, 7, h, minute, 0, 0, time.UTC) }
	down := schedulerstate.Period{From: hour(9, 0), To: hour(12, 0), Reason: schedulerstate.PeriodDown}
	held := func(from, to int) schedulerstate.Period {
		return schedulerstate.Period{From: hour(from, 0), To: hour(to, 0), Reason: schedulerstate.PeriodWaiting}
	}
	for _, tc := range []struct {
		name    string
		catchup bool
		policy  ir.OverlapPolicy
		want    []schedulerstate.Period
	}{
		{name: "no catch-up", want: []schedulerstate.Period{down, held(11, 12)}},
		{name: "skip", catchup: true, policy: ir.OverlapPolicySkip, want: []schedulerstate.Period{down, held(9, 10), held(10, 11), held(11, 12)}},
		{name: "all", catchup: true, policy: ir.OverlapPolicyAll, want: []schedulerstate.Period{down}},
		{name: "latest", catchup: true, policy: ir.OverlapPolicyLatest, want: []schedulerstate.Period{down}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tp, _ := newTestTickPlanner(&mockStateStore{state: newMockState(hour(9, 0))})
			tp.cfg.Periods = &periodRecorder{}
			tp.cfg.IsRunning = func(context.Context, *ir.DAG) (bool, error) { return true, nil }
			tp.cfg.GetLatestStatus = func(context.Context, *ir.DAG) (ir.DAGRunStatus, error) {
				return runningStatus(hour(11, 30)), nil
			}
			dag := reportDAG(t)
			if tc.catchup {
				dag.CatchupWindow = 6 * time.Hour
				dag.OverlapPolicy = tc.policy
			}
			require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

			for minute := range 3 {
				tp.Plan(t.Context(), hour(12, minute))
			}

			assert.Equal(t, tc.want, recordedPeriods(t, tp))
		})
	}
}

// flakyPeriods fails its first Add, as a store briefly unavailable.
type flakyPeriods struct {
	periodRecorder
	failed bool
}

func (r *flakyPeriods) AddDown(ctx context.Context, down schedulerstate.Period) error {
	if !r.failed {
		r.failed = true
		return errors.New("period store unavailable")
	}
	return r.periodRecorder.AddDown(ctx, down)
}

// An outage whose period cannot be recorded is kept and recorded again as the
// scheduler plans its ticks, though the late tick moves the last tick past
// it.
func TestTickPlanner_RetriesOutage(t *testing.T) {
	t.Parallel()
	tp, _ := newTestTickPlanner(&mockStateStore{})
	periods := &flakyPeriods{}
	tp.cfg.Periods = periods
	dag := &ir.DAG{Name: "quarterly", Schedule: []ir.Schedule{mustParseSchedule(t, "*/15 * * * *")}}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))
	lastTick := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp.Advance(lastTick)

	late := lastTick.Add(45 * time.Minute)
	tp.resume(t.Context(), late)
	tp.Plan(t.Context(), late)
	tp.Advance(late)

	recorded, _, err := periods.Ended(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, []schedulerstate.Period{
		{From: lastTick, To: late, Reason: schedulerstate.PeriodDown},
	}, recorded)
}

// failingPeriods fails every Add while fail is set.
type failingPeriods struct {
	periodRecorder
	fail bool
}

func (r *failingPeriods) AddDown(ctx context.Context, down schedulerstate.Period) error {
	if r.fail {
		return errors.New("period store unavailable")
	}
	return r.periodRecorder.AddDown(ctx, down)
}

// While the period store fails, the outages kept to record later are bounded:
// the newest 10, an outage that begins where the last kept one ends joining
// it.
func TestTickPlanner_BoundsPendingOutages(t *testing.T) {
	t.Parallel()
	tp, _ := newTestTickPlanner(&mockStateStore{})
	periods := &failingPeriods{fail: true}
	tp.cfg.Periods = periods
	dag := &ir.DAG{Name: "quarterly", Schedule: []ir.Schedule{mustParseSchedule(t, "*/15 * * * *")}}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

	start := time.Date(2026, 2, 7, 0, 0, 0, 0, time.UTC)
	var want []schedulerstate.Period
	for i := range 12 {
		from := start.Add(time.Duration(i) * time.Hour)
		tp.Advance(from)
		tp.resume(t.Context(), from.Add(30*time.Minute))
		want = append(want, schedulerstate.Period{From: from, To: from.Add(30 * time.Minute), Reason: schedulerstate.PeriodDown})
	}
	last := want[len(want)-1].To
	tp.Advance(last)
	tp.resume(t.Context(), last.Add(30*time.Minute))
	want[len(want)-1].To = last.Add(30 * time.Minute)

	periods.fail = false
	tp.Plan(t.Context(), last.Add(30*time.Minute))

	recorded, _, err := periods.Ended(t.Context(), "")
	require.NoError(t, err)
	assert.Equal(t, want[2:], recorded)
}

// While outages keep failing to record, the planner warns at the first
// failure and then at most every 10 minutes, and says once when they record
// again.
func TestTickPlanner_SpacesOutageWarnings(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{buf: new(bytes.Buffer)}
	ctx := logger.WithFixedLogger(t.Context(), logger.NewLogger(
		logger.WithFormat("text"), logger.WithWriter(logs),
	))
	tp, _ := newTestTickPlanner(&mockStateStore{})
	periods := &failingPeriods{fail: true}
	tp.cfg.Periods = periods
	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	tp.cfg.Clock = func() time.Time { return now }
	dag := &ir.DAG{Name: "quarterly", Schedule: []ir.Schedule{mustParseSchedule(t, "*/15 * * * *")}}
	require.NoError(t, tp.Init(ctx, testDAGEntries(dag)))
	tp.Advance(now)
	tick := func() {
		now = now.Add(time.Minute)
		tp.Plan(ctx, now)
		tp.Advance(now)
	}
	failed := func() int { return strings.Count(logs.String(), "Failed to record the time no scheduler ran") }

	now = now.Add(45 * time.Minute)
	tp.resume(ctx, now)
	for range 19 {
		tick()
	}
	assert.Equal(t, 2, failed(), "at 12:45 and 12:55")

	periods.fail = false
	tick()
	tick()
	assert.Equal(t, 1, strings.Count(logs.String(), "Recorded the time no scheduler ran"))
	recorded, _, err := periods.Ended(ctx, "")
	require.NoError(t, err)
	assert.Len(t, recorded, 1)

	periods.fail = true
	tp.resume(ctx, now.Add(2*time.Minute))
	assert.Equal(t, 3, failed(), "a new failure warns at once")
}

// The planner records when it first tracked a DAG, once: at startup or when
// the DAG is added. Ticks, reloads, and rewrites of the state file keep it,
// and a renamed DAG is a new DAG with its own.
func TestTickPlanner_KeepsWhenADAGWasFirstSeen(t *testing.T) {
	t.Parallel()
	states := store.NewSchedulerStateStore(file.NewCollection(t.TempDir(), file.WithIndentedJSON()))
	now := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	hourly := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
	start := func() *TickPlanner {
		tp, _ := newTestTickPlanner(states)
		tp.cfg.Clock = func() time.Time { return now }
		require.NoError(t, tp.Init(t.Context(), testDAGEntries(hourly)))
		return tp
	}
	firstSeen := func(tp *TickPlanner, dag string) time.Time { return tp.dagWatermark(dag).FirstSeen }

	tp := start()
	seen := now
	assert.True(t, seen.Equal(firstSeen(tp, "hourly")), "first seen at %s", firstSeen(tp, "hourly"))

	for range 2 {
		now = now.Add(time.Hour)
		tp.Plan(t.Context(), now)
		tp.Advance(now)
		tp.Flush(t.Context())
		tp = start()
		assert.True(t, seen.Equal(firstSeen(tp, "hourly")), "kept at %s", firstSeen(tp, "hourly"))
	}

	now = now.Add(time.Hour)
	renamed := &ir.DAG{Name: "renamed", Schedule: hourly.Schedule}
	tp.applyEvent(t.Context(), DAGChangeEvent{Type: DAGChangeDeleted, DAGEntry: DAGEntry{DAG: hourly}})
	tp.applyEvent(t.Context(), DAGChangeEvent{Type: DAGChangeAdded, DAGEntry: DAGEntry{DAG: renamed}})
	assert.True(t, now.Equal(firstSeen(tp, "renamed")), "a renamed DAG is first seen at %s", firstSeen(tp, "renamed"))
	added := now
	now = now.Add(time.Hour)
	tp.applyEvent(t.Context(), DAGChangeEvent{Type: DAGChangeUpdated, DAGEntry: DAGEntry{DAG: renamed}})
	assert.True(t, added.Equal(firstSeen(tp, "renamed")), "an update keeps it")
}

// A state file written by a build that kept a tally of missed slots, with a
// DAG held and a missed gap, loads without them; the scheduler runs the next
// slot and writes the file back without them.
func TestTickPlanner_LoadsStateWithMissedGap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{
  "version": 4,
  "dags": {
    "hourly": {
      "lastScheduledTime": "2026-02-07T11:00:00Z",
      "skipSuccessResetAt": "0001-01-01T00:00:00Z",
      "lastSlot": {"at": "2026-02-07T11:00:00Z", "outcome": "dispatched"},
      "heldSince": "2026-02-07T09:00:00Z",
      "heldBy": "paused",
      "missed": {"from": "2026-02-07T06:00:00Z", "to": "2026-02-07T08:00:00Z", "through": "2026-02-07T07:59:59Z", "reason": "down", "slots": 2}
    }
  }
}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "checkpoint.json"), []byte(`{"lastTick": "2026-02-07T11:59:00Z"}`), 0o600))
	tp, _ := newTestTickPlanner(store.NewSchedulerStateStore(file.NewCollection(dir, file.WithIndentedJSON())))
	dag := &ir.DAG{Name: "hourly", Schedule: []ir.Schedule{mustParseSchedule(t, "0 * * * *")}}
	require.NoError(t, tp.Init(t.Context(), testDAGEntries(dag)))

	noon := time.Date(2026, 2, 7, 12, 0, 0, 0, time.UTC)
	runs := tp.Plan(t.Context(), noon)
	require.Len(t, runs, 1)
	assert.Equal(t, noon, runs[0].ScheduledTime)
	tp.Advance(noon)
	tp.Flush(t.Context())

	saved, err := os.ReadFile(filepath.Join(dir, "state.json"))
	require.NoError(t, err)
	assert.Contains(t, string(saved), `"lastScheduledTime": "2026-02-07T12:00:00Z"`)
	for _, field := range []string{"heldSince", "heldBy", "missed"} {
		assert.NotContains(t, string(saved), field)
	}
}
