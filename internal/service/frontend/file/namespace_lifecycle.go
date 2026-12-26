// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/api/v1"
	authmodel "github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	filewiki "github.com/dagucloud/dagu/v2/internal/persis/file/wiki"
	"github.com/dagucloud/dagu/v2/internal/runtime/sandboxstep"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/wiki"
)

// settledWikiDirName is the directory in a deleted namespace's state
// directory that takes the wiki history of its in-place pages, so the
// delete removes it with that directory.
const settledWikiDirName = "deleted-wiki"

// namespaceLifecycle creates and deletes the namespaces of a registry on the
// server's stores.
type namespaceLifecycle struct {
	cfg      *config.Config
	server   *persisfile.ServerStores
	registry namespace.Registry
	inPlace  namespace.InPlaceRecords
	delete   persisfile.DeleteNamespaceOptions
}

var _ apiv1.NamespaceLifecycle = (*namespaceLifecycle)(nil)

// NewNamespaceLifecycle returns what creates and deletes the namespaces of the
// registry in paths.data_dir, for a process that serves no API. A delete
// reads the default wiki's folders on disk, and opens its stores only when
// its directory or the history it keeps in paths.data_dir exists then.
func NewNamespaceLifecycle(cfg *config.Config, server *persisfile.ServerStores) (apiv1.NamespaceLifecycle, error) {
	registry := namespaceregistry.New(cfg.Paths.DataDir)
	var wikis *namespaceWikis
	if cfg.Paths.WikiDir != "" {
		wikis = newNamespaceWikis(cfg, registry, nil)
	}
	return newNamespaceLifecycle(cfg, server, registry, wikis, nil, nil), nil
}

// defaultWikiExists reports whether the default wiki's directory, or the
// directory in paths.data_dir that keeps its history, exists.
func defaultWikiExists(cfg *config.Config) (bool, error) {
	if cfg.Paths.WikiDir == "" {
		return false, nil
	}
	if exists, err := dirExists(cfg.Paths.WikiDir); err != nil || exists {
		return exists, err
	}
	dataDir, err := wikiDataDir(cfg)
	if err != nil || dataDir == "" {
		return false, err
	}
	return dirExists(dataDir)
}

// newNamespaceLifecycle returns the lifecycle of registry's namespaces. wikis
// may be nil when there is no default wiki, and users and keys nil to open
// the server's.
func newNamespaceLifecycle(
	cfg *config.Config,
	server *persisfile.ServerStores,
	registry namespace.Registry,
	wikis *namespaceWikis,
	users authmodel.UserStore,
	keys authmodel.APIKeyStore,
) *namespaceLifecycle {
	l := &namespaceLifecycle{
		cfg:      cfg,
		server:   server,
		registry: registry,
		inPlace:  namespaceregistry.New(cfg.Paths.DataDir).InPlace(cfg.Paths.NamespacesDir),
		delete: persisfile.DeleteNamespaceOptions{
			Users:   users,
			APIKeys: keys,
			DeleteSignIns: func(ctx context.Context, p namespace.Namespace) error {
				return storage.DeleteSignIns(ctx, sandboxstep.HostOf(cfg), storage.NamespaceOf(p))
			},
		},
	}
	if wikis != nil {
		l.delete.Wiki = wikis
	}
	return l
}

func (l *namespaceLifecycle) Create(ctx context.Context, in namespace.CreateInput) (namespace.Namespace, error) {
	return persisfile.CreateNamespace(ctx, l.cfg, l.registry, in)
}

func (l *namespaceLifecycle) SetDisplayName(ctx context.Context, id, displayName string) (namespace.Namespace, error) {
	return l.registry.SetDisplayName(ctx, id, displayName)
}

func (l *namespaceLifecycle) Delete(
	ctx context.Context, name string, grantsLock sync.Locker,
) (namespace.Namespace, []authmodel.ServiceAccount, error) {
	opts := l.delete
	opts.GrantsLock = grantsLock
	var accounts []authmodel.ServiceAccount
	opts.ServiceAccountDeleted = func(account authmodel.ServiceAccount) { accounts = append(accounts, account) }
	deleted, err := persisfile.DeleteNamespace(ctx, l.cfg, l.server, l.registry, name, opts)
	return deleted, accounts, err
}

func (l *namespaceLifecycle) State(ctx context.Context, p namespace.Namespace) (api.NamespaceState, error) {
	state, err := l.server.NamespaceState(ctx, p)
	return api.NamespaceState(state), err
}

