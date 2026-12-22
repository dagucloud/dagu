// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
)

func TestConfigSchemaTopLevelPropertiesCoverDefinition(t *testing.T) {
	t.Parallel()

	var doc struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	require.NoError(t, json.Unmarshal(ConfigSchemaJSON, &doc))

	defType := reflect.TypeFor[config.Definition]()
	for field := range defType.Fields() {
		key := field.Tag.Get("mapstructure")
		if key == "" || key == "-" {
			continue
		}
		key = strings.Split(key, ",")[0]
		require.Containsf(
			t,
			doc.Properties,
			key,
			"config schema is missing top-level property for Definition.%s (%q)",
			field.Name,
			key,
		)
	}
}

func TestConfigSchemaCheckUpdatesValidation(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)

	tests := []struct {
		name string
		spec string
	}{
		{
			name: "CheckUpdatesTrue",
			spec: `
check_updates: true
`,
		},
		{
			name: "CheckUpdatesFalse",
			spec: `
check_updates: false
`,
		},
		{
			name: "ConnectionsOff",
			spec: `
experimental_connections: false
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			require.NoError(t, resolved.Validate(doc))
		})
	}
}

func TestConfigSchemaIPAccess(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{
			name: "AddressesAndNetworks",
			spec: `
ip_access:
  allowed_ips:
    - 203.0.113.10
    - 10.0.0.0/8
  trusted_proxies:
    - 127.0.0.1
    - 2001:db8::/32
`,
		},
		{
			name: "RejectsNonStringEntry",
			spec: `
ip_access:
  allowed_ips:
    - 42
`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigSchemaLicenseServerName(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, `
license:
  server_name: build-01
`)))
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, `
license:
  server_name: ""
`)))
}

func TestConfigSchemaCloudReport(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	for _, level := range []string{"off", "health", "runs", "errors"} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, "cloud:\n  report: "+level+"\n")), level)
	}
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, `
cloud:
  report: true
`)))
}

func TestConfigSchemaIdentityIssuer(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	for _, issuer := range []string{"''", "cloud", "server", "https://keys", "https://keys.example.com/dagu/"} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, "identity:\n  issuer: "+issuer+"\n")), issuer)
	}
	for _, issuer := range []string{"other", "http://keys.example.com", "https://keys.example.com?a=b", "https://user@keys.example.com"} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, "identity:\n  issuer: "+issuer+"\n")), issuer)
	}
}

func TestConfigSchemaCloudAudit(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	for _, level := range []string{"off", "changes", "all"} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, "cloud:\n  audit: "+level+"\n")), level)
	}
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, `
cloud:
  audit: runs
`)))
}

// The schema accepts every worker.labels form the config loader reads.
func TestConfigSchemaWorkerLabels(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	for name, doc := range map[string]string{
		"String": "worker:\n  labels: gpu=true,ssd\n",
		"List":   "worker:\n  labels: [gpu=true, ssd]\n",
		"Map":    "worker:\n  labels:\n    gpu: true\n    cores: 64\n    zone: us-east\n    ssd:\n",
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, doc)), name)
	}
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, "worker:\n  labels:\n    zone: [a, b]\n")))
}

func TestConfigSchemaSecretFiles(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, `
auth:
  basic:
    password_file: /run/secrets/basic-password
  oidc:
    client_secret_file: /run/secrets/oidc-client-secret
  builtin:
    token:
      secret_file: /run/secrets/token-secret
    initial_admin:
      username: admin
      password_file: /run/secrets/admin-password
    service_accounts:
      - name: orqlet-a2a
        description: Orqlet A2A client
        role: operator
        allowed_surfaces: [a2a]
        api_key_file: /run/secrets/orqlet-a2a-key
remote_nodes:
  - name: other
    api_base_url: https://other.example.com/api/v1
    basic_auth_password_file: /run/secrets/other-password
    auth_token_file: /run/secrets/other-token
git_sync:
  auth:
    token_file: /run/secrets/git-token
    ssh_passphrase_file: /run/secrets/ssh-passphrase
secrets:
  vault:
    token_file: /run/secrets/vault-token
`)))
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, `
auth:
  builtin:
    token:
      secret_file: ""
`)))
}

func TestConfigSchemaCloudRemoteAccess(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	for _, level := range []string{"off", "viewer", "operator", "developer"} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, "cloud:\n  remote_access: "+level+"\n  remote_approvals: true\n")), level)
	}
	for _, spec := range []string{"cloud:\n  remote_access: admin\n", "cloud:\n  remote_approvals: yes please\n"} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, spec)), spec)
	}
}

func TestConfigSchemaCloudRunKey(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, "cloud:\n  run_key: drk_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n")))
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, "cloud:\n  run_key: dsk_0123456789abcdef\n")))
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, "cloud:\n  run_key: drk_0123456789abcdef\n")), "cut short")
}

func TestConfigSchemaOIDCWorkspaceMappings(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{
			name: "Valid",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: payments
            role: operator
          - workspace: infra
            role: developer
      default_workspace_access: none
`,
		},
		{
			name: "ValidExplicitAll",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: payments
            role: viewer
      default_workspace_access: all
`,
		},
		{
			name: "ValidEmptyMappingsWithoutDefault",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings: {}
`,
		},
		{
			name: "MissingDefaultWithMappings",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: payments
            role: viewer
`,
			wantErr: true,
		},
		{
			name: "AdminGrant",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: payments
            role: admin
`,
			wantErr: true,
		},
		{
			name: "BlankGroup",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        " ":
          - workspace: payments
            role: viewer
`,
			wantErr: true,
		},
		{
			name: "EmptyGrants",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team: []
`,
			wantErr: true,
		},
		{
			name: "InvalidWorkspace",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: bad/name
            role: viewer
`,
			wantErr: true,
		},
		{
			name: "ReservedWorkspaceAll",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: all
            role: viewer
      default_workspace_access: none
`,
			wantErr: true,
		},
		{
			name: "ReservedWorkspaceDefaultMixedCase",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: DeFaUlT
            role: viewer
      default_workspace_access: none
`,
			wantErr: true,
		},
		{
			name: "ReservedWorkspaceGlobal",
			spec: `
auth:
  oidc:
    role_mapping:
      workspace_mappings:
        sre-team:
          - workspace: global
            role: viewer
      default_workspace_access: none
`,
			wantErr: true,
		},
		{
			name: "InvalidDefault",
			spec: `
auth:
  oidc:
    role_mapping:
      default_workspace_access: restricted
`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigSchemaProxy(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{
			name: "DisabledByDefault",
			spec: `
auth:
  mode: builtin
  proxy: {}
`,
		},
		{
			name: "ValidWithDefaultMappingPolicy",
			spec: `
auth:
  mode: builtin
  proxy:
    enabled: true
    headers:
      user: X-Auth-Request-User
`,
		},
		{
			name: "ValidMappings",
			spec: `
auth:
  mode: builtin
  proxy:
    enabled: true
    source: corp-sso
    button_label: Company SSO
    headers:
      user: X-Auth-Request-User
      groups: X-Auth-Request-Groups
    auto_signup: false
    role_mapping:
      default_role: viewer
      default_workspace_access: none
      require_mapping: true
      skip_org_role_sync: false
      group_mappings:
        admins: admin
      workspace_mappings:
        developers:
          - workspace: payments
            role: developer
`,
		},
		{
			name: "RequiredMappingMustBeConfigured",
			spec: `
auth:
  mode: builtin
  proxy:
    enabled: true
    headers:
      user: X-Auth-Request-User
    role_mapping:
      require_mapping: true
`,
			wantErr: true,
		},
		{
			name: "SourceTooLong",
			spec: `
auth:
  proxy:
    source: ` + strings.Repeat("x", 129) + `
`,
			wantErr: true,
		},
		{
			name: "EnabledRequiresUserHeader",
			spec: `
auth:
  proxy:
    enabled: true
`,
			wantErr: true,
		},
		{
			name: "GroupMappingsRequireGroupsHeader",
			spec: `
auth:
  proxy:
    headers:
      user: X-Auth-Request-User
    role_mapping:
      group_mappings:
        admins: admin
`,
			wantErr: true,
		},
		{
			name: "WorkspaceMappingsRequireGroupsHeader",
			spec: `
auth:
  proxy:
    headers:
      user: X-Auth-Request-User
    role_mapping:
      workspace_mappings:
        developers:
          - workspace: payments
            role: developer
`,
			wantErr: true,
		},
		{
			name: "InvalidGlobalRole",
			spec: `
auth:
  proxy:
    role_mapping:
      group_mappings:
        admins: owner
`,
			wantErr: true,
		},
		{
			name: "WorkspaceAdminRole",
			spec: `
auth:
  proxy:
    headers:
      groups: X-Auth-Request-Groups
    role_mapping:
      workspace_mappings:
        developers:
          - workspace: payments
            role: admin
`,
			wantErr: true,
		},
		{
			name: "InvalidWorkspace",
			spec: `
auth:
  proxy:
    headers:
      groups: X-Auth-Request-Groups
    role_mapping:
      workspace_mappings:
        developers:
          - workspace: bad/name
            role: viewer
`,
			wantErr: true,
		},
		{
			name: "UnexpectedProperty",
			spec: `
auth:
  proxy:
    enabled: false
    unexpected: true
`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigSchemaNamespaces(t *testing.T) {
	t.Parallel()

	resolved := mustResolveConfigSchema(t)
	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{
			name: "Valid",
			spec: `
experimental_namespaces: true
paths:
  namespaces_dir: /srv/dagu/namespaces
auth:
  mode: builtin
  oidc:
    role_mapping:
      namespace_mappings:
        sre-team:
          - namespace: payments
            role: operator
          - namespace: default
            role: viewer
      default_namespace_access: none
  proxy:
    enabled: true
    headers:
      user: X-Auth-Request-User
      groups: X-Auth-Request-Groups
    role_mapping:
      require_mapping: true
      namespace_mappings:
        developers:
          - namespace: payments
            role: developer
      default_namespace_access: all
`,
		},
		{
			name: "AdminGrant",
			spec: `
auth:
  oidc:
    role_mapping:
      namespace_mappings:
        sre-team:
          - namespace: payments
            role: admin
      default_namespace_access: none
`,
			wantErr: true,
		},
		{
			// OIDC needs the access of a user whom no namespace mapping
			// matches once it has namespace mappings.
			name: "OIDCMappingsWithoutDefaultAccess",
			spec: `
auth:
  oidc:
    role_mapping:
      namespace_mappings:
        sre-team:
          - namespace: payments
            role: operator
`,
			wantErr: true,
		},
		{
			// default_workspace_access gives that access while namespaces
			// are on too.
			name: "OIDCMappingsWithWorkspaceDefaultAccess",
			spec: `
auth:
  oidc:
    role_mapping:
      namespace_mappings:
        sre-team:
          - namespace: payments
            role: operator
      default_workspace_access: none
`,
		},
		{
			// The proxy reads the groups of a namespace mapping from its
			// groups header, as it does for the other mappings.
			name: "ProxyMappingsWithoutGroupsHeader",
			spec: `
auth:
  mode: builtin
  proxy:
    enabled: true
    headers:
      user: X-Auth-Request-User
    role_mapping:
      namespace_mappings:
        developers:
          - namespace: payments
            role: developer
`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestConfigSchemaRepoCopyMatchesEmbeddedSchema(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok)

	repoSchemaPath := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "schemas", "config.schema.json")
	repoSchemaJSON, err := os.ReadFile(repoSchemaPath)
	require.NoError(t, err)
	require.Equal(t, string(ConfigSchemaJSON), string(repoSchemaJSON))
}

// resolvedConfigSchema resolves the config schema once, as
// resolvedDAGSchema does the DAG schema.
var resolvedConfigSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(ConfigSchemaJSON, &schema); err != nil {
		return nil, err
	}
	return schema.Resolve(&jsonschema.ResolveOptions{})
})

func mustResolveConfigSchema(t *testing.T) *jsonschema.Resolved {
	t.Helper()

	resolved, err := resolvedConfigSchema()
	require.NoError(t, err)
	return resolved
}
