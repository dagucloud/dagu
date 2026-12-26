// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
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
			// the provider of a recipe ranks above GOOSE_PROVIDER. The key
			// provider selects the CLI, so only a key such as provider=x
			// passes the option provider.
			Conflicts: []string{"provider", "recipe", "sub-recipe"},
			HostCheck: checkGooseHost,
			Use:       useGooseConnection,
			Environ:   gooseEnvironment,
			Config:    gooseRelayRoute,
		},
		// The recipe of an attempt embeds its MCP servers.
		MCP: &MCP{
			Prefix:      gooseToolPrefix,
			MaxToolName: gooseMaxToolName,
		},
		Agent: &Driver{
			Preflight: checkGooseWindows,
			SystemDir: gooseSystemDir,
			Build:     gooseCommand,
			Read:      parseGooseStream,
			System:    true,
			// goose has no tool that reads or searches files, and its shell
			// tool takes no command patterns of Spec 090.
			Tools:  &gooseTools,
			Skills: SkillFiles{Dir: gooseSkillsDir},
			Schema: true,
			Turns:  CLITurns{},
			// goose connects to each extension when it starts and goes on
			// without one that it cannot reach.
			BridgeMissed:  bridgeUnreached,
			GatewayMissed: gatewayUnreached,
			ToolCalls:     streamCalls,
		},
		Sandbox: &Sandbox{Release: &gooseRelease},
	})
}

// gooseRelease is the static Linux build of goose that Block publishes,
// with the digests of its release.
var gooseRelease = Release{
	Version: gooseVersion,
	Builds: []Build{
		{
			Arch: "amd64", URL: gooseBuildURL + "goose-x86_64-unknown-linux-musl.tar.gz", Program: "goose",
			SHA256: "b5e60faa5ba4a90d146ecd2dd49d10a4d87155a0ef87bf12e0069ddae095e5f2",
		},
		{
			Arch: "arm64", URL: gooseBuildURL + "goose-aarch64-unknown-linux-musl.tar.gz", Program: "goose",
			SHA256: "be89e888a0bdf0ec098246b33a3ba35acc5dc96b09b78f109340d1f1796e0775",
		},
	},
}

const (
	// gooseVersion is the version of gooseRelease.
	gooseVersion = "1.64.0"
	// gooseBuildURL is the address of the files of gooseRelease.
	gooseBuildURL = "https://github.com/block/goose/releases/download/v" + gooseVersion + "/"
)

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

// useGooseConnection sets the model ID of an attempt of goose on route, as
// written.
func useGooseConnection(a *Attempt, route Route) {
	if route.Model != "" {
		a.Options[gooseModelFlag] = route.Model
	}
}

// gooseRelayRoute selects the provider of the protocol of route and points
// its host at the relay of route. A path of the openai provider other than
// its default keeps the protocol whatever the model ID, which would
// otherwise send a model such as gpt-5 or o3 to the Responses API.
func gooseRelayRoute(route Route) []string {
	provider := gooseRoutes[route.Protocol]
	env := []string{"GOOSE_PROVIDER=" + provider.provider, provider.hostEnv + "=" + route.BaseURL}
	if provider.basePath != "" {
		env = append(env, "OPENAI_BASE_PATH="+provider.basePath)
	}
	return env
}

// gooseThinkingEnv are the variables that goose reads as the thinking
// effort of the model when no GOOSE_THINKING_EFFORT sets it.
var gooseThinkingEnv = []string{"CLAUDE_THINKING_TYPE", "CLAUDE_THINKING_ENABLED", "GEMINI3_THINKING_LEVEL"}

// gooseEnvironment returns env with the relay secret as the only key of
// goose and pathRoot as the root of its config, data, and state. goose reads
// each key of its config from a variable of the same name, so it drops each
// variable whose name starts with GOOSE_, OPENAI_, or ANTHROPIC_, in any
// letter case, as Windows reads them: such a variable can name another
// provider, host, key, config file, or system prompt. It also drops each of
// gooseThinkingEnv. The key of each provider that the adapter selects is the
// secret.
func gooseEnvironment(env []string, _ Route, secret, pathRoot string) []string {
	out := make([]string, 0, len(env)+6)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "GOOSE_") || strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "ANTHROPIC_") ||
			slices.Contains(gooseThinkingEnv, key) {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, goosePathRootEnv+"="+pathRoot, gooseNoKeyringEnv+"=1",
		"ANTHROPIC_API_KEY="+secret, "OPENAI_API_KEY="+secret)
}

