// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"encoding/json"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
)

// The provider pi runs the pi coding agent.
func init() {
	define(CLI{
		Name:       "pi",
		Harness:    Invocation{Binary: "pi", Prompt: Prompt{Mode: ir.HarnessPromptModeFlag, Flag: "-p"}},
		SkillAgent: &SkillAgent{ID: "pi"},
		Model: &ModelAdapter{
			Protocols: []connection.Protocol{
				connection.ProtocolAnthropicMessages, connection.ProtocolOpenAIResponses, connection.ProtocolOpenAIChat,
			},
			Efforts:   []string{"low", "medium", "high", piXHigh},
			Conflicts: []string{"api-key", "approve", "extension", "agent-dir"},
			Use:       usePiConnection,
			Environ:   piEnvironment,
			Files:     piConfig,
		},
	})
}

// The pi adapter of Spec 093 "Adapters": an attempt of pi on a model
// connection selects the provider dagu of a models.json in the config
// directory of the attempt, its PI_CODING_AGENT_DIR, which holds no login
// and no settings but those of the adapter. The provider points at the
// relay of the attempt and reads the relay secret from a variable. The CLI
// keeps its state and its sessions in that folder, and loads no
// project-local file, instruction file, or skill that it finds.

const (
	// piProvider is the provider of models.json that points at the relay.
	piProvider = "dagu"
	// piAgentDirEnv names the folder of pi's login, settings, models, and
	// sessions.
	piAgentDirEnv = "PI_CODING_AGENT_DIR"
	// piSessionDirEnv names another folder where pi writes its sessions.
	piSessionDirEnv = "PI_CODING_AGENT_SESSION_DIR"
	// piPackageDirEnv names the package folder of pi, whose package.json
	// can rename the variable of the agent folder.
	piPackageDirEnv = "PI_PACKAGE_DIR"
	// piModelsFile is the file of the agent folder that defines providers.
	piModelsFile = "models.json"
	// piSettingsFile is the file of the agent folder that holds the
	// settings.
	piSettingsFile = "settings.json"
	// piModelFlag is the option of the model ID within the provider.
	piModelFlag = "model"
	// piThinkingFlag sets the thinking level of the model.
	piThinkingFlag = "thinking"
	// piNoApproveFlag makes pi ignore the project's .pi settings,
	// extensions, and packages, which can register another provider.
	piNoApproveFlag = "no-approve"
	// piNoContextFilesFlag makes pi load no AGENTS.md or CLAUDE.md of its
	// agent folder, its working directory, or a folder above it.
	piNoContextFilesFlag = "no-context-files"
	// piNoSkillsFlag makes pi load no skill that it finds, such as one of
	// ~/.agents/skills, which it reads beside its agent folder.
	piNoSkillsFlag = "no-skills"
	// piEffortKey is the step key that becomes the thinking level.
	piEffortKey = "effort"
	// piXHigh is the thinking level that pi applies only to a model that
	// maps it, and the highest effort level that pi accepts.
	piXHigh = "xhigh"
)

// piSettings turns off the retries of pi, which would send a failed model
// request again after a wait of its own.
const piSettings = `{"retry":{"enabled":false}}`

// piAPIs are the API types of models.json for the protocols of the pi
// consumer (Spec 093 "Choosing the Protocol").
var piAPIs = map[connection.Protocol]string{
	connection.ProtocolAnthropicMessages: "anthropic-messages",
	connection.ProtocolOpenAIResponses:   "openai-responses",
	connection.ProtocolOpenAIChat:        "openai-completions",
}

// usePiConnection sets the options of an attempt of pi on a model
// connection: the provider is dagu, the model ID, its own or an inherited
// llm.model, passes as written, effort becomes the thinking level, and no
// project-local file, instruction file, or skill that pi finds loads.
func usePiConnection(a *Attempt, model string) {
	if model != "" {
		// The options hold scalars as their YAML types, so a model ID such
		// as "false" would otherwise be a bool and pass no flag.
		a.Options[piModelFlag] = model
	}
	if effort, _ := a.Options[piEffortKey].(string); effort != "" {
		a.Options[piThinkingFlag] = effort
	}
	delete(a.Options, piEffortKey)
	a.Options[piNoApproveFlag] = true
	a.Options[piNoContextFilesFlag] = true
	a.Options[piNoSkillsFlag] = true
	// provider is a key of the step, never one of its options, so the
	// attempt passes it before the other arguments.
	a.Args = append(a.Args, "--provider", piProvider)
}

// piConfig returns the config of pi in its agent folder: piSettings, and
// models.json with the provider dagu as its only provider, which sends the
// requests of the model of options to the relay at baseURL in protocol,
// with the secret of relayKeyEnv as its key. The model reasons, and
// accepts every level up to xhigh, when options set a thinking level,
// since pi lowers a level that the model does not declare. pi expands
// variables and runs commands in the key and the headers only, so the
// model ID, which a run can set, reaches the CLI as written.
func piConfig(protocol connection.Protocol, baseURL string, options map[string]any) map[string][]byte {
	model, _ := options[piModelFlag].(string)
	entry := map[string]any{"id": model}
	if _, ok := options[piThinkingFlag]; ok {
		entry["reasoning"] = true
		entry["thinkingLevelMap"] = map[string]string{piXHigh: piXHigh}
	}
	content, _ := json.Marshal(map[string]any{"providers": map[string]any{piProvider: map[string]any{
		"baseUrl": baseURL,
		"api":     piAPIs[protocol],
		"apiKey":  "$" + relayKeyEnv,
		"models":  []any{entry},
	}}})
	return map[string][]byte{piModelsFile: content, piSettingsFile: []byte(piSettings)}
}

// piEnvironment returns env with the relay secret as the only credential
// of pi and configDir as its agent folder. It drops PI_CODING_AGENT_DIR,
// PI_CODING_AGENT_SESSION_DIR, and PI_PACKAGE_DIR, in any letter case, as
// Windows reads them: the first names another login and other settings,
// the second other sessions, and the last can rename the first. The
// relay's address is in the models.json of configDir.
func piEnvironment(env []string, _, secret, configDir string) []string {
	out := make([]string, 0, len(env)+4)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if key == piAgentDirEnv || key == piSessionDirEnv || key == piPackageDirEnv || key == relayKeyEnv {
			continue
		}
		out = append(out, entry)
	}
	out = LoopbackNoProxy(out)
	return append(out, piAgentDirEnv+"="+configDir, relayKeyEnv+"="+secret)
}
