package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of Qwen Code. It plays the contract scenarios only. Its
// prompt is its stdin, which it reads to the end.
var cli dialect = &qwen{}

// qwen is the dialect of Qwen Code: the MCP config is the file of
// --mcp-config, the relay is OPENAI_BASE_URL with the key OPENAI_API_KEY,
// and the stream is that of --output-format stream-json.
type qwen struct {
	config qwenConfig
}

// qwenConfig is the MCP config of an attempt.
type qwenConfig struct {
	MCPServers map[string]qwenServer `json:"mcpServers"`
}

// qwenServer is a server of the MCP config.
type qwenServer struct {
	HTTPURL string  `json:"httpUrl"`
	Headers headers `json:"headers"`
}

func (q *qwen) start(int) string {
	data, err := fileutil.ReadFile(argValue("--mcp-config"))
	check(err)
	check(json.Unmarshal(data, &q.config))
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	return string(prompt)
}

func (q *qwen) server(name string) (string, headers) {
	server, ok := q.config.MCPServers[name]
	if !ok {
		check(fmt.Errorf("no MCP server %q in the config", name))
	}
	return server.HTTPURL, server.Headers
}

func (*qwen) send() int {
	header := http.Header{}
	header.Set("Authorization", "Bearer "+os.Getenv("OPENAI_API_KEY"))
	return post(os.Getenv("OPENAI_BASE_URL")+"/chat/completions", header, map[string]any{
		"model":    argValue("--model"),
		"messages": []map[string]string{{"role": "user", "content": "contract"}},
	})
}

func (q *qwen) answer(text string, calls []toolCall) {
	fmt.Println(q.initEvent())
	for n, call := range calls {
		fmt.Println(assistant(fmt.Sprintf(`{"type":"tool_use","id":"call_%d","name":"mcp__%s__%s","input":{}}`, n, call.server, call.tool), answerUsage))
		fmt.Printf(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_%d","is_error":false,"content":"done"}]}}`+"\n", n)
	}
	fmt.Println(assistant(`{"type":"text","text":`+quote(text)+`}`, answerUsage))
	emit(0, `{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","num_turns":`+fmt.Sprint(len(calls)+1)+
		`,"result":`+quote(text)+`,"usage":{"input_tokens":100,"output_tokens":7,"cache_read_input_tokens":0,"total_tokens":107},"permission_denials":[]}`)
}

// failed prints the notice that the CLI writes as an answer for a model
// request that failed, then the error result.
func (q *qwen) failed(status int) {
	notice := quote(fmt.Sprintf("[API Error: %d %s]", status, http.StatusText(status)))
	emit(1, q.initEvent(),
		assistant(`{"type":"text","text":`+notice+`}`, `{"input_tokens":0,"output_tokens":0}`),
		`{"type":"result","subtype":"error_during_execution","is_error":true,"terminal_reason":"api_error","num_turns":1,`+
			`"usage":{"input_tokens":0,"output_tokens":0,"cache_read_input_tokens":0},"permission_denials":[],"error":{"message":`+notice+`}}`)
}

// turns ends the attempt as the CLI does at the limit of --max-session-turns:
// with no result and the exit code 53.
func (q *qwen) turns() {
	if argValue("--max-session-turns") == "" {
		check(fmt.Errorf("no --max-session-turns in %q", os.Args[1:]))
	}
	fmt.Println(q.initEvent())
	fmt.Fprintln(os.Stderr, "Reached max session turns for this session.")
	os.Exit(53)
}

func (*qwen) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// answerUsage is the token usage of an answer of the model.
const answerUsage = `{"input_tokens":100,"output_tokens":7,"cache_read_input_tokens":0,"total_tokens":107}`

// initEvent is the event system/init, which reports each server of the MCP
// config as connected.
func (q *qwen) initEvent() string {
	var servers []string
	for name := range q.config.MCPServers {
		servers = append(servers, fmt.Sprintf(`{"name":%q,"status":"connected"}`, name))
	}
	return `{"type":"system","subtype":"init","model":` + quote(argValue("--model")) +
		`,"permission_mode":"default","mcp_servers":[` + strings.Join(servers, ",") + `]}`
}

// assistant is the event assistant with one content block and the token
// usage of the answer.
func assistant(block, usage string) string {
	return `{"type":"assistant","parent_tool_use_id":null,"message":{"type":"message","role":"assistant","content":[` + block + `],"usage":` + usage + `}}`
}

// quote returns text as a JSON string.
func quote(text string) string {
	data, err := json.Marshal(text)
	check(err)
	return string(data)
}
