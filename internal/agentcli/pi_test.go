// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// piProviders is the part of models.json that the adapter writes.
type piProviders struct {
	Providers map[string]struct {
		BaseURL string           `json:"baseUrl"`
		API     string           `json:"api"`
		Models  []map[string]any `json:"models"`
	} `json:"providers"`
}

func parsePiModels(t *testing.T, content []byte) piProviders {
	t.Helper()
	var parsed piProviders
	require.NoError(t, json.Unmarshal(content, &parsed), string(content))
	return parsed
}

// The provider dagu speaks the protocol that the connection serves for pi
// through the API type of that protocol, at the relay's root, where the
// clients of pi add the paths of their operations. pi expands variables
// and runs commands in the key and the headers of models.json only, so a
// model ID that a run sets reaches the CLI as written.
func TestPiModels(t *testing.T) {
	t.Parallel()
	tests := map[connection.Protocol]string{
		connection.ProtocolAnthropicMessages: "anthropic-messages",
		connection.ProtocolOpenAIResponses:   "openai-responses",
		connection.ProtocolOpenAIChat:        "openai-completions",
	}
	for protocol, api := range tests {
		t.Run(string(protocol), func(t *testing.T) {
			t.Parallel()
			config := piConfig(protocol, "http://127.0.0.1:4242", map[string]any{"model": "$HOME"})
			dagu := parsePiModels(t, config["models.json"]).Providers["dagu"]
			assert.Equal(t, api, dagu.API)
			assert.Equal(t, "http://127.0.0.1:4242", dagu.BaseURL)
			assert.Equal(t, []map[string]any{{"id": "$HOME"}}, dagu.Models)
		})
	}
}

// The environment of the deployment can name another agent folder of pi,
// directly or through its package folder, and another session folder, in
// any letter case. The step drops them, and the config directory of the
// attempt is the agent folder.
func TestPiEnvironment(t *testing.T) {
	t.Parallel()
	env := piEnvironment([]string{
		"PATH=/usr/bin",
		"PI_CODING_AGENT_DIR=/home/user/.pi/agent",
		"pi_package_dir=/opt/pi",
		"Pi_Coding_Agent_Session_Dir=/home/user/.pi/sessions",
		"PI_OFFLINE=1",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/config")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"PI_OFFLINE=1",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"PI_CODING_AGENT_DIR=/tmp/config",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}
