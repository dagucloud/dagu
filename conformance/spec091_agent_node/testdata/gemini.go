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

// cli is the fake of gemini. Its prompt is its stdin. It reads its settings
// from the .gemini/settings.json of GEMINI_CLI_HOME, as gemini does, and
// gives an MCP server of the settings only to an attempt whose tools.core
// names the tools of the server.
var cli dialect = gemini{}

// gemini is the dialect of gemini: the relay is the Gemini API at
// GOOGLE_GEMINI_BASE_URL with the key of GEMINI_API_KEY, the MCP servers are
// those of the settings with their headers expanded from the environment,
// and the stream is that of --output-format stream-json, which ends with
// the exit code of a failed model request: its HTTP status modulo 256.
type gemini struct{}

func (gemini) start(int) string {
	if argValue("--output-format") != "stream-json" {
		check(fmt.Errorf("no --output-format stream-json in %q", os.Args[1:]))
	}
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	return string(prompt)
}

func (gemini) server(name string) (string, headers) {
	settings := readSettings()
	name = strings.ReplaceAll(name, "_", "-")
	if !slices.Contains(settings.Tools.Core, "mcp_"+name+"_*") {
		check(fmt.Errorf("tools.core %q names no tool of the MCP server %q", settings.Tools.Core, name))
	}
	server, ok := settings.MCPServers[name]
	if !ok {
		check(fmt.Errorf("no MCP server %q in the settings", name))
	}
	header := headers{}
	for key, value := range server.Headers {
		header[key] = envReference.ReplaceAllStringFunc(value, func(ref string) string {
			return os.Getenv(envReference.FindStringSubmatch(ref)[1])
		})
	}
	return server.HTTPURL, header
}

func (gemini) send() int {
	if auth := readSettings().Security.Auth.SelectedType; auth != "gemini-api-key" {
		// gemini exits with 41 before it starts the stream.
		fmt.Fprintf(os.Stderr, "the auth type %q sends no Gemini API key\n", auth)
		os.Exit(41)
	}
	url := fmt.Sprintf("%s/%s/models/%s:streamGenerateContent?alt=sse",
		os.Getenv("GOOGLE_GEMINI_BASE_URL"), os.Getenv("GOOGLE_GENAI_API_VERSION"), argValue("--model"))
	header := http.Header{}
	header.Set("X-Goog-Api-Key", os.Getenv("GEMINI_API_KEY"))
	return post(url, header, map[string]any{
		"contents": []map[string]any{{"role": "user", "parts": []map[string]string{{"text": "contract"}}}},
	})
}

func (gemini) answer(text string, calls []toolCall) {
	lines := []string{initLine, userMessage}
	for n, call := range calls {
		name := "mcp_" + strings.ReplaceAll(call.server, "_", "-") + "_" + call.tool
		id := fmt.Sprintf("%s__%s_1797255467346_%d", name, name, n)
		lines = append(lines,
			fmt.Sprintf(`{"type":"tool_use","timestamp":"2026-12-14T13:37:47.356Z","tool_name":%q,"tool_id":%q,"parameters":{}}`, name, id),
			fmt.Sprintf(`{"type":"tool_result","timestamp":"2026-12-14T13:37:47.375Z","tool_id":%q,"status":"success","output":"ok"}`, id))
	}
	// The CLI writes the answer in parts.
	runes := []rune(text)
	half := len(runes) / 2
	for _, part := range []string{string(runes[:half]), string(runes[half:])} {
		data, err := json.Marshal(part)
		check(err)
		lines = append(lines, `{"type":"message","timestamp":"2026-12-14T13:37:47.391Z","role":"assistant","content":`+string(data)+`,"delta":true}`)
	}
	lines = append(lines, `{"type":"result","timestamp":"2026-12-14T13:37:47.392Z","status":"success","stats":{"total_tokens":535,"input_tokens":500,"output_tokens":35,"cached":0,"input":500,"duration_ms":54,"tool_calls":`+
		fmt.Sprint(len(calls))+`,"models":{"contract-model":{"total_tokens":535,"input_tokens":500,"output_tokens":35,"cached":0,"input":500}}}}`)
	emit(0, lines...)
}

// failed prints the result of a model request that got status, and exits
// with status modulo 256.
func (gemini) failed(status int) {
	emit(status%256, initLine, userMessage,
		fmt.Sprintf(`{"type":"result","timestamp":"2026-12-14T13:34:09.563Z","status":"error","error":{"type":"Error","message":"[API Error: status %d]"},`, status)+
			`"stats":{"total_tokens":0,"input_tokens":0,"output_tokens":0,"cached":0,"input":0,"duration_ms":0,"tool_calls":0,"models":{}}}`)
}

// turns ends the attempt as the CLI does past model.maxSessionTurns of its
// settings, after one model turn that called a tool.
func (gemini) turns() {
	if readSettings().Model.MaxSessionTurns == nil {
		check(fmt.Errorf("no model.maxSessionTurns in the settings"))
	}
	emit(53, initLine, userMessage,
		`{"type":"tool_use","timestamp":"2026-12-14T13:35:00.277Z","tool_name":"read_file","tool_id":"read_file__read_file_1797255300266_0","parameters":{"file_path":"README.txt"}}`,
		`{"type":"tool_result","timestamp":"2026-12-14T13:35:00.298Z","tool_id":"read_file__read_file_1797255300266_0","status":"success","output":""}`,
		`{"type":"result","timestamp":"2026-12-14T13:35:00.305Z","status":"error","error":{"type":"FatalTurnLimitedError","message":"Reached max session turns for this session. Increase the number of turns by specifying maxSessionTurns in settings.json."},`+
			`"stats":{"total_tokens":214,"input_tokens":200,"output_tokens":14,"cached":0,"input":200,"duration_ms":0,"tool_calls":1,"models":{"contract-model":{"total_tokens":214,"input_tokens":200,"output_tokens":14,"cached":0,"input":200}}}}`)
}

func (gemini) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// settings is the part of the settings of gemini that the fake reads.
type settings struct {
	Security struct {
		Auth struct {
			SelectedType string `json:"selectedType"`
		} `json:"auth"`
	} `json:"security"`
	Model struct {
		MaxSessionTurns *int `json:"maxSessionTurns"`
	} `json:"model"`
	Tools struct {
		Core []string `json:"core"`
	} `json:"tools"`
	MCPServers map[string]struct {
		HTTPURL string            `json:"httpUrl"`
		Headers map[string]string `json:"headers"`
	} `json:"mcpServers"`
}

// readSettings reads the settings of the home of gemini.
func readSettings() settings {
	data, err := fileutil.ReadFile(filepath.Join(os.Getenv("GEMINI_CLI_HOME"), ".gemini", "settings.json"))
	check(err)
	var s settings
	check(json.Unmarshal(data, &s))
	return s
}

// envReference is a reference $NAME to a variable in a header of the
// settings.
var envReference = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)`)

// Lines of the stream.
const (
	initLine    = `{"type":"init","timestamp":"2026-12-14T13:37:47.338Z","session_id":"3f7f5a33-9484-49e4-82c7-39077a91dac5","model":"contract-model"}`
	userMessage = `{"type":"message","timestamp":"2026-12-14T13:37:47.339Z","role":"user","content":"contract"}`
)
