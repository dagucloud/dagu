// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
)

// The names a release with projects gave the state of each project, and the
// names of namespaces that replace them:
//
//	<data_dir>/projects.json              -> namespaces.json
//	<data_dir>/projects/                  -> namespaces/
//	<data_dir>/projects/*/project.json    -> namespace.json
//	<data_dir>/projects-removing/         -> namespaces-removing/
//	<root>/.projects/                     -> namespaces/, for each path set apart
//
// v2.32 already gave them these names, except the folder of a path set apart:
//
//	<root>/.namespaces/                   -> namespaces/
//
// The registry is renamed last: while it keeps its old name, the layout is
// the old one, and a migration killed partway renames the rest. The hidden
// folder marks no layout: plan version 7 renames it once, and one that
// appears later, as when a process of v2.32 still runs, stays. The locks of
// the release with projects are removed. State that a link keeps on another
// disk stays in the hidden folder there, where the link leads. The DAGs of
// namespaces stay where they are, which the configuration reads.
const (
	legacyRegistryFile  = "projects.json"
	legacyStatesDir     = "projects"
	legacyRecordFile    = "project.json"
	legacyRemovalDir    = "projects-removing"
	legacySetApartDir   = ".projects"
	hiddenSetApartDir   = ".namespaces"
	legacyRegistryLock  = "projects.lock"
	legacyLifecycleLock = "projects-lifecycle.lock"

	registryFile = "namespaces.json"
	statesDir    = "namespaces"
	recordFile   = "namespace.json"
	removalDir   = "namespaces-removing"
)

