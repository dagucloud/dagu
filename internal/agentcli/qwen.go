// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider qwen runs Qwen Code.
func init() {
	define(CLI{
		Name:       "qwen",
		Harness:    Invocation{Binary: "qwen", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "qwen-code", Root: ".qwen"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{connection.ProtocolOpenAIChat},
			// A bare run takes the effort from no flag, variable or setting.
			Efforts:   []string{},
			Conflicts: []string{qwenAuthTypeFlag, "openai-api-key", "openai-base-url"},
			Use:       useQwenConnection,
			Environ:   qwenEnvironment,
		},
	})
}

// The qwen adapter of Spec 093 "Adapters": an attempt of qwen on a model
// connection selects the OpenAI-compatible route, whose base URL and key
// come from variables that point at the relay of the attempt. It runs bare,
// so no settings file of the user, the project or the system, and no stored
// login, takes part, and its QWEN_HOME is the empty config directory of the
// attempt.

const (
	// qwenAuthTypeFlag selects the model route of the CLI.
	qwenAuthTypeFlag = "auth-type"
	// qwenAuthType is the route that sends Chat Completions requests to
	// OPENAI_BASE_URL with OPENAI_API_KEY as the bearer key.
	qwenAuthType = "openai"
	// qwenBareFlag makes the CLI load no settings, context files, skills,
	// hooks, or MCP servers but those of its arguments.
	qwenBareFlag = "bare"
	// qwenHomeEnv names the home of Qwen Code, which holds its settings,
	// its login, and its state.
	qwenHomeEnv = "QWEN_HOME"
	// qwenBaseURLEnv and qwenAPIKeyEnv are the base URL and the key of the
	// route of qwenAuthType.
	qwenBaseURLEnv = "OPENAI_BASE_URL"
	qwenAPIKeyEnv  = "OPENAI_API_KEY"
)

// useQwenConnection sets the options of an attempt of qwen on a model
// connection: the model ID, its own or an inherited llm.model, passes as
// written, the route is qwenAuthType, and the run is bare.
func useQwenConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options["model"] = model
	}
	a.Options[qwenAuthTypeFlag] = qwenAuthType
	a.Options[qwenBareFlag] = true
}

// qwenEnvironment returns env with the relay at baseURL as the only route
// and secret as the only credential of qwen, and home as its QWEN_HOME. It
// drops each variable whose name starts with QWEN_ or OPENAI_, in any letter
// case, as Windows reads them: such a variable can select another route,
// model or home, or replace the system prompt, also in a bare run.
func qwenEnvironment(env []string, baseURL, secret, home string) []string {
	out := make([]string, 0, len(env)+5)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "QWEN_") || strings.HasPrefix(key, "OPENAI_") {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, qwenHomeEnv+"="+home, qwenBaseURLEnv+"="+baseURL, qwenAPIKeyEnv+"="+secret)
}
