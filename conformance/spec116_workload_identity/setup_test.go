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
)

// writeDAG writes a DAG with labels, and with the fields that more adds, at rel
// in the server's DAG directory.
func (s *issuerServer) writeDAG(t *testing.T, rel, labels, more string) {
	t.Helper()
	path := filepath.Join(s.home, "dags", rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte("labels: ["+labels+"]\n"+more+"steps:\n  - run: echo ok\n"), 0o600))
}

// Spec 116 "Setup Command" and "Testing an Identity": what the setup of a DAG
// names is what its test sends and what its runs get, so a Vault that trusts it
// accepts these, and no other DAG.
func TestSetupThenTest(t *testing.T) {
	t.Parallel()
	s, v := newIssuerServer(t), newVault(t)
	uses := fmt.Sprintf(`
identity:
  vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
secrets:
  - {name: DB_PASSWORD, provider: vault, key: kv/data/db/password}
`, v.url, v.caCert)
	s.writeDAG(t, "daily.yaml", "workspace=ops", uses)
	s.writeDAG(t, "weekly.yml", "", uses)
	s.start(t)

	setup := s.identity("setup", "daily")
	setup.ExpectExitCode(0)
	setup.ExpectStderrContains(s.issuer, v.url, "dagu identity test daily")
	subject := subjectIn(t, setup.Stderr())
	assert.True(t, strings.HasSuffix(subject, ":namespace:ops:dag:daily"), subject)
	expectStdout(t, setup, "vault write", subject, s.issuer, "BEGIN PUBLIC KEY", "DAG authors can mint a token")
	assert.NotContains(t, setup.Stdout(), "PRIVATE")

	refused := s.identity("test", "daily")
	refused.ExpectNonZeroExitCode()
	refused.ExpectStderrContains("dagu identity setup daily")
	expectStdout(t, refused, "sub claim does not match bound subject", subject)
	tokens, requests := v.received()
	expectNoSecret(t, refused, tokens)
	assert.Equal(t, []string{"/v1/auth/jwt/login"}, requests)

	v.accept(subject)
	accepted := s.identity("test", "daily")
	accepted.ExpectExitCode(0)
	assert.Equal(t, subject, subjectIn(t, accepted.Stdout()))
	expectStdout(t, accepted, "the role etl with the policies default, etl")
	tokens, requests = v.received()
	expectNoSecret(t, accepted, tokens)
	assert.Equal(t, []string{"/v1/auth/jwt/login", "/v1/auth/token/revoke-self"}, requests)

	s.runner.RunWithEnv(s.env, "start", "daily").ExpectExitCode(0)
	tokens, _ = v.received()
	// The secret and the step each log in with a token.
	for _, token := range tokens {
		assert.Equal(t, subject, claimsOf(token)["sub"])
	}
	s.identity("test", "weekly").ExpectNonZeroExitCode()
	s.runner.RunWithEnv(s.env, "start", "weekly").ExpectNonZeroExitCode()
}

// Spec 116 "CLI": a DAG with several identities needs the name of one, and a
// connection whose scope is no DAG needs no DAG.
func TestSetupNames(t *testing.T) {
	t.Parallel()
	s := newIssuerServer(t)
	const role = "arn:aws:iam::111122223333:role/dagu-backup"
	s.writeDAG(t, "daily.yaml", "", "identity: [{aws: \""+role+"\"}, inventory]\n")
	s.writeDAG(t, "plain.yaml", "", "")
	s.start(t)
	for name, scope := range map[string]string{"inventory": "dag", "partner": "namespace"} {
		s.runner.RunWithEnv(s.env, "connection", "add", "oidc", name, "--audience=https://api.example", "--scope="+scope).ExpectExitCode(0)
	}

	for _, name := range []string{"aws", role} {
		setup := s.identity("setup", "daily", "--identity", name, "--format", "terraform")
		setup.ExpectExitCode(0)
		expectStdout(t, setup, "aws_iam_role", subjectIn(t, setup.Stderr()), `"dagu-backup"`)
	}
	// Only the relying party of an oidc identity knows how it pins the claims.
	inventory := s.identity("setup", "daily", "--identity", "inventory")
	inventory.ExpectExitCode(0)
	inventory.ExpectStderrContains("https://api.example", ":dag:daily")
	assert.Empty(t, inventory.Stdout())
	partner := s.identity("test", "--identity", "partner")
	partner.ExpectExitCode(0)
	assert.True(t, strings.HasSuffix(subjectIn(t, partner.Stdout()), ":namespace:default"), partner.Stdout())

	// The commands follow the CLI context.
	elsewhere := []string{"DAGU_HOME=" + t.TempDir(), switchOn}
	s.runner.RunWithEnv(elsewhere, "context", "add", "plant", "--server="+s.api, "--api-key=dagu_unused").ExpectExitCode(0)
	s.runner.RunWithEnv(elsewhere, "identity", "test", "daily", "--identity=inventory", "--context=plant").ExpectExitCode(0)

	for want, args := range map[string][]string{
		"aws (" + role + "), inventory":                  {"daily"},
		"names no identity":                              {"plain"},
		"There is no DAG nightly":                        {"nightly"},
		"dagu identity setup <dag> --identity inventory": {"--identity", "inventory"},
		"'dagu identity setup daily.yaml'":               {"./dags/daily.yaml"},
	} {
		refused := s.identity(append([]string{"setup"}, args...)...)
		refused.ExpectNonZeroExitCode()
		refused.ExpectStderrContains(want)
	}
}

