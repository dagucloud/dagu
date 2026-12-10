package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// claude is a fake Claude Code CLI. It writes the variables that the
// adapter sets or removes, and its arguments, to cli.txt in its working
// directory, prints the relay secret to stderr, and sends one message
// request with the model of --model to ANTHROPIC_BASE_URL, with
// ANTHROPIC_API_KEY as its key. It prints the answer to stdout, and exits 1
// when the answer is not 200. With --output-format stream-json, as an
// agent.run step runs it, it prints the answer as the result message of a
// stream instead, and adds a line to calls.txt. With --json-schema, the
// stream also has a call of the tool Grep, and the result message has the
// structured output {"verdict":"accept"}. With --add-dir, it lists the files
// of the skills below that directory in mounted.txt, and copies the SKILL.md
// of each skill to mounted-<name>.md. The stream starts with the event
// system/init, which lists the server dagu of the tool bridge as connected
// when its MCP config has that server. It then prints the bridge secret to
// stderr, calls the tool lookup twice with no argument, writes the secret
// and the text and error flag of each result to bridge.txt, and the stream
// has the calls. With the prompt unreachedPrompt, the event gives dagu the
// status failed, and the CLI writes its MCP config path, the bridge URL and
// its secret to unreached.txt and waits until it is stopped.
func main() {
	stream := slices.Contains(os.Args, "stream-json")
	if stream {
		calls, err := os.OpenFile("calls.txt", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fail(err)
		}
		_, _ = fmt.Fprintln(calls, "call")
		_ = calls.Close()
	}
	var report strings.Builder
	for _, name := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CONFIG_DIR"} {
		fmt.Fprintf(&report, "%s=%s\n", name, os.Getenv(name))
	}
	entries, err := os.ReadDir(os.Getenv("CLAUDE_CONFIG_DIR"))
	if err != nil {
		fail(err)
	}
	fmt.Fprintf(&report, "config_entries=%d\n", len(entries))
	fmt.Fprintf(&report, "args=%s\n", strings.Join(os.Args[1:], " "))
	if err := os.WriteFile("cli.txt", []byte(report.String()), 0o600); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "relay secret %s\n", os.Getenv("ANTHROPIC_API_KEY"))
	var bridge *mcpServer
	if stream {
		bridge = printInit()
	}
	for i, arg := range os.Args {
		if arg == "--add-dir" && i+1 < len(os.Args) {
			readSkills(os.Args[i+1])
		}
	}

	model := ""
	for i, arg := range os.Args {
		if arg == "--model" && i+1 < len(os.Args) {
			model = os.Args[i+1]
		}
	}
	req, err := http.NewRequest(http.MethodPost, os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages",
		strings.NewReader(`{"model":"`+model+`","max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`))
	if err != nil {
		fail(err)
	}
	req.Header.Set("X-Api-Key", os.Getenv("ANTHROPIC_API_KEY"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fail(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		fail(err)
	}
	if stream {
		calls := 0
		if bridge != nil {
			calls = callBridge(bridge)
		}
		printResult(resp.StatusCode, string(body), calls)
		return
	}
	if resp.StatusCode != http.StatusOK {
		fail(fmt.Errorf("API Error: %d %s", resp.StatusCode, body))
	}
	fmt.Println(string(body))
}

// unreachedPrompt makes the fake report the tool bridge as failed.
const unreachedPrompt = "Report the bridge as failed."

// mcpServer is a server of the MCP config.
type mcpServer struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// printInit prints the event system/init and returns the server dagu of the
// MCP config, or nil when the config has none. With unreachedPrompt, it
// reports the server as failed and waits until the CLI is stopped.
func printInit() *mcpServer {
	path := argValue("--mcp-config")
	data, err := os.ReadFile(path)
	if err != nil {
		fail(err)
	}
	var config struct {
		MCPServers map[string]mcpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		fail(err)
	}
	server, ok := config.MCPServers["dagu"]
	if !ok {
		fmt.Println(`{"type":"system","subtype":"init","mcp_servers":[]}`)
		return nil
	}
	if argValue("-p") != unreachedPrompt {
		fmt.Println(`{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"connected"}]}`)
		return &server
	}
	report := fmt.Sprintf("mcp_config=%s\nurl=%s\nsecret=%s\n", path, server.URL,
		strings.TrimPrefix(server.Headers["Authorization"], "Bearer "))
	if err := os.WriteFile("unreached.txt", []byte(report), 0o600); err != nil {
		fail(err)
	}
	fmt.Println(`{"type":"system","subtype":"init","mcp_servers":[{"name":"dagu","status":"failed"}]}`)
	time.Sleep(time.Hour)
	fail(fmt.Errorf("the CLI was not stopped"))
	return nil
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

// bridgeCalls is the number of calls of the tool lookup.
const bridgeCalls = 2

// callBridge calls the tool lookup of server, the server dagu of the MCP
// config, bridgeCalls times, and returns the number of calls.
func callBridge(server *mcpServer) int {
	secret := strings.TrimPrefix(server.Headers["Authorization"], "Bearer ")
	fmt.Fprintf(os.Stderr, "bridge secret %s\n", secret)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "claude", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             server.URL,
		HTTPClient:           &http.Client{Transport: headers(server.Headers)},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		fail(err)
	}
	defer func() { _ = session.Close() }()
	report := fmt.Sprintf("secret=%s\n", secret)
	for i := range bridgeCalls {
		result, err := session.CallTool(ctx, &mcpsdk.CallToolParams{Name: "lookup"})
		if err != nil {
			fail(err)
		}
		var text strings.Builder
		for _, content := range result.Content {
			if part, ok := content.(*mcpsdk.TextContent); ok {
				text.WriteString(part.Text)
			}
		}
		report += fmt.Sprintf("is_error_%d=%t\nresult_%d=%s\n", i+1, result.IsError, i+1, text.String())
	}
	if err := os.WriteFile("bridge.txt", []byte(report), 0o600); err != nil {
		fail(err)
	}
	return bridgeCalls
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

// printResult prints a stream whose result message has text, and exits 1
// when status, the status of the answer, is not 200. The stream has calls
// calls of the tool lookup of the bridge.
func printResult(status int, text string, calls int) {
	result := map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": text}
	if status != http.StatusOK {
		result["is_error"], result["api_error_status"] = true, status
	}
	typed := slices.Contains(os.Args, "--json-schema")
	if typed {
		result["structured_output"] = map[string]any{"verdict": "accept"}
	}
	line, err := json.Marshal(result)
	if err != nil {
		fail(err)
	}
	if typed {
		fmt.Println(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep"}]}}`)
	}
	for range calls {
		fmt.Println(`{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__dagu__lookup"}]}}`)
	}
	fmt.Println(string(line))
	if status != http.StatusOK {
		os.Exit(1)
	}
}

// readSkills reads the skills that dir, the agent directory, holds.
func readSkills(dir string) {
	root := filepath.Join(dir, ".claude", "skills")
	var files []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile("mounted.txt", []byte(strings.Join(files, "\n")+"\n"), 0o600); err != nil {
		fail(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		fail(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(root, entry.Name(), "SKILL.md"))
		if err == nil {
			err = os.WriteFile("mounted-"+entry.Name()+".md", data, 0o600)
		}
		if err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
