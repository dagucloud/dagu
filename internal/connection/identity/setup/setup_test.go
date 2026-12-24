// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection/identity/setup"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// update rewrites the golden files: go test -run '^TestDocuments$' . -update
var update = flag.Bool("update", false, "rewrite the golden files")

const (
	serverID    = "0197c5a1-7d3e-7b52-9c41-2f8e6d0b1a34"
	cloudIssuer = "https://console.dagu.sh/oidc/servers/" + serverID
	ownIssuer   = "https://dagu.osaka.example.com:8443/oidc"
	oddIssuer   = `https://id_p.example.com/a//-._~%2f!$&'(id);$(id)'+,=:@[x]`

	serverSubject    = "server:" + serverID
	namespaceSubject = serverSubject + ":namespace:plant"
	dagSubject       = serverSubject + ":namespace:ops:dag:etl/nightly-backup"

	awsAudience   = "sts.amazonaws.com"
	azureAudience = "api://AzureADTokenExchange"
	vaultAudience = "vault"
	gcpAudience   = "https://iam.googleapis.com/" + poolProvider

	roleARN      = "arn:aws:iam::111122223333:role/dagu-backup"
	pool         = "projects/123456789/locations/global/workloadIdentityPools/dagu"
	poolProvider = pool + "/providers/osaka"
	tenantID     = "11111111-2222-4333-8444-555555555555"
	clientID     = "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	vaultAddress = "https://vault.example.com:8200"
)

// documentCase is a setup whose documents are kept in testdata.
type documentCase struct {
	name            string
	issuer, subject string
	target          ir.IdentityTarget
}

// setUp returns the setup of target for the tokens of issuer with subject.
func setUp(t *testing.T, issuer, subject string, target ir.IdentityTarget) (*setup.Setup, error) {
	t.Helper()
	return setup.For(target, issuer, subject, fixture(t, "jwks.json"))
}

func awsRole(arn string) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderAWS, AWS: &ir.AWSIdentity{RoleARN: arn}}
}

func gcpProvider(target ir.GCPIdentity) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderGCP, GCP: &target}
}

func azureClient(tenant, client string) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderAzure, Azure: &ir.AzureIdentity{TenantID: tenant, ClientID: client}}
}

func vaultRole(target ir.VaultIdentity) ir.IdentityTarget {
	return ir.IdentityTarget{Provider: ir.IdentityProviderVault, Audience: vaultAudience, Vault: &target}
}

func withAudience(target ir.IdentityTarget, audience string) ir.IdentityTarget {
	target.Audience = audience
	return target
}

var documentCases = []documentCase{
	{"aws", cloudIssuer, dagSubject, awsRole(roleARN)},
	{"gcp", ownIssuer, namespaceSubject, gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider, Project: "example-plant"})},
	{"gcp-service-account", ownIssuer, serverSubject, gcpProvider(ir.GCPIdentity{
		PoolProvider: poolProvider, ServiceAccount: "loader@example-plant.iam.gserviceaccount.com",
	})},
	{"azure", cloudIssuer, namespaceSubject, azureClient(tenantID, clientID)},
	{"vault", ownIssuer, dagSubject, vaultRole(ir.VaultIdentity{
		Address: vaultAddress + "/", Mount: "dagu/osaka", Role: "nightly-backup", Namespace: "admin/plant/",
	})},
}

// caseNamed returns the setup of the case with the name.
func caseNamed(t *testing.T, name string) *setup.Setup {
	t.Helper()
	for _, tc := range documentCases {
		if tc.name == name {
			got, err := setUp(t, tc.issuer, tc.subject, tc.target)
			require.NoError(t, err)
			return got
		}
	}
	t.Fatalf("no case %q", name)
	return nil
}

func TestDocuments(t *testing.T) {
	t.Parallel()
	for _, tc := range documentCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := caseNamed(t, tc.name)
			for name, document := range map[string]string{tc.name + ".tf": got.Terraform, tc.name + ".sh": got.CLI} {
				assertGolden(t, name, document)
				// Each form is applied alone, so each pins all three claims.
				assert.Contains(t, document, strings.TrimPrefix(tc.issuer, "https://"), name)
				assert.Contains(t, document, tc.subject, name)
				assert.Contains(t, document, tc.target.WithDefaults().Audience, name)
				assertPasteableComments(t, name, document)
				assert.Contains(t, commentText(document), setup.TrustBoundary, name)
			}
			require.Equal(t, setup.HoldsKeys(tc.target.Provider), got.Keys != "")
			if got.Keys != "" {
				assertGolden(t, tc.name+"-keys.sh", got.Keys)
				assertPasteableComments(t, tc.name, got.Keys)
			}
		})
	}
}

