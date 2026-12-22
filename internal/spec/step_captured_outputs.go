// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// StepOutputs returns the named outputs a loaded step publishes when it
// succeeds, as its declarations and its action name them. The bool reports
// whether a run may also publish names that only the run reveals, such as
// those of a sub-DAG or of an action resolved from a manifest.
func StepOutputs(step ir.Step) ([]ir.StepOutputDeclaration, bool) {
	return step.Outputs, publishesRuntimeOnlyOutputs(step)
}

// deriveCapturedStepOutputs records the names a step publishes outside
// DAGU_OUTPUT_FILE so strict step-output references can be validated against
// them. Declarations authored in YAML take precedence, and a step whose
// published names are only known at run time contributes none.
//
// It is safe to call more than once: previously derived names are recomputed.
func deriveCapturedStepOutputs(result *ir.Step) {
	if result == nil {
		return
	}

	authored := make([]ir.StepOutputDeclaration, 0, len(result.Outputs))
	taken := make(map[string]struct{}, len(result.Outputs))
	for _, output := range result.Outputs {
		if output.Source == ir.StepDeclaredOutputSourceCapture {
			continue
		}
		authored = append(authored, output)
		taken[output.Name] = struct{}{}
	}

	for _, derived := range capturedOutputs(result).declarations {
		if _, exists := taken[derived.Name]; exists {
			continue
		}
		taken[derived.Name] = struct{}{}
		authored = append(authored, derived)
	}

	if len(authored) == 0 {
		result.Outputs = nil
		return
	}
	result.Outputs = authored
}

// capturedOutputContract describes the names a step publishes outside
// DAGU_OUTPUT_FILE.
type capturedOutputContract struct {
	declarations []ir.StepOutputDeclaration
	// dynamic reports that the step publishes names inspection cannot list, so
	// a reference to one of them cannot be checked before the step runs.
	dynamic bool
}

// capturedOutputs describes the names published by the mechanism that wins at
// run time, mirroring the precedence in Node.captureOutput.
func capturedOutputs(step *ir.Step) capturedOutputContract {
	contract := capturedOutputsOf(step)
	contract.declarations = append(contract.declarations, fixedActionOutputs(step)...)
	if step.AgentRun != nil && step.AgentRun.PublishesToolCalls() {
		// An agent.run step whose every attempt runs a driven CLI also
		// publishes the normalized calls of the agent.
		contract.declarations = append(contract.declarations, ir.StepOutputDeclaration{
			Name:   ir.AgentToolCallsOutput,
			Type:   ir.StepDeclaredOutputTypeJSON,
			Source: ir.StepDeclaredOutputSourceCapture,
		})
	}
	return contract
}

func capturedOutputsOf(step *ir.Step) capturedOutputContract {
	switch {
	case step.HasStdoutOutputs():
		cfg := step.StdoutOutputs
		names, ok := stdoutOutputNames(cfg)
		if !ok {
			return capturedOutputContract{dynamic: true}
		}
		decls := capturedNames(names)
		// A single field with decode omitted or text publishes stdout as a string.
		if cfg.Field != "" && len(decls) == 1 && (cfg.Decode == "" || cfg.Decode == ir.StepOutputDecodeText) {
			decls[0].Type = ir.StepDeclaredOutputTypeString
		}
		return capturedOutputContract{declarations: decls}
	case step.HasStructuredOutput():
		return capturedOutputContract{declarations: capturedNames(sortedKeys(step.StructuredOutput))}
	case step.HasOutputSchema():
		properties, ok := step.OutputSchema["properties"].(map[string]any)
		if !ok {
			return capturedOutputContract{dynamic: true}
		}
		// An open schema validates names it never lists, and a run publishes
		// whatever it accepted, so the listed names are only a lower bound.
		// A chat step prints only the listed names.
		return capturedOutputContract{
			declarations: outputSchemaDeclarations(properties),
			dynamic:      step.ExecutorConfig.Type != ir.ExecutorTypeChat && !schemaForbidsExtraProperties(step.OutputSchema),
		}
	case isOutputsWriteStep(step):
		values, ok := step.ExecutorConfig.Config["values"].(map[string]any)
		if !ok {
			return capturedOutputContract{dynamic: true}
		}
		return capturedOutputContract{declarations: capturedNames(sortedKeys(values))}
	case step.ExecutorConfig.Type == ir.ExecutorTypeBrowser:
		return browserOutputs(step.ExecutorConfig.Config["do"])
	case step.ExecutorConfig.Type == ir.ExecutorTypeComputer:
		return extractOperationOutputs(step.ExecutorConfig.Config["do"])
	case isXlsxExtractStep(step):
		return xlsxExtractOutputs(step.ExecutorConfig.Config["schema"])
	}
	return capturedOutputContract{}
}

// fixedActionOutputs lists the names a built-in action publishes from its
// executor whatever its config: the git worktree operations and the mail
// search and organize operations.
func fixedActionOutputs(step *ir.Step) []ir.StepOutputDeclaration {
	if len(step.Commands) == 0 {
		return nil
	}
	operation := strings.ToLower(strings.TrimSpace(step.Commands[0].Command))
	switch step.ExecutorConfig.Type {
	case "git":
		return gitActionOutputs(operation)
	case "mail":
		return mailActionOutputs(operation)
	default:
		return nil
	}
}

