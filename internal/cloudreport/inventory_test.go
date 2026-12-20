// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cloudreport

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	filemonitor "github.com/dagucloud/dagu/v2/internal/persis/file/monitor"
)

// fakeDAGFiles lists the files it is given and counts the listings.
type fakeDAGFiles struct {
	mu    sync.Mutex
	files []DAGFile
	err   error
	lists int
}

func (f *fakeDAGFiles) DAGFiles(context.Context) ([]DAGFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists++
	return slices.Clone(f.files), f.err
}

func (f *fakeDAGFiles) set(files ...DAGFile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = files
}

func (f *fakeDAGFiles) listings() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lists
}

// writeDAG writes source as the DAG file name.yaml in dir, last modified a
// minute ago, and returns it as a listing finds it.
func writeDAG(t *testing.T, dir, name, source string) DAGFile {
	t.Helper()
	return writeDAGAt(t, dir, name, source, time.Now().Add(-time.Minute))
}

// writeDAGAt is writeDAG with the file last modified at modTime.
func writeDAGAt(t *testing.T, dir, name, source string, modTime time.Time) DAGFile {
	t.Helper()
	path := filepath.Join(dir, name+".yaml")
	require.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	require.NoError(t, os.Chtimes(path, modTime, modTime))
	info, err := os.Stat(path)
	require.NoError(t, err)
	return DAGFile{Name: name, FileName: name, Path: path, Size: info.Size(), ModTime: info.ModTime()}
}

// fingerprintOf is the fingerprint a report sends for a file holding source.
func fingerprintOf(source string) string {
	sum := sha256.Sum256([]byte(source))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// unprojected lists files while projects are off.
func unprojected(files ...DAGFile) []projectDAG {
	dags := make([]projectDAG, 0, len(files))
	for _, f := range files {
		dags = append(dags, projectDAG{file: f})
	}
	return dags
}

// A file is read when its listing stamp is new, and not again while the
// listing finds it unchanged, even if it is gone meanwhile. A file modified
// within inventoryStampAge of its read, or listed without a modification
// time, is read every time; one that cannot be read is left out.
func TestInventoryFingerprintCache(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	dir := t.TempDir()
	var d dagInventory
	list := func(files ...DAGFile) *inventory {
		d.relist(ctx, unprojected(files...), true, testClockStart)
		require.NotNil(t, d.listed)
		return d.listed
	}

	first := writeDAG(t, dir, "etl", "steps:\n  - run: one\n")
	assert.Equal(t, []inventoryEntry{{Workflow: "etl", FileName: "etl", SHA256: fingerprintOf("steps:\n  - run: one\n")}},
		list(first).entries)

	require.NoError(t, os.Remove(first.Path))
	assert.Equal(t, fingerprintOf("steps:\n  - run: one\n"), list(first).entries[0].SHA256, "an unchanged stamp is not read again")

	changed := writeDAG(t, dir, "etl", "steps:\n  - run: two two\n")
	assert.Equal(t, fingerprintOf("steps:\n  - run: two two\n"), list(changed).entries[0].SHA256)

	recent := writeDAGAt(t, dir, "etl", "steps:\n  - run: one one\n", time.Now())
	assert.Equal(t, fingerprintOf("steps:\n  - run: one one\n"), list(recent).entries[0].SHA256)
	writeDAGAt(t, dir, "etl", "steps:\n  - run: two two\n", recent.ModTime)
	assert.Equal(t, fingerprintOf("steps:\n  - run: two two\n"), list(recent).entries[0].SHA256,
		"a write in the tick of the read keeps the stamp")

	unstamped := changed
	unstamped.ModTime = time.Time{}
	writeDAG(t, dir, "etl", "steps:\n  - run: six six\n")
	assert.Equal(t, fingerprintOf("steps:\n  - run: six six\n"), list(unstamped).entries[0].SHA256)

	stale := writeDAG(t, dir, "etl", "steps:\n  - run: ten\n")
	writeDAG(t, dir, "etl", "steps:\n  - run: eleven\n")
	d.relist(ctx, unprojected(stale), true, testClockStart)
	assert.Nil(t, d.listed, "a file changed since its listing drops the listing")
	assert.True(t, d.listedAt.IsZero(), "and the next report lists again")

	stopped, cancel := context.WithCancel(ctx)
	cancel()
	d.relist(stopped, unprojected(writeDAG(t, dir, "etl", "steps:\n  - run: twelve\n")), true, testClockStart)
	assert.Nil(t, d.listed, "a report stopped mid-listing lists nothing")
	assert.True(t, d.listedAt.IsZero())
	d.relist(stopped, nil, false, testClockStart)
	assert.True(t, d.listedAt.IsZero(), "nor does one stopped while the store lists")

	require.NoError(t, os.Remove(changed.Path))
	gone := changed
	gone.ModTime = gone.ModTime.Add(time.Second)
	listed := list(gone)
	assert.Empty(t, listed.entries)
	assert.Equal(t, 0, listed.total)
}

// A listing keeps at most maxInventoryDAGs DAGs and maxInventoryBytes of
// them, ordered by project, name, and file name, and counts them all; a name
// Dagu Console would not keep is left out.
func TestInventoryLimits(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	file := writeDAG(t, t.TempDir(), "shared", "steps:\n  - run: true\n")
	named := func(n int, name func(int) string) []projectDAG {
		dags := make([]projectDAG, 0, n)
		for i := range n {
			f := file
			f.Name, f.FileName = name(i), fmt.Sprintf("file-%05d", n-1-i)
			dags = append(dags, projectDAG{file: f})
		}
		return dags
	}
	var d dagInventory

	d.relist(ctx, named(maxInventoryDAGs+5, func(int) string { return "same" }), true, testClockStart)
	require.NotNil(t, d.listed)
	assert.Len(t, d.listed.entries, maxInventoryDAGs)
	assert.Equal(t, maxInventoryDAGs+5, d.listed.total)
	assert.Equal(t, "file-00000", d.listed.entries[0].FileName, "a repeated name is told apart by its file")

	long := func(i int) string { return fmt.Sprintf("%04d", i) + strings.Repeat("x", maxNameBytes-4) }
	dags := append(named(3000, long), projectDAG{file: DAGFile{Name: strings.Repeat("y", maxNameBytes+1),
		FileName: "y", Path: file.Path, Size: file.Size, ModTime: file.ModTime}})
	d.relist(ctx, dags, true, testClockStart)
	require.NotNil(t, d.listed)
	assert.Equal(t, 3000, d.listed.total)
	assert.Less(t, len(d.listed.entries), 3000)
	encoded, err := json.Marshal(d.listed.entries)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(encoded), maxInventoryBytes)
	assert.Equal(t, len(encoded), d.listed.size)
}

