package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// codex is a fake Codex CLI for Spec 091. It never calls the model API. It
// writes its files in the project, the parent of the folder of its
// executable, since it runs in a folder of the attempt. Each run is one
// attempt n, counted by the lines of calls.txt. It writes its arguments as a
// JSON array to argv.<n>.json, the sorted names of its environment to
// env.<n>.txt, the path of its CODEX_HOME to codex_home.<n>.txt and the
// number of entries in it to home.<n>.txt, whether its working directory is
// that folder to cwd.<n>.txt, its HOME to user_home.<n>.txt, and its stdin,
// which it reads to the end, to stdin.<n>.txt. It then plays the scenario that the first word of
// the prompt names, with attempt n. The scenario bridge calls the tool bridge
// of its arguments, as the fake claude does, and the scenario skills calls
// the tools of the skills there. The typed scenarios copy the file of
// --output-schema to schema.<n>.json.
func main() {
	cwd, err := os.Stat(".")
	check(err)
	home, err := os.Stat(os.Getenv("CODEX_HOME"))
	check(err)
	exe, err := os.Executable()
	check(err)
	check(os.Chdir(filepath.Dir(filepath.Dir(exe))))
	n := countAttempt()
	check(os.WriteFile(fmt.Sprintf("cwd.%d.txt", n), []byte(fmt.Sprint(os.SameFile(cwd, home))), 0o600))
	check(os.WriteFile(fmt.Sprintf("user_home.%d.txt", n), []byte(os.Getenv("HOME")), 0o600))
	data, err := json.Marshal(os.Args[1:])
	check(err)
	check(os.WriteFile(fmt.Sprintf("argv.%d.json", n), data, 0o600))
	var names []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		names = append(names, name)
	}
	slices.Sort(names)
	check(os.WriteFile(fmt.Sprintf("env.%d.txt", n), []byte(strings.Join(names, "\n")+"\n"), 0o600))
	entries, err := os.ReadDir(os.Getenv("CODEX_HOME"))
	check(err)
	check(os.WriteFile(fmt.Sprintf("home.%d.txt", n), []byte(fmt.Sprint(len(entries))), 0o600))
	check(os.WriteFile(fmt.Sprintf("codex_home.%d.txt", n), []byte(os.Getenv("CODEX_HOME")), 0o600))
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	check(os.WriteFile(fmt.Sprintf("stdin.%d.txt", n), prompt, 0o600))
	scenario, _, _ := strings.Cut(strings.TrimPrefix(string(prompt), "-"), " ")
	play(scenario, n)
}

// Lines of the stream.
const (
	started   = `{"type":"thread.started","thread_id":"t-1"}`
	warning   = `{"type":"item.completed","item":{"id":"item_0","type":"error","message":"Model metadata for gpt-5 not found."}}`
	turn      = `{"type":"turn.started"}`
	completed = `{"type":"turn.completed","usage":{"input_tokens":88,"cached_input_tokens":0,"output_tokens":56,"reasoning_output_tokens":0}}`
)

// message is an item agent_message with text.
func message(id, text string) string {
	data, err := json.Marshal(text)
	check(err)
	return `{"type":"item.completed","item":{"id":"` + id + `","type":"agent_message","text":` + string(data) + `}}`
}

