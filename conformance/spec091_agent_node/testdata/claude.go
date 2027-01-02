package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// cli is the fake of Claude Code. Beyond the records of every fake, it
// writes a copy of its MCP config to mcp.<n>.json with the mode of the file
// in mcp.<n>.mode, and the skills of the folder skills of its config
// directory to mounted.txt, with that directory in skills_dir.txt and a copy
// of the SKILL.md of each skill in mounted-<name>.md. It writes the folder of
// its sign-in to sign_in.<n>.txt. Its prompt is its stdin, which it records to
// stdin.<n>.txt.
var cli dialect = &claude{}

// claude is the dialect of Claude Code: the MCP config is the file of
// --mcp-config, the relay is ANTHROPIC_BASE_URL with the key
// ANTHROPIC_API_KEY, and the stream is that of --output-format stream-json.
type claude struct {
	config mcpConfig
}

func (c *claude) start(n int) string {
	c.config = copyMCPConfig(n)
	readSkills(os.Getenv("CLAUDE_CONFIG_DIR"))
	record(n, "sign_in", os.Getenv("CLAUDE_SECURESTORAGE_CONFIG_DIR"))
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	record(n, "stdin", string(prompt))
	return string(prompt)
}

func (c *claude) server(name string) (string, headers) {
	server := c.config.MCPServers[name]
	return server.URL, server.Headers
}

func (*claude) send() int {
	header := http.Header{}
	header.Set("X-Api-Key", os.Getenv("ANTHROPIC_API_KEY"))
	header.Set("Anthropic-Version", "2023-06-01")
	return post(os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages", header, map[string]any{
		"model": argValue("--model"), "max_tokens": 16,
		"messages": []map[string]string{{"role": "user", "content": "contract"}},
	})
}

