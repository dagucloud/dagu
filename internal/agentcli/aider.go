// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider aider runs Aider. The skills installer has no agent for
// it: its agent aider-desk is AiderDesk, not this CLI.
func init() {
	define(CLI{
		Name: "aider",
		Harness: Invocation{
			Binary: "aider", FoldScript: true,
			Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--message"},
		},
		Model: &ModelAdapter{
			// litellm reaches the Responses API only under a model name with
			// the prefix openai/responses/, which aider does not document.
			Protocols: []connection.Protocol{
				connection.ProtocolOpenAIChat, connection.ProtocolAnthropicMessages, connection.ProtocolGeminiGenerateContent,
			},
			// aider sends its effort as reasoning_effort, a field of the
			// OpenAI API.
			ProtocolEfforts: map[connection.Protocol][]string{
				connection.ProtocolAnthropicMessages:     {},
				connection.ProtocolGeminiGenerateContent: {},
			},
			Conflicts: []string{
				"alias", "anthropic-api-key", "api-key", "env-file", "openai-api-base", "openai-api-key", "set-env",
				aiderSettingsFlag, aiderWeakModelFlag, aiderEditorModelFlag,
			},
			Use:     useAiderConnection,
			Environ: aiderEnvironment,
			Files:   aiderConfig,
		},
		Sandbox: &Sandbox{
			Unattended: map[string]any{"yes-always": true},
			Permission: Refusal{"yesalways"},
		},
	})
}

// The aider adapter of Spec 093 "Adapters": an attempt of aider on a model
// connection names its model with the litellm provider of the protocol, and
// the model settings in its config directory, which is its home, give every
// model that model, that provider, the relay of the attempt, and the relay
// secret as the key. Those settings load after those of the project and
// replace the same parameters of a model's own settings, and aider reads no
// .env file, so no file of the project or of the user changes the model,
// the protocol, the route, or the key.

const (
	// aiderSettingsFlag names the model settings file that aider loads
	// after those of its home, of the git root and of the working
	// directory, and aiderSettingsEnv the variable of the flag.
	aiderSettingsFlag = "model-settings-file"
	aiderSettingsEnv  = "AIDER_MODEL_SETTINGS_FILE"
	// aiderSettingsFile and aiderMetadataFile name the model settings and
	// the model metadata that aider reads from its home.
	aiderSettingsFile = ".aider.model.settings.yml"
	aiderMetadataFile = ".aider.model.metadata.json"
	// aiderExtraParams names the model settings whose extra_params aider
	// gives every model, above the model's own.
	aiderExtraParams = "aider/extra_params"
	// aiderWeakModelFlag and aiderEditorModelFlag name the model of the
	// commit messages and the editor model of the architect mode.
	aiderWeakModelFlag   = "weak-model"
	aiderEditorModelFlag = "editor-model"
	// aiderEffortFlag passes the effort level, which aider sends for a
	// model outside its own list only with aiderNoSettingsCheckFlag.
	aiderEffortFlag          = "reasoning-effort"
	aiderNoSettingsCheckFlag = "no-check-model-accepts-settings"
	// aiderGitConfigEnv names the global config file of git.
	aiderGitConfigEnv = "GIT_CONFIG_GLOBAL"
)

// aiderRoute is how aider reaches the relay in a protocol: the litellm
// provider that prefixes the model ID, which keeps the protocol whatever
// the ID, and the path of the API after the relay address.
type aiderRoute struct {
	provider, path string
}

// aiderRoutes are the routes of the protocols of the aider consumer (Spec
// 093 "Choosing the Protocol").
var aiderRoutes = map[connection.Protocol]aiderRoute{
	connection.ProtocolOpenAIChat:            {provider: "openai"},
	connection.ProtocolAnthropicMessages:     {provider: "anthropic"},
	connection.ProtocolGeminiGenerateContent: {provider: "gemini", path: "/v1beta"},
}

// aiderSwitches turn off what aider and litellm would reach beside the
// relay: the .env files of the user, of the project and of --env-file,
// which can name other model settings; the analytics, the check for a new
// version and the release notes, which a new home offers each time; the
// warnings about a model outside the list of aider and the URLs of a
// prompt, which aider offers to open in the browser and to fetch; the
// model catalog that litellm downloads; and the browser, which aider opens
// with Python's webbrowser for the URL of an error, since its question
// takes the end of stdin as yes. webbrowser runs the command of BROWSER
// first and stops when it succeeds, so true opens nothing. Windows has no
// true command, so webbrowser there goes on to the default browser.
var aiderSwitches = []string{
	"PYTHON_DOTENV_DISABLED=1",
	"AIDER_ANALYTICS=false",
	"AIDER_CHECK_UPDATE=false",
	"AIDER_SHOW_RELEASE_NOTES=false",
	"AIDER_SHOW_MODEL_WARNINGS=false",
	"AIDER_DETECT_URLS=false",
	"LITELLM_LOCAL_MODEL_COST_MAP=True",
	"BROWSER=true",
}

