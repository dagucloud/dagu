// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file/dagrun/dagrunindex"
	"github.com/dagucloud/dagu/v3/internal/workspace"
	indexv1 "github.com/dagucloud/dagu/v3/proto/index/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// seededRun is what a test wrote for one run, to compute expected pages.
type seededRun struct {
	name      string
	id        string
	created   time.Time
	status    ir.Status
	labels    []string
	attemptID string
}

type oracleSeed struct {
	th   RepositoryTest
	runs []seededRun
}

func (s *oracleSeed) write(t *testing.T, run seededRun, retry bool) {
	t.Helper()
	ctx := s.th.Context
	dag := &ir.DAG{Name: run.name}
	attempt, err := s.th.Backend.CreateAttempt(ctx, persis.DAGRunCreateAttemptRequest{
		DAG:       dag,
		Timestamp: run.created,
		DAGRunID:  run.id,
		Retry:     retry,
	})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	status := ir.InitialStatus(dag)
	status.DAGRunID = run.id
	status.AttemptID = attempt.ID()
	status.Status = run.status
	status.Labels = run.labels
	require.NoError(t, attempt.Write(ctx, status))
	require.NoError(t, attempt.Close(ctx))
	run.attemptID = attempt.ID()
	if !retry {
		s.runs = append(s.runs, run)
		return
	}
	for i := range s.runs {
		if s.runs[i].name == run.name && s.runs[i].id == run.id {
			s.runs[i].status = run.status
			s.runs[i].attemptID = run.attemptID
		}
	}
}

// update rewrites the status of a seeded run in place.
func (s *oracleSeed) update(t *testing.T, name, id string, status ir.Status) {
	t.Helper()
	ctx := s.th.Context
	attempt, err := s.th.Backend.FindAttempt(ctx, ir.NewDAGRunRef(name, id))
	require.NoError(t, err)
	current, err := attempt.ReadStatus(ctx)
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	current.Status = status
	require.NoError(t, attempt.Write(ctx, *current))
	require.NoError(t, attempt.Close(ctx))
	for i := range s.runs {
		if s.runs[i].name == name && s.runs[i].id == id {
			s.runs[i].status = status
		}
	}
}

// expected lists the seeded runs matching query in list order.
func (s *oracleSeed) expected(t *testing.T, query persis.DAGRunStatusQuery) []string {
	t.Helper()
	matched := s.expectedRuns(t, query)
	keys := make([]string, 0, len(matched))
	for _, run := range matched {
		keys = append(keys, listKey(run.name, run.id, run.status, run.attemptID, run.labels))
	}
	return keys
}

// expectedRuns returns the seeded runs matching query in list order: newest
// first, then by the directory of their DAG, then by run ID, larger first.
func (s *oracleSeed) expectedRuns(t *testing.T, query persis.DAGRunStatusQuery) []seededRun {
	t.Helper()
	labelFilters, err := ir.ParseLabelFilters(query.Labels)
	require.NoError(t, err)
	var matched []seededRun
	for _, run := range s.runs {
		labels := ir.NewLabels(run.labels)
		switch {
		case len(query.Statuses) > 0 && !slices.Contains(query.Statuses, run.status),
			!labels.MatchesFilters(labelFilters),
			!query.WorkspaceFilter.MatchesLabels(labels),
			query.Name != "" && !containsFold(run.name, query.Name),
			query.ExactName != "" && run.name != query.ExactName,
			!strings.Contains(run.id, query.DAGRunID),
			!query.From.IsZero() && run.created.Before(query.From.Time),
			!query.To.IsZero() && !run.created.Before(query.To.Time),
			slices.Contains(query.ExcludeDAGNames, run.name):
			continue
		}
		matched = append(matched, run)
	}
	slices.SortFunc(matched, func(left, right seededRun) int {
		return cmp.Or(
			right.created.Compare(left.created),
			cmp.Compare(dagDirName(left.name), dagDirName(right.name)),
			cmp.Compare(right.id, left.id),
		)
	})
	return matched
}

// listKey identifies a listed run with saved fields both read paths carry,
// so a path that dropped them would not match.
func listKey(name, id string, status ir.Status, attemptID string, labels []string) string {
	return fmt.Sprintf("%s/%s/%s/%s/%s", name, id, status, attemptID, strings.Join(labels, ","))
}

// listAll follows every cursor of query and returns the runs it listed.
func listAll(t *testing.T, store *Store, query persis.DAGRunStatusQuery) []string {
	t.Helper()
	var keys []string
	for {
		page, err := store.QueryStatuses(t.Context(), query)
		require.NoError(t, err)
		if query.Limit > 0 {
			require.LessOrEqual(t, len(page.Items), query.Limit)
		}
		for _, status := range page.Items {
			keys = append(keys, listKey(status.Name, status.DAGRunID, status.Status, status.AttemptID, status.Labels))
		}
		if page.NextCursor == "" {
			return keys
		}
		query.Cursor = page.NextCursor
	}
}

