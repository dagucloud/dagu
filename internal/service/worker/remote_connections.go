// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/oauthrefresh"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/proto/convert"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	rtagent "github.com/dagucloud/dagu/v2/internal/runtime/agent"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	"github.com/dagucloud/dagu/v2/internal/serviceregistry"
	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
)

// maxCachedConnectionTokens bounds the tokens one run keeps. A run asks
// only for the connections its DAG declares, so the bound is reached only
// by steps that name many resources; their tokens beyond it are not kept.
const maxCachedConnectionTokens = 64

// errCoordinatorUpgrade fails a token request to a coordinator that cannot
// answer it.
var errCoordinatorUpgrade = errors.New("the coordinator must be upgraded to hand out connection tokens to workers")

// remoteConnections checks and hands out the connections of one run on a
// worker through the coordinator (Spec 107 §Workers). It keeps each token
// it receives, as a run process does, until the token falls below the
// lifetime a caller asks for or is rejected, and then asks again. It never
// refreshes a token itself. It keeps the latest binding of each connection
// that an answer carried.
type remoteConnections struct {
	client coordinator.ConnectionTokenClient
	owner  serviceregistry.HostInfo
	run    coordinator.WorkerAttempt
	// claimToken is the claim token of the run's task, which proves to the
	// coordinator that the attempt was dispatched to this worker.
	claimToken string
	// inParentProcess marks the run of a child DAG in the process of its
	// parent, whose steps cannot use the MCP gateway.
	inParentProcess bool
	// servesMCP is set when the coordinator stated, with the task, that it
	// serves the MCP gateway of steps on workers.
	servesMCP bool
	// connectionsOff is set when this worker's experimental_connections is
	// off, which turns off every MCP server of its steps, inline ones too.
	connectionsOff bool
	now            func() time.Time

	mu    sync.Mutex
	gates map[tokenKey]*oauthrefresh.Gate
	// bindings holds a connection per name; the coordinator answers only
	// the connections the run's DAG declares.
	bindings map[string]*connection.Connection
	// accounts holds the account of each binding.
	accounts map[string]string
}

// tokenKey names the token of one connection at one resource.
type tokenKey struct {
	connection string
	resource   string
}

// coordinatorTTLMargin is asked for beyond a caller's minTTL. A kept
// token's lifetime counts from the request, less a second, so a token asked
// for at minTTL alone falls below it at once, and each later call would ask
// again for the same token.
const coordinatorTTLMargin = 2 * time.Second

// errChildMCPServers fails a step with mcp_servers in a child DAG that runs
// in the process of its parent on a worker (Spec 095 "On a Worker").
var errChildMCPServers = errors.New("connection_forbidden: a step with mcp_servers cannot run in a child DAG that runs in the process of its parent on a worker; dispatch the child DAG to a worker of its own, such as with worker_selector")

// errMCPCoordinatorUpgrade fails a step with mcp_servers under a
// coordinator that does not serve the MCP gateway of steps on workers.
var errMCPCoordinatorUpgrade = &runctx.MCPCallError{Outcome: runctx.MCPGatewayUnavailable,
	Text: "the coordinator does not serve the MCP gateway of steps on workers; upgrade the coordinator"}

// errNoModelRelay fails a model connection whose binding comes from a
// coordinator that does not relay the model requests of workers, so the step
// fails before any request and uses no other credential.
var errNoModelRelay = aigateway.Fail(aigateway.ReasonRelayUnavailable,
	"the coordinator does not relay the model requests of workers; upgrade the coordinator")

var (
	_ runtime.Connections        = (*remoteConnections)(nil)
	_ rtagent.ConnectionChecker  = (*remoteConnections)(nil)
	_ rtagent.ModelGatewaySource = (*remoteConnections)(nil)
	_ rtagent.MCPGatewaySource   = (*remoteConnections)(nil)
)

func newRemoteConnections(client coordinator.ConnectionTokenClient, owner serviceregistry.HostInfo, run coordinator.WorkerAttempt, claimToken string) *remoteConnections {
	return &remoteConnections{
		client:     client,
		owner:      owner,
		run:        run,
		claimToken: claimToken,
		now:        time.Now,
		gates:      make(map[tokenKey]*oauthrefresh.Gate),
		bindings:   make(map[string]*connection.Connection),
		accounts:   make(map[string]string),
	}
}

