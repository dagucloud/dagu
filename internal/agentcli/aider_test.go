// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
)

// aiderEnv returns the variables of env by name, the last of a name.
func aiderEnv(env []string) map[string]string {
	vars := map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		vars[name] = value
	}
	return vars
}

// On each protocol, aider names the model with the litellm provider of the
// protocol, which keeps the protocol whatever the model ID, and the model
// settings give every model that model and provider, the relay, with the
// path of the Gemini API on gemini-generate-content, and the relay secret
// from a variable, above the settings of a project. On openai-chat, whose
// extra_body litellm sends as fields of the body, the model is also the
// model of extra_body. The metadata of the model keeps aider from
// downloading a model catalog.
func TestAiderConfig(t *testing.T) {
	t.Parallel()
	for protocol, want := range map[connection.Protocol]struct {
		provider, model, baseURL string
		extraBody                map[string]any
	}{
		connection.ProtocolOpenAIChat: {"openai", "openai/gemini-2.5-pro", "http://127.0.0.1:4242",
			map[string]any{"model": "gemini-2.5-pro"}},
		connection.ProtocolAnthropicMessages:     {"anthropic", "anthropic/gemini-2.5-pro", "http://127.0.0.1:4242", nil},
		connection.ProtocolGeminiGenerateContent: {"gemini", "gemini/gemini-2.5-pro", "http://127.0.0.1:4242/v1beta", nil},
	} {
		route := Route{Protocol: protocol, BaseURL: "http://127.0.0.1:4242", Model: "gemini-2.5-pro"}
		attempt := Attempt{Options: map[string]any{}}
		useAiderConnection(&attempt, route)
		assert.Equal(t, map[string]any{"model": want.model, "weak-model": want.model, "editor-model": want.model}, attempt.Options, protocol)

		files := aiderConfig(route)
		var settings []map[string]any
		require.NoError(t, json.Unmarshal(files[".aider.model.settings.yml"], &settings))
		params := map[string]any{
			"model": want.model, "custom_llm_provider": want.provider,
			"base_url": want.baseURL, "api_key": "os.environ/MODEL_RELAY_API_KEY",
		}
		if want.extraBody != nil {
			params["extra_body"] = want.extraBody
		}
		assert.Equal(t, []map[string]any{{"name": "aider/extra_params", "extra_params": params}}, settings, protocol)
		var metadata map[string]map[string]any
		require.NoError(t, json.Unmarshal(files[".aider.model.metadata.json"], &metadata))
		assert.Contains(t, metadata, want.model, protocol)
	}
}

// The environment of the deployment can give aider or litellm another
// route, key, option, or settings file, in any letter case, and the step
// drops it. The home of aider is the config folder, which also holds the
// model settings that load last, and the switches keep aider from reading
// a .env file, from reaching anything beside the relay, and from opening
// the browser of the deployment. git keeps the
// global config of the user, so the commits of aider keep the user's name.
func TestAiderEnvironment(t *testing.T) {
	t.Parallel()
	user := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(user, ".gitconfig"), nil, 0o600))
	env := aiderEnvironment([]string{
		"PATH=/usr/bin",
		"HOME=" + user,
		"Openai_Api_Base=http://egress-proxy:8080",
		"ANTHROPIC_API_KEY=user-key",
		"GOOGLE_API_KEY=user-key",
		"aider_model_settings_file=/home/user/settings.yml",
		"LITELLM_PROXY_API_BASE=http://egress-proxy:8080",
		"USE_LITELLM_PROXY=True",
		"GITHUB_COPILOT_TOKEN=token",
		"HTTPS_PROXY=http://egress-proxy:3128",
		"BROWSER=xdg-open",
	}, Route{}, "the-secret", "/tmp/home")
	vars := aiderEnv(env)
	for _, name := range []string{"Openai_Api_Base", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "aider_model_settings_file", "LITELLM_PROXY_API_BASE", "USE_LITELLM_PROXY", "GITHUB_COPILOT_TOKEN"} {
		assert.NotContains(t, vars, name)
	}
	assert.Equal(t, "/usr/bin", vars["PATH"])
	assert.Equal(t, "http://egress-proxy:3128", vars["HTTPS_PROXY"])
	assert.Equal(t, "127.0.0.1,localhost", vars["NO_PROXY"])
	assert.Equal(t, "/tmp/home", vars["HOME"])
	assert.Equal(t, "/tmp/home", vars["USERPROFILE"])
	assert.Equal(t, filepath.Join("/tmp/home", ".aider.model.settings.yml"), vars["AIDER_MODEL_SETTINGS_FILE"])
	assert.Equal(t, "the-secret", vars["MODEL_RELAY_API_KEY"])
	assert.Equal(t, filepath.Join(user, ".gitconfig"), vars["GIT_CONFIG_GLOBAL"])
	assert.Equal(t, "1", vars["PYTHON_DOTENV_DISABLED"])
	for _, name := range []string{"AIDER_ANALYTICS", "AIDER_CHECK_UPDATE", "AIDER_SHOW_RELEASE_NOTES", "AIDER_SHOW_MODEL_WARNINGS", "AIDER_DETECT_URLS"} {
		assert.Equal(t, "false", vars[name], name)
	}
	assert.Equal(t, "True", vars["LITELLM_LOCAL_MODEL_COST_MAP"])
	assert.Equal(t, "true", vars["BROWSER"], "no browser opens")
}

// git reads the global config of the user from .gitconfig of the home, or
// else from the XDG config folder, and an attempt of aider points git at
// the one that exists. A global config that the environment names stays.
func TestAiderGitConfig(t *testing.T) {
	t.Parallel()
	user, xdg := t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(xdg, "git"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(xdg, "git", "config"), nil, 0o600))

	vars := aiderEnv(aiderEnvironment([]string{"HOME=" + user, "XDG_CONFIG_HOME=" + xdg}, Route{}, "the-secret", "/tmp/home"))
	assert.Equal(t, filepath.Join(xdg, "git", "config"), vars["GIT_CONFIG_GLOBAL"])
	vars = aiderEnv(aiderEnvironment([]string{"HOME=" + user, "XDG_CONFIG_HOME=" + xdg}, Route{Sandboxed: true}, "the-secret", "/tmp/home"))
	assert.Equal(t, filepath.Join(user, ".gitconfig"), vars["GIT_CONFIG_GLOBAL"], "the files of the host say nothing about a sandbox")

	vars = aiderEnv(aiderEnvironment([]string{"HOME=" + user, "GIT_CONFIG_GLOBAL=/etc/team.gitconfig"}, Route{}, "the-secret", "/tmp/home"))
	assert.Equal(t, "/etc/team.gitconfig", vars["GIT_CONFIG_GLOBAL"])
}

// harness.run passes aider the prompt with the script after it as one
// --message.
func TestAiderHarnessRun(t *testing.T) {
	t.Parallel()
	requireHarnessRun(t, "aider", nil, "aider", []string{"--message", "hello\n\ncontext"}, "")
}
