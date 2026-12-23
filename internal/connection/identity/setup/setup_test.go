// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package setup_test

import (
	"encoding/json"
	"flag"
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

	templateURL = "https://example-bucket.s3.us-east-1.amazonaws.com/v0.0.0/dagu-identity-aws.yaml"
)

// generator renders the setup of a trust for one target.
type generator func(*testing.T, setup.Trust) (*setup.Setup, error)

// documentCase is a setup whose documents are kept in testdata.
type documentCase struct {
	name     string
	trust    setup.Trust
	generate generator
}

func (tc documentCase) setup(t *testing.T) *setup.Setup {
	t.Helper()
	got, err := tc.generate(t, tc.trust)
	require.NoError(t, err)
	return got
}

func aws(target setup.AWSTarget) generator {
	return func(_ *testing.T, trust setup.Trust) (*setup.Setup, error) {
		return setup.AWS(trust, target)
	}
}

func gcp(target setup.GCPTarget) generator {
	return func(t *testing.T, trust setup.Trust) (*setup.Setup, error) {
		return setup.GCP(trust, target, fixture(t, "jwks.json"))
	}
}

func azure(target setup.AzureTarget) generator {
	return func(_ *testing.T, trust setup.Trust) (*setup.Setup, error) {
		return setup.Azure(trust, target)
	}
}

func managedIdentity(group, name string) setup.AzureTarget {
	identity := &setup.AzureManagedIdentity{ResourceGroup: group, Name: name}
	return setup.AzureTarget{TenantID: tenantID, ClientID: clientID, ManagedIdentity: identity}
}

func vault(target setup.VaultTarget) generator {
	return func(t *testing.T, trust setup.Trust) (*setup.Setup, error) {
		return setup.Vault(trust, target, fixture(t, "jwks.json"))
	}
}

var documentCases = []documentCase{
	{
		name:     "aws",
		trust:    setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: awsAudience, LocalSteps: true},
		generate: aws(setup.AWSTarget{RoleARN: roleARN, Region: "ap-northeast-1", TemplateURL: templateURL}),
	},
	{
		name:     "aws-existing-provider",
		trust:    setup.Trust{Issuer: cloudIssuer, Subject: serverSubject, Audience: awsAudience, ProviderExists: true},
		generate: aws(setup.AWSTarget{RoleARN: "arn:aws:iam::111122223333:role/ci/dagu,backup+1@x"}),
	},
	{
		name:     "gcp",
		trust:    setup.Trust{Issuer: ownIssuer, Subject: namespaceSubject, Audience: gcpAudience, LocalSteps: true},
		generate: gcp(setup.GCPTarget{PoolProvider: poolProvider, Project: "example-plant"}),
	},
	{
		name:  "gcp-service-account",
		trust: setup.Trust{Issuer: ownIssuer, Subject: namespaceSubject, Audience: gcpAudience},
		generate: gcp(setup.GCPTarget{
			PoolProvider: poolProvider, ServiceAccount: "loader@example-plant.iam.gserviceaccount.com", PoolExists: true,
		}),
	},
	{
		name:     "gcp-existing-provider",
		trust:    setup.Trust{Issuer: ownIssuer, Subject: namespaceSubject, Audience: gcpAudience, ProviderExists: true},
		generate: gcp(setup.GCPTarget{PoolProvider: poolProvider}),
	},
	{
		name:     "azure",
		trust:    setup.Trust{Issuer: cloudIssuer, Subject: namespaceSubject, Audience: azureAudience, LocalSteps: true},
		generate: azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID}),
	},
	{
		name:     "azure-managed-identity",
		trust:    setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: azureAudience},
		generate: azure(managedIdentity("rg_(plant)", "dagu-loader")),
	},
	{
		name:     "vault",
		trust:    setup.Trust{Issuer: ownIssuer, Subject: dagSubject, Audience: vaultAudience, LocalSteps: true},
		generate: vault(setup.VaultTarget{Address: vaultAddress + "/", Mount: "dagu/osaka/", Role: "nightly-backup", Namespace: "admin/plant/"}),
	},
	{
		name:     "vault-existing-mount",
		trust:    setup.Trust{Issuer: ownIssuer, Subject: serverSubject, Audience: vaultAudience, ProviderExists: true},
		generate: vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu"}),
	},
}

