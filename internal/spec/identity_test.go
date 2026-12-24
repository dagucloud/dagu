// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/workspace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testRoleARN      = "arn:aws:iam::111122223333:role/etl"
	testPoolProvider = "projects/123/locations/global/workloadIdentityPools/dagu/providers/osaka"
)

// identityContext returns a context whose configuration turns workload
// identity on.
func identityContext(t *testing.T) context.Context {
	t.Helper()
	return config.WithConfig(t.Context(), &config.Config{WorkloadIdentityEnabled: true})
}

func loadIdentityDAG(t *testing.T, yaml string, opts ...spec.LoadOption) *ir.DAG {
	t.Helper()
	dag, err := spec.LoadYAML(identityContext(t), []byte(yaml), opts...)
	require.NoError(t, err)
	return dag
}

func awsIdentity(roleARN string) ir.Identity {
	target := ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: roleARN}}.WithDefaults()
	return ir.Identity{Target: &target}
}

// writeBaseConfig writes a base config file and returns its path.
func writeBaseConfig(t *testing.T, yaml string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "base.yaml")
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	return path
}

// baseLayers returns, for each way to load two layers of base config, the
// options that load lower and upper. A DAG needs the label workspace=ops.
func baseLayers(t *testing.T, lower, upper string) map[string][]spec.LoadOption {
	t.Helper()
	workspaces := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(workspaces, "ops"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workspaces, "ops", workspace.BaseConfigFileName), []byte(upper), 0o600))
	return map[string][]spec.LoadOption{
		"two base configs": {spec.WithBaseConfigFallback(writeBaseConfig(t, lower), writeBaseConfig(t, upper))},
		"base config and workspace base config": {
			spec.WithBaseConfig(writeBaseConfig(t, lower)), spec.WithWorkspaceBaseConfigDir(workspaces),
		},
	}
}

// namesOf returns, for each identity that step gets, the name of its
// connection or the provider of its target.
func namesOf(dag *ir.DAG, step ir.Step) []string {
	var names []string
	for _, identity := range dag.IdentitiesOf(step) {
		if identity.Target != nil {
			names = append(names, string(identity.Target.Provider))
			continue
		}
		names = append(names, identity.Connection)
	}
	return names
}

// Each form of the key names the same targets, with the provider's defaults.
func TestIdentityForms(t *testing.T) {
	t.Parallel()

	gcp := ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &ir.GCPIdentity{PoolProvider: testPoolProvider}}.WithDefaults()
	oidc := ir.IdentityTarget{Provider: ir.IdentityProviderOIDC, Audience: "https://api.example.com"}.WithDefaults()

	for _, tc := range []struct {
		name  string
		value string
		want  []ir.Identity
	}{
		{"connection", "backup-s3", []ir.Identity{{Connection: "backup-s3"}}},
		{"short forms", "{oidc: 'https://api.example.com', aws: '" + testRoleARN + "', gcp: " + testPoolProvider + "}",
			[]ir.Identity{awsIdentity(testRoleARN), {Target: &gcp}, {Target: &oidc}}},
		{"long forms", "{aws: {role_arn: '" + testRoleARN + "'}, gcp: {pool_provider: " + testPoolProvider + "}, oidc: {audience: 'https://api.example.com'}}",
			[]ir.Identity{awsIdentity(testRoleARN), {Target: &gcp}, {Target: &oidc}}},
		{"list", "[backup-s3, {aws: '" + testRoleARN + "'}]", []ir.Identity{{Connection: "backup-s3"}, awsIdentity(testRoleARN)}},
		{
			"every setting",
			`{aws: {role_arn: '` + testRoleARN + `', region: us-east-1, scope: namespace, audience: sts}}`,
			[]ir.Identity{{Target: &ir.IdentityTarget{
				Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: testRoleARN, Region: "us-east-1"},
				Scope: ir.IdentityScopeNamespace, Audience: "sts",
			}}},
		},
		{
			"every setting of gcp",
			`{gcp: {pool_provider: ` + testPoolProvider + `, service_account: etl@example.iam.gserviceaccount.com, project: example-plant, audience: a}}`,
			[]ir.Identity{{Target: &ir.IdentityTarget{
				Provider: ir.IdentityProviderGCP,
				GCP: &ir.GCPIdentity{
					PoolProvider: testPoolProvider, ServiceAccount: "etl@example.iam.gserviceaccount.com", Project: "example-plant",
				},
				Scope: ir.IdentityScopeDAG, Audience: "a",
			}}},
		},
		{
			"every setting of azure",
			`{azure: {tenant_id: contoso.example, client_id: 11111111-2222-3333-4444-555555555555, authority_host: 'https://login.example.com'}}`,
			[]ir.Identity{{Target: &ir.IdentityTarget{
				Provider: ir.IdentityProviderAzure,
				Azure: &ir.AzureIdentity{
					TenantID: "contoso.example", ClientID: "11111111-2222-3333-4444-555555555555", AuthorityHost: "https://login.example.com",
				},
				Scope: ir.IdentityScopeNamespace, Audience: "api://AzureADTokenExchange",
			}}},
		},
		{
			"every setting of vault",
			`{vault: {address: 'https://vault.example.com', role: etl, mount: dagu, vault_namespace: ops, ca_cert: /etc/ca.pem, audience: vault}}`,
			[]ir.Identity{{Target: &ir.IdentityTarget{
				Provider: ir.IdentityProviderVault,
				Vault: &ir.VaultIdentity{
					Address: "https://vault.example.com", Role: "etl", Mount: "dagu", Namespace: "ops", CACert: "/etc/ca.pem",
				},
				Scope: ir.IdentityScopeDAG, Audience: "vault",
			}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag := loadIdentityDAG(t, "identity: "+tc.value+"\nsteps:\n  - id: load\n    identity: "+tc.value+"\n    run: ./load.sh\n")
			assert.Equal(t, tc.want, dag.Identities)
			assert.Equal(t, tc.want, dag.Steps[0].Identities)
		})
	}
}