// Connection returns the binding of the connection named name, as the
// connection that Token takes: its name, provider, services, every host
// that may receive its token, its resource, whether it allows token
// export, and the protocols of a model connection. A binding an earlier
// answer carried is reused; otherwise a check-only request asks for it.
func (c *remoteConnections) Connection(ctx context.Context, name string) (*connection.Connection, error) {
	c.mu.Lock()
	conn, ok := c.bindings[name]
	c.mu.Unlock()
	if !ok {
		if _, err := c.call(ctx, &coordinatorv1.ResolveConnectionTokenRequest{Connection: name, CheckOnly: true}); err != nil {
			return nil, err
		}
		c.mu.Lock()
		conn = c.bindings[name]
		c.mu.Unlock()
	}
	// A coordinator that names no protocol of a model connection does not
	// relay its requests.
	if conn != nil && conn.Provider.HoldsModelKey() && conn.Model == nil {
		return nil, fmt.Errorf("connection %q: %w", name, errNoModelRelay)
	}
	return conn, nil
}

// InheritedConnection returns the binding of the DAG's llm.connection that
// harness.run attempts naming no connection can take, which the coordinator
// answers without admitting the DAG's other uses of it. The binding is not
// kept, so it never stands for one that admission passed.
func (c *remoteConnections) InheritedConnection(ctx context.Context, name string) (*connection.Connection, error) {
	resp, err := c.send(ctx, &coordinatorv1.ResolveConnectionTokenRequest{Connection: name, CheckOnly: true, Inherited: true})
	if err != nil {
		return nil, err
	}
	conn, err := bindingConnection(name, resp.GetBinding())
	if err != nil {
		return nil, err
	}
	if conn.Provider.HoldsModelKey() && conn.Model == nil {
		return nil, fmt.Errorf("connection %q: %w", name, errNoModelRelay)
	}
	return conn, nil
}

// ModelGateway returns the gateway of the run's model requests: the
// coordinator, which each request reaches over its own relay stream (Spec
// 094 "Where the Gateway Runs"). It is nil when the coordinator client has
// no relay call.
func (c *remoteConnections) ModelGateway(_, dagName string) runtime.ModelGateway {
	client, ok := c.client.(coordinator.ModelRelayClient)
	if !ok {
		return nil
	}
	return relayGateway{relay: coordinator.NewModelRelay(client, c.owner, c.run, c.claimToken), run: c.run, dagName: dagName}
}

// MCPGateway returns the MCP gateway of the run: the coordinator's, which
// holds the credentials, for the run of a dispatched attempt (Spec 095 "On a
// Worker"). Under a coordinator that does not serve it, and for a child DAG
// in the process of its parent, it refuses every connection. While the
// worker's connections are off, the run has none, so no step reaches an MCP
// server.
func (c *remoteConnections) MCPGateway() runtime.MCPGateway {
	if c.connectionsOff {
		return nil
	}
	if c.inParentProcess {
		return refusedMCPGateway{err: errChildMCPServers}
	}
	client, ok := c.client.(coordinator.MCPGatewayClient)
	if !ok || !c.servesMCP {
		return refusedMCPGateway{err: errMCPCoordinatorUpgrade}
	}
	return &remoteMCPGateway{conns: c, client: client}
}

// refusedMCPGateway is an MCP gateway, and each of its attempts, that fails
// every step with err.
type refusedMCPGateway struct{ err error }

func (g refusedMCPGateway) Admit(context.Context) error { return g.err }

func (g refusedMCPGateway) Attempt(string) runtime.MCPAttempt { return g }

func (refusedMCPGateway) End() {}

func (g refusedMCPGateway) Tools(context.Context, *connection.Connection) (*connection.Catalog, error) {
	return nil, g.err
}

func (g refusedMCPGateway) Account(context.Context, *connection.Connection, int64) (string, error) {
	return "", g.err
}

func (g refusedMCPGateway) Check(context.Context, *connection.Connection, int64) error {
	return g.err
}

