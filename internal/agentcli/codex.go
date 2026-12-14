// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider codex runs the OpenAI Codex CLI.
func init() {
	define(CLI{
		Name: "codex",
		Harness: Invocation{
			Binary: "codex", PrefixArgs: []string{"exec"}, WorkDirOption: "cd",
			Prompt:   Prompt{Mode: ir.HarnessPromptModeArg},
			Defaults: map[string]any{"skip-git-repo-check": true},
		},
		SkillAgent: &SkillAgent{ID: "codex"},
		Model: &ModelAdapter{
			Protocols:    []connection.Protocol{connection.ProtocolOpenAIResponses},
			Conflicts:    []string{codexConfigFlag, "profile", "oss", "local-provider", "remote", "remote-auth-token-env", "cloud"},
			Use:          useCodexConnection,
			RelayOptions: codexRelayOptions,
			Environ:      codexEnvironment,
		},
		// codex does not cut a tool name of an MCP server of up to 128
		// characters.
		MCP: &MCP{Prefix: mcpToolPrefix, MaxToolName: 128},
	})
}

// The codex adapter of Spec 093 "Adapters": an attempt of codex on a model
// connection uses the model provider dagu, which points at the relay of the
// attempt and reads the relay secret from a variable, in a CODEX_HOME of
// its own that holds no login and no config.

const (
	// codexHomeEnv names the home of Codex, which holds its config, its
	// login, and its state.
	codexHomeEnv = "CODEX_HOME"
	// codexConfigFlag takes a config value of Codex as key=value, where the
	// value is TOML. It is an option_conflict for a step on a connection,
	// so only the adapter sets it.
	codexConfigFlag = "config"
	// codexEffortKey is the step key that becomes model_reasoning_effort.
	codexEffortKey = "effort"
)

// useCodexConnection sets the options of an attempt of codex on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written, and effort becomes the config value model_reasoning_effort, as
// codex has no effort flag.
func useCodexConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options["model"] = model
	}
	var config []string
	if effort, _ := a.Options[codexEffortKey].(string); effort != "" {
		config = append(config, "model_reasoning_effort="+strconv.Quote(effort))
	}
	delete(a.Options, codexEffortKey)
	a.Options[codexConfigFlag] = config
}

// codexRelayOptions selects the model provider dagu, which sends the
// Responses requests of codex to the relay at baseURL with the secret of
// relayKeyEnv as its bearer key.
func codexRelayOptions(options map[string]any, baseURL string) {
	config, _ := options[codexConfigFlag].([]string)
	options[codexConfigFlag] = append(slices.Clone(config),
		`model_provider="dagu"`,
		fmt.Sprintf(`model_providers.dagu={name="dagu",base_url=%s,env_key=%s,wire_api="responses"}`,
			strconv.Quote(baseURL), strconv.Quote(relayKeyEnv)),
	)
}

// codexEnvironment returns env with the relay secret as the only
// credential of codex and home as its CODEX_HOME. It drops each variable
// of the environment whose name starts with OPENAI_ or CODEX_, in any
// letter case, as Windows reads them: OPENAI_API_KEY, OPENAI_BASE_URL, and
// CODEX_API_KEY among them can give the CLI another route or credential.
// The relay's address is in the CLI's arguments.
func codexEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_") || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, codexHomeEnv+"="+home, relayKeyEnv+"="+secret)
}
