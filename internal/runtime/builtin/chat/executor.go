// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package chat provides an executor for chat (LLM-based session) steps.
package chat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/cmn/stringutil"
	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/executor/registry"
	"github.com/dagucloud/dagu/v3/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v3/internal/llm"

	// Import all providers to register them
	_ "github.com/dagucloud/dagu/v3/internal/llm/allproviders"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/agentloop"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agentstep"
	"github.com/dagucloud/dagu/v3/internal/runtime/builtin/internal/agenttools"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

var _ executor.Executor = (*Executor)(nil)
var _ executor.ChatMessageHandler = (*Executor)(nil)
var _ executor.PushBackAware = (*Executor)(nil)
var _ executor.ChatTurnAware = (*Executor)(nil)
var _ executor.SubRunProvider = (*Executor)(nil)
var _ executor.ToolDefinitionProvider = (*Executor)(nil)
var _ executor.SkillDefinitionProvider = (*Executor)(nil)
var _ executor.QuestionAsker = (*Executor)(nil)

// providerFactory builds a provider for one resolved model configuration.
type providerFactory func(ctx context.Context, cfg *ir.LLMConfig) (llmpkg.Provider, error)

// retryingChatProvider turns an empty final answer into a retryable error for
// the logical request helper. Tool-call turns are valid even when their text
// content is empty when the request offered tools.
type retryingChatProvider struct {
	llmpkg.Provider
}

func (p retryingChatProvider) Chat(ctx context.Context, req *llmpkg.ChatRequest) (*llmpkg.ChatResponse, error) {
	resp, err := p.Provider.Chat(ctx, req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("chat provider returned nil response: %w", llmpkg.ErrInvalidRequest)
	}
	if resp.Content == "" && (len(resp.ToolCalls) == 0 || len(req.Tools) == 0) {
		return nil, emptyChatResponseError(resp.FinishReason, &resp.Usage)
	}
	return resp, nil
}

func emptyChatResponseError(finishReason string, usage *llmpkg.Usage) error {
	diagnostic := fmt.Sprintf("empty chat response (finish reason: %s", finishReason)
	if usage == nil {
		diagnostic += ", usage unavailable"
	} else {
		diagnostic += fmt.Sprintf(", prompt tokens: %d, completion tokens: %d, total tokens: %d",
			usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens)
	}
	return fmt.Errorf("%s): %w", diagnostic, llmpkg.ErrServerError)
}

// Executor implements the executor.Executor interface for chat steps.
type Executor struct {
	stdout            io.Writer
	stderr            io.Writer
	step              ir.Step
	newProvider       providerFactory
	providerType      llmpkg.ProviderType
	apiKeyEnvVar      string
	messages          []ir.LLMMessage
	contextMessages   []ir.LLMMessage
	savedMessages     []ir.LLMMessage
	pushBackInputs    map[string]string
	pushBackIteration int
	// chatMessage is the person's message that a turn of a chat step
	// answers, or nil for a turn on the step's prompt.
	chatMessage *ir.ChatMessage
	// filesChars is how many characters of text with.files gave the
	// conversation, named when a provider refuses the request's length.
	filesChars int

	// Tool calling support
	toolRegistry *agenttools.ToolRegistry
	toolExecutor *agenttools.ToolExecutor

	// Collected sub-runs from tool executions for UI drill-down
	collectedSubRuns []ir.SubDAGRun

	// Tool definitions that were available to the LLM (for UI visibility)
	savedToolDefinitions []ir.ToolDefinition
	// savedSkillDefinitions is the skill record of the step.
	savedSkillDefinitions []ir.SkillDefinition

	// answer is the output_schema the model answers through the respond
	// tool, when the step declares one.
	answer *answerSchema
	// questions records the calls of ask_user of a step with ask_user, or
	// is nil.
	questions *agenttools.Questions

	// retry replaces llmpkg.DefaultLogicalRetryConfig when its MaxAttempts
	// is set.
	retry llmpkg.LogicalRetryConfig
}

// retryConfig returns how a failed model request is retried.
func (e *Executor) retryConfig() llmpkg.LogicalRetryConfig {
	if e.retry.MaxAttempts > 0 {
		return e.retry
	}
	return llmpkg.DefaultLogicalRetryConfig()
}

// newToolExecutor makes the executor of the tool calls of an attempt.
func (e *Executor) newToolExecutor(ctx context.Context, workDir string, cfg *ir.LLMConfig) *agenttools.ToolExecutor {
	executor := agenttools.NewToolExecutor(e.toolRegistry, workDir)
	executor.SetResultLimit(agenttools.ToolResultMaxBytes(ctx, cfg))
	return executor
}

