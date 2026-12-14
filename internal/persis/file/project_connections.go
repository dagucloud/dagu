// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// The directories of the connection collections: in paths.data_dir for
// the OAuth apps and the notification connection, and in each project's
// settings directory for its connections while projects are on.
const (
	connectionsDirName        = "connections"
	connectionTokensDirName   = "connection-tokens"
	connectionCatalogsDirName = "connection-catalogs"
)

var _ connection.Store = (*projectConnections)(nil)

// projectConnections keeps each project's connections in the project's
// settings directory, while projects are on:
//
//	OAuth apps, notification connection ──▶ paths.data_dir
//	connection whose owner is project P ──▶ <data_dir>/projects/P/settings/
//	                                         connections/  connection-tokens/
//	                                         connection-catalogs/
//
// A key names its project as the registry spells it. An owner that names
// no project, such as a v2 workspace, holds no connection.
type projectConnections struct {
	// server keeps the OAuth apps and the notification connection.
	server   *store.ConnectionStore
	apps     persis.Collection
	cfg      *config.Config
	registry project.Registry
	enc      *crypto.Encryptor

	mu sync.Mutex
	// projects holds the store of each project that has connections, by
	// name.
	projects map[string]*store.ConnectionStore
}

// projectConnectionDirs returns the directories of the connections, token
// state, and tool catalogs of the project whose paths are p.
func projectConnectionDirs(p config.ProjectPaths) (conns, tokens, catalogs string) {
	return filepath.Join(p.SettingsDir, connectionsDirName),
		filepath.Join(p.SettingsDir, connectionTokensDirName),
		filepath.Join(p.SettingsDir, connectionCatalogsDirName)
}

// projectConnectionNames returns the names of the connections of the
// project whose paths are p, sorted.
func projectConnectionNames(p config.ProjectPaths) ([]string, error) {
	connsDir, _, _ := projectConnectionDirs(p)
	names, err := NewCollection(connsDir).collectIDs("")
	if err != nil {
		return nil, fmt.Errorf("list the connections: %w", err)
	}
	slices.Sort(names)
	return names, nil
}

// storeOf returns the store of owner's connections, or nil when owner holds
// none: it names neither the default project nor a registered project as
// the registry spells it, or, for a read, the project's connections
// directory does not exist. Only create makes that directory, and it checks
// the registry each time, so no connection is created for a project deleted
// meanwhile, or marked deleting, whose delete checks that it owns none.
func (s *projectConnections) storeOf(ctx context.Context, owner string, create bool) (*store.ConnectionStore, error) {
	if owner == "" {
		return s.server, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cached, ok := s.projects[owner]
	if ok && !create {
		return cached, nil
	}
	// The default project exists, and is never deleted, whether or not the
	// registry lists it yet.
	if owner != project.DefaultName {
		p, err := s.registry.Get(ctx, owner)
		if errors.Is(err, project.ErrNotFound) || (err == nil && (p.Name != owner || (create && p.Deleting))) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("connection store: read project %s: %w", owner, err)
		}
	}
	if ok {
		return cached, nil
	}
	paths, err := s.cfg.ProjectPaths(owner)
	if err != nil {
		return nil, err
	}
	connsDir, tokensDir, catalogsDir := projectConnectionDirs(paths)
	if !create {
		if _, err := os.Stat(connsDir); errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		} else if err != nil {
			return nil, fmt.Errorf("connection store: %w", err)
		}
	}
	conns := NewCollection(connsDir, WithIndentedJSON())
	tokens, catalogs := NewCollection(tokensDir), NewCollection(catalogsDir)
	if err := restrictConnectionDirs(conns, tokens, catalogs); err != nil {
		return nil, err
	}
	lifecycle := dirLockOn{dir: connsDir, staleThreshold: lockStaleThreshold}
	st, err := store.NewProjectConnectionStore(owner, s.apps, conns, tokens, catalogs, lifecycle, s.enc)
	if err != nil {
		return nil, err
	}
	s.projects[owner] = st
	return st, nil
}