func seedOracleRuns(t *testing.T) *oracleSeed {
	t.Helper()
	seed := &oracleSeed{th: setupTestRepository(t)}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	dags := map[string][]string{
		"alpha": {"team=a", "workspace=ops"},
		"beta":  {"team=b"},
		"gamma": nil,
	}
	terminal := []ir.Status{ir.Succeeded, ir.Failed, ir.Succeeded, ir.Aborted}
	for _, name := range []string{"alpha", "beta", "gamma"} {
		for day := range 3 {
			// At least ten finished runs a day, so each day gets an index.
			for i := range 12 {
				seed.write(t, seededRun{
					name:    name,
					id:      fmt.Sprintf("%s-%d-%02d", name, day, i),
					created: base.Add(time.Duration(day)*24*time.Hour + time.Duration(i)*7*time.Minute),
					status:  terminal[i%len(terminal)],
					labels:  dags[name],
				}, false)
			}
		}
	}

	// Runs created in the same second, within one DAG and across DAGs, with
	// one run ID used by two DAGs.
	same := base.Add(48*time.Hour + 2*time.Hour)
	for _, id := range []string{"same-c", "same-a", "same-b"} {
		seed.write(t, seededRun{name: "alpha", id: id, created: same, status: ir.Succeeded, labels: dags["alpha"]}, false)
	}
	seed.write(t, seededRun{name: "beta", id: "twin", created: same, status: ir.Failed, labels: dags["beta"]}, false)
	seed.write(t, seededRun{name: "gamma", id: "twin", created: same, status: ir.Succeeded}, false)

	// Runs still in progress, which an index never covers.
	seed.write(t, seededRun{name: "alpha", id: "running", created: base.Add(48*time.Hour + 3*time.Hour), status: ir.Running, labels: dags["alpha"]}, false)
	seed.write(t, seededRun{name: "gamma", id: "queued", created: base.Add(48*time.Hour + 4*time.Hour), status: ir.Queued}, false)

	// A retried run lists its latest attempt.
	retried := seededRun{name: "beta", id: "retried", created: base.Add(24*time.Hour + 5*time.Hour), status: ir.Failed, labels: dags["beta"]}
	seed.write(t, retried, false)
	retry := retried
	retry.created = retried.created.Add(time.Minute)
	retry.status = ir.Succeeded
	seed.write(t, retry, true)

	// Entries that are not readable runs.
	dayDir := filepath.Join(seed.th.TmpDir, "alpha", "dag-runs", "2026", "03", "03")
	require.NoError(t, os.MkdirAll(filepath.Join(dayDir, "dag-run_garbage"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(dayDir, "dag-run_20260303_230500Z_empty"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dayDir, "dag-run_20260303_230000Z_file"), nil, 0o600))

	// Build the day indexes, then change a run they describe.
	listAll(t, seed.th.Backend, persis.DAGRunStatusQuery{})
	seed.update(t, "beta", "beta-0-03", ir.Succeeded)
	return seed
}

// Lists read lazily, whole, or switching midway must all return the runs a
// whole-day read returns, in the same order, across every page.
func TestQueryStatusesMatchesOracle(t *testing.T) {
	t.Parallel()

	seed := seedOracleRuns(t)
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	filters := map[string]persis.DAGRunStatusQuery{
		"None":        {},
		"Statuses":    {Statuses: []ir.Status{ir.Failed, ir.Running}},
		"Labels":      {Labels: []string{"team=a"}},
		"Name":        {Name: "ALP"},
		"ExactName":   {ExactName: "beta"},
		"DAGRunID":    {DAGRunID: "-1-"},
		"ExcludeDAGs": {ExcludeDAGNames: []string{"gamma"}},
		"Workspace":   {WorkspaceFilter: &workspace.WorkspaceFilter{Enabled: true, Workspaces: []string{"ops"}}},
		"Range": {
			From: persis.NewUTC(base.Add(24*time.Hour + 30*time.Minute)),
			To:   persis.NewUTC(base.Add(48*time.Hour + 2*time.Hour + time.Second)),
		},
	}
	// Seeded days hold 12 to 18 runs; resolveShare 12, 6 and 4 fall back
	// after about one, two and three runs.
	tunings := map[string]statusListTuning{
		"Whole":        {minDayRuns: math.MaxInt, pagesPerDay: 1, resolveShare: 1},
		"Lazy":         {minDayRuns: 1, resolveShare: 1, rejectFloor: math.MaxInt, rejectRatio: 1},
		"FallbackAt1":  {minDayRuns: 1, resolveShare: 12, rejectFloor: math.MaxInt, rejectRatio: 1},
		"FallbackAt2":  {minDayRuns: 1, resolveShare: 6, rejectFloor: math.MaxInt, rejectRatio: 1},
		"FallbackAt3":  {minDayRuns: 1, resolveShare: 4, rejectFloor: math.MaxInt, rejectRatio: 1},
		"SelectiveHit": {minDayRuns: 1, resolveShare: 1},
	}

	wants := make(map[string][]string, len(filters))
	for filterName, filter := range filters {
		wants[filterName] = seed.expected(t, filter)
		require.NotEmpty(t, wants[filterName], filterName)
	}
	// Each tuning reads through a store of its own, so the tunings run in
	// parallel over the same runs, as processes that list them at once do.
	for tuningName, tuning := range tunings {
		t.Run(tuningName, func(t *testing.T) {
			t.Parallel()
			store := NewStore(seed.th.TmpDir, WithArtifactDir(filepath.Join(seed.th.TmpDir, "artifacts")))
			store.listTuning = tuning
			for filterName, filter := range filters {
				for _, limit := range []int{0, 3, 100} {
					t.Run(fmt.Sprintf("%s/Limit%d", filterName, limit), func(t *testing.T) {
						query := filter
						query.Limit = limit
						require.Equal(t, wants[filterName], listAll(t, store, query))
					})
				}
			}
		})
	}
}

// A list that leaves DAGs out skips their directories, including one whose
// name the directory spells differently, without reading anything there.
func TestQueryStatusesSkipsExcludedDAGs(t *testing.T) {
	t.Parallel()

	seed := &oracleSeed{th: setupTestRepository(t)}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for i := range 2 {
		for _, name := range []string{"my.svc", "plain"} {
			seed.write(t, seededRun{
				name:    name,
				id:      fmt.Sprintf("%s-%d", strings.ReplaceAll(name, ".", "-"), i),
				created: base.Add(time.Duration(i) * time.Minute),
				status:  ir.Succeeded,
			}, false)
		}
	}
	// Listing this directory fails, so a list that reads it fails. Windows
	// reads a file in place of the directory as missing, so there the list
	// that reads it succeeds too.
	broken := filepath.Join(seed.th.Backend.baseDir, dagDirName("broken"))
	require.NoError(t, os.MkdirAll(broken, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "dag-runs"), nil, 0o600))

	query := persis.DAGRunStatusQuery{ExcludeDAGNames: []string{"my.svc", "broken"}}
	require.Equal(t, seed.expected(t, query), listAll(t, seed.th.Backend, query))
	if runtime.GOOS != "windows" {
		_, err := seed.th.Backend.QueryStatuses(t.Context(), persis.DAGRunStatusQuery{})
		require.Error(t, err)
	}

	t.Run("CursorOutlivesNameChanges", func(t *testing.T) {
		query := persis.DAGRunStatusQuery{ExcludeDAGNames: []string{"my.svc", "broken"}, Limit: 1}
		page, err := seed.th.Backend.QueryStatuses(t.Context(), query)
		require.NoError(t, err)
		require.NotEmpty(t, page.NextCursor)

		query.Cursor = page.NextCursor
		query.ExcludeDAGNames = []string{"my.svc", "broken", "other"}
		next, err := seed.th.Backend.QueryStatuses(t.Context(), query)
		require.NoError(t, err)
		require.Len(t, next.Items, 1)
		require.Equal(t, "plain-0", next.Items[0].DAGRunID)

		// The cursor still names its filter: without exclusion it is refused.
		_, err = seed.th.Backend.QueryStatuses(t.Context(), persis.DAGRunStatusQuery{Limit: 1, Cursor: page.NextCursor})
		require.Error(t, err)
	})
}

