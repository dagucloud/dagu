// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package namespaceaccess_test

import (
	"testing"

	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixture is a registry with the default namespace and two others.
type fixture struct {
	checker *namespaceaccess.Checker
	def     namespace.Namespace
	weather namespace.Namespace
	grid    namespace.Namespace
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	ctx := t.Context()
	reg := namespaceregistry.New(t.TempDir())
	def, err := reg.EnsureDefault(ctx)
	require.NoError(t, err)
	weather, err := reg.Create(ctx, namespace.CreateInput{Name: "weather"})
	require.NoError(t, err)
	grid, err := reg.Create(ctx, namespace.CreateInput{Name: "grid"})
	require.NoError(t, err)
	return fixture{checker: namespaceaccess.New(reg), def: def, weather: weather, grid: grid}
}

func TestList(t *testing.T) {
	t.Parallel()
	f := newFixture(t)

	tests := []struct {
		name string
		user *auth.User
		want []namespaceaccess.Access
	}{
		{
			name: "ServerRoleSeesEveryNamespace",
			user: &auth.User{Role: auth.RoleOperator},
			want: []namespaceaccess.Access{
				{Namespace: f.def, Role: auth.RoleOperator},
				{Namespace: f.grid, Role: auth.RoleOperator},
				{Namespace: f.weather, Role: auth.RoleOperator},
			},
		},
		{
			name: "GrantsOnly",
			user: &auth.User{NamespaceGrants: []auth.NamespaceGrant{
				{NamespaceID: f.weather.ID, Role: auth.RoleDeveloper},
			}},
			want: []namespaceaccess.Access{{Namespace: f.weather, Role: auth.RoleDeveloper}},
		},
		{
			name: "HigherOfServerRoleAndGrant",
			user: &auth.User{Role: auth.RoleViewer, NamespaceGrants: []auth.NamespaceGrant{
				{NamespaceID: f.grid.ID, Role: auth.RoleManager},
			}},
			want: []namespaceaccess.Access{
				{Namespace: f.def, Role: auth.RoleViewer},
				{Namespace: f.grid, Role: auth.RoleManager},
				{Namespace: f.weather, Role: auth.RoleViewer},
			},
		},
		{
			// The viewer role of a user limited to some workspaces does not
			// reach every namespace; only the grants count.
			name: "LimitedToWorkspaces",
			user: &auth.User{
				Role: auth.RoleViewer,
				WorkspaceAccess: &auth.WorkspaceAccess{Grants: []auth.WorkspaceGrant{
					{Workspace: "ops", Role: auth.RoleOperator},
				}},
				NamespaceGrants: []auth.NamespaceGrant{{NamespaceID: f.weather.ID, Role: auth.RoleOperator}},
			},
			want: []namespaceaccess.Access{{Namespace: f.weather, Role: auth.RoleOperator}},
		},
		{name: "NoRole", user: &auth.User{}, want: []namespaceaccess.Access{}},
		{name: "NilUser", want: []namespaceaccess.Access{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := f.checker.List(t.Context(), tt.user)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestGet(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := &auth.User{NamespaceGrants: []auth.NamespaceGrant{
		{NamespaceID: f.weather.ID, Role: auth.RoleOperator},
	}}

	got, err := f.checker.Get(t.Context(), user, "Weather")
	require.NoError(t, err)
	assert.Equal(t, namespaceaccess.Access{Namespace: f.weather, Role: auth.RoleOperator}, got)

	admin := &auth.User{Role: auth.RoleAdmin}
	got, err = f.checker.Get(t.Context(), admin, namespace.DefaultName)
	require.NoError(t, err)
	assert.Equal(t, namespaceaccess.Access{Namespace: f.def, Role: auth.RoleAdmin}, got)
}

// A namespace the user has no role in looks exactly like one that does not
// exist, so the API can answer 404 for both.
func TestGetHidesNamespaceWithoutRole(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	user := &auth.User{NamespaceGrants: []auth.NamespaceGrant{
		{NamespaceID: f.weather.ID, Role: auth.RoleOperator},
	}}

	_, hiddenErr := f.checker.Get(t.Context(), user, "grid")
	require.ErrorIs(t, hiddenErr, namespace.ErrNotFound)
	_, missingErr := f.checker.Get(t.Context(), user, "solar")
	require.ErrorIs(t, missingErr, namespace.ErrNotFound)
	assert.Equal(t, `namespace not found: "grid"`, hiddenErr.Error())
	assert.Equal(t, `namespace not found: "solar"`, missingErr.Error())

	_, err := f.checker.Get(t.Context(), nil, "weather")
	require.ErrorIs(t, err, namespace.ErrNotFound)
}
