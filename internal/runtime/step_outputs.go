// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v3/internal/cmn/jsonutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/google/jsonschema-go/jsonschema"
)

var outputFileDelimiterPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func readStepOutputs(ctx context.Context, path string, step ir.Step) (map[string]any, error) {
	data, err := readStepOutputFile(ctx, path, step.Sandboxed(), maxOutputSize(ctx))
	if err != nil {
		return nil, err
	}
	return parseStepOutputs(data, step)
}

func readStepOutputFile(ctx context.Context, path string, sandboxed bool, limit int64) ([]byte, error) {
	file, err := openStepFile(ctx, path, sandboxed)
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

// openStepFile opens the output file of a step, or the file of an output with
// `from: file`, to read. For a sandboxed step, the path follows the rule of
// SandboxFolders, and the file must be a regular file (Spec 117, "Files").
func openStepFile(ctx context.Context, path string, sandboxed bool) (*os.File, error) {
	if sandboxed {
		return SandboxFolders(ctx).OpenRegularFile(path)
	}
	// #nosec G304 -- the runtime creates DAGU_OUTPUT_FILE, and the workflow spec names the file of an output.
	return os.Open(path)
}

// OutputFileUnavailable handles err, the reason that the program of the step of
// ctx has no output file where it runs, or that Dagu cannot read that file. It
// returns err when the step declares outputs. For any other step, it logs err
// as a warning and returns nil.
func OutputFileUnavailable(ctx context.Context, err error) error {
	if len(GetEnv(ctx).Step.ValueOutputs()) > 0 {
		return err
	}
	logger.Warn(ctx, "The step publishes no outputs", tag.Error(err))
	return nil
}

// parseStepOutputs returns the outputs that step wrote to its output file, as
// a run stores them. The file holds records or one JSON object, and names each
// output once. A step that declares outputs writes each of them and no other
// name, and each output is its text. A step that declares none publishes every
// name that it writes, and a member of a JSON object keeps its JSON value.
func parseStepOutputs(data []byte, step ir.Step) (map[string]any, error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("step output file is not valid UTF-8")
	}

	declarations := step.ValueOutputs()
	declared := make(map[string]ir.StepOutputDeclaration, len(declarations))
	for _, declaration := range declarations {
		declared[declaration.Name] = declaration
	}
	values := make(map[string]any, len(declarations))
	undeclared := !step.DeclaresOutputs()

	var err error
	if bytes.HasPrefix(data, []byte("{")) {
		err = parseOutputObject(data, func(name string, value json.RawMessage) error {
			if undeclared {
				return recordStepOutput(values, name, value)
			}
			text, err := jsonOutputText(value, declared[name].Type == ir.StepDeclaredOutputTypeJSON)
			if err != nil {
				return err
			}
			return recordDeclaredStepOutput(values, declared, name, text)
		})
	} else {
		err = parseOutputRecords(data, func(name, value string) error {
			if undeclared {
				return recordStepOutput(values, name, value)
			}
			return recordDeclaredStepOutput(values, declared, name, value)
		})
	}
	if err != nil {
		return nil, err
	}
	if len(values) < len(declarations) {
		return nil, missingDeclaredOutputError(declarations, values)
	}
	return values, nil
}

