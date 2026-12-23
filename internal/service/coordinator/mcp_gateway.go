// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/mcpclient/mcpprobe"
	"github.com/dagucloud/dagu/v2/internal/connection/toolcatalog"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	"github.com/dagucloud/dagu/v2/internal/spec"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// Spec 095, "On a Worker". The coordinator holds the credentials of the MCP
// servers of the steps on workers: it checks the caller, the lease of the
// attempt, and the step's mcp_servers, and lists and calls through the
// gateway of a local run, which removes every stored value from what the
// worker gets.

const (
	mcpDenied = "mcp gateway access denied"
	// MaxMCPCallBytes bounds the request of a call, which a worker does not
	// send above it.
	MaxMCPCallBytes = 1 << 20
	// mcpAttemptCheck is how often the lease of an attempt with gateway
	// state is read, to free the state once the lease is gone.
	mcpAttemptCheck = 5 * time.Minute
	// mcpPageBytes bounds a page of a listing.
	mcpPageBytes = 4 << 20
	// mcpCallTimeout bounds a call at the coordinator.
	mcpCallTimeout = 35 * time.Second
	// mcpReplyBytes bounds the answer of a call.
	mcpReplyBytes = 8 << 20
	// mcpStartWait bounds the wait of a request for the report that its
	// step runs, and mcpStartPoll is how often the status is read meanwhile.
	mcpStartWait = 10 * time.Second
	mcpStartPoll = 250 * time.Millisecond
	// mcpLeaseCheckTimeout bounds each lease read of mcpAttemptCheck.
	mcpLeaseCheckTimeout = 10 * time.Second
)

// MCPGatewayClient carries the listings and calls of the MCP gateway of a
// run on a worker to the coordinator.
type MCPGatewayClient interface {
	// ListMCPTools sends req to owner, or to any coordinator when owner is
	// empty. An error from the coordinator keeps its gRPC status.
	ListMCPTools(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error)
	// CallMCPTool sends req to owner, or to any coordinator when owner is
	// empty, and to no other coordinator once one may have received it.
	CallMCPTool(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error)
}

var _ MCPGatewayClient = (*clientImpl)(nil)

func (cli *clientImpl) ListMCPTools(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error) {
	var resp *coordinatorv1.ListMCPToolsResponse
	err := cli.callMCP(ctx, owner, false, func(ctx context.Context, client coordinatorv1.CoordinatorServiceClient) error {
		var err error
		resp, err = client.ListMCPTools(ctx, req)
		return err
	})
	return resp, err
}

func (cli *clientImpl) CallMCPTool(ctx context.Context, owner serviceregistry.HostInfo, req *coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
	var resp *coordinatorv1.CallMCPToolResponse
	err := cli.callMCP(ctx, owner, true, func(ctx context.Context, client coordinatorv1.CoordinatorServiceClient) error {
		var err error
		resp, err = client.CallMCPTool(ctx, req)
		return err
	})
	return resp, err
}

// errMCPCallSent ends a call that a coordinator may have received, so no
// other coordinator gets it again.
var errMCPCallSent = errors.New("the coordinator did not answer the call")

// callMCP runs send on owner, or on any coordinator when owner is empty.
// With once, send runs at most once, since a tool call can have an effect.
func (cli *clientImpl) callMCP(ctx context.Context, owner serviceregistry.HostInfo, once bool, send func(context.Context, coordinatorv1.CoordinatorServiceClient) error) error {
	if !emptyCoordinatorOwner(owner) && !completeCoordinatorOwner(owner) {
		return fmt.Errorf("mcp gateway owner coordinator endpoint is incomplete")
	}
	sent := false
	call := func(ctx context.Context, _ serviceregistry.HostInfo, client *client) error {
		if once && sent {
			return errMCPCallSent
		}
		sent = true
		return send(ctx, client.client)
	}
	if completeCoordinatorOwner(owner) {
		// The call runs on ctx, not on a share of its deadline per member.
		return cli.callOwner(ctx, owner, true, call)
	}
	members, err := cli.getCoordinatorMembers(ctx)
	if err != nil {
		return err
	}
	return cli.attemptCall(ctx, members, call)
}

// mcpAuth is a listing or a call that passed the checks of the coordinator.
type mcpAuth struct {
	id      relayIdentity
	lease   *dispatch.DAGRunLease
	attempt dagrun.Attempt
	dag     *ir.DAG
	conn    *connection.Connection
	// entries are the entries of mcp_servers that name conn in each step of
	// the DAG with the step's name.
	entries []ir.MCPServer
}