// Every value that names no identity is refused, on a DAG and on a step.
func TestIdentityValueErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		value string
		want  string
	}{
		{"null", "", "field 'identity': must be a map"},
		{"true", "true", "field 'identity': must be a map from a provider to its target, the name of a connection, or a list of either, got bool"},
		{"empty map", "{}", "field 'identity': the map names no provider"},
		{"empty list", "[]", "field 'identity': the list names no identity"},
		{"false in a list", "[false]", "field 'identity[0]': must be a map"},
		{"unknown provider", "{awss: x}", `field 'identity': unknown provider "awss"; the providers are aws, gcp, azure, vault and oidc`},
		{"connection name", "Backup_S3", `the connection name "Backup_S3" must be up to 63 lowercase letters`},
		{"connection reference", "'${CONN}'", `the connection name "${CONN}" must be a literal name, not a reference`},
		{"unknown setting", "{aws: {role: x}}", `field 'identity.aws': unknown setting "role"; the settings are role_arn, region, audience and scope`},
		{"missing setting", "{aws: {region: us-east-1}}", "field 'identity.aws': role_arn is required"},
		{"malformed setting", "{aws: etl}", `field 'identity.aws': role_arn "etl" must be the ARN of an IAM role`},
		{"setting of another type", "{gcp: {pool_provider: " + testPoolProvider + ", project: 7}}", "field 'identity.gcp': project must be a string"},
		{"setting reference", "{aws: 'arn:aws:iam::111122223333:role/${ROLE}'}", "field 'identity.aws': role_arn must be a literal value, not a reference"},
		{"scope", "{oidc: {audience: a, scope: step}}", `field 'identity.oidc': scope "step" must be dag, namespace, or server`},
		{"azure has no short form", "{azure: contoso.example}", "field 'identity.azure': the target must be a map of the settings tenant_id, client_id, authority_host, audience and scope"},
		{"vault needs an audience", "{vault: {address: 'https://vault.example.com', role: etl}}", "field 'identity.vault': audience is required"},
		{"null target", "{aws: null}", "field 'identity.aws': the target must be a map"},
		{"provider in two entries", "[{aws: '" + testRoleARN + "'}, {aws: '" + testRoleARN + "'}]", "field 'identity[1]': the provider aws occurs two times"},
		{"connection in two entries", "[backup-s3, backup-s3]", `field 'identity[1]': the connection "backup-s3" occurs two times`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, yaml := range []string{
				"identity: " + tc.value + "\nsteps:\n  - run: ./load.sh\n",
				"steps:\n  - id: load\n    identity: " + tc.value + "\n    run: ./load.sh\n",
				"steps:\n  - run: ./load.sh\nhandler_on:\n  exit:\n    identity: " + tc.value + "\n    run: ./load.sh\n",
			} {
				_, err := spec.LoadYAML(identityContext(t), []byte(yaml))
				require.ErrorContains(t, err, tc.want, yaml)
			}
		})
	}
}

