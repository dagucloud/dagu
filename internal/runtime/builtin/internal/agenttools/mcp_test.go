// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	llmpkg "github.com/dagucloud/dagu/v2/internal/llm"
	"github.com/dagucloud/dagu/v2/internal/runctx"
)

// A tool that unattended does not name gets approval_required, and the
// server gets no call. The refusal has its line in the step log.
func TestMCPApprovalRequired(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, MCPTool{Name: "docs__delete", Tool: connection.Tool{Name: "delete", Hash: "h1"}})

	result := f.call("docs__delete", `{"id":"1"}`)
	assert.Equal(t, `approval_required: the tool "delete" of connection "docs" is a write tool that unattended does not name`, result.Error)
	assert.Empty(t, f.gateway.sent())
	assert.Contains(t, f.log.String(), "mcp call docs delete: approval_required in ")
}

// An answered call returns the server's text and structuredContent, and
// its source in the catalog record is mcp:<connection>.
func TestMCPCallAnswered(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.gateway.answer = func(string) (*runctx.MCPResult, error) {
		return &runctx.MCPResult{Text: "found 2", Structured: json.RawMessage(`{"count":2}`)}, nil
	}

	result := f.call("docs__search", `{"q":"notes"}`)
	assert.Empty(t, result.Error)
	assert.Equal(t, "found 2\n{\"count\":2}", result.Content)
	assert.Equal(t, []string{`search {"q":"notes"}`}, f.gateway.sent())
	assert.Contains(t, f.log.String(), "mcp call docs search: ok in ")
	assert.Equal(t, "mcp:docs", f.registry.ToolDefinitions()[0].Source)
}

// Past 100 calls, each call gets budget_exhausted with no line of its own,
// whatever its arguments, and the end of the attempt writes one line with
// their number and ends the attempt's gateway.
func TestMCPBudgetExhausted(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	for range mcpBudget {
		require.Empty(t, f.call("docs__search", `{}`).Error)
	}
	for _, args := range []string{`{}`, `null`} {
		assert.Equal(t, "budget_exhausted: the attempt made the 100 calls that the gateway allows", f.call("docs__search", args).Error)
	}
	assert.Len(t, f.gateway.sent(), mcpBudget)
	assert.Equal(t, mcpBudget, strings.Count(f.log.String(), "mcp call docs search"))

	f.session.Close(context.Background())
	assert.Contains(t, f.log.String(), "mcp gateway: 2 calls past the budget of 100 got budget_exhausted\n")
	assert.True(t, f.gateway.hasEnded())
}