func mcpIdentity(caller *coordinatorv1.MCPCaller) relayIdentity {
	return relayIdentity{
		workerID: caller.GetWorkerId(), attemptKey: caller.GetAttemptKey(), attemptID: caller.GetAttemptId(),
		claimToken: caller.GetClaimToken(), dagName: caller.GetDagName(), stepName: caller.GetStepName(),
	}
}

// ListMCPTools answers one page of the tools of a connection that the
// caller's step names in mcp_servers: those that every step of the name
// offers. A failure is an MCPGatewayError of the answer.
func (h *Handler) ListMCPTools(ctx context.Context, req *coordinatorv1.ListMCPToolsRequest) (*coordinatorv1.ListMCPToolsResponse, error) {
	ctx, auth, refusal := h.authorizeMCP(ctx, mcpIdentity(req.GetCaller()), req.GetConnection(), "")
	if refusal != nil {
		return &coordinatorv1.ListMCPToolsResponse{Error: refusal}, nil
	}
	server, release := h.mcpServer(auth)
	defer release()
	catalog, err := server.attempt.Tools(ctx, auth.conn)
	if err != nil {
		return &coordinatorv1.ListMCPToolsResponse{Error: mcpFailure(err, "")}, nil
	}
	tools, refusal := mcpOffered(auth, catalog)
	if refusal != nil {
		return &coordinatorv1.ListMCPToolsResponse{Error: refusal}, nil
	}
	var account string
	if req.GetCursor() == "" {
		// A connection changed since the listing fails its calls, so its
		// account is left out rather than failing the listing.
		account, _ = server.attempt.Account(ctx, auth.conn, catalog.Generation)
	}
	return mcpPage(auth.conn, catalog, tools, account, req.GetCursor()), nil
}

// mcpOffered returns the tools of catalog that every entry of auth offers,
// each unattended when every entry lets it run unattended, since a request
// cannot tell which step of the name sent it. A name that an entry gives
// and catalog lacks, or that another entry does not offer, fails the
// listing, as the step's own check at its start would.
func mcpOffered(auth *mcpAuth, catalog *connection.Catalog) ([]*coordinatorv1.MCPTool, *coordinatorv1.MCPGatewayError) {
	offers := func(e ir.MCPServer, name string) bool { return e.Tools == nil || slices.Contains(e.Tools, name) }
	for _, entry := range auth.entries {
		for _, name := range slices.Concat(entry.Tools, entry.Unattended) {
			if !slices.ContainsFunc(catalog.Tools, func(t connection.Tool) bool { return t.Name == name }) {
				return nil, mcpStartError("mcp_servers: connection %q lists no tool %q", auth.conn.Name, name)
			}
			if slices.ContainsFunc(auth.entries, func(e ir.MCPServer) bool { return !offers(e, name) }) {
				return nil, mcpStartError("mcp_servers: the steps named %q do not all offer the tool %q of connection %q; give each step a name of its own",
					auth.id.stepName, name, auth.conn.Name)
			}
		}
	}
	var tools []*coordinatorv1.MCPTool
	for _, tool := range catalog.Tools {
		if slices.ContainsFunc(auth.entries, func(e ir.MCPServer) bool { return !offers(e, tool.Name) }) {
			continue
		}
		tools = append(tools, &coordinatorv1.MCPTool{
			Name: tool.Name, Description: tool.Description,
			InputSchema: tool.InputSchema, Annotations: tool.Annotations, Hash: tool.Hash,
			Unattended: !slices.ContainsFunc(auth.entries, func(e ir.MCPServer) bool { return !slices.Contains(e.Unattended, tool.Name) }),
		})
	}
	return tools, nil
}

