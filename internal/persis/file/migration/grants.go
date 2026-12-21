// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"fmt"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

// grantWorkspaceRoles gives each v2 user, API key, and service account
// limited to some workspaces a grant on the namespace of each workspace it
// had a role in, with that role, and viewer on the default namespace, which
// holds the DAGs without a workspace that v2 showed it. Namespace access reads such a user
// or key as having no server-wide role. An account limited to no workspace,
// as v2's OIDC mapping left a user that no group matched, gets viewer on the
// default namespace alone. An account that has a namespace grant already was
// made or changed with namespaces on, and keeps its grants as they are, so a
// second run changes nothing.
func grantWorkspaceRoles(
	ctx context.Context, cfg *config.Config, server *persisfile.ServerStores,
	registry *namespaceregistry.Registry, migrated []namespace.Namespace, held func() error,
) error {
	ids := make(map[string]string, len(migrated))
	for _, p := range migrated {
		ids[p.MigratedFrom] = p.ID
	}
	var defaultID string
	grantsOf := func(access *auth.WorkspaceAccess, grants []auth.NamespaceGrant) ([]auth.NamespaceGrant, bool, error) {
		if len(grants) > 0 || auth.NormalizeWorkspaceAccess(access).All {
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
			grants, ok, err := grantsOf(user.WorkspaceAccess, user.NamespaceGrants)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			user.NamespaceGrants = grants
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
			grants, ok, err := grantsOf(key.WorkspaceAccess, key.NamespaceGrants)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			key.NamespaceGrants = grants
			if err := keys.Update(ctx, key); err != nil {
				return fmt.Errorf("grant the workspace roles of API key %s: %w", key.Name, err)
			}
		}
	}
	// A service-account key's account holds the access its keys apply, and
	// gets the same grants as the key's own copy above.
	accounts := server.ServiceAccountStore()
	list, err := accounts.List(ctx)
	if err != nil {
		return fmt.Errorf("read the service accounts: %w", err)
	}
	for _, account := range list {
		grants, ok, err := grantsOf(account.WorkspaceAccess, account.NamespaceGrants)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		account.NamespaceGrants = grants
		if err := accounts.Update(ctx, account); err != nil {
			return fmt.Errorf("grant the workspace roles of service account %s: %w", account.Name, err)
		}
	}
	return nil
}

// grantsOfWorkspaceAccess returns a grant for each role that access, which
// is limited to some workspaces, gives in a workspace of namespaceIDs, and
// the Fallback viewer grant on the namespace defaultID.
func grantsOfWorkspaceAccess(access *auth.WorkspaceAccess, namespaceIDs map[string]string, defaultID string) []auth.NamespaceGrant {
	var grants []auth.NamespaceGrant
	for _, grant := range auth.NormalizeWorkspaceAccess(access).Grants {
		id, ok := namespaceIDs[grant.Workspace]
		if ok && grant.Role.Valid() && grant.Role != auth.RoleAdmin &&
			!slices.ContainsFunc(grants, func(g auth.NamespaceGrant) bool { return g.NamespaceID == id }) {
			grants = append(grants, auth.NamespaceGrant{NamespaceID: id, Role: grant.Role})
		}
	}
	return append(grants, auth.NamespaceGrant{NamespaceID: defaultID, Role: auth.RoleViewer, Fallback: true})
}
