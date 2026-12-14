// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider deepseek runs the DeepSeek CLI, dsh, in its headless
// profile. The skills installer has no agent for it.
func init() {
	define(CLI{
		Name: "deepseek",
		Harness: Invocation{
			Binary: "dsh", PrefixArgs: deepseekProfile, FoldScript: true,
			// The prompt follows "--", so a prompt that starts with "-" is
			// never an option.
			Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--", Position: ir.HarnessPromptPositionAfterFlags},
		},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolOpenAIChat, connection.ProtocolOpenAIResponses,
				connection.ProtocolAnthropicMessages, connection.ProtocolGeminiGenerateContent,
			},
			Conflicts:    []string{deepseekPatchFlag},
			Use:          useDeepseekConnection,
			RelayOptions: deepseekRelayOptions,
			Environ:      deepseekEnvironment,
			Files:        deepseekConfig,
		},
	})
}

// deepseekProfile selects the headless profile of dsh, which runs one
// prompt without a terminal.
var deepseekProfile = []string{"--profile", "headless"}

// The deepseek adapter of Spec 093 "Adapters": an attempt of dsh on a model
// connection has the config directory of the attempt as its DSH_HOME, which
// holds no login, settings, or session of the user, and where the CLI keeps
// its own. The patch layer of that folder, which dsh applies over every
// profile, adds the route dagu of the pi-ai package of dsh, which points at
// the relay of the attempt and reads the relay secret from a variable, and
// selects the model of the attempt on it.

// deepseekRow is a row of a patch layer of dsh. It inserts entries into the
// profile, or sets the config of the entry ID, or turns that entry off.
type deepseekRow struct {
	ID       string          `json:"id,omitempty"`
	Insert   []deepseekEntry `json:"insert,omitempty"`
	Config   any             `json:"config,omitempty"`
	Disabled bool            `json:"disabled,omitempty"`
}

// deepseekEntry is an entry of a profile of dsh: a plugin and its config.
type deepseekEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Config any    `json:"config"`
}

// deepseekRoute is the config of a route of the pi-ai package of dsh.
type deepseekRoute struct {
	Provider string `json:"provider"`
	API      string `json:"api"`
	BaseURL  string `json:"baseURL"`
	// APIKeyEnv names the variable that holds the key of the route.
	APIKeyEnv   string              `json:"apiKeyEnv"`
	RetryPolicy deepseekRetryPolicy `json:"retryPolicy"`
	Models      []deepseekModel     `json:"models"`
}

// deepseekRetryPolicy is how often a route sends a failed request again.
type deepseekRetryPolicy struct {
	Mode       string `json:"mode"`
	MaxRetries int    `json:"maxRetries"`
}

// deepseekModel is a model of a route. ReasoningEfforts maps each effort
// level that the model takes to the level that the request names.
type deepseekModel struct {
	ID               string            `json:"id"`
	ReasoningEfforts map[string]string `json:"reasoningEfforts,omitempty"`
}

// deepseekSelection is the config of the default model of the agent of dsh.
type deepseekSelection struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

const (
	// deepseekHomeEnv names the home of dsh, which holds its profiles,
	// sessions, login, and deepseekHomePatch.
	deepseekHomeEnv = "DSH_HOME"
	// deepseekHomePatch is the patch layer of DSH_HOME, which applies over
	// the layer of every profile.
	deepseekHomePatch = "cordis.patch.yml"
	// deepseekKeyEnv holds the key of the DeepSeek provider of dsh, which
	// its web search also sends to DeepSeek.
	deepseekKeyEnv = "DEEPSEEK_API_KEY"
	// deepseekEnvPrefix starts the name of each variable of the DeepSeek
	// provider of dsh, such as DEEPSEEK_BASE_URL.
	deepseekEnvPrefix = "DEEPSEEK_"
	// deepseekPatchFlag adds a patch layer after the layers of the profile,
	// which can add a route or select another model.
	deepseekPatchFlag = "patch"
	// deepseekProvider is the route that points at the relay.
	deepseekProvider = "dagu"
	// deepseekRouteName is the plugin of a route of the pi-ai package.
	deepseekRouteName = "@deepseek-ai/dsh-llm-pi-ai/provider"
	// deepseekModelKey and deepseekEffortKey are the step keys of the model
	// and the effort, which the patch layer selects.
	deepseekModelKey  = "model"
	deepseekEffortKey = "effort"
)

