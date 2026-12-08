// Copyright (C) 2026 Yota Hamada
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
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// linksOutOfDAGsDir returns each DAG file that v2 found in paths.dags_dir
// through a symbolic link that leads out of it, with where the link leads.
// Discovery no longer follows such a link, so the DAG is not listed or
// scheduled.
func linksOutOfDAGsDir(cfg *config.Config) ([]string, error) {
	root := cfg.Paths.DAGsDir
	if root == "" || !cfg.DAGDiscovery.Symlinks {
		return nil, nil
	}
	v2 := filedag.DiscoveryOptions{
		Recursive: cfg.DAGDiscovery.Recursive,
		Symlinks:  true,
		SkipDirs:  cfg.DAGDiscovery.SkipDirs,
		SkipRoots: cfg.DiscoverySkipRoots(),
	}
	found, err := filedag.Discover(root, v2)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find the DAGs of the DAG directory: %w", err)
	}
	confined := v2
	confined.ConfineSymlinks = true
	kept, err := filedag.Discover(root, confined)
	if err != nil {
		return nil, fmt.Errorf("find the DAGs of the DAG directory: %w", err)
	}
	listed := make(map[string]bool, len(kept.Files))
	for _, file := range kept.Files {
		listed[file.RelPath] = true
	}
	var items []string
	for _, file := range found.Files {
		if !listed[file.RelPath] {
			items = append(items, fmt.Sprintf("%s (leads to %s)",
				filepath.Join(root, filepath.FromSlash(file.RelPath)), file.ResolvedPath))
		}
	}
	return items, nil
}

// laterDocuments returns each later document of a DAG file of plan whose
// workspace label differs from the first document's. On v2 it read the
// base config of its own label; it now reads that of the file's project.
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
		owner := project.DefaultName
		if dag.workspace != "" {
			owner = plan.names[dag.workspace]
		}
		for i, doc := range docs[1:] {
			label := rawWorkspaceLabel(doc)
			if label == first {
				continue
			}
			name, _ := doc["name"].(string)
			items = append(items, fmt.Sprintf("%s: document %s (%s) reads the base config of project %s",
				dag.path, cmp.Or(name, "#"+strconv.Itoa(i+2)), cmp.Or(label, "no workspace label"), owner))
		}
	}
	return items
}

// shadowedFiles returns each workspace DAG file of plan that a DAG file in
// its project's directory under paths.projects_dir shadows, by file name
// or by DAG name, so the file there runs in its place.
func shadowedFiles(cfg *config.Config, plan workspacePlan) ([]string, error) {
	if cfg.Paths.ProjectsDir == "" {
		return nil, nil
	}
	var items []string
	for _, ws := range plan.workspaces {
		name := plan.names[ws]
		dir := filepath.Join(cfg.Paths.ProjectsDir, name)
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
			return nil, fmt.Errorf("find the DAGs of project %s: %w", name, err)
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
				items = append(items, fmt.Sprintf("%s (project %s): %s runs in its place", dag.path, name, other))
			}
		}
	}
	return items, nil
}
