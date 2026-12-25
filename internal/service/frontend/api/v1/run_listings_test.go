// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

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

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/eventstore"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	fileeventstore "github.com/dagucloud/dagu/v2/internal/persis/file/eventstore"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countingRunStore counts the listings of runs, each of which reads the run
// directories of every DAG. read, when set, sees the statuses of each listing,
// of the latest runs or not, and returns those to return.
type countingRunStore struct {
	persis.DAGRunStore
	lists atomic.Int32
	read  func(ctx context.Context, latest bool, statuses []*ir.DAGRunStatus) []*ir.DAGRunStatus
}

func (s *countingRunStore) QueryStatuses(ctx context.Context, query persis.DAGRunStatusQuery) (persis.DAGRunStatusPage, error) {
	s.lists.Add(1)
	page, err := s.DAGRunStore.QueryStatuses(ctx, query)
	if err == nil && s.read != nil {
		page.Items = s.read(ctx, false, page.Items)
	}
	return page, err
}

func (s *countingRunStore) LatestStatuses(ctx context.Context, query persis.DAGRunLatestStatusesQuery) ([]*ir.DAGRunStatus, error) {
	s.lists.Add(1)
	statuses, err := s.DAGRunStore.LatestStatuses(ctx, query)
	if err == nil && s.read != nil {
		statuses = s.read(ctx, true, statuses)
	}
	return statuses, err
}

// liveListDay is the day whose runs the live list tests save.
var liveListDay = time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)

type liveListFixture struct {
	*activityFixture
	runs *countingRunStore
	// today is the time that the run repository reads as now.
	today time.Time
	// clock is the time that the kept run listings read as now.
	clock time.Time
	// stop ends the context until which the API may reuse run listings.
	stop context.CancelFunc
}

// newLiveListFixture returns a fixture whose run store counts its listings
// and whose repository reads noon of liveListDay, in UTC, as now. Its API
// may reuse run listings, but does not follow the run events.
func newLiveListFixture(t *testing.T) *liveListFixture {
	t.Helper()
	return newLiveListFixtureOf(t, &config.Config{})
}

// newLiveListFixtureOf returns a live list fixture whose API takes cfg, with
// a data directory of its own.
func newLiveListFixtureOf(t *testing.T, cfg *config.Config) *liveListFixture {
	t.Helper()
	dir := t.TempDir()
	f := &liveListFixture{
		runs:  &countingRunStore{DAGRunStore: filedagrun.NewStore(dir)},
		today: liveListDay.Add(12 * time.Hour),
	}
	repository := persis.NewDAGRunRepository(f.runs, filedagrun.NewWorkDirStore(filepath.Join(dir, ".dag-run-work"), dir),
		persis.DAGRunRepositoryOptions{Location: time.UTC, Now: func() time.Time { return f.today }})
	cfg.Paths.DataDir = t.TempDir()
	f.activityFixture = &activityFixture{
		t:          t,
		repository: repository,
		api: &API{
			dagRunRepository: repository,
			dagRunMgr:        runtimepkg.NewManager(repository, nil, cfg),
			config:           cfg,
		},
	}
	ctx, stop := context.WithCancel(t.Context())
	f.stop = stop
	WithRunListingReuse(ctx, file.RunsWithoutEvents(cfg))(f.api)
	f.clock = time.Now()
	f.api.runListings.now = func() time.Time { return f.clock }
	return f
}

// follow reads the run events, which hold none, once now and then each
// second for d, as the server does.
func (f *liveListFixture) follow(d time.Duration) {
	f.api.DAGRunsChanged(nil, false)
	for end := f.clock.Add(d); f.clock.Before(end); {
		f.clock = f.clock.Add(time.Second)
		f.api.DAGRunsChanged(nil, false)
	}
}

// settle follows the run events until the last change of the runs settled.
func (f *liveListFixture) settle() {
	f.follow(runListingSettle)
}

// kept returns the listings kept and the approximate bytes they hold, and
// whether a timer to release them is armed.
func (f *liveListFixture) kept() (listings, bytes int, armed bool) {
	l := &f.api.runListings
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, kept := range l.entries {
		if kept.listing != nil {
			listings++
			bytes += kept.bytes
		}
	}
	return listings, bytes, l.stopRelease != nil
}

