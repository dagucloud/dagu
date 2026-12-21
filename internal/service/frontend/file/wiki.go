// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/pagination"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	filewiki "github.com/dagucloud/dagu/v2/internal/persis/file/wiki"
	"github.com/dagucloud/dagu/v2/internal/textsearch"
	"github.com/dagucloud/dagu/v2/internal/wiki"
)

const (
	// namespaceWikiDirName is the wiki directory in a namespace's DAG directory,
	// and the directory of its revisions and page metadata in the namespace's
	// state directory.
	namespaceWikiDirName = "wiki"
	// pageFileExt is the extension of a wiki page file.
	pageFileExt = ".md"
	// migratedWikiCheckInterval bounds how often the registry is read for
	// the namespaces that migration made. Every process checks the registry
	// for changes as often.
	migratedWikiCheckInterval = 5 * time.Second
)

// namespaceWikis opens the wiki of each namespace while namespaces are on:
//
//	default namespace   the default wiki directory, less <wiki>/X/ of each
//	                  namespace X that migration made
//	migrated X        <wiki>/X/ in place, until <namespaces_dir>/X/wiki/ exists
//	any other         wiki/ in its DAG directory, with its revisions and page
//	                  metadata in its state directory
type namespaceWikis struct {
	cfg      *config.Config
	registry namespace.Registry
	// shared is the store of the default wiki directory.
	shared   *filewiki.Store
	defaults *wikiView
	// foldCase reports whether the file system of the default wiki directory
	// ignores letter case, so that names differing only in case name one
	// directory.
	foldCase bool

	mu        sync.Mutex
	checkedAt time.Time
	migrated  []string
	// onDisk maps the v2 workspace name of each migrated namespace to the
	// spelling its directory has on disk.
	onDisk map[string]string
	// own holds the stores of namespaces with wiki directories of their own,
	// keyed by namespace ID.
	own map[string]*filewiki.Store
	// opening holds a lock per namespace ID, so opening one namespace's store,
	// which can move its wiki history, holds up no other namespace's wiki.
	opening map[string]*sync.Mutex
}

func newNamespaceWikis(cfg *config.Config, registry namespace.Registry, shared *filewiki.Store) *namespaceWikis {
	w := &namespaceWikis{
		cfg:      cfg,
		registry: registry,
		shared:   shared,
		// The probe looks up the wiki directory's name in its parent, so it
		// tests the file system that holds the wiki directory, such as a
		// mounted DAGs directory, rather than the one above it.
		foldCase: fileutil.IsCaseInsensitiveFS(filepath.Join(cfg.Paths.WikiDir, "x")),
		own:      make(map[string]*filewiki.Store),
		opening:  make(map[string]*sync.Mutex),
	}
	w.defaults = &wikiView{store: shared, excluded: w.migratedRoots}
	return w
}

// storeOf returns the wiki of p, a registered namespace.
func (w *namespaceWikis) storeOf(ctx context.Context, p namespace.Namespace) (wiki.PageStore, error) {
	if strings.EqualFold(p.Name, namespace.DefaultName) {
		return w.defaults, nil
	}
	// Drops the stores of namespaces the registry no longer holds.
	if _, err := w.migratedRoots(ctx); err != nil {
		return nil, err
	}
	paths, err := persisfile.NamespaceStorePaths(w.cfg, p.Name)
	if err != nil {
		return nil, err
	}
	dir, inPlace, err := persisfile.NamespaceWikiDir(w.cfg, p)
	if err != nil {
		return nil, err
	}
	if inPlace {
		return &wikiView{store: w.shared, root: w.inPlaceRoot(p.MigratedFrom)}, nil
	}
	return w.ownStore(ctx, p, paths, dir)
}

