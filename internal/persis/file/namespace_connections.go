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
	"unicode"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/crypto"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
)

// The directories of the connection collections: in paths.data_dir for
// the OAuth apps and the notification connection, and in each namespace's
// settings directory for its connections.
const (
	connectionsDirName        = "connections"
	connectionTokensDirName   = "connection-tokens"
	connectionCatalogsDirName = "connection-catalogs"
)

var _ connection.Store = (*namespaceConnections)(nil)

// namespaceConnections keeps each namespace's connections in the namespace's
// settings directory:
//
//	OAuth apps, notification connection ──▶ paths.data_dir
//	connection whose owner is namespace P ──▶ <data_dir>/namespaces/P/settings/
//	                                         connections/  connection-tokens/
//	                                         connection-catalogs/
//
// A key names its namespace as the registry spells it. A key of a namespace
// that the registry lacks names no connection.
type namespaceConnections struct {
	// server keeps the OAuth apps and the notification connection.
	server   *store.ConnectionStore
	apps     persis.Collection
	cfg      *config.Config
	registry namespace.Registry
	enc      *crypto.Encryptor

	mu sync.Mutex
	// namespaces holds the store of each namespace that has connections, by
	// name.
	namespaces map[string]*store.ConnectionStore
}

// namespaceConnectionDirs returns the directories of the connections, token
// state, and tool catalogs of the namespace whose paths are p.
func namespaceConnectionDirs(p config.NamespacePaths) (conns, tokens, catalogs string) {
	return filepath.Join(p.SettingsDir, connectionsDirName),
		filepath.Join(p.SettingsDir, connectionTokensDirName),
		filepath.Join(p.SettingsDir, connectionCatalogsDirName)
}

// namespaceConnectionNames returns the names of the connections of the
// namespace whose paths are p, sorted.
func namespaceConnectionNames(p config.NamespacePaths) ([]string, error) {
	connsDir, _, _ := namespaceConnectionDirs(p)
	names, err := NewCollection(connsDir).collectIDs("")
	if err != nil {
		return nil, fmt.Errorf("list the connections: %w", err)
	}
	slices.Sort(names)
	return names, nil
}

// storeOf returns the store of owner's connections, or nil when owner holds
// none: it names neither the default namespace nor a registered namespace as
// the registry spells it, or, for a read, the namespace's connections
// directory does not exist. Only create makes that directory, and it checks
// the registry each time, so no connection is created for a namespace deleted
// meanwhile, or marked deleting, whose delete checks that it owns none.
func (s *namespaceConnections) storeOf(ctx context.Context, owner string, create bool) (*store.ConnectionStore, error) {
	if owner == "" {
		return s.server, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cached, ok := s.namespaces[owner]
	if ok && !create {
		return cached, nil
	}
	// The default namespace exists, and is never deleted, whether or not the
	// registry lists it yet.
	if owner != namespace.DefaultName {
		p, err := s.registry.Get(ctx, owner)
		if errors.Is(err, namespace.ErrNotFound) || (err == nil && (p.Name != owner || (create && p.Deleting))) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("connection store: read namespace %s: %w", owner, err)
		}
	}
	if ok {
		return cached, nil
	}
	paths, err := s.cfg.NamespacePaths(owner)
	if err != nil {
		return nil, err
	}
	connsDir, tokensDir, catalogsDir := namespaceConnectionDirs(paths)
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
	st, err := store.NewNamespaceConnectionStore(owner, s.apps, conns, tokens, catalogs, lifecycle, s.enc)
	if err != nil {
		return nil, err
	}
	s.namespaces[owner] = st
	return st, nil
}

func (s *namespaceConnections) CreateApp(ctx context.Context, app *connection.App) (*connection.App, error) {
	return s.server.CreateApp(ctx, app)
}

func (s *namespaceConnections) GetApp(ctx context.Context, id string) (*connection.App, error) {
	return s.server.GetApp(ctx, id)
}

func (s *namespaceConnections) ListApps(ctx context.Context) ([]*connection.App, error) {
	return s.server.ListApps(ctx)
}

func (s *namespaceConnections) UpdateApp(ctx context.Context, id string, fn func(*connection.App) error) (*connection.App, error) {
	return s.server.UpdateApp(ctx, id, fn)
}