// parseOutputObject passes each member of the JSON object in data to record,
// in the order of the file.
func parseOutputObject(data []byte, record func(name string, value json.RawMessage) error) error {
	if !json.Valid(data) {
		return fmt.Errorf("step output file starts with { but is not a valid JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return err
	}
	for decoder.More() {
		name, err := decoder.Token()
		if err != nil {
			return err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		if err := record(name.(string), value); err != nil {
			return err
		}
	}
	return nil
}

// jsonOutputText returns the text that a declared output gets from a member of
// a JSON object: the content of a string for a string output, and the JSON
// text of the value otherwise. A null is not a string, so it gives null.
func jsonOutputText(value json.RawMessage, asJSON bool) (string, error) {
	var text string
	if !asJSON && bytes.HasPrefix(value, []byte(`"`)) && json.Unmarshal(value, &text) == nil {
		return text, nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, value); err != nil {
		return "", err
	}
	return compact.String(), nil
}

// parseOutputRecords passes each record in data to record, in the order of
// the file.
func parseOutputRecords(data []byte, record func(name, value string) error) error {
	text := normalizeOutputFileLineEndings(string(data))
	if text == "" {
		return nil
	}

	lines := strings.Split(text, "\n")
	if len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}

	for idx := 0; idx < len(lines); idx++ {
		line := lines[idx]
		if line == "" {
			return fmt.Errorf("empty line at line %d is not a valid step output record", idx+1)
		}

		equalsAt := strings.Index(line, "=")
		heredocAt := strings.Index(line, "<<")
		if heredocAt >= 0 && (equalsAt < 0 || heredocAt < equalsAt) {
			name := line[:heredocAt]
			delimiter := line[heredocAt+len("<<"):]
			if name == "" {
				return fmt.Errorf("missing output name at line %d", idx+1)
			}
			if delimiter == "" || !outputFileDelimiterPattern.MatchString(delimiter) {
				return fmt.Errorf("invalid multiline delimiter at line %d", idx+1)
			}
			end := idx + 1
			for end < len(lines) && lines[end] != delimiter {
				end++
			}
			if end >= len(lines) {
				return fmt.Errorf("unclosed multiline output %q", name)
			}
			if err := record(name, strings.Join(lines[idx+1:end], "\n")); err != nil {
				return err
			}
			idx = end
			continue
		}

		if equalsAt < 0 {
			return fmt.Errorf("invalid step output record at line %d", idx+1)
		}
		name := line[:equalsAt]
		value := line[equalsAt+1:]
		if name == "" {
			return fmt.Errorf("missing output name at line %d", idx+1)
		}
		if err := record(name, value); err != nil {
			return err
		}
	}
	return nil
}

func normalizeOutputFileLineEndings(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return strings.ReplaceAll(value, "\r", "\n")
}

func recordDeclaredStepOutput(
	values map[string]any,
	declared map[string]ir.StepOutputDeclaration,
	name string,
	value string,
) error {
	declaration, ok := declared[name]
	if !ok {
		return fmt.Errorf("undeclared step output %q", name)
	}
	if declaration.Type == ir.StepDeclaredOutputTypeJSON && !json.Valid([]byte(value)) {
		return fmt.Errorf("step output %q is not valid JSON", name)
	}
	if err := checkDeclaredOutputSchema(declaration, value); err != nil {
		return err
	}
	return recordStepOutput(values, name, value)
}

// recordStepOutput publishes value under name, which an output file holds only
// once.
func recordStepOutput(values map[string]any, name string, value any) error {
	if _, exists := values[name]; exists {
		return fmt.Errorf("duplicate step output %q", name)
	}
	values[name] = value
	return nil
}

// checkDeclaredOutputSchema checks the text of a value output against its
// schema. A json output is checked as its decoded value. The error names the
// output and never holds its value.
func checkDeclaredOutputSchema(declaration ir.StepOutputDeclaration, value string) error {
	if declaration.Schema == nil {
		return nil
	}
	data, err := json.Marshal(declaration.Schema)
	if err != nil {
		return fmt.Errorf("failed to marshal schema of step output %q: %w", declaration.Name, err)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(data, &schema); err != nil {
		return fmt.Errorf("failed to parse schema of step output %q: %w", declaration.Name, err)
	}
	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return fmt.Errorf("failed to resolve schema of step output %q: %w", declaration.Name, err)
	}
	var instance any = value
	if declaration.Type == ir.StepDeclaredOutputTypeJSON {
		if err := json.Unmarshal([]byte(value), &instance); err != nil {
			return fmt.Errorf("step output %q is not valid JSON", declaration.Name)
		}
	}
	if err := resolved.Validate(instance); err != nil {
		return fmt.Errorf("step output %q does not match its schema", declaration.Name)
	}
	return nil
}

func missingDeclaredOutputError(declarations []ir.StepOutputDeclaration, values map[string]any) error {
	for _, declaration := range declarations {
		if _, ok := values[declaration.Name]; !ok {
			return fmt.Errorf("declared step output %q was not emitted", declaration.Name)
		}
	}
	return fmt.Errorf("declared step outputs were not emitted")
}

func serializeDeclaredStepOutputs(ctx context.Context, values any) (string, error) {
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
		if err := checkDeclaredOutputSchema(declaration, text); err != nil {
			return nil, nil, err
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

// captureDeclaredStepOutputs publishes the names that the step wrote to its
// output file. A name already published keeps its value.
func (n *Node) captureDeclaredStepOutputs(ctx context.Context) error {
	path := n.stepOutputFile()
	if path == "" {
		return fmt.Errorf("%s was not set", runenv.EnvKeyDAGUOutputFile)
	}

	values, err := readStepOutputs(ctx, path, n.Step())
	if err != nil {
		return fmt.Errorf("failed to parse %s: %w", runenv.EnvKeyDAGUOutputFile, err)
	}
	if len(values) == 0 {
		return nil
	}

	serialized, err := serializeDeclaredStepOutputs(ctx, values)
	if err != nil {
		return err
	}
	return n.publishCapturedStepOutputs(ctx, serialized)
}