// A file name a project lists twice is left out with both its files, since
// either may be the one a lookup of it finds; other projects keep theirs.
func TestInventoryRepeatedFileName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	etl, load := writeDAG(t, dir, "etl", "steps:\n  - run: etl\n"), writeDAG(t, dir, "load", "steps:\n  - run: load\n")
	other := etl
	other.Name = "etl-copy"
	sales, ops := reportedProject{ID: "id-sales", Name: "sales"}, reportedProject{ID: "id-ops", Name: "ops"}
	var d dagInventory

	d.relist(t.Context(), []projectDAG{{sales, etl}, {sales, other}, {sales, load}, {ops, etl}}, true, testClockStart)

	require.NotNil(t, d.listed)
	assert.Equal(t, []inventoryEntry{
		{Project: ops, Workflow: "etl", FileName: "etl", SHA256: fingerprintOf("steps:\n  - run: etl\n")},
		{Project: sales, Workflow: "load", FileName: "load", SHA256: fingerprintOf("steps:\n  - run: load\n")},
	}, d.listed.entries)
	assert.Equal(t, 2, d.listed.total)
}

// A report lists the DAGs only when the rest of it leaves room for them all,
// up to the limits; one without room leaves them out, and the next report
// with room sends them.
func TestInventoryNeedsRoom(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	file := writeDAG(t, t.TempDir(), "shared", "steps:\n  - run: true\n")
	files := make([]DAGFile, 0, 3000)
	for i := range 3000 {
		f := file
		f.Name, f.FileName = fmt.Sprintf("%04d", i)+strings.Repeat("x", maxNameBytes-4), fmt.Sprintf("file-%04d", i)
		files = append(files, f)
	}
	r := newReporter(nil, nil, fixedLevel(config.ReportRuns))
	r.dags = &fakeDAGFiles{files: files}
	busy := make([]schedule, 2000)
	for i := range busy {
		busy[i] = schedule{Workflow: strings.Repeat("s", maxNameBytes), NextRun: "2026-10-10T10:00:00Z"}
	}

	full := reportRequest{ServerID: "srv-1", Schedules: busy}
	require.NoError(t, r.fillInventory(ctx, &full, testClockStart))
	assert.Nil(t, full.DAGs)
	assert.Nil(t, full.DAGsTotal)
	r.inventory.accept("srv-1", testClockStart)

	quiet := reportRequest{ServerID: "srv-1"}
	require.NoError(t, r.fillInventory(ctx, &quiet, testClockStart))
	require.NotNil(t, quiet.DAGs)
	assert.Equal(t, 3000, *quiet.DAGsTotal)
	body, err := json.Marshal(quiet)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(body), maxReportBytes)
}

