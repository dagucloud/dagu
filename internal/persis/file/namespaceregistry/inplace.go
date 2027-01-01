// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package namespaceregistry

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"golang.org/x/text/unicode/norm"
)

// InPlace returns the registry's records of the files that run in place.
// namespacesDir is paths.namespaces_dir, which holds the DAG directory of each
// namespace other than the default one. A record ends, and is removed from
// the registry, once the namespace's DAG directory gets a DAG of the same
// name. These records see only part of that, a DAG file of the recorded
// file's name at the top of the directory, and the namespace's DAG store
// ends the rest with EndInPlace.
func (r *Registry) InPlace(namespacesDir string) namespace.InPlaceRecords {
	return &inPlaceRecords{registry: r, namespacesDir: namespacesDir}
}

type inPlaceRecords struct {
	registry      *Registry
	namespacesDir string

	// mu guards the entries last read and the stamp of the file they were
	// read from. Migration writes the records before any process reads
	// them, and every later change removes a record, which changes the
	// file's size, so an unchanged stamp means unchanged records.
	mu      sync.Mutex
	stamp   fileStamp
	entries []entry
	loaded  bool
	// unsettled indexes the unsettled-label records of the entries last
	// read by clean path, and unsettledFolded by foldPath, a record that
	// does not load winning over a hidden one. A match by foldPath counts
	// only for the same file.
	unsettled       map[string]unsettledFile
	unsettledFolded map[string]unsettledFile
	// inPlaceFolded indexes by foldPath the files that the entries last
	// read record to run in place. A match counts only for the same file.
	inPlaceFolded map[string][]inPlaceFile
}

// inPlaceFile is a file recorded to run in place as the namespace of entry.
type inPlaceFile struct {
	entry entry
	path  string
}

var _ namespace.InPlaceRecords = (*inPlaceRecords)(nil)

func (rec *inPlaceRecords) InPlaceOwner(ctx context.Context, path string) (string, error) {
	if _, err := rec.load(); err != nil {
		return "", err
	}
	rec.mu.Lock()
	files := rec.inPlaceFolded[foldPath(path)]
	rec.mu.Unlock()
	for _, file := range files {
		if !samePath(file.path, path) {
			continue
		}
		ended, err := rec.ended(file.entry.Name, file.path)
		if err != nil {
			return "", err
		}
		if !ended {
			return file.entry.Name, nil
		}
		rec.end(ctx, file.entry, []string{file.path})
		return "", nil
	}
	return "", nil
}

func (rec *inPlaceRecords) InPlaceFiles(ctx context.Context, name string) ([]string, error) {
	entries, err := rec.load()
	if err != nil {
		return nil, err
	}
	i := indexByName(entries, name)
	if i < 0 || len(entries[i].inPlace) == 0 {
		return nil, nil
	}
	return rec.live(ctx, entries[i])
}

func (rec *inPlaceRecords) InPlaceFilesOf(ctx context.Context, names []string) (map[string][]string, error) {
	entries, err := rec.load()
	if err != nil {
		return nil, err
	}
	byName := make(map[string]int)
	for i, e := range entries {
		if len(e.inPlace) > 0 {
			byName[strings.ToLower(e.Name)] = i
		}
	}
	found := make(map[string][]string)
	for _, name := range names {
		i, ok := byName[strings.ToLower(name)]
		if !ok {
			continue
		}
		files, err := rec.live(ctx, entries[i])
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			found[name] = files
		}
	}
	return found, nil
}

func (rec *inPlaceRecords) EndInPlace(ctx context.Context, name string, paths []string) error {
	entries, err := rec.load()
	if err != nil {
		return err
	}
	i := indexByName(entries, name)
	if i < 0 {
		return nil
	}
	var ended []string
	for _, file := range entries[i].inPlace {
		if slices.ContainsFunc(paths, func(path string) bool { return samePath(path, file) }) {
			ended = append(ended, file)
		}
	}
	if len(ended) == 0 {
		return nil
	}
	return rec.registry.endInPlace(ctx, entries[i].ID, ended)
}

func (rec *inPlaceRecords) Unsettled(_ context.Context, path string) (namespace.UnsettledFile, bool, error) {
	file, ok, err := rec.unsettledFile(path)
	if err != nil || !ok {
		return namespace.UnsettledFile{}, false, err
	}
	return namespace.UnsettledFile{Label: file.label, HideOnly: file.hideOnly}, true, nil
}

func (rec *inPlaceRecords) EndUnsettled(ctx context.Context, path string) error {
	file, ok, err := rec.unsettledFile(path)
	if err != nil || !ok {
		return err
	}
	return rec.registry.endUnsettled(ctx, file.path)
}

func (rec *inPlaceRecords) MigratedNamespace(_ context.Context, label string) (string, error) {
	entries, err := rec.load()
	if err != nil || label == "" {
		return "", err
	}
	// A label that is one workspace's name and another namespace's names the
	// namespace made from that workspace. Either name matches in any case
	// otherwise, as label values are read in lower case.
	for _, e := range entries {
		if e.MigratedFrom == label {
			return e.Name, nil
		}
	}
	for _, e := range entries {
		if e.MigratedFrom != "" && (strings.EqualFold(e.MigratedFrom, label) || strings.EqualFold(e.Name, label)) {
			return e.Name, nil
		}
	}
	return "", nil
}

