package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// claude is a fake Claude Code CLI. It writes the variables that the
// adapter sets or removes, and its arguments, to cli.txt in its working
// directory, prints the relay secret to stderr, and sends one message
// request with the model of --model to ANTHROPIC_BASE_URL, with
// ANTHROPIC_API_KEY as its key, or the body of body.json when its working
// directory holds that file. It sends nothing to a base URL that is not
// loopback, and follows no redirect. It acknowledges the n-th ping event of
// the answer, once it has arrived, by creating ping-<n>.txt. It prints the answer to stdout. When
// the answer is not 200, it writes the status and the body to refusal.txt
// and exits 1. With --output-format stream-json, as an
// agent.run step runs it, it prints the answer as the result message of a
// stream that starts with the event system/init instead, and adds a line to
// calls.txt. The fake of Spec 091 covers the rest of agent.run.
func main() {
	stream := slices.Contains(os.Args, "stream-json")
	if stream {
		calls, err := os.OpenFile("calls.txt", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fail(err)
		}
		_, _ = fmt.Fprintln(calls, "call")
		_ = calls.Close()
	}
	var report strings.Builder
	for _, name := range []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CONFIG_DIR"} {
		fmt.Fprintf(&report, "%s=%s\n", name, os.Getenv(name))
	}
	entries, err := os.ReadDir(os.Getenv("CLAUDE_CONFIG_DIR"))
	if err != nil {
		fail(err)
	}
	fmt.Fprintf(&report, "config_entries=%d\n", len(entries))
	fmt.Fprintf(&report, "args=%s\n", strings.Join(os.Args[1:], " "))
	if err := os.WriteFile("cli.txt", []byte(report.String()), 0o600); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "relay secret %s\n", os.Getenv("ANTHROPIC_API_KEY"))
	if stream {
		fmt.Println(`{"type":"system","subtype":"init","mcp_servers":[]}`)
	}

	model := ""
	for i, arg := range os.Args {
		if arg == "--model" && i+1 < len(os.Args) {
			model = os.Args[i+1]
		}
	}
	request := []byte(`{"model":"` + model + `","max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`)
	if data, err := fileutil.ReadFile("body.json"); err == nil {
		request = data
	}
	baseURL := os.Getenv("ANTHROPIC_BASE_URL")
	if !loopback(baseURL) {
		fail(fmt.Errorf("the base URL %q is not loopback", baseURL))
	}
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/messages", bytes.NewReader(request))
	if err != nil {
		fail(err)
	}
	req.Header.Set("X-Api-Key", os.Getenv("ANTHROPIC_API_KEY"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Anthropic-Version", "2023-06-01")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		fail(err)
	}
	body, err := readAnswer(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		fail(err)
	}
	if resp.StatusCode != http.StatusOK {
		refusal := fmt.Sprintf("%d\n%s", resp.StatusCode, body)
		if err := os.WriteFile("refusal.txt", []byte(refusal), 0o600); err != nil {
			fail(err)
		}
	}
	if stream {
		printResult(resp.StatusCode, string(body))
		return
	}
	if resp.StatusCode != http.StatusOK {
		fail(fmt.Errorf("API Error: %d %s", resp.StatusCode, body))
	}
	fmt.Println(string(body))
}

// loopback reports whether raw is a URL of a loopback host.
func loopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// readAnswer reads the whole body, one server-sent event at a time. It
// creates ping-<n>.txt once the n-th event of the type ping has arrived.
func readAnswer(body io.Reader) ([]byte, error) {
	reader := bufio.NewReader(body)
	var answer []byte
	pings := 0
	event := 0
	for {
		line, err := reader.ReadBytes('\n')
		answer = append(answer, line...)
		if errors.Is(err, io.EOF) {
			return answer, nil
		}
		if err != nil {
			return nil, err
		}
		switch {
		case string(line) == "\n":
			event = len(answer)
		case len(answer)-len(line) == event && string(line) == "event: ping\n":
			pings++
			if err := os.WriteFile(fmt.Sprintf("ping-%d.txt", pings), nil, 0o600); err != nil {
				return nil, err
			}
		}
	}
}

// printResult prints the result message of a stream with text, and exits 1
// when status, the status of the answer, is not 200.
func printResult(status int, text string) {
	result := map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": text}
	if status != http.StatusOK {
		result["is_error"], result["api_error_status"] = true, status
	}
	line, err := json.Marshal(result)
	if err != nil {
		fail(err)
	}
	fmt.Println(string(line))
	if status != http.StatusOK {
		os.Exit(1)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