func (g refusedMCPGateway) Call(context.Context, *connection.Connection, int64, string, json.RawMessage) (*runtime.MCPResult, error) {
	return nil, g.err
}

// maxMCPListRestarts bounds how often a listing starts again because the
// catalog changed between its pages.
const maxMCPListRestarts = 3

// remoteMCPGateway is the MCP gateway of a run on a worker. The worker
// applies the policy of each step, and the coordinator lists the tools and
// calls the servers, so no credential reaches the worker.
type remoteMCPGateway struct {
	conns  *remoteConnections
	client coordinator.MCPGatewayClient
}

func (*remoteMCPGateway) Admit(context.Context) error { return nil }

func (g *remoteMCPGateway) Attempt(step string) runtime.MCPAttempt {
	return &remoteMCPAttempt{gateway: g, step: step, pins: make(map[string]remoteMCPPin)}
}

// remoteMCPAttempt is the gateway of one attempt of a step on a worker.
type remoteMCPAttempt struct {
	gateway *remoteMCPGateway
	step    string

	mu sync.Mutex
	// pins holds, by connection name, the catalog that the attempt started
	// with.
	pins map[string]remoteMCPPin
}

var _ runctx.MCPAttendedTools = (*remoteMCPAttempt)(nil)

// remoteMCPPin is the connection and the credential generation of the
// catalog that an attempt started with, the account that the coordinator
// listed with it, the tools of the last listing that need an approval, and
// lost, the outcome that holds for the rest of the attempt once a listing
// or a check showed that the connection changed.
type remoteMCPPin struct {
	id         string
	generation int64
	account    string
	attended   map[string]bool
	lost       *runctx.MCPCallError
}

// remoteMCPListing is a catalog as the coordinator listed it, of the
// connection with the ID id, and the account of its credential.
type remoteMCPListing struct {
	catalog  *connection.Catalog
	id       string
	account  string
	attended map[string]bool
}

func (a *remoteMCPAttempt) caller() *coordinatorv1.MCPCaller {
	c := a.gateway.conns
	return &coordinatorv1.MCPCaller{
		WorkerId: c.run.WorkerID, AttemptKey: c.run.AttemptKey, AttemptId: c.run.AttemptID,
		ClaimToken: c.claimToken, DagName: c.run.DAGName, StepName: a.step,
	}
}

// Tools lists conn's catalog through the coordinator, page by page. The
// first listing of the attempt pins the connection and its generation; a
// later one that shows another, or fails with connection_changed or
// reconnect_required, makes Check fail.
func (a *remoteMCPAttempt) Tools(ctx context.Context, conn *connection.Connection) (*connection.Catalog, error) {
	listing, err := a.list(ctx, conn.Name)
	a.mu.Lock()
	defer a.mu.Unlock()
	pin, pinned := a.pins[conn.Name]
	switch {
	case err != nil:
		if pinned {
			a.lose(conn.Name, pin, err)
		}
		return nil, err
	case !pinned:
		pin = remoteMCPPin{id: listing.id, generation: listing.catalog.Generation, account: listing.account}
	case pin.id != listing.id || pin.generation != listing.catalog.Generation:
		pin.lost = &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged,
			Text: fmt.Sprintf("connection %q was rotated, reconnected, removed, or replaced since the attempt started", conn.Name)}
	}
	pin.attended = listing.attended
	a.pins[conn.Name] = pin
	return listing.catalog, nil
}

// lose keeps err in pin when it is a connection_changed or
// reconnect_required, which holds for the rest of the attempt. The caller
// holds a.mu.
func (a *remoteMCPAttempt) lose(name string, pin remoteMCPPin, err error) {
	var cerr *runctx.MCPCallError
	if errors.As(err, &cerr) && (cerr.Outcome == runctx.MCPConnectionChanged || cerr.Outcome == runctx.MCPReconnectRequired) {
		pin.lost = cerr
		a.pins[name] = pin
	}
}

// Attended reports whether the coordinator's last listing of conn showed
// tool as one that some step of the name does not let run unattended.
func (a *remoteMCPAttempt) Attended(conn *connection.Connection, tool string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pins[conn.Name].attended[tool]
}

