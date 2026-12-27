// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package runpath converts the log, step output, and artifact paths of run
// records between the absolute paths callers use and the paths a record
// stores, and finds the work directory of a v2 run where migration put it.
//
// A stored path takes one of three forms:
//
//	./etl/dag-run_.../dag-run_....log   relative to the namespace's log or
//	                                    artifact directory; written only
//	                                    in a namespace's run records
//	/srv/dagu/logs/etl/...              absolute; read under the namespace's
//	                                    directory when it lies under a v2
//	                                    directory
//	logs/etl/...                        relative to the working directory,
//	                                    as a DAG set it; read as stored
package runpath

import (
	"path/filepath"
	"strings"
)

// relativePrefix starts a stored path that is relative to its namespace's
// directory. A path built by joining directories never starts with it,
// since joining cleans it away, so it never marks a path a DAG set.
const relativePrefix = "./"

// Mapper converts the paths of one namespace's run records. The zero Mapper
// stores and reads every path unchanged.
type Mapper struct {
	logs      root
	artifacts root
	runs      root
	work      root
	relative  bool
}

// Dirs names a log directory, an artifact directory, a run history, and the
// directory of the runs' work directories.
type Dirs struct {
	Log      string
	Artifact string
	Runs     string
	Work     string
}

// root is a namespace's directory and the v2 directory it replaces.
type root struct {
	dir string
	// legacy is the v2 directory whose absolute paths read as paths under
	// dir. It is empty when there is none, or when it is dir.
	legacy string
}

// New returns the Mapper of the namespace whose directories are namespace. An
// absolute path under one of legacy, the v2 directories of the namespace's
// runs, reads as the same path under the namespace's directory. When relative
// is set, a path under the namespace's directory is stored relative to it;
// otherwise every path is stored as given.
func New(namespace, legacy Dirs, relative bool) Mapper {
	return Mapper{
		logs:      newRoot(namespace.Log, legacy.Log),
		artifacts: newRoot(namespace.Artifact, legacy.Artifact),
		runs:      newRoot(namespace.Runs, legacy.Runs),
		work:      newRoot(namespace.Work, legacy.Work),
		relative:  relative,
	}
}

func newRoot(dir, legacy string) root {
	if dir == "" {
		return root{}
	}
	dir = filepath.Clean(dir)
	if legacy != "" {
		legacy = filepath.Clean(legacy)
	}
	if legacy == dir {
		legacy = ""
	}
	return root{dir: dir, legacy: legacy}
}

// StoresRelative reports whether the Mapper stores any path in a form other
// than the one given.
func (m Mapper) StoresRelative() bool {
	return m.relative
}

// StoreLog returns the stored form of a log or step output path.
func (m Mapper) StoreLog(path string) string {
	return m.logs.store(path, m.relative)
}

// ResolveLog returns the path that a stored log or step output path names.
func (m Mapper) ResolveLog(path string) string {
	return m.logs.resolve(path)
}

// StoreArtifact returns the stored form of an artifact directory.
func (m Mapper) StoreArtifact(path string) string {
	return m.artifacts.store(path, m.relative)
}

// ResolveArtifact returns the path that a stored artifact directory names.
func (m Mapper) ResolveArtifact(path string) string {
	return m.artifacts.resolve(path)
}

// ResolveWorkDir returns the path that a stored working directory names. A
// record stores a working directory as given. Up to v2.13, a run's own one
// lay in the run history.
func (m Mapper) ResolveWorkDir(path string) string {
	for _, r := range []root{m.work, m.runs} {
		if _, ok := within(r.dir, path); ok {
			return path
		}
		if rel, ok := within(r.legacy, path); ok {
			return filepath.Join(r.dir, rel)
		}
	}
	return path
}

func (r root) store(path string, relative bool) string {
	if !relative {
		return path
	}
	rel, ok := within(r.dir, path)
	if !ok {
		return path
	}
	return relativePrefix + filepath.ToSlash(rel)
}

func (r root) resolve(path string) string {
	if rel, ok := strings.CutPrefix(path, relativePrefix); ok {
		if r.dir == "" {
			return path
		}
		return filepath.Join(r.dir, filepath.FromSlash(rel))
	}
	if r.legacy == "" {
		return path
	}
	// A namespace directory may lie inside its v2 directory, as
	// <log_dir>/namespaces/<name> does in <log_dir>.
	if _, ok := within(r.dir, path); ok {
		return path
	}
	if rel, ok := within(r.legacy, path); ok {
		return filepath.Join(r.dir, rel)
	}
	return path
}

// within returns path relative to dir when path is absolute and lies inside
// dir. It compares names the way the platform does, so Windows ignores case
// and refuses a path on another volume.
func within(dir, path string) (string, bool) {
	if dir == "" || !filepath.IsAbs(path) {
		return "", false
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}
