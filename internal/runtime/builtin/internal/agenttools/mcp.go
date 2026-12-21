// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package agenttools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
)

// The policy of the MCP gateway for one attempt (Spec 095 Tools, Limits).
const (
	// mcpBudget is how many calls an attempt makes, refused ones included.
	mcpBudget = 100
	// mcpMaxArguments bounds the arguments of one call.
	mcpMaxArguments = 1 << 20
	// mcpCallTimeout bounds a call, its wait for another call included.
	mcpCallTimeout = 35 * time.Second
	// mcpRecheck is how often a call reads the catalog again.
	mcpRecheck = time.Minute
	// mcpCatalogMaxAge is the age past which the catalog reader lists a
	// server again (Spec 107 Tool Catalog): a refresh that fails leaves an
	// older catalog.
	mcpCatalogMaxAge = 10 * time.Minute
	// mcpMaxHold is the longest Retry-After that holds a server; a longer
	// one stops it for the step.
	mcpMaxHold = 15 * time.Minute
)

// The outcomes that the policy gives a call (Spec 095 Errors).
const (
	mcpOK                 runctx.MCPOutcome = "ok"
	mcpToolError          runctx.MCPOutcome = "tool_error"
	mcpBudgetExhausted    runctx.MCPOutcome = "budget_exhausted"
	mcpToolChanged        runctx.MCPOutcome = "tool_changed"
	mcpCatalogUnavailable runctx.MCPOutcome = "catalog_unavailable"
	mcpInvalidArguments   runctx.MCPOutcome = "invalid_arguments"
	mcpToolNotOffered     runctx.MCPOutcome = "tool_not_offered"
)

// mcpEmptyError is the text of a tool error that leaves the model no text.
const mcpEmptyError = "the tool reported an error with no text"

// mcpToolSource is the source of a gateway tool in the catalog record.
const mcpToolSource = "mcp:"

// MCPServer is a server of a step's mcp_servers as an attempt starts: its
// connection, the catalog that the gateway read, and the tools offered.
type MCPServer struct {
	Connection *connection.Connection
	Catalog    *connection.Catalog
	Tools      []MCPTool
}

// MCPTool is a tool that the gateway offers an attempt, pinned for it.
type MCPTool struct {
	// Name is the name that the model sees.
	Name string
	// Tool is the tool as the catalog listed it.
	Tool       connection.Tool
	Unattended bool
}

// MCPSession applies the policy of the MCP gateway to the calls of one
// attempt of a step: the allow-list, unattended, the pinned tools, the
// budget, the limits, and the hold of a 429. It writes a line for each call
// to the step log, and sends the calls through the gateway of the attempt.
type MCPSession struct {
	gateway   runctx.MCPAttempt
	stepLogMu sync.Mutex
	stepLog   io.Writer
	// record, when set, records each call for the step's node status.
	record  *runtime.MCPRecord
	servers []*mcpServer
	// deadline, when set, is the end of the step's time.
	deadline time.Time
	now      func() time.Time

	mu    sync.Mutex
	calls int
	// past counts the calls past the budget.
	past int
}

// mcpServer is the state of one server for an attempt. A call holds turn
// while it reads or changes the rest.
type mcpServer struct {
	conn       *connection.Connection
	generation int64
	tools      []MCPTool
	turn       chan struct{}

	// lost is connection_changed or reconnect_required, which holds for
	// the rest of the attempt.
	lost *runctx.MCPCallError
	// changed holds the tools that tool_changed blocks.
	changed   map[string]bool
	checkedAt time.Time
	listedAt  time.Time
	stale     bool
	// holdUntil and retryAfter are the hold of a 429; stopped holds the
	// server for the rest of the step.
	holdUntil  time.Time
	retryAfter string
	stopped    bool
}

// NewMCPSession returns the policy of an attempt over servers. stepLog
// receives a line for each call; ctx's deadline is the end of the step.
func NewMCPSession(ctx context.Context, gateway runctx.MCPAttempt, servers []MCPServer, stepLog io.Writer) *MCPSession {
	return newMCPSession(ctx, gateway, servers, stepLog, time.Now)
}

