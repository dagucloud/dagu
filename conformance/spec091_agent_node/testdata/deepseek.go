package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// cli is the fake of dsh. Its prompt is its stdin, which it records to
// stdin.<n>.txt. It reads the route dagu from the cordis.patch.yml of
// DSH_HOME and its MCP servers from the patch layers of --patch, as dsh
// does, and refuses --patch after an option of the headless app, as the
// launcher of dsh does.
var cli dialect = deepseek{}

// deepseek is the dialect of dsh: each patch layer is a list of rows in
// JSON, the relay is the route dagu of the pi-ai package with the key of
// the variable that its apiKeyEnv names, and the stream is that of --json,
// which ends with the event final.
type deepseek struct{}

func (deepseek) start(n int) string {
	// The launcher reads its options up to the first one it does not know.
	app := 1
	for app+1 < len(os.Args) && (os.Args[app] == "--profile" || os.Args[app] == "--patch") {
		app += 2
	}
	if slices.Contains(os.Args[app:], "--patch") {
		emit(1, `{"type":"error","message":"unknown option '--patch'"}`)
	}
	if len(os.Args) < 3 || !slices.Equal(os.Args[len(os.Args)-2:], []string{"--", "-"}) {
		check(fmt.Errorf("the prompt is not on stdin: %q", os.Args[1:]))
	}
	prompt, err := io.ReadAll(os.Stdin)
	check(err)
	record(n, "stdin", string(prompt))
	return string(prompt)
}

func (deepseek) server(name string) (string, headers) {
	for i, arg := range os.Args {
		if arg != "--patch" || i+1 >= len(os.Args) {
			continue
		}
		for _, row := range readPatch(os.Args[i+1]) {
			for _, entry := range row.Insert {
				var client struct {
					ServerName string  `json:"serverName"`
					URL        string  `json:"url"`
					Headers    headers `json:"headers"`
				}
				check(json.Unmarshal(entry.Config, &client))
				if entry.Name == "@deepseek-ai/dsh-mcp-client" && client.ServerName == name {
					return client.URL, client.Headers
				}
			}
		}
	}
	check(fmt.Errorf("no patch layer has the MCP server %q", name))
	return "", nil
}

func (deepseek) send() int {
	var route struct {
		Provider  string `json:"provider"`
		API       string `json:"api"`
		BaseURL   string `json:"baseURL"`
		APIKeyEnv string `json:"apiKeyEnv"`
		Models    []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	for _, row := range readPatch(filepath.Join(os.Getenv("DSH_HOME"), "cordis.patch.yml")) {
		for _, entry := range row.Insert {
			if entry.Name == "@deepseek-ai/dsh-llm-pi-ai/provider" {
				check(json.Unmarshal(entry.Config, &route))
			}
		}
	}
	if route.Provider != "dagu" || len(route.Models) != 1 {
		check(fmt.Errorf("DSH_HOME has no route dagu with one model"))
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+os.Getenv(route.APIKeyEnv))
	model := route.Models[0].ID
	switch route.API {
	case "openai-completions":
		return post(route.BaseURL+"/chat/completions", header, map[string]any{
			"model": model, "messages": []map[string]string{{"role": "user", "content": "contract"}},
		})
	case "openai-responses":
		return post(route.BaseURL+"/responses", header, map[string]any{"model": model, "input": "contract"})
	}
	check(fmt.Errorf("the fake speaks no api %q", route.API))
	return 0
}

func (deepseek) answer(text string, calls []toolCall) {
	lines := []string{session, turnStart, stepStart}
	for n, call := range calls {
		lines = append(lines,
			fmt.Sprintf(`{"type":"tool_call","callId":"call_%d","tool":"mcp__%s__%s","input":{}}`, n, call.server, call.tool),
			fmt.Sprintf(`{"type":"tool_result","callId":"call_%d","status":"completed","result":"ok"}`, n))
	}
	data, err := json.Marshal(text)
	check(err)
	lines = append(lines, `{"type":"text","text":`+string(data)+`}`, stepEnd,
		`{"type":"status","phase":"turn_end","turn":1,"reason":{"kind":"completed"}}`,
		`{"type":"final","sessionId":"session-1","reason":{"kind":"completed"},"text":`+string(data)+`}`)
	emit(0, lines...)
}

// failed prints the end of a turn whose model request got status, with the
// failure code of dsh for it, and exits 1.
func (deepseek) failed(status int) {
	code := fmt.Sprintf("HTTP_%d", status)
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		code = "AUTH"
	case http.StatusTooManyRequests:
		code = "RATE_LIMIT"
	}
	reason := fmt.Sprintf(`{"kind":"error","error":{"message":"%d: model request failed","code":"%s","status":%d}}`, status, code, status)
	emit(1, session, turnStart, stepStart,
		`{"type":"status","phase":"step_end","turn":1,"step":1,"usage":{"inputTokens":0,"outputTokens":0,"totalTokens":0}}`,
		`{"type":"status","phase":"turn_end","turn":1,"reason":`+reason+`}`,
		`{"type":"final","sessionId":"session-1","reason":`+reason+`,"text":""}`)
}

// turns sends model turns until the relay refuses one: dsh keeps no limit
// of its own.
func (deepseek) turns() { relayTurns() }

func (deepseek) play(scenario string, _ int) {
	fmt.Fprintf(os.Stderr, "unknown scenario %q\n", scenario)
	os.Exit(64)
}

// patchRow is the part of a row of a patch layer that the fake reads.
type patchRow struct {
	Insert []struct {
		Name   string          `json:"name"`
		Config json.RawMessage `json:"config"`
	} `json:"insert"`
}

// readPatch decodes the patch layer of path, which the driver writes as
// JSON.
func readPatch(path string) []patchRow {
	data, err := fileutil.ReadFile(path)
	check(err)
	var rows []patchRow
	check(json.Unmarshal(data, &rows))
	return rows
}

// Lines of the stream.
const (
	session   = `{"type":"session","sessionId":"session-1","cwd":"/work"}`
	turnStart = `{"type":"status","phase":"turn_start","turn":1}`
	stepStart = `{"type":"status","phase":"step_start","turn":1,"step":1}`
	stepEnd   = `{"type":"status","phase":"step_end","turn":1,"step":1,"usage":{"inputTokens":111,"outputTokens":7,"totalTokens":118}}`
)
