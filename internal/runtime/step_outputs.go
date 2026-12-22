// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/executor/registry"

	"github.com/dagucloud/dagu/v2/internal/ir"
)

var outputFileDelimiterPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func readDeclaredStepOutputs(ctx context.Context, path string, declarations []ir.StepOutputDeclaration) (map[string]string, error) {
	data, err := readStepOutputFile(path, maxOutputSize(ctx))
	if err != nil {
		return nil, err
	}
	return parseDeclaredStepOutputs(data, declarations)
}

func readStepOutputFile(path string, limit int64) ([]byte, error) {
	// #nosec G304 -- DAGU_OUTPUT_FILE is created by the runtime for the current step attempt.
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("step outputs exceeded maximum size limit of %d bytes", limit)
	}
	return data, nil
}

func parseDeclaredStepOutputs(data []byte, declarations []ir.StepOutputDeclaration) (map[string]string, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("step output file is not valid UTF-8")
	}

	declared := make(map[string]ir.StepOutputDeclaration, len(declarations))
	for _, declaration := range declarations {
		declared[declaration.Name] = declaration
	}

	text := normalizeOutputFileLineEndings(string(data))
	values := make(map[string]string, len(declarations))
	if text == "" {
		if len(declarations) == 0 {
			return values, nil
		}
		return nil, missingDeclaredOutputError(declarations, values)
	}

	lines := strings.Split(text, "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		if line == "" {
			return nil, fmt.Errorf("empty line at line %d is not a valid step output record", idx+1)
		}

		equalsAt := strings.Index(line, "=")
		heredocAt := strings.Index(line, "<<")
		if heredocAt >= 0 && (equalsAt < 0 || heredocAt < equalsAt) {
			name := line[:heredocAt]
			delimiter := line[heredocAt+len("<<"):]
			if name == "" {
				return nil, fmt.Errorf("missing output name at line %d", idx+1)
			}
			if delimiter == "" || !outputFileDelimiterPattern.MatchString(delimiter) {
				return nil, fmt.Errorf("invalid multiline delimiter at line %d", idx+1)
			}
			end := idx + 1
			for end < len(lines) && lines[end] != delimiter {
				end++
			}
			if end >= len(lines) {
				return nil, fmt.Errorf("unclosed multiline output %q", name)
			}
			if err := recordDeclaredStepOutput(values, declared, name, strings.Join(lines[idx+1:end], "\n")); err != nil {
				return nil, err
			}
			idx = end
			continue
		}

		if equalsAt < 0 {
			return nil, fmt.Errorf("invalid step output record at line %d", idx+1)
		}
		name := line[:equalsAt]
		value := line[equalsAt+1:]
		if name == "" {
			return nil, fmt.Errorf("missing output name at line %d", idx+1)
		}
		if err := recordDeclaredStepOutput(values, declared, name, value); err != nil {
			return nil, err
		}
	}

	if len(values) != len(declarations) {
		return nil, missingDeclaredOutputError(declarations, values)
	}
	return values, nil
}

func normalizeOutputFileLineEndings(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.ReplaceAll(value, "\r", "\n")
}

func recordDeclaredStepOutput(
	values map[string]string,
	declared map[string]ir.StepOutputDeclaration,
	name string,
	value string,
) error {
	declaration, ok := declared[name]
	if !ok {
		return fmt.Errorf("undeclared step output %q", name)
	}
	if _, exists := values[name]; exists {
		return fmt.Errorf("duplicate step output %q", name)
	}
	if declaration.Type == ir.StepDeclaredOutputTypeJSON && !json.Valid([]byte(value)) {
		return fmt.Errorf("step output %q is not valid JSON", name)
	}
	values[name] = value
	return nil
}

func missingDeclaredOutputError(declarations []ir.StepOutputDeclaration, values map[string]string) error {
	for _, declaration := range declarations {
		if _, ok := values[declaration.Name]; !ok {
			return fmt.Errorf("declared step output %q was not emitted", declaration.Name)
		}
	}
	return fmt.Errorf("declared step outputs were not emitted")
}

func serializeDeclaredStepOutputs(ctx context.Context, values map[string]string) (string, error) {
	data, err := json.Marshal(values)
	if err != nil {
		return "", fmt.Errorf("failed to serialize step outputs: %w", err)
	}
	if int64(len(data)) > maxOutputSize(ctx) {
		return "", fmt.Errorf("step outputs exceeded maximum size limit of %d bytes", maxOutputSize(ctx))
	}
	return string(data), nil
}

// capturePublishedOutputs publishes the named outputs an executor published
// itself to the channels the step's sources publish to, so neither the output
// file nor stdout is read for them. String-form output still captures stdout,
// also on a failed attempt, which publishes no named outputs.
func (n *Node) capturePublishedOutputs(ctx context.Context, outputs map[string]any) error {
	step := n.Step()
	if step.Output != "" {
		value, err := n.outputs.capturedOutput(ctx)
		if err != nil {
			return fmt.Errorf("failed to capture output: %w", err)
		}
		n.setVariable(step.Output, value)
		if !step.HasStructuredOutput() && !step.HasOutputSchema() && !step.HasStdoutOutputs() {
			n.setOutputValue(value)
		}
	}
	if n.Error() != nil || len(outputs) == 0 {
		return nil
	}

	declared, captured, err := splitPublishedOutputs(step, outputs)
	if err != nil {
		return err
	}
	if len(declared) > 0 {
		serialized, err := serializeDeclaredStepOutputs(ctx, declared)
		if err != nil {
			return err
		}
		n.setStepOutputsValue(serialized)
	}
	if len(captured) == 0 {
		return nil
	}

	payload, err := serializeOutputsValue(ctx, captured)
	if err != nil {
		return err
	}
	// As in a real run, object-form output and output_schema set the step's
	// output.
	if step.HasStructuredOutput() || step.HasOutputSchema() {
		n.setOutputValue(payload)
	}
	if setsOutputsObject(step) {
		n.setOutputsValue(payload)
	}
	return n.publishCapturedStepOutputs(ctx, payload)
}

