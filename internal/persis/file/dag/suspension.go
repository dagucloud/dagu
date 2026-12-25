// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dag/dagindex"
	"github.com/gofrs/flock"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const (
	flagPermission       os.FileMode = 0o750
	suspendFlagExtension             = ".suspend"
	suspendLockFile                  = ".suspend.lock"
	suspendLockRetry                 = 25 * time.Millisecond
)

// suspendFlag is what a suspend flag holds: when the suspension began. A
// flag written before flags held it is empty. A DAG is suspended while its
// flag exists, whatever the flag holds.
type suspendFlag struct {
	Since time.Time `json:"since"`
}

func (store *Store) SetSuspended(ctx context.Context, id string, suspended bool) error {
	return store.withSuspendFlagsLock(ctx, func() error {
		defer store.invalidateIndex()
		flag := fileName(id)
		target := filepath.Join(store.flagsBaseDir, flag)
		legacyDir, err := store.legacySuspendFlagsDir()
		if err != nil {
			return err
		}
		if suspended {
			// A legacy flag about to be removed began the suspension.
			since := time.Now()
			if legacyDir != "" {
				if info, err := fileutil.Stat(filepath.Join(legacyDir, flag)); err == nil {
					since = info.ModTime()
				}
			}
			if err := writeSuspendFlag(target, since); err != nil {
				return err
			}
		}
		if legacyDir != "" {
			if err := removeSuspendFlag(filepath.Join(legacyDir, flag)); err != nil {
				return err
			}
		}
		if !suspended {
			return removeSuspendFlag(target)
		}
		return nil
	})
}

// CarrySuspension suspends the DAG newID since the same time when the DAG
// oldID is suspended. It resumes no DAG. The flag of oldID stays, as after a
// delete: it holds back the runs queued or retried under that name.
func (store *Store) CarrySuspension(ctx context.Context, oldID, newID string) error {
	// Without a flag to carry, the flags directory is not created.
	if suspended, err := store.IsSuspended(ctx, oldID); err != nil || !suspended {
		return err
	}
	return store.withSuspendFlagsLock(ctx, func() error {
		since, suspended, err := store.SuspendedSince(ctx, oldID)
		if err != nil || !suspended {
			return err
		}
		defer store.invalidateIndex()
		return writeSuspendFlag(filepath.Join(store.flagsBaseDir, fileName(newID)), since)
	})
}

// withSuspensionOf runs rename, which gives the file of the DAG oldID the name
// newID that no DAG has, after newID got the suspension of oldID. When rename
// fails, newID gets back the flag that an earlier DAG left, or none.
func (store *Store) withSuspensionOf(ctx context.Context, oldID, newID string, rename func() error) error {
	if fileName(oldID) == fileName(newID) {
		return rename()
	}
	since, suspended, err := store.SuspendedSince(ctx, oldID)
	if err != nil {
		return err
	}
	leftSince, left, err := store.SuspendedSince(ctx, newID)
	if err != nil {
		return err
	}
	if !suspended && !left {
		return rename()
	}
	if err = store.replaceSuspension(ctx, newID, since, suspended); err == nil {
		err = rename()
	}
	if err != nil {
		// Also when the caller gave up on the rename.
		return errors.Join(err, store.replaceSuspension(context.WithoutCancel(ctx), newID, leftSince, left))
	}
	return nil
}

// replaceSuspension makes the DAG id suspended since the time since, or
// active, whatever it was.
func (store *Store) replaceSuspension(ctx context.Context, id string, since time.Time, suspended bool) error {
	err := store.SetSuspended(ctx, id, false)
	if err == nil && suspended {
		err = store.withSuspendFlagsLock(ctx, func() error {
			defer store.invalidateIndex()
			return writeSuspendFlag(filepath.Join(store.flagsBaseDir, fileName(id)), since)
		})
	}
	if err != nil {
		return fmt.Errorf("failed to set the suspension of DAG %s: %w", id, err)
	}
	return nil
}

func (store *Store) IsSuspended(_ context.Context, id string) (bool, error) {
	for _, dir := range store.suspendFlagsDirs() {
		_, err := os.Stat(filepath.Join(dir, fileName(id)))
		if err == nil {
			return true, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		if _, err := suspendFlagsDirExists(dir); err != nil {
			return false, err
		}
	}
	return false, nil
}

// SuspendedSince reports when the suspension of a DAG began, as its flag
// holds it, or when an empty flag was written.
func (store *Store) SuspendedSince(_ context.Context, id string) (time.Time, bool, error) {
	for _, dir := range store.suspendFlagsDirs() {
		path := filepath.Join(dir, fileName(id))
		data, err := fileutil.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return time.Time{}, false, err
		}
		var flag suspendFlag
		if json.Unmarshal(data, &flag) == nil && !flag.Since.IsZero() {
			return flag.Since, true, nil
		}
		info, err := fileutil.Stat(path)
		if err != nil {
			return time.Time{}, false, err
		}
		return info.ModTime(), true, nil
	}
	return time.Time{}, false, nil
}

