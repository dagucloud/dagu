// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"maps"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// connectionsPlanner returns the planner of the moves of the connections of
// each v2 workspace, with their token state and tool catalogs, into the
// settings of the project made from the workspace, and of those of DAGs
// without a workspace label into the default project's. The OAuth apps and
// the notification connection stay server-wide. The connections move
// whether connections are on or off.
func connectionsPlanner(cfg *config.Config) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		projects, err := projectregistry.New(cfg.Paths.DataDir).List(ctx)
		if err != nil {
			return nil, err
		}
		owners := map[string]string{secret.GlobalWorkspace: project.DefaultName}
		for _, p := range projects {
			if p.MigratedFrom != "" {
				owners[p.MigratedFrom] = p.Name
			}
		}
		dirs, err := connectionDirs(ctx, cfg, owners)
		if err != nil {
			return nil, err
		}
		var moves []move
		for _, dir := range dirs {
			planned, err := planDir(dir, nil)
			if err != nil {
				return nil, err
			}
			moves = append(moves, planned...)
		}
		return moves, nil
	}
}

// addConnectionMoves adds to report the moves of the v2 directories of
// connections into the projects that plan makes of the workspaces, and into
// the default project.
func addConnectionMoves(ctx context.Context, cfg *config.Config, plan workspacePlan, report *Report) error {
	owners := map[string]string{secret.GlobalWorkspace: project.DefaultName}
	maps.Copy(owners, plan.names)
	dirs, err := connectionDirs(ctx, cfg, owners)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		report.Moves = append(report.Moves, ReportMove{From: dir.V2, To: dir.Dir})
	}
	return nil
}

// connectionDirs returns the v2 directories of the connections of each
// workspace of owners, paired with those of the project owners names for
// it.
func connectionDirs(ctx context.Context, cfg *config.Config, owners map[string]string) ([]persisfile.V2StateDir, error) {
	return persisfile.V2ConnectionDirs(ctx, cfg, func(workspace string) (string, bool) {
		name, ok := owners[workspace]
		return name, ok
	})
}
