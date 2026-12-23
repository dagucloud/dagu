package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// The runtime that every fake CLI of Spec 091 shares. The fake of a CLI is
// testdata/<name>.go, built with this file, and defines cli, the dialect of
// its CLI. A fake never calls the model API but in the contract scenarios
// auth and turns, which send their requests to the relay of the attempt.
//
// A fake writes its records in the project, the parent of the folder of its
// executable, since an agent.run step can run it in an empty folder of the
// attempt. Each run is one attempt n, counted by the lines of calls.txt. It
// writes its arguments as a JSON array to argv.<n>.json, the sorted names of
// its variables to env.<n>.txt, its PATH to path.<n>.txt, and its working
// directory to workdir.<n>.txt with the number of entries there in
// workdir_entries.<n>.txt. It then plays the scenario that the first word of
// its prompt names: a contract scenario, which contract_test.go runs for
// every CLI, or a scenario of the CLI's own tests, which a fake with such
// tests plays as a player.

// dialect is what the fake of one CLI knows of its CLI.
type dialect interface {
	// start records what the CLI got for attempt n beyond the records of
	// every fake, and returns the prompt of the attempt.
	start(n int) string
	// server returns the URL of the MCP server name of the attempt and the
	// headers that reach it.
	server(name string) (string, headers)
	// send sends one model request that asks for a turn to the relay of the
	// attempt, and returns the status of the answer.
	send() int
	// answer prints the stream of an attempt whose agent made calls and
	// then answered text, and exits 0.
	answer(text string, calls []toolCall)
	// failed prints the stream of an attempt whose model request got
	// status, and exits with an error.
	failed(status int)
	// turns plays an attempt whose agent runs past the limit of turns of
	// the step, and exits.
	turns()
}

// player is a dialect whose CLI has tests of its own, with scenarios beside
// those of the contract.
type player interface {
	// play plays a scenario of the CLI's own tests for attempt n.
	play(scenario string, n int)
}

// toolCall is a call of a tool of a loopback MCP server.
type toolCall struct {
	server, tool string
}

// contractAnswer is the answer of the contract scenario text.
const contractAnswer = "contract answer"

// contractStdin is the stdin of the contract scenario stdin.
const contractStdin = "contract-stdin-text"

// maxTurns bounds the model requests of the contract scenario turns of a CLI
// whose relay keeps the limit.
const maxTurns = 10

func main() {
	workDir, err := os.Getwd()
	check(err)
	entries, err := os.ReadDir(workDir)
	check(err)
	exe, err := os.Executable()
	check(err)
	check(os.Chdir(filepath.Dir(filepath.Dir(exe))))
	n := countAttempt()
	record(n, "workdir", workDir)
	record(n, "workdir_entries", fmt.Sprint(len(entries)))
	data, err := json.Marshal(os.Args[1:])
	check(err)
	record(n, "argv", string(data))
	var names []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	slices.Sort(names)
	record(n, "env", strings.Join(names, "\n")+"\n")
	record(n, "path", os.Getenv("PATH"))

	prompt := cli.start(n)
	scenario, _, _ := strings.Cut(strings.TrimSpace(prompt), " ")
	scenario, _, _ = strings.Cut(scenario, "\n")
	switch scenario {
	case "contract-text", "contract-args":
		cli.answer(contractAnswer, nil)
	case "contract-stdin":
		// The stdin of the step follows the prompt after a blank line.
		if !strings.Contains(prompt, "contract-stdin\n\n"+contractStdin) {
			check(fmt.Errorf("no stdin after the prompt in %q", prompt))
		}
		cli.answer(contractAnswer, nil)
	case "contract-bridge":
		call(toolCall{server: "dagu", tool: "lookup"})
	case "contract-gateway":
		call(toolCall{server: "dagu_gateway", tool: "docs__search"})
	case "contract-auth":
		cli.failed(cli.send())
	case "contract-turns":
		cli.turns()
	default:
		own, ok := cli.(player)
		if !ok {
			fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
			os.Exit(64)
		}
		own.play(scenario, n)
	}
}

// record writes text to the record <name>.<n> of attempt n, a JSON file for
// argv and a text file for the others.
func record(n int, name, text string) {
	ext := "txt"
	if name == "argv" {
		ext = "json"
	}
	check(os.WriteFile(fmt.Sprintf("%s.%d.%s", name, n, ext), []byte(text), 0o600))
}

// call calls the tool of c once and answers done.
func call(c toolCall) {
	url, header := cli.server(c.server)
	callBridge(url, header, []bridgeCall{{Name: c.tool}}, func(int, string) {}, func(int, bridgeCall) {})
	cli.answer("done", []toolCall{c})
}

// relayTurns sends model requests until the relay refuses one, and fails
// with the status of the refusal.
func relayTurns() {
	for range maxTurns {
		if status := cli.send(); status != http.StatusOK {
			cli.failed(status)
		}
	}
	check(fmt.Errorf("the relay passed %d model turns", maxTurns))
}

// post posts body as JSON to url with header, and returns the status of the
// answer.
func post(url string, header http.Header, body any) int {
	data, err := json.Marshal(body)
	check(err)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	check(err)
	req.Header = header
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	check(err)
	_ = resp.Body.Close()
	return resp.StatusCode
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

// bridgeCall is a call that a scenario makes, with its arguments and its
// result.
type bridgeCall struct {
	Name    string         `json:"name"`
	Args    map[string]any `json:"args,omitempty"`
	IsError bool           `json:"isError"`
	Text    string         `json:"text"`
}

// bridgeCalls are the calls of the bridge scenario, in order.
var bridgeCalls = []bridgeCall{
	{Name: "lookup"},
	{Name: "broken"},
	{Name: "nothing"},
	{Name: "lookup"},
}

// callBridge connects to the MCP server at url with header, lists its
// tools, and makes the calls of names. It calls started before each call and
// ended after it, and writes the tools and the calls to bridge.json.
func callBridge(url string, header headers, names []bridgeCall, started func(n int, name string), ended func(n int, call bridgeCall)) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "fake", Version: "v0"}, nil)
	session, err := client.Connect(ctx, &mcpsdk.StreamableClientTransport{
		Endpoint:             url,
		HTTPClient:           &http.Client{Transport: header},
		DisableStandaloneSSE: true,
	}, nil)
	check(err)
	defer func() { _ = session.Close() }()
	tools, err := session.ListTools(ctx, nil)
	check(err)
	calls := make([]bridgeCall, 0, len(names))
	for n, call := range names {
		started(n, call.Name)
		params := &mcpsdk.CallToolParams{Name: call.Name}
		if call.Args != nil {
			params.Arguments = call.Args
		}
		result, err := session.CallTool(ctx, params)
		check(err)
		call.IsError = result.IsError
		for _, content := range result.Content {
			if part, ok := content.(*mcpsdk.TextContent); ok {
				call.Text += part.Text
			}
		}
		calls = append(calls, call)
		ended(n, call)
	}
	data, err := json.Marshal(map[string]any{"tools": tools.Tools, "calls": calls})
	check(err)
	check(os.WriteFile("bridge.json", data, 0o600))
}

// headers adds its headers to each request.
type headers map[string]string

func (h headers) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	for name, value := range h {
		req.Header.Set(name, value)
	}
	return http.DefaultTransport.RoundTrip(req)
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

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
