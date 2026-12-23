// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"fmt"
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
			require.Len(t, tokens, 1, result.Stderr())
			if dag != trusted {
				result.ExpectNonZeroExitCode()
				continue
			}
			result.ExpectExitCode(0)
			claims := claimsOf(tokens[0])
			assert.Equal(t, subject, claims["sub"])
			printed.ExpectStderrContains(claims["iss"].(string))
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
