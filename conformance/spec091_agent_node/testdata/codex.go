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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
)

// cli is the fake of the Codex CLI. Beyond the records of every fake, it
// writes the path of its CODEX_HOME to codex_home.<n>.txt and the names of
// the entries in it, one per line, to home.<n>.txt, its HOME to
// user_home.<n>.txt, and its stdin, which it reads to the end, to
// stdin.<n>.txt. It copies the config.toml of CODEX_HOME to config.<n>.txt,
// the file of the profile of --profile to profile.<n>.txt, the file of the
// setting model_catalog_json to catalog.<n>.txt, and the command rules of
// CODEX_HOME, when there are any, to rules.<n>.txt. It writes the target of
// the link auth.json of CODEX_HOME to sign_in.<n>.txt. Its prompt is its
// stdin. The scenario bridge calls the tool bridge, as the fake claude does,
// and the scenario skills calls the tools of the skills there. The typed
// scenarios copy the file of --output-schema to schema.<n>.json.
var cli dialect = codex{}

// codex is the dialect of the Codex CLI: the tool bridge is a setting of the
// profile of --profile with its secret in a variable, the relay is the
// base_url of the provider dagu of config.toml with the key of its env_key,
// and the stream is that of exec --json.
type codex struct{}

func (codex) start(n int) string {
	home := os.Getenv("CODEX_HOME")
	entries, err := os.ReadDir(home)
	check(err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	record(n, "home", strings.Join(names, "\n"))
	record(n, "codex_home", home)
	record(n, "user_home", os.Getenv("HOME"))
	record(n, "config", strings.Join(settings(configFile), "\n"))
	record(n, "profile", strings.Join(settings(profileFile()), "\n"))
	for _, setting := range settings(profileFile()) {
		if path, ok := strings.CutPrefix(setting, "model_catalog_json="); ok {
			path, err = strconv.Unquote(path)
			check(err)
			catalog, err := fileutil.ReadFile(path)
			check(err)
			record(n, "catalog", string(catalog))
		}
	}
	if rules, err := fileutil.ReadFile(filepath.Join(home, "rules", "dagu.rules")); err == nil {
		record(n, "rules", string(rules))
	}
	if target, err := os.Readlink(filepath.Join(home, "auth.json")); err == nil {
		record(n, "sign_in", target)
	}
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	record(n, "stdin", string(prompt))
	return strings.TrimPrefix(string(prompt), "-")
}

func (codex) server(name string) (string, headers) {
	url, secret := mcpServer(name)
	if url == "" {
		check(fmt.Errorf("no MCP server %q in %q", name, settings(profileFile())))
	}
	return url, headers{"Authorization": "Bearer " + secret}
}

func (codex) send() int {
	var baseURL, keyEnv string
	for _, setting := range settings(configFile) {
		if m := providerConfig.FindStringSubmatch(setting); m != nil {
			baseURL, keyEnv = m[1], m[2]
		}
	}
	if baseURL == "" {
		check(fmt.Errorf("no provider dagu in %q", settings(configFile)))
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+os.Getenv(keyEnv))
	return post(baseURL+"/responses", header, map[string]any{
		"model": argValue("--model"), "input": "contract",
		"client_metadata": map[string]string{"x-codex-turn-metadata": `{"request_kind":"turn"}`},
	})
}

func (codex) answer(text string, calls []toolCall) {
	fmt.Println(started)
	fmt.Println(turn)
	for n, call := range calls {
		for _, event := range []struct{ name, status string }{{"item.started", "in_progress"}, {"item.completed", "completed"}} {
			fmt.Printf(`{"type":%q,"item":{"id":"call_%d","type":"mcp_tool_call","server":%q,"tool":%q,"status":%q}}`+"\n",
				event.name, n, call.server, call.tool, event.status)
		}
	}
	emit(0, message("item_1", text), completed)
}

func (codex) failed(status int) {
	emit(1, started, turn, fmt.Sprintf(`{"type":"turn.failed","error":{"message":"unexpected status %d"}}`, status))
}

// turns sends model turns until the relay refuses one: codex keeps no limit
// of its own.
func (codex) turns() { relayTurns() }

func (codex) play(scenario string, n int) { play(scenario, n) }

// providerConfig reads base_url and env_key of the provider dagu.
var providerConfig = regexp.MustCompile(`^model_providers\.dagu=\{.*base_url="([^"]*)".*env_key="([^"]*)"`)

// configFile is the config of CODEX_HOME that the adapter writes.
const configFile = "config.toml"

// profileFile returns the file of CODEX_HOME of the profile of --profile.
func profileFile() string {
	return argValue("--profile") + ".config.toml"
}

// settings returns the lines of the file name of CODEX_HOME, each a setting
// key=value, or none without the file: only an attempt on a model connection
// has a config.toml.
func settings(name string) []string {
	data, err := fileutil.ReadFile(filepath.Join(os.Getenv("CODEX_HOME"), name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	check(err)
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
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

// serverSetting matches the setting of an MCP server in the profile, with
// its name, its URL and the variable that holds its secret.
var serverSetting = regexp.MustCompile(`^mcp_servers\.([a-z_]+)=\{url="([^"]+)",bearer_token_env_var="([^"]+)"`)

// bridge calls the tools of the MCP server dagu of the profile, with the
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

// bridgeServer returns the URL of the MCP server dagu of the profile, and
// the secret of the variable that its setting names.
func bridgeServer() (url, secret string) { return mcpServer("dagu") }

// mcpServer returns the URL of the MCP server name of the profile, and the
// secret of the variable that its setting names.
func mcpServer(name string) (url, secret string) {
	for _, setting := range settings(profileFile()) {
		if match := serverSetting.FindStringSubmatch(setting); match != nil && match[1] == name {
			return match[2], os.Getenv(match[3])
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