// Each script runs in a real shell with stand-ins for the clouds' CLIs, which
// record the calls that change the cloud.
func TestCLICalls(t *testing.T) {
	t.Parallel()

	t.Run("AWS", func(t *testing.T) {
		t.Parallel()
		script := caseNamed(t, "aws").CLI
		calls := runScript(t, script)
		require.Len(t, calls, 2)
		// The AWS CLI fetches the value of a flag that is a URL, which an
		// audience can be. It takes the JSON as it is.
		require.Equal(t, []string{"aws", "iam", "create-open-id-connect-provider", "--cli-input-json"}, calls[0].args[:4])
		assert.JSONEq(t, `{"Url": "`+cloudIssuer+`", "ClientIDList": ["`+awsAudience+`"]}`, calls[0].args[4])
		assert.Equal(t, "create-role", calls[1].args[2])
		const providerARN = "arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/" + serverID
		assert.JSONEq(t, `{
			"Version": "2012-10-17",
			"Statement": [{
				"Effect": "Allow",
				"Principal": {"Federated": "`+providerARN+`"},
				"Action": "sts:AssumeRoleWithWebIdentity",
				"Condition": {"StringEquals": {
					"console.dagu.sh/oidc/servers/`+serverID+`:aud": "sts.amazonaws.com",
					"console.dagu.sh/oidc/servers/`+serverID+`:sub": "`+dagSubject+`"
				}}
			}]
		}`, calls[1].flag(t, "--assume-role-policy-document"))

		requireJQ(t)
		again := []string{"STUB_EXISTS=get-open-id-connect-provider get-role", "STUB_ROLE_ARN=" + roleARN}
		calls = runScript(t, script, append(again, "STUB_POLICY="+calls[1].flag(t, "--assume-role-policy-document"))...)
		require.Len(t, calls, 1, "a role that trusts the sub")
		assert.Equal(t, "add-client-id-to-open-id-connect-provider", calls[0].args[2])
		assert.JSONEq(t, `{"OpenIDConnectProviderArn": "`+providerARN+`", "ClientID": "`+awsAudience+`"}`, calls[0].args[4])

		assert.Len(t, failingScript(t, script, append(again, "STUB_ROLE_ARN=arn:aws:iam::111122223333:role/ci/dagu-backup")...), 1,
			"a role of the name on another path")
		assert.Empty(t, failingScript(t, script, "STUB_ACCOUNT=444455556666"), "a trust in the wrong account is a hole")
		assert.Empty(t, failingScript(t, script, "STUB_READ_ERROR=AccessDenied"), "a provider that cannot be read")
	})

	// The sub joins the statement that trusts the server. Everything else in the
	// policy of a role stays, whoever wrote it.
	t.Run("AWSRole", func(t *testing.T) {
		t.Parallel()
		requireJQ(t)
		const (
			issuer   = "console.dagu.sh/oidc/servers/" + serverID
			provider = "arn:aws:iam::111122223333:oidc-provider/" + issuer
			ec2      = `{"Sid": "Ec2", "Effect": "Allow", "Principal": {"Service": "ec2.amazonaws.com"}, "Action": "sts:AssumeRole"}`
			deny     = `{"Effect": "Deny", "Principal": "*", "Action": "sts:TagSession"}`
		)
		statement := func(principal, action, subjects, more string) string {
			return `{"Effect": "Allow", "Principal": {"Federated": "` + principal + `"}, "Action": ` + action + `,
				"Condition": {"StringEquals": {"` + issuer + `:aud": "` + awsAudience + `", "` + issuer + `:sub": ` + subjects + `}` + more + `}}`
		}
		const (
			assume  = `"sts:AssumeRoleWithWebIdentity"`
			own     = `"` + dagSubject + `"`
			other   = `"` + dagSubject + `-2"`
			address = `, "IpAddress": {"aws:SourceIp": "10.0.0.0/8"}`
		)
		policy := func(statement string) string {
			return `{"Version": "2012-10-17", "Id": "admin", "Statement": ` + statement + `}`
		}
		script := caseNamed(t, "aws").CLI
		run := func(policy string, env ...string) ([]cliCall, error) {
			return execScript(t, script, append([]string{"STUB_EXISTS=get-open-id-connect-provider get-role", "STUB_ROLE_ARN=" + roleARN, "STUB_POLICY=" + policy}, env...)...)
		}
		added := statement(provider, assume, own, "")
		for name, tc := range map[string]struct{ held, want string }{
			"a single statement": {ec2, "[" + ec2 + "," + added + "]"},
			"a string":           {statement(provider, assume, other, ""), "[" + statement(provider, assume, "["+other+","+own+"]", "") + "]"},
			"conditions and other statements": {
				"[" + ec2 + "," + statement(provider, "["+assume+"]", "["+other+"]", address) + "," + deny + "]",
				"[" + ec2 + "," + statement(provider, "["+assume+"]", "["+other+","+own+"]", address) + "," + deny + "]",
			},
			"a statement per DAG": {
				"[" + statement(provider, assume, `"a"`, "") + "," + statement(provider, assume, `"b"`, "") + "]",
				"[" + statement(provider, assume, `["a",`+own+`]`, "") + "," + statement(provider, assume, `"b"`, "") + "]",
			},
			// Neither lets the DAG assume the role, though it names its sub.
			"another principal": {"[" + statement(provider+"-old", assume, own, "") + "]", "[" + statement(provider+"-old", assume, own, "") + "," + added + "]"},
			"another action":    {"[" + statement(provider, `"sts:TagSession"`, own, "") + "]", "[" + statement(provider, `"sts:TagSession"`, own, "") + "," + added + "]"},
		} {
			calls, err := run(policy(tc.held))
			require.NoError(t, err, name)
			require.Len(t, calls, 2, name)
			assert.Equal(t, "update-assume-role-policy", calls[1].args[2], name)
			assert.JSONEq(t, policy(tc.want), calls[1].flag(t, "--policy-document"), name)
		}

		calls, err := run(policy("[" + statement(provider, assume, `"a"`, "") + "," + statement(provider, assume, "["+own+"]", address) + "]"))
		require.NoError(t, err)
		assert.Len(t, calls, 1, "a role that trusts the sub in its second statement")
		calls, err = run(policy(ec2), "STUB_FAILING_READ=Role.AssumeRolePolicyDocument")
		require.ErrorContains(t, err, "ServiceFailure")
		assert.Len(t, calls, 1, "a policy that cannot be read")
		calls, err = run(policy(ec2), "PATH="+withoutJQ(t))
		require.ErrorContains(t, err, "Install jq")
		assert.Len(t, calls, 1, "no jq")
	})

	t.Run("GCP", func(t *testing.T) {
		t.Parallel()
		script := caseNamed(t, "gcp").CLI
		const role = "DAGU_ROLE=roles/bigquery.dataEditor"
		calls := runScript(t, script, role)
		require.Len(t, calls, 3)
		assert.Equal(t, []string{"gcloud", "iam", "workload-identity-pools", "create", pool}, calls[0].args)
		assert.Contains(t, calls[1].args, "create-oidc")
		// The pool's providers share one space of subjects. Without the
		// server in the condition, another server could sign for this one.
		assert.Equal(t, `assertion.sub == "`+serverSubject+`" || assertion.sub.startsWith("`+serverSubject+`:")`,
			calls[1].flag(t, "--attribute-condition"))
		assert.JSONEq(t, string(fixture(t, "jwks.json")), calls[1].keyFile)
		assert.NoFileExists(t, calls[1].flag(t, "--jwk-json-path"))
		assert.Equal(t, "roles/bigquery.dataEditor", calls[2].flag(t, "--role"))
		assert.Equal(t, "principal://iam.googleapis.com/"+pool+"/subject/"+namespaceSubject, calls[2].flag(t, "--member"))

		calls = runScript(t, script, role, "STUB_EXISTS=pools?describe")
		require.Len(t, calls, 2, "a pool that another server has a provider in")
		assert.Contains(t, calls[0].args, "create-oidc")

		// The provider may serve another login.
		provider := []string{role, "STUB_EXISTS=providers?describe"}
		assert.Empty(t, failingScript(t, script, append(provider, "STUB_ISSUER=https://token.actions.example.com")...))
		for existing, want := range map[string]string{
			gcpAudience:                     gcpAudience,
			"https://other.example":         "https://other.example," + gcpAudience,
			gcpAudience + "/other,and-more": gcpAudience + "/other,and-more," + gcpAudience,
			// Google takes the provider's name while the list is empty.
			"": "//iam.googleapis.com/" + poolProvider + "," + gcpAudience,
		} {
			calls := runScript(t, script, append(provider, "STUB_AUDIENCES="+existing)...)
			require.Len(t, calls, 2)
			assert.Contains(t, calls[0].args, "update-oidc")
			assert.Equal(t, want, calls[0].flag(t, "--allowed-audiences"))
			// The admin may have narrowed what the provider accepts.
			assert.NotContains(t, strings.Join(calls[0].args, " "), "--attribute-")
			// The keys replace those that the provider had, one of which can
			// have leaked.
			assert.JSONEq(t, string(fixture(t, "jwks.json")), calls[0].keyFile)
		}

		assert.Empty(t, failingScript(t, script), "the admin has not chosen the role")
		assert.Empty(t, failingScript(t, script, role, "STUB_READ_ERROR=PERMISSION_DENIED"), "a provider that cannot be read")
	})

	t.Run("Azure", func(t *testing.T) {
		t.Parallel()
		script := caseNamed(t, "azure").CLI
		// Azure cannot change the name of a credential.
		for change, tt := range map[string]struct{ env, name string }{
			"create": {"", `"name": "dagu-namespace-plant-334a2ecd", `},
			"update": {"STUB_CREDENTIAL=dagu-namespace-plant-334a2ecd", ""},
		} {
			calls := runScript(t, script, tt.env)
			require.Len(t, calls, 1)
			assert.Equal(t, []string{"az", "ad", "app", "federated-credential", change, "--id=" + clientID}, calls[0].args[:6])
			assert.JSONEq(t, `{`+tt.name+`"issuer": "`+cloudIssuer+`", "subject": "`+namespaceSubject+`",
				"audiences": ["`+azureAudience+`"]}`, calls[0].flag(t, "--parameters"))
		}
		calls := runScript(t, script, "STUB_MANAGED_IDENTITY=/subscriptions/"+tenantID+
			"/resourcegroups/rg_(plant)/providers/Microsoft.ManagedIdentity/userAssignedIdentities/dagu-loader")
		require.Len(t, calls, 1)
		assert.Equal(t, []string{"az", "identity", "federated-credential", "create", "--name=dagu-namespace-plant-334a2ecd",
			"--identity-name=dagu-loader", "--resource-group=rg_(plant)", "--subscription=" + tenantID,
			"--issuer=" + cloudIssuer, "--subject=" + namespaceSubject, "--audiences=" + azureAudience}, calls[0].args)
	})

	t.Run("Vault", func(t *testing.T) {
		t.Parallel()
		script := caseNamed(t, "vault").CLI
		calls := runScript(t, script, "VAULT_ADDR="+vaultAddress+"/")
		require.Len(t, calls, 3)
		assert.Equal(t, vaultAddress+"/ admin/plant  ", calls[0].vaultEnv)
		var config struct {
			BoundIssuer string   `json:"bound_issuer"`
			PublicKeys  []string `json:"jwt_validation_pubkeys"`
		}
		require.NoError(t, json.Unmarshal([]byte(calls[1].stdin), &config))
		assert.Equal(t, ownIssuer, config.BoundIssuer)
		assert.Equal(t, strings.TrimSpace(string(fixture(t, "keys.pem"))), strings.Join(config.PublicKeys, "\n"))
		assert.JSONEq(t, `{
			"role_type": "jwt",
			"user_claim": "sub",
			"bound_audiences": ["vault"],
			"bound_claims": {"iss": "`+ownIssuer+`", "sub": ["`+dagSubject+`"]}
		}`, calls[2].stdin)

		requireJQ(t)
		// A mount that is set up already gets the same keys, and keeps none
		// that it had, since one can have leaked. It keeps all else.
		again := runScript(t, script, "STUB_EXISTS=/config")
		require.Len(t, again, 2)
		assert.Equal(t, calls[1].args, again[0].args)
		keys, err := json.Marshal(config.PublicKeys)
		require.NoError(t, err)
		assert.JSONEq(t, `{"bound_issuer": "`+ownIssuer+`", "default_role": "by-the-admin", "jwks_pairs": [],
			"jwt_supported_algs": ["RS256"], "namespace_in_state": true, "jwt_validation_pubkeys": `+string(keys)+`}`, again[0].stdin)
		// A second DAG has nothing to change there.
		assert.Len(t, runScript(t, script, "STUB_EXISTS=/config", "STUB_CONFIG="+again[0].stdin), 1, "a mount with these keys")
		assert.Empty(t, failingScript(t, script, "STUB_EXISTS=/config",
			`STUB_CONFIG={"bound_issuer": "`+ownIssuer+`", "jwt_validation_pubkeys": [], "oidc_discovery_ca_pem": "-----BEGIN CERTIFICATE-----"}`), "a mount that fetches its keys")
		_, err = execScript(t, script, "STUB_EXISTS=/config", "STUB_KEPT="+strings.Replace(vaultMountConfig, "by-the-admin", "", 1))
		require.ErrorContains(t, err, `auth/dagu/osaka/config. Write all of them again, with these values, which a second run does not show: {"default_role":"by-the-admin"}`)

		// The CLI would send the admin's token to a Vault that the DAG names.
		assert.Empty(t, failingScript(t, script, "VAULT_ADDR=https://vault.example.org"))
		assert.Len(t, runScript(t, script, "STUB_FAILS=path is already in use at jwt/"), 3, "a mount without a configuration")
		assert.Len(t, failingScript(t, script, "STUB_FAILS=permission denied"), 1)
		assert.Empty(t, failingScript(t, script, "STUB_READ_ERROR=permission denied"), "a mount that cannot be read")
		assert.Empty(t, failingScript(t, script, "STUB_EXISTS=/config", foreignMount), "a mount of another issuer")
		assert.Empty(t, failingScript(t, script, "STUB_EXISTS=/config", "PATH="+withoutJQ(t)), "no jq")
	})

	// A leaked key stays trusted until the script of the keys ran, so nothing of
	// a DAG stops it: neither a role that the admin has yet to choose, nor one
	// that trusts something else. It changes nothing besides the keys.
	t.Run("Keys", func(t *testing.T) {
		t.Parallel()
		gcp := caseNamed(t, "gcp")
		provider := "STUB_EXISTS=providers?describe"
		assert.Empty(t, failingScript(t, gcp.CLI, provider), "the whole setup needs DAGU_ROLE")
		calls := runScript(t, gcp.Keys, provider)
		require.Len(t, calls, 1)
		assert.Equal(t, []string{"gcloud", "iam", "workload-identity-pools", "providers", "update-oidc", poolProvider,
			"--jwk-json-path=" + calls[0].flag(t, "--jwk-json-path")}, calls[0].args)
		assert.JSONEq(t, string(fixture(t, "jwks.json")), calls[0].keyFile)
		assert.Empty(t, failingScript(t, gcp.Keys, provider, "STUB_ISSUER=https://token.actions.example.com"))
		assert.Empty(t, failingScript(t, gcp.Keys), "no provider")

		requireJQ(t)
		vault := caseNamed(t, "vault")
		foreign := []string{"STUB_EXISTS=/config /role/", `STUB_ROLE={"role_type": "jwt"}`}
		whole := failingScript(t, vault.CLI, foreign...)
		require.Len(t, whole, 1, "the whole setup refuses the role")
		assert.Equal(t, whole, runScript(t, vault.Keys, foreign...))
		assert.Empty(t, failingScript(t, vault.Keys), "no mount")
		assert.Empty(t, failingScript(t, vault.Keys, "STUB_EXISTS=/config", foreignMount))
	})

	// A write to a role replaces each field that it names, so the script writes
	// back what the role trusted, with the claims that an admin narrowed it by.
	t.Run("VaultRole", func(t *testing.T) {
		t.Parallel()
		requireJQ(t)
		script := caseNamed(t, "vault").CLI
		const mount = 1 // The call that replaces the keys.
		run := func(settings string, env ...string) ([]cliCall, error) {
			return execScript(t, script, append([]string{"STUB_EXISTS=/config /role/", "STUB_ROLE={" + settings + `, "token_policies": ["etl"]}`}, env...)...)
		}
		const (
			jwt       = `"role_type": "jwt", "bound_claims_type": "glob"`
			audiences = `, "bound_audiences": ["other", "vault"]`
			own       = `"` + dagSubject + `"`
		)
		claims := func(issuer, subjects string) string {
			return `, "bound_claims": {"iss": ` + issuer + `, "root_dag": "dag:etl", "sub": ` + subjects + `}`
		}
		const issuer = `"` + ownIssuer + `"`

		for held, want := range map[string]string{`["x-*"]`: `["x-*", ` + own + `]`, `"x-*"`: `["x-*", ` + own + `]`} {
			calls, err := run(jwt + audiences + claims(issuer, held))
			require.NoError(t, err)
			require.Len(t, calls, mount+1)
			assert.JSONEq(t, "{"+jwt+claims(issuer, want)+"}", calls[mount].stdin)
		}
		calls, err := run(jwt + audiences + claims(issuer, "["+own+"]"))
		require.NoError(t, err)
		assert.Len(t, calls, mount, "a role that trusts the sub")

		for name, settings := range map[string]string{
			"another audience":  jwt + `, "bound_audiences": ["other"]` + claims(issuer, `["x"]`),
			"one bound subject": jwt + audiences + claims(issuer, `["x"]`) + `, "bound_subject": "x"`,
			"no bound sub":      jwt + audiences + `, "bound_claims": {"iss": ` + issuer + `}`,
			"another issuer":    jwt + audiences + claims(`"`+ownIssuer+`/old"`, `["x"]`),
			"two issuers":       jwt + audiences + claims(`[`+issuer+`, "https://gitlab.example.com"]`, `["x"]`),
			"no claims":         jwt + audiences + `, "bound_claims": null`,
			"another type":      `"role_type": "oidc"` + audiences + claims(issuer, `["x"]`),
		} {
			calls, err := run(settings)
			require.ErrorContains(t, err, "not as this setup makes one", name)
			assert.Len(t, calls, mount, name)
		}
		calls, err = run(jwt, "STUB_FAILING_READ=-format=json auth/dagu/osaka/role/")
		require.ErrorContains(t, err, "ServiceFailure")
		require.NotContains(t, err.Error(), "not as this setup makes one")
		assert.Len(t, calls, mount, "a role that cannot be read")
	})
}

