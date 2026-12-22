// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	secretref "github.com/dagucloud/dagu/v2/internal/secret/ref"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeEnvVarExpr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "EmptyString",
			input:    "",
			expected: "",
		},
		{
			name:     "PlainVariableName",
			input:    "OPENAI_API_KEY",
			expected: "${OPENAI_API_KEY}",
		},
		{
			name:     "DollarPrefix",
			input:    "$ANTHROPIC_KEY",
			expected: "${ANTHROPIC_KEY}",
		},
		{
			name:     "BracedFormat",
			input:    "${MY_API_KEY}",
			expected: "${MY_API_KEY}",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result := runtime.NormalizeEnvVarExpr(tc.input)
			assert.Equal(t, tc.expected, result)
		})
	}
}

func TestEffectiveLLMConfigPreservesAgentContextLimits(t *testing.T) {
	t.Parallel()

	maxContextTokens := 100000
	observationMaxBytes := 8192
	observationKeepRecent := 2
	cfg := &ir.LLMConfig{
		MaxContextTokens:      &maxContextTokens,
		ObservationMaxBytes:   &observationMaxBytes,
		ObservationKeepRecent: &observationKeepRecent,
	}

	got := runtime.EffectiveLLMConfig(cfg, ir.ModelEntry{Provider: "openai", Name: "test"})
	assert.Equal(t, 100000, *got.MaxContextTokens)
	assert.Equal(t, 8192, *got.ObservationMaxBytes)
	assert.Equal(t, 2, *got.ObservationKeepRecent)
}

// Each model of a step keeps the tool limits of the step.
func TestEffectiveLLMConfigKeepsToolLimits(t *testing.T) {
	t.Parallel()

	maxTools, resultMax := 3, 0
	cfg := &ir.LLMConfig{MaxTools: &maxTools, ToolResultMaxBytes: &resultMax}

	got := runtime.EffectiveLLMConfig(cfg, ir.ModelEntry{Provider: "openai", Name: "test"})
	assert.Equal(t, &maxTools, got.MaxTools)
	assert.Equal(t, &resultMax, got.ToolResultMaxBytes)
}

// A model entry's provider order replaces the shared one; an entry without
// one keeps the shared order.
func TestEffectiveLLMConfigProviderOrder(t *testing.T) {
	t.Parallel()

	cfg := &ir.LLMConfig{ProviderOrder: []string{"azure/eu"}}

	own := runtime.EffectiveLLMConfig(cfg, ir.ModelEntry{Provider: "openrouter", Name: "a", ProviderOrder: []string{"openai"}})
	assert.Equal(t, []string{"openai"}, own.ProviderOrder)
	shared := runtime.EffectiveLLMConfig(cfg, ir.ModelEntry{Provider: "openrouter", Name: "b"})
	assert.Equal(t, []string{"azure/eu"}, shared.ProviderOrder)
}

// Validation cannot check a provider named by a value reference, so the
// provider is refused once the reference has resolved to another provider.
func TestNewLLMProviderRefusesProviderOrder(t *testing.T) {
	t.Parallel()

	_, err := runtime.NewLLMProvider(context.Background(), &ir.LLMConfig{
		Provider:      "anthropic",
		Model:         "claude-sonnet-4-6",
		ProviderOrder: []string{"azure/eu"},
	})
	require.ErrorContains(t, err, `provider_order is only supported by the openrouter provider, not "anthropic"`)
}

// askWithoutKey sends a chat request with cfg and the variables of env to a
// server that refuses each request with a 401. It returns the credential
// headers of each request that the server received, and the error. The process
// holds an OpenAI key, which no step declares.
func askWithoutKey(t *testing.T, cfg *ir.LLMConfig, env runtime.Env) ([][]string, error) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "sk-process-key")

	var requests [][]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var credentials []string
		for _, header := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
			credentials = append(credentials, r.Header.Values(header)...)
		}
		requests = append(requests, credentials)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	cfg.Model, cfg.BaseURL = "test-model", server.URL
	ctx := runtime.WithEnv(t.Context(), env)
	// A step that asks its model nothing runs without the key.
	provider, err := runtime.NewLLMProvider(ctx, cfg)
	require.NoError(t, err)
	_, err = provider.Chat(ctx, &llmpkg.ChatRequest{
		Model:    cfg.Model,
		Messages: []llmpkg.Message{{Role: llmpkg.RoleUser, Content: "hello"}},
	})
	server.Close()
	return requests, err
}

