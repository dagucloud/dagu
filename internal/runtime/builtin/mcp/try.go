// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// ToolCall is one tools/call that a person makes through a connection,
// outside any run (Spec 107 §REST API, Try it).
type ToolCall struct {
	// Source hands out the connection's tokens.
	Source broker.Source
	// Connection is the connection the call goes through.
	Connection *connection.Connection
	// Server names the connection's service whose MCP server to call, or
	// is empty for an mcp connection.
	Server string
	// Tool is as an mcp.call step's with.tool.
	Tool string
	// Arguments is a JSON object, as an mcp.call step's with.arguments,
	// sent as written; nil sends none.
	Arguments json.RawMessage
	// Answer receives each confirmation request of the server, with the
	// call's tokens redacted, and returns the person's answer.
	Answer mcpclient.Answer
	// MaxResponseBytes bounds the bytes that the call reads from the
	// server's responses, its initialize response included. A call past it
	// fails with kind too_large. Zero sets no bound.
	MaxResponseBytes int64
	// Static, set for a static mcp connection, opens the call's access to
	// its server in place of a token from Source. It fails, and the call
	// sends nothing, while the connection is not connected. The stored
	// values are removed from each form that reaches Answer and from the
	// output.
	Static func(context.Context) (StaticAccess, error)
	// MaxFormBytes bounds a static connection's form as JSON, as the
	// server sent it. A larger one is cancelled without reaching Answer.
	// Zero sets no bound.
	MaxFormBytes int
}

// Run makes the call as an mcp.call step with connection and server makes
// it, and returns what such a step writes to its output: the tool's result,
// or an object whose error names its kind. Tokens are redacted from it.
// Run returns once the output is ready, without waiting for the session to
// close, and closed is closed once the session has closed.
func (t ToolCall) Run(ctx context.Context) (output json.RawMessage, closed <-chan struct{}) {
	var out bytes.Buffer
	done := make(chan struct{})
	c := &caller{
		stdout: &out,
		stderr: io.Discard,
		cfg: config{
			Connection: t.Connection.Name,
			Server:     t.Server,
			Tool:       t.Tool,
		},
		arguments:        t.Arguments,
		conns:            oneConnection{Source: t.Source, conn: t.Connection},
		answer:           t.Answer,
		maxResponseBytes: t.MaxResponseBytes,
		closed:           done,
		static:           t.Static,
		maxForm:          t.MaxFormBytes,
	}
	_ = c.Run(ctx)
	return out.Bytes(), done
}

// oneConnection hands out one connection, whatever the name asked for.
type oneConnection struct {
	broker.Source
	conn *connection.Connection
}

func (o oneConnection) Connection(context.Context, string) (*connection.Connection, error) {
	return o.conn, nil
}