// digests returns the digests kept, with their listings or without.
func (f *liveListFixture) digests() int {
	l := &f.api.runListings
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// addRunWith saves with ctx a run of the DAG name that started at start, as
// edit sets it.
func (f *liveListFixture) addRunWith(ctx context.Context, name, id string, start time.Time, edit func(*ir.DAGRunStatus)) {
	f.t.Helper()
	dag := &ir.DAG{Name: name}
	attempt, err := f.repository.CreateAttempt(ctx, dag, start, id, persis.DAGRunCreateAttemptOptions{})
	require.NoError(f.t, err)
	require.NoError(f.t, attempt.Open(ctx))
	status := ir.InitialStatus(dag)
	status.DAGRunID, status.AttemptID = id, attempt.ID()
	status.StartedAt = start.Format(time.RFC3339)
	edit(&status)
	require.NoError(f.t, attempt.Write(ctx, status))
	require.NoError(f.t, attempt.Close(ctx))
}

// finishRun saves with ctx that the run id of the DAG name ended as status.
func (f *liveListFixture) finishRun(ctx context.Context, name, id string, status ir.Status) {
	f.t.Helper()
	attempt, err := f.repository.FindAttempt(ctx, ir.NewDAGRunRef(name, id))
	require.NoError(f.t, err)
	run, err := attempt.ReadStatus(ctx)
	require.NoError(f.t, err)
	run.Status = status
	run.FinishedAt = time.Now().Format(time.RFC3339)
	require.NoError(f.t, attempt.Open(ctx))
	require.NoError(f.t, attempt.Write(ctx, *run))
	require.NoError(f.t, attempt.Close(ctx))
}

// unreportedWriter writes runs that the server reads, with run events that
// it never reads.
type unreportedWriter struct {
	// ctx returns the context of a write.
	ctx func(t *testing.T) context.Context
	// recorded reports the run events that the writes recorded elsewhere,
	// when the writer records any.
	recorded func(t *testing.T) int
}

// unreportedWriters returns writers that the server cannot recognise
// beforehand: an older embedded engine, which records no run event and
// leaves no record of it, and a host that records its run events in an event
// store of its own that it set explicitly.
func unreportedWriters(t *testing.T) map[string]unreportedWriter {
	t.Helper()
	dir := t.TempDir()
	store, err := fileeventstore.New(dir)
	require.NoError(t, err)
	return map[string]unreportedWriter{
		"older engine": {ctx: func(t *testing.T) context.Context { return t.Context() }},
		"own event store": {
			ctx: func(t *testing.T) context.Context {
				return eventstore.WithContext(t.Context(), eventstore.New(store), eventstore.Source{
					Service:  eventstore.SourceServiceScheduler,
					Instance: "other-host",
				})
			},
			recorded: func(t *testing.T) int {
				entries, err := os.ReadDir(filepath.Join(dir, "inbox"))
				require.NoError(t, err)
				return len(entries)
			},
		},
	}
}

// fakeTimer is a timer of the kept run listings that fires only when a test
// fires it.
type fakeTimer struct {
	at      time.Time
	fire    func()
	stopped bool
}

// fakeTimers makes the kept run listings arm fake timers, and returns them.
func (f *liveListFixture) fakeTimers() *[]*fakeTimer {
	timers := &[]*fakeTimer{}
	f.api.runListings.afterFunc = func(d time.Duration, fire func()) func() bool {
		timer := &fakeTimer{at: f.clock.Add(d), fire: fire}
		*timers = append(*timers, timer)
		return func() bool {
			stopped := !timer.stopped
			timer.stopped = true
			return stopped
		}
	}
	return timers
}

// fireTimers fires the timers that are due, also those that they arm.
func (f *liveListFixture) fireTimers(timers *[]*fakeTimer) {
	for fired := true; fired; {
		fired = false
		for _, timer := range *timers {
			if !timer.stopped && !f.clock.Before(timer.at) {
				timer.stopped = true
				timer.fire()
				fired = true
			}
		}
	}
}

// liveList reads the live run list of query and returns its run IDs.
func (f *liveListFixture) liveList(query string) []string {
	f.t.Helper()
	return f.runList(f.api.GetLiveDAGRunsListData, query)
}

// runList reads the run list of query with read and returns its run IDs.
func (f *liveListFixture) runList(read func(context.Context, string) (any, error), query string) []string {
	f.t.Helper()
	data, err := read(f.t.Context(), query)
	require.NoError(f.t, err)
	page, ok := data.(openapiv1.DAGRunsPageResponse)
	require.True(f.t, ok)
	ids := make([]string, 0, len(page.DagRuns))
	for _, run := range page.DagRuns {
		ids = append(ids, run.DagRunId)
	}
	return ids
}

// liveRuns reads the live run list of query and returns its runs, each as
// its ID and status.
func (f *liveListFixture) liveRuns(query string) []string {
	f.t.Helper()
	data, err := f.api.GetLiveDAGRunsListData(f.t.Context(), query)
	require.NoError(f.t, err)
	page, ok := data.(openapiv1.DAGRunsPageResponse)
	require.True(f.t, ok)
	runs := make([]string, 0, len(page.DagRuns))
	for _, run := range page.DagRuns {
		runs = append(runs, run.DagRunId+" "+string(run.StatusLabel))
	}
	return runs
}

// A live run list that no run event touched since its last read, as at a
// timed refetch, reads no run again. Any run event, also an update that keeps
// the state of a run, makes the next refetch read the runs.
func TestLiveRunListReusesItsRunsUntilARunEvent(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
	listed := f.runs.lists.Load()

	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)
	assert.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
	assert.Equal(t, listed, f.runs.lists.Load(), "a refetch with no run event read the runs")

	f.api.DAGRunsChanged(nil, true)
	assert.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))
}