// IAM allows any printable character in the path of a role, so a valid ARN
// can hold what a shell and HCL each read as syntax.
func TestRolePathStaysData(t *testing.T) {
	t.Parallel()
	const path = `/'$(id>pwned)'"` + "`id`" + `;&|#%{if}\n*/`
	got, err := setUp(t, cloudIssuer, dagSubject, awsRole("arn:aws:iam::111122223333:role"+path+"backup"))
	require.NoError(t, err)

	calls := runScript(t, got.CLI)
	require.Len(t, calls, 2)
	assert.Equal(t, path, calls[1].flag(t, "--path"))
	assert.Equal(t, "backup", calls[1].flag(t, "--role-name"))
	assert.Contains(t, got.Terraform,
		`  path = "/'$(id>pwned)'\"`+"`id`"+`;&|#%%{if}\\n*/"`+"\n")
}

// A name that Dagu never puts in a sub, and a setting that the cloud never
// takes, yield an error that names it, and no document.
func TestHostileSettings(t *testing.T) {
	t.Parallel()
	for _, v := range []string{
		`'; curl evil.example; '`, "$(id)", "`id`", `"`, `\`, `${file("x")}`, "%{if true}", "a\nb", "\n", " ", "*", "?a=b", "#", "é",
	} {
		for _, tc := range []struct {
			setting string
			subject string
			target  ir.IdentityTarget
		}{
			{"sub", "server:" + v, awsRole(roleARN)},
			{"sub", serverSubject + ":namespace:" + v, awsRole(roleARN)},
			{"sub", serverSubject + ":namespace:ops:dag:" + v, awsRole(roleARN)},
			{"sub", dagSubject + v, awsRole(roleARN)},
			{"audience", dagSubject, withAudience(awsRole(roleARN), awsAudience+v)},
			{"role_arn", dagSubject, awsRole(roleARN + v)},
			{"pool_provider", dagSubject, gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider + v})},
			{"service_account", dagSubject, gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider, ServiceAccount: v + "@p.iam.gserviceaccount.com"})},
			{"project", dagSubject, gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider, Project: "plant" + v})},
			{"tenant_id", dagSubject, azureClient(tenantID+v, clientID)},
			{"client_id", dagSubject, azureClient(tenantID, clientID+v)},
			{"address", dagSubject, vaultRole(ir.VaultIdentity{Address: vaultAddress + v, Role: "dagu"})},
			{"mount", dagSubject, vaultRole(ir.VaultIdentity{Address: vaultAddress, Mount: "jwt" + v, Role: "dagu"})},
			{"role", dagSubject, vaultRole(ir.VaultIdentity{Address: vaultAddress, Role: "dagu" + v})},
			{"vault_namespace", dagSubject, vaultRole(ir.VaultIdentity{Address: vaultAddress, Role: "dagu", Namespace: "admin" + v})},
		} {
			got, err := setUp(t, cloudIssuer, tc.subject, tc.target)
			assert.ErrorContains(t, err, tc.setting+" ", "%s with %q", tc.setting, v)
			assert.Nil(t, got, "%s with %q", tc.setting, v)
		}
	}
}

// An issuer may hold every character of a URI's host and path, and a shell
// reads some of them as syntax.
func TestIssuerStaysData(t *testing.T) {
	t.Parallel()
	for _, target := range []ir.IdentityTarget{
		awsRole(roleARN),
		gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider, ServiceAccount: "a@p.iam.gserviceaccount.com"}),
		azureClient(tenantID, clientID),
		vaultRole(ir.VaultIdentity{Address: vaultAddress, Role: "dagu"}),
	} {
		got, err := setUp(t, oddIssuer, dagSubject, target)
		require.NoError(t, err, target.Provider)
		var sent strings.Builder
		for _, call := range runScript(t, got.CLI) {
			sent.WriteString(strings.Join(call.args, "\n") + call.stdin)
		}
		assert.Contains(t, sent.String(), oddIssuer, target.Provider)
		assert.Contains(t, got.Terraform, `"`+oddIssuer+`"`, target.Provider)
	}
}

func TestUnusableIssuer(t *testing.T) {
	t.Parallel()
	for _, issuer := range []string{
		"", "http://dagu.example.com/oidc", "https://", "https://dagu.example.com/", "https://dagu.example.com/oidc/",
		"https://user:password@dagu.example.com", "https://dagu.example.com/oidc?a=b", "https://dagu.example.com/oidc#a",
		"https://dagu.example.com/a b", "https://dagu.example.com/a\nb", "https://dagu.example.com/oidc\n",
		`https://dagu.example.com/"`, `https://"dagu`, "https://dagu.example.com/`id`", `https://dagu.example.com/\`,
		"https://dagu.example.com/${x}", "https://dagu.example.com/<a>", "https://dagu.example.com/oidc%", "https://dagu.example.com/%zz",
		"https://dagu.example.com/é",
	} {
		got, err := setUp(t, issuer, dagSubject, vaultRole(ir.VaultIdentity{Address: vaultAddress, Role: "dagu"}))
		assert.ErrorContains(t, err, "issuer ", "%q", issuer)
		assert.Nil(t, got, "%q", issuer)
	}
}

