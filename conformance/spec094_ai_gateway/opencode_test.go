// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

var fakeOpenCode = fakeCLI("opencode")

// openCodeEnv puts the fake opencode first in the PATH of dagu, beside a
// provider key, a stored login, and a data home of the environment. The
// key and the login pass through to the step's environment, so the
// adapter has them to remove.
func openCodeEnv(t *testing.T, dagu *harness.Runner, env []string) []string {
	t.Helper()
	return append(installCLI(t, dagu, env, "opencode", fakeOpenCode),
		"DAGU_ENV_PASSTHROUGH=OPENCODE_API_KEY,OPENCODE_AUTH_CONTENT",
		"OPENCODE_API_KEY="+environmentKey,
		`OPENCODE_AUTH_CONTENT={"anthropic":{"type":"api","key":"`+environmentKey+`"}}`,
		"XDG_DATA_HOME="+dagu.ProjectPath("user-data"))
}

// expectOpenCodeCLI checks what the fake opencode saw: the relay as the
// base URL of the provider dagu, its only provider, in anthropic-messages,
// the relay secret as its only key, no project config, an empty data home
// of the attempt that is gone once it ends, and no key or login of the
// environment. It returns the relay secret.
func expectOpenCodeCLI(t *testing.T, dagu *harness.Runner) string {
	t.Helper()
	cli := cliValues(t, dagu)
	secret := cli["secret"]
	require.True(t, strings.HasPrefix(cli["base_url"], "http://127.0.0.1:"), cli["base_url"])
	require.True(t, strings.HasSuffix(cli["base_url"], "/v1"), cli["base_url"])
	require.Equal(t, "dagu", cli["enabled_providers"])
	require.Equal(t, "@ai-sdk/anthropic", cli["npm"])
	require.Len(t, secret, 43, "the relay secret, not a key of the environment")
	require.Empty(t, cli["OPENCODE_API_KEY"])
	require.Empty(t, cli["OPENCODE_AUTH_CONTENT"])
	require.Equal(t, "1", cli["OPENCODE_DISABLE_PROJECT_CONFIG"])
	require.NotEqual(t, dagu.ProjectPath("user-data"), cli["XDG_DATA_HOME"])
	require.Equal(t, cli["XDG_DATA_HOME"], cli["XDG_CONFIG_HOME"])
	require.Equal(t, "0", cli["config_entries"], "the data home holds no login and no config")
	require.NoDirExists(t, cli["XDG_DATA_HOME"], "the data home ends with the attempt")
	require.Equal(t, "run Review the change. --model dagu/claude-sonnet-4-6 --variant high", cli["args"])
	return secret
}

// A harness.run step of opencode on a model connection, its own or the
// DAG's llm.connection on an untrusted step, runs in a local run: the CLI
// sends its request to the relay of its attempt with the relay secret, the
// provider gets the key, the answer reaches the step with the key masked,
// and neither the key nor the relay secret is in the logs or the files of
// the run (Spec 094 §The Relay, Spec 093 §Adapters).
func TestLocalOpenCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, config string }{
		{file: "opencode.yaml"},
		{file: "opencode_untrusted.yaml", config: "sandbox_off_config.yaml"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			fake := &provider{}
			env, _, _ := gatewayHome(t, fake.start(t))
			dagu := harness.NewRunner(t)
			args := []string{"start", tc.file}
			if tc.config != "" {
				// sandbox.mode: off lets an untrusted step run without a
				// restricted user (Spec 103).
				args = []string{"start", "--config", tc.config, tc.file}
			}
			result := dagu.RunWithEnv(openCodeEnv(t, dagu, env), args...)
			result.ExpectExitCode(0)

			require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
			dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)
			secret := expectOpenCodeCLI(t, dagu)

			home := strings.TrimPrefix(env[0], "DAGU_HOME=")
			require.NotContains(t, result.Stdout()+result.Stderr(), secret)
			eachFile(t, home, func(path, text string) {
				require.NotContains(t, text, secret, path)
			})
			expectNoKey(t, dagu.ProjectPath("."), home)
		})
	}
}

// A request of opencode whose model is not in allowed_models fails the
// step with model_not_allowed, naming the connection, and the provider
// gets no request (Spec 094 §Allowed Requests).
func TestLocalOpenCodeAllowedModels(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t), "claude-opus-4-6")
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(openCodeEnv(t, dagu, env), "start", "opencode.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(),
		`connection "anthropic-main": model_not_allowed: model "claude-sonnet-4-6" is not in allowed_models of connection "anthropic-main"`)
	require.Empty(t, fake.requests())
}

// A harness.run step of opencode on a model connection runs on a worker
// that has no key: opencode sends its request to the relay of its attempt,
// the relay sends it over the coordinator's relay, the provider gets the
// key, and neither the CLI nor any file of the worker or of the run holds
// it (Spec 094 §The Relay, §The RPC).
func TestWorkerOpenCode(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	workerHome := startDistributed(t, dagu, env, openCodeEnv(t, dagu, nil)...)
	dagu.WriteFile("opencode_worker.yaml", fmt.Sprintf(cliWorkerDAG, dagu.ProjectPath("."), "opencode", "anthropic-main", "claude-sonnet-4-6"))

	const runID = "spec094-worker-opencode"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "opencode_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "opencode_worker.yaml", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	expectOpenCodeCLI(t, dagu)
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(modelKey))),
		"the coordinator keeps the step's masked answer")
	expectNoKey(t, workerHome, coordinatorHome, dagu.ProjectPath("."))
}
