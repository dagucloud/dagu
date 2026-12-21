// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package trustedproxyprovision

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/service/authmapping"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProcessLoginMapsNamespaceGrants(t *testing.T) {
	ctx := context.Background()
	registry := namespaceregistry.New(t.TempDir())
	payments, err := registry.Create(ctx, namespace.CreateInput{Name: "payments"})
	require.NoError(t, err)
	userStore := newTestUserStore(t)
	seedUser(t, userStore, "admin")
	service := newTestService(t, userStore, func(config *Config) {
		config.RoleMapping.Namespaces = registry
		config.RoleMapping.NamespaceMappings = map[string][]authmapping.NamespaceGrantConfig{
			"Payments": {{Namespace: "payments", Role: auth.RoleManager}},
		}
		config.RoleMapping.DefaultNamespaceAccess = authmapping.DefaultWorkspaceAccessNone
	})

	user, created, err := service.ProcessLogin(ctx, "alice", []string{"Payments"})
	require.NoError(t, err)
	assert.True(t, created)
	assert.Equal(t, auth.RoleViewer, user.Role)
	assert.Equal(t, &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{}}, user.WorkspaceAccess)
	assert.Equal(t, []auth.NamespaceGrant{{NamespaceID: payments.ID, Role: auth.RoleManager}}, user.NamespaceGrants)

	// Group names keep their case, so "payments" matches no mapping.
	user, created, err = service.ProcessLogin(ctx, "alice", []string{"payments"})
	require.NoError(t, err)
	assert.False(t, created)
	assert.Empty(t, user.NamespaceGrants)
	persisted, err := userStore.GetByID(ctx, user.ID)
	require.NoError(t, err)
	assert.Empty(t, persisted.NamespaceGrants)
}

// Without a namespace registry, login leaves namespace grants as stored.
func TestProcessLoginKeepsNamespaceGrantsWithoutRegistry(t *testing.T) {
	ctx := context.Background()
	userStore := newTestUserStore(t)
	grants := []auth.NamespaceGrant{{NamespaceID: "namespace-a", Role: auth.RoleManager}}
	existing := auth.NewUser("trusted", "", auth.RoleViewer)
	existing.AuthProvider = auth.AuthProviderProxy
	existing.TrustedProxyUser = "opaque-user"
	existing.NamespaceGrants = grants
	require.NoError(t, userStore.Create(ctx, existing))
	service := newTestService(t, userStore, func(config *Config) {
		config.RoleMapping.GroupMappings = map[string]auth.Role{"Operators": auth.RoleOperator}
	})

	user, _, err := service.ProcessLogin(ctx, "opaque-user", []string{"Operators"})
	require.NoError(t, err)
	assert.Equal(t, auth.RoleOperator, user.Role)
	assert.Equal(t, grants, user.NamespaceGrants)
}
