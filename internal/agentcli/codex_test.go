// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The environment of the deployment can hold a route and a credential of
// codex in any letter case. The step drops them.
func TestCodexEnvironment(t *testing.T) {
	t.Parallel()
	env := codexEnvironment([]string{
		"PATH=/usr/bin",
		"OPENAI_API_KEY=key",
		"OPENAI_BASE_URL=http://egress-proxy:8080",
		"CODEX_API_KEY=key",
		"CODEX_HOME=/home/user/.codex",
		"openai_api_key=key",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"CODEX_HOME=/tmp/home",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}
