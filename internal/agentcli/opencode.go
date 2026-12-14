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

// OpenCode is the CLI of the provider opencode. harness.run can run it as
// the managed server of its execution host instead.
var OpenCode *CLI

func init() {
	OpenCode = define(CLI{
		Name: "opencode",
		Harness: Invocation{
			Binary: "opencode", PrefixArgs: []string{"run"}, WorkDirOption: "dir",
			Prompt: Prompt{Mode: ir.HarnessPromptModeArg},
		},
		SkillAgent: &SkillAgent{ID: "opencode"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat},
			Conflicts: []string{"attach", "managed"},
			Use:       useOpenCodeConnection,
			Environ:   openCodeEnvironment,
			Config:    openCodeConfig,
		},
	})
}

// The opencode adapter of Spec 093 "Adapters": an attempt of opencode on a
// model connection runs the CLI, never the managed server, with the
// provider dagu of its config as its only provider. The provider points at
// the relay of the attempt and reads the relay secret from a variable. The
// CLI loads no project config, and its config and data homes are a folder
// of the attempt that holds no login and no config.

const (
	// openCodeProvider is the provider of the CLI's config that points at
	// the relay.
	openCodeProvider = "dagu"
	// openCodeConfigContentEnv holds a config of opencode, which it merges
	// after its global and project configs.
	openCodeConfigContentEnv = "OPENCODE_CONFIG_CONTENT"
	// openCodeNoProjectConfigEnv makes opencode skip the config files and
	// the .opencode folders of the project.
	openCodeNoProjectConfigEnv = "OPENCODE_DISABLE_PROJECT_CONFIG"
	// openCodePermissionEnv holds permission rules of opencode, which change
	// no route or credential, so the step's value stays.
	openCodePermissionEnv = "OPENCODE_PERMISSION"
	// openCodeModelFlag is the option of the model, as provider/model.
	openCodeModelFlag = "model"
	// openCodeVariantFlag selects a variant of the model, which sets the
	// model's reasoning effort.
	openCodeVariantFlag = "variant"
	// openCodeEffortKey is the step key that becomes the variant.
	openCodeEffortKey = "effort"
)

// openCodeHomeEnvs name the folders where opencode reads its global config
// and keeps its login. Each holds an opencode folder of its own.
var openCodeHomeEnvs = []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME"}

// openCodeBraces escapes the braces of a JSON string. opencode replaces
// {env:...} and {file:...} anywhere in the text of its config, but not
// escaped braces, which JSON then reads as braces.
var openCodeBraces = strings.NewReplacer("{", `\u007b`, "}", `\u007d`)

// openCodePackage is the AI SDK package of opencode that speaks a protocol,
// and the path that the package appends its operations to.
type openCodePackage struct {
	npm  string
	path string
}

// openCodePackages are the packages of the protocols of the opencode
// consumer (Spec 093 "Choosing the Protocol").
var openCodePackages = map[connection.Protocol]openCodePackage{
	connection.ProtocolAnthropicMessages: {npm: "@ai-sdk/anthropic", path: "/v1"},
	connection.ProtocolOpenAIChat:        {npm: "@ai-sdk/openai-compatible"},
}

// useOpenCodeConnection sets the options of an attempt of opencode on a
// model connection: the model ID, its own or an inherited llm.model, is a
// model of the provider dagu, and effort becomes the variant.
func useOpenCodeConnection(a *Attempt, model string) {
	if model != "" {
		a.Options[openCodeModelFlag] = openCodeProvider + "/" + model
	}
	if effort, _ := a.Options[openCodeEffortKey].(string); effort != "" {
		a.Options[openCodeVariantFlag] = effort
	}
	delete(a.Options, openCodeEffortKey)
}

// openCodeConfig returns the config of opencode whose only provider, dagu,
// sends the requests of the model of options to the relay at baseURL in
// protocol, with the secret of relayKeyEnv as its key. The model reasons
// when options select a variant, since opencode applies a variant only to a
// model that reasons. The model ID, which a run can set, reaches the CLI as
// written: its braces are escaped, so opencode reads no variable or file
// into it.
func openCodeConfig(protocol connection.Protocol, baseURL string, options map[string]any) []string {
	model, _ := options[openCodeModelFlag].(string)
	model = strings.TrimPrefix(model, openCodeProvider+"/")
	settings := "{}"
	if _, ok := options[openCodeVariantFlag]; ok {
		settings = `{"reasoning":true}`
	}
	key, _ := json.Marshal(model)
	models := json.RawMessage("{" + openCodeBraces.Replace(string(key)) + ":" + settings + "}")
	pkg := openCodePackages[protocol]
	content, _ := json.Marshal(map[string]any{
		"enabled_providers": []string{openCodeProvider},
		"provider": map[string]any{openCodeProvider: map[string]any{
			"npm": pkg.npm,
			"options": map[string]any{
				"baseURL": baseURL + pkg.path,
				"apiKey":  "{env:" + relayKeyEnv + "}",
			},
			"models": models,
		}},
	})
	return []string{openCodeConfigContentEnv + "=" + string(content)}
}

// openCodeEnvironment returns env with the relay secret as the only
// credential of opencode, no project config, and home as its config and
// data homes. It drops each variable of the environment whose name starts
// with OPENCODE_, in any letter case, as Windows reads them, but the
// permission rules: OPENCODE_AUTH_CONTENT, OPENCODE_API_KEY,
// OPENCODE_CONFIG, and OPENCODE_CONFIG_DIR among them can give the CLI
// another route or credential. The relay's address is in the CLI's config.
func openCodeEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if (strings.HasPrefix(key, "OPENCODE_") && key != openCodePermissionEnv) || key == relayKeyEnv || slices.Contains(openCodeHomeEnvs, key) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	for _, name := range openCodeHomeEnvs {
		out = append(out, name+"="+home)
	}
	return append(out, openCodeNoProjectConfigEnv+"=1", relayKeyEnv+"="+secret)
}
