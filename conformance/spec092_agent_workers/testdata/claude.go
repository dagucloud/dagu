package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// claude is a fake Claude Code CLI for an agent.run step. It writes its
// arguments to cli.txt in its working directory, sends one message request
// with the model of --model to ANTHROPIC_BASE_URL, with ANTHROPIC_API_KEY as
// its key, and prints a stream that starts with the event system/init and
// ends with the answer as its result message. It exits 1 when the answer is
// not 200.
func main() {
	if err := os.WriteFile("cli.txt", []byte("args="+strings.Join(os.Args[1:], " ")+"\n"), 0o600); err != nil {
		fail(err)
	}
	fmt.Println(`{"type":"system","subtype":"init","mcp_servers":[]}`)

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

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