func (w *namespaceWikis) ownStore(ctx context.Context, p namespace.Namespace, paths config.NamespacePaths, dir string) (wiki.PageStore, error) {
	opening := w.openingLock(p.ID)
	opening.Lock()
	defer opening.Unlock()
	// A store writes its directory, which must not bring back the DAG
	// directory of a missing namespace, also when the store was opened
	// before that directory went away.
	exists, err := dirExists(paths.DAGsDir)
	if err != nil {
		return nil, err
	}
	if !exists {
		return missingWiki{
			err: fmt.Errorf("namespace %q has no DAG directory %s: %w", p.Name, paths.DAGsDir, os.ErrNotExist),
		}, nil
	}
	if store := w.cachedStore(p.ID); store != nil {
		return store, nil
	}
	stateDir := filepath.Join(paths.OtherStateDir, namespaceWikiDirName)
	store, err := filewiki.New(dir, filewiki.WithDataDir(stateDir), filewiki.WithMetadataDir(stateDir))
	if err != nil {
		return nil, fmt.Errorf("wiki store of namespace %q: %w", p.Name, err)
	}
	if p.MigratedFrom != "" {
		// The pages' history follows them out of the default wiki directory.
		// The store is kept only once it holds that history, so a move that
		// fails is tried again on the next open.
		inRoot := w.inPlaceDirs(p.MigratedFrom)
		if err := w.shared.MoveHistory(ctx, inRoot, store); err != nil {
			return nil, fmt.Errorf("move the wiki history of namespace %q: %w", p.Name, err)
		}
		w.warnLeftPages(ctx, p, inRoot)
	}
	w.mu.Lock()
	w.own[p.ID] = store
	w.mu.Unlock()
	return store, nil
}

func (w *namespaceWikis) openingLock(id string) *sync.Mutex {
	w.mu.Lock()
	defer w.mu.Unlock()
	lock, ok := w.opening[id]
	if !ok {
		lock = new(sync.Mutex)
		w.opening[id] = lock
	}
	return lock
}

func (w *namespaceWikis) cachedStore(id string) *filewiki.Store {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.own[id]
}

// inPlaceDirs returns a function that reports whether a top-level directory
// of the default wiki directory holds the pages of the migrated namespace from
// workspace name, by the rule inPlaceRoot follows. Call it after
// migratedRoots.
func (w *namespaceWikis) inPlaceDirs(name string) func(dir string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if inAnyCase(name, slices.Collect(maps.Keys(w.onDisk)), w.foldCase) {
		return func(dir string) bool { return strings.EqualFold(dir, name) }
	}
	return func(dir string) bool { return dir == name }
}

// inAnyCase reports whether the in-place directory of the migrated namespace
// from workspace name matches name without regard to case. It does only on
// a file system that ignores case, where such names are one directory, and
// only while no other of names differs from name only in case. Otherwise
// the directory is spelled exactly as name. The rule cannot follow the
// directories on disk, since moving the namespace's own directory away
// leaves the others.
func inAnyCase(name string, names []string, foldCase bool) bool {
	return foldCase && !slices.ContainsFunc(names, func(other string) bool {
		return other != name && strings.EqualFold(other, name)
	})
}

// warnLeftPages logs the pages left in the v2 wiki directory of p, a
// migrated namespace with a wiki directory of its own. Those pages show in no
// namespace's wiki.
func (w *namespaceWikis) warnLeftPages(ctx context.Context, p namespace.Namespace, inRoot func(dir string) bool) {
	dirs, err := w.wikiDirNames([]string{p.MigratedFrom})
	if err != nil {
		logger.Warn(ctx, "Failed to look for wiki pages left behind", tag.Name(p.Name), tag.Error(err))
		return
	}
	for _, dir := range dirs {
		if !inRoot(dir) {
			continue
		}
		path := filepath.Join(w.cfg.Paths.WikiDir, dir)
		count, err := countPages(path)
		if err != nil {
			logger.Warn(ctx, "Failed to look for wiki pages left behind", tag.Name(p.Name), tag.Dir(path), tag.Error(err))
			continue
		}
		if count > 0 {
			logger.Warn(ctx, "Wiki pages left in the v2 directory show in no namespace's wiki; move them to the namespace's wiki directory",
				tag.Name(p.Name), tag.Dir(path), tag.Count(count))
		}
	}
}

// countPages returns the number of page files under dir, outside the hidden
// directories, which hold no pages.
func countPages(dir string) (int, error) {
	count := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != dir && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() && strings.HasSuffix(d.Name(), pageFileExt) {
			count++
		}
		return nil
	})
	return count, err
}

