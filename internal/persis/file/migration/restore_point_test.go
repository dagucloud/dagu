// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/incident"
	"github.com/dagucloud/dagu/v3/internal/notification"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/profile"
	"github.com/dagucloud/dagu/v3/internal/view"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The first start of a v2 install copies, before it changes anything, each
// store of settings that it rewrites, as v2 left it and with its
// permissions. What was notified, which incidents are open, and server-wide
// records stay out of the copy, since they go back to v2 as they are.
func TestRunSavesRestorePoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)
	v2.putSecret(t, "", "db/pass", "global-pass")
	v2.putSecret(t, "billing", "db/pass", "billing-pass")
	prod, err := profile.New(profile.CreateInput{Name: "prod"}, time.Time{})
	require.NoError(t, err)
	require.NoError(t, v2.profiles.Create(ctx, prod))
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "b", Scope: notification.RouteScopeWorkspace, Workspace: "billing", Enabled: true,
		Routes: []notification.Route{{ID: "r", ChannelID: "email", Enabled: true}},
	}))
	invoices, err := notification.NewSettings("invoices", "")
	require.NoError(t, err)
	require.NoError(t, v2.notifications.Save(ctx, invoices))
	require.NoError(t, v2.notifications.SaveChannel(ctx, &notification.Channel{ID: "email", Name: "Email", Type: notification.ProviderEmail, Email: &notification.EmailTarget{To: []string{"ops@example.com"}}}))
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "d", Scope: incident.PolicyScopeDAG, DAGName: "invoices", Enabled: true, InheritParent: true,
	}))
	require.NoError(t, v2.incidents.SaveState(ctx, &incident.IncidentState{
		ID: "i", ProviderID: "pd", Workspace: "billing", DAGName: "invoices", DedupKey: "invoices",
		Status: incident.IncidentStatusOpen, OpenedAt: time.Now(),
	}))
	views := store.NewViewStore(persisfile.NewBackend(in.cfg.Paths).Collection(persis.CollectionViews))
	billingRuns := &view.View{ID: "billing-runs", Name: "Billing runs", Type: view.TypeRun, Workspace: "billing"}
	billingRuns.Normalize()
	require.NoError(t, views.Create(ctx, billingRuns))
	data := in.cfg.Paths.DataDir
	for _, dir := range []string{"notifications", "incidents"} {
		writeFile(t, filepath.Join(data, dir, monitorStateFile))
	}
	require.NoError(t, os.Chmod(filepath.Join(data, "secrets"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join(data, "views"), 0o755))
	stores := []restoreStore{
		{Path: filepath.Join(data, "secrets"), Copy: "secrets"},
		{Path: filepath.Join(data, "profiles"), Copy: "profiles"},
		{Path: filepath.Join(data, "notifications", "routes"), Copy: "notification-routes"},
		{Path: filepath.Join(data, "notifications", "dags"), Copy: "dag-notification-routes"},
		{Path: filepath.Join(data, "incidents", "policies"), Copy: "incident-policies"},
		{Path: filepath.Join(data, "views"), Copy: "views"},
	}
	v2Files := make(map[string]map[string]string)
	for _, s := range stores {
		v2Files[s.Copy] = filesOf(t, s.Path)
		require.NotEmpty(t, v2Files[s.Copy], s.Path)
	}

	m := newStateMigrator(t, in.cfg)
	createdAt := time.Date(2027, 1, 10, 9, 12, 0, 0, time.UTC)
	m.now = func() time.Time { return createdAt }
	require.NoError(t, m.Run(ctx))

	restore := readRestoreFile(t, in.cfg)
	assert.Equal(t, restoreFile{CreatedAt: createdAt, Stores: stores}, restore)
	dir := filepath.Join(data, dirName, restorePointDirName)
	for _, s := range stores {
		assert.Equal(t, v2Files[s.Copy], filesOf(t, filepath.Join(dir, s.Copy)), s.Path)
	}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, len(stores)+1, "the copies and restore.json alone")
	note, err := UndoNote(in.cfg)
	require.NoError(t, err)
	assert.Equal(t, "Until "+createdAt.Add(restorePointLifetime).Local().Format(time.DateOnly)+
		", dagu migrate undo gives the data back to Dagu v2.", note)
}

