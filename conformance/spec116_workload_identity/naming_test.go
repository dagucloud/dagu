// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/testutil"
)

const switchOn = "DAGU_EXPERIMENTAL_WORKLOAD_IDENTITY=true"

func TestNamingErrors(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		file  string
		parts []string
	}{
		{"invalid_true.yaml", []string{"field 'identity'", "must be a map from a provider to its target"}},
		{"invalid_empty_map.yaml", []string{"field 'identity'", "names no provider"}},
		{"invalid_empty_list.yaml", []string{"field 'identity'", "names no identity"}},
		{"invalid_unknown_provider.yaml", []string{"field 'identity'", `unknown provider "awss"`}},
		{"invalid_unknown_setting.yaml", []string{"field 'identity.aws'", `unknown setting "role"`, "role_arn"}},
		{"invalid_missing_setting.yaml", []string{"field 'identity.azure'", "client_id is required"}},
		{"invalid_malformed_setting.yaml", []string{"field 'identity.aws'", "role_arn", "the ARN of an IAM role"}},
		{"invalid_setting_type.yaml", []string{"field 'identity.aws'", "region must be a string"}},
		{"invalid_reference.yaml", []string{"field 'identity.aws'", "role_arn must be a literal value"}},
		{"invalid_scope.yaml", []string{"field 'identity.oidc'", `scope "step"`}},
		{"invalid_short_form.yaml", []string{"field 'identity.azure'", "must be a map of the settings tenant_id"}},
		{"invalid_vault_audience.yaml", []string{"field 'identity.vault'", "audience is required"}},
		{"invalid_vault_http.yaml", []string{"field 'identity.vault'", "address must be an absolute https URL"}},
		{"invalid_connection_name.yaml", []string{"field 'identity'", `the connection name "Backup_S3"`}},
		{"invalid_duplicate_provider.yaml", []string{"field 'identity[1]'", "the provider oidc occurs two times"}},
		{"invalid_duplicate_connection.yaml", []string{"field 'identity[1]'", `the connection "backup-s3" occurs two times`}},
		{"invalid_dag_false.yaml", []string{"field 'identity'", "false is valid only on a step"}},
		{"invalid_defaults.yaml", []string{"field 'defaults.identity'", "set it on the DAG"}},
		{"invalid_foreach_body.yaml", []string{"identity", "not valid in a step of foreach.steps"}},
		{"invalid_foreach.yaml", []string{`step "each"`, `"identity"`, "whose process Dagu starts"}},
		{"invalid_ssh.yaml", []string{`step "remote"`, `"identity"`, "whose process Dagu starts"}},
		{"invalid_dag_ssh.yaml", []string{`step "remote"`, `"identity"`, "whose process Dagu starts"}},
		{"invalid_kubernetes.yaml", []string{`step "pod"`, `"identity"`, "whose process Dagu starts"}},
		{"invalid_http.yaml", []string{`step "fetch"`, `"identity"`, "whose process Dagu starts"}},
		{"invalid_nodes.yaml", []string{`step "clean"`, `"identity"`, "a step with nodes runs on other hosts"}},
		{"invalid_bound_node.yaml", []string{`step "clean"`, `"identity"`, "runs on the node"}},
		{"invalid_existing_container.yaml", []string{`step "inside"`, `"identity"`, "a container that Dagu does not start"}},
		{"invalid_handler.yaml", []string{"handler_on.exit.identity", "whose process Dagu starts"}},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).RunWithEnv([]string{switchOn}, "validate", tc.file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(tc.parts...)
		})
	}
}

func TestNamingForms(t *testing.T) {
	t.Parallel()

	for _, file := range []string{"valid_forms.yaml", "valid_opt_out.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			result := harness.NewRunner(t).RunWithEnv([]string{switchOn}, "validate", file)
			result.ExpectExitCode(0)
			result.ExpectStderr("")
		})
	}
}

// The run records what each step gets, so its steps need not run.
func TestInheritance(t *testing.T) {
	t.Parallel()

	const runID = "spec116-inherit"
	home := t.TempDir()
	harness.NewRunner(t).RunWithEnv([]string{switchOn, "DAGU_HOME=" + home}, "start", "--run-id="+runID, "inherit.yaml")

	repository := testutil.NewFileDAGRunRepository(filepath.Join(home, "data", "dag-runs"), persis.DAGRunRepositoryOptions{})
	attempt, err := repository.FindAttempt(t.Context(), ir.NewDAGRunRef("inherit", runID))
	require.NoError(t, err)
	dag, err := attempt.ReadDAG(t.Context())
	require.NoError(t, err)

	const inherited, own, none = "aws", "oidc", ""
	want := map[string]string{
		"command": inherited, "container": inherited, "docker": inherited, "upload": inherited,
		"own": own, "opted_out": none, "harness": none, "harness_own": own,
		"remote": none, "fetch": none, "each": none,
	}
	require.Len(t, dag.Steps, len(want))
	for _, step := range dag.Steps {
		require.Equal(t, want[step.ID], provider(dag.IdentitiesOf(step)), step.ID)
	}
	require.Equal(t, none, provider(dag.IdentitiesOf(dag.Steps[len(dag.Steps)-1].Foreach.Steps[0])))
	require.Equal(t, inherited, provider(dag.IdentitiesOf(*dag.HandlerOn.Success)))
}

// A step never runs without the credentials that its DAG names.
func TestNoSigner(t *testing.T) {
	t.Parallel()

	runner := harness.NewRunner(t)
	result := runner.RunWithEnv([]string{switchOn, "DAGU_HOME=" + t.TempDir()}, "start", "run_no_signer.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains("the step has an identity, but no signer is configured")
	runner.ExpectNoFile("ran.txt")
}

// provider returns the provider of the one identity in identities, or "" when
// there is none.
func provider(identities []ir.Identity) string {
	if len(identities) == 0 {
		return ""
	}
	return string(identities[0].Target.Provider)
}

// The switch hides the key.
func TestSwitchOff(t *testing.T) {
	t.Parallel()

	result := harness.NewRunner(t).Run("validate", "valid_forms.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`unknown field "identity"`)
}
