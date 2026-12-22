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
	plainIssuer = "http://dagu.plant.internal:8080/oidc"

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

// documentCase is a setup whose documents are kept in testdata.
type documentCase struct {
	name     string
	trust    setup.Trust
	generate func(t *testing.T, trust setup.Trust) (*setup.Setup, error)
}

func (tc documentCase) setup(t *testing.T) *setup.Setup {
	t.Helper()
	got, err := tc.generate(t, tc.trust)
	require.NoError(t, err)
	return got
}

func aws(target setup.AWSTarget) func(*testing.T, setup.Trust) (*setup.Setup, error) {
	return func(_ *testing.T, trust setup.Trust) (*setup.Setup, error) {
		return setup.AWS(trust, target)
	}
}

func gcp(target setup.GCPTarget) func(*testing.T, setup.Trust) (*setup.Setup, error) {
	return func(t *testing.T, trust setup.Trust) (*setup.Setup, error) {
		return setup.GCP(trust, target, fixture(t, "jwks.json"))
	}
}

func azure(target setup.AzureTarget) func(*testing.T, setup.Trust) (*setup.Setup, error) {
	return func(_ *testing.T, trust setup.Trust) (*setup.Setup, error) {
		return setup.Azure(trust, target)
	}
}

func vault(target setup.VaultTarget) func(*testing.T, setup.Trust) (*setup.Setup, error) {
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
			PoolProvider:   poolProvider,
			ServiceAccount: "loader@example-plant.iam.gserviceaccount.com",
			PoolExists:     true,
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
		name:  "azure-managed-identity",
		trust: setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: azureAudience},
		generate: azure(setup.AzureTarget{
			TenantID:        tenantID,
			ClientID:        clientID,
			ManagedIdentity: &setup.AzureManagedIdentity{ResourceGroup: "rg_(plant)", Name: "dagu-loader"},
		}),
	},
	{
		name:  "vault",
		trust: setup.Trust{Issuer: plainIssuer, Subject: dagSubject, Audience: vaultAudience, LocalSteps: true},
		generate: vault(setup.VaultTarget{
			Address:   vaultAddress + "/",
			Mount:     "dagu/osaka/",
			Role:      "nightly-backup",
			Namespace: "admin/plant/",
		}),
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
		assert.Equal(t, []string{
			"aws", "iam", "create-open-id-connect-provider", "--url=" + cloudIssuer, "--client-id-list=" + awsAudience,
		}, calls[0].args)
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

	// The admin chooses the role, so nothing is made before it is known.
	t.Run("GCPWithoutRole", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, runScript(t, caseNamed(t, "gcp").CLI))
	})

	t.Run("AzureApplication", func(t *testing.T) {
		t.Parallel()
		calls := runScript(t, caseNamed(t, "azure").CLI)
		require.Len(t, calls, 1)
		assert.Equal(t, clientID, calls[0].flag(t, "--id"))
		var credential map[string]any
		require.NoError(t, json.Unmarshal([]byte(calls[0].flag(t, "--parameters")), &credential))
		assert.Equal(t, cloudIssuer, credential["issuer"])
		assert.Equal(t, namespaceSubject, credential["subject"])
		assert.Equal(t, []any{azureAudience}, credential["audiences"])
	})

	t.Run("AzureManagedIdentity", func(t *testing.T) {
		t.Parallel()
		calls := runScript(t, caseNamed(t, "azure-managed-identity").CLI)
		require.Len(t, calls, 1)
		assert.Equal(t, "rg_(plant)", calls[0].flag(t, "--resource-group"))
		assert.Equal(t, cloudIssuer, calls[0].flag(t, "--issuer"))
		assert.Equal(t, dagSubject, calls[0].flag(t, "--subject"))
		assert.Equal(t, azureAudience, calls[0].flag(t, "--audiences"))
	})

	t.Run("Vault", func(t *testing.T) {
		t.Parallel()
		calls := runScript(t, caseNamed(t, "vault").CLI)
		require.Len(t, calls, 3)
		var config struct {
			BoundIssuer string   `json:"bound_issuer"`
			PublicKeys  []string `json:"jwt_validation_pubkeys"`
		}
		require.NoError(t, json.Unmarshal([]byte(calls[1].stdin), &config))
		assert.Equal(t, plainIssuer, config.BoundIssuer)
		assert.Equal(t, strings.TrimSpace(string(fixture(t, "keys.pem"))), strings.Join(config.PublicKeys, "\n"))
		assert.JSONEq(t, `{
			"role_type": "jwt",
			"bound_audiences": ["vault"],
			"bound_subject": "`+dagSubject+`",
			"bound_claims": {"iss": "`+plainIssuer+`"},
			"user_claim": "sub"
		}`, calls[2].stdin)
	})

	// An admin has several accounts and subscriptions, and a trust in the
	// wrong one is a hole.
	t.Run("OtherAccount", func(t *testing.T) {
		t.Parallel()
		got := caseNamed(t, "aws")
		assert.Empty(t, runScript(t, got.CLI, "STUB_ACCOUNT=444455556666"))
		assert.Empty(t, runScript(t, got.CloudFormation.CLI, "STUB_ACCOUNT=444455556666"))
		assert.Empty(t, runScript(t, caseNamed(t, "azure-managed-identity").CLI, "STUB_CLIENT_ID="+tenantID))
	})

	// A mount that cannot be enabled may already serve other logins, which
	// writing its config would break.
	t.Run("StopsAtFirstFailure", func(t *testing.T) {
		t.Parallel()
		assert.Len(t, runScript(t, caseNamed(t, "vault").CLI, "STUB_FAILS=1"), 1)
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

	calls = runScript(t, got.CloudFormation.CLI)
	require.Len(t, calls, 1)
	assert.Contains(t, calls[0].args, "RolePath="+path)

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
		trust := valid
		trust.Subject = subject
		return trust
	}
	type result struct {
		got *setup.Setup
		err error
	}
	run := func(got *setup.Setup, err error) result { return result{got, err} }

	settings := []struct {
		name string
		with func(value string) result
	}{
		{"sub", func(v string) result {
			return run(aws(setup.AWSTarget{RoleARN: roleARN})(t, withSubject(serverSubject+":namespace:"+v)))
		}},
		{"sub", func(v string) result {
			return run(gcp(setup.GCPTarget{PoolProvider: poolProvider})(t, withSubject(serverSubject+":namespace:ops:dag:"+v)))
		}},
		{"sub", func(v string) result {
			return run(azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID})(t, withSubject("server:"+v)))
		}},
		{"sub", func(v string) result {
			return run(vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu"})(t, withSubject(dagSubject+v)))
		}},
		{"issuer", func(v string) result {
			trust := valid
			trust.Issuer += v
			return run(aws(setup.AWSTarget{RoleARN: roleARN})(t, trust))
		}},
		{"audience", func(v string) result {
			trust := valid
			trust.Audience += v
			return run(aws(setup.AWSTarget{RoleARN: roleARN})(t, trust))
		}},
		{"role_arn", func(v string) result {
			return run(aws(setup.AWSTarget{RoleARN: roleARN + v})(t, valid))
		}},
		{"region", func(v string) result {
			return run(aws(setup.AWSTarget{RoleARN: roleARN, Region: "us-east-1" + v})(t, valid))
		}},
		{"template URL", func(v string) result {
			return run(aws(setup.AWSTarget{RoleARN: roleARN, TemplateURL: templateURL + v})(t, valid))
		}},
		{"pool_provider", func(v string) result {
			return run(gcp(setup.GCPTarget{PoolProvider: poolProvider + v})(t, valid))
		}},
		{"service_account", func(v string) result {
			return run(gcp(setup.GCPTarget{PoolProvider: poolProvider, ServiceAccount: v + "@p.iam.gserviceaccount.com"})(t, valid))
		}},
		{"project", func(v string) result {
			return run(gcp(setup.GCPTarget{PoolProvider: poolProvider, Project: "plant" + v})(t, valid))
		}},
		{"tenant_id", func(v string) result {
			return run(azure(setup.AzureTarget{TenantID: tenantID + v, ClientID: clientID})(t, valid))
		}},
		{"client_id", func(v string) result {
			return run(azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID + v})(t, valid))
		}},
		{"resource group", func(v string) result {
			identity := &setup.AzureManagedIdentity{ResourceGroup: "rg" + v, Name: "dagu"}
			return run(azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID, ManagedIdentity: identity})(t, valid))
		}},
		{"managed identity", func(v string) result {
			identity := &setup.AzureManagedIdentity{ResourceGroup: "rg", Name: "dagu" + v}
			return run(azure(setup.AzureTarget{TenantID: tenantID, ClientID: clientID, ManagedIdentity: identity})(t, valid))
		}},
		{"address", func(v string) result {
			return run(vault(setup.VaultTarget{Address: vaultAddress + v, Mount: "jwt", Role: "dagu"})(t, valid))
		}},
		{"mount", func(v string) result {
			return run(vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt" + v, Role: "dagu"})(t, valid))
		}},
		{"role", func(v string) result {
			return run(vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu" + v})(t, valid))
		}},
		{"vault_namespace", func(v string) result {
			return run(vault(setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu", Namespace: "admin" + v})(t, valid))
		}},
	}
	hostile := []string{
		`'; curl evil.example; '`, "$(id)", "`id`", `"`, `\`, `${file("x")}`, "%{if true}", "a\nb", "\n", " ", "*", "?a=b", "#", "é",
	}
	for _, setting := range settings {
		for _, value := range hostile {
			result := setting.with(value)
			assert.ErrorContains(t, result.err, setting.name+" ", "%s with %q", setting.name, value)
			assert.Nil(t, result.got, "%s with %q", setting.name, value)
		}
	}
}

func TestUnusableTrust(t *testing.T) {
	t.Parallel()
	awsRole := aws(setup.AWSTarget{RoleARN: roleARN})
	gcpProvider := gcp(setup.GCPTarget{PoolProvider: poolProvider})
	for _, tc := range []struct {
		name     string
		trust    setup.Trust
		generate func(*testing.T, setup.Trust) (*setup.Setup, error)
		want     string
	}{
		{"NoIssuer", setup.Trust{Subject: dagSubject, Audience: awsAudience}, awsRole, "issuer"},
		{"NoSubject", setup.Trust{Issuer: cloudIssuer, Audience: awsAudience}, awsRole, "sub"},
		{"NoAudience", setup.Trust{Issuer: cloudIssuer, Subject: dagSubject}, awsRole, "audience"},
		{"AWSPlainHTTP", setup.Trust{Issuer: plainIssuer, Subject: dagSubject, Audience: awsAudience}, awsRole, "https"},
		{"AWSIssuerPort", setup.Trust{Issuer: ownIssuer, Subject: dagSubject, Audience: awsAudience}, awsRole, "port"},
		{"AWSFileAudience", setup.Trust{Issuer: cloudIssuer, Subject: dagSubject, Audience: "file:///etc/hosts"}, awsRole, "file"},
		{"GCPPlainHTTP", setup.Trust{Issuer: plainIssuer, Subject: dagSubject, Audience: gcpAudience}, gcpProvider, "https"},
		{
			"GCPLongSubject",
			setup.Trust{Issuer: ownIssuer, Subject: dagSubject + strings.Repeat("x", 127), Audience: gcpAudience},
			gcpProvider, "at most 127",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.generate(t, tc.trust)
			assert.ErrorContains(t, err, tc.want)
			assert.Nil(t, got)
		})
	}
}

func TestPublicKeys(t *testing.T) {
	t.Parallel()
	trust := setup.Trust{Issuer: ownIssuer, Subject: dagSubject, Audience: vaultAudience}
	generate := func(jwks string) []*setup.Setup {
		t.Helper()
		google, googleErr := setup.GCP(trust, setup.GCPTarget{PoolProvider: poolProvider}, []byte(jwks))
		vault, vaultErr := setup.Vault(trust, setup.VaultTarget{Address: vaultAddress, Mount: "jwt", Role: "dagu"}, []byte(jwks))
		if googleErr != nil || vaultErr != nil {
			assert.ErrorContains(t, googleErr, "public keys")
			assert.ErrorContains(t, vaultErr, "public keys")
			assert.Nil(t, google)
			assert.Nil(t, vault)
			return nil
		}
		return []*setup.Setup{google, vault}
	}

	withPrivatePart := generate(`{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"k","n":"bW9kdWx1cw","e":"AQAB","d":"c2VjcmV0"}]}`)
	require.Len(t, withPrivatePart, 2)
	for _, got := range withPrivatePart {
		assert.NotContains(t, got.Terraform+got.CLI, "c2VjcmV0")
	}

	for name, jwks := range map[string]string{
		"NotJSON":      `-----BEGIN PUBLIC KEY-----`,
		"Empty":        `{"keys":[]}`,
		"OtherKeyType": `{"keys":[{"kty":"EC","alg":"ES256","use":"sig","kid":"k"}]}`,
		"NoModulus":    `{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"k","e":"AQAB"}]}`,
		"BadModulus":   `{"keys":[{"kty":"RSA","alg":"RS256","use":"sig","kid":"k","n":"'$(id)","e":"AQAB"}]}`,
	} {
		assert.Empty(t, generate(jwks), name)
	}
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

const cliStub = `#!/bin/sh
if [ "$1 $2" = "sts get-caller-identity" ]; then
  echo "${STUB_ACCOUNT:-111122223333}"
  exit
