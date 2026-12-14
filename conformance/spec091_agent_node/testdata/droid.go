package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of droid. Its prompt is its stdin. It reads the custom
// models from the settings.json of the .factory folder of
// FACTORY_HOME_OVERRIDE and its MCP servers from the mcp.json there, as
// droid does, and gives a server only to an attempt that selects it in
// --only-tools.
var cli dialect = droid{}

// droid is the dialect of droid: the relay is the custom model that --model
// selects, with the key of the variable that its apiKey names, the MCP
// servers are those of mcp.json with their headers expanded from the
// environment, and the stream is that of --output-format stream-json, which
// ends with an event completion or an event error of the source cli.
type droid struct{}

func (droid) start(int) string {
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	return string(prompt)
}

func (droid) server(name string) (string, headers) {
	if !slices.Contains(strings.Split(argValue("--only-tools"), ","), "MCP:"+name) {
		check(fmt.Errorf("droid drops the tools of the MCP server %q with %q", name, os.Args[1:]))
	}
	var config struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	readFactoryFile("mcp.json", &config)
	server, ok := config.MCPServers[name]
	if !ok {
		check(fmt.Errorf("no MCP server %q in mcp.json", name))
	}
	header := headers{}
	for key, value := range server.Headers {
		header[key] = expandEnv(value)
	}
	return server.URL, header
}

// customModel is a custom model of settings.json.
type customModel struct {
	ID       string `json:"id"`
	Model    string `json:"model"`
	Provider string `json:"provider"`
	BaseURL  string `json:"baseUrl"`
	APIKey   string `json:"apiKey"`
}

