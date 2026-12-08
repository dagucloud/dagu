// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The pi adapter of Spec 093 "Adapters": an attempt of pi on a model
// connection selects the provider dagu of a models.json in a
// PI_CODING_AGENT_DIR of its own, which holds no login and no settings and
// which the CLI cannot write. The provider points at the relay of the
// attempt and reads the relay secret from a variable. The CLI keeps its
// sessions in the attempt's config directory and loads no project-local
// files.

const (
	// piProvider is the provider of models.json that points at the relay.
	piProvider = "dagu"
	// piAgentDirEnv names the folder of pi's login, settings, and models.
	piAgentDirEnv = "PI_CODING_AGENT_DIR"
	// piSessionDirEnv names the folder where pi writes its sessions.
	piSessionDirEnv = "PI_CODING_AGENT_SESSION_DIR"
	// piPackageDirEnv names the package folder of pi, whose package.json
	// can rename the variable of the agent folder.
	piPackageDirEnv = "PI_PACKAGE_DIR"
	// piModelsFile is the file of the agent folder that defines providers.
	piModelsFile = "models.json"
	// piModelFlag is the option of the model ID within the provider.
	piModelFlag = "model"
	// piThinkingFlag sets the thinking level of the model.
	piThinkingFlag = "thinking"
	// piNoApproveFlag makes pi ignore the project's .pi settings,
	// extensions, and packages, which can register another provider.
	piNoApproveFlag = "no-approve"
	// piEffortKey is the step key that becomes the thinking level.
	piEffortKey = "effort"
	// piXHigh is the thinking level that pi applies only to a model that
	// maps it.
	piXHigh = "xhigh"
)

// piAPIs are the API types of models.json for the protocols of the pi
// consumer (Spec 093 "Choosing the Protocol").
var piAPIs = map[connection.Protocol]string{
	connection.ProtocolAnthropicMessages: "anthropic-messages",
	connection.ProtocolOpenAIResponses:   "openai-responses",
	connection.ProtocolOpenAIChat:        "openai-completions",
}

// usePiConnection sets the options of an attempt of pi on the model
// connection of use: connection is no flag, the provider is dagu, the
// model ID of use, its own or an inherited llm.model, passes as written,
// effort becomes the thinking level, and no project-local file loads.
func usePiConnection(cfg *providerConfig, use ir.HarnessModelConnection) {
	cfg.connection = use.Name
	delete(cfg.flags, ir.HarnessConnectionKey)
	if use.Model != "" {
		// The flags hold scalars as their YAML types, so a model ID such as
		// "false" would otherwise be a bool and pass no flag.
		cfg.flags[piModelFlag] = use.Model
	}
	if effort, _ := cfg.flags[piEffortKey].(string); effort != "" {
		cfg.flags[piThinkingFlag] = effort
	}
	delete(cfg.flags, piEffortKey)
	cfg.flags[piNoApproveFlag] = true
	// provider is a key of the step, never one of its flags, so the
	// attempt's own copy of the CLI passes it before the other arguments.
	cli := *cfg.provider
	cli.prefixArgs = append(slices.Clone(cli.prefixArgs), "--provider", piProvider)
	cfg.provider = &cli
}

// piModels returns models.json with the provider dagu as its only
// provider, which sends the requests of the model of flags to the relay at
// baseURL in protocol, with the secret of relayKeyEnv as its key. The model
// reasons, and accepts every level up to xhigh, when flags set a thinking
// level, since pi lowers a level that the model does not declare. pi
// expands variables and runs commands in the key and the headers only, so
// the model ID, which a run can set, reaches the CLI as written.
func piModels(protocol connection.Protocol, baseURL string, flags map[string]any) (string, []byte) {
	model, _ := flags[piModelFlag].(string)
	entry := map[string]any{"id": model}
	if _, ok := flags[piThinkingFlag]; ok {
		entry["reasoning"] = true
		entry["thinkingLevelMap"] = map[string]string{piXHigh: piXHigh}
	}
	content, _ := json.Marshal(map[string]any{"providers": map[string]any{piProvider: map[string]any{
		"baseUrl": baseURL,
		"api":     piAPIs[protocol],
		"apiKey":  "$" + relayKeyEnv,
		"models":  []any{entry},
	}}})
	return piModelsFile, content
}

// piEnvironment returns env with the relay secret as the only credential
// of pi and sessionDir as its session folder. It drops PI_CODING_AGENT_DIR,
// PI_CODING_AGENT_SESSION_DIR, and PI_PACKAGE_DIR, in any letter case, as
// Windows reads them: the first names another login and other settings,
// and the last can rename the first. The adapter's PI_CODING_AGENT_DIR and
// the relay's address in its models.json follow.
func piEnvironment(env []string, _, secret, sessionDir string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if key == piAgentDirEnv || key == piSessionDirEnv || key == piPackageDirEnv || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = loopbackNoProxy(out)
	return append(out, piSessionDirEnv+"="+sessionDir, relayKeyEnv+"="+secret)
}