// The key is refused, with an error that names the step, wherever Dagu cannot
// hand credentials to the step's process.
func TestIdentityPlacement(t *testing.T) {
	t.Parallel()

	const named = "    identity: backup-s3\n"
	onlySteps := `cannot have the key "identity": only a step whose process Dagu starts gets an identity`
	for _, tc := range []struct {
		name string
		yaml string
		want string
	}{
		{"false on a DAG", "identity: false\nsteps:\n  - run: echo\n", "field 'identity': false is valid only on a step"},
		{"defaults", "defaults:\n  identity: backup-s3\nsteps:\n  - run: echo\n",
			`field 'defaults.identity': the key "identity" is not valid in defaults; set it on the DAG`},
		{"foreach body", "steps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - id: one\n          identity: false\n          run: echo\n",
			`the key "identity" is not valid in a step of foreach.steps; move the work to a DAG that has the key identity, and call that DAG with action: dag.run, or, for no identity, set identity: false on the foreach step`},
		{"foreach", "steps:\n  - id: each\n" + named + "    foreach:\n      items: [a]\n      steps:\n        - id: one\n          run: echo\n",
			`field 'steps[0].identity': step "each" ` + onlySteps},
		{"DAG with a foreach", "identity: backup-s3\nsteps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - {id: get, action: http.request, with: {method: GET, url: 'https://example.com'}}\n        - {id: load, run: ls}\n" +
			"        - id: nested\n          foreach: {items: [b], steps: [{id: list, action: s3.list}]}\n",
			`field 'steps[0].identity': the identity of the DAG does not reach "load" and "list" in foreach.steps of step "each": ` +
				`move the work to a DAG that has the key identity, and call that DAG with action: dag.run, or set identity: false on step "each"`},
		{"http", "steps:\n  - id: get\n" + named + "    action: http.request\n    with: {method: GET, url: 'https://example.com'}\n",
			`step "get" ` + onlySteps},
		{"ssh", "steps:\n  - id: remote\n" + named + "    action: ssh.run\n    with: {user: a, host: example.com, command: ls}\n",
			`step "remote" ` + onlySteps},
		{"DAG over ssh", "ssh: {user: a, host: example.com}\nsteps:\n  - id: remote\n" + named + "    run: ls\n",
			`step "remote" ` + onlySteps},
		{"kubernetes", "steps:\n  - id: pod\n" + named + "    action: kubernetes.run\n    with: {image: alpine, command: ls}\n",
			`step "pod" ` + onlySteps},
		{"sub DAG", "steps:\n  - id: child\n" + named + "    action: dag.run\n    with: {dag: other}\n",
			`step "child" ` + onlySteps},
		{"human task", "steps:\n  - id: ask\n" + named + "    action: human.task\n    with: {prompt: ok}\n",
			"action human.task does not support identity"},
		{"nodes", "steps:\n  - id: clean\n" + named + "    nodes: web\n    run: ls\n",
			`step "clean" cannot have the key "identity": a step with nodes runs on other hosts`},
		{"bound node", "node: required\nsteps:\n  - id: clean\n" + named + "    run: ls\n",
			`step "clean" cannot have the key "identity": it runs on the node that the run is bound to`},
		{"existing step container", "steps:\n  - id: in\n" + named + "    container: {exec: app}\n    run: ls\n",
			`step "in" cannot have the key "identity": it runs in a container that Dagu does not start`},
		{"existing DAG container", "container: {exec: app}\nsteps:\n  - id: in\n" + named + "    run: ls\n",
			`step "in" cannot have the key "identity": it runs in a container that Dagu does not start`},
		{"existing container by name", "steps:\n  - id: in\n" + named + "    action: docker.run\n    with: {container_name: app, command: ls}\n",
			`step "in" cannot have the key "identity": it runs in a container that Dagu does not start`},
		{"remote agent", "harnesses:\n  far: {protocol: acp, transport: http, url: 'https://agent.example.com', cwd: /work}\nsteps:\n  - id: ask\n" + named +
			"    action: harness.run\n    with: {provider: far, prompt: hi}\n",
			`step "ask" cannot have the key "identity": its agent runs on another host`},
		{"handler", "steps:\n  - run: ls\nhandler_on:\n  exit:\n" + named + "    action: http.request\n    with: {method: GET, url: 'https://example.com'}\n",
			"field 'handler_on.exit.identity': step \"onExit\" " + onlySteps},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(identityContext(t), []byte(tc.yaml))
			require.ErrorContains(t, err, tc.want)
		})
	}
}

// The identity of a DAG reaches every step whose process Dagu starts, but for
// agent steps, and a step's own key replaces it.
func TestIdentityInheritance(t *testing.T) {
	t.Parallel()

	inherited, own := []ir.Identity{awsIdentity(testRoleARN)}, []ir.Identity{{Connection: "backup-s3"}}
	dag := loadIdentityDAG(t, "identity: {aws: '"+testRoleARN+`'}
steps:
  - id: run
    run: ls
  - id: script
    run: |
      ls
      ls
  - id: container
    container: {image: alpine}
    run: ls
  - id: docker
    action: docker.run
    with: {image: alpine, command: ls}
  - id: s3
    action: s3.list
    with: {bucket: example}
  - id: own
    identity: backup-s3
    run: ls
  - id: none
    identity: false
    run: ls
  - id: agent
    action: agent.run
    with: {provider: claude, connection: model, model: opus, prompt: hi}
  - id: named_agent
    identity: backup-s3
    action: agent.run
    with: {provider: claude, connection: model, model: opus, prompt: hi}
  - id: harness
    action: harness.run
    with: {provider: claude, prompt: hi}
  - id: named_harness
    identity: backup-s3
    action: harness.run
    with: {provider: claude, prompt: hi}
  - id: remote
    action: ssh.run
    with: {user: a, host: example.com, command: ls}
  - id: existing
    container: {exec: app}
    run: ls
  - id: nodes
    nodes: web
    run: ls
  - id: calls
    foreach:
      items: [a]
      steps:
        - action: dag.run
          with: {dag: child}
  - id: each
    identity: false
    foreach:
      items: [a]
      steps:
        - id: body
          run: ls
handler_on:
  success:
    run: ls
  exit:
    identity: false
    run: ls
`)
	// The snapshot of a run decides what its steps get.
	data, err := json.Marshal(dag)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))

	want := map[string][]ir.Identity{
		"run": inherited, "script": inherited, "container": inherited, "docker": inherited, "s3": inherited,
		"own": own, "named_agent": own, "named_harness": own,
	}
	for _, d := range []*ir.DAG{dag, &snapshot} {
		for _, step := range d.Steps {
			if len(want[step.ID]) == 0 {
				assert.Empty(t, d.IdentitiesOf(step), step.ID)
				continue
			}
			assert.Equal(t, want[step.ID], d.IdentitiesOf(step), step.ID)
		}
		each := d.Steps[len(d.Steps)-1]
		assert.Empty(t, d.IdentitiesOf(each.Foreach.Steps[0]))
		assert.Equal(t, inherited, d.IdentitiesOf(*d.HandlerOn.Success))
		assert.Empty(t, d.IdentitiesOf(*d.HandlerOn.Exit))
	}
}

