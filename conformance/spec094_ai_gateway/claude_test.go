// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec094_ai_gateway_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// environmentKey is a provider key in the environment of dagu, which a step
// on a model connection never uses.
const environmentKey = "sk-ant-environment-key"

// fakeCLI returns the build of the fake CLI testdata/<name>.go, which it
// builds once for every test that uses it.
func fakeCLI(name string) func() ([]byte, error) {
	return sync.OnceValues(func() ([]byte, error) {
		dir, err := os.MkdirTemp("", "spec094-"+name+"-")
		if err != nil {
			return nil, err
		}
		defer func() { _ = fileutil.RemoveAll(dir) }()
		path := filepath.Join(dir, name)
		output, err := exec.Command("go", "build", "-o", path, "testdata/"+name+".go").CombinedOutput()
		if err != nil {
			return nil, fmt.Errorf("build the fake %s: %w\n%s", name, err, output)
		}
		return fileutil.ReadFile(path)
	})
}

var fakeClaude = fakeCLI("claude")

// installCLI puts the fake CLI name, built by build, first in the PATH of
// dagu.
func installCLI(t *testing.T, dagu *harness.Runner, env []string, name string, build func() ([]byte, error)) []string {
	t.Helper()
	data, err := build()
	require.NoError(t, err)
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	require.NoError(t, os.MkdirAll(dagu.ProjectPath("bin"), 0o750))
	require.NoError(t, os.WriteFile(dagu.ProjectPath(filepath.Join("bin", name)), data, 0o755)) //nolint:gosec // the fake CLI runs
	return append(env, "PATH="+dagu.ProjectPath("bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// claudeEnv puts the fake claude first in the PATH of dagu, beside a
// provider key and a login token of the environment.
func claudeEnv(t *testing.T, dagu *harness.Runner, env []string) []string {
	t.Helper()
	return append(installCLI(t, dagu, env, "claude", fakeClaude),
		"ANTHROPIC_API_KEY="+environmentKey, "CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat-environment")
}

// cliValues returns the values that the fake claude wrote to cli.txt.
func cliValues(t *testing.T, dagu *harness.Runner) map[string]string {
	t.Helper()
	data, err := fileutil.ReadFile(dagu.ProjectPath("cli.txt"))
	require.NoError(t, err)
	values := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		key, value, _ := strings.Cut(line, "=")
		values[key] = value
	}
	return values
}

// A harness.run step of claude on a model connection, its own or the DAG's
// llm.connection on an untrusted step, also through a provider reference,
// runs in a local run: the CLI talks to
// the relay of its attempt with the relay secret, in an empty config
// directory, the provider gets the key, the answer reaches the step with the
// key masked, and neither the key nor the relay secret is in the logs or the
// files of the run (Spec 094 §The Relay, Spec 093 §Adapters).
func TestLocalClaude(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ file, config string }{
		{file: "claude.yaml"},
		{file: "claude_untrusted.yaml", config: "untrusted_off_config.yaml"},
		// The DAG declares no connection: the step finds the one it
		// inherits once the reference resolves.
		{file: "claude_reference.yaml", config: "untrusted_off_config.yaml"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()
			fake := &provider{}
			env, _, _ := gatewayHome(t, fake.start(t))
			dagu := harness.NewRunner(t)
			args := []string{"start", tc.file}
			if tc.config != "" {
				// Isolation off lets an untrusted step run without a
				// restricted user (Spec 103).
				args = []string{"start", "--config", tc.config, tc.file}
			}
			result := dagu.RunWithEnv(claudeEnv(t, dagu, env), args...)
			result.ExpectExitCode(0)

			require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
			dagu.ExpectFileContains("answer.txt", `"text":"done `+strings.Repeat("*", len(modelKey))+`"`)

			cli := cliValues(t, dagu)
			secret := cli["ANTHROPIC_API_KEY"]
			require.True(t, strings.HasPrefix(cli["ANTHROPIC_BASE_URL"], "http://127.0.0.1:"), cli["ANTHROPIC_BASE_URL"])
			require.Len(t, secret, 43, "the relay secret, not a key of the environment")
			require.Empty(t, cli["CLAUDE_CODE_OAUTH_TOKEN"])
			require.Equal(t, "0", cli["config_entries"], "the config directory holds no login and no settings")
			require.Equal(t, "-p Review the change. --model claude-sonnet-4-6 --setting-sources user", cli["args"])
			require.NoDirExists(t, cli["CLAUDE_CONFIG_DIR"], "the config directory ends with the attempt")

			home := strings.TrimPrefix(env[0], "DAGU_HOME=")
			require.NotContains(t, result.Stdout()+result.Stderr(), secret)
			eachFile(t, home, func(path, text string) {
				require.NotContains(t, text, secret, path)
			})
			expectNoKey(t, dagu.ProjectPath("."), home)
		})
	}
}

// A request of claude whose model is not in allowed_models fails the step
// with model_not_allowed, naming the connection, and the provider gets no
// request (Spec 094 §Allowed Requests, §Errors).
func TestLocalClaudeAllowedModels(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t), "claude-opus-4-6")
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(claudeEnv(t, dagu, env), "start", "claude.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(),
		`connection "anthropic-main": model_not_allowed: model "claude-sonnet-4-6" is not in allowed_models of connection "anthropic-main"`)
	require.Empty(t, fake.requests())
}