// mcpPage returns the page of tools, those of catalog that the step offers,
// that cursor starts, or a restart when cursor comes from another catalog
// of conn. The first page carries account. The encoded page stays within
// mcpPageBytes; a page whose fields or first tool cannot fit fails the
// listing.
func mcpPage(conn *connection.Connection, catalog *connection.Catalog, tools []*coordinatorv1.MCPTool, account, cursor string) *coordinatorv1.ListMCPToolsResponse {
	revision := fmt.Sprintf("%s/%d/%d", conn.ID, catalog.Generation, catalog.ListedAt.UnixNano())
	start := 0
	if cursor != "" {
		rev, offset, ok := strings.Cut(cursor, "@")
		n, err := strconv.Atoi(offset)
		if !ok || rev != revision || err != nil || n <= 0 || n > len(tools) {
			return &coordinatorv1.ListMCPToolsResponse{Restart: true}
		}
		start = n
	}
	resp := &coordinatorv1.ListMCPToolsResponse{
		ConnectionId: conn.ID,
		Generation:   catalog.Generation,
		AgeMs:        max(time.Since(catalog.ListedAt).Milliseconds(), 0),
		Account:      account,
		// The longest cursor, so that the size below counts it.
		NextCursor: revision + "@" + strconv.Itoa(len(tools)),
	}
	tooLarge := func(what string) *coordinatorv1.ListMCPToolsResponse {
		return &coordinatorv1.ListMCPToolsResponse{Error: mcpRefusal(runctx.MCPResultTooLarge,
			"%s of connection %q does not fit in a page of %d MiB", what, conn.Name, mcpPageBytes>>20)}
	}
	size := proto.Size(resp)
	if size > mcpPageBytes {
		return tooLarge("the account")
	}
	for i := start; i < len(tools); i++ {
		// A tool adds its encoding, a tag, and its length.
		add := protowire.SizeTag(2) + protowire.SizeBytes(proto.Size(tools[i]))
		if size+add > mcpPageBytes {
			if i == start {
				return tooLarge(fmt.Sprintf("the tool %q", tools[i].GetName()))
			}
			resp.NextCursor = revision + "@" + strconv.Itoa(i)
			return resp
		}
		size += add
		resp.Tools = append(resp.Tools, tools[i])
	}
	resp.NextCursor = ""
	return resp
}

// CallMCPTool sends one tool call of the caller's step to the server of a
// connection that the step names in mcp_servers, and answers its result, or
// only checks the connection. Each call has a line in the process log.
func (h *Handler) CallMCPTool(ctx context.Context, req *coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, error) {
	if req.GetCheckOnly() {
		return h.checkMCPConnection(ctx, req), nil
	}
	start := time.Now()
	resp, auth := h.callMCPTool(ctx, req)
	outcome := "ok"
	switch {
	case resp.GetError() != nil:
		outcome = resp.GetError().GetOutcome()
	case resp.GetIsError():
		outcome = "tool_error"
	}
	id := mcpIdentity(req.GetCaller())
	var runID string
	if auth != nil {
		runID = auth.lease.DAGRun.ID
	}
	logger.Info(ctx, "MCP gateway call",
		slog.String("action", "mcp_gateway_call"),
		tag.RunID(runID),
		tag.DAG(id.dagName),
		tag.Step(id.stepName),
		tag.WorkerID(id.workerID),
		slog.String("connection", req.GetConnection()),
		tag.Tool(req.GetTool()),
		slog.String("outcome", outcome),
		slog.Int64("ms", time.Since(start).Milliseconds()),
		slog.Int("requestBytes", len(req.GetArguments())),
		slog.Int("resultBytes", proto.Size(resp)))
	return resp, nil
}

// checkMCPConnection answers whether the connection of req and its
// generation still hold, reading the stored state and sending nothing.
func (h *Handler) checkMCPConnection(ctx context.Context, req *coordinatorv1.CallMCPToolRequest) *coordinatorv1.CallMCPToolResponse {
	refuse := func(err *coordinatorv1.MCPGatewayError) *coordinatorv1.CallMCPToolResponse {
		return &coordinatorv1.CallMCPToolResponse{Error: err}
	}
	ctx, auth, refusal := h.authorizeMCP(ctx, mcpIdentity(req.GetCaller()), req.GetConnection(), req.GetConnectionId())
	if refusal != nil {
		return refuse(refusal)
	}
	server, release := h.mcpServer(auth)
	defer release()
	if err := server.attempt.Check(ctx, auth.conn, req.GetGeneration()); err != nil {
		return refuse(mcpFailure(err, runctx.MCPUpstreamUnavailable))
	}
	return &coordinatorv1.CallMCPToolResponse{}
}

