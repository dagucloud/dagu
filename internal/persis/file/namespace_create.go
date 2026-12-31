// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespacerecord"
)

// shareKeysWithAll gives the namespace name a connection on each shared key
// that is shared with all namespaces. It does nothing while connections are
// off or no app was ever stored.
func shareKeysWithAll(ctx context.Context, cfg *config.Config, registry namespace.Registry, name string, held func() error) error {
	if !cfg.ConnectionsEnabled {
		return nil
	}
	stores := NewServerStores(cfg)
	if col, ok := stores.backend.Collection(persis.CollectionOAuthApps).(*Collection); ok {
		if _, err := os.Stat(col.dir); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
	}
	conns, err := stores.namespaceConnectionStore(registry)
	if err != nil {
		return err
	}
	return conns.shareAllWith(ctx, name, held)
}

// namespaceDirPermission is the mode of a DAG directory that create makes.
const namespaceDirPermission = 0o750

// CreateNamespace registers a namespace, makes its DAG directory if missing,
// and records its ID in each state directory. A new namespace keeps existing
// DAG files but starts with clean state directories. A restore keeps its state.
// The namespace gets a connection on each key shared with all namespaces.
//
// Besides the errors of Registry.Create, it returns an error wrapping
// namespace.ErrProtectedPath when the DAG directory or a directory to remove
// is or holds a protected path, namespace.ErrStateDirTaken when a directory
// records another namespace, namespace.ErrStateDirInUse when a browser
// session holds a profile to remove, and namespace.ErrLifecycleBusy while
// another create or delete runs.
func CreateNamespace(ctx context.Context, cfg *config.Config, registry namespace.Registry, in namespace.CreateInput) (namespace.Namespace, error) {
	var created namespace.Namespace
	err := withLifecycleLock(ctx, cfg, func(held func() error) error {
		var err error
		created, err = createNamespace(ctx, cfg, registry, in, held)
		return err
	})
	return created, err
}

// createNamespace is CreateNamespace under the lifecycle lock, so that no
// delete of a namespace of the same name is removing its directories. held
// reports that this process holds the lock still; a create that stalled
// until another process took it over changes nothing more.
func createNamespace(
	ctx context.Context,
	cfg *config.Config,
	registry namespace.Registry,
	in namespace.CreateInput,
	held func() error,
) (namespace.Namespace, error) {
	if err := namespace.ValidateName(in.Name); err != nil {
		return namespace.Namespace{}, err
	}
	if err := namespace.ValidateDisplayName(in.DisplayName); err != nil {
		return namespace.Namespace{}, err
	}
	// Taken before the state directory, whose name a file system may fold.
	existing, err := registry.Get(ctx, in.Name)
	switch {
	case err == nil:
		return namespace.Namespace{}, fmt.Errorf("%w: %s", namespace.ErrNameTaken, existing.Name)
	case !errors.Is(err, namespace.ErrNotFound):
		return namespace.Namespace{}, err
	}
	paths, err := cfg.NamespacePaths(in.Name)
	if err != nil {
		return namespace.Namespace{}, err
	}
	if err := cfg.CheckNamespaceDAGsDir(paths.DAGsDir); err != nil {
		return namespace.Namespace{}, err
	}
	// A restore keeps the records of the namespace it restores.
	var unrecorded []string
	for _, dir := range paths.RecordDirs {
		record, err := namespacerecord.Read(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			unrecorded = append(unrecorded, dir)
		case err != nil:
			return namespace.Namespace{}, err
		case in.ID == "" || record.ID != in.ID:
			return namespace.Namespace{}, stateDirTaken(dir, record)
		}
	}
	if in.ID == "" {
		if err := checkUnrecordedState(cfg, paths, unrecorded); err != nil {
			return namespace.Namespace{}, err
		}
		// A CLI command may have written after a delete removed the state.
		// Clear it before registry watchers can open the new namespace.
		if err := removeUnrecordedState(unrecorded, held); err != nil {
			return namespace.Namespace{}, err
		}
	}

	if err := held(); err != nil {
		return namespace.Namespace{}, err
	}
	created, err := registry.Create(ctx, in)
	if err != nil {
		return namespace.Namespace{}, err
	}
	err = held()
	if err == nil {
		err = prepareNamespaceDirs(paths.DAGsDir, unrecorded, created)
	}
	if err == nil {
		err = shareKeysWithAll(ctx, cfg, registry, created.Name, held)
		if err != nil {
			// Only the records this create wrote go; a restore's stay.
			err = errors.Join(err, removeNamespaceRecords(unrecorded, created))
		}
	}
	if err != nil {
		// The entry goes by its own ID, so no namespace made since under
		// the name is touched.
		if rollbackErr := registry.Delete(ctx, created.ID); rollbackErr != nil {
			err = errors.Join(err, rollbackErr)
		}
		return namespace.Namespace{}, err
	}
	return created, nil
}