// The Vault CLI resolves .. in a path, so a mount could name any other path of
// Vault.
func TestVaultPathsStayInPlace(t *testing.T) {
	t.Parallel()
	generate := func(mount, namespace string) error {
		_, err := setUp(t, ownIssuer, dagSubject,
			vaultRole(ir.VaultIdentity{Address: vaultAddress, Mount: mount, Role: "dagu", Namespace: namespace}))
		return err
	}
	for _, path := range []string{"..", ".", "jwt/../../sys/policies/acl", "../sys", "jwt/./x", "jwt/.."} {
		assert.ErrorContains(t, generate(path, ""), "mount ", path)
		assert.ErrorContains(t, generate("jwt", path), "vault_namespace ", path)
	}
	assert.NoError(t, generate("jwt.v1/..x", "a.b"))
}

// An admin keeps the setups of several DAGs in one directory, where two blocks
// of one name are an error. So the part per server has the same names in each,
// and the part per DAG has names of its own.
func TestTerraformNames(t *testing.T) {
	t.Parallel()
	// blocks returns the heads of the blocks per server and per DAG.
	blocks := func(subject string, target ir.IdentityTarget) (server, dag []string) {
		got, err := setUp(t, cloudIssuer, subject, target)
		require.NoError(t, err)
		head := regexp.MustCompile(`(?m)^(?:resource|data|variable) .*\{$`)
		perServer, perDAG, ok := strings.Cut(got.Terraform, "\n# Per DAG:")
		require.True(t, ok)
		return head.FindAllString(perServer, -1), head.FindAllString(perDAG, -1)
	}
	vaultNamed := func(role string) ir.IdentityTarget {
		return vaultRole(ir.VaultIdentity{Address: vaultAddress, Role: role})
	}
	const otherSubject = dagSubject + "-2"
	for name, pair := range map[string][2]ir.IdentityTarget{
		"AWS":   {awsRole(roleARN), awsRole(roleARN + "-2")},
		"GCP":   {gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider}), gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider})},
		"Azure": {azureClient(tenantID, clientID), azureClient(tenantID, clientID)},
		"Vault": {vaultNamed("a.b"), vaultNamed("a-b")},
	} {
		server, dag := blocks(dagSubject, pair[0])
		otherServer, otherDAG := blocks(otherSubject, pair[1])
		assert.Equal(t, server, otherServer, name)
		require.NotEmpty(t, dag, name)
		for _, block := range dag {
			assert.NotContains(t, otherDAG, block, name)
		}
	}
	// Terraform would take over the role of the first setup without a word, so
	// two setups of one role do collide.
	_, dag := blocks(dagSubject, vaultNamed("a"))
	_, otherDAG := blocks(otherSubject, vaultNamed("a"))
	assert.Equal(t, dag, otherDAG)
}

