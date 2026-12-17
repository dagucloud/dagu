// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"fmt"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

// RestoreStepOutputs validates replacement values against the step's output
// contract and writes the same channels that a successful execution publishes.
func RestoreStepOutputs(ctx context.Context, dag *ir.DAG, node *ir.Node, outputs map[string]string, stdout *string) error {
	step := node.Step
	if step.HasStructuredOutput() || step.HasStdoutOutputs() || setsOutputsObject(step) {
		return fmt.Errorf("this step's executor-generated outputs cannot be restored")
	}
	declarations := step.ValueOutputs()
	for _, declaration := range step.Outputs {
		if declaration.Path != "" || (declaration.Source != "" &&
			(declaration.Source != ir.StepDeclaredOutputSourceCapture || !step.HasOutputSchema())) {
			return fmt.Errorf("path-backed and executor-sourced outputs cannot be restored")
		}
	}
	// A checkpoint lacks the runtime masker's original secret values.
	if (len(outputs) != 0 || stdout != nil) && (node.MaskedOutputs != nil || RestorationUsesSecretMasking(dag)) {
		return fmt.Errorf("replacement outputs cannot be verified against this run's secret masking rules")
	}
	if (stdout != nil) != step.HasOutputSchema() {
		return fmt.Errorf("stdout must be supplied exactly when the step declares output_schema")
	}

	ctx = WithDAGContext(ctx, Context{DAG: dag})
	total := 0
	if stdout != nil {
		total = len(*stdout)
	}
	declared := make(map[string]ir.StepOutputDeclaration, len(declarations))
	for _, declaration := range declarations {
		declared[declaration.Name] = declaration
	}
	values := make(map[string]string, len(declarations))
	n := NodeWithData(NodeData{Step: step})
	for name, value := range outputs {
		total += len(value)
		if strings.ContainsRune(value, 0) {
			return fmt.Errorf("output values cannot contain NUL")
		}
		if _, ok := declared[name]; ok {
			total += len(name)
			if err := recordDeclaredStepOutput(values, declared, name, value); err != nil {
				return err
			}
		} else if name != step.Output || step.Output == "" || stdout != nil {
			return fmt.Errorf("unexpected output name")
		}
	}
	if int64(total) > maxOutputSize(ctx) {
		return fmt.Errorf("step outputs exceeded maximum size limit of %d bytes", maxOutputSize(ctx))
	}
	if len(values) != len(declarations) {
		return missingDeclaredOutputError(declarations, values)
	}
	if len(values) != 0 {
		encoded, err := serializeDeclaredStepOutputs(ctx, values)
		if err != nil {
			return err
		}
		n.setStepOutputsValue(encoded)
	}
	if stdout != nil {
		value, err := n.evaluateOutputSchema(ctx, *stdout)
		if err != nil {
			return err
		}
		n.setOutputValue(value)
		if err := n.publishCapturedStepOutputs(ctx, value); err != nil {
			return err
		}
		if step.Output != "" {
			n.setVariable(step.Output, strings.TrimSpace(*stdout))
		}
	} else if step.Output != "" {
		value, ok := outputs[step.Output]
		if !ok {
			return fmt.Errorf("missing output %q", step.Output)
		}
		n.setVariable(step.Output, value)
		n.setOutputValue(value)
	}
	state := n.State()
	node.OutputVariables = state.OutputVariables
	node.OutputValue = state.OutputValue
	node.OutputsValue = state.OutputsValue
	node.StepOutputsValue = state.StepOutputsValue
	return nil
}

// RestorationUsesSecretMasking reports whether the definition can supply
// protected values that an offline replacement cannot verify.
func RestorationUsesSecretMasking(dag *ir.DAG) bool {
	return dag != nil && (len(dag.Secrets) != 0 || len(dag.CredentialRefs) != 0 ||
		len(dag.Connections) != 0 || len(dag.MCPConnections) != 0 || len(dag.InheritedConnections) != 0)
}
