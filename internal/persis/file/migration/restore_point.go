// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
)

// Before its first change, the migration of a v2 install saves a copy of the
// settings that it rewrites, from which dagu migrate undo gives them back:
//
//	<data_dir>/migration/before-v3/
//	├── restore.json  each store and its copy, written last
//	└── secrets/ ...  the copies, with the permissions of the originals
//
// Without restore.json there is no copy. The copy holds the secrets,
// encrypted as in their store, so it goes after restorePointLifetime.
const (
	restorePointDirName  = "before-v3"
	restoreFileName      = "restore.json"
	restorePointLifetime = 30 * 24 * time.Hour
)

// The phases that dagu migrate undo writes to status.json: undoing while it
// gives the data back to v2, and undone once it has.
const (
	phaseUndoing Phase = "undoing"
	phaseUndone  Phase = "undone"
)

// restoredSettings are the settings of the default namespace that the
// migration rewrites, by the name of their copy. Each is the directory of a
// store or, where a directory also holds what was notified, which incidents
// are open, or server-wide records, the directory of one kind of record.
var restoredSettings = []struct{ copy, collection, prefix string }{
	{"secrets", persis.CollectionSecrets, ""},
	{"profiles", persis.CollectionProfiles, ""},
	{"notification-routes", persis.CollectionNotifications, "routes/"},
	{"dag-notification-routes", persis.CollectionNotifications, "dags/"},
	{"incident-policies", persis.CollectionIncidents, "policies/"},
	{"views", persis.CollectionViews, ""},
}

// restoreFile is what restore.json holds.
type restoreFile struct {
	CreatedAt time.Time      `json:"createdAt"`
	Stores    []restoreStore `json:"stores"`
}

// restoreStore is a store as v2 left it.
type restoreStore struct {
	// Path is where v2 keeps the store.
	Path string `json:"path"`
	// Copy is the path of the copy relative to before-v3/, or empty when
	// nothing was at Path.
	Copy string `json:"copy,omitempty"`
}

// restoreStores returns the stores of cfg that the copy holds, each with the
// name of its copy.
func restoreStores(cfg *config.Config) []restoreStore {
	var stores []restoreStore
	for _, s := range restoredSettings {
		if path := persisfile.V2RecordsDir(cfg, s.collection, s.prefix); path != "" {
			stores = append(stores, restoreStore{Path: path, Copy: s.copy})
		}
	}
	return stores
}

// saveRestorePoint saves the copy once, for an install that v2 left as it
// was: one that holds v2 state, and that no release with namespaces has
// migrated in part or in full, so that the copy is v2's. A copy saved
// before stays. It runs under the lock, after the waits and before the first
// change.
func (m *Migrator) saveRestorePoint(ctx context.Context, status statusFile, found bool, held func() error) error {
	dir := m.journal.path(restorePointDirName)
	if saved, err := exists(filepath.Join(dir, restoreFileName)); err != nil || saved {
		return err
	}
	if found && (status.Version > 0 || status.Phase == phaseDone) {
		return nil
	}
	if _, planned, err := m.journal.readPlan(); err != nil || planned {
		return err
	}
	// No plan has recorded the moves of v2's run directories yet.
	var runs planFile
	for _, dir := range m.runsDirs {
		runs.Moves = append(runs.Moves, move{From: dir})
	}
	if v2, err := m.heldV2State(ctx, runs, true, false); err != nil || !v2 {
		return err
	}
	return m.copySettings(ctx, dir, held)
}

// copySettings copies each store into a directory beside dir, writes
// restore.json last, and gives the directory dir's name. It first discards
// the part of a copy that a killed start left.
func (m *Migrator) copySettings(ctx context.Context, dir string, held func() error) error {
	staging := dir + copySuffix
	if err := discardStaging(staging, held); err != nil {
		return err
	}
	if err := fileutil.MkdirAll(staging, dirPerm); err != nil {
		return err
	}
	var restore restoreFile
	for _, store := range m.restored {
		// A copy holds what a link on the way leads to.
		source, err := realPath(store.Path)
		if errors.Is(err, fs.ErrNotExist) {
			restore.Stores = append(restore.Stores, restoreStore{Path: store.Path})
			continue
		}
		if err == nil {
			err = copyTree(ctx, source, filepath.Join(staging, store.Copy), held)
		}
		if err != nil {
			return fmt.Errorf("save a copy of %s in %s: %w", store.Path, staging, err)
		}
		restore.Stores = append(restore.Stores, store)
	}
	// copyTree syncs each file; the entries of each directory are synced
	// too, so that restore.json never outlasts a crash that a copy does not.
	err := filepath.WalkDir(staging, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.IsDir() {
			return err
		}
		return fileutil.SyncDir(path)
	})
	if err != nil {
		return err
	}
	if err := held(); err != nil {
		return err
	}
	restore.CreatedAt = m.now().UTC()
	if err := fileutil.WriteJSONAtomic(filepath.Join(staging, restoreFileName), restore, filePerm); err != nil {
		return err
	}
	if err := fileutil.Rename(staging, dir); err != nil {
		return err
	}
	return fileutil.SyncDir(m.journal.dir)
}