// seedIndexedDay writes 40 finished runs of dag in one day, two created in
// each minute, and lists them once, which writes the index of the day.
func seedIndexedDay(t *testing.T, th RepositoryTest, dag *ir.DAG) {
	t.Helper()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for i := range 40 {
		attempt, err := th.Backend.CreateAttempt(th.Context, persis.DAGRunCreateAttemptRequest{
			DAG:       dag,
			Timestamp: base.Add(time.Duration(i/2) * time.Minute),
			DAGRunID:  fmt.Sprintf("run-%02d", i),
		})
		require.NoError(t, err)
		require.NoError(t, attempt.Open(th.Context))
		status := ir.InitialStatus(dag)
		status.DAGRunID = fmt.Sprintf("run-%02d", i)
		status.AttemptID = attempt.ID()
		status.Status = ir.Succeeded
		require.NoError(t, attempt.Write(th.Context, status))
		require.NoError(t, attempt.Close(th.Context))
	}
	listAll(t, th.Backend, persis.DAGRunStatusQuery{})
}

// Queries over a day of finished runs whose index is written read from disk
// only what they must. The subtests share the runs, each through a store and
// a status cache of its own.
func TestQueryStatusesOverIndexedDay(t *testing.T) {
	t.Parallel()

	th := setupTestRepository(t)
	seedIndexedDay(t, th, &ir.DAG{Name: "indexed", Steps: []ir.Step{{Name: "s"}}})
	newStore := func(t *testing.T) (*Store, *fileutil.Cache[*ir.DAGRunStatus]) {
		t.Helper()
		cache := fileutil.NewCache[*ir.DAGRunStatus]("test", 100, time.Hour)
		return NewStore(th.TmpDir, WithHistoryFileCache(cache)), cache
	}

	// A lazy read lists finished runs from the day's index, so a page of
	// them reads no status from disk, including runs created in the same
	// second.
	t.Run("LazyReadUsesIndex", func(t *testing.T) {
		store, cache := newStore(t)
		store.listTuning = statusListTuning{minDayRuns: 1, resolveShare: 1, rejectFloor: math.MaxInt, rejectRatio: 1}
		page, err := store.QueryStatuses(th.Context, persis.DAGRunStatusQuery{Limit: 10})
		require.NoError(t, err)
		require.Len(t, page.Items, 10)
		require.Equal(t, "run-39", page.Items[0].DAGRunID)
		require.Zero(t, cache.Size())
	})

	// A page of whole statuses reads from disk only the statuses that it
	// lists. The index of the day orders and filters the other runs, and
	// tells whether a next page exists.
	t.Run("FullStatusReadsThePage", func(t *testing.T) {
		store, cache := newStore(t)
		page, err := store.QueryStatuses(th.Context, persis.DAGRunStatusQuery{
			Limit: 10, FullStatus: true, Statuses: []ir.Status{ir.Succeeded},
		})
		require.NoError(t, err)
		require.Len(t, page.Items, 10)
		require.NotEmpty(t, page.NextCursor)
		require.Equal(t, "run-39", page.Items[0].DAGRunID)
		for _, item := range page.Items {
			require.Len(t, item.Nodes, 1, item.DAGRunID)
		}
		require.Equal(t, 10, cache.Size())
	})

	// A page of whole statuses keeps them in the cache, also with no filter,
	// so that a refetch of the history of a DAG parses none of them.
	t.Run("FullStatusKeepsThePage", func(t *testing.T) {
		store, cache := newStore(t)
		page, err := store.QueryStatuses(th.Context, persis.DAGRunStatusQuery{Limit: 10, FullStatus: true})
		require.NoError(t, err)
		require.Len(t, page.Items, 10)
		for _, item := range page.Items {
			require.Len(t, item.Nodes, 1, item.DAGRunID)
		}
		require.Equal(t, 10, cache.Size())
	})

	// A page larger than a live one, such as a metrics scrape, takes its rows
	// from the summaries of the day index, which have no nodes, and puts no
	// status into the cache.
	t.Run("LargePageUsesIndex", func(t *testing.T) {
		store, cache := newStore(t)
		page, err := store.QueryStatuses(th.Context, persis.DAGRunStatusQuery{Limit: 1000})
		require.NoError(t, err)
		require.Len(t, page.Items, 40)
		for _, item := range page.Items {
			require.Empty(t, item.Nodes, item.DAGRunID)
		}
		require.Zero(t, cache.Size())
	})

	// A query that skips the status cache keeps none of the statuses that it
	// reads in the cache: neither the whole statuses of a page nor the runs
	// that no index covers. It runs last, as it adds those runs.
	t.Run("SkipStatusCache", func(t *testing.T) {
		unindexed := &ir.DAG{Name: "unindexed", Steps: []ir.Step{{Name: "s"}}}
		for i := range 2 {
			attempt, err := th.Backend.CreateAttempt(th.Context, persis.DAGRunCreateAttemptRequest{
				DAG:       unindexed,
				Timestamp: time.Date(2026, 3, 1, 0, i, 0, 0, time.UTC),
				DAGRunID:  fmt.Sprintf("small-%d", i),
			})
			require.NoError(t, err)
			require.NoError(t, attempt.Open(th.Context))
			status := ir.InitialStatus(unindexed)
			status.DAGRunID = fmt.Sprintf("small-%d", i)
			status.AttemptID = attempt.ID()
			status.Status = ir.Succeeded
			require.NoError(t, attempt.Write(th.Context, status))
			require.NoError(t, attempt.Close(th.Context))
		}

		store, cache := newStore(t)
		for _, name := range []string{"indexed", "unindexed"} {
			page, err := store.QueryStatuses(th.Context, persis.DAGRunStatusQuery{
				ExactName: name, Limit: 10, FullStatus: true, SkipStatusCache: true,
				Statuses: []ir.Status{ir.Succeeded},
			})
			require.NoError(t, err)
			require.NotEmpty(t, page.Items, name)
			for _, item := range page.Items {
				require.Len(t, item.Nodes, 1, item.DAGRunID)
			}
		}
		require.Zero(t, cache.Size())
	})
}

