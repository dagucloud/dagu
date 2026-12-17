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
	var reqErr *acp.RequestError
	if err == nil || (errors.As(err, &reqErr) && reqErr.Code == acpResourceNotFound) {
		return
	}
	_, _ = fmt.Fprintf(e.stderrWriter(), "harness: warning: ACP session/close failed: %v\n", err)
}

// turnContextErr returns the context error as of the end of the turn.
func (c *acpHarnessClient) turnContextErr() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.endErr
}
