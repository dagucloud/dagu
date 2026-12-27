// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	"github.com/stretchr/testify/assert"
)

// Migration keeps the views v2 saved for a workspace in the default namespace,
// where such a view keeps the access its workspace gives: a caller with only
// the viewer grant migration adds there does not see it, and the workspace's
// developer still changes it. In another namespace, the role there decides.
func TestViewRoleOfWorkspaceView(t *testing.T) {
	t.Parallel()
	a := &API{}
	opsDeveloper := &auth.User{
		Role: auth.RoleViewer,
		// Dagu Cloud users have roles without a local auth service.
		AuthProvider: auth.AuthProviderCloud,
		WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
			{Workspace: "ops", Role: auth.RoleDeveloper},
		}},
	}
	in := func(name string) context.Context {
		ctx := auth.WithUser(context.Background(), opsDeveloper)
		return withNamespaceScope(ctx, namespaceaccess.Access{Namespace: namespace.Namespace{Name: name}, Role: auth.RoleViewer})
	}

	assert.True(t, a.canViewViewWorkspace(in(namespace.DefaultName), "ops"))
	assert.False(t, a.canViewViewWorkspace(in(namespace.DefaultName), "billing"))
	assert.NoError(t, a.requireViewWriteForWorkspace(in(namespace.DefaultName), "ops"))
	assert.Error(t, a.requireViewWriteForWorkspace(in("infra"), "ops"))
}