// newMCPSession is NewMCPSession on the clock now.
func newMCPSession(ctx context.Context, gateway runctx.MCPAttempt, servers []MCPServer, stepLog io.Writer, now func() time.Time) *MCPSession {
	s := &MCPSession{gateway: gateway, stepLog: stepLog, record: runtime.MCPRecordFrom(ctx), now: now}
	if deadline, ok := ctx.Deadline(); ok {
		s.deadline = deadline
	}
	start := s.now()
	for _, server := range servers {
		s.servers = append(s.servers, &mcpServer{
			conn:       server.Connection,
			generation: server.Catalog.Generation,
			tools:      server.Tools,
			turn:       make(chan struct{}, 1),
			changed:    make(map[string]bool),
			checkedAt:  start,
			listedAt:   server.Catalog.ListedAt,
		})
	}
	return s
}

// KeepHolds gives each server of s, a session that has made no call yet, the
// hold of a 429 of the same connection in prev, the session of an earlier
// fallback attempt of the step whose calls have ended (Spec 095 Limits).
func (s *MCPSession) KeepHolds(prev *MCPSession) {
	for _, server := range s.servers {
		for _, held := range prev.servers {
			if held.conn.Name == server.conn.Name {
				server.holdUntil, server.retryAfter, server.stopped = held.holdUntil, held.retryAfter, held.stopped
			}
		}
	}
}

// Close ends the attempt and its gateway. Calls past the budget, which
// have no line of their own, get one line in the step log and in the
// process log.
func (s *MCPSession) Close(ctx context.Context) {
	s.gateway.End()
	s.mu.Lock()
	past := s.past
	s.mu.Unlock()
	if past == 0 {
		return
	}
	s.writeStepLog("mcp gateway: %d calls past the budget of %d got %s\n", past, mcpBudget, mcpBudgetExhausted)
	logger.Warn(ctx, "MCP gateway calls past the budget",
		slog.String("action", "mcp_gateway_call"),
		slog.String("outcome", string(mcpBudgetExhausted)),
		slog.Int("calls", past))
}

// mcpVerdict is the outcome of a call, and whether the gateway sent its
// tools/call to the server.
type mcpVerdict struct {
	outcome runctx.MCPOutcome
	sent    bool
}

// mcpBinding ties a tool of the catalog to its server.
type mcpBinding struct {
	session *MCPSession
	server  *mcpServer
	tool    MCPTool
}

// WithMCPTools returns a catalog that adds the tools of session's servers
// to r, which may be nil, before the tools of skills, as Spec 090 orders
// the effective catalog. They count against the step's max_tools.
func (r *ToolRegistry) WithMCPTools(ctx context.Context, cfg *ir.LLMConfig, session *MCPSession) (*ToolRegistry, error) {
	out := &ToolRegistry{tools: make(map[string]*toolInfo), dagNames: make(map[string]string)}
	var skillTools []string
	if r != nil {
		maps.Copy(out.tools, r.tools)
		maps.Copy(out.dagNames, r.dagNames)
		out.skills = r.skills
		for _, name := range r.names() {
			if r.isSkillTool(name) {
				skillTools = append(skillTools, name)
			} else {
				out.order = append(out.order, name)
			}
		}
	}
	b := &catalogBuilder{ctx: ctx, registry: out}
	for _, server := range session.servers {
		for _, tool := range server.tools {
			schema := inputSchema(tool.Tool.InputSchema)
			if err := b.register(&toolInfo{
				Name:        tool.Name,
				Description: tool.Tool.Description,
				Schema:      schema,
				Source:      mcpToolSource + server.conn.Name,
				MCP:         &mcpBinding{session: session, server: server, tool: tool},
			}); err != nil {
				return nil, err
			}
		}
	}
	out.order = append(out.order, skillTools...)
	if count, limit := len(out.tools), MaxTools(ctx, cfg); count > limit {
		return nil, fmt.Errorf("the effective tool catalog has %d tools, above max_tools %d", count, limit)
	}
	return out, nil
}

// inputSchema returns raw, the scrubbed input schema of a gateway tool, as
// the model gets it. Its numbers are kept as written, so that no rounding
// changes an enum or a const.
func inputSchema(raw json.RawMessage) map[string]any {
	var schema map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&schema) != nil || schema == nil {
		return map[string]any{"type": "object"}
	}
	return schema
}

