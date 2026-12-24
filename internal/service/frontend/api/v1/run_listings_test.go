// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	openapiv1 "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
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
}

// newLiveListFixture returns a fixture whose run store counts its listings
// and whose repository reads noon of liveListDay, in UTC, as now. Its API
// may reuse run listings, but does not follow the run events.
func newLiveListFixture(t *testing.T) *liveListFixture {
	t.Helper()
	dir := t.TempDir()
	f := &liveListFixture{
		runs:  &countingRunStore{DAGRunStore: filedagrun.NewStore(dir)},
		today: liveListDay.Add(12 * time.Hour),
	}
	repository := persis.NewDAGRunRepository(f.runs, filedagrun.NewWorkDirStore(filepath.Join(dir, ".dag-run-work"), dir),
		persis.DAGRunRepositoryOptions{Location: time.UTC, Now: func() time.Time { return f.today }})
	cfg := &config.Config{}
	f.activityFixture = &activityFixture{
		t:          t,
		repository: repository,
		api: &API{
			dagRunRepository: repository,
			dagRunMgr:        runtimepkg.NewManager(repository, nil, cfg),
			config:           cfg,
		},
	}
	WithRunListingReuse()(f.api)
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

// A live run list reads the runs again once its listing is runListingMaxAge
// old, for the changes that no run event reports, such as a run that another
// process removed.
func TestLiveRunListReadsAgainAtMaxAge(t *testing.T) {
	t.Parallel()
	f := newLiveListFixture(t)
	f.settle()
	f.addRun("a", "a-1", ir.Succeeded, liveListDay.Add(time.Hour), time.Second)
	require.Equal(t, []string{"a-1"}, f.liveList("limit=100"))
	f.addRun("b", "b-1", ir.Succeeded, liveListDay.Add(2*time.Hour), time.Second)

	f.follow(runListingMaxAge - time.Second)
	assert.Equal(t, []string{"a-1"}, f.liveList("limit=100"))

	f.follow(time.Second)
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
