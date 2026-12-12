// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The codex adapter of Spec 093 "Adapters": an attempt of codex on a model
// connection uses the model provider dagu of the config.toml of a
// CODEX_HOME of its own, which holds no login and no other config. dagu
// points at the relay of the attempt and reads the relay secret from a
// variable.

const (
	// codexHomeEnv names the home of Codex, which holds its config, its
	// login, and its state.
	codexHomeEnv = "CODEX_HOME"
	// codexConfigFile is the file of CODEX_HOME that holds the config of
	// Codex.
	codexConfigFile = "config.toml"
	// codexProvider is the model provider of the config that points at the
	// relay.
	codexProvider = "dagu"
	// codexEffortKey is the step key that becomes model_reasoning_effort.
	codexEffortKey = "effort"
)

// codexConfig is the config.toml of an attempt.
type codexConfig struct {
	ModelReasoningEffort string                        `toml:"model_reasoning_effort,omitempty"`
	ModelProvider        string                        `toml:"model_provider"`
	ModelProviders       map[string]codexModelProvider `toml:"model_providers"`
}

// codexModelProvider is a model provider of the config of Codex.
type codexModelProvider struct {
	Name    string `toml:"name"`
	BaseURL string `toml:"base_url"`
	EnvKey  string `toml:"env_key"`
	WireAPI string `toml:"wire_api"`
}

// useCodexConnection sets the options of an attempt of codex on the model
// connection of use: connection is no flag, and the model ID of use, its
// own or an inherited llm.model, passes as written. effort stays for the
// config of the attempt.
func useCodexConnection(cfg *providerConfig, use ir.HarnessModelConnection) {
	cfg.connection = use.Name
	delete(cfg.flags, ir.HarnessConnectionKey)
	if use.Model != "" {
		// The flags hold scalars as their YAML types, so a model ID such as
		// "false" would otherwise be a bool and pass no flag.
		cfg.flags["model"] = use.Model
	}
}

// codexRelayFlags drops effort, which the config of the attempt holds as
// model_reasoning_effort, since codex has no effort flag.
func codexRelayFlags(flags map[string]any, _ string) {
	delete(flags, codexEffortKey)
}

// codexConfigTOML returns the config.toml that selects the model provider
// dagu, which sends the Responses requests of codex to the relay at
// baseURL with the secret of relayKeyEnv as its bearer key, and the effort
// of flags as model_reasoning_effort.
func codexConfigTOML(_ connection.Protocol, baseURL string, flags map[string]any) (string, []byte) {
	effort, _ := flags[codexEffortKey].(string)
	content, _ := toml.Marshal(codexConfig{
		ModelReasoningEffort: effort,
		ModelProvider:        codexProvider,
		ModelProviders: map[string]codexModelProvider{codexProvider: {
			Name: codexProvider, BaseURL: baseURL, EnvKey: relayKeyEnv, WireAPI: "responses",
		}},
	})
	return codexConfigFile, content
}

// codexEnvironment returns env with the relay secret as the only
// credential of codex and home as its CODEX_HOME. It drops each variable
// of the environment whose name starts with OPENAI_ or CODEX_, in any
// letter case, as Windows reads them: OPENAI_API_KEY, OPENAI_BASE_URL, and
// CODEX_API_KEY among them can give the CLI another route or credential.
// The relay's address is in the CLI's config.
func codexEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_") || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = loopbackNoProxy(out)
	return append(out, codexHomeEnv+"="+home, relayKeyEnv+"="+secret)
}