// migratedRoots returns the v2 workspace names of the namespaces that
// migration made, whose directories under the default wiki directory are
// theirs, and the spellings those directories have on disk. It reads the
// registry and that directory at most once per check interval.
func (w *namespaceWikis) migratedRoots(ctx context.Context) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.checkedAt.IsZero() && time.Since(w.checkedAt) < migratedWikiCheckInterval {
		return w.migrated, nil
	}
	namespaces, err := w.registry.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the namespace registry: %w", err)
	}
	var names []string
	live := make(map[string]bool, len(namespaces))
	for _, p := range namespaces {
		if p.MigratedFrom != "" {
			names = append(names, p.MigratedFrom)
		}
		if !p.Deleting {
			live[p.ID] = true
		}
	}
	for id := range w.own {
		if !live[id] {
			delete(w.own, id)
		}
	}
	for id := range w.opening {
		if !live[id] {
			delete(w.opening, id)
		}
	}
	dirs, err := w.wikiDirNames(names)
	if err != nil {
		return nil, err
	}
	// Listing and search exclude by the spelling a directory has on disk.
	roots := slices.Clone(names)
	onDisk := make(map[string]string, len(names))
	for _, name := range names {
		onDisk[name] = name
		if inAnyCase(name, names, w.foldCase) {
			onDisk[name] = diskSpelling(name, dirs)
		}
		for _, dir := range dirs {
			if strings.EqualFold(dir, name) && !slices.Contains(roots, dir) {
				roots = append(roots, dir)
			}
		}
	}
	w.migrated, w.onDisk, w.checkedAt = roots, onDisk, time.Now()
	return roots, nil
}

// inPlaceRoot returns the directory under the default wiki directory that
// holds the pages of the migrated namespace from workspace name: the one on
// disk that matches name without regard to case when inAnyCase says so, and
// otherwise the one spelled as name. Call it after migratedRoots.
func (w *namespaceWikis) inPlaceRoot(name string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if dir, ok := w.onDisk[name]; ok {
		return dir
	}
	return name
}

// wikiDirNames returns the directories at the top of the default wiki
// directory, or none when no namespace needs them.
func (w *namespaceWikis) wikiDirNames(names []string) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	entries, err := os.ReadDir(w.cfg.Paths.WikiDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the wiki directory: %w", err)
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, entry.Name())
		}
	}
	return dirs, nil
}

// diskSpelling returns name when dirs holds it as spelled, else the one
// directory that matches it without regard to case, else name.
func diskSpelling(name string, dirs []string) string {
	if slices.Contains(dirs, name) {
		return name
	}
	var match string
	for _, dir := range dirs {
		if strings.EqualFold(dir, name) {
			if match != "" {
				return name
			}
			match = dir
		}
	}
	if match == "" {
		return name
	}
	return match
}

func dirExists(path string) (bool, error) {
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", path, err)
	}
	return info.IsDir(), nil
}

// wikiView presents part of a wiki store as a wiki of its own, with page
// IDs relative to that part. With a root, it holds the pages under the root.
// Without one, it holds every page outside the roots that excluded returns,
// which other namespaces own, compared without regard to case.
//
// A read of a path outside the view finds nothing, and a write to one
// conflicts with the pages there.
type wikiView struct {
	store    wiki.PageStore
	root     string
	excluded func(context.Context) ([]string, error)
}

var _ wiki.PageStore = (*wikiView)(nil)

// stored returns the store's ID of the page id, and false when id lies
// outside the view.
func (v *wikiView) stored(ctx context.Context, id string) (string, bool, error) {
	if v.root != "" {
		return v.root + "/" + id, true, nil
	}
	roots, err := v.excluded(ctx)
	if err != nil {
		return "", false, err
	}
	return id, !ownedElsewhere(id, roots), nil
}

// relative returns a function that gives the view's ID of a store's page
// ID, and false when the page lies outside the view.
func (v *wikiView) relative(ctx context.Context) (func(id string) (string, bool), error) {
	if v.root != "" {
		return func(id string) (string, bool) {
			rel, ok := strings.CutPrefix(id, v.root+"/")
			return rel, ok && rel != ""
		}, nil
	}
	roots, err := v.excluded(ctx)
	if err != nil {
		return nil, err
	}
	return func(id string) (string, bool) {
		return id, !ownedElsewhere(id, roots)
	}, nil
}

