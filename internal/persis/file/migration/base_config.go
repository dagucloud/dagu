// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
			if err := copyBaseConfig(ctx, cfg, p, held); err != nil {
				return nil, fmt.Errorf("give namespace %s the base config of workspace %s: %w", p.Name, p.MigratedFrom, err)
			}
		}
		return nil, nil
	}
}

// copyBaseConfig writes the base.yaml of p, unless it has one or v2's base
// configs set nothing.
func copyBaseConfig(ctx context.Context, cfg *config.Config, p namespace.Namespace, held func() error) error {
	files, copied, err := namespaceBaseConfig(cfg, p.Name, p.MigratedFrom)
	if err != nil || !copied {
		return err
	}
	content, err := spec.MergeBaseConfigFiles(files...)
	if invalid, ok := errors.AsType[*spec.InvalidBaseConfigError](err); ok {
		// On v2, such a file kept the DAGs of the workspace from loading. With
		// a copy of it they still do not load, instead of running without
		// their settings, and the other namespaces start.
		logger.Warn(ctx, "A base config is not valid YAML, so the DAGs of the namespace made from the workspace do not load; "+
			"fix the namespace's base.yaml, and add the settings of the workspace's other base config to it",
			tag.Name(p.Name), tag.File(invalid.Path), tag.Error(invalid.Err))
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
	content = append([]byte(baseConfigHeader(p.MigratedFrom, files)), yamlutil.TrimByteOrderMark(content)...)
	dir := filepath.Dir(path)
	if err = fileutil.MkdirAll(dir, dirPerm); err == nil {
		err = fileutil.WriteFileAtomic(path, content, baseConfigPerm)
	}
	if err != nil {
		return fmt.Errorf("without base.yaml in %s, its DAGs would run without the settings of %s; make the directory writable, "+
			"or create the file, then start Dagu again: %w", dir, strings.Join(files, " and "), err)
	}
	return nil
}

// baseConfigHeader returns the comment that says what the base.yaml of the
// namespace made from workspace ws was made from.
func baseConfigHeader(ws string, files []string) string {
	return fmt.Sprintf("# Dagu made this file when it upgraded workspace %q from v2, from:\n#   %s\n"+
		"# A change to a file above no longer reaches this namespace. Change this file instead.\n\n",
		ws, strings.Join(files, "\n#   "))
}

// v2BaseConfigFiles returns the base configs that v2 applied to the DAGs of
// workspace ws, or to those of no workspace when ws is "", each over the one
// before it: paths.base_config, then the workspace's own. Neither needs to
// exist.
func v2BaseConfigFiles(cfg *config.Config, ws string) []string {
	var files []string
	for _, file := range []string{cfg.Paths.BaseConfig, workspace.BaseConfigPath(cfg.Paths.DAGsDir, ws)} {
		if file != "" {
			files = append(files, file)
		}
	}
	return files
}
