// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// newAiderRun prepares an agent.run step of the fake aider with run.
func newAiderRun(t *testing.T, run ir.AgentRun) *cliRun {
	t.Helper()
	cli, err := setUpStep(t, "aider", agentRunStepOf("aider", run), nil)
	require.NoError(t, err)
	return cli
}

// aiderRelay returns the base URL of the model settings in the home of the
// attempt of aider whose environment is env.
func aiderRelay(t *testing.T, env map[string]string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(env["HOME"], ".aider.model.settings.yml")) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	var settings []struct {
		Name        string         `json:"name"`
		ExtraParams map[string]any `json:"extra_params"`
	}
	require.NoError(t, json.Unmarshal(content, &settings), string(content))
	require.Len(t, settings, 1)
	assert.Equal(t, "aider/extra_params", settings[0].Name, "the settings of every model")
	assert.Equal(t, "os.environ/MODEL_RELAY_API_KEY", settings[0].ExtraParams["api_key"])
	baseURL, _ := settings[0].ExtraParams["base_url"].(string)
	return baseURL
}

// An attempt of aider on a model connection has the config folder of the
// attempt as its home, which holds model settings that point every model
// at the relay of the attempt with the relay secret of a variable as the
// key, and the metadata of the model. Those settings load after those of
// the project, no .env file loads, and the variables of another route or
// key are gone. aider gets the model with the litellm provider of the
// protocol, also as its weak and editor model, and its effort level. A
// request with the relay secret reaches the provider with the connection's
// key, the stdout of aider is the result, and the folder ends with the
// attempt (Spec 093 "Adapters").
func TestAiderConnection(t *testing.T) {
	t.Parallel()
	run := newAiderRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Effort: "high", Prompt: "Review."})
	env, done := run.start(t, run.ctx)

	home, secret := env["HOME"], env["MODEL_RELAY_API_KEY"]
	assert.Equal(t, ".aider.model.metadata.json\n.aider.model.settings.yml\n", run.file(t, "config"), "the home holds no login and no other settings")
	assert.Equal(t, filepath.Join(home, ".aider.model.settings.yml"), env["AIDER_MODEL_SETTINGS_FILE"])
	assert.Equal(t, "1", env["PYTHON_DOTENV_DISABLED"])
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "Openai_Org_Id", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"} {
		assert.NotContains(t, env, name)
	}
	args := run.file(t, "args")
	assert.Equal(t, "--message\nReview.\n--editor-model\nopenai/gpt-5\n--model\nopenai/gpt-5\n--no-check-model-accepts-settings\n--reasoning-effort\nhigh\n--weak-model\nopenai/gpt-5\n", args)
	assert.NotContains(t, args, secret)
	baseURL := aiderRelay(t, env)
	assert.True(t, strings.HasPrefix(baseURL, "http://127.0.0.1:"), baseURL)
	metadata, err := os.ReadFile(filepath.Join(home, ".aider.model.metadata.json")) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	assert.JSONEq(t, `{"openai/gpt-5":{"litellm_provider":"openai","mode":"chat"}}`, string(metadata))

	resp := complete(t, baseURL, secret, "gpt-5")
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, connectionKey, <-run.keys, "the provider gets the connection's key")

	run.finish(t, "Looks good.", "0")
	require.NoError(t, <-done)
	assert.Equal(t, "Looks good.\n", run.stdout.String())
	assert.NoDirExists(t, home)
}

// aider exits with 0 after a failed model request, so the reason that the
// gateway gave the latest model request of the attempt fails it, with the
// kind of the reason, and its stdout is no result (Spec 091, "Text and ACP
// agents"). An answer whose status names no cause fails it with
// provider_error.
func TestAiderConnectionFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status   int
		kind     ir.AgentFailureKind
		reason   string
		exitCode int
	}{
		{http.StatusUnauthorized, ir.AgentKindAuthRequired, "key_rejected", 77},
		{http.StatusBadRequest, ir.AgentKindError, "provider_error", 1},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()
			run := newAiderRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Review."})
			run.status.Store(int32(tc.status))
			env, done := run.start(t, run.ctx)

			resp := complete(t, aiderRelay(t, env), env["MODEL_RELAY_API_KEY"], "gpt-5")
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			require.Equal(t, tc.status, resp.StatusCode)

			run.finish(t, "The model request failed.", "0")
			err := <-done
			agentErr, ok := executor.AsAgentError(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.kind, agentErr.Kind)
			assert.Equal(t, tc.reason, agentErr.Reason)
			assert.Equal(t, tc.exitCode, run.exec.(executor.ExitCoder).ExitCode())
			assert.ErrorContains(t, err, `connection "anthropic-main": `+tc.reason)
			assert.Empty(t, run.stdout.String())
		})
	}
}
