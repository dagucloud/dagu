// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agentcli

import (
	"io"
)

// Live is how harness.run shows what the agent of a CLI does while it works
// (Spec 067, "Live progress"). With Args, the CLI writes its events to
// stdout, one JSON object on each line, in place of the text of its reply.
type Live struct {
	// Args make the CLI write its events.
	Args []string
	// Format names the options with which a step itself chooses the form of
	// the stdout of the CLI, as Refusal names options.
	Format Refusal
	// Activities returns the reader of the events of one attempt. The reader
	// gets each line of stdout in order, without its line end, and returns
	// what the line tells of the agent.
	Activities func() func(line []byte) []Activity
	// Text copies stdout, the output of a CLI with Args, to w in the form
	// that the CLI writes without them. A line that is no event stays as it
	// is, so the output of a CLI that ignores Args does not change.
	Text func(stdout io.Reader, w io.Writer) error
}

// Applies reports whether an attempt with options gets Args. It is false for
// a nil l, and for an attempt that chooses the form of its stdout.
func (l *Live) Applies(options map[string]any) bool {
	return l != nil && !l.Format.In(options)
}

// Activity is one thing that the agent of a CLI said or did.
type Activity struct {
	Kind ActivityKind
	// Tool is the name of the tool of a call, and "" for a text.
	Tool string
	// Text is what the agent said, what a call does, such as its command, why
	// a call failed, or the notice.
	Text string
	// Nested tells that a subagent of the agent said or did it.
	Nested bool
}

// ActivityKind is the kind of an Activity.
type ActivityKind int

const (
	// ActivityMessage is a text of the agent.
	ActivityMessage ActivityKind = iota
	// ActivityCall is a call of a tool.
	ActivityCall
	// ActivityCallFailed is the failure of an earlier call.
	ActivityCallFailed
	// ActivityNotice is something that the CLI tells of its own work, such as
	// a model request that it sends again.
	ActivityNotice
	// ActivityReply is the reply, with which the agent ends. It can repeat the
	// last message.
	ActivityReply
)