// The model gets each number of a tool's schema as the server wrote it.
func TestMCPSchemaNumbers(t *testing.T) {
	t.Parallel()
	tool := unattended("search")
	tool.Tool.InputSchema = json.RawMessage(`{"type":"object","properties":{"n":{"enum":[12345678901234567891,0.1]}}}`)
	f := newMCPFixture(t, tool)

	schema, err := json.Marshal(f.registry.ToLLMTools()[0].Function.Parameters)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"object","properties":{"n":{"enum":[12345678901234567891,0.1]}}}`, string(schema))
	assert.Contains(t, string(schema), "12345678901234567891")
}

// A newer catalog that lacks a pinned tool, or lists it with another hash,
// blocks it with tool_changed for the rest of the attempt, also when a
// later catalog lists it as pinned again. The catalog is read again at
// most once a minute.
func TestMCPToolChanged(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"), unattended("read"))
	f.gateway.catalog = catalogWith(f.clock.now(), connection.Tool{Name: "read", Hash: "h-read"})

	require.Empty(t, f.call("docs__search", `{}`).Error, "the catalog is not read again within a minute")
	assert.Zero(t, f.gateway.listings())

	f.clock.advance(time.Minute)
	assert.Equal(t, `tool_changed: the tool "search" of connection "docs" changed on the server since the attempt started`, f.call("docs__search", `{}`).Error)
	assert.Empty(t, f.call("docs__read", `{}`).Error)

	f.gateway.catalog = catalogWith(f.clock.now(), connection.Tool{Name: "search", Hash: "h-search"}, connection.Tool{Name: "read", Hash: "h-read"})
	f.clock.advance(time.Minute)
	assert.Contains(t, f.call("docs__search", `{}`).Error, "tool_changed")
	assert.Equal(t, 2, f.gateway.listings())
}

// A refresh that fails keeps the catalog: calls go on while it is at most
// 10 minutes old, and get catalog_unavailable once it is older, until a
// later refresh succeeds.
func TestMCPCatalogUnavailable(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.gateway.toolsErr = errors.New("upstream_unavailable: the server answered HTTP 503")

	f.clock.advance(time.Minute)
	require.Empty(t, f.call("docs__search", `{}`).Error)

	f.clock.advance(10 * time.Minute)
	assert.Equal(t, `catalog_unavailable: the tools of connection "docs" could not be read again`, f.call("docs__search", `{}`).Error)
	assert.Len(t, f.gateway.sent(), 1)

	f.gateway.toolsErr = nil
	f.gateway.catalog = catalogWith(f.clock.now(), connection.Tool{Name: "search", Hash: "h-search"})
	f.clock.advance(time.Minute)
	assert.Empty(t, f.call("docs__search", `{}`).Error)
}

// A listing of the recheck that changes the connection, as a 401 that
// makes it needs_reconnect does, gives the call the connection's outcome,
// not catalog_unavailable.
func TestMCPRecheckLosesConnection(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.gateway.toolsErr = errors.New("reconnect_required: the server rejected the credential")
	f.gateway.listingLoses = &runctx.MCPCallError{Outcome: runctx.MCPReconnectRequired, Text: `connection "docs" needs a reconnect`}

	f.clock.advance(11 * time.Minute)
	assert.Equal(t, `reconnect_required: connection "docs" needs a reconnect`, f.call("docs__search", `{}`).Error)
	assert.Empty(t, f.gateway.sent())
}

// A 429 holds the server for its Retry-After: a call right after it gets
// rate_limited with the advertised Retry-After and is not sent, and a call
// after the time passes is sent. A Retry-After past 15 minutes stops the
// server for the step, and an invalid one, which the gateway drops, holds
// nothing. A Retry-After that the gateway masked still holds the server.
func TestMCPRateLimited(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// retryAfter is the Retry-After as the gateway returns it, valid
		// and masked, or empty; wait is the time it names.
		retryAfter string
		wait       time.Duration
		// wantResult is the error of the 429's own result.
		wantResult string
		// wantNext is the error of a call right after, or empty for one
		// that is sent.
		wantNext string
		// wantLater is the error of a call 31 seconds later.
		wantLater string
	}{
		{
			name:       "Seconds",
			retryAfter: "30",
			wait:       30 * time.Second,
			wantResult: "rate_limited: server responded with HTTP 429 Too Many Requests; retry after 30",
			wantNext:   "rate_limited: the server asked to wait before the next call; retry after 30",
		},
		{
			name:       "PastLimit",
			retryAfter: "3600",
			wait:       time.Hour,
			wantResult: "rate_limited: server responded with HTTP 429 Too Many Requests; retry after 3600",
			wantNext:   "rate_limited: the server asked to wait past the step's time, so it is stopped for the step; retry after 3600",
			wantLater:  "rate_limited: the server asked to wait past the step's time, so it is stopped for the step; retry after 3600",
		},
		{
			name:       "Masked",
			retryAfter: "*******",
			wait:       30 * time.Second,
			wantResult: "rate_limited: server responded with HTTP 429 Too Many Requests; retry after *******",
			wantNext:   "rate_limited: the server asked to wait before the next call; retry after *******",
		},
		{
			name:       "Invalid",
			wantResult: "rate_limited: server responded with HTTP 429 Too Many Requests",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newMCPFixture(t, unattended("search"))
			f.gateway.answer = func(string) (*runctx.MCPResult, error) {
				f.gateway.answer = nil
				cerr := &runctx.MCPCallError{Outcome: runctx.MCPRateLimited, Text: "server responded with HTTP 429 Too Many Requests", RetryAfter: tt.retryAfter}
				if tt.retryAfter != "" {
					cerr.RetryAt = f.clock.now().Add(tt.wait)
				}
				return nil, cerr
			}
			assert.Equal(t, tt.wantResult, f.call("docs__search", `{}`).Error)
			assert.Equal(t, tt.wantNext, f.call("docs__search", `{}`).Error)
			f.clock.advance(31 * time.Second)
			f.gateway.catalog = catalogWith(f.clock.now(), connection.Tool{Name: "search", Hash: "h-search"})
			assert.Equal(t, tt.wantLater, f.call("docs__search", `{}`).Error)
		})
	}
}

// The hold of a 429 lasts into the next fallback attempt of the step: its
// session refuses a call to the held connection, and sends one once the
// time passes.
func TestMCPKeepHolds(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.gateway.answer = func(string) (*runctx.MCPResult, error) {
		f.gateway.answer = nil
		return nil, &runctx.MCPCallError{Outcome: runctx.MCPRateLimited, Text: "server responded with HTTP 429 Too Many Requests", RetryAfter: "30", RetryAt: f.clock.now().Add(30 * time.Second)}
	}
	require.Contains(t, f.call("docs__search", `{}`).Error, "rate_limited")

	next := newMCPFixture(t, unattended("search"))
	next.session.now = f.clock.now
	next.session.KeepHolds(f.session)
	assert.Equal(t, "rate_limited: the server asked to wait before the next call; retry after 30", next.call("docs__search", `{}`).Error)
	assert.Empty(t, next.gateway.sent())
	f.clock.advance(31 * time.Second)
	assert.Empty(t, next.call("docs__search", `{}`).Error)
	assert.Equal(t, []string{"search {}"}, next.gateway.sent())
}

// connection_changed holds for the server for the rest of the attempt, and
// its later calls are neither checked nor sent.
func TestMCPConnectionChanged(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.gateway.checkErr = &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged, Text: `connection "docs" was rotated`}

	assert.Equal(t, `connection_changed: connection "docs" was rotated`, f.call("docs__search", `{}`).Error)
	f.gateway.checkErr = nil
	assert.Equal(t, `connection_changed: connection "docs" was rotated`, f.call("docs__search", `{}`).Error)
	assert.Equal(t, 1, f.gateway.checks())
	assert.Empty(t, f.gateway.sent())
}

// Arguments over 1 MiB get request_too_large before they are parsed, and
// arguments that are not a JSON object, null included, get
// invalid_arguments; neither is sent, and each has its line. A tool error
// of the server reaches the model as an error, and its line counts the
// bytes of the message that the model gets.
func TestMCPRequestAndToolErrors(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.gateway.answer = func(string) (*runctx.MCPResult, error) {
		return &runctx.MCPResult{Text: "no index", IsError: true}, nil
	}

	big := `{"q":"` + strings.Repeat("a", mcpMaxArguments)
	assert.Equal(t, "request_too_large: the arguments are over 1 MiB", f.call("docs__search", big).Error)
	for _, args := range []string{`null`, `[1]`, `{"q":`} {
		assert.Equal(t, "invalid_arguments: the arguments are not a JSON object", f.call("docs__search", args).Error, args)
	}
	assert.Empty(t, f.gateway.sent())
	assert.Equal(t, 3, strings.Count(f.log.String(), "mcp call docs search: invalid_arguments in "))
	assert.Equal(t, "no index", f.call("docs__search", `{}`).Error)
	assert.Contains(t, f.log.String(), "mcp call docs search: tool_error in ")
	// The model gets "Error: no index".
	assert.Contains(t, f.log.String(), "2 bytes sent, 15 bytes received\n")
}