func (s *projectConnections) CreateApp(ctx context.Context, app *connection.App) (*connection.App, error) {
	return s.server.CreateApp(ctx, app)
}

func (s *projectConnections) GetApp(ctx context.Context, id string) (*connection.App, error) {
	return s.server.GetApp(ctx, id)
}

func (s *projectConnections) ListApps(ctx context.Context) ([]*connection.App, error) {
	return s.server.ListApps(ctx)
}

func (s *projectConnections) UpdateApp(ctx context.Context, id string, fn func(*connection.App) error) (*connection.App, error) {
	return s.server.UpdateApp(ctx, id, fn)
}

// DeleteApp checks a shared key's users in every project under the project
// lifecycle lock, which ShareApp, a create on a shared key, and a project's
// create and delete hold too.
func (s *projectConnections) DeleteApp(ctx context.Context, id string) error {
	app, err := s.server.GetApp(ctx, id)
	if err != nil {
		return err
	}
	if !app.Provider.HoldsModelKey() {
		return s.server.DeleteApp(ctx, id)
	}
	return withLifecycleLock(ctx, s.cfg, func(held func() error) error {
		conns, err := s.ListAll(ctx)
		if err != nil {
			return err
		}
		for _, conn := range conns {
			if conn.App == id {
				return connection.ErrAppInUse
			}
		}
		return s.server.DeleteAppHeld(ctx, id, held)
	})
}

