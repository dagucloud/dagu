// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dag

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	"github.com/dagucloud/dagu/v3/internal/persis/file/dag/dagindex"
	indexv1 "github.com/dagucloud/dagu/v3/proto/index/v1"
)

type catalog struct {
	entries []*indexv1.DAGIndexEntry
	byStem  map[string]*indexv1.DAGIndexEntry
	errors  []string
	// conflictedStems holds the stems of the entries left out because
	// another entry has the same file name or DAG name.
	conflictedStems map[string]struct{}
	// skippedLinks holds the stems of file symlinks that discovery passed
	// over because they lead out of the DAG directory.
	skippedLinks map[string]struct{}
}

// catalogKey names a store's catalog in a DAG lookup scope.
type catalogKey struct {
	store              *Store
	includeSearchPaths bool
}

// loadCatalog lists the store's DAGs, once per DAG lookup scope of ctx.
func (store *Store) loadCatalog(ctx context.Context, includeSearchPaths bool) (*catalog, error) {
	return persis.SharedDAGLookup(ctx, catalogKey{store, includeSearchPaths}, func() (*catalog, error) {
		return store.scanCatalog(ctx, includeSearchPaths)
	})
}

// recentCatalogCache holds the catalog of recentCatalog's last scan. Readers share it and do not change it.
type recentCatalogCache struct {
	writes atomic.Uint64 // Writes through the store, counted even if the index file cannot be removed

	mu            sync.Mutex
	index         os.FileInfo
	scannedAt     time.Time
	scannedWrites uint64 // Value of writes before the scan
	catalog       *catalog
}

// recentCatalog returns a catalog up to maxAge old, unless the store or index file changed or the file that stem names is gone.
func (store *Store) recentCatalog(ctx context.Context, stem string, maxAge time.Duration) (*catalog, error) {
	recent := &store.recent
	recent.mu.Lock()
	defer recent.mu.Unlock()

	writes := recent.writes.Load()
	if recent.catalog != nil && recent.scannedWrites == writes &&
		time.Since(recent.scannedAt) < maxAge && store.holds(recent.catalog, stem) {
		if info, err := os.Stat(store.indexPath); err == nil && sameIndexFile(recent.index, info) {
			return recent.catalog, nil
		}
	}

	recent.catalog = nil
	scannedAt := time.Now()
	// Not loadCatalog, whose listing may be as old as the DAG lookup scope of ctx.
	current, err := store.scanCatalog(ctx, false)
	if err != nil {
		return nil, err
	}
	if info, err := os.Stat(store.indexPath); err == nil {
		// As savedIndexCache.put does, read the identity now for Windows.
		_ = os.SameFile(info, info)
		recent.index, recent.scannedAt, recent.scannedWrites, recent.catalog = info, scannedAt, writes, current
	}
	return current, nil
}

// holds reports whether the file that stem names in current, if any, exists.
func (store *Store) holds(current *catalog, stem string) bool {
	entry, ok := current.byStem[stem]
	return !ok || fileExists(filepath.Join(store.baseDir, filepath.FromSlash(entry.FilePath)))
}

