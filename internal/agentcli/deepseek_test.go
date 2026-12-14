// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// The environment of the deployment can hold a home, a route, and a key of
// dsh in any letter case. The step drops them for the config directory of
// the attempt and the relay secret, and an empty
// DEEPSEEK_API_KEY keeps a .env file of the working directory from setting
// the key.
func TestDeepseekEnvironment(t *testing.T) {
	t.Parallel()
	env := deepseekEnvironment([]string{
		"PATH=/usr/bin",
		"DSH_HOME=/home/user/.dsh",
		"dsh_home=/home/user/.dsh",
		"DSH_TELEMETRY_DISABLED=1",
		"DEEPSEEK_API_KEY=sk-user",
		"DeepSeek_Base_Url=http://egress-proxy:8080",
		"Model_Relay_Api_Key=stale",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret", "/tmp/home")
	assert.Equal(t, []string{
		"PATH=/usr/bin",
		"DSH_TELEMETRY_DISABLED=1",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"NO_PROXY=127.0.0.1,localhost",
		"no_proxy=127.0.0.1,localhost",
		"DSH_HOME=/tmp/home",
		"DEEPSEEK_API_KEY=",
		"MODEL_RELAY_API_KEY=the-secret",
	}, env)
}

// The patch layer of DSH_HOME routes the model of the step to the relay,
// which names the version of the Gemini API in its base URL, with the
// effort of the step and no retry of the CLI's own.
func TestDeepseekConfig(t *testing.T) {
	t.Parallel()
	attempt := Attempt{Options: map[string]any{"effort": "xhigh"}}
	useDeepseekConnection(&attempt, "gemini-3-pro")
	files := deepseekConfig(connection.ProtocolGeminiGenerateContent, "http://127.0.0.1:4242", attempt.Options)
	assert.JSONEq(t, `[
		{"insert":[{"id":"dagu-route","name":"@deepseek-ai/dsh-llm-pi-ai/provider","config":{
			"provider":"dagu","api":"google-generative-ai","baseURL":"http://127.0.0.1:4242/v1beta",
			"apiKeyEnv":"MODEL_RELAY_API_KEY","retryPolicy":{"mode":"normal","maxRetries":0},
			"models":[{"id":"gemini-3-pro","reasoningEfforts":{"xhigh":"xhigh"}}]}}]},
		{"id":"agent-default-model","config":{"provider":"dagu","model":"gemini-3-pro","reasoningEffort":"xhigh"}}
	]`, string(files["cordis.patch.yml"]))
}

// harness.run passes the prompt after "--", so dsh takes a prompt that
// starts with "-" as the prompt, not as an option.
func TestDeepseekHarnessPrompt(t *testing.T) {
	t.Parallel()
	cli, ok := Lookup("deepseek")
	require.True(t, ok)
	args, stdin, err := cli.Harness.Args(Attempt{Options: map[string]any{"json": true}}, "-fix the build", "")
	require.NoError(t, err)
	assert.Nil(t, stdin)
	assert.Equal(t, []string{"--profile", "headless", "--json", "--", "-fix the build"}, args)
}