// A DAG without an identity stores only its workspace, which an action that it
// runs takes. With the switch off it stores nothing.
func TestIdentityAbsent(t *testing.T) {
	t.Parallel()

	const yaml = "steps:\n  - run: ls\n"
	on := loadIdentityDAG(t, yaml)
	require.NotNil(t, on.IdentityWorkspace)
	assert.Empty(t, *on.IdentityWorkspace)
	on.IdentityWorkspace = nil
	off, err := spec.LoadYAML(t.Context(), []byte(yaml))
	require.NoError(t, err)

	for name, dag := range map[string]*ir.DAG{"On": on, "Off": off} {
		data, err := json.Marshal(dag)
		require.NoError(t, err)
		assert.NotContains(t, string(data), "dentit", name)
	}
}

// A file that is loaded from where its links lead keeps the path that names it,
// in every DAG that it defines. Nothing is stored when that is the file itself,
// or with the switch off.
func TestIdentityEntryFile(t *testing.T) {
	t.Parallel()

	path, entry := linkedDAGFile(t, "steps:\n  - run: ls\n---\nname: child\nsteps:\n  - run: ls\n")
	moved, elsewhere := linkedDAGFile(t, "steps: []\n")
	require.NotEqual(t, path, moved)
	for name, tt := range map[string]struct {
		ctx         context.Context
		entry, want string
	}{
		"Linked":    {identityContext(t), entry, entry},
		"Elsewhere": {identityContext(t), elsewhere, ""},
		"Same":      {identityContext(t), path, ""},
		"Unknown":   {identityContext(t), "", ""},
		"Off":       {t.Context(), entry, ""},
	} {
		dag, err := spec.Load(tt.ctx, path, spec.WithEntryFile(tt.entry))
		require.NoError(t, err)
		assert.Equal(t, tt.want, dag.IdentityFile, name)
		assert.Equal(t, tt.want, dag.LocalDAGs["child"].IdentityFile, name)
		assert.Equal(t, path, dag.SourceFile, name)
	}
}

// A DAG that is loaded again keeps its entry while its text is the same, and
// for another text only while the entry still leads to the file.
func TestIdentityFileReloaded(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		edited, moved bool
		want          bool
	}{
		"Unchanged":      {want: true},
		"Edited":         {edited: true, want: true},
		"Moved":          {moved: true, want: true},
		"MovedAndEdited": {edited: true, moved: true},
	} {
		path, entry := linkedDAGFile(t, "steps:\n  - run: ls\n")
		dag, err := spec.Load(identityContext(t), path, spec.WithEntryFile(entry))
		require.NoError(t, err)
		if tt.moved {
			require.NoError(t, os.Remove(entry))
			require.NoError(t, os.WriteFile(entry, []byte("steps:\n  - run: pwd\n"), 0o600))
		}
		if tt.edited {
			require.NoError(t, os.WriteFile(path, []byte("steps:\n  - run: whoami\n"), 0o600))
		}
		resolved, err := spec.ResolveRuntimeParams(identityContext(t), dag, "", spec.ResolveRuntimeParamsOptions{})
		require.NoError(t, err)
		want := ""
		if tt.want {
			want = entry
		}
		assert.Equal(t, want, resolved.IdentityFile, name)
	}
}