// writeSuspendFlag writes a flag that holds since, in one atomic write,
// unless a flag is in place, whose time stays.
func writeSuspendFlag(path string, since time.Time) error {
	if _, err := fileutil.Stat(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fileutil.WriteFileAtomic(path, suspendFlagData(since), flagPermission)
}

// suspendFlagData is the content of a flag of a suspension that began at
// since.
func suspendFlagData(since time.Time) []byte {
	data, _ := json.Marshal(suspendFlag{Since: since.UTC()})
	return data
}

// MigrateSuspensionState copies legacy suspension state into primary storage
// while retaining legacy flags, and renames flags in both directories that
// were written under earlier normalization rules to their current names.
func (store *Store) MigrateSuspensionState(ctx context.Context) error {
	legacyDir, err := store.legacySuspendFlagsDir()
	if err != nil {
		return err
	}
	if legacyDir == "" {
		// Nothing to copy and nothing to rename; avoid creating the flags dir.
		exists, err := suspendFlagsDirExists(store.flagsBaseDir)
		if err != nil || !exists {
			return err
		}
	}
	return store.withSuspendFlagsLock(ctx, func() error {
		if legacyDir != "" {
			// Legacy names must be current before the copy so a later resume
			// removes the same legacy file that the copy came from.
			if err := renameStaleSuspendFlags(ctx, legacyDir); err != nil {
				return err
			}
			if err := store.copyLegacySuspendFlags(ctx, legacyDir); err != nil {
				return err
			}
		}
		return renameStaleSuspendFlags(ctx, store.flagsBaseDir)
	})
}

func (store *Store) copyLegacySuspendFlags(ctx context.Context, legacyDir string) error {
	entries, err := os.ReadDir(legacyDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read legacy suspend flags: %w", err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !isSuspendFlagEntry(entry) {
			continue
		}
		// The copy keeps when the legacy flag began the suspension.
		since := time.Now()
		if info, err := entry.Info(); err == nil {
			since = info.ModTime()
		}
		err := fileutil.WriteFileAtomicExclusive(filepath.Join(store.flagsBaseDir, entry.Name()), suspendFlagData(since), flagPermission)
		if err != nil && !errors.Is(err, os.ErrExist) {
			return fmt.Errorf("copy suspend flag %s: %w", entry.Name(), err)
		}
	}
	return nil
}

// renameStaleSuspendFlags moves each flag in dir to the name the current
// normalization produces for its stem. A flag already present under the
// current name wins and the stale one is dropped.
func renameStaleSuspendFlags(ctx context.Context, dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read suspend flags %s: %w", dir, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !isSuspendFlagEntry(entry) {
			continue
		}
		name := entry.Name()
		want := fileName(strings.TrimSuffix(name, suspendFlagExtension))
		if want == name {
			continue
		}
		if err := renameSuspendFlag(filepath.Join(dir, name), filepath.Join(dir, want)); err != nil {
			return fmt.Errorf("rename suspend flag %s in %s: %w", name, dir, err)
		}
	}
	return nil
}

