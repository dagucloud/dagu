// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

// acpCloseTimeout bounds the session/close request, including a blocked write.
const acpCloseTimeout = 2 * time.Second

// acpResourceNotFound is the JSON-RPC code of an unknown session.
const acpResourceNotFound = -32002

// closeACPSession releases the agent-side resources of an opened session with
// session/close when the agent advertises it. It is best effort: a failure is
// reported on the step log and never changes the outcome of the turn. A
// request that outlives the timeout is left to transport teardown, which
// unblocks it.
func (e *harnessExecutor) closeACPSession(ctx context.Context, conn *acp.ClientSideConnection, init acp.InitializeResponse, session acp.SessionId) {
	if init.AgentCapabilities.SessionCapabilities.Close == nil || ctx.Err() != nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), acpCloseTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := conn.CloseSession(closeCtx, acp.CloseSessionRequest{SessionId: session})
		done <- err
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		return
	case <-closeCtx.Done():
		err = closeCtx.Err()
	}
	// The select may pick a close result over a step context that ended at
	// the same time; that close is treated as cut short by the step.
	if ctx.Err() != nil {
		return
	}
	var reqErr *acp.RequestError
	if err == nil || (errors.As(err, &reqErr) && reqErr.Code == acpResourceNotFound) {
		return
	}
	_, _ = fmt.Fprintf(e.stderrWriter(), "harness: warning: ACP session/close failed: %v\n", err)
}

// endTurn marks the turn as over before session cleanup: no permission is
// granted from then on and the context error is fixed for the caller.
func (c *acpHarnessClient) endTurn(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.finished, c.ended, c.endErr = true, true, ctx.Err()
}

// turnContextErr returns the context error as of the end of the turn, or the
// current one when the turn never got as far as a session.
func (c *acpHarnessClient) turnContextErr(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return c.endErr
	}
	return ctx.Err()
}
