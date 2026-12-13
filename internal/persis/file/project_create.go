// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectrecord"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// shareKeysWithAll gives the project name a connection on each shared key
// that is shared with all projects. It does nothing while connections are
// off or no app was ever stored.
func shareKeysWithAll(ctx context.Context, cfg *config.Config, registry project.Registry, name string, held func() error) error {
	if !cfg.ConnectionsEnabled || !cfg.ProjectsEnabled {
		return nil
	}
	stores := NewServerStores(cfg)
	if col, ok := stores.backend.Collection(persis.CollectionOAuthApps).(*Collection); ok {
		if _, err := os.Stat(col.dir); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
	}
	conns, err := stores.projectConnectionStore(registry)
	if err != nil {
		return err
	}
	return conns.shareAllWith(ctx, name, held)
}

// projectDirPermission is the mode of a DAG directory that create makes.
const projectDirPermission = 0o750

// CreateProject registers a project, makes its DAG directory when it does
// not exist, and records the project in each of its state directories.
// Besides the errors of Registry.Create, it refuses, and changes nothing,
// with an error wrapping project.ErrProtectedPath when the DAG directory
// would be or contain a protected path, and with one wrapping
// project.ErrStateDirTaken while a state directory of the name records
// another project, and with project.ErrLifecycleBusy while another create
// or delete runs. The project gets a connection on each shared key that is
// shared with all projects (Spec 093).
func CreateProject(ctx context.Context, cfg *config.Config, registry project.Registry, in project.CreateInput) (project.Project, error) {
	var created project.Project
	err := withLifecycleLock(ctx, cfg, func(held func() error) error {
		var err error
		created, err = createProject(ctx, cfg, registry, in, held)
		return err
	})
	return created, err
}

// createProject is CreateProject under the lifecycle lock, so that no
// delete of a project of the same name is removing its directories. held
// reports that this process holds the lock still; a create that stalled
// until another process took it over changes nothing more.
func createProject(
	ctx context.Context,
	cfg *config.Config,
	registry project.Registry,
	in project.CreateInput,
	held func() error,
) (project.Project, error) {
	if err := project.ValidateName(in.Name); err != nil {
		return project.Project{}, err
	}
	// Taken before the state directory, whose name a file system may fold.
	existing, err := registry.Get(ctx, in.Name)
	switch {
	case err == nil:
		return project.Project{}, fmt.Errorf("%w: %s", project.ErrNameTaken, existing.Name)
	case !errors.Is(err, project.ErrNotFound):
		return project.Project{}, err
	}
	paths, err := cfg.ProjectPaths(in.Name)
	if err != nil {
		return project.Project{}, err
	}
	if err := cfg.CheckProjectDAGsDir(paths.DAGsDir); err != nil {
		return project.Project{}, err
	}
	// A restore keeps the records of the project it restores.
	var unrecorded []string
	for _, dir := range paths.RecordDirs {
		record, err := projectrecord.Read(dir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			unrecorded = append(unrecorded, dir)
		case err != nil:
			return project.Project{}, err
		case in.ID == "" || record.ID != in.ID:
			return project.Project{}, fmt.Errorf("%s records project %s (%s); restore or delete it first: %w",
				dir, record.Name, record.ID, project.ErrStateDirTaken)
		}
	}

	if err := held(); err != nil {
		return project.Project{}, err
	}
	created, err := registry.Create(ctx, in)
	if err != nil {
		return project.Project{}, err
	}
	err = held()
	if err == nil {
		err = prepareProjectDirs(paths.DAGsDir, unrecorded, created)
	}
	if err == nil {
		err = shareKeysWithAll(ctx, cfg, registry, created.Name, held)
		if err != nil {
			// Only the records this create wrote go; a restore's stay.
			err = errors.Join(err, removeProjectRecords(unrecorded, created))
		}
	}
	if err != nil {
		// The entry goes by its own ID, so no project made since under
		// the name is touched.
		if rollbackErr := registry.Delete(ctx, created.ID); rollbackErr != nil {
			err = errors.Join(err, rollbackErr)
		}
		return project.Project{}, err
	}
	return created, nil
}

// prepareProjectDirs makes the DAG directory dagsDir and records p in each
// of recordDirs. When a record cannot be written, it removes the ones it
// wrote, so a retry of the create is not refused.
func prepareProjectDirs(dagsDir string, recordDirs []string, p project.Project) error {
	if err := fileutil.MkdirAll(dagsDir, projectDirPermission); err != nil {
		return fmt.Errorf("create the DAG directory of project %s: %w", p.Name, err)
	}
	record := projectrecord.Record{ID: p.ID, Name: p.Name}
	for i, dir := range recordDirs {
		if err := projectrecord.Write(dir, record); err != nil {
			return errors.Join(err, removeProjectRecords(recordDirs[:i], p))
		}
	}
	return nil
}

// removeProjectRecords removes the record of p from each of dirs.
func removeProjectRecords(dirs []string, p project.Project) error {
	record := projectrecord.Record{ID: p.ID, Name: p.Name}
	var errs []error
	for _, dir := range dirs {
		errs = append(errs, projectrecord.Remove(dir, record))
	}
	return errors.Join(errs...)
}