func (l *namespaceLifecycle) Unattached(ctx context.Context) ([]api.UnattachedStateDir, error) {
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

func (l *namespaceLifecycle) RestoreUnattached(ctx context.Context, name string) (namespace.Namespace, error) {
	return persisfile.RestoreNamespace(ctx, l.cfg, l.registry, name)
}

func (l *namespaceLifecycle) DeleteUnattached(ctx context.Context, name string) error {
	return persisfile.DeleteUnattached(ctx, l.cfg, l.registry, name)
}

func (l *namespaceLifecycle) InPlaceFilesOf(ctx context.Context, names []string) (map[string][]string, error) {
	return l.inPlace.InPlaceFilesOf(ctx, names)
}

var _ persisfile.NamespaceWiki = (*namespaceWikis)(nil)

// InPlacePages reports whether <wiki>/X/, the folder that p, a migrated
// namespace, reads in place, holds pages. The default wiki shows them once
// p is no longer registered.
func (w *namespaceWikis) InPlacePages(ctx context.Context, p namespace.Namespace) (bool, error) {
	if _, err := w.migratedRoots(ctx); err != nil {
		return false, err
	}
	roots, err := w.hiddenFolders(ctx, p)
	if err != nil {
		return false, err
	}
	// Read from disk: the store's page index can lag a page written by
	// another process for as long as it trusts its last check.
	for _, root := range roots {
		holds, err := holdsPages(filepath.Join(w.cfg.Paths.WikiDir, root), root)
		if err != nil {
			return false, fmt.Errorf("read the wiki pages in %s: %w", root, err)
		}
		if holds {
			return true, nil
		}
	}
	return false, nil
}

// hiddenFolders returns the in-place folder of p, a migrated namespace, and
// each other folder of the default wiki directory that the default wiki
// leaves out for p alone: one whose name matches p's workspace name in
// another case, unless another migrated namespace's workspace name matches
// it too.
func (w *namespaceWikis) hiddenFolders(ctx context.Context, p namespace.Namespace) ([]string, error) {
	roots := []string{w.inPlaceRoot(p.MigratedFrom)}
	revealed, err := w.revealedDirs(ctx, p)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(w.cfg.Paths.WikiDir)
	if errors.Is(err, fs.ErrNotExist) {
		return roots, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the wiki directory: %w", err)
	}
	for _, entry := range entries {
		// A link counts as a folder, as a read by page ID follows it.
		folder := entry.IsDir() || entry.Type()&fs.ModeSymlink != 0
		if folder && revealed(entry.Name()) && !slices.Contains(roots, entry.Name()) {
			roots = append(roots, entry.Name())
		}
	}
	return roots, nil
}

// holdsPages reports whether dir, the folder of the wiki path id, holds a
// page that the wiki shows, a regular .md file whose page ID and folders'
// page IDs are valid, or a symbolic link, which a read may follow to pages.
func holdsPages(dir, id string) (bool, error) {
	if wiki.ValidatePageID(id) != nil {
		return false, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case entry.Type()&fs.ModeSymlink != 0:
			// A read by page ID follows a link, so the pages it may lead
			// to count, whatever lists show.
			if wiki.ValidatePageID(id+"/"+strings.TrimSuffix(name, ".md")) == nil {
				return true, nil
			}
		case entry.IsDir():
			if holds, err := holdsPages(filepath.Join(dir, name), id+"/"+name); holds || err != nil {
				return holds, err
			}
		// A file system that ignores case finds runbook.MD for runbook.
		case entry.Type().IsRegular() && strings.EqualFold(filepath.Ext(name), ".md"):
			if wiki.ValidatePageID(id+"/"+strings.TrimSuffix(name, filepath.Ext(name))) == nil {
				return true, nil
			}
		}
	}
	return false, nil
}

// SettleHistory moves the history that the default wiki's stores keep for
// p's in-place pages into an empty store in p's state directory, so that
// removing p's directories removes it all. The store starts empty, so no
// attachment stays behind for a name it already holds.
func (w *namespaceWikis) SettleHistory(ctx context.Context, p namespace.Namespace) error {
	if _, err := w.migratedRoots(ctx); err != nil {
		return err
	}
	shared := w.shared
	if shared == nil {
		// Opening the stores makes the wiki directory, so a wiki with no
		// directory and no history has nothing to move.
		exists, err := defaultWikiExists(w.cfg)
		if err != nil || !exists {
			return err
		}
		if shared, err = newWikiStore(w.cfg); err != nil {
			return err
		}
	}
	paths, err := persisfile.NamespaceStorePaths(w.cfg, p.Name)
	if err != nil {
		return err
	}
	dir := filepath.Join(paths.OtherStateDir, settledWikiDirName)
	if err := fileutil.RemoveAll(dir); err != nil {
		return fmt.Errorf("clear %s: %w", dir, err)
	}
	revealed, err := w.revealedDirs(ctx, p)
	if err != nil {
		return err
	}
	// A move drops the folder from each page ID, so folders that differ
	// only in case, as ops/ and OPS/ on a file system that tells them
	// apart, each move to a store of their own, or their pages' history
	// would meet.
	moved := make(map[string]bool)
	for pass := 0; ; pass++ {
		var folder string
		inRoot := func(dir string) bool {
			if folder == "" && revealed(dir) && !moved[dir] {
				folder = dir
			}
			return dir == folder
		}
		storeDir := filepath.Join(dir, strconv.Itoa(pass))
		historyDir := filepath.Join(storeDir, "history")
		store, err := filewiki.New(filepath.Join(storeDir, "pages"),
			filewiki.WithDataDir(historyDir), filewiki.WithMetadataDir(historyDir))
		if err != nil {
			return fmt.Errorf("wiki store in %s: %w", storeDir, err)
		}
		if err := shared.MoveHistory(ctx, inRoot, store); err != nil {
			return err
		}
		if folder == "" {
			return nil
		}
		moved[folder] = true
	}
}

// revealedDirs returns whether a folder of the default wiki directory is
// one whose history goes with p, a migrated namespace: its in-place folder,
// and, unless another migrated namespace's workspace name matches p's in
// another case, each folder matching it in any case, which the default
// wiki shows once p is gone.
func (w *namespaceWikis) revealedDirs(ctx context.Context, p namespace.Namespace) (func(dir string) bool, error) {
	namespaces, err := w.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the namespace registry: %w", err)
	}
	for _, other := range namespaces {
		if other.ID != p.ID && strings.EqualFold(other.MigratedFrom, p.MigratedFrom) {
			return w.inPlaceDirs(p.MigratedFrom), nil
		}
	}
	return func(dir string) bool { return strings.EqualFold(dir, p.MigratedFrom) }, nil
}