// On shared storage such as NFS, the refetch that a run event wakes may still
// read the runs as they were before the change. Each refetch reads the runs
// again until the change settles, and only then are they reused.
func TestLiveRunListReadsAgainWhileARunChangeSettles(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

	// The event of run b is read before this server sees the run.
	f.api.DAGRunsChanged(nil, true)
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)

	// The next timed refetch.
	f.follow(30 * time.Second)
	assert.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))

	f.settle()
	require.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))
	listed := f.runs.lists.Load()
	assert.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))
	assert.Equal(t, listed, f.runs.lists.Load(), "a refetch after the change settled read the runs")
}

// While the run events are not followed, a live run list reads the runs at
// each refetch: on a server that records none, once they are no longer read,
// and while their reads fail or stall. So does that of an API whose events
// may miss the writes of its own server.
func TestLiveRunListReadsEachTimeWithoutRunEvents(t *testing.T) {
	t.Parallel()
	for name, unfollow := range map[string]func(*liveListFixture){
		"none recorded": func(*liveListFixture) {},
		"no longer read": func(f *liveListFixture) {
			f.settle()
			f.api.ForgetRunEvents()
		},
		"reads stall": func(f *liveListFixture) {
			f.settle()
			f.clock = f.clock.Add(activityFollowGrace)
		},
		"no reuse": func(f *liveListFixture) {
			f.api.runListings.reuse = false
			f.settle()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLiveListFixture(t)
			unfollow(f)
			f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
			require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

			f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)
			assert.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))
		})
	}
}

// A live run list that read the runs while the reads of the run events
// stalled does not show an older listing again once the reads resume.
func TestLiveRunListReadsAgainAfterAStall(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

	f.clock = f.clock.Add(activityFollowGrace)
	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)
	require.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))

	f.api.DAGRunsChanged(nil, false)
	assert.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))
}

// A run list read outside a live topic, such as by MCP, reads the runs at
// each call, though the run events are followed.
func TestRunListOutsideALiveTopicReadsEachTime(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	require.Equal(t, []string{"a-1"}, f.runList(f.api.GetDAGRunsListData, "limit=100"))

	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)
	assert.Equal(t, []string{"b-1", "a-1"}, f.runList(f.api.GetDAGRunsListData, "limit=100"))
}

