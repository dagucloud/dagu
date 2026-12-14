// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider cline runs the Cline CLI.
func init() {
	define(CLI{
		Name:       "cline",
		Harness:    clineHarness,
		SkillAgent: &SkillAgent{ID: "cline"},
		Model: &ModelAdapter{
			// The Responses API is left out: the provider openai-native adds a
			// hosted image tool that no setting removes, and the CLI sends no
			// effort through openai-compatible on that API.
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat, connection.ProtocolGeminiGenerateContent,
			},
			Efforts:   []string{"low", "medium", "high", "xhigh"},
			Conflicts: []string{"key", "config", "data-dir", "zen"},
			Use:       useClineConnection,
			Environ:   clineEnvironment,
			Files:     clineConfig,
		},
	})
}

// clineHarness is how harness.run runs cline. The CLI reads its prompt from
// stdin, so a prompt of one word, which the CLI refuses as an argument, and a
// prompt that starts with "-" both reach it as written. It still needs a
// prompt argument to read stdin, and " " adds nothing to the prompt.
var clineHarness = Invocation{
	Binary:     "cline",
	PrefixArgs: []string{" "},
	Prompt:     Prompt{Mode: ir.HarnessPromptModeStdin},
}

// The cline adapter of Spec 093 "Adapters": an attempt of cline on a model
// connection has the config directory of the attempt as its CLINE_DIR,
// whose providers.json holds only the provider of the protocol, pointed at
// the relay of the attempt. The relay secret is the key of that provider in
// its variable.

const (
	// clineDirEnv names the config folder of cline, which holds its data
	// folder.
	clineDirEnv = "CLINE_DIR"
	// clineDataDir is the data folder of the config folder: the settings,
	// the sign-in and the sessions of the CLI.
	clineDataDir = "data"
	// clineProvidersFile is the file of the data folder that selects the
	// provider and holds its base URL, which no flag or variable sets.
	clineProvidersFile = clineDataDir + "/settings/providers.json"
	// clineModelFlag and clineThinkingFlag are the options of the model ID
	// and of the reasoning effort.
	clineModelFlag    = "model"
	clineThinkingFlag = "thinking"
	// clineEffortKey is the step key that becomes the reasoning effort.
	clineEffortKey = "effort"
	// clineSettingsTime is the updatedAt of the provider, which
	// providers.json requires. The CLI rewrites it when it runs.
	clineSettingsTime = "1970-01-01T00:00:00.000Z"
)

// clineProvider is the provider of providers.json for a protocol, and the
// path of its base URL below the relay, to which the CLI adds the path of
// each request.
type clineProvider struct {
	id, path string
}

// clineProviders are the providers of the protocols of the adapter (Spec
// 093 "Choosing the Protocol").
var clineProviders = map[connection.Protocol]clineProvider{
	connection.ProtocolAnthropicMessages:     {id: "anthropic", path: "/v1"},
	connection.ProtocolOpenAIChat:            {id: "openai-compatible"},
	connection.ProtocolGeminiGenerateContent: {id: "gemini", path: "/v1beta"},
}

// clineKeyEnvs are the variables from which the providers of clineProviders
// read their key.
var clineKeyEnvs = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY"}

// clineDroppedEnvPrefixes start the names of the variables that can give the
// CLI another config folder, provider, route or key: every variable of
// cline and of the providers of clineProviders.
var clineDroppedEnvPrefixes = []string{"CLINE_", "ANTHROPIC_", "OPENAI_", "GEMINI_", "GOOGLE_GENERATIVE_AI_"}

// clineAttemptEnv are the variables of cline of every attempt on a
// connection: the CLI runs the session in its own process, not in a hub
// daemon that would outlive the attempt with its key, and sends no
// telemetry and installs no update. The user's own values of these
// variables go with the other variables of cline.
var clineAttemptEnv = []string{
	"CLINE_SESSION_BACKEND_MODE=local", "CLINE_TELEMETRY_DISABLED=1", "CLINE_NO_AUTO_UPDATE=1",
}

// useClineConnection sets the options of an attempt of cline on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written, and effort becomes the reasoning effort.
func useClineConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options[clineModelFlag] = model
	}
	if effort, _ := a.Options[clineEffortKey].(string); effort != "" {
		a.Options[clineThinkingFlag] = effort
	}
	delete(a.Options, clineEffortKey)
}

// clineEnvironment returns env with the relay secret as the only key of
// cline. It drops each variable whose name starts with one of
// clineDroppedEnvPrefixes, in any letter case, as Windows reads them, and
// adds clineAttemptEnv and configDir as the config folder of cline, whose
// providers.json holds the relay's address.
func clineEnvironment(env []string, _, secret, configDir string) []string {
	out := make([]string, 0, len(env)+len(clineAttemptEnv)+len(clineKeyEnvs)+3)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if !slices.ContainsFunc(clineDroppedEnvPrefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) {
			out = append(out, entry)
		}
	}
	out = append(LoopbackNoProxy(out), clineAttemptEnv...)
	out = append(out, clineDirEnv+"="+configDir)
	for _, name := range clineKeyEnvs {
		out = append(out, name+"="+secret)
	}
	return out
}

// clineConfig returns the config of cline in its config folder:
// providers.json with the provider of protocol as its only and last used
// provider, which sends the requests of the CLI to the relay at baseURL.
func clineConfig(protocol connection.Protocol, baseURL string, _ map[string]any) map[string][]byte {
	provider := clineProviders[protocol]
	content, _ := json.Marshal(map[string]any{
		"version":          1,
		"lastUsedProvider": provider.id,
		"providers": map[string]any{provider.id: map[string]any{
			"settings":  map[string]string{"provider": provider.id, "baseUrl": baseURL + provider.path},
			"updatedAt": clineSettingsTime,
		}},
	})
	return map[string][]byte{clineProvidersFile: content}
}
