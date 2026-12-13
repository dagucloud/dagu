// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/connection"
)

var fakeCodex = fakeCLI("codex")

// skipCodexAgentRun skips an agent.run case of codex on Windows, where this
// version refuses such a step before its CLI starts (Spec 091 §Status). The
// harness.run cases of codex run there as before.
func skipCodexAgentRun(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip(`this version does not run the provider "codex" of agent.run on Windows`)
	}
}

// codexHome is gatewayHome for the model connection openai-team, which
// serves openai-responses with a bearer key.
func codexHome(t *testing.T, baseURL string, allowedModels ...string) []string {
	t.Helper()
	env, _, _ := modelHome(t, "openai-team", map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIResponses: {BaseURL: baseURL, Auth: connection.AuthBearer},
	}, allowedModels)
	return env
}

// codexEnv puts the fake codex first in the PATH of dagu, beside a provider
// key, a route, and a home of the environment.
func codexEnv(t *testing.T, dagu *harness.Runner, env []string) []string {
	t.Helper()
	return append(installCLI(t, dagu, env, "codex", fakeCodex),
		"OPENAI_API_KEY="+environmentKey, "CODEX_API_KEY="+environmentKey,
		"OPENAI_BASE_URL=http://127.0.0.1:9", "CODEX_HOME="+dagu.ProjectPath("user-codex-home"))
}

// expectCodexCLI checks what the fake codex saw: the relay as the base URL
// of the provider dagu, the relay secret as its only key, an empty
// CODEX_HOME of the attempt that is gone once it ends, and no route or key
// of the environment. It returns the relay secret.
func expectCodexCLI(t *testing.T, dagu *harness.Runner) string {
	t.Helper()
	cli := cliValues(t, dagu)
	secret := cli["secret"]
	require.True(t, strings.HasPrefix(cli["base_url"], "http://127.0.0.1:"), cli["base_url"])
	require.Len(t, secret, 43, "the relay secret, not a key of the environment")
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY"} {
		require.Empty(t, cli[name], name)
	}
	require.NotEqual(t, dagu.ProjectPath("user-codex-home"), cli["CODEX_HOME"])
	require.Equal(t, "0", cli["config_entries"], "CODEX_HOME holds no login and no config")
	require.NoDirExists(t, cli["CODEX_HOME"], "CODEX_HOME ends with the attempt")
	require.Contains(t, cli["args"], `--config model_reasoning_effort="high" --config model_provider="dagu" --config model_providers.dagu=`)
	require.Contains(t, cli["args"], `--model gpt-5`)
	require.NotContains(t, cli["args"], secret)
	return secret
}

// A harness.run step of codex on a model connection, its own or the DAG's
// llm.connection on an untrusted step, runs in a local run: the CLI sends
// its Responses request to the relay of its attempt with the relay secret,
// the provider gets the key, the answer reaches the step with the key
// masked, and neither the key nor the relay secret is in the logs or the
// files of the run (Spec 094 §The Relay, Spec 093 §Adapters).
func TestLocalCodex(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, config string }{
		{file: "codex.yaml"},
		{file: "codex_untrusted.yaml", config: "sandbox_off_config.yaml"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			fake := &provider{}
			env := codexHome(t, fake.start(t))
			dagu := harness.NewRunner(t)
			args := []string{"start", tc.file}
			if tc.config != "" {
				// sandbox.mode: off lets an untrusted step run without a
				// restricted user (Spec 103).
				args = []string{"start", "--config", tc.config, tc.file}
			}
			result := dagu.RunWithEnv(codexEnv(t, dagu, env), args...)
			result.ExpectExitCode(0)

			require.Equal(t, []string{"POST /responses " + modelKey}, fake.requests())
			dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)
			secret := expectCodexCLI(t, dagu)

			home := strings.TrimPrefix(env[0], "DAGU_HOME=")
			require.NotContains(t, result.Stdout()+result.Stderr(), secret)
			eachFile(t, home, func(path, text string) {
				require.NotContains(t, text, secret, path)
			})
			expectNoKey(t, dagu.ProjectPath("."), home)
		})
	}
}

// A Responses request of codex whose model is not in allowed_models fails
// the step with model_not_allowed, naming the connection, and the provider
// gets no request (Spec 094 §Allowed Requests).
func TestLocalCodexAllowedModels(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env := codexHome(t, fake.start(t), "gpt-5-mini")
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(codexEnv(t, dagu, env), "start", "codex.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(),
		`connection "openai-team": model_not_allowed: model "gpt-5" is not in allowed_models of connection "openai-team"`)
	require.Empty(t, fake.requests())
}