// A call counts as sent to the server, and not as refused, once the
// gateway dispatched its tools/call: for a tool error of the server, and
// for a failure that the gateway reports as dispatched. A failed opening
// of the session, which the gateway reports as not dispatched, and a
// refusal of the policy are not sent.
func TestMCPCallSent(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		tool     MCPTool
		answer   func(string) (*runctx.MCPResult, error)
		wantSent bool
	}{
		{name: "ToolError", tool: unattended("search"), wantSent: true,
			answer: func(string) (*runctx.MCPResult, error) {
				return &runctx.MCPResult{Text: "no index", IsError: true}, nil
			}},
		{name: "OpeningFailed", tool: unattended("search"),
			answer: func(string) (*runctx.MCPResult, error) {
				return nil, &runctx.MCPCallError{Outcome: runctx.MCPUpstreamUnavailable, Text: "the server could not be reached"}
			}},
		{name: "FailedOnceSent", tool: unattended("search"), wantSent: true,
			answer: func(string) (*runctx.MCPResult, error) {
				return nil, &runctx.MCPCallError{Outcome: runctx.MCPUpstreamUnavailable, Text: "the server answered HTTP 502", Dispatched: true}
			}},
		{name: "Refused", tool: MCPTool{Name: "docs__search", Tool: connection.Tool{Name: "search", Hash: "h-search"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newMCPFixture(t, tt.tool)
			f.gateway.answer = tt.answer
			_, verdict, _ := f.session.decide(context.Background(), f.registry.tools["docs__search"].MCP, `{}`, 0)
			assert.Equal(t, tt.wantSent, verdict.sent)
		})
	}
}

