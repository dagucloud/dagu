// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

// writeDAG writes a DAG with labels, and with the fields that more adds, at rel
// in the server's DAG directory.
func (s *issuerServer) writeDAG(t *testing.T, rel, labels, more string) {
	t.Helper()
	home, ok := strings.CutPrefix(s.env[0], "DAGU_HOME=")
	require.True(t, ok)
	path := filepath.Join(home, "dags", rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("labels: ["+labels+"]\n"+more+"steps:\n  - run: echo ok\n"), 0o600))
}

// Spec 116 "Setup": the setup needs no server, pins no issuer, and names the
// issuer that export writes and the sub that Vault then gets in a token.
func TestSetup(t *testing.T) {
	t.Parallel()
	s, v, dir := newIssuerServer(t), newVault(t), t.TempDir()
	s.env = append(s.env, "DAGU_IDENTITY_ISSUER="+staticIssuer)
	s.writeDAG(t, "etl/daily.yaml", "workspace=ops", "")
	s.writeDAG(t, "weekly.yml", "workspace=ops", "")
	target := []string{"vault", "--address", v.url, "--ca-cert", v.caCert, "--role", "etl", "--audience", "vault"}
	setUp := func(args ...string) *harness.Result {
		result := s.identity(append(append([]string{"setup"}, target...), args...)...)
		result.ExpectExitCode(0)
		return result
	}

	daily := setUp("--dag", "etl/daily")
	daily.ExpectStderrContains("is not pinned yet", "dagu identity issuer set "+staticIssuer, v.url)
	assert.True(t, strings.HasSuffix(subjectIn(t, daily.Stderr()), ":namespace:ops:dag:etl/daily"), daily.Stderr())
	expectStdout(t, daily, "==> Terraform", "==> CLI", subjectIn(t, daily.Stderr()), staticIssuer, "BEGIN PUBLIC KEY",
		"DAG authors can mint a token")
	assert.NotContains(t, daily.Stdout(), "PRIVATE")
	weekly := setUp("--dag", "weekly.yml", "--format", "cli")
	assert.True(t, strings.HasSuffix(subjectIn(t, weekly.Stderr()), ":namespace:ops:dag:weekly.yml"), weekly.Stderr())
	assert.NotContains(t, weekly.Stdout(), "==>")

	s.identity("export", "--out", dir).ExpectExitCode(0)
	assert.Equal(t, staticIssuer, exportedIssuer(t, dir))
	namespace := setUp("--scope", "namespace", "--workspace", "ops")
	namespace.ExpectStderrContains("is not pinned yet")
	v.accept(subjectIn(t, namespace.Stderr()))
	s.identity(append(append([]string{"test"}, target...), "--scope", "namespace", "--workspace", "ops")...).ExpectExitCode(0)
	assert.NotContains(t, setUp("--dag", "etl/daily").Stderr(), "is not pinned yet")

	refused := s.identity(append([]string{"setup"}, target...)...)
	refused.ExpectNonZeroExitCode()
	refused.ExpectStderrContains("add --dag <name>, or --scope namespace")
}

// Spec 116 "Setup": a Vault that trusts the issuer and the sub of a DAG's setup
// lets a run of that DAG read its secret, and no run of another DAG. The setup
// takes the audience from the DAG.
func TestSetupMatchesRun(t *testing.T) {
	t.Parallel()
	s, v := newIssuerServer(t), newVault(t)
	s.env = append(s.env, "DAGU_IDENTITY_ISSUER="+staticIssuer)
	secret := fmt.Sprintf(`
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
`, v.url, v.caCert)
	s.writeDAG(t, "etl/daily.yaml", "workspace=ops", secret)
	s.writeDAG(t, "weekly.yml", "", secret)
	dags := []string{"etl/daily", "weekly.yml"}

	for _, trusted := range dags {
		printed := s.identity("setup", "vault", "--address", v.url, "--ca-cert", v.caCert, "--role", "etl", "--dag", trusted)
		printed.ExpectExitCode(0)
		subject := subjectIn(t, printed.Stderr())
		v.accept(subject)
		for _, dag := range dags {
			result := s.runner.RunWithEnv(s.env, "start", dag)
			tokens, _ := v.received()
			require.NotEmpty(t, tokens, result.Stderr())
			if dag != trusted {
				result.ExpectNonZeroExitCode()
				continue
			}
			result.ExpectExitCode(0)
			// The secret and the step each log in with a token.
			for _, token := range tokens {
				claims := claimsOf(token)
				assert.Equal(t, subject, claims["sub"])
				printed.ExpectStderrContains(claims["iss"].(string))
			}
		}
	}
}

