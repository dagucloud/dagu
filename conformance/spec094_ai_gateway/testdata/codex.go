package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// codex is a fake Codex CLI. It writes the variables that the adapter sets
// or removes, the selected provider and the effort of config.toml in
// CODEX_HOME, the entries of that folder, and its arguments to cli.txt in
// its working directory, and prints the relay secret to stderr. It sends
// one Responses request with the model of --model to the base_url of the
// selected provider, with the variable of its env_key as the bearer key.
// It prints the answer to stdout, and exits 1 when the answer is not 200.
func main() {
	home := os.Getenv("CODEX_HOME")
	data, err := fileutil.ReadFile(filepath.Join(home, "config.toml"))
	if err != nil {
		fail(err)
	}
	var config struct {
		ModelReasoningEffort string `toml:"model_reasoning_effort"`
		ModelProvider        string `toml:"model_provider"`
		ModelProviders       map[string]struct {
			BaseURL string `toml:"base_url"`
			EnvKey  string `toml:"env_key"`
			WireAPI string `toml:"wire_api"`
		} `toml:"model_providers"`
	}
	if err := toml.Unmarshal(data, &config); err != nil {
		fail(fmt.Errorf("config.toml: %w", err))
	}
	provider, ok := config.ModelProviders[config.ModelProvider]
	if !ok {
		fail(fmt.Errorf("no provider %q in config.toml", config.ModelProvider))
	}
	baseURL, keyEnv := provider.BaseURL, provider.EnvKey
	var model string
	for i := 1; i+1 < len(os.Args); i++ {
		if os.Args[i] == "--model" {
			model = os.Args[i+1]
		}
	}
	secret := os.Getenv(keyEnv)

	var report strings.Builder
	for _, name := range []string{"OPENAI_API_KEY", "OPENAI_BASE_URL", "CODEX_API_KEY", "CODEX_HOME"} {
		fmt.Fprintf(&report, "%s=%s\n", name, os.Getenv(name))
	}
	fmt.Fprintf(&report, "provider=%s\nwire_api=%s\neffort=%s\nbase_url=%s\nsecret=%s\n",
		config.ModelProvider, provider.WireAPI, config.ModelReasoningEffort, baseURL, secret)
	entries, err := fileutil.ReadDir(home)
	if err != nil {
		fail(err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	fmt.Fprintf(&report, "home_entries=%s\n", strings.Join(names, ","))
	fmt.Fprintf(&report, "args=%s\n", strings.Join(os.Args[1:], " "))
	if err := os.WriteFile("cli.txt", []byte(report.String()), 0o600); err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "relay secret %s\n", secret)

	req, err := http.NewRequest(http.MethodPost, baseURL+"/responses",
		strings.NewReader(`{"model":"`+model+`","stream":true,"input":"Review."}`))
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
	if resp.StatusCode != http.StatusOK {
		fail(fmt.Errorf("unexpected status: %d %s", resp.StatusCode, body))
	}
	fmt.Println(string(body))
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
