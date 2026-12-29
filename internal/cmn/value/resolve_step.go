// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package value

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/datapath"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
)

// StepInfo contains metadata about a step that can be accessed via property syntax.
type StepInfo struct {
	Stdout          string
	Stderr          string
	ExitCode        string
	Output          *string // nil = no output: configured; non-nil = captured value (may be "")
	Outputs         *string // nil = no outputs published; non-nil = compact JSON object
	DeclaredOutputs *string // nil = no declared file-based outputs published; non-nil = compact JSON object
	// Published reports that the step ran and succeeded, so DeclaredOutputs
	// holds every output that it published.
	Published bool
	// Masked names the outputs above that were restored with a secret masked.
	Masked StepMasks
}

// missingOutputError reports a read of an output, or of a part of one, that a
// step did not publish although it succeeded. No later value can take its
// place, so it fails the field instead of leaving the reference as text.
type missingOutputError struct{ reason string }

func (e *missingOutputError) Error() string { return e.reason }

// resolveDeclaredStepOutput resolves a published output of a step, or the part
// of it that part selects, and records a read of it when a restore brought it
// back masked. It fails with a *missingOutputError when the step published
// every output, and not this one or not this part.
func resolveDeclaredStepOutput(ctx context.Context, stepName, outputName, part string, stepMap map[string]StepInfo) (string, error) {
	info := stepMap[stepName]
	masked := info.DeclaredOutputs != nil && info.Masked.declared(outputName)
	if masked {
		maskedReadsFrom(ctx).note(stepName, outputName)
	}
	value, err := declaredStepOutputValue(ctx, stepName, outputName, part, info)
	// A masked output holds starred text, so the masked read fails the step.
	if err == nil || (info.Published && !masked) {
		return value, err
	}
	logger.Debug(ctx, "Step output is not published", tag.Step(stepName), tag.Error(err))
	return "", fmt.Errorf("unknown steps.%s.outputs.%s%s binding", stepName, outputName, part)
}

func declaredStepOutputValue(ctx context.Context, stepName, outputName, part string, info StepInfo) (string, error) {
	var outputs map[string]any
	if info.DeclaredOutputs != nil {
		raw, _ := parseJSONValue(ctx, stepName, *info.DeclaredOutputs)
		outputs, _ = raw.(map[string]any)
	}
	value, ok := outputs[outputName]
	if !ok {
		published := "it published none"
		if len(outputs) > 0 {
			published = "it published: " + strings.Join(slices.Sorted(maps.Keys(outputs)), ", ")
		}
		return "", &missingOutputError{fmt.Sprintf("step %q published no output %q; %s", stepName, outputName, published)}
	}
	if part != "" {
		// The output file holds each value as text.
		if text, ok := value.(string); ok {
			decoded, err := DecodeJSON([]byte(text))
			if err != nil {
				return "", &missingOutputError{fmt.Sprintf("output %q of step %q is not JSON, so it has no part %q", outputName, stepName, part)}
			}
			value = decoded
		}
		var missing string
		if value, missing = selectPart(value, part); missing != "" {
			return "", &missingOutputError{fmt.Sprintf("output %q of step %q has no part %q", outputName, stepName, missing)}
		}
	}
	if value == nil {
		return "null", nil
	}
	return stringifyResolvedValue(value), nil
}

// splitOutputPath splits path, the text after "outputs." in a reference to an
// output of a step, into the name of the output and the part of it that the
// rest selects, such as ".tag" or "[0]". It reports false when path is not a
// name followed by fields of objects and entries of lists.
func splitOutputPath(path string) (name, part string, ok bool) {
	end := strings.IndexAny(path, ".[")
	if end < 0 {
		end = len(path)
	}
	name, part = path[:end], path[end:]
	_, ok = partPieces(part)
	return name, part, ok && validOutputPathSegment(name)
}

