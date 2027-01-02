// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	procstore "github.com/dagucloud/dagu/v3/internal/persis/file/proc"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/proc"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
	"github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// update updates the install, which saves the copy of v2's settings first.
func update(t *testing.T, cfg *config.Config) {
	t.Helper()
	require.NoError(t, newStateMigrator(t, cfg).Run(context.Background()))
}

// contents maps each file below root, but the journal's, to what it holds.
func contents(t *testing.T, cfg *config.Config, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	journal := filepath.Join(cfg.Paths.DataDir, dirName)
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == journal {
			return filepath.SkipDir
		}
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(path) //nolint:gosec // a test file
			require.NoError(t, err)
			rel, _ := filepath.Rel(root, path)
			files[filepath.ToSlash(rel)] = string(data)
		}
		return nil
	}))
	return files
}

func namespaceID(t *testing.T, cfg *config.Config, name string) string {
	t.Helper()
	ns, err := namespaceregistry.New(cfg.Paths.DataDir).Get(context.Background(), name)
	require.NoError(t, err)
	return ns.ID
}

// updatedInstall returns a workspace install with a secret, scheduler state,
// and run directories that split, updated, and its files as v2 left them.
func updatedInstall(t *testing.T) (*workspaceInstall, map[string]string) {
	t.Helper()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	in.writeSplitRuns(t)
	newV2Settings(t, in.cfg).putSecret(t, "billing", "token", "v2")
	scheduler := store.NewSchedulerStateStore(persisfile.NewBackend(in.cfg.Paths).Collection(persis.CollectionSchedulerState))
	tick := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	require.NoError(t, scheduler.Save(ctx, &schedulerstate.State{LastTick: tick, DAGs: map[string]schedulerstate.DAGWatermark{
		"invoices": {LastScheduledTime: tick}, "cleanup": {LastScheduledTime: tick.Add(-time.Hour)},
	}}))
	require.NoError(t, scheduler.SaveCatchup(ctx, map[string][]time.Time{"invoices": {tick.Add(time.Hour)}}))
	v2 := contents(t, in.cfg, in.root)
	update(t, in.cfg)
	return in, v2
}

// An update and an undo with nothing between give each v2 file back as it
// was, and the copy goes once the data is back. The status records when the
// data went back, and a later undo keeps it. After a redo, the next update
// gives what the first gave, and an undo gives the v2 files back again.
func TestUndoGivesBackWhatTheUpdateMoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in, v2 := updatedInstall(t)
	updated := contents(t, in.cfg, in.root)
	updatedSnapshot := snapshot(t, in.root)

	undo := NewUndo(in.cfg, &fakeServices{})
	plan, err := undo.Plan(ctx)
	require.NoError(t, err)
	assert.Equal(t, 5, plan.Runs)
	assert.Zero(t, plan.RunsSince)
	assert.Empty(t, plan.Namespaces)
	assert.Equal(t, updatedSnapshot, snapshot(t, in.root), "a plan changes nothing")

	aside, err := undo.Run(ctx)
	require.NoError(t, err)
	assert.Equal(t, v2, contents(t, in.cfg, in.root))
	assert.NoDirExists(t, filepath.Join(in.cfg.Paths.DataDir, dirName, restorePointDirName))
	assert.DirExists(t, aside)
	statusFile := filepath.Join(in.cfg.Paths.DataDir, dirName, statusFileName)
	undone, err := os.ReadFile(statusFile)
	require.NoError(t, err)
	var status undoStatus
	require.NoError(t, json.Unmarshal(undone, &status))
	assert.Equal(t, phaseUndone, status.Phase)
	assert.False(t, status.UndoneAt.IsZero())
	_, err = NewUndo(in.cfg, &fakeServices{}).Run(ctx)
	require.NoError(t, err)
	again, err := os.ReadFile(statusFile)
	require.NoError(t, err)
	assert.Equal(t, string(undone), string(again))

	require.NoError(t, NewUndo(in.cfg, nil).Redo(ctx))
	update(t, in.cfg)
	updatedAgain := contents(t, in.cfg, in.root)
	// Only the IDs of the namespaces, which each registration draws anew,
	// differ.
	for _, files := range []map[string]string{updated, updatedAgain} {
		for path := range files {
			if strings.HasSuffix(path, "/"+recordFile) || strings.HasSuffix(path, "/"+registryFile) {
				delete(files, path)
			}
		}
	}
	assert.Equal(t, updated, updatedAgain)

	// The update saved a new copy, so the data goes back once more. An hour
	// on, the second undo has a folder for what has no place of its own.
	second := NewUndo(in.cfg, &fakeServices{})
	second.m.now = func() time.Time { return time.Now().Add(time.Hour) }
	_, err = second.Run(ctx)
	require.NoError(t, err)
	assert.Equal(t, v2, contents(t, in.cfg, in.root))
}