// newChatExecutor creates a new chat executor from a step configuration.
func newChatExecutor(ctx context.Context, step ir.Step) (executor.Executor, error) {
	if step.LLM == nil {
		return nil, fmt.Errorf("llm configuration is required for chat step")
	}
	// Handler steps skip load-time step validation.
	if err := validateStep(step); err != nil {
		return nil, err
	}

	cfg := step.LLM

	// Get primary model's provider (first model in array or legacy Provider field)
	models := cfg.GetModels()
	primaryProvider := models[0].Provider
	if primaryProvider == "" {
		primaryProvider = cfg.Provider
	}

	// Parse provider type. A provider carrying a value reference only has a final
	// value once the step runs, so leave it unparsed here and let
	// createProviderForModel reject an unsupported value after resolution. A
	// model on a connection takes no provider.
	var providerType llmpkg.ProviderType
	if models[0].Connection == "" && !cmnvalue.HasValueReference(primaryProvider) {
		var err error
		providerType, err = llmpkg.ParseProviderType(primaryProvider)
		if err != nil {
			return nil, err
		}
	}

	// Determine which environment variable to use for API key
	apiKeyEnvVar := models[0].APIKeyName
	if apiKeyEnvVar == "" {
		apiKeyEnvVar = cfg.APIKeyName
	}
	if apiKeyEnvVar == "" {
		apiKeyEnvVar = llmpkg.DefaultAPIKeyEnvVar(providerType)
	}

	// Convert messages from ir.PromptMessage to execution.LLMMessage
	// Messages are now at step level, not inside LLM config
	messages := make([]ir.LLMMessage, 0, len(step.Messages)+1)

	// Add system message from config if specified
	if cfg.System != "" {
		messages = append(messages, ir.LLMMessage{
			Role:    ir.LLMRoleSystem,
			Content: cfg.System,
		})
	}

	// Add step-level messages
	for _, msg := range step.Messages {
		messages = append(messages, ir.LLMMessage{
			Role:    msg.Role,
			Content: msg.Content,
		})
	}

	e := &Executor{
		stdout:       os.Stdout,
		stderr:       os.Stderr,
		step:         step,
		newProvider:  runtime.NewLLMProvider,
		providerType: providerType,
		apiKeyEnvVar: apiKeyEnvVar,
		messages:     messages,
	}

	// Initialize tool registry if tools are configured
	if cfg.HasTools() || cfg.HasSkills() {
		registry, err := agenttools.BuildToolRegistry(ctx, cfg)
		if err != nil {
			return nil, fmt.Errorf("failed to initialize tool registry: %w", err)
		}
		e.toolRegistry = registry
		// A tool's name comes from its DAG, which is known only once loaded.
		if _, ok := registry.GetDAGByToolName(agentstep.RespondToolName); ok && step.HasOutputSchema() {
			return nil, reservedToolError()
		}
	}
	if step.AskUser {
		e.questions = &agenttools.Questions{}
		registry, err := e.toolRegistry.WithAskUser(ctx, cfg, e.questions)
		if err != nil {
			return nil, err
		}
		e.toolRegistry = registry
	}

	if step.HasOutputSchema() {
		answer, err := newAnswerSchema(step.OutputSchema)
		if err != nil {
			return nil, err
		}
		e.answer = answer
	}

	return e, nil
}

// SetStdout sets the stdout writer.
func (e *Executor) SetStdout(out io.Writer) {
	e.stdout = out
}

// SetStderr sets the stderr writer.
func (e *Executor) SetStderr(out io.Writer) {
	e.stderr = out
}

// Kill terminates any running tool DAG executions.
func (e *Executor) Kill(sig os.Signal) error {
	if e.toolExecutor != nil {
		return e.toolExecutor.Kill(sig)
	}
	return nil
}

// SetContext sets the session context from prior steps.
func (e *Executor) SetContext(messages []ir.LLMMessage) {
	e.contextMessages = messages
}

// GetMessages returns the complete session messages after execution.
// This includes inherited messages, step messages, and the assistant response.
func (e *Executor) GetMessages() []ir.LLMMessage {
	return withoutImages(e.savedMessages)
}

func (e *Executor) SetPushBackContext(inputs map[string]string, iteration int) {
	e.pushBackInputs = inputs
	e.pushBackIteration = iteration
}

// SetChatMessage makes the turn answer a person's message, which joins the
// step's messages as written.
func (e *Executor) SetChatMessage(message ir.ChatMessage) {
	e.chatMessage = &message
}

