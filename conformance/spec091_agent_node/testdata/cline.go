package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of the Cline CLI. Its prompt is its stdin, which it reads
// only after the prompt argument " ", as the CLI does in JSON mode.
var cli dialect = &cline{}

// cline is the dialect of the Cline CLI: the relay is the base URL of the
// last used provider of providers.json, with the key of the variable of
// that provider, the MCP servers are those of cline_mcp_settings.json, both
// in the settings folder of the data folder of --data-dir, and the stream is
// that of --json.
type cline struct {
	settingsDir string
}

func (c *cline) start(int) string {
	if !slices.Contains(os.Args[1:], " ") {
		check(fmt.Errorf("JSON output mode requires a prompt argument: %q", os.Args[1:]))
	}
	c.settingsDir = filepath.Join(argValue("--data-dir"), "settings")
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	return strings.TrimSpace(string(prompt))
}

func (c *cline) server(name string) (string, headers) {
	var settings struct {
		MCPServers map[string]struct {
			URL     string  `json:"url"`
			Headers headers `json:"headers"`
		} `json:"mcpServers"`
	}
	c.read("cline_mcp_settings.json", &settings)
	server, ok := settings.MCPServers[name]
	if !ok {
		check(fmt.Errorf("no MCP server %q in the settings", name))
	}
	return server.URL, server.Headers
}

func (c *cline) send() int {
	var settings struct {
		LastUsedProvider string `json:"lastUsedProvider"`
		Providers        map[string]struct {
			Settings struct {
				BaseURL string `json:"baseUrl"`
			} `json:"settings"`
		} `json:"providers"`
	}
	c.read("providers.json", &settings)
	provider := settings.LastUsedProvider
	baseURL, model := settings.Providers[provider].Settings.BaseURL, argValue("--model")
	header := http.Header{}
	switch provider {
	case "anthropic":
		header.Set("X-Api-Key", os.Getenv("ANTHROPIC_API_KEY"))
		header.Set("Anthropic-Version", "2023-06-01")
		return post(baseURL+"/messages", header, map[string]any{
			"model": model, "max_tokens": 16, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "openai-compatible":
		header.Set("Authorization", "Bearer "+os.Getenv("OPENAI_API_KEY"))
		return post(baseURL+"/chat/completions", header, map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "gemini":
		header.Set("X-Goog-Api-Key", os.Getenv("GEMINI_API_KEY"))
		return post(baseURL+"/models/"+model+":generateContent", header, map[string]any{
			"contents": []map[string]any{{"role": "user", "parts": []map[string]string{{"text": "contract"}}}},
		})
	}
	check(fmt.Errorf("no provider %q in the settings", provider))
	return 0
}

func (*cline) answer(text string, calls []toolCall) {
	lines := []string{usage}
	for n, call := range calls {
		lines = append(lines, fmt.Sprintf(
			`{"type":"agent_event","event":{"type":"content_start","contentType":"tool","toolName":"%s__%s","toolCallId":"call_%d","input":{}}}`,
			call.server, call.tool, n))
	}
	result, err := json.Marshal(text)
	check(err)
	emit(0, append(lines, usage,
		`{"type":"run_result","finishReason":"completed","iterations":2,"text":`+string(result)+`}`)...)
}

func (*cline) failed(status int) {
	class := "unknown"
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		class = "auth"
	}
	emit(1,
		fmt.Sprintf(`{"type":"agent_event","event":{"type":"error","error":{"name":"Error","message":"status %d"},"errorClass":%q,"recoverable":false,"iteration":1}}`, status, class),
		fmt.Sprintf(`{"type":"run_result","finishReason":"error","iterations":1,"text":"status %d"}`, status))
}

// turns sends model turns until the relay refuses one: cline keeps no limit
// of its own.
func (*cline) turns() { relayTurns() }

func (*cline) play(scenario string, _ int) {
	check(fmt.Errorf("the fake cline plays no scenario %q", scenario))
}

// usage is the event of one model request.
const usage = `{"type":"agent_event","event":{"type":"usage","inputTokens":111,"outputTokens":7,"totalInputTokens":111,"totalOutputTokens":7,"totalCost":0}}`

// read decodes the file name of the settings folder into v.
func (c *cline) read(name string, v any) {
	data, err := fileutil.ReadFile(filepath.Join(c.settingsDir, name))
	check(err)
	check(json.Unmarshal(data, v))
}
