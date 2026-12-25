// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// ToolCallResult bundles a tool result with sub-DAG run info for tracking.
// This enables UI drill-down into tool executions.
type ToolCallResult struct {
	Result ir.ToolResult
	SubRun ir.SubDAGRun
	// Failed is set when the call did not succeed: the result has an error, or
	// the child run of a DAG tool ended with a status other than success.
	Failed bool
	// Started is set when the runner reads back a recorded status of the
	// child run, also of a failed one. A call whose child run wrote no
	// status, such as one that fails before its launch, leaves it unset.
	Started bool
	// Logged is set when the call wrote its own process-log record, as a
	// call of the MCP gateway does, so the caller adds none.
	Logged bool
}

// errorPrefix starts the text of a failed result that the model gets.
const errorPrefix = "Error: "

// failedRunText starts the content of a result when the child run of a tool
// did not succeed.
const failedRunText = "Tool execution failed with status: "

// noOutputsText is the content of a result when the child run of a tool
// succeeded and published no output.
const noOutputsText = "Tool execution completed successfully"

// ToolExecutor handles the execution of tool calls by running DAGs.
type ToolExecutor struct {
	registry *ToolRegistry

	// Track running executors for cleanup
	mu            sync.Mutex
	runningDAGs   map[string]*executor.SubDAGExecutor
	parentWorkDir string

	// resultMaxBytes limits one tool result sent to the model. Zero means no
	// limit.
	resultMaxBytes int

	// pinned makes each call run the definition of the catalog, not the DAG
	// that the name of the tool resolves to at the call.
	pinned bool
	// confirm asks the runner to confirm the record of each child run, which
	// sets ToolCallResult.Started.
	confirm bool
}

// NewToolExecutor creates a new ToolExecutor with the given registry.
func NewToolExecutor(registry *ToolRegistry, workDir string) *ToolExecutor {
	return &ToolExecutor{
		registry:      registry,
		runningDAGs:   make(map[string]*executor.SubDAGExecutor),
		parentWorkDir: workDir,
	}
}

// SetResultLimit limits the size of each tool result that goes back to the
// model. Zero means no limit.
func (e *ToolExecutor) SetResultLimit(maxBytes int) {
	e.resultMaxBytes = maxBytes
}

// PinDefinitions makes each later call run the tool DAG that the catalog
// checked, with the base config it had, even when the DAG or a base config
// file changes after the catalog was built.
func (e *ToolExecutor) PinDefinitions() { e.pinned = true }

// ConfirmRecords makes each later call ask the runner whether the status of
// its child run reads back, which ToolCallResult.Started reports. Without
// it, Started stays unset.
func (e *ToolExecutor) ConfirmRecords() { e.confirm = true }

// ExecuteToolCalls executes multiple tool calls and returns the results.
// Tool calls are executed sequentially to maintain consistency.
// Each result includes both the tool result and sub-DAG run info for UI tracking.
func (e *ToolExecutor) ExecuteToolCalls(ctx context.Context, toolCalls []llmpkg.ToolCall) []ToolCallResult {
	results := make([]ToolCallResult, 0, len(toolCalls))

	for _, tc := range toolCalls {
		if info := e.registry.tools[tc.Function.Name]; info != nil && info.Question != nil {
			result := executeAskUser(tc, info.Question)
			results = append(results, ToolCallResult{Result: result, Failed: result.Error != ""})
			continue
		}
		if info := e.registry.tools[tc.Function.Name]; info != nil && info.MCP != nil {
			result := e.executeMCPCall(ctx, tc, info.MCP)
			results = append(results, ToolCallResult{Result: result, Failed: result.Error != "", Logged: true})
			continue
		}
		result, subRun, started := e.executeToolCall(ctx, tc)
		// The text of a skill is never the status of a child run.
		runFailed := !e.registry.isSkillTool(tc.Function.Name) && strings.HasPrefix(result.Content, failedRunText)
		results = append(results, ToolCallResult{
			Result:  result,
			SubRun:  subRun,
			Started: started,
			Failed:  result.Error != "" || runFailed,
		})
	}

	return results
}