// AskedQuestion implements executor.QuestionAsker: whether the turn called
// ask_user.
func (e *Executor) AskedQuestion() bool {
	return e.questions != nil && e.questions.Asked()
}

// GetSubRuns returns the collected sub-DAG runs from tool executions.
// This implements the SubRunProvider interface for UI drill-down functionality.
func (e *Executor) GetSubRuns() []ir.SubDAGRun {
	return e.collectedSubRuns
}

// GetSkillDefinitions returns the skills that the effective catalog offered to
// the LLM. This implements the SkillDefinitionProvider interface.
func (e *Executor) GetSkillDefinitions() []ir.SkillDefinition {
	return e.savedSkillDefinitions
}

// recordCatalog keeps the tools and the skills that the step offers, for the
// record of the run.
func (e *Executor) recordCatalog(ctx context.Context, tools []ir.ToolDefinition) {
	e.savedToolDefinitions = tools
	e.savedSkillDefinitions = e.toolRegistry.SkillSet().Definitions(maskSecretText(ctx))
}

// GetToolDefinitions returns the tool definitions that were available to the LLM.
// This implements the ToolDefinitionProvider interface for UI visibility.
func (e *Executor) GetToolDefinitions() []ir.ToolDefinition {
	return e.savedToolDefinitions
}

// buildMessageList orders messages so step's system message takes precedence over context.
func buildMessageList(stepMsgs, contextMsgs []ir.LLMMessage) []ir.LLMMessage {
	var result []ir.LLMMessage
	var stepSystemMsg *ir.LLMMessage
	var stepOtherMsgs []ir.LLMMessage

	for i := range stepMsgs {
		if stepMsgs[i].Role == ir.LLMRoleSystem {
			stepSystemMsg = &stepMsgs[i]
		} else {
			stepOtherMsgs = append(stepOtherMsgs, stepMsgs[i])
		}
	}

	if stepSystemMsg != nil {
		result = append(result, *stepSystemMsg)
	}
	result = append(result, contextMsgs...)
	result = append(result, stepOtherMsgs...)

	return ir.DeduplicateSystemMessages(result)
}

func (e *Executor) executionMessages(ctx context.Context) ([]ir.LLMMessage, error) {
	evaluatedMessages, err := evalMessages(ctx, e.messages)
	if err != nil {
		return nil, err
	}
	// A message is sent as written: it is not evaluated, so a person cannot
	// read the run's values through it.
	if e.chatMessage != nil {
		turn := append(systemMessages(evaluatedMessages), ir.LLMMessage{
			Role:     ir.LLMRoleUser,
			Content:  e.chatMessage.Content,
			Metadata: &ir.LLMMessageMetadata{SentBy: e.chatMessage.By},
		})
		return buildMessageList(turn, e.contextMessages), nil
	}
	if e.pushBackIteration == 0 {
		// A push-back resends the feedback alone: the files' text is already
		// in the conversation, and their images went with the first request.
		if e.step.LLM != nil {
			n, err := attachFiles(ctx, e.step.LLM.Files, e.step.LLM.GetMaxFileChars(), evaluatedMessages)
			if err != nil {
				return nil, err
			}
			e.filesChars = n
		}
		return buildMessageList(evaluatedMessages, e.contextMessages), nil
	}

	pushBackMessages := systemMessages(evaluatedMessages)
	// A step that talks with a person takes its prompt again after a
	// push-back, with the feedback, in the same messages.
	if e.step.TalksWithPerson() {
		pushBackMessages = evaluatedMessages
	}
	pushBackMessages = append(pushBackMessages, ir.LLMMessage{
		Role:    ir.LLMRoleUser,
		Content: formatPushBackFeedback(e.pushBackInputs, e.pushBackIteration),
	})
	return buildMessageList(pushBackMessages, e.contextMessages), nil
}

func systemMessages(messages []ir.LLMMessage) []ir.LLMMessage {
	var result []ir.LLMMessage
	for _, msg := range messages {
		if msg.Role == ir.LLMRoleSystem {
			result = append(result, msg)
		}
	}
	return result
}

// formatPushBackFeedback renders the push-back inputs the step receives. The
// runtime has already limited them to what the step may see.
func formatPushBackFeedback(inputs map[string]string, iteration int) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "The reviewer has requested changes to your previous work for push-back iteration %d.\n", iteration)

	keys := make([]string, 0, len(inputs))
	for key := range inputs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > 0 {
		sb.WriteString("\nReviewer feedback:\n")
		for _, key := range keys {
			fmt.Fprintf(&sb, "- %s: %s\n", key, inputs[key])
		}
	}

	sb.WriteString("\nPlease revise your response based on this feedback.")
	return sb.String()
}

