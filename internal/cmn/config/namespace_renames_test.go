// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

const legacyNamespaceKeysYAML = `
auth:
  mode: builtin
  oidc:
    role_mapping:
      project_mappings:
        sre:
          - project: payments
            role: operator
      default_project_access: none
  proxy:
    enabled: true
    headers:
      user: X-User
      groups: X-Groups
    role_mapping:
      project_mappings:
        Team:
          - project: payments
            role: developer
      default_project_access: all
`

// A config file that a release with projects read keeps its meaning, with
// a warning for each old key.
func TestLoad_LegacyNamespaceKeys(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "projects")
	cfg := loadFromYAML(t, "experimental_projects: true\npaths:\n  projects_dir: "+dir+"\n"+legacyNamespaceKeysYAML)

	require.True(t, cfg.NamespacesEnabled)
	require.Equal(t, dir, cfg.Paths.NamespacesDir)
	require.True(t, cfg.Paths.Explicit.NamespacesDir)
	oidc, proxy := cfg.Server.Auth.OIDC.RoleMapping, cfg.Server.Auth.Proxy.RoleMapping
	require.Equal(t, map[string][]NamespaceMappingGrant{"sre": {{Namespace: "payments", Role: "operator"}}}, oidc.NamespaceMappings)
	require.Equal(t, namespaceAccessNone, oidc.DefaultNamespaceAccess)
	require.Equal(t, map[string][]NamespaceMappingGrant{"Team": {{Namespace: "payments", Role: "developer"}}}, proxy.NamespaceMappings)
	require.Equal(t, namespaceAccessAll, proxy.DefaultNamespaceAccess)
	for _, warning := range []string{
		"experimental_projects is read as experimental_namespaces until v3.1; rename it",
		"paths.projects_dir is read as paths.namespaces_dir until v3.1; rename it",
		"auth.oidc.role_mapping.project_mappings is read as auth.oidc.role_mapping.namespace_mappings until v3.1; rename it",
		"auth.oidc.role_mapping.default_project_access is read as auth.oidc.role_mapping.default_namespace_access until v3.1; rename it",
		"auth.proxy.role_mapping.project_mappings is read as auth.proxy.role_mapping.namespace_mappings until v3.1; rename it",
		"auth.proxy.role_mapping.default_project_access is read as auth.proxy.role_mapping.default_namespace_access until v3.1; rename it",
		"auth.oidc.role_mapping.namespace_mappings: the project field of a grant is read as namespace until v3.1; rename it",
		"auth.proxy.role_mapping.namespace_mappings: the project field of a grant is read as namespace until v3.1; rename it",
	} {
		require.Contains(t, cfg.Warnings, warning)
	}
}

// The old variables keep their meaning too, and a warning names each.
func TestLoad_LegacyNamespaceVariables(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "projects")
	cfg := loadWithEnv(t, "auth:\n  mode: builtin\n", map[string]string{
		"DAGU_EXPERIMENTAL_PROJECTS":            "true",
		"DAGU_PROJECTS_DIR":                     dir,
		"DAGU_AUTH_OIDC_PROJECT_MAPPINGS":       `{"SRE":[{"project":"payments","role":"operator"}]}`,
		"DAGU_AUTH_OIDC_DEFAULT_PROJECT_ACCESS": "none",
	})

	require.True(t, cfg.NamespacesEnabled)
	require.Equal(t, dir, cfg.Paths.NamespacesDir)
	oidc := cfg.Server.Auth.OIDC.RoleMapping
	require.Equal(t, map[string][]NamespaceMappingGrant{"SRE": {{Namespace: "payments", Role: "operator"}}}, oidc.NamespaceMappings)
	require.Equal(t, namespaceAccessNone, oidc.DefaultNamespaceAccess)
	require.Contains(t, cfg.Warnings, "DAGU_PROJECTS_DIR is read as paths.namespaces_dir until v3.1; rename it")
	require.Contains(t, cfg.Warnings, "DAGU_AUTH_OIDC_DEFAULT_PROJECT_ACCESS is read as "+
		"auth.oidc.role_mapping.default_namespace_access until v3.1; rename it")
}