// partPieces splits part into its fields, such as ".tag", and its list
// indexes, such as "[0]". It reports false when part has another form.
func partPieces(part string) ([]string, bool) {
	var pieces []string
	for part != "" {
		end := strings.IndexAny(part[1:], ".[") + 1
		if end == 0 {
			end = len(part)
		}
		piece := part[:end]
		index, closed := strings.CutSuffix(piece[1:], "]")
		switch {
		case piece[0] == '.' && validOutputPathSegment(piece[1:]):
		case piece[0] == '[' && closed && index != "" && strings.Trim(index, "0123456789") == "":
		default:
			return nil, false
		}
		pieces = append(pieces, piece)
		part = part[end:]
	}
	return pieces, true
}

// selectPart returns the part of value that part selects. When value lacks
// it, missing is part up to the first field or entry that value lacks.
func selectPart(value any, part string) (selected any, missing string) {
	pieces, _ := partPieces(part)
	end := 0
	for _, piece := range pieces {
		end += len(piece)
		var found bool
		if field, ok := strings.CutPrefix(piece, "."); ok {
			object, _ := value.(map[string]any)
			value, found = object[field]
		} else {
			index, err := strconv.Atoi(piece[1 : len(piece)-1])
			list, _ := value.([]any)
			if found = err == nil && index < len(list); found {
				value = list[index]
			}
		}
		if !found {
			return nil, part[:end]
		}
	}
	return value, ""
}

// jqPath turns the remainder of a step reference into a jq path. A remainder
// that starts with an index reads as an array constructor on its own, so it
// needs the explicit identity prefix to address the value being queried.
func jqPath(path string) string {
	if strings.HasPrefix(path, "[") {
		return "." + path
	}
	return path
}

// resolveStepProperty extracts a step's property value with optional slicing
// and records a read of it when a restore brought it back masked.
func resolveStepProperty(ctx context.Context, stepName, path string, stepMap map[string]StepInfo) (string, bool) {
	if output, masked := stepMap[stepName].Masked.property(path); masked {
		maskedReadsFrom(ctx).note(stepName, output)
	}
	return stepPropertyValue(ctx, stepName, path, stepMap)
}

func stepPropertyValue(ctx context.Context, stepName, path string, stepMap map[string]StepInfo) (string, bool) {
	stepInfo, ok := stepMap[stepName]
	if !ok {
		logger.Debug(ctx, "Step not found in stepMap", tag.Step(stepName))
		return "", false
	}

	if strings.HasPrefix(path, ".output.") || strings.HasPrefix(path, ".output[") {
		if stepInfo.Output == nil {
			logger.Debug(ctx, "Step has no output configured", tag.Step(stepName))
			return "", false
		}
		return resolveJSONPath(ctx, stepName, *stepInfo.Output, jqPath(strings.TrimPrefix(path, ".output")))
	}
	if strings.HasPrefix(path, ".outputs.") || strings.HasPrefix(path, ".outputs[") {
		if stepInfo.Outputs == nil {
			logger.Debug(ctx, "Step has no outputs published", tag.Step(stepName))
			return "", false
		}
		return resolveOutputsPath(ctx, stepName, *stepInfo.Outputs, strings.TrimPrefix(path, ".outputs"))
	}

	property, sliceSpec, err := parseStepReference(path)
	if err != nil {
		logger.Warn(ctx, "Invalid step reference slice",
			tag.Step(stepName),
			tag.Path(path),
			tag.Error(err))
		return "", false
	}

	var value string
	switch property {
	case ".stdout":
		if stepInfo.Stdout == "" {
			logger.Debug(ctx, "Step stdout is empty", tag.Step(stepName))
			return "", false
		}
		value = stepInfo.Stdout
	case ".stderr":
		if stepInfo.Stderr == "" {
			logger.Debug(ctx, "Step stderr is empty", tag.Step(stepName))
			return "", false
		}
		value = stepInfo.Stderr
	case ".exitCode", ".exit_code":
		value = stepInfo.ExitCode
	case ".output":
		if stepInfo.Output == nil {
			logger.Debug(ctx, "Step has no output configured", tag.Step(stepName))
			return "", false
		}
		value = *stepInfo.Output
	case ".outputs":
		if stepInfo.Outputs == nil {
			logger.Debug(ctx, "Step has no outputs published", tag.Step(stepName))
			return "", false
		}
		value = *stepInfo.Outputs
	default:
		return "", false
	}

	if sliceSpec.hasStart || sliceSpec.hasLength {
		value = applyStepSlice(value, sliceSpec)
	}

	return value, true
}

