// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The codex adapter of Spec 093 "Adapters": an attempt of codex on a model
// connection uses the model provider dagu, which points at the relay of the
// attempt and reads the relay secret from a variable, in a CODEX_HOME of
// its own that holds no login and no config.

const (
	// codexHomeEnv names the home of Codex, which holds its config, its
	// login, and its state.
	codexHomeEnv = "CODEX_HOME"
	// codexRelayKeyEnv holds the relay secret. The env_key of the provider
	// dagu names it, so the secret never appears in the CLI's arguments. An
	// untrusted step gets no variable that starts with DAGU_.
	codexRelayKeyEnv = "MODEL_RELAY_API_KEY"
	// codexConfigFlag takes a config value of Codex as key=value, where the
	// value is TOML. It is an option_conflict for a step on a connection,
	// so only the adapter sets it.
	codexConfigFlag = "config"
	// codexEffortKey is the step key that becomes model_reasoning_effort.
	codexEffortKey = "effort"
)

// useCodexConnection sets the options of an attempt of codex on the model
// connection of use: connection is no flag, the model ID of use, its own
// or an inherited llm.model, passes as written, and effort becomes the
// config value model_reasoning_effort, as codex has no effort flag.
func useCodexConnection(cfg *providerConfig, use ir.HarnessModelConnection) {
	cfg.connection = use.Name
	delete(cfg.flags, ir.HarnessConnectionKey)
	if use.Model != "" {
		// The flags hold scalars as their YAML types, so a model ID such as
		// "false" would otherwise be a bool and pass no flag.
		cfg.flags["model"] = use.Model
	}
	var config []string
	if effort, _ := cfg.flags[codexEffortKey].(string); effort != "" {
		config = append(config, "model_reasoning_effort="+strconv.Quote(effort))
	}
	delete(cfg.flags, codexEffortKey)
	cfg.flags[codexConfigFlag] = config
}

// codexRelayFlags selects the model provider dagu, which sends the
// Responses requests of codex to the relay at baseURL with the secret of
// codexRelayKeyEnv as its bearer key.
func codexRelayFlags(flags map[string]any, baseURL string) {
	config, _ := flags[codexConfigFlag].([]string)
	flags[codexConfigFlag] = append(slices.Clone(config),
		`model_provider="dagu"`,
		fmt.Sprintf(`model_providers.dagu={name="dagu",base_url=%s,env_key=%s,wire_api="responses"}`,
			strconv.Quote(baseURL), strconv.Quote(codexRelayKeyEnv)),
	)
}

// codexEnvironment returns env with the relay secret as the only
// credential of codex and home as its CODEX_HOME. It drops each variable
// of the environment whose name starts with OPENAI_ or CODEX_, in any
// letter case, as Windows reads them: OPENAI_API_KEY, OPENAI_BASE_URL, and
// CODEX_API_KEY among them can give the CLI another route or credential.
// The relay's address is in the CLI's arguments.
func codexEnvironment(env []string, _, secret, home string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "OPENAI_") || strings.HasPrefix(key, "CODEX_") || key == codexRelayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = loopbackNoProxy(out)
	return append(out, codexHomeEnv+"="+home, codexRelayKeyEnv+"="+secret)
}
