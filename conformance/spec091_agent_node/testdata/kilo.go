package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of kilo. Its prompt is the argument after "--". It reads
// the provider dagu from KILO_CONFIG_CONTENT and the agent and the MCP
// servers from the config file that KILO_CONFIG names, each after it
// replaces the references {env:NAME} of the text, as kilo does. It gives a
// server only to an attempt whose agent, named by --agent, allows the tools
// of the server.
var cli dialect = kilo{}

// kilo is the dialect of kilo: the relay is the provider dagu, whose AI SDK
// package speaks the protocol, and the stream is that of --format json,
// which ends with an event error and exit code 1 when a model request
// failed.
type kilo struct{}

func (kilo) start(int) string {
	if argValue("--format") != "json" {
		check(fmt.Errorf("kilo writes no JSON events with %q", os.Args[1:]))
	}
	at := slices.Index(os.Args, "--")
	if at < 0 || at+1 >= len(os.Args) {
		check(fmt.Errorf("no prompt after -- in %q", os.Args[1:]))
	}
	return os.Args[at+1]
}

// kiloServerNames are the names of the loopback MCP servers in the config.
var kiloServerNames = map[string]string{"dagu": "dagu", "dagu_gateway": "dagu-gateway"}

func (kilo) server(name string) (string, headers) {
	var config struct {
		Agent map[string]struct {
			Permission map[string]any `json:"permission"`
		} `json:"agent"`
		MCP map[string]struct {
			Type    string            `json:"type"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcp"`
	}
	data, err := fileutil.ReadFile(os.Getenv("KILO_CONFIG"))
	check(err)
	readConfig(string(data), &config)
	key := kiloServerNames[name]
	server, ok := config.MCP[key]
	if !ok || server.Type != "remote" {
		check(fmt.Errorf("no remote MCP server %q in the config", key))
	}
	if config.Agent[argValue("--agent")].Permission[key+"_*"] != "allow" {
		check(fmt.Errorf("the agent %q does not allow the tools of the MCP server %q", argValue("--agent"), key))
	}
	return server.URL, headers(server.Headers)
}

func (kilo) send() int {
	var config struct {
		EnabledProviders []string `json:"enabled_providers"`
		Provider         map[string]struct {
			NPM     string `json:"npm"`
			Options struct {
				BaseURL string `json:"baseURL"`
				APIKey  string `json:"apiKey"`
			} `json:"options"`
		} `json:"provider"`
	}
	readConfig(os.Getenv("KILO_CONFIG_CONTENT"), &config)
	provider, model, _ := strings.Cut(argValue("--model"), "/")
	dagu, ok := config.Provider[provider]
	if !ok || provider != "dagu" || !slices.Equal(config.EnabledProviders, []string{"dagu"}) {
		check(fmt.Errorf("kilo selects no provider dagu of KILO_CONFIG_CONTENT with %q", os.Args[1:]))
	}
	baseURL, key := dagu.Options.BaseURL, dagu.Options.APIKey
	header := http.Header{}
	switch dagu.NPM {
	case "@ai-sdk/anthropic":
		header.Set("X-Api-Key", key)
		header.Set("Anthropic-Version", "2023-06-01")
		return post(baseURL+"/messages", header, map[string]any{
			"model": model, "max_tokens": 16, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "@ai-sdk/openai":
		header.Set("Authorization", "Bearer "+key)
		return post(baseURL+"/responses", header, map[string]any{"model": model, "input": "contract"})
	case "@ai-sdk/google":
		header.Set("X-Goog-Api-Key", key)
		return post(baseURL+"/models/"+model+":generateContent", header, map[string]any{
			"contents": []map[string]any{{"role": "user", "parts": []map[string]string{{"text": "contract"}}}},
		})
	case "@ai-sdk/openai-compatible":
		header.Set("Authorization", "Bearer "+key)
		return post(baseURL+"/chat/completions", header, map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	}
	check(fmt.Errorf("unknown package %q of the provider dagu", dagu.NPM))
	return 0
}

func (kilo) answer(text string, calls []toolCall) {
	var lines []string
	if len(calls) > 0 {
		lines = append(lines, stepStart)
		for n, call := range calls {
			lines = append(lines, fmt.Sprintf(`{"type":"tool_use","timestamp":1797257675654,"sessionID":"ses_1","part":{"id":"prt_call_%d","sessionID":"ses_1","messageID":"msg_1","type":"tool","callID":"call_%d","tool":"%s_%s","state":{"status":"completed","input":{},"output":"ok","title":"","metadata":{"truncated":false},"time":{"start":%d,"end":%d}}}}`,
				n, n, kiloServerNames[call.server], call.tool, 1797257675652+n, 1797257675653+n))
		}
		lines = append(lines, stepFinish("tool-calls"))
	}
	data, err := json.Marshal(text)
	check(err)
	lines = append(lines, stepStart,
		`{"type":"text","timestamp":1797257675683,"sessionID":"ses_1","part":{"id":"prt_text","sessionID":"ses_1","messageID":"msg_2","type":"text","text":`+string(data)+`,"time":{"start":1797257675681,"end":1797257675682}}}`,
		stepFinish("stop"))
	emit(0, lines...)
}

// failed prints the event error of a model request that got status.
func (kilo) failed(status int) {
	emit(1, fmt.Sprintf(`{"type":"error","timestamp":1797257678945,"sessionID":"ses_1","error":{"name":"APIError","data":{"message":"model request failed","statusCode":%d,"isRetryable":false}}}`, status))
}

// turns sends model turns until the relay refuses one: kilo keeps no limit
// of its own.
func (kilo) turns() { relayTurns() }

func (kilo) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// envReference is a reference {env:NAME} to a variable in the text of a
// config of kilo.
var envReference = regexp.MustCompile(`\{env:([^}]*)\}`)

// readConfig decodes text, a config of kilo, into v after it replaces each
// reference to a variable with the variable.
func readConfig(text string, v any) {
	text = envReference.ReplaceAllStringFunc(text, func(ref string) string {
		value, err := json.Marshal(os.Getenv(envReference.FindStringSubmatch(ref)[1]))
		check(err)
		return strings.Trim(string(value), `"`)
	})
	check(json.Unmarshal([]byte(text), v))
}

// Lines of the stream.
const stepStart = `{"type":"step_start","timestamp":1797257675654,"sessionID":"ses_1","part":{"id":"prt_step","sessionID":"ses_1","messageID":"msg_1","type":"step-start"}}`

// stepFinish is the line of the end of a step for reason.
func stepFinish(reason string) string {
	return `{"type":"step_finish","timestamp":1797257675662,"sessionID":"ses_1","part":{"id":"prt_finish","sessionID":"ses_1","messageID":"msg_1","type":"step-finish","reason":"` + reason +
		`","cost":0,"tokens":{"total":457,"input":444,"output":13,"reasoning":0,"cache":{"read":0,"write":0}}}}`
}
