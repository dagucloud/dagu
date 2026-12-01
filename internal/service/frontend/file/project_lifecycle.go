// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/dagucloud/dagu/v2/api/v1"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	filewiki "github.com/dagucloud/dagu/v2/internal/persis/file/wiki"
	"github.com/dagucloud/dagu/v2/internal/project"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/wiki"
)

// settledWikiDirName is the directory in a deleted project's state
// directory that takes the wiki history of its in-place pages, so the
// delete removes it with that directory.
const settledWikiDirName = "deleted-wiki"

// projectLifecycle creates and deletes the projects of a registry on the
// server's stores.
type projectLifecycle struct {
	cfg      *config.Config
	server   *persisfile.ServerStores
	registry project.Registry
	delete   persisfile.DeleteProjectOptions
}

var _ apiv1.ProjectLifecycle = (*projectLifecycle)(nil)

// NewProjectLifecycle returns what creates and deletes the projects of the
// registry in paths.data_dir, for a process that serves no API. It reads
// the default wiki only when its directory exists.
func NewProjectLifecycle(cfg *config.Config, server *persisfile.ServerStores) (apiv1.ProjectLifecycle, error) {
	registry := projectregistry.New(cfg.Paths.DataDir)
	var wikis *projectWikis
	if exists, err := dirExists(cfg.Paths.WikiDir); err != nil {
		return nil, err
	} else if exists {
		shared, err := newWikiStore(cfg)
		if err != nil {
			return nil, err
		}
		wikis = newProjectWikis(cfg, registry, shared)
	}
	return newProjectLifecycle(cfg, server, registry, wikis, nil, nil), nil
}

// newProjectLifecycle returns the lifecycle of registry's projects. wikis
// may be nil when there is no default wiki, and users and keys nil to open
// the server's.
func newProjectLifecycle(
	cfg *config.Config,
	server *persisfile.ServerStores,
	registry project.Registry,
	wikis *projectWikis,
	users authmodel.UserStore,
	keys authmodel.APIKeyStore,
) *projectLifecycle {
	l := &projectLifecycle{
		cfg:      cfg,
		server:   server,
		registry: registry,
		delete:   persisfile.DeleteProjectOptions{Users: users, APIKeys: keys},
	}
	if wikis != nil {
		l.delete.Wiki = wikis
	}
	return l
}

func (l *projectLifecycle) Create(ctx context.Context, in project.CreateInput) (project.Project, error) {
	return persisfile.CreateProject(ctx, l.cfg, l.registry, in)
}

func (l *projectLifecycle) SetDisplayName(ctx context.Context, id, displayName string) (project.Project, error) {
	return l.registry.SetDisplayName(ctx, id, displayName)
}

func (l *projectLifecycle) Delete(ctx context.Context, name string, grantsLock sync.Locker) (project.Project, error) {
	opts := l.delete
	opts.GrantsLock = grantsLock
	return persisfile.DeleteProject(ctx, l.cfg, l.server, l.registry, name, opts)
}

func (l *projectLifecycle) State(ctx context.Context, p project.Project) (api.ProjectState, error) {
	state, err := l.server.ProjectState(ctx, p)
	return api.ProjectState(state), err
}

func (l *projectLifecycle) Unattached(ctx context.Context) ([]api.UnattachedStateDir, error) {
	dirs, err := l.server.UnattachedStateDirs(ctx, l.registry)
	if err != nil {
		return nil, err
	}
	out := make([]api.UnattachedStateDir, 0, len(dirs))
	for _, dir := range dirs {
		out = append(out, api.UnattachedStateDir{Path: dir.Path, Name: dir.Name})
	}
	return out, nil
}

var _ persisfile.ProjectWiki = (*projectWikis)(nil)

// InPlacePages reports whether <wiki>/X/, the folder that p, a migrated
// project, reads in place, holds pages. The default wiki shows them once
// p is no longer registered.
func (w *projectWikis) InPlacePages(ctx context.Context, p project.Project) (bool, error) {
	if _, err := w.migratedRoots(ctx); err != nil {
		return false, err
	}
	root := w.inPlaceRoot(p.MigratedFrom)
	view := &wikiView{store: w.shared, root: root}
	pages, err := view.ListFlat(ctx, wiki.ListPagesOptions{Page: 1, PerPage: 1})
	if err != nil {
		return false, fmt.Errorf("list the wiki pages in %s: %w", root, err)
	}
	return len(pages.Items) > 0, nil
}

// SettleHistory moves the history that the default wiki's stores keep for
// p's in-place pages into an empty store in p's state directory, so that
// removing p's directories removes it all. The store starts empty, so no
// attachment stays behind for a name it already holds.
func (w *projectWikis) SettleHistory(ctx context.Context, p project.Project) error {
	if _, err := w.migratedRoots(ctx); err != nil {
		return err
	}
	paths, err := persisfile.ProjectStorePaths(w.cfg, p.Name)
	if err != nil {
		return err
	}
	dir := filepath.Join(paths.OtherStateDir, settledWikiDirName)
	if err := fileutil.RemoveAll(dir); err != nil {
		return fmt.Errorf("clear %s: %w", dir, err)
	}
	historyDir := filepath.Join(dir, "history")
	store, err := filewiki.New(filepath.Join(dir, "pages"),
		filewiki.WithDataDir(historyDir), filewiki.WithMetadataDir(historyDir))
	if err != nil {
		return fmt.Errorf("wiki store in %s: %w", dir, err)
	}
	return w.shared.MoveHistory(ctx, w.inPlaceDirs(p.MigratedFrom), store)
}
