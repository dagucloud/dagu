// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package anthropic provides an LLM provider implementation for Anthropic's Claude API.
package anthropic

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/llm"
	"github.com/dagucloud/dagu/v3/internal/llm/claudemodel"
)

const (
	providerName               = "anthropic"
	defaultMessagesPath        = "/v1/messages"
	anthropicAPIVersion        = "2023-06-01"
	anthropicWebSearchToolType = "web_search_20260209"

	// Thinking types: a fixed token budget, or adaptive thinking whose depth
	// follows the effort level.
	thinkingTypeEnabled  = "enabled"
	thinkingTypeAdaptive = "adaptive"

	// adaptiveThinkingMaxTokens is the max_tokens default under adaptive
	// thinking, which spends max_tokens on thinking ahead of the answer.
	adaptiveThinkingMaxTokens = 32768

	// cacheTypeEphemeral is the cache type of a breakpoint. Without a ttl,
	// its entry lasts five minutes from its latest use.
	cacheTypeEphemeral = "ephemeral"
)

func init() {
	llm.RegisterProvider(llm.ProviderAnthropic, New)
}

// Provider implements the llm.Provider interface for Anthropic Claude.
var _ llm.Provider = (*Provider)(nil)

type Provider struct {
	config     llm.Config
	httpClient *llm.HTTPClient
}

// New creates a new Anthropic provider.
func New(cfg llm.Config) (llm.Provider, error) {
	if cfg.APIKey == "" && cfg.MissingKey == nil {
		return nil, llm.ErrNoAPIKey
	}

	return &Provider{
		config:     cfg,
		httpClient: llm.NewHTTPClient(cfg),
	}, nil
}

// Name returns the provider name.
func (p *Provider) Name() string {
	return providerName
}

// Chat sends messages and returns the complete response.
func (p *Provider) Chat(ctx context.Context, req *llm.ChatRequest) (*llm.ChatResponse, error) {
	body, err := p.buildRequestBody(req, false)
	if err != nil {
		return nil, err
	}

	respBody, err := p.doRequest(ctx, body)
	if err != nil {
		return nil, err
	}
	defer func() { _ = respBody.Close() }()

	data, err := io.ReadAll(respBody)
	if err != nil {
		return nil, llm.WrapError(providerName, fmt.Errorf("failed to read response: %w", err))
	}
	var resp messagesResponse
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, llm.WrapError(providerName, fmt.Errorf("failed to decode response: %w", err))
	}
	if resp.StopReason == stopReasonRefusal {
		// The call is billed whether or not its answer can be used.
		llm.RecordUsage(ctx, llm.UsageRecord{Provider: providerName, Model: req.Model, Usage: resp.Usage.llm()})
		return nil, llm.WrapError(providerName, fmt.Errorf("the model declined the request: %s", resp.StopDetails.describe()))
	}
	// The raw content array is kept so the turn can be sent back unchanged.
	var raw struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, llm.WrapError(providerName, fmt.Errorf("failed to decode response: %w", err))
	}

	// Extract content and tool calls from response
	var content strings.Builder
	var toolCalls []llm.ToolCall

	for _, block := range resp.Content {
		switch block.Type {
		case "text":
			content.WriteString(block.Text)
		case "tool_use":
			// Convert input map to JSON string for Arguments
			argsJSON, _ := json.Marshal(block.Input)
			toolCalls = append(toolCalls, llm.ToolCall{
				ID:   block.ID,
				Type: "function",
				Function: llm.ToolCallFunction{
					Name:      block.Name,
					Arguments: string(argsJSON),
				},
			})
		case "server_tool_use", "web_search_tool_result":
			// Provider-internal blocks from web search; skip silently.
		}
	}

	result := &llm.ChatResponse{
		Content:      content.String(),
		FinishReason: resp.StopReason,
		Usage:        resp.Usage.llm(),
		ToolCalls:    toolCalls,
	}
	if len(resp.Content) > 0 {
		result.ProviderState = &llm.ProviderState{Provider: llm.ProviderAnthropic, Data: raw.Content}
	}

	return result, nil
}

