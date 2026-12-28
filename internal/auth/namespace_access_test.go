// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFallbackOnlyIn(t *testing.T) {
	const namespaceID = "default-id"
	fallback := NamespaceGrant{NamespaceID: namespaceID, Role: RoleViewer, Fallback: true}
	tests := []struct {
		name       string
		serverRole Role
		grants     []NamespaceGrant
		want       bool
	}{
		{name: "FallbackGrantOnly", grants: []NamespaceGrant{fallback}, want: true},
		{name: "ServerRole", serverRole: RoleViewer, grants: []NamespaceGrant{fallback}},
		{name: "RealGrant", grants: []NamespaceGrant{{NamespaceID: namespaceID, Role: RoleViewer}}},
		{name: "FallbackOnAnotherNamespace", grants: []NamespaceGrant{{NamespaceID: "other", Role: RoleViewer, Fallback: true}}},
		{name: "NoGrant"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, FallbackOnlyIn(tt.serverRole, tt.grants, namespaceID))
		})
	}
}

func TestRoleInNamespace(t *testing.T) {
	const namespaceID = "namespace-a"
	tests := []struct {
		name       string
		serverRole Role
		grants     []NamespaceGrant
		want       Role
	}{
		{name: "ServerRoleOnly", serverRole: RoleOperator, want: RoleOperator},
		{
			name:   "GrantOnly",
			grants: []NamespaceGrant{{NamespaceID: namespaceID, Role: RoleDeveloper}},
			want:   RoleDeveloper,
		},
		{
			name:       "GrantAboveServerRole",
			serverRole: RoleViewer,
			grants:     []NamespaceGrant{{NamespaceID: namespaceID, Role: RoleManager}},
			want:       RoleManager,
		},
		{
			name:       "ServerRoleAboveGrant",
			serverRole: RoleAdmin,
			grants:     []NamespaceGrant{{NamespaceID: namespaceID, Role: RoleViewer}},
			want:       RoleAdmin,
		},
		{
			name:   "GrantOnAnotherNamespace",
			grants: []NamespaceGrant{{NamespaceID: "namespace-b", Role: RoleManager}},
			want:   RoleNone,
		},
		{name: "Neither", want: RoleNone},
		{
			// Admin applies only server-wide, so an admin grant counts for nothing.
			name:   "AdminGrant",
			grants: []NamespaceGrant{{NamespaceID: namespaceID, Role: RoleAdmin}},
			want:   RoleNone,
		},
		{
			// A role this version does not know gives no access.
			name:       "UnknownRoles",
			serverRole: Role("owner"),
			grants:     []NamespaceGrant{{NamespaceID: namespaceID, Role: Role("owner")}},
			want:       RoleNone,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, RoleInNamespace(tt.serverRole, tt.grants, namespaceID))
		})
	}
}

func TestValidateNamespaceGrants(t *testing.T) {
	exists := func(id string) bool { return id == "namespace-a" || id == "namespace-b" }
	tests := []struct {
		name    string
		grants  []NamespaceGrant
		wantErr string
	}{
		{name: "None"},
		{
			name: "Valid",
			grants: []NamespaceGrant{
				{NamespaceID: "namespace-a", Role: RoleManager},
				{NamespaceID: "namespace-b", Role: RoleViewer},
			},
		},
		{
			name:    "MissingNamespaceID",
			grants:  []NamespaceGrant{{Role: RoleViewer}},
			wantErr: "namespace ID is required",
		},
		{
			name: "RepeatedNamespace",
			grants: []NamespaceGrant{
				{NamespaceID: "namespace-a", Role: RoleViewer},
				{NamespaceID: "namespace-a", Role: RoleOperator},
			},
			wantErr: "more than one grant",
		},
		{
			name:    "InvalidRole",
			grants:  []NamespaceGrant{{NamespaceID: "namespace-a", Role: Role("owner")}},
			wantErr: "invalid role",
		},
		{
			name:    "Admin",
			grants:  []NamespaceGrant{{NamespaceID: "namespace-a", Role: RoleAdmin}},
			wantErr: "admin applies only server-wide",
		},
		{
			name:    "UnknownNamespace",
			grants:  []NamespaceGrant{{NamespaceID: "namespace-c", Role: RoleViewer}},
			wantErr: "does not exist",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateNamespaceGrants(tt.grants, exists)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrInvalidNamespaceGrant)
			assert.ErrorContains(t, err, tt.wantErr)
		})
	}

	t.Run("NilExistsAcceptsAnyNamespace", func(t *testing.T) {
		require.NoError(t, ValidateNamespaceGrants([]NamespaceGrant{{NamespaceID: "namespace-c", Role: RoleViewer}}, nil))
	})
}