// An undo killed at any of its moves gives each v2 file back as it was when
// it runs again.
func TestUndoKilledAtAMoveFinishesWhenRunAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// countMoves counts the moves of undo, and fails the one numbered stop.
	countMoves := func(undo *Undo, moves *int, stop int) {
		same := undo.m.mover.sameFileSystem
		undo.m.mover.sameFileSystem = func(a, b string) (bool, error) {
			if *moves++; *moves == stop {
				return false, errKilled
			}
			return same(a, b)
		}
	}
	in, _ := updatedInstall(t)
	undo := NewUndo(in.cfg, &fakeServices{})
	moves := 0
	countMoves(undo, &moves, 0)
	_, err := undo.Run(ctx)
	require.NoError(t, err)
	require.Greater(t, moves, 2)

	for stop := 1; stop <= moves; stop++ {
		in, v2 := updatedInstall(t)
		undo := NewUndo(in.cfg, &fakeServices{})
		made := 0
		countMoves(undo, &made, stop)
		_, err := undo.Run(ctx)
		require.ErrorIs(t, err, errKilled, "killed at move %d", stop)

		_, err = NewUndo(in.cfg, &fakeServices{}).Run(ctx)
		require.NoError(t, err, "killed at move %d", stop)
		assert.Equal(t, v2, contents(t, in.cfg, in.root), "killed at move %d", stop)
	}
}

// A process killed while it holds the migration lock leaves the lock behind.
// Run again, an undo or a redo waits until the lock is stale, takes it over,
// and finishes.
func TestUndoTakesOverAStaleLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in, v2 := updatedInstall(t)
	killed := NewUndo(in.cfg, &fakeServices{})
	killed.m.mover.sameFileSystem = func(string, string) (bool, error) { return false, errKilled }
	_, err := killed.Run(ctx)
	require.ErrorIs(t, err, errKilled)
	// Unlike the error that stands in for it, a kill leaves the lock behind.
	leaveLock := func() { require.NoError(t, New(in.cfg, nil, Runs{}).lock.TryLock()) }
	leaveLock()

	undo, ticks := newTestUndo(in.cfg, time.Millisecond)
	done := runUndo(ctx, undo)
	tickWaiting(t, ticks, done)
	require.NoError(t, tickUntilDone(ticks, done))
	assert.Equal(t, v2, contents(t, in.cfg, in.root))

	leaveLock()
	redo, ticks := newTestUndo(in.cfg, time.Millisecond)
	redone := make(chan error, 1)
	go func() { redone <- redo.Redo(ctx) }()
	tickWaiting(t, ticks, redone)
	require.NoError(t, tickUntilDone(ticks, redone))
	_, err = New(in.cfg, nil, Runs{}).Done()
	require.NoError(t, err, "the next start updates the data again")
}

