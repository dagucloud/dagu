// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDAGSchemaIdentity(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	onDAG := func(value string) string { return "identity: " + value + "\nsteps:\n  - run: ls\n" }
	onStep := func(value string) string { return "steps:\n  - run: ls\n    identity: " + value + "\n" }

	for _, value := range []string{
		"backup-s3",
		"{aws: 'arn:aws:iam::111122223333:role/etl', gcp: projects/1/locations/global/workloadIdentityPools/a/providers/b, oidc: aud}",
		"{aws: {role_arn: 'arn:aws:iam::111122223333:role/etl', region: us-east-1, scope: namespace, audience: a}}",
		"{gcp: {pool_provider: p, service_account: s, project: x}}",
		"{azure: {tenant_id: t, client_id: c, authority_host: 'https://login.example.com'}}",
		"{vault: {address: 'https://vault.example.com', role: r, mount: jwt, vault_namespace: ops, ca_cert: /ca.pem, audience: a}}",
		"[backup-s3, {oidc: {audience: a, scope: server}}]",
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, onDAG(value))), value)
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, onStep(value))), value)
	}
	for _, value := range []string{
		"null", "true", "{}", "[]", "[false]", "Backup_S3", "{awss: x}", "{aws: {region: us-east-1}}", "{azure: contoso.example}",
		"{vault: {address: 'https://vault.example.com', role: r}}", "{oidc: {audience: a, scope: step}}",
	} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, onDAG(value))), value)
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, onStep(value))), value)
	}

	const foreach = "steps:\n  - id: each\n    identity: %s\n    foreach:\n      items: [a]\n      steps:\n        - id: one\n          run: ls\n"
	const nodes = "steps:\n  - run: ls\n    nodes: web\n    identity: %s\n"
	for _, spec := range []string{onStep("false"), fmt.Sprintf(foreach, "false"), fmt.Sprintf(nodes, "false")} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, spec)), spec)
	}
	for _, spec := range []string{
		onDAG("false"),
		fmt.Sprintf(foreach, "backup-s3"),
		fmt.Sprintf(nodes, "backup-s3"),
		"defaults:\n  identity: backup-s3\nsteps:\n  - run: ls\n",
		"steps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - id: one\n          identity: backup-s3\n          run: ls\n",
		"steps:\n  - id: ask\n    identity: backup-s3\n    action: human.task\n    with: {prompt: ok}\n",
	} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, spec)), spec)
	}
}