// toLLMMessages converts execution.LLMMessage to llmpkg.Message for provider calls.
func toLLMMessages(msgs []ir.LLMMessage) []llmpkg.Message {
	result := make([]llmpkg.Message, len(msgs))
	for i, msg := range msgs {
		result[i] = llmpkg.Message{
			Role:       llmpkg.Role(msg.Role),
			Content:    msg.Content,
			ToolCallID: msg.ToolCallID,
		}
		for _, image := range msg.Images {
			result[i].Images = append(result[i].Images, llmpkg.Image{MediaType: image.MediaType, Data: image.Data})
		}
		// Convert tool calls if present
		if len(msg.ToolCalls) > 0 {
			result[i].ToolCalls = make([]llmpkg.ToolCall, len(msg.ToolCalls))
			for j, tc := range msg.ToolCalls {
				result[i].ToolCalls[j] = llmpkg.ToolCall{
					ID:   tc.ID,
					Type: tc.Type,
					Function: llmpkg.ToolCallFunction{
						Name:      tc.Function.Name,
						Arguments: tc.Function.Arguments,
					},
				}
			}
		}
	}
	return result
}

// toThinkingRequest converts ir.ThinkingConfig to llmpkg.ThinkingRequest.
func toThinkingRequest(cfg *ir.ThinkingConfig) *llmpkg.ThinkingRequest {
	if cfg == nil {
		return nil
	}
	return &llmpkg.ThinkingRequest{
		Enabled:         cfg.Enabled,
		Effort:          llmpkg.ThinkingEffort(cfg.Effort),
		BudgetTokens:    cfg.BudgetTokens,
		IncludeInOutput: cfg.IncludeInOutput,
	}
}

// toWebSearchRequest converts ir.WebSearchConfig to llmpkg.WebSearchRequest.
func toWebSearchRequest(cfg *ir.WebSearchConfig) *llmpkg.WebSearchRequest {
	if cfg == nil || !cfg.Enabled {
		return nil
	}
	result := &llmpkg.WebSearchRequest{
		Enabled:        true,
		MaxUses:        cfg.MaxUses,
		AllowedDomains: cfg.AllowedDomains,
		BlockedDomains: cfg.BlockedDomains,
	}
	if cfg.UserLocation != nil {
		result.UserLocation = &llmpkg.UserLocation{
			City:     cfg.UserLocation.City,
			Region:   cfg.UserLocation.Region,
			Country:  cfg.UserLocation.Country,
			Timezone: cfg.UserLocation.Timezone,
		}
	}
	return result
}

// evalMessages evaluates variable substitution in message content.
func evalMessages(ctx context.Context, msgs []ir.LLMMessage) ([]ir.LLMMessage, error) {
	result := make([]ir.LLMMessage, len(msgs))
	for i, msg := range msgs {
		content, err := runtime.ResolveString(ctx, msg.Content, cmnvalue.WorkflowField("messages.content"))
		if err != nil {
			return nil, fmt.Errorf("failed to evaluate message content: %w", err)
		}
		result[i] = ir.LLMMessage{
			Role:       msg.Role,
			Content:    content,
			ToolCallID: msg.ToolCallID,
			ToolCalls:  msg.ToolCalls,
			Metadata:   msg.Metadata,
		}
	}
	return result, nil
}

// maskSecretsForProvider masks secret values in messages before sending to LLM provider.
// This prevents secrets from being leaked to external LLM APIs.
func maskSecretsForProvider(ctx context.Context, msgs []ir.LLMMessage) []ir.LLMMessage {
	return runtime.MaskSecretsForProvider(ctx, msgs)
}

// maskSecretText returns a function that masks the secret values of the run
// in a text that joins the messages after maskSecretsForProvider.
func maskSecretText(ctx context.Context) func(string) string {
	return func(text string) string {
		return maskSecretsForProvider(ctx, []ir.LLMMessage{{Content: text}})[0].Content
	}
}

