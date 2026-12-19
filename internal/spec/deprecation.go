// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/goccy/go-yaml"
)

type deprecatedStepField struct {
	name        string
	replacement string
}

var deprecatedStepExecutionFields = []deprecatedStepField{
	{name: "call", replacement: "use action: dag.run with with.dag"},
	{name: "command", replacement: "use run"},
	{name: "config", replacement: "use with"},
	{name: "exec", replacement: "use action: exec"},
	{name: "llm", replacement: "use action: chat.completion with with"},
	{name: "messages", replacement: "use action: chat.completion"},
	{name: "params", replacement: "use action: dag.run with with.params"},
	{name: "routes", replacement: "use action: router.route with with.routes"},
	{name: "script", replacement: "use run"},
	{name: "shell", replacement: "use run with with.shell"},
	{name: "shell_args", replacement: "use run with with.shell_args"},
	{name: "shell_packages", replacement: "use run with with.shell_packages"},
	{name: "type", replacement: "use action"},
	{name: "value", replacement: "use action: router.route with with.value"},
}

// DeprecatedSyntaxWarnings returns validate-only deprecation warnings for legacy
// DAG syntax. Runtime loading intentionally does not call this function.
func DeprecatedSyntaxWarnings(data []byte) []string {
	var warnings []string
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	docIndex := 0
	for {
		var doc map[string]any
		if err := decoder.Decode(&doc); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return warnings
		}
		if len(doc) == 0 {
			docIndex++
			continue
		}
		// A warning about a later document names the DAG it defines.
		of := ""
		if docIndex > 0 {
			of = fmt.Sprintf(" of document %d", docIndex+1)
			if name, ok := doc["name"].(string); ok && name != "" {
				of = fmt.Sprintf(" of DAG %q", name)
			}
		}
		warnings = append(warnings, deprecatedSyntaxWarningsForDocument(of, doc)...)
		docIndex++
	}
	return warnings
}

// deprecationWarning writes the warning about a deprecated construct at
// location, which names its replacement.
func deprecationWarning(location, what, replacement string) string {
	return fmt.Sprintf("%s: %s is deprecated. %s.", location, what, strings.ToUpper(replacement[:1])+replacement[1:])
}

// deprecatedSyntaxWarningsForDocument returns the warnings of one document.
// of ends the location of each warning about a later document.
func deprecatedSyntaxWarningsForDocument(of string, doc map[string]any) []string {
	var warnings []string
	location := "DAG"
	if of != "" {
		location = strings.TrimPrefix(of, " of ")
	}
	if _, ok := doc["step_types"]; ok {
		warnings = append(warnings, deprecationWarning(location, "step_types", "use actions"))
	}
	if t, ok := doc["type"].(string); ok && strings.TrimSpace(t) == legacyAgentDAGType {
		warnings = append(warnings, deprecationWarning(location, "type: controller", "use type: agent"))
	}
	warnings = append(warnings, deprecatedToolsListWarning(location, doc["llm"])...)
	harnesses, _ := doc["harnesses"].(map[string]any)
	warnings = append(warnings, deprecatedHarnessFlagWarnings(location, "harness", doc["harness"], harnesses)...)
	warnings = append(warnings, deprecatedSyntaxWarningsForSteps(of, doc["steps"], harnesses)...)
	if handlerRaw, ok := doc["handler_on"].(map[string]any); ok {
		names := sortedKeys(handlerRaw)
		for _, name := range names {
			warnings = append(warnings, deprecatedSyntaxWarningsForStep("handler_on."+name+of, handlerRaw[name], harnesses)...)
		}
	}
	return warnings
}

// deprecatedSyntaxWarningsForSteps returns the warnings of the steps of a
// document whose harnesses entries are harnesses.
func deprecatedSyntaxWarningsForSteps(of string, raw any, harnesses map[string]any) []string {
	switch steps := raw.(type) {
	case []any:
		warnings := make([]string, 0)
		for i, stepRaw := range steps {
			warnings = append(warnings, deprecatedSyntaxWarningsForStep(fmt.Sprintf("Step %q%s", stepKeyAt(stepRaw, i), of), stepRaw, harnesses)...)
		}
		return warnings
	case map[string]any:
		warnings := make([]string, 0)
		names := sortedKeys(steps)
		for _, name := range names {
			warnings = append(warnings, deprecatedSyntaxWarningsForStep(fmt.Sprintf("Step %q%s", name, of), steps[name], harnesses)...)
		}
		return warnings
	default:
		return nil
	}
}