// caseNamed returns the setup of the case with the name.
func caseNamed(t *testing.T, name string) *setup.Setup {
	t.Helper()
	for _, tc := range documentCases {
		if tc.name == name {
			return tc.setup(t)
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
			got := tc.setup(t)
			documents := map[string]string{tc.name + ".tf": got.Terraform, tc.name + ".sh": got.CLI}
			if got.CloudFormation != nil {
				documents[tc.name+".cloudformation.sh"] = got.CloudFormation.CLI
			}
			for name, document := range documents {
				assertGolden(t, name, document)
				// Each form is applied alone, so each pins all three claims.
				assert.Contains(t, document, strings.TrimPrefix(tc.trust.Issuer, "https://"), name)
				assert.Contains(t, document, tc.trust.Subject, name)
				assert.Contains(t, document, tc.trust.Audience, name)
				assertPasteableComments(t, name, document)
				assert.Equal(t, tc.trust.LocalSteps, strings.Contains(commentText(document), setup.TrustBoundary), name)
			}
		})
	}
}

// Each script runs in a real shell with stand-ins for the clouds' CLIs, which
// record what they are given.
func TestCLICalls(t *testing.T) {
	t.Parallel()

	t.Run("AWS", func(t *testing.T) {
		t.Parallel()
		calls := runScript(t, caseNamed(t, "aws").CLI)
		require.Len(t, calls, 2)
		// The AWS CLI fetches the value of a flag that is a URL, which an
		// audience can be. It takes the JSON as it is.
		require.Equal(t, []string{"aws", "iam", "create-open-id-connect-provider", "--cli-input-json"}, calls[0].args[:4])
		assert.JSONEq(t, `{"Url": "`+cloudIssuer+`", "ClientIDList": ["`+awsAudience+`"]}`, calls[0].args[4])
		assert.JSONEq(t, `{
			"Version": "2012-10-17",
			"Statement": [{
				"Effect": "Allow",
				"Principal": {"Federated": "arn:aws:iam::111122223333:oidc-provider/console.dagu.sh/oidc/servers/`+serverID+`"},
				"Action": "sts:AssumeRoleWithWebIdentity",
				"Condition": {"StringEquals": {
					"console.dagu.sh/oidc/servers/`+serverID+`:aud": "sts.amazonaws.com",
					"console.dagu.sh/oidc/servers/`+serverID+`:sub": "`+dagSubject+`"
				}}
			}]
		}`, calls[1].flag(t, "--assume-role-policy-document"))
	})

	t.Run("GCP", func(t *testing.T) {
		t.Parallel()
		calls := runScript(t, caseNamed(t, "gcp").CLI, "DAGU_ROLE=roles/bigquery.dataEditor")
		require.Len(t, calls, 3)
		// The pool's providers share one space of subjects. Without the
		// server in the condition, another server could sign for this one.
		assert.Equal(t, `assertion.sub == "`+serverSubject+`" || assertion.sub.startsWith("`+serverSubject+`:")`,
			calls[1].flag(t, "--attribute-condition"))
		assert.JSONEq(t, string(fixture(t, "jwks.json")), calls[1].keyFile)
		assert.NoFileExists(t, calls[1].flag(t, "--jwk-json-path"))
		assert.Equal(t, "roles/bigquery.dataEditor", calls[2].flag(t, "--role"))
		assert.Equal(t, "principal://iam.googleapis.com/"+pool+"/subject/"+namespaceSubject, calls[2].flag(t, "--member"))
	})

	t.Run("Azure", func(t *testing.T) {
		t.Parallel()
		calls := append(runScript(t, caseNamed(t, "azure").CLI), runScript(t, caseNamed(t, "azure-managed-identity").CLI)...)
		require.Len(t, calls, 2)
		assert.Equal(t, clientID, calls[0].flag(t, "--id"))
		assert.JSONEq(t, `{"name": "dagu-namespace-plant-334a2ecd", "issuer": "`+cloudIssuer+`", "subject": "`+namespaceSubject+`",
			"audiences": ["`+azureAudience+`"]}`, calls[0].flag(t, "--parameters"))
		assert.Subset(t, calls[1].args, []string{"--identity-name=dagu-loader", "--resource-group=rg_(plant)",
			"--issuer=" + cloudIssuer, "--subject=" + dagSubject, "--audiences=" + azureAudience})
	})

	t.Run("Vault", func(t *testing.T) {
		t.Parallel()
		calls := runScript(t, caseNamed(t, "vault").CLI, "VAULT_ADDR="+vaultAddress+"/")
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
			"bound_audiences": ["vault"],
			"bound_subject": "`+dagSubject+`",
			"bound_claims": {"iss": "`+ownIssuer+`"},
			"user_claim": "sub"
		}`, calls[2].stdin)
	})

	t.Run("Refused", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, failingScript(t, caseNamed(t, "gcp").CLI), "the admin has not chosen the role")
		// A trust in the wrong account or subscription is a hole.
		assert.Empty(t, failingScript(t, caseNamed(t, "aws").CLI, "STUB_ACCOUNT=444455556666"))
		assert.Empty(t, failingScript(t, caseNamed(t, "aws").CloudFormation.CLI, "STUB_ACCOUNT=444455556666"))
		assert.Empty(t, failingScript(t, caseNamed(t, "azure-managed-identity").CLI, "STUB_CLIENT_ID="+tenantID))
		// The CLI would send the admin's token to a Vault that the DAG names.
		assert.Empty(t, failingScript(t, caseNamed(t, "vault").CLI, "VAULT_ADDR=https://vault.example.org"))
		// A mount that cannot be enabled may already serve other logins.
		assert.Len(t, failingScript(t, caseNamed(t, "vault").CLI, "STUB_FAILS=1"), 1)
	})

	// The CLI updates a whole provider, which may serve another login.
	t.Run("GCPExistingProvider", func(t *testing.T) {
		t.Parallel()
		script := caseNamed(t, "gcp-existing-provider").CLI
		role := []string{"DAGU_PROJECT=example-plant", "DAGU_ROLE=roles/viewer"}
		assert.Empty(t, failingScript(t, script, append(role, "STUB_ISSUER=https://token.actions.example.com")...))
		for existing, want := range map[string]string{
			gcpAudience:                     gcpAudience,
			"https://other.example":         "https://other.example," + gcpAudience,
			gcpAudience + "/other,and-more": gcpAudience + "/other,and-more," + gcpAudience,
			// Google takes the provider's name while the list is empty.
			"": "//iam.googleapis.com/" + poolProvider + "," + gcpAudience,
		} {
			calls := runScript(t, script, append(role, "STUB_AUDIENCES="+existing)...)
			require.Len(t, calls, 2)
			assert.Equal(t, want, calls[0].flag(t, "--allowed-audiences"))
		}
	})

	// Vault merges a write into a role, which would hand its policies to
	// another DAG, and replaces the configuration of a mount.
	t.Run("VaultExistingMount", func(t *testing.T) {
		t.Parallel()
		script := caseNamed(t, "vault-existing-mount").CLI
		calls := runScript(t, script)
		require.Len(t, calls, 2, "new role")
		assert.Equal(t, vaultAddress+"   ", calls[0].vaultEnv, "the DAG logs in without a namespace")
		// The admin may have narrowed the role with claims of their own.
		role := func(audience, claims string) []string {
			return []string{"STUB_READ_ERROR=", "STUB_SUBJECT=" + serverSubject, "STUB_AUDIENCES=[" + audience + "]", "STUB_CLAIMS=map[" + claims + "]"}
		}
		for _, claims := range []string{"iss:" + ownIssuer, "iss:" + ownIssuer + " root_dag:etl", "dag:etl iss:" + ownIssuer} {
			calls = runScript(t, script, role(vaultAudience, claims)...)
			require.Len(t, calls, 1, "role of this trust with %s", claims)
			assert.Contains(t, calls[0].args, "auth/jwt/config")
		}
		assert.Empty(t, failingScript(t, script, role("other", "iss:"+ownIssuer)...), "role of another audience")
		// Every login would fail with a role that pins the server's old issuer.
		for _, claims := range []string{"iss:https://old.example.com", "iss:" + ownIssuer + "/old", "root_dag:etl"} {
			assert.Empty(t, failingScript(t, script, role(vaultAudience, claims)...), "role with %s", claims)
		}
		assert.Empty(t, failingScript(t, script, "STUB_READ_ERROR=", "STUB_SUBJECT="+dagSubject), "role of another sub")
		assert.Empty(t, failingScript(t, script, "STUB_READ_ERROR=", "STUB_SUBJECT="), "role of any sub")
		assert.Empty(t, failingScript(t, script, "STUB_READ_ERROR=permission denied"), "role that cannot be read")
		assert.Empty(t, failingScript(t, script, "STUB_ISSUER=https://gitlab.example.com"), "mount of another issuer")
	})
}

// IAM allows any printable character in the path of a role, so a valid ARN
// can hold what a shell, HCL, and a URL each read as syntax.
func TestRolePathStaysData(t *testing.T) {
	t.Parallel()
	const path = `/'$(touch${IFS}pwned)'"` + "`id`" + `;&|#%{if}${file("x")}\n&param_Subject=*/`
	got, err := setup.AWS(
		setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: awsAudience},
		setup.AWSTarget{RoleARN: "arn:aws:iam::111122223333:role" + path + "backup", TemplateURL: templateURL},
	)
	require.NoError(t, err)

	calls := runScript(t, got.CLI)
	require.Len(t, calls, 2)
	assert.Equal(t, path, calls[1].flag(t, "--path"))
	assert.Equal(t, "backup", calls[1].flag(t, "--role-name"))

	created := createdStack(t, got.CloudFormation, runScript(t, got.CloudFormation.CLI))
	assert.Equal(t, path, created.parameters["RolePath"])

	assert.Contains(t, got.Terraform,
		`  path = "/'$(touch$${IFS}pwned)'\"`+"`id`"+`;&|#%%{if}$${file(\"x\")}\\n&param_Subject=*/"`+"\n")

	parameters := linkParameters(t, got.CloudFormation.QuickCreateLink)
	assert.Equal(t, []string{path}, parameters["param_RolePath"])
	assert.Equal(t, []string{dagSubject}, parameters["param_Subject"])
}