func TestUnusableTrust(t *testing.T) {
	t.Parallel()
	provider := gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider})
	long := strings.Repeat("x", 600)
	for _, tc := range []struct {
		name            string
		issuer, subject string
		target          ir.IdentityTarget
		want            string
	}{
		{"NoSubject", cloudIssuer, "", awsRole(roleARN), "sub"},
		{"AWSIssuerPort", ownIssuer, dagSubject, awsRole(roleARN), "port"},
		{"AWSIssuerEmptyPort", "https://dagu.example.com:", dagSubject, awsRole(roleARN), "port"},
		{"AWSIssuerIPv6", "https://[2001:db8::1]/oidc", dagSubject, awsRole(roleARN), "IPv6"},
		{"AWSIssuerWildcard", cloudIssuer + "/*", dagSubject, awsRole(roleARN), "wildcard"},
		{"GCPLongSubject", ownIssuer, dagSubject + long, provider, "at most 127"},
		{"GCPReservedID", ownIssuer, dagSubject, gcpProvider(ir.GCPIdentity{PoolProvider: pool + "/providers/gcp-x"}), "gcp-"},
		{"VaultHTTPAddress", ownIssuer, dagSubject, vaultRole(ir.VaultIdentity{Address: "http://127.0.0.1:8200", Role: "dagu"}), "address"},
		{"AzureLongIssuer", cloudIssuer + long, dagSubject, azureClient(tenantID, clientID), "issuer has"},
		{"AzureLongSubject", cloudIssuer, dagSubject + long, azureClient(tenantID, clientID), "sub has"},
		{"AzureLongAudience", cloudIssuer, dagSubject, withAudience(azureClient(tenantID, clientID), azureAudience+long), "audience has"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := setUp(t, tc.issuer, tc.subject, tc.target)
			assert.ErrorContains(t, err, tc.want)
			assert.Nil(t, got)
		})
	}
}