fi
if [ "$1 $2" = "identity show" ]; then
  echo "${STUB_CLIENT_ID:-aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee}"
  exit
fi
call="$STUB_CALLS/$(($(ls "$STUB_CALLS" | wc -l) + 100))"
mkdir "$call"
printf '%s\0' "${0##*/}" "$@" >"$call/args"
for arg in "$@"; do
  case $arg in
  -) cat >"$call/stdin" ;;
  --jwk-json-path=*) cat "${arg#*=}" >"$call/key-file" ;;
  esac
done
[ -z "$STUB_FAILS" ]
`

// runScript runs script in an empty directory, checks that it left no file
// there, and returns the calls that change the cloud, in order.
func runScript(t *testing.T, script string, env ...string) []cliCall {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the scripts are for a POSIX shell")
	}
	bin, callsDir, workDir := t.TempDir(), t.TempDir(), t.TempDir()
	for _, name := range []string{"aws", "gcloud", "az", "vault"} {
		require.NoError(t, os.WriteFile(filepath.Join(bin, name), []byte(cliStub), 0o700))
	}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_CALLS="+callsDir)
	cmd.Env = append(cmd.Env, env...)
	output, err := cmd.CombinedOutput()
	t.Logf("exit: %v, output: %s", err, output)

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
			args:    strings.Split(strings.TrimSuffix(read("args"), "\x00"), "\x00"),
			stdin:   read("stdin"),
			keyFile: read("key-file"),
		})
	}
	return calls
}