// A v2 install without settings gets a copy that records each store as
// missing, so that an undo knows they were.
func TestRunSavesEmptyRestorePoint(t *testing.T) {
	t.Parallel()
	cfg := v2Install(t.TempDir())
	addRun(t, cfg)
	m := New(cfg, &fakeServices{}, noLiveRuns)
	m.planMoves = lastPlan(nil)

	require.NoError(t, m.Run(context.Background()))

	restore := readRestoreFile(t, cfg)
	require.Len(t, restore.Stores, len(restoredSettings))
	for _, s := range restore.Stores {
		assert.Empty(t, s.Copy, s.Path)
	}
	entries, err := os.ReadDir(filepath.Join(cfg.Paths.DataDir, dirName, restorePointDirName))
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, restoreFileName, entries[0].Name())
}

// A v2 server without sign-in can hold a setting before its first run. The
// setting alone is v2's, since v3 keeps nothing where v2 keeps settings.
func TestRunSavesRestorePointOfSettingsAlone(t *testing.T) {
	t.Parallel()
	cfg := v2Install(t.TempDir())
	newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
	m := New(cfg, &fakeServices{}, noLiveRuns)
	m.planMoves = lastPlan(nil)

	require.NoError(t, m.Run(context.Background()))

	secrets := filepath.Join(cfg.Paths.DataDir, "secrets")
	assert.Equal(t, filesOf(t, secrets), filesOf(t, filepath.Join(m.journal.path(restorePointDirName), "secrets")))
}

// A views_dir can hold the data directory and the DAGs, which the migration
// leaves in place. The copy of the views leaves them out too.
func TestRunSavesRestorePointOfViewsBesideData(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := v2Install(root)
	cfg.Paths.ViewsDir = root
	addRun(t, cfg)
	writeFile(t, filepath.Join(root, "dags", "etl.yaml"))
	writeFile(t, filepath.Join(root, "billing-runs.json"))
	m := New(cfg, &fakeServices{}, noLiveRuns)
	m.planMoves = lastPlan(nil)

	require.NoError(t, m.Run(context.Background()))

	views := filesOf(t, filepath.Join(m.journal.path(restorePointDirName), "views"))
	assert.Equal(t, []string{".", "billing-runs.json"}, slices.Sorted(maps.Keys(views)))
}

