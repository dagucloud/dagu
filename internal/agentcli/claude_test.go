// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// The environment of the deployment can carry a model route of the egress proxy
// and a credential. The step replaces them (Spec 094, "Client settings").
func TestRelayEnvironmentReplacesTheRouteOfTheDeployment(t *testing.T) {
	t.Parallel()

	env := relayEnvironment([]string{
		"PATH=/usr/bin",
		"ANTHROPIC_BASE_URL=http://egress-proxy:8080",
		"ANTHROPIC_API_KEY=placeholder-of-the-proxy",
		"ANTHROPIC_AUTH_TOKEN=token",
		"CLAUDE_CODE_OAUTH_TOKEN=oauth",
		// Each of these gives the CLI a route that skips the relay.
		"CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CODE_USE_VERTEX=1",
		"ANTHROPIC_BEDROCK_BASE_URL=https://bedrock.example",
		"ANTHROPIC_VERTEX_PROJECT_ID=p",
		// Windows reads a variable in any letter case.
		"Anthropic_Auth_Token=token",
		"NO_PROXY=10.0.0.0/8, example.org",
		"no_proxy=localhost",
		"No_Proxy=internal.example",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret")

	got := map[string][]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		got[key] = append(got[key], value)
	}
	assert.Equal(t, []string{"http://127.0.0.1:4242"}, got["ANTHROPIC_BASE_URL"])
	assert.Equal(t, []string{"the-secret"}, got["ANTHROPIC_API_KEY"])
	assert.Empty(t, got["ANTHROPIC_AUTH_TOKEN"])
	assert.Empty(t, got["Anthropic_Auth_Token"])
	assert.Empty(t, got["CLAUDE_CODE_OAUTH_TOKEN"])
	for _, name := range []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_VERTEX_PROJECT_ID"} {
		assert.Empty(t, got[name], name)
	}
	assert.Equal(t, []string{"/usr/bin"}, got["PATH"])
	assert.Equal(t, []string{"http://egress-proxy:3128"}, got["HTTPS_PROXY"], "the proxy for other traffic stays")
	assert.Equal(t, []string{"10.0.0.0/8,example.org,localhost,internal.example,127.0.0.1"}, got["NO_PROXY"])
	assert.Empty(t, got["No_Proxy"])
	assert.Equal(t, got["NO_PROXY"], got["no_proxy"])
}
