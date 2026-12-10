package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// claude is a fake Claude Code CLI for Spec 091. It never calls the model
// API. Each run is one attempt n, counted by the lines of calls.txt in its
// working directory. It writes its arguments as a JSON array to
// argv.<n>.json, a copy of its MCP config to mcp.<n>.json with the mode of
// the file in mcp.<n>.mode, and the skills below the directory of --add-dir
// to mounted.txt, with a copy of the SKILL.md of each skill in
// mounted-<name>.md. It then plays the scenario that the first word of its
// prompt names.
func main() {
	n := countAttempt()
	args := os.Args[1:]
	data, err := json.Marshal(args)
	check(err)
	check(os.WriteFile(fmt.Sprintf("argv.%d.json", n), data, 0o600))
	config := copyMCPConfig(n)
	if dir := argValue("--add-dir"); dir != "" {
		readSkills(dir)
	}
	scenario, _, _ := strings.Cut(argValue("-p"), " ")
	play(scenario, n, config)
}

// Lines of the stream.
const (
	initLine  = `{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[]}`
	initDagu  = `{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[{"name":"dagu","status":"connected"}]}`
	initNoDag = `{"type":"system","subtype":"init","model":"sonnet","mcp_servers":[{"name":"dagu","status":"failed"}]}`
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
		// text that looks like JSON.
		emit(0, initLine,
			`this line is not JSON`,
			`{"type":"assistant","message":{"content":[`+
				`{"type":"tool_use","name":"Read"},{"type":"tool_use","name":"Grep"},{"type":"tool_use","name":"Glob"},`+
				`{"type":"tool_use","name":"Bash"},{"type":"tool_use","name":"mcp__dagu_gateway__docs__search"},`+
				`{"type":"tool_use","name":"WebFetch"},{"type":"tool_use","name":"StructuredOutput"}]}}`,
			`{"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"{\"verdict\":\"from the text\"}"}`)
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
	case "unreached":
		server := config.MCPServers["dagu"]
		report := fmt.Sprintf("mcp_config=%s\nurl=%s\nsecret=%s\n", argValue("--mcp-config"), server.URL, server.secret())
		check(os.WriteFile("unreached.txt", []byte(report), 0o600))
		fmt.Println(initNoDag)
		waitForStop()
	default:
		fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
		os.Exit(64)
	}
}

// emit prints lines and exits with code.
func emit(code int, lines ...string) {
	for _, line := range lines {
		fmt.Println(line)
	}
	os.Exit(code)
}

// waitForStop waits until Dagu stops the CLI.
func waitForStop() {
	time.Sleep(time.Hour)
	fmt.Fprintln(os.Stderr, "the CLI was not stopped")
	os.Exit(1)
}

// bridgeCall is a call that the bridge scenario makes, with its result.
type bridgeCall struct {
	Name    string `json:"name"`
	IsError bool   `json:"isError"`
	Text    string `json:"text"`
}

// bridgeCalls are the calls of the bridge scenario, in order.
var bridgeCalls = []bridgeCall{
	{Name: "lookup"},
	{Name: "broken"},
	{Name: "nothing"},
	{Name: "lookup"},
}

// bridge lists the tools of server, the server dagu of the MCP config, makes
// bridgeCalls, and writes the tools and the calls to bridge.json. It prints
// the bridge secret to stderr and in the stream, which Dagu masks in both.
func bridge(server mcpServer) {
	fmt.Println(initDagu)
	fmt.Fprintf(os.Stderr, "bridge secret %s\n", server.secret())
	fmt.Printf(`{"type":"assistant","message":{"content":[{"type":"text","text":"bridge secret %s"}]}}`+"\n", server.secret())

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "claude", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             server.URL,
		HTTPClient:           &http.Client{Transport: headers(server.Headers)},
		DisableStandaloneSSE: true,
	}, nil)
	check(err)
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(ctx, nil)
	check(err)
	calls := make([]bridgeCall, 0, len(bridgeCalls))
	for _, call := range bridgeCalls {
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: call.Name})
		check(err)
		call.IsError = result.IsError
		for _, content := range result.Content {
			if part, ok := content.(*mcpsdk.TextContent); ok {
				call.Text += part.Text
			}
		}
		calls = append(calls, call)
		fmt.Printf(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__dagu__%s"}]}}`+"\n", call.Name)
	}
	data, err := json.Marshal(map[string]any{"tools": tools.Tools, "calls": calls})
	check(err)
	check(os.WriteFile("bridge.json", data, 0o600))
	fmt.Println(done)
}

// headers adds the headers of the MCP config to each request.
type headers map[string]string

func (h headers) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, value := range h {
		req.Header.Set(name, value)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// mcpConfig is the MCP config of an attempt.
type mcpConfig struct {
	MCPServers map[string]mcpServer `json:"mcpServers"`
}

// mcpServer is a server of the MCP config.
type mcpServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

func (s mcpServer) secret() string {
	return strings.TrimPrefix(s.Headers["Authorization"], "Bearer ")
}

// countAttempt adds a line to calls.txt and returns the number of lines.
func countAttempt() int {
	file, err := os.OpenFile("calls.txt", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	check(err)
	_, err = fmt.Fprintln(file, "call")
	check(err)
	check(file.Close())
	data, err := fileutil.ReadFile("calls.txt")
	check(err)
	return strings.Count(string(data), "\n")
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

// argValue returns the value of the flag name, or "".
func argValue(name string) string {
	for i, arg := range os.Args {
		if arg == name && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return ""
}

// readSkills lists the files of the skills that dir, the agent directory,
// holds, and copies the SKILL.md of each skill.
func readSkills(dir string) {
	root := filepath.Join(dir, ".claude", "skills")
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

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
