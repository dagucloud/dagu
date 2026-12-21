// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// Limits of one call of the MCP gateway (Spec 095 Limits).
const (
	// gatewayAnswerBytes bounds the server's answers in each phase of a
	// call, the opening of its session and its tools/call, decoded.
	gatewayAnswerBytes = 8 << 20
	// gatewayRequestTimeout bounds one request to the server.
	gatewayRequestTimeout = 30 * time.Second
	// gatewayReportTimeout bounds the report of a 401, which goes on after
	// the call gives up waiting, so that a refresh in flight saves its
	// token.
	gatewayReportTimeout = time.Minute
	// maxScopeBytes bounds the scope that insufficient_scope names.
	maxScopeBytes = 1 << 10
	// maxRetryAfterSeconds is where a longer Retry-After saturates.
	maxRetryAfterSeconds = math.MaxInt32
)

// GatewayCall is one tools/call that the MCP gateway sends to the server of
// an mcp connection for an agent (Spec 095 Calls). Each try opens a session
// of its own, declines a confirmation request at once, and offers the
// server no sampling and no roots.
type GatewayCall struct {
	// Access is the call's access to the server. Each session sends the
	// credential that its Transport returned when the session opened. Its
	// Rejected may fail with a *runctx.MCPCallError, the call's outcome.
	Access StaticAccess
	// Refresh is set for a credential that its report can replace, an
	// OAuth token. After a 401, which Access.Rejected reports, the call
	// tries again once with the credential that the report leaves in
	// place: once for a 401 while the session opens, and once for a 401
	// to the tools/call request itself. A static credential is never
	// tried again.
	Refresh bool
	// Current, when set, reports whether the connection and the credential
	// that the call is for are still stored. It runs once the session
	// opened, right before tools/call, and fails with a
	// *runctx.MCPCallError.
	Current func(context.Context) error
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
// stored values masked. Its Dispatched is set once the transport of a try
// got the tools/call request.
func (c GatewayCall) Run(ctx context.Context) (*runctx.MCPResult, error) {
	var dispatched bool
	res, err := c.run(ctx, &dispatched)
	if cerr, ok := errors.AsType[*runctx.MCPCallError](err); ok {
		// A copy, since an outcome that Access or Current returned can be
		// shared.
		failed := *cerr
		failed.Dispatched = dispatched
		return nil, &failed
	}
	return res, err
}

// run is Run, which sets dispatched once the transport of a try gets the
// tools/call request.
func (c GatewayCall) run(ctx context.Context, dispatched *bool) (*runctx.MCPResult, error) {
	// tried records the retry of a 401 while the session opens, and of one
	// to tools/call.
	var tried [2]bool
	for {
		t := c.try(ctx)
		*dispatched = *dispatched || t.watch.dispatched.Load()
		rejected, phase, retryable := t.watch.rejection()
		if !rejected || t.obs().overLimit() || t.asked.Load() {
			return c.answer(ctx, t)
		}
		if err := c.report(ctx); err != nil || !c.Refresh {
			return nil, c.rejection(ctx, err)
		}
		switch {
		case !retryable:
			return nil, gatewayError(runctx.MCPAuthRejected, "the server rejected the connection's token after it took the call, which is not sent again")
		case tried[phase]:
			return nil, gatewayError(runctx.MCPAuthRejected, "the server rejected the connection's token again after it was reported")
		}
		tried[phase] = true
	}
}

// gatewayTry is one session of a call.
type gatewayTry struct {
	watch *rejectWatch
	// open and call observe the responses to the requests that each phase
	// starts: the opening of the session, and tools/call.
	open, call *observingTransport
	called     bool
	asked      atomic.Bool
	res        *sdk.CallToolResult
	err        error
}

// obs returns the observer of the last phase that the try reached.
func (t *gatewayTry) obs() *observingTransport {
	if t.called {
		return t.call
	}
	return t.open
}

// try makes one session of the call. Its close, a DELETE of at most 5
// seconds, runs after try returns. A 401 while the session opens ends the
// try before tools/call.
func (c GatewayCall) try(ctx context.Context) *gatewayTry {
	var end teardown
	defer func() { go end.run() }()
	// Every request of the session ends once the session closes.
	session, endSession := context.WithCancel(context.WithoutCancel(ctx))
	end.add(endSession)
	// The session sends one credential, also after a report replaces it.
	credential := c.Access.Transport()
	t := &gatewayTry{watch: &rejectWatch{base: credential}}
	observer := func() *observingTransport {
		return &observingTransport{base: t.watch, limit: gatewayAnswerBytes, session: session, requestTimeout: gatewayRequestTimeout}
	}
	t.open, t.call = observer(), observer()
	phases := &phasedTransport{}
	phases.current.Store(t.open)
	transport := &sdk.StreamableClientTransport{
		Endpoint: c.Access.Endpoint(),
		HTTPClient: &http.Client{
			Transport: closeRoute{call: phases, close: credential},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		DisableStandaloneSSE: true,
	}
	client := mcpclient.NewGatewayClient(func() { t.asked.Store(true) })
	cs, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.err = err
		return t
	}
	end.add(func() { closeSession(cs, closeTimeout) })
	if rejected, _, _ := t.watch.rejection(); rejected {
		return t
	}
	if c.Current != nil {
		if t.err = c.Current(ctx); t.err != nil {
			return t
		}
	}
	phases.current.Store(t.call)
	t.watch.calling.Store(true)
	t.called = true
	t.res, t.err = cs.CallTool(ctx, &sdk.CallToolParams{Name: c.Tool, Arguments: c.Arguments})
	return t
}

// phasedTransport sends each request through the observer of the phase in
// which the request starts, so that its response counts for that phase
// alone.
type phasedTransport struct {
	current atomic.Pointer[observingTransport]
}

func (p *phasedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return p.current.Load().RoundTrip(req)
}

// The phases of a call, which index its retries.
const (
	phaseOpening = 0
	phaseCall    = 1
)

// rejectWatch records the first 401 of a session: its phase, and whether
// it answered the tools/call request itself, which the server then did not
// take.
type rejectWatch struct {
	base http.RoundTripper
	// calling is set once the session opened.
	calling atomic.Bool
	// dispatched is set once the session's tools/call request reached the
	// transport, so the server may have received it.
	dispatched atomic.Bool

	mu        sync.Mutex
	rejected  bool
	phase     int
	retryable bool
}

func (w *rejectWatch) RoundTrip(req *http.Request) (*http.Response, error) {
	phase := phaseOpening
	toolsCall := false
	if w.calling.Load() {
		phase = phaseCall
		if toolsCall = isToolsCall(req); toolsCall {
			w.dispatched.Store(true)
		}
	}
	resp, err := w.base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		return resp, err
	}
	retryable := phase == phaseOpening || toolsCall
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.rejected {
		w.rejected, w.phase, w.retryable = true, phase, retryable
	}
	return resp, nil
}

