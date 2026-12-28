// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/yamlutil"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/dagucloud/dagu/v3/internal/workspace"
)

// baseConfigPerm keeps the credentials that a base config can hold from
// other users of the host.
const baseConfigPerm = 0o600

// baseConfigPlanner returns the planner that gives each namespace made from a
// v2 workspace a base.yaml with the settings that v2's base configs gave the
// workspace. It writes the files while planning and plans no move. A namespace
// that has a base.yaml keeps it, so a killed attempt resumes with the same
// result.
func baseConfigPlanner(cfg *config.Config, held func() error) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		namespaces, err := namespaceregistry.New(cfg.Paths.DataDir).List(ctx)
		if err != nil {
			return nil, err
		}
		server := persisfile.NewServerStores(cfg)
		var copies []namespace.Namespace
		sources := make(map[string][]string)
		for _, p := range namespaces {
			if p.MigratedFrom == "" {
				continue
			}
			// A base.yaml would bring a namespace back whose DAGs are gone.
			state, err := server.NamespaceState(ctx, p)
			if err != nil {
				return nil, err
			}
			if state != persisfile.NamespaceStateActive {
				continue
			}
			files, copied, err := namespaceBaseConfig(cfg, p.Name, p.MigratedFrom)
			if err != nil {
				return nil, err
			}
			if copied {
				copies = append(copies, p)
				sources[p.Name] = files
			}
		}
		// The report comes first: a later attempt does not list the files that
		// this one wrote.
		if err := reportBaseConfigs(ctx, cfg, sources, held); err != nil {
			return nil, err
		}
		for _, p := range copies {
			if err := copyBaseConfig(ctx, cfg, p, sources[p.Name], held); err != nil {
				return nil, fmt.Errorf("give namespace %s the base config of workspace %s: %w", p.Name, p.MigratedFrom, err)
			}
		}
		return nil, nil
	}
}

// copyBaseConfig writes the base.yaml of p from v2's base configs that exist,
// files, unless they set nothing.
func copyBaseConfig(ctx context.Context, cfg *config.Config, p namespace.Namespace, files []string, held func() error) error {
	header := baseConfigHeader(p.MigratedFrom, files)
	content, err := spec.MergeBaseConfigFiles(v2BaseConfigFiles(cfg, p.MigratedFrom))
	if invalid, ok := errors.AsType[*spec.InvalidBaseConfigError](err); ok {
		// On v2, such a file kept the DAGs of the workspace from loading. With
		// a copy of it they still do not load, instead of running without
		// their settings, and the other namespaces start.
		logger.Warn(ctx, "A base config of v2 is not valid, so the DAGs of the namespace made from the workspace do not load; "+
			"correct the namespace's base.yaml, and add the settings of the workspace's other base config to it",
			tag.Name(p.Name), tag.File(invalid.Path), tag.Error(invalid.Err))
		header = invalidBaseConfigHeader(p.MigratedFrom, invalid.Path, files)
		content, err = fileutil.ReadFile(invalid.Path)
	}
	if err != nil || content == nil {
		return err
	}
	path, err := cfg.NamespaceBaseConfig(p.Name)
	if err != nil {
		return err
	}
	if err := held(); err != nil {
		return err
	}
	content = append([]byte(header), yamlutil.TrimByteOrderMark(content)...)
	dir := filepath.Dir(path)
	if err = fileutil.MkdirAll(dir, dirPerm); err == nil {
		err = fileutil.WriteFileAtomic(path, content, baseConfigPerm)
	}
	if err != nil {
		return fmt.Errorf("without base.yaml in %s, its DAGs would run without the settings of %s; make the directory writable, "+
			"create the file, or set paths.namespaces_dir to another directory, then start Dagu again: %w", dir, strings.Join(files, " and "), err)
	}
	logger.Info(ctx, "Wrote the base config of a namespace made from a workspace; "+
		"a change to the base configs of v2 no longer reaches the namespace",
		tag.Name(p.Name), tag.File(path), slog.Any("from", files))
	return nil
}

// baseConfigHeader returns the comment that says what the base.yaml of the
// namespace made from workspace ws was made from.
func baseConfigHeader(ws string, files []string) string {
	return fmt.Sprintf("# Dagu made this file when it upgraded workspace %q from v2, from:\n#   %s\n"+
		"# A change to a file above no longer reaches this namespace. Change this file instead.\n\n",
		ws, strings.Join(files, "\n#   "))
}

// invalidBaseConfigHeader returns the comment above a copy of the file at
// path, which is not valid and was alone copied of files.
func invalidBaseConfigHeader(ws, path string, files []string) string {
	header := baseConfigHeader(ws, []string{path})
	others := slices.DeleteFunc(slices.Clone(files), func(file string) bool { return file == path })
	if len(others) == 0 {
		return header
	}
	return fmt.Sprintf("%s# That file is not valid, so this one lacks the settings of:\n#   %s\n\n",
		header, strings.Join(others, "\n#   "))
}

// v2BaseConfigFiles returns the base configs that v2 applied to the DAGs of
// workspace ws, or to those of no workspace when ws is "": paths.base_config,
// and the workspace's own over it. Each is "" when there is no such file to
// look for.
func v2BaseConfigFiles(cfg *config.Config, ws string) (global, own string) {
	return cfg.Paths.BaseConfig, workspace.BaseConfigPath(cfg.Paths.DAGsDir, ws)
}