// A process that writes runs without a run event that the server reads, and
// that the server cannot recognise beforehand, makes a change that shows at
// the latest when the kept listing expires. Once no run event reported it
// within runListingSettle, the server reads the runs at each refetch, so
// later such changes show at the next one, until runListingUnreportedOff
// passes.
func TestLiveRunListReadsEachTimeOnceARunChangesUnreported(t *testing.T) {
	t.Parallel()
	changes := map[string]func(f *liveListFixture, ctx context.Context){
		"run appears": func(f *liveListFixture, ctx context.Context) {
			f.addRunWith(ctx, "b", "b-1", liveListDay.Add(2*time.Hour), func(status *ir.DAGRunStatus) {
				status.Status = ir.Running
			})
		},
		"run finishes": func(f *liveListFixture, ctx context.Context) {
			f.finishRun(ctx, "a", "a-1", ir.Succeeded)
		},
	}
	for name, writer := range unreportedWriters(t) {
		for change, apply := range changes {
			t.Run(name+"/"+change, func(t *testing.T) {
				t.Parallel()
				f := newLiveListFixture(t)
				timers := f.fakeTimers()
				f.addRunWith(t.Context(), "a", "a-1", liveListDay.Add(time.Hour), func(status *ir.DAGRunStatus) {
					status.Status = ir.Running
				})
				f.settle()
				readAt := f.clock
				before := f.liveRuns("limit=100")
				require.Equal(t, []string{"a-1 running"}, before)

				apply(f, writer.ctx(t))
				if writer.recorded != nil {
					require.Positive(t, writer.recorded(t), "the write recorded no run event")
				}
				for f.clock.Before(readAt.Add(runListingMaxAge)) {
					f.follow(30 * time.Second)
					f.fireTimers(timers)
					f.liveRuns("limit=100")
				}
				require.NotEqual(t, before, f.liveRuns("limit=100"), "the change did not show at the maximum age")

				f.follow(runListingSettle)
				f.liveRuns("limit=100")
				f.addRunWith(writer.ctx(t), "c", "c-1", liveListDay.Add(3*time.Hour), func(status *ir.DAGRunStatus) {
					status.Status = ir.Succeeded
				})
				f.follow(30 * time.Second)
				assert.Contains(t, f.liveRuns("limit=100"), "c-1 succeeded")

				f.follow(runListingUnreportedOff)
				f.liveRuns("limit=100")
				listed := f.runs.lists.Load()
				f.liveRuns("limit=100")
				assert.Equal(t, listed, f.runs.lists.Load(), "the reuse did not resume")
			})
		}
	}
}

// While an embedded engine records that it writes runs in the data directory
// without run events, the server reads the runs at each refetch, so that a
// new and a finished run show at the next one from the first run on.
func TestLiveRunListReadsEachTimeWhileAnEngineWritesRuns(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	f.settle()
	require.Equal(t, []string{"a-1 succeeded"}, f.liveRuns("limit=100"))

	require.NoError(t, file.MarkRunsWithoutEvents(f.api.config))
	f.showsNextRunsAfterA1()
}

// While the processes that write the runs may record their run events in
// another event store than the server's, the server reads the runs at each
// refetch, so that a new and a finished run show at the next one.
func TestLiveRunListReadsEachTimeWhileEventStoresMayDiffer(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Paths.EventStoreApart = true
	f := newLiveListFixtureOf(t, cfg)
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	f.settle()
	require.Equal(t, []string{"a-1 succeeded"}, f.liveRuns("limit=100"))

	f.showsNextRunsAfterA1()
}

// showsNextRunsAfterA1 requires that a run b-1 that starts after the run
// a-1, and then its finish, each show at the next refetch.
func (f *liveListFixture) showsNextRunsAfterA1() {
	t := f.t
	t.Helper()
	f.addRunWith(t.Context(), "b", "b-1", liveListDay.Add(2*time.Hour), func(status *ir.DAGRunStatus) {
		status.Status = ir.Running
	})
	f.follow(30 * time.Second)
	require.Equal(t, []string{"b-1 running", "a-1 succeeded"}, f.liveRuns("limit=100"))

	f.finishRun(t.Context(), "b", "b-1", ir.Succeeded)
	f.follow(30 * time.Second)
	assert.Equal(t, []string{"b-1 succeeded", "a-1 succeeded"}, f.liveRuns("limit=100"))
}

// A change that no run event reported shows to the next viewer, and stops the
// reuse, also when the viewers of the listing left before it expired.
func TestLiveRunListSeesAnUnreportedChangeAfterItsViewersLeft(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	timers := f.fakeTimers()
	f.addRunWith(t.Context(), "a", "a-1", liveListDay.Add(time.Hour), func(status *ir.DAGRunStatus) {
		status.Status = ir.Running
	})
	f.settle()
	require.Equal(t, []string{"a-1 running"}, f.liveRuns("limit=100"))

	f.finishRun(t.Context(), "a", "a-1", ir.Succeeded)
	f.follow(10 * time.Minute)
	f.fireTimers(timers)
	listings, _, _ := f.kept()
	require.Zero(t, listings)
	require.Equal(t, []string{"a-1 succeeded"}, f.liveRuns("limit=100"))

	f.follow(runListingSettle)
	f.liveRuns("limit=100")
	f.addRunWith(t.Context(), "b", "b-1", liveListDay.Add(2*time.Hour), func(status *ir.DAGRunStatus) {
		status.Status = ir.Running
	})
	f.follow(30 * time.Second)
	assert.Equal(t, []string{"b-1 running", "a-1 succeeded"}, f.liveRuns("limit=100"))
}