// renameSuspendFlag moves stale to target unless target already exists, in
// which case stale is removed.
func renameSuspendFlag(stale, target string) error {
	_, err := os.Stat(target)
	if err == nil {
		return removeSuspendFlag(stale)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return fileutil.Rename(stale, target)
}

// HasLegacyOnlyFlags reports whether legacyDir holds a suspend flag that
// flagsDir lacks: a suspension that only a reader of legacyDir sees. A
// missing folder holds no flag.
func HasLegacyOnlyFlags(flagsDir, legacyDir string) (bool, error) {
	legacy, err := os.ReadDir(legacyDir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read legacy suspend flags: %w", err)
	}
	for _, entry := range legacy {
		if !isSuspendFlagEntry(entry) {
			continue
		}
		// A folder in the primary folder is no flag, as readers skip it.
		info, err := os.Lstat(filepath.Join(flagsDir, entry.Name()))
		if errors.Is(err, os.ErrNotExist) || err == nil && info.IsDir() {
			return true, nil
		}
		if err != nil {
			return false, fmt.Errorf("read suspend flags: %w", err)
		}
	}
	return false, nil
}

func isSuspendFlagEntry(entry os.DirEntry) bool {
	return !entry.IsDir() && filepath.Ext(entry.Name()) == suspendFlagExtension
}

func (store *Store) withSuspendFlagsLock(ctx context.Context, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(store.flagsBaseDir, flagPermission); err != nil {
		return err
	}
	// Migration and state changes share a lock so a resume cannot be undone
	// by a scheduler copying a legacy flag it read before the resume.
	lock := flock.New(filepath.Join(store.flagsBaseDir, suspendLockFile))
	locked, err := lock.TryLockContext(ctx, suspendLockRetry)
	if err != nil {
		return err
	}
	if !locked {
		return fmt.Errorf("suspend flags lock was not acquired")
	}
	defer func() { _ = lock.Unlock() }()
	return fn()
}

func (store *Store) suspendFlagsDirs() []string {
	// Read legacy first so promoting a flag to primary storage cannot make
	// a continuously suspended DAG appear active during the transition.
	if store.legacyFlagsBaseDir != "" && store.legacyFlagsBaseDir != store.flagsBaseDir {
		return []string{store.legacyFlagsBaseDir, store.flagsBaseDir}
	}
	return []string{store.flagsBaseDir}
}

func (store *Store) legacySuspendFlagsDir() (string, error) {
	legacyDir := store.legacyFlagsBaseDir
	if legacyDir == "" || legacyDir == store.flagsBaseDir {
		return "", nil
	}
	legacy, err := os.Stat(legacyDir)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !legacy.IsDir() {
		return "", fmt.Errorf("suspend flags path %s is not a directory", legacyDir)
	}
	primary, err := os.Stat(store.flagsBaseDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil && os.SameFile(legacy, primary) {
		return "", nil
	}
	return legacyDir, nil
}

func (store *Store) readSuspendFlags(ctx context.Context) (dagindex.SuspendFlags, error) {
	flags := make(dagindex.SuspendFlags)
	for _, dir := range store.suspendFlagsDirs() {
		entries, err := readSuspendFlagsDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if isSuspendFlagEntry(entry) {
				flags[entry.Name()] = struct{}{}
			}
		}
	}
	return flags, nil
}

// readSuspendFlagsDir lists a suspend flags folder, which holds nothing when
// it does not exist.
func readSuspendFlagsDir(ctx context.Context, dir string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		exists, statErr := suspendFlagsDirExists(dir)
		if statErr != nil {
			return nil, statErr
		}
		if !exists {
			logger.Debug(ctx, "Suspend flags directory does not exist", tag.Dir(dir))
			return nil, nil
		}
	}
	if err != nil {
		return nil, fmt.Errorf("read suspend flags directory %s: %w", dir, err)
	}
	return entries, nil
}

// SuspensionSnapshot lists the suspend flags once and returns a check that
// answers as IsSuspended would at that read. What the listing cannot settle
// is checked as IsSuspended checks it: an entry that is not a regular file,
// or one whose name a filesystem that ignores case or Unicode form may take
// for the flag's name.
func (store *Store) SuspensionSnapshot(ctx context.Context) (func(context.Context, string) (bool, error), error) {
	dirs := store.suspendFlagsDirs()
	listings := make([]flagListing, 0, len(dirs))
	for _, dir := range dirs {
		entries, err := readSuspendFlagsDir(ctx, dir)
		if err != nil {
			return nil, err
		}
		// A folder that can be listed but not searched fails each os.Stat
		// that IsSuspended makes, so its listing must not answer for it.
		if _, err := os.Stat(filepath.Join(dir, suspendFlagsProbe)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		listings = append(listings, newFlagListing(dir, entries))
	}
	return func(_ context.Context, id string) (bool, error) {
		name := fileName(id)
		for _, listing := range listings {
			found, settled := listing.find(name)
			if found {
				return true, nil
			}
			if settled {
				continue
			}
			_, err := os.Stat(filepath.Join(listing.dir, name))
			if err == nil {
				return true, nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
		}
		return false, nil
	}, nil
}

// suspendFlagsProbe is a name that no suspend flag has, looked up to learn
// whether a flags folder can be searched.
const suspendFlagsProbe = ".search-probe"

// flagListing is one read of a suspend flags folder: the names of its
// regular files, and the folded names of all its entries.
type flagListing struct {
	dir     string
	regular map[string]struct{}
	folded  map[string]struct{}
}

func newFlagListing(dir string, entries []os.DirEntry) flagListing {
	listing := flagListing{
		dir:     dir,
		regular: make(map[string]struct{}, len(entries)),
		folded:  make(map[string]struct{}, len(entries)),
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			listing.regular[entry.Name()] = struct{}{}
		}
		listing.folded[foldFlagName(entry.Name())] = struct{}{}
	}
	return listing
}

// find reports whether the listing holds the flag name as a regular file,
// and whether it settles what os.Stat finds for name.
func (listing flagListing) find(name string) (found, settled bool) {
	if _, ok := listing.regular[name]; ok {
		return true, true
	}
	_, near := listing.folded[foldFlagName(name)]
	return false, !near
}

// foldFlagName folds a name so that names which a filesystem that ignores
// case or Unicode form may take for one name fold alike. It is Unicode's
// canonical caseless matching applied to the upper case, which NTFS
// compares.
func foldFlagName(name string) string {
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(strings.ToUpper(name))))
}

func suspendFlagsDirExists(dir string) (bool, error) {
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		return false, fmt.Errorf("suspend flags path %s is not a directory", dir)
	}
	return true, nil
}

func removeSuspendFlag(path string) error {
	err := fileutil.RemoveFileDurable(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