// A name that Dagu never puts in a sub, and a setting that the cloud never
// takes, yield an error that names it, and no document.
func TestHostileSettings(t *testing.T) {
	t.Parallel()
	valid := setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: awsAudience}
	withSubject := func(subject string) setup.Trust {
		return setup.Trust{Issuer: cloudIssuer, Subject: subject, Audience: awsAudience}
	}
	awsRole := aws(setup.AWSTarget{RoleARN: roleARN})
	for _, v := range []string{
		`'; curl evil.example; '`, "$(id)", "`id`", `"`, `\`, `${file("x")}`, "%{if true}", "a\nb", "\n", " ", "*", "?a=b", "#", "é",
	} {
		for _, tc := range []struct {
			setting  string
			trust    setup.Trust
			generate generator
		}{
			{"sub", withSubject("server:" + v), awsRole},
			{"sub", withSubject(serverSubject + ":namespace:" + v), awsRole},
			{"sub", withSubject(serverSubject + ":namespace:ops:dag:" + v), awsRole},
			{"sub", withSubject(dagSubject + v), awsRole},
			{"audience", setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: awsAudience + v}, awsRole},
			{"role_arn", valid, aws(setup.AWSTarget{RoleARN: roleARN + v})},
			{"region", valid, aws(setup.AWSTarget{RoleARN: roleARN, Region: "us-east-1" + v})},
			{"template URL", valid, aws(setup.AWSTarget{RoleARN: roleARN, TemplateURL: templateURL + v})},
			{"pool_provider", valid, gcp(setup.GCPTarget{PoolProvider: poolProvider + v})},
			{"service_account", valid, gcp(setup.GCPTarget{PoolProvider: poolProvider, ServiceAccount: v + "@p.iam.gserviceaccount.com"})},
			{"project", valid, gcp(setup.GCPTarget{PoolProvider: poolProvider, Project: "plant" + v})},
			{"tenant_id", valid, azure(setup.AzureTarget{TenantID: tenantID + v, ClientID: clientID})},
			{"client_id", valid, azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID + v})},
			{"resource group", valid, azure(managedIdentity("rg"+v, "dagu"))},
			{"managed identity", valid, azure(managedIdentity("rg", "dagu"+v))},
			{"address", valid, vault(setup.VaultTarget{Address: vaultAddress + v, Mount: "jwt", Role: "dagu"})},
			{"mount", valid, vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt" + v, Role: "dagu"})},
			{"role", valid, vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu" + v})},
			{"vault_namespace", valid, vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu", Namespace: "admin" + v})},
		} {
			got, err := tc.generate(t, tc.trust)
			assert.ErrorContains(t, err, tc.setting+" ", "%s with %q", tc.setting, v)
			assert.Nil(t, got, "%s with %q", tc.setting, v)
		}
	}
}

// An issuer may hold every character of a URI's host and path, and a shell
// reads some of them as syntax.
func TestIssuerStaysData(t *testing.T) {
	t.Parallel()
	for name, generate := range map[string]generator{
		"AWS":   aws(setup.AWSTarget{RoleARN: roleARN}),
		"GCP":   gcp(setup.GCPTarget{PoolProvider: poolProvider, ServiceAccount: "a@p.iam.gserviceaccount.com"}),
		"Azure": azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID}),
		"Vault": vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu"}),
	} {
		got, err := generate(t, setup.Trust{Issuer: oddIssuer, Subject: dagSubject, Audience: awsAudience})
		require.NoError(t, err, name)
		var sent strings.Builder
		for _, call := range runScript(t, got.CLI) {
			sent.WriteString(strings.Join(call.args, "\n") + call.stdin)
		}
		assert.Contains(t, sent.String(), oddIssuer, name)
		assert.Contains(t, got.Terraform, `"`+oddIssuer+`"`, name)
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
		got, err := vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu"})(
			t, setup.Trust{Issuer: issuer, Subject: dagSubject, Audience: vaultAudience})
		assert.ErrorContains(t, err, "issuer ", "%q", issuer)
		assert.Nil(t, got, "%q", issuer)
	}
}

// The Vault CLI resolves .. in a path, so a mount could name any other path of
// Vault.
func TestVaultPathsStayInPlace(t *testing.T) {
	t.Parallel()
	generate := func(mount, namespace string) error {
		_, err := setup.Vault(setup.Trust{Issuer: ownIssuer, Subject: dagSubject, Audience: vaultAudience},
			setup.VaultTarget{Address: vaultAddress, Mount: mount, Role: "dagu", Namespace: namespace}, fixture(t, "jwks.json"))
		return err
	}
	for _, path := range []string{"..", ".", "jwt/../../sys/policies/acl", "../sys", "jwt/./x", "jwt/.."} {
		assert.ErrorContains(t, generate(path, ""), "mount ", path)
		assert.ErrorContains(t, generate("jwt", path), "vault_namespace ", path)
	}
	assert.NoError(t, generate("jwt.v1/..x", "a.b"))
}

// An admin keeps the setups of several DAGs in one directory, where two blocks
// of one name are an error.
func TestTerraformNames(t *testing.T) {
	t.Parallel()
	// blocks returns the heads of the blocks of a DAG's setup.
	blocks := func(subject string, generate generator) []string {
		got, err := generate(t, setup.Trust{Issuer: cloudIssuer, Subject: subject, Audience: awsAudience})
		require.NoError(t, err)
		return regexp.MustCompile(`(?m)^(?:resource|data|variable) .*\{$`).FindAllString(got.Terraform, -1)
	}
	awsRole := func(name string) generator { return aws(setup.AWSTarget{RoleARN: roleARN + name}) }
	vaultRole := func(name string) generator {
		return vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: name})
	}
	gcpProject := gcp(setup.GCPTarget{PoolProvider: poolProvider})
	azureApplication := azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID})
	const otherSubject = dagSubject + "-2"
	for name, pair := range map[string][2][]string{
		"AWS":   {blocks(dagSubject, awsRole("")), blocks(otherSubject, awsRole("-2"))},
		"GCP":   {blocks(dagSubject, gcpProject), blocks(otherSubject, gcpProject)},
		"Azure": {blocks(dagSubject, azureApplication), blocks(otherSubject, azureApplication)},
		"Vault": {blocks(dagSubject, vaultRole("a.b")), blocks(otherSubject, vaultRole("a-b"))},
	} {
		require.NotEmpty(t, pair[0], name)
		for _, block := range pair[0] {
			assert.NotContains(t, pair[1], block, name)
		}
	}
	// Terraform would take over the role of the first setup without a word, so
	// two setups of one role do collide.
	assert.Equal(t, blocks(dagSubject, vaultRole("a")), blocks(otherSubject, vaultRole("a")))
}

func TestUnusableTrust(t *testing.T) {
	t.Parallel()
	awsRole := aws(setup.AWSTarget{RoleARN: roleARN})
	gcpProvider := gcp(setup.GCPTarget{PoolProvider: poolProvider})
	azureApplication := azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID})
	long := strings.Repeat("x", 600)
	for _, tc := range []struct {
		name                      string
		issuer, subject, audience string
		generate                  generator
		want                      string
	}{
		{"NoSubject", cloudIssuer, "", awsAudience, awsRole, "sub"},
		{"NoAudience", cloudIssuer, dagSubject, "", awsRole, "audience"},
		{"AWSIssuerPort", ownIssuer, dagSubject, awsAudience, awsRole, "port"},
		{"AWSIssuerEmptyPort", "https://dagu.example.com:", dagSubject, awsAudience, awsRole, "port"},
		{"AWSIssuerIPv6", "https://[2001:db8::1]/oidc", dagSubject, awsAudience, awsRole, "IPv6"},
		{"AWSIssuerWildcard", cloudIssuer + "/*", dagSubject, awsAudience, awsRole, "wildcard"},
		{"GCPLongSubject", ownIssuer, dagSubject + long, gcpAudience, gcpProvider, "at most 127"},
		{"GCPReservedID", ownIssuer, dagSubject, gcpAudience, gcp(setup.GCPTarget{PoolProvider: pool + "/providers/gcp-x"}), "gcp-"},
		{"VaultHTTPAddress", ownIssuer, dagSubject, vaultAudience, vault(setup.VaultTarget{Address: "http://127.0.0.1:8200"}), "address"},
		{"AzureLongIssuer", cloudIssuer + long, dagSubject, azureAudience, azureApplication, "issuer has"},
		{"AzureLongSubject", cloudIssuer, dagSubject + long, azureAudience, azureApplication, "sub has"},
		{"AzureLongAudience", cloudIssuer, dagSubject, azureAudience + long, azureApplication, "audience has"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.generate(t, setup.Trust{Issuer: tc.issuer, Subject: tc.subject, Audience: tc.audience})
			assert.ErrorContains(t, err, tc.want)
			assert.Nil(t, got)
		})
	}
}

func TestPublicKeys(t *testing.T) {
	t.Parallel()
	trust := setup.Trust{Issuer: ownIssuer, Subject: dagSubject, Audience: vaultAudience}
	generate := func(jwks string) map[string]generated {
		google, googleErr := setup.GCP(trust, setup.GCPTarget{PoolProvider: poolProvider}, []byte(jwks))
		vault, vaultErr := setup.Vault(trust, setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu"}, []byte(jwks))
		return map[string]generated{"GCP": {google, googleErr}, "Vault": {vault, vaultErr}}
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
	commentLine   = regexp.MustCompile(`(?m)^#.*$`)
	pasteableLine = regexp.MustCompile(`^#[A-Za-z0-9 .,:/_-]*$`)
)

// assertPasteableComments checks that no comment holds a character that a
// shell reads. An interactive zsh runs a pasted comment as a command, and a
// quote in it would take in the commands that follow.
func assertPasteableComments(t *testing.T, name, document string) {
	t.Helper()
	for _, line := range commentLine.FindAllString(document, -1) {
		assert.Regexp(t, pasteableLine, line, name)
	}
}

// commentText returns the comments of a document without their line breaks.
func commentText(document string) string {
	lines := commentLine.FindAllString(document, -1)
	return strings.Join(strings.Fields(strings.ReplaceAll(strings.Join(lines, "\n"), "#", "")), " ")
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

const cliStub = `#!/bin/sh
case "$*" in
"sts get-caller-identity "*) echo "$STUB_ACCOUNT"; exit ;;
"identity show "*) echo "$STUB_CLIENT_ID"; exit ;;
*" describe "*oidc.issuerUri*) echo "$STUB_ISSUER"; exit ;;
*" describe "*oidc.allowedAudiences*) echo "$STUB_AUDIENCES"; exit ;;
"read -field=bound_issuer "*) printf %s "$STUB_ISSUER"; exit ;;
"read -field=bound_audiences "*) printf %s "$STUB_AUDIENCES"; exit ;;
"read -field=bound_claims "*) printf %s "$STUB_CLAIMS"; exit ;;
"read -field=bound_subject "*)
  [ -z "$STUB_READ_ERROR" ] || { echo "$STUB_READ_ERROR" >&2; exit 2; }
  printf %s "$STUB_SUBJECT"
  exit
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
[ -z "$STUB_FAILS" ]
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
// there but a CloudFormation template, and returns the calls that change the
// cloud, in order. env can change the STUB variables, which are what the
// stand-ins say of the cloud's state.
func execScript(t *testing.T, script string, env ...string) ([]cliCall, error) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts are for a POSIX shell")
	}
	callsDir, workDir := t.TempDir(), t.TempDir()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "PATH="+stubBin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_CALLS="+callsDir,
		"STUB_ACCOUNT=111122223333", "STUB_CLIENT_ID="+clientID, "STUB_ISSUER="+ownIssuer,
		"STUB_AUDIENCES="+gcpAudience, "STUB_READ_ERROR=No value found at auth/jwt/role/dagu",
		"VAULT_ADDR="+vaultAddress, "VAULT_NAMESPACE=of-the-admin", "VAULT_AGENT_ADDR=http://127.0.0.1:8100", "VAULT_FORMAT=json")
	cmd.Env = append(cmd.Env, env...)
	output, runErr := cmd.CombinedOutput()
	t.Logf("exit: %v, output: %s", runErr, output)

	left, err := os.ReadDir(workDir)
	require.NoError(t, err)
	for _, entry := range left {
		assert.Equal(t, setup.TemplateFile, entry.Name())
	}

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