// A change whose run event comes late, as when shared storage caches the
// event directory longer than the run, does not stop the reuse.
func TestLiveRunListReusesAfterALateRunEvent(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	f.settle()
	readAt := f.clock
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)
	for f.clock.Before(readAt.Add(runListingMaxAge)) {
		f.follow(30 * time.Second)
		f.liveList("limit=100")
	}
	require.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))
	f.follow(30 * time.Second)
	f.api.DAGRunsChanged(nil, true)

	f.settle()
	f.liveList("limit=100")
	listed := f.runs.lists.Load()
	f.liveList("limit=100")
	assert.Equal(t, listed, f.runs.lists.Load(), "the runs were read again")
}

// The store reads a run from the day index or from its status file, which
// give its times in other formats. A read in the other format is no change
// of the run, so the reuse goes on.
func TestLiveRunListReusesARunReadInAnotherFormat(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	f.settle()
	// The first read gives the times as a status file does, in milliseconds
	// and the zone of the host; later reads give them as the day index does.
	var indexed atomic.Bool
	asStatusFile := func(value string) string {
		parsed, err := stringutil.ParseTime(value)
		require.NoError(t, err)
		return stringutil.FormatTime(parsed.Add(250 * time.Millisecond).In(time.FixedZone("UTC+9", 9*60*60)))
	}
	f.runs.read = func(_ context.Context, _ bool, statuses []*ir.DAGRunStatus) []*ir.DAGRunStatus {
		if indexed.Load() {
			return statuses
		}
		read := make([]*ir.DAGRunStatus, 0, len(statuses))
		for _, status := range statuses {
			fromFile := *status
			fromFile.StartedAt, fromFile.FinishedAt = asStatusFile(status.StartedAt), asStatusFile(status.FinishedAt)
			read = append(read, &fromFile)
		}
		return read
	}
	readAt := f.clock
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

	indexed.Store(true)
	for f.clock.Before(readAt.Add(runListingMaxAge)) {
		f.follow(30 * time.Second)
		f.liveList("limit=100")
	}
	f.settle()
	f.liveList("limit=100")
	listed := f.runs.lists.Load()
	f.liveList("limit=100")
	assert.Equal(t, listed, f.runs.lists.Load(), "the runs were read again")
}

// The live activity also reads the runs at each refetch once a run finished
// without a run event that the server reads.
func TestLiveActivityReadsEachTimeOnceARunChangesUnreported(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	now := time.Now()
	f.addRunWith(t.Context(), "a", "a-1", now.Add(-time.Hour), func(status *ir.DAGRunStatus) {
		status.Status = ir.Running
	})
	f.settle()
	readAt := f.clock
	require.Equal(t, []string{"a-1"}, runIDs(f.liveActivity(now).Active))

	f.finishRun(t.Context(), "a", "a-1", ir.Failed)
	for f.clock.Before(readAt.Add(runListingMaxAge)) {
		f.follow(30 * time.Second)
		f.liveActivity(now)
	}
	require.Equal(t, []string{"a-1"}, runIDs(f.liveActivity(now).Attention))

	f.follow(runListingSettle)
	f.liveActivity(now)
	f.addRunWith(t.Context(), "b", "b-1", now.Add(-30*time.Minute), func(status *ir.DAGRunStatus) {
		status.Status = ir.Failed
	})
	f.follow(30 * time.Second)
	assert.Equal(t, []string{"b-1", "a-1"}, runIDs(f.liveActivity(now).Attention))
}

// A live run list reads the runs again once its listing is runListingMaxAge
// old, for the changes that no run event reports, such as a run that another
// process removed.
func TestLiveRunListReadsAgainAtMaxAge(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	readAt := f.clock
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)

	// A viewer's timed refetches reuse the runs.
	for f.clock.Before(readAt.Add(runListingMaxAge - 30*time.Second)) {
		f.follow(30 * time.Second)
		require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
	}

	f.follow(30 * time.Second)
	assert.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))
}

// A run that this server deletes, which no run event reports, leaves a live
// run list at its next refetch.
func TestLiveRunListDropsADeletedRun(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.api.config.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)
	require.Equal(t, []string{"b-1", "a-1"}, f.liveList("limit=100"))

	resp, err := f.api.DeleteDAGRun(t.Context(), openapiv1.DeleteDAGRunRequestObject{Name: "a", DagRunId: "a-1"})
	require.NoError(t, err)
	require.IsType(t, openapiv1.DeleteDAGRun204Response{}, resp)

	assert.Equal(t, []string{"b-1"}, f.liveList("limit=100"))
}

