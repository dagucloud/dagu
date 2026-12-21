// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

const namespacesOn = "experimental_namespaces: true\n"

const workspaceAccessYAML = `
auth:
  mode: builtin
  oidc:
    role_mapping:
      workspace_mappings:
        sre:
          - workspace: payments
            role: operator
      default_workspace_access: none
  proxy:
    enabled: true
    headers:
      user: X-User
      groups: X-Groups
    role_mapping:
      workspace_mappings:
        Team:
          - workspace: payments
            role: developer
          - workspace: Payments
            role: viewer
      default_workspace_access: all
`

// With namespaces off, the namespace keys are not read and the workspace keys
// keep their v2 meaning with no warning.
func TestLoad_NamespaceAccessKeysWhileNamespacesOff(t *testing.T) {
	cfg := loadFromYAML(t, workspaceAccessYAML+`
      namespace_mappings:
        Team:
          - namespace: payments
            role: viewer
`)

	oidc, proxy := cfg.Server.Auth.OIDC.RoleMapping, cfg.Server.Auth.Proxy.RoleMapping
	require.Nil(t, oidc.NamespaceMappings)
	require.Empty(t, oidc.DefaultNamespaceAccess)
	require.Nil(t, proxy.NamespaceMappings)
	require.Empty(t, proxy.DefaultNamespaceAccess)
	require.Equal(t, map[string][]OIDCWorkspaceGrant{"sre": {{Workspace: "payments", Role: "operator"}}}, oidc.WorkspaceMappings)
	require.Equal(t, OIDCDefaultWorkspaceAccessNone, oidc.DefaultWorkspaceAccess)
	require.Equal(t, TrustedProxyDefaultWorkspaceAccessAll, proxy.DefaultWorkspaceAccess)
	for _, warning := range cfg.Warnings {
		require.NotContains(t, warning, "namespace")
	}
}

// With namespaces off, the namespace mapping variables are not read, so a value
// v2 never parsed cannot stop the config from loading.
func TestLoad_NamespaceMappingEnvironmentWhileNamespacesOff(t *testing.T) {
	t.Setenv("DAGU_AUTH_OIDC_NAMESPACE_MAPPINGS", "not json")
	t.Setenv("DAGU_AUTH_PROXY_NAMESPACE_MAPPINGS", "not json")

	cfg := loadFromYAML(t, "auth:\n  mode: builtin\n")
	require.Nil(t, cfg.Server.Auth.OIDC.RoleMapping.NamespaceMappings)
	require.Nil(t, cfg.Server.Auth.Proxy.RoleMapping.NamespaceMappings)

	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte("auth:\n  mode: builtin\n"), 0600))
	_, err := NewOIDCPolicyLoader([]string{configFile}, OIDCPolicy{}, false).Load()
	require.NoError(t, err)

	err = loadWithErrorFromYAML(t, namespacesOn+"auth:\n  mode: builtin\n")
	require.ErrorContains(t, err, "DAGU_AUTH_OIDC_NAMESPACE_MAPPINGS")
}

func TestLoad_NamespaceAccessKeys(t *testing.T) {
	cfg := loadFromYAML(t, namespacesOn+`
auth:
  mode: builtin
  oidc:
    role_mapping:
      namespace_mappings:
        sre:
          - namespace: payments
            role: operator
      default_namespace_access: none
  proxy:
    enabled: true
    headers:
      user: X-User
      groups: X-Groups
    role_mapping:
      namespace_mappings:
        Team:
          - namespace: payments
            role: developer
        team:
          - namespace: default
            role: viewer
      default_namespace_access: all
`)

	oidc, proxy := cfg.Server.Auth.OIDC.RoleMapping, cfg.Server.Auth.Proxy.RoleMapping
	require.Equal(t, map[string][]NamespaceMappingGrant{"sre": {{Namespace: "payments", Role: "operator"}}}, oidc.NamespaceMappings)
	require.Equal(t, namespaceAccessNone, oidc.DefaultNamespaceAccess)
	// Proxy group names keep their case, as with the workspace keys.
	require.Equal(t, map[string][]NamespaceMappingGrant{
		"Team": {{Namespace: "payments", Role: "developer"}},
		"team": {{Namespace: "default", Role: "viewer"}},
	}, proxy.NamespaceMappings)
	require.Equal(t, namespaceAccessAll, proxy.DefaultNamespaceAccess)
	require.False(t, oidc.DefaultAccessFromWorkspaceKey)
	require.False(t, proxy.DefaultAccessFromWorkspaceKey)
	require.Empty(t, cfg.Warnings)
}