// A tool error that leaves the model no text, also once it is cut to the
// result limit, gets a fixed text, so it stays an error.
func TestMCPEmptyToolError(t *testing.T) {
	t.Parallel()
	for _, text := range []string{"", "é"} {
		f := newMCPFixture(t, unattended("search"))
		f.executor.SetResultLimit(8)
		f.gateway.answer = func(string) (*runctx.MCPResult, error) { return &runctx.MCPResult{Text: text, IsError: true}, nil }
		assert.Equal(t, mcpEmptyError, f.call("docs__search", `{}`).Error, text)
	}
}

// A result over the result limit keeps its structuredContent whole, as
// valid JSON, and cuts the text before it.
func TestMCPResultLimit(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))
	f.executor.SetResultLimit(100)
	f.gateway.answer = func(string) (*runctx.MCPResult, error) {
		return &runctx.MCPResult{Text: strings.Repeat("a", 200), Structured: json.RawMessage(`{"items":["one","two"]}`)}, nil
	}

	content := f.call("docs__search", `{}`).Content
	assert.LessOrEqual(t, len(content), 100)
	text, structured, ok := strings.Cut(content, "\n{")
	require.True(t, ok, content)
	assert.True(t, strings.HasPrefix(text, "aaa"))
	assert.JSONEq(t, `{"items":["one","two"]}`, "{"+structured)
}

// mcpFixture is an attempt with the tools of the connection docs.
type mcpFixture struct {
	t        *testing.T
	gateway  *fakeGateway
	clock    *fakeClock
	session  *MCPSession
	registry *ToolRegistry
	executor *ToolExecutor
	log      *bytes.Buffer
}