// The goose driver of Spec 091, "The provider goose": `goose run` takes a
// recipe of the attempt that holds the prompt, the system text, the
// extensions, and the schema, and writes one JSON event per line.

const (
	// gooseRecipeFile names the recipe of an attempt.
	gooseRecipeFile = "recipe.json"
	// gooseSkillsDir is the folder of the skills of the user below HOME, and
	// so below the agent directory, which is HOME when a skill is mounted.
	gooseSkillsDir = ".agents/skills"
	// gooseMaxToolName is the longest tool name that goose passes to a model
	// as it is. goose cuts a longer name and adds a hash to it.
	gooseMaxToolName = 64
	// gooseCallCeilingSec is the time limit of goose for a request to a
	// loopback MCP server with no CallTimeout: one year.
	gooseCallCeilingSec = 365 * 24 * 60 * 60
	// gooseSystemDir is the folder of the configuration of the system that
	// goose reads on Linux and macOS, whatever its GOOSE_PATH_ROOT, and
	// gooseSystemConfig that configuration.
	gooseSystemDir    = "/etc/goose"
	gooseSystemConfig = gooseSystemDir + "/config.yaml"
)

// gooseTools are the built-in tools of goose: the tools of its platform
// extension developer.
var gooseTools = ToolControl{Builtin: map[string][]string{"write": {"write"}, "edit": {"edit"}}}

// gooseAgentEnv are the variables of every attempt of goose beyond those of
// its adapter.
var gooseAgentEnv = []string{
	// goose runs each tool call and asks no one.
	"GOOSE_MODE=auto",
	// No hint file, such as AGENTS.md or .goosehints, reaches the model.
	"CONTEXT_FILE_NAMES=[]",
	// goose asks the model for no title of the session.
	"GOOSE_DISABLE_SESSION_NAMING=true",
}

// errGooseOnWindows refuses a step of goose in a process on Windows, where
// goose looks for the skills of the user in the profile folder, whatever
// HOME holds.
var errGooseOnWindows = errors.New(`agent.run: this version of Dagu does not run the provider "goose" on Windows`)

// checkGooseWindows is the Preflight of goose: it fails a step of goose
// before its CLI starts on Windows.
func checkGooseWindows() error {
	if runtime.GOOS == "windows" {
		return errGooseOnWindows
	}
	return nil
}

// checkGooseHost is the HostCheck of goose: goose reads the configuration of
// the system beside its own config, and a key of it that no variable of the
// attempt sets, such as a lead model or a system prompt file, can change
// the model route or the instructions of the CLI.
func checkGooseHost() error {
	if _, err := os.Lstat(gooseSystemConfig); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("goose reads %s of the host, which can change the model route or the instructions of the CLI; a goose step on a model connection does not run while it exists", gooseSystemConfig)
	}
	return nil
}

// gooseCommand is the Command of goose: `goose run` with the recipe of the
// attempt, in a read-only file of its own. The prompt is in the recipe, so a
// prompt that starts with "-" is never an option. HOME is the agent
// directory when a skill is mounted, and the empty config directory of the
// attempt otherwise, so goose finds no skill of the user.
func gooseCommand(in Input) (Command, error) {
	recipe, err := gooseRecipeOf(in)
	if err != nil {
		return Command{}, err
	}
	path, err := in.Files.ReadOnly(gooseRecipeFile, recipe)
	if err != nil {
		return Command{}, fmt.Errorf("write the recipe of goose: %w", err)
	}
	args := slices.Concat([]string{"run"}, in.Args, []string{"--no-session", "--output-format", "stream-json", "--recipe", path})
	if in.Model != "" {
		args = append(args, "--"+gooseModelFlag, in.Model)
	}
	if in.MaxTurns != nil {
		args = append(args, "--max-turns", strconv.Itoa(*in.MaxTurns))
	}
	home := in.ConfigDir
	if in.AgentDir != "" {
		home = in.AgentDir
	}
	return Command{Args: args, Env: append(slices.Clone(gooseAgentEnv), "HOME="+home)}, nil
}