// ChatStream sends messages and streams the response.
func (p *Provider) ChatStream(ctx context.Context, req *llm.ChatRequest) (<-chan llm.StreamEvent, error) {
	body, err := p.buildRequestBody(req, true)
	if err != nil {
		return nil, err
	}

	respBody, err := p.doRequest(ctx, body)
	if err != nil {
		return nil, err
	}

	events := make(chan llm.StreamEvent)
	go p.streamResponse(ctx, respBody, events)

	return events, nil
}

func (p *Provider) buildRequestBody(req *llm.ChatRequest, stream bool) ([]byte, error) {
	// Anthropic separates system message from other messages
	system, messages := p.processMessages(req.Messages, cacheBreakpoints(req.Messages, req.RepeatedMessages))
	// Anthropic requires at least one user message
	if len(messages) == 0 {
		return nil, llm.WrapError(providerName, fmt.Errorf("at least one user message is required"))
	}

	chatReq := messagesRequest{
		Model:    req.Model,
		Messages: messages,
		System:   system,
		Stream:   stream,
	}

	// Add tools if provided
	if len(req.Tools) > 0 {
		chatReq.Tools = p.convertTools(req.Tools)
	}

	// Append provider-native web search tool if enabled.
	if req.WebSearch != nil && req.WebSearch.Enabled {
		wsEntry := map[string]any{
			"type": anthropicWebSearchToolType,
			"name": llm.WebSearchToolName,
		}
		// Haiku 4.5 only supports allowed_callers=["direct"] for web_search.
		// Other models accept any value, so "direct" is safe as a universal default.
		if strings.Contains(req.Model, "haiku") {
			wsEntry["allowed_callers"] = []string{"direct"}
		}
		if req.WebSearch.MaxUses != nil {
			wsEntry["max_uses"] = *req.WebSearch.MaxUses
		}
		if len(req.WebSearch.AllowedDomains) > 0 {
			wsEntry["allowed_domains"] = req.WebSearch.AllowedDomains
		}
		if len(req.WebSearch.BlockedDomains) > 0 {
			wsEntry["blocked_domains"] = req.WebSearch.BlockedDomains
		}
		if req.WebSearch.UserLocation != nil {
			wsEntry["user_location"] = map[string]any{
				"type":     "approximate",
				"city":     req.WebSearch.UserLocation.City,
				"region":   req.WebSearch.UserLocation.Region,
				"country":  req.WebSearch.UserLocation.Country,
				"timezone": req.WebSearch.UserLocation.Timezone,
			}
		}
		chatReq.Tools = append(chatReq.Tools, wsEntry)
	}

	// Add tool choice if specified
	if req.ToolChoice != "" {
		forced := forcedToolChoiceSupported(req)
		switch {
		case req.ToolChoice == "auto":
			chatReq.ToolChoice = map[string]string{"type": "auto"}
		case req.ToolChoice == "none":
			// Don't include tools
			chatReq.Tools = nil
		case !forced:
			chatReq.ToolChoice = map[string]string{"type": "auto"}
		case req.ToolChoice == "required":
			chatReq.ToolChoice = map[string]string{"type": "any"}
		default:
			// Specific tool name
			chatReq.ToolChoice = map[string]string{"type": "tool", "name": req.ToolChoice}
		}
	}

	// Add thinking configuration if enabled
	// Must be done before setting max_tokens since max_tokens must be > budget_tokens
	chatReq.Thinking, chatReq.OutputConfig = thinkingConfig(req.Thinking)
	var thinkingBudget int
	if chatReq.Thinking != nil {
		thinkingBudget = chatReq.Thinking.BudgetToken
	}

	// Set max_tokens (required by Anthropic)
	// When thinking is enabled, max_tokens must be > budget_tokens
	switch {
	case req.MaxTokens != nil:
		chatReq.MaxTokens = *req.MaxTokens
	case chatReq.Thinking != nil && chatReq.Thinking.Type == thinkingTypeAdaptive:
		chatReq.MaxTokens = adaptiveThinkingMaxTokens
	default:
		// Default to 4096 if not specified
		chatReq.MaxTokens = 4096
	}

	// Ensure max_tokens > budget_tokens when thinking is enabled
	if thinkingBudget > 0 && chatReq.MaxTokens <= thinkingBudget {
		// Set max_tokens to budget + reasonable buffer for response
		// Anthropic recommends having room for the actual response after thinking
		chatReq.MaxTokens = thinkingBudget + 4096
	}

	if samplingSupported(req) {
		chatReq.Temperature = req.Temperature
		chatReq.TopP = req.TopP
	}
	if len(req.Stop) > 0 {
		chatReq.StopSequences = req.Stop
	}

	return json.Marshal(chatReq)
}