// list reads every page of the catalog of the connection named name, and
// starts again when the catalog changes between pages.
func (a *remoteMCPAttempt) list(ctx context.Context, name string) (*remoteMCPListing, error) {
	for restarts := 0; ; restarts++ {
		listing, restart, err := a.listOnce(ctx, name)
		if !restart {
			return listing, err
		}
		if restarts == maxMCPListRestarts {
			return nil, &runctx.MCPCallError{Outcome: runctx.MCPUpstreamUnavailable,
				Text: fmt.Sprintf("the tools of connection %q changed during each of %d listings", name, maxMCPListRestarts+1)}
		}
	}
}

func (a *remoteMCPAttempt) listOnce(ctx context.Context, name string) (*remoteMCPListing, bool, error) {
	c := a.gateway.conns
	var listing *remoteMCPListing
	cursor := ""
	for {
		resp, err := a.gateway.client.ListMCPTools(ctx, c.owner, &coordinatorv1.ListMCPToolsRequest{
			Caller: a.caller(), Connection: name, Cursor: cursor,
		})
		switch {
		case err != nil:
			return nil, false, mcpRPCError(err)
		case resp.GetError() != nil:
			return nil, false, mcpGatewayError(resp.GetError(), c.now())
		case resp.GetRestart():
			return nil, true, nil
		}
		if listing == nil {
			listing = &remoteMCPListing{
				id: resp.GetConnectionId(),
				catalog: &connection.Catalog{
					Generation: resp.GetGeneration(),
					ListedAt:   c.now().Add(-time.Duration(resp.GetAgeMs()) * time.Millisecond),
				},
				account:  resp.GetAccount(),
				attended: make(map[string]bool),
			}
			if account := resp.GetAccount(); account != "" {
				c.mu.Lock()
				c.accounts[name] = account
				c.mu.Unlock()
			}
		}
		for _, tool := range resp.GetTools() {
			listing.catalog.Tools = append(listing.catalog.Tools, connection.Tool{
				Name: tool.GetName(), Description: tool.GetDescription(),
				InputSchema: tool.GetInputSchema(), Annotations: tool.GetAnnotations(), Hash: tool.GetHash(),
			})
			if !tool.GetUnattended() {
				listing.attended[tool.GetName()] = true
			}
		}
		if cursor = resp.GetNextCursor(); cursor == "" {
			return listing, false, nil
		}
	}
}

// Account returns the account that the coordinator listed with the catalog
// that the attempt started with, masked by the coordinator. It fails once
// a listing or a check showed that conn or generation changed.
func (a *remoteMCPAttempt) Account(_ context.Context, conn *connection.Connection, generation int64) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	pin, pinned := a.pins[conn.Name]
	switch {
	case pin.lost != nil:
		return "", pin.lost
	case !pinned || pin.generation != generation:
		return "", &runctx.MCPCallError{Outcome: runctx.MCPConnectionChanged,
			Text: fmt.Sprintf("connection %q was rotated, reconnected, removed, or replaced since the attempt started", conn.Name)}
	}
	return pin.account, nil
}

// Check asks the coordinator whether conn and the generation that the
// attempt started with still hold, reading the stored state and sending
// nothing to the server, and keeps a connection_changed or
// reconnect_required for the rest of the attempt.
func (a *remoteMCPAttempt) Check(ctx context.Context, conn *connection.Connection, generation int64) error {
	a.mu.Lock()
	pin := a.pins[conn.Name]
	a.mu.Unlock()
	if pin.lost != nil {
		return pin.lost
	}
	c := a.gateway.conns
	resp, err := a.gateway.client.CallMCPTool(ctx, c.owner, &coordinatorv1.CallMCPToolRequest{
		Caller: a.caller(), Connection: conn.Name, ConnectionId: pin.id, Generation: generation, CheckOnly: true,
	})
	switch {
	case err != nil:
		err = mcpRPCError(err)
	case resp.GetError() != nil:
		err = mcpGatewayError(resp.GetError(), c.now())
	default:
		return nil
	}
	a.mu.Lock()
	a.lose(conn.Name, a.pins[conn.Name], err)
	a.mu.Unlock()
	return err
}