// stateDirTaken returns an error wrapping namespace.ErrStateDirTaken for
// the state directory dir, which records another namespace.
func stateDirTaken(dir string, record namespacerecord.Record) error {
	return fmt.Errorf("%s records namespace %s (%s); restore or delete it first: %w",
		dir, record.Name, record.ID, namespace.ErrStateDirTaken)
}

// checkUnrecordedState refuses a create that could not clear dirs, the
// state directories of paths that record no namespace: one is neither a
// directory nor a link, is or holds a protected path, or holds a browser
// profile that a browser session keeps open.
func checkUnrecordedState(cfg *config.Config, paths config.NamespacePaths, dirs []string) error {
	for _, dir := range dirs {
		switch info, err := os.Lstat(dir); {
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("check the state directory %s: %w", dir, err)
		case err == nil && !info.IsDir() && info.Mode()&fs.ModeSymlink == 0:
			return fmt.Errorf("%s, where a state directory goes, is not a directory; remove it first", dir)
		}
		if err := cfg.CheckNamespaceDAGsDir(dir); err != nil {
			return err
		}
	}
	return refuseBrowserSessions(cfg, paths.OtherStateDir, namespace.ErrStateDirInUse)
}

// removeUnrecordedState removes each of dirs, state directories that record
// no namespace, and of a link only the link. It stops once held reports the
// lifecycle lock lost, and at a directory that has come to record a
// namespace.
func removeUnrecordedState(dirs []string, held func() error) error {
	for _, dir := range dirs {
		if err := held(); err != nil {
			return err
		}
		record, err := namespacerecord.Read(dir)
		if err == nil {
			return stateDirTaken(dir, record)
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := fileutil.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove the state directory %s: %w", dir, err)
		}
	}
	return nil
}

// prepareNamespaceDirs makes the DAG directory dagsDir and records p in each
// of recordDirs. When a record cannot be written, it removes the ones it
// wrote, so a retry of the create is not refused.
func prepareNamespaceDirs(dagsDir string, recordDirs []string, p namespace.Namespace) error {
	if err := fileutil.MkdirAll(dagsDir, namespaceDirPermission); err != nil {
		return fmt.Errorf("create the DAG directory of namespace %s: %w", p.Name, err)
	}
	record := namespacerecord.Record{ID: p.ID, Name: p.Name}
	for i, dir := range recordDirs {
		if err := namespacerecord.Write(dir, record); err != nil {
			return errors.Join(err, removeNamespaceRecords(recordDirs[:i], p))
		}
	}
	return nil
}

// removeNamespaceRecords removes the record of p from each of dirs.
func removeNamespaceRecords(dirs []string, p namespace.Namespace) error {
	record := namespacerecord.Record{ID: p.ID, Name: p.Name}
	var errs []error
	for _, dir := range dirs {
		errs = append(errs, namespacerecord.Remove(dir, record))
	}
	return errors.Join(errs...)
}
