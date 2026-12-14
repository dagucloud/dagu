// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider copilot runs the GitHub Copilot CLI.
func init() {
	define(CLI{
		Name:       "copilot",
		Harness:    Invocation{Binary: "copilot", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "github-copilot"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses, connection.ProtocolOpenAIChat,
			},
			Use:     useCopilotConnection,
			Environ: copilotEnvironment,
			Config:  copilotProvider,
		},
	})
}

// The copilot adapter of Spec 093 "Adapters": an attempt of copilot on a
// model connection runs offline, with the relay of the attempt as its only
// model provider, in a COPILOT_HOME of its own that holds no login and no
// config.

const (
	// copilotHomeEnv names the folder of the config, the login and the
	// state of the CLI.
	copilotHomeEnv = "COPILOT_HOME"
	// copilotCacheHomeEnv names the cache of the CLI, which holds the
	// unpacked program of each version that runs, and no login or config.
	// The attempts share it, as a new cache unpacks the program again.
	copilotCacheHomeEnv = "COPILOT_CACHE_HOME"
	// copilotEffortKey is the step key that becomes the reasoning effort.
	copilotEffortKey = "effort"
	// copilotEffortFlag sets the reasoning effort of the model.
	copilotEffortFlag = "reasoning-effort"
)

// copilotSettings are the variables of every attempt on a connection beyond
// its home, its provider and its key. Offline, the CLI reads no GitHub
// login and connects to nothing but its model provider and its MCP
// servers. With no update, it runs the version that started, and no newer
// one that the cache holds.
var copilotSettings = []string{"COPILOT_OFFLINE=true", "COPILOT_AUTO_UPDATE=false"}

// copilotProviders are the variables of the provider of the CLI for each
// protocol of the copilot consumer (Spec 093 "Choosing the Protocol"). The
// CLI adds the path of each operation of the protocol to the base URL.
var copilotProviders = map[connection.Protocol][]string{
	connection.ProtocolAnthropicMessages: {"COPILOT_PROVIDER_TYPE=anthropic"},
	connection.ProtocolOpenAIResponses:   {"COPILOT_PROVIDER_TYPE=openai", "COPILOT_PROVIDER_WIRE_API=responses"},
	connection.ProtocolOpenAIChat:        {"COPILOT_PROVIDER_TYPE=openai", "COPILOT_PROVIDER_WIRE_API=completions"},
}

// useCopilotConnection sets the options of an attempt of copilot on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written, and effort becomes the reasoning effort.
func useCopilotConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options["model"] = model
	}
	if effort, _ := a.Options[copilotEffortKey].(string); effort != "" {
		a.Options[copilotEffortFlag] = effort
	}
	delete(a.Options, copilotEffortKey)
}

// copilotProvider returns the provider of the CLI that sends the requests
// of protocol to the relay at baseURL. The CLI uses it in place of any
// provider of a config file.
func copilotProvider(protocol connection.Protocol, baseURL string, _ map[string]any) []string {
	return append([]string{"COPILOT_PROVIDER_BASE_URL=" + baseURL}, copilotProviders[protocol]...)
}

// copilotEnvironment returns env with the relay secret as the only
// credential of copilot, home as its COPILOT_HOME, and the CLI offline. It
// drops each variable of the environment whose name starts with COPILOT_,
// in any letter case, as Windows reads them, but the cache:
// COPILOT_PROVIDERS_CONFIG, COPILOT_PROVIDER_BEARER_TOKEN and
// COPILOT_GITHUB_TOKEN among them can give the CLI another route or
// credential, and COPILOT_ALLOW_ALL and COPILOT_SKILLS_DIRS another
// permission or skill. The relay's address is in the CLI's provider.
func copilotEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "COPILOT_") && key != copilotCacheHomeEnv {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	out = append(out, copilotSettings...)
	return append(out, copilotHomeEnv+"="+home, "COPILOT_PROVIDER_API_KEY="+secret)
}