// scope returns the store's path prefix and excluded paths for a query of
// the view under prefix that excludes the paths in excluded.
func (v *wikiView) scope(ctx context.Context, prefix string, excluded []string) (string, []string, error) {
	prefix = cleanPrefix(prefix)
	if v.root == "" {
		roots, err := v.excluded(ctx)
		if err != nil {
			return "", nil, err
		}
		return prefix, append(slices.Clone(excluded), roots...), nil
	}
	scoped := make([]string, 0, len(excluded))
	for _, path := range excluded {
		scoped = append(scoped, v.root+"/"+path)
	}
	if prefix == "" {
		return v.root, scoped, nil
	}
	return v.root + "/" + prefix, scoped, nil
}

// cleanPrefix spells a path prefix as the store reads it.
func cleanPrefix(prefix string) string {
	return strings.Trim(strings.TrimSpace(prefix), "/")
}

func ownedElsewhere(id string, roots []string) bool {
	first, _, _ := strings.Cut(id, "/")
	return slices.ContainsFunc(roots, func(root string) bool {
		return strings.EqualFold(first, root)
	})
}

func (v *wikiView) List(ctx context.Context, opts wiki.ListPagesOptions) (*pagination.PaginatedResult[*wiki.PageTreeNode], error) {
	var err error
	if opts.PathPrefix, opts.ExcludePathRoots, err = v.scope(ctx, opts.PathPrefix, opts.ExcludePathRoots); err != nil {
		return nil, err
	}
	return v.store.List(ctx, opts)
}

func (v *wikiView) ListFlat(ctx context.Context, opts wiki.ListPagesOptions) (*pagination.PaginatedResult[wiki.PageMetadata], error) {
	var err error
	if opts.PathPrefix, opts.ExcludePathRoots, err = v.scope(ctx, opts.PathPrefix, opts.ExcludePathRoots); err != nil {
		return nil, err
	}
	return v.store.ListFlat(ctx, opts)
}

func (v *wikiView) Get(ctx context.Context, id string) (*wiki.Page, error) {
	storedID, ok, err := v.stored(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, wiki.ErrPageNotFound
	}
	page, err := v.store.Get(ctx, storedID)
	if err != nil {
		return nil, err
	}
	page.ID = id
	return page, nil
}

func (v *wikiView) Create(ctx context.Context, id, content string) error {
	return v.write(ctx, id, func(storedID string) error {
		return v.store.Create(ctx, storedID, content)
	})
}

func (v *wikiView) Update(ctx context.Context, id, content string) error {
	return v.write(ctx, id, func(storedID string) error {
		return v.store.Update(ctx, storedID, content)
	})
}

func (v *wikiView) Delete(ctx context.Context, id string) error {
	return v.write(ctx, id, func(storedID string) error {
		return v.store.Delete(ctx, storedID)
	})
}

// write calls fn with the store's ID of id, or refuses a path outside the
// view.
func (v *wikiView) write(ctx context.Context, id string, fn func(storedID string) error) error {
	storedID, ok, err := v.stored(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return wiki.ErrPagePathConflict
	}
	return fn(storedID)
}

func (v *wikiView) DeleteBatch(ctx context.Context, ids []string) ([]string, []wiki.DeleteError, error) {
	var failed []wiki.DeleteError
	storedIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		storedID, ok, err := v.stored(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			failed = append(failed, wiki.DeleteError{ID: id, Error: wiki.ErrPagePathConflict.Error()})
			continue
		}
		storedIDs = append(storedIDs, storedID)
	}
	if len(storedIDs) == 0 {
		return nil, failed, nil
	}
	deleted, storeFailed, err := v.store.DeleteBatch(ctx, storedIDs)
	if err != nil {
		return nil, nil, err
	}
	for i, id := range deleted {
		deleted[i] = v.trimRoot(id)
	}
	for _, f := range storeFailed {
		failed = append(failed, wiki.DeleteError{ID: v.trimRoot(f.ID), Error: f.Error})
	}
	return deleted, failed, nil
}

// trimRoot returns the view's ID of a store's ID that the view passed to
// the store.
func (v *wikiView) trimRoot(id string) string {
	if v.root == "" {
		return id
	}
	return strings.TrimPrefix(id, v.root+"/")
}