// returnedError refuses data that dagu migrate undo gives back to v2, or
// gave back.
type returnedError struct {
	dataDir string
	phase   Phase
	// undoneAt is when the undo finished, or zero when that is not known.
	undoneAt time.Time
}

func (e *returnedError) Error() string {
	if e.phase == phaseUndoing {
		return fmt.Sprintf("The data in %s is going back to Dagu v2, so this version leaves it alone.\n"+
			"To finish going back, run: dagu migrate undo", e.dataDir)
	}
	var on string
	if !e.undoneAt.IsZero() {
		on = " on " + e.undoneAt.Local().Format(time.DateOnly)
	}
	return fmt.Sprintf("The data in %s went back to Dagu v2%s, so this version leaves it alone.\n"+
		"Install the latest v2 release to use it. To update it to v3 again, run: dagu migrate redo", e.dataDir, on)
}

// WentBackToV2 reports whether err is the error of Done or Run for data that
// dagu migrate undo gave back to v2, which has the layout of v2 again.
func WentBackToV2(err error) bool {
	returned, ok := errors.AsType[*returnedError](err)
	return ok && returned.phase == phaseUndone
}

// refuseReturned returns a *returnedError when status shows that dagu
// migrate undo gives the data back to v2, or gave it back.
func (m *Migrator) refuseReturned(status statusFile) error {
	if status.Phase != phaseUndoing && status.Phase != phaseUndone {
		return nil
	}
	return &returnedError{dataDir: m.dataDir, phase: status.Phase, undoneAt: status.UndoneAt}
}

// UndoNote returns the sentence that says until when dagu migrate undo can
// give the data of cfg back to v2, or "" when the migration saved no copy
// for it or the copy is gone.
func UndoNote(cfg *config.Config) (string, error) {
	restore, found, err := readRestore(journal{dir: filepath.Join(cfg.Paths.DataDir, dirName)})
	if err != nil || !found {
		return "", err
	}
	return restore.undoNote(), nil
}

func (r restoreFile) undoNote() string {
	until := r.CreatedAt.Add(restorePointLifetime)
	return fmt.Sprintf("Until %s, dagu migrate undo gives the data back to Dagu v2.", until.Local().Format(time.DateOnly))
}

// logUndo logs until when dagu migrate undo can give the data back to v2,
// when the migration saved a copy for it.
func (m *Migrator) logUndo(ctx context.Context) {
	restore, found, err := readRestore(m.journal)
	if err != nil {
		logger.Warn(ctx, "Failed to read the copy for dagu migrate undo", tag.Error(err))
		return
	}
	if found {
		logger.Info(ctx, restore.undoNote())
	}
}

// RemoveExpiredRestorePoint removes the copy that the migration of cfg's
// data saved for dagu migrate undo, once it is older than 30 days at now,
// and the rest of a copy whose removal stopped. It removes restore.json
// first, so that a copy whose removal stops never looks whole. It does
// nothing while dagu migrate undo runs, or after it gave the data back.
func RemoveExpiredRestorePoint(ctx context.Context, cfg *config.Config, now time.Time) error {
	j := journal{dir: filepath.Join(cfg.Paths.DataDir, dirName)}
	dir := j.path(restorePointDirName)
	restore, found, err := readRestore(j)
	if err != nil {
		return err
	}
	if found && now.Before(restore.CreatedAt.Add(restorePointLifetime)) {
		return nil
	}
	if left, err := exists(dir); err != nil || !left {
		return err
	}
	// An undo holds the lock while it reads the copy.
	lock := dirlock.New(j.dir, &dirlock.LockOptions{
		StaleThreshold:   lockStaleThreshold,
		ObserveHeartbeat: true,
	})
	if err := lock.TryLock(); err != nil {
		if errors.Is(err, dirlock.ErrLockConflict) {
			return nil
		}
		return fmt.Errorf("take the migration lock: %w", err)
	}
	defer func() { _ = lock.Unlock() }()
	switch status, _, err := j.readStatus(); {
	case err != nil:
		return err
	case status.Phase == phaseUndoing || status.Phase == phaseUndone:
		return nil
	}
	if err := fileutil.Remove(filepath.Join(dir, restoreFileName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := fileutil.SyncDir(dir); err != nil {
		return err
	}
	if err := fileutil.RemoveAll(dir); err != nil {
		return err
	}
	if found {
		logger.Info(ctx, "Removed the copy of the v2 settings after 30 days; dagu migrate undo can no longer give the data back to Dagu v2",
			tag.Dir(dir))
	}
	return nil
}

func readRestore(j journal) (restoreFile, bool, error) {
	var restore restoreFile
	found, err := j.readJSON(filepath.Join(restorePointDirName, restoreFileName), &restore)
	return restore, found, err
}
