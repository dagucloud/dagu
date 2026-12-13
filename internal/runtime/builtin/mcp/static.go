// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
)

// StaticAccess is one call's access to the server of a static mcp
// connection, with the credential stored when the call opened (Spec 095
// Static Credentials).
type StaticAccess interface {
	// Endpoint returns the server's URL, the only one Transport sends to.
	Endpoint() string
	// Transport returns the transport that adds the stored values to each
	// request.
	Transport() http.RoundTripper
	// Mask returns text with the stored values masked.
	Mask(text string) string
	// Schema returns a form's JSON schema with the stored values masked in
	// its free text, or fails when one is where masking would change it.
	Schema(schema json.RawMessage) (json.RawMessage, error)
	// Rejected reports that the server answered 401 to the values. It
	// fails with broker.ErrStaticReplaced once they were replaced.
	Rejected(ctx context.Context) error
}

// staticCall is what a static mcp connection adds to a call: its access,
// and whether the server sent a form that could not be shown safely.
type staticCall struct {
	name   string
	access StaticAccess
	unsafe atomic.Bool
}

// connectStatic opens the call's access to the server of its static
// connection, before any request is sent.
func (c *caller) connectStatic(ctx context.Context) (*staticCall, *callError) {
	name := c.cfg.Connection
	access, err := c.static(ctx)
	if err != nil {
		return nil, authError(name, err)
	}
	c.mask = access.Mask
	return &staticCall{name: name, access: access}, nil
}

// scrubbed returns answer, given each form with the stored values masked
// in its message and schema. A form whose schema holds a value where
// masking would change it is cancelled without reaching answer, and so is
// every form after it, since the call then ends with formError.
func (sc *staticCall) scrubbed(answer mcpclient.Answer) mcpclient.Answer {
	cancel := &sdk.ElicitResult{Action: "cancel"}
	return func(ctx context.Context, req *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		if sc.unsafe.Load() {
			return cancel, nil
		}
		params := *req.Params
		params.Message = sc.access.Mask(params.Message)
		params.URL = sc.access.Mask(params.URL)
		if params.RequestedSchema != nil {
			schema, err := json.Marshal(params.RequestedSchema)
			if err == nil {
				schema, err = sc.access.Schema(schema)
			}
			if err != nil {
				sc.unsafe.Store(true)
				return cancel, nil
			}
			params.RequestedSchema = schema
		}
		return answer(ctx, &sdk.ElicitRequest{Session: req.Session, Params: &params})
	}
}

// formError returns the fixed error of a call whose server sent a form
// that was cancelled unshown, or nil.
func (sc *staticCall) formError() *callError {
	if !sc.unsafe.Load() {
		return nil
	}
	return &callError{
		kind: kindConfirmationRequired,
		message: "the server asked to confirm the action with a form that holds a stored value of the connection " +
			"where removing it would change the form, so the form was cancelled without being shown",
		connection: sc.name,
	}
}

// rejected returns the error of a call whose server answered 401, which
// it reports, or nil for any other failure. A static credential is never
// retried.
func (sc *staticCall) rejected(ctx context.Context, obs *observingTransport) *callError {
	if obs.authStatus() != http.StatusUnauthorized {
		return nil
	}
	err := sc.access.Rejected(context.WithoutCancel(ctx))
	if errors.Is(err, broker.ErrStaticReplaced) {
		return &callError{
			kind:       kindAuth,
			message:    fmt.Sprintf("connection %q was rotated, removed, or replaced during the call; call the tool again", sc.name),
			connection: sc.name,
		}
	}
	msg := fmt.Sprintf("connection %q: the server rejected the credential (401); rotate the credentials", sc.name)
	if err != nil {
		msg += fmt.Sprintf(" (the status was not recorded: %v)", err)
	}
	return &callError{kind: kindAuth, message: msg, connection: sc.name, detail: detailReconnectRequired}
}

// maskOutput returns out, the JSON value that a call wrote, with mask
// applied to each of its strings, keys included. An output that is not
// JSON becomes a fixed error, so nothing unmasked leaves.
func maskOutput(out []byte, mask func(string) string) []byte {
	var buf bytes.Buffer
	err := rewriteJSON(&buf, out, func(text string, _ bool) string { return mask(text) })
	if err != nil {
		buf.Reset()
		_ = writeJSON(&buf, errorOutput{Error: errorBody{Kind: kindProtocol, Message: "the call's output could not be read"}})
		return buf.Bytes()
	}
	buf.WriteByte('\n')
	return buf.Bytes()
}