func (store *Store) scanCatalog(ctx context.Context, includeSearchPaths bool) (*catalog, error) {
	scannedAt := time.Now()
	recorded, err := store.recordedInPlace(ctx)
	if err != nil {
		return nil, err
	}
	inPlace, inPlaceErrors := store.filesInPlace(recorded)
	scan, err := Discover(store.baseDir, store.discoveryOptions(store.recursive))
	// A namespace's DAG directory may not exist: migration leaves a namespace
	// whose files run in place without one, and a missing namespace has lost
	// its own. Such a namespace has only its files that run in place, and no
	// DAG while those are absent.
	if errors.Is(err, fs.ErrNotExist) && store.namespace != nil {
		scan, err = DiscoveryResult{}, nil
	}
	if err != nil {
		return nil, err
	}
	files, err := store.withoutOthersInPlace(ctx, store.withoutBaseConfig(scan.Files))
	if err != nil {
		return nil, err
	}

	entries, err := store.loadIndexInPlace(ctx, files, inPlace, recorded, scannedAt)
	if err != nil {
		return nil, err
	}
	allErrors := slices.Concat(scan.Errors, inPlaceErrors)

	if includeSearchPaths && len(store.searchPaths) > 1 {
		flags, err := store.readSuspendFlags(ctx)
		if err != nil {
			return nil, err
		}
		for _, searchPath := range store.searchPaths[1:] {
			altScan, err := Discover(searchPath, store.discoveryOptions(store.recursive))
			// A search directory that does not exist, such as a library
			// directory never created, holds no DAGs.
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			allErrors = append(allErrors, altScan.Errors...)
			altScan.Files = store.withoutBaseConfig(altScan.Files)
			altFiles := make([]dagindex.YAMLFileMeta, 0, len(altScan.Files))
			for _, file := range altScan.Files {
				rel, err := filepath.Rel(store.baseDir, filepath.Join(searchPath, filepath.FromSlash(file.RelPath)))
				if err != nil {
					continue
				}
				altFiles = append(altFiles, dagindex.YAMLFileMeta{
					Name:     filepath.ToSlash(rel),
					LoadPath: file.ResolvedPath,
					Size:     file.Size,
					ModTime:  file.ModTime,
				})
			}
			altIdx := dagindex.Build(ctx, store.baseDir, altFiles, flags, store.defaultLoadOptions()...)
			entries = append(entries, altIdx.Entries...)
		}
	}

	return newCatalog(entries, allErrors, store.recursive), nil
}

// recordedInPlace returns the paths of the files that run in place as the
// store's namespace. The default namespace has no such file.
func (store *Store) recordedInPlace(ctx context.Context) ([]string, error) {
	scope := store.namespace
	if scope == nil || scope.owners.inPlace == nil || strings.EqualFold(scope.name, namespace.DefaultName) {
		return nil, nil
	}
	return scope.owners.inPlace.InPlaceFiles(ctx, scope.name)
}

// filesInPlace returns the files at paths that exist, named relative to the
// store's DAG directory, and the errors of those that cannot be read. A
// record stays while its file is absent, and the DAG is then not listed.
func (store *Store) filesInPlace(paths []string) ([]DiscoveredFile, []error) {
	var (
		files []DiscoveredFile
		errs  []error
	)
	for _, file := range paths {
		info, err := os.Stat(file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			errs = append(errs, err)
			continue
		case !info.Mode().IsRegular():
			continue
		}
		rel, err := filepath.Rel(store.baseDir, file)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		files = append(files, DiscoveredFile{
			RelPath:      filepath.ToSlash(rel),
			ResolvedPath: file,
			Size:         info.Size(),
			ModTime:      info.ModTime().UnixNano(),
		})
	}
	return files, errs
}