func TestLoad_NamespaceAccessDefaults(t *testing.T) {
	cfg := loadFromYAML(t, namespacesOn+"auth:\n  mode: builtin\n")

	require.Equal(t, namespaceAccessAll, cfg.Server.Auth.OIDC.RoleMapping.DefaultNamespaceAccess)
	require.Equal(t, namespaceAccessNone, cfg.Server.Auth.Proxy.RoleMapping.DefaultNamespaceAccess)
}

// Each workspace mapping reads as a namespace mapping that also gives viewer
// on the default namespace, which v2 showed to every user limited to
// workspaces. Workspace names differing in case only are two workspaces.
func TestLoad_WorkspaceKeysReadAsNamespaceKeys(t *testing.T) {
	cfg := loadFromYAML(t, namespacesOn+workspaceAccessYAML)

	oidc, proxy := cfg.Server.Auth.OIDC.RoleMapping, cfg.Server.Auth.Proxy.RoleMapping
	require.Equal(t, map[string][]NamespaceMappingGrant{"sre": {
		{Namespace: "payments", Role: "operator"}, {Namespace: "default", Role: "viewer"},
	}}, oidc.NamespaceMappings)
	require.Equal(t, namespaceAccessNone, oidc.DefaultNamespaceAccess)
	require.Equal(t, map[string][]NamespaceMappingGrant{"Team": {
		{Namespace: "payments", Role: "developer"}, {Namespace: "Payments", Role: "viewer"}, {Namespace: "default", Role: "viewer"},
	}}, proxy.NamespaceMappings)
	require.Equal(t, namespaceAccessAll, proxy.DefaultNamespaceAccess)
	require.True(t, oidc.DefaultAccessFromWorkspaceKey)
	require.True(t, proxy.DefaultAccessFromWorkspaceKey)
	for prefix, roles := range map[string]string{
		"auth.oidc.role_mapping.":  "group_mappings or role_attribute_path role",
		"auth.proxy.role_mapping.": "group_mappings role",
	} {
		require.Contains(t, cfg.Warnings, prefix+"workspace_mappings is read as "+prefix+"namespace_mappings until v3.1, "+
			"gives each group viewer on the default namespace, and yields to a matched "+roles+"; "+
			"when renaming it to "+prefix+"namespace_mappings, add {namespace: default, role: viewer} to each group, "+
			"write each workspace as the name of the namespace migration made of it (dagu namespace list shows it), "+
			"and first check each user in a mapped group who also gets a "+roles+", "+
			"since that user then gets the higher of the two, and settle each DAG file that migration "+
			"logged as hidden for its workspace label, since that viewer grant then shows it")
	}
	// none keeps a meaning default_namespace_access: none lacks, so the
	// warning says to keep it; another value is renamed as it is.
	require.Contains(t, cfg.Warnings, "auth.oidc.role_mapping.default_workspace_access: none gives a user no mapping matches "+
		"viewer on the default namespace, as on v2; keep it until v3.1, since "+
		"auth.oidc.role_mapping.default_namespace_access: none gives that user no role")
	require.Contains(t, cfg.Warnings, "auth.proxy.role_mapping.default_workspace_access is read as "+
		"auth.proxy.role_mapping.default_namespace_access until v3.1; replace "+
		"auth.proxy.role_mapping.default_workspace_access: all with auth.proxy.role_mapping.default_namespace_access: all")
}

