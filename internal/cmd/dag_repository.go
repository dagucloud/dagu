// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	filedag "github.com/dagucloud/dagu/v2/internal/persis/file/dag"
)

// warnTestNamedDAGs logs each file in the DAGs directory that discovery skips
// as a test file although it holds a DAG. A process that schedules or serves
// DAGs calls it once at startup.
func warnTestNamedDAGs(ctx *Context) {
	filedag.WarnTestNamedDAGs(ctx, ctx.Config.Paths.DAGsDir, dagDiscoveryOptions(ctx.Config))
}

// dagDiscoveryOptions returns the options with which the server discovers
// the DAG files of a DAG directory.
func dagDiscoveryOptions(cfg *config.Config) filedag.DiscoveryOptions {
	return filedag.DiscoveryOptions{
		Recursive: cfg.DAGDiscovery.Recursive,
		Symlinks:  cfg.DAGDiscovery.Symlinks,
		SkipDirs:  cfg.DAGDiscovery.SkipDirs,
		SkipRoots: cfg.DiscoverySkipRoots(),
		// A project never follows a symbolic link out of its DAG directory.
		ConfineSymlinks: cfg.ProjectsEnabled,
	}
}
