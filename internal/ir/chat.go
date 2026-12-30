// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// NodeChat is the state of a chat step between its turns (RFC 040). A
// waiting chat step whose chat has not ended waits for a person's message.
type NodeChat struct {
	// Message is the person's message that the next turn answers.
	Message *ChatMessage `json:"message,omitempty"`
	// EndedAt, EndedBy, and EndedByID record when and by whom the chat was
	// ended.
	EndedAt   string `json:"endedAt,omitempty"`
	EndedBy   string `json:"endedBy,omitempty"`
	EndedByID string `json:"endedById,omitempty"`
	// Unreplied tells that the chat waits after a failed turn without a reply
	// that a person could end it with: none came yet, or none since a push-back.
	Unreplied bool `json:"unreplied,omitempty"`
	// ReplyStdout is the stdout log of the last reply once a message followed
	// it. A chat that ends after a failed turn has it as its result.
	ReplyStdout string `json:"replyStdout,omitempty"`
}

// ChatMessage is a person's message to a chat step.
type ChatMessage struct {
	Content string `json:"content"`
	// By and ByID identify the person who sent the message.
	By   string `json:"by,omitempty"`
	ByID string `json:"byId,omitempty"`
	// At is when the message was sent, in RFC 3339.
	At string `json:"at,omitempty"`
}

// Clone returns a copy of c.
func (c *NodeChat) Clone() *NodeChat {
	if c == nil {
		return nil
	}
	clone := *c
	if c.Message != nil {
		message := *c.Message
		clone.Message = &message
	}
	return &clone
}

// Ended reports whether a person ended the chat.
func (c *NodeChat) Ended() bool {
	return c != nil && c.EndedAt != ""
}

// IsUnreplied reports whether the chat has no reply to end with.
func (c *NodeChat) IsUnreplied() bool {
	return c != nil && c.Unreplied
}

// PendingMessage returns the message that the next turn answers, or nil.
func (c *NodeChat) PendingMessage() *ChatMessage {
	if c == nil {
		return nil
	}
	return c.Message
}