// unsettledFile returns the unsettled-label record of the file at path.
func (rec *inPlaceRecords) unsettledFile(path string) (unsettledFile, bool, error) {
	if _, err := rec.load(); err != nil {
		return unsettledFile{}, false, err
	}
	path = filepath.Clean(path)
	rec.mu.Lock()
	file, ok := rec.unsettled[path]
	folded := false
	if !ok {
		file, ok = rec.unsettledFolded[foldPath(path)]
		folded = ok
	}
	rec.mu.Unlock()
	// Another spelling of a recorded path is the recorded file only where
	// the file system ignores case or Unicode form.
	if !ok || (folded && !samePath(path, file.path)) {
		return unsettledFile{}, false, nil
	}
	return file, true, nil
}

// live returns the files of the records of e that have not ended, and
// stores the end of the others.
func (rec *inPlaceRecords) live(ctx context.Context, e entry) ([]string, error) {
	stems, err := rec.dagFileStems(e.Name)
	if err != nil {
		return nil, err
	}
	var files, ended []string
	for _, file := range e.inPlace {
		if _, ok := stems[stemKey(file)]; ok {
			ended = append(ended, file)
		} else {
			files = append(files, file)
		}
	}
	if len(ended) > 0 {
		rec.end(ctx, e, ended)
	}
	return files, nil
}

// end stores the end of the records of files of the namespace of e. A read
// that fails to store it still treats the records as ended, and the next
// read that sees them tries again.
func (rec *inPlaceRecords) end(ctx context.Context, e entry, files []string) {
	if err := rec.registry.endInPlace(ctx, e.ID, files); err != nil {
		logger.Warn(ctx, "Failed to record the end of files that ran in place; retrying on the next lookup",
			tag.Name(e.Name), tag.Error(err))
	}
}

// load returns the registry's entries, read again only when the file
// changed since the last read.
func (rec *inPlaceRecords) load() ([]entry, error) {
	stamp, err := rec.registry.stat()
	if err != nil {
		return nil, err
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rec.loaded && stamp == rec.stamp {
		return rec.entries, nil
	}
	entries, err := rec.registry.load()
	if err != nil {
		return nil, err
	}
	rec.entries, rec.stamp, rec.loaded = entries, stamp, true
	rec.inPlaceFolded = make(map[string][]inPlaceFile)
	for _, e := range entries {
		for _, file := range e.inPlace {
			key := foldPath(file)
			rec.inPlaceFolded[key] = append(rec.inPlaceFolded[key], inPlaceFile{entry: e, path: file})
		}
	}
	rec.unsettled = make(map[string]unsettledFile)
	rec.unsettledFolded = make(map[string]unsettledFile)
	if i := indexByName(entries, namespace.DefaultName); i >= 0 {
		for _, file := range entries[i].unsettled {
			rec.unsettled[filepath.Clean(file.path)] = file
			folded := foldPath(file.path)
			if other, ok := rec.unsettledFolded[folded]; !ok || other.hideOnly {
				rec.unsettledFolded[folded] = file
			}
		}
	}
	return entries, nil
}

// ended reports whether the DAG directory of the namespace called name holds
// a DAG file of the same name as file, which then wins over file.
func (rec *inPlaceRecords) ended(name, file string) (bool, error) {
	if rec.namespacesDir == "" {
		return false, nil
	}
	stem := fileutil.TrimYAMLFileExtension(filepath.Base(file))
	for _, ext := range fileutil.ValidYAMLExtensions {
		info, err := os.Stat(filepath.Join(rec.namespacesDir, name, stem+ext))
		switch {
		case err == nil && info.Mode().IsRegular():
			return true, nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return false, err
		}
	}
	return false, nil
}

// dagFileStems returns, by stemKey, the DAG files at the top of the DAG
// directory of the namespace called name.
func (rec *inPlaceRecords) dagFileStems(name string) (map[string]struct{}, error) {
	if rec.namespacesDir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(filepath.Join(rec.namespacesDir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stems := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if fileutil.IsYAMLFile(entry.Name()) && !entry.IsDir() {
			stems[stemKey(entry.Name())] = struct{}{}
		}
	}
	return stems, nil
}

// stemKey returns the name of file without its directory and extension, as
// the file system compares it.
func stemKey(file string) string {
	stem := fileutil.TrimYAMLFileExtension(filepath.Base(file))
	if ignoresCase() {
		return strings.ToLower(stem)
	}
	return stem
}

// ignoresCase reports whether the file systems of this OS ignore case by
// default.
func ignoresCase() bool {
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows"
}

// samePath reports whether a and b name one file. Paths that differ only
// in case or Unicode form name one file where the file system ignores
// that difference, as macOS does for both.
func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	if foldPath(a) != foldPath(b) {
		return false
	}
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// foldPath returns the clean path in lower case and composed Unicode form,
// alike for paths that differ only in case or form.
func foldPath(path string) string {
	return strings.ToLower(norm.NFC.String(filepath.Clean(path)))
}
