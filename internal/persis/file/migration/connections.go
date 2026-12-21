// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"maps"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

// connectionsPlanner returns the planner of the moves of the connections of
// each v2 workspace, with their token state and tool catalogs, into the
// settings of the namespace made from the workspace, and of those of DAGs
// without a workspace label into the default namespace's. The OAuth apps and
// the notification connection stay server-wide. The connections move
// whether connections are on or off.
func connectionsPlanner(cfg *config.Config) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		namespaces, err := namespaceregistry.New(cfg.Paths.DataDir).List(ctx)
		if err != nil {
			return nil, err
		}
		owners := map[string]string{secret.GlobalWorkspace: namespace.DefaultName}
		for _, p := range namespaces {
			if p.MigratedFrom != "" {
				owners[p.MigratedFrom] = p.Name
			}
		}
		dirs, err := connectionDirs(cfg, owners)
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
// connections into the namespaces that plan makes of the workspaces, and into
// the default namespace.
func addConnectionMoves(cfg *config.Config, plan workspacePlan, report *Report) error {
	owners := map[string]string{secret.GlobalWorkspace: namespace.DefaultName}
	maps.Copy(owners, plan.names)
	dirs, err := connectionDirs(cfg, owners)
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		report.Moves = append(report.Moves, ReportMove{From: dir.V2, To: dir.Dir})
	}
	return nil
}

// connectionDirs returns the v2 directories of the connections of each
// workspace of owners, paired with those of the namespace owners names for
// it.
func connectionDirs(cfg *config.Config, owners map[string]string) ([]persisfile.V2StateDir, error) {
	return persisfile.V2ConnectionDirs(cfg, func(workspace string) (string, bool) {
		name, ok := owners[workspace]
		return name, ok
	})
}
