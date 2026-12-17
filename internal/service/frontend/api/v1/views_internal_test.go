// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/service/projectaccess"
	"github.com/stretchr/testify/assert"
)

// Migration keeps the views v2 saved for a workspace in the default project,
// where such a view keeps the access its workspace gives: a caller with only
// the viewer grant migration adds there does not see it, and the workspace's
// developer still changes it. In another project, the role there decides.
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
		return withProjectScope(ctx, projectaccess.Access{Project: project.Project{Name: name}, Role: auth.RoleViewer})
	}

	assert.True(t, a.canViewViewWorkspace(in(project.DefaultName), "ops"))
	assert.False(t, a.canViewViewWorkspace(in(project.DefaultName), "billing"))
	assert.NoError(t, a.requireViewWriteForWorkspace(in(project.DefaultName), "ops"))
	assert.Error(t, a.requireViewWriteForWorkspace(in("infra"), "ops"))
}
