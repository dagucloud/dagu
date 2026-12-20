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

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespacerecord"
)

// NamespaceState tells whether a registered namespace is in use.
type NamespaceState string

// Namespace states.
const (
	NamespaceStateActive NamespaceState = "active"
	// NamespaceStateMissing is a namespace whose DAG directory is gone and that
	// runs no file in place that exists. It is not scheduled.
	NamespaceStateMissing NamespaceState = "missing"
	// NamespaceStateDeleting is a namespace marked deleting.
	NamespaceStateDeleting NamespaceState = "deleting"
)

// UnattachedStateDir is a state directory that records a namespace the
// registry lacks.
type UnattachedStateDir struct {
	Path string
	// Name and ID are those of the namespace the directory records.
	Name string
	ID   string
}

// NamespaceState returns the state of p, a registered namespace.
func (s *ServerStores) NamespaceState(ctx context.Context, p namespace.Namespace) (NamespaceState, error) {
	if p.Deleting {
		return NamespaceStateDeleting, nil
	}
	paths, err := s.cfg.NamespacePaths(p.Name)
	if err != nil {
		return "", err
	}
	if fileutil.FileExists(paths.DAGsDir) {
		return NamespaceStateActive, nil
	}
	files, err := s.inPlace.InPlaceFiles(ctx, p.Name)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(files, fileutil.IsFile) {
		return NamespaceStateActive, nil
	}
	return NamespaceStateMissing, nil
}

// UnattachedStateDirs returns the state directories that record a namespace
// registry lacks: those in <data_dir>/namespaces/ and in each .namespaces/
// folder of a path set apart. A state directory is never attached to a
// namespace by its name.
func (s *ServerStores) UnattachedStateDirs(ctx context.Context, registry namespace.Registry) ([]UnattachedStateDir, error) {
	return unattachedStateDirs(ctx, s.cfg, registry)
}

// unattachedStateDirs is UnattachedStateDirs of the state directories that
// cfg places.
func unattachedStateDirs(ctx context.Context, cfg *config.Config, registry namespace.Registry) ([]UnattachedStateDir, error) {
	// The default namespace's record directories lie in every root that
	// holds state directories.
	defaults, err := cfg.NamespacePaths(namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	var roots []string
	for _, dir := range defaults.RecordDirs {
		if root := filepath.Dir(dir); !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
	}
	namespaces, err := registry.List(ctx)
	if err != nil {
		return nil, err
	}
	registered := make(map[string]bool, len(namespaces))
	for _, p := range namespaces {
		registered[p.ID] = true
	}

	var unattached []UnattachedStateDir
	for _, root := range roots {
		entries, err := os.ReadDir(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read the state directories in %s: %w", root, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join(root, entry.Name())
			record, err := namespacerecord.Read(dir)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !registered[record.ID] {
				unattached = append(unattached, UnattachedStateDir{Path: dir, Name: record.Name, ID: record.ID})
			}
		}
	}
	return unattached, nil
}
