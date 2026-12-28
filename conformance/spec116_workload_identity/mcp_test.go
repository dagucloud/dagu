// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec116_workload_identity_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// executed is the result of a dagu_execute call.
type executed struct {
	failed bool
	// text is what the result says, and json the whole result.
	text, json string
	output     struct {
		Code, Field, Message string
		DAGName              string
		Setup                struct {
			identitySetup
			Provider, Keys, TrustBoundary, ErrorCode string
		}
		Test struct {
			OK                               bool
			Error, Principal, Subject, Trust string
		}
	}
}

// connectMCP returns a function that calls dagu_execute of s.
func (s server) connectMCP(t *testing.T) func(arguments map[string]any) executed {
	t.Helper()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "spec116", Version: "v0.0.0"}, nil)
	session, err := client.Connect(t.Context(), &mcpsdk.StreamableClientTransport{
		Endpoint:             strings.TrimSuffix(s.api, "/api/v1") + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return func(arguments map[string]any) executed {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcpsdk.CallToolParams{Name: "dagu_execute", Arguments: arguments})
		require.NoError(t, err)
		data, err := json.Marshal(result)
		require.NoError(t, err)
		require.NotEmpty(t, result.Content)
		text, ok := result.Content[0].(*mcpsdk.TextContent)
		require.True(t, ok)
		called := executed{failed: result.IsError, text: text.Text, json: string(data)}
		structured, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(structured, &called.output))
		return called
	}
}

// Spec 116 "MCP": an agent takes a DAG from no trust to a passed test. The setup
// that it gets names what the test sends, and a refused test is a result.
func TestSetupThenTestOverMCP(t *testing.T) {
	t.Parallel()
	s, v := newIssuerServer(t), newVault(t)
	const role = "arn:aws:iam::111122223333:role/dagu-backup"
	s.writeDAG(t, "daily.yaml", "", fmt.Sprintf(`
identity:
  - vault: {address: %q, role: etl, audience: vault, ca_cert: %q}
  - aws: %s
`, v.url, v.caCert, role))
	s.start(t)
	s.runner.RunWithEnv(s.env, "connection", "add", "oidc", "partner", "--audience=https://api.example", "--scope=namespace").ExpectExitCode(0)
	call := s.connectMCP(t)

	unnamed := call(map[string]any{"action": "setup_identity", "name": "daily"})
	require.True(t, unnamed.failed)
	assert.Equal(t, "invalid_tool_input", unnamed.output.Code)
	target := v.url + "/jwt/etl"
	assert.Contains(t, unnamed.output.Message, target+" or "+role)

	setup := call(map[string]any{"action": "setup_identity", "name": "daily", "identity": target})
	require.False(t, setup.failed, setup.json)
	assert.Contains(t, setup.text, "changes the user's cloud account")
	assert.Contains(t, setup.text, "only when the user asks")
	written := setup.output.Setup
	assert.Equal(t, "daily", setup.output.DAGName)
	assert.Equal(t, "vault", written.Provider)
	assert.Equal(t, s.issuer, written.Issuer)
	assert.NotEmpty(t, written.TrustBoundary)
	for _, part := range []string{"vault write", written.Subject, "BEGIN PUBLIC KEY"} {
		assert.Contains(t, written.CLI, part)
	}
	assert.Empty(t, written.Terraform+written.Keys)
	assert.NotContains(t, setup.json, "PRIVATE KEY")

	test := map[string]any{"action": "test_identity", "name": "daily", "identity": target}
	refused := call(test)
	require.False(t, refused.failed, refused.json)
	assert.False(t, refused.output.Test.OK)
	assert.Contains(t, refused.output.Test.Error, "sub claim does not match bound subject")
	assert.Contains(t, refused.text, refused.output.Test.Error)
	assert.Contains(t, refused.output.Test.Trust, written.Subject)
	v.accept(written.Subject)
	accepted := call(test)
	require.False(t, accepted.failed, accepted.json)
	assert.True(t, accepted.output.Test.OK)
	assert.Equal(t, written.Subject, accepted.output.Test.Subject)
	assert.Equal(t, "the role etl with the policies default, etl", accepted.output.Test.Principal)
	tokens, _ := v.received()
	require.Len(t, tokens, 2)
	for _, secret := range append(tokens, vaultToken) {
		assert.NotContains(t, refused.json+accepted.json, secret)
	}

	terraform := call(map[string]any{"action": "setup_identity", "name": "daily", "identity": role, "format": "terraform"}).output.Setup
	assert.Contains(t, terraform.Terraform, "aws_iam_role")
	assert.Empty(t, terraform.CLI)
	keys := call(map[string]any{"action": "setup_identity", "name": "daily", "identity": target, "format": "keys"}).output.Setup
	assert.Contains(t, keys.Keys, "BEGIN PUBLIC KEY")
	assert.NotContains(t, keys.Keys, keys.Subject)
	assert.Empty(t, keys.CLI)
	noKeys := call(map[string]any{"action": "setup_identity", "name": "daily", "identity": role, "format": "keys"})
	assert.True(t, noKeys.failed)
	assert.Equal(t, "format", noKeys.output.Field)

	// A connection whose scope is no DAG needs no DAG. Nobody but its service
	// knows how to set it up, or whether it accepts a token.
	partner := call(map[string]any{"action": "setup_identity", "identity": "partner"})
	require.False(t, partner.failed, partner.json)
	assert.Contains(t, partner.text, "must accept only the issuer, the subject, and the audience")
	open := call(map[string]any{"action": "test_identity", "identity": "partner"})
	require.False(t, open.failed, open.json)
	assert.Equal(t, partner.output.Setup.Subject, open.output.Test.Subject)
	assert.Contains(t, open.text, "cannot tell whether a run gets access")

	missing := call(map[string]any{"action": "test_identity", "name": "nightly"})
	assert.True(t, missing.failed)
	assert.Equal(t, "resource_not_found", missing.output.Code)
}