// A step that names its key variable sends nothing when the variable has no
// key, and the error names the variable and never a value.
func TestLLMProviderMissingKey(t *testing.T) {
	envOf := func(value string) runtime.Env {
		return runtime.Env{Scope: cmnvalue.NewEnvScope(nil, false).WithEntry("GATEWAY_KEY", value, cmnvalue.EnvSourceDAGEnv)}
	}
	unset := runtime.Env{Scope: cmnvalue.NewEnvScope(nil, false)}
	inDAG := unset
	inDAG.DAG = &ir.DAG{}
	// Only the step push lists the secret that the DAG declares.
	unlisted := unset
	unlisted.Step = ir.Step{Name: "ask"}
	unlisted.DAG = &ir.DAG{
		Secrets: []secretref.Ref{{Name: "GATEWAY_KEY", Ref: "gateway-key"}},
		Steps:   []ir.Step{unlisted.Step, {Name: "push", Secrets: []string{"GATEWAY_KEY"}}},
	}

	// The secret reaches the step, but its value is empty.
	emptySecret := envOf("")
	emptySecret.DAG = &ir.DAG{Secrets: []secretref.Ref{{Name: "GATEWAY_KEY", Ref: "gateway-key"}}}
	hexKey := "d41d8cd98f00b204e9800998ecf8427e"

	for name, tc := range map[string]struct {
		provider string
		keyName  string
		env      runtime.Env
		want     string
	}{
		"OpenAI":     {"openai", "GATEWAY_KEY", unset, "the variable GATEWAY_KEY is unset or empty"},
		"OpenCode":   {"opencode", "GATEWAY_KEY", unset, "the variable GATEWAY_KEY is unset or empty"},
		"OpenRouter": {"openrouter", "GATEWAY_KEY", unset, "the variable GATEWAY_KEY is unset or empty"},
		"ZAI":        {"zai", "GATEWAY_KEY", unset, "the variable GATEWAY_KEY is unset or empty"},
		"Anthropic":  {"anthropic", "GATEWAY_KEY", unset, "the variable GATEWAY_KEY is unset or empty"},
		"Gemini":     {"gemini", "GATEWAY_KEY", unset, "the variable GATEWAY_KEY is unset or empty"},
		"NoScope":    {"openai", "GATEWAY_KEY", runtime.Env{}, "the variable GATEWAY_KEY is unset or empty"},
		"EnvForm":    {"openai", "${env.GATEWAY_KEY}", unset, "the variable GATEWAY_KEY is unset or empty"},
		"Empty":      {"openai", "GATEWAY_KEY", envOf(""), "the variable GATEWAY_KEY is unset or empty"},
		// env: GATEWAY_KEY: ${GATEWAY_KEY} keeps the reference when the
		// Dagu process has no such variable.
		"Unresolved":    {"openai", "GATEWAY_KEY", envOf("${GATEWAY_KEY}"), "the variable GATEWAY_KEY is unset or empty"},
		"BareReference": {"openai", "GATEWAY_KEY", envOf("$GATEWAY_KEY"), "the variable GATEWAY_KEY is unset or empty"},
		"InDAG":         {"openai", "GATEWAY_KEY", inDAG, "declare it under secrets in the DAG"},
		"EmptySecret":   {"openai", "GATEWAY_KEY", emptySecret, "the variable GATEWAY_KEY is unset or empty; if the server"},
		"KeylessHint":   {"openai", "GATEWAY_KEY", unset, "if the server needs no key, remove api_key_name"},
		"Unlisted":      {"openai", "GATEWAY_KEY", unlisted, "this step does not get the secret GATEWAY_KEY"},
		"KeyAsName":     {"openai", "sk-pasted-key", unset, "api_key_name must be the name of an environment variable"},
		// This key is a valid variable name.
		"HexKeyAsName": {"openai", hexKey, inDAG, "the variable named by api_key_name is unset or empty"},
	} {
		t.Run(name, func(t *testing.T) {
			requests, err := askWithoutKey(t, &ir.LLMConfig{Provider: tc.provider, APIKeyName: tc.keyName}, tc.env)
			require.ErrorIs(t, err, llmpkg.ErrNoAPIKey)
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error(), "sk-")
			assert.NotContains(t, err.Error(), hexKey)
			assert.Empty(t, requests)
		})
	}
}

// A server that may need no key gets the request without a credential. Its 401
// names the variable that would hold the key.
func TestLLMProviderKeylessServer(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg      ir.LLMConfig
		variable string
	}{
		"OpenAI":       {ir.LLMConfig{Provider: "openai"}, "OPENAI_API_KEY"},
		"OpenCode":     {ir.LLMConfig{Provider: "opencode"}, "OPENCODE_API_KEY"},
		"OpenRouter":   {ir.LLMConfig{Provider: "openrouter"}, "OPENROUTER_API_KEY"},
		"ZAI":          {ir.LLMConfig{Provider: "zai"}, "ZAI_API_KEY"},
		"Anthropic":    {ir.LLMConfig{Provider: "anthropic"}, "ANTHROPIC_API_KEY"},
		"Gemini":       {ir.LLMConfig{Provider: "gemini"}, "GOOGLE_API_KEY"},
		"Local":        {ir.LLMConfig{Provider: "local"}, ""},
		"LocalWithKey": {ir.LLMConfig{Provider: "local", APIKeyName: "LOCAL_KEY"}, "LOCAL_KEY"},
	} {
		t.Run(name, func(t *testing.T) {
			requests, err := askWithoutKey(t, &tc.cfg, runtime.Env{Scope: cmnvalue.NewEnvScope(nil, false)})
			require.ErrorContains(t, err, "status 401")
			require.ErrorContains(t, err, tc.variable)
			assert.Equal(t, [][]string{nil}, requests)
		})
	}
}

// The provider's own endpoint always needs the key, however base_url spells
// it. The canceled context keeps a request off the network.
func TestLLMProviderMissingKeyOfficialEndpoint(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(runtime.WithEnv(t.Context(), runtime.Env{Scope: cmnvalue.NewEnvScope(nil, false)}))
	cancel()
	for _, baseURL := range []string{"", "https://api.openai.com/v1/", "https://API.openai.com:443/v1"} {
		provider, err := runtime.NewLLMProvider(ctx, &ir.LLMConfig{Provider: "openai", Model: "test-model", BaseURL: baseURL})
		require.NoError(t, err)
		_, err = provider.ChatStream(ctx, &llmpkg.ChatRequest{Model: "test-model"})
		require.ErrorIs(t, err, llmpkg.ErrNoAPIKey)
		require.ErrorContains(t, err, "OPENAI_API_KEY")
	}
}