// SharedKeyOwners reads the key and the projects of its connections under
// the project lifecycle lock, which ShareApp and DeleteApp hold.
func (s *projectConnections) SharedKeyOwners(ctx context.Context, id string) ([]string, bool, error) {
	var owners []string
	var all bool
	err := withLifecycleLock(ctx, s.cfg, func(func() error) error {
		app, err := s.server.GetApp(ctx, id)
		if err != nil {
			return err
		}
		conns, err := s.ListAll(ctx)
		if err != nil {
			return err
		}
		all, owners = app.SharedWithAll, []string{}
		for _, conn := range conns {
			if conn.App == id && conn.Workspace != "" {
				owners = append(owners, conn.Workspace)
			}
		}
		slices.Sort(owners)
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return owners, all, nil
}

// ShareApp shares the key with projects under the project lifecycle lock,
// so no project is created or deleted, and the key is not deleted, while it
// runs.
func (s *projectConnections) ShareApp(ctx context.Context, id string, owners []string, all bool) ([]*connection.Connection, error) {
	var created []*connection.Connection
	err := withLifecycleLock(ctx, s.cfg, func(held func() error) error {
		app, err := s.server.GetApp(ctx, id)
		if err != nil {
			return err
		}
		if all {
			owners, err = s.projectNames(ctx)
		} else {
			err = s.requireProjects(ctx, owners)
		}
		if err != nil {
			return err
		}
		conns, err := store.SharedKeyConnections(ctx, s, app, owners)
		if err != nil {
			return err
		}
		// The flag goes first, so a name that another key shared with all
		// projects has refuses the share before any connection.
		enable := all && !app.SharedWithAll
		if enable {
			if err := s.setSharedWithAll(ctx, id, true, held); err != nil {
				return err
			}
		}
		created, err = s.createAll(ctx, conns, held)
		if err != nil && enable {
			cleanupCtx, cancel := store.CleanupContext(ctx)
			defer cancel()
			err = errors.Join(err, s.setSharedWithAll(cleanupCtx, id, false, held))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// setSharedWithAll sets whether the key with id is shared with all
// projects.
func (s *projectConnections) setSharedWithAll(ctx context.Context, id string, all bool, held func() error) error {
	if err := held(); err != nil {
		return err
	}
	_, err := s.server.UpdateApp(ctx, id, func(a *connection.App) error {
		a.SharedWithAll = all
		return nil
	})
	return err
}

// shareAllWith gives owner, a project just created, a connection on each
// shared key that is shared with all projects. A key whose name a
// connection of owner has already, as in a restored project, is skipped.
// The caller holds the project lifecycle lock.
func (s *projectConnections) shareAllWith(ctx context.Context, owner string, held func() error) error {
	apps, err := s.server.ListApps(ctx)
	if err != nil {
		return err
	}
	var conns []*connection.Connection
	for _, app := range apps {
		if !app.SharedWithAll {
			continue
		}
		planned, err := store.SharedKeyConnections(ctx, s, app, []string{owner})
		if _, taken := errors.AsType[*connection.ShareConflictError](err); taken {
			logger.Warn(ctx, "Project has a connection of a shared key's name already; the key is not shared with it",
				tag.Name(app.Name), slog.String("project", owner))
			continue
		}
		if err != nil {
			return err
		}
		conns = append(conns, planned...)
	}
	_, err = s.createAll(ctx, conns, held)
	return err
}

// createAll creates conns, and removes those it created when one fails. A
// connection of the same name that a manager created since the check, which
// does not hold the project lifecycle lock, is a conflict too.
func (s *projectConnections) createAll(ctx context.Context, conns []*connection.Connection, held func() error) ([]*connection.Connection, error) {
	created := make([]*connection.Connection, 0, len(conns))
	for _, conn := range conns {
		err := held()
		var c *connection.Connection
		if err == nil {
			c, err = s.create(ctx, conn)
		}
		if errors.Is(err, connection.ErrAlreadyExists) {
			err = &connection.ShareConflictError{Name: conn.Name, Owners: []string{conn.Workspace}}
		}
		if err != nil {
			return nil, errors.Join(err, s.removeAll(ctx, created))
		}
		created = append(created, c)
	}
	return created, nil
}

// removeAll removes conns, each only while its key still holds it, so a
// connection that a manager put in its place since is kept. It runs on
// after the request ends.
func (s *projectConnections) removeAll(ctx context.Context, conns []*connection.Connection) error {
	ctx, cancel := store.CleanupContext(ctx)
	defer cancel()
	var errs []error
	for _, conn := range conns {
		st, err := s.storeOf(ctx, conn.Workspace, false)
		if err == nil && st != nil {
			err = st.DeleteConnection(ctx, conn)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("remove connection %q of project %s: %w", conn.Name, conn.Workspace, err))
		}
	}
	return errors.Join(errs...)
}

// projectNames returns the names of the default project and of each
// registered project that is not being deleted.
func (s *projectConnections) projectNames(ctx context.Context) ([]string, error) {
	projects, err := s.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("connection store: list projects: %w", err)
	}
	names := []string{project.DefaultName}
	for _, p := range projects {
		if p.Name != project.DefaultName && !p.Deleting {
			names = append(names, p.Name)
		}
	}
	return names, nil
}

// requireProjects returns ErrInvalid unless each of names is the default
// project or a registered project, spelled as the registry spells it, that
// is not being deleted.
func (s *projectConnections) requireProjects(ctx context.Context, names []string) error {
	for _, name := range names {
		if name == project.DefaultName {
			continue
		}
		p, err := s.registry.Get(ctx, name)
		if errors.Is(err, project.ErrNotFound) || (err == nil && (p.Name != name || p.Deleting)) {
			return fmt.Errorf("%w: project %q does not exist", connection.ErrInvalid, name)
		}
		if err != nil {
			return fmt.Errorf("connection store: read project %s: %w", name, err)
		}
	}
	return nil
}

// Create of a connection on a shared key holds the project lifecycle lock,
// as DeleteApp does, so the key stays until the create ends.
func (s *projectConnections) Create(ctx context.Context, conn *connection.Connection) (*connection.Connection, error) {
	if conn == nil || conn.App == "" || !conn.Provider.HoldsModelKey() {
		return s.create(ctx, conn)
	}
	var created *connection.Connection
	err := withLifecycleLock(ctx, s.cfg, func(func() error) error {
		var err error
		created, err = s.create(ctx, conn)
		return err
	})
	return created, err
}

// create is Create, with the lock it needs held.
func (s *projectConnections) create(ctx context.Context, conn *connection.Connection) (*connection.Connection, error) {
	if conn == nil {
		return s.server.Create(ctx, conn)
	}
	st, err := s.storeOf(ctx, conn.Workspace, true)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("%w: project %q does not exist", connection.ErrInvalid, conn.Workspace)
	}
	return st.Create(ctx, conn)
}

func (s *projectConnections) Get(ctx context.Context, key connection.Key) (*connection.Connection, error) {
	st, err := s.storeOf(ctx, key.Workspace, false)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.Get(ctx, key)
}

func (s *projectConnections) List(ctx context.Context, owner string) ([]*connection.Connection, error) {
	st, err := s.storeOf(ctx, owner, false)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return []*connection.Connection{}, nil
	}
	return st.List(ctx, owner)
}

// ListAll returns the notification connection and the connections of the
// default project and every registered project.
func (s *projectConnections) ListAll(ctx context.Context) ([]*connection.Connection, error) {
	var all []*connection.Connection
	notification, err := s.server.Get(ctx, connection.NotificationKey())
	switch {
	case err == nil:
		all = append(all, notification)
	case !errors.Is(err, connection.ErrNotFound):
		return nil, err
	}
	projects, err := s.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("connection store: list projects: %w", err)
	}
	names := []string{project.DefaultName}
	for _, p := range projects {
		if p.Name != project.DefaultName {
			names = append(names, p.Name)
		}
	}
	for _, name := range names {
		st, err := s.storeOf(ctx, name, false)
		if err != nil {
			return nil, err
		}
		if st == nil {
			continue
		}
		conns, err := st.ListAll(ctx)
		if err != nil {
			return nil, fmt.Errorf("project %s: %w", name, err)
		}
		all = append(all, conns...)
	}
	return all, nil
}

func (s *projectConnections) Update(ctx context.Context, key connection.Key, fn func(*connection.Connection) error) (*connection.Connection, error) {
	st, err := s.storeOf(ctx, key.Workspace, false)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.Update(ctx, key, fn)
}

func (s *projectConnections) Delete(ctx context.Context, key connection.Key) error {
	st, err := s.storeOf(ctx, key.Workspace, false)
	if err != nil || st == nil {
		return notFound(err, connection.ErrNotFound)
	}
	return st.Delete(ctx, key)
}

func (s *projectConnections) TokenState(ctx context.Context, conn *connection.Connection) (*connection.TokenState, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.TokenState(ctx, conn)
}

func (s *projectConnections) UpdateTokenState(ctx context.Context, conn *connection.Connection, fn func(*connection.TokenState) error) (*connection.TokenState, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.UpdateTokenState(ctx, conn, fn)
}

func (s *projectConnections) Catalog(ctx context.Context, conn *connection.Connection, service string) (*connection.Catalog, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrCatalogNotFound)
	}
	return st.Catalog(ctx, conn, service)
}

