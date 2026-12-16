package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// envReference is the {env:<variable>} form of a config value of opencode.
var envReference = regexp.MustCompile(`^\{env:([^}]+)\}$`)

// opencode is a fake OpenCode CLI. It writes the variables that the adapter
// sets or removes, the policies and the provider dagu of
// OPENCODE_CONFIG_CONTENT, the entries of the folder of its data home, and
// its arguments to cli.txt in its working directory, and prints the relay
// secret to stderr. It sends one request with the model of --model, less
// its provider and its effort, to the baseURL of dagu in the protocol of
// its provider package, with the variable that its apiKey names as the key.
// It prints the answer to stdout, and exits 1 when the answer is not 200.
func main() {
	var config struct {
		Policies  json.RawMessage `json:"policies"`
		Providers map[string]struct {
			Package  string `json:"package"`
			Settings struct {
				BaseURL string `json:"baseURL"`
				APIKey  string `json:"apiKey"`
			} `json:"settings"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(os.Getenv("OPENCODE_CONFIG_CONTENT")), &config); err != nil {
		fail(fmt.Errorf("OPENCODE_CONFIG_CONTENT: %w", err))
	}
	dagu, ok := config.Providers["dagu"]
	if !ok {
		fail(fmt.Errorf("no provider dagu in OPENCODE_CONFIG_CONTENT"))
	}
	keyRef := envReference.FindStringSubmatch(dagu.Settings.APIKey)
	if keyRef == nil {
		fail(fmt.Errorf("the apiKey of dagu is not a variable: %q", dagu.Settings.APIKey))
	}
	secret := os.Getenv(keyRef[1])

	var report strings.Builder
	for _, name := range []string{
		"OPENCODE_API_KEY", "OPENCODE_AUTH_CONTENT", "OPENCODE_DISABLE_PROJECT_CONFIG", "OPENCODE_DISABLE_CLAUDE_CODE",
		"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME",
	} {
		fmt.Fprintf(&report, "%s=%s\n", name, os.Getenv(name))
	}
	fmt.Fprintf(&report, "policies=%s\npackage=%s\nbase_url=%s\nsecret=%s\n",
		config.Policies, dagu.Package, dagu.Settings.BaseURL, secret)
	entries, err := fileutil.ReadDir(filepath.Dir(os.Getenv("XDG_DATA_HOME")))
	if err != nil {
		fail(err)
	}
	fmt.Fprintf(&report, "home_entries=%d\n", len(entries))
	fmt.Fprintf(&report, "args=%s\n", strings.Join(os.Args[1:], " "))
	if err := os.WriteFile("cli.txt", []byte(report.String()), 0o600); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "relay secret %s\n", secret)

	model := ""
	for i, arg := range os.Args {
		if arg == "--model" && i+1 < len(os.Args) {
			model, _, _ = strings.Cut(strings.TrimPrefix(os.Args[i+1], "dagu/"), "#")
		}
	}
	var req *http.Request
	switch dagu.Package {
	case "@opencode/ai/providers/anthropic":
		req, err = http.NewRequest(http.MethodPost, dagu.Settings.BaseURL+"/messages",
			strings.NewReader(`{"model":"`+model+`","max_tokens":16,"messages":[{"role":"user","content":"Review."}]}`))
		if err == nil {
			req.Header.Set("X-Api-Key", secret)
			req.Header.Set("Anthropic-Version", "2023-06-01")
		}
	case "@opencode/ai/providers/openai-compatible":
		req, err = http.NewRequest(http.MethodPost, dagu.Settings.BaseURL+"/chat/completions",
			strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"Review."}]}`))
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
	default:
		fail(fmt.Errorf("unknown package %q", dagu.Package))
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