// call makes the call of a tool of the gateway with the arguments that the
// model sent, and returns the text of its result, or its error. The text
// fits resultMax bytes; 0 sets no limit.
func (b *mcpBinding) call(ctx context.Context, args string, resultMax int) (string, error) {
	start := time.Now()
	text, verdict, err := b.session.decide(ctx, b, args, resultMax)
	outcome := verdict.outcome
	b.session.record.Called(b.server.conn.Name, outcome, verdict.sent)
	if outcome == mcpBudgetExhausted {
		return "", err
	}
	var errText string
	if err != nil {
		text, errText = "", mcpErrorText(err)
	}
	// The bytes received are those of the message that the model gets.
	b.session.logCall(ctx, b.server.conn.Name, b.tool.Tool.Name, outcome, start, len(args), len(toolMessage(text, errText, resultMax)))
	return text, err
}

// logCall writes the line of a call within the budget to the step log and
// to the process log. connection is empty for a call of a name that the
// gateway does not offer.
func (s *MCPSession) logCall(ctx context.Context, connection, tool string, outcome runctx.MCPOutcome, start time.Time, sent, received int) {
	ms := time.Since(start).Milliseconds()
	attrs := []slog.Attr{
		slog.String("action", "mcp_gateway_call"),
		slog.String("outcome", string(outcome)),
		slog.Int64("ms", ms),
		slog.Int("requestBytes", sent),
		slog.Int("resultBytes", received),
	}
	if connection == "" {
		// The name comes from the agent and can hold a secret of the
		// attempt, which only the masked step log may show.
		s.writeStepLog("mcp call %s: %s in %d ms, %d bytes sent, %d bytes received\n", tool, outcome, ms, sent, received)
		logger.Info(ctx, "MCP gateway call", attrs...)
		return
	}
	s.writeStepLog("mcp call %s %s: %s in %d ms, %d bytes sent, %d bytes received\n", connection, tool, outcome, ms, sent, received)
	logger.Info(ctx, "MCP gateway call", append(attrs, slog.String("connection", connection), tag.Tool(tool))...)
}

func (s *MCPSession) writeStepLog(format string, args ...any) {
	s.stepLogMu.Lock()
	defer s.stepLogMu.Unlock()
	_, _ = fmt.Fprintf(s.stepLog, format, args...)
}

// CallTool makes the call of the tool name that a CLI sent through the
// listener, with the arguments args, and returns the text that the CLI gets
// and whether it is an error. The text fits resultMax bytes; 0 sets no
// limit. A name that the gateway does not offer gets tool_not_offered, after
// the budget (Spec 095 Calls, Credentials).
func (s *MCPSession) CallTool(ctx context.Context, name string, args json.RawMessage, resultMax int) (string, bool) {
	text := string(args)
	if text == "null" {
		text = ""
	}
	binding := s.binding(name)
	if binding == nil {
		if !s.admit() {
			return toolMessage("", budgetExhausted().Error(), resultMax), true
		}
		start := time.Now()
		message := toolMessage("", refusal(mcpToolNotOffered, fmt.Sprintf("the MCP gateway offers no tool %q", name)).Error(), resultMax)
		s.logCall(ctx, "", name, mcpToolNotOffered, start, len(text), len(message))
		return message, true
	}
	result, err := binding.call(ctx, text, resultMax)
	if err != nil {
		return toolMessage("", mcpErrorText(err), resultMax), true
	}
	return result, false
}

// binding returns the binding of the offered tool name, or nil.
func (s *MCPSession) binding(name string) *mcpBinding {
	for _, server := range s.servers {
		for _, tool := range server.tools {
			if tool.Name == name {
				return &mcpBinding{session: s, server: server, tool: tool}
			}
		}
	}
	return nil
}

// offered returns the tools that the session offers, in the order of its
// servers and their catalogs.
func (s *MCPSession) offered() []MCPTool {
	var tools []MCPTool
	for _, server := range s.servers {
		tools = append(tools, server.tools...)
	}
	return tools
}

// admit counts a call against the budget, and reports whether it is within
// the budget.
func (s *MCPSession) admit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.calls > mcpBudget {
		s.past++
		return false
	}
	return true
}

// jsonObject reports whether text is a JSON object.
func jsonObject(text string) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal([]byte(text), &object) == nil && object != nil
}