// rejection returns the first 401 of the session, if any: its phase, and
// whether the call may be tried again for it.
func (w *rejectWatch) rejection() (rejected bool, phase int, retryable bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.rejected, w.phase, w.retryable
}

// isToolsCall reports whether req is the POST of a tools/call.
func isToolsCall(req *http.Request) bool {
	if req.Method != http.MethodPost || req.GetBody == nil {
		return false
	}
	body, err := req.GetBody()
	if err != nil {
		return false
	}
	defer func() { _ = body.Close() }()
	var msg struct {
		Method string `json:"method"`
	}
	return json.NewDecoder(io.LimitReader(body, gatewayAnswerBytes)).Decode(&msg) == nil && msg.Method == "tools/call"
}

// closeRoute sends the DELETE that closes a session apart from the call's
// observers and its watch of a 401, so that nothing the close gets changes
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

// report reports a 401 to Access, waiting at most until ctx ends. The
// report goes on for up to gatewayReportTimeout, so that a refresh in
// flight saves the token it got.
func (c GatewayCall) report(ctx context.Context) error {
	done := make(chan error, 1)
	go func() {
		reportCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), gatewayReportTimeout)
		defer cancel()
		done <- c.Access.Rejected(reportCtx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// answer returns the result of the try t, which got no 401 to try again.
func (c GatewayCall) answer(ctx context.Context, t *gatewayTry) (*runctx.MCPResult, error) {
	obs := t.obs()
	var cerr *runctx.MCPCallError
	switch {
	case errors.As(t.err, &cerr):
		return nil, cerr
	case obs.overLimit():
		return nil, gatewayError(runctx.MCPResultTooLarge, fmt.Sprintf("the server's answer is larger than %d MiB", gatewayAnswerBytes>>20))
	case t.asked.Load(), t.err == nil && (t.res.NeedsInput() || len(t.res.InputRequests) > 0):
		return nil, gatewayError(runctx.MCPConfirmationRequired,
			"the server asked to confirm the action, which the MCP gateway declines. "+fmt.Sprintf(confirmationWays, c.Connection))
	case t.err == nil:
		return c.result(t.res)
	case ctx.Err() != nil:
		return nil, gatewayError(runctx.MCPUpstreamUnavailable, "the call did not finish in time")
	case errors.Is(obs.networkError(), mcpprobe.ErrAddressRefused):
		return nil, gatewayError(runctx.MCPConnectionForbidden, fmt.Sprintf("the server of connection %q has an address that the gateway does not dial", c.Connection))
	}
	if scope, ok := obs.insufficientScope(); ok {
		masked := c.Access.Mask(scope)
		if len(masked) > maxScopeBytes {
			masked = strings.ToValidUTF8(masked[:maxScopeBytes], "")
		}
		return nil, gatewayError(runctx.MCPInsufficientScope, fmt.Sprintf("the server needs the scope %q", masked))
	}
	if limit := obs.rateLimit(); limit != nil {
		cerr := gatewayError(runctx.MCPRateLimited, staticRateLimited)
		if at, ok := retryAt(limit.retryAfter, time.Now()); ok {
			cerr.RetryAt, cerr.RetryAfter = at, c.Access.Mask(strings.TrimSpace(limit.retryAfter))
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
	case obs.networkError() != nil, errors.Is(t.err, sdk.ErrConnectionClosed):
		return nil, gatewayError(runctx.MCPUpstreamUnavailable, "the server could not be reached")
	}
	// An MCP error answer to tools/call, with no HTTP failure, is a tool
	// error of the server.
	if wire := (*jsonrpc.Error)(nil); t.called && errors.As(t.err, &wire) {
		return &runctx.MCPResult{Text: c.Access.Mask(wire.Message), IsError: true}, nil
	}
	return nil, gatewayError(runctx.MCPUpstreamError, "the server did not answer as an MCP server")
}

// rejection returns the outcome of a 401 that is not tried again, whose
// report returned err.
func (c GatewayCall) rejection(ctx context.Context, err error) error {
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
func (c GatewayCall) result(res *sdk.CallToolResult) (*runctx.MCPResult, error) {
	scrubbed, cerr := (&staticCall{name: c.Connection, access: c.Access}).scrubResult(res)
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

// retryAt returns the time that a Retry-After names: delay-seconds, of
// decimal digits alone, or an HTTP date. A delay past
// maxRetryAfterSeconds saturates there.
func retryAt(value string, now time.Time) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	if strings.Trim(value, "0123456789") == "" {
		seconds, err := strconv.ParseInt(value, 10, 64)
		if err != nil || seconds > maxRetryAfterSeconds {
			seconds = maxRetryAfterSeconds
		}
		return now.Add(time.Duration(seconds) * time.Second), true
	}
	at, err := http.ParseTime(value)
	return at, err == nil
}

func gatewayError(outcome runctx.MCPOutcome, text string) *runctx.MCPCallError {
	return &runctx.MCPCallError{Outcome: outcome, Text: text}
}