func (droid) send() int {
	var config struct {
		CustomModels []customModel `json:"customModels"`
	}
	readFactoryFile("settings.json", &config)
	at := slices.IndexFunc(config.CustomModels, func(m customModel) bool { return m.ID == argValue("--model") })
	if at < 0 {
		check(fmt.Errorf("droid selects no custom model of settings.json with %q", os.Args[1:]))
	}
	model := config.CustomModels[at]
	key := expandEnv(model.APIKey)
	header := http.Header{}
	switch model.Provider {
	case "anthropic":
		header.Set("X-Api-Key", key)
		header.Set("Anthropic-Version", "2023-06-01")
		return post(model.BaseURL+"/v1/messages", header, map[string]any{
			"model": model.Model, "max_tokens": 16, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "openai":
		header.Set("Authorization", "Bearer "+key)
		return post(model.BaseURL+"/responses", header, map[string]any{"model": model.Model, "input": "contract"})
	case "generic-chat-completion-api":
		header.Set("Authorization", "Bearer "+key)
		return post(model.BaseURL+"/chat/completions", header, map[string]any{
			"model": model.Model, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	}
	check(fmt.Errorf("unknown provider %q in settings.json", model.Provider))
	return 0
}

// answer prints the stream of an agent that loads the tools of calls with
// ToolSearch, as droid offers them, calls each one, and answers text.
func (droid) answer(text string, calls []toolCall) {
	lines := []string{droidInit, droidUserMessage}
	if len(calls) > 0 {
		var names []string
		for _, call := range calls {
			names = append(names, call.server+"__"+call.tool)
		}
		lines = append(lines,
			fmt.Sprintf(`{"type":"tool_call","id":"call_search","messageId":"m0","toolId":"ToolSearch","toolName":"ToolSearch","parameters":{"query":"select:%s"},"timestamp":1797268823712,"session_id":"s"}`, strings.Join(names, ",")),
			fmt.Sprintf(`{"type":"tool_result","id":"call_search","messageId":"m1","toolId":"ToolSearch","isError":false,"value":"Loaded %d tool(s): %s","timestamp":1797268823717,"session_id":"s"}`, len(names), strings.Join(names, ", ")))
		for n, name := range names {
			lines = append(lines,
				fmt.Sprintf(`{"type":"tool_call","id":"call_%d","messageId":"m2","toolId":"%s","toolName":"%s","parameters":{},"timestamp":1797268823730,"session_id":"s"}`, n, name, name),
				fmt.Sprintf(`{"type":"tool_result","id":"call_%d","messageId":"m3","toolId":"%s","isError":false,"value":"ok","timestamp":1797268823734,"session_id":"s"}`, n, name))
		}
	}
	data, err := json.Marshal(text)
	check(err)
	turns := 1 + min(len(calls), 1) + len(calls)
	lines = append(lines,
		`{"type":"message","role":"assistant","id":"m4","text":`+string(data)+`,"timestamp":1797268823762,"session_id":"s"}`,
		`{"type":"completion","finalText":`+string(data)+fmt.Sprintf(`,"numTurns":%d,"turnAssistantMessageCount":%d,"durationMs":163,"session_id":"s","timestamp":1797268823766,"usage":`, turns, turns)+
			droidUsage(111*turns, 7*turns, turns)+`,"child_usage":`+droidUsage(0, 0, 0)+`}`)
	emit(0, lines...)
}

// droidErrorCodes are the error codes of droid for a failed model request
// by its status.
var droidErrorCodes = map[int]string{
	http.StatusBadRequest:          "invalid_request",
	http.StatusUnauthorized:        "auth_error",
	http.StatusTooManyRequests:     "rate_limit",
	http.StatusInternalServerError: "overloaded",
}

// failed prints the events error of a model request that got status, and
// exits with 1.
func (droid) failed(status int) {
	code, ok := droidErrorCodes[status]
	if !ok {
		check(fmt.Errorf("no error code of droid for the status %d", status))
	}
	message := fmt.Sprintf("BYOK Error: %d model request failed", status)
	emit(1, droidInit, droidUserMessage,
		fmt.Sprintf(`{"type":"error","source":"agent_loop","message":%q,"error_code":%q,"timestamp":1797268824256,"session_id":"s"}`, message, code),
		fmt.Sprintf(`{"type":"error","source":"cli","message":%q,"error_code":%q,"turnAssistantMessageCount":0,"timestamp":1797268824260,"session_id":"s","usage":%s,"child_usage":%s}`,
			message, code, droidUsage(0, 0, 0), droidUsage(0, 0, 0)))
}

// turns sends model turns until the relay refuses one: droid keeps no limit
// of its own.
func (droid) turns() { relayTurns() }

func (droid) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// envReference is a reference ${NAME} to a variable in a key of
// settings.json or a header of mcp.json.
var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnv returns value with each reference to a variable replaced by its
// value.
func expandEnv(value string) string {
	return envReference.ReplaceAllStringFunc(value, func(ref string) string {
		return os.Getenv(envReference.FindStringSubmatch(ref)[1])
	})
}

// readFactoryFile decodes the file name of the .factory folder of the home
// of droid into v.
func readFactoryFile(name string, v any) {
	data, err := fileutil.ReadFile(filepath.Join(os.Getenv("FACTORY_HOME_OVERRIDE"), ".factory", name))
	check(err)
	check(json.Unmarshal(data, v))
}

// Lines of the stream.
const (
	droidInit        = `{"type":"system","subtype":"init","cwd":"/work","session_id":"s","tools":["Read","LS","Execute","Edit","Grep","Glob","Create","ToolSearch"],"model":"custom:contract-model","reasoning_effort":"none"}`
	droidUserMessage = `{"type":"message","role":"user","id":"m","text":"contract","timestamp":1797268823687,"session_id":"s"}`
)

// droidUsage is the usage of an attempt of calls model requests.
func droidUsage(input, output, calls int) string {
	byModel := "{}"
	if calls > 0 {
		byModel = fmt.Sprintf(`{"custom:contract-model":{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"model_calls":%d}}`, input, output, calls)
	}
	return fmt.Sprintf(`{"input_tokens":%d,"output_tokens":%d,"cache_read_input_tokens":0,"cache_creation_input_tokens":0,"factory_credits":0,"thinking_tokens":0,"by_model":%s}`, input, output, byModel)
}