// processMessages returns the system field and the messages of a request. The
// last block of each message whose index is in breakpoints ends a prefix to
// cache.
func (p *Provider) processMessages(reqMessages []llm.Message, breakpoints []int) (any, []message) {
	var systemContent string
	var cacheSystem bool
	messages := make([]message, 0, len(reqMessages))

	for i, m := range reqMessages {
		cache := slices.Contains(breakpoints, i)
		switch m.Role {
		case llm.RoleSystem:
			// Concatenate system messages
			if systemContent != "" {
				systemContent += "\n\n"
			}
			systemContent += m.Content
			cacheSystem = cacheSystem || cache
		case llm.RoleUser:
			content := userContent(m)
			if cache {
				content = withBreakpoint(content)
			}
			messages = append(messages, message{
				Role:    string(m.Role),
				Content: content,
			})
		case llm.RoleAssistant:
			if state := m.ProviderState; state != nil && state.Provider == llm.ProviderAnthropic {
				// The turn goes back as produced, keeping thinking blocks
				// and their order intact, so it takes no breakpoint.
				messages = append(messages, message{Role: "assistant", Content: state.Data})
				continue
			}
			// Check if this assistant message has tool calls
			var content any = m.Content
			if len(m.ToolCalls) > 0 {
				// Convert to content blocks with tool_use
				contentBlocks := make([]any, 0, len(m.ToolCalls)+1)
				if m.Content != "" {
					contentBlocks = append(contentBlocks, map[string]any{
						"type": "text",
						"text": m.Content,
					})
				}
				for _, tc := range m.ToolCalls {
					// Parse arguments from JSON string
					var input map[string]json.RawMessage
					if err := json.Unmarshal([]byte(tc.Function.Arguments), &input); err != nil || input == nil {
						// The API accepts only an object, so empty, null and
						// malformed arguments go as an empty one.
						input = map[string]json.RawMessage{}
					}
					contentBlocks = append(contentBlocks, map[string]any{
						"type":  "tool_use",
						"id":    tc.ID,
						"name":  tc.Function.Name,
						"input": input,
					})
				}
				content = contentBlocks
			}
			if cache {
				content = withBreakpoint(content)
			}
			messages = append(messages, message{
				Role:    "assistant",
				Content: content,
			})
		case llm.RoleTool:
			// Tool results in Anthropic are sent as user messages with tool_result content blocks
			result := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.Content,
			}
			if cache {
				result["cache_control"] = cacheControl{Type: cacheTypeEphemeral}
			}
			// Results of one turn's calls share a single user message.
			if i > 0 && reqMessages[i-1].Role == llm.RoleTool {
				last := &messages[len(messages)-1]
				last.Content = append(last.Content.([]any), result)
				continue
			}
			messages = append(messages, message{
				Role:    "user",
				Content: []any{result},
			})
		}
	}
	return systemField(systemContent, cacheSystem), messages
}

// cacheBreakpoints returns the indexes of the messages whose last block ends
// a prefix to cache, given that the next request repeats the first repeated
// messages. The last of them is where this request writes the cache. The last
// one before the latest assistant turn is where the previous request wrote
// it; marking it again keeps that entry in reach, since the API looks for an
// entry only within 20 blocks of a breakpoint.
func cacheBreakpoints(messages []llm.Message, repeated int) []int {
	last := min(repeated, len(messages)) - 1
	if last < 0 {
		return nil
	}
	for i := last; i > 0; i-- {
		if messages[i].Role == llm.RoleAssistant {
			return []int{i - 1, last}
		}
	}
	return []int{last}
}

