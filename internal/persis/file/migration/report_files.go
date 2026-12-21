// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// v2OnlyFiles returns the DAG files that v2 listed from paths.dags_dir and
// that discovery now leaves out of it: each reached through a symbolic link
// that leads out of it, with where the link leads, which is not listed or
// scheduled; and each under paths.alt_dags_dir, which is a library DAG.
func v2OnlyFiles(cfg *config.Config) (linked, library []string, err error) {
	root := cfg.Paths.DAGsDir
	if root == "" {
		return nil, nil, nil
	}
	// v2 skipped no other DAG directory and followed every link.
	opts := filedag.DiscoveryOptions{
		Recursive: cfg.DAGDiscovery.Recursive,
		Symlinks:  cfg.DAGDiscovery.Symlinks,
		SkipDirs:  cfg.DAGDiscovery.SkipDirs,
	}
	found, err := filedag.Discover(root, opts)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("find the DAGs of the DAG directory: %w", err)
	}
	opts.SkipRoots = cfg.DiscoverySkipRoots()
	opts.ConfineSymlinks = true
	kept, err := filedag.Discover(root, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("find the DAGs of the DAG directory: %w", err)
	}
	listed := make(map[string]bool, len(kept.Files))
	for _, file := range kept.Files {
		listed[file.RelPath] = true
	}
	for _, file := range found.Files {
		path := filepath.Join(root, filepath.FromSlash(file.RelPath))
		under := func(dir string) bool {
			return dir != "" && (inside(path, dir) || inside(file.ResolvedPath, dir))
		}
		switch {
		case listed[file.RelPath]:
		case under(cfg.Paths.AltDAGsDir):
			library = append(library, path)
		case under(cfg.Paths.NamespacesDir):
			// A namespace's own file, which v2 had no namespace for.
		default:
			linked = append(linked, fmt.Sprintf("%s (leads to %s)", path, file.ResolvedPath))
		}
	}
	return linked, library, nil
}

// labelledLibraryDAGs returns each DAG file of the library, which is
// paths.alt_dags_dir, whose first document has a workspace label, with the
// label. On v2 only the users of that workspace saw the DAG; every user can
// read a library DAG, in a subdirectory too, as a call by path reaches it.
func labelledLibraryDAGs(cfg *config.Config) ([]string, error) {
	root := cfg.Paths.AltDAGsDir
	if root == "" {
		return nil, nil
	}
	scan, err := filedag.Discover(root, filedag.DiscoveryOptions{
		Recursive:       true,
		Symlinks:        cfg.DAGDiscovery.Symlinks,
		SkipDirs:        cfg.DAGDiscovery.SkipDirs,
		ConfineSymlinks: true,
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find the DAGs of the library: %w", err)
	}
	var items []string
	for _, file := range scan.Files {
		if label := readRawDAG(file.ResolvedPath).label; label != "" {
			items = append(items, fmt.Sprintf("%s (%s)", filepath.Join(root, filepath.FromSlash(file.RelPath)), label))
		}
	}
	return items, nil
}

// laterDocuments returns each later document of a DAG file of plan with a
// workspace label that differs from the first document's. On v2 it read
// the base config of its own label; it now reads that of the file's
// namespace. A later document without one read the first document's on v2.
func laterDocuments(plan workspacePlan) []string {
	var items []string
	for _, dag := range plan.dags {
		data, err := fileutil.ReadFile(dag.path)
		if err != nil {
			continue
		}
		docs, err := spec.Documents(data)
		if err != nil || len(docs) < 2 {
			continue
		}
		first := rawWorkspaceLabel(docs[0])
		owner := namespace.DefaultName
		if dag.workspace != "" {
			owner = plan.names[dag.workspace]
		}
		for i, doc := range docs[1:] {
			label := rawWorkspaceLabel(doc)
			if label == "" || label == first {
				continue
			}
			name, _ := doc["name"].(string)
			items = append(items, fmt.Sprintf("%s: document %s (%s) reads the base config of namespace %s",
				dag.path, cmp.Or(name, "#"+strconv.Itoa(i+2)), label, owner))
		}
	}
	return items
}

// shadowedFiles returns each workspace DAG file of plan that a DAG file in
// its namespace's directory under paths.namespaces_dir shadows, by file name
// or by DAG name, so the file there runs in its place.
func shadowedFiles(cfg *config.Config, plan workspacePlan) ([]string, error) {
	if cfg.Paths.NamespacesDir == "" {
		return nil, nil
	}
	var items []string
	for _, ws := range plan.workspaces {
		name := plan.names[ws]
		dir := filepath.Join(cfg.Paths.NamespacesDir, name)
		scan, err := filedag.Discover(dir, filedag.DiscoveryOptions{
			Recursive:       cfg.DAGDiscovery.Recursive,
			Symlinks:        cfg.DAGDiscovery.Symlinks,
			SkipDirs:        cfg.DAGDiscovery.SkipDirs,
			ConfineSymlinks: true,
		})
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("find the DAGs of namespace %s: %w", name, err)
		}
		byStem, byName := make(map[string]string), make(map[string]string)
		for _, file := range scan.Files {
			path := filepath.Join(dir, filepath.FromSlash(file.RelPath))
			stem := fileutil.TrimYAMLFileExtension(filepath.Base(path))
			byStem[stem] = path
			byName[cmp.Or(readRawDAG(file.ResolvedPath).name, stem)] = path
		}
		for _, dag := range plan.dags {
			if dag.workspace != ws {
				continue
			}
			if other := cmp.Or(byStem[dag.fileName], byName[dag.name]); other != "" {
				items = append(items, fmt.Sprintf("%s (namespace %s): %s runs in its place", dag.path, name, other))
			}
		}
	}
	return items, nil
}