func newMCPFixture(t *testing.T, tools ...MCPTool) *mcpFixture {
	t.Helper()
	clock := &fakeClock{at: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	gateway := &fakeGateway{}
	log := &bytes.Buffer{}
	conn := &connection.Connection{Namespace: "ops", Name: "docs", Provider: connection.ProviderMCP}
	session := newMCPSession(context.Background(), gateway, []MCPServer{{
		Connection: conn, Catalog: catalogWith(clock.now()), Tools: tools,
	}}, log, clock.now)
	registry, err := (*ToolRegistry)(nil).WithMCPTools(context.Background(), &ir.LLMConfig{}, session)
	require.NoError(t, err)
	return &mcpFixture{t: t, gateway: gateway, clock: clock, session: session, registry: registry,
		executor: NewToolExecutor(registry, ""), log: log}
}

func (f *mcpFixture) call(name, args string) ir.ToolResult {
	f.t.Helper()
	results := f.executor.ExecuteToolCalls(context.Background(), []llmpkg.ToolCall{{
		ID: "call-1", Type: "function", Function: llmpkg.ToolCallFunction{Name: name, Arguments: args},
	}})
	require.Len(f.t, results, 1)
	return results[0].Result
}

func unattended(name string) MCPTool {
	return MCPTool{Name: "docs__" + name, Tool: connection.Tool{Name: name, Hash: "h-" + name}, Unattended: true}
}

func catalogWith(listedAt time.Time, tools ...connection.Tool) *connection.Catalog {
	return &connection.Catalog{Service: "mcp", Generation: 3, ListedAt: listedAt, Tools: tools}
}

type fakeClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// fakeGateway answers each call with answer, or with a text that names the
// tool, and reads catalog or fails with toolsErr. A listing makes each
// later check fail with listingLoses, when set.
type fakeGateway struct {
	mu     sync.Mutex
	answer func(tool string) (*runctx.MCPResult, error)
	// blockNext makes the next call wait for the end of its context, and
	// then close released.
	blockNext    bool
	released     chan struct{}
	catalog      *connection.Catalog
	toolsErr     error
	listingLoses error
	checkErr     error
	ended        bool
	calls        []string
	listed       int
	checked      int
}

func (g *fakeGateway) End() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ended = true
}

func (g *fakeGateway) hasEnded() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.ended
}

func (g *fakeGateway) Tools(context.Context, *connection.Connection) (*connection.Catalog, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.listed++
	if g.listingLoses != nil {
		g.checkErr = g.listingLoses
	}
	return g.catalog, g.toolsErr
}

func (g *fakeGateway) Account(context.Context, *connection.Connection, int64) (string, error) {
	return "", nil
}

func (g *fakeGateway) Check(_ context.Context, _ *connection.Connection, generation int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.checked++
	if generation != 3 {
		return fmt.Errorf("generation %d, want 3", generation)
	}
	return g.checkErr
}

func (g *fakeGateway) Call(ctx context.Context, _ *connection.Connection, _ int64, tool string, args json.RawMessage) (*runctx.MCPResult, error) {
	g.mu.Lock()
	g.calls = append(g.calls, tool+" "+string(args))
	answer := g.answer
	block := g.blockNext
	g.blockNext = false
	g.mu.Unlock()
	if block {
		<-ctx.Done()
		close(g.released)
		return nil, ctx.Err()
	}
	if answer != nil {
		return answer(tool)
	}
	return &runctx.MCPResult{Text: "answer of " + tool}, nil
}

func (g *fakeGateway) sent() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.calls...)
}

func (g *fakeGateway) listings() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.listed
}

func (g *fakeGateway) checks() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checked
}

// Concurrent tool calls write their lines to stepLog without a data race.
func TestMCPConcurrentStepLogNoRace(t *testing.T) {
	t.Parallel()
	f := newMCPFixture(t, unattended("search"))

	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				f.session.CallTool(context.Background(), "docs__search", json.RawMessage(`{"q":"test"}`), 0)
			} else {
				f.session.CallTool(context.Background(), "unknown__tool", json.RawMessage(`{}`), 0)
			}
		}(i)
	}
	wg.Wait()
	f.session.Close(context.Background())

	lines := strings.Split(strings.TrimSpace(f.log.String()), "\n")
	assert.Len(t, lines, workers)
}