// deepseekAPI is the API of a route of the pi-ai package, and the path that
// the base URL of the route adds to the address of the relay.
type deepseekAPI struct {
	name string
	path string
}

// deepseekAPIs are the APIs of the protocols of the deepseek consumer (Spec
// 093 "Choosing the Protocol"). The package appends the path of each
// operation to the base URL, and the Gemini API names its version there.
var deepseekAPIs = map[connection.Protocol]deepseekAPI{
	connection.ProtocolOpenAIChat:            {name: "openai-completions"},
	connection.ProtocolOpenAIResponses:       {name: "openai-responses"},
	connection.ProtocolAnthropicMessages:     {name: "anthropic-messages"},
	connection.ProtocolGeminiGenerateContent: {name: "google-generative-ai", path: "/v1beta"},
}

// useDeepseekConnection sets the options of an attempt of dsh on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written to the patch layer of the attempt.
func useDeepseekConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool.
		a.Options[deepseekModelKey] = model
	}
}

// deepseekRelayOptions drops the model and the effort from the options of
// the attempt: dsh has no flag for either, and the patch layer of its
// DSH_HOME selects both.
func deepseekRelayOptions(options map[string]any, _ string) {
	delete(options, deepseekModelKey)
	delete(options, deepseekEffortKey)
}

// deepseekConfig returns the patch layer of DSH_HOME: the route dagu, which
// sends the requests of the model of options to the relay at baseURL in
// protocol, with the secret of relayKeyEnv as its key and no retry of its
// own, since a rate-limited attempt fails at once (Spec 091 "Failure
// kinds"), and the model of options as the default model of the agent, with
// the effort of options. dsh evaluates no part of a value of the layer, so
// the model ID reaches the CLI as written.
func deepseekConfig(protocol connection.Protocol, baseURL string, options map[string]any) map[string][]byte {
	api := deepseekAPIs[protocol]
	model := deepseekModel{}
	model.ID, _ = options[deepseekModelKey].(string)
	selection := deepseekSelection{Provider: deepseekProvider, Model: model.ID}
	if effort, _ := options[deepseekEffortKey].(string); effort != "" {
		model.ReasoningEfforts = map[string]string{effort: effort}
		selection.ReasoningEffort = effort
	}
	// JSON is YAML, and a JSON string holds no tag of YAML.
	content, _ := json.Marshal([]deepseekRow{
		{Insert: []deepseekEntry{{ID: "dagu-route", Name: deepseekRouteName, Config: deepseekRoute{
			Provider: deepseekProvider, API: api.name, BaseURL: baseURL + api.path,
			APIKeyEnv: relayKeyEnv, RetryPolicy: deepseekRetryPolicy{Mode: "normal"}, Models: []deepseekModel{model},
		}}}},
		{ID: "agent-default-model", Config: selection},
	})
	return map[string][]byte{deepseekHomePatch: content}
}

// deepseekEnvironment returns env with the relay secret as the only
// credential of dsh. It drops DSH_HOME, which names another login,
// settings, and patch layer, and each variable that starts with DEEPSEEK_,
// such as DEEPSEEK_BASE_URL, in any letter case, as Windows reads them.
// DEEPSEEK_API_KEY stays set and empty: dsh reads a .env file of its
// working directory for each variable that its environment lacks, and its
// web search sends that key to DeepSeek. configDir is the new DSH_HOME.
func deepseekEnvironment(env []string, _, secret, configDir string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if key == deepseekHomeEnv || key == relayKeyEnv || strings.HasPrefix(key, deepseekEnvPrefix) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, deepseekHomeEnv+"="+configDir, deepseekKeyEnv+"=", relayKeyEnv+"="+secret)
}
