package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of pi. Its prompt is the argument after "--". It reads
// the provider dagu from the models.json of PI_CODING_AGENT_DIR and its MCP
// servers from the mcp.json there, as pi does, and gives a server only to
// an attempt that loads the MCP extension and names the tools of the
// server in --tools.
var cli dialect = pi{}

// pi is the dialect of pi: the relay is the provider dagu of models.json
// with the key of the variable that its apiKey names, the MCP servers are
// those of mcp.json with their headers expanded from the environment, and
// the stream is that of --mode json, which ends with exit code 0 also when
// the last model request failed.
type pi struct{}

func (pi) start(int) string {
	at := slices.Index(os.Args, "--")
	if at < 0 || at+1 >= len(os.Args) {
		check(fmt.Errorf("no prompt after -- in %q", os.Args[1:]))
	}
	return os.Args[at+1]
}

func (pi) server(name string) (string, headers) {
	if argValue("--extension") != "builtin:mcp" {
		check(fmt.Errorf("pi loads no MCP extension in %q", os.Args[1:]))
	}
	if !slices.Contains(strings.Split(argValue("--tools"), ","), "mcp__"+name+"__*") {
		check(fmt.Errorf("pi drops the tools of the MCP server %q with %q", name, os.Args[1:]))
	}
	var config struct {
		MCPServers map[string]struct {
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	readAgentFile("mcp.json", &config)
	server, ok := config.MCPServers[name]
	if !ok {
		check(fmt.Errorf("no MCP server %q in mcp.json", name))
	}
	header := headers{}
	for key, value := range server.Headers {
		header[key] = envReference.ReplaceAllStringFunc(value, func(ref string) string {
			return os.Getenv(envReference.FindStringSubmatch(ref)[1])
		})
	}
	return server.URL, header
}

func (pi) send() int {
	var config struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			API     string `json:"api"`
			APIKey  string `json:"apiKey"`
		} `json:"providers"`
	}
	readAgentFile("models.json", &config)
	dagu, ok := config.Providers["dagu"]
	if !ok || argValue("--provider") != "dagu" {
		check(fmt.Errorf("pi selects no provider dagu of models.json with %q", os.Args[1:]))
	}
	key := os.Getenv(strings.TrimPrefix(dagu.APIKey, "$"))
	model := argValue("--model")
	header := http.Header{}
	switch dagu.API {
	case "anthropic-messages":
		header.Set("X-Api-Key", key)
		header.Set("Anthropic-Version", "2023-06-01")
		return post(dagu.BaseURL+"/v1/messages", header, map[string]any{
			"model": model, "max_tokens": 16, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "openai-responses":
		header.Set("Authorization", "Bearer "+key)
		return post(dagu.BaseURL+"/responses", header, map[string]any{"model": model, "input": "contract"})
	case "openai-completions":
		header.Set("Authorization", "Bearer "+key)
		return post(dagu.BaseURL+"/chat/completions", header, map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	}
	check(fmt.Errorf("unknown api %q in models.json", dagu.API))
	return 0
}

func (pi) answer(text string, calls []toolCall) {
	lines := []string{session, agentStart, turnStart, userMessage}
	if len(calls) > 0 {
		var parts []string
		for n, call := range calls {
			parts = append(parts, fmt.Sprintf(`{"type":"toolCall","id":"call_%d","name":"mcp__%s__%s","arguments":{}}`, n, call.server, call.tool))
		}
		lines = append(lines, assistantMessage(strings.Join(parts, ","), "toolUse", ""))
		for n, call := range calls {
			lines = append(lines,
				fmt.Sprintf(`{"type":"tool_execution_start","toolCallId":"call_%d","toolName":"mcp__%s__%s","args":{}}`, n, call.server, call.tool),
				fmt.Sprintf(`{"type":"tool_execution_end","toolCallId":"call_%d","toolName":"mcp__%s__%s","result":{"content":[{"type":"text","text":"ok"}]},"isError":false}`, n, call.server, call.tool))
		}
		lines = append(lines, turnStart)
	}
	data, err := json.Marshal(text)
	check(err)
	lines = append(lines, assistantMessage(`{"type":"text","text":`+string(data)+`}`, "stop", ""), agentEnd, settled)
	emit(0, lines...)
}

// failed prints the assistant message of a model request that got status.
// pi exits with 0 in JSON mode.
func (pi) failed(status int) {
	emit(0, session, agentStart, turnStart, userMessage,
		assistantMessage("", "error", fmt.Sprintf(`,"errorMessage":"%d: model request failed"`, status)), agentEnd, settled)
}

// turns sends model turns until the relay refuses one: pi keeps no limit of
// its own.
func (pi) turns() { relayTurns() }

func (pi) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// envReference is a reference ${NAME} to a variable in a header of
// mcp.json.
var envReference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// readAgentFile decodes the file name of the agent folder into v.
func readAgentFile(name string, v any) {
	data, err := fileutil.ReadFile(filepath.Join(os.Getenv("PI_CODING_AGENT_DIR"), name))
	check(err)
	check(json.Unmarshal(data, v))
}

// Lines of the stream.
const (
	session     = `{"type":"session","version":3,"id":"01a274c9-8eba-70d8-95f7-6e227f9ba19d","timestamp":"2026-12-14T13:41:36.058Z","cwd":"/work"}`
	agentStart  = `{"type":"agent_start"}`
	turnStart   = `{"type":"turn_start"}`
	userMessage = `{"type":"message_end","message":{"role":"user","content":[{"type":"text","text":"contract"}],"timestamp":1797255696084}}`
	agentEnd    = `{"type":"agent_end","messages":[],"willRetry":false}`
	settled     = `{"type":"agent_settled","aborted":false}`
)

// assistantMessage is the line of an assistant message with the parts of
// content that ended with stopReason, and extra fields. A failed request
// reports no tokens.
func assistantMessage(content, stopReason, extra string) string {
	input, output := 333, 11
	if stopReason == "error" {
		input, output = 0, 0
	}
	return `{"type":"message_end","message":{"role":"assistant","content":[` + content + `],"api":"anthropic-messages","provider":"dagu","model":"claude-sonnet-4-6",` +
		fmt.Sprintf(`"usage":{"input":%d,"output":%d,"cacheRead":0,"cacheWrite":0,"totalTokens":%d,`, input, output, input+output) +
		`"cost":{"input":0,"output":0,"cacheRead":0,"cacheWrite":0,"total":0}},"stopReason":"` + stopReason + `","timestamp":1797255696095` + extra + `}}`
}