func (v *wikiView) Rename(ctx context.Context, oldID, newID string) error {
	return v.write(ctx, oldID, func(storedOld string) error {
		return v.write(ctx, newID, func(storedNew string) error {
			return v.store.Rename(ctx, storedOld, storedNew)
		})
	})
}

func (v *wikiView) Backlinks(ctx context.Context, target, pathPrefix string) ([]wiki.PageMetadata, error) {
	// A scheme target such as dag:name is matched as it is.
	if !strings.Contains(target, ":") {
		storedTarget, ok, err := v.stored(ctx, target)
		if err != nil || !ok {
			return nil, err
		}
		target = storedTarget
	}
	prefix, _, err := v.scope(ctx, pathPrefix, nil)
	if err != nil {
		return nil, err
	}
	relative, err := v.relative(ctx)
	if err != nil {
		return nil, err
	}
	results, err := v.store.Backlinks(ctx, target, prefix)
	if err != nil {
		return nil, err
	}
	// A link resolves in the namespace of the page that holds it.
	inView := results[:0]
	for _, m := range results {
		if id, ok := relative(m.ID); ok {
			m.ID = id
			inView = append(inView, m)
		}
	}
	return inView, nil
}

func (v *wikiView) ListRevisions(ctx context.Context, id string) ([]wiki.PageRevision, error) {
	storedID, ok, err := v.stored(ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	return v.store.ListRevisions(ctx, storedID)
}

func (v *wikiView) GetRevision(ctx context.Context, id, rev string) (*wiki.PageRevision, error) {
	storedID, ok, err := v.stored(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, wiki.ErrPageRevisionNotFound
	}
	return v.store.GetRevision(ctx, storedID, rev)
}

func (v *wikiView) PutAttachment(ctx context.Context, id, name string, content io.Reader) (*wiki.PageAttachment, error) {
	var attachment *wiki.PageAttachment
	err := v.write(ctx, id, func(storedID string) error {
		var err error
		attachment, err = v.store.PutAttachment(ctx, storedID, name, content)
		return err
	})
	return attachment, err
}

func (v *wikiView) OpenAttachment(ctx context.Context, id, name string) (io.ReadCloser, *wiki.PageAttachment, error) {
	storedID, ok, err := v.stored(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if !ok {
		return nil, nil, wiki.ErrPageAttachmentNotFound
	}
	return v.store.OpenAttachment(ctx, storedID, name)
}

func (v *wikiView) Search(ctx context.Context, query string) ([]*wiki.PageSearchResult, error) {
	relative, err := v.relative(ctx)
	if err != nil {
		return nil, err
	}
	results, err := v.store.Search(ctx, query)
	if err != nil {
		return nil, err
	}
	inView := results[:0]
	for _, r := range results {
		if id, ok := relative(r.ID); ok {
			r.ID = id
			inView = append(inView, r)
		}
	}
	return inView, nil
}

func (v *wikiView) SearchCursor(ctx context.Context, opts wiki.SearchPagesOptions) (*pagination.CursorResult[wiki.PageSearchResult], error) {
	var err error
	if opts.PathPrefix, opts.ExcludePathRoots, err = v.scope(ctx, opts.PathPrefix, opts.ExcludePathRoots); err != nil {
		return nil, err
	}
	return v.store.SearchCursor(ctx, opts)
}

func (v *wikiView) SearchMatches(ctx context.Context, id string, opts wiki.SearchPageMatchesOptions) (*pagination.CursorResult[*textsearch.Match], error) {
	full := id
	if prefix := cleanPrefix(opts.PathPrefix); prefix != "" {
		full = prefix + "/" + id
	}
	_, ok, err := v.stored(ctx, full)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, wiki.ErrPageNotFound
	}
	if opts.PathPrefix, _, err = v.scope(ctx, opts.PathPrefix, nil); err != nil {
		return nil, err
	}
	return v.store.SearchMatches(ctx, id, opts)
}

func (v *wikiView) PathExists(ctx context.Context, id string) (pageExists, directoryExists bool, err error) {
	storedID, ok, err := v.stored(ctx, id)
	if err != nil || !ok {
		return false, false, err
	}
	return v.store.PathExists(ctx, storedID)
}

func (v *wikiView) ExactDirectoryExists(ctx context.Context, id string) (bool, error) {
	storedID, ok, err := v.stored(ctx, id)
	if err != nil || !ok {
		return false, err
	}
	return v.store.ExactDirectoryExists(ctx, storedID)
}

// namespaceWiki is the wiki of one registered namespace. Each call opens the
// namespace's wiki again, so a migrated namespace moves to its own wiki
// directory as soon as that directory exists.
type namespaceWiki struct {
	wikis     *namespaceWikis
	namespace namespace.Namespace
}

// dirOf returns the wiki directory in the DAG directory of p, a registered
// namespace other than the default one, whether or not it exists. The pages
// of a namespace migrated from a v2 workspace stay in the default wiki
// directory until that directory appears.
func (w *namespaceWikis) dirOf(_ context.Context, p namespace.Namespace) (string, error) {
	paths, err := persisfile.NamespaceStorePaths(w.cfg, p.Name)
	if err != nil {
		return "", err
	}
	return filepath.Join(paths.DAGsDir, namespaceWikiDirName), nil
}

// namespaceStore returns the wiki of p, a registered namespace.
func (w *namespaceWikis) namespaceStore(p namespace.Namespace) wiki.PageStore {
	return namespaceWiki{wikis: w, namespace: p}
}

func (p namespaceWiki) store(ctx context.Context) (wiki.PageStore, error) {
	return p.wikis.storeOf(ctx, p.namespace)
}

func (p namespaceWiki) List(ctx context.Context, opts wiki.ListPagesOptions) (*pagination.PaginatedResult[*wiki.PageTreeNode], error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.List(ctx, opts)
}

func (p namespaceWiki) ListFlat(ctx context.Context, opts wiki.ListPagesOptions) (*pagination.PaginatedResult[wiki.PageMetadata], error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListFlat(ctx, opts)
}

func (p namespaceWiki) Get(ctx context.Context, id string) (*wiki.Page, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

func (p namespaceWiki) Create(ctx context.Context, id, content string) error {
	s, err := p.store(ctx)
	if err != nil {
		return err
	}
	return s.Create(ctx, id, content)
}

func (p namespaceWiki) Update(ctx context.Context, id, content string) error {
	s, err := p.store(ctx)
	if err != nil {
		return err
	}
	return s.Update(ctx, id, content)
}

func (p namespaceWiki) Delete(ctx context.Context, id string) error {
	s, err := p.store(ctx)
	if err != nil {
		return err
	}
	return s.Delete(ctx, id)
}

func (p namespaceWiki) DeleteBatch(ctx context.Context, ids []string) ([]string, []wiki.DeleteError, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, nil, err
	}
	return s.DeleteBatch(ctx, ids)
}

func (p namespaceWiki) Rename(ctx context.Context, oldID, newID string) error {
	s, err := p.store(ctx)
	if err != nil {
		return err
	}
	return s.Rename(ctx, oldID, newID)
}

func (p namespaceWiki) Backlinks(ctx context.Context, target, pathPrefix string) ([]wiki.PageMetadata, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.Backlinks(ctx, target, pathPrefix)
}

func (p namespaceWiki) ListRevisions(ctx context.Context, id string) ([]wiki.PageRevision, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.ListRevisions(ctx, id)
}

func (p namespaceWiki) GetRevision(ctx context.Context, id, rev string) (*wiki.PageRevision, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.GetRevision(ctx, id, rev)
}

func (p namespaceWiki) PutAttachment(ctx context.Context, id, name string, content io.Reader) (*wiki.PageAttachment, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.PutAttachment(ctx, id, name, content)
}

func (p namespaceWiki) OpenAttachment(ctx context.Context, id, name string) (io.ReadCloser, *wiki.PageAttachment, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, nil, err
	}
	return s.OpenAttachment(ctx, id, name)
}