// No copy is saved where it would not be v2's: on a new install, and where
// a release with namespaces, such as v2.32 with its switch on, migrated the
// data in part or in full.
func TestRunSavesNoRestorePoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// journal writes what an earlier release recorded.
		journal func(t *testing.T, j journal)
	}{
		{name: "NewInstall"},
		{name: "Migrated", journal: func(t *testing.T, j journal) {
			require.NoError(t, j.writeStatus(statusFile{Phase: phaseDone, Version: 6}))
		}},
		{name: "Planned", journal: func(t *testing.T, j journal) {
			fromV2 := true
			require.NoError(t, j.writePlan(planFile{Version: firstPlanVersion, FromV2: &fromV2}))
		}},
		{name: "StepFinished", journal: func(t *testing.T, j journal) {
			require.NoError(t, j.writeStatus(statusFile{Phase: phaseMoving, Version: firstPlanVersion}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := v2Install(t.TempDir())
			m := New(cfg, &fakeServices{}, noLiveRuns)
			m.planMoves = lastPlan(nil)
			// The data held a run and a setting of v2 before an earlier
			// release migrated it.
			if tc.journal != nil {
				addRun(t, cfg)
				newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
				tc.journal(t, m.journal)
			}

			require.NoError(t, m.Run(context.Background()))

			assert.NoDirExists(t, m.journal.path(restorePointDirName))
		})
	}
}

// A start killed while it copied begins the copy again. One killed after
// the copy keeps it, although the data changed since.
func TestRunResumesRestorePoint(t *testing.T) {
	t.Parallel()

	t.Run("KilledWhileCopying", func(t *testing.T) {
		t.Parallel()
		cfg := v2Install(t.TempDir())
		addRun(t, cfg)
		newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
		secrets := filepath.Join(cfg.Paths.DataDir, "secrets")
		dir := filepath.Join(cfg.Paths.DataDir, dirName, restorePointDirName)
		// Part of a copy, and a copy whose removal stopped after restore.json.
		writeFile(t, filepath.Join(dir+copySuffix, "secrets", "partial.json"))
		writeFile(t, filepath.Join(dir, "profiles", "stale.json"))
		m := New(cfg, &fakeServices{}, noLiveRuns)
		m.planMoves = lastPlan(nil)

		require.NoError(t, m.Run(context.Background()))

		assert.Equal(t, filesOf(t, secrets), filesOf(t, filepath.Join(dir, "secrets")))
		assert.NoDirExists(t, filepath.Join(dir, "profiles"))
		assert.NoDirExists(t, dir+copySuffix)
		assert.FileExists(t, filepath.Join(dir, restoreFileName))
	})

	t.Run("KilledAfterCopy", func(t *testing.T) {
		t.Parallel()
		cfg := v2Install(t.TempDir())
		addRun(t, cfg)
		newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
		secrets := filepath.Join(cfg.Paths.DataDir, "secrets")
		saved := filesOf(t, secrets)
		logs := v2Dir(t, cfg.Paths.DataDir, "logs", "etl", "run.log")
		moves := []move{{From: logs, To: filepath.Join(cfg.Paths.DataDir, "namespaces", "default", "logs", "etl")}}
		first := New(cfg, &fakeServices{}, noLiveRuns)
		first.planMoves = lastPlan(moves)
		createdAt := time.Date(2027, 1, 10, 9, 12, 0, 0, time.UTC)
		first.now = func() time.Time { return createdAt }
		first.afterMove = func(int) error { return errKilled }
		require.ErrorIs(t, first.Run(context.Background()), errKilled)
		writeFile(t, filepath.Join(secrets, "changed.json"))

		resumed := New(cfg, &fakeServices{}, noLiveRuns)
		resumed.planMoves = refusePlan(t)
		require.NoError(t, resumed.Run(context.Background()))

		assert.Equal(t, createdAt, readRestoreFile(t, cfg).CreatedAt)
		dir := filepath.Join(cfg.Paths.DataDir, dirName, restorePointDirName)
		assert.Equal(t, saved, filesOf(t, filepath.Join(dir, "secrets")))
	})
}

// A copy that lacks room waits for it, in the phase of a move that does,
// and leaves the data as it is meanwhile. Its 30 days start once it is
// written.
func TestRunWaitsForSpaceToSaveRestorePoint(t *testing.T) {
	t.Parallel()
	cfg := v2Install(t.TempDir())
	addRun(t, cfg)
	newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
	m := New(cfg, &fakeServices{}, noLiveRuns)
	m.planMoves = lastPlan(nil)
	ticks := make(chan time.Time)
	m.pollTicks = func() (<-chan time.Time, func()) { return ticks, func() {} }
	var free atomic.Uint64
	free.Store(4)
	m.mover.freeSpace = func(string) (uint64, error) { return free.Load(), nil }
	// The clock moves on once there is room; it also renews the lock, so
	// by little.
	waited := time.Date(2027, 1, 10, 9, 12, 0, 0, time.UTC)
	m.now = func() time.Time {
		if free.Load() == 4 {
			return waited.Add(-time.Second)
		}
		return waited
	}

	done := runAsync(m)
	tickWaiting(t, ticks, done)

	progress := m.Progress()
	assert.Equal(t, phaseWaitingForSpace, progress.Phase)
	require.NotNil(t, progress.Space)
	assert.Equal(t, m.journal.dir, progress.Space.Path)
	_, planned, err := m.journal.readPlan()
	require.NoError(t, err)
	assert.False(t, planned, "the migration plans nothing while space is short")

	free.Store(1 << 30)
	require.NoError(t, tickUntilDone(ticks, done))
	dir := m.journal.path(restorePointDirName)
	assert.Equal(t, filesOf(t, filepath.Join(cfg.Paths.DataDir, "secrets")), filesOf(t, filepath.Join(dir, "secrets")))
	assert.Equal(t, waited, readRestoreFile(t, cfg).CreatedAt)
}

// Data that dagu migrate undo gives back to v2, or gave back, is left
// alone: Done and Run fail with what to do, and leave the data as it is.
// The message has the day of the undo when status.json has it.
func TestReturnedDataIsLeftAlone(t *testing.T) {
	t.Parallel()
	undone := func(on string) string {
		return "The data in %s went back to Dagu v2" + on + ", so this version leaves it alone.\n" +
			"Install the latest v2 release to use it. To update it to v3 again, run: dagu migrate redo"
	}
	for _, tc := range []struct {
		name     string
		phase    Phase
		undoneAt time.Time
		want     string
	}{
		{"Undoing", phaseUndoing, time.Time{}, "The data in %s is going back to Dagu v2, so this version leaves it alone.\n" +
			"To finish going back, run: dagu migrate undo"},
		{"Undone", phaseUndone, time.Date(2027, 1, 12, 15, 0, 0, 0, time.Local).UTC(), undone(" on 2027-01-12")},
		{"UndoneWithoutDate", phaseUndone, time.Time{}, undone("")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			cfg := v2Install(root)
			addRun(t, cfg)
			newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
			j := journal{dir: filepath.Join(cfg.Paths.DataDir, dirName)}
			require.NoError(t, j.writeStatus(statusFile{Phase: tc.phase, Version: planVersion, UndoneAt: tc.undoneAt}))
			before := filesOf(t, root)
			want := fmt.Sprintf(tc.want, cfg.Paths.DataDir)

			m := New(cfg, &fakeServices{}, noLiveRuns)
			m.planMoves = refusePlan(t)
			_, err := m.Done()
			require.EqualError(t, err, want)
			require.EqualError(t, m.Run(context.Background()), want)

			assert.Equal(t, before, filesOf(t, root))
		})
	}
}