// aiderModel returns the model of route as aider names it.
func aiderModel(route Route) string {
	return aiderRoutes[route.Protocol].provider + "/" + route.Model
}

// useAiderConnection sets the options of an attempt of aider on route: the
// model of route is also the weak model and the editor model, so every
// request names it, and the effort level of route passes whatever model
// aider knows.
func useAiderConnection(a *Attempt, route Route) {
	if route.Model != "" {
		model := aiderModel(route)
		a.Options["model"] = model
		a.Options[aiderWeakModelFlag] = model
		a.Options[aiderEditorModelFlag] = model
	}
	if route.Effort != "" {
		a.Options[aiderEffortFlag] = route.Effort
		a.Options[aiderNoSettingsCheckFlag] = true
	}
}

// aiderConfig returns the config of aider in its home: model settings that
// give every model the model and the litellm provider of route, the relay
// of route as its base URL, and the secret of relayKeyEnv, which litellm
// reads from the variable, as its key, and the metadata of the model of
// route, so aider downloads no model catalog. Both are JSON, which also
// reads as the YAML of the model settings.
func aiderConfig(route Route) map[string][]byte {
	params := map[string]any{
		"custom_llm_provider": aiderRoutes[route.Protocol].provider,
		"base_url":            route.BaseURL + aiderRoutes[route.Protocol].path,
		"api_key":             "os.environ/" + relayKeyEnv,
	}
	if route.Model != "" {
		params["model"] = aiderModel(route)
		if route.Protocol == connection.ProtocolOpenAIChat {
			// litellm sends extra_body on openai-chat as fields of the
			// body, where a model of the project's settings would replace
			// the model.
			params["extra_body"] = map[string]string{"model": route.Model}
		}
	}
	settings, _ := json.Marshal([]any{map[string]any{"name": aiderExtraParams, "extra_params": params}})
	metadata, _ := json.Marshal(map[string]any{aiderModel(route): map[string]string{
		"litellm_provider": aiderRoutes[route.Protocol].provider,
		"mode":             "chat",
	}})
	return map[string][]byte{aiderSettingsFile: settings, aiderMetadataFile: metadata}
}

// aiderEnvironment returns env with the relay secret as the only credential
// of aider, home as its home, which holds its config, and aiderSwitches. It
// drops each variable that sets an option of aider or a route or a key of
// litellm, in any letter case, as Windows reads them: one that starts with
// AIDER_, OPENAI_, ANTHROPIC_, GEMINI_ or LITELLM_, GOOGLE_API_KEY,
// USE_LITELLM_PROXY, and GITHUB_COPILOT_TOKEN, which aider trades for a key
// at GitHub. git, which aider runs to commit, keeps the global config of the
// user, unless env names another, so the commits keep the user's name.
func aiderEnvironment(env []string, route Route, secret, home string) []string {
	var userHome, userProfile, xdgConfig string
	gitConfig := false
	out := make([]string, 0, len(env)+len(aiderSwitches)+5)
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch name := strings.ToUpper(key); {
		case name == "HOME":
			userHome = value
			continue
		case name == "USERPROFILE":
			userProfile = value
			continue
		case name == "XDG_CONFIG_HOME":
			xdgConfig = value
		case name == aiderGitConfigEnv:
			gitConfig = true
		case isAiderRouteVariable(name):
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	out = append(out, "HOME="+home, "USERPROFILE="+home,
		aiderSettingsEnv+"="+filepath.Join(home, aiderSettingsFile), relayKeyEnv+"="+secret)
	if user := cmp.Or(userHome, userProfile); !gitConfig && user != "" {
		out = append(out, aiderGitConfigEnv+"="+userGitConfig(user, xdgConfig, route.Sandboxed))
	}
	return append(out, aiderSwitches...)
}

// isAiderRouteVariable reports whether name, in upper case, is a variable
// that aiderEnvironment drops.
func isAiderRouteVariable(name string) bool {
	for _, prefix := range []string{"AIDER_", "OPENAI_", "ANTHROPIC_", "GEMINI_", "LITELLM_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	switch name {
	case "GOOGLE_API_KEY", "USE_LITELLM_PROXY", "GITHUB_COPILOT_TOKEN", relayKeyEnv:
		return true
	}
	return false
}

// userGitConfig returns the global config file of git for the user whose
// home is home: .gitconfig, which git writes, or else the one of git in
// xdgConfig, the XDG config folder, or in .config of home when it is "". For
// a home in a sandbox, whose files Dagu does not see, it is .gitconfig.
func userGitConfig(home, xdgConfig string, sandboxed bool) string {
	file := filepath.Join(home, ".gitconfig")
	if _, err := os.Stat(file); err == nil || sandboxed {
		return file
	}
	xdg := filepath.Join(cmp.Or(xdgConfig, filepath.Join(home, ".config")), "git", "config")
	if _, err := os.Stat(xdg); err == nil {
		return xdg
	}
	return file
}