// stepKeyAt names the step at index i of a steps list: its id, else its
// name, else its position counted from 1.
func stepKeyAt(raw any, i int) string {
	if step, ok := raw.(map[string]any); ok {
		for _, key := range []string{"id", "name"} {
			if value, ok := step[key].(string); ok && value != "" {
				return value
			}
		}
	}
	return strconv.Itoa(i + 1)
}

func deprecatedSyntaxWarningsForStep(location string, raw any, harnesses map[string]any) []string {
	switch step := raw.(type) {
	case string:
		return []string{deprecationWarning(location, "the string shorthand", "use run")}
	case map[string]any:
		return deprecatedSyntaxWarningsForStepMap(location, step, harnesses)
	default:
		return nil
	}
}

func deprecatedSyntaxWarningsForStepMap(location string, step map[string]any, harnesses map[string]any) []string {
	hasRun := false
	if _, ok := step["run"]; ok {
		hasRun = true
	}
	hasAction := false
	if _, ok := step["action"]; ok {
		hasAction = true
	}

	var warnings []string
	for _, field := range deprecatedStepExecutionFields {
		if _, ok := step[field.name]; ok {
			warnings = append(warnings, deprecationWarning(location, field.name, field.replacement))
		}
	}
	if _, ok := step["with"]; ok && !hasRun && !hasAction {
		warnings = append(warnings, location+": with is deprecated in legacy execution syntax. Use action with with.")
	}
	// Only a chat step reads tools as DAG tools: a custom action can have a
	// key tools of its own.
	switch {
	case step["action"] == "chat.completion":
		warnings = append(warnings, deprecatedToolsListWarning(location, step["with"])...)
	case step["type"] == ir.ExecutorTypeChat:
		warnings = append(warnings, deprecatedToolsListWarning(location, step["llm"])...)
	case step["action"] == "harness.run":
		warnings = append(warnings, deprecatedHarnessFlagWarnings(location, "with", step["with"], harnesses)...)
	}
	if foreach, ok := step["foreach"].(map[string]any); ok {
		warnings = append(warnings, deprecatedSyntaxWarningsForSteps(" in the foreach of "+location, foreach["steps"], harnesses)...)
	}
	return warnings
}

// deprecatedHarnessFlagWarnings reports each key that passes to the CLI as a
// flag in raw, the with of a harness.run step or the harness defaults at
// field, and in its fallback entries. args replaces such keys (Spec 067
// "Arguments"). No warning prints a value, which can hold a secret.
func deprecatedHarnessFlagWarnings(location, field string, raw any, harnesses map[string]any) []string {
	block, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	var warnings []string
	for i, attempt := range ir.HarnessAttempts(block) {
		// The load refuses a flag key beside args.
		if _, ok := attempt[ir.HarnessArgsKey]; ok {
			continue
		}
		prefix := field + "."
		if i > 0 {
			prefix = fmt.Sprintf("%s.fallback[%d].", field, i-1)
		}
		for _, key := range agentcli.FlagKeys(attempt) {
			warnings = append(warnings, deprecationWarning(location, prefix+redactFlagKey(key), harnessArgsReplacement(attempt, key, harnesses)))
		}
	}
	return warnings
}

// harnessArgsReplacement names args as the replacement of key, a flag key
// of attempt, with the flag that the CLI gets for it, its value redacted,
// when the provider of attempt is a built-in CLI that no entry of
// harnesses replaces.
func harnessArgsReplacement(attempt map[string]any, key string, harnesses map[string]any) string {
	provider, _ := attempt["provider"].(string)
	// An entry without a definition leaves the built-in CLI, as at run time.
	if harnesses[provider] == nil {
		if cli, ok := agentcli.Lookup(provider); ok {
			// Flags passes every key that FlagKeys returns.
			return fmt.Sprintf("pass %q in args", redactFlagKey(cli.Harness.Flags(map[string]any{key: true})[0]))
		}
	}
	return "pass the option of the CLI in args"
}

// deprecatedToolsListWarning reports the list form of tools, a list of DAG
// names, in a with block or in an llm block. The key dags replaces it.
func deprecatedToolsListWarning(location string, raw any) []string {
	block, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	if _, isList := block["tools"].([]any); !isList {
		return nil
	}
	return []string{deprecationWarning(location, "the list form of tools", "use dags")}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