// legacyLayout reports whether the state in dataDir keeps a name that a
// release with projects gave it.
func legacyLayout(dataDir string) (bool, error) {
	for _, name := range []string{legacyRegistryFile, legacyStatesDir} {
		found, err := exists(filepath.Join(dataDir, name))
		if err != nil {
			return false, fmt.Errorf("check the layout of %s: %w", dataDir, err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// hiddenLayout reports whether a path set apart keeps the state of namespaces
// in the hidden folder of v2.32.
func hiddenLayout(cfg *config.Config) (bool, error) {
	for _, root := range legacySetApartRoots(cfg) {
		found, err := exists(filepath.Join(root, hiddenSetApartDir))
		if err != nil {
			return false, fmt.Errorf("check the layout of %s: %w", root, err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// renameLegacyLayout gives the state that an earlier release left the names
// that this one uses. Each step is skipped once made. held reports whether
// this process still holds the migration lock.
func renameLegacyLayout(ctx context.Context, cfg *config.Config, held func() error) error {
	dataDir := cfg.Paths.DataDir
	legacy, err := legacyLayout(dataDir)
	if err != nil {
		return err
	}
	hidden, err := hiddenLayout(cfg)
	if err != nil {
		return err
	}
	if !legacy && !hidden {
		return nil
	}
	logger.Info(ctx, "Renaming the state of an earlier release to namespaces", slog.String("dir", dataDir))

	setApartRoots := legacySetApartRoots(cfg)
	for _, root := range setApartRoots {
		for _, name := range []string{legacySetApartDir, hiddenSetApartDir} {
			if err := renameIfPresent(held, filepath.Join(root, name), filepath.Join(root, setApartDirName)); err != nil {
				return err
			}
		}
	}

	// The records go before the state directory, which marks the layout
	// when no registry exists.
	recordParents := []string{filepath.Join(dataDir, legacyStatesDir)}
	for _, root := range setApartRoots {
		recordParents = append(recordParents, filepath.Join(root, setApartDirName))
	}
	for _, parent := range recordParents {
		dirs, err := subdirsOf(parent)
		if err != nil {
			return err
		}
		for _, dir := range dirs {
			if err := renameIfPresent(held, filepath.Join(dir, legacyRecordFile), filepath.Join(dir, recordFile)); err != nil {
				return err
			}
		}
	}

	for _, rename := range [][2]string{
		{legacyRemovalDir, removalDir},
		{legacyStatesDir, statesDir},
		{legacyRegistryFile, registryFile},
	} {
		if err := renameIfPresent(held, filepath.Join(dataDir, rename[0]), filepath.Join(dataDir, rename[1])); err != nil {
			return err
		}
	}
	for _, lock := range []string{legacyRegistryLock, legacyLifecycleLock} {
		if err := fileutil.RemoveAll(filepath.Join(dataDir, lock)); err != nil {
			return fmt.Errorf("remove the lock %s: %w", filepath.Join(dataDir, lock), err)
		}
	}
	return nil
}

// legacyLiveRuns returns each run, as <DAG name>:<run ID> of its root, whose
// process is live in the state that an earlier release left under a name to
// replace: in the process directory of a project or namespace, or of the
// library DAGs it runs. That layout is fixed, so its paths are spelled out
// here.
func legacyLiveRuns(ctx context.Context, cfg *config.Config) ([]string, error) {
	stateDirs, err := subdirsOf(filepath.Join(cfg.Paths.DataDir, legacyStatesDir))
	if err != nil {
		return nil, err
	}
	hidden, err := hiddenLayout(cfg)
	if err != nil {
		return nil, err
	}
	if hidden {
		namespaceDirs, err := subdirsOf(filepath.Join(cfg.Paths.DataDir, statesDir))
		if err != nil {
			return nil, err
		}
		stateDirs = append(stateDirs, namespaceDirs...)
	}
	var procDirs []string
	for _, stateDir := range stateDirs {
		procDirs = append(procDirs,
			filepath.Join(stateDir, "state", "proc"),
			filepath.Join(stateDir, "library", "state", "proc"))
	}
	return liveRuns(ctx, cfg, procDirs)
}

// liveRuns returns the root of each run whose process heartbeat in one of
// procDirs is fresh.
func liveRuns(ctx context.Context, cfg *config.Config, procDirs []string) ([]string, error) {
	var live []string
	for _, dir := range procDirs {
		if !fileutil.IsDir(dir) {
			continue
		}
		procCfg := *cfg
		procCfg.Paths.ProcDir = dir
		entries, err := persisfile.NewProcRepository(&procCfg).ListAllEntries(ctx)
		if err != nil {
			return nil, fmt.Errorf("list live run processes in %s: %w", dir, err)
		}
		for _, entry := range entries {
			if entry.Fresh {
				live = append(live, cmp.Or(entry.Meta.Root(), entry.Meta.DAGRun()).String())
			}
		}
	}
	slices.Sort(live)
	return slices.Compact(live), nil
}

// subdirsOf returns the path of each directory in dir, or none when dir
// does not exist.
func subdirsOf(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, filepath.Join(dir, entry.Name()))
		}
	}
	return dirs, nil
}

// legacySetApartRoots returns each path that the configuration sets apart,
// once.
func legacySetApartRoots(cfg *config.Config) []string {
	explicit := cfg.Paths.Explicit
	var roots []string
	for _, root := range []struct {
		set bool
		dir string
	}{
		{explicit.LogDir, cfg.Paths.LogDir},
		{explicit.ArtifactDir, cfg.Paths.ArtifactDir},
		{explicit.DAGRunsDir, cfg.Paths.DAGRunsDir},
		{explicit.DAGRunWorkDir, cfg.Paths.DAGRunWorkDir},
	} {
		if root.set && root.dir != "" && !slices.Contains(roots, filepath.Clean(root.dir)) {
			roots = append(roots, filepath.Clean(root.dir))
		}
	}
	return roots
}

// renameIfPresent renames from to to when from exists. An empty directory
// at to gives way; anything else there is an error, since both hold state.
func renameIfPresent(held func() error, from, to string) error {
	if _, err := os.Lstat(from); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if entries, err := os.ReadDir(to); err == nil && len(entries) == 0 {
		if err := fileutil.Remove(to); err != nil {
			return err
		}
	} else if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("both %s and %s exist; move what %s holds into %s, then remove it", from, to, from, to)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := held(); err != nil {
		return err
	}
	if err := fileutil.MkdirAll(filepath.Dir(to), dirPerm); err != nil {
		return err
	}
	if err := fileutil.Rename(from, to); err != nil {
		return fmt.Errorf("rename %s to %s: %w", from, to, err)
	}
	return nil
}
