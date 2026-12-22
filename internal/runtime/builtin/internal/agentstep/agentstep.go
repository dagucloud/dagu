// Copyright The Dagu Authors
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
	"unicode"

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

// thinkClosePattern matches one closing think tag. FindStringIndex reports
// byte offsets of the original text, so the cut stays aligned when a
// character's lowercase form has a different length.
var thinkClosePattern = regexp.MustCompile(`(?i)</think>`)

// StructuredAnswer returns the JSON the model produced, preferring the
// respond tool call and falling back to JSON in the text content.
func StructuredAnswer(resp *llmpkg.ChatResponse) (json.RawMessage, error) {
	for _, call := range resp.ToolCalls {
		if call.Function.Name == RespondToolName && json.Valid([]byte(call.Function.Arguments)) {
			return json.RawMessage(call.Function.Arguments), nil
		}
	}
	if answer, ok := JSONAnswer(resp.Content); ok {
		return answer, nil
	}
	return nil, errors.New("model did not return structured output")
}

// JSONAnswer returns the JSON value that content holds and nothing else but
// one markdown fence or a think block around it.
func JSONAnswer(content string) (json.RawMessage, bool) {
	if answer, ok := jsonAnswer(content); ok {
		return answer, true
	}
	return jsonAnswer(withoutThink(content))
}

// ResolveSchema prepares an output_schema to check answers.
func ResolveSchema(schema map[string]any) (*jsonschema.Resolved, error) {
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal output_schema: %w", err)
	}
	var parsed jsonschema.Schema
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse output_schema: %w", err)
	}
	resolved, err := parsed.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
	if err != nil {
		return nil, fmt.Errorf("failed to resolve output_schema: %w", err)
	}
	return resolved, nil
}

// jsonAnswer returns text when it is JSON, after one markdown fence is removed.
// The fence's json tag is matched whole and in any case, as models also
// write JSON.
func jsonAnswer(content string) (json.RawMessage, bool) {
	text := strings.TrimSpace(content)
	if rest, ok := strings.CutPrefix(text, "```"); ok {
		if tag, after, ok := cutFenceTag(rest); ok && strings.EqualFold(tag, "json") {
			rest = after
		}
		text = rest
	}
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	if text != "" && json.Valid([]byte(text)) {
		return json.RawMessage(text), true
	}
	return nil, false
}

// cutFenceTag splits the language tag, a run of letters and digits, off the
// text that follows an opening fence.
func cutFenceTag(text string) (tag, rest string, ok bool) {
	end := strings.IndexFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if end < 0 {
		end = len(text)
	}
	return text[:end], text[end:], end > 0
}

// withoutThink drops reasoning that precedes a JSON answer. While the
// remainder is not JSON, the prefix through the next closing think tag is
// cut. A closed block and a lone closing tag are both covered, and cutting
// stops once the remainder is JSON, so a quoted tag inside the answer stays.
func withoutThink(content string) string {
	text := content
	for {
		if _, ok := jsonAnswer(text); ok {
			return text
		}
		loc := thinkClosePattern.FindStringIndex(text)
		if loc == nil {
			return text
		}
		text = text[loc[1]:]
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