// DeleteApp checks a shared key's users in every namespace under the namespace
// lifecycle lock, which ShareApp, a create on a shared key, and a namespace's
// create and delete hold too.
func (s *namespaceConnections) DeleteApp(ctx context.Context, id string) error {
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

// SharedKeyOwners reads the key and the namespaces of its connections under
// the namespace lifecycle lock, which ShareApp and DeleteApp hold.
func (s *namespaceConnections) SharedKeyOwners(ctx context.Context, id string) ([]string, bool, error) {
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
			if conn.App == id && conn.Namespace != "" {
				owners = append(owners, conn.Namespace)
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

// ShareApp shares the key with namespaces under the namespace lifecycle lock,
// so no namespace is created or deleted, and the key is not deleted, while it
// runs.
func (s *namespaceConnections) ShareApp(ctx context.Context, id string, owners []string, all bool) ([]*connection.Connection, error) {
	var created []*connection.Connection
	err := withLifecycleLock(ctx, s.cfg, func(held func() error) error {
		app, err := s.server.GetApp(ctx, id)
		if err != nil {
			return err
		}
		if all {
			owners, err = s.namespaceNames(ctx)
		} else {
			err = s.requireNamespaces(ctx, owners)
		}
		if err != nil {
			return err
		}
		conns, err := store.SharedKeyConnections(ctx, s, app, owners)
		if err != nil {
			return err
		}
		// The flag goes first, so a name that another key shared with all
		// namespaces has refuses the share before any connection.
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
// namespaces.
func (s *namespaceConnections) setSharedWithAll(ctx context.Context, id string, all bool, held func() error) error {
	if err := held(); err != nil {
		return err
	}
	_, err := s.server.UpdateApp(ctx, id, func(a *connection.App) error {
		a.SharedWithAll = all
		return nil
	})
	return err
}

// shareAllWith gives owner, a namespace just created, a connection on each
// shared key that is shared with all namespaces. A key whose name a
// connection of owner has already, as in a restored namespace, is skipped.
// The caller holds the namespace lifecycle lock.
func (s *namespaceConnections) shareAllWith(ctx context.Context, owner string, held func() error) error {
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
			logger.Warn(ctx, "Namespace has a connection of a shared key's name already; the key is not shared with it",
				tag.Name(app.Name), slog.String("namespace", owner))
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
// does not hold the namespace lifecycle lock, is a conflict too.
func (s *namespaceConnections) createAll(ctx context.Context, conns []*connection.Connection, held func() error) ([]*connection.Connection, error) {
	created := make([]*connection.Connection, 0, len(conns))
	for _, conn := range conns {
		err := held()
		var c *connection.Connection
		if err == nil {
			c, err = s.create(ctx, conn)
		}
		if errors.Is(err, connection.ErrAlreadyExists) {
			err = &connection.ShareConflictError{Name: conn.Name, Owners: []string{conn.Namespace}}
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
func (s *namespaceConnections) removeAll(ctx context.Context, conns []*connection.Connection) error {
	ctx, cancel := store.CleanupContext(ctx)
	defer cancel()
	var errs []error
	for _, conn := range conns {
		st, err := s.storeOf(ctx, conn.Namespace, false)
		if err == nil && st != nil {
			err = st.DeleteConnection(ctx, conn)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("remove connection %q of namespace %s: %w", conn.Name, conn.Namespace, err))
		}
	}
	return errors.Join(errs...)
}

// namespaceNames returns the names of the default namespace and of each
// registered namespace that is not being deleted.
func (s *namespaceConnections) namespaceNames(ctx context.Context) ([]string, error) {
	namespaces, err := s.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("connection store: list namespaces: %w", err)
	}
	names := []string{namespace.DefaultName}
	for _, p := range namespaces {
		if p.Name != namespace.DefaultName && !p.Deleting {
			names = append(names, p.Name)
		}
	}
	return names, nil
}

// requireNamespaces returns ErrInvalid unless each of names is the default
// namespace or a registered namespace, spelled as the registry spells it, that
// is not being deleted.
func (s *namespaceConnections) requireNamespaces(ctx context.Context, names []string) error {
	for _, name := range names {
		if name == namespace.DefaultName {
			continue
		}
		p, err := s.registry.Get(ctx, name)
		if errors.Is(err, namespace.ErrNotFound) || (err == nil && (p.Name != name || p.Deleting)) {
			return fmt.Errorf("%w: namespace %q does not exist", connection.ErrInvalid, name)
		}
		if err != nil {
			return fmt.Errorf("connection store: read namespace %s: %w", name, err)
		}
	}
	return nil
}

// Create of a connection on a shared key holds the namespace lifecycle lock,
// as DeleteApp does, so the key stays until the create ends.
func (s *namespaceConnections) Create(ctx context.Context, conn *connection.Connection) (*connection.Connection, error) {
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
func (s *namespaceConnections) create(ctx context.Context, conn *connection.Connection) (*connection.Connection, error) {
	if conn == nil {
		return s.server.Create(ctx, conn)
	}
	st, err := s.storeOf(ctx, conn.Namespace, true)
	if err != nil {
		return nil, err
	}
	if st == nil {
		return nil, fmt.Errorf("%w: namespace %q does not exist", connection.ErrInvalid, conn.Namespace)
	}
	return st.Create(ctx, conn)
}

func (s *namespaceConnections) Get(ctx context.Context, key connection.Key) (*connection.Connection, error) {
	st, err := s.storeOf(ctx, key.Namespace, false)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.Get(ctx, key)
}

func (s *namespaceConnections) List(ctx context.Context, owner string) ([]*connection.Connection, error) {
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
// default namespace and every registered namespace.
func (s *namespaceConnections) ListAll(ctx context.Context) ([]*connection.Connection, error) {
	var all []*connection.Connection
	notification, err := s.server.Get(ctx, connection.NotificationKey())
	switch {
	case err == nil:
		all = append(all, notification)
	case !errors.Is(err, connection.ErrNotFound):
		return nil, err
	}
	namespaces, err := s.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("connection store: list namespaces: %w", err)
	}
	names := []string{namespace.DefaultName}
	for _, p := range namespaces {
		if p.Name != namespace.DefaultName {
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
			return nil, fmt.Errorf("namespace %s: %w", name, err)
		}
		all = append(all, conns...)
	}
	return all, nil
}

func (s *namespaceConnections) Update(ctx context.Context, key connection.Key, fn func(*connection.Connection) error) (*connection.Connection, error) {
	st, err := s.storeOf(ctx, key.Namespace, false)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.Update(ctx, key, fn)
}

func (s *namespaceConnections) Delete(ctx context.Context, key connection.Key) error {
	st, err := s.storeOf(ctx, key.Namespace, false)
	if err != nil || st == nil {
		return notFound(err, connection.ErrNotFound)
	}
	return st.Delete(ctx, key)
}

func (s *namespaceConnections) TokenState(ctx context.Context, conn *connection.Connection) (*connection.TokenState, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.TokenState(ctx, conn)
}

func (s *namespaceConnections) UpdateTokenState(ctx context.Context, conn *connection.Connection, fn func(*connection.TokenState) error) (*connection.TokenState, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.UpdateTokenState(ctx, conn, fn)
}

func (s *namespaceConnections) Catalog(ctx context.Context, conn *connection.Connection, service string) (*connection.Catalog, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrCatalogNotFound)
	}
	return st.Catalog(ctx, conn, service)
}

func (s *namespaceConnections) SaveCatalog(ctx context.Context, conn *connection.Connection, catalog *connection.Catalog) (*connection.Catalog, error) {
	st, err := s.connStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrNotFound)
	}
	return st.SaveCatalog(ctx, conn, catalog)
}

func (s *namespaceConnections) ModelCatalog(ctx context.Context, conn *connection.Connection) (*connection.ModelCatalog, error) {
	st, err := s.modelCatalogStore(ctx, conn)
	if err != nil || st == nil {
		return nil, notFound(err, connection.ErrCatalogNotFound)
	}
	return st.ModelCatalog(ctx, conn)
}

func (s *namespaceConnections) SaveModelCatalog(ctx context.Context, conn *connection.Connection, catalog *connection.ModelCatalog, held func() error) error {
	st, err := s.modelCatalogStore(ctx, conn)
	if err != nil || st == nil {
		return notFound(err, connection.ErrNotFound)
	}
	return st.SaveModelCatalog(ctx, conn, catalog, held)
}

// modelCatalogStore returns the store of conn's model catalog: the server's
// for a connection on a shared key, whose catalog the key's connections in
// every namespace share, and otherwise that of conn's owner.
func (s *namespaceConnections) modelCatalogStore(ctx context.Context, conn *connection.Connection) (*store.ConnectionStore, error) {
	if conn != nil && conn.App != "" {
		return s.server, nil
	}
	return s.connStore(ctx, conn)
}

// connStore returns the store of conn's owner, or the server's for a nil
// conn, which it refuses.
func (s *namespaceConnections) connStore(ctx context.Context, conn *connection.Connection) (*store.ConnectionStore, error) {
	if conn == nil {
		return s.server, nil
	}
	return s.storeOf(ctx, conn.Namespace, false)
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
// with where the store of the namespace that namespaceOf names for the
// workspace keeps them. The workspace secret.GlobalWorkspace holds the
// connections of DAGs without a workspace label. The notification
// connection, and the connections of a workspace that namespaceOf names no
// namespace for, are left out.
func V2ConnectionDirs(cfg *config.Config, namespaceOf func(workspace string) (string, bool)) ([]V2StateDir, error) {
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
		name, ok := namespaceOf(workspaces[segment])
		if !ok {
			continue
		}
		paths, err := NamespaceStorePaths(cfg, name)
		if err != nil {
			return nil, err
		}
		conns, tokens, catalogs := namespaceConnectionDirs(paths)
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

// WorkspaceConnectionDirs returns the directories where v2 keeps the
// connections of workspace ws, with their token state and tool catalogs,
// each paired with that of the stores on to. secret.GlobalWorkspace is the
// workspace of the connections of DAGs without a workspace label.
func WorkspaceConnectionDirs(cfg *config.Config, ws string, to config.NamespacePaths) []V2StateDir {
	// v2 names a workspace's records by its name with each upper case letter
	// written as "~" and its lower case form.
	var segment strings.Builder
	for _, r := range ws {
		if unicode.IsUpper(r) {
			segment.WriteRune('~')
			r = unicode.ToLower(r)
		}
		segment.WriteRune(r)
	}
	name := escapeSegment(segment.String(), true)
	conns, tokens, catalogs := namespaceConnectionDirs(to)
	return []V2StateDir{
		{V2: filepath.Join(cfg.Paths.DataDir, connectionsDirName, name), Dir: conns},
		{V2: filepath.Join(cfg.Paths.DataDir, connectionTokensDirName, name), Dir: tokens},
		{V2: filepath.Join(cfg.Paths.DataDir, connectionCatalogsDirName, name), Dir: catalogs},
	}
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
