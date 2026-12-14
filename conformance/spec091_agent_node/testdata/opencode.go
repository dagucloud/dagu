package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of opencode. Its prompt is the whole stdin. It reads the
// provider dagu from OPENCODE_CONFIG_CONTENT and its MCP servers from the
// file of OPENCODE_CONFIG, as opencode does, and gives the agent dagu of
// that file only a tool that a permission of the agent allows.
var cli dialect = opencode{}

// opencode is the dialect of opencode: the relay is the provider dagu with
// the key of the variable that its apiKey names, the MCP servers are those
// of the config of the attempt with their headers expanded from the
// environment, and the stream is that of --format json, which ends with
// exit code 1 after an event error.
type opencode struct{}

// openCodeServers are the keys of the loopback MCP servers in the config of
// the attempt.
var openCodeServers = map[string]string{"dagu": "dagu", "dagu_gateway": "dagu-gateway"}

// openCodeRule is a permission of an agent of opencode.
type openCodeRule struct {
	Action string `json:"action"`
	Effect string `json:"effect"`
}

func (opencode) start(int) string {
	if !slices.Contains(os.Args, "--standalone") || argValue("--agent") != "dagu" || argValue("--format") != "json" {
		check(fmt.Errorf("opencode runs no agent dagu by itself with %q", os.Args[1:]))
	}
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	return string(prompt)
}

func (opencode) server(name string) (string, headers) {
	var config struct {
		Agents struct {
			Dagu struct {
				Permissions []openCodeRule `json:"permissions"`
			} `json:"dagu"`
		} `json:"agents"`
		MCP struct {
			Servers map[string]struct {
				URL      string            `json:"url"`
				Headers  map[string]string `json:"headers"`
				Codemode bool              `json:"codemode"`
			} `json:"servers"`
		} `json:"mcp"`
	}
	data, err := fileutil.ReadFile(os.Getenv("OPENCODE_CONFIG"))
	check(err)
	check(json.Unmarshal(data, &config))
	key := openCodeServers[name]
	server, ok := config.MCP.Servers[key]
	if !ok || server.Codemode {
		check(fmt.Errorf("no MCP server %q for the model in the config of the attempt", key))
	}
	if !slices.ContainsFunc(config.Agents.Dagu.Permissions, func(rule openCodeRule) bool {
		return rule.Effect == "allow" && strings.HasPrefix(rule.Action, key+"_")
	}) {
		check(fmt.Errorf("the agent dagu may call no tool of the MCP server %q", key))
	}
	header := headers{}
	for name, value := range server.Headers {
		header[name] = expandEnv(value)
	}
	return server.URL, header
}

func (opencode) send() int {
	var config struct {
		Providers map[string]struct {
			Package  string `json:"package"`
			Settings struct {
				BaseURL string `json:"baseURL"`
				APIKey  string `json:"apiKey"`
			} `json:"settings"`
		} `json:"providers"`
	}
	check(json.Unmarshal([]byte(os.Getenv("OPENCODE_CONFIG_CONTENT")), &config))
	dagu, ok := config.Providers["dagu"]
	provider, ref, _ := strings.Cut(argValue("--model"), "/")
	if !ok || provider != "dagu" {
		check(fmt.Errorf("opencode selects no provider dagu of its config with %q", os.Args[1:]))
	}
	model, _, _ := strings.Cut(ref, "#")
	key := expandEnv(dagu.Settings.APIKey)
	header := http.Header{}
	switch dagu.Package {
	case "@ai-sdk/anthropic":
		header.Set("X-Api-Key", key)
		header.Set("Anthropic-Version", "2023-06-01")
		return post(dagu.Settings.BaseURL+"/messages", header, map[string]any{
			"model": model, "max_tokens": 16, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "@ai-sdk/openai-compatible":
		header.Set("Authorization", "Bearer "+key)
		return post(dagu.Settings.BaseURL+"/chat/completions", header, map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	}
	check(fmt.Errorf("unknown package %q of the provider dagu", dagu.Package))
	return 0
}

// answer prints a step that makes calls, when there are any, and then a
// step that answers text. Each step is an assistant message of its own.
func (opencode) answer(text string, calls []toolCall) {
	var lines []string
	if len(calls) > 0 {
		lines = append(lines, stepStart("msg_1"))
		for n, call := range calls {
			lines = append(lines, fmt.Sprintf(`{"type":"tool_use","timestamp":1797268425007,"sessionID":"ses_1","part":{"partID":"prt_%d","sessionID":"ses_1","messageID":"msg_1","type":"tool","id":"toolu_%d","tool":"%s_%s","state":{"status":"completed","input":{},"output":"ok"}}}`,
				n, n, openCodeServers[call.server], call.tool))
		}
		lines = append(lines, stepFinish("msg_1", "tool-calls"))
	}
	data, err := json.Marshal(text)
	check(err)
	lines = append(lines, stepStart("msg_2"),
		`{"type":"text","timestamp":1797268425017,"sessionID":"ses_1","part":{"id":"prt_text","sessionID":"ses_1","messageID":"msg_2","type":"text","text":`+string(data)+`}}`,
		stepFinish("msg_2", "stop"))
	emit(0, lines...)
}

// failed prints the event error of a model request that got status.
func (opencode) failed(status int) {
	kind := map[int]string{
		http.StatusBadRequest: "provider.invalid-request", http.StatusUnauthorized: "provider.auth",
		http.StatusTooManyRequests: "provider.rate-limit",
	}[status]
	if kind == "" {
		kind = "provider.internal"
	}
	emit(1, stepStart("msg_1"), fmt.Sprintf(`{"type":"error","timestamp":1797268424565,"sessionID":"ses_1","error":{"type":"%s","message":"model request failed","status":%d}}`, kind, status))
}

// turns sends model turns until the relay refuses one: the steps limit of
// opencode ends a run with no sign in its stream.
func (opencode) turns() { relayTurns() }

func (opencode) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// envReference is a reference {env:NAME} to a variable in a config of
// opencode.
var envReference = regexp.MustCompile(`\{env:([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnv replaces each reference of value to a variable with its value.
func expandEnv(value string) string {
	return envReference.ReplaceAllStringFunc(value, func(ref string) string {
		return os.Getenv(envReference.FindStringSubmatch(ref)[1])
	})
}

// stepStart is the line that starts the step of the assistant message id.
func stepStart(id string) string {
	return `{"type":"step_start","timestamp":1797268425001,"sessionID":"ses_1","part":{"id":"prt_start_` + id + `","sessionID":"ses_1","messageID":"` + id + `","type":"step-start"}}`
}

// stepFinish is the line that ends the step of the assistant message id for
// reason, with its tokens.
func stepFinish(id, reason string) string {
	return `{"type":"step_finish","timestamp":1797268425008,"sessionID":"ses_1","part":{"id":"prt_finish_` + id + `","sessionID":"ses_1","messageID":"` + id + `","type":"step-finish","reason":"` + reason +
		`","cost":0,"tokens":{"input":333,"output":11,"reasoning":0,"cache":{"read":0,"write":0}}}}`
}