// Call sends one tool call through the coordinator, which checks it again
// and sends it to the server.
func (a *remoteMCPAttempt) Call(ctx context.Context, conn *connection.Connection, generation int64, tool string, args json.RawMessage) (*runtime.MCPResult, error) {
	a.mu.Lock()
	pin := a.pins[conn.Name]
	a.mu.Unlock()
	req := &coordinatorv1.CallMCPToolRequest{
		Caller: a.caller(), Connection: conn.Name, ConnectionId: pin.id, Generation: generation,
		Tool: tool, Arguments: args,
	}
	if proto.Size(req) > coordinator.MaxMCPCallBytes {
		return nil, &runctx.MCPCallError{Outcome: runctx.MCPRequestTooLarge,
			Text: fmt.Sprintf("the call is over %d MiB", coordinator.MaxMCPCallBytes>>20)}
	}
	c := a.gateway.conns
	resp, err := a.gateway.client.CallMCPTool(ctx, c.owner, req)
	switch {
	case err != nil:
		err = mcpRPCError(err)
		// The coordinator may have sent the call before its answer was lost.
		if cerr, ok := errors.AsType[*runctx.MCPCallError](err); ok {
			cerr.Dispatched = true
		}
		return nil, err
	case resp.GetError() != nil:
		return nil, mcpGatewayError(resp.GetError(), c.now())
	}
	res := &runtime.MCPResult{Text: resp.GetText(), IsError: resp.GetIsError()}
	if structured := resp.GetStructuredContent(); len(structured) > 0 {
		res.Structured = structured
	}
	return res, nil
}

// End ends the attempt. The coordinator frees its state of the attempt
// when the attempt reports its end or its lease ends.
func (*remoteMCPAttempt) End() {}

// mcpRPCError returns the outcome of a listing or a call that got no answer
// from the coordinator.
func mcpRPCError(err error) error {
	if status.Code(err) == codes.Unimplemented {
		return errMCPCoordinatorUpgrade
	}
	return &runctx.MCPCallError{Outcome: runctx.MCPUpstreamUnavailable, Text: "the coordinator did not answer"}
}

// mcpGatewayError returns the error of the coordinator's answer e, received
// at now.
func mcpGatewayError(e *coordinatorv1.MCPGatewayError, now time.Time) error {
	if e.GetOutcome() == "" {
		return errors.New(e.GetMessage())
	}
	cerr := &runctx.MCPCallError{
		Outcome:    runctx.MCPOutcome(e.GetOutcome()),
		Text:       strings.TrimPrefix(e.GetMessage(), e.GetOutcome()+": "),
		RetryAfter: e.GetRetryAfter(),
		Dispatched: e.GetDispatched(),
	}
	if cerr.RetryAfter != "" {
		cerr.RetryAt = now.Add(time.Duration(e.GetRetryAfterMs()) * time.Millisecond)
	}
	return cerr
}

// relayGateway is the model gateway of a run on a worker.
type relayGateway struct {
	relay   aigateway.Doer
	run     coordinator.WorkerAttempt
	dagName string
}

func (g relayGateway) Transport(step string, conn *connection.Connection, protocol connection.Protocol, stepLog io.Writer) runtime.ModelTransport {
	return aigateway.NewTransport(g.relay, aigateway.Subject{
		DAGName: g.dagName, StepName: step, WorkerID: g.run.WorkerID, AttemptKey: g.run.AttemptKey,
	}, conn, protocol, stepLog)
}

// CheckConnection asks the coordinator to check ref. The coordinator reads
// the workspace from the run's DAG snapshot, which the workspace given here
// also comes from. Under a coordinator that cannot check connections, the
// check is skipped, and a step that uses ref fails when it asks for a token.
func (c *remoteConnections) CheckConnection(ctx context.Context, _ string, ref ir.ConnectionRef) error {
	// A coordinator that does not serve the MCP gateway denies a connection
	// that the DAG names only in mcp_servers, so it is not asked; each step
	// that names it fails when it starts.
	if !c.servesMCP && slices.Equal(ref.Consumers, []string{connection.ConsumerMCPServers}) {
		return nil
	}
	// The binding fails for a model connection that the coordinator does not
	// relay, so the run ends before a step can use another credential.
	_, err := c.Connection(ctx, ref.Name)
	if errors.Is(err, errCoordinatorUpgrade) {
		logger.Warn(ctx, "Connection is not checked before the run starts", tag.Name(ref.Name), tag.Error(err))
		return nil
	}
	return err
}

