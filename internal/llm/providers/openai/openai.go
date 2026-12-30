// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package openai provides an LLM provider implementation for OpenAI's API.
package openai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/llm/providers/chatcontent"
	"github.com/dagucloud/dagu/v2/internal/llm/providers/chatusage"
)

const (
	providerName        = "openai"
	defaultChatEndpoint = "/chat/completions"
	streamDoneMarker    = "[DONE]"
)

func init() {
	llm.RegisterProvider(llm.ProviderOpenAI, New)
	llm.RegisterProvider(llm.ProviderOpenCode, New)
}

// Provider implements the llm.Provider interface for OpenAI.
var _ llm.Provider = (*Provider)(nil)

type Provider struct {
	config     llm.Config
	httpClient *llm.HTTPClient
}

// New creates a new OpenAI provider.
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

	var resp chatCompletionResponse
	if err := json.NewDecoder(respBody).Decode(&resp); err != nil {
		return nil, llm.WrapError(providerName, fmt.Errorf("failed to decode response: %w", err))
	}

	if len(resp.Choices) == 0 {
		return nil, llm.WrapError(providerName, fmt.Errorf("no choices in response"))
	}

	choice := resp.Choices[0]
	if choice.Message.Content == "" && choice.Message.Refusal != "" {
		// The call is billed even though its answer cannot be used.
		llm.RecordUsage(ctx, llm.UsageRecord{Provider: providerName, Model: req.Model, Usage: resp.Usage.LLM()})
		return nil, declined(choice.Message.Refusal)
	}
	// Some providers (e.g. Moonshot/KIMI) return reasoning in "reasoning" rather than
	// "reasoning_content". Prefer "reasoning_content" if both are present.
	reasoningContent := choice.Message.ReasoningContent
	if reasoningContent == "" {
		reasoningContent = choice.Message.Reasoning
	}
	result := &llm.ChatResponse{
		Content:          choice.Message.Content,
		ReasoningContent: reasoningContent,
		FinishReason:     choice.FinishReason,
		Usage:            resp.Usage.LLM(),
	}

	// Extract tool calls if present
	if len(choice.Message.ToolCalls) > 0 {
		result.ToolCalls = make([]llm.ToolCall, len(choice.Message.ToolCalls))
		for i, tc := range choice.Message.ToolCalls {
			result.ToolCalls[i] = llm.ToolCall{
				ID:   tc.ID,
				Type: tc.Type,
				Function: llm.ToolCallFunction{
					Name:      tc.Function.Name,
					Arguments: tc.Function.Arguments,
				},
			}
		}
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
	messages := make([]message, len(req.Messages))
	for i, m := range req.Messages {
		messages[i] = message{
			Role:             string(m.Role),
			Content:          chatcontent.Content(m.Content, m.Images),
			ReasoningContent: m.ReasoningContent,
		}
		if m.Name != "" {
			messages[i].Name = m.Name
		}
		if m.ToolCallID != "" {
			messages[i].ToolCallID = m.ToolCallID
		}
		// Convert tool calls if present (for assistant messages with tool calls)
		if len(m.ToolCalls) > 0 {
			messages[i].ToolCalls = make([]toolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				messages[i].ToolCalls[j] = toolCall{
					ID:   tc.ID,
					Type: tc.Type,
					Function: toolCallFunction{
						Name:      tc.Function.Name,
						Arguments: tc.Function.Arguments,
					},
				}
			}
		}
	}

	chatReq := chatCompletionRequest{
		Model:    req.Model,
		Messages: messages,
		Stream:   stream,
	}

	if samplingSupported(req) {
		chatReq.Temperature = req.Temperature
		chatReq.TopP = req.TopP
	}
	if req.MaxTokens != nil {
		if usesMaxCompletionTokens(req.Model) {
			chatReq.MaxCompletionTokens = req.MaxTokens
		} else {
			chatReq.MaxTokens = req.MaxTokens
		}
	}
	if len(req.Stop) > 0 {
		chatReq.Stop = req.Stop
	}

	// Add tools if provided
	if len(req.Tools) > 0 {
		chatReq.Tools = make([]tool, len(req.Tools))
		for i, t := range req.Tools {
			chatReq.Tools[i] = tool{
				Type: t.Type,
				Function: toolFunction{
					Name:        t.Function.Name,
					Description: t.Function.Description,
					Parameters:  t.Function.Parameters,
				},
			}
		}
	}

	// Add tool choice if specified
	if req.ToolChoice != "" {
		chatReq.ToolChoice = req.ToolChoice
	}

	// Add reasoning configuration if enabled
	if req.Thinking != nil && req.Thinking.Enabled {
		chatReq.ReasoningEffort = string(reasoningEffort(req.Thinking.Effort))

		// Thinking requests always use max_completion_tokens instead of max_tokens
		if req.MaxTokens != nil {
			chatReq.MaxCompletionTokens = req.MaxTokens
			chatReq.MaxTokens = nil
		}
	}

	// Include usage in stream for final event
	if stream {
		chatReq.StreamOptions = &streamOptions{IncludeUsage: true}
	}

	return json.Marshal(chatReq)
}

