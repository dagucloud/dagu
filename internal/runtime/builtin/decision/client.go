// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/masking"
	"github.com/dagucloud/dagu/v3/internal/llm"
)

// Connections are pooled across attempts; credentials remain request-scoped.
// The step context owns the request deadline, so the client sets no ceiling.
var sharedHTTPClient = llm.NewHTTPClient(llm.Config{DisableTimeouts: true})

// maxReasonRunes bounds the provider reason a step error carries.
const maxReasonRunes = 200

type client struct {
	maxResponseBytes int64
	http             *llm.HTTPClient
	provider         string
	endpoint         string
	apiKey           string
	// masker hides declared secrets in a provider error before it is bounded;
	// the step masks the final error again, which is harmless.
	masker *masking.Masker
}

type request struct {
	Model     string              `json:"model"`
	State     any                 `json:"state"`
	Questions map[string]question `json:"questions"`
}

// evaluate asks the decision endpoint for the answers to req. retry reports
// and bounds the retries of the request.
func (c *client) evaluate(ctx context.Context, req request, retry llm.RetryOptions) (map[string]any, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("encode decision request: %w", err)
	}
	data, err := llm.Retry(ctx, retry, func(ctx context.Context) ([]byte, error) {
		response, err := c.http.Do(ctx, c.endpoint, body, map[string]string{"Authorization": "Bearer " + c.apiKey})
		if err != nil {
			return nil, err
		}
		defer func() { _ = response.Close() }()

		data, err := io.ReadAll(io.LimitReader(response, c.maxResponseBytes+1))
		if err != nil {
			return nil, fmt.Errorf("read decision response: %w", err)
		}
		return data, nil
	})
	if err != nil {
		if apiErr, ok := errors.AsType[*llm.APIError](err); ok {
			if reason := c.failureReason(apiErr); reason != "" {
				return nil, fmt.Errorf("decision request failed (HTTP %d): %s", apiErr.StatusCode, reason)
			}
			return nil, fmt.Errorf("decision request failed (HTTP %d)", apiErr.StatusCode)
		}
		return nil, fmt.Errorf("decision request failed: %w", err)
	}
	if int64(len(data)) > c.maxResponseBytes {
		return nil, fmt.Errorf("decision response exceeded maximum size limit of %d bytes", c.maxResponseBytes)
	}
	var result map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return nil, fmt.Errorf("decision response must be a JSON object")
	}
	if decoder.Decode(new(any)) != io.EOF {
		return nil, fmt.Errorf("decision response must contain one JSON object")
	}
	// The call is billed whether or not its answer passes validation.
	llm.RecordUsage(ctx, llm.UsageRecord{Provider: c.provider, Model: req.Model, Usage: responseUsage(result)})
	if err := validateResponse(result, req.Questions); err != nil {
		return nil, err
	}
	return result, nil
}

// failureReason returns the provider's reason for a failed request as one
// line of at most maxReasonRunes, with declared secrets hidden. The reason
// may echo the request, which was sent unmasked; it is masked before
// whitespace is collapsed or the text is cut, so a secret containing
// whitespace or crossing the bound is still matched whole.
func (c *client) failureReason(apiErr *llm.APIError) string {
	reason := strings.Join(strings.Fields(c.masker.MaskString(apiErr.Reason())), " ")
	if runes := []rune(reason); len(runes) > maxReasonRunes {
		reason = string(runes[:maxReasonRunes]) + "..."
	}
	return reason
}

// responseUsage reads the tokens and the cost a decision response reports,
// leaving out what is missing or not a count.
func responseUsage(result map[string]any) llm.Usage {
	usage, _ := result["usage"].(map[string]any)
	count := func(field string) int {
		v, ok := number(usage[field])
		if !ok || v < 0 || v != float64(int64(v)) {
			return 0
		}
		return int(v)
	}
	reported := llm.Usage{PromptTokens: count("input_tokens"), CompletionTokens: count("output_tokens")}
	reported.TotalTokens = reported.PromptTokens + reported.CompletionTokens
	if cost, ok := number(usage["cost"]); ok && cost >= 0 {
		reported.Cost = &cost
	}
	return reported
}

func validateResponse(result map[string]any, questions map[string]question) error {
	model, ok := result["model"].(string)
	if !ok || model == "" {
		return fmt.Errorf("decision response: missing model")
	}
	usage, ok := result["usage"].(map[string]any)
	if !ok {
		return fmt.Errorf("decision response: missing usage")
	}
	// Token counts are provider accounting, not part of the decision, so a
	// response that omits them is still usable.
	for _, field := range []string{"input_tokens", "output_tokens"} {
		raw, present := usage[field]
		if !present {
			continue
		}
		v, ok := number(raw)
		if !ok || v < 0 || v != float64(int64(v)) {
			return fmt.Errorf("decision response: invalid usage.%s", field)
		}
	}
	answers, ok := result["answers"].(map[string]any)
	if !ok {
		return fmt.Errorf("decision response: missing answers")
	}
	for id, q := range questions {
		answer, ok := answers[id].(map[string]any)
		if !ok || answer["type"] != q.Type {
			return fmt.Errorf("decision response: missing or mismatched answer for %q", id)
		}
		if err := validateAnswer(answer, q); err != nil {
			return fmt.Errorf("decision response: answer %q: %w", id, err)
		}
	}
	return nil
}

func validateAnswer(answer map[string]any, q question) error {
	if q.Type == noulType {
		if !probability(answer["noul"]) {
			return fmt.Errorf("noul must be a probability")
		}
		return nil
	}
	if !probability(answer["confidence"]) {
		return fmt.Errorf("confidence must be a probability")
	}
	probabilities, ok := answer["probabilities"].(map[string]any)
	if !ok {
		return fmt.Errorf("missing probabilities")
	}
	var options []string
	if q.Type == choiceType {
		criteria, _ := q.Criteria.(map[string]any)
		choice, ok := answer["choice"].(string)
		if _, exists := criteria[choice]; !ok || !exists {
			return fmt.Errorf("choice must be a configured option")
		}
		for option := range criteria {
			options = append(options, option)
		}
	} else {
		criteria, _ := q.Criteria.([]any)
		score, ok := number(answer["score"])
		if !ok || score < 0 || score > float64(len(criteria)-1) {
			return fmt.Errorf("score must be within the configured scale")
		}
		legend, ok := answer["legend"].(map[string]any)
		if !ok || len(legend) != len(criteria) {
			return fmt.Errorf("legend must describe each configured level")
		}
		for i := range criteria {
			option := strconv.Itoa(i)
			if _, ok := legend[option].(string); !ok {
				return fmt.Errorf("legend must describe each configured level")
			}
			options = append(options, option)
		}
	}
	if len(probabilities) != len(options) {
		return fmt.Errorf("probabilities must cover the configured options")
	}
	for _, option := range options {
		if !probability(probabilities[option]) {
			return fmt.Errorf("probabilities must cover the configured options")
		}
	}
	return nil
}

func probability(v any) bool {
	n, ok := number(v)
	return ok && n >= 0 && n <= 1
}

func number(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	value, err := n.Float64()
	return value, err == nil && !math.IsInf(value, 0) && !math.IsNaN(value)
}