// linkedDAGFile writes yaml to a file and returns its path, and that of a link
// to it, as a mounted Kubernetes ConfigMap has them.
func linkedDAGFile(t *testing.T, yaml string) (path, entry string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path, entry = filepath.Join(dir, "..data-v1", "etl.yaml"), filepath.Join(dir, "etl.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(yaml), 0o600))
	if err := os.Symlink(filepath.Join("..data-v1", "etl.yaml"), entry); err != nil {
		t.Skipf("symlink creation is unavailable: %v", err)
	}
	return path, entry
}

// A DAG takes the identity of its base config unless it has its own.
func TestIdentityBaseConfig(t *testing.T) {
	t.Parallel()

	base := writeBaseConfig(t, "identity: [base-aws, base-gcp]\nhandler_on:\n"+
		"  exit:\n    identity: base-exit\n    run: ./exit.sh\n  failure:\n    run: ./failure.sh\n")
	load := func(yaml string) *ir.DAG { return loadIdentityDAG(t, yaml, spec.WithBaseConfig(base)) }

	dag := load("steps:\n  - run: ls\n")
	assert.Equal(t, []string{"base-aws", "base-gcp"}, namesOf(dag, dag.Steps[0]))
	assert.Equal(t, []string{"base-aws", "base-gcp"}, namesOf(dag, *dag.HandlerOn.Failure))
	assert.Equal(t, []string{"base-exit"}, namesOf(dag, *dag.HandlerOn.Exit))

	dag = load("identity: own\nsteps:\n  - run: ls\n")
	assert.Equal(t, []string{"own"}, namesOf(dag, dag.Steps[0]))
	assert.Equal(t, []string{"own"}, namesOf(dag, *dag.HandlerOn.Failure))
	assert.Equal(t, []string{"base-exit"}, namesOf(dag, *dag.HandlerOn.Exit))

	dag = load("ssh: {user: a, host: example.com}\nsteps:\n  - run: ls\n")
	assert.Empty(t, namesOf(dag, dag.Steps[0]))
}

// A foreach step of a base config is refused only for a DAG that keeps the step
// and the identity.
func TestIdentityBaseForeach(t *testing.T) {
	t.Parallel()
	base := spec.WithBaseConfig(writeBaseConfig(t, "identity: base-aws\nsteps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - {id: load, run: ./load.sh}\n"))
	dag := loadIdentityDAG(t, "steps:\n  - run: ./own.sh\n", base)
	assert.Equal(t, []string{"base-aws"}, namesOf(dag, dag.Steps[0]))

	_, err := spec.LoadYAML(identityContext(t), []byte("name: daily\n"), base)
	require.ErrorContains(t, err, `the identity of the DAG does not reach "load" in foreach.steps of step "each"`)
}

// The identity of a handler stays with the command it was written for,
// whichever layers of the base config and the DAG set the rest of the handler.
func TestIdentityHandlerLayers(t *testing.T) {
	t.Parallel()

	dagLevel := []string{"dag-level"}
	for _, tc := range []struct {
		name  string
		lower string
		upper string
		want  []string
	}{
		{"opt-out and a setting", "{identity: false, run: ./a.sh}", "{timeout_sec: 5}", nil},
		{"opt-out and an env", "{identity: false, run: ./a.sh}", "{env: [A: b]}", nil},
		{"opt-out and a shell", "{identity: false, run: ./a.sh}", "{with: {shell: bash}}", nil},
		{"opt-out and an image", "{identity: false, run: ./a.sh}", "{container: {image: alpine}}", nil},
		{"identity and a setting", "{identity: lower, run: ./a.sh}", "{timeout_sec: 5}", []string{"lower"}},
		{"identity and an image", "{identity: lower, action: docker.run, with: {image: a, command: ls}}", "{with: {image: b}}", []string{"lower"}},
		{"another identity", "{identity: lower, run: ./a.sh}", "{identity: upper}", []string{"upper"}},
		{"another opt-out", "{identity: lower, run: ./a.sh}", "{identity: false}", nil},
		{"opt-out and an identity", "{identity: false, run: ./a.sh}", "{identity: upper}", []string{"upper"}},
		{"another command", "{identity: lower, run: ./a.sh}", "{run: ./b.sh}", dagLevel},
		{"opt-out and another command", "{identity: false, run: ./a.sh}", "{run: ./b.sh}", dagLevel},
		{"another command with an identity", "{identity: lower, run: ./a.sh}", "{identity: upper, run: ./b.sh}", []string{"upper"}},
		{"another command with an opt-out", "{identity: lower, run: ./a.sh}", "{identity: false, run: ./b.sh}", nil},
		{"another action", "{identity: lower, action: docker.run, with: {image: a}}", "{action: container.run, with: {image: b}}", dagLevel},
		{"an agent", "{identity: lower, command: ./a.sh}", "{type: harness, command: hi, with: {provider: claude}}", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag := "labels: [workspace=ops]\nidentity: dag-level\nsteps:\n  - run: ls\n"
			lower, upper := "handler_on:\n  exit: "+tc.lower+"\n", "handler_on:\n  exit: "+tc.upper+"\n"
			for name, opts := range baseLayers(t, lower, upper) {
				got := loadIdentityDAG(t, dag, opts...)
				assert.ElementsMatch(t, tc.want, namesOf(got, *got.HandlerOn.Exit), name)
			}
			got := loadIdentityDAG(t, dag+upper, spec.WithBaseConfig(writeBaseConfig(t, lower)))
			assert.ElementsMatch(t, tc.want, namesOf(got, *got.HandlerOn.Exit), "base config and DAG")
		})
	}
}