func (c *claude) answer(text string, calls []toolCall) {
	var servers []string
	for name := range c.config.MCPServers {
		servers = append(servers, fmt.Sprintf(`{"name":%q,"status":"connected"}`, name))
	}
	fmt.Printf(`{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[%s]}`+"\n", strings.Join(servers, ","))
	for _, call := range calls {
		fmt.Printf(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__%s__%s"}]}}`+"\n", call.server, call.tool)
	}
	result, err := json.Marshal(text)
	check(err)
	emit(0, `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":`+string(result)+`}`)
}

func (*claude) failed(status int) {
	emit(1, initLine, fmt.Sprintf(`{"type":"result","subtype":"success","is_error":true,"api_error_status":%d,"result":"API Error"}`, status))
}

// turns ends the attempt as the CLI does at the limit of --max-turns.
func (*claude) turns() {
	if argValue("--max-turns") == "" {
		check(fmt.Errorf("no --max-turns in %q", os.Args[1:]))
	}
	emit(1, initLine, `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":1}`)
}

func (c *claude) play(scenario string, n int) {
	play(scenario, n, c.config)
}

// Lines of the stream.
const (
	initLine  = `{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[]}`
	initDagu  = `{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[{"name":"dagu","status":"connected"}]}`
	initNoDag = `{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[{"name":"dagu","status":"failed"}]}`
	initGate  = `{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[{"name":"dagu_gateway","status":"connected"}]}`
	done      = `{"type":"result","subtype":"success","is_error":false,"num_turns":1,"result":"done"}`
)

// play prints the stream of scenario and exits with its code. config is the
// MCP config of the attempt.
func play(scenario string, n int, config mcpConfig) {
	switch scenario {
	case "quiet":
		emit(0, initLine, done)
	case "text":
		// Each name of tool_calls once, a line that is not JSON, and a result
		// text that looks like JSON, with spacing that a re-encoding would
		// change.
		emit(0, initLine,
			`this line is not JSON`,
			`{"type":"assistant","message":{"content":[`+
				`{"type":"tool_use","name":"Read"},{"type":"tool_use","name":"Grep"},{"type":"tool_use","name":"Glob"},`+
				`{"type":"tool_use","name":"Bash"},{"type":"tool_use","name":"mcp__dagu_gateway__docs__search"},`+
				`{"type":"tool_use","name":"WebFetch"},{"type":"tool_use","name":"StructuredOutput"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"{ \"verdict\" :  \"from the text\" }"}`)
	case "typed":
		emit(0, initLine,
			`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"done","structured_output":{"verdict":"accept"}}`)
	case "duplicate":
		emit(0, initLine, `{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"accept","verdict":"reject"}}`)
	case "unknown":
		emit(0, initLine, `{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"accept","extra":1}}`)
	case "mismatch":
		emit(0, initLine, `{"type":"result","subtype":"success","is_error":false,"structured_output":{"verdict":"maybe"}}`)
	case "untyped":
		emit(0, initLine, `{"type":"result","subtype":"success","is_error":false,"result":"{\"verdict\":\"accept\"}"}`)
	case "retries":
		emit(1, initLine, `{"type":"result","subtype":"error_max_structured_output_retries","is_error":true}`)
	case "auth":
		emit(1, initLine,
			`{"type":"assistant","error":"authentication_failed","message":{"content":[]}}`,
			`{"type":"result","subtype":"success","is_error":true,"result":"Invalid API key"}`)
	case "auth-status":
		emit(1, initLine, `{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"API Error"}`)
	case "auth-text":
		emit(1, initLine, `{"type":"result","subtype":"success","is_error":true,"result":"Invalid API key · Please run /login"}`)
	case "rate":
		emit(1, initLine,
			`{"type":"assistant","error":"rate_limit","message":{"content":[]}}`,
			`{"type":"result","subtype":"success","is_error":true,"result":"Rate limited"}`)
	case "rate-status":
		emit(1, initLine, `{"type":"result","subtype":"success","is_error":true,"api_error_status":429,"result":"API Error"}`)
	case "rate-text":
		emit(1, initLine, `{"type":"result","subtype":"success","is_error":true,"result":"You've hit your session limit · resets 3pm"}`)
	case "rate-then-ok":
		if n == 1 {
			play("rate", n, config)
		}
		emit(0, initLine, `{"type":"result","subtype":"success","is_error":false,"result":"done after the limit"}`)
	case "max-turns":
		emit(1, initLine, `{"type":"result","subtype":"error_max_turns","is_error":true,"num_turns":3}`)
	case "during":
		emit(1, initLine, `{"type":"result","subtype":"error_during_execution","is_error":true}`)
	case "crash":
		emit(3, initLine)
	case "silent":
		emit(0, initLine)
	case "success-exit":
		emit(2, initLine, done)
	case "hang":
		fmt.Println(initLine)
		waitForStop()
	case "bridge":
		bridge(config.MCPServers["dagu"])
	case "arguments":
		server := config.MCPServers["dagu"]
		fmt.Println(initDagu)
		calls := append(slices.Clone(argumentCalls), bridgeCall{Name: "lookup", Args: map[string]any{"TICKET": server.secret()}})
		callBridge(server.URL, server.Headers, calls, func(int, string) {}, func(int, bridgeCall) {})
		fmt.Println(done)
	case "unreached":
		fmt.Println(initNoDag)
		waitForStop()
	case "gateway":
		// The first attempt reports the gateway as connected and never
		// calls it.
		if n == 1 {
			emit(0, initGate, done)
		}
		gateway(config.MCPServers["dagu_gateway"])
	default:
		fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
		os.Exit(64)
	}
}

// bridge calls the tools of server, the server dagu of the MCP config, with
// bridgeCalls, and prints each as a tool_use. It prints the bridge secret to
// stderr and in the stream, which Dagu masks in both.
func bridge(server mcpServer) {
	fmt.Println(initDagu)
	fmt.Fprintf(os.Stderr, "bridge secret %s\n", server.secret())
	fmt.Printf(`{"type":"assistant","message":{"content":[{"type":"text","text":"bridge secret %s"}]}}`+"\n", server.secret())
	callBridge(server.URL, server.Headers, bridgeCalls, func(int, string) {}, func(_ int, call bridgeCall) {
		fmt.Printf(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__dagu__%s"}]}}`+"\n", call.Name)
	})
	fmt.Println(done)
}

// argumentCalls are the calls of the arguments scenario: one that sets the
// input that the entry leaves to the agent. The scenario adds a call that
// sets it to the secret of the bridge.
var argumentCalls = []bridgeCall{
	{Name: "lookup", Args: map[string]any{"TICKET": "t-1"}},
}

// gatewayCalls are the calls of the gateway scenario, in order.
var gatewayCalls = []bridgeCall{
	{Name: "docs__search", Args: map[string]any{"q": "notes"}},
	{Name: "docs__delete"},
	{Name: "nothing"},
}

// gateway calls the tools of server, the server dagu_gateway of the MCP
// config, with gatewayCalls, and prints each as a tool_use. It fails when a
// variable of its environment holds the secret of the gateway, and prints
// the secret to stderr and in the stream, which Dagu masks in both.
func gateway(server mcpServer) {
	for _, entry := range os.Environ() {
		if strings.Contains(entry, server.secret()) {
			fmt.Fprintln(os.Stderr, "a variable holds the secret of the gateway")
			os.Exit(1)
		}
	}
	fmt.Println(initGate)
	fmt.Fprintf(os.Stderr, "gateway secret %s\n", server.secret())
	fmt.Printf(`{"type":"assistant","message":{"content":[{"type":"text","text":"gateway secret %s"}]}}`+"\n", server.secret())
	callBridge(server.URL, server.Headers, gatewayCalls, func(int, string) {}, func(_ int, call bridgeCall) {
		fmt.Printf(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__dagu_gateway__%s"}]}}`+"\n", call.Name)
	})
	fmt.Println(done)
}

// mcpConfig is the MCP config of an attempt.
type mcpConfig struct {
	MCPServers map[string]mcpServer `json:"mcpServers"`
}

// mcpServer is a server of the MCP config.
type mcpServer struct {
	URL     string  `json:"url"`
	Headers headers `json:"headers"`
}

func (s mcpServer) secret() string {
	return strings.TrimPrefix(s.Headers["Authorization"], "Bearer ")
}

// copyMCPConfig copies the MCP config of attempt n, which Dagu deletes when
// the attempt ends, and returns it.
func copyMCPConfig(n int) mcpConfig {
	path := argValue("--mcp-config")
	data, err := fileutil.ReadFile(path)
	check(err)
	info, err := os.Stat(path)
	check(err)
	check(os.WriteFile(fmt.Sprintf("mcp.%d.json", n), data, 0o600))
	check(os.WriteFile(fmt.Sprintf("mcp.%d.mode", n), []byte(info.Mode().Perm().String()), 0o600))
	var config mcpConfig
	check(json.Unmarshal(data, &config))
	return config
}

// readSkills lists the files of the skills that dir, the config directory,
// holds, and copies the SKILL.md of each skill. A directory with no folder
// skills holds none.
func readSkills(dir string) {
	root := filepath.Join(dir, "skills")
	if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
		return
	}
	check(os.WriteFile("skills_dir.txt", []byte(dir), 0o600))
	var files []string
	check(filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	}))
	check(os.WriteFile("mounted.txt", []byte(strings.Join(files, "\n")+"\n"), 0o600))
	entries, err := os.ReadDir(root)
	check(err)
	for _, entry := range entries {
		data, err := fileutil.ReadFile(filepath.Join(root, entry.Name(), "SKILL.md"))
		check(err)
		check(os.WriteFile("mounted-"+entry.Name()+".md", data, 0o600))
	}
}