func (s *projectConnections) SaveCatalog(ctx context.Context, conn *connection.Connection, catalog *connection.Catalog) (*connection.Catalog, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.SaveCatalog(ctx, conn, catalog)
}

func (s *projectConnections) ModelCatalog(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	st, err := s.modelCatalogStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrCatalogNotFound)
	}
	return st.ModelCatalog(ctx, conn)
}

func (s *projectConnections) SaveModelCatalog(ctx context.Context, conn *connection.Connection, catalog *connection.ModelCatalog, held func() error) error {
	st, err := s.modelCatalogStore(ctx, conn)
	if err != nil || st == nil {
		return notFound(err, connection.ErrNotFound)
	}
	return st.SaveModelCatalog(ctx, conn, catalog, held)
}

// modelCatalogStore returns the store of conn's model catalog: the server's
// for a connection on a shared key, whose catalog the key's connections in
// every project share, and otherwise that of conn's owner.
func (s *projectConnections) modelCatalogStore(ctx context.Context, conn *connection.Connection) (*store.ConnectionStore, error) {
	if conn != nil && conn.App != "" {
		return s.server, nil
	}
	return s.connStore(ctx, conn)
}

// connStore returns the store of conn's owner, or the server's for a nil
// conn, which it refuses.
func (s *projectConnections) connStore(ctx context.Context, conn *connection.Connection) (*store.ConnectionStore, error) {
	if conn == nil {
		return s.server, nil
	}
	return s.storeOf(ctx, conn.Workspace, false)
}