// resolveOutputsPath reads a jq-style path from outputs, the published
// outputs of a step. A path below an output whose value is the text of a JSON
// object or list, as a value of the output file can be, reads that object or
// list. Other text stays text.
func resolveOutputsPath(ctx context.Context, stepName, outputs, path string) (string, bool) {
	raw, ok := parseJSONValue(ctx, stepName, outputs)
	if !ok {
		return "", false
	}
	object, _ := raw.(map[string]any)
	if name, part, ok := splitOutputPath(strings.TrimPrefix(path, ".")); ok && part != "" {
		if text, ok := object[name].(string); ok {
			switch decoded, _ := DecodeJSON([]byte(text)); decoded.(type) {
			case map[string]any, []any:
				object[name] = decoded
			}
		}
	}
	value, ok := datapath.Select(ctx, stepName, raw, jqPath(path))
	if !ok {
		return "", false
	}
	return stringifyResolvedValue(value), true
}

// stepSliceSpec describes a substring slice operation.
type stepSliceSpec struct {
	hasStart  bool
	start     int
	hasLength bool
	length    int
}

// parseStepReference parses a step reference path like ".stdout:0:5" into property and slice spec.
// Returns the property name (e.g., ".stdout") and slice specification (start, length).
func parseStepReference(path string) (string, stepSliceSpec, error) {
	spec := stepSliceSpec{}

	property, sliceNotation, hasSlice := strings.Cut(path, ":")
	if !hasSlice {
		return path, spec, nil
	}

	if sliceNotation == "" {
		return "", spec, fmt.Errorf("slice specification missing values")
	}

	parts := strings.Split(sliceNotation, ":")
	if len(parts) > 2 {
		return "", spec, fmt.Errorf("too many slice sections")
	}

	// Parse start offset (required)
	if parts[0] == "" {
		return "", spec, fmt.Errorf("slice offset is required")
	}

	start, err := strconv.Atoi(parts[0])
	if err != nil {
		return "", spec, fmt.Errorf("invalid slice offset: %w", err)
	}
	if start < 0 {
		return "", spec, fmt.Errorf("slice offset must be non-negative")
	}
	spec.hasStart = true
	spec.start = start

	// Parse length (optional)
	if len(parts) == 2 && parts[1] != "" {
		length, err := strconv.Atoi(parts[1])
		if err != nil {
			return "", spec, fmt.Errorf("invalid slice length: %w", err)
		}
		if length < 0 {
			return "", spec, fmt.Errorf("slice length must be non-negative")
		}
		spec.hasLength = true
		spec.length = length
	}

	return property, spec, nil
}

// applyStepSlice applies substring slicing to a string value based on the slice specification.
// Similar to Python/shell string slicing: value[start:start+length]
func applyStepSlice(value string, spec stepSliceSpec) string {
	if !spec.hasStart {
		return value
	}

	runes := []rune(value)
	if spec.start >= len(runes) {
		return ""
	}

	end := len(runes)
	if spec.hasLength && spec.length < len(runes)-spec.start {
		// Compare against the remaining length: start+length can overflow
		// for a user-supplied huge length and wrap to a negative bound.
		end = spec.start + spec.length
	}

	return string(runes[spec.start:end])
}
