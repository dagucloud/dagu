// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"path/filepath"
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
		Name:       "opencode",
		Harness:    openCodeHarness,
		SkillAgent: &SkillAgent{ID: "opencode"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIChat},
			Conflicts: []string{"attach", "managed", "server"},
			Use:       useOpenCodeConnection,
			Environ:   openCodeEnvironment,
			Config:    openCodeConfig,
		},
	})
}

// openCodeHarness is how harness.run runs opencode.
var openCodeHarness = Invocation{
	Binary: "opencode", PrefixArgs: []string{"run"}, WorkDirOption: "dir",
	Prompt: Prompt{Mode: ir.HarnessPromptModeArg},
}

// The opencode adapter of Spec 093 "Adapters": an attempt of opencode on a
// model connection runs the prompt in the process of the CLI, never in the
// managed server or a background service of the user, with the provider
// dagu of its config as its only provider. The provider points at the relay
// of the attempt and reads the relay secret from a variable. The CLI loads
// no project config and nothing of Claude Code, its homes are folders of
// the attempt that hold no login and no config, and it offers the model no
// skill and no web search.

const (
	// openCodeProvider is the provider of the CLI's config that points at
	// the relay.
	openCodeProvider = "dagu"
	// openCodeConfigContentEnv holds a config of opencode, which ranks
	// above its global, explicit, and project configs.
	openCodeConfigContentEnv = "OPENCODE_CONFIG_CONTENT"
	// openCodeNoProjectConfigEnv makes opencode skip the config files and
	// the .opencode folders of the project.
	openCodeNoProjectConfigEnv = "OPENCODE_DISABLE_PROJECT_CONFIG"
	// openCodeNoModelsFetchEnv keeps opencode from fetching its catalog of
	// models, which no model of the provider dagu needs.
	openCodeNoModelsFetchEnv = "OPENCODE_DISABLE_MODELS_FETCH"
	// openCodeNoClaudeCodeEnv keeps opencode from loading the instructions
	// and the skills of Claude Code below the home directory of the user.
	openCodeNoClaudeCodeEnv = "OPENCODE_DISABLE_CLAUDE_CODE"
	// openCodeModelFlag is the option of the model, as provider/model, with
	// the effort after a "#".
	openCodeModelFlag = "model"
	// openCodeEffortKey is the step key that becomes the effort of the
	// model.
	openCodeEffortKey = "effort"
	// openCodeStandaloneFlag runs the prompt in the process of the CLI.
	// Without it, a background service of the user takes the prompt, with
	// the config and the login of the service.
	openCodeStandaloneFlag = "standalone"
	// openCodeTitleFlag names the session. A session with a title needs no
	// model request that names it.
	openCodeTitleFlag = "title"
	// openCodeTitle is the title of the session of an attempt that has
	// none of its own.
	openCodeTitle = "dagu"
)

// openCodeHome is a home of opencode, which holds a folder opencode of its
// own, and the folder of the attempt that the adapter gives it.
type openCodeHome struct {
	env string
	dir string
}

// openCodeHomes are the homes where opencode reads its global config and
// keeps its login, its state and its cache.
var openCodeHomes = []openCodeHome{
	{"XDG_CONFIG_HOME", "config"}, {"XDG_DATA_HOME", "data"}, {"XDG_STATE_HOME", "state"}, {"XDG_CACHE_HOME", "cache"},
}

// openCodeBraces escapes the braces of a JSON string. opencode replaces
// {env:...} and {file:...} anywhere in the text of its config, but not
// escaped braces, which JSON then reads as braces.
var openCodeBraces = strings.NewReplacer("{", `\u007b`, "}", `\u007d`)

// openCodeText is a literal string of a config of opencode, such as a model
// ID that a run sets: opencode reads no variable or file into it.
type openCodeText string

// MarshalJSON returns t as a JSON string with its braces escaped.
func (t openCodeText) MarshalJSON() ([]byte, error) {
	data, err := json.Marshal(string(t))
	if err != nil {
		return nil, err
	}
	return []byte(openCodeBraces.Replace(string(data))), nil
}

// openCodeRule is a rule of the policies or the permissions of a config of
// opencode. The last rule that matches an action and a resource decides.
type openCodeRule struct {
	Action   openCodeText `json:"action"`
	Resource openCodeText `json:"resource"`
	Effect   string       `json:"effect"`
}

func allowOpenCode(action, resource string) openCodeRule {
	return openCodeRule{Action: openCodeText(action), Resource: openCodeText(resource), Effect: "allow"}
}

func denyOpenCode(action, resource string) openCodeRule {
	return openCodeRule{Action: openCodeText(action), Resource: openCodeText(resource), Effect: "deny"}
}