// reasoningEffort returns the reasoning effort to send: the requested level,
// or xhigh for max, which the API lacks. An unset effort is medium.
func reasoningEffort(effort llm.ThinkingEffort) llm.ThinkingEffort {
	switch effort {
	case llm.ThinkingEffortNone, llm.ThinkingEffortMinimal, llm.ThinkingEffortLow,
		llm.ThinkingEffortMedium, llm.ThinkingEffortHigh, llm.ThinkingEffortXHigh:
		return effort
	case llm.ThinkingEffortMax:
		return llm.ThinkingEffortXHigh
	default:
		return llm.ThinkingEffortMedium
	}
}

func (p *Provider) doRequest(ctx context.Context, body []byte) (io.ReadCloser, error) {
	return p.httpClient.Do(ctx, p.config.BaseURL+defaultChatEndpoint, body, p.authHeaders())
}

func (p *Provider) authHeaders() map[string]string {
	if p.config.APIKey == "" {
		return nil
	}
	return map[string]string{
		"Authorization": "Bearer " + p.config.APIKey,
	}
}

func (p *Provider) streamResponse(ctx context.Context, body io.ReadCloser, events chan<- llm.StreamEvent) {
	defer close(events)
	defer func() { _ = body.Close() }()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var usage *llm.Usage
	var finishReason string
	// A stream that sends only refusal text ends with that refusal as its
	// error.
	var refusal strings.Builder
	answered := false
	end := func() llm.StreamEvent {
		if !answered && refusal.Len() > 0 {
			return llm.StreamEvent{Error: declined(refusal.String()), Done: true, Usage: usage, FinishReason: finishReason}
		}
		return llm.StreamEvent{Done: true, Usage: usage, FinishReason: finishReason}
	}

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			events <- llm.StreamEvent{Error: ctx.Err(), Done: true}
			return
		default:
		}

		line := scanner.Text()
		if line == "" {
			continue
		}

		data, ok := llm.ParseSSEDataLine(line)
		if !ok {
			continue
		}
		if data == streamDoneMarker {
			events <- end()
			return
		}

		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}

		// A failure after the status was sent arrives as an error chunk
		// that ends the stream.
		if err := llm.StreamError(providerName, chunk.Error); err != nil {
			events <- llm.StreamEvent{Error: err, Done: true}
			return
		}

		// Capture usage if present
		if chunk.Usage != nil {
			chunkUsage := chunk.Usage.LLM()
			usage = &chunkUsage
		}

		if len(chunk.Choices) > 0 {
			if chunk.Choices[0].FinishReason != "" {
				finishReason = chunk.Choices[0].FinishReason
			}
			if delta := chunk.Choices[0].Delta; delta.Content != "" {
				answered = true
				events <- llm.StreamEvent{Delta: delta.Content}
			} else {
				refusal.WriteString(delta.Refusal)
			}
		}
	}

	if err := scanner.Err(); err != nil {
		events <- llm.StreamEvent{Error: llm.WrapError(providerName, err), Done: true}
		return
	}

	if finishReason == "" {
		events <- llm.StreamEvent{Error: llm.WrapError(providerName, llm.ErrStreamClosed), Done: true, Usage: usage}
		return
	}

	events <- end()
}

// declined is the error for a request the model refused to answer.
func declined(refusal string) error {
	return fmt.Errorf("%s: the model declined the request: %s", providerName, refusal)
}

// API request/response types

type message struct {
	Role             string     `json:"role"`
	Content          any        `json:"content"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	Name             string     `json:"name,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
	ToolCalls        []toolCall `json:"tool_calls,omitempty"`
}

// Tool calling types
type tool struct {
	Type     string       `json:"type"`
	Function toolFunction `json:"function"`
}

type toolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type toolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function toolCallFunction `json:"function"`
}

type toolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type streamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type chatCompletionRequest struct {
	Model               string         `json:"model"`
	Messages            []message      `json:"messages"`
	Temperature         *float64       `json:"temperature,omitempty"`
	MaxTokens           *int           `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int           `json:"max_completion_tokens,omitempty"`
	TopP                *float64       `json:"top_p,omitempty"`
	Stop                []string       `json:"stop,omitempty"`
	Stream              bool           `json:"stream,omitempty"`
	StreamOptions       *streamOptions `json:"stream_options,omitempty"`
	ReasoningEffort     string         `json:"reasoning_effort,omitempty"`
	Tools               []tool         `json:"tools,omitempty"`
	ToolChoice          any            `json:"tool_choice,omitempty"` // "auto", "required", "none", or object
}

type chatCompletionResponse struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	Model   string `json:"model"`
	Choices []struct {
		Index        int             `json:"index"`
		Message      responseMessage `json:"message"`
		FinishReason string          `json:"finish_reason"`
	} `json:"choices"`
	Usage chatusage.Usage `json:"usage"`
}

type responseMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
	Refusal string `json:"refusal,omitempty"`
	// Reasoning is the field name used by some providers (e.g. Moonshot/KIMI via OpenCode)
	// in their response. We capture it and echo it back as reasoning_content on the next turn.
	Reasoning        string     `json:"reasoning,omitempty"`
	ReasoningContent string     `json:"reasoning_content,omitempty"`
	ToolCalls        []toolCall `json:"tool_calls,omitempty"`
	ToolCallID       string     `json:"tool_call_id,omitempty"`
}

type streamChunk struct {
	Error   json.RawMessage `json:"error,omitempty"`
	ID      string          `json:"id"`
	Object  string          `json:"object"`
	Created int64           `json:"created"`
	Model   string          `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role    string `json:"role,omitempty"`
			Content string `json:"content,omitempty"`
			Refusal string `json:"refusal,omitempty"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason,omitempty"`
	} `json:"choices"`
	Usage *chatusage.Usage `json:"usage,omitempty"`
}

// gpt5BaseReasoningPattern matches the original GPT-5 reasoning models
// (gpt-5, gpt-5-mini, gpt-5-nano, with optional YYYY-MM-DD snapshot suffix)
// that always run with reasoning enabled and reject temperature/top_p.
// GPT-5.1 through GPT-5.4 and gpt-5-chat-latest accept sampling parameters
// when thinking is disabled.
var gpt5BaseReasoningPattern = regexp.MustCompile(`^gpt-5(?:-(?:mini|nano))?(?:-\d{4}-\d{2}-\d{2})?$`)

// gpt55ReasoningPattern matches the GPT-5.5, GPT-5.6 and GPT-6 models, with
// optional YYYY-MM-DD snapshot suffix, that reject temperature/top_p at their
// default reasoning effort.
var gpt55ReasoningPattern = regexp.MustCompile(`^gpt-(?:5\.5|5\.6(?:-(?:sol|terra|luna))?|6-(?:astra|sol|luna)|6\.1-(?:sol|terra)|6\.2-(?:astra|sol)|6\.3-astra)(?:-\d{4}-\d{2}-\d{2})?$`)

// samplingSupported reports whether a request may include custom temperature
// and top_p parameters. Requests with thinking enabled, OpenAI's o-series,
// base GPT-5 reasoning models (gpt-5, gpt-5-mini, gpt-5-nano), and the models
// of gpt55ReasoningPattern reject custom sampling parameters on chat
// completions.
func samplingSupported(req *llm.ChatRequest) bool {
	if req.Thinking != nil && req.Thinking.Enabled {
		return false
	}
	return !reasoningModelPattern.MatchString(req.Model) &&
		!gpt5BaseReasoningPattern.MatchString(req.Model) &&
		!gpt55ReasoningPattern.MatchString(req.Model)
}

// usesMaxCompletionTokens reports whether the model rejects max_tokens on
// chat completions and needs max_completion_tokens: the o-series and GPT-5
// or later. Other IDs, such as custom deployments, keep max_tokens.
func usesMaxCompletionTokens(model string) bool {
	if reasoningModelPattern.MatchString(model) {
		return true
	}
	match := gptVersionPattern.FindStringSubmatch(model)
	if match == nil {
		return false
	}
	major, _ := strconv.Atoi(match[1])
	return major >= 5
}