// While a live process holds the migration lock, an undo waits and says so.
// A stop ends the wait. So do lockWait and the holder freeing the lock, as
// that process may have changed the data since the plan, after which the
// undo fails as it did without a wait. None of them changes the data.
func TestUndoWaitsForAHeldLock(t *testing.T) {
	t.Parallel()
	in, _ := updatedInstall(t)
	holder := New(in.cfg, nil, Runs{})
	require.NoError(t, holder.lock.TryLock())
	before := contents(t, in.cfg, in.root)
	held := "another Dagu process changes the data in " + in.cfg.Paths.DataDir + "; try again once it is done"

	ctx, stop := context.WithCancel(context.Background())
	stopped, ticks := newTestUndo(in.cfg, lockStaleThreshold)
	done := runUndo(ctx, stopped)
	tickWaiting(t, ticks, done)
	assert.Equal(t, Progress{Phase: phaseWaitingForLock}, stopped.Progress())
	stop()
	require.ErrorIs(t, <-done, context.Canceled)

	timedOut, ticks := newTestUndo(in.cfg, lockStaleThreshold)
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	timedOut.m.now = func() time.Time { return time.Unix(0, clock.Load()) }
	done = runUndo(context.Background(), timedOut)
	tickWaiting(t, ticks, done)
	clock.Add(int64(lockWait))
	require.EqualError(t, tickUntilDone(ticks, done), held)

	freed, ticks := newTestUndo(in.cfg, lockStaleThreshold)
	done = runUndo(context.Background(), freed)
	tickWaiting(t, ticks, done)
	require.NoError(t, holder.lock.Unlock())
	require.EqualError(t, tickUntilDone(ticks, done), held)
	assert.Equal(t, before, contents(t, in.cfg, in.root))
}

// newTestUndo returns the Undo of cfg in a new process, which judges the
// migration lock stale once it has watched it go unrenewed for stale, and
// whose waits for the lock go on at each tick it returns.
func newTestUndo(cfg *config.Config, stale time.Duration) (*Undo, chan time.Time) {
	undo := NewUndo(cfg, &fakeServices{})
	undo.m.lock = undo.m.newLock(stale)
	ticks := make(chan time.Time)
	undo.m.pollTicks = func() (<-chan time.Time, func()) { return ticks, func() {} }
	return undo, ticks
}

// runUndo runs undo in the background, and returns its error once Run
// returns.
func runUndo(ctx context.Context, undo *Undo) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := undo.Run(ctx)
		done <- err
	}()
	return done
}

// A copy to another file system belongs to its source alone: a second source
// of the same destination joins it, and is not taken for copied.
func TestUndoCopiesEachSourceOfADestination(t *testing.T) {
	t.Parallel()
	in := newWorkspaceInstall(t)
	update(t, in.cfg)
	state := filepath.Join(in.cfg.Paths.DataDir, statesDir)
	writeFile(t, filepath.Join(state, "default/logs/deploy/dag-run_1/run.log"))
	writeFile(t, filepath.Join(state, "con-2/logs/deploy/dag-run_2/run.log"))

	undo := NewUndo(in.cfg, &fakeServices{})
	undo.m.mover.sameFileSystem = func(string, string) (bool, error) { return false, nil }
	_, err := undo.Run(context.Background())
	require.NoError(t, err)
	for _, run := range []string{"dag-run_1", "dag-run_2"} {
		assert.FileExists(t, filepath.Join(in.cfg.Paths.LogDir, "deploy", run, "run.log"))
	}
}

// An update stopped between any two of its moves leaves data that v2
// cannot use; the undo gives back each v2 file as it was, the runs of a
// split directory included.
func TestUndoGivesBackWhatAStoppedUpdateMoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	counted := newWorkspaceInstall(t)
	counted.writeSplitRuns(t)
	m := newStateMigrator(t, counted.cfg)
	moves := 0
	m.afterMove = func(int) error { moves++; return nil }
	require.NoError(t, m.Run(ctx))
	require.Greater(t, moves, 2)

	for stop := 1; stop < moves; stop++ {
		in := newWorkspaceInstall(t)
		in.writeSplitRuns(t)
		v2 := contents(t, in.cfg, in.root)
		m := newStateMigrator(t, in.cfg)
		made := 0
		m.afterMove = func(int) error {
			if made++; made == stop {
				return errKilled
			}
			return nil
		}
		require.ErrorIs(t, m.Run(ctx), errKilled)

		_, err := NewUndo(in.cfg, &fakeServices{}).Run(ctx)
		require.NoError(t, err, "stopped after move %d", stop)
		assert.Equal(t, v2, contents(t, in.cfg, in.root), "stopped after move %d", stop)
	}
}