// systemField returns the system text of a request, nil when there is none,
// ending a prefix to cache when cache is set.
func systemField(text string, cache bool) any {
	switch {
	case text == "":
		return nil
	case cache:
		return withBreakpoint(text)
	default:
		return text
	}
}

// withBreakpoint returns content, a text or blocks built for the request, as
// blocks whose last one ends a prefix to cache. A text is shorthand for one
// text block, so both forms give the same prompt.
func withBreakpoint(content any) []any {
	blocks, ok := content.([]any)
	if !ok {
		blocks = []any{map[string]any{"type": "text", "text": content}}
	}
	blocks[len(blocks)-1].(map[string]any)["cache_control"] = cacheControl{Type: cacheTypeEphemeral}
	return blocks
}

// userContent returns the text as a string, or content blocks with the
// images ahead of the text when the message has images.
func userContent(m llm.Message) any {
	if len(m.Images) == 0 {
		return m.Content
	}
	blocks := make([]any, 0, len(m.Images)+1)
	for _, image := range m.Images {
		blocks = append(blocks, imageBlock(image))
	}
	if m.Content != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
	}
	return blocks
}

func imageBlock(image llm.Image) map[string]any {
	return map[string]any{
		"type": "image",
		"source": map[string]any{
			"type":       "base64",
			"media_type": image.MediaType,
			"data":       image.Base64(),
		},
	}
}

func (p *Provider) convertTools(tools []llm.Tool) []any {
	if len(tools) == 0 {
		return nil
	}

	result := make([]any, len(tools))
	for i, t := range tools {
		result[i] = tool{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			InputSchema: inputSchema(t.Function.Parameters),
		}
	}
	return result
}

// inputSchema returns a tool's parameter schema as an object schema, the only
// kind the API accepts, without modifying the caller's map.
func inputSchema(parameters map[string]any) map[string]any {
	schema := maps.Clone(parameters)
	if schema == nil {
		schema = make(map[string]any, 1)
	}
	schema["type"] = "object"
	return schema
}

// samplingSupported reports whether a request may customize sampling.
// The API rejects custom sampling while thinking is enabled, and on models that
// do not accept it at all, so a request without thinking can still lose its
// parameters. top_p is deliberately omitted alongside temperature, even where
// the API allows a restricted range.
func samplingSupported(req *llm.ChatRequest) bool {
	thinking, _ := thinkingConfig(req.Thinking)
	return thinking == nil && claudemodel.SamplingSupported(req.Model)
}

// forcedToolChoiceSupported reports whether a request may force tool use.
// The API rejects a forced choice while thinking is enabled, and on models
// that do not accept one at all.
func forcedToolChoiceSupported(req *llm.ChatRequest) bool {
	thinking, _ := thinkingConfig(req.Thinking)
	return thinking == nil && claudemodel.ForcedToolChoiceSupported(req.Model)
}

// thinkingConfig returns the thinking and output settings for a request, or
// nil settings when the request runs without thinking. An explicit budget
// asks for a fixed budget, which models that predate adaptive thinking need;
// otherwise the model thinks adaptively at the requested effort, and effort
// none leaves thinking out.
func thinkingConfig(thinking *llm.ThinkingRequest) (*thinkingRequest, *outputConfig) {
	if thinking == nil || !thinking.Enabled {
		return nil, nil
	}
	if thinking.BudgetTokens != nil && *thinking.BudgetTokens > 0 {
		return &thinkingRequest{Type: thinkingTypeEnabled, BudgetToken: *thinking.BudgetTokens}, nil
	}
	if thinking.Effort == llm.ThinkingEffortNone {
		return nil, nil
	}
	return &thinkingRequest{Type: thinkingTypeAdaptive}, &outputConfig{Effort: string(adaptiveEffort(thinking.Effort))}
}

// adaptiveEffort returns the effort level sent with adaptive thinking: the
// requested level, or low for levels below the lowest the API accepts. An
// unset effort is medium.
func adaptiveEffort(effort llm.ThinkingEffort) llm.ThinkingEffort {
	switch effort {
	case llm.ThinkingEffortNone, llm.ThinkingEffortMinimal:
		return llm.ThinkingEffortLow
	case llm.ThinkingEffortLow, llm.ThinkingEffortMedium, llm.ThinkingEffortHigh,
		llm.ThinkingEffortXHigh, llm.ThinkingEffortMax:
		return effort
	default:
		return llm.ThinkingEffortMedium
	}
}