func (p namespaceWiki) Search(ctx context.Context, query string) ([]*wiki.PageSearchResult, error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.Search(ctx, query)
}

func (p namespaceWiki) SearchCursor(ctx context.Context, opts wiki.SearchPagesOptions) (*pagination.CursorResult[wiki.PageSearchResult], error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.SearchCursor(ctx, opts)
}

func (p namespaceWiki) SearchMatches(ctx context.Context, id string, opts wiki.SearchPageMatchesOptions) (*pagination.CursorResult[*textsearch.Match], error) {
	s, err := p.store(ctx)
	if err != nil {
		return nil, err
	}
	return s.SearchMatches(ctx, id, opts)
}

func (p namespaceWiki) PathExists(ctx context.Context, id string) (bool, bool, error) {
	s, err := p.store(ctx)
	if err != nil {
		return false, false, err
	}
	return s.PathExists(ctx, id)
}

func (p namespaceWiki) ExactDirectoryExists(ctx context.Context, id string) (bool, error) {
	s, err := p.store(ctx)
	if err != nil {
		return false, err
	}
	return s.ExactDirectoryExists(ctx, id)
}

// missingWiki is the wiki of a namespace whose DAG directory does not exist.
// It has no pages, and a create fails with err, since writing a page would
// make the directory again.
type missingWiki struct {
	err error
}