// A run that this server dequeues leaves a live run list at its next
// refetch, though the run event of the dequeue may be read before the run is
// removed.
func TestLiveRunListDropsADequeuedRun(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.today = time.Now()
	f.api.config.Server.Permissions = map[config.Permission]bool{config.PermissionRunDAGs: true}
	f.api.queueStore = store.NewQueueStore(file.NewCollection(filepath.Join(t.TempDir(), "queue")))
	f.api.procRepository = newTestProcRepository(filepath.Join(t.TempDir(), "proc"))
	createQueuedQueueRun(t, t.Context(), f.repository, f.api.queueStore, "q", "q-1", ir.Queued)
	f.settle()
	require.Equal(t, []string{"q-1"}, f.liveList("limit=100"))

	resp, err := f.api.DequeueDAGRun(t.Context(), openapiv1.DequeueDAGRunRequestObject{Name: "q", DagRunId: "q-1"})
	require.NoError(t, err)
	require.IsType(t, openapiv1.DequeueDAGRun200Response{}, resp)

	assert.Empty(t, f.liveList("limit=100"))
}

// A live run list that names no dates lists the runs of today, so it reads
// the runs again once the day turns, though no run event came.
func TestLiveRunListFollowsTheDay(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

	f.today = liveListDay.Add(24*time.Hour + time.Minute)
	assert.Empty(t, f.liveList("limit=100"))
}

// A DAG that gains or loses a restart policy moves its runs out of or into
// the live run lists that leave service DAG runs out, though no run event
// came.
func TestLiveRunListFollowsTheServiceDAGs(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.serviceDAGs()
	f.settle()
	f.addRun("job", "job-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	f.addRun("svc", "svc-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)
	const query = "limit=100&excludeServiceDAGRuns=true"
	require.Equal(t, []string{"svc-1", "job-1"}, f.liveList(query))

	f.serviceDAGs("svc")
	assert.Equal(t, []string{"job-1"}, f.liveList(query))

	f.serviceDAGs()
	assert.Equal(t, []string{"svc-1", "job-1"}, f.liveList(query))
}

// liveActivity reads the live activity of the 24 hours up to now.
func (f *liveListFixture) liveActivity(now time.Time) openapiv1.DAGRunActivity {
	f.t.Helper()
	hours := 24
	query, err := f.api.newActivityQuery(f.t.Context(), activityParams{hours: &hours}, now)
	require.NoError(f.t, err)
	query.live = true
	activity, err := f.api.dagRunActivity(f.t.Context(), query)
	require.NoError(f.t, err)
	return activity
}

// A live activity that no run event touched since its last read reads no
// run again, while what changes without a run event, such as the use of the
// data disk, shows at each refetch.
func TestLiveActivityReusesItsRunsUntilARunEvent(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.api.resourceService = diskSample(93.7)
	f.settle()
	now := time.Now()
	f.addRun("a", "a-1", ir.Failed, now.Add(-2*time.Hour), time.Second)
	first := f.liveActivity(now)
	require.Equal(t, []string{"a-1"}, runIDs(first.Runs))
	require.Equal(t, []string{"a-1"}, runIDs(first.Attention))
	listed := f.runs.lists.Load()

	f.addRun("b", "b-1", ir.Failed, now.Add(-time.Hour), time.Second)
	f.api.resourceService = diskSample(95.2)
	second := f.liveActivity(now)
	assert.Equal(t, []string{"a-1"}, runIDs(second.Runs))
	assert.Equal(t, []string{"a-1"}, runIDs(second.Attention))
	assert.Equal(t, new(95), second.DiskUsedPercent)
	assert.Equal(t, listed, f.runs.lists.Load(), "a refetch with no run event read the runs")

	f.api.DAGRunsChanged(nil, true)
	third := f.liveActivity(now)
	assert.Equal(t, []string{"b-1", "a-1"}, runIDs(third.Runs))
	assert.Equal(t, []string{"b-1", "a-1"}, runIDs(third.Attention))
}

