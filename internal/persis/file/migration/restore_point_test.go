// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/incident"
	"github.com/dagucloud/dagu/v3/internal/notification"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/view"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The first start of a v2 install copies, before it changes anything, each
// store of settings that it rewrites, as v2 left it, and lists a store that
// does not exist without a copy.
func TestRunSavesRestorePoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2 := newV2Settings(t, in.cfg)
	v2.putSecret(t, "", "db/pass", "pass")
	require.NoError(t, v2.notifications.SaveRouteSet(ctx, &notification.RouteSet{
		ID: "b", Scope: notification.RouteScopeWorkspace, Workspace: "billing", Enabled: true,
		Routes: []notification.Route{{ID: "r", ChannelID: "email", Enabled: true}},
	}))
	invoices, err := notification.NewSettings("invoices", "")
	require.NoError(t, err)
	require.NoError(t, v2.notifications.Save(ctx, invoices))
	require.NoError(t, v2.incidents.SavePolicySet(ctx, &incident.PolicySet{
		ID: "d", Scope: incident.PolicyScopeDAG, DAGName: "invoices", Enabled: true, InheritParent: true,
	}))
	views := store.NewViewStore(persisfile.NewBackend(in.cfg.Paths).Collection(persis.CollectionViews))
	billingRuns := &view.View{ID: "billing-runs", Name: "Billing runs", Type: view.TypeRun, Workspace: "billing"}
	billingRuns.Normalize()
	require.NoError(t, views.Create(ctx, billingRuns))
	data := in.cfg.Paths.DataDir
	require.NoError(t, os.Chmod(filepath.Join(data, "secrets"), 0o700))
	stores := []restoreStore{
		{Path: filepath.Join(data, "secrets"), Copy: "secrets"},
		{Path: filepath.Join(data, "profiles")},
		{Path: filepath.Join(data, "notifications", "routes"), Copy: "notification-routes"},
		{Path: filepath.Join(data, "notifications", "dags"), Copy: "dag-notification-routes"},
		{Path: filepath.Join(data, "incidents", "policies"), Copy: "incident-policies"},
		{Path: filepath.Join(data, "views"), Copy: "views"},
	}
	v2Files := make(map[string]map[string]string)
	for _, s := range stores {
		if s.Copy != "" {
			v2Files[s.Copy] = filesOf(t, s.Path)
		}
	}

	m := newStateMigrator(t, in.cfg)
	createdAt := time.Date(2027, 1, 10, 9, 12, 0, 0, time.UTC)
	m.now = func() time.Time { return createdAt }
	require.NoError(t, m.Run(ctx))

	assert.Equal(t, restoreFile{CreatedAt: createdAt, Stores: stores}, readRestoreFile(t, in.cfg))
	for name, files := range v2Files {
		assert.Equal(t, files, filesOf(t, filepath.Join(m.journal.path(restorePointDirName), name)), name)
	}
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
			if tc.journal != nil {
				// The data held a run of v2 before an earlier release
				// migrated it.
				addRun(t, cfg)
				tc.journal(t, m.journal)
			}

			require.NoError(t, m.Run(context.Background()))

			assert.NoDirExists(t, m.journal.path(restorePointDirName))
		})
	}
}

// A start killed while it copied leaves part of a copy, which the next start
// discards. One killed after the copy leaves the copy, which the next start
// keeps.
func TestRunResumesRestorePoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	addRun(t, cfg)
	newV2Settings(t, cfg).putSecret(t, "", "db/pass", "pass")
	dir := filepath.Join(cfg.Paths.DataDir, dirName, restorePointDirName)
	writeFile(t, filepath.Join(dir+copySuffix, "secrets", "partial.json"))
	first := New(cfg, &fakeServices{}, noLiveRuns)
	first.planMoves = func(context.Context, int) ([]move, error) { return nil, errKilled }
	require.ErrorIs(t, first.Run(ctx), errKilled)
	saved := filesOf(t, dir)
	assert.Equal(t, filesOf(t, filepath.Join(cfg.Paths.DataDir, "secrets")), filesOf(t, filepath.Join(dir, "secrets")))

	resumed := New(cfg, &fakeServices{}, noLiveRuns)
	resumed.planMoves = lastPlan(nil)
	require.NoError(t, resumed.Run(ctx))

	assert.Equal(t, saved, filesOf(t, dir))
	assert.NoDirExists(t, dir+copySuffix)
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

// The copy stays for 30 days and goes at the first cleanup after them. A
// removal that stopped after restore.json is finished at the next cleanup.
func TestRemoveExpiredRestorePoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := v2Install(t.TempDir())
	addRun(t, cfg)
	m := New(cfg, &fakeServices{}, noLiveRuns)
	m.planMoves = lastPlan(nil)
	createdAt := time.Date(2027, 1, 10, 9, 12, 0, 0, time.UTC)
	m.now = func() time.Time { return createdAt }
	require.NoError(t, m.Run(ctx))
	dir := m.journal.path(restorePointDirName)
	expired := createdAt.Add(restorePointLifetime)

	require.NoError(t, RemoveExpiredRestorePoint(ctx, cfg, expired.Add(-time.Second)))
	assert.FileExists(t, filepath.Join(dir, restoreFileName))
	require.NoError(t, RemoveExpiredRestorePoint(ctx, cfg, expired))
	assert.NoDirExists(t, dir)

	writeFile(t, filepath.Join(dir, "secrets", "left.json"))
	require.NoError(t, RemoveExpiredRestorePoint(ctx, cfg, createdAt))
	assert.NoDirExists(t, dir)
}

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
		// The entry's own times lag behind on Windows.
		info, err := os.Lstat(path)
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