type fakeDirEntry struct {
	name string
	dir  bool
}

func (e fakeDirEntry) Name() string { return e.name }
func (e fakeDirEntry) IsDir() bool  { return e.dir }
func (e fakeDirEntry) Type() fs.FileMode {
	if e.dir {
		return fs.ModeDir
	}
	return 0
}
func (e fakeDirEntry) Info() (fs.FileInfo, error) { return nil, nil }

func TestNextRunGroup(t *testing.T) {
	t.Parallel()

	entries := []os.DirEntry{
		fakeDirEntry{name: ".dagrun.index"},
		fakeDirEntry{name: "dag-run_20260301_000000Z_a", dir: true},
		fakeDirEntry{name: "dag-run_20260301_000001Z_", dir: true},
		fakeDirEntry{name: "dag-run_20260301_000001Z__x", dir: true},
		fakeDirEntry{name: "dag-run_20260301_000001Z_file"},
		fakeDirEntry{name: "dag-run_20260301_000001Z_日本", dir: true},
		fakeDirEntry{name: "dag-run_bad", dir: true},
	}
	slices.SortFunc(entries, func(left, right os.DirEntry) int {
		return strings.Compare(left.Name(), right.Name())
	})

	var groups [][]string
	for end := len(entries); end > 0; {
		group, start := nextRunGroup(entries, end)
		names := make([]string, 0, len(group))
		for _, entry := range group {
			names = append(names, entry.Name())
		}
		groups = append(groups, names)
		end = start
	}

	require.Equal(t, [][]string{
		{},
		{"dag-run_20260301_000001Z_", "dag-run_20260301_000001Z__x", "dag-run_20260301_000001Z_日本"},
		{"dag-run_20260301_000000Z_a"},
		{},
	}, groups)
}

// An invalid label filter fails even when no DAG directory is read: with no
// runs at all, and with every DAG excluded.
func TestQueryStatusesRejectsInvalidLabelFilter(t *testing.T) {
	t.Parallel()

	t.Run("NoRuns", func(t *testing.T) {
		t.Parallel()
		th := setupTestRepository(t)

		_, err := th.Backend.QueryStatuses(th.Context, persis.DAGRunStatusQuery{Labels: []string{"env==prod"}})
		require.ErrorIs(t, err, ir.ErrInvalidLabelFilter)
	})

	t.Run("AllExcluded", func(t *testing.T) {
		t.Parallel()
		th := setupTestRepository(t)
		dag := th.DAG("excluded-dag")
		th.CreateAttemptWithDAG(t, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), "run-1", ir.Succeeded, dag.DAG)

		_, err := th.Backend.QueryStatuses(th.Context, persis.DAGRunStatusQuery{
			Labels:          []string{"env==prod"},
			ExcludeDAGNames: []string{"excluded-dag"},
		})
		require.ErrorIs(t, err, ir.ErrInvalidLabelFilter)
	})
}

