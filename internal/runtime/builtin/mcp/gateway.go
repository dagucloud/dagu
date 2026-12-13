// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// Limits of one call of the MCP gateway (Spec 095 Limits).
const (
	// gatewayAnswerBytes bounds the server's answers to one call, decoded.
	gatewayAnswerBytes = 8 << 20
	// gatewayRequestTimeout bounds one request to the server.
	gatewayRequestTimeout = 30 * time.Second
	// maxScopeBytes bounds the scope that insufficient_scope names.
	maxScopeBytes = 1 << 10
)

// GatewayCall is one tools/call that the MCP gateway sends to the server of
// an mcp connection for an agent (Spec 095 Calls). Each try opens a session
// of its own, declines a confirmation request at once, and offers the
// server no sampling and no roots.
type GatewayCall struct {
	// Access is the call's access to the server, with the credential that
	// was stored when the call opened. Its Rejected may fail with a
	// *runctx.MCPCallError, the call's outcome.
	Access StaticAccess
	// Refresh is set for a credential that its report can replace, an
	// OAuth token. After a 401, which Access.Rejected reports, the call
	// tries again once with the credential the report leaves in place: once
	// for a 401 while the session opens, and once for one after. A static
	// credential is never tried again.
	Refresh bool
	// Connection names the connection, for the text of
	// confirmation_required.
	Connection string
	Tool       string
	// Arguments is the JSON object of the tool's arguments.
	Arguments json.RawMessage
}

// Run sends the call and returns the server's answer with every stored
// value removed. An MCP error answer to tools/call is a result with
// IsError set. A call that gets no answer to hand to the agent fails with a
// *runctx.MCPCallError whose text holds nothing the server sent, but the
// scope of insufficient_scope and the Retry-After of rate_limited with the
// stored values masked.
func (c GatewayCall) Run(ctx context.Context) (*runctx.MCPResult, error) {
	// tried records the retry of a 401 while the session opens, and of one
	// after it opened.
	var tried [2]bool
	for {
		sc, res, err := c.try(ctx)
		if !sc.rejected.Load() || !c.Refresh || sc.rejectErr != nil || sc.obs.overLimit() {
			return c.answer(ctx, sc, res, err)
		}
		phase := 1
		if sc.rejectedOpening {
			phase = 0
		}
		if tried[phase] {
			return nil, gatewayError(runctx.MCPAuthRejected, "the server rejected the connection's token again after it was reported")
		}
		tried[phase] = true
	}
}

// try makes one session of the call. Its close, a DELETE of at most 5
// seconds, runs after try returns.
func (c GatewayCall) try(ctx context.Context) (*staticCall, *sdk.CallToolResult, error) {
	var end teardown
	defer func() { go end.run() }()
	// Every request of the session ends once the session closes.
	session, endSession := context.WithCancel(context.WithoutCancel(ctx))
	end.add(endSession)
	obs := &observingTransport{limit: gatewayAnswerBytes, session: session, requestTimeout: gatewayRequestTimeout}
	// A 401 is reported within the call's time.
	sc := &staticCall{name: c.Connection, access: c.Access, obs: obs, rejectCtx: ctx}
	obs.base = sc.transport()
	transport := &sdk.StreamableClientTransport{
		Endpoint: c.Access.Endpoint(),
		HTTPClient: &http.Client{
			Transport: closeRoute{call: obs, close: c.Access.Transport()},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		DisableStandaloneSSE: true,
	}
	var asked atomic.Bool
	client := mcpclient.NewClient(func(context.Context, *sdk.ElicitRequest) (*sdk.ElicitResult, error) {
		asked.Store(true)
		return &sdk.ElicitResult{Action: "decline"}, nil
	})
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return sc, nil, err
	}
	end.add(func() { closeSession(cs, closeTimeout) })
	sc.opened.Store(true)
	// The answer to tools/call alone counts: its bytes and its statuses.
	obs.restart()
	res, err := cs.CallTool(ctx, &sdk.CallToolParams{Name: c.Tool, Arguments: c.Arguments})
	if asked.Load() {
		return sc, nil, errDeclined
	}
	return sc, res, err
}

// closeRoute sends the DELETE that closes a session apart from the call's
// observer and its report of a 401, so that nothing the close gets changes
// the call's outcome.
type closeRoute struct {
	call  http.RoundTripper
	close http.RoundTripper
}

func (r closeRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodDelete {
		return r.call.RoundTrip(req)
	}
	ctx, cancel := context.WithTimeout(req.Context(), closeTimeout)
	defer cancel()
	resp, err := r.close.RoundTrip(req.Clone(ctx))
	if err != nil {
		return nil, err
	}
	_ = resp.Body.Close()
	resp.Body = http.NoBody
	return resp, nil
}

// errDeclined ends a call whose server asked to confirm the action.
var errDeclined = errors.New("the server asked to confirm the action")

