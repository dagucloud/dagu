package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of the GitHub Copilot CLI. Its prompt is its stdin, which
// it reads to the end. It reads its MCP servers from the file of
// --additional-mcp-config, as copilot does, and gives a server only to an
// attempt that allows the server with --allow-tool and names a tool of it in
// --available-tools.
var cli dialect = &copilot{}

// copilot is the dialect of the GitHub Copilot CLI: the relay is the
// provider of the COPILOT_PROVIDER_ variables with the key
// COPILOT_PROVIDER_API_KEY, the MCP servers are those of the file of
// --additional-mcp-config, and the stream is that of --output-format json,
// which reports the MCP servers before the first model request and ends
// with the event result.
type copilot struct {
	servers map[string]copilotServer
}

// copilotServer is a server of the MCP config of an attempt.
type copilotServer struct {
	URL     string  `json:"url"`
	Headers headers `json:"headers"`
}

func (c *copilot) start(int) string {
	if argValue("--output-format") != "json" {
		check(fmt.Errorf("no --output-format json in %q", os.Args[1:]))
	}
	if path, ok := strings.CutPrefix(argValue("--additional-mcp-config"), "@"); ok {
		data, err := fileutil.ReadFile(path)
		check(err)
		var config struct {
			MCPServers map[string]copilotServer `json:"mcpServers"`
		}
		check(json.Unmarshal(data, &config))
		c.servers = config.MCPServers
	}
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	return string(prompt)
}

func (c *copilot) server(name string) (string, headers) {
	server, ok := c.servers[name]
	if !ok {
		check(fmt.Errorf("no MCP server %q in the file of --additional-mcp-config", name))
	}
	if !slices.Contains(flagValues("--allow-tool"), name) {
		check(fmt.Errorf("copilot asks to call the tools of %q with %q", name, os.Args[1:]))
	}
	tools := strings.Split(flagValue("--available-tools"), ",")
	if !slices.ContainsFunc(tools, func(tool string) bool { return strings.HasPrefix(tool, name+"-") }) {
		check(fmt.Errorf("copilot offers no tool of %q with %q", name, os.Args[1:]))
	}
	return server.URL, server.Headers
}

func (*copilot) send() int {
	baseURL, key := os.Getenv("COPILOT_PROVIDER_BASE_URL"), os.Getenv("COPILOT_PROVIDER_API_KEY")
	model := flagValue("--model")
	header := http.Header{}
	switch provider := os.Getenv("COPILOT_PROVIDER_TYPE") + "/" + os.Getenv("COPILOT_PROVIDER_WIRE_API"); provider {
	case "anthropic/":
		header.Set("X-Api-Key", key)
		header.Set("Anthropic-Version", "2023-06-01")
		return post(baseURL+"/v1/messages", header, map[string]any{
			"model": model, "max_tokens": 16, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "openai/responses":
		header.Set("Authorization", "Bearer "+key)
		return post(baseURL+"/responses", header, map[string]any{"model": model, "input": "contract"})
	case "openai/completions":
		header.Set("Authorization", "Bearer "+key)
		return post(baseURL+"/chat/completions", header, map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	default:
		check(fmt.Errorf("unknown provider %q", provider))
		return 0
	}
}

func (c *copilot) answer(text string, calls []toolCall) {
	lines := []string{c.serversLoaded()}
	for n, call := range calls {
		lines = append(lines,
			fmt.Sprintf(`{"type":"assistant.message","data":{"content":"","toolRequests":[{"toolCallId":"call_%d","name":"%s-%s","arguments":{},"mcpServerName":%q,"mcpToolName":%q}]}}`,
				n, call.server, call.tool, call.server, call.tool),
			fmt.Sprintf(`{"type":"tool.execution_start","data":{"toolCallId":"call_%d","toolName":"%s-%s","arguments":{},"mcpServerName":%q,"mcpToolName":%q}}`,
				n, call.server, call.tool, call.server, call.tool),
			fmt.Sprintf(`{"type":"tool.execution_complete","data":{"toolCallId":"call_%d","success":true,"result":{"content":"ok"}}}`, n))
	}
	content, err := json.Marshal(text)
	check(err)
	lines = append(lines, `{"type":"assistant.message","data":{"content":`+string(content)+`,"toolRequests":[]}}`, resultOK)
	emit(0, lines...)
}

// failed prints the event session.error that copilot writes after its
// retries of a model request that got status, and exits with 1.
func (c *copilot) failed(status int) {
	errorType := "query"
	switch status {
	case http.StatusUnauthorized:
		errorType = "authentication"
	case http.StatusTooManyRequests:
		errorType = "rate_limit"
	}
	emit(1, c.serversLoaded(),
		fmt.Sprintf(`{"type":"session.error","data":{"errorType":%q,"message":"model request failed","statusCode":%d}}`, errorType, status),
		resultFailed)
}

// turns sends model turns until the relay refuses one: copilot keeps no
// limit of its own.
func (*copilot) turns() { relayTurns() }

func (*copilot) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// serversLoaded is the report of the MCP servers of the attempt, each
// connected.
func (c *copilot) serversLoaded() string {
	servers := []string{`{"name":"github-mcp-server","status":"disabled"}`}
	for name := range c.servers {
		servers = append(servers, fmt.Sprintf(`{"name":%q,"status":"connected"}`, name))
	}
	return `{"type":"session.mcp_servers_loaded","ephemeral":true,"data":{"servers":[` + strings.Join(servers, ",") + `]}}`
}

// Lines of the stream.
const (
	resultOK     = `{"type":"result","exitCode":0,"usage":{"premiumRequests":0}}`
	resultFailed = `{"type":"result","exitCode":1,"usage":{"premiumRequests":0}}`
)

// flagValue returns the value of the last --name=<value> of the
// arguments, or "".
func flagValue(name string) string {
	values := flagValues(name)
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}

// flagValues returns the values of each --name=<value> of the arguments.
func flagValues(name string) []string {
	var values []string
	for _, arg := range os.Args[1:] {
		if value, ok := strings.CutPrefix(arg, name+"="); ok {
			values = append(values, value)
		}
	}
	return values
}