func TestPublicKeys(t *testing.T) {
	t.Parallel()
	generate := func(jwks string) map[ir.IdentityProvider]generated {
		all := map[ir.IdentityProvider]generated{}
		for _, target := range []ir.IdentityTarget{
			gcpProvider(ir.GCPIdentity{PoolProvider: poolProvider}),
			vaultRole(ir.VaultIdentity{Address: vaultAddress, Role: "dagu"}),
		} {
			got, err := setup.For(target, ownIssuer, dagSubject, []byte(jwks))
			all[target.Provider] = generated{got, err}
		}
		return all
	}

	for provider, got := range generate(
		`{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"k","n":"bW9kdWx1cw","e":"AQAB","d":"c2VjcmV0"}]}`) {
		require.NoError(t, got.err, provider)
		assert.NotContains(t, got.setup.Terraform+got.setup.CLI, "c2VjcmV0", provider)
	}
	for _, jwks := range []string{
		`-----BEGIN PUBLIC KEY-----`,
		`{"keys":[]}`,
		`{"keys":[{"kty":"EC","alg":"ES256","use":"sig","kid":"k"}]}`,
		`{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"k","e":"AQAB"}]}`,
		`{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"k","n":"'$(id)","e":"AQAB"}]}`,
	} {
		for provider, got := range generate(jwks) {
			assert.ErrorContains(t, got.err, "public keys", "%s with %s", provider, jwks)
			assert.Nil(t, got.setup, "%s with %s", provider, jwks)
		}
	}
}