// The copy stays for 30 days and goes at the first cleanup after them,
// restore.json first. An undo that runs or ran keeps it.
func TestRemoveExpiredRestorePoint(t *testing.T) {
	t.Parallel()
	createdAt := time.Date(2027, 1, 10, 9, 12, 0, 0, time.UTC)
	expired := createdAt.Add(restorePointLifetime)
	saved := func(t *testing.T) (*config.Config, string) {
		t.Helper()
		cfg := v2Install(t.TempDir())
		addRun(t, cfg)
		newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
		m := New(cfg, &fakeServices{}, noLiveRuns)
		m.planMoves = lastPlan(nil)
		m.now = func() time.Time { return createdAt }
		require.NoError(t, m.Run(context.Background()))
		return cfg, m.journal.path(restorePointDirName)
	}

	t.Run("Expires", func(t *testing.T) {
		t.Parallel()
		cfg, dir := saved(t)
		require.NoError(t, RemoveExpiredRestorePoint(context.Background(), cfg, expired.Add(-time.Second)))
		assert.FileExists(t, filepath.Join(dir, restoreFileName))
		require.NoError(t, RemoveExpiredRestorePoint(context.Background(), cfg, expired))
		assert.NoDirExists(t, dir)
		note, err := UndoNote(cfg)
		require.NoError(t, err)
		assert.Empty(t, note)
	})

	t.Run("RemovalStopped", func(t *testing.T) {
		t.Parallel()
		cfg, dir := saved(t)
		require.NoError(t, os.Remove(filepath.Join(dir, restoreFileName)))
		require.NoError(t, RemoveExpiredRestorePoint(context.Background(), cfg, createdAt))
		assert.NoDirExists(t, dir)
	})

	for _, phase := range []Phase{phaseUndoing, phaseUndone} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			cfg, dir := saved(t)
			j := journal{dir: filepath.Dir(dir)}
			require.NoError(t, j.writeStatus(statusFile{Phase: phase, Version: planVersion}))
			require.NoError(t, RemoveExpiredRestorePoint(context.Background(), cfg, expired))
			assert.FileExists(t, filepath.Join(dir, restoreFileName))
		})
	}

	t.Run("Locked", func(t *testing.T) {
		t.Parallel()
		cfg, dir := saved(t)
		lock := newLock(filepath.Dir(dir))
		require.NoError(t, lock.TryLock())
		t.Cleanup(func() { _ = lock.Unlock() })
		require.NoError(t, RemoveExpiredRestorePoint(context.Background(), cfg, expired))
		assert.FileExists(t, filepath.Join(dir, restoreFileName))
	})
}

const monitorStateFile = "monitor-state.json"

func readRestoreFile(t *testing.T, cfg *config.Config) restoreFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.Paths.DataDir, dirName, restorePointDirName, restoreFileName))
	require.NoError(t, err)
	var restore restoreFile
	require.NoError(t, json.Unmarshal(data, &restore))
	return restore
}

// filesOf returns the mode, modification time, and content of each entry
// below root, by its path relative to root.
func filesOf(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[rel] = info.Mode().String() + " " + info.ModTime().UTC().String()
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			files[rel] += " " + string(data)
		}
		return nil
	}))
	return files
}