// A store under a path with glob metacharacters still lists its runs.
func TestQueryStatusesUnderGlobCharacters(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "data[1]")
	store := NewStore(dir)
	repo := persis.NewDAGRunRepository(store, NewWorkDirStore(filepath.Join(dir, ".work"), dir),
		persis.DAGRunRepositoryOptions{Location: time.Local})
	ctx := t.Context()
	dag := &ir.DAG{Name: "approval"}
	attempt, err := repo.CreateAttempt(ctx, dag, time.Now(), "run-1", persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.DAGRunStatus{Name: dag.Name, DAGRunID: "run-1", Status: ir.Waiting}))
	require.NoError(t, attempt.Close(ctx))

	page, err := store.QueryStatuses(ctx, persis.DAGRunStatusQuery{Statuses: []ir.Status{ir.Waiting}, Limit: 1})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)

	root := store.dataRoot(dag.Name)
	require.False(t, root.IsEmpty())
	now := time.Now()
	runs := root.listDAGRunsInRange(ctx,
		persis.NewUTC(now.Add(-24*time.Hour)), persis.NewUTC(now.Add(24*time.Hour)), nil)
	require.Len(t, runs, 1)
}

// pageOrderDAGs hold a capital letter, which sorts before small letters, and
// a dot: the directory of my.svc is my_svc-3e7c, which sorts after my_svc,
// although my.svc sorts before it.
var pageOrderDAGs = []string{"alpha", "Beta", "my.svc", "my_svc", "zeta"}

// seedRandomRuns writes runs of pageOrderDAGs over two days at random seconds
// of a few minutes, so that runs of one second meet within and across DAGs,
// and days of ten runs or more get an index. Runs that list nothing are mixed
// in: a hidden attempt, a status that cannot be read, and an attempt with no
// status yet.
func seedRandomRuns(t *testing.T, rng *rand.Rand) *oracleSeed {
	t.Helper()
	seed := &oracleSeed{th: setupTestRepository(t)}
	ctx := seed.th.Context
	base := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	statuses := []ir.Status{ir.Succeeded, ir.Failed, ir.Succeeded, ir.Aborted, ir.Succeeded, ir.Running}
	for _, name := range pageOrderDAGs {
		idPrefix := strings.ReplaceAll(name, ".", "-")
		for day := range 2 {
			for i := range rng.IntN(15) {
				seed.write(t, seededRun{
					name:    name,
					id:      fmt.Sprintf("%s-%d-%02d", idPrefix, day, i),
					created: base.Add(time.Duration(day)*24*time.Hour + time.Duration(rng.IntN(120))*time.Second),
					status:  statuses[rng.IntN(len(statuses))],
				}, false)
			}
			created := base.Add(time.Duration(day)*24*time.Hour + time.Duration(rng.IntN(120))*time.Second)
			dag := &ir.DAG{Name: name}
			for _, kind := range []string{"hidden", "unreadable", "nostatus"} {
				attempt, err := seed.th.Backend.CreateAttempt(ctx, persis.DAGRunCreateAttemptRequest{
					DAG: dag, Timestamp: created, DAGRunID: fmt.Sprintf("%s-%d-%s", idPrefix, day, kind),
				})
				require.NoError(t, err)
				require.NoError(t, attempt.Open(ctx))
				if kind == "hidden" {
					status := ir.InitialStatus(dag)
					status.DAGRunID = fmt.Sprintf("%s-%d-%s", idPrefix, day, kind)
					status.Status = ir.Queued
					require.NoError(t, attempt.Write(ctx, status))
				}
				require.NoError(t, attempt.Close(ctx))
				switch kind {
				case "hidden":
					require.NoError(t, attempt.(*Attempt).Hide(ctx))
				case "unreadable":
					require.NoError(t, os.WriteFile(attempt.(*Attempt).file, []byte("{broken\n"), 0o600))
				}
			}
		}
	}
	// Build the day indexes.
	listAll(t, seed.th.Backend, persis.DAGRunStatusQuery{})
	return seed
}

// runIDs returns the DAG and ID of each status.
func runIDs(statuses []*ir.DAGRunStatus) []string {
	ids := make([]string, 0, len(statuses))
	for _, status := range statuses {
		ids = append(ids, status.Name+"/"+status.DAGRunID)
	}
	return ids
}

// Every page of a list follows the full order of its runs, newest first, then
// by the directory of their DAG and by run ID, and its cursor resumes after
// its last run. A page that reads only its own runs and one that reads whole
// days share the order. Runs that list nothing neither shorten a page nor end
// the paging. Rows of indexed days differ in form between the two, so only
// order and cursors are compared.
func TestQueryStatusesPagesFollowTheFullOrder(t *testing.T) {
	t.Parallel()
	seed := seedRandomRuns(t, rand.New(rand.NewPCG(5650, 1)))
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	queries := map[string]persis.DAGRunStatusQuery{
		"Unfiltered": {},
		"Filtered":   {Statuses: []ir.Status{ir.Succeeded, ir.Failed, ir.Aborted, ir.Running}},
		"Range":      {From: persis.NewUTC(base.Add(10*time.Hour + 30*time.Second)), To: persis.NewUTC(base.Add(34*time.Hour + time.Minute))},
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := seed.expectedRuns(t, query)
			require.NotEmpty(t, want)
			limits := []int{1, 2, 3, 4, 5, 7, 10, len(want) - 1, len(want), len(want) + 1}
			for _, limit := range limits {
				query := query
				query.Limit = limit
				for start := 0; ; start += limit {
					page, err := seed.th.Backend.QueryStatuses(t.Context(), query)
					require.NoError(t, err)
					end := min(start+limit, len(want))
					var wantIDs []string
					for _, run := range want[start:end] {
						wantIDs = append(wantIDs, run.name+"/"+run.id)
					}
					require.Equal(t, wantIDs, runIDs(page.Items), "limit %d, page from %d", limit, start)
					if end == len(want) {
						require.Empty(t, page.NextCursor, "limit %d", limit)
						break
					}
					last := want[end-1]
					cursor, err := encodeQueryCursor(query, dagRunListKey{
						Timestamp: last.created.UTC(), DAGDir: dagDirName(last.name), DAGRunID: last.id,
					})
					require.NoError(t, err)
					require.Equal(t, cursor, page.NextCursor, "limit %d, page from %d", limit, start)
					query.Cursor = page.NextCursor
				}
			}
		})
	}
}