// callMCPTool runs a call, and returns its answer and, once the call passed
// the checks of the caller, what they found.
func (h *Handler) callMCPTool(ctx context.Context, req *coordinatorv1.CallMCPToolRequest) (*coordinatorv1.CallMCPToolResponse, *mcpAuth) {
	refuse := func(err *coordinatorv1.MCPGatewayError) *coordinatorv1.CallMCPToolResponse {
		return &coordinatorv1.CallMCPToolResponse{Error: err}
	}
	if proto.Size(req) > MaxMCPCallBytes {
		return refuse(mcpRefusal(runctx.MCPRequestTooLarge, "the call is over %d MiB", MaxMCPCallBytes>>20)), nil
	}
	ctx, auth, refusal := h.authorizeMCP(ctx, mcpIdentity(req.GetCaller()), req.GetConnection(), req.GetConnectionId())
	if refusal != nil {
		return refuse(refusal), nil
	}
	tool := req.GetTool()
	// Each step of the name allows the tool, since the request cannot tell
	// which one sent it. Every tool of an mcp connection is a write tool.
	if slices.ContainsFunc(auth.entries, func(e ir.MCPServer) bool { return e.Tools != nil && !slices.Contains(e.Tools, tool) }) {
		return refuse(mcpRefusal(runctx.MCPToolNotOffered, "the step %q does not offer the tool %q of connection %q", auth.id.stepName, tool, auth.conn.Name)), auth
	}
	if slices.ContainsFunc(auth.entries, func(e ir.MCPServer) bool { return !slices.Contains(e.Unattended, tool) }) {
		return refuse(mcpRefusal(runctx.MCPApprovalRequired,
			"the tool %q of connection %q is a write tool that unattended does not name", tool, auth.conn.Name)), auth
	}
	server, release := h.mcpServer(auth)
	defer release()

	ctx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()
	var ended atomic.Bool
	go h.watchMCPCall(ctx, auth, &ended, cancel)
	select {
	case server.turn <- struct{}{}:
		defer func() { <-server.turn }()
	case <-ctx.Done():
		return refuse(mcpEndedCall(&ended)), auth
	}
	// A call that waited for its turn is checked again before it is sent.
	if err := h.recheckMCP(ctx, auth); err != nil {
		return refuse(mcpStatusRefusal(err)), auth
	}
	generation := req.GetGeneration()
	err := server.attempt.Check(ctx, auth.conn, generation)
	var res *runctx.MCPResult
	if err == nil {
		res, err = server.attempt.Call(ctx, auth.conn, generation, tool, req.GetArguments())
	}
	switch {
	case ended.Load():
		return refuse(mcpEndedCall(&ended)), auth
	case err != nil:
		return refuse(mcpFailure(err, runctx.MCPUpstreamUnavailable)), auth
	}
	resp := &coordinatorv1.CallMCPToolResponse{Text: res.Text, StructuredContent: res.Structured, IsError: res.IsError}
	if proto.Size(resp) > mcpReplyBytes {
		return refuse(mcpRefusal(runctx.MCPResultTooLarge, "the result is over %d MiB", mcpReplyBytes>>20)), auth
	}
	return resp, auth
}

// mcpEndedCall is the refusal of a call that ended because a check of its
// attempt failed while it ran, or that did not start in time.
func mcpEndedCall(ended *atomic.Bool) *coordinatorv1.MCPGatewayError {
	if ended.Load() {
		return mcpRefusal(runctx.MCPConnectionForbidden, "%s: the lease of the attempt, the attempt, or the step ended during the call", mcpDenied)
	}
	return mcpRefusal(runctx.MCPUpstreamUnavailable, "the call did not start in time")
}

func mcpConnectionChanged(name string) *coordinatorv1.MCPGatewayError {
	return mcpRefusal(runctx.MCPConnectionChanged,
		"connection %q was rotated, reconnected, removed, or replaced since the attempt started", name)
}

// watchMCPCall checks the lease, the attempt, and the step of a call again
// at each interval while it runs, and ends it when a check refuses them, or
// when relayTransientChecks checks in a row fail with an error of the
// storage. The attempt's state, with the tokens that it keeps removed, is
// freed only once the lease is gone, so a failed read never drops it.
func (h *Handler) watchMCPCall(ctx context.Context, auth *mcpAuth, ended *atomic.Bool, cancel context.CancelFunc) {
	interval := h.relayRecheckInterval
	if interval <= 0 {
		interval = defaultRelayRecheckInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := h.recheckMCP(ctx, auth)
			if err == nil || ctx.Err() != nil {
				failures = 0
				continue
			}
			if transientRelayCheck(err) {
				if failures++; failures < relayTransientChecks {
					continue
				}
			}
			logger.Warn(ctx, "MCP gateway call ended: a check of its attempt failed", tag.AttemptKey(auth.id.attemptKey), tag.Error(err))
			ended.Store(true)
			cancel()
			if h.mcpLeaseGone(auth.id.attemptKey) {
				h.mcpAttempts.end(auth.id.attemptKey)
			}
			return
		}
	}
}

// recheckMCP runs the checks of the lease, the attempt, and the step again,
// with the attempt and the DAG that the call was authorized with.
func (h *Handler) recheckMCP(ctx context.Context, auth *mcpAuth) error {
	if _, err := h.mcpLease(ctx, auth.id); err != nil {
		return err
	}
	runStatus, err := relayAttemptStatus(ctx, auth.attempt, mcpDenied)
	if err != nil {
		return err
	}
	if running, _ := mcpStepState(auth.dag, runStatus, auth.id.stepName); !running {
		return mcpStepNotRunning(auth.id.stepName)
	}
	return nil
}