func (p *Provider) doRequest(ctx context.Context, body []byte) (io.ReadCloser, error) {
	return p.httpClient.Do(ctx, p.config.BaseURL+defaultMessagesPath, body, p.authHeaders())
}

func (p *Provider) authHeaders() map[string]string {
	headers := map[string]string{"anthropic-version": anthropicAPIVersion}
	if p.config.APIKey != "" {
		headers["x-api-key"] = p.config.APIKey
	}
	return headers
}

func (p *Provider) streamResponse(ctx context.Context, body io.ReadCloser, events chan<- llm.StreamEvent) {
	defer close(events)
	defer func() { _ = body.Close() }()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	// message_start carries the input counts and message_delta the
	// cumulative output, so each event's usage is merged into what the
	// stream has seen.
	var usage *apiUsage
	var stopReason string
	var stopDetail *stopDetails
	done := func(err error) llm.StreamEvent {
		event := llm.StreamEvent{Done: true, Error: err}
		if usage != nil {
			total := usage.llm()
			event.Usage = &total
		}
		if err != nil {
			return event
		}
		event.FinishReason = stopReason
		if stopReason == stopReasonRefusal {
			event.Error = llm.WrapError(providerName, fmt.Errorf("the model declined the request: %s", stopDetail.describe()))
		}
		return event
	}

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			events <- done(ctx.Err())
			return
		default:
		}

		line := scanner.Text()
		if line == "" {
			continue
		}

		// Anthropic uses event/data format
		data, ok := llm.ParseSSEDataLine(line)
		if !ok {
			continue
		}

		var event streamEvent
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			continue
		}

		switch event.Type {
		case "content_block_delta":
			if event.Delta != nil && event.Delta.Type == "text_delta" {
				events <- llm.StreamEvent{Delta: event.Delta.Text}
			}

		case "message_delta":
			if event.Delta != nil {
				if event.Delta.StopReason != "" {
					stopReason = event.Delta.StopReason
				}
				if event.Delta.StopDetails != nil {
					stopDetail = event.Delta.StopDetails
				}
			}
			if event.Usage != nil {
				usage = usage.merge(*event.Usage)
			}

		case "message_start":
			if event.Message != nil && event.Message.Usage != nil {
				usage = usage.merge(*event.Message.Usage)
			}

		case "message_stop":
			events <- done(nil)
			return

		case "error":
			errMsg := "unknown streaming error"
			status := 0
			if event.Error != nil {
				errMsg = event.Error.Message
				status = streamErrorStatus(event.Error.Type)
			}
			events <- done(llm.NewAPIError(providerName, status, errMsg))
			return
		}
	}

	if err := scanner.Err(); err != nil {
		events <- done(llm.WrapError(providerName, err))
		return
	}

	// A stop reason means the message is complete even without
	// message_stop; without one, the stream closed early.
	if stopReason == "" {
		events <- done(llm.WrapError(providerName, llm.ErrStreamClosed))
		return
	}
	events <- done(nil)
}

// streamErrorStatus returns the HTTP status the API uses for an error type,
// so an error event sent after the 200 status is classified like a failed
// response. It returns 0 for a type it does not know.
func streamErrorStatus(errType string) int {
	switch errType {
	case "invalid_request_error":
		return http.StatusBadRequest
	case "authentication_error":
		return http.StatusUnauthorized
	case "billing_error":
		return http.StatusPaymentRequired
	case "permission_error":
		return http.StatusForbidden
	case "not_found_error":
		return http.StatusNotFound
	case "conflict_error":
		return http.StatusConflict
	case "request_too_large":
		return http.StatusRequestEntityTooLarge
	case "rate_limit_error":
		return http.StatusTooManyRequests
	case "api_error":
		return http.StatusInternalServerError
	case "timeout_error":
		return http.StatusGatewayTimeout
	case "overloaded_error":
		return 529
	default:
		return 0
	}
}