// What v3 made goes back where v2 has a place for it: a run of a DAG of a
// namespace made from a workspace joins the runs of a DAG of the same name
// in another one. A namespace created since, and what v2 holds already in
// its place, go aside under the path they had. The plan names a secret whose
// value changed since, not one that a run only read.
func TestUndoJoinsWhatV3Made(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	v2Secrets := newV2Settings(t, in.cfg)
	rotated := v2Secrets.putSecret(t, "billing", "token", "v2")
	read := v2Secrets.putSecret(t, "billing", "key", "v2")
	update(t, in.cfg)
	data := in.cfg.Paths.DataDir
	billing, err := persisfile.NamespaceStorePaths(in.cfg, "billing")
	require.NoError(t, err)
	enc, err := persisfile.NewServerStores(in.cfg).Encryptor()
	require.NoError(t, err)
	secrets, err := store.NewSecretStore(persisfile.NewNamespaceBackend(billing).Collection(persis.CollectionSecrets), enc)
	require.NoError(t, err)
	_, err = secrets.WriteValue(ctx, rotated, secret.WriteValueInput{Value: "v3"})
	require.NoError(t, err)
	_, _, err = secrets.ResolveValue(ctx, read)
	require.NoError(t, err)
	state := filepath.Join(data, statesDir)
	since := "dag-run_" + time.Now().Add(time.Hour).UTC().Format(runTimeLayout) + "_r9"
	writeFile(t, filepath.Join(state, "default/runs/deploy/dag-runs/2026/01/03", since, "status.jsonl"))
	_, err = namespaceregistry.New(data).Create(ctx, namespace.CreateInput{Name: "mobile"})
	require.NoError(t, err)
	writeFile(t, filepath.Join(state, "mobile/runs/app/dag-runs/2026/01/03/dag-run_6/status.jsonl"))
	// v2 started on the updated data, and keeps settings of invoices.
	require.NoError(t, os.MkdirAll(filepath.Join(data, "dag-settings"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(data, "dag-settings/invoices.json"), []byte("v2's"), 0o600))

	undo := NewUndo(in.cfg, &fakeServices{})
	plan, err := undo.Plan(ctx)
	require.NoError(t, err)
	assert.Equal(t, 4, plan.Runs)
	assert.Equal(t, 1, plan.RunsSince)
	assert.Equal(t, []AsideNamespace{{Name: "mobile", Runs: 1}}, plan.Namespaces)
	assert.Equal(t, []string{"billing/token"}, plan.Secrets)
	aside, err := undo.Run(ctx)
	require.NoError(t, err)

	runs := filepath.Join(data, "dag-runs/deploy/dag-runs/2026/01")
	assert.FileExists(t, filepath.Join(runs, "02/dag-run_4/status.jsonl"))
	assert.FileExists(t, filepath.Join(runs, "03", since, "status.jsonl"))
	got, err := os.ReadFile(filepath.Join(data, "dag-settings/invoices.json"))
	require.NoError(t, err)
	assert.Equal(t, "v2's", string(got))
	// A volume such as C: goes aside without its colon.
	asideState := filepath.Join(aside, strings.ReplaceAll(state, ":", ""))
	assert.FileExists(t, filepath.Join(asideState, "billing/state/dag-settings/invoices.json"))
	assert.FileExists(t, filepath.Join(asideState, "mobile/runs/app/dag-runs/2026/01/03/dag-run_6/status.jsonl"))
	assert.NoDirExists(t, state)
	assert.NoFileExists(t, filepath.Join(data, registryFile))
}

// Each account gets, in each workspace, the role it has in the namespace
// made from it. An account that has no role in the default namespace goes
// disabled, since v2 shows every account the DAGs without a workspace. One
// deleted since stays deleted. A service account left with no workspace is
// written as v2 reads it, which v3 does not accept from a caller.
func TestUndoGivesAccountsTheirCurrentRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	users, err := persisfile.NewServerStores(in.cfg).UserStore()
	require.NoError(t, err)
	lowered := auth.NewUser("lowered", "hash", auth.RoleViewer)
	lowered.WorkspaceAccess = &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "billing", Role: auth.RoleOperator}}}
	admin := auth.NewUser("admin", "hash", auth.RoleAdmin)
	deleted := auth.NewUser("deleted", "hash", auth.RoleViewer)
	deleted.WorkspaceAccess = lowered.WorkspaceAccess
	for _, user := range []*auth.User{lowered, admin, deleted} {
		require.NoError(t, users.Create(ctx, user))
	}
	update(t, in.cfg)
	require.NoError(t, users.Delete(ctx, deleted.ID))

	mobile, err := namespaceregistry.New(in.cfg.Paths.DataDir).Create(ctx, namespace.CreateInput{Name: "mobile"})
	require.NoError(t, err)
	got, err := users.GetByID(ctx, lowered.ID)
	require.NoError(t, err)
	for i := range got.NamespaceGrants {
		if got.NamespaceGrants[i].NamespaceID == namespaceID(t, in.cfg, "billing") {
			got.NamespaceGrants[i].Role = auth.RoleViewer
		}
	}
	require.NoError(t, users.Update(ctx, got))
	newcomer := auth.NewUser("newcomer", "hash", auth.RoleViewer)
	newcomer.WorkspaceAccess = &auth.WorkspaceAccess{}
	newcomer.NamespaceGrants = []auth.NamespaceGrant{{NamespaceID: mobile.ID, Role: auth.RoleDeveloper}}
	require.NoError(t, users.Create(ctx, newcomer))
	accounts := persisfile.NewServerStores(in.cfg).ServiceAccountStore()
	defaultOnly := &auth.ServiceAccount{
		ID: "sa-default", Name: "default-only", Role: auth.RoleViewer, WorkspaceAccess: &auth.WorkspaceAccess{},
		NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: namespaceID(t, in.cfg, namespace.DefaultName), Role: auth.RoleOperator}},
	}
	mobileOnly := &auth.ServiceAccount{
		ID: "sa-mobile", Name: "mobile-only", Role: auth.RoleViewer, WorkspaceAccess: &auth.WorkspaceAccess{},
		NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: mobile.ID, Role: auth.RoleOperator}},
	}
	for _, account := range []*auth.ServiceAccount{defaultOnly, mobileOnly} {
		require.NoError(t, accounts.Create(ctx, account))
	}

	undo := NewUndo(in.cfg, &fakeServices{})
	plan, err := undo.Plan(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"user newcomer", "service account mobile-only"}, plan.Disabled)
	_, err = undo.Run(ctx)
	require.NoError(t, err)

	got, err = users.GetByID(ctx, lowered.ID)
	require.NoError(t, err)
	assert.Equal(t, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{{Workspace: "billing", Role: auth.RoleViewer}}}, got.WorkspaceAccess)
	assert.Empty(t, got.NamespaceGrants)
	assert.False(t, got.IsDisabled)
	got, err = users.GetByID(ctx, newcomer.ID)
	require.NoError(t, err)
	assert.True(t, got.IsDisabled)
	assert.Empty(t, got.NamespaceGrants)
	got, err = users.GetByID(ctx, admin.ID)
	require.NoError(t, err)
	assert.True(t, auth.NormalizeWorkspaceAccess(got.WorkspaceAccess).All)
	assert.False(t, got.IsDisabled)
	_, err = users.GetByID(ctx, deleted.ID)
	assert.ErrorIs(t, err, auth.ErrUserNotFound)
	for _, want := range []struct {
		id       string
		disabled bool
	}{{defaultOnly.ID, false}, {mobileOnly.ID, true}} {
		account, err := accounts.GetByID(ctx, want.id)
		require.NoError(t, err)
		assert.False(t, auth.NormalizeWorkspaceAccess(account.WorkspaceAccess).All, account.Name)
		assert.Empty(t, account.NamespaceGrants, account.Name)
		assert.Equal(t, want.disabled, account.Disabled, account.Name)
	}
}

