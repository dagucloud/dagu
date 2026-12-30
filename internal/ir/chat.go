// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package ir

// NodeChat is the state of a chat step between its turns (RFC 040). A
// waiting chat step whose chat has not ended waits for a person's message.
type NodeChat struct {
	// Message is the person's message that the next turn answers.
	Message *ChatMessage `json:"message,omitempty"`
	// Reply is the last reply, which stays the result of the chat until a later
	// turn succeeds, or nil when there is none, as before the first reply or
	// since a push-back. A waiting step without a NodeChat, or whose chat has
	// ended, holds the last reply itself.
	Reply *ChatReply `json:"reply,omitempty"`
	// EndedAt, EndedBy, and EndedByID record when and by whom the chat was
	// ended.
	EndedAt   string `json:"endedAt,omitempty"`
	EndedBy   string `json:"endedBy,omitempty"`
	EndedByID string `json:"endedById,omitempty"`
}

// ChatReply names the logs of a reply of a chat step. Its outputs stay those of
// the step.
type ChatReply struct {
	Stdout string `json:"stdout,omitempty"`
	Stderr string `json:"stderr,omitempty"`
}

// ChatMessage is a person's message to a chat step.
type ChatMessage struct {
	// ID tells the message from every other one, also from one with the same
	// content. A turn that runs again answers the message with the same ID.
	ID      string `json:"id,omitempty"`
	Content string `json:"content"`
	// By and ByID identify the person who sent the message.
	By   string `json:"by,omitempty"`
	ByID string `json:"byId,omitempty"`
	// At is when the message was sent, in RFC 3339.
	At string `json:"at,omitempty"`
}

// AwaitsMessage reports whether the chat goes on only with the next message of
// the person: it has no message left to answer and has not ended. A step has no
// NodeChat before its first turn, which needs no message.
func (c *NodeChat) AwaitsMessage() bool {
	return c != nil && c.Message == nil && !c.Ended()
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
	if c.Reply != nil {
		reply := *c.Reply
		clone.Reply = &reply
	}
	return &clone
}

// Ended reports whether a person ended the chat.
func (c *NodeChat) Ended() bool {
	return c != nil && c.EndedAt != ""
}

// PendingMessage returns the message that the next turn answers, or nil.
func (c *NodeChat) PendingMessage() *ChatMessage {
	if c == nil {
		return nil
	}
	return c.Message
}
