// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"github.com/a2aproject/a2a-go/v2/a2a"
)

const maxIDLength = 256

// invalid returns an InvalidParamsError with a client-safe reason.
func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", a2a.ErrInvalidParams, fmt.Sprintf(format, args...))
}

// parseMessage checks a message and returns the run's params as compact JSON.
func parseMessage(msg *a2a.Message, textParam string) (string, error) {
	if msg == nil {
		return "", invalid("message is required")
	}
	if msg.TaskID != "" {
		return "", fmt.Errorf("%w: tasks are single-turn, so a message cannot continue task %q", a2a.ErrUnsupportedOperation, msg.TaskID)
	}
	if msg.ID == "" || utf8.RuneCountInString(msg.ID) > maxIDLength {
		return "", invalid("messageId is required and at most %d characters", maxIDLength)
	}
	if utf8.RuneCountInString(msg.ContextID) > maxIDLength {
		return "", invalid("contextId is at most %d characters", maxIDLength)
	}
	if msg.Role != a2a.MessageRoleUser {
		return "", invalid("role must be ROLE_USER")
	}
	if len(msg.Parts) != 1 || msg.Parts[0] == nil {
		return "", invalid("message must have exactly one part")
	}
	switch content := msg.Parts[0].Content.(type) {
	case a2a.Data:
		object, ok := content.Value.(map[string]any)
		if !ok {
			return "", invalid("a data part must be a JSON object")
		}
		return encode(object)
	case a2a.Text:
		if textParam == "" {
			return "", invalid("this agent accepts a data part only")
		}
		return encode(map[string]any{textParam: string(content)})
	default:
		return "", invalid("part must be a data part or a text part")
	}
}

func encode(object map[string]any) (string, error) {
	encoded, err := json.Marshal(object)
	if err != nil {
		return "", invalid("params cannot be encoded as JSON")
	}
	return string(encoded), nil
}
