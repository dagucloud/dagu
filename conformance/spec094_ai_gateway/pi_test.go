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

var fakePi = fakeCLI("pi")

// piEnv puts the fake pi first in the PATH of dagu, beside an agent folder
// of the user whose stored login holds a provider key, and a package
// folder. Both pass through to the step's environment, so the adapter has
// them to remove.
func piEnv(t *testing.T, dagu *harness.Runner, env []string) []string {
	t.Helper()
	dagu.WriteFile("user-pi/auth.json", `{"dagu":{"type":"api_key","key":"`+environmentKey+`"}}`)
	return append(installCLI(t, dagu, env, "pi", fakePi),
		"DAGU_ENV_PASSTHROUGH=PI_CODING_AGENT_DIR,PI_PACKAGE_DIR",
		"PI_CODING_AGENT_DIR="+dagu.ProjectPath("user-pi"),
		"PI_PACKAGE_DIR="+dagu.ProjectPath("user-pi-package"))
}

// expectPiCLI checks what the fake pi saw: the relay as the base URL of
// the provider dagu, the only provider of its models.json, in
// anthropic-messages, the relay secret as its only key, no project-local
// files, an agent folder of the attempt that holds only models.json, and a
// session folder of the attempt apart from it, both gone once the attempt
// ends. It returns the relay secret.
func expectPiCLI(t *testing.T, dagu *harness.Runner) string {
	t.Helper()
	cli := cliValues(t, dagu)
	secret := cli["secret"]
	require.True(t, strings.HasPrefix(cli["base_url"], "http://127.0.0.1:"), cli["base_url"])
	require.Equal(t, "1", cli["providers"])
	require.Equal(t, "anthropic-messages", cli["api"])
	require.Len(t, secret, 43, "the relay secret, not a key of the environment")
	require.NotEqual(t, dagu.ProjectPath("user-pi"), cli["PI_CODING_AGENT_DIR"])
	require.Empty(t, cli["PI_PACKAGE_DIR"])
	require.Equal(t, "models.json", cli["agent_entries"], "the agent folder holds no login and no settings")
	require.NoDirExists(t, cli["PI_CODING_AGENT_DIR"], "the agent folder ends with the attempt")
	require.NotEmpty(t, cli["PI_CODING_AGENT_SESSION_DIR"])
	require.NotEqual(t, cli["PI_CODING_AGENT_DIR"], cli["PI_CODING_AGENT_SESSION_DIR"])
	require.NoDirExists(t, cli["PI_CODING_AGENT_SESSION_DIR"], "the session folder ends with the attempt")
	require.Equal(t, "--provider dagu -p Review the change. --model claude-sonnet-4-6 --no-approve --thinking high", cli["args"])
	return secret
}

// A harness.run step of pi on a model connection, its own or the DAG's
// llm.connection on an untrusted step, runs in a local run: the CLI sends
// its request to the relay of its attempt with the relay secret, the
// provider gets the key, the answer reaches the step with the key masked,
// and neither the key nor the relay secret is in the logs or the files of
// the run (Spec 094 §The Relay, Spec 093 §Adapters).
func TestLocalPi(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, config string }{
		{file: "pi.yaml"},
		{file: "pi_untrusted.yaml", config: "sandbox_off_config.yaml"},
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
			result := dagu.RunWithEnv(piEnv(t, dagu, env), args...)
			result.ExpectExitCode(0)

			require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
			dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)
			secret := expectPiCLI(t, dagu)

			home := strings.TrimPrefix(env[0], "DAGU_HOME=")
			require.NotContains(t, result.Stdout()+result.Stderr(), secret)
			eachFile(t, home, func(path, text string) {
				require.NotContains(t, text, secret, path)
			})
			expectNoKey(t, dagu.ProjectPath("."), home)
		})
	}
}

// A harness.run step of pi on a model connection runs on a worker that has
// no key: pi sends its request to the relay of its attempt, the relay sends
// it over the coordinator's relay, the provider gets the key, and neither
// the CLI nor any file of the worker or of the run holds it (Spec 094 §The
// Relay, §The RPC).
func TestWorkerPi(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, startOn(t, fake, outboundIP(t)))
	dagu := harness.NewRunner(t)
	workerHome := startDistributed(t, dagu, env, piEnv(t, dagu, nil)...)
	dagu.WriteFile("pi_worker.yaml", fmt.Sprintf(cliWorkerDAG, dagu.ProjectPath("."), "pi", "anthropic-main", "claude-sonnet-4-6"))

	const runID = "spec094-worker-pi"
	dagu.RunWithEnv(env, "enqueue", "--run-id="+runID, "pi_worker.yaml").ExpectExitCode(0)
	dagu.WaitForStatus(env, runID, "pi_worker.yaml", "Succeeded")

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	expectPiCLI(t, dagu)
	coordinatorHome := strings.TrimPrefix(env[0], "DAGU_HOME=")
	require.True(t, holdsText(t, coordinatorHome, "done "+strings.Repeat("*", len(modelKey))),
		"the coordinator keeps the step's masked answer")
	expectNoKey(t, workerHome, coordinatorHome, dagu.ProjectPath("."))
}