// API request/response types

type message struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // string or []contentBlock
}

// Tool calling types
type tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"input_schema"`
}

type messagesRequest struct {
	Model         string           `json:"model"`
	Messages      []message        `json:"messages"`
	System        any              `json:"system,omitempty"` // string or []contentBlock
	MaxTokens     int              `json:"max_tokens"`
	Temperature   *float64         `json:"temperature,omitempty"`
	TopP          *float64         `json:"top_p,omitempty"`
	StopSequences []string         `json:"stop_sequences,omitempty"`
	Stream        bool             `json:"stream,omitempty"`
	Thinking      *thinkingRequest `json:"thinking,omitempty"`
	OutputConfig  *outputConfig    `json:"output_config,omitempty"`
	Tools         []any            `json:"tools,omitempty"`
	ToolChoice    any              `json:"tool_choice,omitempty"` // "auto", "any", or {"type": "tool", "name": "..."}
}

// cacheControl marks the block that ends a prefix to cache.
type cacheControl struct {
	Type string `json:"type"`
}

// thinkingRequest represents Anthropic's extended thinking configuration.
type thinkingRequest struct {
	Type        string `json:"type"`
	BudgetToken int    `json:"budget_tokens,omitempty"`
}

// outputConfig carries the effort level for adaptive thinking.
type outputConfig struct {
	Effort string `json:"effort"`
}

type contentBlock struct {
	Type  string                     `json:"type"`
	Text  string                     `json:"text,omitempty"`
	ID    string                     `json:"id,omitempty"`    // For tool_use blocks
	Name  string                     `json:"name,omitempty"`  // For tool_use blocks
	Input map[string]json.RawMessage `json:"input,omitempty"` // For tool_use blocks
}

type messagesResponse struct {
	ID           string         `json:"id"`
	Type         string         `json:"type"`
	Role         string         `json:"role"`
	Content      []contentBlock `json:"content"`
	Model        string         `json:"model"`
	StopReason   string         `json:"stop_reason"`
	StopDetails  *stopDetails   `json:"stop_details,omitempty"`
	StopSequence string         `json:"stop_sequence,omitempty"`
	Usage        apiUsage       `json:"usage"`
}

// apiUsage is the usage object of the Messages API, whose input_tokens leave
// out the tokens read from and written to the prompt cache.
type apiUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

// llm returns the usage as llm.Usage, whose prompt counts the cached tokens
// too.
func (u apiUsage) llm() llm.Usage {
	prompt := u.InputTokens + u.CacheCreationInputTokens + u.CacheReadInputTokens
	return llm.Usage{
		PromptTokens:           prompt,
		CompletionTokens:       u.OutputTokens,
		TotalTokens:            prompt + u.OutputTokens,
		CachedPromptTokens:     u.CacheReadInputTokens,
		CacheWritePromptTokens: u.CacheCreationInputTokens,
	}
}

// merge folds a stream event's usage into what the stream has seen. Each
// event reports counts so far, so the larger of each count stands.
func (u *apiUsage) merge(event apiUsage) *apiUsage {
	merged := event
	if u != nil {
		merged.InputTokens = max(u.InputTokens, event.InputTokens)
		merged.OutputTokens = max(u.OutputTokens, event.OutputTokens)
		merged.CacheCreationInputTokens = max(u.CacheCreationInputTokens, event.CacheCreationInputTokens)
		merged.CacheReadInputTokens = max(u.CacheReadInputTokens, event.CacheReadInputTokens)
	}
	return &merged
}

type streamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index,omitempty"`
	Message *struct {
		ID    string    `json:"id"`
		Type  string    `json:"type"`
		Role  string    `json:"role"`
		Usage *apiUsage `json:"usage,omitempty"`
	} `json:"message,omitempty"`
	Delta *struct {
		Type        string       `json:"type"`
		Text        string       `json:"text,omitempty"`
		StopReason  string       `json:"stop_reason,omitempty"`
		StopDetails *stopDetails `json:"stop_details,omitempty"`
	} `json:"delta,omitempty"`
	Usage *apiUsage `json:"usage,omitempty"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}