// v2's scheduler goes on from the latest tick and watermark of any
// namespace, with the catch-up slots saved beside that watermark, so it runs
// no slot again that v3 ran. A run that still waits in a server-wide queue
// goes back to v2's queue as v2 wrote it; one of a namespace created since
// does not.
func TestUndoGivesBackSchedulerStateAndQueuedRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	update(t, in.cfg)
	billing, err := persisfile.NamespaceStorePaths(in.cfg, "billing")
	require.NoError(t, err)
	tick := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	slot := tick.Add(time.Hour)
	ran := schedulerstate.DAGWatermark{LastScheduledTime: tick}
	billingState := schedulerStateStore(billing)
	require.NoError(t, billingState.Save(ctx, &schedulerstate.State{LastTick: tick, DAGs: map[string]schedulerstate.DAGWatermark{"invoices": ran}}))
	require.NoError(t, billingState.SaveCatchup(ctx, map[string][]time.Time{"invoices": {slot}}))

	mobile, err := namespaceregistry.New(in.cfg.Paths.DataDir).Create(ctx, namespace.CreateInput{Name: "mobile"})
	require.NoError(t, err)
	server := persisfile.NewCollection(persisfile.SharedQueueDir(in.cfg.Paths))
	queued := time.Date(2027, 1, 10, 8, 0, 0, 0, time.UTC)
	for id, ns := range map[string]string{
		"item_low_20270110_080000_000000000Z_r1": namespaceID(t, in.cfg, "billing"),
		"item_low_20270110_080000_000000000Z_r2": mobile.ID,
	} {
		data, err := json.Marshal(map[string]any{
			"fileName": id + ".json", "dagRun": ir.DAGRunRef{Name: "invoices", ID: id[len(id)-2:]},
			"queuedAt": queued, "namespace": ns, "origin": "/" + id,
		})
		require.NoError(t, err)
		require.NoError(t, server.Create(ctx, &persis.Record{ID: "shared/" + id, Data: data, CreatedAt: queued, UpdatedAt: queued}))
	}

	_, err = NewUndo(in.cfg, &fakeServices{}).Run(ctx)
	require.NoError(t, err)

	v2 := store.NewSchedulerStateStore(persisfile.NewBackend(in.cfg.Paths).Collection(persis.CollectionSchedulerState))
	state, err := v2.Load(ctx)
	require.NoError(t, err)
	assert.Equal(t, tick, state.LastTick.UTC())
	assert.Equal(t, tick, state.DAGs["invoices"].LastScheduledTime.UTC())
	slots, err := v2.LoadCatchup(ctx)
	require.NoError(t, err)
	require.Len(t, slots["invoices"], 1)
	assert.Equal(t, slot, slots["invoices"][0].UTC())

	queue := filepath.Join(in.cfg.Paths.QueueDir, "shared")
	got, err := os.ReadFile(filepath.Join(queue, "item_low_20270110_080000_000000000Z_r1.json"))
	require.NoError(t, err)
	want, err := json.Marshal(v2QueueItem{
		FileName: "item_low_20270110_080000_000000000Z_r1.json", DAGRun: ir.DAGRunRef{Name: "invoices", ID: "r1"}, QueuedAt: queued,
	})
	require.NoError(t, err)
	assert.JSONEq(t, string(want), string(got))
	assert.NoFileExists(t, filepath.Join(queue, "item_low_20270110_080000_000000000Z_r2.json"))
}