// openCodeAdapterConfig is the config of opencode on a model connection.
type openCodeAdapterConfig struct {
	Policies  []openCodeRule                   `json:"policies"`
	Providers map[string]openCodeProviderEntry `json:"providers"`
	// Permissions deny every skill: those of the home directory of the
	// user load with no switch to stop them.
	Permissions []openCodeRule `json:"permissions"`
	// WebSearch is false: the search providers of opencode are services
	// outside the connection, and a call of the tool in a run asks for an
	// answer that no one gives, which fails the run.
	WebSearch bool `json:"websearch"`
}

// openCodeProviderEntry is the provider dagu of a config of opencode.
type openCodeProviderEntry struct {
	// Package is the AI SDK package that speaks the protocol of the relay.
	Package  string `json:"package"`
	Settings struct {
		BaseURL openCodeText `json:"baseURL"`
		APIKey  string       `json:"apiKey"`
	} `json:"settings"`
	Models openCodeModels `json:"models"`
}

// openCodeModels is the only model of the provider dagu: its ID, and the
// effort that it accepts, or none.
type openCodeModels struct {
	id, effort openCodeText
}

// MarshalJSON returns the models as an object with one member, whose name
// is the model ID with its braces escaped.
func (m openCodeModels) MarshalJSON() ([]byte, error) {
	key, err := m.id.MarshalJSON()
	if err != nil {
		return nil, err
	}
	var settings any = struct{}{}
	if m.effort != "" {
		settings = map[string]any{"capabilities": map[string]any{
			"reasoning": map[string]any{"supported": true, "effort": []openCodeText{m.effort}},
		}}
	}
	value, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	return slices.Concat([]byte("{"), key, []byte(":"), value, []byte("}")), nil
}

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
// model of the provider dagu with effort after a "#", the CLI runs the
// prompt itself, and the session has a title unless the step gives one.
func useOpenCodeConnection(a *Attempt, model string) {
	if model != "" {
		ref := openCodeProvider + "/" + model
		if effort, _ := a.Options[openCodeEffortKey].(string); effort != "" {
			ref += "#" + effort
		}
		a.Options[openCodeModelFlag] = ref
	}
	delete(a.Options, openCodeEffortKey)
	a.Options[openCodeStandaloneFlag] = true
	if _, ok := a.Options[openCodeTitleFlag]; !ok {
		a.Options[openCodeTitleFlag] = openCodeTitle
	}
}

// openCodeModelRef returns the model ID and the effort of ref, a model of
// the provider dagu as the option model holds it, as opencode reads them:
// the effort is the text after the first "#".
func openCodeModelRef(ref string) (model, effort string) {
	model, effort, _ = strings.Cut(strings.TrimPrefix(ref, openCodeProvider+"/"), "#")
	return model, effort
}

// openCodeConfig returns the config of opencode whose only provider, dagu,
// sends the requests of the model of options to the relay at baseURL in
// protocol, with the secret of relayKeyEnv as its key. The model accepts
// the effort of options. The CLI has no skill and no web search.
func openCodeConfig(protocol connection.Protocol, baseURL string, options map[string]any) []string {
	ref, _ := options[openCodeModelFlag].(string)
	model, effort := openCodeModelRef(ref)
	pkg := openCodePackages[protocol]
	dagu := openCodeProviderEntry{Package: pkg.npm, Models: openCodeModels{id: openCodeText(model), effort: openCodeText(effort)}}
	dagu.Settings.BaseURL = openCodeText(baseURL + pkg.path)
	dagu.Settings.APIKey = "{env:" + relayKeyEnv + "}"
	content, _ := json.Marshal(openCodeAdapterConfig{
		Policies:    []openCodeRule{denyOpenCode("provider.use", "*"), allowOpenCode("provider.use", openCodeProvider)},
		Providers:   map[string]openCodeProviderEntry{openCodeProvider: dagu},
		Permissions: []openCodeRule{denyOpenCode("skill", "*")},
	})
	return []string{openCodeConfigContentEnv + "=" + string(content)}
}

// openCodeEnvironment returns env with the relay secret as the only
// credential of opencode, no project config, nothing of Claude Code, no
// fetch of its catalog of models, and a new folder of home as each of its
// homes. It drops each variable of the environment whose name starts with
// OPENCODE_, in any letter case, as Windows reads them:
// OPENCODE_AUTH_CONTENT, OPENCODE_API_KEY, OPENCODE_CONFIG, and
// OPENCODE_CONFIG_DIR among them can give the CLI another route or
// credential. The relay's address is in the CLI's config.
func openCodeEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+len(openCodeHomes)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "OPENCODE_") || key == relayKeyEnv ||
			slices.ContainsFunc(openCodeHomes, func(h openCodeHome) bool { return h.env == key }) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	for _, h := range openCodeHomes {
		out = append(out, h.env+"="+filepath.Join(home, h.dir))
	}
	return append(out, openCodeNoProjectConfigEnv+"=1", openCodeNoClaudeCodeEnv+"=1", openCodeNoModelsFetchEnv+"=1",
		relayKeyEnv+"="+secret)
}