func mailActionOutputs(operation string) []ir.StepOutputDeclaration {
	switch operation {
	case "search":
		return []ir.StepOutputDeclaration{
			{Name: "messages", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "count", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "truncated", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
		}
	case "organize":
		return []ir.StepOutputDeclaration{
			{Name: "changed", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "missing", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
		}
	default:
		return nil
	}
}

func gitActionOutputs(operation string) []ir.StepOutputDeclaration {
	switch operation {
	case "worktree.add":
		return []ir.StepOutputDeclaration{
			{Name: "path", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "branch", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "commit", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "worktree_created", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "branch_created", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
		}
	case "worktree.remove":
		return []ir.StepOutputDeclaration{
			{Name: "path", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "branch", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "worktree_removed", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
			{Name: "branch_deleted", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
		}
	default:
		return nil
	}
}

// xlsxExtractOutputs lists what an xlsx.extract step publishes: the
// top-level properties of its schema, each holding the value read from the
// cell the model named, and the fixed outputs beside them.
func xlsxExtractOutputs(schema any) capturedOutputContract {
	contract := capturedOutputContract{declarations: []ir.StepOutputDeclaration{
		{Name: "cells", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
		{Name: "sheet", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
		{Name: "source", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
		{Name: "warnings", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
	}}
	// The names are unknown only while the schema cannot be read: a value
	// reference resolved at run time, or properties that are not a map. A
	// schema without properties publishes just the fixed outputs.
	object, isObject := schema.(map[string]any)
	if !isObject {
		contract.dynamic = true
		return contract
	}
	raw, present := object["properties"]
	if !present {
		return contract
	}
	properties, ok := raw.(map[string]any)
	if !ok {
		contract.dynamic = true
		return contract
	}
	contract.declarations = append(outputSchemaDeclarations(properties), contract.declarations...)
	return contract
}

// browserOutputs lists what a browser step publishes: the fields its
// operations extract, and `downloads`, the files it saved, which every
// browser step publishes.
func browserOutputs(operations any) capturedOutputContract {
	contract := extractOperationOutputs(operations)
	contract.declarations = append([]ir.StepOutputDeclaration{
		{Name: ir.BrowserOutputDownloads, Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
	}, contract.declarations...)
	return contract
}

// extractOperationOutputs lists the fields a browser or computer step
// publishes. Each extract operation publishes the top-level properties its
// schema lists, and each outline the text under the name it gives.
func extractOperationOutputs(operations any) capturedOutputContract {
	items, ok := operations.([]any)
	if !ok {
		return capturedOutputContract{}
	}
	var contract capturedOutputContract
	for _, item := range items {
		operation, _ := item.(map[string]any)
		if name, ok := operation["outline"].(string); ok && declaredOutputNamePattern.MatchString(name) {
			contract.declarations = append(contract.declarations, ir.StepOutputDeclaration{
				Name: name, Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture,
			})
			continue
		}
		extract, ok := operation["extract"].(map[string]any)
		if !ok {
			continue
		}
		schema, _ := extract["schema"].(map[string]any)
		properties, ok := schema["properties"].(map[string]any)
		if !ok {
			contract.dynamic = true
			continue
		}
		contract.declarations = append(contract.declarations, outputSchemaDeclarations(properties)...)
	}
	return contract
}

// stdoutOutputNames returns the field names a stdout outputs config publishes.
// It reports false when the config decodes stdout into an object whose keys
// only a run reveals.
func stdoutOutputNames(cfg *ir.StepOutputsConfig) ([]string, bool) {
	switch {
	case len(cfg.Fields) > 0:
		return sortedKeys(cfg.Fields), true
	case cfg.Field != "":
		return []string{cfg.Field}, true
	default:
		return nil, false
	}
}

func isOutputsWriteStep(step *ir.Step) bool {
	return step.ExecutorConfig.Type == ir.ExecutorTypeOutputs
}

// outputSchemaDeclarations converts the top-level property names of an output
// schema into declarations.
func outputSchemaDeclarations(properties map[string]any) []ir.StepOutputDeclaration {
	declarations := make([]ir.StepOutputDeclaration, 0, len(properties))
	for _, name := range sortedKeys(properties) {
		if !declaredOutputNamePattern.MatchString(name) {
			continue
		}
		declarations = append(declarations, ir.StepOutputDeclaration{
			Name:   name,
			Type:   schemaOutputType(properties[name]),
			Source: ir.StepDeclaredOutputSourceCapture,
		})
	}
	return declarations
}

// schemaForbidsExtraProperties reports whether a schema accepts only the names
// it lists. A pattern-matched property is unlisted, so it opens the schema the
// same way an additional property does.
func schemaForbidsExtraProperties(schema map[string]any) bool {
	if _, ok := schema["patternProperties"]; ok {
		return false
	}
	additional, ok := schema["additionalProperties"].(bool)
	return ok && !additional
}

// schemaOutputType maps a schema property to a declared output type. Only a
// string property carries a string value; every other shape is JSON text.
func schemaOutputType(property any) string {
	object, ok := property.(map[string]any)
	if !ok {
		return ir.StepDeclaredOutputTypeJSON
	}
	if object["type"] == "string" {
		return ir.StepDeclaredOutputTypeString
	}
	return ir.StepDeclaredOutputTypeJSON
}

func capturedNames(names []string) []ir.StepOutputDeclaration {
	declarations := make([]ir.StepOutputDeclaration, 0, len(names))
	for _, name := range names {
		if !declaredOutputNamePattern.MatchString(name) {
			continue
		}
		declarations = append(declarations, ir.StepOutputDeclaration{
			Name:   name,
			Source: ir.StepDeclaredOutputSourceCapture,
		})
	}
	return declarations
}
