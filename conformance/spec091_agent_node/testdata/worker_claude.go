package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// claude is a fake Claude Code CLI for an agent.run step on a worker. It
// refuses an ANTHROPIC_BASE_URL that is not a loopback relay, so that no test
// reaches a real model. It writes its arguments to cli.txt in its working
// directory, sends one message request with the model of --model to
// ANTHROPIC_BASE_URL, with ANTHROPIC_API_KEY as its key, and prints a stream
// that starts with the event system/init and ends with the answer as its
// result message. It exits 1 when the answer is not 200.
func main() {
	baseURL := os.Getenv("ANTHROPIC_BASE_URL")
	if err := requireLoopback(baseURL); err != nil {
		fail(err)
	}
	if err := os.WriteFile("cli.txt", []byte("args="+strings.Join(os.Args[1:], " ")+"\n"), 0o600); err != nil {
		fail(err)
	}
	fmt.Println(`{"type":"system","subtype":"init","mcp_servers":[]}`)

	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/messages",
		strings.NewReader(`{"model":"`+flag("--model")+`","max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`))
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

	result := map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": string(body)}
	if resp.StatusCode != http.StatusOK {
		result["is_error"], result["api_error_status"] = true, resp.StatusCode
	}
	line, err := json.Marshal(result)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
	if resp.StatusCode != http.StatusOK {
		os.Exit(1)
	}
}

// requireLoopback fails unless raw is a URL of a loopback host.
func requireLoopback(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return fmt.Errorf("ANTHROPIC_BASE_URL %q is not a loopback relay", raw)
	}
	return nil
}

// flag returns the value of the flag name, or "" without it.
func flag(name string) string {
	for i, arg := range os.Args {
		if arg == name && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return ""
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