// mcpStepState reports whether a step of the attempt's DAG named name runs
// by runStatus, and, when none does, whether one can still start: a step
// or a handler that the status lacks or has not started, one that waits to
// retry, or an action of an agent DAG, which its agent can run again. A
// foreach body records its items on the worker alone, so a step of a body
// runs while the foreach step that holds it runs. Any step can still start in
// an attempt that no worker reported.
func mcpStepState(dag *ir.DAG, runStatus *ir.DAGRunStatus, name string) (running, pending bool) {
	if !reportedByWorker(runStatus) {
		return false, true
	}
	pending = dag.IsAgent() && slices.ContainsFunc(dag.Steps, func(s ir.Step) bool { return s.Name == name })
	found := false
	nodes := append(slices.Clone(runStatus.Nodes),
		runStatus.OnInit, runStatus.OnSuccess, runStatus.OnFailure, runStatus.OnAbort, runStatus.OnExit, runStatus.OnWait)
	for _, node := range nodes {
		if node == nil || node.Step.Name != name && !foreachHolds(node.Step, name) {
			continue
		}
		found = true
		switch node.Status { //nolint:exhaustive // every other status is not running
		case ir.NodeRunning:
			return true, false
		case ir.NodeNotStarted, ir.NodeRetrying:
			pending = true
		}
	}
	return false, pending || !found
}

// foreachHolds reports whether step has a foreach body, at any depth, with
// a step named name.
func foreachHolds(step ir.Step, name string) bool {
	if step.Foreach == nil {
		return false
	}
	return slices.ContainsFunc(step.Foreach.Steps, func(s ir.Step) bool { return s.Name == name || foreachHolds(s, name) })
}

func mcpStepNotRunning(step string) error {
	return status.Errorf(codes.PermissionDenied, "%s: the attempt reports no running step %q", mcpDenied, step)
}

// awaitMCPStep returns nil once the attempt reports a running step of the
// name, waiting up to mcpStartWait for one that can still start, since a
// worker reports the start of a step after the step starts.
func (h *Handler) awaitMCPStep(ctx context.Context, auth *mcpAuth) error {
	deadline := time.Now().Add(h.mcpStartWait())
	for {
		runStatus, err := relayAttemptStatus(ctx, auth.attempt, mcpDenied)
		if err != nil {
			return err
		}
		running, pending := mcpStepState(auth.dag, runStatus, auth.id.stepName)
		switch {
		case running:
			return nil
		case !pending || !time.Now().Before(deadline):
			return mcpStepNotRunning(auth.id.stepName)
		}
		select {
		case <-ctx.Done():
			return status.Error(codes.Unavailable, ctx.Err().Error())
		case <-time.After(mcpStartPoll):
		}
	}
}

func (h *Handler) mcpStartWait() time.Duration {
	if h.mcpStepWait > 0 {
		return h.mcpStepWait
	}
	return mcpStartWait
}