// MessageContent returns the text that the model receives for a tool result:
// its content, or its error after "Error: ". The text fits the result limit.
func (e *ToolExecutor) MessageContent(result ir.ToolResult) string {
	return toolMessage(result.Content, result.Error, e.resultMaxBytes)
}

// toolMessage returns the text that the model receives for a result with
// content, or with the error errText after errorPrefix, cut to maxBytes.
func toolMessage(content, errText string, maxBytes int) string {
	if errText != "" {
		content = errorPrefix + errText
	}
	return truncateToolText(content, maxBytes)
}

// executeMCPCall makes a call of a tool of the MCP gateway, which writes
// its own log lines.
func (e *ToolExecutor) executeMCPCall(ctx context.Context, tc llmpkg.ToolCall, binding *mcpBinding) ir.ToolResult {
	result := ir.ToolResult{ToolCallID: tc.ID, Name: tc.Function.Name}
	content, err := binding.call(ctx, tc.Function.Arguments, e.resultMaxBytes)
	if err != nil {
		result.Error = mcpErrorText(err)
	}
	result.Content = content
	return result
}

// executeToolCall executes a single tool call and returns the result with
// sub-DAG run info, and whether the runner reads back a recorded status of
// the child run.
func (e *ToolExecutor) executeToolCall(ctx context.Context, tc llmpkg.ToolCall) (ir.ToolResult, ir.SubDAGRun, bool) {
	toolName := tc.Function.Name

	ctx = logger.WithValues(ctx,
		tag.Tool(toolName),
		tag.ToolCallID(tc.ID),
	)
	logger.Info(ctx, "Executing tool call")

	info, found := e.registry.tools[toolName]
	if found && info.Skills != nil {
		return executeSkillToolCall(tc, info), ir.SubDAGRun{}, false
	}

	// Get the DAG for this tool
	dag, ok := e.registry.GetDAGByToolName(toolName)
	if !ok {
		logger.Error(ctx, "Tool not found in registry")
		return ir.ToolResult{
			ToolCallID: tc.ID,
			Name:       toolName,
			Error:      fmt.Sprintf("tool %q not found", toolName),
		}, ir.SubDAGRun{}, false
	}

	// Parse the arguments from JSON string
	var args map[string]any
	if tc.Function.Arguments != "" {
		decoded, err := cmnvalue.DecodeJSONObject([]byte(tc.Function.Arguments))
		if err != nil {
			logger.Error(ctx, "Failed to parse tool arguments", tag.Error(err))
			return ir.ToolResult{
				ToolCallID: tc.ID,
				Name:       toolName,
				Error:      fmt.Sprintf("failed to parse arguments: %v", err),
			}, ir.SubDAGRun{}, false
		}
		args = decoded
	}

	logger.Debug(ctx, "Parsed tool arguments", slog.Any("args", args))

	// The model sets only the inputs that the tool shows it. Another name could set
	// a variable of the child run, such as PATH or LD_PRELOAD.
	if name, ok := undeclaredArg(args, e.registry.tools[toolName]); ok {
		return ir.ToolResult{
			ToolCallID: tc.ID,
			Name:       toolName,
			Error:      fmt.Sprintf("tool %q has no input %q", toolName, name),
		}, ir.SubDAGRun{}, false
	}
	args = applyFixedArgs(args, e.registry.tools[toolName].Fixed)

	// Build parameter string from arguments
	params := buildParamString(args)

	// Generate a unique run ID for this tool execution using the standard sub-DAG ID generation.
	// Using repeated=true ensures uniqueness even if the same tool is called multiple times
	// in a single tool calling loop. This also ensures proper UI/API integration since the
	// ID follows the deterministic pattern: Base58EncodeSHA256(parentRunID:stepName:params:random)
	runID := runtime.GenerateSubDAGRunID(ctx, params, true)

	// Create SubDAGExecutor for this tool DAG
	subDAGExec, err := e.newSubDAGExecutor(ctx, toolName, dag)
	if err != nil {
		logger.Error(ctx, "Failed to create SubDAGExecutor", tag.Error(err))
		return ir.ToolResult{
			ToolCallID: tc.ID,
			Name:       toolName,
			Error:      fmt.Sprintf("failed to create executor: %v", err),
		}, ir.SubDAGRun{}, false
	}
	defer func() {
		if cleanErr := subDAGExec.Cleanup(ctx); cleanErr != nil {
			logger.Warn(ctx, "Failed to cleanup SubDAGExecutor", tag.Error(cleanErr))
		}
	}()

	// Track the running executor for potential cleanup
	e.mu.Lock()
	e.runningDAGs[runID] = subDAGExec
	e.mu.Unlock()

	defer func() {
		e.mu.Lock()
		delete(e.runningDAGs, runID)
		e.mu.Unlock()
	}()

	// Execute the DAG
	runParams := executor.RunParams{
		RunID:         runID,
		Params:        params,
		ConfirmRecord: e.confirm,
	}

	logger.Info(ctx, "Starting tool DAG execution",
		tag.SubRunID(runID),
		tag.SubDAG(dag.Name),
		slog.String("params", params),
	)

	var result *ir.RunStatus
	if runParams, err = subDAGExec.ResolvePlacement(ctx, runParams); err == nil {
		subDAGExec.SetWorkerSelector(runParams.WorkerSelector)
		result, err = subDAGExec.Execute(ctx, runParams, e.parentWorkDir)
	}

	// Build SubDAGRun info for UI drill-down tracking
	subRun := ir.SubDAGRun{
		DAGRunID: runID,
		Params:   params,
		DAGName:  dag.Name, // Use DAG name for UI display
	}

	if err != nil {
		logger.Error(ctx, "Tool DAG execution failed", tag.Error(err))
		return ir.ToolResult{
			ToolCallID: tc.ID,
			Name:       toolName,
			Error:      fmt.Sprintf("execution failed: %v", err),
		}, subRun, result != nil && result.AttemptID != ""
	}

	// Format the result content from DAG outputs
	content := formatToolResult(result)

	logger.Info(ctx, "Tool execution completed successfully",
		tag.SubRunID(runID),
		slog.Int("output_length", len(content)),
	)

	return ir.ToolResult{
		ToolCallID: tc.ID,
		Name:       toolName,
		Content:    content,
	}, subRun, result != nil && result.AttemptID != ""
}