// A page with no filter on what a status holds reads the statuses of its own
// runs and of the one run that tells a next page exists, however many runs
// the day holds. The status of every other run cannot be read, so a list that
// read one would log it.
func TestQueryStatusesReadsOnlyThePage(t *testing.T) {
	t.Parallel()
	for _, dags := range []int{4, 16} {
		t.Run(fmt.Sprintf("DAGs%d", dags), func(t *testing.T) {
			t.Parallel()
			th := setupTestRepository(t)
			base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
			for d := range dags {
				dag := th.DAG(fmt.Sprintf("dag-%02d", d)).DAG
				for i := range 3 {
					n := d*3 + i
					attempt := th.CreateAttemptWithDAG(t, base.Add(time.Duration(n)*time.Minute), fmt.Sprintf("run-%02d-%d", d, i), ir.Succeeded, dag)
					if n < dags*3-5 {
						require.NoError(t, os.WriteFile(attempt.file, []byte("{broken\n"), 0o600))
					}
				}
			}
			var logs bytes.Buffer
			ctx := logger.WithFixedLogger(th.Context, logger.NewLogger(
				logger.WithQuiet(), logger.WithFormat("text"), logger.WithWriter(&logs),
			))

			page, err := th.Backend.QueryStatuses(ctx, persis.DAGRunStatusQuery{Limit: 4})
			require.NoError(t, err)
			require.Len(t, page.Items, 4)
			require.NotEmpty(t, page.NextCursor)
			require.NotContains(t, logs.String(), "Failed to read status")
		})
	}
}

// A live list refetched while new runs arrive keeps none of its rows in the
// shared status cache on a day with an index, and keeps the rows that it
// shows of a day too small for one, as a whole-day read does.
func TestQueryStatusesCachesOnlyRowsOfSmallDays(t *testing.T) {
	t.Parallel()
	th := setupTestRepository(t)
	cache := fileutil.NewCache[*ir.DAGRunStatus]("test", 1000, time.Hour)
	store := NewStore(th.TmpDir, WithHistoryFileCache(cache))
	writeRuns(t, th, th.DAG("quiet").DAG, 120, 123, ir.Succeeded)
	for refetch := range 4 {
		writeRuns(t, th, th.DAG("busy").DAG, refetch*30, (refetch+1)*30, ir.Succeeded)
		page, err := store.QueryStatuses(th.Context, persis.DAGRunStatusQuery{Limit: 100})
		require.NoError(t, err)
		require.Len(t, page.Items, min(100, 3+(refetch+1)*30))
		require.Equal(t, 3, cache.Size(), "refetch %d", refetch)
	}
}

// writeRuns writes the runs from to to of dag, created a minute apart, and
// returns their directories.
func writeRuns(t *testing.T, th RepositoryTest, dag *ir.DAG, from, to int, status ir.Status) []string {
	t.Helper()
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	dirs := make([]string, 0, to-from)
	for i := from; i < to; i++ {
		attempt := th.CreateAttemptWithDAG(t, base.Add(time.Duration(i)*time.Minute), fmt.Sprintf("run-%03d", i), status, dag)
		dirs = append(dirs, filepath.Dir(filepath.Dir(attempt.file)))
	}
	return dirs
}

// indexedRunDirs returns the run directories that the index of dayDir names,
// whether or not their entries still match disk.
func indexedRunDirs(t *testing.T, dayDir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dayDir, dagrunindex.IndexFileName))
	require.NoError(t, err)
	var index indexv1.DAGRunIndex
	require.NoError(t, proto.Unmarshal(data, &index))
	names := make([]string, 0, len(index.Entries))
	for _, entry := range index.Entries {
		names = append(names, entry.DagRunDir)
	}
	return names
}

// A live page keeps the index of a day that it opens current: it adds every
// run that finished since the index was written, also the runs beyond the
// page, and no run that is still active. With nothing new finished, it
// leaves the index as it is.
func TestQueryStatusesLivePageIndexesFinishedRuns(t *testing.T) {
	t.Parallel()
	th := setupTestRepository(t)
	dag := th.DAG("hourly").DAG
	live := persis.DAGRunStatusQuery{Limit: 5}
	first := writeRuns(t, th, dag, 0, 20, ir.Succeeded)
	_, err := th.Backend.QueryStatuses(th.Context, live)
	require.NoError(t, err)
	finished := append(first, writeRuns(t, th, dag, 20, 50, ir.Succeeded)...)
	active := writeRuns(t, th, dag, 50, 52, ir.Running)

	page, err := th.Backend.QueryStatuses(th.Context, live)
	require.NoError(t, err)
	require.Len(t, page.Items, 5)
	indexed := func(runDir string) bool {
		run, err := NewDAGRun(runDir)
		require.NoError(t, err)
		_, ok := dagrunindex.NewDayIndex(filepath.Dir(runDir), len(finished)).Lookup(filepath.Base(runDir), run.timestamp)
		return ok
	}
	for _, runDir := range finished {
		require.True(t, indexed(runDir), runDir)
	}
	for _, runDir := range active {
		require.False(t, indexed(runDir), runDir)
	}

	indexPath := filepath.Join(filepath.Dir(first[0]), dagrunindex.IndexFileName)
	before, err := os.Stat(indexPath)
	require.NoError(t, err)
	_, err = th.Backend.QueryStatuses(th.Context, live)
	require.NoError(t, err)
	after, err := os.Stat(indexPath)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after), "the index was written again")
}