// Connections returns c: the coordinator resolves each name in the run's
// workspace.
func (c *remoteConnections) Connections(string) runtime.Connections {
	return c
}

// Account returns the account of the latest binding of conn. An older
// coordinator answers none, so the account is empty.
func (c *remoteConnections) Account(ctx context.Context, conn *connection.Connection) (string, error) {
	if _, err := c.Connection(ctx, conn.Name); err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.accounts[conn.Name], nil
}

func (c *remoteConnections) Token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration) (string, time.Duration, error) {
	return c.token(ctx, conn, resource, minTTL, "")
}

func (c *remoteConnections) Rejected(ctx context.Context, conn *connection.Connection, resource, token string, minTTL time.Duration) (string, time.Duration, error) {
	return c.token(ctx, conn, resource, minTTL, token)
}

// token returns the kept token of conn at resource while it is not rejected
// and keeps minTTL, or asks the coordinator for one. Callers that miss
// together cause one request.
func (c *remoteConnections) token(ctx context.Context, conn *connection.Connection, resource string, minTTL time.Duration, rejected string) (string, time.Duration, error) {
	if conn == nil {
		return "", 0, connection.ErrNotFound
	}
	gate := c.gate(tokenKey{connection: conn.Name, resource: resource})
	if rejected != "" {
		gate.Forget(rejected)
	}
	usable := func(t *oauth2.Token) bool {
		return t != nil && t.AccessToken != rejected && (t.Expiry.IsZero() || t.Expiry.Sub(c.now()) >= minTTL)
	}
	token, err := gate.TokenIf(ctx, usable, func(ctx context.Context, _ *oauth2.Token) (*oauth2.Token, error) {
		sent := c.now()
		resp, err := c.call(ctx, &coordinatorv1.ResolveConnectionTokenRequest{
			Connection:    conn.Name,
			Resource:      resource,
			MinTtlSeconds: int64((minTTL + coordinatorTTLMargin + time.Second - 1) / time.Second),
			RejectedToken: rejected,
		})
		if err != nil {
			return nil, err
		}
		received := &oauth2.Token{AccessToken: resp.GetAccessToken()}
		// The lifetime is counted from the request, less the second the
		// coordinator may have rounded up, so the token is kept no longer
		// than it is valid.
		if seconds := resp.GetExpiresInSeconds(); seconds > 0 {
			received.Expiry = sent.Add(time.Duration(seconds-1) * time.Second)
		}
		return received, nil
	})
	if err != nil {
		return "", 0, err
	}
	var expiresIn time.Duration
	if !token.Expiry.IsZero() {
		expiresIn = token.Expiry.Sub(c.now())
	}
	return token.AccessToken, expiresIn, nil
}

// gate returns the gate of key. Beyond maxCachedConnectionTokens a new gate
// is not kept, so its token is asked for on each call.
func (c *remoteConnections) gate(key tokenKey) *oauthrefresh.Gate {
	c.mu.Lock()
	defer c.mu.Unlock()
	if gate, ok := c.gates[key]; ok {
		return gate
	}
	gate := oauthrefresh.NewGate()
	if len(c.gates) < maxCachedConnectionTokens {
		c.gates[key] = gate
	}
	return gate
}

func (c *remoteConnections) call(ctx context.Context, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	resp, err := c.send(ctx, req)
	if err != nil {
		return nil, err
	}
	if binding := resp.GetBinding(); binding != nil {
		conn, err := bindingConnection(req.GetConnection(), binding)
		if err != nil {
			return nil, err
		}
		c.mu.Lock()
		c.bindings[req.GetConnection()] = conn
		// A check-only answer carries no account, so it keeps a known one.
		if account := binding.GetAccount(); account != "" {
			c.accounts[req.GetConnection()] = account
		}
		c.mu.Unlock()
	}
	return resp, nil
}