// A read that its caller ended may have skipped runs without an error, as
// the store skips a DAG whose read fails. The next viewer does not get it.
func TestLiveActivityKeepsNoEndedRead(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	now := time.Now()
	f.addRun("a", "a-1", ir.Failed, now.Add(-2*time.Hour), time.Second)
	f.addRun("b", "b-1", ir.Failed, now.Add(-time.Hour), time.Second)
	hours := 24
	query, err := f.api.newActivityQuery(t.Context(), activityParams{hours: &hours}, now)
	require.NoError(t, err)
	query.live = true

	ctx, cancel := context.WithCancel(t.Context())
	f.runs.read = func(_ context.Context, latest bool, statuses []*ir.DAGRunStatus) []*ir.DAGRunStatus {
		if !latest {
			return statuses
		}
		// The caller leaves while the latest run of the last DAG is read,
		// which is skipped.
		cancel()
		return statuses[:len(statuses)-1]
	}
	_, err = f.api.dagRunActivity(ctx, query)
	require.ErrorIs(t, err, context.Canceled)
	f.runs.read = nil

	assert.Equal(t, []string{"b-1", "a-1"}, runIDs(f.liveActivity(now).Attention))
}

// A kept live run list or activity holds the runs as the response shows them,
// and no step of the runs it read, so what it keeps does not grow with the
// number of steps.
func TestLiveListingsKeepNoStep(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	now := time.Now()
	nodes := func() []*ir.Node {
		nodes := make([]*ir.Node, 50)
		for i := range nodes {
			nodes[i] = &ir.Node{Step: ir.Step{Name: fmt.Sprintf("step-%d", i)}, Status: ir.NodeFailed, Error: "failed"}
		}
		return nodes
	}
	f.addRun("a", "a-1", ir.Failed, liveListDay.Add(time.Hour), time.Second, nodes()...)
	f.addRun("b", "b-1", ir.Failed, now.Add(-time.Hour), time.Second, nodes()...)
	// A run in a queue, which the activity lists as active with its queue.
	f.addRunWith(t.Context(), "c", "c-1", now.Add(-time.Minute), func(status *ir.DAGRunStatus) {
		status.Status, status.ProcGroup = ir.Running, "q"
		status.Nodes = nodes()
	})

	var read, collected atomic.Int64
	f.runs.read = func(_ context.Context, _ bool, statuses []*ir.DAGRunStatus) []*ir.DAGRunStatus {
		for _, status := range statuses {
			for _, node := range status.Nodes {
				read.Add(1)
				runtime.SetFinalizer(node, func(*ir.Node) { collected.Add(1) })
			}
		}
		return statuses
	}
	// A page of one run, which has a cursor to the next.
	require.Equal(t, []string{"c-1"}, f.liveList("limit=1"))
	activity := f.liveActivity(now)
	require.Equal(t, []string{"b-1"}, runIDs(activity.Attention))
	require.Equal(t, []string{"c-1"}, runIDs(activity.Active))
	f.runs.read = nil
	require.Positive(t, read.Load())
	listed := f.runs.lists.Load()
	f.liveList("limit=1")
	f.liveActivity(now)
	require.Equal(t, listed, f.runs.lists.Load(), "the listings were not kept")

	assert.Eventually(t, func() bool {
		runtime.GC()
		return collected.Load() == read.Load()
	}, 5*time.Second, 10*time.Millisecond, "a kept listing holds a step of the runs it read")
}

// A listing that can no longer be reused is released at once, with its
// timer: after a run event, after a change by this server, once the run
// events are no longer read, and once the server stops.
func TestLiveRunListReleasesInvalidatedListings(t *testing.T) {
	t.Parallel()
	for name, invalidate := range map[string]func(*liveListFixture){
		"run event": func(f *liveListFixture) {
			f.api.DAGRunsChanged(nil, true)
		},
		"change by this server": func(f *liveListFixture) {
			f.api.config.Server.Permissions = map[config.Permission]bool{config.PermissionWriteDAGs: true}
			_, err := f.api.DeleteDAGRun(f.t.Context(), openapiv1.DeleteDAGRunRequestObject{Name: "a", DagRunId: "a-1"})
			require.NoError(f.t, err)
		},
		"no longer read": func(f *liveListFixture) {
			f.api.ForgetRunEvents()
		},
		"server stops": func(f *liveListFixture) {
			f.stop()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLiveListFixture(t)
			f.settle()
			f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
			require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
			listings, bytes, armed := f.kept()
			require.Equal(t, 1, listings)
			require.Positive(t, bytes)
			require.True(t, armed)

			invalidate(f)
			assert.Eventually(t, func() bool {
				listings, bytes, armed := f.kept()
				return listings == 0 && bytes == 0 && !armed && f.digests() == 0
			}, 5*time.Second, time.Millisecond)
		})
	}
}