// Spec 116 "Setup": --connection takes the target from an identity connection
// of the DAG's workspace, and an oidc one has no setup.
func TestSetupConnection(t *testing.T) {
	t.Parallel()
	s := newIssuerServer(t)
	s.env = append(s.env, "DAGU_IDENTITY_ISSUER="+staticIssuer)
	s.writeDAG(t, "daily.yaml", "", "")
	s.start(t)
	add := func(args ...string) {
		s.runner.RunWithEnv(s.env, append([]string{"connection", "add"}, args...)...).ExpectExitCode(0)
	}
	add("aws", "backup-s3", "--role-arn", "arn:aws:iam::111122223333:role/dagu-backup")
	add("oidc", "inventory", "--audience", "https://api.example")

	stack := s.identity("setup", "--connection", "backup-s3", "--dag", "daily", "--format", "cloudformation")
	stack.ExpectExitCode(0)
	expectStdout(t, stack, "AWSTemplateFormatVersion", "aws cloudformation create-stack", subjectIn(t, stack.Stderr()), `"dagu-backup"`)
	assert.True(t, strings.HasSuffix(subjectIn(t, stack.Stderr()), ":namespace:default:dag:daily"), stack.Stderr())

	for want, args := range map[string][]string{
		"has no setup":             {"--connection", "inventory", "--dag", "daily"},
		"connection not found":     {"--connection", "backup-s3", "--workspace", "dev"},
		"--pool-exists is not for": {"--connection", "backup-s3", "--dag", "daily", "--pool-exists"},
	} {
		refused := s.identity(append([]string{"setup"}, args...)...)
		refused.ExpectNonZeroExitCode()
		refused.ExpectStderrContains(want)
	}
}

// identitySetup is what the setup API answers.
type identitySetup struct {
	Identity       map[string]string `json:"identity"`
	Issuer         string            `json:"issuer"`
	Subject        string            `json:"subject"`
	Terraform      string            `json:"terraform"`
	CLI            string            `json:"cli"`
	CloudFormation *struct {
		CLI     string `json:"cli"`
		Account string `json:"account"`
	} `json:"cloudFormation"`
	Error string `json:"error"`
}

func (s server) setup(t *testing.T, body string) identitySetup {
	t.Helper()
	status, answer := s.do(t, http.MethodPost, "/identity/setup", body)
	require.Equal(t, http.StatusOK, status, answer)
	var setup identitySetup
	require.NoError(t, json.Unmarshal([]byte(answer), &setup))
	return setup
}

// Setup API: the setup names the claims that the server's tokens have, and
// every form of a DAG's setup pins them.
func TestSetupAPI(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	s := newIssuerServer(t)
	s.env = append(s.env, "DAGU_HOME="+home, "DAGU_IDENTITY_ISSUER="+staticIssuer)
	dags := filepath.Join(home, "dags")
	require.NoError(t, os.MkdirAll(dags, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dags, "nightly.yaml"), []byte(
		"identity: {aws: \"arn:aws:iam::111122223333:role/dagu-etl\"}\n"+
			"secrets:\n  - {name: DB_PASSWORD, provider: aws, key: etl/db-password}\nsteps:\n  - id: load\n    run: \"true\"\n"), 0o600))
	s.start(t)

	status, answer := s.do(t, http.MethodPost, "/connections",
		`{"name": "partner", "provider": "oidc", "services": [], "identity": {"audience": "https://api.example.com", "scope": "namespace"}}`)
	require.Equal(t, http.StatusCreated, status, answer)
	setup := s.setup(t, `{"connection": "partner"}`)
	assert.Empty(t, setup.Error)
	assert.Empty(t, setup.CLI)

	status, answer = s.do(t, http.MethodPost, "/connections/partner/test", "")
	require.Equal(t, http.StatusOK, status, answer)
	var tested struct {
		Identity struct{ Issuer, Subject, Audience string } `json:"identity"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &tested))
	assert.Equal(t, tested.Identity.Issuer, setup.Issuer)
	assert.Equal(t, tested.Identity.Subject, setup.Subject)
	assert.Equal(t, tested.Identity.Audience, setup.Identity["audience"])

	status, answer = s.do(t, http.MethodGet, "/dags/nightly", "")
	require.Equal(t, http.StatusOK, status, answer)
	var details struct {
		DAG struct {
			Identities []struct {
				Provider string          `json:"provider"`
				Identity json.RawMessage `json:"identity"`
				Steps    []string        `json:"steps"`
				Secrets  []string        `json:"secrets"`
			} `json:"identities"`
		} `json:"dag"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &details))
	require.Len(t, details.DAG.Identities, 1)
	named := details.DAG.Identities[0]
	assert.Equal(t, []string{"load"}, named.Steps)
	assert.Equal(t, []string{"DB_PASSWORD"}, named.Secrets)
	aws := s.setup(t, `{"dag": "nightly", "provider": "`+named.Provider+`", "identity": `+string(named.Identity)+`}`)
	assert.Equal(t, setup.Subject+":dag:nightly", aws.Subject)
	require.NotNil(t, aws.CloudFormation)
	assert.Equal(t, "111122223333", aws.CloudFormation.Account)
	for form, document := range map[string]string{"terraform": aws.Terraform, "cli": aws.CLI, "cloudFormation": aws.CloudFormation.CLI} {
		for _, pinned := range []string{strings.TrimPrefix(staticIssuer, "https://"), aws.Subject, "sts.amazonaws.com"} {
			assert.Contains(t, document, pinned, form)
		}
	}

	status, _ = startServer(t).do(t, http.MethodPost, "/identity/setup", `{"connection": "partner"}`)
	assert.Equal(t, http.StatusNotFound, status, "with the switch off")
}