// While namespaces are off, an old key changes nothing a user sees: it
// warns of nothing and no setting conflicts with it.
func TestLoad_LegacyNamespaceKeysWhileNamespacesOff(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "projects")
	cfg := loadFromYAML(t, "paths:\n  projects_dir: "+dir+"\n  namespaces_dir: "+dir+"2\n"+legacyNamespaceKeysYAML)

	require.False(t, cfg.NamespacesEnabled)
	require.Equal(t, dir+"2", cfg.Paths.NamespacesDir)
	require.Empty(t, cfg.Warnings)
	require.Equal(t, dir+"2", ProfilePaths(cfg.Paths, false)["paths.projects_dir"])
	require.NotContains(t, ProfilePaths(cfg.Paths, false), "paths.namespaces_dir")
}

// A setting and its old key set together are refused while namespaces are
// on.
func TestLoad_LegacyNamespaceKeyBesideNewKey(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, yaml, want string
	}{
		{"Switch", "experimental_projects: true\nexperimental_namespaces: true\n",
			"experimental_projects and experimental_namespaces are both set; remove experimental_projects"},
		{"Dir", namespacesOn + "paths:\n  projects_dir: " + dir + "\n  namespaces_dir: " + dir + "\n",
			"paths.projects_dir and paths.namespaces_dir are both set; remove paths.projects_dir"},
		{"Mappings", namespacesOn + "auth:\n  oidc:\n    role_mapping:\n      project_mappings: {a: []}\n      namespace_mappings: {a: []}\n",
			"auth.oidc.role_mapping.project_mappings and auth.oidc.role_mapping.namespace_mappings are both set"},
		{"Grant", namespacesOn + "auth:\n  oidc:\n    role_mapping:\n      namespace_mappings:\n        a:\n          - {namespace: x, project: y, role: viewer}\n",
			`auth.oidc.role_mapping.namespace_mappings: a grant of group "a" sets namespace and project; remove project`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorContains(t, loadWithErrorFromYAML(t, tc.yaml), tc.want)
		})
	}
}

// The policy that OIDC login reloads reads the old keys as startup does.
func TestOIDCPolicyLoaderReadsLegacyNamespaceKeys(t *testing.T) {
	configFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(configFile, []byte(legacyNamespaceKeysYAML), 0600))

	policy, err := NewOIDCPolicyLoader([]string{configFile}, OIDCPolicy{}, true).Load()
	require.NoError(t, err)
	require.Equal(t, map[string][]NamespaceMappingGrant{"sre": {{Namespace: "payments", Role: "operator"}}},
		policy.RoleMapping.NamespaceMappings)
	require.Equal(t, namespaceAccessNone, policy.RoleMapping.DefaultNamespaceAccess)
}

// The DAGs of namespaces stay in the projects folder that a release with
// projects made by default, until that folder is renamed.
func TestLoad_LegacyNamespacesDirInPlace(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	legacy := filepath.Join(home, "projects")
	require.NoError(t, os.MkdirAll(filepath.Join(legacy, "ops"), 0o750))
	load := func(content string) *Config {
		t.Helper()
		configFile := filepath.Join(home, "config.yaml")
		require.NoError(t, os.WriteFile(configFile, []byte(content), 0o600))
		cfg, err := NewConfigLoader(viper.New(), WithAppHomeDir(home), WithConfigFile(configFile)).Load()
		require.NoError(t, err)
		return cfg
	}
	warning := "the DAGs of namespaces stay in " + legacy + ", where a release with projects put them; " +
		"before v3.1, rename that folder to " + filepath.Join(home, "namespaces") + " or set paths.namespaces_dir to it"

	cfg := load(namespacesOn)
	require.Equal(t, legacy, cfg.Paths.NamespacesDir)
	require.Contains(t, cfg.Warnings, warning)

	// Dagu Desktop records the folder while namespaces are off too.
	cfg = load("")
	require.Equal(t, legacy, cfg.Paths.NamespacesDir)
	require.NotContains(t, cfg.Warnings, warning)

	require.NoError(t, os.Rename(legacy, filepath.Join(home, "namespaces")))
	cfg = load(namespacesOn)
	require.Equal(t, filepath.Join(home, "namespaces"), cfg.Paths.NamespacesDir)
	require.NotContains(t, cfg.Warnings, warning)
}