// authorizeMCP runs the checks of Spec 095 "On a Worker" for a listing or a
// call of id's step on the connection connName. A call or a check names
// pinned, the ID of the connection that its attempt started with, and gets
// connection_changed once connName no longer resolves to it, before the
// checks of the connection that now has the name. It returns ctx
// addressing the attempt's namespace, or the refusal.
func (h *Handler) authorizeMCP(ctx context.Context, id relayIdentity, connName, pinned string) (context.Context, *mcpAuth, *coordinatorv1.MCPGatewayError) {
	if !h.connectionsEnabled {
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden,
			"connections are not enabled on the coordinator; set experimental_connections: true on it to use them")
	}
	if h.mcpGateway == nil || h.connectionStore == nil {
		return ctx, nil, mcpRefusal(runctx.MCPGatewayUnavailable, "the coordinator has no MCP gateway")
	}
	if id.stepName == "" || connName == "" {
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden, "%s: step_name and connection are required", mcpDenied)
	}
	lease, err := h.mcpLease(ctx, id)
	if err != nil {
		return ctx, nil, mcpStatusRefusal(err)
	}
	if ctx, err = h.inNamespace(ctx, lease.Namespace); err != nil {
		return ctx, nil, mcpStatusRefusal(err)
	}
	attempt, dag, err := h.mcpAttempt(ctx, lease)
	if err != nil {
		return ctx, nil, mcpStatusRefusal(err)
	}
	// The status of the attempt holds the steps of its own DAG only, so a
	// step of a child DAG uses the gateway only in an attempt of its own.
	if id.dagName != "" && id.dagName != dag.Name {
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden,
			"%s: only a step of the DAG %q of the attempt uses the MCP gateway; dispatch the child DAG %q to a worker of its own, such as with worker_selector",
			mcpDenied, dag.Name, id.dagName)
	}
	found, entries := spec.MCPServerSteps(dag, id.stepName, connName)
	switch {
	case !found:
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden, "%s: the DAG %q has no step %q", mcpDenied, dag.Name, id.stepName)
	case entries == nil:
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden,
			"%s: a step %q of the DAG %q does not name the connection %q in mcp_servers", mcpDenied, id.stepName, dag.Name, connName)
	}
	auth := &mcpAuth{id: id, lease: lease, attempt: attempt, dag: dag, entries: entries}
	if err := h.awaitMCPStep(ctx, auth); err != nil {
		return ctx, nil, mcpStatusRefusal(err)
	}
	owner, ok := h.connectionOwner(ctx, dag)
	if !ok {
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden, "connection %q: the DAG's workspace labels name no single valid workspace", connName)
	}
	conn, err := h.connectionStore.Get(ctx, connection.Key{Workspace: owner, Name: connName})
	switch {
	case pinned != "" && (errors.Is(err, connection.ErrNotFound) || err == nil && conn.ID != pinned):
		return ctx, nil, mcpConnectionChanged(connName)
	case errors.Is(err, connection.ErrNotFound):
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden, "connection %q does not resolve in the run's namespace", connName)
	case err != nil:
		return ctx, nil, mcpRefusal(runctx.MCPUpstreamUnavailable, "connection %q cannot be read", connName)
	case conn.Provider != connection.ProviderMCP:
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden, "connection %q is not an mcp connection", connName)
	}
	// The coordinator dials the server, so a resource on its own host is
	// refused here too, by its name; the dialer refuses it by its address.
	if err := conn.AdmitOnWorker(); err != nil {
		return ctx, nil, mcpRefusal(runctx.MCPConnectionForbidden, "%s", err.Error())
	}
	auth.conn = conn
	return ctx, auth, nil
}

// mcpAttempt returns the attempt of lease, of a status that the attempt can
// still change, and its DAG. It reads them from the gateway's state of the
// attempt, or from the attempt that the coordinator keeps open for the
// run's status writes. On a coordinator that has not opened the run, it
// opens the run's latest attempt as a status report of its worker does,
// once, and keeps it open for the later requests and reports.
func (h *Handler) mcpAttempt(ctx context.Context, lease *dispatch.DAGRunLease) (dagrun.Attempt, *ir.DAG, error) {
	if err := h.checkLeaseNamespace(ctx, lease); err != nil {
		return nil, nil, err
	}
	if attempt, dag := h.mcpAttempts.run(lease.AttemptKey); attempt != nil && attempt.ID() == lease.AttemptID {
		return attempt, dag, nil
	}
	attempt, err := h.openLeaseAttempt(ctx, lease)
	if err != nil {
		if errors.Is(err, dagrun.ErrDAGRunIDNotFound) || errors.Is(err, dagrun.ErrNoStatusData) || errors.Is(err, dagrun.ErrCorruptedStatusData) {
			return nil, nil, status.Error(codes.PermissionDenied, mcpDenied)
		}
		return nil, nil, status.Error(codes.Unavailable, err.Error())
	}
	if attempt.ID() != lease.AttemptID {
		return nil, nil, status.Error(codes.PermissionDenied, mcpDenied)
	}
	dag, err := h.authorizedDAG(ctx, attempt, "", mcpDenied)
	if err != nil {
		return nil, nil, err
	}
	return attempt, dag, nil
}

// openLeaseAttempt returns the open attempt of lease's run, opening the
// run's latest attempt under the run's lock when the coordinator has none.
func (h *Handler) openLeaseAttempt(ctx context.Context, lease *dispatch.DAGRunLease) (dagrun.Attempt, error) {
	key := h.runKey(ctx, lease.DAGRun.ID)
	h.attemptsMu.RLock()
	attempt := h.openAttempts[key]
	h.attemptsMu.RUnlock()
	if attempt != nil {
		return attempt, nil
	}
	held := h.runLocks.lock(key)
	defer h.runLocks.unlock(key, held)
	if !lease.Root.Zero() && lease.Root != lease.DAGRun {
		return h.getOrOpenSubLocked(ctx, lease.Root, lease.DAGRun.ID)
	}
	return h.getOrOpenRootLocked(ctx, lease.DAGRun.Name, lease.DAGRun.ID)
}