// gooseRecipe is the recipe of an attempt.
type gooseRecipe struct {
	Version     string `json:"version"`
	Title       string `json:"title"`
	Description string `json:"description"`
	// Instructions is the system text, which goose adds to its own.
	Instructions string `json:"instructions,omitempty"`
	Prompt       string `json:"prompt"`
	// Extensions are all the extensions of the attempt. An empty list, unlike
	// none, also keeps out each extension of the profile of goose.
	Extensions []gooseExtension `json:"extensions"`
	Response   *gooseResponse   `json:"response,omitempty"`
}

// gooseExtension is an extension of a recipe: the platform extension
// developer with the built-in tools of the step, or a loopback MCP server.
type gooseExtension struct {
	Type string `json:"type"`
	Name string `json:"name"`
	// AvailableTools are the only tools of the extension that the model
	// gets.
	AvailableTools []string `json:"available_tools,omitempty"`
	URI            string   `json:"uri,omitempty"`
	// Headers hold the secret of the server.
	Headers map[string]string `json:"headers,omitempty"`
	// Timeout is the time limit of goose for a request to the server, in
	// seconds.
	Timeout int64 `json:"timeout,omitempty"`
}

// gooseResponse asks goose for a structured result: the model returns it
// through the tool final_output, which checks it against JSONSchema.
type gooseResponse struct {
	JSONSchema json.RawMessage `json:"json_schema"`
}

// gooseRecipeOf returns the recipe of in as JSON, which the YAML reader of
// goose reads.
func gooseRecipeOf(in Input) ([]byte, error) {
	recipe := gooseRecipe{
		Version:      "1.0.0",
		Title:        "Dagu agent.run",
		Description:  "An attempt of an agent.run step of Dagu",
		Instructions: in.System,
		Prompt:       in.Prompt,
		Extensions:   []gooseExtension{},
	}
	if in.Tools != nil {
		if tools := gooseTools.Settings(in.Tools.Builtin); len(tools) > 0 {
			recipe.Extensions = append(recipe.Extensions,
				gooseExtension{Type: "platform", Name: "developer", AvailableTools: tools})
		}
	}
	for _, server := range in.Servers {
		limit := int64(gooseCallCeilingSec)
		if server.CallTimeout > 0 {
			limit = int64(math.Ceil(server.CallTimeout.Seconds()))
		}
		recipe.Extensions = append(recipe.Extensions, gooseExtension{
			Type: "streamable_http", Name: server.Name, URI: server.URL,
			Headers: map[string]string{"Authorization": "Bearer " + server.Secret},
			Timeout: limit,
		})
	}
	if in.SchemaJSON != "" {
		recipe.Response = &gooseResponse{JSONSchema: json.RawMessage(in.SchemaJSON)}
	}
	doc, err := json.Marshal(recipe)
	if err != nil {
		return nil, fmt.Errorf("encode the recipe of goose: %w", err)
	}
	return gooseEscapeBraces(doc), nil
}

// gooseEscapeBraces returns doc, a compact JSON document, with each "{" of
// its strings as the escape \u007b. goose renders the whole recipe as a
// template before it reads it, and each template tag starts with "{".
// Outside the strings, a "{" of compact JSON comes before `"` or "}", which
// starts no tag.
func gooseEscapeBraces(doc []byte) []byte {
	out := make([]byte, 0, len(doc))
	inString, escaped := false, false
	for _, c := range doc {
		switch {
		case escaped:
			escaped = false
		case inString && c == '\\':
			escaped = true
		case c == '"':
			inString = !inString
		case inString && c == '{':
			out = append(out, `\u007b`...)
			continue
		}
		out = append(out, c)
	}
	return out
}

// gooseToolPrefix is the Prefix of goose, which names a tool of an extension
// <extension>__<tool>.
func gooseToolPrefix(server string) string {
	return server + "__"
}