// play prints the stream of scenario for attempt n and exits with its code.
func play(scenario string, n int) {
	switch scenario {
	case "failed-then-quiet":
		if n == 1 {
			play("failed", n)
		}
		play("quiet", n)
	case "text":
		// A line that is not JSON, an MCP tool call of the CLI itself, and two
		// agent messages, the last of which looks like JSON with spacing that
		// a re-encoding would change.
		emit(0, started, warning, turn, `this line is not JSON`,
			`{"type":"item.started","item":{"id":"item_1","type":"mcp_tool_call","server":"codex","tool":"list_mcp_resources","status":"in_progress"}}`,
			`{"type":"item.completed","item":{"id":"item_1","type":"mcp_tool_call","server":"codex","tool":"list_mcp_resources","status":"completed"}}`,
			message("item_2", "first"),
			message("item_3", `{ "verdict" :  "from the text" }`),
			completed)
	case "quiet":
		emit(0, started, turn, message("item_1", "done"), completed)
	case "typed":
		// An earlier message in the schema is not the result.
		copySchema(n)
		emit(0, started, turn, message("item_1", `{"verdict":"reject"}`), message("item_2", `{ "verdict" : "accept" }`), completed)
	case "mismatch":
		copySchema(n)
		emit(0, started, turn, message("item_1", `{"verdict":"maybe"}`), completed)
	case "untyped":
		copySchema(n)
		emit(0, started, turn, message("item_1", "Looks good."), completed)
	case "silent":
		emit(0, started, turn, completed)
	case "failed":
		emit(1, started, turn,
			`{"type":"error","message":"unexpected status 500 Internal Server Error"}`,
			`{"type":"turn.failed","error":{"message":"unexpected status 500 Internal Server Error"}}`)
	case "crash":
		fmt.Fprintln(os.Stderr, "Error: the CLI did not start")
		os.Exit(1)
	case "bridge":
		bridge()
	case "skills":
		url, secret := bridgeServer()
		fmt.Println(started)
		callBridge(url, headers{"Authorization": "Bearer " + secret}, skillCalls,
			func(int, string) {}, func(int, bridgeCall) {})
		emit(0, turn, message("item_1", "done"), completed)
	case "bridge-slow":
		// The call of the slow tool lasts until the timeout of the step.
		url, secret := bridgeServer()
		fmt.Println(started)
		callBridge(url, headers{"Authorization": "Bearer " + secret}, []bridgeCall{{Name: "slow"}},
			func(int, string) {}, func(int, bridgeCall) {})
		fmt.Fprintln(os.Stderr, "the call of the slow tool ended")
		os.Exit(1)
	case "unreached":
		// A required MCP server that the CLI cannot reach fails its start,
		// which writes no event.
		fmt.Fprintln(os.Stderr, "Error: thread/start failed: required MCP servers failed to initialize: dagu")
		os.Exit(1)
	case "hang":
		// The CLI waits for a provider that does not answer.
		fmt.Println(started)
		fmt.Println(turn)
		time.Sleep(time.Hour)
		fmt.Fprintln(os.Stderr, "the CLI was not stopped")
		os.Exit(1)
	default:
		fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
		os.Exit(64)
	}
}

// skillCalls are the calls of the skills scenario: the instructions of the
// skill review-guide, then a file of it.
var skillCalls = []bridgeCall{
	{Name: "load_skill", Args: map[string]any{"name": "review-guide"}},
	{Name: "read_skill_file", Args: map[string]any{"name": "review-guide", "path": "references/checklist.md"}},
}

// bridgeSetting matches the setting of the MCP server dagu in the arguments,
// with its URL and the variable that holds its secret.
var bridgeSetting = regexp.MustCompile(`^mcp_servers\.dagu=\{url="([^"]+)",bearer_token_env_var="([^"]+)"`)

// bridge calls the tools of the MCP server dagu of the arguments, with the
// secret of the variable that its setting names, with bridgeCalls, and
// prints each call as an item mcp_tool_call that starts and completes. It
// writes the secret to bridge_secret.txt, and prints it to stderr and in the
// stream, which Dagu masks in both.
func bridge() {
	url, secret := bridgeServer()
	check(os.WriteFile("bridge_secret.txt", []byte(secret), 0o600))
	fmt.Println(started)
	fmt.Println(turn)
	fmt.Fprintf(os.Stderr, "bridge secret %s\n", secret)
	fmt.Println(message("item_0", "bridge secret "+secret))
	toolCall := func(event string, n int, name, status string) {
		fmt.Printf(`{"type":%q,"item":{"id":"call_%d","type":"mcp_tool_call","server":"dagu","tool":%q,"status":%q}}`+"\n", event, n, name, status)
	}
	callBridge(url, headers{"Authorization": "Bearer " + secret}, bridgeCalls,
		func(n int, name string) { toolCall("item.started", n, name, "in_progress") },
		func(n int, call bridgeCall) {
			status := "completed"
			if call.IsError {
				status = "failed"
			}
			toolCall("item.completed", n, call.Name, status)
		})
	emit(0, message("item_1", "done"), completed)
}

// bridgeServer returns the URL of the MCP server dagu of the arguments, and
// the secret of the variable that its setting names.
func bridgeServer() (url, secret string) {
	for _, arg := range os.Args {
		if match := bridgeSetting.FindStringSubmatch(arg); match != nil {
			return match[1], os.Getenv(match[2])
		}
	}
	return "", ""
}

// copySchema copies the file of --output-schema to schema.<n>.json.
func copySchema(n int) {
	at := slices.Index(os.Args, "--output-schema")
	if at < 0 || at+1 >= len(os.Args) {
		check(fmt.Errorf("no --output-schema in %q", os.Args[1:]))
	}
	data, err := fileutil.ReadFile(os.Args[at+1])
	check(err)
	check(os.WriteFile(fmt.Sprintf("schema.%d.json", n), data, 0o600))
}

// emit prints lines and exits with code.
func emit(code int, lines ...string) {
	for _, line := range lines {
		fmt.Println(line)
	}
	os.Exit(code)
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