// setsOutputsObject reports whether a real run of the step sets the outputs
// object the run collects. Object-form output, stdout.outputs, and an action
// that publishes outputs set it, whether or not the step sets output_schema.
// A parallel step and a step with nodes do not, since they publish their
// children's outputs as a list.
func setsOutputsObject(step ir.Step) bool {
	switch {
	case step.HasStructuredOutput(), step.HasStdoutOutputs():
		return true
	case step.Parallel != nil, step.Nodes != nil:
		return false
	default:
		publishes := registry.ExecutorCapabilitiesFor(step.ExecutorConfig.Type).ActionPublishesOutputs
		return publishes != nil && publishes(step)
	}
}

// splitPublishedOutputs separates the outputs the step declares under Spec
// 012, as the text its output file would hold, from the outputs its other
// sources publish.
func splitPublishedOutputs(step ir.Step, outputs map[string]any) (map[string]string, map[string]any, error) {
	declarations := make(map[string]ir.StepOutputDeclaration)
	for _, declaration := range step.ValueOutputs() {
		declarations[declaration.Name] = declaration
	}
	declared := make(map[string]string)
	captured := make(map[string]any)
	for name, value := range outputs {
		declaration, ok := declarations[name]
		if !ok {
			captured[name] = value
			continue
		}
		text, err := declaredOutputText(value, declaration.Type == ir.StepDeclaredOutputTypeJSON)
		if err != nil {
			return nil, nil, fmt.Errorf("output %q: %w", name, err)
		}
		declared[name] = text
	}
	return declared, captured, nil
}

// declaredOutputText returns the text a Spec 012 output publishes for value.
// A json output publishes any value as its JSON text, so a string becomes a
// JSON string. Any other output publishes a string as written.
func declaredOutputText(value any, asJSON bool) (string, error) {
	if text, ok := value.(string); ok && !asJSON {
		return text, nil
	}
	data, err := jsonutil.MarshalUnescaped(value)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func (n *Node) captureDeclaredStepOutputs(ctx context.Context) error {
	declarations := n.Step().ValueOutputs()
	path := n.stepOutputFile()
	if path == "" {
		return fmt.Errorf("%s was not set", runenv.EnvKeyDAGUOutputFile)
	}

	values, err := readDeclaredStepOutputs(ctx, path, declarations)
	if err != nil {
		return fmt.Errorf("failed to parse %s: %w", runenv.EnvKeyDAGUOutputFile, err)
	}
	if len(values) == 0 {
		n.clearStepOutputsValue()
		return nil
	}

	serialized, err := serializeDeclaredStepOutputs(ctx, values)
	if err != nil {
		return err
	}
	n.setStepOutputsValue(serialized)
	return nil
}

// ReplaceStepOutputs sets the outputs that the step publishes to values,
// keyed by output name: the step's output variable and each of its declared
// value outputs, all of which are required. The step's earlier outputs are
// discarded. A step whose executor generates its outputs is refused.
func ReplaceStepOutputs(ctx context.Context, dag *ir.DAG, node *ir.Node, values map[string]string) error {
	step := node.Step
	if step.HasStructuredOutput() || step.HasStdoutOutputs() || step.HasOutputSchema() ||
		setsOutputsObject(step) || len(step.ValueOutputs()) != len(step.Outputs) {
		return errors.New("the outputs of this step are generated by its executor")
	}
	declared := make(map[string]ir.StepOutputDeclaration, len(step.Outputs))
	for _, declaration := range step.Outputs {
		declared[declaration.Name] = declaration
	}
	for name := range values {
		if _, ok := declared[name]; !ok && (step.Output == "" || name != step.Output) {
			return fmt.Errorf("the step has no output %q", name)
		}
	}

	ctx = WithDAGContext(ctx, Context{DAG: dag})
	n := NodeWithData(NodeData{Step: step})
	if step.Output != "" {
		value, ok := values[step.Output]
		if !ok {
			return fmt.Errorf("output %q is required", step.Output)
		}
		if int64(len(value)) > maxOutputSize(ctx) {
			return fmt.Errorf("output %q exceeded maximum size limit of %d bytes", step.Output, maxOutputSize(ctx))
		}
		n.setVariable(step.Output, value)
		n.setOutputValue(value)
	}
	if len(declared) != 0 {
		published := make(map[string]string, len(declared))
		for _, declaration := range step.Outputs {
			value, ok := values[declaration.Name]
			if !ok {
				return fmt.Errorf("output %q is required", declaration.Name)
			}
			if err := recordDeclaredStepOutput(published, declared, declaration.Name, value); err != nil {
				return err
			}
		}
		serialized, err := serializeDeclaredStepOutputs(ctx, published)
		if err != nil {
			return err
		}
		n.setStepOutputsValue(serialized)
	}

	state := n.State()
	node.OutputVariables = state.OutputVariables
	node.OutputValue = state.OutputValue
	node.OutputsValue = nil
	node.StepOutputsValue = state.StepOutputsValue
	// The values are given as they are, not as masked text.
	node.MaskedOutputs = nil
	return nil
}
