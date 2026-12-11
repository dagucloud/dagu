// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

// Package agentstep holds what the built-in steps that drive a model
// themselves, such as browser, computer, and chat, share: with-block
// validation helpers, the respond tool, and lock upkeep.
package agentstep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/dirlock"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/google/jsonschema-go/jsonschema"
)

var (
	// IdentifierPattern matches variable and ask.as names.
	IdentifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// FileNamePattern matches profile names.
	FileNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// ScreenshotNamePattern matches screenshot names: a letter or digit of any
	// script, then letters, marks, digits, '.', '_', or '-'.
	ScreenshotNamePattern = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{M}\p{N}._-]*$`)
	// variableReferencePattern finds %name% references.
	variableReferencePattern = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)
)

// VariableReferences returns the names a text references as %name%.
func VariableReferences(text string) []string {
	matches := variableReferencePattern.FindAllStringSubmatch(text, -1)
	names := make([]string, 0, len(matches))
	for _, match := range matches {
		names = append(names, match[1])
	}
	return names
}

// SubstituteVariables replaces %name% references with their values. Unknown
// names stay as written.
func SubstituteVariables(text string, values map[string]string) string {
	return variableReferencePattern.ReplaceAllStringFunc(text, func(match string) string {
		if value, ok := values[match[1:len(match)-1]]; ok {
			return value
		}
		return match
	})
}

// ValidateDuration checks a literal duration field. Values holding a
// reference resolve at run time and are not checked.
func ValidateDuration(field, value string) error {
	if value == "" || strings.Contains(value, "$") {
		return nil
	}
	if d, err := time.ParseDuration(value); err != nil || d <= 0 {
		return fmt.Errorf("%s %q must be a positive duration such as 30s", field, value)
	}
	return nil
}

// The schema library requires every node to be a distinct value, so shared
// shapes are built by functions.

// NoExtraProperties is the additionalProperties schema of a closed object.
func NoExtraProperties() *jsonschema.Schema {
	return &jsonschema.Schema{Not: &jsonschema.Schema{}}
}

// StringSchema accepts any string.
func StringSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string"}
}

// NonEmptyString accepts a string of at least one character.
func NonEmptyString() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", MinLength: new(1)}
}

// The respond tool is how a model returns a structured answer.
const (
	RespondToolName        = "respond"
	RespondToolDescription = "Return the answer as arguments that match the parameter schema exactly."
	// ToolChoiceRequired asks the model to call one of the offered tools.
	ToolChoiceRequired = "required"
)

// schemaKeysToStrip are schema annotations some providers reject in tool
// parameters.
var schemaKeysToStrip = []string{"$schema", "$id"}

// ToolParameters returns a response schema as respond tool parameters.
func ToolParameters(schema map[string]any) map[string]any {
	parameters := maps.Clone(schema)
	for _, key := range schemaKeysToStrip {
		delete(parameters, key)
	}
	return parameters
}

// thinkClose is the end of a reasoning block some models leave in the text
// before the JSON answer. A local template can emit only this tag.
const thinkClose = "</think>"

// thinkBlock matches one reasoning block, including a block that spans lines.
var thinkBlock = regexp.MustCompile(`(?is)<think>.*?</think>`)

// StructuredAnswer returns the JSON the model produced, preferring the
// respond tool call and falling back to JSON in the text content.
func StructuredAnswer(resp *llmpkg.ChatResponse) (json.RawMessage, error) {
	for _, call := range resp.ToolCalls {
		if call.Function.Name == RespondToolName && json.Valid([]byte(call.Function.Arguments)) {
			return json.RawMessage(call.Function.Arguments), nil
		}
	}
	if answer, ok := jsonAnswer(resp.Content); ok {
		return answer, nil
	}
	if answer, ok := jsonAnswer(withoutThink(resp.Content)); ok {
		return answer, nil
	}
	return nil, errors.New("model did not return structured output")
}

// jsonAnswer returns text when it is JSON, after one markdown fence is removed.
func jsonAnswer(content string) (json.RawMessage, bool) {
	text := strings.TrimSpace(content)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	if text != "" && json.Valid([]byte(text)) {
		return json.RawMessage(text), true
	}
	return nil, false
}

// withoutThink drops reasoning that precedes a JSON answer. A closed think
// block is removed. Text after a lone closing tag is kept, and cutting stops
// once that text is JSON, so a quoted tag inside the answer stays.
func withoutThink(content string) string {
	text := thinkBlock.ReplaceAllString(content, "")
	for {
		if _, ok := jsonAnswer(text); ok {
			return text
		}
		end := strings.Index(strings.ToLower(text), thinkClose)
		if end < 0 {
			return text
		}
		text = text[end+len(thinkClose):]
	}
}

const (
	correctionFormat = "Your answer could not be used: %v. Call the respond tool again with arguments that match its parameter schema."
	emptyAnswer      = "(no answer)"
)

// Correction asks a model to answer again through the respond tool after
// an answer that could not be used for reason.
func Correction(reason error) string {
	return fmt.Sprintf(correctionFormat, reason)
}

// AppendCorrection adds the rejected answer and a correction for reason to
// req, as plain messages. The messages go on req's own copy, so a slice
// that other requests share is never written.
func AppendCorrection(req *llmpkg.ChatRequest, rejected string, reason error) {
	req.Messages = append(slices.Clip(req.Messages),
		llmpkg.Message{Role: llmpkg.RoleAssistant, Content: rejected},
		llmpkg.Message{Role: llmpkg.RoleUser, Content: Correction(reason)},
	)
}

// RejectedAnswer returns what the model answered: the respond call's
// arguments, otherwise its text, whichever is first not blank. A blank
// answer becomes a placeholder, since providers reject an empty assistant
// message.
func RejectedAnswer(resp *llmpkg.ChatResponse) string {
	for _, call := range resp.ToolCalls {
		if call.Function.Name == RespondToolName && strings.TrimSpace(call.Function.Arguments) != "" {
			return call.Function.Arguments
		}
	}
	if strings.TrimSpace(resp.Content) != "" {
		return resp.Content
	}
	return emptyAnswer
}

// lockHeartbeatInterval keeps a held lock well inside dirlock's staleness
// threshold.
const lockHeartbeatInterval = 10 * time.Second

// KeepLockAlive refreshes a held lock until the returned function is called,
// so a long step does not lose it as stale.
func KeepLockAlive(ctx context.Context, lock dirlock.DirLock) context.CancelFunc {
	ctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		ticker := time.NewTicker(lockHeartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = lock.Heartbeat(ctx)
			}
		}
	}()
	return stop
}