// Run executes the chat request.
func (e *Executor) Run(ctx context.Context) error {
	if err := refuseWithoutGateway(ctx, e.step); err != nil {
		return err
	}
	// The start checks run before any model request, also with an empty
	// list, and the attempt spans the model fallbacks.
	if e.step.LLM.MCPServers != nil {
		session, err := e.startMCP(ctx)
		if err != nil {
			return err
		}
		defer session.Close(ctx)
	}
	allMessages, err := e.executionMessages(ctx)
	if err != nil {
		return err
	}

	models, err := runtime.ResolveModels(ctx, e.step.LLM.GetModels())
	if err != nil {
		return err
	}

	// If only one model, use simple path (no fallback)
	if len(models) == 1 {
		return e.nameFilesText(e.runWithModel(ctx, models[0], allMessages))
	}

	// Multiple models: implement fallback
	var lastErr error
	for i, model := range models {
		// Reset per-attempt state before each attempt
		e.collectedSubRuns = nil
		e.savedMessages = nil
		if e.questions != nil {
			e.questions.Reset()
		}

		logger.Info(ctx, "Attempting LLM request",
			slog.String("provider", model.Provider),
			slog.String("model", model.Name),
			slog.Int("attemptIndex", i))

		err = e.runWithModel(ctx, model, allMessages)
		if err == nil {
			return nil // Success
		}

		lastErr = err
		logger.Warn(ctx, "LLM request failed",
			slog.String("provider", model.Provider),
			slog.String("model", model.Name),
			tag.Error(err))

		// More models to try?
		if i < len(models)-1 {
			logger.Info(ctx, "Falling back to next model",
				slog.String("next", models[i+1].Name))
		}
	}

	return e.nameFilesText(fmt.Errorf("all %d models exhausted: %w", len(models), lastErr))
}

// nameFilesText adds to a refusal of the request's length how much text
// the files held, so the work can be split.
func (e *Executor) nameFilesText(err error) error {
	if err != nil && e.filesChars > 0 && errors.Is(err, llmpkg.ErrContextTooLong) {
		return fmt.Errorf("%w; the files held %d characters of text", err, e.filesChars)
	}
	return err
}

// runWithModel executes a chat request with a specific model.
func (e *Executor) runWithModel(ctx context.Context, model ir.ModelEntry, allMessages []ir.LLMMessage) error {
	// Build effective config for this model
	effectiveCfg := e.buildEffectiveConfig(model)

	// Disable streaming if fallback is configured to avoid output corruption
	if e.step.LLM.HasFallback() && effectiveCfg.StreamEnabled() {
		effectiveCfg.Stream = new(false)
	}

	if model.Connection != "" {
		provider, transport, err := e.connectionProvider(ctx, model.Connection)
		if err != nil {
			return err
		}
		return connectionError(model.Connection, transport, e.runProvider(ctx, provider, allMessages, effectiveCfg))
	}

	// Create provider for this model
	provider, err := e.createProviderForModel(ctx, model, effectiveCfg)
	if err != nil {
		return err
	}
	return e.runProvider(ctx, provider, allMessages, effectiveCfg)
}

// runProvider sends the chat request of the step to provider.
func (e *Executor) runProvider(ctx context.Context, provider llmpkg.Provider, allMessages []ir.LLMMessage, effectiveCfg *ir.LLMConfig) error {
	// A structured answer is never streamed.
	if e.answer != nil {
		return e.runStructuredForModel(ctx, provider, allMessages, effectiveCfg)
	}

	// Dispatch to tool-enabled execution if tools are configured
	if e.toolRegistry != nil && e.toolRegistry.HasTools() {
		return e.runWithToolsForModel(ctx, provider, allMessages, effectiveCfg)
	}

	// Standard execution without tools
	return e.runSimpleForModel(ctx, provider, allMessages, effectiveCfg)
}

// buildEffectiveConfig merges model-specific overrides with shared config.
func (e *Executor) buildEffectiveConfig(model ir.ModelEntry) *ir.LLMConfig {
	return runtime.EffectiveLLMConfig(e.step.LLM, model)
}

// createProviderForModel creates an LLM provider for a specific model.
func (e *Executor) createProviderForModel(ctx context.Context, _ ir.ModelEntry, cfg *ir.LLMConfig) (llmpkg.Provider, error) {
	return e.newProvider(ctx, cfg)
}