// identitySetup is what the setup API answers.
type identitySetup struct {
	Identity  map[string]string `json:"identity"`
	Issuer    string            `json:"issuer"`
	Subject   string            `json:"subject"`
	Terraform string            `json:"terraform"`
	CLI       string            `json:"cli"`
	Error     string            `json:"error"`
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
	s := newIssuerServer(t)
	dags := filepath.Join(s.home, "dags")
	require.NoError(t, os.MkdirAll(dags, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dags, "nightly.yaml"), []byte(
		"identity: {aws: \"arn:aws:iam::111122223333:role/dagu-etl\"}\n"+
			"secrets:\n  - {name: DB_PASSWORD, provider: aws, key: etl/db-password}\nsteps:\n  - id: load\n    run: \"true\"\n"), 0o600))
	s.start(t)

	status, answer := s.do(t, http.MethodPost, "/connections",
		`{"name": "partner", "provider": "oidc", "services": [], "identity": {"audience": "https://api.example.com", "scope": "namespace"}}`)
	require.Equal(t, http.StatusCreated, status, answer)
	setup := s.setup(t, `{"identity": "partner"}`)
	assert.Empty(t, setup.Error)
	assert.Empty(t, setup.CLI)

	status, answer = s.do(t, http.MethodPost, "/identity/test", `{"identity": "partner"}`)
	require.Equal(t, http.StatusOK, status, answer)
	var tested struct{ Issuer, Subject, Audience string }
	require.NoError(t, json.Unmarshal([]byte(answer), &tested))
	assert.Equal(t, tested.Issuer, setup.Issuer)
	assert.Equal(t, tested.Subject, setup.Subject)
	assert.Equal(t, tested.Audience, setup.Identity["audience"])

	status, answer = s.do(t, http.MethodGet, "/dags/nightly", "")
	require.Equal(t, http.StatusOK, status, answer)
	var details struct {
		DAG struct {
			Identities []struct {
				Name    string   `json:"name"`
				Steps   []string `json:"steps"`
				Secrets []string `json:"secrets"`
			} `json:"identities"`
		} `json:"dag"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &details))
	require.Len(t, details.DAG.Identities, 1)
	named := details.DAG.Identities[0]
	assert.Equal(t, []string{"load"}, named.Steps)
	assert.Equal(t, []string{"DB_PASSWORD"}, named.Secrets)
	aws := s.setup(t, `{"dag": "nightly", "identity": "`+named.Name+`"}`)
	assert.Equal(t, setup.Subject+":dag:nightly", aws.Subject)
	for form, document := range map[string]string{"terraform": aws.Terraform, "cli": aws.CLI} {
		for _, pinned := range []string{strings.TrimPrefix(s.issuer, "https://"), aws.Subject, "sts.amazonaws.com"} {
			assert.Contains(t, document, pinned, form)
		}
	}

	status, _ = startServer(t).do(t, http.MethodPost, "/identity/setup", `{"identity": "partner"}`)
	assert.Equal(t, http.StatusNotFound, status, "with the switch off")
}