// Between two base configs, an identity replaces another whole, and stays with
// its command in every map that holds a step.
func TestIdentityBaseLayers(t *testing.T) {
	t.Parallel()

	const (
		awsTarget  = "{aws: {role_arn: '" + testRoleARN + "', region: eu-west-1}}"
		dagStep    = "steps:\n  - run: ls\n"
		actionStep = "steps:\n  - action: deploy\n"
		typeStep   = "steps:\n  - type: deploy\n"
		dagKey     = "identity: %s\n"
		handler    = "handler_on:\n  exit: %s\n"
		stepMap    = "steps:\n  build: %s\n"
		action     = "actions:\n  deploy: {input_schema: {type: object}, template: %s}\n"
		stepType   = "step_types:\n  deploy: {type: command, input_schema: {type: object}, template: %s}\n"
		// A later layer changes the template alone.
		actionTemplate   = "actions:\n  deploy: {template: %s}\n"
		stepTypeTemplate = "step_types:\n  deploy: {template: %s}\n"
	)
	firstStep := func(dag *ir.DAG) ir.Step { return dag.Steps[0] }
	exitHandler := func(dag *ir.DAG) ir.Step { return *dag.HandlerOn.Exit }

	type layersCase struct {
		name         string
		dag          string
		step         func(*ir.DAG) ir.Step
		lower, upper string
		want         []string
	}
	cases := []layersCase{
		{"DAG targets", dagStep, firstStep, fmt.Sprintf(dagKey, awsTarget), fmt.Sprintf(dagKey, "{oidc: b}"), []string{"oidc"}},
		{"DAG connection", dagStep, firstStep, fmt.Sprintf(dagKey, awsTarget), fmt.Sprintf(dagKey, "upper"), []string{"upper"}},
		{"DAG setting", dagStep, firstStep, fmt.Sprintf(dagKey, "lower"), "env: [A: b]\n", []string{"lower"}},
		// The type of a step type says what the command of its template is.
		{"type of a step type", typeStep, firstStep, fmt.Sprintf(stepType, "{identity: lower, command: hi}"),
			"step_types:\n  deploy: {type: harness, template: {with: {provider: claude}}}\n", nil},
		{"legacy prompt", "", firstStep, fmt.Sprintf(stepMap, "{identity: lower, type: harness, config: {provider: claude, prompt_files: [a.md]}}"),
			fmt.Sprintf(stepMap, "{config: {prompt_files: [b.md]}}"), nil},
	}
	for _, place := range []struct {
		name string
		dag  string
		step func(*ir.DAG) ir.Step
		// lower and upper hold the step in each base config, and command is
		// the key of its command.
		lower, upper, command string
	}{
		{"handler", dagStep, exitHandler, handler, handler, "run"},
		{"map of steps", "", firstStep, stepMap, stepMap, "run"},
		{"action template", actionStep, firstStep, action, actionTemplate, "run"},
		{"step type template", typeStep, firstStep, stepType, stepTypeTemplate, "command"},
	} {
		for _, tc := range []struct {
			name, lower, upper string
			want               []string
		}{
			{"setting", "identity: lower", "description: new", []string{"lower"}},
			{"opt-out", "identity: false", "description: new", nil},
			{"command", "identity: lower", place.command + ": ./b.sh", []string{"dag-level"}},
			{"identity", "identity: lower", "identity: upper", []string{"upper"}},
			{"targets", "identity: " + awsTarget, "identity: {oidc: b}", []string{"oidc"}},
		} {
			cases = append(cases, layersCase{place.name + " " + tc.name, place.dag, place.step,
				fmt.Sprintf(place.lower, "{"+tc.lower+", "+place.command+": ./a.sh}"), fmt.Sprintf(place.upper, "{"+tc.upper+"}"), tc.want})
		}
		if place.command != "run" {
			continue
		}
		// The settings of an action merge, its command among them.
		cases = append(cases, layersCase{place.name + " action command", place.dag, place.step,
			fmt.Sprintf(place.lower, "{identity: lower, action: docker.run, with: {image: a, command: ./a.sh}}"),
			fmt.Sprintf(place.upper, "{with: {command: ./b.sh}}"), []string{"dag-level"}})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag := "labels: [workspace=ops]\n" + tc.dag
			if !strings.HasPrefix(tc.name, "DAG ") {
				dag = "identity: dag-level\n" + dag
			}
			for name, opts := range baseLayers(t, tc.lower, tc.upper) {
				got := loadIdentityDAG(t, dag, opts...)
				assert.ElementsMatch(t, tc.want, namesOf(got, tc.step(got)), name)
			}
		})
	}
}

