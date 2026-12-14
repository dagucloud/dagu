// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider goose runs the goose CLI.
func init() {
	define(CLI{
		Name: "goose",
		Harness: Invocation{
			Binary: "goose", PrefixArgs: []string{"run"}, FoldScript: true,
			Prompt:   Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "--text"},
			Defaults: map[string]any{"quiet": true},
		},
		SkillAgent: &SkillAgent{ID: "goose", Root: ".goose"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses, connection.ProtocolOpenAIChat,
			},
			// goose sends an effort only for a model of its own catalog, so
			// no level holds for every model of a connection.
			Efforts: []string{},
			// A recipe or a sub-recipe can name a provider of its own, and
			// the provider of a recipe ranks above GOOSE_PROVIDER.
			Conflicts: []string{"provider", "recipe", "sub-recipe"},
			Use:       useGooseConnection,
			Environ:   gooseEnvironment,
			Config:    gooseRelayRoute,
		},
	})
}

// The goose adapter of Spec 093 "Adapters": an attempt of goose on a model
// connection selects the built-in provider of goose for the protocol, which
// sends its requests to the relay of the attempt with the relay secret as
// its key, in a GOOSE_PATH_ROOT of its own that holds no login and no
// config.

const (
	// gooseModelFlag is the option of the model ID.
	gooseModelFlag = "model"
	// goosePathRootEnv names the folder of the config, the data, and the
	// state of goose.
	goosePathRootEnv = "GOOSE_PATH_ROOT"
	// gooseNoKeyringEnv keeps goose from the keyring of the system, which
	// can hold a key that goose stored for the user.
	gooseNoKeyringEnv = "GOOSE_DISABLE_KEYRING"
)

// gooseRoute is the built-in provider of goose that speaks a protocol, the
// variable of its host, and the path of its requests below the host, or ""
// for the path that the provider always uses.
type gooseRoute struct {
	provider, hostEnv, basePath string
}

// gooseRoutes are the routes of the protocols of the goose consumer (Spec
// 093 "Choosing the Protocol"). The openai provider derives the path of its
// model list, which it reads when it starts, from the path of its requests:
// /models for both paths here.
var gooseRoutes = map[connection.Protocol]gooseRoute{
	connection.ProtocolAnthropicMessages: {provider: "anthropic", hostEnv: "ANTHROPIC_HOST"},
	connection.ProtocolOpenAIResponses:   {provider: "openai", hostEnv: "OPENAI_HOST", basePath: "responses"},
	connection.ProtocolOpenAIChat:        {provider: "openai", hostEnv: "OPENAI_HOST", basePath: "chat/completions"},
}

// useGooseConnection sets the model ID of an attempt of goose on a model
// connection, its own or an inherited llm.model, as written.
func useGooseConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options[gooseModelFlag] = model
	}
}

// gooseRelayRoute selects the provider of protocol and points its host at
// the relay at baseURL. A path of the openai provider other than its
// default keeps the protocol whatever the model ID, which would otherwise
// send a model such as gpt-5 or o3 to the Responses API.
func gooseRelayRoute(protocol connection.Protocol, baseURL string, _ map[string]any) []string {
	route := gooseRoutes[protocol]
	env := []string{"GOOSE_PROVIDER=" + route.provider, route.hostEnv + "=" + baseURL}
	if route.basePath != "" {
		env = append(env, "OPENAI_BASE_PATH="+route.basePath)
	}
	return env
}

// gooseEnvironment returns env with the relay secret as the only key of
// goose and pathRoot as the root of its config, data, and state. goose reads
// each key of its config from a variable of the same name, so it drops each
// variable whose name starts with GOOSE_, OPENAI_, or ANTHROPIC_, in any
// letter case, as Windows reads them: such a variable can name another
// provider, host, key, config file, or system prompt. The key of each
// provider that the adapter selects is the secret.
func gooseEnvironment(env []string, _, secret, pathRoot string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "GOOSE_") || strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "ANTHROPIC_") {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, goosePathRootEnv+"="+pathRoot, gooseNoKeyringEnv+"=1",
		"ANTHROPIC_API_KEY="+secret, "OPENAI_API_KEY="+secret)
}
