// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/yamlutil"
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
	decoder := yaml.NewDecoder(bytes.NewReader(yamlutil.TrimByteOrderMark(data)))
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
	// An invalid entry of harnesses fails the load, which reports it.
	entries, _ := doc["harnesses"].(map[string]any)
	defs, _ := parseHarnessDefinitions(entries)
	defaults, _ := doc["harness"].(map[string]any)
	harness := harnessDocument{defs: defs, defaults: defaults}
	// The defaults merge with no defaults of their own.
	warnings = append(warnings, deprecatedHarnessFlagWarnings(location, "harness", defaults, harnessDocument{defs: defs})...)
	warnings = append(warnings, deprecatedSyntaxWarningsForSteps(of, doc["steps"], harness)...)
	if handlerRaw, ok := doc["handler_on"].(map[string]any); ok {
		names := sortedKeys(handlerRaw)
		for _, name := range names {
			warnings = append(warnings, deprecatedSyntaxWarningsForStep("handler_on."+name+of, handlerRaw[name], harness)...)
		}
	}
	return warnings
}

// harnessDocument is what the warnings about a harness.run step read from
// its document: the entries of harnesses, and the harness defaults, with
// which the first attempt of the step merges.
type harnessDocument struct {
	defs     ir.HarnessDefinitions
	defaults map[string]any
}

// deprecatedSyntaxWarningsForSteps returns the warnings of the steps of a
// document whose harness.run steps read harness.
func deprecatedSyntaxWarningsForSteps(of string, raw any, harness harnessDocument) []string {
	switch steps := raw.(type) {
	case []any:
		warnings := make([]string, 0)
		for i, stepRaw := range steps {
			warnings = append(warnings, deprecatedSyntaxWarningsForStep(fmt.Sprintf("Step %q%s", stepKeyAt(stepRaw, i), of), stepRaw, harness)...)
		}
		return warnings
	case map[string]any:
		warnings := make([]string, 0)
		names := sortedKeys(steps)
		for _, name := range names {
			warnings = append(warnings, deprecatedSyntaxWarningsForStep(fmt.Sprintf("Step %q%s", name, of), steps[name], harness)...)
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

func deprecatedSyntaxWarningsForStep(location string, raw any, harness harnessDocument) []string {
	switch step := raw.(type) {
	case string:
		return []string{deprecationWarning(location, "the string shorthand", "use run")}
	case map[string]any:
		return deprecatedSyntaxWarningsForStepMap(location, step, harness)
	default:
		return nil
	}
}

func deprecatedSyntaxWarningsForStepMap(location string, step map[string]any, harness harnessDocument) []string {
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
		warnings = append(warnings, deprecatedHarnessFlagWarnings(location, "with", harnessStepOptions(step["with"]), harness)...)
	case isStateStep(step):
		warnings = append(warnings, deprecatedStateNamespaceWarning(location, step)...)
	}
	if foreach, ok := step["foreach"].(map[string]any); ok {
		warnings = append(warnings, deprecatedSyntaxWarningsForSteps(" in the foreach of "+location, foreach["steps"], harness)...)
	}
	return warnings
}

// deprecatedHarnessFlagWarnings reports each key that passes to the CLI as a
// flag in raw, the with of a harness.run step or the harness defaults at
// field, and in its fallback entries: a key that is no key of harness.run,
// and one that the provider of the attempt passes as a flag. args replaces
// such keys (Spec 067 "Arguments"). No warning prints a value, which can
// hold a secret.
func deprecatedHarnessFlagWarnings(location, field string, raw any, harness harnessDocument) []string {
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
		prefix, defaults := field+".", harness.defaults
		if i > 0 {
			// A fallback entry takes nothing from the defaults.
			prefix, defaults = fmt.Sprintf("%s.fallback[%d].", field, i-1), nil
		}
		name := harnessProviderName(attempt)
		if name == "" {
			name = harnessProviderName(defaults)
		}
		// An entry without a definition leaves the built-in CLI, as at run time.
		provider := agentcli.Resolve(name, harness.defs)
		keys := agentcli.FlagKeys(attempt)
		// Beside args of the defaults, the load refuses these keys.
		if _, ok := defaults[ir.HarnessArgsKey]; !ok {
			keys = append(keys, provider.FlagHarnessKeys(attempt)...)
			slices.Sort(keys)
		}
		// A step takes managed from the defaults when it sets none.
		view := maps.Clone(defaults)
		if view == nil {
			view = map[string]any{}
		}
		maps.Copy(view, attempt)
		managedKeys := provider.ManagedKeys(view)
		for _, key := range keys {
			if slices.Contains(managedKeys, key) {
				continue
			}
			warnings = append(warnings, deprecationWarning(location, prefix+redactFlagKey(key), harnessArgsReplacement(provider, key, attempt[key])))
		}
	}
	return warnings
}

// harnessArgsReplacement names the replacement of key, a key of an attempt
// of provider that passes to the CLI as a flag, whose value is value: the
// flag in args, its value redacted, for a built-in CLI; option_flags or
// args for model and effort on an entry of harnesses; and else args. A
// false value passes no option, unless it turns off a default option of a
// built-in CLI, which args cannot.
func harnessArgsReplacement(provider agentcli.Provider, key string, value any) string {
	if value == false {
		if provider.CLI != nil {
			inv := provider.CLI.Harness
			if flag := inv.Flags(map[string]any{key: true})[0]; slices.Contains(inv.Flags(inv.Defaults), flag) {
				return fmt.Sprintf("args cannot turn off %q, which the CLI gets by default", flag)
			}
		}
		return "leave its option out of args"
	}
	switch {
	case provider.CLI != nil:
		// Flags passes every key that FlagKeys or FlagHarnessKeys returns.
		return fmt.Sprintf("pass %q in args", redactFlagKey(provider.CLI.Harness.Flags(map[string]any{key: true})[0]))
	case provider.Definition != nil && (key == "model" || key == "effort"):
		return fmt.Sprintf("add %s to the option_flags of harnesses.%s, or pass the option of the CLI in args", key, provider.Name)
	}
	return "pass the option of the CLI in args"
}

// harnessStepOptions returns raw, the with of a harness.run step, without
// its inputs prompt and stdin, which the load takes out of it.
func harnessStepOptions(raw any) any {
	with, ok := raw.(map[string]any)
	if !ok {
		return raw
	}
	options := maps.Clone(with)
	delete(options, "prompt")
	delete(options, "stdin")
	return options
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

// isStateStep reports whether step runs a builtin state action, written as
// action or as the legacy type state.
func isStateStep(step map[string]any) bool {
	action, _ := step["action"].(string)
	action = strings.TrimSpace(action)
	if _, builtin := builtinActions[action]; builtin && strings.HasPrefix(action, stateActionPrefix) {
		return true
	}
	legacyType, _ := step["type"].(string)
	return strings.TrimSpace(legacyType) == "state"
}

// deprecatedStateNamespaceWarning reports the key namespace in the
// configuration of a state step: with, or config on a legacy step without
// with. The key store replaces it.
func deprecatedStateNamespaceWarning(location string, step map[string]any) []string {
	field := "with"
	if _, ok := step[field]; !ok {
		field = "config"
	}
	block, ok := step[field].(map[string]any)
	if !ok {
		return nil
	}
	if _, ok := block["namespace"]; !ok {
		return nil
	}
	return []string{deprecationWarning(location, field+".namespace", "use "+field+".store")}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
