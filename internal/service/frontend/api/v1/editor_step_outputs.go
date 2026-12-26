// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/masking"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	runtimepkg "github.com/dagucloud/dagu/v2/internal/runtime"
)

// maxStepOutputBytes is the size at which a step output value is cut.
const maxStepOutputBytes = 65536

// GetDAGRunStepOutputs returns the persisted outputs of one step of a DAG-run.
// The runtime masks secret values before it persists them; this handler never
// changes them.
func (a *API) GetDAGRunStepOutputs(ctx context.Context, request api.GetDAGRunStepOutputsRequestObject) (api.GetDAGRunStepOutputsResponseObject, error) {
	step, notFound, err := a.findVisibleStep(ctx, request.Name, request.DagRunId, request.StepName)
	if err != nil {
		return nil, err
	}
	if notFound != "" {
		return api.GetDAGRunStepOutputs404JSONResponse{Code: api.ErrorCodeNotFound, Message: notFound}, nil
	}
	return api.GetDAGRunStepOutputs200JSONResponse(toStepOutputs(step.node)), nil
}

// attemptStep is the node of a step in an attempt of a DAG-run.
type attemptStep struct {
	attempt dagrun.Attempt
	node    *ir.Node
}

// findVisibleStep returns the step that ref names in the latest attempt of a
// DAG-run that the user can see. notFound tells what does not exist.
func (a *API) findVisibleStep(ctx context.Context, name, dagRunID, ref string) (step attemptStep, notFound string, err error) {
	attempt, notFound, err := a.findVisibleAttempt(ctx, name, dagRunID)
	if err != nil || notFound != "" {
		return attemptStep{}, notFound, err
	}

	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return attemptStep{}, "", fmt.Errorf("error reading dag-run status: %w", err)
	}
	var node *ir.Node
	if status != nil {
		// The details of a running run come from its live status, which can show a
		// step as finished before the saved status does. A live status can also be
		// of a later attempt, which the details leave out too.
		if live := a.dagRunMgr.ResolveRootStatus(ctx, attempt, status); live.AttemptID == status.AttemptID {
			status = live
		}
		node = findStepOutputsNode(status, ref)
	}
	if node == nil {
		return attemptStep{}, fmt.Sprintf("step %s not found in dag-run of DAG %s", ref, name), nil
	}
	return attemptStep{attempt: attempt, node: node}, "", nil
}

// findStepOutputsNode resolves ref in this order: top-level step name,
// top-level step id, handler step name, handler step id, handler key.
func findStepOutputsNode(status *ir.DAGRunStatus, ref string) *ir.Node {
	for _, node := range status.Nodes {
		if node != nil && node.Step.Name == ref {
			return node
		}
	}
	for _, node := range status.Nodes {
		if node != nil && node.Step.ID != "" && node.Step.ID == ref {
			return node
		}
	}
	handlers := []struct {
		key  string
		node *ir.Node
	}{
		{"handler_on.init", status.OnInit},
		{"handler_on.success", status.OnSuccess},
		{"handler_on.failure", status.OnFailure},
		{"handler_on.abort", status.OnAbort},
		{"handler_on.exit", status.OnExit},
		{"handler_on.wait", status.OnWait},
	}
	for _, h := range handlers {
		if h.node != nil && h.node.Step.Name == ref {
			return h.node
		}
	}
	for _, h := range handlers {
		if h.node != nil && h.node.Step.ID != "" && h.node.Step.ID == ref {
			return h.node
		}
	}
	for _, h := range handlers {
		if h.node != nil && h.key == ref {
			return h.node
		}
	}
	return nil
}

// stepOutputsData returns the step with the outputs that its node stores.
func stepOutputsData(node *ir.Node) runtimepkg.NodeData {
	return runtimepkg.NodeData{
		Step: node.Step,
		State: runtimepkg.NodeState{
			OutputValue:      node.OutputValue,
			OutputVariables:  node.OutputVariables,
			OutputsValue:     node.OutputsValue,
			StepOutputsValue: node.StepOutputsValue,
		},
	}
}