// runSimpleForModel executes a chat request without tool calling, using the given config.
func (e *Executor) runSimpleForModel(ctx context.Context, provider llmpkg.Provider, allMessages []ir.LLMMessage, cfg *ir.LLMConfig) error {
	maskedForProvider := maskSecretsForProvider(ctx, allMessages)

	req := &llmpkg.ChatRequest{
		Model:       cfg.Model,
		Messages:    toLLMMessages(maskedForProvider),
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
		TopP:        cfg.TopP,
		Thinking:    toThinkingRequest(cfg.Thinking),
		WebSearch:   toWebSearchRequest(cfg.WebSearch),
	}

	var responseContent string
	var usage *llmpkg.Usage

	// Execute request (streaming or non-streaming)
	if cfg.StreamEnabled() {
		var err error
		responseContent, usage, err = e.runStreamForModel(ctx, provider, req)
		if err != nil {
			return err
		}
	} else {
		resp, err := llmpkg.ChatWithRetry(ctx, retryingChatProvider{Provider: provider}, req, e.retryConfig())
		if err != nil {
			return fmt.Errorf("chat request failed: %w", err)
		}
		responseContent = resp.Content
		usage = &resp.Usage
		if _, err := fmt.Fprintln(e.stdout, responseContent); err != nil {
			logger.Error(ctx, "failed to write response", tag.Error(err))
		}
	}

	// Build metadata for the assistant response
	metadata := &ir.LLMMessageMetadata{
		Provider: cfg.Provider,
		Model:    cfg.Model,
	}
	if usage != nil {
		metadata.PromptTokens = usage.PromptTokens
		metadata.CompletionTokens = usage.CompletionTokens
		metadata.TotalTokens = usage.TotalTokens
	}

	// Save full session (inherited + step messages + response)
	e.savedMessages = append(allMessages, ir.LLMMessage{
		Role:     ir.LLMRoleAssistant,
		Content:  responseContent,
		Metadata: metadata,
	})

	return nil
}

// runWithToolsForModel executes a chat request with tool calling support, using the given config.
// It implements a multi-turn loop where:
// 1. Send messages + tools to LLM
// 2. If LLM requests tool calls, execute them
// 3. Add tool results to session
// 4. Repeat until LLM provides final response (no more tool calls) or max iterations
func (e *Executor) runWithToolsForModel(ctx context.Context, provider llmpkg.Provider, allMessages []ir.LLMMessage, cfg *ir.LLMConfig) error {
	maxIterations := cfg.GetMaxToolIterations()
	workDir := runtime.GetEnv(ctx).WorkingDir

	// Initialize tool executor for running DAGs
	e.toolExecutor = e.newToolExecutor(ctx, workDir, cfg)

	// Get tools in LLM format
	tools := e.toolRegistry.ToLLMTools()

	e.recordCatalog(ctx, e.toolRegistry.ToolDefinitions())

	logger.Info(ctx, "Starting tool-enabled chat execution",
		slog.Int("tool_count", len(tools)),
		slog.Int("max_iterations", maxIterations),
	)

	conv := newConversation(allMessages)
	for iteration := range maxIterations {
		done, err := e.executeToolStep(ctx, provider, cfg, tools, conv, iteration)
		if err != nil {
			return err
		}
		if done {
			e.savedMessages = conv.messages
			return nil
		}
	}

	// Max iterations reached
	return e.handleMaxIterationsReached(ctx, maxIterations, conv.messages)
}

// toolDefinitions lists the tools offered to the model, for UI visibility.
func toolDefinitions(tools []llmpkg.Tool) []ir.ToolDefinition {
	definitions := make([]ir.ToolDefinition, len(tools))
	for i, t := range tools {
		definitions[i] = ir.ToolDefinition{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  t.Function.Parameters,
		}
	}
	return definitions
}

// executeToolStep performs a single iteration of the tool execution loop,
// adding the turn to conv. It reports whether the session is done.
func (e *Executor) executeToolStep(
	ctx context.Context,
	provider llmpkg.Provider,
	cfg *ir.LLMConfig,
	tools []llmpkg.Tool,
	conv *conversation,
	iteration int,
) (bool, error) {
	logger.Debug(ctx, "Tool loop iteration",
		slog.Int("iteration", iteration+1),
		slog.Int("message_count", len(conv.messages)),
	)

	messages := e.toolRegistry.SkillSet().Apply(conv.request(ctx), maskSecretText(ctx))
	req := &llmpkg.ChatRequest{
		Model:       cfg.Model,
		Messages:    messages,
		Temperature: cfg.Temperature,
		MaxTokens:   cfg.MaxTokens,
		TopP:        cfg.TopP,
		Thinking:    toThinkingRequest(cfg.Thinking),
		Tools:       tools,
		ToolChoice:  "auto",
		WebSearch:   toWebSearchRequest(cfg.WebSearch),

		RepeatedMessages: e.repeatedMessages(messages, tools, cfg),
	}

	// Execute request
	resp, err := llmpkg.ChatWithRetry(ctx, retryingChatProvider{Provider: provider}, req, e.retryConfig())
	if err != nil {
		return false, fmt.Errorf("chat request failed: %w", err)
	}

	// Check for final response (no tool calls)
	if len(resp.ToolCalls) == 0 {
		e.handleFinalResponse(ctx, resp, iteration)
		conv.add(ir.LLMMessage{
			Role:     ir.LLMRoleAssistant,
			Content:  resp.Content,
			Metadata: e.createResponseMetadata(cfg, &resp.Usage),
		}, nil)
		return true, nil
	}

	e.processToolCalls(ctx, conv, resp)
	if e.AskedQuestion() {
		e.endAskingTurn(ctx, cfg, conv, &resp.Usage)
		return true, nil
	}
	return false, nil
}