// Proxy authentication with workspace mappings and no default access key
// keeps v2's built-in none, which gave an unmatched user viewer on the DAGs
// without a workspace.
func TestLoad_ProxyWorkspaceMappingsKeepBuiltInDefault(t *testing.T) {
	cfg := loadFromYAML(t, namespacesOn+`
auth:
  mode: builtin
  proxy:
    enabled: true
    headers: {user: X-User, groups: X-Groups}
    role_mapping:
      workspace_mappings:
        Team:
          - {workspace: payments, role: developer}
`)
	proxy := cfg.Server.Auth.Proxy.RoleMapping
	require.Equal(t, namespaceAccessNone, proxy.DefaultNamespaceAccess)
	require.True(t, proxy.DefaultAccessFromWorkspaceKey)
	require.False(t, proxy.DefaultAccessBuiltIn)
	require.Contains(t, cfg.Warnings, "auth.proxy.role_mapping.workspace_mappings keeps v2's built-in default, "+
		"which gives a user no mapping matches viewer on the default namespace; when renaming it to "+
		"auth.proxy.role_mapping.namespace_mappings, also set auth.proxy.role_mapping.default_workspace_access: none")
}

// Proxy authentication that sets no default access key and no mappings
// uses the built-in default, whose meaning depends on whether the data
// directory was migrated from v2. A set key is not the built-in default.
func TestLoad_ProxyDefaultAccessBuiltIn(t *testing.T) {
	const proxyYAML = `
auth:
  mode: builtin
  proxy:
    enabled: true
    headers: {user: X-User, groups: X-Groups}
`
	cfg := loadFromYAML(t, namespacesOn+proxyYAML)
	require.True(t, cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessBuiltIn)
	require.False(t, cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessFromWorkspaceKey)

	cfg = loadFromYAML(t, namespacesOn+proxyYAML+"    role_mapping:\n      default_namespace_access: none\n")
	require.False(t, cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessBuiltIn)

	// An explicit namespace_mappings, even empty, is the namespace key, whose
	// default gives no role.
	cfg = loadFromYAML(t, namespacesOn+proxyYAML+"    role_mapping:\n      namespace_mappings: {}\n")
	require.False(t, cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessBuiltIn)

	// An empty workspace_mappings maps nothing, so it is no reason to keep
	// v2's meaning.
	cfg = loadFromYAML(t, namespacesOn+proxyYAML+"    role_mapping:\n      workspace_mappings: {}\n")
	require.True(t, cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessBuiltIn)
	require.False(t, cfg.Server.Auth.Proxy.RoleMapping.DefaultAccessFromWorkspaceKey)
	require.Contains(t, cfg.Warnings, "auth.proxy.role_mapping.workspace_mappings maps no group; "+
		"remove it rather than renaming it to auth.proxy.role_mapping.namespace_mappings")
}

func TestLoad_WorkspaceKeysReadAsNamespaceKeysFromEnvironment(t *testing.T) {
	cfg := loadWithEnv(t, namespacesOn+"auth:\n  mode: builtin\n", map[string]string{
		"DAGU_AUTH_OIDC_WORKSPACE_MAPPINGS":        `{"sre":[{"workspace":"payments","role":"viewer"}]}`,
		"DAGU_AUTH_OIDC_DEFAULT_NAMESPACE_ACCESS":  "none",
		"DAGU_AUTH_PROXY_NAMESPACE_MAPPINGS":       `{"Team":[{"namespace":"payments","role":"manager"}]}`,
		"DAGU_AUTH_PROXY_DEFAULT_NAMESPACE_ACCESS": "all",
	})

	oidc, proxy := cfg.Server.Auth.OIDC.RoleMapping, cfg.Server.Auth.Proxy.RoleMapping
	require.Equal(t, map[string][]NamespaceMappingGrant{"sre": {
		{Namespace: "payments", Role: "viewer"}, {Namespace: "default", Role: "viewer"},
	}}, oidc.NamespaceMappings)
	require.Equal(t, namespaceAccessNone, oidc.DefaultNamespaceAccess)
	require.Equal(t, map[string][]NamespaceMappingGrant{"Team": {{Namespace: "payments", Role: "manager"}}}, proxy.NamespaceMappings)
	require.Equal(t, namespaceAccessAll, proxy.DefaultNamespaceAccess)
}

