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
	"strconv"
	"strings"
)

// providerConfig reads base_url and env_key of the provider dagu.
var providerConfig = regexp.MustCompile(`^model_providers\.dagu=\{.*base_url="([^"]*)".*env_key="([^"]*)"`)

// codex is a fake Codex CLI. It writes the variables that the adapter sets
// or removes, the entries and the config.toml of its CODEX_HOME, and its
// arguments, to cli.txt in its working directory, and prints the relay
// secret to stderr. It sends one Responses request with the model of
// --model to the base_url of the provider dagu that config.toml defines,
// with the variable of its env_key as the bearer key. It prints the answer to stdout, and exits 1 when the answer is not
// 200. With --json, as an agent.run step runs it, it reads its prompt from
// stdin, adds a line to calls.txt, and prints the answer as the agent
// message of a stream of JSON events instead. A prompt turns:<n> makes it
// send a request of the kind compaction, then n requests of the kind turn,
// each kind in the turn metadata of codex, up to the first answer that is
// not 200. The fake of Spec 091 covers the rest of agent.run. It writes its
// files in the project, the parent of the folder of its executable, since
// an agent.run step runs it in a folder of the attempt.
func main() {
	exe, err := os.Executable()
	if err != nil {
		fail(err)
	}
	if err := os.Chdir(filepath.Dir(filepath.Dir(exe))); err != nil {
		fail(err)
	}
	events := slices.Contains(os.Args, "--json")
	input := "Review."
	if events {
		prompt, err := io.ReadAll(os.Stdin)
		if err != nil {
			fail(err)
		}
		input = string(prompt)
		calls, err := os.OpenFile("calls.txt", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fail(err)
		}
		_, _ = fmt.Fprintln(calls, "call")
		_ = calls.Close()
	}
	home := os.Getenv("CODEX_HOME")
	config, err := os.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		fail(err)
	}
	settings := strings.Split(strings.TrimSpace(string(config)), "\n")
	var baseURL, keyEnv, model string
	for _, setting := range settings {
		if m := providerConfig.FindStringSubmatch(setting); m != nil {
			baseURL, keyEnv = m[1], m[2]
		}
	}
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == "--model" {
			model = os.Args[i+1]
		}
	}
	if baseURL == "" {
		fail(fmt.Errorf("no provider dagu in %q", settings))
	}
	secret := os.Getenv(keyEnv)

	var report strings.Builder
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY", "CODEX_HOME"} {
		fmt.Fprintf(&report, "%s=%s\n", name, os.Getenv(name))
	}
	fmt.Fprintf(&report, "base_url=%s\nsecret=%s\n", baseURL, secret)
	entries, err := os.ReadDir(home)
	if err != nil {
		fail(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	fmt.Fprintf(&report, "config_entries=%s\n", strings.Join(names, ","))
	fmt.Fprintf(&report, "config=%s\n", strings.Join(settings, " "))
	fmt.Fprintf(&report, "args=%s\n", strings.Join(os.Args[1:], " "))
	if err := os.WriteFile("cli.txt", []byte(report.String()), 0o600); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "relay secret %s\n", secret)

	request := map[string]any{"model": model, "stream": true, "input": input}
	kinds := []string{""}
	if count, ok := strings.CutPrefix(input, "turns:"); ok {
		n, err := strconv.Atoi(count)
		if err != nil {
			fail(err)
		}
		kinds = append([]string{"compaction"}, slices.Repeat([]string{"turn"}, n)...)
	}
	var status int
	var body string
	for _, kind := range kinds {
		if kind != "" {
			request["client_metadata"] = map[string]string{"x-codex-turn-metadata": `{"request_kind":"` + kind + `"}`}
		}
		if status, body = send(baseURL, secret, request); status != http.StatusOK {
			break
		}
	}
	if events {
		printEvents(status, body)
		return
	}
	if status != http.StatusOK {
		fail(fmt.Errorf("unexpected status: %d %s", status, body))
	}
	fmt.Println(body)
}

// send posts request to the Responses API at baseURL with secret as the
// bearer key, and returns the status and the body of the answer.
func send(baseURL, secret string, request map[string]any) (int, string) {
	data, err := json.Marshal(request)
	if err != nil {
		fail(err)
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/responses", strings.NewReader(string(data)))
	if err != nil {
		fail(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		fail(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		fail(err)
	}
	return resp.StatusCode, string(body)
}

// printEvents prints a stream of one turn whose agent message is text, and
// a failed turn that exits 1 when status, the status of the answer, is not
// 200.
func printEvents(status int, text string) {
	fmt.Println(`{"type":"thread.started","thread_id":"t-1"}`)
	fmt.Println(`{"type":"turn.started"}`)
	if status != http.StatusOK {
		fmt.Printf(`{"type":"turn.failed","error":{"message":"unexpected status %d"}}`+"\n", status)
		os.Exit(1)
	}
	message, err := json.Marshal(map[string]any{"type": "item.completed", "item": map[string]any{"id": "item_1", "type": "agent_message", "text": text}})
	if err != nil {
		fail(err)
	}
	fmt.Println(string(message))
	fmt.Println(`{"type":"turn.completed","usage":{"input_tokens":11,"output_tokens":7}}`)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