type generated struct {
	setup *setup.Setup
	err   error
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return data
}

func assertGolden(t *testing.T, name, got string) {
	t.Helper()
	if *update {
		require.NoError(t, os.WriteFile(filepath.Join("testdata", name), []byte(got), 0o600))
	}
	assert.Equal(t, string(fixture(t, name)), got, name)
}

var (
	// shellToken matches a comment of a document, and what can hold a # that
	// starts none: a heredoc and quoted text, such as a jq program.
	shellToken    = regexp.MustCompile(`(?ms)<<'?EOF'?$.*?^EOF$|'[^']*'|"(?:\\.|[^"\\])*"|(?:^|[ \t])[ \t]*#[^\n]*`)
	pasteableLine = regexp.MustCompile(`^#[A-Za-z0-9 .,:/_-]*$`)
)

// comments returns the comments of a document.
func comments(document string) []string {
	var found []string
	for _, token := range shellToken.FindAllString(document, -1) {
		if comment := strings.TrimSpace(token); strings.HasPrefix(comment, "#") {
			found = append(found, comment)
		}
	}
	return found
}

// assertPasteableComments checks that a document can be pasted into an
// interactive zsh, which runs a comment as a command. In the subshell of a
// script, set -e would end the script there. Before it, a quote in a comment
// would take in the commands that follow.
func assertPasteableComments(t *testing.T, name, document string) {
	t.Helper()
	head, subshell, _ := strings.Cut(document, "\n(\n")
	assert.Empty(t, comments(subshell), name)
	for _, comment := range comments(head) {
		assert.Regexp(t, pasteableLine, comment, name)
	}
}

// commentText returns the comments of a document without their line breaks.
func commentText(document string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.Join(comments(document), "\n"), "#", "")), " ")
}

// cliCall is one call of a stand-in for a cloud's CLI.
type cliCall struct {
	args []string
	// stdin is the input of a call with the argument -.
	stdin string
	// keyFile is the content of the file that --jwk-json-path names.
	keyFile string
	// vaultEnv is the Vault CLI's address, namespace, agent address, and
	// output format.
	vaultEnv string
}

func (c cliCall) flag(t *testing.T, name string) string {
	t.Helper()
	for _, arg := range c.args {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			return value
		}
	}
	t.Fatalf("no flag %s in %q", name, c.args)
	return ""
}

// stubBin holds the CLI stubs of the scripts. They are written before any
// test runs: a stub written while a parallel test starts a process can stay
// open for writing in that process, and running the stub then fails with
// "text file busy".
var stubBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "identity-setup-stubs")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"aws", "gcloud", "az", "vault"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(cliStub), 0o700); err != nil {
			panic(err)
		}
	}
	stubBin = dir
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// vaultMountConfig is what Vault says of a mount that an admin gave a default
// role. A write that lacks a setting resets it.
const vaultMountConfig = `{
  "bound_issuer": "` + ownIssuer + `",
  "default_role": "by-the-admin",
  "jwks_pairs": [],
  "jwt_supported_algs": [
    "RS256"
  ],
  "jwt_validation_pubkeys": [
    "-----BEGIN PUBLIC KEY-----\nleaked\n-----END PUBLIC KEY-----",
    "-----BEGIN PUBLIC KEY-----\nnext\n-----END PUBLIC KEY-----"
  ],
  "namespace_in_state": true
}`

// foreignMount makes the mount that of another server.
var foreignMount = "STUB_CONFIG=" + strings.Replace(vaultMountConfig, ownIssuer, "https://gitlab.example.com", 1)