func TestLoad_NamespaceAccessKeyErrors(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		env     map[string]string
		wantErr string
	}{
		{
			name: "WorkspaceAndNamespaceMappings",
			yaml: `
auth:
  mode: builtin
  oidc:
    role_mapping:
      workspace_mappings:
        sre: [{workspace: payments, role: viewer}]
      namespace_mappings:
        sre: [{namespace: payments, role: viewer}]
      default_namespace_access: none
`,
			wantErr: "auth.oidc.role_mapping.workspace_mappings and auth.oidc.role_mapping.namespace_mappings are both set",
		},
		{
			name: "WorkspaceAndNamespaceDefaultFromEnvironment",
			yaml: "auth:\n  mode: builtin\n",
			env: map[string]string{
				"DAGU_AUTH_PROXY_DEFAULT_WORKSPACE_ACCESS": "all",
				"DAGU_AUTH_PROXY_DEFAULT_NAMESPACE_ACCESS": "all",
			},
			wantErr: "auth.proxy.role_mapping.default_workspace_access and auth.proxy.role_mapping.default_namespace_access are both set",
		},
		{
			name: "OIDCMappingsWithoutDefault",
			yaml: `
auth:
  mode: builtin
  oidc:
    role_mapping:
      namespace_mappings:
        sre: [{namespace: payments, role: viewer}]
`,
			wantErr: "auth.oidc.role_mapping.default_namespace_access must be set to all or none",
		},
		{
			name: "AdminRole",
			yaml: `
auth:
  mode: builtin
  oidc:
    role_mapping:
      namespace_mappings:
        sre: [{namespace: payments, role: admin}]
      default_namespace_access: none
`,
			wantErr: `auth.oidc.role_mapping.namespace_mappings["sre"][0].role must not be admin`,
		},
		{
			name: "NamespaceRepeatedInOtherCase",
			yaml: `
auth:
  mode: builtin
  proxy:
    enabled: true
    headers: {user: X-User, groups: X-Groups}
    role_mapping:
      namespace_mappings:
        Team:
          - {namespace: payments, role: viewer}
          - {namespace: payments, role: operator}
`,
			wantErr: `auth.proxy.role_mapping.namespace_mappings["Team"] contains duplicate namespace "payments"`,
		},
		{
			name: "InvalidNamespaceName",
			yaml: `
auth:
  mode: builtin
  proxy:
    enabled: true
    headers: {user: X-User, groups: X-Groups}
    role_mapping:
      namespace_mappings:
        Team: [{namespace: "a/b", role: viewer}]
`,
			wantErr: `auth.proxy.role_mapping.namespace_mappings["Team"][0].namespace "a/b" is not a namespace name`,
		},
		{
			name: "InvalidProxyDefault",
			yaml: `
auth:
  mode: builtin
  proxy:
    enabled: true
    headers: {user: X-User}
    role_mapping:
      default_namespace_access: some
`,
			wantErr: "auth.proxy.role_mapping.default_namespace_access must be one of: all, none",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range tt.env {
				t.Setenv(key, value)
			}
			err := loadWithErrorFromYAML(t, namespacesOn+tt.yaml)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestOIDCPolicyLoaderReadsNamespaceAccessKeys(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(`
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre:
          - workspace: payments
            role: developer
      default_namespace_access: none
`), 0600))

	policy, err := NewOIDCPolicyLoader([]string{configFile}, OIDCPolicy{}, true).Load()
	require.NoError(t, err)
	require.Equal(t, map[string][]NamespaceMappingGrant{"sre": {
		{Namespace: "payments", Role: "developer"}, {Namespace: "default", Role: "viewer"},
	}}, policy.RoleMapping.NamespaceMappings)
	require.Equal(t, namespaceAccessNone, policy.RoleMapping.DefaultNamespaceAccess)
	require.False(t, policy.RoleMapping.DefaultAccessFromWorkspaceKey, "default_namespace_access is the namespace key")

	// While namespaces are off, the workspace rules apply and the namespace key
	// does not stand in for default_workspace_access.
	_, err = NewOIDCPolicyLoader([]string{configFile}, OIDCPolicy{}, false).Load()
	require.ErrorContains(t, err, "defaultWorkspaceAccess must be explicitly set")
}
