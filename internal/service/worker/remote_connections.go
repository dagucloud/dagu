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

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/connection/oauthrefresh"
	"github.com/dagucloud/dagu/v2/internal/ir"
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
	now             func() time.Time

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

// errNoModelRelay fails a model connection whose binding comes from a
// coordinator that does not relay the model requests of workers, so the step
// fails before any request and uses no other credential.
// errChildMCPServers fails a step with mcp_servers in a child DAG that runs
// in the process of its parent on a worker (Spec 095 "On a Worker").
var errChildMCPServers = errors.New("connection_forbidden: a step with mcp_servers cannot run in a child DAG that runs in the process of its parent on a worker; dispatch the child DAG to a worker of its own, such as with worker_selector")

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
	conn := bindingConnection(name, resp.GetBinding())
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

// MCPGateway returns the MCP gateway of the run: none for the run of a
// dispatched attempt, as no worker serves the gateway yet, and for a child
// DAG in the process of its parent one that refuses every step with
// connection_forbidden.
func (c *remoteConnections) MCPGateway() runtime.MCPGateway {
	if c.inParentProcess {
		return childMCPGateway{}
	}
	return nil
}

// childMCPGateway is the MCP gateway of a child DAG that runs in the
// process of its parent, and of each of its attempts.
type childMCPGateway struct{}

func (childMCPGateway) Admit(context.Context) error { return errChildMCPServers }

func (g childMCPGateway) Attempt() runtime.MCPAttempt { return g }

func (childMCPGateway) End() {}

func (childMCPGateway) Tools(context.Context, *connection.Connection) (*connection.Catalog, error) {
	return nil, errChildMCPServers
}

func (childMCPGateway) Account(context.Context, *connection.Connection, int64) (string, error) {
	return "", errChildMCPServers
}

func (childMCPGateway) Check(context.Context, *connection.Connection, int64) error {
	return errChildMCPServers
}

func (childMCPGateway) Call(context.Context, *connection.Connection, int64, string, json.RawMessage) (*runtime.MCPResult, error) {
	return nil, errChildMCPServers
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
		c.mu.Lock()
		c.bindings[req.GetConnection()] = bindingConnection(req.GetConnection(), binding)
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
// in the run's workspace.
func bindingConnection(name string, binding *coordinatorv1.ConnectionBinding) *connection.Connection {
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
	return conn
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
	if strings.Contains(message, strconv.Quote(name)) {
		return message
	}
	return fmt.Sprintf("connection %q: %s", name, message)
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
