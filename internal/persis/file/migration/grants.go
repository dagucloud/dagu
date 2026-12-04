// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/auth"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/project"
)

// grantWorkspaceRoles gives each user and API key limited to some v2
// workspaces a grant on the project of each workspace it had a role in,
// with that role, and viewer on the default project, which holds the DAGs
// without a workspace that v2 showed it. Project access reads such a user
// or key as having no server-wide role. A grant the user or key has on a
// project already stays, so a second run changes nothing.
func grantWorkspaceRoles(ctx context.Context, server *persisfile.ServerStores, defaultID string, migrated []project.Project) error {
	ids := make(map[string]string, len(migrated))
	for _, p := range migrated {
		ids[p.MigratedFrom] = p.ID
	}
	users, err := server.UserStore()
	if err != nil {
		return fmt.Errorf("open the users: %w", err)
	}
	list, err := users.List(ctx)
	if err != nil {
		return fmt.Errorf("read the users: %w", err)
	}
	for _, user := range list {
		grants, changed := grantsOfWorkspaceAccess(user.WorkspaceAccess, user.ProjectGrants, ids, defaultID)
		if !changed {
			continue
		}
		user.ProjectGrants = grants
		if err := users.Update(ctx, user); err != nil {
			return fmt.Errorf("grant the workspace roles of user %s: %w", user.Username, err)
		}
	}

	keys, err := server.APIKeyStore()
	if err != nil {
		return fmt.Errorf("open the API keys: %w", err)
	}
	apiKeys, err := keys.List(ctx)
	if err != nil {
		return fmt.Errorf("read the API keys: %w", err)
	}
	for _, key := range apiKeys {
		grants, changed := grantsOfWorkspaceAccess(key.WorkspaceAccess, key.ProjectGrants, ids, defaultID)
		if !changed {
			continue
		}
		key.ProjectGrants = grants
		if err := keys.Update(ctx, key); err != nil {
			return fmt.Errorf("grant the workspace roles of API key %s: %w", key.Name, err)
		}
	}
	return nil
}

// grantsOfWorkspaceAccess returns grants with a grant added for each role
// that access gives in a workspace of projectIDs, and viewer on the
// project defaultID, and whether it added any. Access to every workspace
// adds none, since the server-wide role then applies in every project.
func grantsOfWorkspaceAccess(
	access *auth.WorkspaceAccess, grants []auth.ProjectGrant, projectIDs map[string]string, defaultID string,
) ([]auth.ProjectGrant, bool) {
	normalized := auth.NormalizeWorkspaceAccess(access)
	if normalized.All {
		return grants, false
	}
	out := slices.Clone(grants)
	changed := false
	add := func(id string, role auth.Role) {
		if slices.ContainsFunc(out, func(g auth.ProjectGrant) bool { return g.ProjectID == id }) {
			return
		}
		out = append(out, auth.ProjectGrant{ProjectID: id, Role: role})
		changed = true
	}
	for _, grant := range normalized.Grants {
		if id, ok := projectIDs[grant.Workspace]; ok && grant.Role.Valid() && grant.Role != auth.RoleAdmin {
			add(id, grant.Role)
		}
	}
	add(defaultID, auth.RoleViewer)
	return out, changed
}