// A list builds the rows of a day with an index from the summaries of its
// runs, which have no nodes. A running run whose steps all wait keeps its
// wait there, so that a list shows it without reading the run again.
func TestQueryStatusesKeepsTheWaitOfAnIndexedDay(t *testing.T) {
	t.Parallel()
	th := setupTestRepository(t)
	dag := &ir.DAG{Name: "hourly", Steps: []ir.Step{{Name: "upload"}}}
	writeRuns(t, th, dag, 0, 20, ir.Succeeded)
	wait := &ir.StepWait{Kind: ir.WaitInternet, Reason: "no answer within 10s", Since: "2026-03-01T00:30:00.000Z"}
	attempt, err := th.Backend.CreateAttempt(th.Context, persis.DAGRunCreateAttemptRequest{
		DAG: dag, Timestamp: time.Date(2026, 3, 1, 0, 30, 0, 0, time.UTC), DAGRunID: "waiting",
	})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(th.Context))
	status := ir.InitialStatus(dag)
	status.DAGRunID = "waiting"
	status.Status = ir.Running
	status.Nodes[0].Status = ir.NodeRunning
	status.Nodes[0].WaitingFor = wait
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))

	for name, query := range map[string]persis.DAGRunStatusQuery{
		"live page":    {Limit: 5},
		"large page":   {Limit: 1000},
		"status query": {Statuses: []ir.Status{ir.Running}},
	} {
		page, err := th.Backend.QueryStatuses(th.Context, query)
		require.NoError(t, err, name)
		require.Equal(t, "waiting", page.Items[0].DAGRunID, name)
		require.Empty(t, page.Items[0].Nodes, "%s: the row is not from the summary", name)
		require.Equal(t, wait, page.Items[0].WaitingFor(), name)
	}
}

// A live page checks against disk only the indexed runs that it shows. The
// status files of the indexed runs beyond the page are broken here, so a
// page that checked or read one would leave it out of the index that it
// writes for the runs added since. A run whose directory is gone leaves it.
func TestQueryStatusesLivePageLeavesIndexedRunsBeyondIt(t *testing.T) {
	t.Parallel()
	th := setupTestRepository(t)
	dag := th.DAG("hourly").DAG
	indexed := writeRuns(t, th, dag, 0, 20, ir.Succeeded)
	_, err := th.Backend.QueryStatuses(th.Context, persis.DAGRunStatusQuery{Statuses: []ir.Status{ir.Succeeded}})
	require.NoError(t, err)
	for _, runDir := range indexed {
		statusFiles, err := filepath.Glob(filepath.Join(runDir, "*", JSONLStatusFile))
		require.NoError(t, err)
		require.Len(t, statusFiles, 1)
		require.NoError(t, os.WriteFile(statusFiles[0], []byte("{broken\n"), 0o600))
	}
	require.NoError(t, os.RemoveAll(indexed[0]))
	added := writeRuns(t, th, dag, 20, 30, ir.Succeeded)

	page, err := th.Backend.QueryStatuses(th.Context, persis.DAGRunStatusQuery{Limit: 5})
	require.NoError(t, err)
	require.Equal(t, []string{"hourly/run-029", "hourly/run-028", "hourly/run-027", "hourly/run-026", "hourly/run-025"}, runIDs(page.Items))
	var want []string
	for _, runDir := range append(indexed[1:], added...) {
		want = append(want, filepath.Base(runDir))
	}
	require.Equal(t, want, indexedRunDirs(t, filepath.Dir(added[0])))
}

// A retried run whose index entry no longer matches disk shows its new
// attempt at once, in a live page and in a filtered list, and neither keeps
// its status in the shared cache.
func TestQueryStatusesShowsARetriedIndexedRun(t *testing.T) {
	t.Parallel()
	seed := &oracleSeed{th: setupTestRepository(t)}
	cache := fileutil.NewCache[*ir.DAGRunStatus]("test", 100, time.Hour)
	store := NewStore(seed.th.TmpDir, WithHistoryFileCache(cache))
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for i := range 20 {
		seed.write(t, seededRun{name: "hourly", id: fmt.Sprintf("run-%02d", i), created: base.Add(time.Duration(i) * time.Minute), status: ir.Succeeded}, false)
	}
	live := persis.DAGRunStatusQuery{Limit: 5}
	_, err := store.QueryStatuses(seed.th.Context, live)
	require.NoError(t, err)
	seed.write(t, seededRun{name: "hourly", id: "run-18", created: base.Add(30 * time.Minute), status: ir.Running}, true)

	for _, query := range []persis.DAGRunStatusQuery{live, {Statuses: []ir.Status{ir.Running}}} {
		page, err := store.QueryStatuses(seed.th.Context, query)
		require.NoError(t, err)
		want := seed.expected(t, query)
		if query.Limit > 0 {
			want = want[:query.Limit]
		}
		var got []string
		for _, status := range page.Items {
			got = append(got, listKey(status.Name, status.DAGRunID, status.Status, status.AttemptID, status.Labels))
		}
		require.Equal(t, want, got)
		require.Zero(t, cache.Size())
	}
}