// While projects are on, every project's DAGs are listed with their project,
// and a project without its stores lists none. A project whose DAGs cannot
// be listed leaves them all out.
func TestInventoryAcrossProjects(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	dir := t.TempDir()
	etl, load := writeDAG(t, dir, "etl", "steps:\n  - run: etl\n"), writeDAG(t, dir, "load", "steps:\n  - run: load\n")
	r := newReporter(nil, nil, fixedLevel(config.ReportRuns))
	sales := &fakeDAGFiles{files: []DAGFile{load, etl}}
	r.projects = listedProjects(
		Project{ID: "id-sales", Name: "sales", DisplayName: "Sales", DAGs: sales},
		Project{ID: "id-default", Name: "default", DisplayName: "Default", DAGs: &fakeDAGFiles{files: []DAGFile{etl}}},
		Project{ID: "id-closed", Name: "closed"},
	)

	dags, ok := r.listDAGs(ctx)
	require.True(t, ok)
	r.inventory.relist(ctx, dags, ok, testClockStart)
	inDefault := reportedProject{ID: "id-default", Name: "default", DisplayName: "Default"}
	inSales := reportedProject{ID: "id-sales", Name: "sales", DisplayName: "Sales"}
	assert.Equal(t, []inventoryEntry{
		{Project: inDefault, Workflow: "etl", FileName: "etl", SHA256: fingerprintOf("steps:\n  - run: etl\n")},
		{Project: inSales, Workflow: "etl", FileName: "etl", SHA256: fingerprintOf("steps:\n  - run: etl\n")},
		{Project: inSales, Workflow: "load", FileName: "load", SHA256: fingerprintOf("steps:\n  - run: load\n")},
	}, r.inventory.listed.entries)

	sales.err = errors.New("unreadable")
	_, ok = r.listDAGs(ctx)
	assert.False(t, ok)
}

// A level below runs, even one no report is sent at, and a lost event
// lease, even one taken again before the next report, make the next report
// that may list the DAGs send them whole.
func TestInventoryForgotten(t *testing.T) {
	t.Parallel()

	held := dagInventory{listed: &inventory{digest: "d"}, listedAt: testClockStart, held: "d", heldBy: "srv-1",
		heldAt: testClockStart}

	t.Run("below runs", func(t *testing.T) {
		t.Parallel()
		m := chosenLevel(t)
		require.NoError(t, m.SetLevel(t.Context(), config.ReportHealth))
		r := newReporter(nil, nil, m)
		r.inventory = held
		r.readLevel(t.Context())
		assert.Equal(t, dagInventory{}, r.inventory)
	})
	t.Run("lease lost", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		r := newReporter(newFakeConsole(t).credentials, nil, fixedLevel(config.ReportRuns))
		r.events = newEventFeed(newEventDir(t).events(), nil)
		t.Cleanup(func() { r.events.close(context.Background()) })
		r.dags = &fakeDAGFiles{files: []DAGFile{writeDAG(t, t.TempDir(), "etl", "steps:\n  - run: etl\n")}}
		sends := func() bool {
			t.Helper()
			r.pollEvents(ctx, config.ReportRuns, true)
			require.True(t, r.events.reports())
			report := reportRequest{ServerID: "srv-1"}
			require.NoError(t, r.fillInventory(ctx, &report, testClockStart))
			r.inventory.accept("srv-1", testClockStart)
			return report.DAGs != nil
		}

		require.True(t, sends())
		require.False(t, sends())
		// The lease is lost and taken again before the next report.
		require.NoError(t, r.events.lease.Unlock())
		r.events.drop()
		assert.True(t, sends(), "sent whole again")
	})
}

// inventoryReport is the part of a report about the DAGs.
type inventoryReport struct {
	DAGs      *[]inventoryEntry `json:"dags"`
	DAGsTotal *int              `json:"dags_total"`
}

func decodeInventory(t *testing.T, report receivedReport) inventoryReport {
	t.Helper()
	var out inventoryReport
	require.NoError(t, json.Unmarshal([]byte(report.body), &out))
	return out
}

