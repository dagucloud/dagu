// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/projectregistry"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// grantWorkspaceRoles gives each v2 user and API key limited to some
// workspaces a grant on the project of each workspace it had a role in,
// with that role, and viewer on the default project, which holds the DAGs
// without a workspace that v2 showed it. Project access reads such a user
// or key as having no server-wide role. An account that has a project grant
// already, or access limited to no workspace, was made or changed with
// projects on, and keeps its grants as they are, so a second run changes
// nothing.
func grantWorkspaceRoles(
	ctx context.Context, cfg *config.Config, server *persisfile.ServerStores,
	registry *projectregistry.Registry, migrated []project.Project, held func() error,
) error {
	ids := make(map[string]string, len(migrated))
	for _, p := range migrated {
		ids[p.MigratedFrom] = p.ID
	}
	var defaultID string
	grantsOf := func(access *auth.WorkspaceAccess, grants []auth.ProjectGrant) ([]auth.ProjectGrant, bool, error) {
		// v2 kept limited access only with a workspace grant. Access that
		// is limited to no workspace was set with projects on.
		normalized := auth.NormalizeWorkspaceAccess(access)
		if len(grants) > 0 || normalized.All || len(normalized.Grants) == 0 {
			return nil, false, nil
		}
		if defaultID == "" {
			def, err := registry.EnsureDefault(ctx)
			if err != nil {
				return nil, false, err
			}
			defaultID = def.ID
		}
		if err := held(); err != nil {
			return nil, false, err
		}
		return grantsOfWorkspaceAccess(access, ids, defaultID), true, nil
	}

	if cfg.Paths.UsersDir != "" {
		users, err := server.UserStore()
		if err != nil {
			return fmt.Errorf("open the users: %w", err)
		}
		list, err := users.List(ctx)
		if err != nil {
			return fmt.Errorf("read the users: %w", err)
		}
		for _, user := range list {
			grants, ok, err := grantsOf(user.WorkspaceAccess, user.ProjectGrants)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			user.ProjectGrants = grants
			if err := users.Update(ctx, user); err != nil {
				return fmt.Errorf("grant the workspace roles of user %s: %w", user.Username, err)
			}
		}
	}
	if cfg.Paths.APIKeysDir != "" {
		keys, err := server.APIKeyStore()
		if err != nil {
			return fmt.Errorf("open the API keys: %w", err)
		}
		list, err := keys.List(ctx)
		if err != nil {
			return fmt.Errorf("read the API keys: %w", err)
		}
		for _, key := range list {
			grants, ok, err := grantsOf(key.WorkspaceAccess, key.ProjectGrants)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			key.ProjectGrants = grants
			if err := keys.Update(ctx, key); err != nil {
				return fmt.Errorf("grant the workspace roles of API key %s: %w", key.Name, err)
			}
		}
	}
	return nil
}

// grantsOfWorkspaceAccess returns a grant for each role that access, which
// is limited to some workspaces, gives in a workspace of projectIDs, and
// viewer on the project defaultID.
func grantsOfWorkspaceAccess(access *auth.WorkspaceAccess, projectIDs map[string]string, defaultID string) []auth.ProjectGrant {
	var grants []auth.ProjectGrant
	add := func(id string, role auth.Role) {
		if !slices.ContainsFunc(grants, func(g auth.ProjectGrant) bool { return g.ProjectID == id }) {
			grants = append(grants, auth.ProjectGrant{ProjectID: id, Role: role})
		}
	}
	for _, grant := range auth.NormalizeWorkspaceAccess(access).Grants {
		if id, ok := projectIDs[grant.Workspace]; ok && grant.Role.Valid() && grant.Role != auth.RoleAdmin {
			add(id, grant.Role)
		}
	}
	add(defaultID, auth.RoleViewer)
	return grants
}