// noBaseConfig pins a definition that had no base config: an empty base,
// which keeps the child run from reading a base config file.
var noBaseConfig = []byte("{}\n")

// newSubDAGExecutor returns the executor of the child run of a call of the tool
// toolName, which runs dag.
func (e *ToolExecutor) newSubDAGExecutor(ctx context.Context, toolName string, dag *ir.DAG) (*executor.SubDAGExecutor, error) {
	if !e.pinned {
		return executor.NewSubDAGExecutor(ctx, e.registry.dagNames[toolName])
	}
	if len(dag.YamlData) == 0 {
		return nil, fmt.Errorf("tool DAG %q has no definition to run", dag.Name)
	}
	// The child run loads the checked text with its base config, and no
	// file: its relative paths resolve against SourceFile, where the DAG was
	// written.
	pinned := dag.Clone()
	pinned.Location = ""
	if len(pinned.BaseConfigData) == 0 {
		pinned.BaseConfigData = noBaseConfig
	}
	return executor.NewSubDAGExecutorForDAG(ctx, pinned)
}

// undeclaredArg returns the first argument, in name order, that is not an input
// that the tool shows to the model.
func undeclaredArg(args map[string]any, info *toolInfo) (string, bool) {
	if info == nil {
		return "", false
	}
	for _, name := range slices.Sorted(maps.Keys(args)) {
		if !slices.ContainsFunc(info.Params, func(p toolParam) bool { return p.Name == name }) {
			return name, true
		}
	}
	return "", false
}