// withoutOthersInPlace drops from files, found in the default namespace's DAG
// directory, those that run in place as another namespace's, which discovery
// there skips. Other namespaces' directories hold no such file.
func (store *Store) withoutOthersInPlace(ctx context.Context, files []DiscoveredFile) ([]DiscoveredFile, error) {
	scope := store.namespace
	if scope == nil || scope.owners.inPlace == nil || scope.owners.registry == nil ||
		!strings.EqualFold(scope.name, namespace.DefaultName) || len(files) == 0 {
		return files, nil
	}
	namespaces, err := scope.owners.registry.List(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(namespaces))
	for _, p := range namespaces {
		if !strings.EqualFold(p.Name, namespace.DefaultName) {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		return files, nil
	}
	inPlace, err := scope.owners.inPlace.InPlaceFilesOf(ctx, names)
	if err != nil || len(inPlace) == 0 {
		return files, err
	}
	// Spellings that differ only in case name one file where the file
	// system ignores case, which sameFile confirms.
	recorded := make(map[string][]string)
	for _, paths := range inPlace {
		for _, file := range paths {
			key := strings.ToLower(filepath.Clean(file))
			recorded[key] = append(recorded[key], file)
		}
	}
	return slices.DeleteFunc(files, func(file DiscoveredFile) bool {
		return slices.ContainsFunc(recorded[strings.ToLower(filepath.Clean(file.ResolvedPath))], func(path string) bool {
			return filepath.Clean(path) == filepath.Clean(file.ResolvedPath) || sameFile(path, file.ResolvedPath)
		})
	}), nil
}

// loadIndexInPlace is loadIndex of files, found in the store's DAG
// directory, and of inPlace, those of recorded that exist. recorded holds
// the paths of the files that run in place as the store's namespace's. A
// record ends, and its file is left out, when a file of the directory has
// the recorded file's name or its DAG's name, as that file wins.
func (store *Store) loadIndexInPlace(
	ctx context.Context, files, inPlace []DiscoveredFile, recorded []string, scannedAt time.Time,
) ([]*indexv1.DAGIndexEntry, error) {
	entries, err := store.loadIndex(ctx, slices.Concat(files, inPlace), scannedAt)
	if err != nil || len(recorded) == 0 {
		return entries, err
	}
	ended := shadowedInPlace(entries, inPlace, recorded, fileutil.IsCaseInsensitiveFS(store.baseDir))
	if len(ended) == 0 {
		return entries, nil
	}
	scope := store.namespace
	// A listing that fails to store the end still leaves the files out,
	// and the next listing tries again.
	if err := scope.owners.inPlace.EndInPlace(ctx, scope.name, ended); err != nil {
		logger.Warn(ctx, "Failed to record the end of files that ran in place; retrying on the next listing",
			tag.Name(scope.name), tag.Error(err))
	}
	kept := slices.DeleteFunc(slices.Clone(inPlace), func(file DiscoveredFile) bool {
		return slices.Contains(ended, file.ResolvedPath)
	})
	if len(kept) == len(inPlace) {
		return entries, nil
	}
	return store.loadIndex(ctx, slices.Concat(files, kept), scannedAt)
}

// shadowedInPlace returns the paths of the files of inPlace whose entry
// among entries has the file name or DAG name of an entry of a file that
// does not run in place, and those of recorded, absent from inPlace, that
// have such a file name, as a file moved into the directory has. File
// names differ only in case when foldCase is set, as the file system then
// ignores case.
func shadowedInPlace(entries []*indexv1.DAGIndexEntry, inPlace []DiscoveredFile, recorded []string, foldCase bool) []string {
	paths := make(map[string]string, len(inPlace))
	for _, file := range inPlace {
		paths[file.RelPath] = file.ResolvedPath
	}
	fold := func(stem string) string {
		if foldCase {
			return strings.ToLower(stem)
		}
		return stem
	}
	stem := func(entry *indexv1.DAGIndexEntry) string { return fold(entryStem(entry)) }
	name := func(entry *indexv1.DAGIndexEntry) string { return cmp.Or(entry.Name, entryStem(entry)) }
	stems, names := make(map[string]struct{}), make(map[string]struct{})
	for _, entry := range entries {
		if _, ok := paths[filepath.ToSlash(entry.FilePath)]; !ok {
			stems[stem(entry)] = struct{}{}
			names[name(entry)] = struct{}{}
		}
	}
	var ended []string
	for _, entry := range entries {
		path, ok := paths[filepath.ToSlash(entry.FilePath)]
		if !ok {
			continue
		}
		_, sameStem := stems[stem(entry)]
		_, sameName := names[name(entry)]
		if sameStem || sameName {
			ended = append(ended, path)
		}
	}
	for _, path := range recorded {
		if slices.ContainsFunc(inPlace, func(file DiscoveredFile) bool { return file.ResolvedPath == path }) {
			continue
		}
		base := filepath.Base(path)
		if _, ok := stems[fold(strings.TrimSuffix(base, filepath.Ext(base)))]; ok {
			ended = append(ended, path)
		}
	}
	return ended
}

// withoutBaseConfig drops the global base config from discovered files. The
// base config applies to every DAG but is not one, even when it lives in a DAG
// directory.
func (store *Store) withoutBaseConfig(files []DiscoveredFile) []DiscoveredFile {
	baseConfig := store.resolvedBaseConfig()
	if baseConfig == "" {
		return files
	}
	return slices.DeleteFunc(files, func(file DiscoveredFile) bool {
		return file.ResolvedPath == baseConfig
	})
}

// resolvedBaseConfig returns the absolute path of the base config with its
// links resolved, or "" when the store has none or the file does not exist.
func (store *Store) resolvedBaseConfig() string {
	if store.baseConfigPath == "" {
		return ""
	}
	baseConfig, err := filepath.Abs(store.baseConfigPath)
	if err != nil {
		return ""
	}
	baseConfig, err = filepath.EvalSymlinks(baseConfig)
	if err != nil {
		return ""
	}
	return baseConfig
}

func newCatalog(entries []*indexv1.DAGIndexEntry, scanErrors []error, checkConflicts bool) *catalog {
	result := &catalog{
		byStem:          make(map[string]*indexv1.DAGIndexEntry),
		conflictedStems: make(map[string]struct{}),
		skippedLinks:    make(map[string]struct{}),
	}

	stemGroups := make(map[string][]string)
	nameGroups := make(map[string][]string)
	for _, entry := range entries {
		entry.FilePath = filepath.ToSlash(entry.FilePath)
		stem := entryStem(entry)
		if entry.Name == "" {
			entry.Name = stem
		}
		stemGroups[stem] = append(stemGroups[stem], entry.FilePath)
		nameGroups[entry.Name] = append(nameGroups[entry.Name], entry.FilePath)
	}

	conflicted := make(map[string]struct{})
	appendCollisions := func(kind string, groups map[string][]string) {
		keys := make([]string, 0, len(groups))
		for key := range groups {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			paths := groups[key]
			sort.Strings(paths)
			if len(paths) < 2 {
				continue
			}
			for _, path := range paths {
				conflicted[path] = struct{}{}
			}
			result.errors = append(result.errors,
				fmt.Sprintf("duplicate DAG %s %q: %s", kind, key, strings.Join(paths, ", ")))
		}
	}
	if checkConflicts {
		appendCollisions("file name", stemGroups)
		appendCollisions("name", nameGroups)
	}

	for _, entry := range entries {
		if _, excluded := conflicted[entry.FilePath]; excluded {
			result.conflictedStems[entryStem(entry)] = struct{}{}
			continue
		}
		result.entries = append(result.entries, entry)
		result.byStem[entryStem(entry)] = entry
	}
	sort.Slice(result.entries, func(i, j int) bool {
		left, right := entryStem(result.entries[i]), entryStem(result.entries[j])
		if left == right {
			return result.entries[i].FilePath < result.entries[j].FilePath
		}
		return left < right
	})

	for _, err := range scanErrors {
		result.errors = append(result.errors, fmt.Sprintf("DAG discovery failed: %s", err))
		if skipped, ok := errors.AsType[*skippedSymlinkError](err); ok {
			result.skippedLinks[fileutil.TrimYAMLFileExtension(path.Base(skipped.relPath))] = struct{}{}
		}
	}
	sort.Strings(result.errors)
	return result
}

// conflicted reports whether stem matches a stem of conflictedStems. The
// match ignores case, since a file system may.
func (c *catalog) conflicted(stem string) bool {
	for name := range c.conflictedStems {
		if strings.EqualFold(name, stem) {
			return true
		}
	}
	return false
}

func entryStem(entry *indexv1.DAGIndexEntry) string {
	base := filepath.Base(filepath.FromSlash(entry.FilePath))
	return strings.TrimSuffix(base, filepath.Ext(base))
}