// repeatedMessages returns how many of messages the next request of a tool
// loop sends again: all of them when a call can return its result to the
// model and cfg allows another request, and none otherwise. A call of respond
// or ask_user ends the turn instead of returning a result.
func (e *Executor) repeatedMessages(messages []llmpkg.Message, tools []llmpkg.Tool, cfg *ir.LLMConfig) int {
	returnsResult := slices.ContainsFunc(tools, func(tool llmpkg.Tool) bool {
		switch tool.Function.Name {
		case agentstep.RespondToolName:
			return e.answer == nil
		case agentloop.AskUserTool:
			return e.questions == nil
		default:
			return true
		}
	})
	if !returnsResult || cfg.GetMaxToolIterations() < 2 {
		return 0
	}
	return len(messages)
}

// endAskingTurn ends a turn whose model called ask_user, once the calls of
// its response have their results: the questions are the reply of the turn,
// which the person answers in the next user message.
func (e *Executor) endAskingTurn(ctx context.Context, cfg *ir.LLMConfig, conv *conversation, usage *llmpkg.Usage) {
	question := e.questions.Text()
	logger.Info(ctx, "LLM asked the person a question; the turn ends")
	if _, err := fmt.Fprintln(e.stdout, question); err != nil {
		logger.Error(ctx, "failed to write response", tag.Error(err))
	}
	conv.add(ir.LLMMessage{
		Role:     ir.LLMRoleAssistant,
		Content:  question,
		Metadata: e.createResponseMetadata(cfg, usage),
	}, nil)
}

func (e *Executor) runStreamForModel(ctx context.Context, provider llmpkg.Provider, req *llmpkg.ChatRequest) (string, *llmpkg.Usage, error) {
	retryCfg := e.retryConfig()
	req = llmpkg.NormalizeChatRequest(req)

	for attempt := 1; attempt <= retryCfg.MaxAttempts; attempt++ {
		events, err := provider.ChatStream(ctx, req)
		if err != nil {
			if attempt < retryCfg.MaxAttempts && llmpkg.ShouldRetryRequest(ctx, err) {
				if waitErr := waitForStreamRetry(ctx, retryCfg, attempt); waitErr != nil {
					return "", nil, waitErr
				}
				continue
			}
			return "", nil, fmt.Errorf("chat stream request failed: %w", err)
		}

		var responseContent string
		var usage *llmpkg.Usage
		var finishReason string
		emittedDelta := false

		for event := range events {
			if event.Error != nil {
				if !emittedDelta && attempt < retryCfg.MaxAttempts && llmpkg.ShouldRetryRequest(ctx, event.Error) {
					if waitErr := waitForStreamRetry(ctx, retryCfg, attempt); waitErr != nil {
						return "", nil, waitErr
					}
					responseContent = ""
					usage = nil
					goto retryStream
				}
				return "", nil, fmt.Errorf("chat stream error: %w", event.Error)
			}
			if event.Delta != "" {
				emittedDelta = true
				responseContent += event.Delta
				if _, err := e.stdout.Write([]byte(event.Delta)); err != nil {
					logger.Error(ctx, "failed to write streaming response", tag.Error(err))
				}
			}
			if event.Usage != nil {
				usage = event.Usage
			}
			if event.FinishReason != "" {
				finishReason = event.FinishReason
			}
		}

		if responseContent == "" {
			emptyErr := emptyChatResponseError(finishReason, usage)
			if attempt < retryCfg.MaxAttempts && llmpkg.ShouldRetryRequest(ctx, emptyErr) {
				if waitErr := waitForStreamRetry(ctx, retryCfg, attempt); waitErr != nil {
					return "", nil, waitErr
				}
				goto retryStream
			}
			return "", usage, fmt.Errorf("chat stream request failed: %w", emptyErr)
		}

		if _, err := e.stdout.Write([]byte("\n")); err != nil {
			logger.Error(ctx, "failed to write newline", tag.Error(err))
		}
		return responseContent, usage, nil

	retryStream:
	}

	return "", nil, fmt.Errorf("chat stream request failed after retries")
}

