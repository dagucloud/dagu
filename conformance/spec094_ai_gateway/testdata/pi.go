package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// pi is a fake pi CLI. It writes the variables that the adapter sets or
// removes, the provider dagu of models.json in PI_CODING_AGENT_DIR, the
// entries of that folder, and its arguments to cli.txt in its working
// directory, and prints the relay secret to stderr. It sends one request
// with the model of --model to the baseUrl of dagu in the protocol of its
// api, with the variable that its apiKey names as the key. It prints the
// answer to stdout, and exits 1 when the answer is not 200.
func main() {
	agentDir := os.Getenv("PI_CODING_AGENT_DIR")
	data, err := fileutil.ReadFile(filepath.Join(agentDir, "models.json"))
	if err != nil {
		fail(err)
	}
	var config struct {
		Providers map[string]struct {
			BaseURL string `json:"baseUrl"`
			API     string `json:"api"`
			APIKey  string `json:"apiKey"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		fail(fmt.Errorf("models.json: %w", err))
	}
	dagu, ok := config.Providers["dagu"]
	if !ok {
		fail(fmt.Errorf("no provider dagu in models.json"))
	}
	keyEnv, ok := strings.CutPrefix(dagu.APIKey, "$")
	if !ok {
		fail(fmt.Errorf("the apiKey of dagu is not a variable: %q", dagu.APIKey))
	}
	secret := os.Getenv(keyEnv)

	var report strings.Builder
	for _, name := range []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR", "PI_PACKAGE_DIR"} {
		fmt.Fprintf(&report, "%s=%s\n", name, os.Getenv(name))
	}
	fmt.Fprintf(&report, "providers=%d\napi=%s\nbase_url=%s\nsecret=%s\n", len(config.Providers), dagu.API, dagu.BaseURL, secret)
	entries, err := fileutil.ReadDir(agentDir)
	if err != nil {
		fail(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	fmt.Fprintf(&report, "agent_entries=%s\n", strings.Join(names, ","))
	fmt.Fprintf(&report, "args=%s\n", strings.Join(os.Args[1:], " "))
	if err := os.WriteFile("cli.txt", []byte(report.String()), 0o600); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "relay secret %s\n", secret)

	model := ""
	for i, arg := range os.Args {
		if arg == "--model" && i+1 < len(os.Args) {
			model = os.Args[i+1]
		}
	}
	var req *http.Request
	switch dagu.API {
	case "anthropic-messages":
		req, err = http.NewRequest(http.MethodPost, dagu.BaseURL+"/v1/messages",
			strings.NewReader(`{"model":"`+model+`","max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`))
		if err == nil {
			req.Header.Set("X-Api-Key", secret)
			req.Header.Set("Anthropic-Version", "2023-06-01")
		}
	case "openai-responses":
		req, err = http.NewRequest(http.MethodPost, dagu.BaseURL+"/responses",
			strings.NewReader(`{"model":"`+model+`","input":"Review."}`))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	case "openai-completions":
		req, err = http.NewRequest(http.MethodPost, dagu.BaseURL+"/chat/completions",
			strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"Review."}]}`))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	default:
		fail(fmt.Errorf("unknown api %q", dagu.API))
	}
	if err != nil {
		fail(err)
	}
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
	if resp.StatusCode != http.StatusOK {
		fail(fmt.Errorf("unexpected status: %d %s", resp.StatusCode, body))
	}
	fmt.Println(string(body))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
