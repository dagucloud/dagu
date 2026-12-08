package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// claude is a fake Claude Code CLI. It writes the variables that the
// adapter sets or removes, and its arguments, to cli.txt in its working
// directory, prints the relay secret to stderr, and sends one message
// request with the model of --model to ANTHROPIC_BASE_URL, with
// ANTHROPIC_API_KEY as its key. It prints the answer to stdout, and exits 1
// when the answer is not 200.
func main() {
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

	model := ""
	for i, arg := range os.Args {
		if arg == "--model" && i+1 < len(os.Args) {
			model = os.Args[i+1]
		}
	}
	req, err := http.NewRequest(http.MethodPost, os.Getenv("ANTHROPIC_BASE_URL")+"/v1/messages",
		strings.NewReader(`{"model":"`+model+`","max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`))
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
	if resp.StatusCode != http.StatusOK {
		fail(fmt.Errorf("API Error: %d %s", resp.StatusCode, body))
	}
	fmt.Println(string(body))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