// The decoder takes most keys in any letter case, so an identity follows its
// command in any letter case too. It reads run and action in lowercase only,
// and a handler's only when handler_on and its name are in lowercase as well:
// a command that it ignores replaces none.
func TestIdentityKeyCase(t *testing.T) {
	t.Parallel()

	const (
		dagKeys   = "labels: [workspace=ops]\nidentity: dag-level\n"
		dagStep   = "steps:\n  - run: ls\n"
		handler   = "handler_on:\n  exit: {identity: lower, command: ./a.sh}\n"
		optOut    = "handler_on:\n  exit: {identity: false, command: ./a.sh}\n"
		noBase    = "env: [A: b]\n"
		wantA     = "./a.sh"
		wantB     = "./b.sh"
		newAction = "Actions:\n  deploy: {input_schema: {type: object}, Template: {identity: lower, run: ./a.sh}}\n"
		newType   = "Step_Types:\n  deploy: {type: command, input_schema: {type: object}, Template: {identity: lower, command: ./a.sh}}\n"
	)
	for _, tc := range []struct {
		name              string
		lower, upper, dag string
		command           string
		want              []string
	}{
		{"steps", "Steps:\n  a: {identity: lower, run: ./a.sh}\n", "Steps:\n  a: {run: ./b.sh}\n", "", wantB, []string{"dag-level"}},
		{"handlers", "Handler_On:\n  Exit: {identity: lower, command: ./a.sh}\n", "Handler_On:\n  Exit: {command: ./b.sh}\n", dagStep, wantB, []string{"dag-level"}},
		{"action template", newAction, "Actions:\n  deploy: {Template: {run: ./b.sh}}\n", "steps:\n  - action: deploy\n", wantB, []string{"dag-level"}},
		{"step type template", newType, "Step_Types:\n  deploy: {Template: {command: ./b.sh}}\n", "steps:\n  - type: deploy\n", wantB, []string{"dag-level"}},
		{"ignored template key", "actions:\n  deploy: {input_schema: {type: object}, template: {identity: lower, run: ./a.sh}}\n",
			"actions:\n  deploy: {template: {Run: ./b.sh}}\n", "steps:\n  - action: deploy\n", wantA, []string{"lower"}},
		{"DAG handler name", handler, noBase, dagStep + "handler_on:\n  Exit: {command: ./b.sh}\n", wantB, []string{"dag-level"}},
		{"DAG handler section", handler, noBase, dagStep + "Handler_On:\n  exit: {command: ./b.sh}\n", wantB, []string{"dag-level"}},
		{"DAG handler setting", handler, noBase, dagStep + "Handler_On:\n  Exit: {timeout_sec: 5}\n", wantA, []string{"lower"}},
		{"ignored run", optOut, noBase, dagStep + "handler_on:\n  Exit: {run: ./b.sh}\n", wantA, nil},
		{"ignored key", optOut, noBase, dagStep + "handler_on:\n  exit: {Run: ./b.sh}\n", wantA, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for name, opts := range baseLayers(t, tc.lower, tc.upper) {
				got := loadIdentityDAG(t, dagKeys+tc.dag, opts...)
				step := got.Steps[0]
				if got.HandlerOn.Exit != nil {
					step = *got.HandlerOn.Exit
				}
				require.Len(t, step.Commands, 1, name)
				assert.Equal(t, tc.command, step.Commands[0].CmdWithArgs, name)
				assert.ElementsMatch(t, tc.want, namesOf(got, step), name)
			}
		})
	}

	for _, yaml := range []string{
		"Identity:\nsteps:\n  - run: ls\n",
		"steps:\n  - {run: ls, Identity: null}\n",
	} {
		_, err := spec.LoadYAML(identityContext(t), []byte(yaml))
		require.ErrorContains(t, err, "field 'identity': must be a map", yaml)
	}

	// The prompt of a legacy harness step is under config.
	for name, opts := range baseLayers(t,
		"handler_on:\n  exit: {identity: lower, type: harness, Config: {provider: claude, prompt_files: [a.md]}}\n",
		"handler_on:\n  exit: {Config: {prompt_files: [b.md]}}\n") {
		got := loadIdentityDAG(t, dagKeys+dagStep, opts...)
		assert.Equal(t, []string{"b.md"}, got.HandlerOn.Exit.HarnessPromptFiles, name)
		assert.Empty(t, namesOf(got, *got.HandlerOn.Exit), name)
	}
}

// An opt-out asks for nothing, so it is valid on a step that cannot have an
// identity. A handler of the base config that opts out never makes a DAG
// invalid.
func TestIdentityOptOut(t *testing.T) {
	t.Parallel()

	base := writeBaseConfig(t, "handler_on:\n  exit:\n    identity: false\n    run: ./exit.sh\n")
	for _, yaml := range []string{
		"node: required\nsteps:\n  - run: ls\n",
		"container: {exec: app}\nsteps:\n  - run: ls\n",
		"identity: own\nsteps:\n  - run: ls\nhandler_on:\n  exit:\n    container: {exec: app}\n",
		"steps:\n  - id: get\n    identity: false\n    action: http.request\n    with: {method: GET, url: 'https://example.com'}\n",
		"steps:\n  - identity: false\n    nodes: web\n    run: ls\n",
	} {
		dag := loadIdentityDAG(t, yaml, spec.WithBaseConfig(base))
		assert.Empty(t, namesOf(dag, *dag.HandlerOn.Exit), yaml)
	}
}