// A connection that v3 makes names its namespace. Back in v2 it names the
// workspace that v2 finds it under: the global one for the default
// namespace, and the workspace that a renamed namespace was made from.
func TestUndoGivesConnectionsTheirWorkspace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	in := newWorkspaceInstall(t)
	update(t, in.cfg)
	owners := []struct{ namespace, workspace string }{{namespace.DefaultName, secret.GlobalWorkspace}, {"con-2", "con"}}
	connections := func(namespace, workspace string) persisfile.V2StateDir {
		paths, err := persisfile.NamespaceStorePaths(in.cfg, namespace)
		require.NoError(t, err)
		return persisfile.WorkspaceConnectionDirs(in.cfg, workspace, paths)[0]
	}
	for _, o := range owners {
		data, err := json.Marshal(map[string]string{"id": "c-" + o.namespace, "workspace": o.namespace, "name": "mail"})
		require.NoError(t, err)
		require.NoError(t, persisfile.NewCollection(connections(o.namespace, o.workspace).Dir).Create(ctx, &persis.Record{ID: "mail", Data: data}))
	}

	_, err := NewUndo(in.cfg, &fakeServices{}).Run(ctx)
	require.NoError(t, err)
	for _, o := range owners {
		rec, err := persisfile.NewCollection(connections(o.namespace, o.workspace).V2).Get(ctx, "mail")
		require.NoError(t, err)
		var got struct{ ID, Workspace string }
		require.NoError(t, json.Unmarshal(rec.Data, &got))
		assert.Equal(t, "c-"+o.namespace, got.ID)
		assert.Equal(t, o.workspace, got.Workspace)
	}
}