var _ wiki.PageStore = missingWiki{}

func (missingWiki) List(_ context.Context, opts wiki.ListPagesOptions) (*pagination.PaginatedResult[*wiki.PageTreeNode], error) {
	result := pagination.NewPaginatedResult([]*wiki.PageTreeNode{}, 0, pagination.NewPaginator(opts.Page, opts.PerPage))
	return &result, nil
}

func (missingWiki) ListFlat(_ context.Context, opts wiki.ListPagesOptions) (*pagination.PaginatedResult[wiki.PageMetadata], error) {
	result := pagination.NewPaginatedResult([]wiki.PageMetadata{}, 0, pagination.NewPaginator(opts.Page, opts.PerPage))
	return &result, nil
}

func (missingWiki) Get(context.Context, string) (*wiki.Page, error) {
	return nil, wiki.ErrPageNotFound
}

func (m missingWiki) Create(context.Context, string, string) error {
	return m.err
}

func (missingWiki) Update(context.Context, string, string) error {
	return wiki.ErrPageNotFound
}

func (missingWiki) Delete(context.Context, string) error {
	return wiki.ErrPageNotFound
}

func (missingWiki) DeleteBatch(_ context.Context, ids []string) ([]string, []wiki.DeleteError, error) {
	failed := make([]wiki.DeleteError, 0, len(ids))
	for _, id := range ids {
		failed = append(failed, wiki.DeleteError{ID: id, Error: wiki.ErrPageNotFound.Error()})
	}
	return nil, failed, nil
}

func (missingWiki) Rename(context.Context, string, string) error {
	return wiki.ErrPageNotFound
}

func (missingWiki) Backlinks(context.Context, string, string) ([]wiki.PageMetadata, error) {
	return nil, nil
}

func (missingWiki) ListRevisions(context.Context, string) ([]wiki.PageRevision, error) {
	return nil, wiki.ErrPageNotFound
}

func (missingWiki) GetRevision(context.Context, string, string) (*wiki.PageRevision, error) {
	return nil, wiki.ErrPageNotFound
}

func (missingWiki) PutAttachment(context.Context, string, string, io.Reader) (*wiki.PageAttachment, error) {
	return nil, wiki.ErrPageNotFound
}

func (missingWiki) OpenAttachment(context.Context, string, string) (io.ReadCloser, *wiki.PageAttachment, error) {
	return nil, nil, wiki.ErrPageNotFound
}

func (missingWiki) Search(context.Context, string) ([]*wiki.PageSearchResult, error) {
	return nil, nil
}

func (missingWiki) SearchCursor(context.Context, wiki.SearchPagesOptions) (*pagination.CursorResult[wiki.PageSearchResult], error) {
	return &pagination.CursorResult[wiki.PageSearchResult]{Items: []wiki.PageSearchResult{}}, nil
}

func (missingWiki) SearchMatches(context.Context, string, wiki.SearchPageMatchesOptions) (*pagination.CursorResult[*textsearch.Match], error) {
	return nil, wiki.ErrPageNotFound
}

func (missingWiki) PathExists(context.Context, string) (bool, bool, error) {
	return false, false, nil
}

func (missingWiki) ExactDirectoryExists(context.Context, string) (bool, error) {
	return false, nil
}