// answer returns the result of the try sc, which ended with res or err.
func (c GatewayCall) answer(ctx context.Context, sc *staticCall, res *sdk.CallToolResult, err error) (*runctx.MCPResult, error) {
	obs := sc.obs
	switch {
	case obs.overLimit():
		return nil, gatewayError(runctx.MCPResultTooLarge, fmt.Sprintf("the server's answer is larger than %d MiB", gatewayAnswerBytes>>20))
	case errors.Is(err, errDeclined):
		return nil, gatewayError(runctx.MCPConfirmationRequired,
			"the server asked to confirm the action, which the MCP gateway declines. "+fmt.Sprintf(confirmationWays, c.Connection))
	case sc.rejected.Load():
		return nil, c.rejection(ctx, sc)
	case err == nil:
		return c.result(sc, res)
	case ctx.Err() != nil:
		return nil, gatewayError(runctx.MCPUpstreamUnavailable, "the call did not finish in time")
	}
	if scope, ok := obs.insufficientScope(); ok {
		masked := sc.access.Mask(scope)
		if len(masked) > maxScopeBytes {
			masked = strings.ToValidUTF8(masked[:maxScopeBytes], "")
		}
		return nil, gatewayError(runctx.MCPInsufficientScope, fmt.Sprintf("the server needs the scope %q", masked))
	}
	if limit := obs.rateLimit(); limit != nil {
		cerr := gatewayError(runctx.MCPRateLimited, staticRateLimited)
		if at, ok := retryAt(limit.retryAfter, time.Now()); ok {
			cerr.RetryAt, cerr.RetryAfter = at, sc.access.Mask(strings.TrimSpace(limit.retryAfter))
		}
		return nil, cerr
	}
	switch status := max(obs.authStatus(), obs.otherStatus()); {
	case obs.redirectStatus() != 0:
		return nil, gatewayError(runctx.MCPUpstreamError, "the server answered with a redirect, which is not followed")
	case obs.unavailableStatus() != 0, status >= http.StatusInternalServerError:
		return nil, gatewayError(runctx.MCPUpstreamUnavailable, fmt.Sprintf("the server answered HTTP %d", max(status, obs.unavailableStatus())))
	case status != 0:
		return nil, gatewayError(runctx.MCPUpstreamError, fmt.Sprintf("the server answered HTTP %d", status))
	case obs.networkError() != nil, errors.Is(err, sdk.ErrConnectionClosed):
		return nil, gatewayError(runctx.MCPUpstreamUnavailable, "the server could not be reached")
	}
	// An MCP error answer to tools/call, with no HTTP failure, is a tool
	// error of the server.
	if wire := (*jsonrpc.Error)(nil); sc.opened.Load() && errors.As(err, &wire) {
		return &runctx.MCPResult{Text: sc.access.Mask(wire.Message), IsError: true}, nil
	}
	return nil, gatewayError(runctx.MCPUpstreamError, "the server did not answer as an MCP server")
}

// rejection returns the outcome of a try whose server answered 401, which
// is not tried again.
func (c GatewayCall) rejection(ctx context.Context, sc *staticCall) error {
	err := sc.rejectErr
	var cerr *runctx.MCPCallError
	switch {
	case errors.As(err, &cerr):
		return cerr
	case err != nil && ctx.Err() != nil:
		return gatewayError(runctx.MCPUpstreamUnavailable, "the call did not finish in time")
	case errors.Is(err, broker.ErrStaticReplaced):
		return gatewayError(runctx.MCPConnectionChanged, fmt.Sprintf("connection %q was rotated, removed, or replaced during the call", c.Connection))
	case !c.Refresh, errors.Is(err, broker.ErrReconnectRequired):
		// A static credential's 401 makes the connection needs_reconnect.
		return gatewayError(runctx.MCPReconnectRequired, fmt.Sprintf("the server rejected the credential of connection %q, which needs a reconnect", c.Connection))
	}
	return gatewayError(runctx.MCPUpstreamUnavailable, fmt.Sprintf("connection %q could not refresh its token; try again later", c.Connection))
}

// result returns res with the stored values removed: its text items, a
// line for each other item, and its structuredContent.
func (c GatewayCall) result(sc *staticCall, res *sdk.CallToolResult) (*runctx.MCPResult, error) {
	scrubbed, cerr := sc.scrubResult(res)
	if cerr != nil {
		return nil, gatewayError(runctx.MCPUpstreamError, staticResultUnsafe)
	}
	texts := make([]string, 0, len(scrubbed.Content))
	for _, item := range scrubbed.Content {
		if text, ok := item.(*sdk.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	out := &runctx.MCPResult{Text: strings.Join(texts, "\n"), IsError: scrubbed.IsError}
	if raw, ok := scrubbed.StructuredContent.(json.RawMessage); ok {
		out.Structured = raw
	}
	return out, nil
}

// retryAt returns the time that a Retry-After names: a number of seconds
// or an HTTP date.
func retryAt(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return now.Add(time.Duration(min(seconds, math.MaxInt32)) * time.Second), true
	}
	at, err := http.ParseTime(value)
	return at, err == nil
}

func gatewayError(outcome runctx.MCPOutcome, text string) *runctx.MCPCallError {
	return &runctx.MCPCallError{Outcome: outcome, Text: text}
}