// requireJQ skips a test of a script that edits what exists.
func requireJQ(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
}

// withoutJQ returns a PATH of the stand-ins and the tools of a script but jq.
func withoutJQ(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range []string{"sh", "cat", "ls", "wc", "mkdir", "grep"} {
		path, err := exec.LookPath(tool)
		require.NoError(t, err)
		require.NoError(t, os.Symlink(path, filepath.Join(dir, tool)))
	}
	return stubBin + string(os.PathListSeparator) + dir
}

const cliStub = `#!/bin/sh
case "$*" in
*"${STUB_FAILING_READ:-none}"*) echo ServiceFailure >&2; exit 2 ;;
esac
case "$*" in
"sts get-caller-identity "*) echo "$STUB_ACCOUNT"; exit ;;
"iam get-role "*--query=Role.Arn*) echo "$STUB_ROLE_ARN"; exit ;;
"iam get-role "*--query=Role.AssumeRolePolicyDocument*) printf %s "$STUB_POLICY"; exit ;;
"ad sp show "*) echo "$STUB_MANAGED_IDENTITY"; exit ;;
"ad app federated-credential list "*) echo "$STUB_CREDENTIAL"; exit ;;
*" describe "*oidc.issuerUri*) echo "$STUB_ISSUER"; exit ;;
*" describe "*oidc.allowedAudiences*) echo "$STUB_AUDIENCES"; exit ;;
"read -format=json "*)
  settings=$STUB_CONFIG
  case $3 in */role/*) settings=$STUB_ROLE ;; esac
  # What is read after a write to the path.
  [ -z "$STUB_KEPT" ] || ! grep -qs "$3" "$STUB_CALLS"/*/args || settings=$STUB_KEPT
  printf '{"request_id": "x", "data": %s, "warnings": null}' "$settings"
  exit
  ;;
"iam get-"* | *" describe "* | "read "*)
  for existing in $STUB_EXISTS; do
    case "$*" in *$existing*) exit ;; esac
  done
  echo "$STUB_READ_ERROR" >&2
  exit 2
  ;;
esac
call="$STUB_CALLS/$(($(ls "$STUB_CALLS" | wc -l) + 100))"
mkdir "$call"
printf '%s\0' "${0##*/}" "$@" >"$call/args"
printf %s "$VAULT_ADDR $VAULT_NAMESPACE $VAULT_AGENT_ADDR $VAULT_FORMAT" >"$call/vault-env"
for arg in "$@"; do
  case $arg in
  -) cat >"$call/stdin" ;;
  --jwk-json-path=*) cat "${arg#*=}" >"$call/key-file" ;;
  esac
done
[ -z "$STUB_FAILS" ] || case "$*" in
"auth enable "*) echo "$STUB_FAILS" >&2; exit 2 ;;
esac
`

// runScript returns the calls of a script that succeeds.
func runScript(t *testing.T, script string, env ...string) []cliCall {
	t.Helper()
	calls, err := execScript(t, script, env...)
	require.NoError(t, err)
	return calls
}

// failingScript returns the calls of a script that fails.
func failingScript(t *testing.T, script string, env ...string) []cliCall {
	t.Helper()
	calls, err := execScript(t, script, env...)
	require.Error(t, err)
	return calls
}

// execScript runs script in an empty directory, checks that it left no file
// there, and returns the calls that change the cloud, in order. env can change
// the STUB variables, which are what the stand-ins say of the cloud's state:
// STUB_EXISTS holds a pattern of each read that finds something, and
// STUB_READ_ERROR is the answer to any other. STUB_FAILING_READ is a part of
// the read that fails, and STUB_KEPT what Vault holds after a write.
func execScript(t *testing.T, script string, env ...string) ([]cliCall, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts are for a POSIX shell")
	}
	callsDir, workDir := t.TempDir(), t.TempDir()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "PATH="+stubBin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_CALLS="+callsDir,
		"STUB_ACCOUNT=111122223333", "STUB_ISSUER="+ownIssuer, "STUB_AUDIENCES="+gcpAudience,
		"STUB_CONFIG="+vaultMountConfig,
		// The words by which the three CLIs say that there is no such thing.
		"STUB_READ_ERROR=NoSuchEntity NOT_FOUND No value found at auth/jwt/config",
		"VAULT_ADDR="+vaultAddress, "VAULT_NAMESPACE=of-the-admin", "VAULT_AGENT_ADDR=http://127.0.0.1:8100", "VAULT_FORMAT=json")
	cmd.Env = append(cmd.Env, env...)
	output, runErr := cmd.CombinedOutput()
	t.Logf("exit: %v, output: %s", runErr, output)
	if runErr != nil {
		runErr = fmt.Errorf("%w: %s", runErr, output)
	}

	left, err := os.ReadDir(workDir)
	require.NoError(t, err)
	assert.Empty(t, left)

	entries, err := os.ReadDir(callsDir)
	require.NoError(t, err)
	calls := make([]cliCall, 0, len(entries))
	for _, entry := range entries {
		read := func(name string) string {
			data, err := os.ReadFile(filepath.Join(callsDir, entry.Name(), name))
			if !os.IsNotExist(err) {
				require.NoError(t, err)
			}
			return string(data)
		}
		calls = append(calls, cliCall{
			args:     strings.Split(strings.TrimSuffix(read("args"), "\x00"), "\x00"),
			stdin:    read("stdin"),
			keyFile:  read("key-file"),
			vaultEnv: read("vault-env"),
		})
	}
	return calls, runErr
}