func waitForStreamRetry(ctx context.Context, cfg llmpkg.LogicalRetryConfig, failedAttempt int) error {
	delay := cfg.InitialInterval
	for i := 1; i < failedAttempt; i++ {
		delay = time.Duration(float64(delay) * cfg.Multiplier)
		if delay > cfg.MaxInterval {
			delay = cfg.MaxInterval
			break
		}
	}

	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// handleFinalResponse processes and logs the final response from the LLM.
func (e *Executor) handleFinalResponse(
	ctx context.Context,
	resp *llmpkg.ChatResponse,
	iteration int,
) {
	logger.Info(ctx, "LLM provided final response (no tool calls)",
		slog.Int("iterations_used", iteration+1),
	)

	if resp.Content != "" {
		if _, err := fmt.Fprintln(e.stdout, resp.Content); err != nil {
			logger.Error(ctx, "failed to write response", tag.Error(err))
		}
	}
}

// processToolCalls runs the tool calls requested by the LLM and adds the
// turn and its results to conv.
func (e *Executor) processToolCalls(
	ctx context.Context,
	conv *conversation,
	resp *llmpkg.ChatResponse,
) {
	logger.Info(ctx, "LLM requested tool calls",
		slog.Int("tool_call_count", len(resp.ToolCalls)),
	)

	// Add assistant message with tool calls
	execToolCalls := make([]ir.ToolCall, len(resp.ToolCalls))
	for i, tc := range resp.ToolCalls {
		execToolCalls[i] = ir.ToolCall{
			ID:   tc.ID,
			Type: tc.Type,
			Function: ir.ToolCallFunction{
				Name:      tc.Function.Name,
				Arguments: tc.Function.Arguments,
			},
		}
	}

	conv.add(ir.LLMMessage{
		Role:      ir.LLMRoleAssistant,
		Content:   resp.Content,
		ToolCalls: execToolCalls,
	}, resp.ProviderState)

	// Execute tools
	toolCallResults := e.toolExecutor.ExecuteToolCalls(ctx, resp.ToolCalls)

	// Append results
	for _, tcr := range toolCallResults {
		result := tcr.Result
		toolMsg := ir.LLMMessage{
			Role:       ir.LLMRoleTool,
			Content:    e.toolExecutor.MessageContent(result),
			ToolCallID: result.ToolCallID,
		}
		conv.add(toolMsg, nil)

		if tcr.SubRun.DAGRunID != "" {
			e.collectedSubRuns = append(e.collectedSubRuns, tcr.SubRun)
		}

		if tcr.Logged {
			continue
		}
		contentPreview := result.Content
		if len(contentPreview) > 200 {
			contentPreview = stringutil.TruncUTF8Bytes(contentPreview, 200) + "..."
		}
		logger.Info(ctx, "Tool execution result",
			tag.Tool(result.Name),
			tag.ToolCallID(result.ToolCallID),
			slog.String("content_preview", contentPreview),
		)
	}
}

// handleMaxIterationsReached handles the case where the tool loop hits the limit.
func (e *Executor) handleMaxIterationsReached(
	ctx context.Context,
	maxIterations int,
	msgs []ir.LLMMessage,
) error {
	logger.Warn(ctx, "Max tool iterations reached",
		slog.Int("max_iterations", maxIterations),
	)

	lastContent := fmt.Sprintf("[Max tool iterations (%d) reached. The LLM may not have provided a complete response.]", maxIterations)

	// Try to find the last assistant message
	for _, msg := range slices.Backward(msgs) {
		if msg.Role == ir.LLMRoleAssistant {
			lastContent = msg.Content
			break
		}
	}

	if _, err := fmt.Fprintln(e.stdout, lastContent); err != nil {
		logger.Error(ctx, "failed to write response", tag.Error(err))
	}

	e.savedMessages = msgs
	return nil
}

// createResponseMetadata builds metadata for the assistant response.
func (e *Executor) createResponseMetadata(cfg *ir.LLMConfig, usage *llmpkg.Usage) *ir.LLMMessageMetadata {
	metadata := &ir.LLMMessageMetadata{
		Provider: cfg.Provider,
		Model:    cfg.Model,
	}
	if usage != nil {
		metadata.PromptTokens = usage.PromptTokens
		metadata.CompletionTokens = usage.CompletionTokens
		metadata.TotalTokens = usage.TotalTokens
	}
	return metadata
}

func init() {
	executor.RegisterExecutor(ir.ExecutorTypeChat, newChatExecutor, validateStep, registry.ExecutorCapabilities{
		LLM:      true,
		Messages: true,
		// All others false - chat doesn't support command, script, shell, container, subdag
	})
}