// A live page rereads a failed run that awaits an automatic retry once its
// index entry no longer matches disk, also beyond the page, so the index
// holds the result of the retry for the lists that follow.
func TestQueryStatusesLivePageReindexesAnAutoRetriedRun(t *testing.T) {
	t.Parallel()
	th := setupTestRepository(t)
	dag := th.DAG("hourly").DAG
	dag.RetryPolicy = &ir.DAGRetryPolicy{Limit: 1}
	runDirs := writeRuns(t, th, dag, 0, 20, ir.Failed)
	live := persis.DAGRunStatusQuery{Limit: 5}
	_, err := th.Backend.QueryStatuses(th.Context, live)
	require.NoError(t, err)

	attempt, err := th.Backend.CreateAttempt(th.Context, persis.DAGRunCreateAttemptRequest{
		DAG:       dag,
		Timestamp: time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC),
		DAGRunID:  "run-010",
		Retry:     true,
	})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(th.Context))
	status := ir.InitialStatus(dag)
	status.DAGRunID = "run-010"
	status.AttemptID = attempt.ID()
	status.Status = ir.Succeeded
	status.AutoRetryCount = 1
	require.NoError(t, attempt.Write(th.Context, status))
	require.NoError(t, attempt.Close(th.Context))

	_, err = th.Backend.QueryStatuses(th.Context, live)
	require.NoError(t, err)
	run, err := NewDAGRun(runDirs[10])
	require.NoError(t, err)
	entry, ok := dagrunindex.NewDayIndex(filepath.Dir(runDirs[10]), len(runDirs)).Lookup(filepath.Base(runDirs[10]), run.timestamp)
	require.True(t, ok, "the index holds no current entry of the retried run")
	require.Equal(t, ir.Succeeded, entry.Status)
}

// A DAG's first run of a day, of a year and of a month shows at the next list
// of that day, after a list that found no directory for it.
func TestQueryStatusesFindsTheFirstRunOfADay(t *testing.T) {
	t.Parallel()
	th := setupTestRepository(t)
	dag := th.DAG("daily").DAG
	th.CreateAttemptWithDAG(t, time.Date(2025, 12, 30, 1, 0, 0, 0, time.UTC), "old", ir.Succeeded, dag)
	for _, day := range []time.Time{
		time.Date(2025, 12, 31, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC),
	} {
		query := persis.DAGRunStatusQuery{From: persis.NewUTC(day), To: persis.NewUTC(day.Add(24 * time.Hour)), Limit: 10}
		page, err := th.Backend.QueryStatuses(th.Context, query)
		require.NoError(t, err)
		require.Empty(t, page.Items)

		id := "first-" + day.Format("20060102")
		th.CreateAttemptWithDAG(t, day.Add(time.Hour), id, ir.Succeeded, dag)
		page, err = th.Backend.QueryStatuses(th.Context, query)
		require.NoError(t, err)
		require.Equal(t, []string{"daily/" + id}, runIDs(page.Items))
	}
}

// A cursor that an earlier server issued names the DAG of its last run, not
// the DAG's directory. The list resumes after that run all the same, also
// after my.svc, whose name sorts before my_svc but whose directory sorts
// after it.
func TestQueryStatusesResumesAnEarlierCursor(t *testing.T) {
	t.Parallel()
	seed := &oracleSeed{th: setupTestRepository(t)}
	same := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	for _, name := range pageOrderDAGs {
		seed.write(t, seededRun{name: name, id: "run", created: same, status: ir.Succeeded}, false)
	}
	query := persis.DAGRunStatusQuery{Limit: 2}
	payload, err := json.Marshal(queryCursorPayload{
		Version:    dagNameCursorVersion,
		FilterHash: queryFilterHash(query),
		Timestamp:  same.Format(time.RFC3339Nano),
		Name:       "my.svc",
		DAGRunID:   "run",
	})
	require.NoError(t, err)
	query.Cursor = base64.RawURLEncoding.EncodeToString(payload)

	page, err := seed.th.Backend.QueryStatuses(t.Context(), query)
	require.NoError(t, err)
	require.Equal(t, []string{"zeta/run"}, runIDs(page.Items))
	require.Empty(t, page.NextCursor)
}

// The days of a short range found by listing its months are those that a walk
// from the top finds, also around a missing month, a missing year, and a file
// in place of a month.
func TestListDayPathsByMonthMatchesTheWalk(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(5650, 2))
	root := newDataRoot(t.TempDir(), "daily", "")
	first := time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC)
	for day := first; day.Before(time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)); day = day.AddDate(0, 0, 1) {
		// No runs in December, and runs on some other days only.
		if day.Month() != time.December && rng.IntN(3) == 0 {
			require.NoError(t, os.MkdirAll(filepath.Join(root.dagRunsDir, day.Format("2006/01/02")), 0o750))
		}
	}
	// A file where the directory of December would be is no month.
	require.NoError(t, os.WriteFile(filepath.Join(root.dagRunsDir, "2025", "12"), nil, 0o600))
	for range 200 {
		start := first.Add(time.Duration(rng.IntN(120*24)) * time.Hour)
		end := start.Add(time.Duration(rng.IntN(40*24)) * time.Hour)
		if monthsSpanned(start, end) > shortRangeMonths {
			continue
		}
		byMonth, err := listDayPathsByMonth(root, start, end)
		require.NoError(t, err)
		walked, err := walkDayPaths(root, start, end)
		require.NoError(t, err)
		if len(walked) == 0 {
			// No days come as nil or as an empty slice.
			require.Empty(t, byMonth, "from %s to %s", start, end)
			continue
		}
		require.Equal(t, walked, byMonth, "from %s to %s", start, end)
	}
}