// The DAGs go in the first report, and again only once a report that
// carried them failed, once they change, or once Dagu Console has held them
// for inventoryResend. They are listed again at most every inventoryEvery.
func TestReportSendsTheInventoryWhenItChanges(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dags := &fakeDAGFiles{files: []DAGFile{writeDAG(t, dir, "etl", "steps:\n  - run: one\n")}}
	console := newFakeConsole(t, consoleResponse{status: http.StatusServiceUnavailable})
	r := newReporter(console.credentials, nil, fixedLevel(config.ReportRuns))
	r.events = newEventFeed(newEventDir(t).events(), nil)
	r.dags = dags
	clock := startReporterAt(t.Context(), t, r, noJitter, testClockStart)
	clock.wait()
	next := func() inventoryReport { return decodeInventory(t, nextReport(t, clock, console)) }
	sent := func(source string) inventoryReport {
		total := 1
		return inventoryReport{DAGs: &[]inventoryEntry{{Workflow: "etl", FileName: "etl", SHA256: fingerprintOf(source)}},
			DAGsTotal: &total}
	}

	assert.Equal(t, sent("steps:\n  - run: one\n"), next(), "refused")
	assert.Equal(t, sent("steps:\n  - run: one\n"), next())
	assert.Equal(t, inventoryReport{}, next(), "Dagu Console holds them")
	assert.Equal(t, 1, dags.listings())

	dags.set(writeDAG(t, dir, "etl", "steps:\n  - run: two two\n"))
	assert.Equal(t, inventoryReport{}, next(), "not listed again yet")
	clock.shift(inventoryEvery)
	assert.Equal(t, sent("steps:\n  - run: two two\n"), next())
	assert.Equal(t, inventoryReport{}, next())
	assert.Equal(t, 2, dags.listings())

	clock.shift(inventoryResend)
	assert.Equal(t, sent("steps:\n  - run: two two\n"), next(), "resent whole")
	assert.Equal(t, inventoryReport{}, next())
}

// Only a report at runs or errors, from the process that reports the
// events, lists the DAGs; others do not list them at all. A report after
// one that could not list them sends them whole, even when unchanged.
func TestReportInventoryGating(t *testing.T) {
	t.Parallel()

	report := func(t *testing.T, level config.ReportLevel, events bool) (inventoryReport, int) {
		t.Helper()
		console := newFakeConsole(t)
		r := newReporter(console.credentials, nil, fixedLevel(level))
		if events {
			r.events = newEventFeed(newEventDir(t).events(), nil)
		}
		dags := &fakeDAGFiles{files: []DAGFile{writeDAG(t, t.TempDir(), "etl", "steps:\n  - run: etl\n")}}
		r.dags = dags
		clock := startReporterAt(t.Context(), t, r, noJitter, testClockStart)
		clock.wait()
		return decodeInventory(t, nextReport(t, clock, console)), dags.listings()
	}

	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		got, _ := report(t, config.ReportErrors, true)
		assert.NotNil(t, got.DAGs)
	})
	t.Run("health", func(t *testing.T) {
		t.Parallel()
		got, listings := report(t, config.ReportHealth, true)
		assert.Equal(t, inventoryReport{}, got)
		assert.Zero(t, listings)
	})
	t.Run("without events", func(t *testing.T) {
		t.Parallel()
		got, listings := report(t, config.ReportRuns, false)
		assert.Equal(t, inventoryReport{}, got)
		assert.Zero(t, listings)
	})
	t.Run("another process holds the lease", func(t *testing.T) {
		t.Parallel()
		dir := newEventDir(t)
		holder := filemonitor.NewLease(dir.stateFile, nil)
		require.NoError(t, holder.TryLock())
		t.Cleanup(func() { _ = holder.Unlock() })
		console := newFakeConsole(t)
		r := newReporter(console.credentials, nil, fixedLevel(config.ReportRuns))
		r.events = newEventFeed(dir.events(), nil)
		dags := &fakeDAGFiles{}
		r.dags = dags
		clock := startReporterAt(t.Context(), t, r, noJitter, testClockStart)
		clock.wait()
		assert.Equal(t, inventoryReport{}, decodeInventory(t, nextReport(t, clock, console)))
		assert.Zero(t, dags.listings())
	})
	t.Run("back at runs", func(t *testing.T) {
		t.Parallel()
		m := chosenLevel(t)
		require.NoError(t, m.SetLevel(t.Context(), config.ReportRuns))
		console := newFakeConsole(t)
		r := newReporter(console.credentials, nil, m)
		r.events = newEventFeed(newEventDir(t).events(), nil)
		r.dags = &fakeDAGFiles{files: []DAGFile{writeDAG(t, t.TempDir(), "etl", "steps:\n  - run: etl\n")}}
		clock := startReporterAt(t.Context(), t, r, noJitter, testClockStart)
		clock.wait()
		next := func() inventoryReport { return decodeInventory(t, nextReport(t, clock, console)) }

		require.NotNil(t, next().DAGs)
		require.NoError(t, m.SetLevel(t.Context(), config.ReportHealth))
		assert.Equal(t, inventoryReport{}, next())
		require.NoError(t, m.SetLevel(t.Context(), config.ReportRuns))
		assert.NotNil(t, next().DAGs, "sent whole again")
	})
}