// send sends req for the run's attempt.
func (c *remoteConnections) send(ctx context.Context, req *coordinatorv1.ResolveConnectionTokenRequest) (*coordinatorv1.ResolveConnectionTokenResponse, error) {
	req.WorkerId, req.AttemptKey, req.AttemptId, req.DagName = c.run.WorkerID, c.run.AttemptKey, c.run.AttemptID, c.run.DAGName
	req.ClaimToken = c.claimToken
	resp, err := c.client.ResolveConnectionToken(ctx, c.owner, req)
	if err != nil {
		return nil, connectionTokenError(req.GetConnection(), err)
	}
	return resp, nil
}

// bindingConnection returns the connection named name that binding
// describes. Its workspace is left empty: the coordinator resolves the name
// in the run's workspace. It fails for the settings of an identity that this
// build does not know.
func bindingConnection(name string, binding *coordinatorv1.ConnectionBinding) (*connection.Connection, error) {
	conn := &connection.Connection{
		Name:             name,
		Provider:         connection.Provider(binding.GetProvider()),
		BoundHosts:       binding.GetBoundHosts(),
		Resource:         binding.GetResource(),
		AllowTokenExport: binding.GetAllowTokenExport(),
	}
	for _, svc := range binding.GetServices() {
		conn.Services = append(conn.Services, connection.Service{Name: svc.GetName(), Access: connection.Access(svc.GetAccess())})
	}
	// A model connection's binding names its protocols, so a step chooses
	// one; the coordinator keeps the origins and the key.
	if protocols := binding.GetModelProtocols(); len(protocols) > 0 {
		conn.Model = &connection.ModelSettings{Protocols: make(map[connection.Protocol]connection.ModelProtocol, len(protocols))}
		for _, protocol := range protocols {
			conn.Model.Protocols[connection.Protocol(protocol)] = connection.ModelProtocol{}
		}
	}
	if binding.GetIdentity() != nil {
		target, err := convert.ProtoToIdentityTarget(binding.GetIdentity())
		if err != nil {
			return nil, fmt.Errorf("connection %q: the coordinator answered settings that this worker cannot use: %w", name, err)
		}
		conn.Identity = &target
	}
	return conn, nil
}

// connectionTokenError restores the kind of a coordinator's error, so a
// caller tells a missing connection or one that needs reconnecting from
// other failures. The coordinator answers FailedPrecondition only for a
// connection that needs reconnecting.
func connectionTokenError(name string, err error) error {
	st, ok := status.FromError(err)
	if !ok {
		return fmt.Errorf("connection %q: %w", name, err)
	}
	switch st.Code() { //nolint:exhaustive // Only codes that carry a connection error kind are translated.
	case codes.Unimplemented:
		return fmt.Errorf("connection %q: %w", name, errCoordinatorUpgrade)
	case codes.NotFound:
		return &remoteConnectionError{message: namingConnection(name, st.Message()), kind: connection.ErrNotFound}
	case codes.FailedPrecondition:
		cerr := &remoteConnectionError{message: namingConnection(name, st.Message()), kind: broker.ErrReconnectRequired}
		cerr.needsAttention = slices.ContainsFunc(st.Details(), func(detail any) bool {
			info, ok := detail.(*errdetails.ErrorInfo)
			return ok && info.GetReason() == coordinator.ConnectionNeedsAttentionReason
		})
		return cerr
	default:
		return errors.New(namingConnection(name, st.Message()))
	}
}

// namingConnection returns message, prefixed with the connection's name
// unless it names the connection already.
func namingConnection(name, message string) string {
	return naming("connection", name, message)
}

// naming returns message, prefixed with the name of the kind of thing it is
// about unless it has the name already.
func naming(kind, name, message string) string {
	if strings.Contains(message, strconv.Quote(name)) {
		return message
	}
	return fmt.Sprintf("%s %q: %s", kind, name, message)
}

// remoteConnectionError is a coordinator's error message with the kind it
// reported, which is also broker.ErrNeedsAttention when needsAttention is
// set.
type remoteConnectionError struct {
	message        string
	kind           error
	needsAttention bool
}

func (e *remoteConnectionError) Error() string { return e.message }

func (e *remoteConnectionError) Unwrap() error { return e.kind }

func (e *remoteConnectionError) Is(target error) bool {
	return e.needsAttention && target == broker.ErrNeedsAttention
}