// notFound returns err, or missing when err is nil.
func notFound(err, missing error) error {
	if err != nil {
		return err
	}
	return missing
}

// V2ConnectionDirs returns the directories where v2 keeps the connections
// of each workspace, with their token state and tool catalogs, each paired
// with where the store of the project that projectOf names for the
// workspace keeps them while projects are on. The workspace
// secret.GlobalWorkspace holds the connections of DAGs without a workspace
// label. The notification connection, and the connections of a workspace
// that projectOf names no project for, are left out. It is empty while
// projects are off.
func V2ConnectionDirs(cfg *config.Config, projectOf func(workspace string) (string, bool)) ([]V2StateDir, error) {
	if !cfg.ProjectsEnabled {
		return nil, nil
	}
	dataDir := cfg.Paths.DataDir
	// A connection's records are named <workspace segment>/<name>, so the
	// workspace of a segment is the one its connections name. A linked
	// directory is read where it points, since a walk does not follow it.
	root := filepath.Join(dataDir, connectionsDirName)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	recs, err := NewCollection(root).collect("", nil, nil)
	if err != nil {
		return nil, fmt.Errorf("list the connections: %w", err)
	}
	workspaces := make(map[string]string)
	for _, rec := range recs {
		var stored struct {
			Workspace string `json:"workspace"`
		}
		segment, _, ok := strings.Cut(rec.ID, "/")
		if !ok || persis.Decode(rec, &stored) != nil || stored.Workspace == "" {
			continue
		}
		workspaces[segment] = stored.Workspace
	}

	var dirs []V2StateDir
	for _, segment := range slices.Sorted(maps.Keys(workspaces)) {
		name, ok := projectOf(workspaces[segment])
		if !ok {
			continue
		}
		paths, err := ProjectStorePaths(cfg, name)
		if err != nil {
			return nil, err
		}
		conns, tokens, catalogs := projectConnectionDirs(paths)
		for _, d := range []struct{ v2, to string }{
			{connectionsDirName, conns},
			{connectionTokensDirName, tokens},
			{connectionCatalogsDirName, catalogs},
		} {
			dirs = append(dirs, v2SegmentDirs(filepath.Join(dataDir, d.v2), segment, d.to)...)
		}
	}
	return dirs, nil
}

// v2SegmentDirs pairs the directory of segment in the v2 collection root,
// as written before and after IDs were escaped, with to. When both
// spellings exist, each moves entry by entry, so neither takes to's name.
func v2SegmentDirs(root, segment, to string) []V2StateDir {
	names := []string{escapeSegment(segment, true)}
	if segment != names[0] {
		names = append(names, segment)
	}
	var dirs []V2StateDir
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			dirs = append(dirs, V2StateDir{V2: filepath.Join(root, name), Dir: to})
		}
	}
	if len(dirs) > 1 {
		for i := range dirs {
			dirs[i].Holds = func(fs.DirEntry) bool { return true }
		}
	}
	return dirs
}