// A kept listing is released once it expires, without a new query: when no
// refetch reused it for runListingIdle, as once its viewers left, and
// runListingMaxAge after its read, though refetches reuse it. No timer stays
// armed once nothing is kept.
func TestLiveRunListReleasesExpiredListings(t *testing.T) {
	t.Parallel()
	t.Run("no viewer", func(t *testing.T) {
		t.Parallel()
		f := newLiveListFixture(t)
		timers := f.fakeTimers()
		f.settle()
		f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
		require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

		f.follow(runListingIdle - time.Second)
		f.fireTimers(timers)
		listings, _, _ := f.kept()
		require.Equal(t, 1, listings)

		f.follow(time.Second)
		f.fireTimers(timers)
		listings, bytes, armed := f.kept()
		assert.Zero(t, listings)
		assert.Zero(t, bytes)
		assert.False(t, armed)
	})
	t.Run("max age", func(t *testing.T) {
		t.Parallel()
		f := newLiveListFixture(t)
		timers := f.fakeTimers()
		f.settle()
		f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
		readAt := f.clock
		require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
		listed := f.runs.lists.Load()

		// A viewer's timed refetches reuse the runs.
		for f.clock.Before(readAt.Add(runListingMaxAge - 30*time.Second)) {
			f.follow(30 * time.Second)
			f.fireTimers(timers)
			require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
		}
		require.Equal(t, listed, f.runs.lists.Load())

		f.follow(30 * time.Second)
		f.fireTimers(timers)
		listings, bytes, armed := f.kept()
		assert.Zero(t, listings)
		assert.Zero(t, bytes)
		assert.False(t, armed)
	})
}

// A run list whose runs carry large params, such as a webhook's payload, is
// not kept, so it holds no memory between refetches.
func TestLiveRunListKeepsNoListingOverTheByteCap(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	params := strings.Repeat("x", runListingMaxBytes/2)
	for i, id := range []string{"a-1", "a-2", "a-3"} {
		f.addRunWith(t.Context(), "a", id, liveListDay.Add(time.Duration(i+1)*time.Hour), func(status *ir.DAGRunStatus) {
			status.Status, status.Params = ir.Succeeded, params
		})
	}
	require.Equal(t, []string{"a-3", "a-2", "a-1"}, f.liveList("limit=100"))
	listings, bytes, armed := f.kept()
	assert.Zero(t, listings)
	assert.Zero(t, bytes)
	assert.False(t, armed)

	listed := f.runs.lists.Load()
	f.liveList("limit=100")
	assert.Greater(t, f.runs.lists.Load(), listed, "the listing over the cap was reused")
}

// The kept listings hold at most runListingMaxBytes in all: a listing of more
// is not kept, and keeping one releases the least recently used ones until it
// fits.
func TestRunListingsBoundTheBytesKept(t *testing.T) {
	t.Parallel()
	now := time.Now()
	l := &runListings{reuse: true, now: func() time.Time { return now }}
	t.Cleanup(l.close)
	l.eventsRead(false)
	version, _, _ := l.current()
	kept := func(key string) bool {
		_, ok := l.reused(key, version, now)
		return ok
	}

	l.keep("a", version, now, runListingMaxBytes/2-len("a"), 1, "a")
	now = now.Add(time.Second)
	l.keep("b", version, now, runListingMaxBytes/4, 2, "b")
	now = now.Add(time.Second)
	l.keep("over", version, now, runListingMaxBytes, 3, "over")
	assert.False(t, kept("over"))

	now = now.Add(time.Second)
	require.True(t, kept("a"))
	l.keep("c", version, now, runListingMaxBytes/2-len("c"), 4, "c")
	assert.True(t, kept("a"))
	assert.False(t, kept("b"), "the least recently used listing was kept")
	assert.True(t, kept("c"))
	assert.LessOrEqual(t, l.bytes, runListingMaxBytes)
}

// A live activity reads the runs again once its window moves on, though no
// run event came.
func TestLiveActivityReadsAgainWhenItsWindowMoves(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	now := time.Now()
	f.addRun("a", "a-1", ir.Succeeded, now.Add(-2*time.Hour), time.Second)
	f.liveActivity(now)
	listed := f.runs.lists.Load()

	f.liveActivity(now)
	require.Equal(t, listed, f.runs.lists.Load())

	step := 24 * time.Hour / activityWindowSteps
	f.liveActivity(now.Add(step))
	assert.Greater(t, f.runs.lists.Load(), listed)
}