// mcpLease runs the identity checks 1 and 2 of Spec 094 for id: the caller
// proves the dispatch of the attempt and holds its fresh lease.
func (h *Handler) mcpLease(ctx context.Context, id relayIdentity) (*dispatch.DAGRunLease, error) {
	// Such a call is refused whatever the lease holds, so it is refused
	// before the lease is read and tells nothing about the attempt.
	if id.claimToken == "" && h.callerCertificate(ctx) == nil {
		return nil, status.Errorf(codes.PermissionDenied, "%s: a worker on the peer token must send the attempt's claim token", mcpDenied)
	}
	lease, err := h.heldLease(ctx, id.workerID, id.attemptKey, id.attemptID, mcpDenied)
	if err != nil {
		return nil, err
	}
	if !h.dispatchedToCaller(ctx, lease, id.claimToken) {
		return nil, status.Error(codes.PermissionDenied, mcpDenied)
	}
	return lease, nil
}

// mcpLeaseGone reports whether the lease of the attempt is gone.
func (h *Handler) mcpLeaseGone(attemptKey string) bool {
	if h.dagRunLeaseStore == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), mcpLeaseCheckTimeout)
	defer cancel()
	_, err := h.dagRunLeaseStore.Get(ctx, attemptKey)
	return errors.Is(err, dispatch.ErrDAGRunLeaseNotFound)
}

// mcpServer returns the state of auth's step with its connection, made on
// the first request of the attempt, and the func that ends its use.
func (h *Handler) mcpServer(auth *mcpAuth) (*mcpServer, func()) {
	return h.mcpAttempts.acquire(auth.id.attemptKey, mcpServerKey{step: auth.id.stepName, connection: auth.conn.Name},
		auth.attempt, auth.dag, func() runctx.MCPAttempt { return h.mcpGateway.Attempt(auth.id.stepName) })
}

// mcpServerKey names one step of an attempt with one connection.
type mcpServerKey struct {
	step       string
	connection string
}

// mcpServer is the gateway's attempt of one step with one connection, which
// keeps each token that it sent removed from its later answers. turn lets
// one call of the step to the server run at a time.
type mcpServer struct {
	attempt runctx.MCPAttempt
	turn    chan struct{}
}

// mcpAttemptState is the state of the gateway for one attempt: the attempt
// and the DAG that it serves, and its steps' servers.
type mcpAttemptState struct {
	run     dagrun.Attempt
	dag     *ir.DAG
	servers map[mcpServerKey]*mcpServer
	users   int
	ended   bool
	check   *time.Timer
}

// endServers ends the gateway's attempt of each server.
func (st *mcpAttemptState) endServers() {
	for _, server := range st.servers {
		server.attempt.End()
	}
}

// mcpAttempts holds the state of the gateway for each running attempt that
// uses it, from its first request until the attempt reports its end or its
// lease is found gone.
type mcpAttempts struct {
	mu   sync.Mutex
	open map[string]*mcpAttemptState
	// every overrides mcpAttemptCheck when positive.
	every time.Duration
	// leaseGone reports whether the lease of an attempt is gone.
	leaseGone func(attemptKey string) bool
}

func (s *mcpAttempts) interval() time.Duration {
	if s.every > 0 {
		return s.every
	}
	return mcpAttemptCheck
}

// acquire returns the server of key in the attempt, made with open on first
// use, and the func that ends the use.
func (s *mcpAttempts) acquire(attemptKey string, key mcpServerKey, run dagrun.Attempt, dag *ir.DAG, open func() runctx.MCPAttempt) (*mcpServer, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.open[attemptKey]
	if st == nil {
		if s.open == nil {
			s.open = make(map[string]*mcpAttemptState)
		}
		st = &mcpAttemptState{run: run, dag: dag, servers: make(map[mcpServerKey]*mcpServer)}
		s.open[attemptKey] = st
		st.check = time.AfterFunc(s.interval(), func() { s.expire(attemptKey, st) })
	}
	server := st.servers[key]
	if server == nil {
		server = &mcpServer{attempt: open(), turn: make(chan struct{}, 1)}
		st.servers[key] = server
	}
	st.users++
	var once sync.Once
	return server, func() { once.Do(func() { s.release(st) }) }
}

// release ends one use of st, and its servers once unused after the
// attempt ended.
func (s *mcpAttempts) release(st *mcpAttemptState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st.users--; st.users == 0 && st.ended {
		st.endServers()
	}
}