// decide returns the result of a call and its verdict: the first refusal
// in the order of Spec 095 Credentials, or the server's answer.
func (s *MCPSession) decide(ctx context.Context, b *mcpBinding, args string, resultMax int) (string, mcpVerdict, error) {
	if !s.admit() {
		return "", mcpVerdict{outcome: mcpBudgetExhausted}, budgetExhausted()
	}
	if len(args) > mcpMaxArguments {
		return "", mcpVerdict{outcome: runctx.MCPRequestTooLarge}, refusal(runctx.MCPRequestTooLarge, fmt.Sprintf("the arguments are over %d MiB", mcpMaxArguments>>20))
	}
	if args != "" && !jsonObject(args) {
		return "", mcpVerdict{outcome: mcpInvalidArguments}, refusal(mcpInvalidArguments, "the arguments are not a JSON object")
	}
	if !b.tool.Unattended {
		return "", mcpVerdict{outcome: runctx.MCPApprovalRequired}, refusal(runctx.MCPApprovalRequired,
			fmt.Sprintf("the tool %q of connection %q is a write tool that unattended does not name", b.tool.Tool.Name, b.server.conn.Name))
	}
	ctx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()
	server := b.server
	select {
	case server.turn <- struct{}{}:
		defer func() { <-server.turn }()
	case <-ctx.Done():
		return "", mcpVerdict{outcome: runctx.MCPUpstreamUnavailable}, refusal(runctx.MCPUpstreamUnavailable, "the call did not start in time")
	}
	if err := s.check(ctx, server, b.tool); err != nil {
		var cerr *runctx.MCPCallError
		errors.As(err, &cerr)
		return "", mcpVerdict{outcome: cerr.Outcome}, err
	}
	if args == "" {
		args = "{}"
	}
	res, err := s.gateway.Call(ctx, server.conn, server.generation, b.tool.Tool.Name, json.RawMessage(args))
	if err != nil {
		var cerr *runctx.MCPCallError
		return "", mcpVerdict{outcome: s.failed(server, err), sent: errors.As(err, &cerr) && cerr.Dispatched}, err
	}
	text := res.Text
	limit := resultMax
	if res.IsError && limit > 0 {
		// The model gets an error after errorPrefix.
		limit = max(limit-len(errorPrefix), 1)
	}
	if len(res.Structured) > 0 {
		if limit > 0 && len(res.Structured) > limit {
			return "", mcpVerdict{outcome: runctx.MCPResultTooLarge, sent: true}, refusal(runctx.MCPResultTooLarge,
				fmt.Sprintf("the structuredContent of the result is over the result limit of %d bytes", resultMax))
		}
		// The text is cut, never the JSON, which then stays valid.
		if limit > 0 {
			if room := limit - len(res.Structured) - 1; room > 0 {
				text = truncateToolText(text, room)
			} else {
				text = ""
			}
		}
		text = strings.TrimPrefix(text+"\n"+string(res.Structured), "\n")
	} else {
		text = truncateToolText(text, limit)
	}
	if res.IsError {
		if text == "" {
			text = mcpEmptyError
		}
		return "", mcpVerdict{outcome: mcpToolError, sent: true}, errors.New(text)
	}
	return text, mcpVerdict{outcome: mcpOK, sent: true}, nil
}

// check returns the refusal of a call of tool to server before it is sent,
// in the order of Spec 095 Credentials, as an *runctx.MCPCallError.
func (s *MCPSession) check(ctx context.Context, server *mcpServer, tool MCPTool) error {
	if server.lost != nil {
		return server.lost
	}
	if err := s.gateway.Check(ctx, server.conn, server.generation); err != nil {
		return s.lose(server, err)
	}
	now := s.now()
	if now.Sub(server.checkedAt) >= mcpRecheck {
		server.checkedAt = now
		s.refresh(ctx, server)
		// A listing can change the connection, as a 401 does.
		if err := s.gateway.Check(ctx, server.conn, server.generation); err != nil {
			return s.lose(server, err)
		}
		now = s.now()
	}
	switch {
	case server.changed[tool.Tool.Name]:
		return refusal(mcpToolChanged, fmt.Sprintf("the tool %q of connection %q changed on the server since the attempt started", tool.Tool.Name, server.conn.Name))
	case server.stopped:
		return &runctx.MCPCallError{Outcome: runctx.MCPRateLimited, Text: "the server asked to wait past the step's time, so it is stopped for the step", RetryAfter: server.advertised(now)}
	case now.Before(server.holdUntil):
		return &runctx.MCPCallError{Outcome: runctx.MCPRateLimited, Text: "the server asked to wait before the next call", RetryAfter: server.retryAfter}
	case server.stale && now.Sub(server.listedAt) > mcpCatalogMaxAge:
		return refusal(mcpCatalogUnavailable, fmt.Sprintf("the tools of connection %q could not be read again", server.conn.Name))
	}
	return nil
}