// truncatedMarker ends a tool result that the limit cut. It names the bytes
// left out.
const truncatedMarker = "\n[truncated: %d bytes omitted]"

// truncateToolText cuts text to at most maxBytes bytes of valid UTF-8 and adds
// a marker. A limit of zero or less keeps the text whole.
func truncateToolText(text string, maxBytes int) string {
	if maxBytes <= 0 || len(text) <= maxBytes {
		return text
	}
	// Count the omitted bytes in the text that the model would have seen.
	text = strings.ToValidUTF8(text, "\uFFFD")
	if len(text) <= maxBytes {
		return text
	}
	// The marker never names more bytes than the text has, so the marker of
	// len(text) bounds its size.
	room := maxBytes - len(fmt.Sprintf(truncatedMarker, len(text)))
	if room <= 0 {
		// The limit cannot hold the marker: keep the head only.
		return stringutil.TruncUTF8Bytes(text, maxBytes)
	}
	head := stringutil.TruncUTF8Bytes(text, room)
	return head + fmt.Sprintf(truncatedMarker, len(text)-len(head))
}

// applyFixedArgs adds the inputs that the workflow fixes. They win over a model
// argument of the same name, as the model never saw those inputs.
func applyFixedArgs(args map[string]any, fixed map[string]string) map[string]any {
	if len(fixed) == 0 {
		return args
	}
	merged := make(map[string]any, len(args)+len(fixed))
	maps.Copy(merged, args)
	for name, value := range fixed {
		merged[name] = value
	}
	return merged
}

// Kill terminates all running tool DAG executions.
func (e *ToolExecutor) Kill(sig os.Signal) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	var errs []error
	for runID, subDAG := range e.runningDAGs {
		if err := subDAG.Kill(sig); err != nil {
			errs = append(errs, fmt.Errorf("failed to kill tool DAG %s: %w", runID, err))
		}
	}

	if len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// buildParamString converts tool arguments to the parameters of the child run:
// a JSON object of strings, with the keys in order. A value cannot add a pair
// or change another pair, whatever quotes or spaces it holds.
func buildParamString(args map[string]any) string {
	if len(args) == 0 {
		return ""
	}
	values := make(map[string]string, len(args))
	for key, value := range args {
		values[key] = formatArgValue(value)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(values); err != nil {
		return ""
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// formatArgValue converts an argument value to a string representation.
func formatArgValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case float64, json.Number:
		// Numbers insert in decimal form; an integer beyond float64 precision
		// stays a json.Number and keeps every digit.
		return cmnvalue.FormatScalar(v)
	case bool:
		return fmt.Sprintf("%t", v)
	case nil:
		return ""
	default:
		// For arrays and objects, marshal back to JSON
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("%v", v)
		}
		return string(data)
	}
}

// formatToolResult converts a DAG execution result to a tool result content string.
func formatToolResult(result *ir.RunStatus) string {
	if result == nil {
		return "Tool execution completed but no result returned"
	}

	// Check if the DAG succeeded
	if !result.Status.IsSuccess() {
		return failedRunText + result.Status.String()
	}

	// If there are outputs, return them as JSON
	if len(result.Outputs) > 0 {
		data, err := json.Marshal(result.Outputs)
		if err != nil {
			// Fallback to simple string format
			var parts []string
			for k, v := range result.Outputs {
				parts = append(parts, fmt.Sprintf("%s: %s", k, v))
			}
			return strings.Join(parts, "\n")
		}
		return string(data)
	}

	// No outputs, return a simple success message
	return noOutputsText
}