// A run declares each connection that it uses as an identity. It needs a worker
// that can read the key wherever the key is written, also when nothing uses the
// identity or the key only opts out.
func TestIdentityConnections(t *testing.T) {
	t.Parallel()

	dag := loadIdentityDAG(t, "identity: [dag-aws, {oidc: a}]\nsteps:\n  - id: load\n    identity: [step-gcp, dag-aws]\n    run: ls\n"+
		"handler_on:\n  exit:\n    identity: exit-vault\n    run: ls\n")
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "step-gcp", Consumers: []string{connection.ConsumerIdentity}},
		{Name: "dag-aws", Consumers: []string{connection.ConsumerIdentity}},
		{Name: "exit-vault", Consumers: []string{connection.ConsumerIdentity}},
	}, dag.Connections)

	for _, yaml := range []string{
		"identity: dag-aws\nsteps:\n  - run: ls\n",
		"steps:\n  - identity: {oidc: a}\n    run: ls\n",
		"steps:\n  - action: dag.run\n    with: {dag: child}\n---\nname: child\nidentity: {oidc: a}\nsteps:\n  - run: ls\n",
		"steps:\n  - identity: false\n    run: ls\n",
		"steps:\n  - run: ls\nhandler_on:\n  exit:\n    identity: false\n    run: ls\n",
		"secrets:\n  - {name: A, provider: aws, key: db, options: {identity: none}}\nsteps:\n  - run: ls\n",
	} {
		assert.Contains(t, spec.ConnectionConsumers(loadIdentityDAG(t, yaml)), connection.ConsumerIdentity, yaml)
	}
	unused := loadIdentityDAG(t, "identity: [dag-aws, {oidc: a}]\nsteps:\n  - identity: false\n    run: ls\n")
	assert.Equal(t, []string{connection.ConsumerIdentity}, spec.ConnectionConsumers(unused))
	assert.Empty(t, unused.Connections)
	assert.Empty(t, spec.ConnectionConsumers(loadIdentityDAG(t, "steps:\n  - run: ls\n")))
}

// While workload identity is off, the key reads as one that does not exist.
// options.identity leaves the options of a secret, so its provider gets only
// its own.
func TestSecretIdentity(t *testing.T) {
	t.Parallel()

	const yaml = `
identity: dag-vault
secrets:
  - {name: INHERITED, provider: vault, key: kv/a}
  - {name: NAMED, provider: aws, key: db, options: {identity: secret-aws, region: us-east-1}}
  - {name: AMBIENT, provider: gcp, key: db, options: {identity: none}}
steps:
  - run: ls
`
	dag := loadIdentityDAG(t, yaml)
	assert.Equal(t, []secretref.Ref{
		{Name: "INHERITED", Provider: "vault", Key: "kv/a"},
		{Name: "NAMED", Provider: "aws", Key: "db", Options: map[string]string{"region": "us-east-1"}, Identity: "secret-aws"},
		{Name: "AMBIENT", Provider: "gcp", Key: "db", Options: map[string]string{}, Identity: secretref.IdentityNone},
	}, dag.Secrets)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "dag-vault", Consumers: []string{connection.ConsumerIdentity}},
		{Name: "secret-aws", Consumers: []string{connection.ConsumerIdentity}},
	}, dag.Connections)

	onlySecret := loadIdentityDAG(t, "secrets:\n  - {name: A, provider: aws, key: db, options: {identity: secret-aws}}\nsteps:\n  - run: ls\n")
	assert.Contains(t, spec.ConnectionConsumers(onlySecret), connection.ConsumerIdentity)
}

func TestSecretIdentityErrors(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct{ provider, identity, want string }{
		"Reference":   {"aws", "'${ROLE}'", "must be a literal name"},
		"InvalidName": {"aws", "Backup_S3", `the connection name "Backup_S3" must be up to 63`},
		"Empty":       {"aws", "''", "must be up to 63"},
		"Provider":    {"env", "backup-s3", "a secret of env cannot be read with an identity; the providers that can are aws, gcp, azure and vault"},
	} {
		_, err := spec.LoadYAML(identityContext(t), []byte("secrets:\n  - {name: DB, provider: "+tt.provider+
			", key: db, options: {identity: "+tt.identity+"}}\nsteps:\n  - run: ls\n"))
		require.ErrorContains(t, err, `secret "DB": options.identity`, name)
		require.ErrorContains(t, err, tt.want, name)
	}
}

// With the switch off, a provider gets the option as any other.
func TestSecretIdentityOff(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte("secrets:\n  - {name: DB, provider: env, key: db, options: {identity: Any_Text}}\nsteps:\n  - run: ls\n"))
	require.NoError(t, err)
	assert.Equal(t, []secretref.Ref{{Name: "DB", Provider: "env", Key: "db", Options: map[string]string{"identity": "Any_Text"}}}, dag.Secrets)
	assert.Empty(t, dag.Connections)
	assert.False(t, dag.UsesIdentity())
}

func TestIdentityOff(t *testing.T) {
	t.Parallel()

	off := config.WithConfig(t.Context(), &config.Config{})
	for yaml, want := range map[string]string{
		"identity: backup-s3\nsteps:\n  - run: ls\n":                                        `DAG: unknown field "identity"`,
		"steps:\n  - id: load\n    identity: false\n    run: ls\n":                          `Step "load": unknown field "identity"`,
		"steps:\n  - run: ls\nhandler_on:\n  exit:\n    identity: backup-s3\n    run: ls\n": `unknown field "identity"`,
	} {
		for _, ctx := range []context.Context{off, t.Context()} {
			_, err := spec.LoadYAML(ctx, []byte(yaml))
			require.ErrorContains(t, err, want)
		}
	}
}