// refresh reads server's catalog again, and blocks each pinned tool that
// it lacks or lists with another hash. A failed read keeps the catalog.
func (s *MCPSession) refresh(ctx context.Context, server *mcpServer) {
	catalog, err := s.gateway.Tools(ctx, server.conn)
	if err != nil {
		server.stale = true
		return
	}
	server.stale = false
	server.listedAt = catalog.ListedAt
	for _, pinned := range server.tools {
		hash, listed := "", false
		for _, tool := range catalog.Tools {
			if tool.Name == pinned.Tool.Name {
				hash, listed = tool.Hash, true
				break
			}
		}
		if !listed || hash != pinned.Tool.Hash {
			server.changed[pinned.Tool.Name] = true
		}
	}
}

// failed returns the outcome of a call that err ended, and keeps what
// holds for the server's later calls.
func (s *MCPSession) failed(server *mcpServer, err error) runctx.MCPOutcome {
	var cerr *runctx.MCPCallError
	if !errors.As(err, &cerr) {
		return runctx.MCPUpstreamError
	}
	if cerr.Outcome == runctx.MCPRateLimited {
		s.hold(server, cerr)
	}
	_ = s.lose(server, err)
	return cerr.Outcome
}

// lose keeps err when it is a connection_changed or reconnect_required,
// which holds for the rest of the attempt, and returns it as an
// *runctx.MCPCallError.
func (s *MCPSession) lose(server *mcpServer, err error) error {
	var cerr *runctx.MCPCallError
	if !errors.As(err, &cerr) {
		return refusal(runctx.MCPUpstreamUnavailable, fmt.Sprintf("connection %q could not be checked", server.conn.Name))
	}
	if cerr.Outcome == runctx.MCPConnectionChanged || cerr.Outcome == runctx.MCPReconnectRequired {
		server.lost = cerr
	}
	return cerr
}

// hold holds server until the RetryAt of cerr, a rate_limited answer,
// which sets it only for a valid Retry-After. A Retry-After past the
// step's time or past 15 minutes stops the server for the step.
func (s *MCPSession) hold(server *mcpServer, cerr *runctx.MCPCallError) {
	until := cerr.RetryAt
	if until.IsZero() {
		return
	}
	if until.Sub(s.now()) > mcpMaxHold || (!s.deadline.IsZero() && until.After(s.deadline)) {
		server.stopped = true
	}
	if until.After(server.holdUntil) {
		server.holdUntil, server.retryAfter = until, cerr.RetryAfter
	}
}

// advertised returns the Retry-After of the hold while its time has not
// passed.
func (server *mcpServer) advertised(now time.Time) string {
	if now.Before(server.holdUntil) {
		return server.retryAfter
	}
	return ""
}

// mcpErrorText returns the text of err, a failed call, that the model gets:
// its outcome and text, and the Retry-After of rate_limited.
func mcpErrorText(err error) string {
	var cerr *runctx.MCPCallError
	if errors.As(err, &cerr) && cerr.RetryAfter != "" {
		return cerr.Error() + "; retry after " + cerr.RetryAfter
	}
	return err.Error()
}

// budgetExhausted is the refusal of a call past the budget.
func budgetExhausted() *runctx.MCPCallError {
	return refusal(mcpBudgetExhausted, fmt.Sprintf("the attempt made the %d calls that the gateway allows", mcpBudget))
}

func refusal(outcome runctx.MCPOutcome, text string) *runctx.MCPCallError {
	return &runctx.MCPCallError{Outcome: outcome, Text: text}
}