// namedStepOutputs returns the outputs by name. As in a
// ${steps.<id>.outputs.<name>} reference, the published payload stands in for
// a step that has no declared outputs.
func namedStepOutputs(data runtimepkg.NodeData) map[string]string {
	if data.State.StepOutputsValue == nil {
		return data.OutputsValueStringMap()
	}
	return data.StepOutputsValueMap()
}

func toStepOutputs(node *ir.Node) api.StepOutputs {
	data := stepOutputsData(node)

	values := namedStepOutputs(data)
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	outputs := make([]api.StepOutputValue, 0, len(names))
	links := linkOutputNames(node)
	for _, name := range names {
		output := toStepOutputValue(name, values[name])
		if links[name] && isLinkValue(output) {
			output.Link = ptrOf(true)
		}
		outputs = append(outputs, output)
	}

	result := api.StepOutputs{
		StepName:    node.Step.Name,
		Status:      api.NodeStatus(node.Status),
		StatusLabel: api.NodeStatusLabel(node.Status.String()),
		Outputs:     outputs,
	}
	if node.Step.ID != "" {
		result.StepId = ptrOf(node.Step.ID)
	}
	if value, ok := outputVariableValue(data); ok {
		v := toStepOutputValue(node.Step.Output, value)
		result.OutputVariable = &v
	}
	return result
}

// linkOutputNames names the outputs that the step declared with display: link
// when it ran, rather than in the current DAG, and that secret masking left
// unchanged. A step publishes its declared outputs only when it succeeds.
func linkOutputNames(node *ir.Node) map[string]bool {
	links := make(map[string]bool)
	if node.Status != ir.NodeSucceeded || node.StepOutputsValue == nil {
		return links
	}
	for _, declaration := range node.Step.ValueOutputs() {
		if declaration.Display == ir.StepDeclaredOutputDisplayLink && !node.MaskedOutputs.HasPublished(declaration.Name) {
			links[declaration.Name] = true
		}
	}
	return links
}

// isLinkValue reports whether the value shown is the complete value and a URL
// that is safe to open.
func isLinkValue(output api.StepOutputValue) bool {
	// Runs stored before masking was recorded per output hold masked text
	// without a record.
	return !output.Truncated &&
		!strings.Contains(output.Value, masking.DefaultMaskString) &&
		safeStepOutputURL(output.Value)
}

// safeStepOutputURL refuses values that browsers could reinterpret as URLs,
// and credentials, before publishing a link eligibility flag to API clients.
func safeStepOutputURL(value string) bool {
	if strings.Contains(value, "\\") || strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" || parsed.Opaque != "" {
		return false
	}
	if !strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https") {
		return false
	}
	// net/url permits a percent escape in RawQuery without validating it.
	// Reject malformed escapes anywhere in the original value.
	if _, err := url.PathUnescape(value); err != nil {
		return false
	}
	return true
}

// outputVariableValue returns the value that ${NAME} gives for a step with
// output: NAME. The captured variable comes first: with output_schema, the
// output value holds a normalized copy of it.
func outputVariableValue(data runtimepkg.NodeData) (string, bool) {
	if vars := data.State.OutputVariables; data.Step.Output != "" && vars != nil {
		if raw, ok := vars.Load(data.Step.Output); ok {
			if entry, ok := raw.(string); ok {
				if _, value, found := strings.Cut(entry, "="); found {
					return value, true
				}
			}
		}
	}
	return data.StringFormOutputValue()
}

// toStepOutputValue cuts value at maxStepOutputBytes without splitting a rune.
func toStepOutputValue(name, value string) api.StepOutputValue {
	size := len(value)
	if size <= maxStepOutputBytes {
		return api.StepOutputValue{Name: name, Value: value, Size: size}
	}
	cut := maxStepOutputBytes
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return api.StepOutputValue{Name: name, Value: value[:cut], Size: size, Truncated: true}
}