// expire ends the attempt when its lease is gone, and otherwise checks
// again after the interval.
func (s *mcpAttempts) expire(attemptKey string, st *mcpAttemptState) {
	if s.leaseGone(attemptKey) {
		s.end(attemptKey)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[attemptKey] == st {
		st.check = time.AfterFunc(s.interval(), func() { s.expire(attemptKey, st) })
	}
}

// run returns the attempt and the DAG of the attempt's state, or nil.
func (s *mcpAttempts) run(attemptKey string) (dagrun.Attempt, *ir.DAG) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st := s.open[attemptKey]; st != nil {
		return st.run, st.dag
	}
	return nil, nil
}

// end frees the state of the attempt, and ends its servers once unused.
func (s *mcpAttempts) end(attemptKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.open[attemptKey]
	if st == nil {
		return
	}
	delete(s.open, attemptKey)
	st.ended = true
	st.check.Stop()
	if st.users == 0 {
		st.endServers()
	}
}

// mcpRefusal returns the MCPGatewayError of outcome, whose message starts
// with the outcome and a colon.
func mcpRefusal(outcome runctx.MCPOutcome, format string, args ...any) *coordinatorv1.MCPGatewayError {
	return &coordinatorv1.MCPGatewayError{Outcome: string(outcome), Message: string(outcome) + ": " + fmt.Sprintf(format, args...)}
}

// mcpStartError returns the MCPGatewayError, of no outcome, that fails the
// step when it starts.
func mcpStartError(format string, args ...any) *coordinatorv1.MCPGatewayError {
	return &coordinatorv1.MCPGatewayError{Message: fmt.Sprintf(format, args...)}
}

// mcpStatusRefusal returns the refusal of a failed check whose error is a
// gRPC status: upstream_unavailable for an error of the storage, and
// connection_forbidden otherwise.
func mcpStatusRefusal(err error) *coordinatorv1.MCPGatewayError {
	message := status.Convert(err).Message()
	if transientRelayCheck(err) {
		return mcpRefusal(runctx.MCPUpstreamUnavailable, "the coordinator cannot check the attempt now: %s", message)
	}
	return mcpRefusal(runctx.MCPConnectionForbidden, "%s", message)
}

// mcpFailure returns the MCPGatewayError of err, a failed listing or call,
// with its text as it is. An error of no known outcome gets fallback.
func mcpFailure(err error, fallback runctx.MCPOutcome) *coordinatorv1.MCPGatewayError {
	out := &coordinatorv1.MCPGatewayError{Outcome: string(fallback), Message: err.Error()}
	var cerr *runctx.MCPCallError
	switch {
	case errors.As(err, &cerr):
		out.Outcome, out.RetryAfter, out.Dispatched = string(cerr.Outcome), cerr.RetryAfter, cerr.Dispatched
		if !cerr.RetryAt.IsZero() {
			out.RetryAfterMs = max(time.Until(cerr.RetryAt).Milliseconds(), 0)
		}
	case errors.Is(err, mcpprobe.ErrAddressRefused):
		return mcpRefusal(runctx.MCPConnectionForbidden,
			"the server has an address of the coordinator's host, which the coordinator does not dial")
	case toolcatalog.ConnectionChanged(err):
		out.Outcome = string(runctx.MCPConnectionChanged)
	case errors.Is(err, broker.ErrReconnectRequired):
		out.Outcome = string(runctx.MCPReconnectRequired)
	}
	if out.Outcome != "" && !strings.HasPrefix(out.Message, out.Outcome+":") {
		out.Message = out.Outcome + ": " + out.Message
	}
	return out
}

// DialMCPServer opens a connection of the MCP gateway to an MCP server, for
// the steps on workers. It dials only the addresses of the name that are
// not loopback or unspecified addresses, and fails with an error that wraps
// mcpprobe.ErrAddressRefused when the name has no other (Spec 095 "On a
// Worker").
func DialMCPServer(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ipNetwork := "ip"
	switch network {
	case "tcp4":
		ipNetwork = "ip4"
	case "tcp6":
		ipNetwork = "ip6"
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, ipNetwork, host)
	if err != nil {
		return nil, err
	}
	allowed := slices.DeleteFunc(addrs, func(a netip.Addr) bool {
		return a.Unmap().IsLoopback() || a.Unmap().IsUnspecified()
	})
	if len(allowed) == 0 {
		return nil, fmt.Errorf("%s: %w", host, mcpprobe.ErrAddressRefused)
	}
	var dialer net.Dialer
	var first error
	for _, a := range allowed {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(a.String(), port))
		if err == nil {
			return conn, nil
		}
		if first == nil {
			first = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, first
}