// Nothing changes while the data cannot go back: without the copy of v2's
// settings, while a scheduler is live, and while a run of v3 or of v2 is.
func TestUndoRefusesAndChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	noCopy := newWorkspaceInstall(t)
	update(t, noCopy.cfg)
	require.NoError(t, os.RemoveAll(filepath.Join(noCopy.cfg.Paths.DataDir, dirName, restorePointDirName)))

	active := newWorkspaceInstall(t)
	update(t, active.cfg)
	services := &fakeServices{}
	services.set(serviceregistry.ServiceNameScheduler, serviceregistry.HostInfo{ID: "s1", Host: "box"})

	running := newWorkspaceInstall(t)
	update(t, running.cfg)
	billing, err := running.cfg.NamespacePaths("billing")
	require.NoError(t, err)
	for _, run := range []struct{ procDir, name, id string }{
		{billing.ProcDir, "invoices", "r1"}, {running.cfg.Paths.ProcDir, "cleanup", "r2"},
	} {
		// One heartbeat, so the run's files stay as they are.
		handle, err := procstore.New(run.procDir, procstore.WithHeartbeatInterval(time.Hour)).Acquire(ctx, run.name, proc.ProcMeta{
			StartedAt: time.Now().Unix(), Name: run.name, DAGRunID: run.id, AttemptID: "a1", RootName: run.name, RootDAGRunID: run.id,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = handle.Stop(ctx) })
	}

	for _, tc := range []struct {
		in       *workspaceInstall
		services *fakeServices
		want     string
	}{
		{noCopy, &fakeServices{}, "is gone"},
		{active, services, "scheduler s1 on box"},
		{running, &fakeServices{}, "run invoices:r1"},
		{running, &fakeServices{}, "run cleanup:r2"},
	} {
		before := snapshot(t, tc.in.root)
		_, err := NewUndo(tc.in.cfg, tc.services).Run(ctx)
		require.ErrorContains(t, err, tc.want)
		after := snapshot(t, tc.in.root)
		// Taking the lock changes only the journal's folder.
		for _, files := range []map[string]fileState{before, after} {
			for path := range files {
				if strings.HasPrefix(path, filepath.Join(tc.in.cfg.Paths.DataDir, dirName)) {
					delete(files, path)
				}
			}
		}
		assert.Equal(t, before, after)
	}
}
