// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"

	"github.com/dagucloud/dagu/v3/internal/cmn/collections"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
)

// outputNamePattern is the name a step output reference can address.
var outputNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// SuppliableOutputs returns the names that SupplyOutputs accepts for the step:
// its output variable, its declared outputs, and those of read, the names that
// other steps read from it.
func SuppliableOutputs(step ir.Step, read []string) []string {
	var names []string
	add := func(name string) {
		if !slices.Contains(names, name) && checkSuppliedName(step, name) == nil {
			names = append(names, name)
		}
	}
	if step.Output != "" {
		add(step.Output)
	}
	for _, declaration := range step.Outputs {
		add(declaration.Name)
	}
	for _, name := range read {
		add(name)
	}
	return names
}

// checkSuppliedName refuses a name that no reference to the step can read.
func checkSuppliedName(step ir.Step, name string) error {
	declared := slices.ContainsFunc(step.Outputs, func(declaration ir.StepOutputDeclaration) bool {
		return declaration.Name == name
	})
	switch {
	case step.Output != "" && name == step.Output:
		return nil
	case len(step.Outputs) > 0 && !declared:
		return fmt.Errorf("output %q is not declared by the step", name)
	case !outputNamePattern.MatchString(name):
		return fmt.Errorf("invalid output name %q", name)
	case step.ID == "":
		return fmt.Errorf("output %q cannot be referenced because the step has no id", name)
	}
	return nil
}

// SupplyOutputs records values as outputs the node published, replacing
// stored outputs of the same name and keeping the others. A name declared by
// the step's outputs contract, or any name when the step has no contract, is
// published for ${steps.<id>.outputs.<name>}; the name of the step's
// string-form output variable is published as that variable.
func (node *NodeData) SupplyOutputs(values map[string]string) error {
	step := node.Step
	declared := make(map[string]ir.StepOutputDeclaration, len(step.Outputs))
	for _, declaration := range step.Outputs {
		declared[declaration.Name] = declaration
	}
	published, err := node.namedOutputs()
	if err != nil {
		return fmt.Errorf("read carried outputs: %w", err)
	}
	publishes := false

	for _, name := range slices.Sorted(maps.Keys(values)) {
		value := values[name]
		variable := step.Output != "" && name == step.Output
		declaration, isDeclared := declared[name]
		named := isDeclared || (len(declared) == 0 && !variable)
		if err := checkSuppliedName(step, name); err != nil {
			return err
		}
		if isDeclared && declaration.Type == ir.StepDeclaredOutputTypeJSON && !json.Valid([]byte(value)) {
			return fmt.Errorf("output %q must be valid JSON", name)
		}
		if isDeclared {
			if err := spec.CheckDeclaredOutputSchema(declaration, value); err != nil {
				return err
			}
		}

		if named {
			encoded, err := json.Marshal(value)
			if err != nil {
				return err
			}
			published[name] = encoded
			publishes = true
		}
		if variable {
			// Another state of the step can share what this one points to.
			variables := &collections.SyncMap{}
			if node.State.OutputVariables != nil {
				node.State.OutputVariables.Range(func(k, v any) bool {
					variables.Store(k, v)
					return true
				})
			}
			variables.Store(name, name+"="+value)
			node.State.OutputVariables = variables
			// ${<id>.output} reads the captured output, which the value
			// replaces too.
			captured := value
			node.State.OutputValue = &captured
		}
	}
	node.State.MaskedOutputs = unmaskSuppliedOutputs(*node, published, values)

	if !publishes {
		return nil
	}
	encoded, err := json.Marshal(published)
	if err != nil {
		return err
	}
	value := string(encoded)
	node.State.StepOutputsValue = &value
	return nil
}

// namedOutputs returns the published outputs of the step. A run of an earlier
// version can hold only the captured payload, whose fields
// ${<id>.outputs.<name>} reads until the step has published outputs.
func (node *NodeData) namedOutputs() (map[string]json.RawMessage, error) {
	raw := node.State.StepOutputsValue
	if raw == nil && len(node.OutputsValueMap()) > 0 {
		raw = node.State.OutputsValue
	}
	outputs := map[string]json.RawMessage{}
	if raw == nil || *raw == "" {
		return outputs, nil
	}
	err := json.Unmarshal([]byte(*raw), &outputs)
	return outputs, err
}

// unmaskSuppliedOutputs returns the masked record of a carried node without
// the supplied outputs, whose values replace the stored ones. A record that
// could not name the published outputs, as that of a captured payload cannot,
// is narrowed to the ones still stored.
func unmaskSuppliedOutputs(node NodeData, published map[string]json.RawMessage, supplied map[string]string) *ir.MaskedOutputs {
	masked := node.State.MaskedOutputs.Clone()
	if masked == nil {
		return nil
	}
	if masked.AllPublished || (node.State.StepOutputsValue == nil && masked.Captured) {
		masked.Published = slices.Sorted(maps.Keys(published))
		masked.AllPublished = false
	}
	isSupplied := func(name string) bool {
		_, ok := supplied[name]
		return ok
	}
	masked.Published = slices.DeleteFunc(masked.Published, isSupplied)
	masked.Variables = slices.DeleteFunc(masked.Variables, isSupplied)
	// The value of the output variable replaces the captured output, unless
	// ${<id>.outputs} still reads a stored payload of its own.
	if node.Step.Output != "" && isSupplied(node.Step.Output) && node.State.OutputsValue == nil {
		masked.Captured = false
	}
	if len(masked.Published) == 0 && len(masked.Variables) == 0 && !masked.Captured {
		return nil
	}
	return masked
}
